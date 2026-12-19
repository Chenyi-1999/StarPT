package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	processingpersist "github.com/pt-nexus/server/internal/service/processing/persist"
	processingrepair "github.com/pt-nexus/server/internal/service/processing/repair"
	publishworkflow "github.com/pt-nexus/server/internal/service/publish/workflow"
)

func (s *AutomationService) automationLeasedTask(task repository.AutomationTask) (repository.AutomationTask, error) {
	current, err := s.repo.Task(task.ID)
	if err != nil {
		return current, err
	}
	if current.LeaseToken != task.LeaseToken || current.LeaseUntil <= s.now().UnixMilli() || current.State != task.State {
		return current, repository.ErrAutomationFence
	}
	return current, nil
}

// authorizedTask verifies the lease, frozen sites, and switches before a new external effect.
func (s *AutomationService) authorizedTask(task repository.AutomationTask, snapshot automationSnapshot) error {
	current, err := s.automationLeasedTask(task)
	if err != nil {
		return err
	}
	if err := s.requirePluginEnabled(context.Background()); err != nil {
		return err
	}
	v, err := s.settings(s.repo)
	if err != nil {
		return err
	}
	if !v.Enabled && !current.Explicit {
		return errors.New("模块已关闭，任务保持等待")
	}
	if err := s.validateFrozen(snapshot); err != nil {
		return err
	}
	return s.requirePluginEnabled(context.Background())
}

// authorizeAutomationStage 允许有效同组目标推进一次源下载；发布及资料阶段仍使用各自冻结站点。
func (s *AutomationService) authorizeAutomationStage(task repository.AutomationTask, snapshot automationSnapshot) error {
	err := s.authorizedTask(task, snapshot)
	if err == nil || (task.State != "reserved" && task.State != "downloading") {
		return err
	}
	for _, target := range snapshot.OtherTargets {
		if s.authorizedTask(task, snapshot.forTarget(target)) == nil {
			return nil
		}
	}
	return err
}

