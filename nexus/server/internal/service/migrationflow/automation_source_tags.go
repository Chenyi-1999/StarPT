package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

type automationSourceTagDownloader interface {
	ReadAutomationSourceReceipt(hash, taskID, savePath string) (int64, error)
	NormalizeAutomationSourceTags(hash, taskID, savePath string, addedOn int64, statusTag string) error
}

// processAutomationSourceTags 有界同步已登记的源种状态标签，只执行标签操作。
func (s *AutomationService) processAutomationSourceTags(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	repo := s.repo.WithContext(ctx)
	tasks, err := repo.AutomationSourceTagCandidates(s.now())
	if err != nil {
		return
	}
	for _, task := range tasks {
		if ctx.Err() != nil || s.requirePluginEnabled(ctx) != nil {
			return
		}
		claimed, err := repo.ClaimAutomationSourceTags(task.ID, automationID("labels"), s.now())
		if err != nil {
			continue
		}
		s.normalizeAutomationSourceTags(ctx, repo, claimed)
		_ = s.repo.ReleaseAutomationSourceTags(claimed)
	}
}

// normalizeAutomationSourceTags 先保存已核实的 qB 实例，再同步与冻结目标一致的源种状态。
func (s *AutomationService) normalizeAutomationSourceTags(ctx context.Context, repo *repository.AutomationRepository, task repository.AutomationTask) {
	var snapshot automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil || snapshot.Source.ID != task.Source ||
		snapshot.Settings.DownloaderID != task.DownloaderID || !sameAutomationSavePath(snapshot.Settings.SavePath, task.SavePath) {
		return
	}
	desired, err := automationSourceStatus(repo, task, snapshot)
	if err != nil || (task.SourceTagsCleaned && desired == task.SourceTagStatus) {
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		return
	}
	check := func() error {
		if err := repo.CheckAutomationSourceTags(task, s.now()); err != nil {
			return err
		}
		if task.SourceQBAddedOn > 0 {
			current, err := automationSourceStatus(repo, task, snapshot)
			if err != nil || current != desired {
				return repository.ErrAutomationFence
			}
		}
		return nil
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithAutomationTagContext(ctx).WithEffectGuard(check)
	}
	tags, ok := d.(automationSourceTagDownloader)
	if !ok || check() != nil {
		return
	}
	savePath := automationSourceTagSavePath(task, snapshot, d)
	if task.SourceQBAddedOn == 0 {
		addedOn, err := tags.ReadAutomationSourceReceipt(task.InfoHash, task.ID, savePath)
		if err != nil {
			return
		}
		if addedOn > 0 {
			if verifyAutomationSourceTrackers(task, snapshot.Source, d, true) != nil ||
				repo.RecordAutomationSourceQBAddedOn(task, addedOn, s.now()) != nil {
				return
			}
			task.SourceQBAddedOn = addedOn
		} else if !mayPruneUnusedAutomationSourceMarker(task, s.now()) {
			return
		}
	}
	if task.SourceQBAddedOn == 0 {
		desired = ""
	}
	if check() != nil || tags.NormalizeAutomationSourceTags(task.InfoHash, task.ID, savePath, task.SourceQBAddedOn, desired) != nil {
		logx.Debugf("自动转种", "源种标签暂未核实，等待下次检查 task_id=%s", task.ID)
		return
	}
	if check() == nil && repo.CompleteAutomationSourceTags(task, desired, s.now()) == nil {
		logx.Infof("自动转种", "已同步源种标签 task_id=%s", task.ID)
	}
}

