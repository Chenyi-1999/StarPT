package migrationflow

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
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
	identity := d.AutomationDeletionIdentity()
	if owner.QBIdentity != "" && owner.QBIdentity != identity {
		return automationError(errors.New("原下载器已变化，无法删除"), 409)
	}
	storage := s.automationDeleteStorage(owner)
	origin := strings.TrimRight(owner.SavePath, "/")
	if storage.LocalPath == nil || !path.IsAbs(origin) || path.Clean(origin) != origin || !monthlyStoragePathText(origin) || storage.LocalPath(origin) == "" {
		return automationError(errors.New("无法核实原下载目录的挂载和独占范围"), 409)
	}
	// 重启或修改映射后，不能用另一块磁盘上的同名空目录确认成功。
	downloaderKey := automationDeleteScope(identity, storage.LocalPath(origin))
	if downloaderKey == "" {
		return automationError(errors.New("原下载目录不可用，无法确认文件归属"), 409)
	}
	if owner.State == repository.AutomationStateDeleting {
		if owner.SourceDeleteContentPath == "" || downloaderKey != owner.SourceDeleteDownloader {
			return automationDeletionPending("缺少原路径凭据或下载器映射已变化，请核对种子和数据")
		}
		if !owner.SourceDeleteAccepted {
			return automationDeletionPending("未收到 qB 删文件回执，请在下载器核对种子和数据")
		}
	} else {
		absent, err := d.AutomationSourceDeletionComplete(ctx, owner.InfoHash)
		if err != nil {
			return automationError(errors.New("无法读取 qB 源种状态，请稍后重试"), 409)
		}
		if absent {
			// 原种文件名无法证明用户在 qB 移除前没有重命名或移动下载数据。
			return automationError(errors.New("qB 已无源种，缺少删除文件的回执，请核对原下载数据和插件种子副本"), 409)
		}
		raw, urls, err := automationSourceCopy(owner, false)
		if err != nil {
			return automationError(err, 409)
		}
		files, err := acquirefetch.AutomationTorrentFiles(raw)
		if err != nil || len(files) == 0 {
			return automationError(errors.New("原种文件清单不明确"), 409)
		}
		authorized := false
		authorize := func(contentPath string) error {
			if err := matchAutomationSourceTrackers(owner, d, urls, false); err != nil {
				return err
			}
			if automationDeleteScope(identity, storage.LocalPath(origin)) != downloaderKey {
				return repository.ErrAutomationDeleteUnsafe
			}
			if err := repo.BeginAutomationDeletion(id, owner, downloaderKey, contentPath, s.now()); err != nil {
				return err
			}
			owner.SourceDeleteContentPath = contentPath
			authorized = true
			return nil
		}
		if err := d.DeleteAutomationSourceWithFiles(ctx, owner.InfoHash, owner.ID, owner.SavePath, storage, files, authorize); err != nil {
			if authorized {
				logx.Warnf(automationDeleteLogModule, "源种删除结果待核对 task_id=%s", owner.ID)
				return automationDeletionPending(pendingMessage)
			}
			return automationError(err, 409)
		}
		// 已产生外部结果，即使浏览器关闭也尽量在短时限内持久化成功回执。
		receiptCtx, cancelReceipt := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = s.repo.WithContext(receiptCtx).MarkAutomationDeletionAccepted(owner.ID, downloaderKey)
		cancelReceipt()
		if err != nil {
			return automationDeletionPending(pendingMessage)
		}
	}
	done, err := d.AutomationSourceDeletionComplete(ctx, owner.InfoHash)
	if err != nil || !done {
		return automationDeletionPending(pendingMessage)
	}
	if automationDeleteScope(identity, storage.LocalPath(origin)) != downloaderKey ||
		!automationPayloadAbsent(storage, origin, owner.SourceDeleteContentPath) {
		return automationDeletionPending("qB 任务已移除，下载文件仍在或目录无法核实，请稍后再次核对")
	}
	if _, _, err := automationSourceCopy(owner, true); err != nil {
		return automationDeletionPending("qB 种子和数据已移除，插件原种副本未能安全清理，请核对后再试")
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

// automationDeleteStorage 限定为可核实独占性的下载器挂载，实际数据只由 qB 删除。
func (s *AutomationService) automationDeleteStorage(owner repository.AutomationTask) downloaderclient.TjuptCleanupStorage {
	if s.deleteStorageHook != nil {
		return s.deleteStorageHook(owner.DownloaderID, owner.SavePath)
	}
	root := s.cfg.Get()
	if !downloaderclient.MonthlyCleanupSingleDownloader(root, owner.DownloaderID) {
		return downloaderclient.TjuptCleanupStorage{}
	}
	return tjuptCleanupStorage(root, owner.DownloaderID, owner.SavePath)
}

// automationPayloadAbsent 只读核实原根路径和临时文件均已消失，拒绝子目录映射漂移。
func automationPayloadAbsent(storage downloaderclient.TjuptCleanupStorage, origin, content string) bool {
	if path.Clean(content) != content || path.Dir(content) != origin || path.Base(content) == ".." {
		return false
	}
	local := filepath.Join(storage.LocalPath(origin), path.Base(content))
	return storage.LocalPath(content) == local && storage.LocalPath(content+".!qB") == local+".!qB" &&
		tjuptPayloadAbsent(storage, content)
}
