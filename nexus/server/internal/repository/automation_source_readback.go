package repository

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// AutomationSourceAddReviewMessage 标记只提交过源种添加、回执尚未确认的自动化任务。
	AutomationSourceAddReviewMessage = "源种子添加结果未知，按哈希核对未确认，禁止盲目重加"
	automationSourceReadbackInterval = time.Minute
)

// automationSourceAddReadbacks 仅匹配源任务自身的添加回执，不接管已有队列或发布证据。
func automationSourceAddReadbacks(db *gorm.DB) *gorm.DB {
	return db.Model(&AutomationTask{}).
		Where("state = ? AND message = ? AND download_attempted = ?", "needs_review", AutomationSourceAddReviewMessage, true).
		Where("COALESCE(source_task_id, '') = '' AND COALESCE(source_complete, ?) = ?", false, false).
		Where("queue_id IS NULL AND COALESCE(publish_attempted, ?) = ? AND COALESCE(publish_confirmed_at, 0) = 0", false, false).
		Where("COALESCE(result_url, '') = '' AND COALESCE(target_hash, '') = '' AND COALESCE(target_torrent_path, '') = ''").
		Where("COALESCE(batch_duplicate, ?) = ? AND COALESCE(batch_checked_at, 0) = 0", false, false).
		Where("LENGTH(info_hash) = 40 AND torrent_path <> '' AND downloader_id <> '' AND save_path <> ''").
		Where("EXISTS (?)", automationPluginEnabledQuery(db))
}

// dueAutomationSourceReadbacks 筛选可继续的原批次并限制重复读取 qB 的频率。
func dueAutomationSourceReadbacks(db *gorm.DB, now time.Time) *gorm.DB {
	activeBatch := db.Session(&gorm.Session{NewDB: true}).Model(&AutomationRun{}).Select("id").
		Where("automation_runs.id = automation_tasks.run_id AND automation_runs.month = automation_tasks.month AND status = ?", "batch_active")
	return automationSourceAddReadbacks(db).
		Where("(COALESCE(batch_check, ?) = ? OR EXISTS (?))", false, false, activeBatch).
		Where("COALESCE(lease_until, 0) <= ? AND COALESCE(last_polled_at, 0) <= ?",
			now.UnixMilli(), now.Add(-automationSourceReadbackInterval).UnixMilli())
}

// SourceAddReadbacks 返回一批可按既有规则恢复的添加待核对源任务。
func (r *AutomationRepository) SourceAddReadbacks(now time.Time) ([]AutomationTask, error) {
	var tasks []AutomationTask
	err := dueAutomationSourceReadbacks(r.db, now).Order("last_polled_at ASC").Order("id ASC").Limit(8).Find(&tasks).Error
	return tasks, err
}

// ClaimSourceAddReadback 原子领取只读 qB 核对的租约，同时登记下次复查时间。
func (r *AutomationRepository) ClaimSourceAddReadback(id, token string, now time.Time) (AutomationTask, error) {
	if id == "" || token == "" {
		return AutomationTask{}, ErrAutomationFence
	}
	result := dueAutomationSourceReadbacks(r.db, now).Where("id = ?", id).UpdateColumns(map[string]any{
		"lease_token": token, "lease_until": now.Add(automationSourceReadbackInterval).UnixMilli(), "last_polled_at": now.UnixMilli(),
	})
	if err := automationSourceTagResult(result); err != nil {
		return AutomationTask{}, err
	}
	return r.Task(id)
}

// CompleteSourceAddReadback 将已确认为完整的源种交还原任务和批次，不创建新的下载预留。
func (r *AutomationRepository) CompleteSourceAddReadback(task AutomationTask, state, message string, targets []AutomationTask, addedOn int64, now time.Time) error {
	expected := "preparing"
	if task.BatchCheck {
		expected = AutomationStateWaitingBatch
	}
	if task.State != "needs_review" || addedOn <= 0 || state != expected ||
		(task.SourceQBAddedOn != 0 && task.SourceQBAddedOn != addedOn) {
		return ErrAutomationFence
	}
	return r.completeSourceDownload(task, state, message, targets, addedOn, now)
}

// lockSourceReadbackContinuation 防止规则暂停或批次结算后仍自动移交任务。
func lockSourceReadbackContinuation(tx *gorm.DB, task AutomationTask) error {
	if !task.Explicit {
		var settings AutomationSettingsRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&settings, 1).Error; err != nil {
			return err
		}
		var flags struct {
			Enabled bool `json:"enabled"`
		}
		if json.Unmarshal([]byte(settings.JSON), &flags) != nil || !flags.Enabled {
			return ErrAutomationFence
		}
	}
	if !task.BatchCheck {
		return nil
	}
	var run AutomationRun
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND month = ? AND status = ?", task.RunID, task.Month, "batch_active").Take(&run).Error
}

// leasedSourceAddReadback 以读取时的冻结条件提交同一次核对，拒绝过期、取消或改写后的记录。
func leasedSourceAddReadback(db *gorm.DB, task AutomationTask, now time.Time) *gorm.DB {
	return automationSourceAddReadbacks(db).
		Where("id = ? AND lease_token <> '' AND lease_token = ? AND lease_until > ?", task.ID, task.LeaseToken, now.UnixMilli()).
		Where("source = ? AND source_id = ? AND target = ? AND run_id = ? AND month = ? AND explicit = ?",
			task.Source, task.SourceID, task.Target, task.RunID, task.Month, task.Explicit).
		Where("size = ? AND downloader_id = ? AND info_hash = ? AND save_path = ? AND torrent_path = ? AND snapshot = ?",
			task.Size, task.DownloaderID, task.InfoHash, task.SavePath, task.TorrentPath, task.Snapshot).
		Where("COALESCE(batch_check, ?) = ? AND COALESCE(source_qb_added_on, 0) = ?", false, task.BatchCheck, task.SourceQBAddedOn)
}
