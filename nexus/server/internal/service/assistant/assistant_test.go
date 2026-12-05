package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	automationPolicy "github.com/pt-nexus/server/internal/service/processing/automation"
	"gorm.io/gorm"
)

type fakeProvider func(*http.Request) (*http.Response, error)

func (p fakeProvider) RoundTrip(req *http.Request) (*http.Response, error) { return p(req) }

const testKey = "fixture-model-key"

func TestAssistantSettingsPreserveAndMaskKey(t *testing.T) {
	dir := t.TempDir()
	s := NewService(dir, nil, nil, nil)
	initial, err := s.Settings()
	if err != nil || initial != (Settings{}) {
		t.Fatalf("initial settings: %+v (%v)", initial, err)
	}
	input := SettingsInput{Enabled: true, BaseURL: "https://Model.Example.com/v1/chat/completions/", Model: "example-model", APIKey: testKey}
	view, err := s.SaveSettings(input)
	if err != nil || !view.HasAPIKey || view.BaseURL != "https://model.example.com/v1" {
		t.Fatalf("saved settings: %+v (%v)", view, err)
	}
	output, _ := json.Marshal(view)
	if strings.Contains(string(output), testKey) {
		t.Fatal("masked settings contain key")
	}

	s = NewService(dir, nil, nil, nil)
	input.APIKey = ""
	input.Model = "replacement-model"
	if _, err := s.SaveSettings(input); err != nil {
		t.Fatal(err)
	}
	stored, err := s.loadSettings()
	if err != nil || stored.APIKey != testKey || stored.Model != input.Model {
		t.Fatal("an omitted key was not preserved")
	}
	input.ClearAPIKey = true
	if view, err := s.SaveSettings(input); err != nil || view.HasAPIKey {
		t.Fatalf("clear did not remove the key: %+v (%v)", view, err)
	}
	input.ClearAPIKey, input.APIKey = false, testKey
	if _, err := s.SaveSettings(input); err != nil {
		t.Fatal(err)
	}
	input.BaseURL, input.APIKey = "https://different-provider.example.com/v1", ""
	if view, err := s.SaveSettings(input); err != nil || view.HasAPIKey {
		t.Fatalf("switching providers reused the old key: %+v (%v)", view, err)
	}
}

func TestAssistantProviderRejectsProtectedAndNonPublicURLs(t *testing.T) {
	tests := []string{
		"http://model.example.com/v1",
		"https://81.70.24.5/v1",
		"https://[::ffff:81.70.24.5]/v1",
		"https://localhost:6443/v1",
		"https://127.0.0.1/v1",
		"https://169.254.169.254/v1",
		"https://10.1.2.3/v1",
		"https://abc.localhost/v1",
		"https://user:private@model.example.com/v1",
		"https://model.example.com/v1?api_key=hidden",
		"https://model.example.com/a/../v1",
		"https://model.example.com/v1#secret",
	}
	for _, target := range tests {
		if _, err := normalizeProviderURL(target); err == nil {
			t.Errorf("unsafe provider URL accepted: %q", target)
		}
	}
}

