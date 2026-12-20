package migrationflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	acquireautomation "github.com/pt-nexus/server/internal/service/acquire/automation"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"github.com/pt-nexus/server/internal/service/processing/siteprofile"
	publishmapping "github.com/pt-nexus/server/internal/service/publish/mapping"
)

// AutomationService 编排可选自动下载和原生转种；设置、任务和发布证据均持久化。
// 不变量：预览不改变执行状态；配额原子预留；上传仅一次；关闭执行不改变用户已有种子。
type AutomationService struct {
	repo              *repository.AutomationRepository
	cfg               *config.Manager
	migrate           *MigrateService
	profiles          *SiteProfileService
	scanner           *acquireautomation.Scanner
	now               func() time.Time
	downloaderHook    func(string) (automationDownloader, error)
	deleteStorageHook func(string, string) downloaderclient.TjuptCleanupStorage
	mu                sync.Mutex
	scanMu            sync.Mutex
	start             sync.Once
	previewMu         sync.Mutex
	previewJob        *automationPreviewJob
}
type automationSnapshot struct {
	Settings        policy.Settings                 `json:"settings"`
	Source          siteprofile.Profile             `json:"source"`
	Target          siteprofile.Profile             `json:"target"`
	OtherTargets    []siteprofile.Profile           `json:"other_targets,omitempty"`
	DeferredTargets []string                        `json:"deferred_targets,omitempty"`
	PublishTargets  []automationFrozenPublishTarget `json:"publish_targets,omitempty"`
}

// NewAutomationService 创建模块并恢复不确定上传，失败时不启用调度。
func NewAutomationService(store *repository.Store, cfg *config.Manager, migrate *MigrateService, profiles *SiteProfileService) (*AutomationService, error) {
	repo, err := repository.NewAutomationRepository(store)
	if err != nil {
		return nil, err
	}
	s := &AutomationService{repo: repo, cfg: cfg, migrate: migrate, profiles: profiles, scanner: acquireautomation.NewScanner(), now: time.Now}
	if err = repo.RecoverPublishing(s.now()); err != nil {
		return nil, err
	}
	if migrate != nil {
		migrate.automation = s
	}
	return s, nil
}

func automationID(prefix string) string {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(data)
}
func automationError(err error, status int) (map[string]any, int) {
	return map[string]any{"success": false, "message": err.Error()}, status
}
func automationMap(value any) map[string]any {
	raw, _ := json.Marshal(value)
	result := map[string]any{}
	_ = json.Unmarshal(raw, &result)
	return result
}
func (s *AutomationService) settings(repo *repository.AutomationRepository) (policy.Settings, error) {
	raw, err := repo.Settings()
	if err != nil {
		return policy.Defaults(), err
	}
	v, err := policy.DecodeSettings(raw)
	if raw == "" && s.cfg != nil {
		root := s.cfg.Get()
		if cross, ok := root["cross_seed"].(map[string]any); ok {
			v.DownloaderID = processString(cross["default_downloader"])
			v.SavePath = processString(cross["save_path"])
		}
	}
	return v, err
}

// GetSettings 返回公开设置与本月保守预留用量，不返回站点凭据。
func (s *AutomationService) GetSettings() map[string]any {
	return s.GetSettingsContext(context.Background())
}

// GetSettingsContext 在机器事务中读取同一版本设置和配额。
func (s *AutomationService) GetSettingsContext(ctx context.Context) map[string]any {
	repo := s.repo.WithContext(ctx)
	v, err := s.settings(repo)
	if err != nil {
		return map[string]any{"success": false, "message": "自动化配置读取失败"}
	}
	quota, err := repo.Quota(policy.Month(s.now()))
	if err != nil {
		return map[string]any{"success": false, "message": "自动化配额读取失败"}
	}
	return map[string]any{"success": true, "settings": v, "quota": quota}
}

