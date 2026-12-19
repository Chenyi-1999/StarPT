package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
)

func TestTjuptFeedRemoveNativeOnlyDeletesExclusiveFiles(t *testing.T) {
	tracker := "https://tracker.tjupt.org/announce"
	original := []byte(fmt.Sprintf("d8:announce%d:%s4:infod6:lengthi1024e4:name8:test.mkv12:piece lengthi1024e6:pieces20:012345678901234567897:privatei1eee", len(tracker), tracker))
	meta, err := acquirefetch.ParseTorrentMeta(original)
	if err != nil {
		t.Fatal(err)
	}
	hash := meta.InfoHash
	denied := errors.New("lease revoked")
	progress, partial := 1.0, .99
	upload, threshold, total := int64(20), int64(100), int64(1234)
	goodTrackers := `[{"url":"** [DHT] **","tier":-1,"status":0},{"url":"** [PeX] **","tier":-1,"status":0},{"url":"** [LSD] **","tier":-1,"status":0},{"url":"https://tracker.tjupt.org/announce","tier":0,"status":2}]`
	for _, tc := range []struct {
		name     string
		cancel   bool
		code     int
		marker   string
		trackers string
		info     string
		mutate   func(*TaggedQBTorrent)
		result   string
		guard    error
		wantErr  error
		wantPost int32
		storage  string
	}{
		{name: "one native removal and exact missing readback", wantPost: 1},
		{name: "qB list-only export", storage: "list only", cancel: true, code: 41, wantPost: 1},
		{name: "foreign export tier blocks delete", storage: "foreign list", cancel: true, code: 40, wantErr: ErrTjuptFeedStorage},
		{name: "public label marker", marker: TjuptFeedDisplayTag, mutate: func(row *TaggedQBTorrent) { row.Tags = TjuptFeedDisplayTag }, wantPost: 1},
		{name: "public label wrong timestamp", marker: TjuptFeedDisplayTag, mutate: func(row *TaggedQBTorrent) { row.Tags = TjuptFeedDisplayTag; row.AddedOn++ }, wantErr: ErrTjuptFeedScope},
		{name: "same hash readded after deletion request", result: "readded", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "malformed readback", result: "invalid", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "HTTP failure after write", result: "uncertain", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "false success write response", result: "unexpected body", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "revoked lease", guard: denied, wantErr: denied},
		{name: "duplicate exact hash from response", info: "duplicate", wantErr: ErrTjuptFeedStorage},
		{name: "null info response", info: "null", wantErr: ErrTjuptFeedStorage},
		{name: "hash not returned", info: "missing", wantErr: ErrTjuptFeedScope},
		{name: "unauthorized info query", info: "denied", wantErr: ErrTjuptFeedStorage},
		{name: "other returned hash", mutate: func(row *TaggedQBTorrent) { row.Hash = strings.Repeat("0", 40) }, wantErr: ErrTjuptFeedScope},
		{name: "different task marker", mutate: func(row *TaggedQBTorrent) { row.Tags = "starpt-tjupt" }, wantErr: ErrTjuptFeedScope},
		{name: "no plugin label", mutate: func(row *TaggedQBTorrent) { row.Tags = tjuptMockMarker }, wantErr: ErrTjuptFeedScope},
		{name: "newer add date", mutate: func(row *TaggedQBTorrent) { row.AddedOn++ }, wantErr: ErrTjuptFeedScope},
		{name: "at speed threshold", mutate: func(row *TaggedQBTorrent) { row.UploadBPS = &threshold }, wantErr: ErrTjuptFeedScope},
		{name: "unknown upload speed", mutate: func(row *TaggedQBTorrent) { row.UploadBPS = nil }, wantErr: ErrTjuptFeedScope},
		{name: "unknown uploaded count", mutate: func(row *TaggedQBTorrent) { row.Uploaded = nil }, wantErr: ErrTjuptFeedScope},
		{name: "incomplete", mutate: func(row *TaggedQBTorrent) { row.Progress = &partial }, wantErr: ErrTjuptFeedScope},
		{name: "paused", mutate: func(row *TaggedQBTorrent) { row.State = "stoppedUP" }, wantErr: ErrTjuptFeedScope},
		{name: "current tracker outside site", mutate: func(row *TaggedQBTorrent) { row.Tracker = "https://other.test/announce" }, wantErr: ErrTjuptFeedScope},
		{name: "full tracker list changes", trackers: `[{"url":"https://tjupt.org/announce"},{"url":"https://tjupt.org.other.test/announce"}]`, wantErr: ErrTjuptFeedScope},
		{name: "tracker list only synthetic", trackers: `[{"url":"** [DHT] **","tier":-1,"status":0}]`, wantErr: ErrTjuptFeedScope},
		{name: "enabled discovery", trackers: `[{"url":"** [PeX] **","tier":-1,"status":2},{"url":"https://tjupt.org/announce"}]`, wantErr: ErrTjuptFeedScope},
		{name: "ambiguous discovery", trackers: `[{"url":"** [PeX] **","tier":-1},{"url":"https://tjupt.org/announce"}]`, wantErr: ErrTjuptFeedScope},
		{name: "unknown tracker list", trackers: "null", wantErr: ErrTjuptFeedScope},
		{name: "cancelled deleted paused", cancel: true, code: 40, mutate: func(row *TaggedQBTorrent) { row.State = "stoppedUP" }, wantPost: 1},
		{name: "cancelled failed incomplete", cancel: true, code: 41, mutate: func(row *TaggedQBTorrent) {
			row.State, row.Progress, row.UploadBPS, row.Uploaded = "downloading", &partial, nil, nil
		}, wantPost: 1},
		{name: "cancelled by moderator ignores speed", cancel: true, code: 42, mutate: func(row *TaggedQBTorrent) { row.UploadBPS = &threshold }, wantPost: 1},
		{name: "uninitiated is not cancelled", cancel: true, wantErr: ErrTjuptFeedScope},
		{name: "completed is not cancelled", cancel: true, code: 20, wantErr: ErrTjuptFeedScope},
		{name: "redundant is not accepted", cancel: true, code: 44, wantErr: ErrTjuptFeedScope},
		{name: "cancelled still requires correct timestamp", cancel: true, code: 40, mutate: func(row *TaggedQBTorrent) { row.AddedOn++ }, wantErr: ErrTjuptFeedScope},
		{name: "cancelled still requires owned tag", cancel: true, code: 41, mutate: func(row *TaggedQBTorrent) { row.Tags = "starpt-tjupt" }, wantErr: ErrTjuptFeedScope},
		{name: "cancelled still requires only site trackers", cancel: true, code: 42,
			trackers: `[{"url":"https://tjupt.org/announce"},{"url":"https://other.test/announce"}]`, wantErr: ErrTjuptFeedScope},
		{name: "cancelled still requires active lease", cancel: true, code: 40, guard: denied, wantErr: denied},
		{name: "cancelled still requires exact readback", cancel: true, code: 41, result: "readded", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "cancelled still writes only once on error", cancel: true, code: 42, result: "uncertain", wantPost: 1, wantErr: ErrTjuptFeedUnconfirmed},
		{name: "same saved file is shared", cancel: true, code: 40, storage: "shared", wantErr: ErrTjuptFeedStorage},
		{name: "other task temp path aliases target", cancel: true, code: 40, storage: "shared temporary", wantErr: ErrTjuptFeedStorage},
		{name: "other content root in same directory differs", cancel: true, code: 40, storage: "independent", wantPost: 1},
		{name: "rootless other task files are distinct", cancel: true, code: 40, storage: "rootless independent", wantPost: 1},
		{name: "rootless task has a shared file", cancel: true, code: 40, storage: "rootless shared", wantErr: ErrTjuptFeedStorage},
		{name: "rootless task file changed during checks", cancel: true, code: 40, storage: "rootless renamed", wantErr: ErrTjuptFeedStorage},
		{name: "qB starts in a mapped temporary directory with partial file", cancel: true, code: 41, storage: "partial in temp", wantPost: 1},
		{name: "task appeared after first listing", cancel: true, code: 42, storage: "added", wantErr: ErrTjuptFeedStorage},
		{name: "target path changed", cancel: true, code: 42, storage: "moved", wantErr: ErrTjuptFeedStorage},
		{name: "original hash mismatches", cancel: true, code: 40, storage: "wrong export", wantErr: ErrTjuptFeedStorage},
		{name: "target renamed", cancel: true, code: 40, storage: "renamed", wantErr: ErrTjuptFeedStorage},
		{name: "target has a symbolic link", cancel: true, code: 40, storage: "symlink", wantErr: ErrTjuptFeedStorage},
		{name: "single hard link not proven", cancel: true, code: 40, storage: "hard link", wantErr: ErrTjuptFeedStorage},
		{name: "target storage not mapped", cancel: true, code: 40, storage: "unmapped", wantErr: ErrTjuptFeedStorage},
		{name: "unsure where other qB task downloads", cancel: true, code: 40, storage: "missing temp field", wantErr: ErrTjuptFeedStorage},
		{name: "other directory has a nested link to the target", cancel: true, code: 40, storage: "nested external symlink", wantErr: ErrTjuptFeedStorage},
		{name: "existing zero-progress file has unknown owner", cancel: true, code: 41, storage: "existing zero", wantErr: ErrTjuptFeedStorage},
		{name: "missing zero-progress file is allowed", cancel: true, code: 41, storage: "missing zero", wantPost: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mount := t.TempDir()
			for _, dir := range []string{"saved", "partial", "other"} {
				if err := os.Mkdir(filepath.Join(mount, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			auto, zero := false, 0.0
			empty := ""
			temporary := "/qb/partial"
			target := filepath.Join(mount, "saved", "test.mkv")
			storage := TjuptCleanupStorage{
				LocalPath: func(remote string) string {
					if !strings.HasPrefix(remote, "/qb/") || tc.storage == "unmapped" {
						return ""
					}
					return filepath.Join(mount, filepath.FromSlash(strings.TrimPrefix(remote, "/qb/")))
				},
				SingleLink: func(string, os.FileInfo) bool { return tc.storage != "hard link" },
				SavePath:   "/qb/saved",
				RecordIntent: func(remoteRoot string) error {
					if remoteRoot != "/qb/saved/test.mkv" && remoteRoot != "/qb/partial/test.mkv" {
						t.Errorf("incorrect deletion intent root %q", remoteRoot)
					}
					return nil
				},
			}
			row := TaggedQBTorrent{
				Hash: hash, State: "stalledUP", AddedOn: tjuptMockAddedOn,
				Progress: &progress, UploadBPS: &upload, Uploaded: &total,
				Tags: "chosen, starpt-tjupt, " + tjuptMockMarker, SavePath: "/qb/saved",
			}
			if tc.mutate != nil {
				tc.mutate(&row)
			}
			candidate := tjuptStorageRow{TaggedQBTorrent: row, ContentPath: "/qb/saved/test.mkv", DownloadPath: &empty, AutoManaged: &auto}
			if tc.storage == "partial in temp" {
				candidate.ContentPath, candidate.DownloadPath = "/qb/partial/test.mkv", &temporary
				candidate.State, candidate.Progress = "downloading", &partial
				target = filepath.Join(mount, "partial", "test.mkv"+tjuptPartialSuffix)
			}
			if tc.storage == "existing zero" || tc.storage == "missing zero" {
				candidate.State, candidate.Progress = "downloading", &zero
			}
			if tc.storage == "symlink" {
				if err := os.Symlink(filepath.Join(mount, "other", "data"), target); err != nil {
					t.Skipf("cannot create local symbolic link: %v", err)
				}
			} else if tc.storage != "missing zero" {
				if err := os.WriteFile(target, make([]byte, 1024), 0600); err != nil {
					t.Fatal(err)
				}
			}
			other := tjuptStorageRow{
				TaggedQBTorrent: TaggedQBTorrent{Hash: strings.Repeat("e", 40), AddedOn: tjuptMockAddedOn - 40, State: "stalledUP", SavePath: "/qb/saved"},
				ContentPath:     "/qb/saved/unrelated.mkv", DownloadPath: &empty, AutoManaged: &auto,
			}
			if tc.storage == "shared" {
				other.ContentPath = "/qb/saved/test.mkv"
			}
			if strings.HasPrefix(tc.storage, "rootless ") {
				other.ContentPath = "/qb/saved"
			}
			if tc.storage == "shared temporary" {
				save := "/qb/saved"
				other.SavePath, other.ContentPath, other.DownloadPath = "/qb/other", "/qb/other/test.mkv", &save
			}
			if tc.storage == "missing temp field" {
				other.DownloadPath = nil
			}
			if tc.storage == "nested external symlink" {
				other.SavePath, other.ContentPath = "/qb/other", "/qb/other/movie"
				external := filepath.Join(mount, "other", "movie", "sub")
				if err := os.MkdirAll(external, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(external, "linked")); err != nil {
					t.Skipf("cannot create local symbolic link: %v", err)
				}
			}
			var writes, infoReads, trackerReads, otherFileReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Authorization") != "Bearer fake-test-api-key" {
					t.Errorf("missing synthetic bearer authorization")
				}
				switch req.URL.Path {
				case "/api/v2/torrents/trackers":
					trackerReads.Add(1)
					if req.Method != http.MethodGet || req.URL.Query().Get("hash") != hash {
						t.Errorf("tracker lookup must match exact hash: %s %s", req.Method, req.URL)
					}
					response := tc.trackers
					if response == "" {
						response = goodTrackers
					}
					_, _ = io.WriteString(w, response)
				case "/api/v2/torrents/export", "/api/v2/torrents/files":
					queryHash := req.URL.Query().Get("hash")
					if req.Method != http.MethodGet || req.Header.Get("Cache-Control") == "" {
						t.Errorf("invalid storage evidence lookup: %s %s", req.Method, req.URL)
					}
					if req.URL.Path == "/api/v2/torrents/files" && queryHash == other.Hash && strings.HasPrefix(tc.storage, "rootless ") {
						read := otherFileReads.Add(1)
						name := "unrelated.mkv"
						if tc.storage == "rootless shared" || tc.storage == "rootless renamed" && read > 1 {
							name = "test.mkv"
						}
						_ = json.NewEncoder(w).Encode([]map[string]any{{"name": name, "size": 1024, "progress": 1}})
						return
					}
					if queryHash != hash {
						t.Errorf("unexpected per-task storage fetch: %s %s", req.Method, req.URL)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if req.URL.Path == "/api/v2/torrents/export" {
						if tc.storage == "wrong export" {
							_, _ = io.WriteString(w, "invalid")
							return
						}
						export := original
						if tc.storage == "list only" || tc.storage == "foreign list" {
							extra := ""
							if tc.storage == "foreign list" {
								extra = "l20:https://other.test/ae"
							}
							prefix := fmt.Sprintf("d13:announce-listll%d:%se%se4:info", len(tracker), tracker, extra)
							_, info, _ := strings.Cut(string(original), "4:info")
							export = []byte(prefix + info)
						}
						_, _ = w.Write(export)
						return
					}
					name := "test.mkv"
					if tc.storage == "renamed" {
						name = "renamed.mkv"
					}
					_ = json.NewEncoder(w).Encode([]map[string]any{{"name": name, "size": 1024, "progress": *candidate.Progress}})
				case "/api/v2/torrents/info":
					count := infoReads.Add(1)
					query := req.URL.Query()
					if writes.Load() != 0 {
						if req.Method != http.MethodGet || query.Get("hashes") != hash || query.Has("tag") || query.Get("limit") != "2" {
							t.Errorf("readback must look up the exact hash: %s %s", req.Method, req.URL)
						}
						switch tc.result {
						case "readded":
							newer := row
							newer.AddedOn++
							_ = json.NewEncoder(w).Encode([]TaggedQBTorrent{newer})
						case "invalid":
							_, _ = io.WriteString(w, "null")
						default:
							_, _ = io.WriteString(w, "[]")
						}
						return
					}
					if req.Method != http.MethodGet || len(query) != 0 || req.Header.Get("Cache-Control") == "" {
						t.Errorf("pre-delete lookup must request a fresh whole inventory: %s %s", req.Method, req.URL)
					}
					switch tc.info {
					case "duplicate":
						_ = json.NewEncoder(w).Encode([]tjuptStorageRow{candidate, candidate})
					case "denied":
						w.WriteHeader(http.StatusForbidden)
					case "null":
						_, _ = io.WriteString(w, "null")
					case "missing":
						_, _ = io.WriteString(w, "[]")
					default:
						next := candidate
						if count > 1 && tc.storage == "moved" {
							next.ContentPath = "/qb/saved/wrong.mkv"
						}
						inventory := []tjuptStorageRow{next}
						switch tc.storage {
						case "shared", "shared temporary", "independent", "missing temp field", "rootless independent", "rootless shared", "rootless renamed", "nested external symlink":
							inventory = append(inventory, other)
						case "added":
							if count > 1 {
								inventory = append(inventory, other)
							}
						}
						_ = json.NewEncoder(w).Encode(inventory)
					}
				case "/api/v2/torrents/delete":
					writes.Add(1)
					formErr := req.ParseForm()
					if req.Method != http.MethodPost || formErr != nil || req.PostForm.Get("hashes") != hash ||
						req.PostForm.Get("deleteFiles") != "true" || len(req.PostForm) != 2 {
						t.Errorf("delete must affect the files of exactly one hash: %s %+v %v", req.Method, req.PostForm, formErr)
					}
					if trackerReads.Load() != 1 || infoReads.Load() != 2 {
						t.Errorf("delete attempted without native tracker and torrent readbacks")
					}
					switch tc.result {
					case "uncertain":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "unexpected body":
						_, _ = io.WriteString(w, "unexpected")
					default:
						if err := os.Remove(target); err != nil && (tc.storage != "missing zero" || !errors.Is(err, os.ErrNotExist)) {
							t.Errorf("fake qB failed to remove fixture: %v", err)
						}
						w.WriteHeader(http.StatusNoContent)
					}
				default:
					t.Errorf("unexpected operation: %s %s", req.Method, req.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := Downloader{Type: "qbittorrent", Enabled: true, Host: server.URL, APIKey: "fake-test-api-key"}
			client = client.WithEffectGuard(func() error { return tc.guard })
			marker := tc.marker
			if marker == "" {
				marker = tjuptMockMarker
			}
			normalizedInput := strings.ToUpper(hash)
			var err error
			if tc.cancel {
				err = client.RemoveCancelledTjuptFeedTorrent(context.Background(), normalizedInput, tjuptMockAddedOn, marker, tc.code, storage)
			} else {
				err = client.RemoveTjuptFeedTorrent(context.Background(), normalizedInput, tjuptMockAddedOn, marker, threshold, storage)
			}
			if !errors.Is(err, tc.wantErr) || writes.Load() != tc.wantPost {
				t.Fatalf("got error %v and %d writes, want %v and %d writes", err, writes.Load(), tc.wantErr, tc.wantPost)
			}
			if err == nil && infoReads.Load() != 3 {
				t.Fatalf("expected an exact absent readback after the only POST, got %d reads", infoReads.Load())
			}
		})
	}
}
