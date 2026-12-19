package downloaderclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// MonthlyCleanupTorrent 是一个源种或目标种在 qB 中的归属与保种回执。
// 异哈希目标种使用已核实的添加时间，或使用旧发布回执提供的窄时间窗。
// 源种使用已核实的添加时间或其专用归属标签。
// TrackerURLs 与 Files 来自冻结种子，分别用于核验站点和原始相对文件路径、大小。
type MonthlyCleanupTorrent struct {
	Hash         string
	SavePath     string
	TaskID       string
	AddedOn      int64
	LegacyAfter  int64
	LegacyBefore int64
	TrackerURLs  []string
	Files        map[string]int64
	LocalPath    func(string) string `json:"-"`
}

// MonthlyCleanupSkip 表示删除授权前已确认不能继续清理。原因可以直接公开。
type MonthlyCleanupSkip struct {
	Reason string
}

func (e *MonthlyCleanupSkip) Error() string { return e.Reason }

// DeleteAutomationMonthGroup 核对整个源组的归属、保种时间、Tracker 和内容路径。
// authorize 在发送请求前冻结台账并复核其他下载器。仅发送一次整组删除文件请求。
func (d Downloader) DeleteAutomationMonthGroup(ctx context.Context, group []MonthlyCleanupTorrent, minSeedSeconds int64, authorize func(contentPaths []string) error) error {
	if len(group) == 0 || minSeedSeconds <= 0 || authorize == nil {
		return &MonthlyCleanupSkip{Reason: "月度清理缺少有效任务、保种期限或授权"}
	}
	hashes := make([]string, 0, len(group))
	wanted := make(map[string]bool, len(group))
	for _, item := range group {
		hash := strings.ToLower(item.Hash)
		if !automationSourceHash.MatchString(hash) || wanted[hash] {
			return &MonthlyCleanupSkip{Reason: "月度清理存在无效或重复的 qB 种子哈希"}
		}
		if len(item.Files) == 0 {
			return &MonthlyCleanupSkip{Reason: "缺少原种文件清单"}
		}
		hashes = append(hashes, hash)
		wanted[hash] = true
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return &MonthlyCleanupSkip{Reason: "无法认证或连接 qB 下载器"}
	}
	defer client.client.CloseIdleConnections()
	contents, err := inspectMonthlyCleanupGroup(client, group, hashes, wanted, minSeedSeconds)
	if err != nil {
		return &MonthlyCleanupSkip{Reason: err.Error()}
	}
	return postAutomationDeletion(client, strings.Join(hashes, "|"), func() error {
		if ctx.Err() != nil {
			return &MonthlyCleanupSkip{Reason: "qB 核对已超时或停止"}
		}
		if d.effectGuard != nil && d.effectGuard() != nil {
			return &MonthlyCleanupSkip{Reason: "月度清理的执行授权已改变"}
		}
		return authorize(contents)
	})
}

