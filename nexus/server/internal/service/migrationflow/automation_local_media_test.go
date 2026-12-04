package migrationflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/repository"
)

func configureLocalAutomationQB(t *testing.T, a *AutomationService, savePath, localDir, host string) {
	t.Helper()
	manager, err := config.NewManager(config.RuntimePaths{ConfigFile: filepath.Join(t.TempDir(), "config.json")})
	if err != nil {
		t.Fatal(err)
	}
	root := manager.Get()
	root["downloaders"] = []any{map[string]any{
		"id": "qb", "name": "本地 qB", "host": host, "type": "qbittorrent", "enabled": true,
		"path_mappings": []any{map[string]any{"local": localDir, "remote": savePath}},
	}}
	if err := manager.Save(root); err != nil {
		t.Fatal(err)
	}
	a.cfg = manager
}

// TestAutomationLocalMediaWaitsForMountAndFillsMissingReport 验证直连文件从失败等待恢复，并保留已有截图。
func TestAutomationLocalMediaWaitsForMountAndFillsMissingReport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("使用 Linux 的媒体工具替身")
	}
	a, m, db := automationNativeFixture(t)
	task := automationDownloadTask(t, a, db)
	shots := automationReviewSeed(t, db, task, "none", 3)
	clearAutomationFixtureReport(t, db, task, "")
	if err := db.Model(&repository.AutomationTask{}).Where("id = ?", task.ID).
		Update("state", repository.AutomationStateWaitingMedia).Error; err != nil {
		t.Fatal(err)
	}
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			fmt.Fprint(w, "Ok.")
		case "/api/v2/torrents/info":
			if r.Method != http.MethodGet || r.URL.Query().Get("hashes") != task.InfoHash {
				t.Errorf("unexpected qB info request: %s %s", r.Method, r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"hash": task.InfoHash, "save_path": task.SavePath, "content_path": task.SavePath + "/Movie.mkv",
				"progress": 1, "amount_left": 0,
			}})
		case "/api/v2/torrents/files":
			if r.Method != http.MethodGet || r.URL.Query().Get("hash") != task.InfoHash {
				t.Errorf("unexpected qB files request: %s %s", r.Method, r.URL.Path)
			}
			fmt.Fprint(w, `[{"name":"Movie.mkv","size":15,"progress":1,"priority":1}]`)
		default:
			t.Errorf("unexpected qB request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer qb.Close()
	mount := t.TempDir()
	localFile := filepath.Join(mount, "Movie.mkv")
	if err := os.WriteFile(filepath.Join(mount, "Other.mkv"), []byte("other video"), 0600); err != nil {
		t.Fatal(err)
	}
	configureLocalAutomationQB(t, a, task.SavePath, mount, qb.URL)
	tool := filepath.Join(t.TempDir(), "mediainfo")
	marker := filepath.Join(t.TempDir(), "called")
	script := "#!/bin/sh\n[ \"$1\" = \"$STARPT_TEST_VIDEO\" ] || exit 31\n" +
		"printf ok > \"$STARPT_TEST_PROBE_MARKER\"\nprintf 'General\\nComplete name : %s\\n' \"$1\"\n" +
		"cat <<'EOF'\n" + strings.TrimPrefix(preparedReportFixture, "General\n") + "\nEOF\n"
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PTNEXUS_MEDIAINFO_PATH", tool)
	t.Setenv("STARPT_TEST_VIDEO", localFile)
	t.Setenv("STARPT_TEST_PROBE_MARKER", marker)
	now := a.now()
	a.now = func() time.Time { return now }

	a.Tick(context.Background())
	row, err := a.repo.Task(task.ID)
	if err != nil || row.State != repository.AutomationStateWaitingMedia || !strings.Contains(row.Message, "本地视频") || row.QueueID != nil {
		t.Fatalf("missing local file: %+v %v", row, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("unverified neighbouring video was probed")
	}
	if err := os.WriteFile(localFile, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(automationMediaRetryDelay + time.Second)
	a.Tick(context.Background())
	row, err = a.repo.Task(task.ID)
	if err != nil || row.State != repository.AutomationStateWaitingMedia || !strings.Contains(row.Message, "大小") {
		t.Fatalf("truncated local file accepted: %+v %v", row, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("truncated file was probed")
	}
	if err := os.WriteFile(localFile, []byte("synthetic media"), 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(automationMediaRetryDelay + time.Second)
	a.Tick(context.Background())
	row, err = a.repo.Task(task.ID)
	if err != nil || row.State != "ready" || row.PublishAttempted || row.QueueID != nil {
		t.Fatalf("local report did not unblock preparation: %+v %v", row, err)
	}
	seed, err := m.repo.GetSeedParameter(task.SourceID, "Source")
	report := mediaFieldForCompare(seed["mediainfo"])
	if err != nil || seed["screenshots"] != shots || seed["mediainfo_status"] != "completed" ||
		!strings.Contains(report, "Complete name : Movie.mkv") || strings.Contains(report, mount) {
		t.Fatalf("unexpected media backfill: %v %v", seed, err)
	}
	if calls, err := os.ReadFile(marker); err != nil || string(calls) != "ok" {
		t.Fatal("selected video was not passed to the media tool")
	}
}

// TestAutomationLocalMediaRejectsFileRedirection 防止已核实的文件名指向其他种子的媒体。
func TestAutomationLocalMediaRejectsFileRedirection(t *testing.T) {
	for _, outside := range []bool{false, true} {
		t.Run(fmt.Sprintf("outside_%t", outside), func(t *testing.T) {
			mount := t.TempDir()
			otherDir := mount
			if outside {
				otherDir = t.TempDir()
			}
			other := filepath.Join(otherDir, "Other.mkv")
			data := []byte("other video")
			if err := os.WriteFile(other, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Join(mount, "Video.mkv")); err != nil {
				t.Skipf("无法创建测试用符号链接：%v", err)
			}
			a := &AutomationService{}
			task := repository.AutomationTask{DownloaderID: "qb", SavePath: "/nas/data"}
			configureLocalAutomationQB(t, a, task.SavePath, mount, "http://localhost")
			media := automationMediaVideo{file: "/nas/data/Video.mkv", size: int64(len(data))}
			if _, _, err := a.localAutomationVideo(task, media); err == nil || !strings.Contains(err.Error(), "其他路径") {
				t.Fatalf("redirected video accepted: %v", err)
			}
		})
	}
}
