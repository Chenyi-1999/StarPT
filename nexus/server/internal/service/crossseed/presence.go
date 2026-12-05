package crossseed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm/clause"
)

const (
	presenceBatchSize         = 50
	presenceTTL               = 24 * time.Hour
	presenceRecheckInterval   = 5 * time.Minute
	presenceUnknownRetry      = 15 * time.Minute
	presenceConfirmedRefresh  = 12 * time.Hour
	presenceRecheckTimeout    = 60 * time.Second
	presenceAutoLookupTimeout = 45 * time.Second
)

type seedPresenceRecord struct {
	Hash      string `gorm:"primaryKey;size:128"`
	Scope     string `gorm:"size:64;not null"`
	Status    string `gorm:"size:24;not null"`
	CheckedAt int64  `gorm:"not null"`
}

func (seedPresenceRecord) TableName() string { return "cross_seed_presence" }

// InitPresenceRecheck 建立独立复核台账，不改动下载器或种子资料。
func (s *CrossSeedService) InitPresenceRecheck(readConfig func() map[string]any) error {
	if err := s.repo.DB().AutoMigrate(&seedPresenceRecord{}); err != nil {
		return err
	}
	s.presenceConfig = readConfig
	return nil
}

func presenceMinimumTime() int64 {
	return time.Now().Add(-presenceTTL).UnixMilli()
}

func downloaderPresenceScope(root map[string]any) string {
	encoded, _ := json.Marshal([]any{root["downloaders"], root["network_proxy"]})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type presenceDownloaders struct {
	clients  []downloaderclient.Downloader
	enabled  map[string]bool
	complete bool
}

func readPresenceDownloaders(config map[string]any) presenceDownloaders {
	result := presenceDownloaders{enabled: make(map[string]bool), complete: true}
	items, _ := config["downloaders"].([]any)
	for _, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			result.complete = false
			continue
		}
		if raw, exists := fields["enabled"]; exists {
			enabled, valid := raw.(bool)
			if !valid {
				result.complete = false
				continue
			}
			if !enabled {
				continue
			}
		}
		id := strings.TrimSpace(toString(fields["id"], ""))
		if id == "" || result.enabled[id] {
			result.complete = false
			continue
		}
		result.enabled[id] = true
		d, err := downloaderclient.FromConfig(config, id)
		if err != nil {
			result.complete = false
			continue
		}
		result.clients = append(result.clients, d)
	}
	result.complete = result.complete && len(result.clients) != 0
	return result
}

// RecheckMissingSeedRecords 用两次独立下载器查询复核缓存未匹配的种子。本方法只更新复核分类。
func (s *CrossSeedService) RecheckMissingSeedRecords(ctx context.Context) (map[string]any, int) {
	return s.recheckMissingSeedRecords(ctx, time.Time{})
}

// RunPresenceRechecks 立即复核一批到期记录，之后定期重查，直至上下文取消。
// 仅查询下载器并更新复核台账，与手动复核互斥。
func (s *CrossSeedService) RunPresenceRechecks(ctx context.Context) {
	ticker := time.NewTicker(presenceRecheckInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		result, status := s.recheckMissingSeedRecords(ctx, time.Now())
		if status >= http.StatusInternalServerError && ctx.Err() == nil {
			logx.Warnf("做种记录复核", "后台复核失败，下个周期重试：%v", result["error"])
		} else if status == http.StatusOK && result["checked"] != 0 {
			logx.Infof("做种记录复核", "后台已复核 %v 条，已找到 %v 条，待删除 %v 条，未确认 %v 条",
				result["checked"], result["found"], result["pending_delete"], result["unknown"])
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// recheckMissingSeedRecords 复用手动和后台复核流程。后台只检查指定时间前到期的记录。
func (s *CrossSeedService) recheckMissingSeedRecords(ctx context.Context, dueAt time.Time) (map[string]any, int) {
	if s.presenceConfig == nil {
		return presenceRecheckError("做种记录复核尚未初始化", http.StatusServiceUnavailable)
	}
	if !s.presenceRecheckMu.TryLock() {
		return presenceRecheckError("正在复核做种记录，请稍后再试", http.StatusConflict)
	}
	defer s.presenceRecheckMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, presenceRecheckTimeout)
	defer cancel()
	root := s.presenceConfig()
	scope := downloaderPresenceScope(root)
	hashes, remaining, err := s.presenceCandidates(ctx, scope, dueAt)
	if err != nil {
		return presenceRecheckError("读取待复核种子失败", http.StatusInternalServerError)
	}
	if len(hashes) == 0 {
		return map[string]any{"success": true, "checked": 0, "found": 0, "pending_delete": 0, "unknown": 0, "remaining": remaining}, http.StatusOK
	}
	downloaders := readPresenceDownloaders(root)
	probe := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		if decoded, err := hex.DecodeString(hash); err == nil && len(decoded) == 20 {
			probe = append(probe, hash)
		}
	}
	unavailableHistory, err := s.presenceUnavailableHistory(ctx, probe, downloaders.enabled)
	if err != nil {
		return presenceRecheckError("读取历史下载器记录失败", http.StatusInternalServerError)
	}
	lookupCtx := ctx
	if !dueAt.IsZero() {
		// 给保存未确认结果留出时间，避免慢连接反复占用下一批。
		var stopLookup context.CancelFunc
		lookupCtx, stopLookup = context.WithTimeout(ctx, presenceAutoLookupTimeout)
		defer stopLookup()
	}
	first, firstComplete := lookupSeedPresence(lookupCtx, downloaders, probe)
	retry := make([]string, 0, len(probe))
	for _, hash := range probe {
		if !first[hash] {
			retry = append(retry, hash)
		}
	}
	second, secondComplete := lookupSeedPresence(lookupCtx, downloaders, retry)
	if ctx.Err() != nil {
		return presenceRecheckError("下载器复核超时，请重试", http.StatusGatewayTimeout)
	}
	if downloaderPresenceScope(s.presenceConfig()) != scope {
		return presenceRecheckError("下载器配置已变化，请重新复核", http.StatusConflict)
	}

	now := time.Now().UnixMilli()
	records := make([]seedPresenceRecord, 0, len(hashes))
	counts := map[string]int{"present": 0, "pending_delete": 0, "unknown": 0}
	for _, hash := range hashes {
		status := "unknown"
		switch {
		case first[hash] || second[hash]:
			status = "present"
		case firstComplete && secondComplete && !unavailableHistory[hash]:
			if value, err := hex.DecodeString(hash); err == nil && len(value) == 20 {
				status = "pending_delete"
			}
		}
		counts[status]++
		records = append(records, seedPresenceRecord{Hash: hash, Scope: scope, Status: status, CheckedAt: now})
	}
	err = s.repo.DB().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "hash"}},
		UpdateAll: true,
	}).Create(&records).Error
	if err != nil {
		return presenceRecheckError("保存做种复核结果失败", http.StatusInternalServerError)
	}
	return map[string]any{
		"success": true, "checked": len(hashes), "found": counts["present"],
		"pending_delete": counts["pending_delete"], "unknown": counts["unknown"], "remaining": remaining,
	}, http.StatusOK
}

