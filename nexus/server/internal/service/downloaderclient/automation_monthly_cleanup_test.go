package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	monthlySourceHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	monthlyTargetHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	monthlyOtherHash  = "cccccccccccccccccccccccccccccccccccccccc"
	monthlySourceURL  = "https://source.example/announce"
	monthlyTargetURL  = "https://target.example/announce"
	monthlyFullAge    = 30 * 24 * 3600
)

type monthlyFixture struct {
	rows     []automationDuplicateTorrent
	files    map[string][]map[string]any
	trackers map[string][]map[string]any
	group    []MonthlyCleanupTorrent
}

func monthlyCleanupFixture() monthlyFixture {
	seeded := int64(monthlyFullAge)
	source := duplicateTestRow(monthlySourceHash, "/nas", "/nas/Film", "stalledUP", "starpt-auto-source, keep-user-tag")
	source.AddedOn, source.SeedingTime = 1234, &seeded
	target := duplicateTestRow(monthlyTargetHash, "/nas", "/nas/Film", "uploading", "target-label")
	target.AddedOn, target.SeedingTime = 5678, &seeded
	other := duplicateTestRow(monthlyOtherHash, "/nas", "/nas/Other Film", "forcedUP", "")
	return monthlyFixture{
		rows: []automationDuplicateTorrent{source, target, other},
		files: map[string][]map[string]any{
			monthlySourceHash: {{"name": "Film/movie.mkv", "progress": 1, "size": 4096}},
			monthlyTargetHash: {{"name": "Film/movie.mkv", "progress": 1, "size": 4096}},
			monthlyOtherHash:  {{"name": "Other Film/movie.mkv", "progress": 1, "size": 4096}},
		},
		trackers: map[string][]map[string]any{
			monthlySourceHash: {{"url": monthlySourceURL, "status": 2}, {"url": "** [DHT] **", "status": 0}},
			monthlyTargetHash: {{"url": monthlyTargetURL, "status": 2}},
		},
		group: []MonthlyCleanupTorrent{
			{Hash: monthlySourceHash, SavePath: "/nas", TaskID: "auto-source", TrackerURLs: []string{monthlySourceURL}, Files: map[string]int64{"Film/movie.mkv": 4096}},
			{Hash: monthlyTargetHash, SavePath: "/nas", TaskID: "auto-target", AddedOn: 5678, TrackerURLs: []string{monthlyTargetURL}, Files: map[string]int64{"Film/movie.mkv": 4096}},
		},
	}
}

