package migrationflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
	"gorm.io/gorm"
)

const duplicateSourceTracker = "https://source.example.com/announce"

type duplicateSourceDownloader struct {
	automationFakeDownloader
	trackers    []downloaderclient.AutomationTracker
	handleErr   error
	done        bool
	handled     int
	verified    int
	handledHash string
	handledID   string
	action      string
}

func (d *duplicateSourceDownloader) Trackers(string) ([]downloaderclient.AutomationTracker, error) {
	return d.trackers, nil
}

func (d *duplicateSourceDownloader) HandleAutomationDuplicate(hash, id, savePath, action, location string) error {
	d.handled++
	d.handledHash, d.handledID, d.action = hash, id, action
	if savePath != "/nas/data" || location != "" {
		return fmt.Errorf("unexpected qB path or move")
	}
	return d.handleErr
}

func (d *duplicateSourceDownloader) AutomationDuplicateCleanupComplete(_, _, action, location string) (bool, error) {
	d.verified++
	return d.done && action == "delete" && location == "", nil
}

func duplicateSourceFixture(t *testing.T, selected, execution, skippedDuplicate bool) (*AutomationService, *gorm.DB, repository.AutomationTask, *duplicateSourceDownloader) {
	t.Helper()
	s, db := automationFixture(t)
	skippedNovaHD := selected && !execution && skippedDuplicate
	if !skippedNovaHD {
		if err := db.Table("sites").Where("site = ?", "novahd").Update("base_url", "https://pt.novahd.top").Error; err != nil {
			t.Fatal(err)
		}
	}
	settings := policy.Defaults()
	settings.Enabled, settings.DownloaderID, settings.SavePath = true, "qb", "/nas/data"
	source, target, err := s.resolve(settings)
	if err != nil {
		t.Fatal(err)
	}
	rawSettings, _ := json.Marshal(settings)
	if err := s.repo.SaveSettings(string(rawSettings), false, s.now()); err != nil {
		t.Fatal(err)
	}
	snapshot := automationSnapshot{Settings: settings, Source: *source, Target: *target}
	original := snapshot
	if selected {
		other := siteprofile.Profile{ID: "other", BaseURL: "https://other.example.com"}
		if skippedNovaHD {
			other.BaseURL = "https://pt.novahd.top"
		}
		original.OtherTargets = []siteprofile.Profile{other}
		if execution {
			snapshot.OtherTargets = []siteprofile.Profile{other}
		}
		snapshot.PublishTargets = []automationFrozenPublishTarget{{ID: target.ID}, {ID: other.ID, Duplicate: skippedDuplicate}}
	}
	rawRun, _ := json.Marshal(automationRunSnapshot{Route: original})
	run := repository.AutomationRun{ID: "duplicate-run", Month: policy.Month(s.now()), Status: "completed", Execute: true, Snapshot: string(rawRun)}
	if err = s.repo.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf("d8:announce%d:%s4:infod6:lengthi1073741824e4:name4:test12:piece lengthi1073741824e6:pieces20:xxxxxxxxxxxxxxxxxxxx7:privatei1eee",
		len(duplicateSourceTracker), duplicateSourceTracker))
	meta, err := acquirefetch.ParseTorrentMeta(raw)
	if err != nil {
		t.Fatal(err)
	}
	torrent := filepath.Join(t.TempDir(), "source.torrent")
	if err := os.WriteFile(torrent, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rawSnapshot, _ := json.Marshal(snapshot)
	owner := repository.AutomationTask{ID: "auto-owner", RunID: run.ID, Month: run.Month, Source: source.ID, SourceID: "1",
		Target: target.ID, State: repository.AutomationStateAlreadyExists, Snapshot: string(rawSnapshot), DownloadAttempted: true, PublishAttempted: skippedNovaHD,
		DownloaderID: settings.DownloaderID, SavePath: settings.SavePath, TorrentPath: torrent, InfoHash: meta.InfoHash, Size: meta.Size}
	storeDuplicateSourceReceipt(t, db, &owner, repository.PublishQueueStatusExists)
	d := &duplicateSourceDownloader{trackers: []downloaderclient.AutomationTracker{{URL: "** [DHT] **"}, {URL: duplicateSourceTracker}}}
	s.downloaderHook = func(id string) (automationDownloader, error) {
		if id != owner.DownloaderID {
			t.Fatalf("unexpected downloader: %s", id)
		}
		return d, nil
	}
	return s, db, owner, d
}

