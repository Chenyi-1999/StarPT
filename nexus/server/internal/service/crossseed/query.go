package crossseed

import (
	"fmt"
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	processingshared "github.com/pt-nexus/server/internal/service/processing/shared"
	"github.com/pt-nexus/server/internal/service/reversemapping"
	"gorm.io/gorm"
)

var inactiveTorrentStates = []string{"未做种", "已暂停", "已停止", "错误", "等待", "队列"}

func stateRankExpr(alias string) string {
	quoted := make([]string, 0, len(inactiveTorrentStates))
	for _, value := range inactiveTorrentStates {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		quoted = append(quoted, fmt.Sprintf("'%s'", strings.ReplaceAll(trimmed, "'", "''")))
	}
	statesSQL := strings.Join(quoted, ", ")
	return fmt.Sprintf("CASE WHEN %s.state NOT IN (%s) THEN 0 ELSE 1 END", alias, statesSQL)
}

func normalizeReviewStatus(reviewStatus string) string {
	normalized := strings.ToLower(strings.TrimSpace(reviewStatus))
	switch normalized {
	case "reviewed", "unreviewed", "error":
		return normalized
	default:
		return ""
	}
}

func buildReviewStatusCondition(dbType string, reviewStatus string) (string, []any) {
	return "", nil
}

func buildCurrentTorrentsSubquery() string {
	return fmt.Sprintf(`
		SELECT hash, name, size, save_path, downloader_id, state, last_seen
		FROM (
			SELECT LOWER(TRIM(t.hash)) AS hash, t.name, t.size, t.save_path, t.downloader_id, t.state, t.last_seen,
			       ROW_NUMBER() OVER (
			           PARTITION BY LOWER(TRIM(t.hash))
			           ORDER BY %s, CASE WHEN t.last_seen IS NULL THEN 1 ELSE 0 END, t.last_seen DESC, t.downloader_id ASC
			       ) AS row_position
			FROM torrents t
			WHERE (t.is_hidden = 0 OR t.is_hidden IS NULL)
		) ranked WHERE row_position = 1
	`, stateRankExpr("t"))
}

func (s *CrossSeedService) UniquePaths(videoOnly bool) (map[string]any, error) {
	query := `
		SELECT DISTINCT t.save_path
		FROM torrents t
		WHERE (t.is_hidden = 0 OR t.is_hidden IS NULL)
		  AND t.save_path IS NOT NULL AND t.save_path != ''
	`
	if videoOnly {
		query += " AND EXISTS (SELECT 1 FROM seed_parameters sp WHERE sp.hash = t.hash AND " + buildVideoTypeCondition("sp.type") + ")"
	}
	query += " ORDER BY t.save_path"
	paths, err := s.repo.RawStrings(query, "save_path")
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "unique_paths": paths}, nil
}

