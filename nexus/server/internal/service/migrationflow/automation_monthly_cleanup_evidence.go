package migrationflow

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// monthlyGroupEligibility 取最后一次完成或发布所在上海月份。未到期和有风险的组只记原因。
func monthlyGroupEligibility(group []repository.AutomationTask, p repository.AutomationMonthlyPolicy, now time.Time) (string, string) {
	month := group[0].Month
	for _, t := range group {
		month = max(month, t.Month, t.PublishMonth)
		if t.PublishConfirmedAt > 0 {
			month = max(month, policy.Month(time.UnixMilli(t.PublishConfirmedAt)))
		}
		if t.PublishConfirmedAt == 0 && t.UpdatedAt > 0 && (t.DownloadAttempted || t.SourceComplete) {
			month = max(month, policy.Month(time.Unix(monthlyEvidenceSeconds(t.UpdatedAt), 0)))
		}
	}
	if month < p.StartMonth || month >= policy.Month(now) {
		return month, "本组尚未到达清理月份"
	}
	for _, t := range group {
		if slices.Contains(p.ProtectedSites, t.Source) || slices.Contains(p.ProtectedSites, t.Target) {
			return month, "组内站点在额外保种名单中"
		}
		if t.MonthlyCleanup != "" || t.LeaseUntil > now.UnixMilli() {
			return month, "任务正在处理，稍后复查"
		}
		switch t.State {
		case "needs_review", repository.AutomationStateWaitingTarget, repository.AutomationStateMediaReview:
			return month, "同组存在待核对任务"
		case "succeeded":
			if !t.PublishAttempted || t.QueueID == nil || t.PublishConfirmedAt <= 0 || t.TargetHash == "" || t.ResultURL == "" {
				return month, "缺少明确发布回执或目标做种凭证"
			}
			if now.Unix()-t.PublishConfirmedAt/1000 < int64(p.MinSeedDays)*86400 {
				return month, "距离目标发布尚未达到最低保种天数"
			}
		case "failed", "cancelled", repository.AutomationStateSkippedMedia, repository.AutomationStateAlreadyExists:
			if t.TargetHash != "" || t.PublishConfirmedAt != 0 || t.ResultURL != "" || (t.PublishAttempted && t.State != "already_exists" && t.Message != "人工确认未发布，保留原下载，不再提交") {
				return month, "存在尚未核实的目标发布或做种记录"
			}
		default:
			return month, "同组仍在下载、处理或发布"
		}
	}
	return month, ""
}

// monthlyEvidenceSeconds 兼容早期按秒登记的任务更新时间。
func monthlyEvidenceSeconds(ts int64) int64 {
	if ts > 100000000000 {
		return ts / 1000
	}
	return ts
}

// monthlyCleanupItems 依据原种子文件和冻结站点逐一核实归属。同一哈希的多个站点合并为一次检查。
func monthlyCleanupItems(group []repository.AutomationTask) ([]downloaderclient.MonthlyCleanupTorrent, error) {
	owner := group[0]
	var snapshot automationSnapshot
	if !owner.DownloadAttempted || owner.SourceQBAddedOn <= 0 || owner.SourceTaskID != "" || owner.DownloaderID == "" ||
		json.Unmarshal([]byte(owner.Snapshot), &snapshot) != nil || snapshot.Source.ID != owner.Source {
		return nil, errors.New("缺少原下载器的源种添加凭证")
	}
	source, urls, err := monthlyTorrentEvidence(owner.TorrentPath, owner.InfoHash, owner.Size, snapshot.Source)
	if err != nil {
		return nil, errors.New("源种文件、哈希或 Tracker 未通过核验")
	}
	files, err := acquirefetch.AutomationTorrentFiles(source)
	if err != nil {
		return nil, errors.New("源种文件清单无效")
	}
	items := []downloaderclient.MonthlyCleanupTorrent{{Files: files, Hash: strings.ToLower(owner.InfoHash), SavePath: owner.SavePath, TaskID: owner.ID, AddedOn: owner.SourceQBAddedOn, TrackerURLs: urls}}
	for _, t := range group {
		if t.State != "succeeded" {
			continue
		}
		var route automationSnapshot
		if json.Unmarshal([]byte(t.Snapshot), &route) != nil || route.Target.ID != t.Target || len(route.Target.AnnounceHosts) == 0 {
			return nil, errors.New("目标站冻结配置不完整")
		}
		target, urls, err := monthlyTorrentEvidence(t.TargetTorrentPath, t.TargetHash, t.Size, route.Target)
		if err != nil || acquirefetch.CompareTorrentPayload(source, target) != nil {
			return nil, errors.New("目标种文件、载荷或 Tracker 未通过核验")
		}
		targetFiles, err := acquirefetch.AutomationTorrentFiles(target)
		if err != nil || !maps.Equal(files, targetFiles) {
			return nil, errors.New("目标种原始文件列表与源种不一致")
		}
		item := downloaderclient.MonthlyCleanupTorrent{Files: targetFiles, Hash: strings.ToLower(t.TargetHash), SavePath: automationTargetSavePath(t, route), TrackerURLs: urls, AddedOn: t.TargetQBAddedOn}
		existing := slices.IndexFunc(items, func(i downloaderclient.MonthlyCleanupTorrent) bool { return i.Hash == item.Hash })
		if existing >= 0 {
			if !sameAutomationSavePath(item.SavePath, items[existing].SavePath) || (item.AddedOn != 0 && items[existing].AddedOn != item.AddedOn) {
				return nil, errors.New("相同哈希对应不同下载器实例或保存目录")
			}
			items[existing].TrackerURLs = append(items[existing].TrackerURLs, urls...)
			continue
		}
		if item.AddedOn == 0 {
			// 仅旧版未记录下载器身份的组可用发布至做种确认窗口，不为新版缺失回执的任务降级。
			if owner.QBIdentity != "" || t.PublishConfirmedAt <= 0 || t.QueueID == nil || !t.PublishAttempted || t.ResultURL == "" {
				return nil, errors.New("缺少目标种归属凭证")
			}
			item.LegacyAfter = t.PublishConfirmedAt / 1000
			item.LegacyBefore = min(monthlyEvidenceSeconds(t.UpdatedAt), item.LegacyAfter+3600)
			if item.LegacyBefore < item.LegacyAfter || owner.SourceQBAddedOn > item.LegacyAfter {
				return nil, errors.New("旧任务添加时间窗口无效")
			}
		}
		items = append(items, item)
	}
	return items, nil
}

// monthlyTorrentEvidence 只读原任务保存的私有种子，校验体积、哈希和站点地址，不向站点发请求。
func monthlyTorrentEvidence(file, hash string, size int64, site siteprofile.Profile) ([]byte, []string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if err != nil || len(data) > 16<<20 {
		return nil, nil, repository.ErrAutomationDeleteUnsafe
	}
	meta, err := acquirefetch.ParseTorrentMeta(data)
	if err != nil || !strings.EqualFold(meta.InfoHash, hash) || meta.Size != size || size <= 0 {
		return nil, nil, repository.ErrAutomationDeleteUnsafe
	}
	hosts := site.AnnounceHosts
	if len(hosts) == 0 {
		origin, err := url.Parse(site.BaseURL)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil {
			return nil, nil, repository.ErrAutomationDeleteUnsafe
		}
		hosts = []string{origin.Hostname()}
	}
	if err := acquirefetch.ValidateTorrentNetwork(data, hosts...); err != nil {
		return nil, nil, err
	}
	trackers, err := acquirefetch.TorrentNetworkURLs(data)
	return data, trackers, err
}
