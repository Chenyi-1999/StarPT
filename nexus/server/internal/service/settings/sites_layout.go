package settings

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	homeLayoutKey   = "home_layout"
	sitesLayoutKey  = "sites_layout"
	automationPanel = "automation"
)

var homeLayoutPanelOrder = []string{"tasks", "speed", "traffic", "downloaders", automationPanel}

var sitesLayoutPanelOrder = []string{
	"summary",
	"site-chart",
	"group-chart",
	"site-stats",
	"group-stats",
	"local-scan",
}

// DashboardLayoutSettings 保存页面列数、模块顺序和隐藏的模块。
type DashboardLayoutSettings struct {
	Columns int                   `json:"columns"`
	Order   []string              `json:"order"`
	Hidden  []string              `json:"hidden"`
	Cards   []DashboardCardLayout `json:"cards,omitempty"`
}

// DashboardCardLayout 保存一个插件卡片实例及其独立的显示设置。
type DashboardCardLayout struct {
	ID       string         `json:"id"`
	PluginID string         `json:"plugin_id"`
	CardID   string         `json:"card_id"`
	Width    string         `json:"width"`
	Filters  map[string]any `json:"filters"`
}

var dashboardCardSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

const maxDashboardCards = 40

// GetHomeLayoutSettings 读取首页布局，缺失时使用默认的两列布局和模块顺序。
func (s *SettingsService) GetHomeLayoutSettings() DashboardLayoutSettings {
	return s.getDashboardLayout(homeLayoutKey, homeLayoutPanelOrder)
}

// SaveHomeLayoutSettings 保存首页布局，返回校验或写入错误。
func (s *SettingsService) SaveHomeLayoutSettings(settings DashboardLayoutSettings) error {
	return s.saveDashboardLayout(homeLayoutKey, homeLayoutPanelOrder, settings)
}

// GetSitesLayoutSettings 读取做种检索布局，缺失时使用默认的两列布局和模块顺序。
func (s *SettingsService) GetSitesLayoutSettings() DashboardLayoutSettings {
	return s.getDashboardLayout(sitesLayoutKey, sitesLayoutPanelOrder)
}

// SaveSitesLayoutSettings 保存做种检索布局，旧版请求未传隐藏模块时保留现有值。
func (s *SettingsService) SaveSitesLayoutSettings(settings DashboardLayoutSettings) error {
	return s.saveDashboardLayout(sitesLayoutKey, sitesLayoutPanelOrder, settings)
}

func (s *SettingsService) getDashboardLayout(key string, panels []string) DashboardLayoutSettings {
	layout := nestedMap(s.cfg.Get(), "ui_settings", key)
	settings := DashboardLayoutSettings{
		Columns: 2,
		Order:   dashboardPanelIDs(layout["order"]),
		Hidden:  dashboardPanelIDs(layout["hidden"]),
	}
	if key == homeLayoutKey {
		settings.Cards = readDashboardCards(layout["cards"])
		var dynamicIDs []string
		for _, card := range settings.Cards {
			dynamicIDs = append(dynamicIDs, card.ID)
		}
		panels = append(slices.Clone(panels), dynamicIDs...)
	}
	if key == homeLayoutKey && !slices.Contains(settings.Order, automationPanel) {
		settings.Hidden = append(settings.Hidden, automationPanel)
	}
	if layout["columns"] == float64(1) {
		settings.Columns = 1
	}
	return normalizeDashboardLayout(settings, panels)
}

