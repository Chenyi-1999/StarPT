package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/pt-nexus/server/internal/service/plugins"
)

type dashboardPlugin struct {
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Version        string                  `json:"version"`
	Enabled        bool                    `json:"enabled"`
	DashboardCards []plugins.DashboardCard `json:"dashboard_cards"`
}

// dashboard 从已加载插件的索引返回卡片声明和宿主统计，不扫描目录或执行插件操作。
func (h *pluginHandler) dashboard(c *gin.Context) {
	ctx := c.Request.Context()
	legacy := h.catalog.List()
	installed := h.packages.List()
	packageIDs := make(map[string]bool, len(installed.Items))
	for _, item := range installed.Items {
		packageIDs[item.ID] = true
	}

	items := make([]dashboardPlugin, 0, len(legacy.Items)+len(installed.Items))
	var metricKeys []string
	appendPlugin := func(id, name, version string, enabled bool, cards []plugins.DashboardCard) {
		if len(cards) == 0 {
			return
		}
		items = append(items, dashboardPlugin{
			ID: id, Name: name, Version: version, Enabled: enabled, DashboardCards: cards,
		})
		if enabled {
			for _, card := range cards {
				for _, metric := range card.Metrics {
					metricKeys = append(metricKeys, metric.Key)
				}
			}
		}
	}
	for _, item := range legacy.Items {
		if item.ID == plugins.TjuptFeedPluginID || packageIDs[item.ID] {
			continue
		}
		enabled := true
		if item.ID == automationPluginID {
			active, err := h.automation.PluginEnabled(ctx)
			enabled = err == nil && active
		}
		appendPlugin(item.ID, item.Name, item.Version, enabled, item.DashboardCards)
	}
	for _, item := range installed.Items {
		appendPlugin(item.ID, item.Name, item.Version, item.Enabled, item.DashboardCards)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "metrics": plugins.CountsForKeys(ctx, h.db, metricKeys)})
}
