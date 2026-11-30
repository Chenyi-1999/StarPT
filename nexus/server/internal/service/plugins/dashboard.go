package plugins

import (
	"errors"
	"slices"
)

const (
	// DashboardSourceAutomation 使用内置自动转种的只读概览。
	DashboardSourceAutomation = "automation.overview"
	// DashboardSourceInventory 使用下载器统计已有的只读快照。
	DashboardSourceInventory = "downloader.inventory"
	// DashboardSourceTjuptFeed 使用北洋园投种台账的只读概览。
	DashboardSourceTjuptFeed = "tjupt.feed.overview"
	// DashboardSourceMetrics 使用宿主提供的固定统计指标。
	DashboardSourceMetrics = "plugin.metrics"
	// DashboardTargetPlugin 打开注册卡片的插件页面。
	DashboardTargetPlugin = "plugin"
)

// DashboardCard 声明一张工作台卡片的稳定身份、外观和受限只读数据源。
type DashboardCard struct {
	ID          string            `json:"id"`
	Version     int               `json:"version"`
	Title       string            `json:"title"`
	Source      string            `json:"source"`
	Width       string            `json:"width"`
	Target      string            `json:"target"`
	Filters     []string          `json:"filters"`
	Description string            `json:"description,omitempty"`
	Metrics     []DashboardMetric `json:"metrics,omitempty"`
}

// DashboardMetric 为宿主指标配置显示名称和可选单位。
type DashboardMetric struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Unit  string `json:"unit,omitempty"`
}

// DashboardFilters 返回数据源允许声明的实例筛选项。
func DashboardFilters(source string) []string {
	switch source {
	case DashboardSourceAutomation:
		return []string{"rings"}
	case DashboardSourceInventory:
		return []string{"downloader_id", "category", "tag", "tracker", "status"}
	case DashboardSourceTjuptFeed:
		return []string{"tjupt_sections"}
	default:
		return []string{}
	}
}

// normalizeDashboardCards 验证安装包声明，并补齐版本、宽度及访问设置的默认值。
func normalizeDashboardCards(cards []DashboardCard, allowInventory bool) error {
	const maxCards, maxMetrics, maxVersion = 8, 8, 65535
	if len(cards) > maxCards {
		return errors.New("每个插件最多可以声明 8 张工作台卡片")
	}
	seen := make(map[string]bool, len(cards))
	for i := range cards {
		card := &cards[i]
		if card.Version == 0 {
			card.Version = 1
		}
		if card.Width == "" {
			card.Width = "normal"
		}
		if !pluginID.MatchString(card.ID) || seen[card.ID] || !validText(card.Title, 64, true) ||
			!validText(card.Description, 220, false) || card.Version < 1 || card.Version > maxVersion ||
			(card.Width != "normal" && card.Width != "wide") {
			return errors.New("工作台卡片的 ID、版本、标题、描述或宽度无效")
		}
		seen[card.ID] = true
		switch card.Source {
		case DashboardSourceInventory:
			if !allowInventory || len(card.Metrics) != 0 {
				return errors.New("此插件不能使用下载器统计数据源")
			}
		case DashboardSourceMetrics:
			if len(card.Metrics) == 0 || len(card.Metrics) > maxMetrics {
				return errors.New("指标卡片需要声明 1 至 8 个指标")
			}
			keys := make(map[string]bool, len(card.Metrics))
			for _, metric := range card.Metrics {
				if !KnownMetric(metric.Key) || keys[metric.Key] ||
					!validText(metric.Label, 64, true) || !validText(metric.Unit, 16, false) {
					return errors.New("工作台卡片的指标、名称或单位无效")
				}
				keys[metric.Key] = true
			}
		default:
			return errors.New("工作台卡片声明了不受支持的数据源")
		}
		if err := normalizeDashboardAccess(card); err != nil {
			return err
		}
	}
	return nil
}

// normalizeDashboardAccess 验证入口类型和筛选白名单，保留明确声明的空筛选。
func normalizeDashboardAccess(card *DashboardCard) error {
	switch card.Target {
	case "":
		card.Target = DashboardTargetPlugin
	case DashboardTargetPlugin, "task-history", "sites", "downloaders":
	default:
		return errors.New("工作台卡片的详情入口类型无效")
	}
	allowed := DashboardFilters(card.Source)
	if card.Filters == nil {
		card.Filters = allowed
		return nil
	}
	if len(card.Filters) > len(allowed) {
		return errors.New("工作台卡片的筛选设置无效")
	}
	seen := make(map[string]bool, len(card.Filters))
	for _, filter := range card.Filters {
		if !slices.Contains(allowed, filter) || seen[filter] {
			return errors.New("工作台卡片的筛选设置无效")
		}
		seen[filter] = true
	}
	return nil
}

// cloneDashboardCards 确保对外返回的卡片、指标及筛选项不共用底层切片。
func cloneDashboardCards(cards []DashboardCard) []DashboardCard {
	result := slices.Clone(cards)
	for i := range result {
		result[i].Metrics = slices.Clone(result[i].Metrics)
		result[i].Filters = slices.Clone(result[i].Filters)
	}
	return result
}