func (s *SettingsService) saveDashboardLayout(key string, panels []string, settings DashboardLayoutSettings) error {
	if settings.Columns != 1 && settings.Columns != 2 {
		return errors.New("列数必须为 1 或 2")
	}
	if key == homeLayoutKey && settings.Cards != nil {
		cards, err := normalizeDashboardCards(settings.Cards)
		if err != nil {
			return err
		}
		settings.Cards = cards
	}

	return s.cfg.UpdateUISettings(func(uiSettings map[string]any) {
		layout := ensureMap(uiSettings, key)
		priorHidden := dashboardPanelIDs(layout["hidden"])
		priorOrder := dashboardPanelIDs(layout["order"])
		if settings.Hidden == nil {
			settings.Hidden = priorHidden
		}
		if key == homeLayoutKey && settings.Cards == nil {
			settings.Cards = readDashboardCards(layout["cards"])
			if len(settings.Cards) == 0 {
				settings.Cards = []DashboardCardLayout{defaultAutomationCard()}
			}
			// Older clients do not know plugin cards. Keep their ordering and visibility.
			settings.Order = preserveDashboardCardOrder(settings.Order, priorOrder)
			for _, id := range priorOrder {
				if strings.HasPrefix(id, "pc-") && !slices.Contains(settings.Order, id) {
					settings.Order = append(settings.Order, id)
				}
			}
			for _, id := range priorHidden {
				if strings.HasPrefix(id, "pc-") && !slices.Contains(settings.Hidden, id) {
					settings.Hidden = append(settings.Hidden, id)
				}
			}
		}
		if key == homeLayoutKey && !slices.Contains(settings.Order, automationPanel) &&
			(!slices.Contains(dashboardPanelIDs(layout["order"]), automationPanel) || slices.Contains(priorHidden, automationPanel)) {
			settings.Hidden = append(settings.Hidden, automationPanel)
		}
		var dynamicIDs []string
		if key == homeLayoutKey {
			for _, card := range settings.Cards {
				dynamicIDs = append(dynamicIDs, card.ID)
			}
		}
		settings = normalizeDashboardLayout(settings, append(slices.Clone(panels), dynamicIDs...))
		layout["columns"] = settings.Columns
		layout["order"] = settings.Order
		layout["hidden"] = settings.Hidden
		if key == homeLayoutKey {
			cards := make([]any, 0, len(settings.Cards))
			for _, card := range settings.Cards {
				cards = append(cards, map[string]any{
					"id": card.ID, "plugin_id": card.PluginID, "card_id": card.CardID,
					"width": card.Width, "filters": card.Filters,
				})
			}
			layout["cards"] = cards
		}
	})
}

func defaultAutomationCard() DashboardCardLayout {
	return DashboardCardLayout{
		ID: automationPanel, PluginID: automationPanel, CardID: "overview", Width: "normal",
		Filters: map[string]any{},
	}
}

func preserveDashboardCardOrder(requested, previous []string) []string {
	result := slices.Clone(requested)
	for index, id := range previous {
		if !strings.HasPrefix(id, "pc-") || slices.Contains(result, id) {
			continue
		}
		insertAt := len(result)
		foundAnchor := false
		for previousIndex := index - 1; previousIndex >= 0; previousIndex-- {
			if anchor := slices.Index(result, previous[previousIndex]); anchor >= 0 {
				insertAt = anchor + 1
				foundAnchor = true
				break
			}
		}
		if !foundAnchor {
			for nextIndex := index + 1; nextIndex < len(previous); nextIndex++ {
				if anchor := slices.Index(result, previous[nextIndex]); anchor >= 0 {
					insertAt = anchor
					break
				}
			}
		}
		result = append(result, "")
		copy(result[insertAt+1:], result[insertAt:])
		result[insertAt] = id
	}
	return result
}

func normalizeDashboardCards(cards []DashboardCardLayout) ([]DashboardCardLayout, error) {
	if !slices.ContainsFunc(cards, func(card DashboardCardLayout) bool { return card.ID == automationPanel }) {
		cards = append(cards, defaultAutomationCard())
	}
	if len(cards) > maxDashboardCards {
		return nil, fmt.Errorf("首页卡片最多为 %d 张", maxDashboardCards)
	}
	result := make([]DashboardCardLayout, 0, len(cards))
	seen := make(map[string]struct{}, len(cards))
	for _, card := range cards {
		if card.ID == automationPanel {
			if card.PluginID != automationPanel || card.CardID != "overview" {
				return nil, errors.New("自动转种卡片标识无效")
			}
		} else if !strings.HasPrefix(card.ID, "pc-") || !dashboardCardSlug.MatchString(strings.TrimPrefix(card.ID, "pc-")) {
			return nil, errors.New("首页插件卡片 ID 无效")
		}
		if !dashboardCardSlug.MatchString(card.PluginID) || !dashboardCardSlug.MatchString(card.CardID) {
			return nil, errors.New("首页插件或卡片标识无效")
		}
		if _, exists := seen[card.ID]; exists {
			return nil, errors.New("首页卡片 ID 不能重复")
		}
		seen[card.ID] = struct{}{}
		if card.Width != "normal" && card.Width != "wide" {
			return nil, errors.New("首页卡片宽度无效")
		}
		filters, err := normalizeDashboardCardFilters(card.Filters)
		if err != nil {
			return nil, err
		}
		card.Filters = filters
		result = append(result, card)
	}
	return result, nil
}

