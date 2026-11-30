package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPackageDashboardCardValidation(t *testing.T) {
	metric := DashboardCard{
		ID: "totals", Title: "汇总", Source: DashboardSourceMetrics,
		Metrics: []DashboardMetric{{Key: "configured_sites", Label: "站点数", Unit: "个"}},
	}
	inventory := DashboardCard{ID: "inventory", Title: "下载器统计", Source: DashboardSourceInventory}
	automation := DashboardCard{ID: "overview", Title: "自动转种", Source: DashboardSourceAutomation}
	invalidID := metric
	invalidID.ID = "../cards"
	invalidWidth := metric
	invalidWidth.Width = "full"
	invalidTarget := metric
	invalidTarget.Target = "https://example.invalid"
	invalidFilter := inventory
	invalidFilter.Filters = []string{"rings"}
	duplicateFilter := inventory
	duplicateFilter.Filters = []string{"tracker", "tracker"}
	sitesTarget := metric
	sitesTarget.Target = "sites"
	invalidMetric := metric
	invalidMetric.Metrics = []DashboardMetric{{Key: "users", Label: "用户数"}}
	duplicateMetric := metric
	duplicateMetric.Metrics = []DashboardMetric{metric.Metrics[0], metric.Metrics[0]}
	inventoryCaps := []string{DownloaderSummaryCapability, DownloaderInventoryCapability}
	for _, tt := range []struct {
		name string
		id   string
		caps []string
		card []DashboardCard
		ok   bool
	}{
		{name: "approved metrics", id: "ops", card: []DashboardCard{metric}, ok: true},
		{name: "approved inventory", id: DownloaderInventoryPluginID, caps: inventoryCaps, card: []DashboardCard{inventory}, ok: true},
		{name: "approved detail", id: "ops", card: []DashboardCard{sitesTarget}, ok: true},
		{name: "forbidden inventory", id: "ops", card: []DashboardCard{inventory}},
		{name: "inventory without capability", id: DownloaderInventoryPluginID, card: []DashboardCard{inventory}},
		{name: "automation reserved", id: "ops", card: []DashboardCard{automation}},
		{name: "invalid id", id: "ops", card: []DashboardCard{invalidID}},
		{name: "duplicate id", id: "ops", card: []DashboardCard{metric, metric}},
		{name: "unknown width", id: "ops", card: []DashboardCard{invalidWidth}},
		{name: "arbitrary detail URL", id: "ops", card: []DashboardCard{invalidTarget}},
		{name: "filter for different source", id: DownloaderInventoryPluginID, caps: inventoryCaps, card: []DashboardCard{invalidFilter}},
		{name: "duplicate filters", id: DownloaderInventoryPluginID, caps: inventoryCaps, card: []DashboardCard{duplicateFilter}},
		{name: "unknown metric", id: "ops", card: []DashboardCard{invalidMetric}},
		{name: "duplicate metric", id: "ops", card: []DashboardCard{duplicateMetric}},
		{name: "too many cards", id: "ops", card: make([]DashboardCard, 9)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := fixturePackageManifest(tt.id, "1.0")
			m.DashboardCards = cloneDashboardCards(tt.card)
			m.Capabilities = tt.caps
			err := normalizeManifest(&m, m.ID)
			if tt.ok != (err == nil) {
				t.Fatalf("unexpected validation result: %v", err)
			}
			if tt.ok && (m.DashboardCards[0].Version != 1 || m.DashboardCards[0].Width != "normal") {
				t.Fatalf("card defaults were not applied: %+v", m.DashboardCards)
			}
		})
	}
}