// UpdateSettings 为浏览器入口保存白名单设置。
func (s *AutomationService) UpdateSettings(body map[string]any) (map[string]any, int) {
	return s.UpdateSettingsContext(context.Background(), body)
}

// UpdateSettingsContext 将机器 API 的幂等记录与设置保存纳入同一事务。
func (s *AutomationService) UpdateSettingsContext(ctx context.Context, body map[string]any) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	current, err := s.settings(repo)
	if err != nil {
		return automationError(errors.New("自动化配置读取失败"), 500)
	}
	next, err := policy.MergeSettings(current, body)
	if err != nil {
		return automationError(err, 400)
	}
	if next.Enabled {
		route, resolveErr := s.resolveAutomationTargets(ctx, next)
		if resolveErr != nil {
			return automationError(resolveErr, 400)
		}
		if err = route.requireTargetTrackers(); err != nil {
			return automationError(err, 400)
		}
		if _, err = s.downloader(next.DownloaderID); err != nil {
			return automationError(err, 400)
		}
	}
	raw, _ := json.Marshal(next)
	if err = repo.SaveSettings(string(raw), !next.Enabled, s.now()); err != nil {
		return automationError(errors.New("自动化配置保存失败"), 500)
	}
	return map[string]any{"success": true, "settings": next}, 200
}
func (s *AutomationService) resolve(v policy.Settings) (*siteprofile.Profile, *siteprofile.Profile, error) {
	return s.resolveContext(context.Background(), v)
}
func (s *AutomationService) resolveContext(ctx context.Context, v policy.Settings) (*siteprofile.Profile, *siteprofile.Profile, error) {
	if s.profiles == nil {
		return nil, nil, errors.New("站点模块未初始化")
	}
	resolve := s.profiles.Resolve
	if tx := repository.MachineTransaction(ctx); tx != nil {
		resolve = func(id string) (*siteprofile.Profile, error) { return s.profiles.resolve(tx, id) }
	}
	source, err := resolve(v.SourceSite)
	if err != nil {
		return nil, nil, errors.New("源站未配置，请先导入或设置原生站点")
	}
	target, err := resolve(v.TargetSite)
	if err != nil {
		return nil, nil, errors.New("目标站未配置，请先导入或设置原生站点")
	}
	hasRole := func(p *siteprofile.Profile, role string) bool {
		for _, v := range p.Roles {
			if v == role {
				return true
			}
		}
		return false
	}
	if !hasRole(source, "source") || !hasRole(target, "target") {
		return nil, nil, errors.New("站点未启用对应源站或目标站角色")
	}
	mapping, err := publishmapping.LoadSitePublishConfig(target.NativeCode())
	if err != nil || mapping == nil || len(mapping.FormFields) == 0 || len(mapping.Mappings) == 0 {
		return nil, nil, errors.New("目标站缺少可执行的原生发布映射")
	}
	return source, target, nil
}

// scan 读取当前目标的候选证据，并对合格候选只读核对下载记录。
func (s *AutomationService) scan(ctx context.Context, v policy.Settings, task taskObservation, options acquireautomation.ScanOptions) ([]policy.Candidate, automationSnapshot, error) {
	source, target, err := s.resolveContext(ctx, v)
	if err != nil {
		return nil, automationSnapshot{}, err
	}
	snapshot := automationSnapshot{Settings: v, Source: *source, Target: *target}
	sp, err := acquireautomation.ProfileFrom(source)
	if err != nil {
		return nil, snapshot, err
	}
	tp, err := acquireautomation.ProfileFrom(target)
	if err != nil {
		return nil, snapshot, err
	}
	sourceCookie, err := s.profiles.CookieContext(ctx, source.ID)
	if err != nil {
		return nil, snapshot, errors.New("源站凭据不可用")
	}
	targetCookie, err := s.profiles.CookieContext(ctx, target.ID)
	if err != nil {
		return nil, snapshot, errors.New("目标站凭据不可用")
	}
	rss, err := s.profiles.RSSContext(ctx, source.ID)
	if err != nil {
		return nil, snapshot, errors.New("源站订阅配置不可用")
	}
	ctx = observeAutomationScan(ctx, task)
	rows, err := s.scanner.Scan(ctx, sp, tp, sourceCookie, targetCookie, rss, v, options)
	var temporary *acquireautomation.TemporaryReadError
	if err != nil && (len(rows) == 0 || !errors.As(err, &temporary)) {
		return nil, snapshot, err
	}
	s.excludePreviouslyDownloaded(ctx, source.ID, rows, v, task)
	if ctx.Err() != nil {
		return nil, snapshot, ctx.Err()
	}
	if err != nil {
		for _, candidate := range rows {
			if candidate.Eligible {
				return rows, snapshot, nil
			}
		}
		return nil, snapshot, err
	}
	return rows, snapshot, nil
}