// TestMonthlyCleanupDeletesGroupOnce 验证同组共享文件与同目录但文件不相交的种子可正确区分。
func TestMonthlyCleanupDeletesGroupOnce(t *testing.T) {
	fixture := monthlyCleanupFixture()
	var authorized, posts, otherReads atomic.Int32
	qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			if !strings.Contains(r.Header.Get("Cache-Control"), "no-cache") {
				t.Error("清单未要求重新验证缓存")
			}
			_ = json.NewEncoder(w).Encode(fixture.rows)
		case "/api/v2/torrents/files":
			hash := r.URL.Query().Get("hash")
			if hash == monthlyOtherHash {
				otherReads.Add(1)
			}
			_ = json.NewEncoder(w).Encode(fixture.files[hash])
		case "/api/v2/torrents/trackers":
			_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
		case "/api/v2/torrents/delete":
			posts.Add(1)
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost ||
				r.Form.Get("hashes") != monthlySourceHash+"|"+monthlyTargetHash ||
				r.Form.Get("deleteFiles") != "true" || authorized.Load() != 1 {
				t.Errorf("意外的整组删除请求 %s %v", r.Method, r.Form)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("未知请求 %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	d := duplicateTestDownloader(qb.URL)
	err := d.DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func(paths []string) error {
		authorized.Add(1)
		if !reflect.DeepEqual(paths, []string{"/nas/Film", "/nas/Film"}) || posts.Load() != 0 {
			t.Errorf("发出删除前的授权路径不符 %v", paths)
		}
		return nil
	})
	if err != nil || posts.Load() != 1 || authorized.Load() != 1 || otherReads.Load() != 1 {
		t.Fatalf("整组删除结果 %v，请求 %d，授权 %d，其他种子文件读取 %d", err, posts.Load(), authorized.Load(), otherReads.Load())
	}
}

// TestMonthlyCleanupRejectsUnsafeGroup 验证单个成员或外部引用不明确时整组都不产生写入。
func TestMonthlyCleanupRejectsUnsafeGroup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*monthlyFixture)
		wantErr string
	}{
		{"其他种子同目录", func(f *monthlyFixture) { f.rows[2].ContentPath = "/nas/fILM" }, "共用"},
		{"外部目录别名", func(f *monthlyFixture) {
			f.rows[2].SavePath, f.rows[2].ContentPath = "/alias/nas", "/alias/nas/fILM/extras"
		}, "共用"},
		{"外部文件别名", func(f *monthlyFixture) {
			f.rows[2].SavePath, f.rows[2].ContentPath = "/alias/other", "/alias/other/movie.mkv"
		}, "共用"},
		{"其他种子重命名文件", func(f *monthlyFixture) { f.files[monthlyOtherHash][0]["name"] = "Film/movie.mkv" }, "共用"},
		{"其他种子临时路径", func(f *monthlyFixture) { f.rows[2].DownloadPath = "/nas/Film/partial" }, "共用"},
		{"名单缺少目标", func(f *monthlyFixture) { f.rows = append(f.rows[:1], f.rows[2:]...) }, "缺少"},
		{"目标添加时间改变", func(f *monthlyFixture) { f.rows[1].AddedOn++ }, "归属"},
		{"缺少目标回执", func(f *monthlyFixture) { f.group[1].AddedOn = 0 }, "归属"},
		{"保存路径改变", func(f *monthlyFixture) { f.rows[1].ContentPath = "/tmp/Film" }, "保存路径"},
		{"目标仍在下载", func(f *monthlyFixture) { f.rows[1].State = "downloading" }, "仍在下载"},
		{"未登记做种时长", func(f *monthlyFixture) { f.rows[1].SeedingTime = nil }, "做种时长"},
		{"做种不足", func(f *monthlyFixture) { age := int64(monthlyFullAge - 1); f.rows[1].SeedingTime = &age }, "做种时长"},
		{"文件未完成", func(f *monthlyFixture) { f.files[monthlyTargetHash][0]["progress"] = 0.2 }, "文件清单"},
		{"缺少原种布局", func(f *monthlyFixture) { f.group[1].Files = nil }, "原种文件清单"},
		{"哈希不变但文件改名", func(f *monthlyFixture) { f.files[monthlyTargetHash][0]["name"] = "Film/renamed.mkv" }, "文件清单"},
		{"文件大小不同", func(f *monthlyFixture) { f.files[monthlyTargetHash][0]["size"] = 4095 }, "文件清单"},
		{"文件大小缺失", func(f *monthlyFixture) { delete(f.files[monthlyTargetHash][0], "size") }, "文件清单"},
		{"内容根目录改变", func(f *monthlyFixture) { f.rows[1].ContentPath = "/nas/Renamed" }, "内容路径"},
		{"文件路径越界", func(f *monthlyFixture) { f.files[monthlyTargetHash][0]["name"] = "../Film/movie.mkv" }, "文件清单"},
		{"专用保种保护", func(f *monthlyFixture) { f.rows[1].Tags = "用户标签, 禁止删除" }, "保种保护"},
		{"额外辅种 Tracker", func(f *monthlyFixture) {
			f.trackers[monthlyTargetHash] = append(f.trackers[monthlyTargetHash], map[string]any{"url": "https://other.example/sensitive", "status": 2})
		}, "Tracker 状态"},
		{"Tracker 异常", func(f *monthlyFixture) { f.trackers[monthlyTargetHash][0]["status"] = 4 }, "Tracker 状态"},
		{"站点保种未满", func(f *monthlyFixture) { f.trackers[monthlyTargetHash][0]["msg"] = "minimum seeding time not met" }, "保种保护"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := monthlyCleanupFixture()
			tc.change(&fixture)
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					_ = json.NewEncoder(w).Encode(fixture.rows)
				case "/api/v2/torrents/files":
					_ = json.NewEncoder(w).Encode(fixture.files[r.URL.Query().Get("hash")])
				case "/api/v2/torrents/trackers":
					_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
				default:
					t.Errorf("意外的删除或未知请求 %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			err := duplicateTestDownloader(qb.URL).DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func([]string) error {
				t.Error("预检失败时不应请求授权")
				return nil
			})
			var skip *MonthlyCleanupSkip
			if !errors.As(err, &skip) || !strings.Contains(skip.Error(), tc.wantErr) || strings.Contains(skip.Error(), "sensitive") {
				t.Fatalf("错误不符 %v，预期 %q", err, tc.wantErr)
			}
		})
	}
}

