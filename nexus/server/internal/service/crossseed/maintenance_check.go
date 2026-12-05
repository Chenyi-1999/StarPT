package crossseed

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/pt-nexus/server/internal/platform/logx"
	processingmedia "github.com/pt-nexus/server/internal/service/processing/media"
	processingrepair "github.com/pt-nexus/server/internal/service/processing/repair"
	"github.com/pt-nexus/server/internal/service/reversemapping"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxCheckItems = 100

// SeedCheckItem 用哈希、种子 ID 和站点定位一条已保存的种子资料。
type SeedCheckItem struct {
	Hash      string `json:"hash"`
	TorrentID string `json:"torrent_id"`
	SiteName  string `json:"site_name"`
}

type seedCheckResult struct {
	SeedCheckItem
	Passed bool     `json:"passed"`
	Issues []string `json:"issues"`
}

func (item SeedCheckItem) query(db *gorm.DB) *gorm.DB {
	return db.Table("seed_parameters").Where("hash = ? AND torrent_id = ? AND site_name = ?", item.Hash, item.TorrentID, item.SiteName)
}

// CheckData 核对当前资料与必填项，通过后保存资料的已检查标记。
func (s *CrossSeedService) CheckData(ctx context.Context, items []SeedCheckItem) (map[string]any, int) {
	if len(items) == 0 || len(items) > maxCheckItems {
		return map[string]any{"success": false, "error": "每次可检查 1 至 100 条种子资料"}, http.StatusBadRequest
	}
	for i, item := range items {
		item.Hash = strings.TrimSpace(item.Hash)
		item.TorrentID = strings.TrimSpace(item.TorrentID)
		item.SiteName = strings.TrimSpace(item.SiteName)
		if item.Hash == "" || len(item.Hash) > 64 || item.TorrentID == "" || item.SiteName == "" {
			return map[string]any{"success": false, "error": "检查需要完整的种子哈希、种子 ID 和站点"}, http.StatusBadRequest
		}
		items[i] = item
	}

	reverseMappings := reversemapping.Build(nil)
	seen := make(map[SeedCheckItem]struct{}, len(items))
	results := make([]seedCheckResult, 0, len(items))
	passed := 0
	err := s.repo.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			if _, exists := seen[item]; exists {
				continue
			}
			seen[item] = struct{}{}
			row := map[string]any{}
			err := item.query(tx).
				Select("title, type, medium, video_codec, audio_codec, resolution, team, source, tags, title_components, poster, screenshots, body, mediainfo, screenshot_review_status, is_reviewed").
				Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				results = append(results, seedCheckResult{SeedCheckItem: item, Issues: []string{"种子资料不存在或已变更"}})
				continue
			case err != nil:
				return err
			}

			issues := seedMetadataIssues(row, reverseMappings)
			ok := len(issues) == 0
			if ok {
				if !boolFromAny(row["is_reviewed"]) {
					if err := item.query(tx).Update("is_reviewed", true).Error; err != nil {
						return err
					}
				}
				passed++
			}
			results = append(results, seedCheckResult{SeedCheckItem: item, Passed: ok, Issues: issues})
		}
		return nil
	})
	if err != nil {
		logx.Warnf("种子维护", "资料检查事务未完成，记录数=%d", len(items))
		return map[string]any{"success": false, "error": "检查种子资料失败，请重试"}, http.StatusInternalServerError
	}
	return map[string]any{"success": true, "checked": len(results), "passed": passed, "failed": len(results) - passed, "items": results}, http.StatusOK
}

func seedMetadataIssues(row map[string]any, reverseMappings map[string]any) []string {
	issues := []string{}
	for _, field := range []struct{ key, label string }{
		{"title", "标题"}, {"poster", "海报"}, {"body", "简介"},
	} {
		switch strings.TrimSpace(toString(row[field.key], "")) {
		case "", "[]", "null":
			issues = append(issues, "缺少"+field.label)
		}
	}
	switch screenshots := strings.TrimSpace(toString(row["screenshots"], "")); screenshots {
	case "", "[]", "null":
		issues = append(issues, "缺少截图")
	default:
		if !hasUsableScreenshot(screenshots) {
			issues = append(issues, "截图地址无效")
		}
	}
	switch strings.ToLower(strings.TrimSpace(toString(row["screenshot_review_status"], ""))) {
	case "", "none", "confirmed":
	case "pending":
		issues = append(issues, "截图待确认")
	default:
		issues = append(issues, "截图审核状态未知")
	}
	switch report := strings.TrimSpace(toString(row["mediainfo"], "")); report {
	case "", "[]", "null":
		issues = append(issues, "缺少媒体信息")
	default:
		if !processingmedia.HasUsableMediaReport(report) {
			issues = append(issues, "媒体信息格式未识别")
		}
	}
	for _, field := range []struct{ key, label string }{
		{"type", "类型"}, {"medium", "媒介"}, {"video_codec", "视频编码"}, {"audio_codec", "音频编码"},
		{"resolution", "分辨率"}, {"team", "制作组"}, {"source", "来源"},
	} {
		value := strings.TrimSpace(toString(row[field.key], ""))
		if value != "" && (!isValidStandardValue(value) || !isStandardValueMapped(reverseMappings, field.key, value)) {
			issues = append(issues, field.label+"未识别")
		}
	}
	for _, tag := range parseStringArray(row["tags"]) {
		if hasRestrictedStandardTag([]string{tag}) {
			issues = append(issues, "含禁转、限转或分集标签")
			break
		}
		if !isValidStandardValue(tag) || !isStandardValueMapped(reverseMappings, "tags", tag) {
			issues = append(issues, "含未识别标签")
			break
		}
	}
	if hasUnrecognizedValue(parseAnyArray(row["title_components"])) {
		issues = append(issues, "标题含未识别信息")
	}
	return issues
}

// hasUsableScreenshot 检查已保存的图片地址格式，全程不请求图床。
func hasUsableScreenshot(screenshots string) bool {
	for _, raw := range processingrepair.ExtractImageURLsFromText(screenshots) {
		image, err := url.Parse(raw)
		if err == nil && (image.Scheme == "https" || image.Scheme == "http") && image.Hostname() != "" && image.User == nil {
			return true
		}
	}
	return false
}