// advanceTask 只编排获取、完整下载、原生处理和原子队列交接，底层解析在各自分层实现。
func (s *AutomationService) advanceTask(ctx context.Context, task repository.AutomationTask) {
	if task.State == repository.AutomationStateDuplicateCleanup && !task.BatchDuplicate {
		s.verifyDuplicateSourceCleanup(task)
		return
	}
	var snapshot automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil {
		s.failTask(task, "任务快照无效", false)
		return
	}
	if s.authorizeAutomationStage(task, snapshot) != nil {
		return
	}
	if task.State == repository.AutomationStateDuplicateCleanup {
		s.finishBatchDuplicate(task, snapshot)
		return
	}
	if task.State == repository.AutomationStateWaitingMedia && s.now().UnixMilli() < task.MediaRetryAt {
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		if task.State == "preparing" || task.State == repository.AutomationStateWaitingMedia {
			s.waitForAutomationMedia(task, automationMediaHold("等待下载器恢复连接"))
			return
		}
		s.failTask(task, "原生下载器不可用", false)
		return
	}
	var gateRefusedSourceAdd bool
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithEffectGuard(func() error {
			err := s.authorizeAutomationStage(task, snapshot)
			gateRefusedSourceAdd = errors.Is(err, repository.ErrAutomationPluginDisabled)
			return err
		})
	}
	if task.State == "reserved" {
		if task.BatchCheck && task.Month != policy.Month(s.now()) {
			s.failTask(task, "本批已跨月，未提交新下载", false)
			return
		}
		if err = s.checkTaskDownloadHistory(ctx, task); err != nil {
			s.failTask(task, err.Error()+"，未提交新下载", false)
			return
		}
		sp, _ := acquireautomation.ProfileFrom(snapshot.Source)
		sourceCookie, err := s.profiles.Cookie(task.Source)
		if err != nil {
			s.failTask(task, "源站凭据不可用", false)
			return
		}
		candidate, err := s.inspectAutomationDownload(ctx, task, snapshot, sp, sourceCookie)
		if err != nil {
			s.failTask(task, "下载前重新检查失败", false)
			return
		}
		if candidate.Official && candidate.RestrictionsKnown && candidate.Allowed && !candidate.Episode && !candidate.PreviouslyDownloaded {
			if reason := policy.FilmTVRejection(candidate.SourceCategory); reason != "" {
				s.skipAutomationMediaTask(task, reason)
				return
			}
		}
		switch automationTargetCheckState(candidate, task, snapshot.Settings) {
		case repository.AutomationStateAlreadyExists:
			_ = s.repo.SkipExistingBeforeDownload(task, s.now())
			return
		case repository.AutomationStateWaitingTarget:
			_ = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{"state": repository.AutomationStateWaitingTarget, "message": "下载前目标查重待核对，未添加种子"}, s.now())
			return
		}
		candidate = policy.Evaluate(candidate, snapshot.Settings)
		if !candidate.Eligible || candidate.InfoHash != task.InfoHash || candidate.Size != task.Size {
			message := "候选完整载荷与预留时不一致"
			if !candidate.Eligible {
				message = "下载前候选已不符合规则：" + strings.Join(candidate.Reasons, "；")
			}
			s.failTask(task, message, false)
			return
		}
		if s.authorizeAutomationStage(task, snapshot) != nil {
			return
		}
		if err = acquirefetch.ValidateTorrentNetwork(candidate.Torrent, snapshot.Source.AnnounceHosts...); err != nil {
			s.failTask(task, "源种子 tracker 不符合冻结站点声明", false)
			return
		}
		status, err := d.TorrentStatus(task.InfoHash)
		if err != nil {
			s.failTask(task, "下载器状态未知，未提交新下载", false)
			return
		}
		if status.Found {
			s.failTask(task, "相同种子已存在于下载器，未提交新下载", false)
			return
		}
		if snapshot.Settings.ReserveSpaceGiB > 0 {
			free, spaceErr := d.FreeSpace(task.SavePath)
			if spaceErr != nil || free < task.Size+int64(snapshot.Settings.ReserveSpaceGiB*float64(policy.GiB)) {
				s.failTask(task, "目录可用空间未知或不足，未提交下载", false)
				return
			}
		}
		if s.authorizeAutomationStage(task, snapshot) != nil {
			return
		}
		if err = s.checkTaskDownloadHistory(ctx, task); err != nil {
			s.failTask(task, err.Error()+"，未提交新下载", false)
			return
		}
		dir := filepath.Join(config.ResolveRuntimePaths().DataDir, "automation", "torrents")
		if err = os.MkdirAll(dir, 0o700); err != nil {
			s.failTask(task, "无法保存任务种子元数据", false)
			return
		}
		torrentPath := filepath.Join(dir, task.ID+".torrent")
		if err = os.WriteFile(torrentPath, candidate.Torrent, 0o600); err != nil {
			s.failTask(task, "无法保存任务种子元数据", false)
			return
		}
		addition := map[string]any{"state": "downloading", "torrent_path": torrentPath, "download_attempted": true, "message": "等待完整文件下载与实际校验"}
		if native, ok := d.(downloaderclient.Downloader); ok {
			addition["qb_identity"] = native.AutomationDeletionIdentity()
		}
		if err = s.repo.Advance(task.ID, task.LeaseToken, task.State, addition, s.now()); err != nil {
			return
		}
		task.State = "downloading"
		task.TorrentPath = torrentPath
		task.DownloadAttempted = true
		if err := s.authorizeAutomationStage(task, snapshot); err != nil {
			if errors.Is(err, repository.ErrAutomationPluginDisabled) {
				_ = s.repo.RestoreUnsentAutomationDownload(task, s.now())
			}
			return
		}
		if err = d.AddSourceTorrent(candidate.Torrent, task.ID+".torrent", task.SavePath, task.InfoHash, snapshot.Settings.SourceDownloadCategory); err != nil {
			if gateRefusedSourceAdd {
				// AddSourceTorrent has one write; a guard refusal proves it was never sent.
				_ = s.repo.RestoreUnsentAutomationDownload(task, s.now())
				return
			}
			if errors.Is(err, downloaderclient.ErrAutomationSourceExists) {
				s.failTask(task, "相同种子在提交前已存在于下载器，未提交新下载", false)
				return
			}
			if s.authorizeAutomationStage(task, snapshot) != nil {
				return
			}
			confirmed, queryErr := d.TorrentStatus(task.InfoHash)
			if queryErr == nil && confirmed.Found && sameAutomationSavePath(confirmed.SavePath, task.SavePath) {
				return
			}
			s.failTask(task, repository.AutomationSourceAddReviewMessage, true)
			return
		}
	}
	if task.State == "downloading" {
		if s.authorizeAutomationStage(task, snapshot) != nil {
			return
		}
		status, err := d.TorrentStatus(task.InfoHash)
		if err != nil {
			return
		}
		if !status.Found {
			s.failTask(task, "源下载未找到，保留预留，请核对下载器", false)
			return
		}
		if !sameAutomationSavePath(status.SavePath, task.SavePath) {
			s.failTask(task, "源下载保存目录改变", false)
			return
		}
		if status.ProgressKnown && (task.DownloadProgress == nil || *task.DownloadProgress != status.Progress) {
			if err = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{"download_progress": status.Progress}, s.now()); err != nil {
				return
			}
		}
		if status.Progress < 1 || status.AmountLeft != 0 {
			return
		}
		if s.authorizeAutomationStage(task, snapshot) != nil {
			return
		}
		complete, err := d.TorrentFilesComplete(task.InfoHash)
		if err != nil || !complete {
			return
		}
		if task.BatchCheck {
			_ = s.completeAutomationDownload(task, snapshot, repository.AutomationStateWaitingBatch, "文件已完整，等待本批下载结束后准备发布资料", 0)
			return
		}
		if err = s.completeAutomationDownload(task, snapshot, "preparing", "完整文件完成，交给原生资料处理", 0); err != nil {
			return
		}
		task.State = "preparing"
	}
	if task.State == "preparing" || task.State == repository.AutomationStateWaitingMedia {
		if s.migrate == nil {
			s.failTask(task, "原生迁移服务不可用", false)
			return
		}
		if s.authorizedTask(task, snapshot) != nil {
			return
		}
		if err := s.prepareAutomationMedia(ctx, task, snapshot, d); err != nil {
			if ctx.Err() == nil && s.authorizedTask(task, snapshot) == nil {
				var mediaSkip *automationMediaSkipError
				if errors.As(err, &mediaSkip) {
					s.skipAutomationMediaTask(task, mediaSkip.reason)
				} else if errors.Is(err, errAutomationMediaRestricted) {
					s.failTask(task, err.Error(), false)
				} else {
					s.waitForAutomationMedia(task, err)
				}
			}
			return
		}
		if s.authorizedTask(task, snapshot) != nil {
			return
		}
		if _, err = s.migrate.automationSeedForPublish(task, snapshot); err != nil {
			if ctx.Err() != nil || s.authorizedTask(task, snapshot) != nil {
				return
			}
			var mediaSkip *automationMediaSkipError
			if errors.As(err, &mediaSkip) {
				s.skipAutomationMediaTask(task, mediaSkip.reason)
			} else {
				s.waitForAutomationMedia(task, err)
			}
			return
		}
		if err = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{"state": "ready", "message": "资料已就绪，等待独立自动发布开关", "media_retry_at": 0, "media_failures": 0}, s.now()); err != nil {
			return
		}
		task.State = "ready"
	}
	if task.State == "ready" {
		if task.BatchCheck {
			pending, err := s.repo.BatchCleanupPending(task.RunID, s.now())
			if err != nil || pending || task.BatchDuplicate {
				return
			}
		}
		v, err := s.settings(s.repo)
		if err != nil || !v.Enabled || !v.AutoPublish {
			return
		}
		if s.authorizedTask(task, snapshot) != nil {
			return
		}
		if err = s.enqueueNative(task, snapshot); err != nil && !errors.Is(err, repository.ErrAutomationPluginDisabled) {
			var mediaSkip *automationMediaSkipError
			if errors.As(err, &mediaSkip) {
				s.skipAutomationMediaTask(task, mediaSkip.reason)
			} else {
				s.failTask(task, "原生队列交接失败，未尝试上传："+err.Error(), false)
			}
		}
	}
}