func (s *CrossSeedService) QueryData(params CrossSeedQueryParams) (map[string]any, error) {
	if params.Page < 1 {
		params.Page = 1
	}
	if params.PageSize <= 0 {
		params.PageSize = 20
	}
	if params.PageSize > 100 {
		params.PageSize = 100
	}

	offset := (params.Page - 1) * params.PageSize
	dbType := s.repo.DBType()
	currentTorrentsSubquery := buildCurrentTorrentsSubquery()
	hasPublishQueueTable := s.repo.DB() != nil && s.repo.DB().Migrator().HasTable("publish_queue_tasks")
	hasPublishLogTable := s.repo.DB() != nil && s.repo.DB().Migrator().HasTable("publish_logs")

	fromClause := fmt.Sprintf(`
		FROM seed_parameters sp
		LEFT JOIN (%s) ct ON LOWER(TRIM(sp.hash)) = ct.hash
	`, currentTorrentsSubquery)

	whereConditions := make([]string, 0)
	args := make([]any, 0)
	presenceStatus := "CASE WHEN ct.hash IS NOT NULL THEN 'recorded' ELSE 'missing' END"
	presenceChecked := "0"
	if s.presenceConfig != nil {
		fromClause += ` LEFT JOIN cross_seed_presence cp ON cp.hash = LOWER(TRIM(sp.hash)) AND cp.scope = ? AND cp.checked_at >= ?`
		args = append(args, downloaderPresenceScope(s.presenceConfig()), presenceMinimumTime())
		presenceStatus = "CASE WHEN ct.hash IS NOT NULL THEN 'recorded' ELSE COALESCE(cp.status, 'missing') END"
		presenceChecked = "CASE WHEN ct.hash IS NOT NULL THEN 0 ELSE COALESCE(cp.checked_at, 0) END"
	}
	switch params.SeedingStatus {
	case "recorded", "present", "missing", "unknown", "pending_delete":
		whereConditions = append(whereConditions, "("+presenceStatus+") = ?")
		args = append(args, params.SeedingStatus)
	}

	if params.VideoOnly {
		whereConditions = append(whereConditions, buildVideoTypeCondition("sp.type"))
	}

	search := strings.TrimSpace(params.Search)
	if search != "" {
		if strings.EqualFold(dbType, "postgresql") {
			whereConditions = append(whereConditions, "(sp.title ILIKE ? OR sp.torrent_id ILIKE ? OR sp.subtitle ILIKE ?)")
		} else {
			whereConditions = append(whereConditions, "(sp.title LIKE ? OR sp.torrent_id LIKE ? OR sp.subtitle LIKE ?)")
		}
		args = append(args, "%"+search+"%", "%"+search+"%", "%"+search+"%")
	}

	if len(params.PathFilters) > 0 {
		placeholders := make([]string, 0, len(params.PathFilters))
		for _, value := range params.PathFilters {
			trimmed := strings.TrimSpace(value)
			if trimmed == "" {
				continue
			}
			placeholders = append(placeholders, "?")
			args = append(args, trimmed)
		}
		if len(placeholders) > 0 {
			whereConditions = append(whereConditions, "ct.save_path IN ("+strings.Join(placeholders, ", ")+")")
		}
	}

	switch strings.TrimSpace(params.IsDeleted) {
	case "1":
		whereConditions = append(whereConditions, "ct.hash IS NULL")
	case "0":
		whereConditions = append(whereConditions, "ct.hash IS NOT NULL")
	}

	normalizedReviewStatus := normalizeReviewStatus(params.ReviewStatus)
	if normalizedReviewStatus == "" {
		if reviewCondition, reviewArgs := buildReviewStatusCondition(dbType, params.ReviewStatus); reviewCondition != "" {
			whereConditions = append(whereConditions, reviewCondition)
			args = append(args, reviewArgs...)
		}
	}
	filterInMemory := normalizedReviewStatus != "" || params.HideRestrictedTags || params.HideEpisodeTags
	if excludedTarget := strings.TrimSpace(params.ExcludeTargetSites); excludedTarget != "" {
		targetAliases, err := s.repo.ResolveSiteAliases(excludedTarget)
		if err != nil {
			return nil, fmt.Errorf("resolve target site aliases failed: %w", err)
		}
		if len(targetAliases) == 0 {
			targetAliases = []string{excludedTarget}
		}

		spNicknameCondition := buildAliasMatchCondition(dbType, "sp.nickname", targetAliases)
		spSiteCondition := buildAliasMatchCondition(dbType, "sp.site_name", targetAliases)
		txSiteCondition := buildAliasMatchCondition(dbType, "tx.sites", targetAliases)
		aliasArgs := aliasMatchArgs(dbType, targetAliases)

		conditionParts := []string{
			fmt.Sprintf(`ct.hash IS NOT NULL AND NOT EXISTS (
					SELECT 1
					FROM torrents tx
					WHERE (tx.is_hidden = 0 OR tx.is_hidden IS NULL)
					  AND %s
					  AND (tx.hash = ct.hash OR (tx.name = ct.name AND tx.size = ct.size))
				)`, txSiteCondition),
		}
		args = append(args, aliasArgs...)

		if hasPublishQueueTable {
			queueSiteCondition := buildAliasMatchCondition(dbType, "pqt.target_site", targetAliases)
			conditionParts = append(conditionParts, fmt.Sprintf(`NOT EXISTS (
				SELECT 1
				FROM publish_queue_tasks pqt
				WHERE pqt.torrent_id = sp.torrent_id
				  AND %s
				  AND pqt.status IN (?, ?, ?)
			)`, queueSiteCondition))
			args = append(args, aliasArgs...)
			args = append(args, repository.PublishQueueStatusQueued, repository.PublishQueueStatusRunning, repository.PublishQueueStatusSuccess)
		}

		if hasPublishLogTable {
			logSiteCondition := buildAliasMatchCondition(dbType, "pl.target_site", targetAliases)
			conditionParts = append(conditionParts, fmt.Sprintf(`NOT EXISTS (
				SELECT 1
				FROM publish_logs pl
				WHERE pl.torrent_id = sp.torrent_id
				  AND %s
				  AND pl.status = ?
			)`, logSiteCondition))
			args = append(args, aliasArgs...)
			args = append(args, "success")
		}

		conditionParts = append(conditionParts, fmt.Sprintf("NOT (%s OR %s)", spNicknameCondition, spSiteCondition))
		args = append(args, aliasArgs...)
		args = append(args, aliasArgs...)

		whereConditions = append(whereConditions, strings.Join(conditionParts, " AND "))
	}

	whereClause := ""
	if len(whereConditions) > 0 {
		whereClause = "WHERE " + strings.Join(whereConditions, " AND ")
	}

	type countRow struct {
		Total int64 `gorm:"column:total"`
	}
	var count countRow
	if !filterInMemory {
		countQuery := fmt.Sprintf("SELECT COUNT(*) AS total %s %s", fromClause, whereClause)
		if err := s.repo.DB().Raw(countQuery, args...).Scan(&count).Error; err != nil {
			return nil, err
		}
	}

	isDeletedExpr := "CASE WHEN ct.hash IS NULL THEN 1 ELSE 0 END AS is_deleted"
	if strings.EqualFold(dbType, "postgresql") {
		isDeletedExpr = "CASE WHEN ct.hash IS NULL THEN true ELSE false END AS is_deleted"
	}

	requiredFields := []string{"poster", "screenshots", "body", "mediainfo"}
	missingChecks := make([]string, 0, len(requiredFields))
	for _, field := range requiredFields {
		missingChecks = append(missingChecks, fmt.Sprintf("CASE WHEN TRIM(COALESCE(sp.%s, '')) IN ('', '[]', 'null') THEN 1 ELSE 0 END AS missing_%s", field, field))
	}
	dataQuery := fmt.Sprintf(`
			SELECT sp.hash, sp.torrent_id, sp.site_name, sp.nickname,
			       COALESCE(ct.save_path, '') AS save_path,
			       ct.downloader_id AS downloader_id,
			       sp.title, sp.subtitle, sp.type, sp.medium, sp.video_codec,
			       sp.audio_codec, sp.resolution, sp.team, sp.source, sp.tags,
			       sp.title_components, sp.screenshot_review_status,
			       %s,
			       %s,
			       %s AS seeding_status,
			       %s AS seeding_checked_at,
			       sp.is_reviewed, sp.updated_at
			%s
			%s
			ORDER BY sp.created_at DESC
		`, strings.Join(missingChecks, ", "), isDeletedExpr, presenceStatus, presenceChecked, fromClause, whereClause)

	dataArgs := args
	if !filterInMemory {
		dataQuery += "\n\t\t\tLIMIT ? OFFSET ?"
		dataArgs = make([]any, 0, len(args)+2)
		dataArgs = append(dataArgs, args...)
		dataArgs = append(dataArgs, params.PageSize, offset)
	}

	pageData, err := s.repo.RawMaps(dataQuery, dataArgs...)
	if err != nil {
		return nil, err
	}

	reverseMappings := reversemapping.Build(nil)
	for _, item := range pageData {
		normalizeQueryRow(item, reverseMappings)
		missing := make([]string, 0, len(requiredFields))
		for _, field := range requiredFields {
			key := "missing_" + field
			if processingshared.ToBool(item[key]) {
				missing = append(missing, field)
			}
			delete(item, key)
		}
		item["missing_required_fields"] = missing
	}

	if filterInMemory {
		filteredData := make([]map[string]any, 0, len(pageData))
		for _, item := range pageData {
			if !matchesTagVisibility(item, params.HideRestrictedTags, params.HideEpisodeTags) {
				continue
			}
			if normalizedReviewStatus != "" && !matchesReviewStatusWithTaggedReview(item, normalizedReviewStatus, params.IncludeTaggedReviewed, reverseMappings) {
				continue
			}
			filteredData = append(filteredData, item)
		}
		count.Total = int64(len(filteredData))
		pageData = paginateMaps(filteredData, offset, params.PageSize)
	}

	targetSites, err := s.repo.RawStrings("SELECT nickname FROM sites WHERE migration IN (2, 3) ORDER BY nickname", "nickname")
	if err != nil {
		targetSites = []string{}
	}
	result := map[string]any{
		"success":          true,
		"data":             pageData,
		"count":            len(pageData),
		"total":            int(count.Total),
		"page":             params.Page,
		"page_size":        params.PageSize,
		"reverse_mappings": reverseMappings,
		"target_sites":     targetSites,
	}

	if params.IncludeUniquePaths {
		uniquePaths, err := s.UniquePaths(params.VideoOnly)
		if err == nil {
			if values, ok := uniquePaths["unique_paths"]; ok {
				result["unique_paths"] = values
			}
		}
	}

	return result, nil
}

