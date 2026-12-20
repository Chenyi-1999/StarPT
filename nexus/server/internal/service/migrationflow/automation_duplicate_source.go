package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// processDuplicateSourceCleanups 从源任务出发验证所有冻结目标，qB 写入前先保存唯一尝试。
func (s *AutomationService) processDuplicateSourceCleanups(ctx context.Context) {
	candidates, err := s.repo.DuplicateSourceCandidates(s.now())
	if err != nil {
		return
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil || s.requirePluginEnabled(ctx) != nil {
			return
		}
		_ = s.repo.TouchPoll(candidate.ID, s.now())
		var snapshot automationSnapshot
		if json.Unmarshal([]byte(candidate.Snapshot), &snapshot) != nil || s.validateFrozenContext(ctx, snapshot) != nil {
			continue
		}
		d, err := s.downloader(candidate.DownloaderID)
		if err != nil {
			continue
		}
		if _, ok := d.(automationDuplicateDownloader); !ok {
			continue
		}
		task, err := s.repo.BeginDuplicateSourceCleanup(candidate.ID, automationID("duplicate"), s.now(), allDuplicateDestinations)
		if err != nil {
			continue
		}
		if task.DownloaderID == candidate.DownloaderID && task.Snapshot == candidate.Snapshot {
			s.removeDuplicateSource(task, snapshot, d)
		}
		_ = s.repo.Release(task.ID, task.LeaseToken)
	}
}

// allDuplicateDestinations 只接受冻结站点全集。已建任务优先于扫描时跳过的重复记录。
func allDuplicateDestinations(group repository.AutomationDuplicateSourceGroup) bool {
	owner := group.Owner
	var snapshot automationSnapshot
	var run automationRunSnapshot
	if json.Unmarshal([]byte(owner.Snapshot), &snapshot) != nil || json.Unmarshal([]byte(group.Run.Snapshot), &run) != nil ||
		snapshot.Source.ID != owner.Source || snapshot.Target.ID != owner.Target ||
		run.Route.Source.ID != owner.Source || run.Route.Target.ID == "" {
		return false
	}

	planned := make(map[string]bool)
	execution := make(map[string]bool)
	originalTargets := make(map[string]siteprofile.Profile)
	for _, target := range snapshot.targets() {
		execution[target.ID] = true
	}
	for _, target := range run.Route.targets() {
		originalTargets[target.ID] = target
	}
	for _, route := range []automationSnapshot{snapshot, run.Route} {
		for _, target := range route.targets() {
			planned[target.ID] = false
		}
		for _, id := range route.Settings.TargetIDs() {
			if id != "" {
				planned[id] = false
			}
		}
	}
	for _, target := range snapshot.PublishTargets {
		planned[target.ID] = target.Duplicate && !execution[target.ID] && duplicatePrecheckVerifiesPayload(originalTargets[target.ID])
	}
	if _, invalid := planned[""]; invalid {
		return false
	}
	if _, ownSite := planned[owner.Source]; ownSite {
		return false
	}
	seen := make(map[string]bool, len(group.Targets))
	receipts := make(map[int64]repository.PublishQueueTask, len(group.Receipts))
	for _, receipt := range group.Receipts {
		receipts[receipt.ID] = receipt
	}
	for _, row := range group.Targets {
		if _, expected := planned[row.Target]; !expected || seen[row.Target] || row.QueueID == nil ||
			!duplicateReceiptMatchesTask(row, receipts[*row.QueueID]) {
			return false
		}
		seen[row.Target] = true
		planned[row.Target] = true
	}
	for _, confirmed := range planned {
		if !confirmed {
			return false
		}
	}
	return len(seen) > 0
}

// duplicateReceiptMatchesTask 拒绝来自其他种子、下载器或目标站的查重或上传回执。
func duplicateReceiptMatchesTask(task repository.AutomationTask, receipt repository.PublishQueueTask) bool {
	var route automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &route) != nil || route.Source.ID != task.Source || route.Target.ID != task.Target ||
		receipt.Trigger != "automation" || receipt.Status != repository.PublishQueueStatusExists ||
		receipt.GroupID != task.RunID || receipt.TorrentID != task.SourceID || receipt.DownloaderID != task.DownloaderID ||
		!duplicateSiteMatches(receipt.SourceSite, route.Source) || !duplicateSiteMatches(receipt.TargetSite, route.Target) {
		return false
	}
	if !task.PublishAttempted {
		return receipt.LastResult == "" && task.ResultJSON == "" && duplicatePrecheckVerifiesPayload(route.Target)
	}
	confirmed := false
	for _, raw := range []string{receipt.LastResult, task.ResultJSON} {
		if raw == "" {
			continue
		}
		var result struct {
			Existing           bool  `json:"is_existing_torrent"`
			DuplicateConfirmed *bool `json:"duplicate_confirmed"`
		}
		if json.Unmarshal([]byte(raw), &result) != nil || !result.Existing {
			return false
		}
		if result.DuplicateConfirmed != nil {
			if !*result.DuplicateConfirmed {
				return false
			}
			confirmed = true
		}
	}
	return confirmed
}

func duplicateSiteMatches(identity string, profile siteprofile.Profile) bool {
	return identity != "" && (strings.EqualFold(identity, profile.NativeName()) || strings.EqualFold(identity, profile.NativeCode()))
}

// duplicatePrecheckVerifiesPayload 只接受已经比较完整种子载荷的原生预检。
func duplicatePrecheckVerifiesPayload(profile siteprofile.Profile) bool {
	target := acquireautomation.Profile{BaseURL: profile.BaseURL}
	return target.UsesPublishReceiptForDuplicates()
}