// TestMonthlyCleanupAuthorizesBeforeWriteAndDoesNotRetry 验证拒绝授权与未知回执不会触发第二次删除。
func TestMonthlyCleanupAuthorizesBeforeWriteAndDoesNotRetry(t *testing.T) {
	for _, deny := range []bool{true, false} {
		t.Run(fmt.Sprint(deny), func(t *testing.T) {
			fixture := monthlyCleanupFixture()
			var posts atomic.Int32
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					_ = json.NewEncoder(w).Encode(fixture.rows)
				case "/api/v2/torrents/files":
					_ = json.NewEncoder(w).Encode(fixture.files[r.URL.Query().Get("hash")])
				case "/api/v2/torrents/trackers":
					_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
				case "/api/v2/torrents/delete":
					posts.Add(1)
					w.Header().Set("Content-Length", "10")
					_, _ = w.Write([]byte("Ok."))
				}
			})
			rejected := errors.New("测试拒绝")
			err := duplicateTestDownloader(qb.URL).DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func([]string) error {
				if deny {
					return rejected
				}
				return nil
			})
			if deny {
				if !errors.Is(err, rejected) || posts.Load() != 0 {
					t.Fatalf("拒绝授权结果 %v，请求 %d", err, posts.Load())
				}
			} else if err == nil || posts.Load() != 1 {
				t.Fatalf("未知回执结果 %v，请求 %d", err, posts.Load())
			}
		})
	}
}

// TestMonthlyCleanupGroupReadback 验证部分移除和无效回执均无法结案。
func TestMonthlyCleanupGroupReadback(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		done bool
		fail bool
	}{
		{"全部移除", "[]", true, false},
		{"部分移除", `[{"hash":"` + monthlyTargetHash + `"}]`, false, false},
		{"返回无关种子", `[{"hash":"` + monthlyOtherHash + `"}]`, false, true},
		{"空对象", "null", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/torrents/info" || r.URL.Query().Get("hashes") != monthlySourceHash+"|"+monthlyTargetHash {
					t.Errorf("意外请求 %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprint(w, tc.body)
			})
			done, err := duplicateTestDownloader(qb.URL).AutomationMonthGroupRemoved(context.Background(), []string{monthlySourceHash, monthlyTargetHash})
			if done != tc.done || (err != nil) != tc.fail {
				t.Fatalf("回读结果 %t %v", done, err)
			}
		})
	}
}

