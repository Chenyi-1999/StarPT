package migrationflow

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/repository"
)

// automationSourceCopy 只处理插件写入的本任务私有原种。删除前重验路径、文件身份、哈希、大小和来源。
// 已确认 qB 清理后允许副本已消失，兼容在移除副本与提交防重记录之间中断的请求。
func automationSourceCopy(owner repository.AutomationTask, remove bool) ([]byte, []string, error) {
	unsafe := errors.New("无法核实插件原种副本的路径、归属或来源")
	dir := filepath.Join(config.ResolveRuntimePaths().DataDir, "automation", "torrents")
	file := owner.TorrentPath
	if owner.ID == "" || strings.ContainsAny(owner.ID, "/\\:") || file != filepath.Join(dir, owner.ID+".torrent") || !filepath.IsAbs(file) {
		return nil, nil, unsafe
	}
	if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
		return nil, nil, unsafe
	}
	old, err := os.Lstat(file)
	if remove && os.IsNotExist(err) {
		return nil, nil, nil
	}
	var frozen automationSnapshot
	if err != nil || !old.Mode().IsRegular() || !monthlyStorageSingleLink(file, old) ||
		json.Unmarshal([]byte(owner.Snapshot), &frozen) != nil || frozen.Source.ID != owner.Source {
		return nil, nil, unsafe
	}
	raw, urls, err := monthlyTorrentEvidence(file, owner.InfoHash, owner.Size, frozen.Source)
	if err != nil || len(urls) == 0 {
		return nil, nil, unsafe
	}
	if remove {
		current, err := os.Lstat(file)
		if err != nil || !os.SameFile(old, current) || !monthlyStorageSingleLink(file, current) || os.Remove(file) != nil {
			return nil, nil, unsafe
		}
	}
	return raw, urls, nil
}