// excludePreviouslyDownloaded 只读核对合格候选的自动化账本与已配置下载器。
// 现有或正在下载的载荷被排除，未知历史不得入队。相同哈希只查询一次下载器。
func (s *AutomationService) excludePreviouslyDownloaded(ctx context.Context, source string, rows []policy.Candidate, settings policy.Settings, task taskObservation) {
	repo := s.repo.WithContext(ctx)
	var reader automationDownloader
	var readerErr error
	readerResolved := false
	type downloadLookup struct {
		found bool
		err   error
	}
	queried := make(map[string]downloadLookup)
	total := eligibleCandidates(rows)
	checked := 0
	for index := range rows {
		candidate := &rows[index]
		if !candidate.Eligible {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		checked++
		task.update("核对下载记录", fmt.Sprintf("正在核对第 %d/%d 条", checked, total))
		seen, err := repo.HasDownloadHistory(source, candidate.ID, candidate.InfoHash, "")
		if err != nil {
			candidate.Eligible = false
			candidate.Reasons = append(candidate.Reasons, "自动下载历史读取失败，无法排除已下载")
			continue
		}
		if !seen && settings.DownloaderID != "" {
			if !readerResolved {
				reader, readerErr = s.downloader(settings.DownloaderID)
				if reader == nil && readerErr == nil {
					readerErr = errors.New("下载器不可用")
				}
				readerResolved = true
			}
			hash := strings.ToLower(candidate.InfoHash)
			lookup, ok := queried[hash]
			if !ok {
				lookup.err = readerErr
				if lookup.err == nil {
					lookup.err = ctx.Err()
				}
				if lookup.err == nil {
					status, statusErr := reader.TorrentStatus(hash)
					lookup.found, lookup.err = status.Found, statusErr
				}
				queried[hash] = lookup
			}
			if lookup.err != nil {
				candidate.Eligible = false
				candidate.Reasons = append(candidate.Reasons, "下载器状态未知，无法排除已下载")
				continue
			}
			seen = lookup.found
		}
		if seen {
			candidate.Eligible = false
			candidate.PreviouslyDownloaded = true
			candidate.Reasons = policy.SourceRejection(*candidate)
		}
	}
	policy.Rank(rows, settings)
}

// checkTaskDownloadHistory 为待执行任务复核其他任务的下载记录。
// 已拥有的本任务记录不视为重复。此检查只读，不接触下载器或目标站。
func (s *AutomationService) checkTaskDownloadHistory(ctx context.Context, task repository.AutomationTask) error {
	repo := s.repo.WithContext(ctx)
	ownerID := task.ID
	if task.SourceTaskID != "" {
		owner, err := repo.Task(task.SourceTaskID)
		if err != nil || owner.SourceTaskID != "" || !owner.DownloadAttempted || !owner.SourceComplete ||
			owner.RunID != task.RunID || owner.Source != task.Source || owner.SourceID != task.SourceID ||
			owner.InfoHash != task.InfoHash || owner.Size != task.Size || owner.DownloaderID != task.DownloaderID ||
			owner.SavePath != task.SavePath || owner.TorrentPath == "" || owner.TorrentPath != task.TorrentPath {
			return errors.New("同一资源的源下载证据不完整")
		}
		ownerID = owner.ID
	}
	seen, err := repo.HasDownloadHistory(task.Source, task.SourceID, task.InfoHash, ownerID)
	if err != nil {
		return errors.New("自动下载历史读取失败")
	}
	if seen {
		return errors.New("已有其他自动下载记录")
	}
	return nil
}

// Run 仅登记冻结的扫描意图；网络扫描与原子配额预留均由后台执行。
func (s *AutomationService) Run(ctx context.Context, body map[string]any) (map[string]any, int) {
	return s.run(ctx, body, false)
}

type automationRunSnapshot struct {
	SourcePathResolved bool               `json:"source_path_resolved,omitempty"`
	Route              automationSnapshot `json:"route"`
	SelectedIDs        []string           `json:"selected_ids"`
}

func (s *AutomationService) run(ctx context.Context, body map[string]any, scheduled bool) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	v, err := s.settings(repo)
	if err != nil {
		return automationError(errors.New("配置读取失败"), 500)
	}
	selected := []string{}
	if ids, ok := body["selected_ids"].([]any); ok {
		for _, raw := range ids {
			if id, ok := raw.(string); ok {
				selected = append(selected, id)
			}
		}
	}
	if ids, ok := body["selected_ids"].([]string); ok {
		selected = append(selected, ids...)
	}
	var previewSourceDigest, previewTargetDigest string
	if len(selected) > 0 {
		rawSource, hasSource := body["preview_source_site"]
		rawTarget, hasTarget := body["preview_target_site"]
		if hasSource || hasTarget {
			source, validSource := rawSource.(string)
			target, validTarget := rawTarget.(string)
			if !validSource || !validTarget || strings.TrimSpace(source) == "" || strings.TrimSpace(target) == "" {
				return automationError(errors.New("需要同时提供预览的源站和目标站"), 400)
			}
			if source != v.SourceSite || target != v.TargetSite {
				return automationError(errors.New("已保存的源站或目标站与候选预览不一致，请重新预览"), 409)
			}
		}
		rawSourceDigest, hasSourceDigest := body["preview_source_digest"]
		rawTargetDigest, hasTargetDigest := body["preview_target_digest"]
		if hasSourceDigest || hasTargetDigest {
			var validSourceDigest, validTargetDigest bool
			previewSourceDigest, validSourceDigest = rawSourceDigest.(string)
			previewTargetDigest, validTargetDigest = rawTargetDigest.(string)
			if !validSourceDigest || !validTargetDigest || strings.TrimSpace(previewSourceDigest) == "" || strings.TrimSpace(previewTargetDigest) == "" {
				return automationError(errors.New("需要同时提供预览的源站和目标站声明摘要"), 400)
			}
		}
	}
	explicit := len(selected) > 0 || body["enqueue"] == true
	execute := v.Enabled || explicit
	if execute || scheduled {
		if err := s.requirePluginEnabled(ctx); err != nil {
			return automationError(err, 409)
		}
	}
	if execute && !scheduled {
		quota, err := repo.Quota(policy.Month(s.now()))
		if err != nil {
			return automationError(errors.New("读取本月发布名额失败"), 500)
		}
		if status, _ := monthlyQuotaState(quota, v.MonthlyLimit); status != "" {
			return automationError(repository.ErrAutomationQuota, 409)
		}
	}
	if execute {
		if v.DownloaderID == "" {
			return automationError(errors.New("请先选择原生下载器"), 400)
		}
		if _, err = s.downloader(v.DownloaderID); err != nil {
			return automationError(err, 400)
		}
	}
	route, err := s.resolveAutomationTargets(ctx, v)
	if err != nil {
		return automationError(err, 400)
	}
	if previewSourceDigest != "" && (route.Source.Digest != previewSourceDigest || route.targetDigest() != previewTargetDigest) {
		return automationError(errors.New("站点声明已改变，请重新预览后再加入队列"), 409)
	}
	if execute {
		if err = route.requireTargetTrackers(); err != nil {
			return automationError(err, 400)
		}
	}
	snapshot := automationRunSnapshot{Route: route, SelectedIDs: selected}
	raw, _ := json.Marshal(snapshot)
	run := repository.AutomationRun{ID: automationID("run"), Month: policy.Month(s.now()), Status: "queued", Snapshot: string(raw), CreatedAt: s.now().UnixMilli(), Execute: execute, Explicit: explicit, Scheduled: scheduled, Message: "扫描已登记，等待后台读取候选"}
	if scheduled {
		key := "monthly:" + run.Month
		run.ScheduleKey = &key
	}
	if err = repo.CreateRun(&run); err != nil {
		if errors.Is(err, repository.ErrAutomationPluginDisabled) {
			return automationError(err, 409)
		}
		return automationError(errors.New("当月计划已执行或运行记录写入失败"), 409)
	}
	return map[string]any{"success": true, "run": run, "tasks": []repository.AutomationTask{}, "candidates": []policy.Candidate{}, "message": run.Message}, 202
}