func presenceRecheckError(message string, status int) (map[string]any, int) {
	return map[string]any{"success": false, "error": message}, status
}

// presenceCandidates 按哈希去重并优先选择未复核、最久未复核的缓存缺口。手动复核传零时间。
func (s *CrossSeedService) presenceCandidates(ctx context.Context, scope string, dueAt time.Time) ([]string, int64, error) {
	query := `
		FROM seed_parameters sp LEFT JOIN cross_seed_presence cp ON cp.hash = LOWER(TRIM(sp.hash)) AND cp.scope = ?
		LEFT JOIN (
		    SELECT DISTINCT LOWER(TRIM(hash)) AS hash FROM torrents WHERE COALESCE(is_hidden, 0) = 0
		) live ON live.hash = LOWER(TRIM(sp.hash))
		WHERE TRIM(COALESCE(sp.hash, '')) <> '' AND live.hash IS NULL
	`
	args := []any{scope}
	if !dueAt.IsZero() {
		query += ` AND (cp.checked_at IS NULL
			OR (cp.status = 'unknown' AND cp.checked_at <= ?)
			OR (cp.status <> 'unknown' AND cp.checked_at <= ?))`
		args = append(args, dueAt.Add(-presenceUnknownRetry).UnixMilli(), dueAt.Add(-presenceConfirmedRefresh).UnixMilli())
	}
	db := s.repo.DB().WithContext(ctx)
	var rows []struct{ Hash string }
	err := db.Raw("SELECT LOWER(TRIM(sp.hash)) AS hash "+query+
		" GROUP BY LOWER(TRIM(sp.hash)) ORDER BY COALESCE(MAX(cp.checked_at), 0), LOWER(TRIM(sp.hash)) LIMIT ?", append(args, presenceBatchSize)...).Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	hashes := make([]string, 0, len(rows))
	for _, row := range rows {
		hashes = append(hashes, row.Hash)
	}
	var total int64
	if len(rows) == presenceBatchSize {
		err = db.Raw("SELECT COUNT(DISTINCT LOWER(TRIM(sp.hash))) "+query, args...).Scan(&total).Error
	}
	return hashes, max(0, total-int64(len(rows))), err
}

// presenceUnavailableHistory 保留曾出现于停用或移除下载器、且当前没有正证据的种子。
func (s *CrossSeedService) presenceUnavailableHistory(ctx context.Context, hashes []string, enabled map[string]bool) (map[string]bool, error) {
	blocked := make(map[string]bool)
	if len(hashes) == 0 {
		return blocked, nil
	}
	var rows []struct {
		Hash         string
		DownloaderID string
	}
	err := s.repo.DB().WithContext(ctx).Raw(`SELECT LOWER(TRIM(hash)) AS hash, downloader_id
		FROM torrents WHERE LOWER(TRIM(hash)) IN ?`, hashes).Scan(&rows).Error
	for _, row := range rows {
		if !enabled[row.DownloaderID] {
			blocked[row.Hash] = true
		}
	}
	return blocked, err
}

func lookupSeedPresence(ctx context.Context, downloaders presenceDownloaders, hashes []string) (map[string]bool, bool) {
	found := make(map[string]bool)
	if len(hashes) == 0 {
		return found, downloaders.complete
	}
	type response struct {
		hashes map[string]bool
		err    error
	}
	results := make([]response, len(downloaders.clients))
	var group errgroup.Group
	group.SetLimit(4)
	for index, downloader := range downloaders.clients {
		group.Go(func() error {
			items, err := downloader.FindTorrentHashes(ctx, hashes)
			results[index] = response{hashes: items, err: err}
			return nil
		})
	}
	_ = group.Wait()
	complete := downloaders.complete
	for _, result := range results {
		if result.err != nil {
			complete = false
			continue
		}
		for _, hash := range hashes {
			present, known := result.hashes[hash]
			if !known {
				complete = false
			}
			if present {
				found[hash] = true
			}
		}
	}
	return found, complete
}
