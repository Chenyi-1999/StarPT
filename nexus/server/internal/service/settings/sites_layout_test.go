package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/pt-nexus/server/internal/config"
)

func openDashboardLayoutTestConfig(t *testing.T, path string) *SettingsService {
	t.Helper()
	manager, err := config.NewManager(config.RuntimePaths{ConfigFile: path})
	if err != nil {
		t.Fatal(err)
	}
	return NewSettingsService(manager)
}

func TestDashboardLayoutLegacySettings(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"ui_settings":{"sites_layout":{"columns":1,"order":["local-scan","unknown","local-scan","summary",3]}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	service := openDashboardLayoutTestConfig(t, path)

	wantHome := DashboardLayoutSettings{Columns: 2, Order: []string{"tasks", "speed", "traffic", "downloaders", "automation"}, Hidden: []string{"automation"}, Cards: []DashboardCardLayout{defaultAutomationCard()}}
	if got := service.GetHomeLayoutSettings(); !reflect.DeepEqual(got, wantHome) {
		t.Fatalf("default home layout = %+v, want %+v", got, wantHome)
	}
	wantSites := DashboardLayoutSettings{Columns: 1, Order: []string{"local-scan", "summary", "site-chart", "group-chart", "site-stats", "group-stats"}, Hidden: []string{}}
	if got := service.GetSitesLayoutSettings(); got.Columns != wantSites.Columns || !reflect.DeepEqual(got.Order, wantSites.Order) || !reflect.DeepEqual(got.Hidden, wantSites.Hidden) {
		t.Fatalf("legacy sites layout = %+v, want %+v", got, wantSites)
	}
}

func TestDashboardLayoutPreservesAndClearsHiddenPanels(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	path := filepath.Join(t.TempDir(), "config.json")
	service := openDashboardLayoutTestConfig(t, path)

	save := func(draft DashboardLayoutSettings) {
		t.Helper()
		if err := service.SaveSitesLayoutSettings(draft); err != nil {
			t.Fatal(err)
		}
	}
	check := func(expected DashboardLayoutSettings) {
		t.Helper()
		reloaded := openDashboardLayoutTestConfig(t, path)
		if got := reloaded.GetSitesLayoutSettings(); !reflect.DeepEqual(got, expected) {
			t.Fatalf("reloaded layout = %+v, want %+v", got, expected)
		}
	}

	save(DashboardLayoutSettings{Columns: 1, Order: []string{"site-stats", "site-stats", "unknown"}, Hidden: []string{"local-scan", "unknown", "local-scan"}})
	check(DashboardLayoutSettings{
		Columns: 1, Order: []string{"site-stats", "summary", "site-chart", "group-chart", "group-stats", "local-scan"}, Hidden: []string{"local-scan"},
	})

	// 旧版写入缺少 hidden 时，已有的显示选择仍保留。
	save(DashboardLayoutSettings{Columns: 2, Order: []string{"group-stats"}})
	expected := DashboardLayoutSettings{
		Columns: 2, Order: []string{"group-stats", "summary", "site-chart", "group-chart", "site-stats", "local-scan"}, Hidden: []string{"local-scan"},
	}
	check(expected)

	save(DashboardLayoutSettings{Columns: 2, Order: []string{"group-stats"}, Hidden: []string{}})
	expected.Hidden = []string{}
	check(expected)
}

func TestDashboardLayoutsSaveConcurrently(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	path := filepath.Join(t.TempDir(), "config.json")
	initial := `{"ui_settings":{"background_url":"/backgrounds/test.png"},"upload_settings":{"anonymous_upload":false}}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	service := openDashboardLayoutTestConfig(t, path)

	home := DashboardLayoutSettings{Columns: 1, Order: []string{"downloaders", "tasks", "speed", "traffic", "automation"}, Hidden: []string{"tasks", "speed"}, Cards: []DashboardCardLayout{defaultAutomationCard()}}
	sites := DashboardLayoutSettings{Columns: 2, Order: []string{"site-chart", "summary", "group-chart", "site-stats", "group-stats", "local-scan"}, Hidden: []string{"site-chart", "group-stats"}}
	logs := map[string]any{"page_size": 100, "search_query": "fixture"}
	updates := []func() error{
		func() error { return service.SaveHomeLayoutSettings(home) },
		func() error { return service.SaveSitesLayoutSettings(sites) },
		func() error { return service.SavePublishLogsUIViewSettings(logs) },
	}
	start := make(chan struct{})
	errors := make(chan error, len(updates))
	var writers sync.WaitGroup
	for _, update := range updates {
		writers.Add(1)
		go func(update func() error) {
			defer writers.Done()
			<-start
			for i := 0; i < 12; i++ {
				if err := update(); err != nil {
					errors <- err
					return
				}
			}
		}(update)
	}
	close(start)
	writers.Wait()
	close(errors)
	for err := range errors {
		t.Fatal(err)
	}

	reloaded := openDashboardLayoutTestConfig(t, path)
	if got := reloaded.GetHomeLayoutSettings(); !reflect.DeepEqual(got, home) {
		t.Fatalf("reloaded home layout = %+v, want %+v", got, home)
	}
	if got := reloaded.GetSitesLayoutSettings(); !reflect.DeepEqual(got, sites) {
		t.Fatalf("reloaded sites layout = %+v, want %+v", got, sites)
	}
	if got := reloaded.GetPublishLogsUIViewSettings()["search_query"]; got != "fixture" {
		t.Fatalf("reloaded publish log search = %v, want fixture", got)
	}
	cfg := reloaded.cfg.Get()
	if background := nestedMap(cfg, "ui_settings")["background_url"]; background != "/backgrounds/test.png" {
		t.Fatalf("unrelated UI setting changed: %v", background)
	}
	if anonymous := nestedMap(cfg, "upload_settings")["anonymous_upload"]; anonymous != false {
		t.Fatalf("unrelated upload setting changed: %v", anonymous)
	}
}

func TestHomeLayoutDynamicCardsSurviveReloadAndLegacySave(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	path := filepath.Join(t.TempDir(), "config.json")
	service := openDashboardLayoutTestConfig(t, path)
	first := DashboardCardLayout{
		ID: "pc-downloader-a", PluginID: "downloader-summary", CardID: "inventory", Width: "wide",
		Filters: map[string]any{
			"downloader_id": "qb-a", "category": "Movies", "dimension": "category",
			"rings": []string{"downloading", "review"}, "unknown": "ignored",
		},
	}
	second := DashboardCardLayout{
		ID: "pc-downloader-b", PluginID: "downloader-summary", CardID: "inventory", Width: "normal",
		Filters: map[string]any{"downloader_id": "qb-b", "status": "stalledDL", "rings": []string{}},
	}
	wantFirst := first
	wantFirst.Filters = map[string]any{
		"downloader_id": "qb-a", "category": "Movies", "dimension": "category", "rings": []string{"downloading", "review"},
	}
	want := []DashboardCardLayout{wantFirst, second, defaultAutomationCard()}
	order := []string{first.ID, "tasks", second.ID, "speed", "traffic", "downloaders", "automation"}
	hidden := []string{second.ID}
	if err := service.SaveHomeLayoutSettings(DashboardLayoutSettings{
		Columns: 2, Order: order, Hidden: hidden, Cards: []DashboardCardLayout{first, second},
	}); err != nil {
		t.Fatal(err)
	}

	reloaded := openDashboardLayoutTestConfig(t, path)
	got := reloaded.GetHomeLayoutSettings()
	if !reflect.DeepEqual(got.Cards, want) {
		t.Fatalf("reloaded cards = %#v, want %#v", got.Cards, want)
	}
	if !reflect.DeepEqual(got.Order, order) || !reflect.DeepEqual(got.Hidden, hidden) {
		t.Fatalf("reloaded dynamic layout order/hidden = %v/%v, want %v/%v", got.Order, got.Hidden, order, hidden)
	}

	// A request from an older browser omits cards, so its save must retain plugin cards and placement.
	legacyOrder := []string{"downloaders", "tasks", "speed", "traffic", "automation"}
	if err := reloaded.SaveHomeLayoutSettings(DashboardLayoutSettings{Columns: 1, Order: legacyOrder}); err != nil {
		t.Fatal(err)
	}
	legacyService := openDashboardLayoutTestConfig(t, path)
	afterLegacySave := legacyService.GetHomeLayoutSettings()
	if !reflect.DeepEqual(afterLegacySave.Cards, want) {
		t.Fatalf("legacy save lost plugin instances: %#v", afterLegacySave.Cards)
	}
	wantOrder := []string{"downloaders", first.ID, "tasks", second.ID, "speed", "traffic", "automation"}
	if !reflect.DeepEqual(afterLegacySave.Order, wantOrder) || !reflect.DeepEqual(afterLegacySave.Hidden, hidden) {
		t.Fatalf("legacy save layout order/hidden = %v/%v, want %v/%v", afterLegacySave.Order, afterLegacySave.Hidden, wantOrder, hidden)
	}

	// Explicitly sending the card list removes the custom instance and its layout state.
	if err := legacyService.SaveHomeLayoutSettings(DashboardLayoutSettings{
		Columns: 1, Order: []string{"downloaders", "tasks", second.ID, "speed", "traffic", "automation"},
		Hidden: hidden, Cards: []DashboardCardLayout{second},
	}); err != nil {
		t.Fatal(err)
	}
	removed := openDashboardLayoutTestConfig(t, path).GetHomeLayoutSettings()
	if len(removed.Cards) != 2 || slices.Contains(removed.Order, first.ID) || slices.Contains(removed.Hidden, first.ID) {
		t.Fatalf("explicit removal retained stale instance state: %+v", removed)
	}
}

func TestHomeLayoutRejectsInvalidDynamicCards(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	service := openDashboardLayoutTestConfig(t, filepath.Join(t.TempDir(), "config.json"))
	invalid := []DashboardCardLayout{
		{ID: "unscoped", PluginID: "other", CardID: "inventory", Width: "normal"},
		{ID: "pc-bad", PluginID: "other", CardID: "inventory", Width: "full"},
		{ID: "pc-bad", PluginID: "other", CardID: "inventory", Width: "normal", Filters: map[string]any{"rings": []string{"publishing", "unknown"}}},
		{ID: "pc-bad", PluginID: "tjupt-rss", CardID: "overview", Width: "normal", Filters: map[string]any{"tjupt_sections": []any{}}},
		{ID: "pc-bad", PluginID: "tjupt-rss", CardID: "overview", Width: "normal", Filters: map[string]any{"tjupt_sections": []any{"capacity", "unknown"}}},
		{ID: "pc-bad", PluginID: "tjupt-rss", CardID: "overview", Width: "normal", Filters: map[string]any{"tjupt_sections": []any{"capacity", 1}}},
		{ID: "automation", PluginID: "other", CardID: "overview", Width: "normal"},
	}
	for _, card := range invalid {
		if err := service.SaveHomeLayoutSettings(DashboardLayoutSettings{
			Columns: 2, Order: []string{"automation"}, Cards: []DashboardCardLayout{card},
		}); err == nil {
			t.Fatalf("invalid card was accepted: %+v", card)
		}
	}
}

func TestHomeLayoutTjuptSectionsPersistPerInstance(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "layout-test")
	path := filepath.Join(t.TempDir(), "config.json")
	service := openDashboardLayoutTestConfig(t, path)
	selected := DashboardCardLayout{
		ID: "pc-tjupt-selected", PluginID: "tjupt-rss", CardID: "overview", Width: "normal",
		Filters: map[string]any{"tjupt_sections": []any{"recent", "capacity", "recent"}},
	}
	legacy := DashboardCardLayout{
		ID: "pc-tjupt-default", PluginID: "tjupt-rss", CardID: "overview", Width: "normal",
	}
	err := service.SaveHomeLayoutSettings(DashboardLayoutSettings{
		Columns: 2, Order: []string{selected.ID, legacy.ID}, Cards: []DashboardCardLayout{selected, legacy},
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded := openDashboardLayoutTestConfig(t, path).GetHomeLayoutSettings()
	if len(reloaded.Cards) != 3 {
		t.Fatalf("unexpected reloaded cards: %#v", reloaded.Cards)
	}
	if got := reloaded.Cards[0].Filters["tjupt_sections"]; !reflect.DeepEqual(got, []string{"recent", "capacity"}) {
		t.Fatalf("reloaded selection = %#v", got)
	}
	if _, exists := reloaded.Cards[1].Filters["tjupt_sections"]; exists {
		t.Fatalf("legacy card selection was overwritten: %#v", reloaded.Cards[1])
	}
}