// inspectAutomationDownload 仅在至少一个冻结的目标路由通过核对时允许源下载。
// 某一站临时无法查重时允许其他已通过的目标继续；发布前每个目标仍独立检查。
func (s *AutomationService) inspectAutomationDownload(ctx context.Context, task repository.AutomationTask, snapshot automationSnapshot, source acquireautomation.Profile, sourceCookie string) (policy.Candidate, error) {
	check := func(route automationSnapshot) (policy.Candidate, error) {
		if err := s.validateFrozenContext(ctx, route); err != nil {
			return policy.Candidate{}, err
		}
		target, err := acquireautomation.ProfileFrom(route.Target)
		if err != nil {
			return policy.Candidate{}, err
		}
		cookie, err := s.profiles.CookieContext(ctx, route.Target.ID)
		if err != nil {
			return policy.Candidate{}, err
		}
		return s.scanner.Inspect(ctx, source, target, sourceCookie, cookie, task.SourceID)
	}
	primary, primaryErr := check(snapshot)
	passes := func(candidate policy.Candidate, err error) bool {
		return err == nil && candidate.InfoHash == task.InfoHash && candidate.Size == task.Size && policy.Evaluate(candidate, snapshot.Settings).Eligible
	}
	if passes(primary, primaryErr) {
		return primary, nil
	}
	for _, target := range snapshot.OtherTargets {
		if slices.Contains(snapshot.DeferredTargets, target.ID) {
			continue
		}
		route := snapshot.forTarget(target)
		if candidate, err := check(route); passes(candidate, err) {
			return candidate, nil
		}
	}
	return primary, primaryErr
}

