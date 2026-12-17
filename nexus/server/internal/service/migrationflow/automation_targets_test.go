package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// TestAutomationSelectedRunSharesSelectionAcrossTargets 验证后台手选扫描仅核验所选资源，查重和跨站下载历史仍有效。
func TestAutomationSelectedRunSharesSelectionAcrossTargets(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		history bool
	}{
		{name: "first target eligible"},
		{name: "already downloaded for another target", history: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			s, db := automationFixture(t)
			if err := db.Table("sites").Create(map[string]any{
				"site": "13city", "nickname": "Other", "base_url": "https://other.example.com",
				"migration": 2, "group": "", "cookie": "fixture",
			}).Error; err != nil {
				t.Fatal(err)
			}
			if scenario.history {
				past := repository.AutomationTask{ID: "past", Source: "zmpt", SourceID: "1", Target: "unselected-target",
					Month: "2025-11", State: "failed", DownloadAttempted: true}
				if err := db.Create(&past).Error; err != nil {
					t.Fatal(err)
				}
			}
			settings := policy.Defaults()
			settings.TargetSites = []string{"novahd", "13city"}
			settings.DownloaderID, settings.SavePath = "qb-fixture", "/fixture"
			route, err := s.resolveAutomationTargets(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(automationRunSnapshot{Route: route, SelectedIDs: []string{"1", "1", "999"}})
			if err != nil {
				t.Fatal(err)
			}
			run := repository.AutomationRun{ID: "selected", Month: policy.Month(s.now()), Status: "queued", Snapshot: string(raw), Execute: true, Explicit: true}
			if err := s.repo.CreateRun(&run); err != nil {
				t.Fatal(err)
			}
			automationFakePages(t, s)
			fallback := s.scanner.Client.Transport
			requests := make(map[string]int)
			s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
				requests[req.URL.Host+req.URL.Path]++
				switch req.URL.Host {
				case "source.example.com":
					if req.URL.Path == "/torrents.php" {
						return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
							`<a href="/details.php?id=2">Unselected</a><a href="/details.php?id=1">Selected</a>`))}, nil
					}
					if req.URL.Query().Get("id") != "1" {
						t.Fatalf("read missing or unselected source %s", req.URL)
					}
				case "other.example.com":
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
						`<table class="torrents"><tr><td><a href="/details.php?id=91">Existing torrent</a></td></tr></table>`))}, nil
				}
				return fallback.RoundTrip(req)
			})
			fake := &automationFakeDownloader{}
			s.downloaderHook = func(string) (automationDownloader, error) { return fake, nil }
			s.processRuns(ctx, settings)
			runs, err := s.repo.Runs()
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs: %+v, %v", runs, err)
			}
			wantSelected := 1
			if scenario.history {
				wantSelected = 0
			}
			var rows []policy.Candidate
			if err := json.Unmarshal([]byte(runs[0].CandidatesJSON), &rows); err != nil {
				t.Fatal(err)
			}
			if runs[0].Status != "completed" || runs[0].Selected != wantSelected || len(rows) != 1 || rows[0].ID != "1" ||
				rows[0].PreviouslyDownloaded != scenario.history || rows[0].Eligible == scenario.history ||
				len(rows[0].Targets) != 2 || rows[0].Targets[0].Eligible == scenario.history || !rows[0].Targets[1].Duplicate || rows[0].Targets[1].Eligible {
				t.Fatalf("run or candidate evidence changed: %+v, %+v", runs[0], rows)
			}
			if scenario.history && !slices.Equal(rows[0].Targets[0].Reasons, []string{"源种子已下载或正在下载"}) {
				t.Fatalf("verified download history has incorrect reasons: %+v", rows[0].Targets[0])
			}
			if requests["source.example.com/details.php"] != 2 || requests["source.example.com/download.php"] != 2 ||
				requests["target.example.com/torrents.php"] != 1 || requests["other.example.com/torrents.php"] != 1 ||
				fake.calls != wantSelected || fake.adds != 0 {
				t.Fatalf("unexpected scan or downloader requests: %+v, %+v", requests, fake)
			}
		})
	}
}

