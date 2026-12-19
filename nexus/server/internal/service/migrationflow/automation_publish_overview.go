package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

type automationFrozenPublishTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

type automationPublishTargetView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type automationPendingPublishTask struct {
	ID      string                        `json:"id"`
	Title   string                        `json:"title"`
	Targets []automationPublishTargetView `json:"targets"`
}

type automationPublishOverviewGroup struct {
	owner    repository.AutomationPublishOverviewRow
	snapshot automationSnapshot
	rows     []repository.AutomationPublishOverviewRow
}

type automationLegacyPublishRun struct {
	route      automationSnapshot
	candidates map[string]policy.Candidate
}

// ListPendingPublishTasks 按源资源读取仍在推进或只在部分目标发布成功的任务。
// 只读持久证据，不访问站点或下载器，也不返回冻结配置。
func (s *AutomationService) ListPendingPublishTasks(ctx context.Context) (map[string]any, int) {
	return s.listPendingPublishTasks(ctx, 0)
}

// ListPendingPublishPreview 为首页按源资源计算总数，并限制响应中明细条数。
func (s *AutomationService) ListPendingPublishPreview(ctx context.Context) (map[string]any, int) {
	return s.listPendingPublishTasks(ctx, automationDashboardPreviewLimit)
}

func (s *AutomationService) listPendingPublishTasks(ctx context.Context, limit int) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	rows, err := repo.PublishOverviewTasks()
	if err != nil {
		return automationError(errors.New("读取待发布任务失败"), 500)
	}
	groups := groupAutomationPublishOverview(rows)
	legacy, err := readLegacyAutomationPublishRuns(repo, groups)
	if err != nil {
		return automationError(errors.New("读取待发布任务失败"), 500)
	}

	tasks := make([]automationPendingPublishTask, 0)
	total := 0
	for _, group := range groups {
		run := legacy[group.owner.RunID]
		if task, pending := pendingAutomationPublishView(group, run); pending {
			total++
			if limit == 0 || len(tasks) < limit {
				tasks = append(tasks, task)
			}
		}
	}
	return map[string]any{"success": true, "total": total, "tasks": tasks}, 200
}

// groupAutomationPublishOverview 使用与配额一致的源任务标识归组，输出顺序取该组最近一条状态。
func groupAutomationPublishOverview(rows []repository.AutomationPublishOverviewRow) []*automationPublishOverviewGroup {
	byID := make(map[string]*automationPublishOverviewGroup)
	var result []*automationPublishOverviewGroup
	for _, row := range rows {
		groupID := row.SourceTaskID
		if groupID == "" {
			groupID = row.ID
		}
		group := byID[groupID]
		if group == nil {
			group = &automationPublishOverviewGroup{owner: row}
			byID[groupID] = group
			result = append(result, group)
		}
		if row.ID == groupID {
			group.owner = row
			if json.Unmarshal([]byte(row.Snapshot), &group.snapshot) != nil {
				group.snapshot = automationSnapshot{}
			}
		}
		group.rows = append(group.rows, row)
	}
	return result
}

// readLegacyAutomationPublishRuns 仅为缺少展示快照的旧任务读取原扫描批次。
func readLegacyAutomationPublishRuns(repo *repository.AutomationRepository, groups []*automationPublishOverviewGroup) (map[string]automationLegacyPublishRun, error) {
	seen := make(map[string]bool)
	var runIDs []string
	for _, group := range groups {
		id := group.owner.RunID
		if len(group.snapshot.PublishTargets) == 0 && id != "" && !seen[id] {
			seen[id] = true
			runIDs = append(runIDs, id)
		}
	}
	rows, err := repo.PublishOverviewRuns(runIDs)
	if err != nil {
		return nil, err
	}
	runs := make(map[string]automationLegacyPublishRun, len(rows))
	for _, row := range rows {
		var frozen automationRunSnapshot
		var candidates []policy.Candidate
		if json.Unmarshal([]byte(row.Snapshot), &frozen) != nil {
			frozen = automationRunSnapshot{}
		}
		if json.Unmarshal([]byte(row.CandidatesJSON), &candidates) != nil {
			candidates = nil
		}
		run := automationLegacyPublishRun{route: frozen.Route, candidates: make(map[string]policy.Candidate, len(candidates))}
		for _, candidate := range candidates {
			run.candidates[candidate.ID] = candidate
		}
		runs[row.ID] = run
	}
	return runs, nil
}

