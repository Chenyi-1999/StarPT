package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestWebAutomationPreviewPersistsAcrossReopen(t *testing.T) {
	s, db := automationFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 23, 4, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if result, status := s.LatestWebPreview(ctx); status != 200 || result["preview"] != nil || result["job"] != nil {
		t.Fatalf("initial preview should be absent: %d %+v", status, result)
	}

	automationFakePages(t, s)
	job := startAndWaitWebPreview(t, s, map[string]any{"min_seeders": 4, "save_path": "/fixture-private-path"})
	if job.Status != "succeeded" || job.PreviewedAt != now.UnixMilli() {
		t.Fatalf("web preview failed: %+v", job)
	}
	result := getWebPreviewFixture(t, s)
	row, err := s.repo.LatestPreview()
	if err != nil || row == nil {
		t.Fatalf("web preview not persisted: %+v %v", row, err)
	}
	for _, unwanted := range []string{"fixture-private-path", "secret", "info_hash", "torrent"} {
		if strings.Contains(row.JSON, unwanted) {
			t.Fatalf("web preview persisted extra data %q: %s", unwanted, row.JSON)
		}
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err = sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := gorm.Open(sqlite.Open(filepath.Join(os.Getenv("PTNEXUS_DATA_DIR"), "jobs.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	reopenedSQL, err := reopened.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopenedSQL.Close() })
	repo, err := repository.NewAutomationRepository(&repository.Store{DB: reopened, DBType: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	restored := &AutomationService{repo: repo}
	got := getWebPreviewFixture(t, restored)
	rows := got["candidates"].([]automationPreviewCandidate)
	settings := got["settings"].(automationPreviewSettings)
	if len(rows) != 1 || rows[0].Title != "Movie-GROUP" || rows[0].ID != "1" ||
		rows[0].DetailURL != "https://source.example.com/details.php?id=1" || !rows[0].Eligible || rows[0].SourceCategory != "category.movie" ||
		settings.SourceSite != "zmpt" || settings.TargetSite != "novahd" || settings.MinSeeders != 4 ||
		got["previewed_at"] != now.UnixMilli() ||
		got["source_digest"] == nil || got["source_digest"] != result["source_digest"] ||
		got["target_digest"] == nil || got["target_digest"] != result["target_digest"] {
		t.Fatalf("wrong restored preview: %+v", got)
	}
}

func TestWebAutomationPreviewDisablesLegacyEligibleRowsWithoutCategory(t *testing.T) {
	s, _ := automationFixture(t)
	payload := `{"candidates":[{"id":"17","title":"Old result","eligible":true,"targets":[{"site":"novahd","eligible":true}]},{"id":"18","title":"Already denied","eligible":false,"reasons":["禁转"]}],"settings":{}}`
	if saved, err := s.repo.SavePreview(1, s.now().UnixMilli(), payload); err != nil || !saved {
		t.Fatalf("could not seed historical preview: saved=%v, err=%v", saved, err)
	}
	rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate)
	if len(rows) != 2 || rows[0].Eligible || rows[0].Targets[0].Eligible || len(rows[0].Reasons) != 1 ||
		!strings.Contains(rows[0].Reasons[0], "重新获取候选") || len(rows[1].Reasons) != 1 || rows[1].Reasons[0] != "禁转" {
		t.Fatalf("stale preview allowed unchecked category or overwrote an existing reason: %+v", rows)
	}
	stored, err := s.repo.LatestPreview()
	if err != nil || stored.JSON != payload {
		t.Fatalf("preview read wrote to the underlying snapshot: %+v %v", stored, err)
	}
}

// TestWebAutomationPreviewCleansLegacyZmptListingExclusion 验证只修正列表提前排除的旧版理由，不写回快照。
func TestWebAutomationPreviewCleansLegacyZmptListingExclusion(t *testing.T) {
	s, _ := automationFixture(t)
	payload := `{"settings":{"source_site":"zmpt"},"candidates":[
		{"id":"11229","eligible":false,"size":0,"leechers":-1,"previously_downloaded":true,
		 "reasons":["无法确认源站影视分类","禁转检查未知","源种子已下载或正在下载"],
		 "targets":[
			{"site":"novahd","eligible":false,"reasons":["无法确认源站影视分类","禁转检查未知","源种子已下载或正在下载"]},
			{"site":"other","eligible":false,"pending":true,"reasons":["禁转检查未知","目标站检查失败"]}
		 ]},
		{"id":"31","eligible":false,"size":0,"leechers":-1,"episode":true,
		 "reasons":["无法确认源站影视分类","未确认源站官种","源站禁止或限制转载","源站标记为分集"]},
		{"id":"32","eligible":false,"size":0,"leechers":2,"episode":true,
		 "reasons":["无法确认源站影视分类","禁转检查未知","源站标记为分集"]},
		{"id":"33","eligible":false,"size":0,"leechers":-1,
		 "reasons":["无法确认源站影视分类","禁转检查未知"]},
		{"id":"34","eligible":true,"size":0,"leechers":-1,
		 "reasons":["源种子已下载或正在下载"],"targets":[{"site":"novahd","eligible":true}]}
	]}`
	if saved, err := s.repo.SavePreview(1, s.now().UnixMilli(), payload); err != nil || !saved {
		t.Fatalf("could not seed historical preview: saved=%v, err=%v", saved, err)
	}
	rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate)
	wantReasons := [][]string{
		{"源种子已下载或正在下载"},
		{"未确认源站官种", "源站禁止或限制转载", "源站标记为分集"},
		{"无法确认源站影视分类", "禁转检查未知", "源站标记为分集"},
		{"无法确认源站影视分类", "禁转检查未知"},
		{"源种子已下载或正在下载", "无法确认源站影视分类，请重新获取候选"},
	}
	if len(rows) != len(wantReasons) {
		t.Fatalf("unexpected candidates: %+v", rows)
	}
	for i, row := range rows {
		if row.Eligible || !slices.Equal(row.Reasons, wantReasons[i]) {
			t.Errorf("candidate %s changed eligibility or reasons unexpectedly: %+v", row.ID, row)
		}
	}
	checks := rows[0].Targets
	if len(checks) != 2 || checks[0].Eligible || !slices.Equal(checks[0].Reasons, wantReasons[0]) ||
		checks[1].Eligible || !checks[1].Pending || !slices.Equal(checks[1].Reasons, []string{"禁转检查未知", "目标站检查失败"}) ||
		rows[4].Targets[0].Eligible {
		t.Fatalf("unexpected per-target checks: %+v, %+v", checks, rows[4].Targets)
	}
	stored, err := s.repo.LatestPreview()
	if err != nil || stored == nil || stored.JSON != payload {
		t.Fatalf("preview read changed the underlying snapshot: %+v, %v", stored, err)
	}
}

func TestWebAutomationPreviewRetainsSuccessOnFailureAndReplacesWithEmptySuccess(t *testing.T) {
	s, db := automationFixture(t)
	ctx := context.Background()
	automationFakePages(t, s)
	if result, status := s.Preview(ctx, nil); status != 200 || result["previewed_at"] != nil {
		t.Fatalf("machine preview contract changed: %d %+v", status, result)
	}
	if result, status := s.LatestWebPreview(ctx); status != 200 || result["preview"] != nil {
		t.Fatalf("machine preview wrote a web snapshot: %d %+v", status, result)
	}
	if job := startAndWaitWebPreview(t, s, nil); job.Status != "succeeded" {
		t.Fatalf("initial web preview failed: %+v", job)
	}
	committed, err := s.repo.LatestPreview()
	if err != nil || committed == nil {
		t.Fatalf("expected successful snapshot: %+v %v", committed, err)
	}
	s.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("fixture request failed")
	})
	if job := startAndWaitWebPreview(t, s, nil); job.Status != "failed" || job.PreviewedAt != 0 {
		t.Fatalf("failed scan was reported as successful: %+v", job)
	}
	unchanged, err := s.repo.LatestPreview()
	if err != nil || unchanged == nil || *unchanged != *committed {
		t.Fatalf("failed scan replaced snapshot: %+v %v", unchanged, err)
	}

	automationFakePages(t, s, "Machine-only-GROUP")
	if result, status := s.Preview(ctx, nil); status != 200 {
		t.Fatalf("machine preview failed: %d %+v", status, result)
	}
	unchanged, err = s.repo.LatestPreview()
	if err != nil || unchanged == nil || *unchanged != *committed {
		t.Fatalf("machine preview replaced snapshot: %+v %v", unchanged, err)
	}

	s.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("<p>没有找到种子</p>")), Header: make(http.Header)}, nil
	})
	if job := startAndWaitWebPreview(t, s, nil); job.Status != "succeeded" {
		t.Fatalf("empty scan did not save: %+v", job)
	}
	if rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate); rows == nil || len(rows) != 0 {
		t.Fatalf("empty scan did not replace snapshot with an empty array: %+v", rows)
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)
}

