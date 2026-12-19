package handler

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/pt-nexus/server/internal/service/migrationflow"
)

// AutomationHandler 仅解析有界请求并调用自动化编排服务；路由由原生严格登录保护注册。
type AutomationHandler struct {
	service *migrationflow.AutomationService
}

// NewAutomationHandler 创建自动化接口适配器，不启动线程。
func NewAutomationHandler(service *migrationflow.AutomationService) *AutomationHandler {
	return &AutomationHandler{service: service}
}

// RegisterRoutes 注册模块管理、网页预览和显式任务操作。
func (h *AutomationHandler) RegisterRoutes(g *gin.RouterGroup) {
	g.GET("/settings", h.GetSettings)
	g.GET("/monthly-cleanup", h.MonthlyCleanup)
	g.PUT("/monthly-cleanup", h.UpdateMonthlyCleanup)
	g.GET("/download-options", h.DownloadOptions)
	g.PUT("/settings", h.UpdateSettings)
	g.GET("/preview", h.LatestPreview)
	g.POST("/preview", h.Preview)
	g.POST("/runs", h.Run)
	g.GET("/runs", h.ListRuns)
	g.GET("/tasks", h.ListTasks)
	g.DELETE("/tasks/:id", h.Delete)
	g.POST("/tasks/:id/cancel", h.Cancel)
	g.POST("/tasks/:id/retry", h.Retry)
	g.POST("/tasks/:id/reconcile", h.Reconcile)
	g.POST("/tasks/:id/confirm-unpublished", h.ConfirmUnpublished)
}
func automationBody(c *gin.Context) (map[string]any, bool) {
	body := map[string]any{}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 65536))
	if err := decoder.Decode(&body); err != nil && err != io.EOF {
		c.JSON(400, gin.H{"success": false, "message": "请求应为 64KiB 内的 JSON 对象"})
		return nil, false
	}
	if body == nil {
		c.JSON(400, gin.H{"success": false, "message": "请求应为 JSON 对象"})
		return nil, false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		c.JSON(400, gin.H{"success": false, "message": "请求含多余 JSON 内容"})
		return nil, false
	}
	return body, true
}

// GetSettings 读取公开设置和真实月度用量。
func (h *AutomationHandler) GetSettings(c *gin.Context) { c.JSON(200, h.service.GetSettings()) }

// DownloadOptions 读取所选 qB 下载器的分类和保存路径，不修改下载器设置。
func (h *AutomationHandler) DownloadOptions(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	result, status := h.service.DownloadOptions(c.Request.Context(), c.Query("downloader_id"))
	c.JSON(status, result)
}

// UpdateSettings 保存白名单配置，保持执行与发布独立开关。
func (h *AutomationHandler) UpdateSettings(c *gin.Context) {
	body, ok := automationBody(c)
	if !ok {
		return
	}
	result, status := h.service.UpdateSettingsContext(c.Request.Context(), body)
	c.JSON(status, result)
}

// LatestPreview 返回后台任务和最近成功的候选快照，避免代理保存管理员响应。
func (h *AutomationHandler) LatestPreview(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	result, status := h.service.LatestWebPreview(c.Request.Context())
	c.JSON(status, result)
}

