package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// ConfirmUnpublished 只结案管理员已核对的未知回执，后续名额由原月度计划统一处理。
func (s *AutomationService) ConfirmUnpublished(ctx context.Context, id string, updatedAt int64) (map[string]any, int) {
	err := s.repo.WithContext(ctx).ConfirmUnpublished(id, updatedAt, s.now())
	if errors.Is(err, repository.ErrAutomationFence) {
		return automationError(errors.New("任务已变化或已有目标站证据，请刷新后核对"), 409)
	}
	if err != nil {
		return automationError(errors.New("保存人工核对结果失败"), 500)
	}
	return map[string]any{"success": true, "message": "已确认未发布，原任务不会重传"}, 200
}

// presentAutomationTaskViews 为工作台任务添加已校验的源站详情地址。
// 站点配置按站点 ID 缓存；常见的冻结快照路径不会产生额外数据库读取。
func (s *AutomationService) presentAutomationTaskViews(ctx context.Context, rows []repository.AutomationTask) []automationTaskView {
	views := make([]automationTaskView, 0, len(rows))
	profileCache := map[string]*siteprofile.Profile{}
	for _, task := range rows {
		view := automationTaskView{AutomationTask: task, CanDelete: canDeleteAutomationTask(task, s.now())}
		var snapshot automationSnapshot
		if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil {
			snapshot = automationSnapshot{}
		}
		source, loaded := profileCache[task.Source]
		if snapshot.Source.ID != "" {
			source = s.automationReviewProfile(ctx, task.Source, snapshot.Source)
		} else if !loaded {
			source = s.automationReviewProfile(ctx, task.Source, snapshot.Source)
			profileCache[task.Source] = source
		}
		view.SourceDetailURL = automationReviewDetailURL(source, task.SourceID)
		views = append(views, view)
	}
	return views
}

// presentAutomationReviewTask 用已保存的证据生成核对入口，仅访问本地数据库。
func (s *AutomationService) presentAutomationReviewTask(ctx context.Context, row *repository.AutomationReviewTask) {
	row.CanDelete = repository.CanRequestAutomationDeletion(row.State, row.PublishAttempted, row.DuplicateCleanupAttempted) &&
		row.PublishConfirmedAt == 0 && row.TargetHash == "" && row.ResultURL == ""
	hash := strings.ToLower(strings.TrimSpace(row.SourceHash))
	row.ReviewKind = "result_unknown"
	switch {
	case row.State == repository.AutomationStateMediaReview:
		row.ReviewKind = repository.AutomationStateMediaReview
		if maintenanceTorrentHashPattern.MatchString(hash) {
			row.InfoHash = hash
		}
	case row.State == repository.AutomationStateWaitingMedia:
		row.ReviewKind = "screenshot_review"
	case row.State == repository.AutomationStateWaitingTarget:
		row.ReviewKind = "target_duplicate_check"
	case row.PublishAttempted && row.PublishConfirmedAt > 0:
		row.ReviewKind = "target_seeding_check"
		if targetHash := strings.ToLower(strings.TrimSpace(row.TargetHash)); maintenanceTorrentHashPattern.MatchString(targetHash) {
			row.InfoHash = targetHash
		}
	case row.PublishAttempted:
		row.ReviewKind = "target_publish_unknown"
	case row.DownloadAttempted:
		row.ReviewKind = "source_add_unknown"
		if maintenanceTorrentHashPattern.MatchString(hash) {
			row.InfoHash = hash
		}
	}

	var snapshot automationSnapshot
	if json.Unmarshal([]byte(row.Snapshot), &snapshot) != nil {
		snapshot = automationSnapshot{}
	}
	source := s.automationReviewProfile(ctx, row.Source, snapshot.Source)
	target := s.automationReviewProfile(ctx, row.Target, snapshot.Target)
	row.SourceDetailURL = automationReviewDetailURL(source, row.SourceID)
	// 只有已经保存的目标详情回执才能生成目标链接。
	result := strings.TrimSpace(row.ResultURL)
	row.ResultURL = ""
	if strings.ContainsAny(result, "/?") {
		row.ResultURL = automationReviewDetailURL(target, result)
	}
	if source == nil || !maintenanceTorrentIDPattern.MatchString(row.SourceID) || !maintenanceTorrentHashPattern.MatchString(hash) {
		return
	}
	site := source.NativeCode()
	if exists, err := s.repo.WithContext(ctx).HasReviewMaintenanceSeed(row.SourceID, site, hash); err == nil && exists {
		query := url.Values{"torrent_id": {row.SourceID}, "site_name": {site}}
		row.ReviewURL = "/seed-maintenance?" + query.Encode()
	}
}

// automationReviewProfile 优先使用任务冻结的站点声明。旧任务缺少声明时只按已登记的同一站点回退。
func (s *AutomationService) automationReviewProfile(ctx context.Context, site string, frozen siteprofile.Profile) *siteprofile.Profile {
	if site == "" {
		return nil
	}
	if frozen.ID != "" {
		if frozen.ID != site {
			return nil
		}
		return &frozen
	}
	if s.profiles == nil {
		return nil
	}
	profile, err := s.profiles.resolve(s.profiles.db(ctx), site)
	if err != nil || profile.ID != site {
		return nil
	}
	return profile
}

// automationReviewDetailURL 从声明的同站详情模板重建链接，保留确认的种子标识，不回显原回执地址。
func automationReviewDetailURL(profile *siteprofile.Profile, reference string) string {
	if profile == nil {
		return ""
	}
	origin, err := url.Parse(profile.BaseURL)
	if err != nil || (origin.Scheme != "https" && origin.Scheme != "http") ||
		!siteprofile.PublicHostname(origin.Hostname()) || origin.User != nil {
		return ""
	}
	p, err := acquireautomation.ProfileFrom(profile)
	if err != nil {
		return ""
	}
	id, err := acquireautomation.SourceRestrictionID(p, reference)
	if err != nil {
		return ""
	}
	detail, err := acquireautomation.Endpoint(p, p.Paths.Detail, id, "", "")
	if err != nil {
		return ""
	}
	// 校验声明生成的地址恰好含同一 ID，再移除展示所不需的查询项。
	if confirmed, err := acquireautomation.SourceRestrictionID(p, detail); err != nil || confirmed != id {
		return ""
	}
	safe := previewDetailURL(detail, id)
	if safe == "" {
		return ""
	}
	if _, err := acquireautomation.ValidateDetailURL(p, safe); err != nil {
		return ""
	}
	return safe
}
