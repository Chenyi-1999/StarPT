package repository

import (
	"time"

	"gorm.io/gorm"
)

const (
	// AutomationTargetSeedingReviewMessage 是历史的自动补种回执不明标记。
	AutomationTargetSeedingReviewMessage = "目标补种结果未确认，请核对下载器后再登记核对"
	// AutomationTargetSeedingReadbackPrefix 标记正在自动复查的已发布任务。
	AutomationTargetSeedingReadbackPrefix = "自动复查补种："
	automationTargetReadbackInterval      = time.Minute
)

// AutomationTargetRepair 表示只作用于 qB 内现有目标任务的一次补种恢复动作。
type AutomationTargetRepair string

const (
	AutomationTargetRecheck AutomationTargetRepair = "target_recheck_attempted"
	AutomationTargetResume  AutomationTargetRepair = "target_resume_attempted"
)

// automationTargetReadbacks 只选择已确认发布、已验证过目标种子载荷的补种待核对任务。
func automationTargetReadbacks(db *gorm.DB) *gorm.DB {
	return db.Model(&AutomationTask{}).
		Where("state = ? AND publish_attempted = ? AND publish_confirmed_at > 0", "needs_review", true).
		Where("(message = ? OR message LIKE ?)", AutomationTargetSeedingReviewMessage, AutomationTargetSeedingReadbackPrefix+"%").
		Where("LENGTH(target_hash) = ? AND target_torrent_path <> '' AND result_url <> ''", 40)
}

// dueAutomationTargetReadbacks 对同一条记录限制复查频率，避开其他工作者仍持有的租约。
func dueAutomationTargetReadbacks(db *gorm.DB, now time.Time) *gorm.DB {
	return automationTargetReadbacks(db).
		Where("(lease_until IS NULL OR lease_until <= ?) AND (last_polled_at IS NULL OR last_polled_at <= ?)",
			now.UnixMilli(), now.Add(-automationTargetReadbackInterval).UnixMilli())
}

// TargetSeedingReadbacks 按上回复查时间读取一批可只读核对的任务，不含发布结果不明的记录。
func (r *AutomationRepository) TargetSeedingReadbacks(now time.Time) ([]AutomationTask, error) {
	var tasks []AutomationTask
	err := dueAutomationTargetReadbacks(r.db, now).Order("last_polled_at ASC").Order("id ASC").Limit(10).Find(&tasks).Error
	return tasks, err
}

// ClaimTargetSeedingReadback 持有复查租约后才可查询 qB，并原子推进复查时间。
func (r *AutomationRepository) ClaimTargetSeedingReadback(id, token string, now time.Time) (AutomationTask, error) {
	result := dueAutomationTargetReadbacks(r.db, now).Where("id = ?", id).UpdateColumns(map[string]any{
		"lease_token": token, "lease_until": now.Add(15 * time.Minute).UnixMilli(), "last_polled_at": now.UnixMilli(),
	})
	if result.Error != nil {
		return AutomationTask{}, result.Error
	}
	if result.RowsAffected != 1 {
		return AutomationTask{}, ErrAutomationFence
	}
	return r.Task(id)
}

// SaveTargetSeedingReadback 仅保存当前复查租约的状态。空证据保持待核对，完整证据只完成原任务。
func (r *AutomationRepository) SaveTargetSeedingReadback(task AutomationTask, message, evidence string, now time.Time) error {
	changes := map[string]any{"message": message, "updated_at": now.UnixMilli()}
	if evidence != "" {
		changes["state"] = "succeeded"
		changes["result_json"] = evidence
	}
	result := automationTargetReadbackLease(r.db, task, now).Updates(changes)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}

// BeginTargetSeedingReadbackRepair 原子锁定已有目标的单次修复，未拿到授权时禁止提交 qB 操作。
func (r *AutomationRepository) BeginTargetSeedingReadbackRepair(task AutomationTask, action AutomationTargetRepair, now time.Time) error {
	if action != AutomationTargetRecheck && action != AutomationTargetResume {
		return ErrAutomationFence
	}
	field := string(action)
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAutomationPlugin(tx); err != nil {
			return err
		}
		result := automationTargetReadbackLease(tx, task, now).
			Where("("+field+" IS NULL OR "+field+" = ?)", false).
			UpdateColumn(field, true)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrAutomationFence
		}
		return nil
	})
}

// automationTargetReadbackLease 校验提交修复或写回结果时，发布与下载器证据仍是当前记录。
func automationTargetReadbackLease(db *gorm.DB, task AutomationTask, now time.Time) *gorm.DB {
	return automationTargetReadbacks(db).
		Where("id = ? AND lease_token = ? AND lease_until > ?", task.ID, task.LeaseToken, now.UnixMilli()).
		Where("target_hash = ? AND target_torrent_path = ? AND result_url = ? AND downloader_id = ?",
			task.TargetHash, task.TargetTorrentPath, task.ResultURL, task.DownloaderID).
		Where("info_hash = ? AND torrent_path = ? AND save_path = ? AND snapshot = ?",
			task.InfoHash, task.TorrentPath, task.SavePath, task.Snapshot)
}
