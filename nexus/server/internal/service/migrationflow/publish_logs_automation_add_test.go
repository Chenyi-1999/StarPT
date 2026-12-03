package migrationflow

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
)

func TestPublishLogsShowPersistedAutomationDownloaderStatus(t *testing.T) {
	automation, db := automationFixture(t)
	if err := db.AutoMigrate(&repository.PublishLogEntry{}); err != nil {
		t.Fatal(err)
	}
	automation.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		t.Fatal("listing publish logs contacted a tracker")
		return nil, nil
	})
	automation.downloaderHook = func(string) (automationDownloader, error) {
		t.Fatal("listing publish logs contacted a downloader")
		return nil, nil
	}

	logs := repository.NewPublishLogRepository(&repository.Store{DB: db})
	service := &MigrateService{automation: automation, publishLogRepo: logs}
	const verifiedEvidence = `{"same_payload":true,"target_tracker_verified":true}`
	const manualStatus = `{"success":false,"message":"手动添加失败"}`
	tests := []struct {
		automationState string
		publishStatus   string
		logTrigger      string
		logTarget       string
		targetHash      string
		evidence        string
		original        string
		wantState       string
		wantSuccess     bool
		wantSkipped     bool
	}{
		{automationState: "succeeded", publishStatus: "success", targetHash: strings.Repeat("a", 40), evidence: verifiedEvidence, wantSuccess: true},
		{automationState: "succeeded", publishStatus: "success", targetHash: strings.Repeat("b", 40), evidence: `{"same_payload":true}`, wantState: "needs_review"},
		{automationState: "published", publishStatus: "success", wantState: "pending"},
		{automationState: "seeding", publishStatus: "success", wantState: "pending"},
		{automationState: "reconciling", publishStatus: "failed", wantState: "pending"},
		{automationState: "needs_review", publishStatus: "success", wantState: "needs_review"},
		{automationState: "needs_review", publishStatus: "failed"},
		{automationState: repository.AutomationStateAlreadyExists, publishStatus: "exists", wantState: "duplicate", wantSkipped: true},
		{automationState: "published", publishStatus: "success", logTarget: "Different tracker"},
		{automationState: "published", publishStatus: "success", logTrigger: "manual", original: manualStatus},
	}
	for i, tc := range tests {
		torrentID := strconv.Itoa(i + 1)
		queue := repository.PublishQueueTask{Trigger: "automation", TargetSite: "NovaHD"}
		if err := db.Create(&queue).Error; err != nil {
			t.Fatal(err)
		}
		task := repository.AutomationTask{
			ID: torrentID, SourceID: torrentID, Source: "zmpt", Target: "novahd", State: tc.automationState,
			TargetHash: tc.targetHash, ResultJSON: tc.evidence, QueueID: &queue.ID,
		}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := logs.Insert(&repository.PublishLogEntry{
			Trigger: firstNonEmptyString(tc.logTrigger, "automation"), QueueTaskID: &queue.ID,
			TorrentID: torrentID, TargetSite: firstNonEmptyString(tc.logTarget, "novahd"),
			Status: tc.publishStatus, AutoAddResult: tc.original,
		}); err != nil {
			t.Fatal(err)
		}
	}

	response, status := service.ListPublishLogs(repository.PublishLogQuery{Page: 1, PageSize: 20})
	if status != 200 {
		t.Fatalf("list publish logs: %d, %+v", status, response)
	}
	var body struct {
		Data []repository.PublishLogEntry
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &body); err != nil || len(body.Data) != len(tests) {
		t.Fatalf("decode publish logs: %v, got %d rows", err, len(body.Data))
	}
	for _, row := range body.Data {
		index, err := strconv.Atoi(row.TorrentID)
		if err != nil || index < 1 || index > len(tests) {
			t.Fatalf("unexpected torrent ID %q", row.TorrentID)
		}
		tc := tests[index-1]
		if row.Status != tc.publishStatus {
			t.Errorf("row %d: publish status changed to %q", index, row.Status)
		}
		if tc.wantState == "" && !tc.wantSuccess {
			if row.AutoAddResult != tc.original {
				t.Errorf("row %d: original auto-add result replaced with %q", index, row.AutoAddResult)
			}
			continue
		}
		var result struct {
			State   string
			Success bool
			Skipped bool
		}
		if err := json.Unmarshal([]byte(row.AutoAddResult), &result); err != nil ||
			result.State != tc.wantState || result.Success != tc.wantSuccess || result.Skipped != tc.wantSkipped {
			t.Errorf("row %d: invalid projected auto-add result %q (%v)", index, row.AutoAddResult, err)
		}
		stored, found, err := logs.FindByID(row.ID)
		if err != nil || !found || stored.AutoAddResult != tc.original {
			t.Errorf("row %d: listing publish logs wrote a result: %+v (%v)", index, stored, err)
		}
	}
}
