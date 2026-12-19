package repository

import (
	"reflect"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	MonthlyArchived = "archived"
	MonthlyChecking = "checking"
	MonthlyUnknown  = "unknown"
	MonthlySkipped  = "skipped"
)

// AutomationMonthlyPolicy 独立保存管理员的月末清理授权，不参与转种规则、机器 API 或历史路由快照。
type AutomationMonthlyPolicy struct {
	ID             uint     `json:"-" gorm:"primaryKey"`
	Enabled        bool     `json:"enabled"`
	MinSeedDays    int      `json:"min_seed_days"`
	StartMonth     string   `json:"start_month" gorm:"size:7"`
	ProtectedSites []string `json:"protected_sites" gorm:"serializer:json;type:text"`
	UpdatedAt      int64    `json:"updated_at" gorm:"autoUpdateTime:false"`
}

// AutomationMonthlyRecord 每个源组只记最近结果。发送前持久化不确定状态，重启后绝不重发。
type AutomationMonthlyRecord struct {
	ID            string `json:"id" gorm:"primaryKey;size:100"`
	Month         string `json:"month" gorm:"size:7"`
	Title         string `json:"title"`
	State         string `json:"state" gorm:"size:16"`
	Message       string `json:"message"`
	DownloaderKey string `json:"-" gorm:"size:64"`
	UpdatedAt     int64  `json:"updated_at" gorm:"autoUpdateTime:false"`
}

func (r *AutomationRepository) initMonthlyPolicy() error {
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&AutomationMonthlyPolicy{ID: 1, MinSeedDays: 30, ProtectedSites: []string{}}).Error
}

// MonthlyPolicy 返回持久化授权，配置缺失时不可执行清理。
func (r *AutomationRepository) MonthlyPolicy() (AutomationMonthlyPolicy, error) {
	var p AutomationMonthlyPolicy
	err := r.db.First(&p, 1).Error
	return p, err
}

// SaveMonthlyPolicy 以页面读取版本为准更新，避免旧页面重开已关闭的删除开关。
func (r *AutomationRepository) SaveMonthlyPolicy(p AutomationMonthlyPolicy, expected int64) error {
	result := r.db.Model(&AutomationMonthlyPolicy{}).Where("id = 1 AND updated_at = ?", expected).
		Select("enabled", "min_seed_days", "protected_sites", "start_month", "updated_at").Updates(&p)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrAutomationFence
	}
	return nil
}

// MonthlyRecords 列出待核对、跳过及已归档的源资源，不返回下载器凭据或冻结配置。
func (r *AutomationRepository) MonthlyRecords() ([]AutomationMonthlyRecord, error) {
	rows := []AutomationMonthlyRecord{}
	err := r.db.Order("updated_at DESC, id").Find(&rows).Error
	return rows, err
}

// MonthlyCandidates 按最近核查时间选取到期源组。跳过组隔天重查，回执未知的组不再发送。
func (r *AutomationRepository) MonthlyCandidates(p AutomationMonthlyPolicy, now time.Time) ([]string, error) {
	var ids []string
	month := automationShanghaiMonth(now)
	err := r.db.Table("automation_tasks AS t").
		Joins("LEFT JOIN automation_monthly_records AS c ON c.id=t.id").
		Where("COALESCE(t.source_task_id,'')='' AND t.month < ? AND t.state NOT IN ?", month, []string{AutomationStateDeleted, AutomationStateDeleting}).
		Where("(c.state = ? AND c.updated_at <= ?) OR (COALESCE(t.monthly_cleanup,'') = '' AND (c.id IS NULL OR (c.state = ? AND (c.updated_at <= ? OR c.updated_at < ?))) AND (t.month >= ? OR EXISTS (SELECT 1 FROM automation_tasks x WHERE (x.id=t.id OR x.source_task_id=t.id) AND x.publish_month >= ?)))",
			MonthlyChecking, now.Add(-time.Minute).UnixMilli(), MonthlySkipped, now.Add(-24*time.Hour).UnixMilli(), p.UpdatedAt, p.StartMonth, p.StartMonth).
		Order("COALESCE(c.updated_at,0),t.id").Limit(16).Pluck("t.id", &ids).Error
	return ids, err
}

// MonthlyGroup 按源任务在同一事务中读取完整的冻结路径、回执与目标任务。
func (r *AutomationRepository) MonthlyGroup(ownerID string) ([]AutomationTask, error) {
	var group []AutomationTask
	err := r.db.Transaction(func(tx *gorm.DB) error {
		var err error
		group, err = automationDeletionGroup(tx, ownerID)
		return err
	})
	return group, err
}

// SkipMonthlyGroup 保存本轮跳过原因。并发检查不能覆盖删除已发出或已归档的记录。
func (r *AutomationRepository) SkipMonthlyGroup(owner AutomationTask, month, reason string, now time.Time) error {
	row := AutomationMonthlyRecord{ID: owner.ID, Month: month, Title: owner.Title, State: MonthlySkipped, Message: reason, UpdatedAt: now.UnixMilli()}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		return tx.Model(&row).Where("state = ? AND updated_at < ?", MonthlySkipped, row.UpdatedAt).
			Updates(map[string]any{"month": month, "message": reason, "updated_at": row.UpdatedAt}).Error
	})
}