// Preview 接收后台预览请求，不等待站点响应或登记下载任务。
func (h *AutomationHandler) Preview(c *gin.Context) {
	body, ok := automationBody(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	result, status := h.service.WebPreview(c.Request.Context(), body)
	c.JSON(status, result)
}

// Run 按当前资料和规则显式预留任务。
func (h *AutomationHandler) Run(c *gin.Context) {
	body, ok := automationBody(c)
	if !ok {
		return
	}
	result, status := h.service.Run(c.Request.Context(), body)
	c.JSON(status, result)
}

// ListRuns 返回持久扫描记录。
func (h *AutomationHandler) ListRuns(c *gin.Context) {
	if c.Query("summary") == "1" {
		result, status := h.service.RunSummary(c.Request.Context())
		c.JSON(status, result)
		return
	}
	result, status := h.service.ListRuns()
	c.JSON(status, result)
}

// ListTasks 返回真实任务和保守配额。
func (h *AutomationHandler) ListTasks(c *gin.Context) {
	ctx := c.Request.Context()
	if c.Query("downloading") == "1" {
		result, status := h.service.ListDownloadingTasks(ctx)
		c.JSON(status, result)
		return
	}
	if c.Query("preview") == "1" {
		if c.Query("publish_pending") == "1" {
			result, status := h.service.ListPendingPublishPreview(ctx)
			c.JSON(status, result)
			return
		}
		if c.Query("review") == "1" {
			result, status := h.service.ListReviewPreview(ctx)
			c.JSON(status, result)
			return
		}
	}
	if c.Query("publish_pending") == "1" {
		result, status := h.service.ListPendingPublishTasks(c.Request.Context())
		c.JSON(status, result)
		return
	}
	if c.Query("review") == "1" {
		result, status := h.service.ListReviewTasks(c.Request.Context())
		c.JSON(status, result)
		return
	}
	if c.Query("active") == "1" {
		result, status := h.service.ListActiveTasks(c.Request.Context())
		c.JSON(status, result)
		return
	}
	result, status := h.service.ListWebTasks(c.Request.Context())
	c.JSON(status, result)
}

// Delete 删除受自动转种管理的源种及数据，保留任务历史。
func (h *AutomationHandler) Delete(c *gin.Context) {
	result, status := h.service.DeleteTaskContext(c.Request.Context(), c.Param("id"))
	c.JSON(status, result)
}

// Cancel 为旧接口保留仅停止任务的行为，不修改下载器。
func (h *AutomationHandler) Cancel(c *gin.Context) {
	result, status := h.service.CancelContext(c.Request.Context(), c.Param("id"))
	c.JSON(status, result)
}

// Retry 只恢复尚未尝试上传的失败任务。
func (h *AutomationHandler) Retry(c *gin.Context) {
	result, status := h.service.RetryContext(c.Request.Context(), c.Param("id"))
	c.JSON(status, result)
}

// ConfirmUnpublished 要求网页管理员显式确认所查看的未知回执，不能用空请求结束核对。
func (h *AutomationHandler) ConfirmUnpublished(c *gin.Context) {
	body, ok := automationBody(c)
	if !ok {
		return
	}
	stamp, _ := body["updated_at"].(float64)
	if body["confirmed"] != true || stamp <= 0 || float64(int64(stamp)) != stamp {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "请先核对目标站发布记录并确认任务版本"})
		return
	}
	result, status := h.service.ConfirmUnpublished(c.Request.Context(), c.Param("id"), int64(stamp))
	c.JSON(status, result)
}

// Reconcile 核对目标详情及同载荷做种证据，绝不重新上传。
func (h *AutomationHandler) Reconcile(c *gin.Context) {
	body, ok := automationBody(c)
	if !ok {
		return
	}
	url, _ := body["url"].(string)
	if url == "" {
		c.JSON(400, gin.H{"success": false, "message": "请提供目标种子详情地址"})
		return
	}
	result, status := h.service.Reconcile(c.Request.Context(), c.Param("id"), url)
	c.JSON(status, result)
}

// MonthlyCleanup 仅读取月度授权和最近处理结果，不连接下载器。
func (h *AutomationHandler) MonthlyCleanup(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	result, status := h.service.MonthlyCleanup(c.Request.Context())
	c.JSON(status, result)
}

// UpdateMonthlyCleanup 独立保存清理策略，严格校验请求正文，不提供即时删除入口。
func (h *AutomationHandler) UpdateMonthlyCleanup(c *gin.Context) {
	var body migrationflow.MonthlyCleanupUpdate
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 65536))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Enabled == nil || body.UpdatedAt == nil || *body.UpdatedAt < 0 || body.ProtectedSites == nil || body.MinSeedDays < 1 || body.MinSeedDays > 3650 {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "请提供完整的月度清理设置和有效的做种天数"})
		return
	}
	result, status := h.service.UpdateMonthlyCleanup(c.Request.Context(), body)
	c.JSON(status, result)
}
