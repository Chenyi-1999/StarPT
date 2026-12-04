package migrationflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// TestAutomationPublishOverview 验证真实列表入口按源任务计数，采用冻结目标顺序和可核对的发布结果。
func TestAutomationPublishOverview(t *testing.T) {
	service, db := automationFixture(t)
	marshal := func(value any) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const ownerID = "source-owner"
	owner := automationSnapshot{PublishTargets: []automationFrozenPublishTarget{
		{ID: "success", Name: "成功站"},
		{ID: "skipped", Name: "重复站", Duplicate: true},
		{ID: "failed", Name: "失败站"},
		{ID: "unstarted", Name: "未发布站"},
		{ID: "duplicate", Name: "已存在站"},
	}}
	run := automationRunSnapshot{Route: automationSnapshot{
		Target:       siteprofile.Profile{ID: "future", Name: "原选第一站", BaseURL: "https://test.example/private-evidence"},
		OtherTargets: []siteprofile.Profile{{ID: "skipped-old", Name: "原选第二站"}},
	}}
	legacy := repository.AutomationRun{
		ID:       "run-legacy",
		Snapshot: marshal(run),
		CandidatesJSON: marshal([]policy.Candidate{
			{ID: "legacy-source", Targets: []policy.TargetCheck{{Site: "skipped-old", Reasons: []string{"目标已有种子"}}}},
		}),
	}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	queues := []repository.PublishQueueTask{
		{Trigger: "automation", Status: repository.PublishQueueStatusSuccess},
		{Trigger: "automation", Status: repository.PublishQueueStatusSuccess},
		{Trigger: "automation", Status: repository.PublishQueueStatusFailed},
		{Trigger: "automation", Status: repository.PublishQueueStatusSuccess},
	}
	if err := db.Create(&queues).Error; err != nil {
		t.Fatal(err)
	}
	rows := []repository.AutomationTask{
		{ID: ownerID, SourceID: "source-one", Target: "success", Title: "多站资源", State: "needs_review", PublishAttempted: true, QueueID: &queues[0].ID, Snapshot: marshal(owner), UpdatedAt: 10},
		{ID: "child-red", SourceTaskID: ownerID, SourceID: "source-one", Target: "failed", State: "failed", UpdatedAt: 40},
		{ID: "child-duplicate", SourceTaskID: ownerID, SourceID: "source-one", Target: "duplicate", State: "already_exists", PublishConfirmedAt: 70, UpdatedAt: 20},
		{ID: "source-all-done", SourceID: "source-two", Target: "done", State: "succeeded", PublishAttempted: true, QueueID: &queues[1].ID, UpdatedAt: 80},
		{ID: "source-old", RunID: legacy.ID, SourceID: "legacy-source", Target: "future", Title: "旧资源", State: "succeeded", PublishAttempted: true, PublishConfirmedAt: 42, QueueID: &queues[2].ID, UpdatedAt: 8},
		{ID: "source-excluded", SourceID: "source-three", Target: "success", State: repository.AutomationStateSkippedMedia, Snapshot: marshal(owner), UpdatedAt: 91},
		{ID: "source-excluded-partial", SourceID: "source-four", Target: "success", State: "succeeded", PublishAttempted: true, QueueID: &queues[3].ID, Snapshot: marshal(owner), UpdatedAt: 92},
		{ID: "child-excluded", SourceID: "source-four", SourceTaskID: "source-excluded-partial", Target: "failed", State: repository.AutomationStateSkippedMedia, UpdatedAt: 93},
	}
	for i := range rows {
		rows[i].Month, rows[i].Source = "2026-11", "zmpt"
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	result, status := service.ListPendingPublishTasks(context.Background())
	if status != 200 || result["total"] != 2 {
		t.Fatalf("unexpected pending resources: %d %+v", status, result)
	}
	want := []automationPendingPublishTask{
		{ID: ownerID, Title: "多站资源", Targets: []automationPublishTargetView{
			{"success", "成功站", "published"}, {"skipped", "重复站", "duplicate"},
			{"failed", "失败站", "failed"}, {"unstarted", "未发布站", "unpublished"}, {"duplicate", "已存在站", "duplicate"},
		}},
		{ID: "source-old", Title: "旧资源", Targets: []automationPublishTargetView{
			{"future", "原选第一站", "unknown"}, {"skipped-old", "原选第二站", "duplicate"},
		}},
	}
	if !reflect.DeepEqual(result["tasks"], want) {
		t.Fatalf("publish statuses = %+v, want %+v", result["tasks"], want)
	}
	if serialized := marshal(result); strings.Contains(serialized, "private-evidence") || strings.Contains(serialized, "snapshot") {
		t.Fatalf("response exposed internal fields: %s", serialized)
	}
}
