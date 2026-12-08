package assistant

import (
	"context"

	automationPolicy "github.com/pt-nexus/server/internal/service/processing/automation"
	"gorm.io/gorm"
)

// Project data sent to the model is limited to these counts and switches.
type projectSnapshot struct {
	CurrentPage         string             `json:"当前页面,omitempty"`
	Sites               int64              `json:"站点总数"`
	SitesWithCookie     int64              `json:"已填Cookie站点数"`
	Downloaders         int                `json:"下载器配置数"`
	EnabledDownloaders  int                `json:"启用下载器数"`
	VisibleTorrentRows  int64              `json:"可见下载器缓存记录数"`
	SeedRecords         int64              `json:"种子资料记录数"`
	AutomationPending   int64              `json:"未结案自动转种任务数"`
	AutomationReview    int64              `json:"待核对自动转种任务数"`
	AutomationSucceeded int64              `json:"已成功自动转种任务数"`
	AutomationFailed    int64              `json:"失败自动转种任务数"`
	AutomationRules     *automationSummary `json:"自动转种规则,omitempty"`
}

type automationSummary struct {
	Enabled      bool `json:"规则开启"`
	AutoPublish  bool `json:"自动发布开启"`
	Schedule     bool `json:"月度计划开启"`
	MonthlyLimit int  `json:"月度名额"`
}

func readProjectSnapshot(ctx context.Context, db *gorm.DB, downloaders func(bool) []map[string]any, automation func(context.Context) map[string]any) (projectSnapshot, error) {
	var snapshot projectSnapshot
	var siteCounts struct {
		Total      int64
		WithCookie int64
	}
	database := db.WithContext(ctx)
	if err := database.Table("sites").
		Select("COUNT(*) AS total, COALESCE(SUM(CASE WHEN TRIM(COALESCE(cookie, '')) <> '' THEN 1 ELSE 0 END), 0) AS with_cookie").
		Scan(&siteCounts).Error; err != nil {
		return projectSnapshot{}, err
	}
	snapshot.Sites, snapshot.SitesWithCookie = siteCounts.Total, siteCounts.WithCookie
	configured := downloaders(false)
	snapshot.Downloaders = len(configured)
	for _, downloader := range configured {
		if downloader["enabled"] == true {
			snapshot.EnabledDownloaders++
		}
	}
	if err := database.Table("torrents").Where("COALESCE(is_hidden, 0) = 0").Count(&snapshot.VisibleTorrentRows).Error; err != nil {
		return projectSnapshot{}, err
	}
	if err := database.Table("seed_parameters").Count(&snapshot.SeedRecords).Error; err != nil {
		return projectSnapshot{}, err
	}
	var counts []struct {
		State string
		Total int64
	}
	if err := database.Table("automation_tasks").Select("state, COUNT(*) AS total").Group("state").Scan(&counts).Error; err != nil {
		return projectSnapshot{}, err
	}
	for _, row := range counts {
		switch row.State {
		case "needs_review", "media_review":
			snapshot.AutomationReview += row.Total
		case "succeeded":
			snapshot.AutomationSucceeded = row.Total
		case "failed":
			snapshot.AutomationFailed = row.Total
		case "reserved", "downloading", "waiting_batch", "waiting_media", "waiting_target", "preparing", "ready", "queued_publish", "publishing", "published", "seeding", "reconciling", "duplicate_cleanup":
			snapshot.AutomationPending += row.Total
		}
	}
	if result := automation(ctx); result["success"] == true {
		if settings, ok := result["settings"].(automationPolicy.Settings); ok {
			snapshot.AutomationRules = &automationSummary{Enabled: settings.Enabled, AutoPublish: settings.AutoPublish, Schedule: settings.ScheduleEnabled, MonthlyLimit: settings.MonthlyLimit}
		}
	}
	return snapshot, ctx.Err()
}
