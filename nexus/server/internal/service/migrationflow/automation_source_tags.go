package migrationflow

import (
	"context"
	"encoding/json"
	"path"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

type automationSourceTagDownloader interface {
	ReadAutomationSourceReceipt(hash, taskID, savePath string) (int64, error)
	NormalizeAutomationSourceTags(hash, taskID, savePath string, addedOn int64) error
}

// processAutomationSourceTags 有界迁移已登记的源种标记。仅执行标签操作，不触发下载、发布或退种。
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

// normalizeAutomationSourceTags 先保存已核实的 qB 实例，再允许修改其标签。失败保留标记或回执供下轮继续。
func (s *AutomationService) normalizeAutomationSourceTags(ctx context.Context, repo *repository.AutomationRepository, task repository.AutomationTask) {
	var snapshot automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil || snapshot.Source.ID != task.Source ||
		snapshot.Settings.DownloaderID != task.DownloaderID || !sameAutomationSavePath(snapshot.Settings.SavePath, task.SavePath) {
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		return
	}
	check := func() error { return repo.CheckAutomationSourceTags(task, s.now()) }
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
	if check() != nil || tags.NormalizeAutomationSourceTags(task.InfoHash, task.ID, savePath, task.SourceQBAddedOn) != nil {
		logx.Debugf("自动转种", "源种标签暂未核实，等待下次检查 task_id=%s", task.ID)
		return
	}
	if repo.CompleteAutomationSourceTags(task, s.now()) == nil {
		logx.Infof("自动转种", "已整理源种临时标签 task_id=%s", task.ID)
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
