package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

const (
	// AutomationSourceTagUnstarted 表示源种尚未进入转种阶段。
	AutomationSourceTagUnstarted = "未转种"
	// AutomationSourceTagInProgress 表示源种的目标站尚未全部转种成功。
	AutomationSourceTagInProgress = "正在转种"
	// AutomationSourceTagCompleted 表示源种的目标站已全部转种成功。
	AutomationSourceTagCompleted = "完成转种"

	automationLegacySourceDisplayTag = "自动转种"
)

var errAutomationSourceIdentity = errors.New("qB 未确认自动转种源任务的身份")

// WithAutomationTagContext 限制本轮标签整理的 qB 请求时长，不改变原下载器。
func (d Downloader) WithAutomationTagContext(ctx context.Context) Downloader {
	d.automationTagContext = ctx
	return d
}

// ReadAutomationSourceReceipt 从精确匹配的 qB 源种和专用标签获取添加时间。
// 未找到源种或专用标签时返回零值，路径或添加时间无法核实时返回错误。此方法只读。
func (d Downloader) ReadAutomationSourceReceipt(hash, taskID, savePath string) (int64, error) {
	hash = strings.ToLower(hash)
	marker, origin := automationSourceOwnershipTag(taskID), automationDuplicatePath(savePath)
	if marker == "" || origin == "" || !automationSourceHash.MatchString(hash) {
		return 0, errAutomationSourceIdentity
	}
	c, err := d.automationQB()
	if err != nil {
		return 0, err
	}
	defer c.client.CloseIdleConnections()
	rows, err := automationDuplicateRows(c, hash)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 || !rows[0].hasTag(marker) {
		return 0, nil
	}
	row := rows[0]
	if row.AddedOn <= 0 || automationDuplicatePath(row.SavePath) != origin {
		return 0, errAutomationSourceIdentity
	}
	return row.AddedOn, nil
}

// ReadAutomationSourceCompletion 只读确认完整源种实例及添加时间。
// 已保存添加时间时以该回执为准，否则需要当前种子仍有此任务的专用标签。
func (d Downloader) ReadAutomationSourceCompletion(hash, taskID, savePath string, expectedAddedOn int64) (int64, error) {
	hash = strings.ToLower(hash)
	marker, origin := automationSourceOwnershipTag(taskID), automationDuplicatePath(savePath)
	if origin == "" || expectedAddedOn < 0 || !automationSourceHash.MatchString(hash) || (expectedAddedOn == 0 && marker == "") {
		return 0, errAutomationSourceIdentity
	}
	c, err := d.automationQB()
	if err != nil {
		return 0, err
	}
	defer c.client.CloseIdleConnections()
	rows, err := automationDuplicateRows(c, hash)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	row := rows[0]
	if row.AddedOn <= 0 || !row.matchesSourceOwnership(marker, expectedAddedOn) || automationDuplicatePath(row.SavePath) != origin {
		return 0, errAutomationSourceIdentity
	}
	if !row.readyForCleanup() {
		return 0, nil
	}
	return row.AddedOn, nil
}

// NormalizeAutomationSourceTags 同步已登记源种的转种状态标签，清理它的临时标记。
// 保留其他种子和标签，只有确认标记已无引用才删除全局标签。每次写入由调用方重新授权。
// 添加时间为零时只检查和清理无引用的全局标签，允许省略状态标签。
func (d Downloader) NormalizeAutomationSourceTags(hash, taskID, savePath string, addedOn int64, statusTag string) error {
	if statusTag != "" || addedOn != 0 {
		switch statusTag {
		case AutomationSourceTagUnstarted, AutomationSourceTagInProgress, AutomationSourceTagCompleted:
		default:
			return errors.New("无效的自动转种源任务状态标签")
		}
	}
	hash = strings.ToLower(hash)
	marker, origin := automationSourceOwnershipTag(taskID), automationDuplicatePath(savePath)
	if d.effectGuard == nil || addedOn < 0 || marker == "" || origin == "" || !automationSourceHash.MatchString(hash) {
		return errAutomationSourceIdentity
	}
	c, err := d.automationQB()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	if addedOn > 0 {
		if err := normalizeAutomationTorrentTag(c, hash, marker, origin, addedOn, statusTag); err != nil {
			return err
		}
	}
	return pruneAutomationSourceTag(c, marker)
}

