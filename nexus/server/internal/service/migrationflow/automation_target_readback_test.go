package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"gorm.io/gorm"
)

func automationTargetReadbackFixture(t *testing.T) (*AutomationService, *gorm.DB, repository.AutomationTask) {
	t.Helper()
	s, db := automationFixture(t)
	target, err := s.profiles.Resolve("novahd")
	if err != nil {
		t.Fatal(err)
	}
	target.AnnounceHosts = []string{"announce.target.example.com"}
	target.Revision = 2
	raw, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&repository.SiteProfileRow{ID: target.ID, Origin: target.BaseURL, Revision: 2, JSON: string(raw)}).Error; err != nil {
		t.Fatal(err)
	}
	task := automationDownloadTask(t, s, db)
	task.State = "needs_review"
	task.Message = repository.AutomationTargetSeedingReviewMessage
	task.PublishAttempted = true
	task.PublishConfirmedAt = s.now().UnixMilli()
	task.TargetHash = strings.Repeat("b", 40)
	task.TargetTorrentPath = filepath.Join(t.TempDir(), "already-validated.target.torrent")
	task.ResultURL = "https://target.example.com/details.php?id=2"
	task.ResultJSON = `{"receipt":"confirmed"}`
	if err = db.Save(&task).Error; err != nil {
		t.Fatal(err)
	}
	s.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("target readback accessed a tracker website")
		return nil, nil
	})
	return s, db, task
}

type automationTargetReadbackDownloader struct {
	automationPluginReconcileDownloader
	expectedHash string
	trackerReady bool
	onTrackers   func()
	t            *testing.T
}

func (d *automationTargetReadbackDownloader) TorrentStatus(hash string) (downloaderclient.AutomationTorrentStatus, error) {
	d.t.Helper()
	if hash != d.expectedHash {
		d.t.Fatalf("queried another hash: %q", hash)
	}
	return d.automationFakeDownloader.TorrentStatus(hash)
}

func (d *automationTargetReadbackDownloader) Trackers(hash string) ([]downloaderclient.AutomationTracker, error) {
	d.t.Helper()
	if hash != d.expectedHash {
		d.t.Fatalf("queried trackers for another hash: %q", hash)
	}
	if d.onTrackers != nil {
		d.onTrackers()
	}
	if !d.trackerReady {
		return nil, nil
	}
	return []downloaderclient.AutomationTracker{{URL: "https://announce.target.example.com/announce", Status: 2}}, nil
}

