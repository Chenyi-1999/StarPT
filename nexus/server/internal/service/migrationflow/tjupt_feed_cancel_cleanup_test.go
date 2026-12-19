package migrationflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

func cancellationFixture(t *testing.T, code int) *tjuptCleanupFixture {
	t.Helper()
	f := newTjuptCleanupFixture(t)
	f.disableLow, f.cancelEnabled = true, true
	f.status.Code = &code
	row := f.qb.rows[f.task.Hash]
	row.State = "downloading"
	partial := 0.4244
	row.Progress = &partial
	row.UploadBPS, row.Uploaded = nil, nil
	f.qb.rows[f.task.Hash] = row
	return f
}

func TestTjuptFeedCancelledIndependentOfLowSpeed(t *testing.T) {
	for _, code := range []int{40, 41, 42} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := cancellationFixture(t, code)
			if code != 41 {
				row := f.qb.rows[f.task.Hash]
				done, fast, total := 1.0, int64(100<<20), int64(200<<20)
				row.Progress, row.UploadBPS, row.Uploaded = &done, &fast, &total
				row.State = "uploading"
				if code == 40 {
					row.State = "stoppedUP"
				}
				f.qb.rows[f.task.Hash] = row
				f.disableLow = false
			}
			first := f.sample(t, 15, 120)
			if f.calls != 1 || len(f.qb.removes) != 0 || first.cleanup.pendingCancellation != 1 || !strings.Contains(first.cleanupMessage, "待复核 1 项") {
				t.Fatalf("must wait 15 min: %d %s", f.calls, first.cleanupMessage)
			}
			final := f.sample(t, 1, 120)
			if f.calls != 2 || len(f.qb.removes) != 1 || f.qb.removes[0] != f.task.Hash || final.active != 0 || final.used != 0 || final.cleanup.pendingCancellation != 0 || final.cleanup.removed != 1 {
				t.Fatalf("missing confirmed removal: %v %d %s", f.qb.removes, f.calls, final.cleanupMessage)
			}
			if seen, err := f.feed.repo.SeenSource(context.Background(), f.task.SourceID); err != nil || !seen {
				t.Fatal("source dedupe lost")
			}
		})
	}
}

func TestTjuptFeedCancelledRejectsMixedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*tjuptCleanupFixture)
	}{
		{"changed cancellation reason", func(f *tjuptCleanupFixture) { *f.status.Code = 42 }},
		{"different record", func(f *tjuptCleanupFixture) { f.status.RecordID++ }},
		{"replacement torrent", func(f *tjuptCleanupFixture) { f.status.TorrentID++ }},
		{"previous task", func(f *tjuptCleanupFixture) { f.status.AddedAt = time.Unix(f.task.AddedOn-1, 0) }},
		{"no status", func(f *tjuptCleanupFixture) { f.status.Code = nil }},
		{"API unavailable", func(f *tjuptCleanupFixture) { f.siteErr = errors.New("offline") }},
		{"explicit refusal", func(f *tjuptCleanupFixture) { f.status.CanRetire = false }},
		{"missed reconciliation", func(f *tjuptCleanupFixture) { f.sampleAt += 60 }},
		{"foreign tracker", func(f *tjuptCleanupFixture) {
			r := f.qb.rows[f.task.Hash]
			r.Tracker = "https://other.invalid/announce"
			f.qb.rows[f.task.Hash] = r
		}},
		{"lease lost", func(f *tjuptCleanupFixture) { f.qb.guard = func() error { return errors.New("stopped") } }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cancellationFixture(t, 41)
			f.sample(t, 15, 1)
			tc.change(f)
			result := f.sample(t, 1, 1)
			if result.active != 1 || len(f.qb.removes) != 0 {
				t.Fatal("unsafe removal")
			}
			if f.siteErr != nil || f.status.Code == nil {
				code := 41
				f.status.Code = &code
				f.siteErr = nil
				f.sample(t, 15, 1)
				if len(f.qb.removes) != 0 {
					t.Fatal("old confirmation reused after missing evidence")
				}
			}
		})
	}
	for _, code := range []int{0, 12, 20, 21, 43, 44} {
		f := cancellationFixture(t, code)
		f.sample(t, 16, 1)
		if len(f.qb.removes) != 0 {
			t.Fatalf("unexpected cancellation code %d", code)
		}
	}
}