func TestWebAutomationPreviewIgnoresLateOlderCompletion(t *testing.T) {
	s, db := automationFixture(t)
	payload := `{"candidates":[{"id":"1","title":"Newer-GROUP"}],"settings":{}}`
	if saved, err := s.repo.SavePreview(time.Now().Add(time.Hour).UnixNano(), s.now().UnixMilli(), payload); err != nil || !saved {
		t.Fatalf("could not seed newer preview: %v %v", saved, err)
	}
	automationFakePages(t, s, "Older-GROUP")
	if job := startAndWaitWebPreview(t, s, nil); job.Status != "failed" || job.PreviewedAt != 0 {
		t.Fatalf("older scan should not report the newer snapshot as its own: %+v", job)
	}
	rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate)
	if len(rows) != 1 || rows[0].Title != "Newer-GROUP" {
		t.Fatalf("older scan replaced newer: %+v", rows)
	}
	var count int64
	if err := db.Model(&repository.AutomationPreviewRecord{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("preview should use one row: %d %v", count, err)
	}
}

func TestWebAutomationPreviewMergesRunningRequestsAndSurvivesDisconnect(t *testing.T) {
	s, db := automationFixture(t)
	s.migrate = NewMigrateService(nil, nil)
	payload := `{"candidates":[{"id":"17","title":"Previous result"}],"settings":{}}`
	if saved, err := s.repo.SavePreview(1, s.now().Add(-time.Minute).UnixMilli(), payload); err != nil || !saved {
		t.Fatalf("could not seed previous preview: %v %v", saved, err)
	}
	automationFakePages(t, s)
	transport := s.scanner.Client.Transport
	scanning := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		first.Do(func() { close(scanning) })
		select {
		case <-release:
			return transport.RoundTrip(req)
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})
	var unblock sync.Once
	t.Cleanup(func() { unblock.Do(func() { close(release) }) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := map[string]any{"settings": map[string]any{"min_seeders": 4}}
	result, status := s.WebPreview(ctx, body)
	job, ok := result["job"].(automationPreviewJobView)
	if status != 202 || !ok || job.Status != "running" {
		t.Fatalf("preview did not immediately return a running job: %d %+v", status, result)
	}
	cancel()
	select {
	case <-scanning:
	case <-time.After(5 * time.Second):
		t.Fatal("client disconnect stopped the background scan")
	}
	current, status := s.LatestWebPreview(context.Background())
	if active, ok := current["job"].(automationPreviewJobView); status != 200 || !ok ||
		active.Status != "running" || active.Message != "正在读取源站列表" {
		t.Fatalf("scan progress was not available while the source was blocked: %d %+v", status, current)
	}
	if old := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate); len(old) != 1 || old[0].ID != "17" {
		t.Fatalf("running scan replaced the previous result: %+v", old)
	}
	for _, tc := range []struct {
		seeders int
		want    int
	}{{4, 202}, {5, 409}} {
		result, status := s.WebPreview(context.Background(), map[string]any{"min_seeders": tc.seeders})
		got, ok := result["job"].(automationPreviewJobView)
		if status != tc.want || !ok || got.ID != job.ID || got.Status != "running" {
			t.Fatalf("wrong response while a job is running: %d %+v", status, result)
		}
	}
	unblock.Do(func() { close(release) })
	if got := waitWebPreview(t, s, job.ID); got.Status != "succeeded" || got.ProgressText == "" {
		t.Fatalf("disconnected preview did not finish: %+v", got)
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)
}

