package plugins

import (
	"context"
	"database/sql"

	"gorm.io/gorm"
)

// Counts 读取已加载旧版清单请求的宿主指标。
func Counts(ctx context.Context, db *gorm.DB, snapshot Snapshot) map[string]*int64 {
	if db == nil {
		return map[string]*int64{}
	}
	var keys []string
	for _, manifest := range snapshot.Items {
		for _, b := range manifest.Blocks {
			if b.Kind == "metric" {
				keys = append(keys, b.Metric)
			}
		}
	}
	return CountsForKeys(ctx, db, keys)
}

// CountsForKeys 每个宿主指标最多查询一次，读取失败保留空值。
func CountsForKeys(ctx context.Context, db *gorm.DB, keys []string) map[string]*int64 {
	values := make(map[string]*int64)
	for _, key := range keys {
		query := metricQuery(key)
		if query == "" {
			continue
		}
		if _, visited := values[key]; visited {
			continue
		}
		values[key] = nil
		if db != nil {
			var count sql.NullInt64
			if err := db.WithContext(ctx).Raw(query).Row().Scan(&count); err == nil && count.Valid {
				values[key] = &count.Int64
			}
		}
	}
	return values
}

// KnownMetric 判断声明中的指标是否由宿主提供。
func KnownMetric(key string) bool {
	return metricQuery(key) != ""
}

// metricQuery 从固定查询表解析数据源，清单内容不进入 SQL。
func metricQuery(key string) string {
	switch key {
	case "visible_torrents":
		return "SELECT count(*) FROM torrents WHERE is_hidden IS NULL OR is_hidden = 0"
	case "transfer_drafts":
		return "SELECT count(*) FROM seed_parameters"
	case "configured_sites":
		return "SELECT count(*) FROM sites"
	default:
		return ""
	}
}
