package migrationflow

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

type automationSourceReadbackDownloader interface {
	ReadAutomationSourceCompletion(hash, taskID, savePath string, expectedAddedOn int64) (int64, error)
}

// processSourceAddReadbacks 使用有界的后台轮询恢复已经完整的源种，回读本身不写入 qB。
func (s *AutomationService) processSourceAddReadbacks(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	repo := s.repo.WithContext(ctx)
	rows, err := repo.SourceAddReadbacks(s.now())
	if err != nil {
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		token := automationID("lease")
		task, err := repo.ClaimSourceAddReadback(row.ID, token, s.now())
		if err != nil || task.LeaseToken != token {
			continue
		}
		s.readBackSourceAdd(ctx, task)
		_ = s.repo.Release(task.ID, token)
	}
}

// readBackSourceAdd 核对添加时间、目录、完整文件和原种 Tracker，使用正常的下载完成入口续跑。
func (s *AutomationService) readBackSourceAdd(ctx context.Context, task repository.AutomationTask) {
	var snapshot automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil || snapshot.Source.ID != task.Source ||
		snapshot.Target.ID != task.Target || snapshot.Settings.DownloaderID != task.DownloaderID ||
		!sameAutomationSavePath(snapshot.Settings.SavePath, task.SavePath) ||
		!maintenanceTorrentHashPattern.MatchString(strings.ToLower(task.InfoHash)) ||
		s.authorizeAutomationStage(task, snapshot) != nil || s.checkTaskDownloadHistory(ctx, task) != nil {
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		return
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithAutomationTagContext(ctx)
	}
	reader, ok := d.(automationSourceReadbackDownloader)
	if !ok {
		return
	}
	addedOn, err := reader.ReadAutomationSourceCompletion(task.InfoHash, task.ID, task.SavePath, task.SourceQBAddedOn)
	if err != nil || addedOn <= 0 || (task.SourceQBAddedOn > 0 && addedOn != task.SourceQBAddedOn) {
		return
	}
	complete, err := d.TorrentFilesComplete(task.InfoHash)
	if err != nil || !complete || verifyAutomationSourceTrackers(task, snapshot.Source, d, false) != nil {
		return
	}
	// 文件和 Tracker 为独立接口，写回前复核所读取的仍是同一个 qB 实例。
	lastAddedOn, err := reader.ReadAutomationSourceCompletion(task.InfoHash, task.ID, task.SavePath, addedOn)
	if err != nil || lastAddedOn != addedOn || ctx.Err() != nil || s.authorizeAutomationStage(task, snapshot) != nil {
		return
	}
	state, message := "preparing", "已自动核对源种完整，准备发布资料"
	if task.BatchCheck {
		state, message = repository.AutomationStateWaitingBatch, "已自动核对源种完整，等待本批下载结束"
	}
	if err = s.completeAutomationDownload(task, snapshot, state, message, addedOn); err == nil {
		logx.Infof("自动转种", "已按原任务核对完整源种并续接流程 task_id=%s", task.ID)
	}
}
