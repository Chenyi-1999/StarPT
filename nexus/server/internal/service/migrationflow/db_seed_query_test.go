package migrationflow

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/service/processing/persist"
)

// TestGetDBSeedInfoByHashKeepsMaintenanceOnSelectedSeed 验证同站同编号的记录读取和上下文使用所选哈希。
func TestGetDBSeedInfoByHashKeepsMaintenanceOnSelectedSeed(t *testing.T) {
	_, service, db := automationNativeFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE seed_parameters (
		hash TEXT, torrent_id TEXT, site_name TEXT, nickname TEXT, title TEXT,
		medium TEXT, mediainfo TEXT, updated_at TEXT, PRIMARY KEY (hash,torrent_id,site_name)
	)`)
	exec(`CREATE TABLE torrents (
		hash TEXT, name TEXT, save_path TEXT, downloader_id TEXT,
		sites TEXT, details TEXT, size INTEGER, last_seen TEXT, is_hidden INTEGER
	)`)
	originalHash := strings.Repeat("a", 40)
	newerHash := strings.Repeat("b", 40)
	exec(`INSERT INTO seed_parameters VALUES (?, '42', 'zmpt', 'Source', 'Original 1080p BluRay BDMV',
		'medium.bluray', 'DISC INFO:', '2026-12-01 00:00:00')`, originalHash)
	exec(`INSERT INTO seed_parameters VALUES (?, '42', 'zmpt', 'Source', 'Newer 1080p WEB-DL',
		'medium.webdl', '', '2026-12-02 00:00:00')`, newerHash)
	exec(`INSERT INTO torrents (hash, name, save_path, downloader_id, last_seen)
		VALUES (?, 'Original', '/mock/bluray', 'original-downloader', '2026-12-01 00:00:00')`, originalHash)
	exec(`INSERT INTO torrents (hash, name, save_path, downloader_id, last_seen)
		VALUES (?, 'Newer', '/mock/webdl', 'newer-downloader', '2026-12-02 00:00:00')`, newerHash)

	result, status := service.GetDBSeedInfoByHash(originalHash, "42", "zmpt", "")
	data, _ := result["data"].(map[string]any)
	if status != http.StatusOK || !strings.Contains(data["title"].(string), "BluRay BDMV") ||
		data["seed_id"] != persist.ComposeSeedID(originalHash, "42", "zmpt") ||
		data["save_path"] != "/mock/bluray" || data["downloader_id"] != "original-downloader" {
		t.Fatalf("expected original record and original downloader, got %d, %#v", status, result)
	}
	result, status = service.GetDBSeedInfo("42", "Source", "")
	data, _ = result["data"].(map[string]any)
	if status != http.StatusOK || data["seed_id"] != persist.ComposeSeedID(newerHash, "42", "zmpt") {
		t.Fatalf("legacy lookup must retain latest matching record and nickname support, got %d, %#v", status, result)
	}

	result, status = service.GetDBSeedInfoByHash(strings.Repeat("c", 40), "42", "zmpt", "")
	if status != http.StatusNotFound || result["data"] != nil || result["should_fetch"] != nil {
		t.Fatalf("missing exact hash must not return other records or mark a tracker fetch: %d, %#v", status, result)
	}
	if _, status := service.GetDBSeedInfoByHash("", "42", "zmpt", ""); status != http.StatusBadRequest {
		t.Fatalf("empty exact hash got status %d", status)
	}
}
