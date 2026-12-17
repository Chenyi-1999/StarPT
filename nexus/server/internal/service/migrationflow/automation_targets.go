package migrationflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
)

// forTarget 获取接入现有单站流程的冻结路由，保留全局规则，仅切换当前目标。
func (snapshot automationSnapshot) forTarget(target siteprofile.Profile) automationSnapshot {
	snapshot.Settings.TargetSite = target.ID
	snapshot.Settings.TargetSites = nil
	snapshot.Target = target
	snapshot.OtherTargets = nil
	snapshot.DeferredTargets = nil
	snapshot.PublishTargets = nil
	return snapshot
}

func (snapshot automationSnapshot) targets() []siteprofile.Profile {
	return append([]siteprofile.Profile{snapshot.Target}, snapshot.OtherTargets...)
}

// resolveAutomationTargets 一次验证所选站点的角色、发布映射和原生身份，冻结后供扫描使用。
func (s *AutomationService) resolveAutomationTargets(ctx context.Context, settings policy.Settings) (automationSnapshot, error) {
	snapshot := automationSnapshot{Settings: settings}
	seenSites := map[string]bool{}
	seenOrigins := map[string]bool{}
	targetIDs := settings.TargetIDs()
	for i, id := range targetIDs {
		source, target, err := s.resolveContext(ctx, snapshot.forTarget(siteprofile.Profile{ID: id}).Settings)
		if err != nil {
			return automationSnapshot{}, fmt.Errorf("目标站 %s：%w", id, err)
		}
		code := strings.ToLower(target.NativeCode())
		origin := strings.ToLower(target.BaseURL)
		if len(targetIDs) > 1 && (code == strings.ToLower(source.NativeCode()) ||
			origin == strings.ToLower(source.BaseURL) || seenSites[code] || seenOrigins[origin]) {
			return automationSnapshot{}, errors.New("目标站与源站或另一目标站使用同一原生站点")
		}
		seenSites[code], seenOrigins[origin] = true, true
		if i == 0 {
			snapshot.Source, snapshot.Target = *source, *target
		} else {
			snapshot.OtherTargets = append(snapshot.OtherTargets, *target)
		}
	}
	if snapshot.Target.ID == "" {
		return automationSnapshot{}, errors.New("请选择目标站")
	}
	return snapshot, nil
}

func (snapshot automationSnapshot) requireTargetTrackers() error {
	for _, target := range snapshot.targets() {
		if len(target.AnnounceHosts) == 0 {
			return fmt.Errorf("目标站 %s 没有可信 tracker 域名，请先更新站点声明 announce_hosts", target.ID)
		}
	}
	return nil
}

// targetDigest 将目标站顺序和声明摘要一起绑定到网页预览，单站沿用原格式。
func (snapshot automationSnapshot) targetDigest() string {
	if len(snapshot.OtherTargets) == 0 {
		return snapshot.Target.Digest
	}
	var values [][2]string
	for _, target := range snapshot.targets() {
		values = append(values, [2]string{target.ID, target.Digest})
	}
	raw, _ := json.Marshal(values)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *AutomationService) validateFrozenTargets(ctx context.Context, snapshot automationSnapshot) error {
	for _, target := range snapshot.targets() {
		if err := s.validateFrozenContext(ctx, snapshot.forTarget(target)); err != nil {
			return err
		}
	}
	return nil
}

type automationTargetScan struct {
	Site        string
	Rows        []policy.Candidate
	Err         error
	ExcludedIDs map[string]bool
}

// scanAutomationTargets 各目标复用同一选中集合，并独立核对各站的候选和排除记录。
func (s *AutomationService) scanAutomationTargets(ctx context.Context, snapshot automationSnapshot, task taskObservation, excludedIDs map[string]map[string]bool, selectedIDs ...string) ([]policy.Candidate, error) {
	selected := make(map[string]bool, len(selectedIDs))
	for _, id := range selectedIDs {
		selected[id] = true
	}
	if len(snapshot.OtherTargets) == 0 {
		rows, _, err := s.scan(ctx, snapshot.Settings, task, acquireautomation.ScanOptions{SelectedIDs: selected, ExcludedIDs: excludedIDs[snapshot.Target.ID]})
		return rows, err
	}
	results := make([]automationTargetScan, 0, len(snapshot.OtherTargets)+1)
	var firstErr error
	success := false
	for _, target := range snapshot.targets() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		local := snapshot.forTarget(target)
		rows, resolved, err := s.scan(ctx, local.Settings, task, acquireautomation.ScanOptions{SelectedIDs: selected, ExcludedIDs: excludedIDs[target.ID]})
		if err == nil && (resolved.Source.Digest != local.Source.Digest || resolved.Target.Digest != local.Target.Digest) {
			return nil, errors.New("站点声明已改变，请重新预览")
		}
		results = append(results, automationTargetScan{Site: target.ID, Rows: rows, Err: err, ExcludedIDs: excludedIDs[target.ID]})
		success = success || err == nil
		if firstErr == nil && err != nil {
			firstErr = fmt.Errorf("目标站 %s：%w", target.ID, err)
		}
	}
	if !success {
		return nil, firstErr
	}
	if err := s.validateFrozenTargets(ctx, snapshot); err != nil {
		return nil, err
	}
	return combineAutomationTargetScans(results, snapshot.Settings), nil
}

