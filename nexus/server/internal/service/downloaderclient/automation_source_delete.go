package downloaderclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

// AutomationDeletionIdentity 绑定一次手动删除的 qB 地址与下载器标识，不持久化地址或凭据。
func (d Downloader) AutomationDeletionIdentity() string {
	identity := d.ID + "\n" + d.Type + "\n" + strings.TrimRight(normalizeHost(d.Host), "/")
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// DeleteAutomationSourceWithFiles 检查专用标签或已登记添加时间、原保存路径和 qB 清单。
// authorize 在发送唯一请求前冻结同源台账。只在 qB 明确接受删除文件的请求后返回成功。
func (d Downloader) DeleteAutomationSourceWithFiles(ctx context.Context, hash, taskID, expectedSavePath string, authorize func(string) error) error {
	tag := automationSourceOwnershipTag(taskID)
	hash = strings.ToLower(hash)
	origin := automationDuplicatePath(expectedSavePath)
	if authorize == nil || tag == "" || !automationSourceHash.MatchString(hash) || origin == "" || origin == "/" {
		return errors.New("缺少源种删除授权、哈希或保存路径")
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return err
	}
	rows, err := automationDuplicateRows(client, "")
	if err != nil {
		return err
	}
	content, err := automationSourceDeletePath(rows, hash, tag, origin, d.automationSourceAddedOn)
	if err != nil {
		return err
	}
	if err := verifyAutomationSourceDeleteFiles(client, rows, hash, origin, content); err != nil {
		return err
	}
	return postAutomationDeletion(client, hash, func() error {
		if d.effectGuard != nil {
			if err := d.effectGuard(); err != nil {
				return err
			}
		}
		return authorize(content)
	})
}

// postAutomationDeletion 验证 qB 状态码和完整回执，避免将请求中断当作空的成功响应。
func postAutomationDeletion(client *qbClient, hash string, guard func() error) error {
	form := url.Values{"hashes": {hash}, "deleteFiles": {"true"}}
	req, err := http.NewRequestWithContext(client.requestContext(), http.MethodPost, client.host+"/api/v2/torrents/delete", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", client.host)
	if err := guard(); err != nil {
		return err
	}
	resp, err := client.client.Do(req)
	if err != nil {
		return errors.New("未收到完整的 qB 删除回执")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return errors.New("qB 未确认删除文件请求")
	}
	const maxReceipt = 256
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReceipt+1))
	if err != nil || len(body) > maxReceipt {
		return errors.New("未收到完整的 qB 删除回执")
	}
	switch strings.TrimSpace(string(body)) {
	case "", "Ok", "Ok.":
		return nil
	}
	return errors.New("qB 未明确接受删除文件请求")
}

// AutomationSourceDeletionComplete 在已登记删除请求的同一 qB 上只读核对移除结果。
func (d Downloader) AutomationSourceDeletionComplete(ctx context.Context, hash string) (bool, error) {
	hash = strings.ToLower(hash)
	if !automationSourceHash.MatchString(hash) {
		return false, errors.New("源种哈希无效")
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return false, err
	}
	rows, err := automationDuplicateRows(client, hash)
	return err == nil && len(rows) == 0, err
}

// automationSourceDeletePath 返回独立且归属明确的内容路径。拒绝位置未知和可能共用文件的种子。
func automationSourceDeletePath(rows []automationDuplicateTorrent, hash, tag, origin string, addedOn int64) (string, error) {
	source := -1
	content := ""
	for i, row := range rows {
		if !strings.EqualFold(row.Hash, hash) {
			continue
		}
		if source != -1 || !row.matchesSourceOwnership(tag, addedOn) || row.AutoManaged == nil || *row.AutoManaged ||
			row.State == "" || slices.Contains([]string{"moving", "allocating", "checkingDL", "checkingUP", "checkingResumeData", "unknown", "metaDL", "forcedMetaDL"}, row.State) {
			return "", errors.New("qB 源种归属未确认或正在变更")
		}
		content = automationDuplicatePath(row.ContentPath)
		if automationDuplicatePath(row.SavePath) != origin || content == "" || content == origin || !automationDuplicateWithin(content, origin) ||
			(row.DownloadPath != "" && automationDuplicatePath(row.DownloadPath) != origin) {
			return "", errors.New("qB 源种数据路径不明确或已改变")
		}
		source = i
	}
	if source == -1 {
		return "", errors.New("qB 未找到源种，无法确认残留数据的归属")
	}
	foldedContent := strings.ToLower(content)
	for i, other := range rows {
		if i == source {
			continue
		}
		decoded, err := hex.DecodeString(other.Hash)
		if err != nil || (len(decoded) != 20 && len(decoded) != 32) || other.State == "moving" {
			return "", errors.New("qB 清单存在位置或身份未确认的其他种子")
		}
		location := automationDuplicatePath(other.ContentPath)
		if location == "" || !automationDuplicateWithin(location, automationDuplicatePath(other.SavePath)) {
			location = automationDuplicatePath(other.SavePath)
		}
		if location == "" || automationDuplicateOverlap(foldedContent, strings.ToLower(location)) {
			return "", errors.New("源数据可能与其他 qB 种子共用")
		}
		if other.DownloadPath != "" && other.DownloadPath != other.SavePath {
			temporary := automationDuplicatePath(other.DownloadPath)
			if temporary == "" || automationDuplicateOverlap(foldedContent, strings.ToLower(temporary)) {
				return "", errors.New("源数据可能与其他 qB 种子的临时目录共用")
			}
		}
	}
	return content, nil
}

// verifyAutomationSourceDeleteFiles 核验源文件路径，并检查在同一存储目录内可能重命名到源目录的其他种子。
func verifyAutomationSourceDeleteFiles(client *qbClient, rows []automationDuplicateTorrent, hash, origin, content string) error {
	files, err := automationDeletionFiles(client, hash, origin)
	if err != nil {
		return err
	}
	for _, file := range files {
		if !automationDuplicateWithin(file, content) {
			return errors.New("qB 源种文件超出已确认的内容路径")
		}
	}
	foldedContent := strings.ToLower(content)
	for _, row := range rows {
		savePath := automationDuplicatePath(row.SavePath)
		if strings.EqualFold(hash, row.Hash) || !automationDuplicateOverlap(foldedContent, strings.ToLower(savePath)) {
			continue
		}
		otherFiles, err := automationDeletionFiles(client, row.Hash, savePath)
		if err != nil {
			return errors.New("无法核对共用下载目录的其他 qB 文件")
		}
		for _, file := range otherFiles {
			if automationDuplicateOverlap(foldedContent, strings.ToLower(file)) {
				return errors.New("源数据正在被其他 qB 种子使用")
			}
		}
	}
	return nil
}

// automationDeletionFiles 读取同一 qB 哈希的文件清单，只接受位于绝对保存目录下的规范相对路径。
func automationDeletionFiles(client *qbClient, hash, savePath string) ([]string, error) {
	if savePath == "" {
		return nil, errors.New("qB 保存路径无效")
	}
	body, err := client.Get("torrents/files", url.Values{"hash": {hash}})
	var files []struct {
		Name string `json:"name"`
	}
	if err != nil || json.Unmarshal(body, &files) != nil || len(files) == 0 {
		return nil, errors.New("无法确认 qB 文件位置")
	}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		name := file.Name
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) || path.Clean(name) != name || strings.ContainsAny(name, "\\:\x00\r\n") {
			return nil, errors.New("qB 返回的文件不在已确认的保存目录下")
		}
		paths = append(paths, path.Join(savePath, name))
	}
	return paths, nil
}
