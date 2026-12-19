package downloaderclient

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

var errAutomationTargetIdentity = errors.New("qB 未确认自动转种目标种子的归属")

// AutomationTargetOwnershipTag 返回目标种子新添加时的专用回执标签。
// 已有种子不可补写此标签。
func AutomationTargetOwnershipTag(taskID string) string {
	if !automationSourceTaskID.MatchString(taskID) {
		return ""
	}
	return "starpt-target-" + taskID
}

// ReadAutomationTargetReceipt 只读获取精确目标种子的添加时间。缺少专用标签时返回零值。
func (d Downloader) ReadAutomationTargetReceipt(ctx context.Context, hash, taskID, savePath string) (int64, error) {
	hash = strings.ToLower(hash)
	marker, origin := AutomationTargetOwnershipTag(taskID), automationDuplicatePath(savePath)
	if marker == "" || origin == "" || !automationSourceHash.MatchString(hash) {
		return 0, errAutomationTargetIdentity
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return 0, err
	}
	defer client.client.CloseIdleConnections()
	rows, err := automationDuplicateRows(client, hash)
	if err != nil || len(rows) == 0 || !rows[0].hasTag(marker) {
		return 0, err
	}
	row := rows[0]
	if row.AddedOn <= 0 || automationDuplicatePath(row.SavePath) != origin {
		return 0, errAutomationTargetIdentity
	}
	return row.AddedOn, nil
}

// NormalizeAutomationTargetReceipt 只清理已登记的同一目标种子上的专用标签。
// 每次写入由调用方重新授权，其他标签及其他种子保持原状。
func (d Downloader) NormalizeAutomationTargetReceipt(ctx context.Context, hash, taskID, savePath string, addedOn int64) error {
	hash = strings.ToLower(hash)
	marker, origin := AutomationTargetOwnershipTag(taskID), automationDuplicatePath(savePath)
	if d.effectGuard == nil || addedOn <= 0 || marker == "" || origin == "" || !automationSourceHash.MatchString(hash) {
		return errAutomationTargetIdentity
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return err
	}
	defer client.client.CloseIdleConnections()
	row, err := automationSourceInstance(client, hash, origin, addedOn)
	if err != nil {
		return errAutomationTargetIdentity
	}
	if !row.hasTag(marker) {
		return nil
	}
	if err := postAutomationTag(client, "torrents/removeTags", url.Values{"hashes": {hash}, "tags": {marker}}); err != nil {
		return err
	}
	row, err = automationSourceInstance(client, hash, origin, addedOn)
	if err != nil || row.hasTag(marker) {
		return errors.New("qB 未确认目标种子的专用标签已移除")
	}
	return nil
}