func storeDuplicateSourceReceipt(t *testing.T, db *gorm.DB, task *repository.AutomationTask, status string) {
	t.Helper()
	queue := repository.PublishQueueTask{Trigger: "automation", Status: status, SourceSite: task.Source, TargetSite: task.Target,
		GroupID: task.RunID, TorrentID: task.SourceID, DownloaderID: task.DownloaderID}
	if task.PublishAttempted && status == repository.PublishQueueStatusExists {
		queue.LastResult, task.ResultJSON = `{"is_existing_torrent":true,"duplicate_confirmed":true}`, `{"is_existing_torrent":true,"duplicate_confirmed":true}`
	}
	if err := db.Create(&queue).Error; err != nil {
		t.Fatal(err)
	}
	task.QueueID = &queue.ID
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
}

// TestAutomationDuplicateSourceRequiresAllConfirmed 防止仅凭部分目标重复就移除源任务。
func TestAutomationDuplicateSourceRequiresAllConfirmed(t *testing.T) {
	for _, scenario := range []struct {
		name                         string
		selected, execution, skipped bool
		childState, childReceipt     string
		sharedHash, wantCleanup      bool
	}{
		{name: "legacy single target", wantCleanup: true},
		{name: "all targets", selected: true, execution: true, childState: repository.AutomationStateAlreadyExists, childReceipt: repository.PublishQueueStatusExists, wantCleanup: true},
		{name: "skipped confirmed duplicate", selected: true, skipped: true, wantCleanup: true},
		{name: "missing target", selected: true},
		{name: "missing execution row with stale preflight", selected: true, execution: true, skipped: true},
		{name: "unknown overrides preflight", selected: true, skipped: true, childState: repository.AutomationStateWaitingTarget, childReceipt: repository.PublishQueueStatusFailed},
		{name: "failed target", selected: true, execution: true, childState: "failed", childReceipt: repository.PublishQueueStatusFailed},
		{name: "another target published", selected: true, execution: true, childState: "succeeded", childReceipt: repository.PublishQueueStatusSuccess},
		{name: "contradictory success receipt", selected: true, execution: true, childState: repository.AutomationStateAlreadyExists, childReceipt: repository.PublishQueueStatusSuccess},
		{name: "another group references target hash", sharedHash: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s, db, owner, d := duplicateSourceFixture(t, scenario.selected, scenario.execution, scenario.skipped)
			if scenario.childState != "" {
				child := owner
				child.ID, child.SourceTaskID, child.Target = "auto-child", owner.ID, "other"
				child.State, child.DownloadAttempted, child.PublishAttempted = scenario.childState, false, true
				var snapshot automationSnapshot
				if err := json.Unmarshal([]byte(owner.Snapshot), &snapshot); err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(snapshot.forTarget(siteprofile.Profile{ID: "other", BaseURL: "https://other.example.com"}))
				child.Snapshot, child.ResultJSON = string(raw), ""
				storeDuplicateSourceReceipt(t, db, &child, scenario.childReceipt)
			}
			if scenario.sharedHash {
				shared := repository.AutomationTask{ID: "auto-shared", Source: "different", SourceID: "2", DownloaderID: owner.DownloaderID,
					InfoHash: strings.Repeat("a", 40), TargetHash: owner.InfoHash, State: "succeeded"}
				if err := db.Create(&shared).Error; err != nil {
					t.Fatal(err)
				}
			}
			s.Tick(context.Background())
			s.Tick(context.Background())
			task, err := s.repo.Task(owner.ID)
			if err != nil || task.State != repository.AutomationStateAlreadyExists || task.DuplicateCleanupAttempted != scenario.wantCleanup {
				t.Fatalf("wrong duplicate cleanup state: %+v, %v", task, err)
			}
			if scenario.wantCleanup {
				if d.handled != 1 || d.handledHash != owner.InfoHash || d.handledID != owner.ID || d.action != "delete" {
					t.Fatalf("only the owner should be deleted once: %+v", d)
				}
			} else if d.handled != 0 {
				t.Fatalf("unsafe qB deletion: %+v", d)
			}
		})
	}
}

// TestAutomationDuplicateSourceReadbackDoesNotResend 覆盖 qB 接受删除但状态还未同步的情况。
func TestAutomationDuplicateSourceReadbackDoesNotResend(t *testing.T) {
	s, _, owner, d := duplicateSourceFixture(t, false, false, false)
	d.handleErr = downloaderclient.ErrAutomationDuplicateCleanupPending
	s.Tick(context.Background())
	task, _ := s.repo.Task(owner.ID)
	if task.State != repository.AutomationStateDuplicateCleanup || !task.DuplicateCleanupAttempted || d.handled != 1 {
		t.Fatalf("one-shot attempt was not persisted: %+v, %+v", task, d)
	}
	s.Tick(context.Background())
	if d.handled != 1 || d.verified != 1 {
		t.Fatalf("pending deletion was not verification-only: %+v", d)
	}
	if err := s.repo.SaveSettings(`{"enabled":false}`, true, s.now()); err != nil {
		t.Fatal(err)
	}
	d.done = true
	s.Tick(context.Background())
	task, _ = s.repo.Task(owner.ID)
	if task.State != repository.AutomationStateAlreadyExists || d.handled != 1 || d.verified != 2 {
		t.Fatalf("confirmed disappearance was not persisted: %+v, %+v", task, d)
	}
}