// normalizeAutomationTorrentTag 先核实新状态标签，再移除同一实例上的旧状态和本任务标记。
func normalizeAutomationTorrentTag(c *qbClient, hash, marker, origin string, addedOn int64, statusTag string) error {
	row, err := automationSourceInstance(c, hash, origin, addedOn)
	if err != nil {
		return err
	}
	if !row.hasTag(statusTag) {
		if err := postAutomationTag(c, "torrents/addTags", url.Values{"hashes": {hash}, "tags": {statusTag}}); err != nil {
			return err
		}
		row, err = automationSourceInstance(c, hash, origin, addedOn)
		if err != nil {
			return err
		}
		if !row.hasTag(statusTag) {
			return errors.New("qB 未确认自动转种状态标签")
		}
	}
	stale := staleAutomationSourceTags(row, marker, statusTag)
	if len(stale) == 0 {
		return nil
	}
	if err := postAutomationTag(c, "torrents/removeTags", url.Values{"hashes": {hash}, "tags": {strings.Join(stale, ",")}}); err != nil {
		return err
	}
	row, err = automationSourceInstance(c, hash, origin, addedOn)
	if err != nil {
		return err
	}
	if !row.hasTag(statusTag) || len(staleAutomationSourceTags(row, marker, statusTag)) != 0 {
		return errors.New("qB 未确认自动转种标签替换")
	}
	return nil
}

func staleAutomationSourceTags(row *automationDuplicateTorrent, marker, statusTag string) []string {
	var stale []string
	for _, tag := range []string{marker, automationLegacySourceDisplayTag, AutomationSourceTagUnstarted, AutomationSourceTagInProgress, AutomationSourceTagCompleted} {
		if tag != statusTag && row.hasTag(tag) {
			stale = append(stale, tag)
		}
	}
	return stale
}

// automationSourceInstance 根据已登记的添加时间和保存路径复核同一哈希的 qB 实例。
func automationSourceInstance(c *qbClient, hash, origin string, addedOn int64) (*automationDuplicateTorrent, error) {
	rows, err := automationDuplicateRows(c, hash)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errAutomationSourceIdentity
	}
	row := &rows[0]
	if row.AddedOn != addedOn || automationDuplicatePath(row.SavePath) != origin {
		return nil, errAutomationSourceIdentity
	}
	return row, nil
}

// pruneAutomationSourceTag 只清理无任何种子引用的指定临时标签。
func pruneAutomationSourceTag(c *qbClient, marker string) error {
	tags, err := automationSourceTags(c)
	if err != nil {
		return err
	}
	body, err := c.Get("torrents/info", url.Values{"tag": {marker}})
	var rows []automationDuplicateTorrent
	if err != nil || json.Unmarshal(body, &rows) != nil || rows == nil || len(rows) != 0 {
		return errors.New("qB 未确认自动转种临时标签无引用")
	}
	if !slices.Contains(tags, marker) {
		return nil
	}
	if err := postAutomationTag(c, "torrents/deleteTags", url.Values{"tags": {marker}}); err != nil {
		return err
	}
	tags, err = automationSourceTags(c)
	if err != nil || slices.Contains(tags, marker) {
		return errors.New("qB 未确认全局临时标签已清理")
	}
	return nil
}

// automationSourceTags 读取 qB 全局标签。非法响应不能视为空列表。
func automationSourceTags(c *qbClient) ([]string, error) {
	body, err := c.Get("torrents/tags", nil)
	var tags []string
	if err != nil || json.Unmarshal(body, &tags) != nil || tags == nil {
		return nil, errors.New("qB 未确认全局标签列表")
	}
	return tags, nil
}

// postAutomationTag 经下载器授权检查提交指定标签写入。调用方仍需读取结果核实。
func postAutomationTag(c *qbClient, endpoint string, form url.Values) error {
	reply, err := c.PostForm(endpoint, form)
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(reply)) {
	case "", "Ok", "Ok.":
		return nil
	default:
		return errors.New("qB 未确认标签修改请求")
	}
}
