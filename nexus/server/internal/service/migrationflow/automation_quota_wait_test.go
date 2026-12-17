package migrationflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// TestMonthlyQuotaWaitAndResume 复现 69 条回执加 1 条未知，覆盖旧记录、旧月来源、并发提交及原地续扫。
func TestMonthlyQuotaWaitAndResume(t *testing.T) {
	s, db, settings, d := monthlyRetryFixture(t)
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	settings.MonthlyLimit = 70
	saveMonthlyRetrySettings(t, s, settings)
	ctx := context.Background()
	route, err := s.resolveAutomationTargets(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(automationRunSnapshot{Route: route})
	month := policy.Month(now)
	key := "monthly:" + month
	plan := repository.AutomationRun{ID: "original", Month: month, ScheduleKey: &key, Status: "completed", Scheduled: true, Execute: true,
		Message: "扫描结束，本月发布名额已满或已预留", FinishedAt: now.Add(-time.Hour).UnixMilli(), Snapshot: string(raw), Selected: 43}
	if err = s.repo.CreateRun(&plan); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		item := repository.AutomationTask{ID: fmt.Sprintf("prior-%d", i), RunID: plan.ID, Source: "zmpt", Target: "novahd", SourceID: fmt.Sprint(i + 100),
			Month: month, State: "succeeded", PublishMonth: month, PublishAttempted: true, DownloadAttempted: true, UpdatedAt: now.UnixMilli(), PublishConfirmedAt: now.UnixMilli()}
		if i < 4 {
			item.Month = "2026-11"
		}
		queue := repository.PublishQueueTask{Trigger: "automation", Status: repository.PublishQueueStatusSuccess}
		if i == 69 {
			item.State, item.PublishConfirmedAt, queue.Status = "needs_review", 0, repository.PublishQueueStatusFailed
		}
		if err = db.Create(&queue).Error; err != nil {
			t.Fatal(err)
		}
		item.QueueID = &queue.ID
		if err = db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
	}
	calls := automationFakePages(t, s)
	for i := 0; i < 3; i++ {
		s.scanTick(ctx)
	}
	plans, err := s.repo.Runs()
	if err != nil || len(plans) != 1 || plans[0].Status != "waiting_quota" || plans[0].FinishedAt != 0 || plans[0].Selected != 43 || *calls != 0 {
		t.Fatalf("unexpected waiting plan %#v, calls %d, err %v", plans, *calls, err)
	}
	if _, code := s.Run(ctx, map[string]any{"enqueue": true}); code != http.StatusConflict {
		t.Fatalf("no slot: %d", code)
	}
	review, err := s.repo.ReviewTasks()
	if err != nil || len(review) != 1 || !review[0].CanConfirmUnpublished {
		t.Fatalf("missing action: %+v, %v", review, err)
	}
	row := review[0]
	if _, code := s.ConfirmUnpublished(ctx, row.ID, row.UpdatedAt-1); code != 409 {
		t.Fatalf("stale decision: %d", code)
	}
	if q, err := s.repo.Quota(month); err != nil || q.Published != 69 || q.Pending != 1 {
		t.Fatalf("pending %+v: %v", q, err)
	}
	if _, code := s.ConfirmUnpublished(ctx, row.ID, row.UpdatedAt); code != 200 {
		t.Fatalf("close: %d", code)
	}
	if _, code := s.ConfirmUnpublished(ctx, row.ID, row.UpdatedAt); code != 409 {
		t.Fatalf("repeat close: %d", code)
	}
	if q, err := s.repo.Quota(month); err != nil || q.Published != 69 || q.Pending != 0 {
		t.Fatalf("released %+v: %v", q, err)
	}
	paused := settings
	paused.ScheduleEnabled = false
	saveMonthlyRetrySettings(t, s, paused)
	s.scanTick(ctx)
	if *calls != 0 {
		t.Fatalf("paused plan scanned")
	}
	saveMonthlyRetrySettings(t, s, settings)
	for i := 0; i < 3; i++ {
		s.scanTick(ctx)
	}
	plans, err = s.repo.Runs()
	if err != nil || len(plans) != 1 || plans[0].ID != plan.ID || plans[0].Selected != 44 || *calls != 4 || d.adds != 0 {
		t.Fatalf("did not resume once, runs=%+v calls=%d adds=%d err=%v", plans, *calls, d.adds, err)
	}
	item, err := s.repo.Task(row.ID)
	if err != nil || item.State != "failed" || !item.PublishAttempted || item.QueueID == nil {
		t.Fatalf("lost attempt %+v %v", item, err)
	}
	if _, code := s.Retry(row.ID); code != 409 {
		t.Fatal("old submission could retry")
	}
	if err := s.repo.CheckPublishEvidence([]string{item.Source}, []string{item.SourceID}, nil, []string{item.Target}, 0); err == nil {
		t.Fatal("old submission lost duplicate protection")
	}
	var reserved repository.AutomationTask
	if err = db.Take(&reserved, "state = ?", "reserved").Error; err != nil || reserved.SourceID != "1" || reserved.RunID != plan.ID {
		t.Fatalf("replacement %+v %v", reserved, err)
	}
	if q, err := s.repo.Quota(month); err != nil || q.Published != 69 || q.Pending != 1 {
		t.Fatalf("replacement usage %+v: %v", q, err)
	}
}

