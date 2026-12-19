package repository

import (
	"time"

	"gorm.io/gorm"
)

const (
	automationSourceTagsBatch    = 8
	automationSourceTagsRetry    = 5 * time.Minute
	automationSourceTagCompleted = "完成转种"
)

// automationSourceTagOwners 匹配待清理标记或尚未同步完成标签的源任务。
func (r *AutomationRepository) automationSourceTagOwners() *gorm.DB {
	return r.db.Model(&AutomationTask{}).
		Where("download_attempted = ? AND COALESCE(source_task_id, '') = '' AND COALESCE(monthly_cleanup, '') = ''", true).
		Where("(COALESCE(source_tags_cleaned, ?) = ? OR (COALESCE(source_qb_added_on, 0) > 0 AND COALESCE(source_tag_status, '') <> ?))",
			false, false, automationSourceTagCompleted).
		Where("state <> ? AND info_hash <> '' AND downloader_id <> '' AND save_path <> ''", "reserved")
}

// AutomationSourceTagCandidates 有界读取待检查的源种标签任务，包括已完成任务。
func (r *AutomationRepository) AutomationSourceTagCandidates(now time.Time) ([]AutomationTask, error) {
	var tasks []AutomationTask
	err := r.automationSourceTagOwners().
		Where("COALESCE(lease_until, 0) <= ? AND COALESCE(source_tags_retry_at, 0) <= ?", now.UnixMilli(), now.UnixMilli()).
		Order("COALESCE(source_tags_retry_at, 0) ASC").Order("created_at ASC").Order("id ASC").
		Limit(automationSourceTagsBatch).Find(&tasks).Error
	return tasks, err
}

// AutomationSourceTagTargets 读取共享源种的目标状态与归属证据。
func (r *AutomationRepository) AutomationSourceTagTargets(owner AutomationTask) ([]AutomationTask, error) {
	if owner.ID == "" || owner.SourceTaskID != "" {
		return nil, ErrAutomationFence
	}
	var tasks []AutomationTask
	err := r.db.Model(&AutomationTask{}).
		Select("id", "source_task_id", "run_id", "month", "source", "source_id", "info_hash", "size", "downloader_id", "save_path", "torrent_path",
			"target", "state", "source_complete", "queue_id", "batch_duplicate", "publish_attempted", "publish_confirmed_at").
		Where("id = ? OR source_task_id = ?", owner.ID, owner.ID).
		Find(&tasks).Error
	return tasks, err
}

// ClaimAutomationSourceTags 比较交换源任务租约，并登记下次可重试时间。插件停用时拒绝领取。
func (r *AutomationRepository) ClaimAutomationSourceTags(id, token string, now time.Time) (AutomationTask, error) {
	if id == "" || token == "" {
		return AutomationTask{}, ErrAutomationFence
	}
	change := r.automationSourceTagOwners().
		Where("id = ? AND COALESCE(lease_until, 0) <= ? AND COALESCE(source_tags_retry_at, 0) <= ?", id, now.UnixMilli(), now.UnixMilli()).
		Where("EXISTS (?)", automationPluginEnabledQuery(r.db)).
		UpdateColumns(map[string]any{"lease_token": token, "lease_until": now.Add(automationSourceTagsRetry).UnixMilli(),
			"source_tags_retry_at": now.Add(automationSourceTagsRetry).UnixMilli()})
	if err := automationSourceTagResult(change); err != nil {
		return AutomationTask{}, err
	}
	return r.Task(id)
}

// ReleaseAutomationSourceTags 释放标签整理租约，不更新任务完成时间。
func (r *AutomationRepository) ReleaseAutomationSourceTags(task AutomationTask) error {
	return r.db.Model(&AutomationTask{}).
		Where("id = ? AND lease_token <> '' AND lease_token = ?", task.ID, task.LeaseToken).
		UpdateColumns(map[string]any{"lease_token": "", "lease_until": 0}).Error
}

// leasedAutomationSourceTags 只匹配同一冻结任务、同一租约和相同的归属回执。
func (r *AutomationRepository) leasedAutomationSourceTags(task AutomationTask, now time.Time) *gorm.DB {
	return r.automationSourceTagOwners().
		Where("id = ? AND state = ? AND lease_token <> '' AND lease_token = ? AND lease_until > ?", task.ID, task.State, task.LeaseToken, now.UnixMilli()).
		Where("downloader_id = ? AND info_hash = ? AND save_path = ? AND torrent_path = ? AND snapshot = ?",
			task.DownloaderID, task.InfoHash, task.SavePath, task.TorrentPath, task.Snapshot).
		Where("COALESCE(source_tag_status, '') = ? AND COALESCE(source_tags_cleaned, ?) = ?", task.SourceTagStatus, false, task.SourceTagsCleaned).
		Where("COALESCE(source_qb_added_on, 0) = ? AND EXISTS (?)", task.SourceQBAddedOn, automationPluginEnabledQuery(r.db))
}

// RecordAutomationSourceQBAddedOn 只保存首次从 qB 标记确认的添加时间，不能覆盖其他实例的证据。
func (r *AutomationRepository) RecordAutomationSourceQBAddedOn(task AutomationTask, addedOn int64, now time.Time) error {
	if addedOn <= 0 || task.SourceQBAddedOn != 0 {
		return ErrAutomationFence
	}
	return automationSourceTagResult(r.leasedAutomationSourceTags(task, now).UpdateColumn("source_qb_added_on", addedOn))
}

// CheckAutomationSourceTags 在 qB 写请求前核对插件状态、有效租约和已经保存的回执。
func (r *AutomationRepository) CheckAutomationSourceTags(task AutomationTask, now time.Time) error {
	return automationSourceTagResult(r.leasedAutomationSourceTags(task, now).Select("id").Take(&AutomationTask{}))
}

// CompleteAutomationSourceTags 同时保存 qB 已确认的状态标签和标记清理结果。
func (r *AutomationRepository) CompleteAutomationSourceTags(task AutomationTask, status string, now time.Time) error {
	if (status == "") != (task.SourceQBAddedOn == 0) {
		return ErrAutomationFence
	}
	return automationSourceTagResult(r.leasedAutomationSourceTags(task, now).
		UpdateColumns(map[string]any{"source_tags_cleaned": true, "source_tag_status": status}))
}

// automationSourceTagResult 将未匹配当前任务条件的读写视为租约失效。
func automationSourceTagResult(result *gorm.DB) error {
	if result.Error == gorm.ErrRecordNotFound {
		return ErrAutomationFence
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}
