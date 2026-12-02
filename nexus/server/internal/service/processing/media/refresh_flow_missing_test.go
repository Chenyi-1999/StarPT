package media

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type missingReportRepo struct {
	row    map[string]any
	reads  int
	writes int
}

func (r *missingReportRepo) GetSeedParameterByKey(_, _, _ string) (map[string]any, error) {
	r.reads++
	if r.row == nil {
		return nil, errors.New("draft missing")
	}
	return r.row, nil
}

func (r *missingReportRepo) UpdateSeedParameterByKey(_, _, _ string, _ map[string]any) error {
	r.writes++
	return nil
}

func TestFillMissingMediaInfoKeepsDraftCacheAndSupportsProxyExtraction(t *testing.T) {
	const report = "Input #0, matroska,webm, from '/home/fixture.mkv':\n" +
		"  Duration: 01:30:00.25, start: 0.000000, bitrate: 8000 kb/s\n" +
		"  Stream #0:0(eng): Video: hevc (Main), yuv420p10le, 3840x1736, 25 fps\n"
	for _, tt := range []struct {
		name      string
		row       map[string]any
		proxy     ProxyMediaInfoProbe
		code      int
		wantProbe bool
	}{
		{name: "cached", row: map[string]any{"mediainfo": report}, code: 200},
		{name: "new remote report", row: map[string]any{}, proxy: ProxyMediaInfoProbe{StatusCode: 200, Success: true, MediaInfo: report}, code: 200, wantProbe: true},
		{name: "incomplete report", row: map[string]any{}, proxy: ProxyMediaInfoProbe{StatusCode: 200, Success: true, MediaInfo: "Incomplete"}, code: 422, wantProbe: true},
		{name: "Blu-ray", row: map[string]any{}, proxy: ProxyMediaInfoProbe{StatusCode: 200, Success: true, IsBDMV: true}, code: 422, wantProbe: true},
		{name: "existing BDInfo job", row: map[string]any{"mediainfo_status": "processing_bdinfo"}, code: 409},
		{name: "missing draft", code: 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &missingReportRepo{row: tt.row}
			probed := false
			result, code := RefreshMediainfoAsync(map[string]any{
				"seed_id": "draft", "save_path": "/home", "torrent_name": "fixture.mkv", "downloader_id": "client", "fill_missing": true,
			}, repo, RefreshMediainfoDeps{
				ParseSeedID: func(string) (string, string, string, error) { return "hash", "id", "site", nil },
				FetchProxyMediaInfo: func(_, _, _ string) ProxyMediaInfoProbe {
					probed = true
					return tt.proxy
				},
				StartBDInfoTask: func(string, bool) (string, error) {
					t.Fatal("fill_missing must not start a DB-writing BDInfo task")
					return "", nil
				},
				AfterPersist: func(_, _, _ string, _ map[string]any, _, _, _ string) { t.Fatal("unexpected postprocessing") },
			})
			if code != tt.code || probed != tt.wantProbe || repo.writes != 0 || repo.reads != 1 {
				t.Fatalf("status=%d probe=%v reads=%d writes=%d result=%v", code, probed, repo.reads, repo.writes, result)
			}
			if code == 200 && !HasUsableMediaReport(result["mediainfo"].(string)) {
				t.Fatal("expected a usable report")
			}
		})
	}
}

// TestFillMissingMediaInfoPathLookupUsesDraftReportsFirst 确保路径为空时仍优先复用报告和简介引用。
func TestFillMissingMediaInfoPathLookupUsesDraftReportsFirst(t *testing.T) {
	quote, err := os.ReadFile("../../acquire/extract/testdata/mediainfo-quote-without-general.bbcode")
	if err != nil {
		t.Fatal(err)
	}
	const report = "General\nFormat : Matroska\nDuration : 90 min\n\nVideo\nFormat : HEVC\nWidth : 3840 pixels\n\nAudio\nFormat : AAC"
	for name, row := range map[string]map[string]any{
		"已有报告": {"mediainfo": report},
		"简介引用": {"body": string(quote)},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &missingReportRepo{row: row}
			result, status := RefreshMediainfoAsync(map[string]any{"seed_id": "draft", "fill_missing": true}, repo, RefreshMediainfoDeps{
				ParseSeedID: func(string) (string, string, string, error) { return "hash", "id", "site", nil },
				ResolveMissingLocation: func(_, _ string) (MediaRefreshLocation, error) {
					t.Fatal("可用媒体报告不应触发下载器路径核对")
					return MediaRefreshLocation{}, nil
				},
			})
			if status != 200 || repo.reads != 1 || repo.writes != 0 || !HasUsableMediaReport(toStringWithDefault(result["mediainfo"], "")) {
				t.Fatalf("unexpected result: %+v status=%d reads=%d writes=%d", result, status, repo.reads, repo.writes)
			}
		})
	}
}

// TestRefreshMediainfoRecoveredPathDoesNotScanSharedParent 验证找不到已核对视频时不向共用目录回退。
func TestRefreshMediainfoRecoveredPathDoesNotScanSharedParent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "specific.mkv"), []byte("unrelated data"), 0o600); err != nil {
		t.Fatal(err)
	}
	const remoteFile = "/remote/downloads/specific"
	const remoteSave = "/remote/downloads"
	repo := &missingReportRepo{row: map[string]any{"name": "old name"}}
	result, status := RefreshMediainfoAsync(map[string]any{"seed_id": "draft"}, repo, RefreshMediainfoDeps{
		ParseSeedID: func(string) (string, string, string, error) { return "hash", "id", "site", nil },
		ResolveMissingLocation: func(_, _ string) (MediaRefreshLocation, error) {
			return MediaRefreshLocation{DownloaderID: "qb", SavePath: remoteSave, TorrentName: "name", ContentPath: remoteFile}, nil
		},
		TranslateDownloaderPath: func(id, target string) string {
			if id != "qb" || target != remoteFile {
				t.Fatalf("映射非已核对的路径 id=%s path=%s", id, target)
			}
			return filepath.Join(dir, "specific")
		},
	})
	if status != 422 || !strings.Contains(toStringWithDefault(result["message"], ""), "挂载和读取权限") || repo.writes != 0 {
		t.Fatalf("unexpected result: %+v status=%d writes=%d", result, status, repo.writes)
	}
}
