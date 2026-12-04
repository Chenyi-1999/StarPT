package migrationflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

type automationBatchDownloader struct {
	automationFakeDownloader
	statuses map[string]downloaderclient.AutomationTorrentStatus
}

func (d *automationBatchDownloader) TorrentStatus(hash string) (downloaderclient.AutomationTorrentStatus, error) {
	d.calls++
	return d.statuses[hash], nil
}

// TestZmptExplicitRunWorksWithoutIYUU 确认未配置 IYUU 也能为织梦登记冻结的执行任务。
func TestZmptExplicitRunWorksWithoutIYUU(t *testing.T) {
	s, db := automationFixture(t)
	if err := db.Table("sites").Where("site = ?", "zmpt").Update("base_url", "https://zmpt.cc").Error; err != nil {
		t.Fatal(err)
	}
	target, err := s.profiles.Resolve("novahd")
	if err != nil {
		t.Fatal(err)
	}
	target.AnnounceHosts = []string{"announce.target.example.com"}
	profileJSON, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	profile := repository.SiteProfileRow{ID: target.ID, Origin: target.BaseURL, Revision: target.Revision, JSON: string(profileJSON)}
	if err := db.Create(&profile).Error; err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"downloader_id": "qb-fixture", "save_path": "/fixture", "batch_size": 2, "batch_interval_seconds": 5}
	if result, status := s.UpdateSettings(settings); status != 200 {
		t.Fatalf("could not configure fixture: %d %+v", status, result)
	}
	d := &automationFakeDownloader{}
	s.downloaderHook = func(string) (automationDownloader, error) { return d, nil }

	result, status := s.Run(context.Background(), map[string]any{
		"selected_ids": []string{"17"}, "preview_source_site": "zmpt", "preview_target_site": "novahd",
	})
	run, ok := result["run"].(repository.AutomationRun)
	if status != 202 || !ok || !run.Execute || !run.Explicit || run.Status != "queued" {
		t.Fatalf("expected executable queued run without any IYUU configuration: %d %+v", status, result)
	}
	var snapshot automationRunSnapshot
	if err := json.Unmarshal([]byte(run.Snapshot), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !usesAutomationBatches(snapshot.Route) || snapshot.Route.Settings.BatchSize != 2 ||
		snapshot.Route.Settings.BatchIntervalSeconds != 5 || run.NextBatchAt != 0 ||
		len(snapshot.SelectedIDs) != 1 || snapshot.SelectedIDs[0] != "17" || d.calls != 0 || d.adds != 0 {
		t.Fatalf("expected frozen selection and batch size with no qB runtime changes: %+v", snapshot)
	}
}

// TestAutomationBatchTimerWakesAtSecondResolution 确认短间隔不会被常规 30 秒轮询吞掉。
func TestAutomationBatchTimerWakesAtSecondResolution(t *testing.T) {
	s, _ := automationFixture(t)
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.repo.SaveSettings(`{"enabled":true,"downloader_id":"qb-fixture","save_path":"/fixture"}`, false, now); err != nil {
		t.Fatal(err)
	}
	run := repository.AutomationRun{ID: "wake-early", Month: policy.Month(now), Execute: true, Status: "batch_active", NextBatchAt: now.Add(3 * time.Second).UnixMilli()}
	if err := s.repo.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	if delay := s.automationTickDelay(time.Time{}); delay != 3*time.Second {
		t.Fatalf("scheduled after %v instead of the stored 3-second deadline", delay)
	}
	now = now.Add(3 * time.Second)
	if delay := s.automationTickDelay(time.Time{}); delay != 0 {
		t.Fatalf("restart with overdue batch waited %v", delay)
	}
	if delay := s.automationTickDelay(now); delay != automationPollInterval {
		t.Fatalf("non-progressing deadline caused repeated immediate ticks: %v", delay)
	}
}