// inspectMonthlyCleanupGroup 先核对同组成员，再用最新清单核对外部引用。
// 检查清单在查阅外部文件时发生的新增、变更和移动，收敛到同一组身份和内容路径。
func inspectMonthlyCleanupGroup(client *qbClient, group []MonthlyCleanupTorrent, hashes []string, wanted map[string]bool, minSeedSeconds int64) ([]string, error) {
	rows, err := monthlyCleanupRows(client, "")
	if err != nil {
		return nil, errors.New("无法核对 qB 种子清单")
	}
	byHash, err := indexMonthlyCleanupRows(rows)
	if err != nil {
		return nil, err
	}
	contents := make([]string, 0, len(group))
	for i, item := range group {
		row, ok := byHash[hashes[i]]
		if !ok {
			return nil, errors.New("qB 中缺少同组种子，无法确认残留数据的归属")
		}
		content, err := verifyMonthlyCleanupTorrent(client, row, item, minSeedSeconds)
		if err != nil {
			return nil, err
		}
		contents = append(contents, content)
	}
	rows, err = monthlyCleanupRows(client, "")
	if err != nil {
		return nil, errors.New("无法重新核对 qB 种子清单")
	}
	checked, err := indexMonthlyCleanupRows(rows)
	if err != nil {
		return nil, err
	}
	if err := verifyMonthlyCleanupExternalFiles(client, rows, wanted, contents, group); err != nil {
		return nil, err
	}
	errChanged := errors.New("qB 种子清单、归属或保存路径在检查期间已改变")
	for i, item := range group {
		row := checked[hashes[i]]
		if !sameMonthlyCleanupLocation(byHash[hashes[i]], row) {
			return nil, errChanged
		}
		if _, err := verifyMonthlyCleanupTorrent(client, row, item, minSeedSeconds); err != nil {
			return nil, err
		}
	}
	finalRows, err := monthlyCleanupRows(client, "")
	if err != nil {
		return nil, errors.New("无法在删除前复核 qB 种子清单")
	}
	final, err := indexMonthlyCleanupRows(finalRows)
	if err != nil {
		return nil, err
	}
	if len(final) != len(checked) {
		return nil, errChanged
	}
	for hash, before := range checked {
		if after, ok := final[hash]; !ok || !sameMonthlyCleanupLocation(before, after) {
			return nil, errChanged
		}
	}
	for i, item := range group {
		before, after := byHash[hashes[i]], final[hashes[i]]
		content, err := monthlyCleanupTorrentPath(after, item, minSeedSeconds)
		if err != nil {
			return nil, err
		}
		if !sameMonthlyCleanupLocation(before, after) || content != contents[i] {
			return nil, errChanged
		}
	}
	return contents, nil
}

// sameMonthlyCleanupLocation 核对足以影响共享文件判断的 qB 身份和位置字段。
func sameMonthlyCleanupLocation(a, b automationDuplicateTorrent) bool {
	return a.AddedOn == b.AddedOn && a.SavePath == b.SavePath &&
		a.ContentPath == b.ContentPath && a.DownloadPath == b.DownloadPath &&
		b.State != "" && b.State != "moving" && b.State != "unknown"
}

// monthlyCleanupRows 读取完整 qB 种子清单或按组回查，所有读回都要求重新验证缓存。
func monthlyCleanupRows(client *qbClient, hashes string) ([]automationDuplicateTorrent, error) {
	var params url.Values
	if hashes != "" {
		params = url.Values{"hashes": {hashes}}
	}
	body, err := monthlyCleanupGetFresh(client, "torrents/info", params)
	var rows []automationDuplicateTorrent
	if err != nil || json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, errors.New("无法读取完整的 qB 种子清单")
	}
	return rows, nil
}

