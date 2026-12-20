package repository

import (
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrAutomationDeleteUnsafe 表示任务仍在执行、载荷共用或缺少安全删除所需的证据。
var ErrAutomationDeleteUnsafe = errors.New("源种归属不明、仍在处理或正在被其他任务使用，无法删除")

// CanRequestAutomationDeletion 判断任务状态是否允许发起删除或核对。实际写入前仍须核验同源组与 qB。
func CanRequestAutomationDeletion(state string, publishAttempted, cleanupAttempted bool) bool {
	if publishAttempted || cleanupAttempted {
		return false
	}
	return slices.Contains(automationPrePublishStates, state) ||
		slices.Contains([]string{"failed", "cancelled", "needs_review", AutomationStateMediaReview, AutomationStateSkippedMedia, AutomationStateDeleting}, state)
}

// AutomationDeletionOwner 返回共享同一次下载的源任务；目标任务本身没有独立可删的下载文件。
func (r *AutomationRepository) AutomationDeletionOwner(id string) (AutomationTask, error) {
	row, err := r.Task(id)
	if err != nil || row.SourceTaskID == "" {
		return row, err
	}
	return r.Task(row.SourceTaskID)
}

const automationDeletedContentMessage = "种子及数据已删除，后续不再自动下载"

// BeginAutomationDeletion 在唯一 qB 删除请求发出前冻结同源组及内容位置。未尝试添加源种的任务直接完成删除。
func (r *AutomationRepository) BeginAutomationDeletion(id string, expected AutomationTask, downloaderKey, contentPath string, now time.Time) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		// 同一行也为预留、重试、自动发布及其停用串行化。手动删除可以在插件暂停时执行。
		if _, err := automationPluginEnabled(tx.Clauses(clause.Locking{Strength: "UPDATE"})); err != nil {
			return err
		}
		group, err := automationDeletionGroup(tx, expected.ID)
		if err != nil {
			return err
		}
		owner := group[0]
		if !sameAutomationDeletionOwner(owner, expected) || owner.Source == "" || owner.SourceID == "" ||
			(owner.DownloadAttempted && (downloaderKey == "" || contentPath == "" || owner.DownloaderID == "" || owner.SavePath == "" || owner.TorrentPath == "")) ||
			(!owner.DownloadAttempted && (downloaderKey != "" || contentPath != "" || owner.SourceComplete || owner.TorrentPath != "" || owner.SourceQBAddedOn != 0 ||
				owner.DownloadProgress != nil || !slices.Contains([]string{"reserved", "failed", "cancelled", AutomationStateWaitingTarget, AutomationStateSkippedMedia}, owner.State))) {
			return ErrAutomationDeleteUnsafe
		}
		requestIncluded := false
		ids := make([]string, 0, len(group))
		queueIDs := make([]int64, 0, len(group))
		for _, row := range group {
			requestIncluded = requestIncluded || row.ID == id
			if row.MonthlyCleanup != "" || !CanRequestAutomationDeletion(row.State, row.PublishAttempted, row.DuplicateCleanupAttempted) ||
				row.State == AutomationStateDeleting || row.LeaseUntil > now.UnixMilli() || row.PublishConfirmedAt != 0 ||
				row.TargetHash != "" || row.ResultURL != "" || row.BatchDuplicate ||
				(row.ID != owner.ID && (!owner.DownloadAttempted || row.DownloadAttempted ||
					row.RunID != owner.RunID || row.Month != owner.Month || row.Source != owner.Source || row.SourceID != owner.SourceID ||
					!strings.EqualFold(row.InfoHash, owner.InfoHash) || row.Size != owner.Size || row.DownloaderID != owner.DownloaderID ||
					row.SavePath != owner.SavePath || row.TorrentPath != owner.TorrentPath)) {
				return ErrAutomationDeleteUnsafe
			}
			ids = append(ids, row.ID)
			if row.QueueID != nil {
				queueIDs = append(queueIDs, *row.QueueID)
			}
		}
		if !requestIncluded || !owner.DownloadAttempted && len(queueIDs) > 0 {
			return ErrAutomationDeleteUnsafe
		}
		var sharedCount int64
		identity := tx.Model(&AutomationTask{}).Where("source = ? AND source_id = ?", owner.Source, owner.SourceID)
		if owner.InfoHash != "" {
			hash := strings.ToLower(owner.InfoHash)
			identity = tx.Model(&AutomationTask{}).Where("((source = ? AND source_id = ?) OR LOWER(info_hash) = ? OR LOWER(target_hash) = ?)",
				owner.Source, owner.SourceID, hash, hash)
		}
		if err := identity.Where("id NOT IN ?", ids).Where("state NOT IN ? OR download_attempted = ? OR publish_attempted = ? OR queue_id IS NOT NULL",
			[]string{"failed", "cancelled", AutomationStateDeleted}, true, true).Where("state <> ?", AutomationStateDeleted).Count(&sharedCount).Error; err != nil {
			return err
		}
		if sharedCount > 0 {
			return ErrAutomationDeleteUnsafe
		}
		if owner.DownloadAttempted {
			// 历史记录也可能引用这份原种文件。只允许同一组共享待删文件。
			var torrentRefs int64
			if err := tx.Model(&AutomationTask{}).Where("id NOT IN ? AND LOWER(torrent_path) = ?", ids, strings.ToLower(owner.TorrentPath)).
				Count(&torrentRefs).Error; err != nil {
				return err
			}
			if torrentRefs != 0 {
				return ErrAutomationDeleteUnsafe
			}
			if err := protectAutomationDeleteCatalog(tx, owner, contentPath); err != nil {
				return err
			}
		}
		if err := stopAutomationDeletionQueues(tx, queueIDs, now); err != nil {
			return err
		}
		state, message := AutomationStateDeleting, "等待确认下载器删除结果"
		if !owner.DownloadAttempted {
			state, message = AutomationStateDeleted, "任务已删除，后续不再自动下载"
			if owner.State != "cancelled" {
				if err := refundAutomationQuota(tx, owner.Month, owner.Size); err != nil {
					return err
				}
			}
		}
		result := tx.Model(&AutomationTask{}).Where("id IN ? AND lease_until <= ? AND publish_attempted = ?", ids, now.UnixMilli(), false).
			Updates(map[string]any{"state": state, "message": message, "source_delete_downloader": downloaderKey, "source_delete_accepted": false,
				"source_delete_content_path": contentPath, "lease_token": "", "lease_until": 0, "updated_at": now.UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(ids)) {
			return ErrAutomationFence
		}
		return nil
	})
}

