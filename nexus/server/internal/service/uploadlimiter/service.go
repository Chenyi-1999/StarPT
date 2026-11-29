package uploadlimiter

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

const (
	configPollInterval = 5 * time.Second
	defaultInterval    = 30 * time.Minute
)

var errDownloaderChanged = errors.New("download client limit policy changed")

// Run starts periodic limiter checks and returns when ctx is cancelled.
func Run(ctx context.Context, config func() map[string]any, repo *repository.SiteRepository) {
	ticker := time.NewTicker(configPollInterval)
	defer ticker.Stop()
	lastScans := make(map[string]time.Time)
	for ctx.Err() == nil {
		root := config()
		downloaderList := enabledDownloaders(root)
		active := make(map[string]time.Time, len(downloaderList))
		interval := scanInterval(root)
		now := time.Now()
		var due []downloaderclient.Downloader
		for _, downloader := range downloaderList {
			active[downloader.ID] = lastScans[downloader.ID]
			if now.Sub(active[downloader.ID]) >= interval {
				due = append(due, downloader)
			}
		}
		lastScans = active
		if len(due) > 0 {
			rules, err := repo.ListUploadLimitRules(ctx)
			if err != nil {
				logx.Warnf("出种限速", "读取站点限速规则失败")
			}
			matcher := newTrackerMatcher(rules)
			for _, downloader := range due {
				lastScans[downloader.ID] = time.Now()
				if err == nil && matcher.hasPolicy {
					scanDownloader(ctx, downloader, config, matcher)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func scanDownloader(ctx context.Context, downloader downloaderclient.Downloader, config func() map[string]any, matcher trackerMatcher) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	checkPolicy := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, current := range enabledDownloaders(config()) {
			if current.ID == downloader.ID && reflect.DeepEqual(current, downloader) {
				return nil
			}
		}
		return errDownloaderChanged
	}
	if checkPolicy() != nil {
		return
	}
	changed, err := downloader.WithEffectGuard(checkPolicy).ApplyTorrentUploadLimits(ctx, matcher.limit)
	if changed > 0 {
		logx.Infof("出种限速", "下载器 id=%q 已降低 %d 个种子的上传上限", downloader.ID, changed)
	}
	if err != nil && checkPolicy() == nil {
		// Downloader errors can contain remote bodies or tracker URLs.
		logx.Warnf("出种限速", "下载器 id=%q 的检查或限速失败", downloader.ID)
	}
}

func enabledDownloaders(root map[string]any) []downloaderclient.Downloader {
	records, _ := root["downloaders"].([]any)
	counts := make(map[string]int, len(records))
	for _, raw := range records {
		row, _ := raw.(map[string]any)
		id, _ := row["id"].(string)
		counts[strings.TrimSpace(id)]++
	}
	var result []downloaderclient.Downloader
	for _, raw := range records {
		row, _ := raw.(map[string]any)
		id, _ := row["id"].(string)
		id = strings.TrimSpace(id)
		flag, _ := row["enable_ratio_limiter"].(bool)
		if !flag || id == "" || counts[id] != 1 {
			continue
		}
		if downloader, err := downloaderclient.FromConfig(root, id); err == nil {
			result = append(result, downloader)
		}
	}
	return result
}

func scanInterval(root map[string]any) time.Duration {
	upload, _ := root["upload_settings"].(map[string]any)
	var seconds float64
	switch number := upload["ratio_limiter_interval_seconds"].(type) {
	case float64:
		seconds = number
	case int:
		seconds = float64(number)
	}
	const minSeconds = 10 * 60
	const maxSeconds = 24 * 60 * 60
	if !(seconds >= minSeconds && seconds <= maxSeconds) {
		return defaultInterval
	}
	return time.Duration(seconds) * time.Second
}