// ListTasks 返回真实任务和当前月份预留，不创建演示记录。
func (s *AutomationService) ListTasks() (map[string]any, int) {
	return s.ListTasksContext(context.Background())
}

// ListActiveTasks 为工作台读取当前并行任务，不扫描站点或下载器。
func (s *AutomationService) ListActiveTasks(ctx context.Context) (map[string]any, int) {
	rows, err := s.repo.WithContext(ctx).ActiveTasks()
	if err != nil {
		return automationError(errors.New("读取进行中任务失败"), 500)
	}
	return map[string]any{"success": true, "tasks": rows, "total": len(rows)}, 200
}

const automationDashboardPreviewLimit = 16

// ListDownloadingTasks 返回下载中记录的总数与有限预览，只读任务存储。
func (s *AutomationService) ListDownloadingTasks(ctx context.Context) (map[string]any, int) {
	rows, total, err := s.repo.WithContext(ctx).DownloadingTasks(automationDashboardPreviewLimit)
	if err != nil {
		return automationError(errors.New("读取下载中任务失败"), 500)
	}
	return map[string]any{"success": true, "tasks": rows, "total": total}, 200
}

// ListReviewTasks 为插件和首页提供同一份待核对列表，只读取任务记录。
func (s *AutomationService) ListReviewTasks(ctx context.Context) (map[string]any, int) {
	return s.listReviewTasks(ctx, false)
}

