package repository

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAutomationDeletionBlocksFutureReservations 验证无下载的任务也形成跨月、跨路由的禁止重下证据。
func TestAutomationDeletionBlocksFutureReservations(t *testing.T) {
	r := automationTestRepo(t)
	now := time.Now()
	source := automationTestTask("auto-owner")
	source.InfoHash = strings.Repeat("a", 40)
	if err := r.Reserve(&source, 5, 0); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPluginEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := r.BeginAutomationDeletion(source.ID, source, "", "", now); err != nil {
		t.Fatal(err)
	}
	stored, err := r.Task(source.ID)
	if err != nil || stored.State != AutomationStateDeleted {
		t.Fatalf("task not retained as deleted: %v %v", stored.State, err)
	}
	quota, err := r.Quota(source.Month)
	if err != nil || quota.DownloadCount != 0 || quota.Pending != 0 {
		t.Fatalf("unspent reservation retained: %+v %v", quota, err)
	}
	for _, query := range []struct{ source, id, hash string }{
		{source.Source, source.SourceID, strings.Repeat("b", 40)},
		{"other-source", "other-id", strings.ToUpper(source.InfoHash)},
	} {
		seen, err := r.HasDownloadHistory(query.source, query.id, query.hash, source.ID)
		if err != nil || !seen {
			t.Fatalf("excluded task suppressed deletion history: %v %v", seen, err)
		}
		next := automationTestTask("auto-next")
		next.Month, next.Target = "2027-01", "new-target"
		next.Source, next.SourceID, next.InfoHash = query.source, query.id, query.hash
		if err := r.Reserve(&next, 5, 0); !errors.Is(err, ErrAutomationDuplicate) {
			t.Fatalf("cross-route reservation = %v, want duplicate", err)
		}
	}
	if err := r.Cancel(source.ID, now); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("legacy cancel rewrote tombstone: %v", err)
	}
}

