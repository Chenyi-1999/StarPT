package migrationflow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/acquire/tjupt"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

const (
	tjuptFeedDefaultUploadKiB       = 100
	tjuptFeedDefaultLowSpeedMinutes = 60
	tjuptFeedHNRIntervalSeconds     = 15 * 60
	tjuptFeedCleanupSampleSeconds   = 60
	tjuptFeedSampleSlackSeconds     = 45
	tjuptFeedHNRBatchSize           = 50
)

// 每个哈希只查一次站点，记录本次是否也满足原有低速规则的查询条件。
type tjuptCleanupCheck struct {
	repository.TjuptFeedTask
	lowDue bool
}

type tjuptFeedCleanup struct {
	remover             tjuptFeedDownloader
	storage             downloaderclient.TjuptCleanupStorage
	shared              int
	lowEnabled          bool
	cancelEnabled       bool
	pendingCancellation int
	scope               string
	previousRunAt       int64
	runAt               int64
	token               string
	lookup              func(context.Context, string, []string) (map[string]tjupt.Assessment, error)
	uploadThreshold     int64
	lowSeconds          int64
	sampleGap           int64
	due                 []tjuptCleanupCheck
	observing           int
	removed             int
	uncertain           int
	lookupFailed        bool
}

func (c *tjuptFeedCycle) observeCleanup(ctx context.Context, task repository.TjuptFeedTask, row *downloaderclient.TaggedQBTorrent, now int64) error {
	rules, prev := c.cleanup, task.Cleanup
	observed := repository.TjuptFeedCleanupObservation{Scope: rules.scope, CheckedAt: prev.CheckedAt}
	lowDue, cancelDue := false, false
	if rules.lowEnabled {
		observed, lowDue = rules.sample(prev, row, now)
	}
	if rules.cancelEnabled && row != nil && (row.Tracker == "" || tjuptTracker(row.Tracker)) {
		// 即使未下载完或没有上传速度也可复核取消记录。重启、换配置或上轮归属不符后须从头确认。
		observed.CancelCheckedAt = prev.CancelCheckedAt
		if prev.CancelConfirmedAt > 0 && prev.Scope == rules.scope && prev.RunAt == rules.previousRunAt {
			observed.RunAt = rules.runAt
			observed.CancelCode, observed.CancelRecordID, observed.CancelConfirmedAt = prev.CancelCode, prev.CancelRecordID, prev.CancelConfirmedAt
		}
		cancelDue = observed.CancelCheckedAt == 0 || now-observed.CancelCheckedAt >= tjuptFeedHNRIntervalSeconds
		if observed.CancelConfirmedAt > 0 {
			cancelDue = now-observed.CancelConfirmedAt >= tjuptFeedHNRIntervalSeconds
		}
	}
	if observed.LowSince > 0 {
		rules.observing++
	}
	if observed.CancelConfirmedAt > 0 {
		rules.pendingCancellation++
	}
	if observed != prev {
		task.Cleanup = observed
		if err := c.saveTask(ctx, task); err != nil {
			return err
		}
	}
	if lowDue || cancelDue {
		rules.due = append(rules.due, tjuptCleanupCheck{TjuptFeedTask: task, lowDue: lowDue})
	}
	return nil
}

