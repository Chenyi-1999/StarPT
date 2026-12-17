package repository

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// ErrAutomationRetrySettingsChanged 表示重试读取期间规则已更新，调用方须重新读取当前规则。
var ErrAutomationRetrySettingsChanged = errors.New("扫描期间规则已改变")

const (
	// AutomationRunWaitingQuota 等待占位任务结算，期间不读取站点，也不重新提交旧任务。
	AutomationRunWaitingQuota = "waiting_quota"
	legacyQuotaMessage        = "扫描结束，本月发布名额已满或已预留"
)

// HasMonthlyRun 用唯一调度键判断是否需要创建当月计划，避免每轮重复写入。
func (r *AutomationRepository) HasMonthlyRun(month string) (bool, error) {
	var total int64
	err := r.db.Model(&AutomationRun{}).Where("schedule_key = ?", "monthly:"+month).Count(&total).Error
	return total > 0, err
}

// MonthlyScanForRetry 查找当月可继续的扫描，兼容旧版混用的满额和临时占位提示。
func (r *AutomationRepository) MonthlyScanForRetry(now time.Time, legacyMessage string) (*AutomationRun, error) {
	var run AutomationRun
	err := monthlyScanRetryScope(r.db, now, legacyMessage).Omit("candidates_json").Take(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &run, err
}

// monthlyScanRetryScope 同时约束读取和领取。中断的重试与到期的失败批次走同一个围栏。
func monthlyScanRetryScope(db *gorm.DB, now time.Time, legacyMessage string) *gorm.DB {
	month := automationShanghaiMonth(now)
	return db.Model(&AutomationRun{}).
		Where("schedule_key = ? AND month = ? AND scheduled = ? AND execute = ? AND explicit = ? AND lease_until <= ?",
			"monthly:"+month, month, true, true, false, now.UnixMilli()).
		Where(`(status = ? OR (status = ? AND message = ?)
			OR (status = ? AND ((scan_retry_count > 0 AND next_retry_at <= ?) OR (scan_retry_count = 0 AND message = ?)))
			OR (status IN ? AND scan_retry_count > 0))`,
			AutomationRunWaitingQuota, "completed", legacyQuotaMessage, "failed", now.UnixMilli(), legacyMessage, []string{"queued", "scanning"}).
		Where("EXISTS (?)", automationPluginEnabledQuery(db))
}

// SetMonthlyQuotaState 只更新空闲中的原月度计划。仅在等待或确认满额时写入。
func (r *AutomationRepository) SetMonthlyQuotaState(run AutomationRun, status, message, settings string, now time.Time) error {
	if status != AutomationRunWaitingQuota && status != "completed" {
		return ErrAutomationFence
	}
	current := r.db.Model(&AutomationSettingsRecord{}).Select("id").Where("id = 1 AND json = ?", settings)
	month := automationShanghaiMonth(now)
	res := r.db.Model(&AutomationRun{}).
		Where("id = ? AND schedule_key = ? AND status = ? AND message = ? AND lease_until <= ?", run.ID, "monthly:"+month, run.Status, run.Message, now.UnixMilli()).
		Where("EXISTS (?) AND EXISTS (?)", current, automationPluginEnabledQuery(r.db)).
		Updates(map[string]any{"status": status, "message": message, "finished_at": automationRunFinishedAt(status, now), "next_retry_at": 0, "scan_retry_count": 0})
	return res.Error
}

// automationRunFinishedAt 区分等待名额和已结束，防止等待期间出现完成时间。
func automationRunFinishedAt(status string, now time.Time) int64 {
	if status == AutomationRunWaitingQuota {
		return 0
	}
	return now.UnixMilli()
}

// ClaimMonthlyScanRetry 为同一台账行续发扫描租约，同时验证准备重试时读取的规则仍是当前版本。
func (r *AutomationRepository) ClaimMonthlyScanRetry(run AutomationRun, token, snapshot, currentSettings, legacyMessage string, now time.Time) (AutomationRun, error) {
	settings := r.db.Session(&gorm.Session{NewDB: true}).Model(&AutomationSettingsRecord{}).
		Select("id").Where("id = ? AND json = ?", 1, currentSettings)
	res := monthlyScanRetryScope(r.db, now, legacyMessage).
		Where("id = ? AND status = ? AND finished_at = ? AND scan_retry_count = ? AND snapshot = ?",
			run.ID, run.Status, run.FinishedAt, run.ScanRetryCount, run.Snapshot).
		Where("EXISTS (?)", settings).
		Updates(map[string]any{
			"status": "scanning", "lease_token": token, "lease_until": now.Add(15 * time.Minute).UnixMilli(),
			"snapshot": snapshot, "next_retry_at": 0, "finished_at": 0,
			"scan_retry_count": max(1, run.ScanRetryCount), "message": "正在重新读取候选",
		})
	if res.Error != nil {
		return AutomationRun{}, res.Error
	}
	if res.RowsAffected != 1 {
		return AutomationRun{}, ErrAutomationFence
	}
	var claimed AutomationRun
	err := r.db.First(&claimed, "id = ?", run.ID).Error
	return claimed, err
}

// DeferMonthlyScanRetry 只允许持有当月定时扫描租约的工作者保存退避时间。
func (r *AutomationRepository) DeferMonthlyScanRetry(run AutomationRun, message string, retryCount int, now, next time.Time) error {
	month := automationShanghaiMonth(now)
	if next.Before(now) || month != automationShanghaiMonth(next) {
		return ErrAutomationFence
	}
	res := r.db.Model(&AutomationRun{}).
		Where("id = ? AND month = ? AND schedule_key = ? AND scheduled = ? AND execute = ? AND explicit = ? AND status = ? AND lease_token = ? AND lease_until > ?",
			run.ID, month, "monthly:"+month, true, true, false, "scanning", run.LeaseToken, now.UnixMilli()).
		Updates(map[string]any{
			"status": "failed", "message": message, "finished_at": now.UnixMilli(), "next_retry_at": next.UnixMilli(),
			"scan_retry_count": retryCount, "lease_token": "", "lease_until": 0,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}

// ParkMonthlyScanRetry 在配置保存时保留同一重试和已预留任务。已有部分批次先完成交接。
func (r *AutomationRepository) ParkMonthlyScanRetry(run AutomationRun, selected int, hasBatch bool, now time.Time) error {
	status, message := "queued", "扫描期间规则已改变，等待按当前规则重试"
	if hasBatch {
		status, message = "batch_active", "扫描期间规则已改变，继续处理已预留任务"
	}
	res := r.db.Model(&AutomationRun{}).
		Where("id = ? AND status = ? AND execute = ? AND lease_token = ? AND lease_until > ? AND scan_retry_count > 0",
			run.ID, "scanning", true, run.LeaseToken, now.UnixMilli()).
		Updates(map[string]any{
			"status": status, "message": message, "selected": selected, "next_retry_at": 0,
			"lease_token": "", "lease_until": 0, "finished_at": 0,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}
