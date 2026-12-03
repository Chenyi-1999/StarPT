package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

type automationSourceTagFake struct {
	*duplicateSourceDownloader
	receipt int64
	reads   int
	writes  int
	onWrite func(int64) error
}

func (f *automationSourceTagFake) ReadAutomationSourceReceipt(_, _, _ string) (int64, error) {
	f.reads++
	return f.receipt, nil
}

func (f *automationSourceTagFake) NormalizeAutomationSourceTags(_, _, _ string, addedOn int64) error {
	f.writes++
	if f.onWrite != nil {
		return f.onWrite(addedOn)
	}
	return nil
}

func (f *automationSourceTagFake) AutomationDuplicateCleanupComplete(hash, taskID, action, location string) (bool, error) {
	if action == "move" {
		return f.done && location == "/duplicates", nil
	}
	return f.duplicateSourceDownloader.AutomationDuplicateCleanupComplete(hash, taskID, action, location)
}

// automationSourceTagFixture 创建真实源任务和冻结种子文件，禁用转种规则并用独立测试下载器验证标签调用。
func automationSourceTagFixture(t *testing.T, state string, receipt int64) (*AutomationService, repository.AutomationTask, *automationSourceTagFake, *time.Time) {
	t.Helper()
	s, db, task, duplicate := duplicateSourceFixture(t, false, false, false)
	now := s.now()
	s.now = func() time.Time { return now }
	task.State, task.UpdatedAt = state, now.Add(-time.Hour).UnixMilli()
	if err := db.Model(&repository.AutomationTask{}).Where("id = ?", task.ID).
		UpdateColumns(map[string]any{"state": state, "updated_at": task.UpdatedAt}).Error; err != nil {
		t.Fatal(err)
	}
	settings, err := s.settings(s.repo)
	if err != nil {
		t.Fatal(err)
	}
	settings.Enabled, settings.AutoPublish, settings.ScheduleEnabled = false, false, false
	raw, _ := json.Marshal(settings)
	if err := s.repo.SaveSettings(string(raw), false, now); err != nil {
		t.Fatal(err)
	}
	s.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("标签整理访问了站点")
		return nil, nil
	})
	d := &automationSourceTagFake{duplicateSourceDownloader: duplicate, receipt: receipt}
	s.downloaderHook = func(id string) (automationDownloader, error) {
		if id != task.DownloaderID {
			t.Fatalf("unexpected downloader %q", id)
		}
		return d, nil
	}
	return s, task, d, &now
}

// TestAutomationSourceTagsReceiptBeforeWrite 验证持久化先于标签变更，以及失败后只重试标签操作。
func TestAutomationSourceTagsReceiptBeforeWrite(t *testing.T) {
	s, task, d, clock := automationSourceTagFixture(t, "succeeded", 123456)
	d.trackers = append(d.trackers, downloaderclient.AutomationTracker{URL: "https://target.example.com/announce"})
	d.onWrite = func(addedOn int64) error {
		row, err := s.repo.Task(task.ID)
		if err != nil || addedOn != d.receipt || row.SourceQBAddedOn != addedOn || row.SourceTagsCleaned {
			t.Fatalf("write without a durable receipt: row=%+v addedOn=%d err=%v", row, addedOn, err)
		}
		if d.writes == 1 {
			return errors.New("模拟 qB 回执失败")
		}
		return nil
	}
	s.Tick(context.Background())
	s.Tick(context.Background())
	if d.reads != 1 || d.writes != 1 {
		t.Fatalf("attempts without backoff: reads=%d writes=%d", d.reads, d.writes)
	}
	*clock = clock.Add(6 * time.Minute)
	s.Tick(context.Background())
	s.Tick(context.Background())
	row, err := s.repo.Task(task.ID)
	if err != nil || !row.SourceTagsCleaned || row.SourceQBAddedOn != d.receipt || row.State != "succeeded" || row.LeaseToken != "" ||
		row.UpdatedAt != task.UpdatedAt ||
		d.reads != 1 || d.writes != 2 || d.handled != 0 || d.adds != 0 {
		t.Fatalf("unexpected state after retry: row=%+v reads=%d writes=%d err=%v", row, d.reads, d.writes, err)
	}
	settings, err := s.settings(s.repo)
	if err != nil || settings.Enabled || settings.AutoPublish || settings.ScheduleEnabled {
		t.Fatalf("transfer controls changed: %+v err=%v", settings, err)
	}
}