// TestSlowScanDoesNotBlockSourceReadback 用阻塞的只读站点模拟慢扫描，另一轮仍能确认 qB 的原下载。
func TestSlowScanDoesNotBlockSourceReadback(t *testing.T) {
	s, db, task := automationSourceReadbackFixture(t, "", 100)
	qb := completedSourceReadbackQB(task)
	qb.serve(t, s, task)
	var frozen automationSnapshot
	if err := json.Unmarshal([]byte(task.Snapshot), &frozen); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(automationRunSnapshot{Route: frozen})
	run := repository.AutomationRun{ID: "slow", Status: "queued", Month: task.Month, Snapshot: string(raw)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	go func() { defer close(done); s.scanTick(ctx) }()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("scan did not start")
	}
	s.Tick(context.Background())
	got, err := s.repo.Task(task.ID)
	cancel()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("scan did not stop")
	}
	if err != nil || got.State != "preparing" || !got.SourceComplete || qb.queries.Load() < 2 {
		t.Fatalf("readback blocked by list request: %+v %v", got, err)
	}
}

// TestMonthlyQuotaInterruptedBatch 扫描在登记首条后退出，重领时既不能吞掉半批也不能再读站点。
func TestMonthlyQuotaInterruptedBatch(t *testing.T) {
	for _, status := range []string{"scanning", "queued", "next month", "changed downloader", "live lease"} {
		t.Run(status, func(t *testing.T) { assertMonthlyQuotaBatchHandoff(t, status) })
	}
}

