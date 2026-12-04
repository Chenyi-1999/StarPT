package migrationflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

func TestListWebTasksPresentsValidatedSourceDetailWithoutChangingMachineTasks(t *testing.T) {
	s, db := automationFixture(t)
	profile := siteprofile.Default()
	profile.ID = "zmpt"
	profile.BaseURL = "https://source.example.com"
	snapshot, err := json.Marshal(automationSnapshot{Source: profile})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []repository.AutomationTask{
		{ID: "valid", Source: "zmpt", Target: "novahd", SourceID: "1234", Title: "Valid", Snapshot: string(snapshot)},
		{ID: "invalid", Source: "zmpt", Target: "novahd", SourceID: "javascript:alert(1)", Title: "Invalid", Snapshot: string(snapshot)},
	} {
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
	}

	result, status := s.ListWebTasks(context.Background())
	views, ok := result["tasks"].([]automationTaskView)
	if status != 200 || !ok || len(views) != 2 {
		t.Fatalf("unexpected presentation response: status=%d tasks=%T", status, result["tasks"])
	}
	byID := map[string]automationTaskView{}
	for _, view := range views {
		byID[view.ID] = view
	}
	if got, want := byID["valid"].SourceDetailURL, "https://source.example.com/details.php?id=1234"; got != want {
		t.Fatalf("valid source URL = %q, want %q", got, want)
	}
	if byID["invalid"].SourceDetailURL != "" {
		t.Fatalf("invalid source reference produced URL %q", byID["invalid"].SourceDetailURL)
	}

	machineResult, machineStatus := s.ListTasksContext(context.Background())
	machineRows, ok := machineResult["tasks"].([]repository.AutomationTask)
	if machineStatus != 200 || !ok || len(machineRows) != 2 {
		t.Fatalf("unexpected machine response: status=%d tasks=%T", machineStatus, machineResult["tasks"])
	}
	encoded, err := json.Marshal(machineResult)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	rows := payload["tasks"].([]any)
	if _, exists := rows[0].(map[string]any)["source_detail_url"]; exists {
		t.Fatal("machine task JSON unexpectedly gained the presentation-only source_detail_url")
	}
}
