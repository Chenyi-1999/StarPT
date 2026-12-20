package downloaderclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestAutomationSourceDeletionRequiresExclusiveStorage 覆盖从本地文件核对到 qB 请求的安全门槛。
func TestAutomationSourceDeletionRequiresExclusiveStorage(t *testing.T) {
	const save = "/nas/data"
	const root = save + "/movie"
	for _, tc := range []struct {
		name        string
		file        string
		progress    float64
		suffix      bool
		extra       bool
		link        string
		unmapped    bool
		qbName      string
		alias       bool
		outsideLink string
		change      string
		want        bool
	}{
		{name: "complete", file: "video.mkv", progress: 1, want: true},
		{name: "completed original suffix", suffix: true, file: "video.mkv", progress: 1, want: true},
		{name: "suffix with extra file", suffix: true, file: "video.mkv", progress: 1, extra: true},
		{name: "suffix with wrong size", suffix: true, file: "video.mkv", progress: 1, change: "size"},
		{name: "suffix shared via alias", suffix: true, file: "video.mkv", progress: 1, alias: true},
		{name: "suffix with hard link", suffix: true, file: "video.mkv", progress: 1, link: "hard"},
		{name: "suffix with symlink", suffix: true, file: "video.mkv", progress: 1, link: "symbolic"},
		{name: "suffix missing from disk", suffix: true, progress: 1},
		{name: "suffix temporary file only", suffix: true, file: "video.mkv.!qB", progress: 1},
		{name: "suffix with partial file", suffix: true, file: "video.mkv", progress: 0.9},
		{name: "suffix with remaining bytes", suffix: true, file: "video.mkv", progress: 1, change: "remaining"},
		{name: "suffix no longer complete", suffix: true, file: "video.mkv", progress: 1, change: "progress"},
		{name: "suffix missing progress", suffix: true, file: "video.mkv", progress: 1, change: "unknown"},
		{name: "suffix with renamed qB file", suffix: true, file: "video.mkv", progress: 1, qbName: "movie/renamed.mkv"},
		{name: "suffix unchanged in qB", suffix: true, file: "video.mkv", progress: 1, qbName: "movie/video.mkv.!qB"},
		{name: "partially downloaded", file: "video.mkv.!qB", progress: 0.5, want: true},
		{name: "no payload yet", want: true},
		{name: "local file not downloaded by qB", file: "video.mkv"},
		{name: "missing expected file", progress: 0.5},
		{name: "foreign file in payload", file: "video.mkv", progress: 1, extra: true},
		{name: "symbolic link", file: "video.mkv", progress: 1, link: "symbolic"},
		{name: "hard link", file: "video.mkv", progress: 1, link: "hard"},
		{name: "unknown mount", unmapped: true},
		{name: "other torrent mapped to same payload", file: "video.mkv", progress: 1, alias: true},
		{name: "link in another torrent points to source", file: "video.mkv", progress: 1, outsideLink: "source"},
		{name: "unrelated link in another torrent", file: "video.mkv", progress: 1, outsideLink: "unrelated", want: true},
		{name: "another torrent moved during the file check", file: "video.mkv", progress: 1, change: "other"},
		{name: "torrent readded during the file check", file: "video.mkv", progress: 1, change: "source"},
		{name: "other torrent files change before deletion", file: "video.mkv", progress: 1, change: "file"},
		{name: "other torrent unmapped", file: "video.mkv", progress: 1, change: "unmapped"},
		{name: "changed layout", file: "video.mkv", progress: 1, qbName: "movie/renamed.mkv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveDir := t.TempDir()
			movieDir := filepath.Join(saveDir, "movie")
			if err := os.Mkdir(movieDir, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.file != "" {
				p := filepath.Join(movieDir, tc.file)
				switch tc.link {
				case "hard", "symbolic":
					target := filepath.Join(saveDir, "outside")
					if err := os.WriteFile(target, []byte("data"), 0600); err != nil {
						t.Fatal(err)
					}
					link := os.Link
					if tc.link == "symbolic" {
						link = os.Symlink
					}
					if err := link(target, p); err != nil {
						t.Skipf("无法创建测试链接：%v", err)
					}
				default:
					data := []byte("data")
					if tc.change == "size" {
						data = data[:3]
					}
					if err := os.WriteFile(p, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.extra {
				if err := os.WriteFile(filepath.Join(movieDir, "other-file"), []byte("private"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.outsideLink != "" {
				otherDir := filepath.Join(saveDir, "other")
				if err := os.Mkdir(otherDir, 0700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(movieDir, tc.file)
				if tc.outsideLink == "unrelated" {
					target = filepath.Join(saveDir, "unrelated")
					if err := os.WriteFile(target, []byte("ordinary"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, filepath.Join(otherDir, "link")); err != nil {
					t.Skipf("无法创建测试链接：%v", err)
				}
			}
			qbName := tc.qbName
			if qbName == "" {
				qbName = "movie/video.mkv"
			}
			otherInfo, statErr := os.Stat(filepath.Join(saveDir, "outside"))
			if statErr != nil && !os.IsNotExist(statErr) {
				t.Fatal(statErr)
			}
			storage := TjuptCleanupStorage{
				LocalPath: func(remote string) string {
					if tc.unmapped {
						return ""
					}
					if tc.alias && remote == "/elsewhere" {
						return saveDir
					}
					if tc.alias && remote == "/elsewhere/alias" {
						return movieDir
					}
					if remote == save {
						return saveDir
					}
					if relative, ok := strings.CutPrefix(remote, save+"/"); ok {
						return filepath.Join(saveDir, filepath.FromSlash(relative))
					}
					return ""
				},
				SingleLink: func(_ string, info os.FileInfo) bool {
					return otherInfo == nil || !os.SameFile(info, otherInfo)
				},
			}
			var authorized, writes, reads, fileReads atomic.Int32
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					fresh := reads.Add(1) > 1
					source := duplicateTestRow(duplicateTestHash, save, root, "downloading", duplicateTestTag)
					source.AddedOn = 123
					if tc.change == "remaining" {
						*source.AmountLeft = 1
					}
					if tc.change == "unknown" {
						source.Progress = nil
					}
					if fresh && tc.change == "progress" {
						*source.Progress = 0.9
					}
					if fresh && tc.change == "source" {
						source.AddedOn++
					}
					switch {
					case tc.alias || tc.change == "unmapped":
						duplicateTestRespond(w, source, duplicateTestRow(duplicateTestOtherHash, "/elsewhere", "/elsewhere/alias", "uploading", ""))
					case tc.outsideLink != "" || tc.change == "other" || tc.change == "file":
						other := duplicateTestRow(duplicateTestOtherHash, save, save+"/other", "uploading", "")
						if fresh && tc.change == "other" {
							other.ContentPath = root
						}
						duplicateTestRespond(w, source, other)
					default:
						duplicateTestRespond(w, source)
					}
				case "/api/v2/torrents/files":
					name := qbName
					if r.URL.Query().Get("hash") == duplicateTestOtherHash {
						name = "other/link"
						if tc.change == "file" && fileReads.Add(1) > 1 {
							name = "movie/video.mkv"
						}
					}
					fmt.Fprintf(w, `[{"name":%q,"size":4,"progress":%v}]`, name, tc.progress)
				case "/api/v2/torrents/delete":
					writes.Add(1)
					if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.PostForm.Get("hashes") != duplicateTestHash ||
						r.PostForm.Get("deleteFiles") != "true" || authorized.Load() != 1 {
						t.Error("qB 删除请求缺少授权或文件删除参数")
					}
				default:
					t.Errorf("未料到的 qB 请求 %v", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			d := duplicateTestDownloader(qb.URL)
			name := "movie/video.mkv"
			if tc.suffix {
				name += tjuptPartialSuffix
			}
			err := d.DeleteAutomationSourceWithFiles(context.Background(), duplicateTestHash, duplicateTestTask, save, storage,
				map[string]int64{name: 4}, func(content string) error {
					if content != root {
						return errors.New("载荷根错误")
					}
					authorized.Add(1)
					return nil
				})
			if (err == nil) != tc.want || (authorized.Load() == 1) != tc.want || (writes.Load() == 1) != tc.want {
				t.Fatalf("删除结果=%v 授权=%d 请求=%d 预期=%t", err, authorized.Load(), writes.Load(), tc.want)
			}
		})
	}
}

// TestAutomationSourceDeletionRequiresReadbackArray 仅完整且成功的空数组可证明指定哈希不存在。
func TestAutomationSourceDeletionRequiresReadbackArray(t *testing.T) {
	for _, tc := range []struct {
		body string
		code int
		want bool
	}{
		{body: "[]", code: http.StatusOK, want: true},
		{body: "[]", code: http.StatusPartialContent},
		{body: "", code: http.StatusNoContent},
		{body: "null", code: http.StatusOK},
		{body: "{}", code: http.StatusOK},
		{body: "[", code: http.StatusOK},
		{body: "[null]", code: http.StatusOK},
		{body: "[] null", code: http.StatusOK},
	} {
		t.Run(fmt.Sprintf("%d %q", tc.code, tc.body), func(t *testing.T) {
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/torrents/info" ||
					r.URL.Query().Get("hashes") != duplicateTestHash || r.Header.Get("Cache-Control") != "no-cache, no-store" {
					t.Errorf("意外的 qB 读回请求 %v", r.URL)
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			})
			done, err := duplicateTestDownloader(qb.URL).AutomationSourceDeletionComplete(context.Background(), duplicateTestHash)
			if done != tc.want || (err == nil) != tc.want {
				t.Fatalf("删除读回=%v 错误=%v 预期=%v", done, err, tc.want)
			}
		})
	}
}

// TestAutomationSourceDeletionLayout 确保兼容只作用于一次文件后缀，拒绝歧义和越界路径。
func TestAutomationSourceDeletionLayout(t *testing.T) {
	const origin = "/nas/data"
	original := map[string]int64{"book/01.m4a.!qB": 2, "book/02.m4a": 3}
	layout, normalized, err := automationSourceDeleteLayout(original)
	if err != nil || !normalized || len(layout) != 2 || layout["book/01.m4a"] != 2 ||
		layout["book/02.m4a"] != 3 || original["book/01.m4a.!qB"] != 2 {
		t.Fatalf("原种或核对清单有误：%v %v %v", original, layout, err)
	}
	for _, names := range [][]string{
		{"book/a.!qB", "book/a"}, {"book/a.!qB", "book/A"},
		{"book/é.!qB", "book/e\u0301"}, {"book/a.!qB", "book/A/b"},
		{"book/.!qB"}, {"book/..!qB"}, {"book/...!qB"}, {"book/ .!qB"},
		{"book/a .!qB"}, {"book/a..!qB"}, {"book/ a.!qB"},
		{"book/a.!qB.!qB"}, {"book/a.!qb"}, {"book.!qB/file"},
		{"book/../a.!qB"}, {"/book/a.!qB"},
	} {
		files := make(map[string]int64)
		for _, name := range names {
			files[name] = 1
		}
		candidate, _, err := automationSourceDeleteLayout(files)
		if err == nil {
			_, err = automationSourceDeleteRoot(origin, origin+"/book", candidate)
		}
		if err == nil {
			t.Errorf("不应接受布局 %q", names)
		}
	}
}
