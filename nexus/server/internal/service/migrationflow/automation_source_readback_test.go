package migrationflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"gorm.io/gorm"
)

const automationReadbackTracker = "https://zmpt.cc/announce.php"

func automationSourceReadbackFixture(t *testing.T, runStatus string, priorReceipt int64) (*AutomationService, *gorm.DB, repository.AutomationTask) {
	t.Helper()
	s, db := automationFixture(t)
	if err := db.Table("sites").Where("site = ?", "zmpt").Update("base_url", "https://zmpt.cc").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	settings := policy.Defaults()
	settings.Enabled, settings.DownloaderID, settings.SavePath = true, "qb-fixture", "/nas/seed"
	source, target, err := s.resolve(settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.AnnounceHosts) != 0 {
		t.Fatal("fixture must exercise a legacy frozen source without an explicit tracker list")
	}
	storeSettings, _ := json.Marshal(settings)
	if err := s.repo.SaveSettings(string(storeSettings), false, now); err != nil {
		t.Fatal(err)
	}
	info := "d6:lengthi1e4:name4:test12:piece lengthi1e6:pieces20:012345678901234567897:privatei1ee"
	torrent := []byte(fmt.Sprintf("d8:announce%d:%s4:info%se", len(automationReadbackTracker), automationReadbackTracker, info))
	meta, err := acquirefetch.ParseTorrentMeta(torrent)
	if err != nil {
		t.Fatal(err)
	}
	torrentPath := filepath.Join(t.TempDir(), "auto-owned.torrent")
	if err := os.WriteFile(torrentPath, torrent, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := automationSnapshot{Settings: settings, Source: *source, Target: *target}
	raw, _ := json.Marshal(snapshot)
	task := repository.AutomationTask{
		ID: "auto-owned", Source: source.ID, Target: target.ID, SourceID: "157391",
		Month: policy.Month(now), Size: meta.Size, State: "needs_review", Message: repository.AutomationSourceAddReviewMessage,
		Snapshot: string(raw), DownloaderID: settings.DownloaderID, SavePath: settings.SavePath,
		TorrentPath: torrentPath, InfoHash: meta.InfoHash, DownloadAttempted: true,
		SourceQBAddedOn: priorReceipt, SourceTagsCleaned: true,
		// 本组测试走正常轮询来验证源种回读，独立的标签同步尚未到期。
		SourceTagsRetryAt: now.Add(time.Hour).UnixMilli(),
	}
	if runStatus != "" {
		task.BatchCheck, task.RunID = true, "original-batch"
		batchSnapshot, _ := json.Marshal(automationRunSnapshot{Route: snapshot})
		run := repository.AutomationRun{ID: task.RunID, Month: task.Month, Status: runStatus,
			Snapshot: string(batchSnapshot), Execute: true, Selected: 1}
		if err := s.repo.CreateRun(&run); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	s.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		t.Error("source-add readback bypassed the existing pipeline and contacted a tracker website")
		return nil, fmt.Errorf("unexpected tracker request")
	})
	return s, db, task
}

type sourceReadbackQB struct {
	addedOn    int64
	qbPath     string
	tags       string
	progress   float64
	files      string
	tracker    string
	missing    bool
	beforeLast func()
	queries    atomic.Int32
}

func (q *sourceReadbackQB) serve(t *testing.T, s *AutomationService, task repository.AutomationTask) {
	t.Helper()
	var replyCount atomic.Int32
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("source readback attempted qB write: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.3.1")
		case "/api/v2/torrents/info":
			q.queries.Add(1)
			if r.URL.Query().Get("hashes") != task.InfoHash {
				t.Error("queried an unrelated source hash")
			}
			if q.missing {
				_, _ = io.WriteString(w, "[]")
				return
			}
			if replyCount.Add(1) == 2 && q.beforeLast != nil {
				q.beforeLast()
			}
			_, _ = fmt.Fprintf(w, `[{"hash":%q,"added_on":%d,"save_path":%q,"tags":%q,"state":"stalledUP","progress":%g,"amount_left":0}]`,
				task.InfoHash, q.addedOn, q.qbPath, q.tags, q.progress)
		case "/api/v2/torrents/files", "/api/v2/torrents/trackers":
			if r.URL.Query().Get("hash") != task.InfoHash {
				t.Error("queried an unrelated source hash")
			}
			if r.URL.Path == "/api/v2/torrents/files" {
				_, _ = io.WriteString(w, q.files)
			} else {
				_, _ = fmt.Fprintf(w, `[{"url":%q,"status":2}]`, q.tracker)
			}
		default:
			t.Errorf("unexpected qB route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(qb.Close)
	s.downloaderHook = func(id string) (automationDownloader, error) {
		if id != task.DownloaderID {
			t.Fatalf("unexpected downloader: %s", id)
		}
		return downloaderclient.Downloader{Type: "qbittorrent", Host: qb.URL, APIKey: "fixture-token"}, nil
	}
}

func completedSourceReadbackQB(task repository.AutomationTask) *sourceReadbackQB {
	return &sourceReadbackQB{
		addedOn: 100, qbPath: task.SavePath, tags: "自动转种", progress: 1,
		files: `[{"progress":1,"priority":1}]`, tracker: automationReadbackTracker,
	}
}

// TestAutomationSourceAddReadbackCompletion 经实际后台轮询恢复同一次下载和批次，验证全程没有 qB 写请求。
func TestAutomationSourceAddReadbackCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, batch, extraTag string
		receipt               int64
	}{
		{name: "legacy receipt after tag cleanup", receipt: 100},
		{name: "task ownership marker before receipt saved", extraTag: ", starpt-auto-owned"},
		{name: "existing active batch", batch: "batch_active", receipt: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, task := automationSourceReadbackFixture(t, tc.batch, tc.receipt)
			qb := completedSourceReadbackQB(task)
			qb.tags += tc.extraTag
			qb.serve(t, s, task)

			s.Tick(context.Background())
			got, err := s.repo.Task(task.ID)
			if err != nil || got.State != "preparing" || !got.SourceComplete || got.SourceQBAddedOn != 100 ||
				got.DownloadProgress == nil || *got.DownloadProgress != 1 || got.RunID != task.RunID ||
				got.QueueID != nil || !got.DownloadAttempted || got.PublishAttempted || got.LeaseToken != "" {
				t.Fatalf("source did not advance through its original normal flow: %+v, %v", got, err)
			}
			if qb.queries.Load() < 2 {
				t.Fatal("qB ownership was not validated before and after file and tracker inspection")
			}
			var tasks, queue, quota int64
			db.Model(&repository.AutomationTask{}).Count(&tasks)
			db.Model(&repository.PublishQueueTask{}).Count(&queue)
			db.Model(&repository.AutomationQuota{}).Count(&quota)
			if tasks != 1 || queue != 0 || quota != 0 {
				t.Fatalf("source recovery created tasks, publish queue or reservations: %d/%d/%d", tasks, queue, quota)
			}
		})
	}
}