// TestAutomationZeroIntervalRequestsImmediateContinuation 确认零间隔续批会立即通知调度循环。
func TestAutomationZeroIntervalRequestsImmediateContinuation(t *testing.T) {
	s, _ := automationFixture(t)
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.repo.SaveSettings(`{"enabled":true,"downloader_id":"qb-fixture","save_path":"/fixture"}`, false, now); err != nil {
		t.Fatal(err)
	}
	run := repository.AutomationRun{
		ID: "zero-interval", Month: policy.Month(now), Execute: true, Status: "batch_active",
		Snapshot: `{"route":{"settings":{"batch_size":20},"source":{"base_url":"https://zmpt.cc"}}}`,
	}
	if err := s.repo.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	if !s.processAutomationBatches(context.Background(), policy.Settings{Enabled: true}) {
		t.Fatal("zero interval did not request an immediate worker tick")
	}
	rows, err := s.repo.PendingRuns()
	if err != nil || len(rows) != 1 || rows[0].ID != run.ID || rows[0].NextBatchAt != 0 {
		t.Fatalf("zero interval did not requeue directly: %+v, %v", rows, err)
	}
}

// TestZmptBatchWaitsForDownloadsAndResumesLegacyRows migrates waiting_batch without a lookup or a fabricated verdict.
func TestZmptBatchWaitsForDownloadsAndResumesLegacyRows(t *testing.T) {
	s, db := automationFixture(t)
	if err := db.Table("sites").Where("site = ?", "zmpt").Update("base_url", "https://zmpt.cc").Error; err != nil {
		t.Fatal(err)
	}
	settings := policy.Defaults()
	settings.Enabled = true
	settings.DownloaderID = "qb-fixture"
	settings.SavePath = "/fixture/downloads"
	rawSettings, _ := json.Marshal(settings)
	now := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.repo.SaveSettings(string(rawSettings), false, now); err != nil {
		t.Fatal(err)
	}
	source, target, err := s.resolve(settings)
	if err != nil {
		t.Fatal(err)
	}
	route := automationSnapshot{Settings: settings, Source: *source, Target: *target}
	rawRun, _ := json.Marshal(automationRunSnapshot{Route: route})
	rawRoute, _ := json.Marshal(route)
	run := repository.AutomationRun{ID: "batch-fixture", Month: policy.Month(now), Execute: true, Status: "batch_active", Selected: 5, Snapshot: string(rawRun)}
	if err := s.repo.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	fake := &automationBatchDownloader{statuses: map[string]downloaderclient.AutomationTorrentStatus{}}
	fake.complete = true
	s.downloaderHook = func(id string) (automationDownloader, error) {
		if id != settings.DownloaderID {
			t.Fatalf("another downloader was used: %s", id)
		}
		return fake, nil
	}
	for letter, state := range map[string]string{
		"a": repository.AutomationStateWaitingBatch, "b": repository.AutomationStateWaitingBatch, "c": "downloading",
		"d": repository.AutomationStateDuplicateCleanup, "e": "needs_review",
	} {
		hash := strings.Repeat(letter, 40)
		row := repository.AutomationTask{ID: letter, RunID: run.ID, Month: run.Month, State: state,
			Source: source.ID, Target: target.ID, SourceID: letter, InfoHash: hash, SavePath: settings.SavePath,
			DownloadAttempted: true, BatchCheck: true, Snapshot: string(rawRoute), DownloaderID: settings.DownloaderID,
			BatchRetryAt: now.Add(time.Hour).UnixMilli(), PublishAttempted: letter == "e"}
		if letter == "d" {
			row.BatchCheckedAt, row.BatchDuplicate = now.Add(-time.Hour).UnixMilli(), true
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if letter == "a" || letter == "c" {
			fake.statuses[hash] = downloaderclient.AutomationTorrentStatus{Found: true, Hash: hash, Progress: 1, ProgressKnown: true, SavePath: row.SavePath}
		}
	}
	s.processAutomationBatches(context.Background(), settings)
	if fake.calls != 0 {
		t.Fatal("batch source data was queried before all downloads ended")
	}
	if err := db.Model(&repository.AutomationTask{}).Where("id = ?", "c").Update("state", repository.AutomationStateWaitingBatch).Error; err != nil {
		t.Fatal(err)
	}
	s.processAutomationBatches(context.Background(), settings)
	for id, state := range map[string]string{"a": "preparing", "b": repository.AutomationStateWaitingBatch, "c": "preparing",
		"d": repository.AutomationStateDuplicateCleanup, "e": "needs_review"} {
		row, err := s.repo.Task(id)
		if err != nil || row.State != state || row.BatchDuplicate != (id == "d") ||
			(row.BatchCheckedAt > 0) != (id == "d") || row.PublishAttempted != (id == "e") {
			t.Fatalf("unexpected task %s state=%s checked=%d err=%v", id, row.State, row.BatchCheckedAt, err)
		}
		if id == "a" && row.BatchRetryAt != 0 {
			t.Fatal("legacy retry timer was not cleared on handoff")
		}
	}
	if pending, err := s.repo.BatchCleanupPending(run.ID, now); err != nil || !pending {
		t.Fatalf("confirmed historical duplicate should be handled before other publishes: %v %v", pending, err)
	}
	duplicate, err := s.repo.Claim("d", "cleanup-fixture", now)
	if err != nil {
		t.Fatal(err)
	}
	s.finishBatchDuplicate(duplicate, route)
	if pending, err := s.repo.BatchCleanupPending(run.ID, now); err != nil || pending {
		t.Fatalf("handled duplicate should no longer delay other tasks: %v %v", pending, err)
	}
	var queued int64
	if err := db.Model(&repository.PublishQueueTask{}).Count(&queued).Error; err != nil || queued != 0 || fake.adds != 0 {
		t.Fatalf("batch handoff attempted an external write: %d %v", queued, err)
	}
}

// TestAutomationActiveProgressShowsConcurrentTasksAndQBSample 覆盖进度快照、活跃过滤和实际派单顺序。
func TestAutomationActiveProgressShowsConcurrentTasksAndQBSample(t *testing.T) {
	s, db := automationFixture(t)
	now := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	settings := policy.Defaults()
	settings.Enabled = true
	settings.DownloaderID = "qb"
	settings.SavePath = "/downloads"
	settingsJSON, _ := json.Marshal(settings)
	if err := s.repo.SaveSettings(string(settingsJSON), false, now); err != nil {
		t.Fatal(err)
	}
	source, target, err := s.resolve(settings)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := json.Marshal(automationSnapshot{Settings: settings, Source: *source, Target: *target})
	for _, task := range []repository.AutomationTask{
		{ID: "big", State: "reserved", Size: 5 * policy.GiB},
		{ID: "small", State: "reserved", Size: policy.GiB},
		{ID: "downloading", State: "downloading", Size: 2 * policy.GiB},
		{ID: "closed", State: "succeeded"},
	} {
		task.SourceID, task.Source, task.Target = task.ID, source.ID, target.ID
		task.Snapshot, task.DownloaderID, task.SavePath = string(snapshot), settings.DownloaderID, settings.SavePath
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
	}
	work, err := s.repo.WorkTasks()
	if err != nil || len(work) != 3 || work[1].ID != "small" || work[2].ID != "big" {
		t.Fatalf("unexpected task dispatch order: %v, %v", len(work), err)
	}
	fake := &automationFakeDownloader{status: downloaderclient.AutomationTorrentStatus{
		Found: true, SavePath: settings.SavePath, Progress: 0.42, ProgressKnown: true, AmountLeft: 42,
	}}
	s.downloaderHook = func(string) (automationDownloader, error) { return fake, nil }
	claimed, err := s.repo.Claim("downloading", "progress-lease", now)
	if err != nil {
		t.Fatal(err)
	}
	s.advanceTask(context.Background(), claimed)
	result, status := s.ListActiveTasks(context.Background())
	rows, ok := result["tasks"].([]repository.AutomationTaskProgress)
	if status != 200 || !ok || len(rows) != 3 || rows[0].ID != "downloading" ||
		rows[0].DownloadProgress == nil || *rows[0].DownloadProgress != 0.42 || fake.adds != 0 {
		t.Fatalf("unexpected dashboard task snapshot: %+v, %d", result, status)
	}
}
