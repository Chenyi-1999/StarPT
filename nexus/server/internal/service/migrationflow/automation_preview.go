package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"

	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// 网页快照明确列出显示字段，不保存站点声明、种子字节、下载路径或执行配置。
type automationPreviewSnapshot struct {
	Candidates   []automationPreviewCandidate `json:"candidates"`
	Settings     automationPreviewSettings    `json:"settings"`
	SourceDigest string                       `json:"source_digest,omitempty"`
	TargetDigest string                       `json:"target_digest,omitempty"`
}

type automationPreviewCandidate struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	DetailURL            string   `json:"detail_url,omitempty"`
	SourceCategory       string   `json:"source_category,omitempty"`
	Size                 int64    `json:"size"`
	Seeders              int      `json:"seeders"`
	Leechers             int      `json:"leechers"`
	Official             bool     `json:"official"`
	Episode              bool     `json:"episode"`
	PreviouslyDownloaded bool     `json:"previously_downloaded"`
	DuplicateKnown       bool     `json:"duplicate_known"`
	Duplicate            bool     `json:"duplicate"`
	Eligible             bool     `json:"eligible"`
	Reasons              []string `json:"reasons"`

	Targets []policy.TargetCheck `json:"targets,omitempty"`
}

type automationPreviewSettings struct {
	SourceSite   string  `json:"source_site"`
	TargetSite   string  `json:"target_site"`
	MinSizeGiB   float64 `json:"min_size_gib"`
	MaxSizeGiB   float64 `json:"max_size_gib"`
	MinSeeders   int     `json:"min_seeders"`
	MinLeechers  int     `json:"min_leechers"`
	MonthlyLimit int     `json:"monthly_limit"`
	DownloaderID string  `json:"downloader_id"`

	TargetSites []string `json:"target_sites,omitempty"`
}

// Preview 为机器接口读取并筛选候选，不保存网页快照或改变执行状态。
func (s *AutomationService) Preview(ctx context.Context, body map[string]any) (map[string]any, int) {
	task := s.migrate.observeTask("candidate_preview", "获取预览候选", automationPluginRoute)
	defer task.finish(false, "预览未完成", "")
	v, err, status := s.previewSettings(ctx, body)
	if err != nil {
		return automationError(err, status)
	}
	rows, snapshot, err := s.scanPreview(ctx, v, task)
	if err != nil {
		if ctx.Err() != nil {
			task.finish(false, "预览已中断", "")
		}
		return automationError(err, 400)
	}
	task.finish(true, "预览完成", candidateResultProgress(rows))
	return map[string]any{"success": true, "candidates": rows, "settings": v, "source_digest": snapshot.Source.Digest, "target_digest": snapshot.targetDigest()}, 200
}

// decodeWebPreview 兼容旧版展示理由，并拒绝未核对分类的可选候选。
func decodeWebPreview(row *repository.AutomationPreviewRecord) (map[string]any, error) {
	if row == nil {
		return nil, nil
	}
	var snapshot automationPreviewSnapshot
	if err := json.Unmarshal([]byte(row.JSON), &snapshot); err != nil ||
		snapshot.Candidates == nil || row.PreviewedAt <= 0 {
		return nil, errors.New("已有候选预览格式无效")
	}
	for i := range snapshot.Candidates {
		candidate := &snapshot.Candidates[i]
		if reason := policy.FilmTVRejection(candidate.SourceCategory); reason != "" && candidate.Eligible {
			candidate.Eligible = false
			candidate.Reasons = append(candidate.Reasons, reason+"，请重新获取候选")
			for j := range candidate.Targets {
				candidate.Targets[j].Eligible = false
			}
			continue
		}
		if snapshot.Settings.SourceSite == "zmpt" {
			cleanLegacyZmptListingExclusion(candidate)
		}
	}
	preview := map[string]any{
		"candidates": snapshot.Candidates, "settings": snapshot.Settings, "previewed_at": row.PreviewedAt,
	}
	if snapshot.SourceDigest != "" {
		preview["source_digest"] = snapshot.SourceDigest
	}
	if snapshot.TargetDigest != "" {
		preview["target_digest"] = snapshot.TargetDigest
	}
	return preview, nil
}

