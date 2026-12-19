package migrationflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// MonthlyCleanupUpdate 只接受管理页的清理开关和限制。开始月份由服务端指定。
type MonthlyCleanupUpdate struct {
	Enabled        *bool    `json:"enabled"`
	MinSeedDays    int      `json:"min_seed_days"`
	UpdatedAt      *int64   `json:"updated_at"`
	ProtectedSites []string `json:"protected_sites"`
	Confirmed      bool     `json:"confirmed"`
}

// MonthlyCleanup 只读设置和每个源组最近处理结果。查询不执行清理。
func (s *AutomationService) MonthlyCleanup(ctx context.Context) (map[string]any, int) {
	r := s.repo.WithContext(ctx)
	p, err := r.MonthlyPolicy()
	if err != nil {
		return automationError(errors.New("月度清理设置读取失败"), 500)
	}
	rows, err := r.MonthlyRecords()
	if err != nil {
		return automationError(errors.New("月度清理记录读取失败"), 500)
	}
	return map[string]any{"success": true, "settings": p, "rows": rows}, 200
}

// UpdateMonthlyCleanup 校验明确确认和版本号。重新开启只从当前上海月份开始，保护关闭期间的历史资源。
func (s *AutomationService) UpdateMonthlyCleanup(ctx context.Context, b MonthlyCleanupUpdate) (map[string]any, int) {
	if b.Enabled == nil || b.UpdatedAt == nil || b.MinSeedDays < 1 || b.MinSeedDays > 3650 || b.ProtectedSites == nil || len(b.ProtectedSites) > 500 || repository.MachineTransaction(ctx) != nil {
		return automationError(errors.New("清理设置无效"), 400)
	}
	for _, id := range b.ProtectedSites {
		if id == "" || len(id) > 100 || strings.TrimSpace(id) != id || strings.ContainsAny(id, "\r\n\x00") {
			return automationError(errors.New("保留站点无效"), 400)
		}
	}
	r := s.repo.WithContext(ctx)
	p, err := r.MonthlyPolicy()
	if err != nil {
		return automationError(errors.New("月度清理设置读取失败"), 500)
	}
	conflict := errors.New("设置已改变，请刷新后重试")
	if p.UpdatedAt != *b.UpdatedAt {
		return automationError(conflict, 409)
	}
	loosen := !p.Enabled || b.MinSeedDays < p.MinSeedDays || slices.ContainsFunc(p.ProtectedSites, func(id string) bool { return !slices.Contains(b.ProtectedSites, id) })
	if *b.Enabled && loosen && !b.Confirmed {
		return automationError(errors.New("开启或放宽自动清理前必须明确确认删除范围"), 400)
	}
	now := s.now()
	if *b.Enabled && !p.Enabled {
		p.StartMonth = policy.Month(now)
	}
	p.Enabled, p.MinSeedDays, p.ProtectedSites = *b.Enabled, b.MinSeedDays, b.ProtectedSites
	p.UpdatedAt = max(p.UpdatedAt+1, now.UnixMilli())
	if err := r.SaveMonthlyPolicy(p, *b.UpdatedAt); err != nil {
		if errors.Is(err, repository.ErrAutomationFence) {
			return automationError(conflict, 409)
		}
		return automationError(errors.New("保存月度清理设置失败"), 500)
	}
	return s.MonthlyCleanup(ctx)
}

type automationMonthlyDownloader interface {
	AutomationDeletionIdentity() string
	DeleteAutomationMonthGroup(context.Context, []downloaderclient.MonthlyCleanupTorrent, int64, func([]string) error) error
	AutomationMonthGroupRemoved(context.Context, []string) (bool, error)
}

// runMonthlyCleanup 独立低频检查，每次只处理一小批。不会阻塞转种、做种核对或下载轮询。
func (s *AutomationService) runMonthlyCleanup() {
	timer := time.NewTicker(5 * time.Minute)
	defer timer.Stop()
	for range timer.C {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		s.monthlyCleanupTick(ctx)
		cancel()
	}
}

// monthlyCleanupTick 仅处理已结束月份。跳过组次日复查，未收到删除回执的组不自动重试。
func (s *AutomationService) monthlyCleanupTick(ctx context.Context) {
	r := s.repo.WithContext(ctx)
	p, err := r.MonthlyPolicy()
	if err != nil || !p.Enabled || p.MinSeedDays < 1 || p.StartMonth == "" {
		return
	}
	if enabled, err := r.PluginEnabled(); err != nil || !enabled {
		return
	}
	ids, err := r.MonthlyCandidates(p, s.now())
	if err != nil {
		logx.Warnf("自动转种清理", "读取月度任务失败")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		sub, cancel := context.WithTimeout(ctx, 65*time.Second)
		s.cleanupMonthlySource(sub, p, id)
		cancel()
	}
}