// ListReviewPreview 读取工作台预览，列表长度与完整计数分开。
func (s *AutomationService) ListReviewPreview(ctx context.Context) (map[string]any, int) {
	return s.listReviewTasks(ctx, true)
}

func (s *AutomationService) listReviewTasks(ctx context.Context, preview bool) (map[string]any, int) {
	rows, err := s.repo.WithContext(ctx).ReviewTasks()
	if err != nil {
		return automationError(errors.New("读取待核对任务失败"), 500)
	}
	total := len(rows)
	if preview && total > automationDashboardPreviewLimit {
		rows = rows[:automationDashboardPreviewLimit]
	}
	for i := range rows {
		s.presentAutomationReviewTask(ctx, &rows[i])
	}
	return map[string]any{"success": true, "tasks": rows, "total": total}, 200
}

// ListTasksContext 在机器事务中读取真实任务和用量，不产生外部操作。
func (s *AutomationService) ListTasksContext(ctx context.Context) (map[string]any, int) {
	return s.listTasksContext(ctx, false)
}

// ListWebTasks 为管理页下载任务追加已校验的源站详情地址。
func (s *AutomationService) ListWebTasks(ctx context.Context) (map[string]any, int) {
	return s.listTasksContext(ctx, true)
}

// automationTaskView 为管理页面附加源站详情入口，不改变机器接口的 AutomationTask JSON。
type automationTaskView struct {
	repository.AutomationTask
	SourceDetailURL string `json:"source_detail_url,omitempty"`
	CanDelete       bool   `json:"can_delete"`
}

