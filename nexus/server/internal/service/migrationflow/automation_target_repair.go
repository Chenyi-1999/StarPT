package migrationflow

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	publishautomation "github.com/pt-nexus/server/internal/service/publish/automation"
)

type automationTargetSeedingRepair interface {
	RecheckAutomationTarget(hash, savePath string) error
	ResumeAutomationTarget(hash, savePath string) error
}

// targetSeedingStalled 在首次校验有回执后仍持续停在零进度时，等候后续按已有目标恢复。
func (s *AutomationService) targetSeedingStalled(d automationDownloader, task repository.AutomationTask, savePath string) bool {
	if !task.PublishAttempted || task.PublishConfirmedAt <= 0 || task.UpdatedAt <= 0 ||
		task.TargetTorrentPath == "" || task.ResultURL == "" ||
		!maintenanceTorrentHashPattern.MatchString(strings.ToLower(task.TargetHash)) {
		return false
	}
	updated := time.UnixMilli(task.UpdatedAt)
	// 旧版触碰租约时可能存入以秒为单位的更新时间。
	if task.UpdatedAt < 10_000_000_000 {
		updated = time.Unix(task.UpdatedAt, 0)
	}
	if s.now().Sub(updated) < 2*time.Minute {
		return false
	}
	target, err := d.TorrentStatus(task.TargetHash)
	return err == nil && matchesRecoveryTarget(target, task.TargetHash, strings.TrimRight(savePath, "/\\")) &&
		canRecheckStoppedTarget(target)
}

// repairTargetSeedingReadback 仅校验或恢复已存在且与完整源种共享目录的目标任务。
func (s *AutomationService) repairTargetSeedingReadback(ctx context.Context, d automationDownloader, task repository.AutomationTask, snapshot automationSnapshot, status publishautomation.SeedingCheck) string {
	var action repository.AutomationTargetRepair
	switch status {
	case publishautomation.SeedingIncomplete:
		if task.TargetRecheckAttempted {
			return ""
		}
		action = repository.AutomationTargetRecheck
	case publishautomation.SeedingInactive:
		if task.TargetResumeAttempted {
			return ""
		}
		action = repository.AutomationTargetResume
	default:
		return ""
	}
	repair, ok := d.(automationTargetSeedingRepair)
	if !ok || s.authorizedTask(task, snapshot) != nil {
		return ""
	}
	savePath := strings.TrimRight(task.SavePath, "/\\")
	if strings.TrimRight(automationTargetSavePath(task, snapshot), "/\\") != savePath {
		return ""
	}
	if savePath == "" || !maintenanceTorrentHashPattern.MatchString(strings.ToLower(task.InfoHash)) {
		return ""
	}
	target, err := d.TorrentStatus(task.TargetHash)
	if err != nil || !matchesRecoveryTarget(target, task.TargetHash, savePath) {
		return ""
	}
	state := strings.ToLower(target.State)
	if action == repository.AutomationTargetRecheck && !canRecheckStoppedTarget(target) {
		return ""
	}
	if action == repository.AutomationTargetResume &&
		(target.Progress != 1 || target.AmountLeft != 0 || (state != "stoppedup" && state != "pausedup") ||
			!targetRecoveryHasTracker(d, task.TargetHash, snapshot.Target.AnnounceHosts)) {
		return ""
	}
	if !verifiedTargetRecoverySource(d, task, savePath) || !verifiedTargetRecoveryPayload(task, snapshot.Target.AnnounceHosts) {
		return ""
	}
	if action == repository.AutomationTargetResume {
		complete, err := d.TorrentFilesComplete(task.TargetHash)
		if err != nil || !complete {
			return ""
		}
	}

	// 在真正发送写请求前保存防重标记。回执不明由后续只读复查处理。
	dispatched := false
	authorize := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.authorizedTask(task, snapshot); err != nil {
			return err
		}
		err := s.repo.BeginTargetSeedingReadbackRepair(task, action, s.now())
		dispatched = err == nil
		return err
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		repair = native.WithEffectGuard(authorize)
	} else if err := authorize(); err != nil {
		return ""
	}
	if action == repository.AutomationTargetRecheck {
		_ = repair.RecheckAutomationTarget(task.TargetHash, savePath)
		if dispatched {
			return "已尝试请求 qB 重新校验，等待结果"
		}
	} else {
		_ = repair.ResumeAutomationTarget(task.TargetHash, savePath)
		if dispatched {
			return "已尝试恢复目标做种，等待结果"
		}
	}
	return ""
}

// matchesRecoveryTarget 只允许操作已存在于预期目录的精确目标哈希。
func matchesRecoveryTarget(target downloaderclient.AutomationTorrentStatus, hash, savePath string) bool {
	return savePath != "" && target.Found && strings.EqualFold(target.Hash, hash) &&
		strings.TrimRight(target.SavePath, "/\\") == savePath
}

// canRecheckStoppedTarget 排除已有下载量、校验中、文件缺失信息未知的目标。
func canRecheckStoppedTarget(target downloaderclient.AutomationTorrentStatus) bool {
	state := strings.ToLower(target.State)
	return target.ProgressKnown && target.Progress == 0 && target.AmountLeft > 0 && target.Downloaded == 0 &&
		(state == "stoppeddl" || state == "pauseddl")
}

// verifiedTargetRecoverySource 确认源种哈希、目录、完整度和所有文件都符合原任务。
func verifiedTargetRecoverySource(d automationDownloader, task repository.AutomationTask, savePath string) bool {
	source, err := d.TorrentStatus(task.InfoHash)
	if err != nil || !source.Found || !strings.EqualFold(source.Hash, task.InfoHash) ||
		strings.TrimRight(source.SavePath, "/\\") != savePath || source.Progress != 1 || source.AmountLeft != 0 {
		return false
	}
	complete, err := d.TorrentFilesComplete(task.InfoHash)
	return err == nil && complete
}

// verifiedTargetRecoveryPayload 离线重新验证两份已保存种子，确保只对同一载荷发起修复。
func verifiedTargetRecoveryPayload(task repository.AutomationTask, hosts []string) bool {
	source, err := os.ReadFile(task.TorrentPath)
	if err != nil {
		return false
	}
	target, err := os.ReadFile(task.TargetTorrentPath)
	if err != nil {
		return false
	}
	sourceMeta, sourceErr := acquirefetch.ParseTorrentMeta(source)
	targetMeta, targetErr := acquirefetch.ParseTorrentMeta(target)
	return sourceErr == nil && targetErr == nil &&
		strings.EqualFold(sourceMeta.InfoHash, task.InfoHash) && strings.EqualFold(targetMeta.InfoHash, task.TargetHash) &&
		acquirefetch.CompareTorrentPayload(source, target) == nil && acquirefetch.ValidateTorrentNetwork(target, hosts...) == nil
}

// targetRecoveryHasTracker 确认现有目标任务持有匹配冻结声明的 Tracker。在线状态由恢复后复查。
func targetRecoveryHasTracker(d automationDownloader, hash string, hosts []string) bool {
	trackers, err := d.Trackers(hash)
	if err != nil {
		return false
	}
	for _, tracker := range trackers {
		u, err := url.Parse(tracker.URL)
		if err == nil && slices.ContainsFunc(hosts, func(host string) bool { return strings.EqualFold(u.Hostname(), host) }) {
			return true
		}
	}
	return false
}
