package migrationflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"gorm.io/gorm"
)

func monthlyRetryFixture(t *testing.T) (*AutomationService, *gorm.DB, policy.Settings, *automationFakeDownloader) {
	t.Helper()
	s, db := automationFixture(t)
	target, err := s.profiles.Resolve("novahd")
	if err != nil {
		t.Fatal(err)
	}
	target.AnnounceHosts = []string{"announce.target.example.com"}
	profile, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&repository.SiteProfileRow{ID: target.ID, Origin: target.BaseURL, Revision: target.Revision, JSON: string(profile)}).Error; err != nil {
		t.Fatal(err)
	}
	d := &automationFakeDownloader{options: downloaderclient.AutomationDownloadOptions{
		Categories: []downloaderclient.AutomationDownloadCategory{{Name: "新分类", SavePath: "/new"}},
	}}
	s.downloaderHook = func(string) (automationDownloader, error) { return d, nil }
	settings := policy.Defaults()
	settings.Enabled, settings.ScheduleEnabled, settings.AutoPublish = true, true, true
	settings.DownloaderID, settings.SavePath, settings.MonthlyLimit = "fixture-qb", "/old", 2
	return s, db, settings, d
}

func saveMonthlyRetrySettings(t *testing.T, s *AutomationService, settings policy.Settings) {
	t.Helper()
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.repo.SaveSettings(string(raw), !settings.Enabled, s.now()); err != nil {
		t.Fatal(err)
	}
}

// TestMonthlyScanRetryResumesLegacyRun 验证旧失败记录沿用原运行与发布额度，按当前分类登记新任务。
func TestMonthlyScanRetryResumesLegacyRun(t *testing.T) {
	s, db, settings, d := monthlyRetryFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	previous := settings
	previous.MonthlyLimit = 1
	previous.AutoPublish = false
	route, err := s.resolveAutomationTargets(ctx, previous)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := json.Marshal(automationRunSnapshot{Route: route, SourcePathResolved: true})
	if err != nil {
		t.Fatal(err)
	}
	month := policy.Month(now)
	key := "monthly:" + month
	failed := repository.AutomationRun{
		ID: "monthly", ScheduleKey: &key, Month: month, Scheduled: true, Execute: true, Status: "failed",
		CreatedAt: now.Add(-72 * time.Hour).UnixMilli(), FinishedAt: now.Add(-48 * time.Hour).UnixMilli(), Selected: 1,
		Snapshot: string(snapshot), Message: acquireautomation.ReadTransportFailureMessage,
	}
	if err := s.repo.CreateRun(&failed); err != nil {
		t.Fatal(err)
	}
	queue := repository.PublishQueueTask{Status: repository.PublishQueueStatusSuccess, Trigger: "automation"}
	if err := db.Create(&queue).Error; err != nil {
		t.Fatal(err)
	}
	existing := repository.AutomationTask{
		ID: "existing", RunID: failed.ID, Month: month, Source: "zmpt", SourceID: "99", Target: "novahd",
		SavePath: "/old", State: "succeeded", PublishAttempted: true, PublishMonth: month,
		PublishConfirmedAt: failed.FinishedAt, QueueID: &queue.ID, Snapshot: string(snapshot),
	}
	if err := db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	settings.SourceDownloadCategory, settings.SourceUseCategoryPath = "新分类", true
	saveMonthlyRetrySettings(t, s, settings)
	calls := automationFakePages(t, s)
	serverTransport := s.scanner.Client.Transport
	paused := settings
	paused.ScheduleEnabled = false
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "target.example.com" {
			saveMonthlyRetrySettings(t, s, paused)
		}
		return serverTransport.RoundTrip(req)
	})
	s.processRuns(ctx, settings)
	var parked repository.AutomationRun
	if err := db.Take(&parked, "id = ?", failed.ID).Error; err != nil || parked.Status != "queued" ||
		parked.Selected != failed.Selected || parked.ScanRetryCount == 0 {
		t.Fatalf("concurrent schedule change consumed the monthly scan: %+v, %v", parked, err)
	}
	s.processRuns(ctx, paused)
	if *calls != 4 {
		t.Fatalf("paused run performed %d requests, wanted 4", *calls)
	}
	saveMonthlyRetrySettings(t, s, settings)
	s.scanner.Client.Transport = serverTransport
	s.processRuns(ctx, settings)
	var runs []repository.AutomationRun
	if err := db.Find(&runs).Error; err != nil || len(runs) != 1 || runs[0].ID != failed.ID ||
		runs[0].Status != repository.AutomationRunWaitingQuota || runs[0].Selected != 2 || runs[0].NextRetryAt != 0 {
		t.Fatalf("monthly run not resumed in place: %+v, %v", runs, err)
	}
	var reserved repository.AutomationTask
	if err := db.Take(&reserved, "id <> ?", existing.ID).Error; err != nil || reserved.State != "reserved" ||
		reserved.SavePath != "/new" || reserved.RunID != failed.ID || d.adds != 0 || *calls != 8 {
		t.Fatalf("recovered scan did not use current category and preserve read-only scanning: %+v, %v", reserved, err)
	}
	var reservedRoute automationSnapshot
	if json.Unmarshal([]byte(reserved.Snapshot), &reservedRoute) != nil ||
		reservedRoute.Settings.SourceDownloadCategory != settings.SourceDownloadCategory ||
		!reservedRoute.Settings.AutoPublish || reservedRoute.Settings.MonthlyLimit != 2 {
		t.Fatalf("candidate did not use newly saved rules: %+v", reservedRoute.Settings)
	}
	if old, err := s.repo.Task(existing.ID); err != nil || old.State != existing.State || old.Snapshot != existing.Snapshot || old.SavePath != existing.SavePath {
		t.Fatalf("recovery rewrote the old task: %+v, %v", old, err)
	}
	if quota, err := s.repo.Quota(month); err != nil || quota.Published != 1 || quota.Pending != 1 {
		t.Fatalf("recovery did not count old confirmations: %+v, %v", quota, err)
	}
	s.processRuns(ctx, settings)
	if *calls != 8 {
		t.Fatalf("completed scan read the site again: %d requests", *calls)
	}
}

