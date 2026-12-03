package repository

import (
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AutomationDuplicateSourceGroup 提供删除 qB 源任务所需的原始批次和目标回执。
type AutomationDuplicateSourceGroup struct {
	Owner    AutomationTask
	Run      AutomationRun
	Targets  []AutomationTask
	Receipts []PublishQueueTask
}

// DuplicateSourceCandidates 公平轮询仍未处理的源任务。这里只筛选候选，不能授权 qB 写入。
func (r *AutomationRepository) DuplicateSourceCandidates(now time.Time) ([]AutomationTask, error) {
	var owners []AutomationTask
	err := r.db.Where("state = ? AND download_attempted = ? AND COALESCE(source_task_id, '') = ''", AutomationStateAlreadyExists, true).
		Where("COALESCE(batch_duplicate, ?) = ? AND COALESCE(duplicate_cleanup_attempted, ?) = ?", false, false, false, false).
		Where("queue_id IS NOT NULL AND lease_until <= ?", now.UnixMilli()).
		Order("last_polled_at ASC").Order("id ASC").Limit(20).Find(&owners).Error
	return owners, err
}

// BeginDuplicateSourceCleanup 原子检查整组回执并登记唯一的删除尝试。进程中断后只允许回读。
func (r *AutomationRepository) BeginDuplicateSourceCleanup(id, token string, now time.Time, confirmed func(AutomationDuplicateSourceGroup) bool) (AutomationTask, error) {
	var task AutomationTask
	if id == "" || token == "" || confirmed == nil {
		return task, ErrAutomationFence
	}
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAutomationPlugin(tx); err != nil {
			return err
		}
		group, err := readDuplicateSourceGroup(tx, id)
		if err != nil {
			return err
		}
		owner := group.Owner
		if owner.State != AutomationStateAlreadyExists || owner.DuplicateCleanupAttempted || owner.LeaseUntil > now.UnixMilli() || !confirmed(group) {
			return ErrAutomationFence
		}
		until := now.Add(15 * time.Minute).UnixMilli()
		res := tx.Model(&AutomationTask{}).
			Where("id = ? AND state = ? AND lease_until <= ? AND COALESCE(duplicate_cleanup_attempted, ?) = ?",
				id, AutomationStateAlreadyExists, now.UnixMilli(), false, false).
			Updates(map[string]any{"state": AutomationStateDuplicateCleanup, "duplicate_cleanup_attempted": true,
				"lease_token": token, "lease_until": until, "updated_at": now.UnixMilli(),
				"message": "所有目标站已确认重复，等待核对 qB 源任务移除结果"})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrAutomationFence
		}
		task = owner
		task.State, task.DuplicateCleanupAttempted = AutomationStateDuplicateCleanup, true
		task.LeaseToken, task.LeaseUntil = token, until
		return nil
	})
	return task, err
}

// CheckDuplicateSourceCleanup 在唯一删除请求发出前重新确认同一租约和全组证据。
func (r *AutomationRepository) CheckDuplicateSourceCleanup(task AutomationTask, now time.Time, confirmed func(AutomationDuplicateSourceGroup) bool) error {
	if confirmed == nil {
		return ErrAutomationFence
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAutomationPlugin(tx); err != nil {
			return err
		}
		group, err := readDuplicateSourceGroup(tx, task.ID)
		if err != nil {
			return err
		}
		owner := group.Owner
		if owner.LeaseToken != task.LeaseToken || task.LeaseToken == "" || owner.LeaseUntil <= now.UnixMilli() ||
			owner.State != AutomationStateDuplicateCleanup || !owner.DuplicateCleanupAttempted ||
			owner.DownloaderID != task.DownloaderID || owner.InfoHash != task.InfoHash || owner.SavePath != task.SavePath ||
			owner.TorrentPath != task.TorrentPath || owner.Snapshot != task.Snapshot ||
			owner.SourceQBAddedOn != task.SourceQBAddedOn || !confirmed(group) {
			return ErrAutomationFence
		}
		return nil
	})
}

// readDuplicateSourceGroup 核对同一载荷的源任务、子任务、批次和持久队列回执。其他任务共享哈希时保留。
func readDuplicateSourceGroup(tx *gorm.DB, id string) (AutomationDuplicateSourceGroup, error) {
	var group AutomationDuplicateSourceGroup
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&group.Owner, "id = ?", id).Error
	if err != nil {
		return group, err
	}
	owner := group.Owner
	if owner.SourceTaskID != "" || !owner.DownloadAttempted || owner.BatchDuplicate ||
		owner.RunID == "" || owner.SourceID == "" || owner.Source == "" || owner.DownloaderID == "" ||
		owner.SavePath == "" || owner.TorrentPath == "" || len(owner.InfoHash) != 40 || owner.Size <= 0 {
		return group, ErrAutomationFence
	}
	if err = tx.Take(&group.Run, "id = ? AND month = ?", owner.RunID, owner.Month).Error; err != nil {
		return group, err
	}
	if err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("source_task_id = ?", owner.ID).Find(&group.Targets).Error; err != nil {
		return group, err
	}
	group.Targets = append(group.Targets, owner)
	queueIDs := make([]int64, 0, len(group.Targets))
	for _, task := range group.Targets {
		if (task.State != AutomationStateAlreadyExists && (task.ID != owner.ID || task.State != AutomationStateDuplicateCleanup)) ||
			task.QueueID == nil || task.PublishConfirmedAt > 0 || task.BatchDuplicate || task.TargetHash != "" ||
			task.RunID != owner.RunID || task.Month != owner.Month || task.Source != owner.Source || task.SourceID != owner.SourceID ||
			task.DownloaderID != owner.DownloaderID || task.SavePath != owner.SavePath || task.TorrentPath != owner.TorrentPath ||
			!strings.EqualFold(task.InfoHash, owner.InfoHash) || task.Size != owner.Size {
			return group, ErrAutomationFence
		}
		queueIDs = append(queueIDs, *task.QueueID)
	}
	err = tx.Select("id", "group_id", "publish_trigger", "status", "source_site", "target_site", "torrent_id", "downloader_id", "last_result").
		Where("id IN ? AND publish_trigger = ? AND status = ?", queueIDs, "automation", PublishQueueStatusExists).
		Find(&group.Receipts).Error
	if err != nil {
		return group, err
	}
	if len(group.Receipts) != len(queueIDs) {
		return group, ErrAutomationFence
	}
	var shared int64
	hash := strings.ToLower(owner.InfoHash)
	err = tx.Model(&AutomationTask{}).Where("downloader_id = ? AND id <> ? AND COALESCE(source_task_id, '') <> ? AND state <> ?",
		owner.DownloaderID, owner.ID, owner.ID, "cancelled").
		Where("(LOWER(info_hash) = ? OR LOWER(target_hash) = ?)", hash, hash).Count(&shared).Error
	if err == nil && shared > 0 {
		err = ErrAutomationFence
	}
	return group, err
}
