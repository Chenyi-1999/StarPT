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
		{ID: "legacy-active", SourceTaskID: "source-old", SourceID: "legacy-source", State: "ready", Target: "in-progress", UpdatedAt: 7},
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
			{"future", "原选第一站", "unknown"}, {"skipped-old", "原选第二站", "duplicate"}, {"in-progress", "in-progress", "unpublished"},
		}},
	}
	if !reflect.DeepEqual(result["tasks"], want) {
		t.Fatalf("publish statuses = %+v, want %+v", result["tasks"], want)
	}
	if serialized := marshal(result); strings.Contains(serialized, "private-evidence") || strings.Contains(serialized, "snapshot") {
		t.Fatalf("response exposed internal fields: %s", serialized)
	}
}

// TestAutomationPendingPublicationGroups 验证已结束的资源不再占据首页，部分发布和仍在推进的源组仍各计一条。
func TestAutomationPendingPublicationGroups(t *testing.T) {
	service, db := automationFixture(t)
	var tasks []repository.AutomationTask
	add := func(id, owner, target, state string) {
		sourceID := owner
		if sourceID == "" {
			sourceID = id
		}
		row := repository.AutomationTask{ID: id, SourceTaskID: owner, SourceID: sourceID, Source: "source", Target: target, State: state, Month: "2026-12"}
		if state == "succeeded" {
			queue := repository.PublishQueueTask{Trigger: "automation", Status: repository.PublishQueueStatusSuccess}
			if err := db.Create(&queue).Error; err != nil {
				t.Fatal(err)
			}
			row.PublishAttempted, row.QueueID = true, &queue.ID
		}
		tasks = append(tasks, row)
	}
	for _, state := range []string{"failed", "cancelled", "already_exists", "duplicate_cleanup", "needs_review", "media_review", "waiting_target", "skipped_media", "succeeded", "deleted", "deleting"} {
		add(state, "", "one", state)
	}
	add("stopped", "", "one", "failed")
	add("stopped-child", "stopped", "two", "already_exists")
	add("unstarted", "", "one", "cancelled")
	tasks[len(tasks)-1].Snapshot = "{\"publish_targets\":[{\"id\":\"one\"},{\"id\":\"two\"}]}"
	add("partial", "", "one", "succeeded")
	add("partial-child", "partial", "two", "failed")
	add("mixed", "", "one", "failed")
	add("mixed-child", "mixed", "two", "queued_publish")
	add("mixed-third", "mixed", "three", "ready")
	add("active", "", "one", "downloading")
	add("media", "", "one", "waiting_media")
	tasks[len(tasks)-1].Message = "等待自动读取媒体信息"
	add("manual", "", "one", "waiting_media")
	tasks[len(tasks)-1].Message = "已有人工截图待确认，请人工核实"
	add("done", "", "one", "succeeded")
	add("done-child", "done", "two", "succeeded")
	if err := db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	for _, list := range []func(context.Context) (map[string]any, int){service.ListPendingPublishPreview, service.ListPendingPublishTasks} {
		result, status := list(context.Background())
		if status != 200 || result["total"] != 4 {
			t.Fatalf("status=%d result=%v", status, result)
		}
		got := map[string]int{}
		for _, group := range result["tasks"].([]automationPendingPublishTask) {
			got[group.ID] = len(group.Targets)
		}
		if !reflect.DeepEqual(got, map[string]int{"active": 1, "mixed": 3, "partial": 2, "media": 1}) {
			t.Fatalf("待发布分组错误 %v", got)
		}
	}
	all, err := service.repo.Tasks()
	if err != nil || len(all) != len(tasks) {
		t.Fatal("任务历史被改变")
	}
}
