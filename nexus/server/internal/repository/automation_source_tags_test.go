package repository

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func automationTagOwner(id string) AutomationTask {
	task := automationTestTask(id)
	task.DownloaderID, task.SavePath, task.TorrentPath = "qB", "/downloads", "/app/automation/source.torrent"
	task.InfoHash = strings.Repeat("a", 40)
	task.DownloadAttempted, task.State = true, "succeeded"
	task.SourceQBAddedOn = 123456
	return task
}

func TestAutomationSourceTagRepositoryMigratesLegacyCleanOwner(t *testing.T) {
	repo := automationTestRepo(t)
	now := time.Now()
	legacy := automationTagOwner("legacy")
	legacy.SourceTagsCleaned = true
	complete := automationTagOwner("complete")
	complete.SourceTagsCleaned, complete.SourceTagStatus = true, automationSourceTagCompleted
	for _, task := range []AutomationTask{legacy, complete} {
		if err := repo.db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 模拟升级前已清理临时标签、但还没有状态列的行。
	if err := repo.db.Model(&AutomationTask{}).Where("id = ?", legacy.ID).UpdateColumn("source_tag_status", nil).Error; err != nil {
		t.Fatal(err)
	}
	requireCandidate := func(at time.Time, expected ...string) {
		t.Helper()
		rows, err := repo.AutomationSourceTagCandidates(at)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if !slices.Equal(ids, expected) {
			t.Fatalf("source tag candidates: got %v, want %v", ids, expected)
		}
	}
	requireCandidate(now, legacy.ID)
	claimed, err := repo.ClaimAutomationSourceTags(legacy.ID, "first-tag-write", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.CompleteAutomationSourceTags(claimed, "正在转种", now); err != nil {
		t.Fatal(err)
	}
	if err = repo.CompleteAutomationSourceTags(claimed, "未转种", now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("stale label receipt was accepted: %v", err)
	}
	if err = repo.ReleaseAutomationSourceTags(claimed); err != nil {
		t.Fatal(err)
	}
	requireCandidate(now)
	next := now.Add(automationSourceTagsRetry)
	requireCandidate(next, legacy.ID)
	claimed, err = repo.ClaimAutomationSourceTags(legacy.ID, "second-tag-write", next)
	if err != nil || claimed.SourceTagStatus != "正在转种" || !claimed.SourceTagsCleaned {
		t.Fatalf("last applied label was not recorded: %+v; %v", claimed, err)
	}
	if err = repo.CompleteAutomationSourceTags(claimed, automationSourceTagCompleted, next); err != nil {
		t.Fatal(err)
	}
	if err = repo.ReleaseAutomationSourceTags(claimed); err != nil {
		t.Fatal(err)
	}
	requireCandidate(next.Add(automationSourceTagsRetry))
}

func TestAutomationSourceTagRepositoryEmptyCleanupRequiresNoReceipt(t *testing.T) {
	repo := automationTestRepo(t)
	now := time.Now()
	owner := automationTagOwner("cleanup-only")
	owner.State, owner.SourceQBAddedOn = "already_exists", 0
	if err := repo.db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimAutomationSourceTags(owner.ID, "cleanup-only", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.CompleteAutomationSourceTags(claimed, "未转种", now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("label receipt accepted for unverified qB owner: %v", err)
	}
	if err = repo.CompleteAutomationSourceTags(claimed, "", now); err != nil {
		t.Fatal(err)
	}
	if err = repo.ReleaseAutomationSourceTags(claimed); err != nil {
		t.Fatal(err)
	}
	if rows, err := repo.AutomationSourceTagCandidates(now.Add(automationSourceTagsRetry)); err != nil || len(rows) != 0 {
		t.Fatalf("cleanup-only owner should not be retried: %v; %v", rows, err)
	}
}

func TestAutomationSourceTagRepositoryTargetGroupProjection(t *testing.T) {
	repo := automationTestRepo(t)
	owner := automationTagOwner("owner")
	owner.RunID, owner.Snapshot, owner.SourceComplete = "run", "frozen snapshot", true
	child := owner
	child.ID, child.SourceTaskID, child.Target, child.State = "child", owner.ID, "second", "already_exists"
	child.DownloadAttempted, child.SourceComplete, child.BatchDuplicate = false, false, true
	queueID := int64(100)
	child.QueueID = &queueID
	unrelated := automationTagOwner("unrelated")
	for _, task := range []AutomationTask{owner, child, unrelated} {
		if err := repo.db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.AutomationSourceTagTargets(owner)
	if err != nil || len(rows) != 2 {
		t.Fatalf("target group: %v; %v", rows, err)
	}
	byID := map[string]AutomationTask{rows[0].ID: rows[0], rows[1].ID: rows[1]}
	gotChild := byID[child.ID]
	if !byID[owner.ID].SourceComplete || gotChild.SourceTaskID != owner.ID || gotChild.RunID != owner.RunID ||
		gotChild.InfoHash != owner.InfoHash || gotChild.Target != child.Target || gotChild.State != child.State ||
		!gotChild.BatchDuplicate || gotChild.QueueID == nil || *gotChild.QueueID != queueID || gotChild.Snapshot != "" {
		t.Fatalf("wrong target state or identity evidence: %+v", gotChild)
	}
}
