package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// TestAutomationSourcePathFreeze 验证初始意图没有下载器网络操作，解析发生在租约内并跨批次保留。
func TestAutomationSourcePathFreeze(t *testing.T) {
	for _, tc := range []struct {
		name         string
		savePath     string
		categoryPath bool
		qbDefault    string
		qbCategory   string
		duplicate    bool
		wantPath     string
		wantError    string
		wantReads    int
	}{
		{name: "custom path", savePath: "/custom", wantPath: "/custom"},
		{name: "default path", qbDefault: "/nas/default", wantPath: "/nas/default", wantReads: 1},
		{name: "category path overrides stored custom", savePath: "/custom", categoryPath: true, qbDefault: "/nas/default", qbCategory: "/nas/category", wantPath: "/nas/category", wantReads: 1},
		{name: "category without dedicated path", categoryPath: true, qbDefault: "/nas/default", wantError: "分类目录不可用", wantReads: 1},
		{name: "missing default", wantError: "默认保存目录不可用", wantReads: 1},
		{name: "duplicate directory equals resolved source", qbDefault: "/duplicates/", duplicate: true, wantError: "重复目录须与源种保存目录不同", wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := automationFixture(t)
			target, err := s.profiles.Resolve("novahd")
			if err != nil {
				t.Fatal(err)
			}
			target.AnnounceHosts = []string{"announce.target.example.com"}
			rawProfile, err := json.Marshal(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&repository.SiteProfileRow{
				ID: target.ID, Origin: target.BaseURL, Revision: target.Revision, JSON: string(rawProfile),
			}).Error; err != nil {
				t.Fatal(err)
			}
			fake := &automationFakeDownloader{
				options: downloaderclient.AutomationDownloadOptions{
					DefaultSavePath: tc.qbDefault,
					Categories:      []downloaderclient.AutomationDownloadCategory{{Name: "MOVES", SavePath: tc.qbCategory}},
				},
			}
			s.downloaderHook = func(id string) (automationDownloader, error) {
				if id != "fixture-qb" {
					t.Errorf("unexpected downloader: %q", id)
				}
				return fake, nil
			}
			settings := policy.Defaults()
			settings.Enabled, settings.DownloaderID = true, "fixture-qb"
			settings.SavePath, settings.SourceDownloadCategory, settings.SourceUseCategoryPath = tc.savePath, "MOVES", tc.categoryPath
			if tc.duplicate {
				settings.DuplicateAction, settings.DuplicateDirectory = "move", "/duplicates"
			}
			rawSettings, _ := json.Marshal(settings)
			if err := s.repo.SaveSettings(string(rawSettings), false, s.now()); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			result, status := s.Run(ctx, map[string]any{"enqueue": true})
			run, ok := result["run"].(repository.AutomationRun)
			if status != 202 || !ok || fake.optionCalls != 0 {
				t.Fatalf("unexpected Run result: %+v, status = %d, option calls = %d", result, status, fake.optionCalls)
			}
			leased, err := s.repo.ClaimRun(run.ID, "fixture-lease", s.now())
			if err != nil {
				t.Fatal(err)
			}
			var snapshot automationRunSnapshot
			if err := json.Unmarshal([]byte(leased.Snapshot), &snapshot); err != nil {
				t.Fatal(err)
			}
			err = s.freezeAutomationSourcePath(ctx, leased, &snapshot)
			if fake.optionCalls != tc.wantReads || fake.adds != 0 {
				t.Fatalf("bad downloader effects: %+v", fake)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("directory validation error %v, want %q", err, tc.wantError)
				}
				if snapshot.SourcePathResolved {
					t.Fatal("invalid directory was marked as frozen")
				}
				return
			}
			if err != nil || snapshot.Route.Settings.SavePath != tc.wantPath || snapshot.Route.Settings.SourceDownloadCategory != "MOVES" {
				t.Fatalf("directory did not freeze correctly: %+v, err = %v", snapshot.Route.Settings, err)
			}
			var persisted repository.AutomationRun
			if err := db.First(&persisted, "id = ?", leased.ID).Error; err != nil {
				t.Fatal(err)
			}
			var frozen automationRunSnapshot
			if err := json.Unmarshal([]byte(persisted.Snapshot), &frozen); err != nil {
				t.Fatal(err)
			}
			if frozen.Route.Settings.SavePath != tc.wantPath || frozen.SourcePathResolved != (tc.wantReads > 0) {
				t.Fatalf("unexpected persisted snapshot: %+v", frozen)
			}
			fake.optionErr = errors.New("downloader offline between batches")
			if err := s.freezeAutomationSourcePath(ctx, persisted, &frozen); err != nil || fake.optionCalls != tc.wantReads {
				t.Fatalf("frozen path was checked again: option calls = %d, err = %v", fake.optionCalls, err)
			}
			configured, err := s.settings(s.repo)
			if err != nil || configured.SavePath != tc.savePath {
				t.Fatalf("saved input path should remain as configured: got %+v, %v", configured, err)
			}
		})
	}
}

type automationPathDisablingDownloader struct {
	automationFakeDownloader
	onLookup func() error
}

func (d *automationPathDisablingDownloader) AutomationDownloadOptions(context.Context, bool) (downloaderclient.AutomationDownloadOptions, error) {
	return d.options, d.onLookup()
}

// TestAutomationSourcePathPausesWhenDisabled 验证目录读取期间停用插件会保留本次运行，不扫描或加种。
func TestAutomationSourcePathPausesWhenDisabled(t *testing.T) {
	s, db := automationFixture(t)
	ctx := context.Background()
	settings := policy.Defaults()
	settings.DownloaderID = "fixture-qb"
	route, err := s.resolveAutomationTargets(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(automationRunSnapshot{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	run := repository.AutomationRun{
		ID: "directory-lookup", Status: "queued", Snapshot: string(raw), Execute: true,
		Month: policy.Month(s.now()), CreatedAt: s.now().UnixMilli(),
	}
	if err := s.repo.CreateRun(&run); err != nil {
		t.Fatal(err)
	}
	leased, err := s.repo.ClaimRun(run.ID, "fixture-lease", s.now())
	if err != nil {
		t.Fatal(err)
	}
	d := &automationPathDisablingDownloader{onLookup: func() error {
		if err := s.SetPluginEnabled(ctx, false); err != nil {
			t.Fatal(err)
		}
		return errors.New("qB lookup failed")
	}}
	s.downloaderHook = func(string) (automationDownloader, error) { return d, nil }
	siteCalls := automationFakePages(t, s)
	s.scanRun(ctx, leased, "")

	if err := db.First(&run, "id = ?", leased.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != "queued" || !strings.Contains(run.Message, "待恢复执行") || run.Snapshot != leased.Snapshot || *siteCalls != 0 || d.adds != 0 {
		t.Fatalf("disabled plugin did not pause during lookup: %+v, site calls = %d, adds = %d", run, *siteCalls, d.adds)
	}
}