// TestMonthlyCleanupTargetReceiptOnlyRemovesOwnTag 验证目标种归属回执、与用户标签并存及重复归一化。
func TestMonthlyCleanupTargetReceiptOnlyRemovesOwnTag(t *testing.T) {
	marker := AutomationTargetOwnershipTag("auto-target")
	if marker != "starpt-target-auto-target" || AutomationTargetOwnershipTag("manual") != "" {
		t.Fatalf("目标回执标签无效 %q", marker)
	}
	var removed, guarded atomic.Int32
	qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("hashes") != monthlyTargetHash {
				t.Error("目标回执未按精确哈希读取")
			}
			row := automationDuplicateTorrent{Hash: monthlyTargetHash, AddedOn: 5678, SavePath: "/nas", Tags: "用户标签"}
			if removed.Load() == 0 {
				row.Tags += ", " + marker
			}
			_ = json.NewEncoder(w).Encode([]automationDuplicateTorrent{row})
		case "/api/v2/torrents/removeTags":
			if err := r.ParseForm(); err != nil || r.Form.Get("tags") != marker ||
				r.Form.Get("hashes") != monthlyTargetHash || guarded.Load() != 1 {
				t.Errorf("标签移除范围无效 %s %v", r.Method, r.Form)
			}
			removed.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("未知请求 %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx := context.Background()
	d := duplicateTestDownloader(qb.URL).WithEffectGuard(func() error { guarded.Add(1); return nil })
	if added, err := d.ReadAutomationTargetReceipt(ctx, monthlyTargetHash, "auto-target", "/nas"); err != nil || added != 5678 {
		t.Fatalf("回执读取结果 %d %v", added, err)
	}
	if err := d.NormalizeAutomationTargetReceipt(ctx, monthlyTargetHash, "auto-target", "/nas", 8900); err == nil {
		t.Fatal("添加时间不符时移除了标签")
	}
	for i := 0; i < 2; i++ {
		if err := d.NormalizeAutomationTargetReceipt(ctx, monthlyTargetHash, "auto-target", "/nas", 5678); err != nil {
			t.Fatalf("目标标签归一化失败 %v", err)
		}
	}
	if removed.Load() != 1 || guarded.Load() != 1 {
		t.Fatalf("移除请求 %d，授权 %d", removed.Load(), guarded.Load())
	}
	if added, err := d.ReadAutomationTargetReceipt(ctx, monthlyTargetHash, "auto-target", "/nas"); err != nil || added != 0 {
		t.Fatalf("已清理标签的回执仍被识别 %d %v", added, err)
	}
}

// TestMonthlyCleanupLegacyTargetWindow 验证旧目标的闭区间上下边界和证据格式。
func TestMonthlyCleanupLegacyTargetWindow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		added  int64
		after  int64
		before int64
		taskID string
		saved  int64
		want   bool
	}{
		{"窗首", 1234, 1234, 4834, "", 0, true},
		{"窗尾", 4834, 1234, 4834, "", 0, true},
		{"窗外之前", 1233, 1234, 4834, "", 0, false},
		{"窗外之后", 4835, 1234, 4834, "", 0, false},
		{"窗口过宽", 1234, 1234, 4835, "", 0, false},
		{"缺少起点", 1234, 0, 1234, "", 0, false},
		{"序号倒置", 1234, 1234, 1233, "", 0, false},
		{"源种不能使用窗口", 1234, 1234, 1234, "auto-source", 0, false},
		{"回执时间冲突", 1234, 1234, 1234, "", 999, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := automationDuplicateTorrent{AddedOn: tc.added, Tags: "starpt-auto-source"}
			item := MonthlyCleanupTorrent{TaskID: tc.taskID, AddedOn: tc.saved, LegacyAfter: tc.after, LegacyBefore: tc.before}
			if got := monthlyCleanupOwnsTorrent(row, item); got != tc.want {
				t.Fatalf("归属判定 %t，预期 %t", got, tc.want)
			}
		})
	}
}

// TestMonthlyCleanupRefreshesInventoryBeforeCommit 验证耗时检查期间新增引用或更换同组实例会被拦截。
func TestMonthlyCleanupRefreshesInventoryBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		read  int32
		alter func([]automationDuplicateTorrent) []automationDuplicateTorrent
	}{
		{"组成员实例已更换", 2, func(rows []automationDuplicateTorrent) []automationDuplicateTorrent { rows[0].AddedOn++; return rows }},
		{"新增共享种子", 2, func(rows []automationDuplicateTorrent) []automationDuplicateTorrent {
			rows[2].ContentPath = "/nas/Film"
			return rows
		}},
		{"读取外部文件时新增项目", 3, func(rows []automationDuplicateTorrent) []automationDuplicateTorrent {
			return append(rows, duplicateTestRow(strings.Repeat("d", 40), "/nas", "/nas/Film", "uploading", ""))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := monthlyCleanupFixture()
			var reads atomic.Int32
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					rows := append([]automationDuplicateTorrent(nil), fixture.rows...)
					if reads.Add(1) >= tc.read {
						rows = tc.alter(rows)
					}
					_ = json.NewEncoder(w).Encode(rows)
				case "/api/v2/torrents/files":
					_ = json.NewEncoder(w).Encode(fixture.files[r.URL.Query().Get("hash")])
				case "/api/v2/torrents/trackers":
					_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
				default:
					t.Errorf("意外的请求 %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			err := duplicateTestDownloader(qb.URL).DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func([]string) error {
				t.Error("清单变更时不应请求授权")
				return nil
			})
			var skip *MonthlyCleanupSkip
			if !errors.As(err, &skip) || reads.Load() < tc.read {
				t.Fatalf("清单刷新后错误 %v，读取次数 %d", err, reads.Load())
			}
		})
	}
}

