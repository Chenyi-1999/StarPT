package migrationflow

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pt-nexus/server/internal/config"
)

// TestRefreshMediainfoRecoversExactQBPath covers old maintenance drafts without a saved path.
func TestRefreshMediainfoRecoversExactQBPath(t *testing.T) {
	const remoteFile = "/fixture/media/Movie/film.mkv"
	hash := strings.Repeat("a", 40)
	cases := []struct {
		name, selected, cacheID, statusCase, message string
		otherQB, fillMissing, noDraft, explicitPath  bool
		wantQueries, wantMedia                       int32
		wantCode                                     int
	}{
		{name: "缺索引且只有一个可用 qB", wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "有多个 qB 时按用户明确选中的 ID 核对", selected: "fixture-qb", otherQB: true, wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "缓存的归属优先于页面同名条目", selected: "other-qb", cacheID: "fixture-qb", otherQB: true, wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "跳过停用的缓存下载器", cacheID: "disabled-qb", wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "跳过已移除的缓存下载器", cacheID: "removed-qb", wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "多 qB 且归属未知", otherQB: true, wantCode: 422, message: "无法确认这条种子所属"},
		{name: "旧草稿不存在", noDraft: true, wantCode: 404, message: "无法读取当前维护记录"},
		{name: "qB未找到", statusCase: "missing", wantQueries: 1, wantCode: 422, message: "qB 中找不到"},
		{name: "qB返回其他哈希", statusCase: "wrong-hash", wantQueries: 1, wantCode: 422, message: "无法核对"},
		{name: "qB文件未完成", statusCase: "unfinished", wantQueries: 1, wantCode: 422, message: "尚未确认"},
		{name: "qB路径不明确", statusCase: "shared-dir", wantQueries: 1, wantCode: 422, message: "独立文件或目录"},
		{name: "补回的原盘路径不启动依赖缓存的 BDInfo", statusCase: "bdmv", wantQueries: 1, wantMedia: 1, wantCode: 422, message: "刷新下载器数据"},
		{name: "补回的 ISO 路径不启动 BDInfo 或提取 MediaInfo", statusCase: "iso", wantQueries: 1, wantCode: 422, message: "已找到蓝光原盘"},
		{name: "补空时从下载器读取但不写回草稿", fillMissing: true, wantQueries: 1, wantMedia: 1, wantCode: 200},
		{name: "旧调用已提供路径", explicitPath: true, wantMedia: 1, wantCode: 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, service, db := automationNativeFixture(t)
			for _, sql := range []string{
				`CREATE TABLE seed_parameters (hash TEXT, torrent_id TEXT, site_name TEXT, name TEXT, mediainfo TEXT,
				   mediainfo_status TEXT, bdinfo_error TEXT, updated_at TEXT, is_reviewed BOOLEAN,
				   video_codec TEXT, audio_codec TEXT, resolution TEXT, PRIMARY KEY(hash, torrent_id, site_name))`,
				`CREATE TABLE torrents (hash TEXT, state TEXT, downloader_id TEXT, last_seen TEXT, is_hidden BOOLEAN)`,
			} {
				if err := db.Exec(sql).Error; err != nil {
					t.Fatal(err)
				}
			}
			const olderReport = "旧媒体资料"
			if !tc.noDraft {
				if err := db.Exec("INSERT INTO seed_parameters (hash,torrent_id,site_name,name,mediainfo,is_reviewed) VALUES (?, '42', 'zmpt', '陈旧目录名', ?, true)", hash, olderReport).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.cacheID != "" {
				if err := db.Exec("INSERT INTO torrents (hash,downloader_id,last_seen) VALUES (?, ?, '2026-12-03')", hash, tc.cacheID).Error; err != nil {
					t.Fatal(err)
				}
			}

			var qbCalls, mediaCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/app/version":
					_, _ = w.Write([]byte("v5.3.1"))
				case "/api/v2/torrents/info":
					qbCalls.Add(1)
					if r.Method != http.MethodGet || r.URL.Query().Get("hashes") != hash || r.Header.Get("Authorization") != "Bearer qb-fixture-token" {
						t.Errorf("qB查询未使用确切的种子哈希及下载器配置")
					}
					row := map[string]any{
						"hash": hash, "name": "qB显示名", "save_path": "/fixture/media",
						"content_path": remoteFile, "progress": 1.0, "amount_left": 0,
					}
					switch tc.statusCase {
					case "missing":
						w.Write([]byte("[]"))
						return
					case "wrong-hash":
						row["hash"] = strings.Repeat("b", 40)
					case "unfinished":
						row["amount_left"] = 10
					case "shared-dir":
						row["content_path"] = row["save_path"]
					case "iso":
						row["content_path"] = "/fixture/media/disc.ISO"
					}
					_ = json.NewEncoder(w).Encode([]map[string]any{row})
				case "/api/media/mediainfo":
					mediaCalls.Add(1)
					var payload map[string]string
					expectPath := remoteFile
					if tc.explicitPath {
						expectPath = filepath.Join("/explicit", "video.mkv")
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["remote_path"] != expectPath ||
						r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer media-fixture-token" {
						t.Errorf("媒体请求未限于视频，path=%q", payload["remote_path"])
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "mediainfo": preparedReportFixture, "is_bdmv": tc.statusCase == "bdmv"})
				default:
					t.Errorf("非预期的网络请求：%s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("AUTH_PASSWORD", "only-test")
			service.cfg, err = config.NewManager(config.RuntimePaths{ConfigFile: filepath.Join(t.TempDir(), "config.json")})
			if err != nil {
				t.Fatal(err)
			}
			configured := []any{map[string]any{
				"id": "fixture-qb", "type": "qbittorrent", "host": srv.URL, "enabled": true, "use_proxy": true,
				"proxy_media_only": true, "proxy_port": port, "api_key": "qb-fixture-token", "proxy_token": "media-fixture-token",
			}, map[string]any{"id": "disabled-qb", "type": "qbittorrent", "host": srv.URL, "enabled": false}}
			if tc.otherQB {
				configured = append(configured, map[string]any{"id": "other-qb", "type": "qbittorrent", "host": srv.URL, "api_key": "other-token"})
			}
			if err := service.cfg.Save(map[string]any{"downloaders": configured}); err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{
				"seed_id": hash + "_42_zmpt", "downloader_id": tc.selected, "content_name": "场景标题",
				"fill_missing": tc.fillMissing,
			}
			if tc.explicitPath {
				payload["save_path"], payload["torrent_name"], payload["downloader_id"] = "/explicit", "video.mkv", "fixture-qb"
			}
			result, code := service.RefreshMediainfoAsync(payload)
			if code != tc.wantCode || qbCalls.Load() != tc.wantQueries || mediaCalls.Load() != tc.wantMedia {
				t.Fatalf("code=%d status calls=%d media calls=%d result=%+v", code, qbCalls.Load(), mediaCalls.Load(), result)
			}
			if tc.message != "" && !strings.Contains(toStringAny(result["message"]), tc.message) {
				t.Fatalf("错误提示不匹配：%+v", result)
			}
			if !tc.noDraft {
				row, err := service.repo.GetSeedParameterByKey(hash, "42", "zmpt")
				want := olderReport
				if tc.wantCode == 200 && !tc.fillMissing {
					want = preparedReportFixture
				}
				if err != nil || row["mediainfo"] != want {
					t.Fatalf("媒体资料不符合预期: %v %v", row["mediainfo"], err)
				}
			}
		})
	}
}