func TestAssistantChatUsesBoundedSnapshotAndAllowlistedActions(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "assistant.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, query := range []string{
		"CREATE TABLE sites (cookie TEXT)",
		"INSERT INTO sites VALUES ('private-cookie'), ('')",
		"CREATE TABLE torrents (is_hidden INTEGER, name TEXT)",
		"INSERT INTO torrents VALUES (0, 'private-torrent'), (1, 'hidden-torrent'), (NULL, 'other-torrent')",
		"CREATE TABLE seed_parameters (title TEXT)",
		"INSERT INTO seed_parameters VALUES ('private-title')",
		"CREATE TABLE automation_tasks (state TEXT)",
		"INSERT INTO automation_tasks VALUES ('waiting_media'), ('needs_review'), ('succeeded'), ('failed'), ('cancelled')",
	} {
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	s := NewService(t.TempDir(), db, func(bool) []map[string]any {
		return []map[string]any{{"enabled": true, "name": "private-downloader"}, {"enabled": false}}
	}, func(context.Context) map[string]any {
		return map[string]any{"success": true, "settings": automationPolicy.Settings{Enabled: true, AutoPublish: true, MonthlyLimit: 20, SavePath: "/private-path"}}
	})
	if _, err := s.SaveSettings(SettingsInput{Enabled: true, BaseURL: "https://model.example.com/v1", Model: "example-model", APIKey: testKey}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.client.Transport = fakeProvider(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != "https://model.example.com/v1/chat/completions" || req.Method != http.MethodPost ||
			req.Header.Get("Authorization") != "Bearer "+testKey {
			t.Fatal("incorrect provider request target or credentials")
		}
		var payload struct {
			Model     string         `json:"model"`
			Messages  []modelMessage `json:"messages"`
			MaxTokens int            `json:"max_tokens"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Model != "example-model" || payload.MaxTokens <= 0 ||
			len(payload.Messages) != 2 || payload.Messages[1] != (modelMessage{Role: "user", Content: "复核种子资料"}) {
			t.Fatalf("unexpected provider request: %+v", payload)
		}
		system := payload.Messages[0].Content
		for _, want := range []string{`"站点总数":2`, `"已填Cookie站点数":1`, `"启用下载器数":1`, `"可见下载器缓存记录数":2`, `"未结案自动转种任务数":1`, `"月度名额":20`} {
			if !strings.Contains(system, want) {
				t.Errorf("summary omits fact %s", want)
			}
		}
		for _, secret := range []string{testKey, "private-cookie", "private-torrent", "private-title", "private-downloader", "private-path", "untrusted-page"} {
			if strings.Contains(system, secret) {
				t.Errorf("unexpected %q in model context", secret)
			}
		}
		reply, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": `{"reply":"可复核。fixture-model-key","actions":["recheck_missing","delete","open_maintenance","recheck_missing"]}`}}}})
		return fakeHTTPResponse(http.StatusOK, string(reply)), nil
	})
	response, err := s.Chat(context.Background(), ChatInput{Message: "复核种子资料", Page: "/seed-maintenance?secret=untrusted-page"})
	want := []Action{{ID: "recheck_missing", Label: "复核无做种记录"}, {ID: "open_maintenance", Label: "打开种子维护"}}
	if err != nil || !slices.Equal(response.Actions, want) || strings.Contains(response.Reply, testKey) || calls != 1 {
		t.Fatalf("filtered response: %+v (%v), calls = %d", response, err, calls)
	}
	var tasks int64
	if err := db.Table("automation_tasks").Count(&tasks).Error; err != nil || tasks != 5 {
		t.Fatalf("assistant changed the task count: %d (%v)", tasks, err)
	}
}

func TestAssistantDoesNotFollowProviderRedirects(t *testing.T) {
	s := NewService(t.TempDir(), nil, nil, nil)
	s.snapshot = func(context.Context) (projectSnapshot, error) { return projectSnapshot{}, nil }
	if _, err := s.SaveSettings(SettingsInput{Enabled: true, BaseURL: "https://model.example.com/v1", Model: "example-model", APIKey: testKey}); err != nil {
		t.Fatal(err)
	}
	requests := 0
	s.client.Transport = fakeProvider(func(req *http.Request) (*http.Response, error) {
		requests++
		response := fakeHTTPResponse(http.StatusTemporaryRedirect, "")
		response.Header.Set("Location", "https://other.example.com/secret")
		return response, nil
	})
	if _, err := s.Chat(context.Background(), ChatInput{Message: "案件情况"}); !errors.Is(err, ErrProviderUnavailable) || requests != 1 {
		t.Fatalf("assistant followed a provider redirect: %v (%d requests)", err, requests)
	}
}

func fakeHTTPResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
