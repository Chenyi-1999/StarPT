package migrationflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// TestAutomationDeleteTaskReadback 使用真实编排入口与模拟 qB 验证删除、归属保护、重复请求和未知回执。
func TestAutomationDeleteTaskReadback(t *testing.T) {
	const id = "auto-deleteowner"
	const tracker = "https://source.example.com/announce"
	const savePath = "/nas/data"
	const hashOfOther = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	for _, tc := range []struct {
		name                                                                                             string
		shared, remapped, catalog, renamedSource, foreignTracker, foreignOwner, absent, unknown, delayed bool
		gone, retained, partial, unmapped, legacy, swapped, linked, interrupted                          bool
	}{
		{name: "data deletion"},
		{name: "linked private copy", linked: true},
		{name: "private copy replaced during request", swapped: true},
		{name: "interrupted after private copy removal", interrupted: true},
		{name: "files remain on disk", retained: true},
		{name: "temporary file remains", partial: true},
		{name: "external removal cannot prove deletion", absent: true, gone: true},
		{name: "legacy source without proof", absent: true, gone: true, legacy: true},
		{name: "unmounted data", unmapped: true},
		{name: "shared content", shared: true},
		{name: "remapped file of another torrent", remapped: true},
		{name: "another downloader shares the storage catalog", catalog: true},
		{name: "source file is outside verified directory", renamedSource: true},
		{name: "foreign tracker", foreignTracker: true},
		{name: "replaced qB instance", foreignOwner: true},
		{name: "missing torrent may have retained files", absent: true},
		{name: "uncertain result", unknown: true},
		{name: "acknowledged with delayed readback", delayed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := automationFixture(t)
			if err := db.Exec("CREATE TABLE torrents (hash TEXT, save_path TEXT, downloader_id TEXT, is_hidden INTEGER, hidden_reason TEXT)").Error; err != nil {
				t.Fatal(err)
			}
			if tc.catalog {
				if err := db.Exec("INSERT INTO torrents VALUES (?, ?, 'other-qb', 1, 'disabled_downloader')", hashOfOther, savePath).Error; err != nil {
					t.Fatal(err)
				}
			}
			fixture := []byte(fmt.Sprintf("d8:announce%d:%s4:infod6:lengthi1e4:name5:Movie12:piece lengthi1e6:pieces20:012345678901234567897:privatei1eee", len(tracker), tracker))
			meta, err := acquirefetch.ParseTorrentMeta(fixture)
			if err != nil {
				t.Fatal(err)
			}
			cache := filepath.Join(os.Getenv("PTNEXUS_DATA_DIR"), "automation", "torrents")
			if err := os.MkdirAll(cache, 0700); err != nil {
				t.Fatal(err)
			}
			torrentPath := filepath.Join(cache, id+".torrent")
			if err := os.WriteFile(torrentPath, fixture, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.linked {
				if err := os.Link(torrentPath, filepath.Join(cache, "other.torrent")); err != nil {
					t.Fatal(err)
				}
			}
			source := siteprofile.Profile{ID: "zmpt", BaseURL: "https://source.example.com", AnnounceHosts: []string{"source.example.com"}}
			snapshot, err := json.Marshal(automationSnapshot{Source: source})
			if err != nil {
				t.Fatal(err)
			}
			owner := repository.AutomationTask{ID: id, State: repository.AutomationStateSkippedMedia, Month: "2026-12",
				Source: source.ID, SourceID: "9853", Target: "novahd", DownloaderID: "qb", SavePath: savePath, TorrentPath: torrentPath,
				Snapshot: string(snapshot), InfoHash: meta.InfoHash, Size: meta.Size, DownloadAttempted: true, SourceQBAddedOn: 123}
			root := t.TempDir()
			movie := filepath.Join(root, "Movie")
			if !tc.gone {
				if err := os.WriteFile(movie, []byte{1}, 0600); err != nil {
					t.Fatal(err)
				}
			}
			s.deleteStorageHook = func(id, save string) downloaderclient.TjuptCleanupStorage {
				return downloaderclient.TjuptCleanupStorage{SavePath: save, LocalPath: func(remote string) string {
					if tc.unmapped || (remote != save && !strings.HasPrefix(remote, save+"/")) {
						return ""
					}
					return filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(remote, save)))
				}, SingleLink: func(string, os.FileInfo) bool { return true }}
			}
			if err := s.repo.SetPluginEnabled(false); err != nil {
				t.Fatal(err)
			}
			var writes atomic.Int32
			var absent atomic.Bool
			absent.Store(tc.absent)
			qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/api/v2/auth/login":
					fmt.Fprint(w, "Ok.")
				case "/api/v2/torrents/trackers":
					if tc.absent {
						t.Error("looked up trackers on missing source")
					}
					trackerRows := []map[string]any{{"url": tracker, "status": 2}}
					if tc.foreignTracker {
						trackerRows = append(trackerRows, map[string]any{"url": "https://different.example.com/announce", "status": 2})
					}
					_ = json.NewEncoder(w).Encode(trackerRows)
				case "/api/v2/torrents/info":
					rows := []map[string]any{}
					if !absent.Load() {
						addedOn := 123
						if tc.foreignOwner {
							addedOn = 456
						}
						rows = append(rows, map[string]any{"hash": owner.InfoHash, "save_path": savePath, "content_path": savePath + "/Movie",
							"state": "downloading", "auto_tmm": false, "added_on": addedOn})
					}
					if tc.shared && req.URL.Query().Get("hashes") == "" {
						rows = append(rows, map[string]any{"hash": hashOfOther, "save_path": savePath, "state": "uploading", "content_path": savePath + "/Movie/subtitle"})
					}
					if tc.remapped && req.URL.Query().Get("hashes") == "" {
						rows = append(rows, map[string]any{"hash": hashOfOther, "save_path": savePath, "state": "uploading", "content_path": savePath + "/Other"})
					}
					_ = json.NewEncoder(w).Encode(rows)
				case "/api/v2/torrents/files":
					name := "Movie"
					if req.URL.Query().Get("hash") == hashOfOther {
						name = "Movie/mapped.mkv"
					}
					if tc.renamedSource {
						name = "Shared/video.mkv"
					}
					_ = json.NewEncoder(w).Encode([]map[string]any{{"name": name, "size": 1, "progress": 1}})
				case "/api/v2/torrents/delete":
					writes.Add(1)
					if err := req.ParseForm(); err != nil || req.Method != http.MethodPost || req.PostForm.Get("hashes") != owner.InfoHash ||
						req.PostForm.Get("deleteFiles") != "true" || len(req.PostForm) != 2 {
						t.Errorf("unsafe qB delete: %v %v", req.PostForm, err)
					}
					fenced, err := s.repo.Task(id)
					if err != nil || fenced.State != repository.AutomationStateDeleting {
						t.Errorf("qB changed before durable authorization: %s, %v", fenced.State, err)
					}
					if tc.unknown {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					if tc.swapped {
						if err := os.WriteFile(torrentPath, []byte("unrelated"), 0600); err != nil {
							t.Error(err)
						}
					}
					if tc.interrupted {
						if err := os.Remove(torrentPath); err != nil {
							t.Error(err)
						}
					}
					if !tc.retained {
						if err := os.Remove(movie); err != nil {
							t.Error(err)
						}
					}
					if tc.partial {
						if err := os.WriteFile(movie+".!qB", []byte{1}, 0600); err != nil {
							t.Error(err)
						}
					}
					if !tc.delayed {
						absent.Store(true)
					}
				default:
					t.Errorf("unexpected qB call %s", req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer qb.Close()
			s.downloaderHook = func(id string) (automationDownloader, error) {
				if id != "qb" {
					return nil, fmt.Errorf("unexpected downloader %q", id)
				}
				return downloaderclient.Downloader{ID: id, Type: "qbittorrent", Host: qb.URL}, nil
			}
			if !tc.legacy {
				owner.QBIdentity = (downloaderclient.Downloader{ID: "qb", Type: "qbittorrent", Host: qb.URL}).AutomationDeletionIdentity()
			}
			if err := db.Create(&owner).Error; err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			result, status := s.DeleteTaskContext(ctx, id)
			stored, err := s.repo.Task(id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.absent && !strings.Contains(fmt.Sprint(result["message"]), "qB 已无源种") {
				t.Fatalf("missing source misdiagnosed: %v", result)
			}
			if _, err := os.Lstat(torrentPath); (status == 200) != os.IsNotExist(err) {
				t.Fatalf("unexpected original copy state %v (status %d)", err, status)
			}
			switch {
			case tc.retained || tc.partial:
				if status != 409 || !stored.SourceDeleteAccepted || stored.State != repository.AutomationStateDeleting || stored.SourceDeleteContentPath != savePath+"/Movie" || writes.Load() != 1 {
					t.Fatalf("retained data falsely confirmed: status=%d result=%v writes=%d state=%s", status, result, writes.Load(), stored.State)
				}
				if _, status = s.DeleteTaskContext(ctx, id); status != 409 || writes.Load() != 1 {
					t.Fatal("retried delete or ignored retained data")
				}
				if tc.partial {
					movie += ".!qB"
				}
				if err := os.Remove(movie); err != nil {
					t.Fatal(err)
				}
				if result, status = s.DeleteTaskContext(ctx, id); status != 200 || writes.Load() != 1 {
					t.Fatalf("did not confirm after files removed: %v", result)
				}
				if _, err := os.Lstat(torrentPath); !os.IsNotExist(err) {
					t.Error("retained plugin copy after confirmation")
				}
			case tc.swapped:
				if status != 409 || stored.State != repository.AutomationStateDeleting || writes.Load() != 1 {
					t.Fatalf("unexpected result %v", result)
				}
				if got, err := os.ReadFile(torrentPath); err != nil || string(got) != "unrelated" {
					t.Fatal("wrong plugin copy removed")
				}
			case tc.linked || tc.unmapped || tc.shared || tc.remapped || tc.catalog || tc.renamedSource || tc.foreignTracker || tc.foreignOwner || tc.absent:
				if status != 409 || writes.Load() != 0 || stored.State != owner.State {
					t.Fatalf("unsafe source changed: status=%d result=%v writes=%d state=%s", status, result, writes.Load(), stored.State)
				}
			case tc.unknown:
				if status != 409 || stored.State != repository.AutomationStateDeleting || writes.Load() != 1 {
					t.Fatalf("uncertain request lost receipt: status=%d result=%v writes=%d state=%s", status, result, writes.Load(), stored.State)
				}
				if result, status = s.DeleteTaskContext(ctx, id); status != 409 || writes.Load() != 1 {
					t.Fatalf("uncertain request was repeated: status=%d result=%v writes=%d", status, result, writes.Load())
				}
				absent.Store(true)
				if result, status = s.DeleteTaskContext(ctx, id); status != 409 || writes.Load() != 1 {
					t.Fatalf("qB absence without delete acknowledgement was accepted: status=%d result=%v writes=%d", status, result, writes.Load())
				}
			case tc.delayed:
				if status != 409 || stored.State != repository.AutomationStateDeleting || !stored.SourceDeleteAccepted || writes.Load() != 1 {
					t.Fatalf("delayed request lost receipt: status=%d result=%v writes=%d state=%s", status, result, writes.Load(), stored.State)
				}
				absent.Store(true)
				if result, status = s.DeleteTaskContext(ctx, id); status != 200 || writes.Load() != 1 || result["state"] != repository.AutomationStateDeleted {
					t.Fatalf("accepted request was repeated or not confirmed: status=%d result=%v writes=%d", status, result, writes.Load())
				}
			default:
				if status != 200 || stored.State != repository.AutomationStateDeleted || writes.Load() != 1 {
					t.Fatalf("unexpected deletion: status=%d result=%v writes=%d state=%s", status, result, writes.Load(), stored.State)
				}
				if result, status = s.DeleteTaskContext(ctx, id); status != 200 || writes.Load() != 1 || !strings.Contains(fmt.Sprint(result["message"]), "已删除") {
					t.Fatalf("completed delete not idempotent: status=%d result=%v writes=%d", status, result, writes.Load())
				}
			}
		})
	}
}
