package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
	"gorm.io/gorm"
)

type monthlyFake struct {
	automationDownloader
	t                     *testing.T
	calls, checks         int
	removed, lost, shared bool
	before                func()
	key                   string
	items                 []downloaderclient.MonthlyCleanupTorrent
}

func (d *monthlyFake) AutomationDeletionIdentity() string { return d.key }
func (d *monthlyFake) DeleteAutomationMonthGroup(ctx context.Context, items []downloaderclient.MonthlyCleanupTorrent, seconds int64, authorize func([]string) error) error {
	if seconds != 30*86400 || len(items) != 2 {
		d.t.Fatalf("错误的清理范围或保种期 %d %d", seconds, len(items))
	}
	d.items = items
	if d.shared {
		return &downloaderclient.MonthlyCleanupSkip{Reason: "其他种子共用文件"}
	}
	if d.before != nil {
		d.before()
	}
	if err := authorize([]string{"/files/test", "/files/test"}); err != nil {
		return err
	}
	d.calls++
	if d.lost {
		return errors.New("no response")
	}
	return nil
}
func (d *monthlyFake) AutomationMonthGroupRemoved(ctx context.Context, hashes []string) (bool, error) {
	if len(hashes) != 2 {
		d.t.Fatal("未核验整组")
	}
	d.checks++
	return d.removed, nil
}