// pendingAutomationPublishView 优先使用任务最新状态，再补足扫描时已确认重复与尚未生成行的站点。
func pendingAutomationPublishView(group *automationPublishOverviewGroup, run automationLegacyPublishRun) (automationPendingPublishTask, bool) {
	if group.owner.State == repository.AutomationStateDeleted || group.owner.State == repository.AutomationStateDeleting {
		return automationPendingPublishTask{}, false
	}
	task := automationPendingPublishTask{ID: group.owner.ID, Title: group.owner.Title}
	if group.owner.SourceTaskID != "" {
		task.ID = group.owner.SourceTaskID
	}
	byTarget := make(map[string]repository.AutomationPublishOverviewRow, len(group.rows))
	mediaExcluded := false
	for _, row := range group.rows {
		mediaExcluded = mediaExcluded || row.State == repository.AutomationStateSkippedMedia
		if row.Target != "" {
			if _, known := byTarget[row.Target]; !known {
				byTarget[row.Target] = row
			}
		}
	}
	planning := group.snapshot.PublishTargets
	if len(planning) == 0 {
		planning = legacyAutomationPublishTargets(group, run)
	}
	seen := make(map[string]bool, len(planning))
	published, active := 0, false
	appendTarget := func(target automationFrozenPublishTarget) {
		if target.ID == "" || seen[target.ID] {
			return
		}
		seen[target.ID] = true
		row, exists := byTarget[target.ID]
		// 分类限制适用于整个源资源，跳过此前尚未创建的目标任务。
		if row.State == repository.AutomationStateSkippedMedia || mediaExcluded && !exists {
			return
		}
		status := automationPublishStatus(row, target.Duplicate)
		if status == "published" {
			published++
		} else if status != "duplicate" && !row.ManualMedia {
			// 只有实际进入流程的站点才会推进。冻结名单里未创建的站点不能让已经终止的源组重新出现。
			switch row.State {
			case "reserved", "downloading", repository.AutomationStateWaitingBatch, "preparing", repository.AutomationStateWaitingMedia, "ready", "queued_publish", "publishing":
				active = true
			}
		}
		name := target.Name
		if name == "" {
			name = target.ID
		}
		task.Targets = append(task.Targets, automationPublishTargetView{ID: target.ID, Name: name, Status: status})
	}
	for _, target := range planning {
		appendTarget(target)
	}
	for _, row := range group.rows {
		appendTarget(automationFrozenPublishTarget{ID: row.Target})
	}
	return task, active || (published > 0 && published < len(task.Targets))
}

// legacyAutomationPublishTargets 旧记录用原批次的目标名单，缺失时仍保留执行快照与已建站点。
func legacyAutomationPublishTargets(group *automationPublishOverviewGroup, run automationLegacyPublishRun) []automationFrozenPublishTarget {
	route := run.route
	if route.Target.ID == "" {
		route = group.snapshot
	}
	candidate := run.candidates[group.owner.SourceID]
	if candidate.InfoHash != "" && group.owner.InfoHash != "" && !strings.EqualFold(candidate.InfoHash, group.owner.InfoHash) {
		candidate = policy.Candidate{}
	}
	checks := make(map[string]bool, len(candidate.Targets))
	for _, check := range candidate.Targets {
		checks[check.Site] = automationScanConfirmedDuplicate(check)
	}
	var targets []automationFrozenPublishTarget
	for _, profile := range route.targets() {
		targets = append(targets, automationFrozenPublishTarget{ID: profile.ID, Name: profile.Name, Duplicate: checks[profile.ID]})
	}
	if route.Target.ID == "" {
		for _, site := range route.Settings.TargetIDs() {
			targets = append(targets, automationFrozenPublishTarget{ID: site, Duplicate: checks[site]})
		}
	}
	return targets
}

// automationScanConfirmedDuplicate 兼容旧扫描只保存规范原因字符串的记录。
func automationScanConfirmedDuplicate(check policy.TargetCheck) bool {
	return check.Duplicate || slices.Contains(check.Reasons, "目标已有种子")
}

// automationPublishStatus 优先使用确认的重复与发布证据，未知结果单独显示。
func automationPublishStatus(row repository.AutomationPublishOverviewRow, preflightDuplicate bool) string {
	switch {
	case row.BatchDuplicate || row.State == repository.AutomationStateAlreadyExists || row.State == repository.AutomationStateDuplicateCleanup:
		return "duplicate"
	case row.PublishAccepted:
		return "published"
	case row.State == "failed":
		return "failed"
	case preflightDuplicate:
		return "duplicate"
	case row.PublishAttempted || row.State == repository.AutomationStateWaitingTarget:
		return "unknown"
	default:
		return "unpublished"
	}
}