func TestTjuptFeedCancelledWriteUnconfirmed(t *testing.T) {
	f := cancellationFixture(t, 42)
	f.qb.removeErr = downloaderclient.ErrTjuptFeedUnconfirmed
	cycle := f.sample(t, 34, 1)
	if f.calls != 2 || len(f.qb.removes) != 1 || cycle.active != 1 || cycle.cleanup.uncertain != 1 {
		t.Fatalf("ambiguous removal retried or released: %d %v %+v", f.calls, f.qb.removes, cycle.cleanup)
	}
}

func TestTjuptFeedCancellationDoesNotBypassLowSpeed(t *testing.T) {
	f := newTjuptCleanupFixture(t)
	f.cancelEnabled = true
	f.sample(t, 16, 16)
	if f.calls != 2 || len(f.qb.removes) != 0 {
		t.Fatal("premature low-speed removal or duplicate API query")
	}
	f.sample(t, 1, 16)
	if len(f.qb.removes) != 1 {
		t.Fatal("extra H&R checks reset continuous low speed")
	}
	f = newTjuptCleanupFixture(t)
	f.cancelEnabled = true
	f.sample(t, 15, 1)
	*f.status.Code = 40
	f.sample(t, 15, 1)
	if len(f.qb.removes) != 0 {
		t.Fatal("first affirmative result reused as cancellation")
	}
	f.sample(t, 1, 1)
	if len(f.qb.removes) != 1 {
		t.Fatal("second cancellation not applied")
	}
}

func TestTjuptFeedSharedFilesRemainOwned(t *testing.T) {
	f := cancellationFixture(t, 41)
	f.qb.removeErr = downloaderclient.ErrTjuptFeedStorage
	cycle := f.sample(t, 16, 1)
	if cycle.cleanup.shared != 1 || cycle.active != 1 || !strings.Contains(cycle.cleanupMessage, "归属不明跳过 1 项") {
		t.Fatal(cycle.cleanupMessage)
	}
	rows, err := f.feed.repo.LiveTasks(context.Background(), f.task.Scope)
	if err != nil || len(rows) != 1 || rows[0].State != "started" || rows[0].Cleanup.CancelConfirmedAt != 0 {
		t.Fatalf("must retain and require two new checks: %v %v", rows, err)
	}
}

func TestTjuptFeedOnlyAcceptsDataVolumes(t *testing.T) {
	got := tjuptFileMounts("1 0 0:41 / / rw - overlay overlay rw\n2 1 0:8 /data /app/data rw - ext4 /dev/foo rw\n3 1 0:3 / /proc rw - proc proc rw\n4 1 0:7 /data /mnt/my\\040files ro - ext4 /dev/foo rw")
	if len(got) != 1 || got[0] != "/mnt/my files" {
		t.Fatalf("unsafe mount set %q", got)
	}
}

func TestTjuptFeedCancelLegacySavePathIsBoundToTaskAndScope(t *testing.T) {
	for _, tc := range []struct{ name, approved, scope, want string }{
		{"verified", "saved", "saved", "/old"},
		{"changed downloader", "saved", "changed", ""},
		{"unverified", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cancellationFixture(t, 40)
			f.fileScope = tc.scope
			if err := f.db.Model(&f.task).Where("hash = ?", f.task.Hash).Updates(map[string]any{"verified_save_path": "/old", "verified_path_scope": tc.approved}).Error; err != nil {
				t.Fatal(err)
			}
			f.sample(t, 15, 120)
			if len(f.qb.removes) != 0 {
				t.Fatal("legacy path bypassed second H&R observation")
			}
			f.sample(t, 1, 120)
			if len(f.qb.removes) != 1 || f.qb.removalPath != tc.want {
				t.Fatalf("removal path %q, want %q", f.qb.removalPath, tc.want)
			}
		})
	}
}