func normalizeDashboardCardFilters(filters map[string]any) (map[string]any, error) {
	result := make(map[string]any)
	for key, value := range filters {
		switch key {
		case "rings":
			values, ok := normalizeDashboardChoices(value, []string{"downloading", "publishing", "review"}, 0)
			if !ok {
				return nil, errors.New("首页卡片状态筛选无效")
			}
			result[key] = values
		case "tjupt_sections":
			values, ok := normalizeDashboardChoices(value, []string{"managed", "capacity", "pending", "recent"}, 1)
			if !ok {
				return nil, errors.New("北洋园卡片的显示内容无效，请至少选择一项")
			}
			result[key] = values
		case "downloader_id", "category", "tag", "tracker", "status", "dimension":
			text, ok := value.(string)
			if !ok || len(text) > 160 || strings.ContainsAny(text, "\r\n\x00") {
				return nil, fmt.Errorf("首页卡片 %s 筛选无效", key)
			}
			if key == "dimension" && !slices.Contains([]string{"category", "tag", "tracker", "status", "path"}, text) {
				return nil, errors.New("首页卡片统计维度无效")
			}
			result[key] = text
		default:
			// Do not persist unrecognized values supplied by an older or newer client.
		}
	}
	return result, nil
}

// normalizeDashboardChoices 校验多选项的数量与白名单，按输入顺序去重。
func normalizeDashboardChoices(value any, allowed []string, minChoices int) ([]string, bool) {
	var input []string
	switch raw := value.(type) {
	case []string:
		input = raw
	case []any:
		if len(raw) > len(allowed) {
			return nil, false
		}
		input = make([]string, len(raw))
		for i, item := range raw {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			input[i] = text
		}
	default:
		return nil, false
	}
	if len(input) < minChoices || len(input) > len(allowed) {
		return nil, false
	}
	result := make([]string, 0, len(input))
	for _, item := range input {
		if !slices.Contains(allowed, item) {
			return nil, false
		}
		if !slices.Contains(result, item) {
			result = append(result, item)
		}
	}
	return result, true
}

func readDashboardCards(raw any) []DashboardCardLayout {
	items, ok := raw.([]any)
	if !ok {
		return []DashboardCardLayout{defaultAutomationCard()}
	}
	cards := make([]DashboardCardLayout, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		card := DashboardCardLayout{}
		card.ID, _ = entry["id"].(string)
		card.PluginID, _ = entry["plugin_id"].(string)
		card.CardID, _ = entry["card_id"].(string)
		card.Width, _ = entry["width"].(string)
		card.Filters, _ = entry["filters"].(map[string]any)
		cards = append(cards, card)
	}
	normalized, err := normalizeDashboardCards(cards)
	if err != nil {
		return []DashboardCardLayout{defaultAutomationCard()}
	}
	return normalized
}

func normalizeDashboardLayout(settings DashboardLayoutSettings, panels []string) DashboardLayoutSettings {
	settings.Order = normalizeDashboardPanelIDs(settings.Order, panels)
	for _, panelID := range panels {
		if !slices.Contains(settings.Order, panelID) {
			settings.Order = append(settings.Order, panelID)
		}
	}
	settings.Hidden = normalizeDashboardPanelIDs(settings.Hidden, panels)
	return settings
}

func normalizeDashboardPanelIDs(ids, panels []string) []string {
	result := make([]string, 0, len(panels))
	for _, id := range ids {
		if slices.Contains(panels, id) && !slices.Contains(result, id) {
			result = append(result, id)
		}
	}
	return result
}

func dashboardPanelIDs(raw any) []string {
	items := toSlice(raw)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if id, ok := item.(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
}