// DeleteCrossSeedData 删除指定的 STARPT 资料记录，按实际删除行数返回。
func (s *CrossSeedService) DeleteCrossSeedData(payload map[string]any) (map[string]any, int) {
	rawItems := []any{payload}
	if raw, ok := payload["items"]; ok {
		items, ok := raw.([]any)
		if !ok || len(items) == 0 {
			return map[string]any{"success": false, "error": "items 必须是非空数组"}, 400
		}
		rawItems = items
	}

	items := make([]SeedCheckItem, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			return map[string]any{"success": false, "error": "删除项格式错误"}, 400
		}
		key := SeedCheckItem{
			TorrentID: strings.TrimSpace(toString(item["torrent_id"], "")),
			SiteName:  strings.TrimSpace(toString(item["site_name"], "")),
		}
		if key.TorrentID == "" || key.SiteName == "" {
			return map[string]any{"success": false, "error": "删除需要种子 ID 和站点"}, 400
		}
		if rawHash, supplied := item["hash"]; supplied {
			hash, ok := rawHash.(string)
			key.Hash = strings.TrimSpace(hash)
			if !ok || key.Hash == "" || len(key.Hash) > 64 {
				return map[string]any{"success": false, "error": "种子哈希格式错误"}, 400
			}
		}
		items = append(items, key)
	}

	var deletedCount int64
	err := s.repo.DB().Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			record := item.query(tx)
			if item.Hash == "" {
				// 旧客户端以站点和种子 ID 识别资料。
				record = tx.Table("seed_parameters").Where("torrent_id = ? AND site_name = ?", item.TorrentID, item.SiteName)
			}
			result := record.Delete(&map[string]any{})
			if result.Error != nil {
				return result.Error
			}
			deletedCount += result.RowsAffected
		}
		return nil
	})
	if err != nil {
		return map[string]any{"success": false, "error": "删除种子资料失败，请重试"}, 500
	}
	return map[string]any{"success": true, "message": fmt.Sprintf("成功删除 %d 条资料", deletedCount), "deleted_count": deletedCount}, 200
}

func buildVideoTypeCondition(field string) string {
	return fmt.Sprintf("%s IN ('category.movie', 'category.tv_series', 'category.animation', 'category.documentaries', 'category.tv_shows')", field)
}

func buildAliasMatchCondition(dbType string, field string, aliases []string) string {
	if len(aliases) == 0 {
		return "1 = 0"
	}

	placeholders := make([]string, 0, len(aliases))
	for range aliases {
		placeholders = append(placeholders, "?")
	}

	if strings.EqualFold(dbType, "mysql") {
		return fmt.Sprintf("%s IN (%s)", field, strings.Join(placeholders, ", "))
	}
	return fmt.Sprintf("LOWER(COALESCE(%s, '')) IN (%s)", field, strings.Join(placeholders, ", "))
}

func aliasMatchArgs(dbType string, aliases []string) []any {
	result := make([]any, 0, len(aliases))
	for _, alias := range aliases {
		value := strings.TrimSpace(alias)
		if strings.EqualFold(dbType, "mysql") {
			result = append(result, value)
			continue
		}
		result = append(result, strings.ToLower(value))
	}
	return result
}