func assertMonthlyQuotaBatchHandoff(t *testing.T, status string) {
	s, db, settings, _ := monthlyRetryFixture(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := db.Table("sites").Where("site = ?", "zmpt").Update("base_url", "https://zmpt.cc").Error; err != nil {
		t.Fatal(err)
	}
	settings.MonthlyLimit = 1
	settings.BatchSize = 5
	saveMonthlyRetrySettings(t, s, settings)
	ctx := context.Background()
	route, err := s.resolveAutomationTargets(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(automationRunSnapshot{Route: route})
	month := policy.Month(now)
	key := "monthly:" + month
	run := repository.AutomationRun{ID: "interrupted", Month: month, ScheduleKey: &key, Snapshot: string(raw), Scheduled: true, Execute: true, Status: "scanning", LeaseToken: "expired", LeaseUntil: now.Add(-time.Minute).UnixMilli(), ScanRetryCount: 1}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if status == "queued" {
		if err := s.repo.PauseRunLeased(run, run.Selected); err != nil {
			t.Fatal(err)
		}
	}
	task := repository.AutomationTask{ID: "half", RunID: run.ID, Month: month, Source: "zmpt", Target: "novahd", SourceID: "109", BatchCheck: true, State: repository.AutomationStateWaitingBatch}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	switch status {
	case "next month":
		now = time.Date(2026, 12, 31, 16, 1, 0, 0, time.UTC) // 上海次月 00:01，新计划尚未到点
	case "changed downloader":
		settings.DownloaderID = "new-provider"
		saveMonthlyRetrySettings(t, s, settings)
	case "live lease":
		now = now.Add(-2 * time.Minute)
	}
	calls := automationFakePages(t, s)
	s.scanTick(ctx)
	runs, err := s.repo.Runs()
	if status == "live lease" {
		if err != nil || len(runs) != 1 || runs[0].Status != "scanning" || runs[0].LeaseToken != run.LeaseToken || *calls != 0 {
			t.Fatalf("took over live lease: %+v %v", runs, err)
		}
		return
	}
	if err != nil || len(runs) != 1 || runs[0].Status != "batch_active" || runs[0].Selected != 1 || runs[0].LeaseToken != "" || *calls != 0 {
		t.Fatalf("batch handoff %#v, calls %d, err %v", runs, *calls, err)
	}
	if status == "changed downloader" {
		// 半批结束后的第一次候选读取也必须重新匹配当前规则。
		if err := db.Model(&task).Update("state", "failed").Error; err != nil {
			t.Fatal(err)
		}
		if requeued, err := s.repo.ResumeBatchRun(runs[0], now, 0); err != nil || !requeued {
			t.Fatalf("handoff not complete: %v %v", requeued, err)
		}
		s.scanTick(ctx)
		if *calls != 0 {
			t.Fatalf("scanned via replaced downloader: %d", *calls)
		}
		var n int64
		if err := db.Model(&repository.AutomationTask{}).Count(&n).Error; err != nil || n != 1 {
			t.Fatalf("unexpected reservations: %d %v", n, err)
		}
	}
}

// TestMonthlyQuotaLegacyBeforeFirstTick 覆盖首次运行前占位已经释放及不应重新打开的计划。
func TestMonthlyQuotaLegacyBeforeFirstTick(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		full          bool
		wantStatus    string
		wantCalls     int
	}{
		{"released", "扫描结束，本月发布名额已满或已预留", false, repository.AutomationRunWaitingQuota, 4},
		{"successful", "扫描结束，本月发布名额已满或已预留", true, "completed", 0},
		{"finished for other reason", "扫描范围内暂无符合规则且可新增的候选", false, "completed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, settings, d := monthlyRetryFixture(t)
			now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			settings.MonthlyLimit = 1
			saveMonthlyRetrySettings(t, s, settings)
			ctx := context.Background()
			route, err := s.resolveAutomationTargets(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(automationRunSnapshot{Route: route})
			month := policy.Month(now)
			key := "monthly:" + month
			run := repository.AutomationRun{ID: "legacy", Month: month, ScheduleKey: &key, Snapshot: string(raw), Scheduled: true, Execute: true, Status: "completed", Message: tc.message, FinishedAt: now.Add(-time.Hour).UnixMilli(), CandidatesJSON: "[{}]"}
			if err = db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			if tc.full {
				queue := repository.PublishQueueTask{Trigger: "automation", Status: repository.PublishQueueStatusSuccess}
				if err = db.Create(&queue).Error; err != nil {
					t.Fatal(err)
				}
				task := repository.AutomationTask{ID: "proof", RunID: run.ID, Month: month, State: "succeeded", PublishAttempted: true, QueueID: &queue.ID}
				if err = db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
			}
			calls := automationFakePages(t, s)
			s.scanTick(ctx)
			s.scanTick(ctx)
			summary, code := s.RunSummary(ctx)
			runs := summary["runs"].([]repository.AutomationRun)
			q := summary["quota"].(repository.AutomationQuota)
			if code != 200 || len(runs) != 1 || runs[0].ID != run.ID || runs[0].Status != tc.wantStatus || *calls != tc.wantCalls || d.adds != 0 {
				t.Fatalf("runs=%+v, calls=%d, adds=%d, code=%d", runs, *calls, d.adds, code)
			}
			if runs[0].CandidatesJSON != "" || runs[0].Snapshot != "" || q.Month != month {
				t.Fatalf("heavy summary %+v", summary)
			}
			if tc.full && (q.Published != 1 || runs[0].Message != "本月发布数已达到上限") {
				t.Fatalf("confirmed status %+v", summary)
			}
			if !tc.full && tc.wantCalls > 0 && (q.Pending != 1 || q.Published != 0) {
				t.Fatalf("did not reserve once %+v", summary)
			}
			if full, err := s.repo.Runs(); err != nil || full[0].CandidatesJSON == "" || full[0].Snapshot == "" {
				t.Fatal("summary changed full history")
			}
		})
	}
}