// TestAutomationMultiTargetPreview 验证真实预览入口分别检查多站且没有登记执行任务。
func TestAutomationMultiTargetPreview(t *testing.T) {
	s, db := automationFixture(t)
	err := db.Table("sites").Create(map[string]any{
		"site": "13city", "nickname": "Other", "base_url": "https://other.example.com",
		"migration": 2, "group": "", "cookie": "secret",
	}).Error
	if err != nil {
		t.Fatal(err)
	}
	automationFakePages(t, s)
	transport := s.scanner.Client.Transport
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "other.example.com" {
			return &http.Response{
				StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("<p>站点返回无法识别的查重结果</p>")),
			}, nil
		}
		return transport.RoundTrip(req)
	})
	if job := startAndWaitWebPreview(t, s, map[string]any{"target_sites": []string{"novahd", "13city"}}); job.Status != "succeeded" {
		t.Fatalf("multi-target preview failed: %+v", job)
	}
	rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate)
	if len(rows) != 1 || !rows[0].Eligible || len(rows[0].Targets) != 2 ||
		rows[0].Targets[0].Site != "novahd" || !rows[0].Targets[0].Eligible ||
		rows[0].Targets[1].Site != "13city" || rows[0].Targets[1].Eligible || !rows[0].Targets[1].Pending {
		t.Fatalf("missing independent destination checks: %+v", rows)
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)
}

// TestAutomationMultiTargetReservationRouting 验证未知结果不可接收且源载荷冲突时整条候选失效。
func TestAutomationMultiTargetReservationRouting(t *testing.T) {
	base := policy.Candidate{ID: "1", InfoHash: strings.Repeat("a", 40), Size: policy.GiB, Eligible: true}
	unknown := base
	unknown.Eligible = false
	unknown.Reasons = []string{"目标已有种子"}
	scans := []automationTargetScan{
		{Site: "first", Err: errors.New("unavailable")},
		{Site: "second", Rows: []policy.Candidate{base}},
		{Site: "third", Rows: []policy.Candidate{unknown}},
	}
	first := siteprofile.Profile{ID: "first", Digest: "first-digest"}
	second := siteprofile.Profile{ID: "second", Digest: "second-digest"}
	third := siteprofile.Profile{ID: "third", Digest: "third-digest"}
	settings := policy.Defaults()
	settings.TargetSites = []string{first.ID, second.ID, third.ID}
	settings.TargetSite = first.ID
	snapshot := automationSnapshot{Settings: settings, Target: first, OtherTargets: []siteprofile.Profile{second, third}}
	rows := combineAutomationTargetScans(scans, settings)
	if len(rows) != 1 || len(rows[0].Targets) != 3 {
		t.Fatalf("wrong source grouping: %+v", rows)
	}
	route, ok := snapshot.forCandidate(rows[0])
	if !ok || route.Target.ID != second.ID || route.Settings.TargetSite != second.ID ||
		len(route.OtherTargets) != 1 || route.OtherTargets[0].ID != first.ID ||
		len(route.DeferredTargets) != 1 || route.DeferredTargets[0] != first.ID {
		t.Fatalf("unknown target must wait and confirmed duplicate must be excluded: %+v", route)
	}
	if len(route.PublishTargets) != 3 || route.PublishTargets[0].ID != first.ID ||
		route.PublishTargets[1].ID != second.ID || route.PublishTargets[2].ID != third.ID ||
		!route.PublishTargets[2].Duplicate || len(route.forTarget(first).PublishTargets) != 0 {
		t.Fatalf("display evidence must preserve selected destinations without changing execution: %+v", route.PublishTargets)
	}
	reordered := snapshot
	reordered.OtherTargets = []siteprofile.Profile{third, second}
	if snapshot.targetDigest() == reordered.targetDigest() || snapshot.forTarget(second).targetDigest() != second.Digest {
		t.Fatal("preview digests do not distinguish ordered target sets or preserve the legacy digest")
	}
	scans[2].Rows[0].InfoHash = strings.Repeat("b", 40)
	conflict := combineAutomationTargetScans(scans, settings)
	if conflict[0].Eligible {
		t.Fatalf("conflicting source payload accepted: %+v", conflict[0])
	}
	for _, target := range conflict[0].Targets {
		if target.Eligible {
			t.Fatalf("conflicting source payload accepted for %s", target.Site)
		}
	}
}