// monthlyCleanupGetFresh 读取清理证据时显式要求缓存重新验证并避免存储响应。
func monthlyCleanupGetFresh(client *qbClient, endpoint string, params url.Values) ([]byte, error) {
	errRead := errors.New("无法读取 qB 核验信息")
	address := client.host + "/api/v2/" + endpoint
	if len(params) > 0 {
		address += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(client.requestContext(), http.MethodGet, address, nil)
	if err != nil {
		return nil, errRead
	}
	req.Header.Set("Referer", client.host)
	req.Header.Set("Cache-Control", "no-cache, no-store")
	resp, err := client.client.Do(req)
	if err != nil {
		return nil, errRead
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errRead
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errRead
	}
	return body, nil
}

// indexMonthlyCleanupRows 拒绝空身份和重复身份，兼容不属于自动转种组的 v2 哈希。
func indexMonthlyCleanupRows(rows []automationDuplicateTorrent) (map[string]automationDuplicateTorrent, error) {
	index := make(map[string]automationDuplicateTorrent, len(rows))
	for _, row := range rows {
		hash := strings.ToLower(row.Hash)
		decoded, err := hex.DecodeString(hash)
		if err != nil || len(decoded) != 20 && len(decoded) != 32 {
			return nil, errors.New("qB 清单存在身份不明的种子")
		}
		if _, exists := index[hash]; exists {
			return nil, errors.New("qB 清单返回重复的种子身份")
		}
		index[hash] = row
	}
	return index, nil
}

// verifyMonthlyCleanupTorrent 核对同组成员的回执与当前 qB 状态，返回可供外部共享检查的内容路径。
func verifyMonthlyCleanupTorrent(client *qbClient, row automationDuplicateTorrent, item MonthlyCleanupTorrent, minSeedSeconds int64) (string, error) {
	content, err := monthlyCleanupTorrentPath(row, item, minSeedSeconds)
	if err != nil {
		return "", err
	}
	if err := verifyMonthlyCleanupTrackers(client, row.Hash, item.TrackerURLs); err != nil {
		return "", err
	}
	if _, err := monthlyCleanupFiles(client, row.Hash, item.Files); err != nil {
		return "", err
	}
	return content, nil
}

// monthlyCleanupTorrentPath 核对当前身份及静态清理条件，无额外 qB 请求。
func monthlyCleanupTorrentPath(row automationDuplicateTorrent, item MonthlyCleanupTorrent, minSeedSeconds int64) (string, error) {
	origin, content := automationDuplicatePath(item.SavePath), automationDuplicatePath(row.ContentPath)
	if !monthlyCleanupOwnsTorrent(row, item) {
		return "", errors.New("qB 未确认同组种子的归属")
	}
	if origin == "" || origin == "/" || automationDuplicatePath(row.SavePath) != origin ||
		content == "" || content == origin || !automationDuplicateWithin(content, origin) ||
		row.AutoManaged == nil || *row.AutoManaged ||
		row.DownloadPath != "" && automationDuplicatePath(row.DownloadPath) != origin {
		return "", errors.New("qB 同组种子的保存路径未确认或已改变")
	}
	for name, size := range item.Files {
		root, _, _ := strings.Cut(name, "/")
		if !monthlyCleanupRelativePath(name) || size < 0 || path.Join(origin, root) != content {
			return "", errors.New("qB 内容路径与原种文件布局不符")
		}
	}
	switch row.State {
	case "uploading", "stalledUP", "forcedUP", "queuedUP", "pausedUP", "stoppedUP":
	default:
		return "", errors.New("qB 同组种子仍在下载、校验或状态不明")
	}
	if !row.readyForCleanup() {
		return "", errors.New("qB 同组种子尚未完整下载")
	}
	if row.SeedingTime == nil || *row.SeedingTime < minSeedSeconds {
		return "", errors.New("qB 同组种子的实际做种时长未达标")
	}
	if monthlyCleanupProtectedTags(row.Tags) {
		return "", errMonthlyCleanupTrackerProtection
	}
	return content, nil
}

// monthlyCleanupOwnsTorrent 按冻结回执核对添加时间或源任务专用标签。
// 旧目标只允许使用上层已核验的闭区间，源种无法由旧目标窗口证明归属。
func monthlyCleanupOwnsTorrent(row automationDuplicateTorrent, item MonthlyCleanupTorrent) bool {
	if row.AddedOn <= 0 {
		return false
	}
	if item.LegacyAfter != 0 || item.LegacyBefore != 0 {
		return item.TaskID == "" && item.AddedOn == 0 &&
			item.LegacyAfter > 0 && item.LegacyBefore >= item.LegacyAfter &&
			item.LegacyBefore-item.LegacyAfter <= 3600 &&
			row.AddedOn >= item.LegacyAfter && row.AddedOn <= item.LegacyBefore
	}
	marker := automationSourceOwnershipTag(item.TaskID)
	return (item.AddedOn > 0 || marker != "") && row.matchesSourceOwnership(marker, item.AddedOn)
}

var errMonthlyCleanupTrackerProtection = errors.New("存在保种保护标记或站点保种要求未满足")

// monthlyCleanupProtectedTags 识别明确的保护标签，避免把普通状态描述当作保护标签。
func monthlyCleanupProtectedTags(tags string) bool {
	for _, tag := range strings.Split(tags, ",") {
		switch strings.ToLower(strings.TrimSpace(tag)) {
		case "h&r", "hnr", "h & r", "hit and run", "hit-and-run", "保种", "保种保护", "保种未达标", "保种未完成",
			"禁止删除", "禁止清理", "勿删", "no-delete", "keep-seeding", "do not delete":
			return true
		}
	}
	return false
}

// verifyMonthlyCleanupTrackers 对照冻结地址核实 qB 报告的完整 Tracker 集合，避免删除其他站点的辅种。
// 不访问 Tracker，也不把含凭据的地址放入错误。
func verifyMonthlyCleanupTrackers(client *qbClient, hash string, tracked []string) error {
	errUnknown := errors.New("qB Tracker 状态不明或与原站点记录不符")
	expected := make(map[string]bool, len(tracked))
	for _, raw := range tracked {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
			u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "udp" {
			return errUnknown
		}
		expected[raw] = true
	}
	if len(expected) == 0 {
		return errUnknown
	}
	body, err := monthlyCleanupGetFresh(client, "torrents/trackers", url.Values{"hash": {hash}})
	var rows []struct {
		URL     string `json:"url"`
		Status  *int   `json:"status"`
		Message string `json:"msg"`
	}
	if err != nil || json.Unmarshal(body, &rows) != nil {
		return errUnknown
	}
	seen := make(map[string]bool, len(expected))
	for _, row := range rows {
		switch row.URL {
		case "** [DHT] **", "** [PeX] **", "** [LSD] **":
			if row.Status == nil || *row.Status != 0 {
				return errUnknown
			}
			continue
		}
		msg := strings.ToLower(strings.TrimSpace(row.Message))
		for _, marker := range []string{"hit and run", "hit-and-run", "h&r pending", "hnr pending", "insufficient seeding", "minimum seeding time not met",
			"保种未满", "保种未达标", "保种时间不足", "保种要求未满足", "禁止退种", "禁止删除"} {
			if strings.Contains(msg, marker) {
				return errMonthlyCleanupTrackerProtection
			}
		}
		// 2 表示 Tracker 正常工作。未联系、正在更新或报告异常时留待后续复核。
		if !expected[row.URL] || row.Status == nil || *row.Status != 2 {
			return errUnknown
		}
		seen[row.URL] = true
	}
	if len(seen) != len(expected) {
		return errUnknown
	}
	return nil
}

// AutomationMonthGroupRemoved 同一下载器只读回查组内所有哈希。
// 无法读取完整回执时不确认移除，外层据此保留待核对记录。
func (d Downloader) AutomationMonthGroupRemoved(ctx context.Context, hashes []string) (bool, error) {
	if len(hashes) == 0 {
		return false, errors.New("缺少月度清理回查的种子哈希")
	}
	ordered := make([]string, 0, len(hashes))
	wanted := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		hash = strings.ToLower(hash)
		if !automationSourceHash.MatchString(hash) || wanted[hash] {
			return false, errors.New("月度清理回查存在无效或重复的种子哈希")
		}
		ordered = append(ordered, hash)
		wanted[hash] = true
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return false, err
	}
	defer client.client.CloseIdleConnections()
	rows, err := monthlyCleanupRows(client, strings.Join(ordered, "|"))
	if err != nil {
		return false, errors.New("无法核对 qB 同组种子是否已移除")
	}
	index, err := indexMonthlyCleanupRows(rows)
	if err != nil {
		return false, err
	}
	for hash := range index {
		if !wanted[hash] {
			return false, errors.New("qB 返回与本组无关的种子")
		}
	}
	return len(rows) == 0, nil
}