func monthlyFixture(t *testing.T) (*AutomationService, *gorm.DB, *monthlyFake, *time.Time) {
	t.Helper()
	s, db := automationFixture(t)
	if err := db.Exec("CREATE TABLE torrents (downloader_id TEXT, hash TEXT, save_path TEXT, is_hidden INTEGER, hidden_reason TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	d := &monthlyFake{t: t, key: "original-qb", removed: true}
	s.downloaderHook = func(id string) (automationDownloader, error) { return d, nil }
	folder := t.TempDir()
	mk := func(host, src string) (string, string) {
		tracker := "https://" + host + "/announce"
		content := []byte(fmt.Sprintf("d8:announce%d:%s4:infod6:lengthi1073741824e4:name4:test12:piece lengthi1073741824e6:pieces20:xxxxxxxxxxxxxxxxxxxx7:privatei1e6:source1:%see", len(tracker), tracker, src))
		meta, err := acquirefetch.ParseTorrentMeta(content)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(folder, src+".torrent")
		if err = os.WriteFile(file, content, 0600); err != nil {
			t.Fatal(err)
		}
		return file, meta.InfoHash
	}
	source, hash := mk("source.example.com", "s")
	target, thash := mk("target.example.com", "t")
	snapshot, _ := json.Marshal(automationSnapshot{Source: siteprofile.Profile{ID: "src", BaseURL: "https://source.example.com"}, Target: siteprofile.Profile{ID: "dest", AnnounceHosts: []string{"target.example.com"}}})
	q := repository.PublishQueueTask{GroupID: "run", TorrentID: "123", DownloaderID: "qb", Trigger: "automation", Status: repository.PublishQueueStatusSuccess}
	if err := db.Create(&q).Error; err != nil {
		t.Fatal(err)
	}
	owner := repository.AutomationTask{ID: "auto-123", Month: "2026-12", Source: "src", Target: "dest", RunID: "run", SourceID: "123", Title: "group", State: "succeeded", Snapshot: string(snapshot), DownloaderID: "qb", QBIdentity: d.key, InfoHash: hash, TargetHash: thash, SavePath: "/files", Size: 1 << 30, TorrentPath: source, TargetTorrentPath: target, SourceQBAddedOn: now.Unix() - 100, TargetQBAddedOn: now.Unix() + 20, PublishMonth: "2026-12", PublishAttempted: true, DownloadAttempted: true, PublishConfirmedAt: now.UnixMilli(), QueueID: &q.ID, ResultURL: "https://target.example.com/item/1", UpdatedAt: now.Add(90 * time.Second).UnixMilli()}
	child := repository.AutomationTask{ID: "auto-234", SourceTaskID: owner.ID, SourceID: owner.SourceID, Month: owner.Month, RunID: "run", Source: owner.Source, Target: "duplicate", State: "already_exists", DownloaderID: "qb", InfoHash: hash, SavePath: "/files", Size: owner.Size, TorrentPath: source}
	if err := db.Create(&[]repository.AutomationTask{owner, child}).Error; err != nil {
		t.Fatal(err)
	}
	return s, db, d, &now
}

func setMonthly(t *testing.T, s *AutomationService, enabled bool, protected ...string) repository.AutomationMonthlyPolicy {
	t.Helper()
	p, err := s.repo.MonthlyPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if protected == nil {
		protected = []string{}
	}
	data, status := s.UpdateMonthlyCleanup(context.Background(), MonthlyCleanupUpdate{Enabled: &enabled, MinSeedDays: 30, ProtectedSites: protected, Confirmed: true, UpdatedAt: &p.UpdatedAt})
	if status != 200 {
		t.Fatalf("保存策略 %d %v", status, data)
	}
	return data["settings"].(repository.AutomationMonthlyPolicy)
}

// TestMonthlyCleanupLifecycle 覆盖上海月界、延时确认、重启、保留计数和归档后的防重。
func TestMonthlyCleanupLifecycle(t *testing.T) {
	ctx := context.Background()
	s, db, d, now := monthlyFixture(t)
	p, _ := s.repo.MonthlyPolicy()
	if p.Enabled || p.MinSeedDays != 30 || p.StartMonth != "" {
		t.Fatal(p)
	}
	enabled := true
	req := MonthlyCleanupUpdate{Enabled: &enabled, MinSeedDays: 30, ProtectedSites: []string{}, UpdatedAt: &p.UpdatedAt}
	if _, code := s.UpdateMonthlyCleanup(ctx, req); code != 400 {
		t.Fatal("未确认即开启")
	}
	saved := setMonthly(t, s, true)
	if saved.StartMonth != "2026-12" {
		t.Fatal(saved)
	}
	req.Confirmed = true
	if _, code := s.UpdateMonthlyCleanup(ctx, req); code != 409 {
		t.Fatal("旧配置覆盖新设置")
	}
	req.UpdatedAt = &saved.UpdatedAt
	req.Confirmed = false
	req.MinSeedDays = 5
	if _, code := s.UpdateMonthlyCleanup(ctx, req); code != 400 {
		t.Fatal("降低天数未确认")
	}
	*now = time.Date(2026, 12, 31, 15, 59, 59, 0, time.UTC)
	s.monthlyCleanupTick(ctx)
	if d.calls != 0 || len(d.items) > 0 {
		t.Fatal("提前清理")
	}
	*now = now.Add(time.Second)
	before, _ := s.repo.Quota("2026-12")
	d.removed = false
	s.monthlyCleanupTick(ctx)
	records, _ := s.repo.MonthlyRecords()
	if d.calls != 1 || d.checks != 1 || len(records) != 1 || records[0].State != repository.MonthlyChecking {
		t.Fatalf("删除或回读 %d %d %+v", d.calls, d.checks, records)
	}
	if rows, _ := s.repo.Tasks(); len(rows) != 2 {
		t.Fatal("未核实就归档")
	}
	restarted, err := repository.NewAutomationRepository(&repository.Store{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	s.repo = restarted
	*now = now.Add(10 * time.Minute)
	d.key = "replaced"
	d.removed = true
	s.monthlyCleanupTick(ctx)
	if d.checks != 1 {
		t.Fatal("换下载器后错误确认")
	}
	d.key = "original-qb"
	*now = now.Add(10 * time.Minute)
	s.monthlyCleanupTick(ctx)
	s.monthlyCleanupTick(ctx)
	rows, _ := s.repo.Tasks()
	records, _ = s.repo.MonthlyRecords()
	after, _ := s.repo.Quota("2026-12")
	if len(rows) != 0 || records[0].State != repository.MonthlyArchived || d.calls != 1 || !reflect.DeepEqual(before, after) || after.Published != 1 {
		t.Fatalf("归档后列表或配额 %d %+v %+v %+v", len(rows), records, before, after)
	}
	if found, err := s.repo.HasDownloadHistory("src", "123", "", ""); err != nil || !found {
		t.Fatal("归档丢失防重记录")
	}
	if s.repo.Retry("auto-123", *now) == nil || s.repo.Cancel("auto-234", *now) == nil {
		t.Fatal("已归档任务被恢复")
	}
	task, _ := s.repo.Task("auto-123")
	if task.State != "succeeded" || task.ResultURL == "" || task.QueueID == nil {
		t.Fatal("发布回执丢失")
	}
}

// TestMonthlyCleanupSafety 覆盖并发撤销、回执丢失、外部共用、保留站点和之后复查。
func TestMonthlyCleanupSafety(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"disabled", "plugin", "changed", "lost", "shared", "external", "protected", "pending", "lease", "queue", "foreign", "metadata", "history", "replacement", "lower"} {
		t.Run(kind, func(t *testing.T) {
			s, db, d, now := monthlyFixture(t)
			if kind == "protected" {
				setMonthly(t, s, true, "duplicate")
			} else if kind != "disabled" {
				setMonthly(t, s, true)
			}
			*now = now.Add(32 * 24 * time.Hour)
			update := func(sql string) {
				if err := db.Exec(sql).Error; err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "plugin":
				if err := s.repo.SetPluginEnabled(false); err != nil {
					t.Fatal(err)
				}
			case "changed":
				d.before = func() { setMonthly(t, s, false) }
			case "lost":
				d.lost = true
			case "shared":
				d.shared = true
			case "external":
				update("INSERT INTO torrents VALUES ('other','different','/different-mount',0,'')")
			case "pending":
				update("UPDATE automation_tasks SET state='needs_review' WHERE id='auto-234'")
			case "lease":
				d.before = func() { update("UPDATE automation_tasks SET lease_until=9999999999999 WHERE id='auto-234'") }
			case "queue":
				update("UPDATE publish_queue_tasks SET status='failed'")
			case "foreign":
				update("UPDATE publish_queue_tasks SET group_id='foreign'")
			case "metadata":
				update("UPDATE automation_tasks SET target_torrent_path='missing' WHERE id='auto-123'")
			case "history":
				setMonthly(t, s, false)
				setMonthly(t, s, true)
			case "replacement":
				d.key = "new"
			case "lower":
				update("UPDATE automation_tasks SET target_qb_added_on=0")
			}
			s.monthlyCleanupTick(ctx)
			recs, err := s.repo.MonthlyRecords()
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "disabled", "plugin", "history":
				if len(recs) > 0 || len(d.items) > 0 {
					t.Fatalf("未授权读取 %v", recs)
				}
			case "lost":
				*now = now.Add(48 * time.Hour)
				s.monthlyCleanupTick(ctx)
				if d.calls != 1 || len(recs) != 1 || recs[0].State != repository.MonthlyUnknown || d.checks != 0 {
					t.Fatalf("回执未知必须停止 %+v", recs)
				}
				return
			default:
				if len(recs) != 1 || recs[0].State != repository.MonthlySkipped || recs[0].Message == "" {
					t.Fatalf("未说明跳过原因 %+v", recs)
				}
			}
			if d.calls != 0 {
				t.Fatal("不应发送删除")
			}
			if kind == "shared" {
				if !strings.Contains(recs[0].Message, "共用") {
					t.Fatal(recs)
				}
				d.shared = false
				*now = now.Add(25 * time.Hour)
				s.monthlyCleanupTick(ctx)
				if d.calls != 1 {
					t.Fatal("共用解除后未复查")
				}
			}
		})
	}
}

// TestMonthlyCleanupLegacy 只有旧版凭证才适用时间窗，新版凭证缺失时不得回退。
func TestMonthlyCleanupLegacy(t *testing.T) {
	s, db, d, now := monthlyFixture(t)
	setMonthly(t, s, true)
	stamp := now.Unix()
	if err := db.Exec("UPDATE automation_tasks SET qb_identity='',target_qb_added_on=0").Error; err != nil {
		t.Fatal(err)
	}
	*now = now.Add(32 * 24 * time.Hour)
	s.monthlyCleanupTick(context.Background())
	if d.calls != 1 || d.items[1].LegacyAfter != stamp || d.items[1].LegacyBefore != stamp+90 || d.items[1].TaskID != "" || d.items[0].AddedOn <= 0 {
		t.Fatal("旧任务核验窗口缺失")
	}
}

// TestMonthlyCleanupReadbackRotation 长时间回读的组不能一直占用后续组的名额。
func TestMonthlyCleanupReadbackRotation(t *testing.T) {
	s, db, _, now := monthlyFixture(t)
	p := setMonthly(t, s, true)
	*now = now.Add(40 * 24 * time.Hour)
	for i := 0; i < 17; i++ {
		id := fmt.Sprintf("rec-%02d", i)
		if err := db.Create(&repository.AutomationTask{ID: id, SourceID: id, Month: "2026-12", State: "succeeded", MonthlyCleanup: repository.MonthlyChecking}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&repository.AutomationMonthlyRecord{ID: id, Month: "2026-12", State: repository.MonthlyChecking, UpdatedAt: now.Add(-time.Hour).UnixMilli()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	s.monthlyCleanupTick(context.Background())
	ids, err := s.repo.MonthlyCandidates(p, *now)
	if err != nil || len(ids) != 2 || ids[0] != "rec-15" || ids[1] != "rec-16" {
		t.Fatalf("回读未轮换 %v %v", ids, err)
	}
}

// TestMonthlyCleanupSingleClaim 两个并发核验仅允许一个执行者取得同组授权。
func TestMonthlyCleanupSingleClaim(t *testing.T) {
	s, _, d, now := monthlyFixture(t)
	p := setMonthly(t, s, true)
	*now = now.Add(40 * 24 * time.Hour)
	group, err := s.repo.MonthlyGroup("auto-123")
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { ch <- s.repo.BeginMonthlyGroup(p, group, "2026-12", d.key, []string{"/files/test"}, *now) }()
	}
	a, b := <-ch, <-ch
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), repository.ErrAutomationFence) {
		t.Fatalf("并发删除锁 %v %v", a, b)
	}
}