// sample 只把相邻轮次的完整采样用于低速时长，期间上传增量超过阈值也会重置计时。
func (r *tjuptFeedCleanup) sample(previous repository.TjuptFeedCleanupObservation, row *downloaderclient.TaggedQBTorrent, now int64) (repository.TjuptFeedCleanupObservation, bool) {
	observed := repository.TjuptFeedCleanupObservation{Scope: r.scope, CheckedAt: previous.CheckedAt}
	if row == nil || !row.TjuptFeedSeeding() || (row.Tracker != "" && !tjuptTracker(row.Tracker)) ||
		row.UploadBPS == nil || *row.UploadBPS < 0 || row.Uploaded == nil || *row.Uploaded < 0 {
		return observed, false
	}
	elapsed := now - previous.SampledAt
	continuous := previous.Scope == r.scope && previous.RunAt == r.previousRunAt &&
		previous.SampledAt > 0 && elapsed > 0 && elapsed <= r.sampleGap && *row.Uploaded >= previous.Uploaded
	if continuous {
		observed = previous
	}
	observed.RunAt, observed.SampledAt, observed.Uploaded = r.runAt, now, *row.Uploaded
	low := *row.UploadBPS < r.uploadThreshold
	if low && continuous {
		low = *row.Uploaded-previous.Uploaded < r.uploadThreshold*elapsed
	}
	if !low {
		observed.LowSince = 0
		return observed, false
	}
	if observed.ConfirmedAt > 0 && observed.LowSince == 0 {
		observed.LowSince = now
	}
	if observed.CheckedAt > 0 && now-observed.CheckedAt < tjuptFeedHNRIntervalSeconds {
		return observed, false
	}
	return observed, observed.ConfirmedAt == 0 ||
		(now-observed.ConfirmedAt >= tjuptFeedHNRIntervalSeconds && now-observed.LowSince >= r.lowSeconds)
}