// removeDuplicateSource 仅在当前租约、全组回执及源 Tracker 均通过时提交一次删除，始终保留文件。
func (s *AutomationService) removeDuplicateSource(task repository.AutomationTask, snapshot automationSnapshot, d automationDownloader) {
	trackerRejected := false
	authorize := func() error {
		if err := requireOriginalSourceTrackers(task, snapshot.Source, d); err != nil {
			trackerRejected = true
			return err
		}
		settings, err := s.settings(s.repo)
		if err != nil || !settings.Enabled {
			return repository.ErrAutomationFence
		}
		if err = s.authorizedTask(task, snapshot); err != nil {
			return err
		}
		return s.repo.CheckDuplicateSourceCleanup(task, s.now(), allDuplicateDestinations)
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithAutomationSourceAddedOn(task.SourceQBAddedOn).WithEffectGuard(authorize)
	} else if err := authorize(); err != nil {
		if trackerRejected {
			s.completeDuplicateSourceCleanup(task, "所有目标站已确认重复，qB 源 Tracker 未确认，保留源任务")
		}
		return
	}
	cleaner := d.(automationDuplicateDownloader)
	err := cleaner.HandleAutomationDuplicate(task.InfoHash, task.ID, task.SavePath, "delete", "")
	if err == nil {
		s.completeDuplicateSourceCleanup(task, duplicateCleanupMessage("delete"))
	} else if trackerRejected {
		s.completeDuplicateSourceCleanup(task, "所有目标站已确认重复，qB 源 Tracker 未确认，保留源任务")
	}
}

// requireOriginalSourceTrackers 阻止移除同一 qB 哈希上已经增添其他站点的源任务。
func requireOriginalSourceTrackers(task repository.AutomationTask, source siteprofile.Profile, d automationDownloader) error {
	return verifyAutomationSourceTrackers(task, source, d, false)
}

// verifyAutomationSourceTrackers 对照冻结源站和本地种子元数据读取 qB 的 Tracker。仅整理标签时允许附加目标 Tracker。
func verifyAutomationSourceTrackers(task repository.AutomationTask, source siteprofile.Profile, d automationDownloader, allowAdditional bool) error {
	const maxTorrentBytes = 16 << 20
	refused := errors.New("qB Tracker 与冻结源种不一致或无法核对")
	file, err := os.Open(task.TorrentPath)
	if err != nil {
		return refused
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxTorrentBytes+1))
	if err != nil || len(data) > maxTorrentBytes {
		return refused
	}
	meta, err := acquirefetch.ParseTorrentMeta(data)
	if err != nil || !strings.EqualFold(meta.InfoHash, task.InfoHash) || meta.Size != task.Size {
		return refused
	}
	if acquirefetch.ValidateTorrentNetwork(data, source.AnnounceHosts...) != nil {
		return refused
	}
	urls, err := acquirefetch.TorrentNetworkURLs(data)
	if err != nil || len(urls) == 0 {
		return refused
	}
	if len(source.AnnounceHosts) == 0 {
		origin, err := url.Parse(source.BaseURL)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
			(origin.Port() != "" && origin.Port() != "443") {
			return refused
		}
		for _, raw := range urls {
			tracker, err := url.Parse(raw)
			if err != nil || !strings.EqualFold(tracker.Hostname(), origin.Hostname()) ||
				(tracker.Port() != "" && (tracker.Scheme != "http" || tracker.Port() != "80") &&
					(tracker.Scheme != "https" || tracker.Port() != "443")) {
				return refused
			}
		}
	}
	return matchAutomationSourceTrackers(task, d, urls, allowAdditional)
}

// matchAutomationSourceTrackers 将实时 Tracker 与已验证的原种地址逐个比对，避免删除其他站的做种任务。
func matchAutomationSourceTrackers(task repository.AutomationTask, d automationDownloader, urls []string, allowAdditional bool) error {
	refused := errors.New("qB Tracker 与冻结源种不一致或无法核对")
	trackers, err := d.Trackers(task.InfoHash)
	if err != nil {
		return refused
	}
	matched := 0
	for _, tracker := range trackers {
		switch tracker.URL {
		case "** [DHT] **", "** [PeX] **", "** [LSD] **":
			if tracker.Status != 0 {
				return refused
			}
			continue
		}
		if !slices.Contains(urls, tracker.URL) {
			if allowAdditional {
				continue
			}
			return refused
		}
		matched++
	}
	if matched == 0 {
		return refused
	}
	return nil
}

// verifyDuplicateSourceCleanup 在进程中断或 qB 回执待核对时只检查移除结果，不重提删除。
func (s *AutomationService) verifyDuplicateSourceCleanup(task repository.AutomationTask) {
	if !task.DuplicateCleanupAttempted {
		return
	}
	d, err := s.downloader(task.DownloaderID)
	if err != nil {
		return
	}
	if native, ok := d.(downloaderclient.Downloader); ok {
		d = native.WithAutomationSourceAddedOn(task.SourceQBAddedOn)
	}
	cleaner, ok := d.(automationDuplicateDownloader)
	if !ok {
		return
	}
	done, err := cleaner.AutomationDuplicateCleanupComplete(task.InfoHash, task.ID, "delete", "")
	if err == nil && done {
		s.completeDuplicateSourceCleanup(task, duplicateCleanupMessage("delete"))
	}
}

// completeDuplicateSourceCleanup 保留站点重复回执，只更新源任务的清理结果。
func (s *AutomationService) completeDuplicateSourceCleanup(task repository.AutomationTask, message string) {
	_ = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{
		"state": repository.AutomationStateAlreadyExists, "message": message,
	}, s.now())
}
