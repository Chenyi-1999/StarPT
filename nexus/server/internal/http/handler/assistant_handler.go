package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/pt-nexus/server/internal/service/assistant"
)

type AssistantHandler struct {
	service *assistant.Service
}

func NewAssistantHandler(service *assistant.Service) *AssistantHandler {
	return &AssistantHandler{service: service}
}

// RegisterRoutes uses the same administrator-session guard as the settings UI.
func (h *AssistantHandler) RegisterRoutes(group *gin.RouterGroup) {
	group.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	group.GET("/settings", h.settings)
	group.PUT("/settings", h.saveSettings)
	group.POST("/chat", h.chat)
}

func (h *AssistantHandler) settings(c *gin.Context) {
	value, err := h.service.Settings()
	if err != nil {
		assistantFailure(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "settings": value})
}

func (h *AssistantHandler) saveSettings(c *gin.Context) {
	var input *assistant.SettingsInput
	if !readAssistantJSON(c, &input) {
		return
	}
	if input == nil {
		assistantFailure(c, http.StatusBadRequest, errors.New("AI 请求参数无效"))
		return
	}
	value, err := h.service.SaveSettings(*input)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, assistant.ErrSettingsUnavailable) {
			status = http.StatusInternalServerError
		}
		assistantFailure(c, status, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "settings": value})
}

func (h *AssistantHandler) chat(c *gin.Context) {
	var input assistant.ChatInput
	if !readAssistantJSON(c, &input) {
		return
	}
	reply, err := h.service.Chat(c.Request.Context(), input)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, assistant.ErrInvalidMessage):
			status = http.StatusBadRequest
		case errors.Is(err, assistant.ErrDisabled):
			status = http.StatusConflict
		case errors.Is(err, assistant.ErrBusy), errors.Is(err, assistant.ErrProviderLimit):
			status = http.StatusTooManyRequests
		case errors.Is(err, assistant.ErrProviderTimeout):
			status = http.StatusGatewayTimeout
		case errors.Is(err, assistant.ErrSettingsUnavailable), errors.Is(err, assistant.ErrSummaryUnavailable):
			status = http.StatusInternalServerError
		}
		assistantFailure(c, status, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "reply": reply.Reply, "actions": reply.Actions})
}

func readAssistantJSON(c *gin.Context, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 12<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil || decoder.Decode(new(any)) != io.EOF {
		assistantFailure(c, http.StatusBadRequest, errors.New("AI 请求参数或大小无效"))
		return false
	}
	return true
}

func assistantFailure(c *gin.Context, status int, err error) {
	c.JSON(status, gin.H{"success": false, "message": err.Error()})
}