func (c *tjuptFeedCycle) runCleanup(ctx context.Context, now func() time.Time) error {
	rules := c.cleanup
	defer func() {
		c.cleanupMessage = fmt.Sprintf("自动退种：低速观察 %d 项，已移除 %d 项，待核对 %d 项",
			rules.observing, rules.removed, rules.uncertain)
		if rules.cancelEnabled {
			c.cleanupMessage += fmt.Sprintf("，考核取消待复核 %d 项", rules.pendingCancellation)
		}
		if rules.shared > 0 {
			c.cleanupMessage += fmt.Sprintf("，文件共用或归属不明跳过 %d 项", rules.shared)
		}
		if rules.lookupFailed {
			c.cleanupMessage += "，部分 H&R 查询未完成，保留相关任务"
		}
	}()
	requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for start := 0; start < len(rules.due); start += tjuptFeedHNRBatchSize {
		if requestCtx.Err() != nil {
			rules.lookupFailed = true
			break
		}
		batch := rules.due[start:min(start+tjuptFeedHNRBatchSize, len(rules.due))]
		hashes := make([]string, 0, len(batch))
		for _, task := range batch {
			hashes = append(hashes, task.Hash)
		}
		assessments, err := rules.lookup(requestCtx, rules.token, hashes)
		checkedAt := now().Unix()
		if err != nil {
			rules.lookupFailed = true
			assessments = nil
		}
		for _, task := range batch {
			if err := c.applyCleanupAssessment(ctx, requestCtx, task, assessments[task.Hash], checkedAt); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyCleanupAssessment 按当前站点结果选择唯一的退种路径，不在两种规则间借用确认。
func (c *tjuptFeedCycle) applyCleanupAssessment(ctx, requestCtx context.Context, check tjuptCleanupCheck, assessment tjupt.Assessment, checkedAt int64) error {
	rules, task := c.cleanup, check.TjuptFeedTask
	obs := &task.Cleanup
	before := *obs
	if before.LowSince > 0 {
		rules.observing--
	}
	if before.CancelConfirmedAt > 0 {
		rules.pendingCancellation--
	}
	if check.lowDue {
		obs.CheckedAt = checkedAt
	}
	if rules.cancelEnabled {
		obs.CancelCheckedAt = checkedAt
	}
	obs.CancelCode, obs.CancelRecordID, obs.CancelConfirmedAt = 0, 0, 0
	obs.ConfirmedAt, obs.RecordID, obs.LowSince = 0, 0, 0
	if requestCtx.Err() != nil || !matchesTjuptCleanupAssessment(task, assessment) {
		return c.saveTask(ctx, task)
	}
	code := *assessment.Code
	switch code {
	case 40, 41, 42:
		if !rules.cancelEnabled {
			return c.saveTask(ctx, task)
		}
		first := before.CancelConfirmedAt
		if before.CancelCode != code || before.CancelRecordID != assessment.RecordID || first <= 0 {
			first = checkedAt
		}
		if checkedAt-first < tjuptFeedHNRIntervalSeconds {
			obs.RunAt = rules.runAt
			obs.CancelCode, obs.CancelRecordID, obs.CancelConfirmedAt = code, assessment.RecordID, first
			rules.pendingCancellation++
			return c.saveTask(ctx, task)
		}
	case 20, 21:
		if !rules.lowEnabled {
			return c.saveTask(ctx, task)
		}
		// 为取消规则提前发起的查询不能代替低速判定，也不能重置同一达标记录的连续计时。
		if !check.lowDue {
			if before.RecordID == assessment.RecordID {
				obs.ConfirmedAt, obs.RecordID, obs.LowSince = before.ConfirmedAt, before.RecordID, before.LowSince
				if obs.LowSince > 0 {
					rules.observing++
				}
			}
			return c.saveTask(ctx, task)
		}
		if before.ConfirmedAt == 0 || before.RecordID != assessment.RecordID {
			obs.ConfirmedAt, obs.RecordID, obs.LowSince = checkedAt, assessment.RecordID, checkedAt
			rules.observing++
			return c.saveTask(ctx, task)
		}
		if before.LowSince == 0 || checkedAt-before.ConfirmedAt < tjuptFeedHNRIntervalSeconds || checkedAt-before.LowSince < rules.lowSeconds {
			return c.saveTask(ctx, task)
		}
	default:
		return c.saveTask(ctx, task)
	}
	// 写入前先标为待移除，回执不明确时只对账，不重复请求 qB。
	task.State = repository.TjuptFeedRemoving
	if err := c.saveTask(ctx, task); err != nil {
		return err
	}
	storage := rules.storage
	if task.VerifiedSavePath != "" && task.VerifiedPathScope != "" && task.VerifiedPathScope == c.cfg.CleanupFileScope {
		storage.SavePath = task.VerifiedSavePath
	}
	storage.RecordIntent = func(root string) error {
		task.Cleanup.PayloadRoot = root
		task.Cleanup.Scope = c.cfg.CleanupFileScope
		return c.saveTask(ctx, task)
	}
	var err error
	if code == 20 || code == 21 {
		err = rules.remover.RemoveTjuptFeedTorrent(requestCtx, task.Hash, task.AddedOn, tjuptFeedOwnershipTag(task), rules.uploadThreshold, storage)
	} else {
		err = rules.remover.RemoveCancelledTjuptFeedTorrent(requestCtx, task.Hash, task.AddedOn, tjuptFeedOwnershipTag(task), code, storage)
	}
	switch {
	case err == nil:
		task.State = repository.TjuptFeedGone
		if err := c.saveTask(ctx, task); err != nil {
			return err
		}
		c.active--
		c.used -= task.SizeBytes
		rules.removed++
		return nil
	case errors.Is(err, downloaderclient.ErrTjuptFeedUnconfirmed):
		rules.uncertain++
		return nil
	default:
		if errors.Is(err, downloaderclient.ErrTjuptFeedStorage) {
			rules.shared++
		}
		// 下载器只在确认尚未提交删除时返回其他错误。重新观察并重新做两次考核确认。
		task.State = repository.TjuptFeedStarted
		task.Cleanup = repository.TjuptFeedCleanupObservation{Scope: rules.scope, CheckedAt: checkedAt, CancelCheckedAt: checkedAt}
		return c.saveTask(ctx, task)
	}
}

func matchesTjuptCleanupAssessment(task repository.TjuptFeedTask, assessment tjupt.Assessment) bool {
	sourceID, err := strconv.ParseInt(task.SourceID, 10, 64)
	return err == nil && sourceID > 0 && task.AddedOn > 0 && assessment.RecordID > 0 && assessment.TorrentID == sourceID &&
		assessment.CanRetire && assessment.Code != nil &&
		!assessment.AddedAt.IsZero() && assessment.AddedAt.Unix() >= task.AddedOn
}
