package repository

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	automationPrePublishStates = []string{"reserved", "downloading", "preparing", AutomationStateWaitingMedia, AutomationStateWaitingTarget, AutomationStateWaitingBatch, "ready", "queued_publish"}
	automationUncertainStates  = []string{"publishing", "needs_review", "reconciling", "seeding", "succeeded"}
)

const automationPublishMonthExpr = "COALESCE(NULLIF(publish_month, ''), month)"

// 只有自动发布队列的成功回执能证明站点接受了发布。核对目标种子也能进入做种状态。
const automationSuccessfulQueueExpr = `EXISTS (SELECT 1 FROM publish_queue_tasks AS publish_evidence
	WHERE publish_evidence.id = automation_tasks.queue_id
	AND publish_evidence.publish_trigger = 'automation' AND publish_evidence.status = '` + PublishQueueStatusSuccess + `')`
const automationSuccessExpr = "(" + automationSuccessfulQueueExpr + " AND state <> ?)"
const automationGroupExpr = "COALESCE(NULLIF(source_task_id, ''), id)"

func automationTaskGroup(task AutomationTask) string {
	if task.SourceTaskID != "" {
		return task.SourceTaskID
	}
	return task.ID
}

// automationConfirmTime 保存最早的确认时间，避免后续做种核对覆盖发布回执。
func automationConfirmTime(now time.Time) clause.Expr {
	return gorm.Expr("COALESCE(NULLIF(publish_confirmed_at, 0), ?)", now.UnixMilli())
}

// automationShanghaiMonth 以统一的上海月份记账，不依赖宿主机时区。
func automationShanghaiMonth(now time.Time) string {
	return now.In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01")
}

// lockAutomationQuotaMonth 串行化该月的新下载预留与发布尝试跨月占位。
func lockAutomationQuotaMonth(tx *gorm.DB, month string) error {
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&AutomationQuota{Month: month}).Error; err != nil {
		return err
	}
	return tx.Model(&AutomationQuota{}).Where("month = ?", month).
		UpdateColumn("count", gorm.Expr("count")).Error
}

// automationPublishSlots 统计当月已发布和无法排除成功的尝试，历史记录沿用原登记月。
func automationPublishSlots(db *gorm.DB, month string) *gorm.DB {
	return db.Model(&AutomationTask{}).Where(automationPublishMonthExpr+" = ?", month).
		Where("("+automationSuccessExpr+" OR (publish_attempted = ? AND state IN ?))", AutomationStateAlreadyExists, true, automationUncertainStates)
}

// automationMonthUsage 在一个数据库快照里读取已发种与保守占位，排除已确认未发布的失败和重复。
func automationMonthUsage(db *gorm.DB, month string) (published, pending int64, err error) {
	var counts struct{ Published, Pending int64 }
	err = db.Table("(?) AS source_usage", automationMonthGroups(db, month)).
		Select("COALESCE(SUM(published), 0) AS published, COALESCE(SUM(CASE WHEN published = 0 THEN pending ELSE 0 END), 0) AS pending").
		Scan(&counts).Error
	return counts.Published, counts.Pending, err
}

func automationMonthGroups(db *gorm.DB, month string) *gorm.DB {
	return db.Model(&AutomationTask{}).Select(`
		`+automationGroupExpr+` AS source_group,
		MAX(CASE WHEN `+automationPublishMonthExpr+` = ? AND `+automationSuccessExpr+` THEN 1 ELSE 0 END) AS published,
		MAX(CASE WHEN
			(month = ? AND state IN ?)
			OR (`+automationPublishMonthExpr+` = ? AND publish_attempted = ? AND state IN ?)
		THEN 1 ELSE 0 END) AS pending`,
		month, AutomationStateAlreadyExists, month, automationPrePublishStates, month, true, automationUncertainStates).
		Where("month = ? OR publish_month = ?", month, month).Group(automationGroupExpr)
}

func automationGroupUsesMonth(db *gorm.DB, month, group string) (bool, error) {
	var n int64
	err := db.Table("(?) AS source_usage", automationMonthGroups(db, month)).
		Where("source_group = ? AND (published > 0 OR pending > 0)", group).Count(&n).Error
	return n > 0, err
}