// TestAutomationDeletionGroupFence 验证共享下载、原生发布状态与活动租约使用同一事务裁决。
func TestAutomationDeletionGroupFence(t *testing.T) {
	for _, tc := range []struct {
		name, queueStatus      string
		activeLease, shared    bool
		sharedMeta, wantDelete bool
	}{
		{name: "queue and sibling stopped", queueStatus: PublishQueueStatusQueued, wantDelete: true},
		{name: "publish already running", queueStatus: PublishQueueStatusRunning},
		{name: "sibling leased", queueStatus: PublishQueueStatusQueued, activeLease: true},
		{name: "another group uses same source hash", queueStatus: PublishQueueStatusQueued, shared: true},
		{name: "historical task shares source torrent file", queueStatus: PublishQueueStatusQueued, sharedMeta: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := automationTestRepo(t)
			if err := r.db.Exec("CREATE TABLE torrents (hash TEXT, save_path TEXT, downloader_id TEXT, is_hidden INTEGER, hidden_reason TEXT)").Error; err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			owner := automationTestTask("auto-owner")
			owner.InfoHash = strings.Repeat("a", 40)
			owner.QBIdentity = "original-qb-identity"
			owner.State, owner.RunID, owner.DownloadAttempted = AutomationStateSkippedMedia, "run", true
			owner.SavePath, owner.TorrentPath, owner.DownloaderID = "/nas/data", "/ledger/source.torrent", "qb"
			if err := r.Reserve(&owner, 5, 0); err != nil {
				t.Fatal(err)
			}

			queue := PublishQueueTask{Status: tc.queueStatus, Trigger: "automation"}
			if err := r.db.Create(&queue).Error; err != nil {
				t.Fatal(err)
			}
			child := owner
			child.ID, child.Target, child.SourceTaskID = "auto-child", "target2", owner.ID
			child.State, child.QueueID, child.DownloadAttempted = "queued_publish", &queue.ID, false
			if tc.activeLease {
				child.LeaseUntil = now.Add(time.Minute).UnixMilli()
			}
			if err := r.db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}

			if tc.shared {
				other := automationTestTask("auto-shared")
				other.InfoHash = owner.InfoHash
				other.State, other.DownloadAttempted = "downloading", true
				if err := r.db.Create(&other).Error; err != nil {
					t.Fatal(err)
				}
			}

			if tc.sharedMeta {
				history := automationTestTask("historical-source")
				history.State, history.TorrentPath = AutomationStateDeleted, strings.ToUpper(owner.TorrentPath)
				if err := r.db.Create(&history).Error; err != nil {
					t.Fatal(err)
				}
			}

			const contentPath = "/nas/data/Movie"
			if tc.wantDelete {
				staleOwner := owner
				staleOwner.QBIdentity = "stale-qb-identity"
				if err := r.BeginAutomationDeletion(child.ID, staleOwner, "qb-fingerprint", contentPath, now); !errors.Is(err, ErrAutomationDeleteUnsafe) {
					t.Fatalf("authorized deletion against stale qB identity: %v", err)
				}
			}
			err := r.BeginAutomationDeletion(child.ID, owner, "qb-fingerprint", contentPath, now)
			if (err == nil) != tc.wantDelete {
				t.Fatalf("delete begin=%v, want success %v", err, tc.wantDelete)
			}
			if !tc.wantDelete {
				stored, _ := r.Task(owner.ID)
				if stored.State != owner.State || stored.SourceDeleteContentPath != "" {
					t.Fatalf("blocked deletion updated task: %+v", stored)
				}
				if err := r.db.Take(&queue, queue.ID).Error; err != nil || queue.Status != tc.queueStatus {
					t.Fatalf("blocked deletion updated queue: %+v %v", queue, err)
				}
				return
			}
			for _, id := range []string{owner.ID, child.ID} {
				row, err := r.Task(id)
				if err != nil || row.State != AutomationStateDeleting || row.SourceDeleteContentPath != contentPath ||
					row.SourceDeleteAccepted || row.TorrentPath != owner.TorrentPath {
					t.Fatalf("unexpected deletion state: %+v %v", row, err)
				}
			}
			if err := r.db.Take(&queue, queue.ID).Error; err != nil || queue.Status != PublishQueueStatusCancelled {
				t.Fatalf("queue not stopped: %+v %v", queue, err)
			}
			owner.SourceDeleteContentPath = contentPath
			if err := r.CompleteAutomationDeletion(owner, "qb-fingerprint", now); !errors.Is(err, ErrAutomationFence) {
				t.Fatalf("completed without qB acknowledgement: %v", err)
			}
			if err := r.MarkAutomationDeletionAccepted(owner.ID, "qb-fingerprint"); err != nil {
				t.Fatal(err)
			}
			if err := r.CompleteAutomationDeletion(owner, "changed-downloader", now); !errors.Is(err, ErrAutomationFence) {
				t.Fatalf("used wrong downloader receipt: %v", err)
			}
			wrongPath := owner
			wrongPath.SourceDeleteContentPath = "/nas/data/Other"
			if err := r.CompleteAutomationDeletion(wrongPath, "qb-fingerprint", now); !errors.Is(err, ErrAutomationFence) {
				t.Fatalf("used wrong frozen content path: %v", err)
			}
			if err := r.db.Model(&child).UpdateColumn("source_delete_content_path", wrongPath.SourceDeleteContentPath).Error; err != nil {
				t.Fatal(err)
			}
			if err := r.CompleteAutomationDeletion(owner, "qb-fingerprint", now); !errors.Is(err, ErrAutomationFence) {
				t.Fatalf("completed with conflicting child path: %v", err)
			}
			if err := r.db.Model(&child).UpdateColumn("source_delete_content_path", contentPath).Error; err != nil {
				t.Fatal(err)
			}
			if err := r.CompleteAutomationDeletion(owner, "qb-fingerprint", now); err != nil {
				t.Fatal(err)
			}
			if err := r.CompleteAutomationDeletion(owner, "qb-fingerprint", now); err != nil {
				t.Fatalf("readback with already cleared torrent path is not idempotent: %v", err)
			}
			for _, id := range []string{owner.ID, child.ID} {
				stored, err := r.Task(id)
				if err != nil || stored.State != AutomationStateDeleted || stored.TorrentPath != "" ||
					stored.InfoHash != owner.InfoHash || stored.SourceID != owner.SourceID {
					t.Fatalf("missing deletion or retained history: %+v %v", stored, err)
				}
			}
			quota, err := r.Quota(owner.Month)
			if err != nil || quota.DownloadCount != 1 || quota.Bytes != owner.Size || quota.Pending != 0 {
				t.Fatalf("download history or pending quota changed incorrectly: %+v %v", quota, err)
			}
			next := automationTestTask("auto-next")
			next.InfoHash, next.Month, next.Target = owner.InfoHash, "2027-01", "new-target"
			if err := r.Reserve(&next, 5, 0); !errors.Is(err, ErrAutomationDuplicate) {
				t.Fatalf("cross-route reservation = %v, want duplicate", err)
			}
		})
	}
}

// TestAutomationDeletionContentPathMigration 验证旧任务没有路径时仍可读取，且不能按未知位置完成删除。
func TestAutomationDeletionContentPathMigration(t *testing.T) {
	r := automationTestRepo(t)
	if err := r.db.Exec("ALTER TABLE automation_tasks DROP COLUMN source_delete_content_path").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.db.Exec("INSERT INTO automation_tasks (id, state, source_delete_downloader, source_delete_accepted) VALUES (?, ?, ?, ?)",
		"legacy-deleting", AutomationStateDeleting, "qb-fingerprint", true).Error; err != nil {
		t.Fatal(err)
	}
	r, err := NewAutomationRepository(&Store{DB: r.db, DBType: "sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := r.Task("legacy-deleting")
	if err != nil || legacy.SourceDeleteContentPath != "" || legacy.State != AutomationStateDeleting || !legacy.SourceDeleteAccepted {
		t.Fatalf("legacy deletion evidence changed: %+v %v", legacy, err)
	}
	if err := r.CompleteAutomationDeletion(legacy, "qb-fingerprint", time.Now()); !errors.Is(err, ErrAutomationFence) {
		t.Fatalf("completed with unknown frozen path: %v", err)
	}
	legacy.SourceDeleteContentPath = "/nas/data/private"
	body, err := json.Marshal(legacy)
	if err != nil || strings.Contains(string(body), legacy.SourceDeleteContentPath) {
		t.Fatalf("frozen path exposed to API: %s %v", body, err)
	}
}