func TestWebAutomationPreviewStoresOnlyDisplayData(t *testing.T) {
	settings := policy.Defaults()
	settings.SavePath = "/private/path"
	settings.DuplicateDirectory = "/private/duplicates"
	rows := []policy.Candidate{
		{
			ID: "17", Title: "Example", InfoHash: "private_hash", Torrent: []byte("unexported_torrent"),
			DetailURL: "https://example.com/details.php?passkey=private_value&id=17&view=foo#fragment",
		},
		{ID: "18", DetailURL: "https://user:private_value@example.com/details.php?id=18"},
		{ID: "19", DetailURL: "https://example.com/torrents/19?opaque=private_value"},
	}
	snapshot := buildWebPreviewSnapshot(rows, automationSnapshot{Settings: settings})
	if snapshot.Candidates[0].DetailURL != "https://example.com/details.php?id=17" ||
		snapshot.Candidates[1].DetailURL != "" ||
		snapshot.Candidates[2].DetailURL != "https://example.com/torrents/19" {
		t.Fatalf("unsafe preview detail links: %+v", snapshot.Candidates)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"private", "unexported", "\"info_hash\"", "\"save_path\"", "\"duplicate_directory\""} {
		if strings.Contains(string(raw), unwanted) {
			t.Fatalf("unexpected display snapshot data %q in %s", unwanted, raw)
		}
	}
}