func TestAutomationSourceTagSavePathUsesVerifiedLegacyMove(t *testing.T) {
	_, task, d, _ := automationSourceTagFixture(t, repository.AutomationStateAlreadyExists, 123456)
	task.BatchDuplicate, task.DuplicateCleanupAttempted = true, true
	var snapshot automationSnapshot
	if err := json.Unmarshal([]byte(task.Snapshot), &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Settings.DuplicateAction = "move"
	snapshot.Settings.DuplicateDirectory = "/duplicates"
	if path := automationSourceTagSavePath(task, snapshot, d); path != task.SavePath {
		t.Fatalf("used an unverified path %q", path)
	}
	d.done = true
	if path := automationSourceTagSavePath(task, snapshot, d); path != "/duplicates/"+task.ID {
		t.Fatalf("did not use the confirmed move path: %q", path)
	}
}

// TestAutomationSourceTagsScope 要求有源 Tracker 的真实标记，历史空标记只允许进行空标签清理。
func TestAutomationSourceTagsScope(t *testing.T) {
	t.Run("wrong tracker", func(t *testing.T) {
		s, task, d, _ := automationSourceTagFixture(t, "succeeded", 123456)
		d.trackers = []downloaderclient.AutomationTracker{{URL: "https://other.example.com/announce"}}
		s.Tick(context.Background())
		row, err := s.repo.Task(task.ID)
		if err != nil || row.SourceQBAddedOn != 0 || row.SourceTagsCleaned || d.writes != 0 {
			t.Fatalf("mismatched source was adopted: %+v writes=%d err=%v", row, d.writes, err)
		}
	})
	t.Run("plugin disabled", func(t *testing.T) {
		s, _, d, _ := automationSourceTagFixture(t, "succeeded", 123456)
		if err := s.repo.SetPluginEnabled(false); err != nil {
			t.Fatal(err)
		}
		s.Tick(context.Background())
		if d.reads != 0 || d.writes != 0 {
			t.Fatalf("disabled plugin contacted downloader: %+v", d)
		}
	})
	t.Run("empty historical marker", func(t *testing.T) {
		s, task, d, _ := automationSourceTagFixture(t, repository.AutomationStateAlreadyExists, 0)
		d.onWrite = func(addedOn int64) error {
			if addedOn != 0 {
				t.Fatalf("empty tag cleanup received a torrent receipt: %d", addedOn)
			}
			return nil
		}
		s.Tick(context.Background())
		row, err := s.repo.Task(task.ID)
		if err != nil || row.SourceQBAddedOn != 0 || !row.SourceTagsCleaned || d.writes != 1 || d.handled != 0 {
			t.Fatalf("legacy empty marker not cleared: %+v writes=%d err=%v", row, d.writes, err)
		}
	})
}

// TestAutomationSourceTagLeaseFence 防止旧租约、停用插件和回执变更触发标签写入。
func TestAutomationSourceTagLeaseFence(t *testing.T) {
	s, task, _, clock := automationSourceTagFixture(t, "succeeded", 123456)
	claimed, err := s.repo.ClaimAutomationSourceTags(task.ID, "first-lease", *clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.repo.ClaimAutomationSourceTags(task.ID, "second-lease", *clock); !errors.Is(err, repository.ErrAutomationFence) {
		t.Fatalf("second claim: %v", err)
	}
	if err = s.repo.RecordAutomationSourceQBAddedOn(claimed, 100, *clock); err != nil {
		t.Fatal(err)
	}
	if err = s.repo.CheckAutomationSourceTags(claimed, *clock); !errors.Is(err, repository.ErrAutomationFence) {
		t.Fatalf("old receipt authorized: %v", err)
	}
	claimed.SourceQBAddedOn = 100
	if err = s.repo.CheckAutomationSourceTags(claimed, *clock); err != nil {
		t.Fatal(err)
	}
	if err = s.repo.SetPluginEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err = s.repo.CompleteAutomationSourceTags(claimed, *clock); !errors.Is(err, repository.ErrAutomationFence) {
		t.Fatalf("disabled plugin recorded completion: %v", err)
	}
	if err = s.repo.SetPluginEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err = s.repo.CheckAutomationSourceTags(claimed, clock.Add(6*time.Minute)); !errors.Is(err, repository.ErrAutomationFence) {
		t.Fatalf("expired lease authorized: %v", err)
	}
}