// protectAutomationDeleteCatalog 检查已同步的其他下载器。只有保存目录的记录按目录范围核对，避免把不同的显示名称视为独立文件。
func protectAutomationDeleteCatalog(tx *gorm.DB, owner AutomationTask, contentPath string) error {
	var rows []struct{ Hash, SavePath string }
	if err := tx.Table("torrents").Select("hash", "save_path").
		Where("(downloader_id IS NULL OR downloader_id <> ?) AND (is_hidden = 0 OR is_hidden IS NULL OR COALESCE(hidden_reason, '') <> ?)",
			owner.DownloaderID, torrentHideReasonMissingSnapshot).
		Scan(&rows).Error; err != nil {
		return err
	}
	content := strings.ToLower(contentPath)
	for _, row := range rows {
		if strings.EqualFold(row.Hash, owner.InfoHash) {
			return ErrAutomationDeleteUnsafe
		}
		other := strings.ToLower(path.Clean(strings.ReplaceAll(strings.TrimSpace(row.SavePath), "\\", "/")))
		if strings.HasPrefix(other, "/") &&
			(other == content || strings.HasPrefix(other, content+"/") || strings.HasPrefix(content, strings.TrimRight(other, "/")+"/")) {
			return ErrAutomationDeleteUnsafe
		}
	}
	return nil
}

// MarkAutomationDeletionAccepted 只为本次 qB 删除文件请求保存成功回执，重启后区分未知请求与待回读。
func (r *AutomationRepository) MarkAutomationDeletionAccepted(ownerID, downloaderKey string) error {
	result := r.db.Model(&AutomationTask{}).
		Where("id = ? AND state = ? AND source_delete_downloader = ?", ownerID, AutomationStateDeleting, downloaderKey).
		UpdateColumn("source_delete_accepted", true)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}