func (s *AutomationService) listTasksContext(ctx context.Context, presentSourceLinks bool) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	rows, err := repo.Tasks()
	if err != nil {
		return automationError(errors.New("读取任务失败"), 500)
	}
	q, err := repo.Quota(policy.Month(s.now()))
	if err != nil {
		return automationError(errors.New("读取配额失败"), 500)
	}
	if !presentSourceLinks {
		return map[string]any{"success": true, "tasks": rows, "quota": q}, 200
	}
	return map[string]any{"success": true, "tasks": s.presentAutomationTaskViews(ctx, rows), "quota": q}, 200
}

// ListRuns 返回持久运行记录。
func (s *AutomationService) ListRuns() (map[string]any, int) {
	rows, err := s.repo.Runs()
	if err != nil {
		return automationError(errors.New("读取运行记录失败"), 500)
	}
	result := []map[string]any{}
	for _, row := range rows {
		value := automationMap(row)
		candidates := []policy.Candidate{}
		if row.CandidatesJSON != "" {
			_ = json.Unmarshal([]byte(row.CandidatesJSON), &candidates)
		}
		value["candidates"] = candidates
		result = append(result, value)
	}
	return map[string]any{"success": true, "runs": result}, 200
}

// RunSummary 只读运行摘要及当月名额，页面轮询不解析历史候选。
func (s *AutomationService) RunSummary(ctx context.Context) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	runs, err := repo.RunSummaries()
	if err != nil {
		return automationError(errors.New("读取运行记录失败"), 500)
	}
	quota, err := repo.Quota(policy.Month(s.now()))
	if err != nil {
		return automationError(errors.New("读取配额失败"), 500)
	}
	return map[string]any{"success": true, "runs": runs, "quota": quota}, 200
}

// Cancel 取消任务但保留下载器已有文件和种子。
func (s *AutomationService) Cancel(id string) (map[string]any, int) {
	return s.CancelContext(context.Background(), id)
}

// CancelContext 在机器幂等事务中取消任务。
func (s *AutomationService) CancelContext(ctx context.Context, id string) (map[string]any, int) {
	if err := s.repo.WithContext(ctx).Cancel(id, s.now()); err != nil {
		return automationError(err, 409)
	}
	return map[string]any{"success": true, "message": "任务已取消，已有下载保持原状"}, 200
}

// Retry 只恢复尚未上传的失败或待核对任务。
func (s *AutomationService) Retry(id string) (map[string]any, int) {
	return s.RetryContext(context.Background(), id)
}

// RetryContext 沿用原任务和配额，不为不确定上传提供重试。
func (s *AutomationService) RetryContext(ctx context.Context, id string) (map[string]any, int) {
	if err := s.repo.WithContext(ctx).Retry(id, s.now()); err != nil {
		return automationError(err, 409)
	}
	return map[string]any{"success": true, "message": "已恢复原任务，发布尝试不可重置"}, 200
}

type automationDownloader interface {
	AddSourceTorrent([]byte, string, string, string, string) error
	AutomationDownloadOptions(context.Context, bool) (downloaderclient.AutomationDownloadOptions, error)
	EnsureTargetSeeding([]byte, string, string, string, downloaderclient.AddTorrentOptions) error
	TorrentStatus(string) (downloaderclient.AutomationTorrentStatus, error)
	TorrentFilesComplete(string) (bool, error)
	Trackers(string) ([]downloaderclient.AutomationTracker, error)
	FreeSpace(string) (int64, error)
}