func TestAutomationRunChecksSelectedCandidateSitesBeforeCreatingRun(t *testing.T) {
	s, db := automationFixture(t)
	for _, tc := range []struct {
		name string
		body map[string]any
		want int
		hint string
	}{
		{"missing target", map[string]any{"preview_source_site": "zmpt"}, 400, "同时提供"},
		{"invalid source", map[string]any{"preview_source_site": false, "preview_target_site": "novahd"}, 400, "同时提供"},
		{"different source", map[string]any{"preview_source_site": "other", "preview_target_site": "novahd"}, 409, "不一致"},
		{"different target", map[string]any{"preview_source_site": "zmpt", "preview_target_site": "other"}, 409, "不一致"},
		{"missing target digest", map[string]any{"preview_source_digest": "source"}, 400, "声明摘要"},
		{"matching sites", map[string]any{"preview_source_site": "zmpt", "preview_target_site": "novahd"}, 400, "选择原生下载器"},
		{"legacy omitted sites", map[string]any{}, 400, "选择原生下载器"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.body["selected_ids"] = []string{"17"}
			tc.body["enqueue"] = true
			result, status := s.Run(context.Background(), tc.body)
			message, _ := result["message"].(string)
			if status != tc.want || !strings.Contains(message, tc.hint) {
				t.Fatalf("unexpected selected candidate response: %d %+v", status, result)
			}
		})
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)
}

func TestAutomationRunRejectsPreviewWhenSiteOriginChangedWithSameID(t *testing.T) {
	for _, site := range []string{"zmpt", "novahd"} {
		t.Run(site, func(t *testing.T) {
			s, db := automationFixture(t)
			ctx := context.Background()
			automationFakePages(t, s)
			if job := startAndWaitWebPreview(t, s, nil); job.Status != "succeeded" {
				t.Fatalf("web preview failed: %+v", job)
			}
			preview := getWebPreviewFixture(t, s)
			if result, status := s.UpdateSettings(map[string]any{"downloader_id": "qb", "save_path": "/fixture"}); status != 200 {
				t.Fatalf("could not configure fixture downloader: %d %+v", status, result)
			}
			s.downloaderHook = func(string) (automationDownloader, error) { return &automationFakeDownloader{}, nil }
			if err := db.Table("sites").Where("site = ?", site).Update("base_url", "https://changed.example.com").Error; err != nil {
				t.Fatal(err)
			}
			result, status := s.Run(ctx, map[string]any{
				"selected_ids":        []string{"1"},
				"enqueue":             true,
				"preview_source_site": "zmpt", "preview_target_site": "novahd",
				"preview_source_digest": preview["source_digest"], "preview_target_digest": preview["target_digest"],
			})
			message, _ := result["message"].(string)
			if status != 409 || !strings.Contains(message, "站点声明已改变") {
				t.Fatalf("same ID with changed profile was not rejected: %d %+v", status, result)
			}
			assertWebPreviewDidNotWriteExecutionRows(t, db)
		})
	}
}

func getWebPreviewFixture(t *testing.T, s *AutomationService) map[string]any {
	t.Helper()
	result, status := s.LatestWebPreview(context.Background())
	preview, ok := result["preview"].(map[string]any)
	if status != 200 || !ok {
		t.Fatalf("expected persisted preview: %d %+v", status, result)
	}
	return preview
}

func startAndWaitWebPreview(t *testing.T, s *AutomationService, body map[string]any) automationPreviewJobView {
	t.Helper()
	result, status := s.WebPreview(context.Background(), body)
	job, ok := result["job"].(automationPreviewJobView)
	if status != 202 || !ok || job.Status != "running" || job.ID == "" {
		t.Fatalf("web preview was not accepted: %d %+v", status, result)
	}
	return waitWebPreview(t, s, job.ID)
}

func waitWebPreview(t *testing.T, s *AutomationService, id string) automationPreviewJobView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, status := s.LatestWebPreview(context.Background())
		job, ok := result["job"].(automationPreviewJobView)
		if status != 200 || !ok || job.ID != id {
			t.Fatalf("web preview disappeared: %d %+v", status, result)
		}
		if job.Status != "running" {
			if job.Status == "succeeded" {
				preview, ok := result["preview"].(map[string]any)
				if !ok || preview["previewed_at"] != job.PreviewedAt {
					t.Fatalf("completed job and preview timestamps differ: %+v", result)
				}
			}
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("web preview did not complete")
	return automationPreviewJobView{}
}

func assertWebPreviewDidNotWriteExecutionRows(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, model := range []any{&repository.AutomationTask{}, &repository.AutomationQuota{}, &repository.AutomationRun{}, &repository.PublishQueueTask{}} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected execution rows in %T: %d %v", model, count, err)
		}
	}
}