// stopAutomationDeletionQueues 只停止仍未上传的原生队列，保留其原有历史回执。
func stopAutomationDeletionQueues(tx *gorm.DB, ids []int64, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	var rows []PublishQueueTask
	if err := tx.Select("id", "status", "attempt_count", "publish_trigger").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) != len(ids) {
		return ErrAutomationDeleteUnsafe
	}
	var queued []int64
	for _, row := range rows {
		if row.Trigger != "automation" || row.AttemptCount != 0 {
			return ErrAutomationDeleteUnsafe
		}
		switch row.Status {
		case PublishQueueStatusQueued:
			queued = append(queued, row.ID)
		case PublishQueueStatusFailed, PublishQueueStatusCancelled:
		default:
			return ErrAutomationDeleteUnsafe
		}
	}
	if len(queued) == 0 {
		return nil
	}
	stamp := now.Format(PublishQueueTimeLayout)
	result := tx.Model(&PublishQueueTask{}).Where("id IN ? AND status = ?", queued, PublishQueueStatusQueued).
		Updates(map[string]any{"status": PublishQueueStatusCancelled, "next_run_at": nil, "finished_at": stamp, "updated_at": stamp})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(queued)) {
		return ErrAutomationFence
	}
	return nil
}

// CompleteAutomationDeletion 在 qB 回执、载荷路径和原种文件删除均已核对后，完成全组并保留防重记录。
func (r *AutomationRepository) CompleteAutomationDeletion(expected AutomationTask, downloaderKey string, now time.Time) error {
	contentPath := expected.SourceDeleteContentPath
	if downloaderKey == "" || contentPath == "" {
		return ErrAutomationFence
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		group, err := automationDeletionGroup(tx, expected.ID)
		if err != nil {
			return err
		}
		owner := group[0]
		if owner.State == AutomationStateDeleted && owner.TorrentPath == "" {
			// 一次成功完成已清空原种路径。并发回读可能仍携带清空之前的值。
			expected.TorrentPath = ""
		}
		if !sameAutomationDeletionOwner(owner, expected) || owner.SourceDeleteDownloader != downloaderKey ||
			owner.SourceDeleteContentPath != contentPath || !owner.SourceDeleteAccepted {
			return ErrAutomationFence
		}
		if owner.State != AutomationStateDeleting && owner.State != AutomationStateDeleted {
			return ErrAutomationFence
		}
		ids := make([]string, 0, len(group))
		for _, row := range group {
			if row.State != owner.State || row.SourceDeleteDownloader != downloaderKey ||
				row.SourceDeleteContentPath != contentPath || row.TorrentPath != owner.TorrentPath {
				return ErrAutomationFence
			}
			ids = append(ids, row.ID)
		}
		if owner.State == AutomationStateDeleted {
			return nil
		}
		result := tx.Model(&AutomationTask{}).Where("id IN ? AND state = ?", ids, AutomationStateDeleting).
			Updates(map[string]any{"state": AutomationStateDeleted, "message": automationDeletedContentMessage, "torrent_path": "", "updated_at": now.UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(ids)) {
			return ErrAutomationFence
		}
		return nil
	})
}

// automationDeletionGroup 按源主任务锁定任务及所有子路由，拒绝未登记的源。
func automationDeletionGroup(tx *gorm.DB, ownerID string) ([]AutomationTask, error) {
	var owner AutomationTask
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&owner, "id = ?", ownerID).Error; err != nil {
		return nil, err
	}
	if owner.SourceTaskID != "" {
		return nil, ErrAutomationDeleteUnsafe
	}
	var children []AutomationTask
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("source_task_id = ?", owner.ID).Order("id").Find(&children).Error; err != nil {
		return nil, err
	}
	return append([]AutomationTask{owner}, children...), nil
}

// sameAutomationDeletionOwner 将前置的 qB 核验绑定到同一冻结源、保存位置及所有权证据。
func sameAutomationDeletionOwner(row, expected AutomationTask) bool {
	return row.ID == expected.ID && row.SourceTaskID == "" && row.Source == expected.Source && row.SourceID == expected.SourceID &&
		row.RunID == expected.RunID && row.Month == expected.Month && row.Size == expected.Size && row.DownloaderID == expected.DownloaderID &&
		row.QBIdentity == expected.QBIdentity && row.InfoHash == expected.InfoHash && row.Snapshot == expected.Snapshot && row.SavePath == expected.SavePath &&
		row.TorrentPath == expected.TorrentPath && row.SourceQBAddedOn == expected.SourceQBAddedOn && row.DownloadAttempted == expected.DownloadAttempted
}
