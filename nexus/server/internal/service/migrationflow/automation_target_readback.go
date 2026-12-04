package migrationflow

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	publishautomation "github.com/pt-nexus/server/internal/service/publish/automation"
)

// processTargetSeedingReadbacks 复查已发布任务，仅在完整证据下修复 qB 中的已有目标。
func (s *AutomationService) processTargetSeedingReadbacks(ctx context.Context) {
	rows, err := s.repo.TargetSeedingReadbacks(s.now())
	if err != nil {
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		token := automationID("lease")
		task, err := s.repo.ClaimTargetSeedingReadback(row.ID, token, s.now())
		if err != nil || task.LeaseToken != token {
			continue
		}
		s.readBackTargetSeeding(ctx, task)
		_ = s.repo.Release(task.ID, token)
	}
}

// readBackTargetSeeding 核实已验证的目标哈希，必要时进入有授权的 qB 修复分支。
func (s *AutomationService) readBackTargetSeeding(ctx context.Context, task repository.AutomationTask) {
	var snapshot automationSnapshot
	hash := strings.ToLower(task.TargetHash)
	if !maintenanceTorrentHashPattern.MatchString(hash) ||
		json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil ||
		snapshot.Target.ID != task.Target || len(snapshot.Target.AnnounceHosts) == 0 ||
		s.authorizeReconciliation(task, snapshot) != nil {
		return
	}
	profile, err := acquireautomation.ProfileFrom(snapshot.Target)
	if err != nil {
		return
	}
	if _, err = acquireautomation.ValidateDetailURL(profile, task.ResultURL); err != nil {
		return
	}
	status := publishautomation.SeedingUnknown
	qbCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	d, err := s.downloader(task.DownloaderID)
	if err == nil {
		if native, ok := d.(downloaderclient.Downloader); ok {
			d = native.WithAutomationTagContext(qbCtx)
		}
		status, _ = publishautomation.CheckSeeding(d, hash, snapshot.Target.AnnounceHosts)
	}
	if ctx.Err() != nil {
		return
	}
	if status == publishautomation.SeedingVerified {
		_ = s.repo.SaveTargetSeedingReadback(task, "目标完整载荷与 tracker 做种已确认", targetReadbackEvidence(task.ResultJSON), s.now())
		return
	}
	reason := targetReadbackReason(status)
	if err == nil && qbCtx.Err() == nil {
		if recovery := s.repairTargetSeedingReadback(qbCtx, d, task, snapshot, status); recovery != "" {
			reason = recovery
		}
	}
	message := repository.AutomationTargetSeedingReadbackPrefix + reason
	if message != task.Message {
		_ = s.repo.SaveTargetSeedingReadback(task, message, "", s.now())
	}
}

// targetReadbackEvidence 保留已保存的发布结果，并追加只读确认的完整做种证据。
func targetReadbackEvidence(raw string) string {
	var evidence map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &evidence) != nil || evidence == nil {
		evidence = make(map[string]json.RawMessage, 2)
	}
	evidence["same_payload"] = json.RawMessage("true")
	evidence["target_tracker_verified"] = json.RawMessage("true")
	result, _ := json.Marshal(evidence)
	return string(result)
}

// targetReadbackReason 返回适合任务页展示的状态，不暴露下载器凭据或站点响应。
func targetReadbackReason(status publishautomation.SeedingCheck) string {
	switch status {
	case publishautomation.SeedingMissing:
		return "qB 中未找到目标哈希"
	case publishautomation.SeedingChecking:
		return "qB 正在校验目标文件"
	case publishautomation.SeedingIncomplete:
		return "qB 目标种子的文件尚未完整"
	case publishautomation.SeedingInactive:
		return "qB 目标种子尚未进入做种状态"
	case publishautomation.SeedingTrackerPending:
		return "目标站 Tracker 尚未确认可用"
	default:
		return "暂时无法从 qB 读取目标种子状态"
	}
}