// automationSourceStatus 对照任务创建时的目标名单，旧批次用冻结路由补齐遗漏的目标。
func automationSourceStatus(repo *repository.AutomationRepository, owner repository.AutomationTask, snapshot automationSnapshot) (string, error) {
	planned := make(map[string]bool)
	scopeKnown := true
	if len(snapshot.PublishTargets) != 0 {
		for _, target := range snapshot.PublishTargets {
			planned[target.ID] = true
		}
	} else {
		addTargets := func(route automationSnapshot) {
			for _, target := range route.targets() {
				if target.ID != "" {
					planned[target.ID] = true
				}
			}
			for _, id := range route.Settings.TargetIDs() {
				if id != "" {
					planned[id] = true
				}
			}
		}
		addTargets(snapshot)
		if owner.RunID != "" {
			runs, err := repo.PublishOverviewRuns([]string{owner.RunID})
			if err != nil {
				return "", err
			}
			var frozen automationRunSnapshot
			scopeKnown = len(runs) == 1 && json.Unmarshal([]byte(runs[0].Snapshot), &frozen) == nil &&
				frozen.Route.Source.ID == owner.Source && frozen.Route.Target.ID != ""
			if scopeKnown {
				addTargets(frozen.Route)
			}
		}
	}
	if len(planned) == 0 || !planned[owner.Target] || planned[""] || planned[owner.Source] {
		return "", errors.New("无法核对源种的目标站")
	}
	rows, err := repo.AutomationSourceTagTargets(owner)
	if err != nil {
		return "", err
	}
	status := automationSourceStatusFromTargets(owner, planned, rows)
	if !scopeKnown && status == downloaderclient.AutomationSourceTagCompleted {
		return downloaderclient.AutomationSourceTagInProgress, nil
	}
	return status, nil
}

// automationSourceStatusFromTargets 只有每个冻结目标均确认完整做种才算完成。
func automationSourceStatusFromTargets(owner repository.AutomationTask, planned map[string]bool, rows []repository.AutomationTask) string {
	started := owner.SourceTagStatus == downloaderclient.AutomationSourceTagInProgress
	checked := make(map[string]bool, len(rows))
	complete := true
	for _, row := range rows {
		if !planned[row.Target] || checked[row.Target] || row.RunID != owner.RunID || row.Month != owner.Month ||
			row.Source != owner.Source || row.SourceID != owner.SourceID || !strings.EqualFold(row.InfoHash, owner.InfoHash) ||
			row.DownloaderID != owner.DownloaderID || row.SavePath != owner.SavePath || row.TorrentPath != owner.TorrentPath ||
			row.Size != owner.Size {
			complete = false
			continue
		}
		checked[row.Target] = true
		complete = complete && row.State == "succeeded"
		started = started || row.PublishAttempted || row.QueueID != nil || automationTargetTransferStarted(row)
	}
	if complete && len(checked) != 0 && len(checked) == len(planned) {
		return downloaderclient.AutomationSourceTagCompleted
	}
	if started {
		return downloaderclient.AutomationSourceTagInProgress
	}
	return downloaderclient.AutomationSourceTagUnstarted
}

// automationTargetTransferStarted 包括已开始准备资料的任务，源下载和等待组批仍属于未转种。
func automationTargetTransferStarted(task repository.AutomationTask) bool {
	switch task.State {
	case "preparing", repository.AutomationStateWaitingMedia, "ready", "queued_publish", "publishing",
		"published", "seeding", "reconciling", "succeeded":
		return true
	case "failed", repository.AutomationStateWaitingTarget:
		return task.SourceComplete && !task.BatchDuplicate
	default:
		return false
	}
}

// automationSourceTagSavePath 接受经过 qB 读回复验的历史重复移动路径，仅用于整理标签。
func automationSourceTagSavePath(task repository.AutomationTask, snapshot automationSnapshot, d automationDownloader) string {
	if !task.BatchDuplicate || !task.DuplicateCleanupAttempted ||
		task.State != repository.AutomationStateAlreadyExists || snapshot.Settings.DuplicateAction != "move" {
		return task.SavePath
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithAutomationSourceAddedOn(task.SourceQBAddedOn)
	}
	if cleaner, ok := d.(automationDuplicateDownloader); ok {
		done, err := cleaner.AutomationDuplicateCleanupComplete(task.InfoHash, task.ID, "move", snapshot.Settings.DuplicateDirectory)
		if err == nil && done {
			return path.Join(snapshot.Settings.DuplicateDirectory, task.ID)
		}
	}
	return task.SavePath
}

// mayPruneUnusedAutomationSourceMarker 为刚结束或尚未结束的下载保留回执出现时间。
func mayPruneUnusedAutomationSourceMarker(task repository.AutomationTask, now time.Time) bool {
	switch task.State {
	case "succeeded", "failed", "cancelled", "needs_review", repository.AutomationStateAlreadyExists:
		return task.UpdatedAt <= now.Add(-5*time.Minute).UnixMilli()
	default:
		return false
	}
}