// TestMonthlyCleanupRefreshesFileAndTrackerEvidence 验证清单保持不变时也会发现后续的文件改名或辅种加入。
func TestMonthlyCleanupRefreshesFileAndTrackerEvidence(t *testing.T) {
	for _, changed := range []string{"files", "trackers"} {
		t.Run(changed, func(t *testing.T) {
			fixture := monthlyCleanupFixture()
			var reads atomic.Int32
			qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					_ = json.NewEncoder(w).Encode(fixture.rows)
				case "/api/v2/torrents/" + changed:
					hash := r.URL.Query().Get("hash")
					data := fixture.files[hash]
					if changed == "trackers" {
						data = fixture.trackers[hash]
					}
					if hash == monthlyTargetHash && reads.Add(1) == 2 {
						if changed == "files" {
							data = []map[string]any{{"name": "Film/renamed.mkv", "progress": 1, "size": 4096}}
						} else {
							data = append(append([]map[string]any(nil), data...), map[string]any{"url": "https://extra.example/announce", "status": 2})
						}
					}
					_ = json.NewEncoder(w).Encode(data)
				case "/api/v2/torrents/files":
					_ = json.NewEncoder(w).Encode(fixture.files[r.URL.Query().Get("hash")])
				case "/api/v2/torrents/trackers":
					_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
				default:
					t.Errorf("意外的请求 %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			err := duplicateTestDownloader(qb.URL).DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func([]string) error {
				t.Error("最终文件或 Tracker 变更时不应请求授权")
				return nil
			})
			var skip *MonthlyCleanupSkip
			if !errors.As(err, &skip) || reads.Load() != 2 {
				t.Fatalf("证据刷新结果 %v，读取次数 %d", err, reads.Load())
			}
		})
	}
}

// TestMonthlyCleanupMountedAlias 模拟两条远端路径映射到同一目录，名称也不同。
func TestMonthlyCleanupMountedAlias(t *testing.T) {
	dir := t.TempDir()

	rows := []automationDuplicateTorrent{{Hash: monthlyOtherHash, State: "uploading", SavePath: "/outside", ContentPath: "/outside/renamed"}}
	group := []MonthlyCleanupTorrent{{SavePath: "/data", LocalPath: func(p string) string {
		if p == "/outside/renamed" || p == "/data/original" {
			return dir
		}
		return p
	}}}
	if err := verifyMonthlyCleanupExternalFiles(nil, rows, nil, []string{"/data/original"}, group); err == nil || !strings.Contains(err.Error(), "共用") {
		t.Fatal("未识别挂载别名", err)
	}
}

func TestMonthlyCleanupOtherDownloader(t *testing.T) {
	root := map[string]any{"downloaders": []any{map[string]any{"id": "a"}, map[string]any{"id": "b", "enabled": true}}}
	if MonthlyCleanupSingleDownloader(root, "a") {
		t.Fatal("另一个下载器的挂载未知")
	}
	root["downloaders"].([]any)[1].(map[string]any)["enabled"] = false
	if !MonthlyCleanupSingleDownloader(root, "a") {
		t.Fatal("未使用的下载器不应拦截")
	}
}

func TestMonthlyCleanupLeafMount(t *testing.T) {
	fixture := monthlyCleanupFixture()
	dir := t.TempDir()
	other := t.TempDir()
	file := filepath.Join(dir, "data")
	if err := os.WriteFile(file, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.group[0].LocalPath = func(name string) string {
		switch name {
		case "/nas/Film":
			return dir
		case "/nas/Other Film/invisible.mkv":
			return filepath.Join(other, "not-visible")
		case "/nas/Film/movie.mkv", "/nas/Other Film/movie.mkv":
			return file
		default:
			return other
		}
	}
	qb := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode(fixture.rows)
		case "/api/v2/torrents/files":
			_ = json.NewEncoder(w).Encode(fixture.files[r.URL.Query().Get("hash")])
		case "/api/v2/torrents/trackers":
			_ = json.NewEncoder(w).Encode(fixture.trackers[r.URL.Query().Get("hash")])
		default:
			t.Error(r.URL.Path)
		}
	})
	for _, scenario := range []struct{ name, reason string }{
		{"Other Film/movie.mkv", "共用"},
		{"Other Film/invisible.mkv", "不可见"},
	} {
		fixture.files[monthlyOtherHash][0]["name"] = scenario.name
		err := duplicateTestDownloader(qb.URL).DeleteAutomationMonthGroup(context.Background(), fixture.group, monthlyFullAge, func([]string) error { t.Fatal("不应删除"); return nil })
		if err == nil || !strings.Contains(err.Error(), scenario.reason) {
			t.Fatal(scenario.name, err)
		}
	}
}
