package handler_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/http/handler"
	"github.com/pt-nexus/server/internal/http/middleware"
	"github.com/pt-nexus/server/internal/service"
	"github.com/pt-nexus/server/internal/service/migrationflow"
)

func TestTjuptDownloaderCategoriesRequireAdminAndReadOnlyQB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("AUTH_PASSWORD", "fixture-password")
	t.Setenv("AUTH_PASSWORD_HASH", "")
	t.Setenv("AUTH_USERNAME", "admin")
	configPath := filepath.Join(t.TempDir(), "config.json")
	cfg, err := config.NewManager(config.RuntimePaths{ConfigFile: configPath})
	if err != nil {
		t.Fatal(err)
	}
	var categoryMode atomic.Bool
	var categoryCalls atomic.Int32
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected qB method or auth: %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.3.1"))
		case "/api/v2/torrents/categories":
			categoryCalls.Add(1)
			if categoryMode.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"Video":{},"北洋园":{}}`))
		default:
			t.Errorf("unexpected qB request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qb.Close()
	if err := cfg.Save(map[string]any{"downloaders": []any{map[string]any{
		"id": "qb-fixture", "name": "Fixture qB", "type": "qbittorrent", "host": qb.URL,
		"api_key": "fixture-key", "enabled": true,
	}}}); err != nil {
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
	service := migrationflow.NewTjuptRSSService(cfg)
	handler.RegisterTjuptRSS(router.Group("/api/plugins/tjupt"), service, nil, nil, &sync.Mutex{}, nil)
	request := func(jwt string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins/tjupt/downloaders/qb-fixture/categories", nil)
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := request(""); rec.Code != http.StatusUnauthorized || categoryCalls.Load() != 0 {
		t.Fatalf("unauthenticated request status=%d qB calls=%d", rec.Code, categoryCalls.Load())
	}
	if rec := request(token); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `{"name":"Video"}`) || !strings.Contains(rec.Body.String(), `{"name":"北洋园"}`) || categoryCalls.Load() != 1 {
		t.Fatalf("category response status=%d body=%s qB calls=%d", rec.Code, rec.Body, categoryCalls.Load())
	}
	categoryMode.Store(true)
	if rec := request(token); rec.Code != http.StatusBadGateway || categoryCalls.Load() != 2 {
		t.Fatalf("unavailable qB status=%d body=%s qB calls=%d", rec.Code, rec.Body, categoryCalls.Load())
	}
	bad := httptest.NewRequest(http.MethodGet, "/api/plugins/tjupt/downloaders/unknown/categories", nil)
	bad.Header.Set("Authorization", "Bearer "+token)
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, bad)
	if badRec.Code != http.StatusBadRequest || categoryCalls.Load() != 2 {
		t.Fatalf("unknown downloader status=%d qB calls=%d", badRec.Code, categoryCalls.Load())
	}
}