// combineAutomationTargetScans 按源种标识合并预览。已知信息哈希或体积不一致时整条拒绝。
func combineAutomationTargetScans(scans []automationTargetScan, settings policy.Settings) []policy.Candidate {
	type candidateGroup struct {
		row       policy.Candidate
		checks    map[string]policy.TargetCheck
		knownHash string
		knownSize int64
		conflict  bool
	}
	groups := map[string]*candidateGroup{}
	var order []string
	for _, scan := range scans {
		if scan.Err != nil {
			continue
		}
		for _, row := range scan.Rows {
			group, exists := groups[row.ID]
			if !exists {
				group = &candidateGroup{row: row, checks: make(map[string]policy.TargetCheck)}
				groups[row.ID] = group
				order = append(order, row.ID)
			}
			if row.InfoHash != "" {
				if group.knownHash != "" && !strings.EqualFold(group.knownHash, row.InfoHash) {
					group.conflict = true
				}
				group.knownHash = row.InfoHash
			}
			if row.Size > 0 {
				if group.knownSize > 0 && group.knownSize != row.Size {
					group.conflict = true
				}
				group.knownSize = row.Size
			}
			pending := len(row.Reasons) == 1 && (row.Reasons[0] == "目标查重未知" || row.Reasons[0] == "详情或查重读取失败")
			group.checks[scan.Site] = policy.TargetCheck{Site: scan.Site, Eligible: row.Eligible, Reasons: row.Reasons, Pending: pending, Duplicate: row.DuplicateKnown && row.Duplicate}
			if row.Eligible && !group.row.Eligible {
				group.row = row
			}
		}
	}
	rows := make([]policy.Candidate, 0, len(order))
	for _, id := range order {
		group := groups[id]
		row := group.row
		if group.conflict {
			row.Eligible = false
			row.Reasons = []string{"同一源种在各次检查中返回的哈希或体积不一致"}
		}
		for _, scan := range scans {
			check, found := group.checks[scan.Site]
			switch {
			case group.conflict:
				check = policy.TargetCheck{Site: scan.Site, Reasons: row.Reasons}
			case scan.ExcludedIDs[id]:
				check = policy.TargetCheck{Site: scan.Site, Reasons: []string{"本月已有任务记录或源种已处理"}}
			case scan.Err != nil:
				check = policy.TargetCheck{Site: scan.Site, Reasons: []string{"目标站检查失败"}, Pending: true}
			case !found:
				check = policy.TargetCheck{Site: scan.Site, Reasons: []string{"本次扫描未能确认源种"}, Pending: true}
			}
			row.Targets = append(row.Targets, check)
		}
		rows = append(rows, row)
	}
	policy.Rank(rows, settings)
	return rows
}

// forCandidate 选首个通过的站作为唯一下载任务的目标，保留未知目标供独立复核。
func (snapshot automationSnapshot) forCandidate(candidate policy.Candidate) (automationSnapshot, bool) {
	if len(snapshot.OtherTargets) == 0 {
		if candidate.Eligible {
			snapshot.PublishTargets = []automationFrozenPublishTarget{{ID: snapshot.Target.ID, Name: snapshot.Target.Name}}
		}
		return snapshot, candidate.Eligible
	}
	checks := make(map[string]policy.TargetCheck, len(candidate.Targets))
	for _, check := range candidate.Targets {
		checks[check.Site] = check
	}
	var accepted, deferred []siteprofile.Profile
	for _, target := range snapshot.targets() {
		check := checks[target.ID]
		if check.Eligible {
			accepted = append(accepted, target)
		} else if check.Pending {
			deferred = append(deferred, target)
		}
	}
	if len(accepted) == 0 || !candidate.Eligible {
		return automationSnapshot{}, false
	}
	local := snapshot.forTarget(accepted[0])
	local.OtherTargets = append(accepted[1:], deferred...)
	for _, target := range snapshot.targets() {
		local.PublishTargets = append(local.PublishTargets, automationFrozenPublishTarget{
			ID: target.ID, Name: target.Name, Duplicate: automationScanConfirmedDuplicate(checks[target.ID]),
		})
	}
	for _, target := range deferred {
		local.DeferredTargets = append(local.DeferredTargets, target.ID)
	}
	return local, true
}