// TestMonthlyScanRetryBackoffAndTerminalFailure 验证退避持久化、生效前不读站与凭据错误停止重试。
func TestMonthlyScanRetryBackoffAndTerminalFailure(t *testing.T) {
	s, db, settings, _ := monthlyRetryFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	saveMonthlyRetrySettings(t, s, settings)
	result, status := s.run(ctx, map[string]any{}, true)
	if status != http.StatusAccepted {
		t.Fatalf("could not create monthly scan: %d, %v", status, result)
	}
	reads := 0
	responseCode := http.StatusTooManyRequests
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/torrents.php" {
			t.Fatalf("unexpected %s %s", req.Method, req.URL)
		}
		reads++
		return &http.Response{StatusCode: responseCode, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	s.processRuns(ctx, settings)
	var run repository.AutomationRun
	if err := db.Take(&run).Error; err != nil || run.Status != "failed" || run.ScanRetryCount != 1 ||
		run.NextRetryAt != now.Add(2*time.Minute).UnixMilli() || reads != 1 {
		t.Fatalf("retry not scheduled after HTTP 429: %+v, reads %d, %v", run, reads, err)
	}
	now = now.Add(119 * time.Second)
	s.processRuns(ctx, settings)
	if reads != 1 {
		t.Fatalf("scan retried before deadline: %d", reads)
	}
	now = now.Add(time.Second)
	if err := s.repo.SetPluginEnabled(false); err != nil {
		t.Fatal(err)
	}
	s.processRuns(ctx, settings)
	if reads != 1 {
		t.Fatal("disabled plugin reclaimed the scan")
	}
	if err := s.repo.SetPluginEnabled(true); err != nil {
		t.Fatal(err)
	}
	paused := settings
	paused.ScheduleEnabled = false
	saveMonthlyRetrySettings(t, s, paused)
	s.processRuns(ctx, paused)
	if reads != 1 {
		t.Fatal("paused schedule reclaimed the scan")
	}
	changed := settings
	changed.DownloaderID = "different-downloader"
	saveMonthlyRetrySettings(t, s, changed)
	s.processRuns(ctx, changed)
	if reads != 1 {
		t.Fatal("scheduled run followed a different downloader")
	}
	saveMonthlyRetrySettings(t, s, settings)
	responseCode = http.StatusBadGateway
	s.processRuns(ctx, settings)
	if err := db.Take(&run).Error; err != nil || run.ScanRetryCount != 2 ||
		run.NextRetryAt != now.Add(4*time.Minute).UnixMilli() || reads != 2 {
		t.Fatalf("next delay did not grow after HTTP 502: %+v, reads %d, %v", run, reads, err)
	}
	now = now.Add(4 * time.Minute)
	responseCode = http.StatusForbidden
	s.processRuns(ctx, settings)
	if err := db.Take(&run).Error; err != nil || run.Status != "failed" || run.NextRetryAt != 0 ||
		run.ScanRetryCount != 0 || run.Message != "站点返回状态 403" || reads != 3 {
		t.Fatalf("configuration/credential failure was not terminal: %+v, reads %d, %v", run, reads, err)
	}
	now = now.Add(time.Hour)
	s.processRuns(ctx, settings)
	if reads != 3 {
		t.Fatalf("permanent read failure was retried: %d", reads)
	}
}

// TestMonthlyScanRetriesWhenPartialResultsAreAlreadyDownloading 验证已下载候选不会掩盖其他详情的临时读取故障。
func TestMonthlyScanRetriesWhenPartialResultsAreAlreadyDownloading(t *testing.T) {
	s, db, settings, downloader := monthlyRetryFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	saveMonthlyRetrySettings(t, s, settings)
	result, status := s.run(ctx, map[string]any{}, true)
	if status != http.StatusAccepted {
		t.Fatalf("could not create monthly scan: %d, %v", status, result)
	}
	downloader.status.Found = true
	automationFakePages(t, s)
	serverTransport := s.scanner.Client.Transport
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Host == "source.example.com" && req.URL.Path == "/torrents.php":
			body := `<a href="/details.php?id=1">Already downloading</a><a href="/details.php?id=2">Temporary failure</a>`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		case req.URL.Host == "source.example.com" && req.URL.Query().Get("id") == "2":
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		default:
			return serverTransport.RoundTrip(req)
		}
	})
	s.processRuns(ctx, settings)
	var run repository.AutomationRun
	if err := db.Take(&run).Error; err != nil || run.Status != "failed" || run.Selected != 0 ||
		run.NextRetryAt != now.Add(2*time.Minute).UnixMilli() || downloader.calls != 1 {
		t.Fatalf("temporary failure was masked by the existing qB torrent: %+v, qB calls=%d, %v", run, downloader.calls, err)
	}
}
