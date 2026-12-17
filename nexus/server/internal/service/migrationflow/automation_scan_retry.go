package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// monthlyQuotaState 成功数达到上限才完成，尚无空位时等原任务结算。
func monthlyQuotaState(q repository.AutomationQuota, limit int) (string, string) {
	if q.Published >= int64(limit) {
		return "completed", "本月发布数已达到上限"
	}
	if q.Published+q.Pending >= int64(limit) {
		return repository.AutomationRunWaitingQuota, "剩余名额已被待处理任务占用，释放后自动续扫"
	}
	return "", ""
}

// processMonthlyScanRetry 重领原月度运行，只为同一源站、目标站和下载器使用最新规则。
func (s *AutomationService) processMonthlyScanRetry(ctx context.Context) {
	now := s.now()
	raw, err := s.repo.WithContext(ctx).Settings()
	if err != nil || raw == "" {
		return
	}
	current, err := policy.DecodeSettings(raw)
	if err != nil || !policy.Due(now, current) {
		return
	}
	legacy := acquireautomation.ReadTransportFailureMessage
	repo := s.repo.WithContext(ctx)
	run, err := repo.MonthlyScanForRetry(now, legacy)
	if err != nil || run == nil {
		return
	}
	quota, err := repo.Quota(run.Month)
	if err != nil {
		return
	}
	state, message := monthlyQuotaState(quota, current.MonthlyLimit)
	// 扫描中断或停用后重排的记录可能已预留半批，须先经 scanRun 交接。
	if state != "" && (run.Status == repository.AutomationRunWaitingQuota || run.Status == "completed") {
		if state != run.Status || message != run.Message {
			if err := repo.SetMonthlyQuotaState(*run, state, message, raw, now); err != nil {
				logx.Warnf("自动转种", "更新月度计划名额状态失败 month=%s", run.Month)
			}
		}
		return
	}
	// 查询只包含旧版明确因名额占满而停止的当月记录，释放早于首轮轮询时也能恢复。
	var previous automationRunSnapshot
	if json.Unmarshal([]byte(run.Snapshot), &previous) != nil || len(previous.SelectedIDs) > 0 {
		return
	}
	settings := previous.Route.Settings
	if settings.SourceSite != current.SourceSite || !slices.Equal(settings.TargetIDs(), current.TargetIDs()) ||
		settings.DownloaderID == "" || settings.DownloaderID != current.DownloaderID ||
		s.validateFrozenTargets(ctx, previous.Route) != nil {
		return
	}
	if _, err := s.downloader(current.DownloaderID); err != nil {
		return
	}
	// 保留已验证站点及来源，重新解析本次扫描的目录和分类，只影响新建的任务。
	previous.Route.Settings = current
	previous.SourcePathResolved = false
	snapshot, err := json.Marshal(previous)
	if err != nil || previous.Route.requireTargetTrackers() != nil {
		return
	}
	claimed, err := repo.ClaimMonthlyScanRetry(*run, automationID("scan"), string(snapshot), raw, legacy, s.now())
	if err == nil {
		s.scanRun(ctx, claimed, raw)
	}
}

// deferMonthlyScanOnReadFailure 持久记录短暂只读错误，并逐步延迟到最多一小时。
func (s *AutomationService) deferMonthlyScanOnReadFailure(run repository.AutomationRun, scanErr error) bool {
	var temporary *acquireautomation.TemporaryReadError
	if !run.Execute || !run.Scheduled || run.Explicit ||
		(!errors.As(scanErr, &temporary) && !errors.Is(scanErr, context.DeadlineExceeded)) {
		return false
	}
	now := s.now()
	count := run.ScanRetryCount + 1
	delay := min(time.Hour, (2*time.Minute)<<min(count-1, 5))
	next := now.Add(delay)
	if run.Month != policy.Month(now) || run.Month != policy.Month(next) {
		return false
	}
	if err := s.repo.DeferMonthlyScanRetry(run, scanErr.Error()+"，等待自动重试", count, now, next); err != nil {
		return false
	}
	logx.Warnf("自动转种", "月度候选扫描读取失败，已安排重试 run_id=%s month=%s count=%d next=%s reason=%s",
		run.ID, run.Month, count, next.Format(time.RFC3339), scanErr)
	return true
}