// TestAutomationTargetSeedingReadbacks 通过实际轮询入口复查已发布旧任务，且不请求任何补种操作。
func TestAutomationTargetSeedingReadbacks(t *testing.T) {
	s, db, task := automationTargetReadbackFixture(t)
	now := s.now()
	s.now = func() time.Time { return now }
	duplicate := task
	duplicate.ID, duplicate.SourceID = "unknown-publish", "3"
	duplicate.PublishConfirmedAt = 0
	duplicate.TargetHash = strings.Repeat("c", 40)
	if err := db.Create(&duplicate).Error; err != nil {
		t.Fatal(err)
	}
	duplicate.ID, duplicate.SourceID = "payload-mismatch", "4"
	duplicate.PublishConfirmedAt = task.PublishConfirmedAt
	duplicate.Message = "目标种子载荷不匹配，禁止补种"
	if err := db.Create(&duplicate).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.SetPluginEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	mock := &automationTargetReadbackDownloader{t: t, expectedHash: task.TargetHash}
	mock.onTarget = func() error {
		t.Fatal("target readback tried to mutate qB")
		return nil
	}
	s.downloaderHook = func(string) (automationDownloader, error) { return mock, nil }
	for _, step := range []struct {
		status downloaderclient.AutomationTorrentStatus
		err    error
		files  bool
		online bool
		want   string
	}{
		{err: errors.New("private raw qB error"), want: "暂时无法从 qB 读取目标种子状态"},
		{want: "qB 中未找到目标哈希"},
		{status: downloaderclient.AutomationTorrentStatus{Found: true, State: "stoppedDL"}, want: "qB 目标种子的文件尚未完整"},
		{status: downloaderclient.AutomationTorrentStatus{Found: true, State: "stoppedUP", Progress: 1}, want: "qB 目标种子尚未进入做种状态"},
		{status: downloaderclient.AutomationTorrentStatus{Found: true, State: "stalledUP", Progress: 1}, want: "qB 目标种子的文件尚未完整"},
		{status: downloaderclient.AutomationTorrentStatus{Found: true, State: "stalledUP", Progress: 1}, files: true, want: "目标站 Tracker 尚未确认可用"},
		{status: downloaderclient.AutomationTorrentStatus{Found: true, State: "stalledUP", Progress: 1}, files: true, online: true},
	} {
		mock.status, mock.statusErr, mock.complete, mock.trackerReady = step.status, step.err, step.files, step.online
		mock.status.Hash = task.TargetHash
		s.Tick(ctx)
		got, err := s.repo.Task(task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !step.online {
			if got.State != "needs_review" || got.Message != repository.AutomationTargetSeedingReadbackPrefix+step.want {
				t.Fatalf("wrong readback status: %s / %s", got.State, got.Message)
			}
		} else if got.State != "succeeded" || got.ResultURL != task.ResultURL || got.PublishConfirmedAt != task.PublishConfirmedAt ||
			!strings.Contains(got.ResultJSON, `"receipt":"confirmed"`) || !strings.Contains(got.ResultJSON, `"target_tracker_verified":true`) {
			t.Fatalf("target verification did not preserve the publication receipt: %+v", got)
		}
		calls := mock.calls
		now = now.Add(59 * time.Second)
		s.Tick(ctx)
		if mock.calls != calls || mock.target != 0 || mock.adds != 0 {
			t.Fatalf("readback failed to back off or mutated qB: %+v", mock)
		}
		now = now.Add(time.Second)
	}
	for _, id := range []string{"unknown-publish", "payload-mismatch"} {
		got, err := s.repo.Task(id)
		if err != nil || got.State != "needs_review" || got.LastPolledAt != 0 {
			t.Fatalf("unrelated review was processed: %+v, %v", got, err)
		}
	}
}

// TestAutomationTargetEnsureVerifiesUncertainReceipt 验证首次补种回执不明也会立即检查只读证据。
func TestAutomationTargetEnsureVerifiesUncertainReceipt(t *testing.T) {
	s, db, task := automationTargetReadbackFixture(t)
	if err := os.WriteFile(task.TargetTorrentPath, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("state", "seeding").Error; err != nil {
		t.Fatal(err)
	}
	mock := &automationTargetReadbackDownloader{t: t, expectedHash: task.TargetHash, trackerReady: true}
	mock.status = downloaderclient.AutomationTorrentStatus{Found: true, Progress: 1, State: "uploading", Hash: task.TargetHash}
	mock.complete = true
	mock.onTarget = func() error { return errors.New("qB write receipt unavailable") }
	s.downloaderHook = func(string) (automationDownloader, error) { return mock, nil }
	s.Tick(context.Background())
	got, err := s.repo.Task(task.ID)
	if err != nil || got.State != "succeeded" || mock.target != 1 {
		t.Fatalf("missed complete qB evidence after first write returned an error: %+v, writes=%d, %v", got, mock.target, err)
	}
}

// TestAutomationTargetStalledAfterAcceptedCheck 只在等待足够久且 qB 证明仍未开始时进入恢复流程。
func TestAutomationTargetStalledAfterAcceptedCheck(t *testing.T) {
	s, db, task := automationTargetReadbackFixture(t)
	started := s.now()
	now := started.Add(119 * time.Second)
	s.now = func() time.Time { return now }
	if err := os.WriteFile(task.TargetTorrentPath, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Updates(map[string]any{"state": "seeding", "updated_at": started.UnixMilli()}).Error; err != nil {
		t.Fatal(err)
	}
	mock := &automationTargetReadbackDownloader{t: t, expectedHash: task.TargetHash}
	mock.status = downloaderclient.AutomationTorrentStatus{
		Found: true, Hash: task.TargetHash, SavePath: task.SavePath, State: "stoppedDL",
		ProgressKnown: true, AmountLeft: 1,
	}
	s.downloaderHook = func(string) (automationDownloader, error) { return mock, nil }
	s.Tick(context.Background())
	got, err := s.repo.Task(task.ID)
	if err != nil || got.State != "seeding" || got.UpdatedAt != started.UnixMilli() || mock.target != 1 {
		t.Fatalf("early check changed the seeding checkpoint: %+v, writes=%d, %v", got, mock.target, err)
	}
	now = now.Add(time.Second)
	s.Tick(context.Background())
	got, err = s.repo.Task(task.ID)
	if err != nil || got.State != "needs_review" || got.Message != repository.AutomationTargetSeedingReviewMessage || mock.target != 1 {
		t.Fatalf("stalled check did not enter recovery without another write: %+v, writes=%d, %v", got, mock.target, err)
	}
}

// TestAutomationTargetReadbackDoesNotOverwriteManualReconcile 验证新核对登记能使旧只读检查失效。
func TestAutomationTargetReadbackDoesNotOverwriteManualReconcile(t *testing.T) {
	s, _, task := automationTargetReadbackFixture(t)
	mock := &automationTargetReadbackDownloader{t: t, expectedHash: task.TargetHash, trackerReady: true}
	mock.status = downloaderclient.AutomationTorrentStatus{Found: true, Progress: 1, State: "uploading", Hash: task.TargetHash}
	mock.complete = true
	targetURL := "https://target.example.com/details.php?id=3"
	mock.onTrackers = func() {
		if err := s.repo.RequestReconcile(task.ID, targetURL, s.now()); err != nil {
			t.Fatal(err)
		}
	}
	s.downloaderHook = func(string) (automationDownloader, error) { return mock, nil }
	s.Tick(context.Background())
	got, err := s.repo.Task(task.ID)
	if err != nil || got.State != "reconciling" || got.ResultURL != targetURL || mock.target != 0 {
		t.Fatalf("superseded readback advanced the replacement task: %+v, %v", got, err)
	}
}

type automationTargetRecoveryDownloader struct {
	automationFakeDownloader
	t                 *testing.T
	beforeRepair      func(repository.AutomationTargetRepair)
	source, target    downloaderclient.AutomationTorrentStatus
	trackers          []downloaderclient.AutomationTracker
	rechecks, resumes int
}

func (d *automationTargetRecoveryDownloader) TorrentStatus(hash string) (downloaderclient.AutomationTorrentStatus, error) {
	if hash == d.source.Hash {
		return d.source, nil
	}
	if hash != d.target.Hash {
		d.t.Fatalf("queried another torrent: %q", hash)
	}
	return d.target, nil
}

func (d *automationTargetRecoveryDownloader) TorrentFilesComplete(hash string) (bool, error) {
	if hash == d.source.Hash {
		return d.source.Progress == 1, nil
	}
	if hash != d.target.Hash {
		d.t.Fatalf("checked files for another torrent: %q", hash)
	}
	return d.target.Progress == 1, nil
}

func (d *automationTargetRecoveryDownloader) Trackers(hash string) ([]downloaderclient.AutomationTracker, error) {
	if hash != d.target.Hash {
		d.t.Fatalf("queried trackers for another torrent: %q", hash)
	}
	return d.trackers, nil
}

func (d *automationTargetRecoveryDownloader) EnsureTargetSeeding([]byte, string, string, string, downloaderclient.AddTorrentOptions) error {
	d.t.Fatal("ambiguous target recovery reused a flow that can re-add a torrent")
	return nil
}

func (d *automationTargetRecoveryDownloader) RecheckAutomationTarget(hash, savePath string) error {
	if hash != d.target.Hash || savePath != d.target.SavePath {
		d.t.Fatalf("recheck selected a different torrent or path")
	}
	d.beforeRepair(repository.AutomationTargetRecheck)
	d.rechecks++
	return errors.New("recheck response lost")
}

func (d *automationTargetRecoveryDownloader) ResumeAutomationTarget(hash, savePath string) error {
	if hash != d.target.Hash || savePath != d.target.SavePath {
		d.t.Fatalf("resume selected a different torrent or path")
	}
	d.beforeRepair(repository.AutomationTargetResume)
	d.resumes++
	return nil
}

// TestAutomationTargetRecovery 自动对符合证明的既有目标各请求一次校验和恢复，直至目标 Tracker 在线。
func TestAutomationTargetRecovery(t *testing.T) {
	s, db, task := automationTargetReadbackFixture(t)
	automationReviewSettings(t, s)
	now := s.now()
	s.now = func() time.Time { return now }
	torrent := func(announce, site string) []byte {
		info := "d6:lengthi1e4:name4:test12:piece lengthi1e6:pieces20:012345678901234567897:privatei1e6:source1:" + site + "e"
		return []byte(fmt.Sprintf("d8:announce%d:%s4:info%se", len(announce), announce, info))
	}
	source := torrent("https://source.example.com/announce", "S")
	target := torrent("https://announce.target.example.com/announce", "T")
	sourceMeta, err := acquirefetch.ParseTorrentMeta(source)
	if err != nil {
		t.Fatal(err)
	}
	targetMeta, err := acquirefetch.ParseTorrentMeta(target)
	if err != nil {
		t.Fatal(err)
	}
	task.InfoHash, task.TargetHash = sourceMeta.InfoHash, targetMeta.InfoHash
	task.TorrentPath = filepath.Join(t.TempDir(), "source.torrent")
	if err := os.WriteFile(task.TorrentPath, source, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&task).Error; err != nil {
		t.Fatal(err)
	}
	mock := &automationTargetRecoveryDownloader{
		t:      t,
		source: downloaderclient.AutomationTorrentStatus{Found: true, Hash: task.InfoHash, SavePath: task.SavePath, Progress: 1},
		target: downloaderclient.AutomationTorrentStatus{Found: true, Hash: task.TargetHash, SavePath: task.SavePath, ProgressKnown: true, AmountLeft: 1, State: "stoppedDL"},
	}
	mock.beforeRepair = func(action repository.AutomationTargetRepair) {
		row, err := s.repo.Task(task.ID)
		if err != nil || (action == repository.AutomationTargetRecheck && !row.TargetRecheckAttempted) ||
			(action == repository.AutomationTargetResume && !row.TargetResumeAttempted) || row.LeaseToken == "" {
			t.Fatalf("qB write called before the durable claim: %+v, %v", row, err)
		}
	}
	s.downloaderHook = func(string) (automationDownloader, error) { return mock, nil }
	check := func(wantRechecks, wantResumes int, wantState string) {
		t.Helper()
		s.Tick(context.Background())
		row, err := s.repo.Task(task.ID)
		if err != nil || row.State != wantState || mock.rechecks != wantRechecks || mock.resumes != wantResumes ||
			mock.adds != 0 || row.ResultURL != task.ResultURL || row.PublishConfirmedAt != task.PublishConfirmedAt {
			t.Fatalf("unexpected recovery checkpoint: %s, recheck=%d resume=%d add=%d err=%v", row.State, mock.rechecks, mock.resumes, mock.adds, err)
		}
		now = now.Add(time.Minute)
	}
	check(0, 0, "needs_review") // 缺少目标元数据。
	if err := os.WriteFile(task.TargetTorrentPath, target, 0o600); err != nil {
		t.Fatal(err)
	}
	mock.source.Progress = .5
	check(0, 0, "needs_review")
	mock.source.Progress, mock.target.SavePath = 1, "/another/path"
	check(0, 0, "needs_review")
	mock.target.SavePath = task.SavePath
	check(1, 0, "needs_review")
	check(1, 0, "needs_review") // qB 回执丢失，重启或后续轮询也不能提交第二次。
	mock.target.State, mock.target.Progress, mock.target.AmountLeft = "stoppedUP", 1, 0
	check(1, 0, "needs_review") // 没有冻结目标站 Tracker。
	mock.trackers = []downloaderclient.AutomationTracker{{URL: "https://announce.target.example.com/announce", Status: 1}}
	check(1, 1, "needs_review")
	check(1, 1, "needs_review")
	mock.target.State, mock.trackers[0].Status = "stalledUP", 2
	check(1, 1, "succeeded")
}
