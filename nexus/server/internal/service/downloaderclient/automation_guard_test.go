package downloaderclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
)

func TestDisableAfterStateReadPreventsAddPOST(t *testing.T) {
	var allowed atomic.Bool
	allowed.Store(true)
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("missing independent Bearer header")
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.1.2")
		case "/api/v2/torrents/info":
			allowed.Store(false)
			fmt.Fprint(w, "[]")
		default:
			writes.Add(1)
			fmt.Fprint(w, "Ok.")
		}
	}))
	defer server.Close()
	tracker := "https://127.0.0.1/announce"
	info := "d6:lengthi1e4:name4:test12:piece lengthi1e6:pieces20:012345678901234567897:privatei1ee"
	data := []byte(fmt.Sprintf("d8:announce%d:%s4:info%se", len(tracker), tracker, info))
	meta, err := acquirefetch.ParseTorrentMeta(data)
	if err != nil {
		t.Fatal(err)
	}
	downloader := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}.WithEffectGuard(func() error {
		if !allowed.Load() {
			return errors.New("disabled")
		}
		return nil
	})
	if downloader.AddSourceTorrent(data, "fixture.torrent", "/nas/data", meta.InfoHash, "") == nil {
		t.Fatal("revoked effect accepted")
	}
	if writes.Load() != 0 {
		t.Fatal("qB POST after permission revoked")
	}
}

// TestAutomationAddRejectsPreexistingHash 验证末次状态检查发现相同源种时保持未添加。
func TestAutomationAddRejectsPreexistingHash(t *testing.T) {
	tracker := "https://127.0.0.1/announce"
	info := "d6:lengthi1e4:name4:test12:piece lengthi1e6:pieces20:012345678901234567897:privatei1ee"
	data := []byte(fmt.Sprintf("d8:announce%d:%s4:info%se", len(tracker), tracker, info))
	meta, err := acquirefetch.ParseTorrentMeta(data)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.2.1")
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":%q,"save_path":"/nas/data"}]`, meta.InfoHash)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	downloader := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}
	err = downloader.AddSourceTorrent(data, "fixture.torrent", "/nas/data", meta.InfoHash, "")
	if !errors.Is(err, ErrAutomationSourceExists) || writes.Load() != 0 {
		t.Fatalf("preexisting source was not rejected before POST: %v writes=%d", err, writes.Load())
	}
}

