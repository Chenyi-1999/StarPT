package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"gorm.io/gorm"
)

const automationDeleteLogModule = "自动转种删除"

// DeleteTaskContext 手动删除整组未发布任务的自动下载源种及数据。已登记的删除只回读，不重复发送。
func (s *AutomationService) DeleteTaskContext(ctx context.Context, id string) (map[string]any, int) {
	const pendingMessage = "删除结果待核对，请先核对下载器"
	if repository.MachineTransaction(ctx) != nil {
		return automationError(repository.ErrAutomationFence, 409)
	}
	repo := s.repo.WithContext(ctx)
	requested, err := repo.Task(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return automationError(errors.New("自动转种任务不存在"), 404)
	}
	if err != nil {
		return automationError(errors.New("无法读取自动转种任务"), 500)
	}
	if requested.State == repository.AutomationStateDeleted {
		return automationDeletedResult()
	}
	if !canDeleteAutomationTask(requested, s.now()) {
		return automationError(repository.ErrAutomationDeleteUnsafe, 409)
	}
	owner, err := repo.AutomationDeletionOwner(id)
	if err != nil || !canDeleteAutomationTask(owner, s.now()) {
		return automationError(repository.ErrAutomationDeleteUnsafe, 409)
	}
	if !owner.DownloadAttempted {
		if err := repo.BeginAutomationDeletion(id, owner, "", "", s.now()); err != nil {
			return automationError(err, 409)
		}
		return automationDeletedResult()
	}

	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	repo = s.repo.WithContext(ctx)
	client, err := s.downloader(owner.DownloaderID)
	if err != nil {
		return automationError(err, 409)
	}
	d, ok := client.(downloaderclient.Downloader)
	if !ok {
		return automationError(errors.New("下载器无法核对源种删除"), 409)
	}
	d = d.WithAutomationTagContext(ctx).WithAutomationSourceAddedOn(owner.SourceQBAddedOn)
	downloaderKey := d.AutomationDeletionIdentity()
	if owner.State == repository.AutomationStateDeleting {
		if owner.SourceDeleteDownloader == "" || downloaderKey != owner.SourceDeleteDownloader {
			return automationError(errors.New("原下载器已变化，无法核对删除"), 409)
		}
		if !owner.SourceDeleteAccepted {
			return automationDeletionPending("未收到 qB 删文件回执，请在下载器核对种子和数据")
		}
	} else {
		var frozen automationSnapshot
		if json.Unmarshal([]byte(owner.Snapshot), &frozen) != nil || frozen.Source.ID != owner.Source ||
			requireOriginalSourceTrackers(owner, frozen.Source, d) != nil {
			return automationError(errors.New("无法确认 qB 源种归属或源 Tracker 已变化"), 409)
		}
		authorized := false
		authorize := func(contentPath string) error {
			if err := repo.BeginAutomationDeletion(id, owner, downloaderKey, contentPath, s.now()); err != nil {
				return err
			}
			authorized = true
			return nil
		}
		if err := d.DeleteAutomationSourceWithFiles(ctx, owner.InfoHash, owner.ID, owner.SavePath, authorize); err != nil {
			if authorized {
				logx.Warnf(automationDeleteLogModule, "源种删除结果待核对 task_id=%s", owner.ID)
				return automationDeletionPending(pendingMessage)
			}
			return automationError(err, 409)
		}
		// 已产生外部结果，即使浏览器关闭也尽量在短时限内持久化成功回执。
		receiptCtx, cancelReceipt := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := s.repo.WithContext(receiptCtx).MarkAutomationDeletionAccepted(owner.ID, downloaderKey)
		cancelReceipt()
		if err != nil {
			return automationDeletionPending(pendingMessage)
		}
	}
	done, err := d.AutomationSourceDeletionComplete(ctx, owner.InfoHash)
	if err != nil || !done {
		return automationDeletionPending(pendingMessage)
	}
	if err := repo.CompleteAutomationDeletion(owner, downloaderKey, s.now()); err != nil {
		return automationDeletionPending(pendingMessage)
	}
	logx.Infof(automationDeleteLogModule, "已确认源种删除 task_id=%s", owner.ID)
	return automationDeletedResult()
}

// canDeleteAutomationTask 为管理页初筛，并在接到手动请求时尽早识别不可操作的记录。
func canDeleteAutomationTask(task repository.AutomationTask, now time.Time) bool {
	return task.MonthlyCleanup == "" && repository.CanRequestAutomationDeletion(task.State, task.PublishAttempted, task.DuplicateCleanupAttempted) &&
		task.PublishConfirmedAt == 0 && task.TargetHash == "" && task.ResultURL == "" && task.LeaseUntil <= now.UnixMilli() && !task.BatchDuplicate
}

func automationDeletedResult() (map[string]any, int) {
	return map[string]any{"success": true, "state": repository.AutomationStateDeleted, "message": "任务已删除，后续不再自动下载"}, 200
}

func automationDeletionPending(message string) (map[string]any, int) {
	return map[string]any{"success": false, "state": repository.AutomationStateDeleting, "message": message}, 409
}