func (s *AutomationService) downloader(id string) (automationDownloader, error) {
	if s.downloaderHook != nil {
		return s.downloaderHook(id)
	}
	if s.cfg == nil {
		return nil, errors.New("下载器配置未初始化")
	}
	d, err := downloaderclient.FromConfig(s.cfg.Get(), id)
	if err != nil {
		return nil, errors.New("原生下载器不可用")
	}
	if d.Type != "qbittorrent" {
		return nil, errors.New("自动下载模块当前仅支持 qBittorrent")
	}
	return d, nil
}
func processString(value any) string { v, _ := value.(string); return strings.TrimSpace(v) }

// Reconcile 只登记同源目标详情及明确核对授权，后台核对载荷与做种；本方法不发请求。
func (s *AutomationService) Reconcile(ctx context.Context, id, targetURL string) (map[string]any, int) {
	repo := s.repo.WithContext(ctx)
	task, err := repo.Task(id)
	if err != nil {
		return automationError(errors.New("任务不存在"), 404)
	}
	var snapshot automationSnapshot
	if json.Unmarshal([]byte(task.Snapshot), &snapshot) != nil {
		return automationError(errors.New("任务快照损坏"), 409)
	}
	if err = s.validateFrozenContext(ctx, snapshot); err != nil {
		return automationError(err, 409)
	}
	if len(snapshot.Target.AnnounceHosts) == 0 {
		return automationError(errors.New("冻结目标站缺少可信 announce_hosts，无法核对做种；请保留人工核对状态"), 409)
	}
	p, _ := acquireautomation.ProfileFrom(snapshot.Target)
	normalized, err := acquireautomation.ValidateDetailURL(p, targetURL)
	if err != nil {
		return automationError(err, 400)
	}
	if err = repo.RequestReconcile(id, normalized, s.now()); err != nil {
		return automationError(err, 409)
	}
	return map[string]any{"success": true, "message": "已登记目标核对；后台将仅核对完整载荷并修复做种"}, 200
}
func (s *AutomationService) validateFrozen(snapshot automationSnapshot) error {
	return s.validateFrozenContext(context.Background(), snapshot)
}
func (s *AutomationService) validateFrozenContext(ctx context.Context, snapshot automationSnapshot) error {
	source, target, err := s.resolveContext(ctx, snapshot.Settings)
	if err != nil {
		return err
	}
	sourceJSON, _ := json.Marshal(source)
	frozenSourceJSON, _ := json.Marshal(snapshot.Source)
	targetJSON, _ := json.Marshal(target)
	frozenTargetJSON, _ := json.Marshal(snapshot.Target)
	if string(sourceJSON) != string(frozenSourceJSON) || string(targetJSON) != string(frozenTargetJSON) {
		return errors.New("站点声明已改变，请重新预览；旧任务不会自动切换站点")
	}
	return nil
}

const automationPollInterval = 30 * time.Second