// BeginMonthlyGroup 在 qB 请求前重新核验授权、任务租约、同组身份、发布队列及其他下载器目录。
// 只冻结本组，不改原任务状态、成功凭证及下载预留。回执不明时保留冻结，禁止再次发送。
func (r *AutomationRepository) BeginMonthlyGroup(p AutomationMonthlyPolicy, expected []AutomationTask, month, key string, paths []string, now time.Time) error {
	if len(expected) == 0 || key == "" || len(paths) == 0 || month < p.StartMonth || month >= automationShanghaiMonth(now) {
		return ErrAutomationFence
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAutomationPlugin(tx); err != nil {
			return err
		}
		var current AutomationMonthlyPolicy
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, 1).Error; err != nil {
			return err
		}
		if !current.Enabled || !reflect.DeepEqual(current, p) {
			return ErrAutomationFence
		}
		owner := expected[0]
		group, err := automationDeletionGroup(tx, owner.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(group, expected) {
			return ErrAutomationFence
		}
		ids := make([]string, 0, len(group))
		hashes := []string{strings.ToLower(owner.InfoHash)}
		for _, t := range group {
			if t.MonthlyCleanup != "" || t.LeaseUntil > now.UnixMilli() || !slices.Contains([]string{"succeeded", "failed", "cancelled", AutomationStateAlreadyExists, AutomationStateSkippedMedia}, t.State) ||
				t.Source != owner.Source || t.SourceID != owner.SourceID || t.DownloaderID != owner.DownloaderID || t.RunID != owner.RunID || t.SavePath != owner.SavePath || t.InfoHash != owner.InfoHash || t.Size != owner.Size || t.TorrentPath != owner.TorrentPath {
				return ErrAutomationFence
			}
			if t.QueueID != nil {
				var queue PublishQueueTask
				if err := tx.Select("id", "status", "publish_trigger", "group_id", "torrent_id", "downloader_id").Clauses(clause.Locking{Strength: "UPDATE"}).Take(&queue, "id = ?", *t.QueueID).Error; err != nil {
					return err
				}
				if queue.GroupID != t.RunID || queue.TorrentID != t.SourceID || queue.DownloaderID != t.DownloaderID ||
					queue.Trigger != "automation" || !slices.Contains([]string{PublishQueueStatusSuccess, PublishQueueStatusFailed, PublishQueueStatusCancelled, PublishQueueStatusExists}, queue.Status) ||
					(queue.Status == PublishQueueStatusSuccess) != (t.State == "succeeded") {
					return ErrAutomationFence
				}
			} else if t.State == "succeeded" || t.PublishAttempted {
				return ErrAutomationFence
			}
			ids = append(ids, t.ID)
			if t.TargetHash != "" {
				hashes = append(hashes, strings.ToLower(t.TargetHash))
			}
		}
		var other int64
		if err := tx.Model(&AutomationTask{}).Where("id NOT IN ? AND (LOWER(info_hash) IN ? OR LOWER(target_hash) IN ?)", ids, hashes, hashes).
			Where("state <> ? AND COALESCE(monthly_cleanup,'') <> ?", AutomationStateDeleted, MonthlyArchived).Count(&other).Error; err != nil {
			return err
		}
		if other > 0 {
			return ErrAutomationDeleteUnsafe
		}
		// 其他下载器只有目录快照，挂载别名无法由目录字符串排除。
		if err := tx.Table("torrents").Where("(downloader_id IS NULL OR downloader_id <> ?) AND (is_hidden = 0 OR is_hidden IS NULL OR COALESCE(hidden_reason, '') <> ?)", owner.DownloaderID, torrentHideReasonMissingSnapshot).Count(&other).Error; err != nil {
			return err
		}
		if other > 0 || slices.Contains(paths, "") {
			return ErrAutomationDeleteUnsafe
		}
		rec := AutomationMonthlyRecord{ID: owner.ID, Month: month, Title: owner.Title, State: MonthlyUnknown, Message: "清理请求尚未确认，请核对下载器，系统不会重复发送", DownloaderKey: key, UpdatedAt: now.UnixMilli()}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&rec).Error; err != nil {
			return err
		}
		return markMonthlyGroup(tx, owner.ID, len(group), "", MonthlyUnknown)
	})
}

func markMonthlyGroup(tx *gorm.DB, id string, count int, from, to string) error {
	res := tx.Model(&AutomationTask{}).Where("(id = ? OR source_task_id = ?) AND COALESCE(monthly_cleanup,'') = ?", id, id, from).UpdateColumn("monthly_cleanup", to)
	if res.Error != nil {
		return res.Error
	}
	if count == 0 || res.RowsAffected != int64(count) {
		return ErrAutomationFence
	}
	return nil
}

// ConfirmMonthlyGroup 只允许明确接收删除请求后回读，在全部哈希都已消失后才从任务列表归档。
func (r *AutomationRepository) ConfirmMonthlyGroup(id, key string, count int, removed bool, now time.Time) error {
	from, to, msg := MonthlyUnknown, MonthlyChecking, "下载器已接收，等待核对整组移除结果"
	if removed {
		from, to, msg = MonthlyChecking, MonthlyArchived, "源种和目标种已移除，独占数据清理请求已获确认"
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&AutomationMonthlyRecord{}).Where("id = ? AND state = ? AND downloader_key = ?", id, from, key).
			Updates(map[string]any{"state": to, "message": msg, "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrAutomationFence
		}
		return markMonthlyGroup(tx, id, count, from, to)
	})
}

// TouchMonthlyReadback 将已复查的记录移至队尾，避免长期待核对项阻塞其他组。
func (r *AutomationRepository) TouchMonthlyReadback(id string, now time.Time) error {
	return r.db.Model(&AutomationMonthlyRecord{}).Where("id = ? AND state = ?", id, MonthlyChecking).UpdateColumn("updated_at", now.UnixMilli()).Error
}

// MonthlyReceipt 读取已被接受的请求，核对重启后仍指向原下载器。
func (r *AutomationRepository) MonthlyReceipt(id string) (AutomationMonthlyRecord, error) {
	var row AutomationMonthlyRecord
	err := r.db.Take(&row, "id = ? AND state = ?", id, MonthlyChecking).Error
	return row, err
}