// cleanLegacyZmptListingExclusion 移除旧扫描在列表提前排除时生成的未检查提示，只处理解码后的副本。
func cleanLegacyZmptListingExclusion(candidate *automationPreviewCandidate) {
	if candidate.Eligible || candidate.Size != 0 || candidate.SourceCategory != "" || candidate.Leechers != -1 ||
		candidate.DuplicateKnown || candidate.Duplicate {
		return
	}
	reasons, excluded := legacyZmptListingReasons(candidate.Reasons)
	if !excluded {
		return
	}
	candidate.Reasons = reasons
	for i := range candidate.Targets {
		target := &candidate.Targets[i]
		if !target.Eligible && !target.Pending && !target.Duplicate {
			target.Reasons, _ = legacyZmptListingReasons(target.Reasons)
		}
	}
}

// legacyZmptListingReasons 在保留明确排除证据的前提下，移除未实际执行的分类和禁转检查提示。
func legacyZmptListingReasons(reasons []string) ([]string, bool) {
	if !slices.ContainsFunc(reasons, func(reason string) bool {
		switch reason {
		case "未确认源站官种", "源站禁止或限制转载", "源站标记为分集", "源种子已下载或正在下载":
			return true
		default:
			return false
		}
	}) {
		return reasons, false
	}
	return slices.DeleteFunc(reasons, func(reason string) bool {
		return reason == policy.FilmTVRejection("") || reason == "禁转检查未知"
	}), true
}

// previewSettings 在接受任务前合并和校验请求配置，只读取已保存设置。
func (s *AutomationService) previewSettings(ctx context.Context, body map[string]any) (policy.Settings, error, int) {
	v, err := s.settings(s.repo.WithContext(ctx))
	if err != nil {
		return v, errors.New("配置读取失败"), 500
	}
	if patch, ok := body["settings"].(map[string]any); ok {
		v, err = policy.MergeSettings(v, patch)
	} else if len(body) > 0 {
		v, err = policy.MergeSettings(v, body)
	}
	if err != nil {
		return v, err, 400
	}
	return v, nil, 200
}

// scanPreview 解析站点并执行仅供展示的扫描，沿用下载前核对规则。
func (s *AutomationService) scanPreview(ctx context.Context, v policy.Settings, task taskObservation) ([]policy.Candidate, automationSnapshot, error) {
	snapshot, err := s.resolveAutomationTargets(ctx, v)
	if err != nil {
		return nil, snapshot, err
	}
	rows, err := s.scanAutomationTargets(ctx, snapshot, task, nil)
	return rows, snapshot, err
}

func buildWebPreviewSnapshot(rows []policy.Candidate, route automationSnapshot) automationPreviewSnapshot {
	settings := route.Settings
	snapshot := automationPreviewSnapshot{
		Candidates:   make([]automationPreviewCandidate, 0, len(rows)),
		SourceDigest: route.Source.Digest,
		TargetDigest: route.targetDigest(),
		Settings: automationPreviewSettings{
			SourceSite: settings.SourceSite, TargetSite: settings.TargetSite, TargetSites: settings.TargetSites,
			MinSizeGiB: settings.MinSizeGiB, MaxSizeGiB: settings.MaxSizeGiB,
			MinSeeders: settings.MinSeeders, MinLeechers: settings.MinLeechers,
			MonthlyLimit: settings.MonthlyLimit, DownloaderID: settings.DownloaderID,
		},
	}
	for _, row := range rows {
		snapshot.Candidates = append(snapshot.Candidates, automationPreviewCandidate{
			ID: row.ID, Title: row.Title, DetailURL: previewDetailURL(row.DetailURL, row.ID), SourceCategory: row.SourceCategory,
			Size: row.Size, Seeders: row.Seeders, Leechers: row.Leechers, Official: row.Official,
			Episode: row.Episode, PreviouslyDownloaded: row.PreviouslyDownloaded,
			DuplicateKnown: row.DuplicateKnown, Duplicate: row.Duplicate, Eligible: row.Eligible, Reasons: row.Reasons, Targets: row.Targets,
		})
	}
	return snapshot
}

// previewDetailURL 保存由扫描器生成的同源详情链接，只保留与候选一致的标识参数。
func previewDetailURL(raw, id string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return ""
	}
	safe := url.Values{}
	for _, key := range []string{"id", "torrent_id"} {
		if values := query[key]; len(values) == 1 && values[0] == id {
			safe.Set(key, id)
		}
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = safe.Encode(), "", "", false
	return u.String()
}