// Start 扫描和任务推进各自串行运行，慢站点不占用下载、媒体及做种轮询的时间。
func (s *AutomationService) Start() {
	s.start.Do(func() {
		go s.runMonthlyCleanup()
		scanWake := make(chan struct{}, 1)
		go func() {
			timer := time.NewTimer(automationPollInterval)
			defer timer.Stop()
			for {
				select {
				case <-timer.C:
				case <-scanWake:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
				s.scanTick(ctx)
				cancel()
				timer.Reset(automationPollInterval)
			}
		}()
		go func() {
			timer := time.NewTimer(s.automationTickDelay(time.Time{}))
			defer timer.Stop()
			for range timer.C {
				started := s.now()
				ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
				requeued := s.taskTick(ctx)
				cancel()
				if requeued {
					// 扫描工作者忙时合并唤醒，下一轮统一读取已就绪的批次。
					select {
					case scanWake <- struct{}{}:
					default:
					}
				}
				timer.Reset(s.automationTickDelay(started))
			}
		}()
	})
}

// automationTickDelay 计算下次轮询时间。已尝试而未推进的截止时间回归常规轮询。
func (s *AutomationService) automationTickDelay(triedThrough time.Time) time.Duration {
	settings, err := s.settings(s.repo)
	if err != nil || !settings.Enabled {
		return automationPollInterval
	}
	now := s.now()
	wake, err := s.repo.NextBatchWakeAt(now, triedThrough)
	if err != nil || wake == 0 {
		return automationPollInterval
	}
	return min(automationPollInterval, max(0, time.UnixMilli(wake).Sub(now)))
}

// Tick 领取有租约的真实任务；多次调用由互斥及数据库比较交换防止重叠。
func (s *AutomationService) Tick(ctx context.Context) {
	s.scanTick(ctx)
	s.taskTick(ctx)
}

// scanTick 每月只登记一次计划，重启沿用原台账。手动扫描也由这个工作者串行领取。
func (s *AutomationService) scanTick(ctx context.Context) {
	if !s.scanMu.TryLock() {
		return
	}
	defer s.scanMu.Unlock()
	v, err := s.settings(s.repo.WithContext(ctx))
	if err != nil {
		return
	}
	if policy.Due(s.now(), v) {
		exists, err := s.repo.WithContext(ctx).HasMonthlyRun(policy.Month(s.now()))
		if err == nil && !exists {
			_, _ = s.run(ctx, map[string]any{}, true)
		}
	}
	s.processRuns(ctx, v)
}

// taskTick 推进已有任务，返回本轮是否重新排队了已结算的批次。
func (s *AutomationService) taskTick(ctx context.Context) bool {
	if !s.mu.TryLock() {
		return false
	}
	defer s.mu.Unlock()
	v, err := s.settings(s.repo)
	if err != nil {
		return false
	}
	enabled, err := s.PluginEnabled(ctx)
	if err != nil {
		return false
	}
	rows, err := s.repo.WorkTasks()
	if err != nil {
		return false
	}
	for _, task := range rows {
		if ctx.Err() != nil {
			return false
		}
		_ = s.repo.TouchPoll(task.ID, s.now())
		if task.State == "published" || task.State == "seeding" || task.State == "reconciling" {
			if enabled && ((!v.Enabled && !task.Explicit) || (task.State == "published" && !v.AutoPublish && !task.Explicit)) {
				continue
			}
			token := automationID("lease")
			claimed, err := s.repo.Claim(task.ID, token, s.now())
			if err == nil {
				s.reconcileTask(ctx, claimed)
				_ = s.repo.Release(task.ID, token)
			}
			continue
		}
		readbackOnly := task.State == repository.AutomationStateDuplicateCleanup && !task.BatchDuplicate && task.DuplicateCleanupAttempted
		if !v.Enabled && !task.Explicit && !readbackOnly {
			continue
		}
		switch task.State {
		case "reserved", "downloading", "preparing", repository.AutomationStateWaitingMedia, "ready", repository.AutomationStateDuplicateCleanup:
		default:
			continue
		}
		token := automationID("lease")
		claimed, err := s.repo.Claim(task.ID, token, s.now())
		if err != nil {
			continue
		}
		s.advanceTask(ctx, claimed)
		_ = s.repo.Release(task.ID, token)
	}
	s.processTargetSeedingReadbacks(ctx)
	if enabled {
		if v.Enabled {
			s.processDuplicateSourceCleanups(ctx)
		}
		s.processSourceAddReadbacks(ctx)
		if s.processAutomationBatches(ctx, v) {
			return true
		}
		s.processAutomationSourceTags(ctx)
	}
	return false
}
func (s *AutomationService) failTask(task repository.AutomationTask, message string, review bool) {
	state := "failed"
	if review {
		state = "needs_review"
	}
	_ = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{"state": state, "message": message}, s.now())
	logx.Warnf("自动转种", "任务停止 task_id=%s state=%s reason=%s", task.ID, state, message)
}