func TestDashboardCardFilterDefaultsAndExplicitEmpty(t *testing.T) {
	cards := []DashboardCard{
		{ID: "default", Title: "筛选", Source: DashboardSourceInventory},
		{ID: "none", Title: "全部", Source: DashboardSourceInventory, Filters: []string{}},
		{ID: "subset", Title: "按标签", Source: DashboardSourceInventory, Filters: []string{"tag"}},
	}
	if err := normalizeDashboardCards(cards, true); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(cards)
	if err != nil {
		t.Fatal(err)
	}
	var restored []DashboardCard
	if err := json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	if err := normalizeDashboardCards(restored, true); err != nil {
		t.Fatal(err)
	}
	if got := restored[0]; !slices.Equal(got.Filters, DashboardFilters(got.Source)) || got.Target != DashboardTargetPlugin {
		t.Fatalf("wrong source defaults: %+v", got)
	}
	if got := restored[1].Filters; got == nil || len(got) != 0 {
		t.Fatalf("explicitly empty filter list changed: %+v", got)
	}
	cloned := cloneDashboardCards(restored)
	cloned[2].Filters[0] = "category"
	if got := restored[2].Filters; !slices.Equal(got, []string{"tag"}) {
		t.Fatalf("returned filter list shared storage with the manifest: %+v", got)
	}
}

func TestDashboardCardsFollowPluginRefreshAndRestore(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	manager := testPackageManager(t, directory)
	inventory := fixturePackageManifest(DownloaderInventoryPluginID, "2.1.0")
	inventory.Capabilities = []string{DownloaderSummaryCapability, DownloaderInventoryCapability}
	metrics := fixturePackageManifest("ops", "1.0")
	metrics.DashboardCards = []DashboardCard{{
		ID: "ops-metrics", Title: "运行概况", Source: DashboardSourceMetrics,
		Metrics: []DashboardMetric{{Key: "configured_sites", Label: "站点数"}},
	}}
	wasm := fixtureWASM(`{"message":"fixture","blocks":[]}`, nil)
	writeTestPackage(t, directory, inventory, wasm, "plugin.wasm")
	writeTestPackage(t, directory, metrics, wasm, "plugin.wasm")
	if len(manager.List().Items) != 0 {
		t.Fatal("reading the registry discovered unrefreshed ZIPs")
	}
	if snapshot, err := manager.Refresh(ctx); err != nil || len(snapshot.Issues) != 0 || len(snapshot.Items) != 2 {
		t.Fatalf("refresh: %+v, %v", snapshot, err)
	}
	if _, err := manager.SetEnabled(metrics.ID, false); err != nil {
		t.Fatal(err)
	}
	restarted := testPackageManager(t, directory)
	for id, expected := range map[string]string{inventory.ID: "inventory", metrics.ID: "ops-metrics"} {
		item, err := restarted.Get(id)
		if err != nil || len(item.DashboardCards) != 1 || item.DashboardCards[0].ID != expected ||
			item.Enabled != (id == inventory.ID) {
			t.Fatalf("restart changed dashboard registration for %s: %+v, %v", id, item, err)
		}
	}
}

func TestLegacyDashboardCardsRestoreNormalizedMetadata(t *testing.T) {
	directory := t.TempDir()
	root := filepath.Join(directory, "plugins")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"schema_version":1,"id":"ops","name":"运行概况","version":"1","blocks":[
		{"kind":"text","title":"运行概况","text":"查看站点数"}],"dashboard_cards":[
		{"id":"sites","title":"站点","source":"plugin.metrics","metrics":[{"key":"configured_sites","label":"已配置"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "ops.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(directory).Reload(); err != nil {
		t.Fatal(err)
	}
	items := New(directory).List().Items
	if len(items) != 1 || len(items[0].DashboardCards) != 1 ||
		items[0].DashboardCards[0].Version != 1 || items[0].DashboardCards[0].Width != "normal" {
		t.Fatalf("normalized card metadata did not survive restart: %+v", items)
	}
}

func TestDashboardCountsDistinguishZeroAndUnavailable(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.Exec("CREATE TABLE sites (site TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	values := CountsForKeys(context.Background(), db, []string{
		"configured_sites", "visible_torrents", "configured_sites", "not-supported",
	})
	if count := values["configured_sites"]; count == nil || *count != 0 {
		t.Fatalf("real zero was not preserved: %+v", values)
	}
	if count, reported := values["visible_torrents"]; !reported || count != nil || len(values) != 2 {
		t.Fatalf("failed or unknown metric was not isolated: %+v", values)
	}
}