// TestAutomationDuplicateSourceRejectsUnboundEvidence 拒绝通用搜索、错绑队列和缺失的上传回执。
func TestAutomationDuplicateSourceRejectsUnboundEvidence(t *testing.T) {
	for _, name := range []string{"misbound queue", "absent POST receipt", "unproven POST receipt", "contradictory precheck", "generic precheck", "generic skipped precheck"} {
		t.Run(name, func(t *testing.T) {
			genericTarget := name == "generic precheck" || name == "generic skipped precheck" || name == "unproven POST receipt"
			s, db, owner, d := duplicateSourceFixture(t, genericTarget, false, genericTarget)
			var result *gorm.DB
			switch name {
			case "misbound queue":
				result = db.Model(&repository.PublishQueueTask{}).Where("id = ?", *owner.QueueID).Update("target_site", "unrelated")
			case "absent POST receipt", "generic precheck":
				result = db.Model(&repository.AutomationTask{}).Where("id = ?", owner.ID).
					Updates(map[string]any{"publish_attempted": name == "absent POST receipt", "result_json": ""})
				if result.Error == nil {
					result = db.Model(&repository.PublishQueueTask{}).Where("id = ?", *owner.QueueID).Update("last_result", "")
				}
			case "unproven POST receipt":
				const unproven = `{"is_existing_torrent":true}`
				result = db.Model(&repository.AutomationTask{}).Where("id = ?", owner.ID).Update("result_json", unproven)
				if result.Error == nil {
					result = db.Model(&repository.PublishQueueTask{}).Where("id = ?", *owner.QueueID).Update("last_result", unproven)
				}
			case "contradictory precheck":
				result = db.Model(&repository.PublishQueueTask{}).Where("id = ?", *owner.QueueID).Update("last_result", `{"success":true}`)
			case "generic skipped precheck":
				var row repository.AutomationRun
				if err := db.Take(&row, "id = ?", owner.RunID).Error; err != nil {
					t.Fatal(err)
				}
				var snapshot automationRunSnapshot
				if err := json.Unmarshal([]byte(row.Snapshot), &snapshot); err != nil {
					t.Fatal(err)
				}
				snapshot.Route.OtherTargets[0].BaseURL = "https://other.example.com"
				encoded, _ := json.Marshal(snapshot)
				result = db.Model(&row).Update("snapshot", string(encoded))
			}
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			s.Tick(context.Background())
			task, err := s.repo.Task(owner.ID)
			if err != nil || task.State != repository.AutomationStateAlreadyExists || task.DuplicateCleanupAttempted || d.handled != 0 {
				t.Fatalf("unbound duplicate evidence authorized cleanup: %+v, %+v, %v", task, d, err)
			}
		})
	}
}

// TestAutomationDuplicateSourcePreservesForeignTracker 禁止移除同哈希承载另一站做种的 qB 任务。
func TestAutomationDuplicateSourcePreservesForeignTracker(t *testing.T) {
	for _, name := range []string{"another tracker", "changed source announce", "active pseudo tracker"} {
		t.Run(name, func(t *testing.T) {
			s, _, owner, d := duplicateSourceFixture(t, false, false, false)
			const foreign = "https://other.example.com/announce"
			switch name {
			case "another tracker":
				d.trackers = append(d.trackers, downloaderclient.AutomationTracker{URL: foreign})
			case "changed source announce":
				raw, err := os.ReadFile(owner.TorrentPath)
				if err != nil {
					t.Fatal(err)
				}
				encoded := strings.Replace(string(raw), fmt.Sprintf("%d:%s", len(duplicateSourceTracker), duplicateSourceTracker),
					fmt.Sprintf("%d:%s", len(foreign), foreign), 1)
				if err := os.WriteFile(owner.TorrentPath, []byte(encoded), 0o600); err != nil {
					t.Fatal(err)
				}
				d.trackers[1].URL = foreign
			case "active pseudo tracker":
				d.trackers[0].Status = 2
			}
			s.Tick(context.Background())
			task, err := s.repo.Task(owner.ID)
			if err != nil || task.State != repository.AutomationStateAlreadyExists || d.handled != 0 || !strings.Contains(task.Message, "保留源任务") {
				t.Fatalf("shared qB torrent was not protected: %+v, %+v, %v", task, d, err)
			}
		})
	}
}
