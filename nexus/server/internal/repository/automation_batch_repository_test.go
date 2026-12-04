package repository

import (
	"errors"
	"testing"
	"time"
)

func TestAutomationBatchWaitsForDownloadsAndFencesHandoff(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 10, 5, 2, 0, 0, 0, time.UTC)
	if err := r.SaveSettings(`{"enabled":true}`, false, now); err != nil {
		t.Fatal(err)
	}
	run := AutomationRun{ID: "run", Month: "2026-10", Status: "batch_active", Execute: true}
	if err := r.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	first := automationTestTask("first")
	first.RunID, first.BatchCheck, first.DownloadAttempted, first.State = run.ID, true, true, AutomationStateWaitingBatch
	first.BatchRetryAt = now.Add(time.Hour).UnixMilli()
	second := automationTestTask("second")
	second.RunID, second.BatchCheck, second.DownloadAttempted, second.State = run.ID, true, true, "downloading"
	for _, task := range []*AutomationTask{&first, &second} {
		if err := r.Reserve(task, 2, 1); err != nil {
			t.Fatal(err)
		}
	}
	if count, err := r.ReservedForCurrentBatch(run); err != nil || count != 2 {
		t.Fatalf("interrupted scan could exceed batch size: %d, %v", count, err)
	}
	previous := run
	previous.Selected = 1
	if count, err := r.ReservedForCurrentBatch(previous); err != nil || count != 1 {
		t.Fatalf("previous batch was counted again: %d, %v", count, err)
	}
	if rows, err := r.WaitingBatchTasks(run.ID, now); err != nil || len(rows) != 0 {
		t.Fatalf("batch opened before all downloads ended: %v, %v", rows, err)
	}
	if _, err := r.Claim(first.ID, "single", now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("individual worker acquired a batch-only task: %v", err)
	}
	worker, err := r.Claim(second.ID, "download-worker", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Advance(worker.ID, worker.LeaseToken, worker.State, map[string]any{"state": AutomationStateWaitingBatch}, now); err != nil {
		t.Fatal(err)
	}
	if err = r.Release(worker.ID, worker.LeaseToken); err != nil {
		t.Fatal(err)
	}

	rows, err := r.WaitingBatchTasks(run.ID, now)
	if err != nil || len(rows) != 2 {
		t.Fatalf("complete batch unavailable: %v, %v", rows, err)
	}
	if _, err = r.ClaimBatchTasks(rows[:1], "short-batch", now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("partial batch was claimed: %v", err)
	}
	stale, err := r.ClaimBatchTasks(rows, "first-batch-worker", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.ClaimBatchTasks(rows, "second-batch-worker", now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("live batch lease overwritten: %v", err)
	}
	later := now.Add(16 * time.Minute)
	claimed, err := r.ClaimBatchTasks(rows, "current-worker", later)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.PrepareBatchTask(stale[0], later); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("expired worker advanced a task: %v", err)
	}
	if err = r.PrepareBatchTask(claimed[0], later); err != nil {
		t.Fatal(err)
	}
	// An already confirmed duplicate from an older deployment is kept out of media preparation.
	if err = r.db.Model(&AutomationTask{}).Where("id = ?", claimed[1].ID).
		Updates(map[string]any{"batch_duplicate": true, "batch_checked_at": now.UnixMilli()}).Error; err != nil {
		t.Fatal(err)
	}
	if err = r.PrepareBatchTask(claimed[1], later); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("confirmed duplicate was advanced: %v", err)
	}
	if err = r.Advance(claimed[1].ID, claimed[1].LeaseToken, claimed[1].State,
		map[string]any{"state": AutomationStateDuplicateCleanup}, later); err != nil {
		t.Fatal(err)
	}
	if err = r.Release(claimed[1].ID, claimed[1].LeaseToken); err != nil {
		t.Fatal(err)
	}
	q, err := r.Quota(run.Month)
	if err != nil || q.Published != 0 || q.Pending != 1 || q.Bytes != first.Size+second.Size {
		t.Fatalf("preparing task counted as published or duplicate still holds a slot: %+v, %v", q, err)
	}
	if resumed, err := r.ResumeBatchRun(run, later, 0); err != nil || resumed {
		t.Fatalf("unfinished batch resumed: %v, %v", resumed, err)
	}
	cleanup, err := r.Claim(claimed[1].ID, "cleanup", later)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Advance(cleanup.ID, cleanup.LeaseToken, cleanup.State, map[string]any{"duplicate_cleanup_attempted": true}, later); err != nil {
		t.Fatal(err)
	}
	if err = r.Cancel(cleanup.ID, later); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("cancellation raced an irreversible cleanup: %v", err)
	}
	preparing, err := r.Claim(claimed[0].ID, "media-worker", later)
	if err != nil || preparing.State != "preparing" || preparing.BatchCheckedAt != 0 || preparing.BatchDuplicate || preparing.BatchRetryAt != 0 {
		t.Fatalf("handoff should discard old backoff without inventing a check: %+v, %v", preparing, err)
	}
	if err = r.Advance(preparing.ID, preparing.LeaseToken, preparing.State, map[string]any{"state": "failed"}, later); err != nil {
		t.Fatal(err)
	}
	if err = r.SaveSettings(`{"enabled":false}`, true, later); err != nil {
		t.Fatal(err)
	}
	if resumed, err := r.ResumeBatchRun(run, later, 0); err != nil || resumed {
		t.Fatalf("paused zero-interval batch resumed: %v, %v", resumed, err)
	}
	if err = r.SaveSettings(`{"enabled":true}`, false, later); err != nil {
		t.Fatal(err)
	}
	if resumed, err := r.ResumeBatchRun(run, later, 0); err != nil || !resumed {
		t.Fatalf("settled batch did not resume the same run: %v, %v", resumed, err)
	}
	if resumed, err := r.ResumeBatchRun(run, later, 0); err != nil || resumed {
		t.Fatalf("same batch was queued twice: %v, %v", resumed, err)
	}
}

