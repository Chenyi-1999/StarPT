package handler_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/http/handler"
	"github.com/pt-nexus/server/internal/http/middleware"
	"github.com/pt-nexus/server/internal/service"
	"github.com/pt-nexus/server/internal/service/assistant"
	servsettings "github.com/pt-nexus/server/internal/service/settings"
)

func TestAssistantSettingsRequireAdminSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AUTH_PASSWORD", "fixture-password")
	t.Setenv("AUTH_PASSWORD_HASH", "")
	t.Setenv("AUTH_USERNAME", "admin")
	cfg, err := config.NewManager(config.RuntimePaths{ConfigFile: filepath.Join(dir, "config.json")})
	if err != nil {
		t.Fatal(err)
	}
	auth := service.NewAuthService(cfg)
	session, status := auth.Login("admin", "fixture-password")
	if status != http.StatusOK {
		t.Fatal("fixture authentication failed")
	}
	token := session["token"].(string)
	router := gin.New()
	router.Use(middleware.JWTGuard(auth))
	handler.NewAssistantHandler(assistant.NewService(dir, nil, nil, nil)).RegisterRoutes(router.Group("/api/assistant"))

	request := func(method, endpoint, body, jwt string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, endpoint, strings.NewReader(body))
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if rec := request(method, "/api/assistant/settings", "{}", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s accepted without a session: %d", method, rec.Code)
		}
	}
	if rec := request(http.MethodPost, "/api/assistant/chat", `{"message":"状态"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("chat accepted without a session: %d", rec.Code)
	}
	if rec := request(http.MethodPost, "/api/assistant/chat", `{"message":"状态"}`, token); rec.Code != http.StatusConflict {
		t.Fatalf("disabled assistant invoked: %d %s", rec.Code, rec.Body)
	}
	if rec := request(http.MethodPut, "/api/assistant/settings", "null", token); rec.Code != http.StatusBadRequest {
		t.Fatalf("null settings accepted: %d %s", rec.Code, rec.Body)
	}
	if rec := request(http.MethodPost, "/api/assistant/chat", `{"message":"`+strings.Repeat("a", 13<<10)+`"}`, token); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized command accepted: %d %s", rec.Code, rec.Body)
	}
	const key = "fixture-test-assistant-key"
	rec := request(http.MethodPut, "/api/assistant/settings",
		`{"enabled":true,"base_url":"https://ai.example.com/v1","model":"test","api_key":"`+key+`"}`, token)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), key) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unsafe save response: %d %s", rec.Code, rec.Body)
	}
	rec = request(http.MethodGet, "/api/assistant/settings", "", token)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), key) || !strings.Contains(rec.Body.String(), `"has_api_key":true`) {
		t.Fatalf("unsafe settings response: %d %s", rec.Code, rec.Body)
	}
	if _, exists := servsettings.NewSettingsService(cfg).GetSettingsMasked()["assistant"]; exists {
		t.Fatal("assistant settings appeared in the generic config view")
	}
}