// TestAutomationSourceAddReadbackFences 不在缺少归属证据、文件完整度或当前租约时继续。
func TestAutomationSourceAddReadbackFences(t *testing.T) {
	for _, tc := range []struct {
		name, run, wantState string
		reconfigure          func(*testing.T, *AutomationService, *gorm.DB, repository.AutomationTask, *sourceReadbackQB)
		neverQuery           bool
	}{
		{name: "missing from qB", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.missing = true
		}},
		{name: "download still incomplete", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.progress = 0.75
		}},
		{name: "file skipped in qB", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.files = `[{"progress":1,"priority":0}]`
		}},
		{name: "same hash replaced in qB", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.addedOn = 101
		}},
		{name: "wrong save directory", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.qbPath = "/other"
		}},
		{name: "different tracker", reconfigure: func(_ *testing.T, _ *AutomationService, _ *gorm.DB, _ repository.AutomationTask, q *sourceReadbackQB) {
			q.tracker = "https://other.example.com/announce"
		}},
		{name: "publication already attempted", neverQuery: true, reconfigure: func(t *testing.T, _ *AutomationService, db *gorm.DB, task repository.AutomationTask, _ *sourceReadbackQB) {
			if err := db.Model(&task).UpdateColumn("publish_attempted", true).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "completed batch stays closed", run: "completed", neverQuery: true},
		{name: "plugin disabled", neverQuery: true, reconfigure: func(t *testing.T, s *AutomationService, _ *gorm.DB, _ repository.AutomationTask, _ *sourceReadbackQB) {
			if err := s.SetPluginEnabled(context.Background(), false); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "other owned download", neverQuery: true, reconfigure: func(t *testing.T, _ *AutomationService, db *gorm.DB, task repository.AutomationTask, _ *sourceReadbackQB) {
			task.ID, task.SourceID, task.State = "other-job", "2", "failed"
			if err := db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "cancelled while qB queried", wantState: "cancelled", reconfigure: func(t *testing.T, s *AutomationService, _ *gorm.DB, task repository.AutomationTask, q *sourceReadbackQB) {
			q.beforeLast = func() {
				if err := s.repo.Cancel(task.ID, s.now()); err != nil {
					t.Error(err)
				}
			}
		}},
		{name: "lease taken while qB queried", reconfigure: func(t *testing.T, _ *AutomationService, db *gorm.DB, task repository.AutomationTask, q *sourceReadbackQB) {
			q.beforeLast = func() {
				if err := db.Model(&task).UpdateColumn("lease_token", "other-worker").Error; err != nil {
					t.Error(err)
				}
			}
		}},
		{name: "batch ends while qB queried", run: "batch_active", reconfigure: func(t *testing.T, _ *AutomationService, db *gorm.DB, task repository.AutomationTask, q *sourceReadbackQB) {
			q.beforeLast = func() {
				if err := db.Model(&repository.AutomationRun{}).Where("id = ?", task.RunID).UpdateColumn("status", "completed").Error; err != nil {
					t.Error(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, task := automationSourceReadbackFixture(t, tc.run, 100)
			qb := completedSourceReadbackQB(task)
			if tc.reconfigure != nil {
				tc.reconfigure(t, s, db, task, qb)
			}
			qb.serve(t, s, task)
			s.Tick(context.Background())

			wantState := "needs_review"
			if tc.wantState != "" {
				wantState = tc.wantState
			}
			row, err := s.repo.Task(task.ID)
			if err != nil || row.State != wantState || row.SourceComplete || row.SourceQBAddedOn != task.SourceQBAddedOn || row.QueueID != nil {
				t.Fatalf("source recovery did not respect the review boundary: %+v, %v", row, err)
			}
			queries := qb.queries.Load()
			if (queries == 0) != tc.neverQuery {
				t.Fatalf("unexpected number of exact-hash qB reads: %d", queries)
			}
			s.Tick(context.Background())
			if next := qb.queries.Load(); queries != next {
				t.Fatalf("source readback repeated before the next due poll: %d -> %d", queries, next)
			}
		})
	}
}
