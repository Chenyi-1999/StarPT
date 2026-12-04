package migrationflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
)

// TestAutomationReviewLinksUseTaskEvidence 覆盖尚未加种确认的任务、发布结果待核对、做种核对和截图核对的只读入口。
func TestAutomationReviewLinksUseTaskEvidence(t *testing.T) {
	a, db := automationFixture(t)
	a.downloaderHook = func(string) (automationDownloader, error) {
		t.Fatal("读取核对列表不应连接下载器")
		return nil, nil
	}
	a.scanner.Client.Transport = automationTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("读取核对列表不应连接站点")
		return nil, nil
	})
	if err := db.Exec(`CREATE TABLE seed_parameters (
		hash TEXT, torrent_id TEXT, site_name TEXT, nickname TEXT, PRIMARY KEY(hash,torrent_id,site_name)
	)`).Error; err != nil {
		t.Fatal(err)
	}

	source, err := a.profiles.Resolve("zmpt")
	if err != nil {
		t.Fatal(err)
	}
	target, err := a.profiles.Resolve("novahd")
	if err != nil {
		t.Fatal(err)
	}
	source.BaseURL = "https://frozen.example.com"
	frozen, err := json.Marshal(automationSnapshot{Source: *source, Target: *target})
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 40)
	otherHash := strings.Repeat("b", 40)
	baseTask := repository.AutomationTask{
		Source: "zmpt", Target: "novahd", Month: "2026-12", State: "needs_review",
		Snapshot: string(frozen), InfoHash: hash,
	}
	fixture := []struct {
		id, sourceID, state, message, receipt, targetHash string
		attemptedDownload, attemptedPublish               bool
		confirmedAt                                       int64
		legacy                                            bool
	}{
		{id: "missing-add-receipt", sourceID: "40441", attemptedDownload: true},
		{id: "publish-receipt", sourceID: "40442", attemptedDownload: true, attemptedPublish: true, receipt: "https://target.example.com/details.php?id=91&hit=1", targetHash: otherHash},
		{id: "confirmed-seeding", sourceID: "40448", attemptedDownload: true, attemptedPublish: true, receipt: "https://target.example.com/details.php?id=92", targetHash: strings.ToUpper(otherHash), confirmedAt: 1700000000},
		{id: "confirmed-no-valid-hash", sourceID: "40449", attemptedPublish: true, targetHash: "invalid-hash", confirmedAt: 1700000000},
		{id: "foreign-receipt", sourceID: "40443", attemptedDownload: true, attemptedPublish: true, receipt: "https://foreign.example.com/details.php?id=30"},
		{id: "unsafe-same-host", sourceID: "40444", attemptedPublish: true, receipt: "https://target.example.com/download.php?id=91&passkey=never-return-this"},
		{id: "legacy", sourceID: "40445", attemptedDownload: true, legacy: true},
		{id: "screenshots", sourceID: "40446", state: repository.AutomationStateWaitingMedia, message: "已有人工截图待确认或需修复，保留原有选择"},
		{id: "duplicate-check", sourceID: "40447", state: repository.AutomationStateWaitingTarget},
	}
	for _, item := range fixture {
		task := baseTask
		task.ID, task.SourceID, task.Message, task.ResultURL = item.id, item.sourceID, item.message, item.receipt
		task.DownloadAttempted, task.PublishAttempted = item.attemptedDownload, item.attemptedPublish
		task.TargetHash, task.PublishConfirmedAt = item.targetHash, item.confirmedAt
		if item.state != "" {
			task.State = item.state
		}
		if item.legacy {
			task.Snapshot = ""
		}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range [][]string{
		{hash, "40442", "zmpt", "Source"},
		{otherHash, "40443", "zmpt", "Source"},
		{hash, "40444", "zmpt", "Source"},
		{otherHash, "40444", "another", "zmpt"},
		{hash, "40446", "zmpt", "Source"},
	} {
		if err := db.Exec("INSERT INTO seed_parameters VALUES (?, ?, ?, ?)", row[0], row[1], row[2], row[3]).Error; err != nil {
			t.Fatal(err)
		}
	}

	resp, status := a.ListReviewTasks(context.Background())
	rows, ok := resp["tasks"].([]repository.AutomationReviewTask)
	if status != 200 || !ok || len(rows) != len(fixture) {
		t.Fatalf("待核对结果错误：HTTP %d，条数 %d", status, len(rows))
	}
	byID := make(map[string]repository.AutomationReviewTask, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	add := byID["missing-add-receipt"]
	if add.ReviewKind != "source_add_unknown" || add.InfoHash != hash ||
		add.SourceDetailURL != "https://frozen.example.com/details.php?id=40441" || add.ReviewURL != "" || add.ResultURL != "" {
		t.Fatalf("加种待核对入口错误：%+v", add)
	}
	publish := byID["publish-receipt"]
	href, err := url.Parse(publish.ReviewURL)
	if publish.ReviewKind != "target_publish_unknown" || publish.InfoHash != "" ||
		publish.ResultURL != "https://target.example.com/details.php?id=91" || err != nil ||
		href.Path != "/seed-maintenance" || href.Query().Get("torrent_id") != "40442" || href.Query().Get("site_name") != "zmpt" {
		t.Fatalf("发布待核对入口错误：%+v", publish)
	}
	seeding := byID["confirmed-seeding"]
	if seeding.ReviewKind != "target_seeding_check" || seeding.InfoHash != otherHash ||
		seeding.ResultURL != "https://target.example.com/details.php?id=92" {
		t.Fatalf("做种核对没有使用已确认发布的目标种子：%+v", seeding)
	}
	unknownHash := byID["confirmed-no-valid-hash"]
	if unknownHash.ReviewKind != "target_seeding_check" || unknownHash.InfoHash != "" {
		t.Fatalf("做种核对不应输出未确认的目标哈希或回退源哈希：%+v", unknownHash)
	}
	for _, id := range []string{"foreign-receipt", "unsafe-same-host"} {
		row := byID[id]
		if row.ResultURL != "" || row.ReviewURL != "" || row.InfoHash != "" {
			t.Fatalf("不匹配的回执或维护行被提供：%+v", row)
		}
	}
	legacy := byID["legacy"]
	if legacy.SourceDetailURL != "https://source.example.com/details.php?id=40445" || legacy.ReviewKind != "source_add_unknown" {
		t.Fatalf("历史任务缺少原站详情入口：%+v", legacy)
	}
	screenshots := byID["screenshots"]
	if screenshots.ReviewKind != "screenshot_review" || screenshots.ReviewURL == "" || screenshots.InfoHash != "" {
		t.Fatalf("截图核对入口错误：%+v", screenshots)
	}
	if duplicate := byID["duplicate-check"]; duplicate.ReviewKind != "target_duplicate_check" || duplicate.SourceDetailURL == "" {
		t.Fatalf("目标查重核对入口错误：%+v", duplicate)
	}

	wire, err := json.Marshal(resp)
	serialized := string(wire)
	if err != nil || strings.Contains(serialized, "never-return-this") || strings.Contains(serialized, "foreign.example.com") ||
		strings.Contains(serialized, "snapshot") || strings.Contains(serialized, "invalid-hash") ||
		strings.Contains(serialized, "target_hash") || strings.Contains(serialized, "publish_confirmed_at") ||
		strings.Count(serialized, `"info_hash":`) != 3 {
		t.Fatalf("核对响应包含非预期字段：%s，%v", serialized, err)
	}
}