// completeAutomationDownload 持久化完整源载荷并为其他已通过预检查的站点创建独立发布任务。
func (s *AutomationService) completeAutomationDownload(task repository.AutomationTask, snapshot automationSnapshot, state, message string, addedOn int64) error {
	if len(snapshot.OtherTargets) == 0 && addedOn == 0 {
		return s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{"state": state, "message": message}, s.now())
	}
	targets := make([]repository.AutomationTask, 0, len(snapshot.OtherTargets))
	for _, target := range snapshot.OtherTargets {
		route, err := json.Marshal(snapshot.forTarget(target))
		if err != nil {
			return err
		}
		next := repository.AutomationTask{ID: automationID("auto"), Target: target.ID, Snapshot: string(route)}
		if slices.Contains(snapshot.DeferredTargets, target.ID) {
			next.State = repository.AutomationStateWaitingTarget
			next.Message = "目标站预检未确认，已保留共享源文件。请重新核对该站。"
		}
		targets = append(targets, next)
	}
	if addedOn > 0 {
		return s.repo.CompleteSourceAddReadback(task, state, message, targets, addedOn, s.now())
	}
	return s.repo.CompleteSourceDownload(task, state, message, targets, s.now())
}

// waitForAutomationMedia 在租约内记录本轮失败。只等待现有结果时保留重试次数，达到上限后交给人工处理。
func (s *AutomationService) waitForAutomationMedia(task repository.AutomationTask, err error) {
	now := s.now()
	values := map[string]any{
		"state": repository.AutomationStateWaitingMedia, "message": err.Error(), "media_retry_at": now.Add(automationMediaRetryDelay).UnixMilli(),
	}
	var hold automationMediaHold
	if !errors.As(err, &hold) {
		failures := task.MediaFailures + 1
		values["media_failures"] = failures
		if failures >= automationMediaFailureLimit {
			message := "资料处理失败，已跳过"
			switch {
			case errors.Is(err, processingrepair.ErrLocalScreenshotCapture):
				message = "截图失败，已跳过"
			case errors.Is(err, errAutomationScreenshotUpload):
				message = "截图不齐，已跳过"
			case errors.Is(err, errAutomationMediaReport):
				message = "媒体读取失败，已跳过"
			}
			values["state"], values["message"], values["media_retry_at"] = repository.AutomationStateMediaReview, message, 0
		}
	}
	if err := s.repo.Advance(task.ID, task.LeaseToken, task.State, values, now); err == nil && values["state"] == repository.AutomationStateMediaReview {
		logx.Warnf("自动转种", "媒体任务转人工核对 task_id=%s failures=%d message=%s", task.ID, values["media_failures"], values["message"])
	}
}

// enqueueNative 从持久原生资料重建上下文，并在一个事务内关联唯一队列行。
func (s *AutomationService) enqueueNative(task repository.AutomationTask, snapshot automationSnapshot) error {
	if _, err := s.migrate.automationSeedForPublish(task, snapshot); err != nil {
		return err
	}
	lookup, err := processingpersist.LookupSeedForMigration(processingpersist.DBSeedLookupInput{TorrentID: task.SourceID, SiteName: snapshot.Source.NativeName()}, s.migrate.repo)
	if err != nil {
		return err
	}
	if !strings.EqualFold(lookup.Hash, task.InfoHash) {
		return errors.New("原生资料载荷已改变")
	}
	upload := lookup.Normalized
	upload["downloader_id"] = task.DownloaderID
	upload["save_path"] = task.SavePath
	id := automationID("ctx")
	nativeContext := publishworkflow.BuildContextFromDBRow(id, task.SourceID, lookup.SiteName, task.InfoHash, lookup.Name, task.SavePath, task.DownloaderID, snapshot.Source.NativeName(), task.SourceID)
	nativeContext.OriginalTorrentPath = task.TorrentPath
	payload := map[string]any{"task_id": id, "sourceSite": snapshot.Source.NativeName(), "targetSite": snapshot.Target.NativeName(), "downloaderId": task.DownloaderID, "savePath": task.SavePath, "auto_add_to_downloader": false, "auto_add_existing_to_downloader": false, "auto_update_existing_torrent": false, "publish_trigger": "automation", "publish_scene": "automation", "torrent_id": task.SourceID}
	payloadJSON, _ := json.Marshal(payload)
	uploadJSON, _ := json.Marshal(upload)
	contextJSON, _ := json.Marshal(nativeContext)
	now := s.now().Format(repository.PublishQueueTimeLayout)
	queue := repository.PublishQueueTask{GroupID: task.RunID, Status: repository.PublishQueueStatusQueued, TaskID: id, Trigger: "automation", Scene: "automation", TorrentID: task.SourceID, SourceSite: snapshot.Source.NativeName(), TargetSite: snapshot.Target.NativeName(), DownloaderID: task.DownloaderID, Title: task.Title, PayloadJSON: string(payloadJSON), UploadDataJSON: string(uploadJSON), ContextJSON: string(contextJSON), NextRunAt: &now, CreatedAt: now, UpdatedAt: now}
	return s.repo.Enqueue(task, &queue, s.now())
}
