package crossseed

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
)

func TestCheckDataReportsIssuesAndMarksOnlyExactPassingRecords(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	hashes := []string{strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)}
	for _, hash := range hashes {
		mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters
			(hash, torrent_id, site_name, title, type, poster, screenshots, body, mediainfo, tags, screenshot_review_status)
			VALUES (?, '7', 'fixture', '电影', 'category.movie', 'poster', 'https://example.invalid/screenshot.jpg', 'body', ?, '[]', 'confirmed')`, hash,
			"General\nFormat : Matroska\nDuration : 90 min\n\nVideo\nFormat : HEVC\nWidth : 3840 pixels\n\nAudio\nFormat : AAC")
	}
	mustExecCrossSeedTest(t, store.DB, `UPDATE seed_parameters SET mediainfo = '  null  ', screenshot_review_status = 'pending' WHERE hash = ?`, hashes[1])
	mustExecCrossSeedTest(t, store.DB, `UPDATE seed_parameters SET tags = '["tag.禁转"]' WHERE hash = ?`, hashes[2])
	mustExecCrossSeedTest(t, store.DB, `UPDATE seed_parameters SET mediainfo = 'MediaInfo', screenshots = '[img]invalid[/img]' WHERE hash = ?`, hashes[3])
	items := []SeedCheckItem{
		{hashes[0], "7", "fixture"}, {hashes[1], "7", "fixture"}, {hashes[2], "7", "fixture"},
		{hashes[3], "7", "fixture"}, {strings.Repeat("f", 40), "7", "fixture"}, {hashes[0], "7", "fixture"},
	}
	response, status := service.CheckData(context.Background(), items)
	if status != http.StatusOK || response["checked"] != 5 || response["passed"] != 1 || response["failed"] != 4 {
		t.Fatalf("check response = %d %+v", status, response)
	}
	results := response["items"].([]seedCheckResult)
	if !results[0].Passed || strings.Join(results[1].Issues, "/") != "截图待确认/缺少媒体信息" ||
		strings.Join(results[2].Issues, "/") != "含禁转、限转或分集标签" ||
		strings.Join(results[3].Issues, "/") != "截图地址无效/媒体信息格式未识别" ||
		strings.Join(results[4].Issues, "/") != "种子资料不存在或已变更" {
		t.Fatalf("unexpected results: %+v", results)
	}
	var reviewed []string
	if err := store.DB.Table("seed_parameters").Where("is_reviewed = ?", true).Pluck("hash", &reviewed).Error; err != nil ||
		len(reviewed) != 1 || reviewed[0] != hashes[0] {
		t.Fatalf("reviewed = %v; %v", reviewed, err)
	}
	for _, badItems := range [][]SeedCheckItem{nil, {{TorrentID: "7", SiteName: "fixture"}}, make([]SeedCheckItem, 101)} {
		if _, status := service.CheckData(context.Background(), badItems); status != http.StatusBadRequest {
			t.Fatalf("invalid check request returned %d", status)
		}
	}
}

func TestDeleteSeedRecordHonorsExactHashAndReportsActualCount(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	for _, hash := range []string{"hash-a", "hash-b"} {
		mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters (hash, torrent_id, site_name) VALUES (?, '7', 'fixture')`, hash)
	}
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents (hash, name) VALUES ('hash-a', 'source')`)
	deletePayload := map[string]any{"items": []any{
		map[string]any{"hash": "hash-a", "torrent_id": "7", "site_name": "fixture"},
		map[string]any{"hash": "missing-hash", "torrent_id": "7", "site_name": "fixture"},
	}}
	for _, expected := range []int64{1, 0} {
		response, status := service.DeleteCrossSeedData(deletePayload)
		if status != http.StatusOK || response["deleted_count"] != expected {
			t.Fatalf("delete response = %d %+v, want %d", status, response, expected)
		}
	}
	for table, hash := range map[string]string{"seed_parameters": "hash-b", "torrents": "hash-a"} {
		var count int64
		if err := store.DB.Table(table).Where("hash = ?", hash).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("expected %q to stay in %s, count=%d, err=%v", hash, table, count, err)
		}
	}
}
