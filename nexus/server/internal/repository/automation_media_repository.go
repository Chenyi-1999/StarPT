package repository

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InsertAutomationSeed 在自动任务租约内保存首份原生草稿；同主键的既有草稿保持原状。
func (r *MigrateRepository) InsertAutomationSeed(task AutomationTask, site string, record map[string]any, now time.Time) error {
	if record["hash"] != task.InfoHash || record["torrent_id"] != task.SourceID || record["site_name"] != site {
		return ErrAutomationFence
	}
	return r.withAutomationMediaTask(task, now, func(tx *gorm.DB) error {
		return tx.Table("seed_parameters").Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "hash"}, {Name: "torrent_id"}, {Name: "site_name"}},
			DoNothing: true,
		}).Create(record).Error
	})
}

// AutomationMediaUpdate 定义客户端回填的单项资料及其读取时的原始字段。
type AutomationMediaUpdate struct {
	Tags, PreviousValue, PreviousStatus string
	Screenshots, MediaInfo              *string
	Description                         *PreparedMediaDescription
}

// UpdateAutomationSeedMedia 只在同一任务租约、载荷和字段仍有效时写入媒体；并发人工编辑保持原样。
func (r *MigrateRepository) UpdateAutomationSeedMedia(task AutomationTask, site string, input AutomationMediaUpdate, now time.Time) error {
	return r.withAutomationMediaTask(task, now, func(tx *gorm.DB) error {
		row := tx.Table("seed_parameters").
			Where("hash = ? AND torrent_id = ? AND site_name = ?", task.InfoHash, task.SourceID, site).
			Where("COALESCE(tags, '') = ?", input.Tags)
		values := map[string]any{"updated_at": now.Format("2006-01-02 15:04:05")}
		switch {
		case input.Screenshots != nil && input.MediaInfo == nil:
			row = row.Where("COALESCE(screenshots, '') = ? AND screenshot_review_status = ?", input.PreviousValue, input.PreviousStatus)
			values["screenshots"] = *input.Screenshots
		case input.MediaInfo != nil && input.Screenshots == nil:
			row = row.Where("COALESCE(mediainfo, '') = ? AND COALESCE(mediainfo_status, '') = ?", input.PreviousValue, input.PreviousStatus)
			if input.Description != nil {
				row = row.Where("COALESCE(statement, '') = ? AND COALESCE(body, '') = ?", input.Description.Statement, input.Description.Body)
			}
			values["mediainfo"], values["mediainfo_status"], values["bdinfo_error"] = *input.MediaInfo, "completed", ""
		default:
			return ErrAutomationFence
		}
		result := row.Updates(values)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrAutomationFence
		}
		return nil
	})
}

// withAutomationMediaTask 只允许仍持有租约的原任务或已核实的同源目标写草稿。
func (r *MigrateRepository) withAutomationMediaTask(task AutomationTask, now time.Time, work func(*gorm.DB) error) error {
	if task.LeaseToken == "" || (task.State != "preparing" && task.State != AutomationStateWaitingMedia) {
		return ErrAutomationFence
	}
	return r.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAutomationPlugin(tx); err != nil {
			return err
		}
		var current AutomationTask
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND lease_token = ? AND lease_until > ? AND state = ? AND publish_attempted = ? AND queue_id IS NULL",
				task.ID, task.LeaseToken, now.UnixMilli(), task.State, false).
			Where("(download_attempted = ? OR COALESCE(source_task_id, '') <> '')", true).
			Take(&current).Error; err != nil {
			return err
		}
		if current.InfoHash != task.InfoHash || current.SourceID != task.SourceID || current.Source != task.Source ||
			current.DownloaderID != task.DownloaderID || current.SavePath != task.SavePath || current.SourceTaskID != task.SourceTaskID {
			return ErrAutomationFence
		}
		if current.SourceTaskID != "" {
			if err := verifyAutomationSharedMediaSource(tx, current); err != nil {
				return err
			}
		}
		return work(tx)
	})
}

// verifyAutomationSharedMediaSource 核对同批源任务已完成下载，且目标仍指向同一载荷和下载位置。
func verifyAutomationSharedMediaSource(tx *gorm.DB, child AutomationTask) error {
	var owner AutomationTask
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND COALESCE(source_task_id, '') = '' AND source_complete = ? AND download_attempted = ?",
			child.SourceTaskID, true, true).
		Take(&owner).Error
	if err != nil {
		return err
	}
	if owner.ID == child.ID || owner.Target == child.Target || owner.RunID != child.RunID || owner.Month != child.Month ||
		owner.SourceID != child.SourceID || owner.Source != child.Source || owner.InfoHash != child.InfoHash || owner.Size != child.Size ||
		owner.DownloaderID != child.DownloaderID || owner.SavePath != child.SavePath || owner.TorrentPath == "" || owner.TorrentPath != child.TorrentPath {
		return ErrAutomationFence
	}
	return nil
}
