package repository

import (
	"errors"
	"testing"
	"time"
)

// TestMonthlyScanRetryLeaseAndMonthFence 验证延期、同批租约独占、规则并发修改及跨月停止。
func TestMonthlyScanRetryLeaseAndMonthFence(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Date(2026, 12, 31, 15, 50, 0, 0, time.UTC)
	const rules = `{"enabled":true,"schedule_enabled":true}`
	const legacyMessage = "旧版站点读取失败"
	if err := r.SaveSettings(rules, false, now); err != nil {
		t.Fatal(err)
	}
	key := "monthly:2026-12"
	run := AutomationRun{ID: "monthly", Month: "2026-12", ScheduleKey: &key, Status: "queued", Scheduled: true, Execute: true, Snapshot: "origin"}
	if err := r.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	first, err := r.ClaimRun(run.ID, "initial", now)
	if err != nil {
		t.Fatal(err)
	}
	next := now.Add(2 * time.Minute)
	if err := r.DeferMonthlyScanRetry(first, "本次读取失败，等待重试", 1, now, next); err != nil {
		t.Fatal(err)
	}
	if waiting, err := r.MonthlyScanForRetry(next.Add(-time.Second), legacyMessage); err != nil || waiting != nil {
		t.Fatalf("before deadline: %+v, %v", waiting, err)
	}
	due, err := r.MonthlyScanForRetry(next, legacyMessage)
	if err != nil || due == nil {
		t.Fatalf("retry unavailable at deadline: %+v, %v", due, err)
	}
	if _, err := r.ClaimMonthlyScanRetry(*due, "wrong-rules", "refreshed", "stale rules", legacyMessage, next); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("stale rules accepted: %v", err)
	}
	claimed, err := r.ClaimMonthlyScanRetry(*due, "winner", "refreshed", rules, legacyMessage, next)
	if err != nil || claimed.LeaseToken != "winner" {
		t.Fatalf("retry claim: %+v, %v", claimed, err)
	}
	if _, err := r.ClaimMonthlyScanRetry(*due, "loser", "refreshed", rules, legacyMessage, next); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("second worker claimed retry: %v", err)
	}
	if err := r.DeferMonthlyScanRetry(first, "旧工作者迟到", 2, next, next.Add(time.Minute)); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("old worker replaced fresh lease: %v", err)
	}
	if err := r.SaveSettings(`{"enabled":true,"schedule_enabled":false}`, false, next); err != nil {
		t.Fatal(err)
	}
	task := automationTestTask("new")
	task.Month = run.Month
	if err := r.ReserveForRun(&task, 4, 0, run.ID, claimed.LeaseToken, next, rules); !errors.Is(err, ErrAutomationRetrySettingsChanged) {
		t.Fatalf("retry used changed rules to reserve a task: %v", err)
	}
	end := next.Add(7 * time.Minute)
	if err := r.DeferMonthlyScanRetry(claimed, "次数不应跨月", 2, end, end.Add(2*time.Minute)); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("next Shanghai month accepted: %v", err)
	}
	if stale, err := r.MonthlyScanForRetry(end.Add(time.Hour), legacyMessage); err != nil || stale != nil {
		t.Fatalf("old monthly run reclaimed after month cutoff: %+v, %v", stale, err)
	}
}