// cleanupMonthlySource 将 qB 删除和回读拆开。授权以后即使请求中断也只允许核对结果。
func (s *AutomationService) cleanupMonthlySource(ctx context.Context, p repository.AutomationMonthlyPolicy, id string) {
	r := s.repo.WithContext(ctx)
	group, err := r.MonthlyGroup(id)
	if err != nil || len(group) == 0 {
		return
	}
	owner := group[0]
	if owner.MonthlyCleanup == repository.MonthlyChecking {
		receipt, err := r.MonthlyReceipt(id)
		if err != nil {
			return
		}
		if r.TouchMonthlyReadback(id, s.now()) == nil {
			s.readMonthlyRemoval(ctx, group, receipt.DownloaderKey)
		}
		return
	}
	if owner.MonthlyCleanup != "" {
		return
	}
	month, reason := monthlyGroupEligibility(group, p, s.now())
	skip := func(message string) {
		logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.repo.WithContext(logCtx).SkipMonthlyGroup(owner, month, message, s.now()); err != nil {
			logx.Warnf("自动转种清理", "无法记录本次跳过原因")
		}
	}
	if reason != "" {
		skip(reason)
		return
	}
	items, err := monthlyCleanupItems(group)
	if err != nil {
		skip(err.Error())
		return
	}
	client, err := s.downloader(owner.DownloaderID)
	d, ok := client.(automationMonthlyDownloader)
	if err != nil || !ok {
		skip("无法核对原下载器")
		return
	}
	key := d.AutomationDeletionIdentity()
	if key == "" || (owner.QBIdentity != "" && key != owner.QBIdentity) {
		skip("原下载器身份未登记或已改变")
		return
	}
	if s.cfg != nil {
		root := s.cfg.Get()
		items[0].LocalPath = func(remote string) string {
			return downloaderclient.TranslateDownloaderPath(root, owner.DownloaderID, remote)
		}
	}
	authorized := false
	err = d.DeleteAutomationMonthGroup(ctx, items, int64(p.MinSeedDays)*86400, func(paths []string) error {
		current, err := s.downloader(owner.DownloaderID)
		live, ok := current.(automationMonthlyDownloader)
		if err != nil || !ok || live.AutomationDeletionIdentity() != key {
			return repository.ErrAutomationFence
		}
		if s.cfg != nil {
			config := s.cfg.Get()
			if !downloaderclient.MonthlyCleanupSingleDownloader(config, owner.DownloaderID) {
				return &downloaderclient.MonthlyCleanupSkip{Reason: "多个下载器无法核实跨挂载文件是否独占"}
			}
			if !monthlyStorageSafe(config, owner.DownloaderID, items) {
				return &downloaderclient.MonthlyCleanupSkip{Reason: "本地文件无法核实、存在链接或大小已改变"}
			}
		}
		if err := r.BeginMonthlyGroup(p, group, month, key, paths, s.now()); err != nil {
			return err
		}
		authorized = true
		return nil
	})
	if !authorized {
		if errors.Is(err, repository.ErrAutomationDeleteUnsafe) {
			skip("其他下载器或转种任务可能共用数据")
			return
		}
		var skipped *downloaderclient.MonthlyCleanupSkip
		if errors.As(err, &skipped) {
			skip(skipped.Reason)
			return
		}
		skip("核对未通过，授权、任务或下载器状态可能已改变")
		return
	}
	if err != nil {
		logx.Warnf("自动转种清理", "月度清理回执不明确，已停止重复提交")
		return
	}
	ack, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err = s.repo.WithContext(ack).ConfirmMonthlyGroup(id, key, len(group), false, s.now()); err != nil {
		logx.Warnf("自动转种清理", "未能保存清理回执，需核对下载器")
		return
	}
	s.readMonthlyRemoval(ctx, group, key)
}

// readMonthlyRemoval 核对全部源和目标哈希，任何成员仍在或下载器已变化时保留原台账。
func (s *AutomationService) readMonthlyRemoval(ctx context.Context, group []repository.AutomationTask, key string) {
	owner := group[0]
	client, err := s.downloader(owner.DownloaderID)
	d, ok := client.(automationMonthlyDownloader)
	if err != nil || !ok || key == "" || d.AutomationDeletionIdentity() != key {
		return
	}
	hashes := []string{strings.ToLower(owner.InfoHash)}
	for _, t := range group {
		if h := strings.ToLower(t.TargetHash); h != "" && !slices.Contains(hashes, h) {
			hashes = append(hashes, h)
		}
	}
	if removed, err := d.AutomationMonthGroupRemoved(ctx, hashes); err == nil && removed {
		if err := s.repo.WithContext(ctx).ConfirmMonthlyGroup(owner.ID, key, len(group), true, s.now()); err != nil {
			logx.Warnf("自动转种清理", "整组清理已回读，等待完成归档")
		}
	}
}
