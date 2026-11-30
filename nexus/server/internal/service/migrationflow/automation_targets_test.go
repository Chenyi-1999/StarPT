package migrationflow

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// TestAutomationMultiTargetPreview 验证真实预览入口分别检查多站且没有登记执行任务。
func TestAutomationMultiTargetPreview(t *testing.T) {
	s, db := automationFixture(t)
	err := db.Table("sites").Create(map[string]any{
		"site": "13city", "nickname": "Other", "base_url": "https://other.example.com",
		"migration": 2, "group": "", "cookie": "secret",
	}).Error
	if err != nil {
		t.Fatal(err)
	}
	automationFakePages(t, s)
	transport := s.scanner.Client.Transport
	s.scanner.Client.Transport = automationTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "other.example.com" {
			return &http.Response{
				StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("<p>站点返回无法识别的查重结果</p>")),
			}, nil
		}
		return transport.RoundTrip(req)
	})
	result, status := s.WebPreview(context.Background(), map[string]any{"target_sites": []string{"novahd", "13city"}})
	if status != 200 {
		t.Fatalf("multi-target preview failed: %d %+v", status, result)
	}
	rows := getWebPreviewFixture(t, s)["candidates"].([]automationPreviewCandidate)
	if len(rows) != 1 || !rows[0].Eligible || len(rows[0].Targets) != 2 ||
		rows[0].Targets[0].Site != "novahd" || !rows[0].Targets[0].Eligible ||
		rows[0].Targets[1].Site != "13city" || rows[0].Targets[1].Eligible || !rows[0].Targets[1].Pending {
		t.Fatalf("missing independent destination checks: %+v", rows)
	}
	assertWebPreviewDidNotWriteExecutionRows(t, db)
}

// TestAutomationMultiTargetReservationRouting 验证未知结果不可接收且源载荷冲突时整条候选失效。
func TestAutomationMultiTargetReservationRouting(t *testing.T) {
	base := policy.Candidate{ID: "1", InfoHash: strings.Repeat("a", 40), Size: policy.GiB, Eligible: true}
	unknown := base
	unknown.Eligible = false
	unknown.Reasons = []string{"目标已有种子"}
	scans := []automationTargetScan{
		{Site: "first", Err: errors.New("unavailable")},
		{Site: "second", Rows: []policy.Candidate{base}},
		{Site: "third", Rows: []policy.Candidate{unknown}},
	}
	first := siteprofile.Profile{ID: "first", Digest: "first-digest"}
	second := siteprofile.Profile{ID: "second", Digest: "second-digest"}
	third := siteprofile.Profile{ID: "third", Digest: "third-digest"}
	settings := policy.Defaults()
	settings.TargetSites = []string{first.ID, second.ID, third.ID}
	settings.TargetSite = first.ID
	snapshot := automationSnapshot{Settings: settings, Target: first, OtherTargets: []siteprofile.Profile{second, third}}
	rows := combineAutomationTargetScans(scans, settings)
	if len(rows) != 1 || len(rows[0].Targets) != 3 {
		t.Fatalf("wrong source grouping: %+v", rows)
	}
	route, ok := snapshot.forCandidate(rows[0])
	if !ok || route.Target.ID != second.ID || route.Settings.TargetSite != second.ID ||
		len(route.OtherTargets) != 1 || route.OtherTargets[0].ID != first.ID ||
		len(route.DeferredTargets) != 1 || route.DeferredTargets[0] != first.ID {
		t.Fatalf("unknown target must wait and confirmed duplicate must be excluded: %+v", route)
	}
	if len(route.PublishTargets) != 3 || route.PublishTargets[0].ID != first.ID ||
		route.PublishTargets[1].ID != second.ID || route.PublishTargets[2].ID != third.ID ||
		!route.PublishTargets[2].Duplicate || len(route.forTarget(first).PublishTargets) != 0 {
		t.Fatalf("display evidence must preserve selected destinations without changing execution: %+v", route.PublishTargets)
	}
	reordered := snapshot
	reordered.OtherTargets = []siteprofile.Profile{third, second}
	if snapshot.targetDigest() == reordered.targetDigest() || snapshot.forTarget(second).targetDigest() != second.Digest {
		t.Fatal("preview digests do not distinguish ordered target sets or preserve the legacy digest")
	}
	scans[2].Rows[0].InfoHash = strings.Repeat("b", 40)
	conflict := combineAutomationTargetScans(scans, settings)
	if conflict[0].Eligible {
		t.Fatalf("conflicting source payload accepted: %+v", conflict[0])
	}
	for _, target := range conflict[0].Targets {
		if target.Eligible {
			t.Fatalf("conflicting source payload accepted for %s", target.Site)
		}
	}
}