// TestAutomationTargetAddOptions 验证首次补种传递目标选项，空值不写入标签或分类。
func TestAutomationTargetAddOptions(t *testing.T) {
	tracker := "https://127.0.0.1/announce"
	info := "d6:lengthi1e4:name4:test12:piece lengthi1e6:pieces20:012345678901234567897:privatei1ee"
	data := []byte(fmt.Sprintf("d8:announce%d:%s4:info%se", len(tracker), tracker, info))
	meta, err := acquirefetch.ParseTorrentMeta(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, savePath, tags, category string
		options                        AddTorrentOptions
		structured, wrongHash          bool
	}{
		{name: "blank", savePath: "/nas/source", options: AddTorrentOptions{Tags: []string{"", " "}, Category: " "}},
		{name: "configured", structured: true, savePath: "/nas/seed", tags: "自动转种,目标站", category: "转种", options: AddTorrentOptions{Tags: []string{" 自动转种 ", "", "目标站", "自动转种"}, Category: " 转种 "}},
		{name: "wrong receipt hash", savePath: "/nas/seed", structured: true, wrongHash: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var added, checked atomic.Bool
			var afterAddReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/app/version":
					fmt.Fprint(w, "v5.2.1")
				case "/api/v2/torrents/info":
					if !added.Load() || afterAddReads.Add(1) == 1 {
						fmt.Fprint(w, "[]")
						return
					}
					fmt.Fprintf(w, `[{"hash":%q,"save_path":%q}]`, meta.InfoHash, tc.savePath)
				case "/api/v2/torrents/add":
					if added.Swap(true) {
						t.Error("target torrent added twice")
					}
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Errorf("invalid multipart form: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					for key, want := range map[string]string{"savepath": tc.savePath, "stopped": "true", "skip_checking": "false", "autoTMM": "false", "tags": tc.tags, "category": tc.category} {
						values, present := r.MultipartForm.Value[key]
						if (want == "" && present) || (want != "" && (len(values) != 1 || values[0] != want)) {
							t.Errorf("%s = %v, want %q or omitted if blank", key, values, want)
						}
					}
					if !tc.structured {
						fmt.Fprint(w, "Ok.")
						return
					}
					receiptHash := meta.InfoHash
					if tc.wrongHash {
						receiptHash = "ffffffffffffffffffffffffffffffffffffffff"
					}
					fmt.Fprintf(w, `{"success_count":1,"failure_count":0,"pending_count":0,"added_torrent_ids":[%q]}`, receiptHash)
				case "/api/v2/torrents/recheck":
					if !added.Load() || afterAddReads.Load() < 2 || checked.Swap(true) || r.FormValue("hashes") != meta.InfoHash {
						t.Error("expected a single recheck of the added target hash after it becomes visible")
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected qB endpoint %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			downloader := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}
			err := downloader.EnsureTargetSeeding(data, "fixture.torrent", tc.savePath, meta.InfoHash, tc.options)
			if tc.wrongHash {
				if err == nil || checked.Load() || afterAddReads.Load() != 0 {
					t.Fatalf("wrong hash receipt should fail without rechecking, error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !added.Load() || !checked.Load() {
				t.Fatal("target add and recheck requests were not both sent")
			}
		})
	}
}

// TestAutomationTargetRecoveryOnlyMutatesExistingExactTorrent 验证补种恢复只对匹配任务校验或启动。
func TestAutomationTargetRecoveryOnlyMutatesExistingExactTorrent(t *testing.T) {
	const hash = "301a0dfcdfc10d4b9a5d456bb27d396a2ee8e84f"
	for _, tc := range []struct {
		name, status, path, files, writeEndpoint string
		resume, revoked                          bool
		wantError                                bool
	}{
		{name: "校验新加入的暂停任务", status: "stoppedDL", path: "/nas/seed", writeEndpoint: "/api/v2/torrents/recheck"},
		{name: "目录不匹配", status: "stoppedDL", path: "/nas/other", wantError: true},
		{name: "目标任务消失", wantError: true},
		{name: "已完整的暂停任务可启动", status: "stoppedUP", path: "/nas/seed", files: `[{"progress":1,"priority":1}]`,
			resume: true, writeEndpoint: "/api/v2/torrents/start"},
		{name: "文件尚未完整不得启动", status: "stoppedUP", path: "/nas/seed", files: `[{"progress":0.5,"priority":1}]`, resume: true},
		{name: "未校验不得启动", status: "stoppedDL", path: "/nas/seed", resume: true},
		{name: "许可撤回时跳过写操作", status: "stoppedDL", path: "/nas/seed", revoked: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/app/version":
					fmt.Fprint(w, "v5.3.1")
				case "/api/v2/torrents/info":
					if tc.status == "" {
						fmt.Fprint(w, "[]")
						return
					}
					progress, left := 0, 1
					if tc.status == "stoppedUP" {
						progress, left = 1, 0
					}
					fmt.Fprintf(w, `[{"hash":%q,"save_path":%q,"state":%q,"progress":%d,"amount_left":%d,"downloaded":0}]`,
						hash, tc.path, tc.status, progress, left)
				case "/api/v2/torrents/files":
					fmt.Fprint(w, tc.files)
				default:
					writes.Add(1)
					if r.URL.Path != tc.writeEndpoint || r.Method != http.MethodPost || r.FormValue("hashes") != hash {
						t.Errorf("unexpected qB mutation: %s %s", r.Method, r.URL.Path)
					}
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			d := (Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}).WithEffectGuard(func() error {
				if tc.revoked {
					return errors.New("disabled")
				}
				return nil
			})
			action := d.RecheckAutomationTarget
			if tc.resume {
				action = d.ResumeAutomationTarget
			}
			err := action(hash, "/nas/seed")
			if (err != nil) != tc.wantError || (writes.Load() == 1) != (tc.writeEndpoint != "") || writes.Load() > 1 {
				t.Fatalf("err=%v writes=%d", err, writes.Load())
			}
		})
	}
}

// TestAutomationStatusDistinguishesUnknownFromAbsent 防止异常下载器响应被解释为种子不存在。
func TestAutomationStatusDistinguishesUnknownFromAbsent(t *testing.T) {
	payload := atomic.Value{}
	payload.Store("[]")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.2.1")
		case "/api/v2/torrents/info":
			fmt.Fprint(w, payload.Load())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	downloader := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}
	for _, invalid := range []string{"null", "[null]", `[{}]`, `[{"hash":"different"}]`} {
		payload.Store(invalid)
		if _, err := downloader.TorrentStatus("fixture-hash"); err == nil {
			t.Fatalf("invalid evidence treated as absence: %s", invalid)
		}
	}
	payload.Store("[]")
	if status, err := downloader.TorrentStatus("fixture-hash"); err != nil || status.Found {
		t.Fatalf("explicit empty array should prove absence: %+v, %v", status, err)
	}
}

func TestTokenFailureDoesNotFallBackToLoginOrLeakResponse(t *testing.T) {
	var logins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			logins.Add(1)
		}
		http.Error(w, "sensitive-upstream-body", 401)
	}))
	defer server.Close()
	client, _ := newQBClient(Downloader{Host: server.URL, APIKey: "fixture-key", Username: "admin", Password: "unused"})
	if err := client.Login(); err == nil || logins.Load() != 0 {
		t.Fatal("token failure fell back to password login")
	}
}

func TestAutomationDirectQBRetainsNativeNASMediaProxy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("direct qB token missing")
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.2.1")
		case "/api/v2/torrents/info":
			fmt.Fprint(w, "[]")
		default:
			t.Error("unexpected proxy or write request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	root := map[string]any{"downloaders": []any{map[string]any{"id": "nas", "type": "qbittorrent", "host": server.URL, "api_key": "fixture-key", "use_proxy": true, "proxy_port": 9090, "enabled": true}}}
	d, decision, err := DecideProxy(root, "nas")
	if err != nil || !decision.Enabled {
		t.Fatal("native media proxy configuration lost")
	}
	if status, err := d.TorrentStatus("fixture-hash"); err != nil || status.Found {
		t.Fatal("automation did not use direct qB API with media proxy enabled")
	}
	if !d.UseProxy {
		t.Fatal("automation changed native media proxy configuration")
	}
}
