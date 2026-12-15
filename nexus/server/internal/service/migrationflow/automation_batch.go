package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// usesAutomationBatches 保留织梦按批下载的节奏。
func usesAutomationBatches(snapshot automationSnapshot) bool {
	return snapshot.Settings.BatchSize > 0 && acquireautomation.IsZmPTSource(acquireautomation.Profile{BaseURL: snapshot.Source.BaseURL})
}

// processAutomationBatches 在本批下载结束后准备媒体，已结算的批次再续扫。
func (s *AutomationService) processAutomationBatches(ctx context.Context, current policy.Settings) (requeued bool) {
	runs, err := s.repo.BatchRuns()
	if err != nil {
		return false
	}
	for _, run := range runs {
		if ctx.Err() != nil || s.requirePluginEnabled(ctx) != nil {
			return requeued
		}
		var snapshot automationRunSnapshot
		if json.Unmarshal([]byte(run.Snapshot), &snapshot) != nil || !usesAutomationBatches(snapshot.Route) {
			continue
		}
		interval := snapshot.Route.Settings.BatchIntervalSeconds
		if interval < 0 || interval > policy.MaxBatchIntervalSeconds {
			continue
		}
		tasks, err := s.repo.WaitingBatchTasks(run.ID, s.now())
		if err != nil {
			continue
		}
		if len(tasks) > 0 {
			s.prepareDownloadedBatch(ctx, tasks)
		}
		if current.Enabled && (!run.Scheduled || current.ScheduleEnabled) {
			opened, _ := s.repo.ResumeBatchRun(run, s.now(), time.Duration(interval)*time.Second)
			requeued = requeued || opened
		}
	}
	return requeued
}

// prepareDownloadedBatch 恢复既有等待任务，重新确认源下载，交给常规媒体准备和发布保护。
func (s *AutomationService) prepareDownloadedBatch(ctx context.Context, tasks []repository.AutomationTask) {
	token := automationID("batch")
	claimed, err := s.repo.ClaimBatchTasks(tasks, token, s.now())
	if err != nil {
		return
	}
	for _, task := range claimed {
		defer s.repo.Release(task.ID, token)
	}
	for _, task := range claimed {
		if ctx.Err() != nil {
			return
		}
		var route automationSnapshot
		if task.BatchDuplicate || json.Unmarshal([]byte(task.Snapshot), &route) != nil ||
			route.Target.ID != task.Target || s.authorizedTask(task, route) != nil {
			continue
		}
		d, err := s.downloader(task.DownloaderID)
		if err != nil {
			continue
		}
		status, err := d.TorrentStatus(task.InfoHash)
		if err != nil || !status.Found || !strings.EqualFold(status.Hash, task.InfoHash) ||
			!status.ProgressKnown || status.Progress != 1 || status.AmountLeft != 0 || !sameAutomationSavePath(status.SavePath, task.SavePath) {
			continue
		}
		complete, err := d.TorrentFilesComplete(task.InfoHash)
		if err != nil || !complete || ctx.Err() != nil || s.authorizedTask(task, route) != nil {
			continue
		}
		_ = s.repo.PrepareBatchTask(task, s.now())
	}
}

type automationDuplicateDownloader interface {
	HandleAutomationDuplicate(hash, taskID, expectedSavePath, action, location string) error
	AutomationDuplicateCleanupComplete(hash, taskID, action, location string) (bool, error)
}

// finishBatchDuplicate 只完成历史查重已确认的清理；外部操作只提交一次。
func (s *AutomationService) finishBatchDuplicate(task repository.AutomationTask, snapshot automationSnapshot) {
	if !task.BatchDuplicate || task.BatchCheckedAt <= 0 {
		return
	}
	frozen := snapshot.Settings
	action := frozen.DuplicateAction
	finish := func(message string) {
		_ = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{
			"state": repository.AutomationStateAlreadyExists, "message": message,
		}, s.now())
	}
	if action == "keep" || task.SourceTaskID != "" || len(snapshot.OtherTargets) > 0 {
		finish("已确认目标站存在，保留源下载")
		return
	}
	current, err := s.settings(s.repo)
	if err != nil {
		return
	}
	if !task.DuplicateCleanupAttempted && (current.DuplicateAction != action || current.DuplicateDirectory != frozen.DuplicateDirectory) {
		finish("已确认目标站存在，处理设置已改变，保留源下载")
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		finish("已确认目标站存在，下载器无法连接，重复处理待核对")
		return
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		beforeCleanup := d
		d = native.WithAutomationSourceAddedOn(task.SourceQBAddedOn).WithEffectGuard(func() error {
			if err := s.authorizedTask(task, snapshot); err != nil {
				return err
			}
			settings, err := s.settings(s.repo)
			if err != nil || settings.DuplicateAction != action || settings.DuplicateDirectory != frozen.DuplicateDirectory {
				return errors.New("重复种子处理设置已改变")
			}
			if task.SourceQBAddedOn > 0 {
				return requireOriginalSourceTrackers(task, snapshot.Source, beforeCleanup)
			}
			return nil
		})
	}
	cleaner, ok := d.(automationDuplicateDownloader)
	if !ok {
		finish("已确认目标站存在，下载器不支持设置的处理方式")
		return
	}
	if task.DuplicateCleanupAttempted {
		done, err := cleaner.AutomationDuplicateCleanupComplete(task.InfoHash, task.ID, action, frozen.DuplicateDirectory)
		if err == nil && done {
			finish(duplicateCleanupMessage(action))
		}
		return
	}
	if s.authorizedTask(task, snapshot) != nil {
		return
	}
	if err = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{
		"duplicate_cleanup_attempted": true, "message": "目标站已有种子，正在核对 qB 重复处理结果",
	}, s.now()); err != nil {
		return
	}
	err = cleaner.HandleAutomationDuplicate(task.InfoHash, task.ID, task.SavePath, action, frozen.DuplicateDirectory)
	switch {
	case err == nil:
		finish(duplicateCleanupMessage(action))
	case errors.Is(err, downloaderclient.ErrAutomationDuplicateCleanupPending):
		// 下个轮询只读取 qB 状态，避免重复移动。
	default:
		finish("已确认目标站存在，qB 重复处理未获确认，可在下载器检查")
	}
}

// duplicateCleanupMessage 区分移动完成与只删除 qB 任务的已确认结果。
func duplicateCleanupMessage(action string) string {
	if action == "move" {
		return "已确认目标站存在，下载已移到重复目录"
	}
	return "已确认目标站存在，已删除 qB 任务并保留文件"
}