func TestAutomationBatchIntervalSurvivesRestartAndFencesResume(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	if err := r.SaveSettings(`{"enabled":true}`, false, now); err != nil {
		t.Fatal(err)
	}
	run := AutomationRun{ID: "delayed", Month: "2026-12", Status: "batch_active", Execute: true, Selected: 1}
	if err := r.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	task := automationTestTask("delayed-source")
	task.RunID, task.Month, task.BatchCheck, task.State = run.ID, run.Month, true, "preparing"
	if err := r.Reserve(&task, 10, 0); err != nil {
		t.Fatal(err)
	}
	interval := 5 * time.Second
	deadline := now.Add(interval)
	if resumed, err := r.ResumeBatchRun(run, now, interval); err != nil || resumed {
		t.Fatalf("unfinished batch advanced: %v, %v", resumed, err)
	}
	if wake, err := r.NextBatchWakeAt(now, time.Time{}); err != nil || wake != 0 {
		t.Fatalf("unfinished batch started a countdown: %d, %v", wake, err)
	}
	setState := func(state string) {
		t.Helper()
		if err := r.db.Model(&AutomationTask{}).Where("id = ?", task.ID).Update("state", state).Error; err != nil {
			t.Fatal(err)
		}
	}
	setState("failed")
	if resumed, err := r.ResumeBatchRun(run, now, interval); err != nil || resumed {
		t.Fatalf("settled batch bypassed the interval: %v, %v", resumed, err)
	}
	if resumed, err := r.ResumeBatchRun(run, now.Add(time.Second), interval); err != nil || resumed {
		t.Fatalf("old batch data was unexpectedly resumed: %v, %v", resumed, err)
	}
	restarted, err := NewAutomationRepository(&Store{DB: r.db})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := restarted.BatchRuns()
	if err != nil || len(rows) != 1 || rows[0].NextBatchAt != deadline.UnixMilli() {
		t.Fatalf("restarted worker lost or extended the deadline: %+v, %v", rows, err)
	}
	delayed := rows[0]
	early := deadline.Add(-time.Millisecond)
	if wake, err := restarted.NextBatchWakeAt(early, time.Time{}); err != nil || wake != delayed.NextBatchAt {
		t.Fatalf("worker did not find the persisted deadline: %d, %v", wake, err)
	}
	if _, err = restarted.ClaimRun(run.ID, "early", early); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("scanner bypassed the batch deadline: %v", err)
	}
	if resumed, err := restarted.ResumeBatchRun(delayed, early, interval); err != nil || resumed {
		t.Fatalf("batch resumed before its deadline: %v, %v", resumed, err)
	}
	setState("preparing")
	if resumed, err := restarted.ResumeBatchRun(delayed, deadline, interval); err != nil || resumed {
		t.Fatalf("batch resumed while an earlier task was retried: %v, %v", resumed, err)
	}
	if wake, err := restarted.NextBatchWakeAt(deadline, time.Time{}); err != nil || wake != 0 {
		t.Fatalf("retried earlier task caused a busy wake: %d, %v", wake, err)
	}
	setState("failed")
	if err := restarted.SaveSettings(`{"enabled":false}`, true, deadline); err != nil {
		t.Fatal(err)
	}
	if resumed, err := restarted.ResumeBatchRun(delayed, deadline, interval); err != nil || resumed {
		t.Fatalf("paused rules advanced the batch: %v, %v", resumed, err)
	}
	if err := restarted.SaveSettings(`{"enabled":true}`, false, deadline); err != nil {
		t.Fatal(err)
	}
	if err := restarted.SetPluginEnabled(false); err != nil {
		t.Fatal(err)
	}
	if resumed, err := restarted.ResumeBatchRun(delayed, deadline, interval); err != nil || resumed {
		t.Fatalf("disabled plugin advanced the batch: %v, %v", resumed, err)
	}
	if err := restarted.SetPluginEnabled(true); err != nil {
		t.Fatal(err)
	}
	if resumed, err := restarted.ResumeBatchRun(delayed, deadline, interval); err != nil || !resumed {
		t.Fatalf("eligible batch did not resume at its deadline: %v, %v", resumed, err)
	}
	if resumed, err := restarted.ResumeBatchRun(delayed, deadline, interval); err != nil || resumed {
		t.Fatalf("same batch advanced twice: %v, %v", resumed, err)
	}
	claimed, err := restarted.ClaimRun(run.ID, "resumed", deadline)
	if err != nil || claimed.NextBatchAt != 0 || claimed.Selected != run.Selected {
		t.Fatalf("next scan retained an old cooldown or lost its selection: %+v, %v", claimed, err)
	}
}

