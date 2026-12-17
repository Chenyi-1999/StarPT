package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestConfirmUnpublishedRequiresExplicitVersion 无明确确认、版本无效或请求不完整时不得进入业务逻辑。
func TestConfirmUnpublishedRequiresExplicitVersion(t *testing.T) {
	engine := gin.New()
	NewAutomationHandler(nil).RegisterRoutes(engine.Group("/api/automation"))
	for _, body := range []string{
		"", "null", "[]", "{}", `{"confirmed":true}`,
		`{"confirmed":false,"updated_at":123}`,
		`{"confirmed":"true","updated_at":123}`,
		`{"confirmed":true,"updated_at":"123"}`,
		`{"confirmed":true,"updated_at":1.25}`,
		`{"confirmed":true,"updated_at":0}`,
		`{"confirmed":true,"updated_at":-123}`,
		`{"confirmed":true,"updated_at":123} {}`,
		`{"confirmed":true,"updated_at":123,"x":"` + strings.Repeat("x", 65536) + `"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/automation/tasks/task-1/confirm-unpublished", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d input len=%d", w.Code, len(body))
		}
	}
}