func TestAutomationBatchIntervalDoesNotCrossShanghaiMonth(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 12, 31, 15, 59, 59, 0, time.UTC)
	if err := r.SaveSettings(`{"enabled":true}`, false, now); err != nil {
		t.Fatal(err)
	}
	run := AutomationRun{ID: "month-end-batch", Month: "2026-12", Status: "batch_active", Execute: true}
	if err := r.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	if resumed, err := r.ResumeBatchRun(run, now, 2*time.Second); err != nil || resumed {
		t.Fatalf("prior month batch unexpectedly requeued: %v, %v", resumed, err)
	}
	var stored AutomationRun
	if err := r.db.First(&stored, "id = ?", run.ID).Error; err != nil || stored.Status != "completed" || stored.NextBatchAt != 0 {
		t.Fatalf("expired continuation left a stale wakeup: %+v, %v", stored, err)
	}
}

func TestAutomationPublicationQuotaTracksShanghaiMonthAcrossRoutes(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 10, 31, 17, 0, 0, 0, time.UTC)
	if err := r.SaveSettings(`{"enabled":true,"auto_publish":true,"monthly_limit":1}`, false, now); err != nil {
		t.Fatal(err)
	}
	old := automationTestTask("old-month")
	old.State = "ready"
	newer := automationTestTask("current-month")
	newer.Month, newer.Target, newer.State = "2026-11", "new-destination", "ready"
	oldQueue := enqueueAutomationQuotaFixture(t, r, old, now)
	newQueue := enqueueAutomationQuotaFixture(t, r, newer, now)
	if err := r.BeginPublish(oldQueue.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := r.BeginPublish(newQueue.ID, now); !errors.Is(err, ErrAutomationQuota) {
		t.Fatalf("in-flight prior-month upload bypassed the current-month cap: %v", err)
	}
	if err := r.PublishOutcome(oldQueue.ID, AutomationStateAlreadyExists, "", "", now); err != nil {
		t.Fatal(err)
	}
	if err := r.BeginPublish(newQueue.ID, now); err != nil {
		t.Fatalf("confirmed existing torrent did not release the slot: %v", err)
	}
	if err := r.PublishOutcome(newQueue.ID, "published", "https://target.example/details.php?id=1", "", now); err != nil {
		t.Fatal(err)
	}
	seeding, err := r.Claim(newer.ID, "seeding-check", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(seeding.ID, seeding.LeaseToken, seeding.State, map[string]any{"state": "needs_review"}, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		month     string
		published int64
	}{{old.Month, 0}, {newer.Month, 1}} {
		q, err := r.Quota(tc.month)
		if err != nil || q.Published != tc.published || q.Pending != 0 || q.Bytes != old.Size {
			t.Fatalf("wrong monthly accounting %s: %+v, %v", tc.month, q, err)
		}
	}
	replacement := automationTestTask("rejected-after-success")
	replacement.Month = newer.Month
	if err := r.Reserve(&replacement, 1, 0); !errors.Is(err, ErrAutomationQuota) {
		t.Fatalf("actual publish did not consume the monthly count: %v", err)
	}
}

func TestRetryReopensCompletedBatchWithoutChangingItsAuthorization(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	run := AutomationRun{ID: "settled-batch", Month: "2026-10", Status: "completed", Selected: 2}
	if err := r.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	task := automationTestTask("predownload-retry")
	task.RunID, task.BatchCheck, task.State = run.ID, true, AutomationStateWaitingTarget
	if err := r.Reserve(&task, 10, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(task.ID, now); err != nil {
		t.Fatal(err)
	}
	active, err := r.BatchRuns()
	if err != nil || len(active) != 1 || active[0].ID != run.ID || active[0].Selected != 2 || active[0].Execute || active[0].Explicit {
		t.Fatalf("manual retry lost the task's batch or expanded run authorization: %+v, %v", active, err)
	}
}

func enqueueAutomationQuotaFixture(t *testing.T, r *AutomationRepository, task AutomationTask, now time.Time) PublishQueueTask {
	t.Helper()
	if err := r.Reserve(&task, 1, 0); err != nil {
		t.Fatal(err)
	}
	claimed, err := r.Claim(task.ID, "lease-"+task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	queue := PublishQueueTask{TaskID: "queue-" + task.ID, Status: PublishQueueStatusRunning, Trigger: "automation"}
	if err = r.Enqueue(claimed, &queue, now); err != nil {
		t.Fatal(err)
	}
	return queue
}
