package migrationflow

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

// monthlyStorageSafe 核对整个源组在服务端可见的实际文件。源与目标可以分开保存。
// 只读配置和文件元数据。任何文件归属或位置无法核实时，整组不继续清理。
func monthlyStorageSafe(config map[string]any, downloaderID string, items []downloaderclient.MonthlyCleanupTorrent) bool {
	if strings.TrimSpace(downloaderID) == "" || len(items) == 0 {
		return false
	}
	for _, item := range items {
		remote := strings.TrimRight(item.SavePath, "/")
		if !path.IsAbs(remote) || path.Clean(remote) != remote || !monthlyStoragePathText(remote) || len(item.Files) == 0 {
			return false
		}
		origin := filepath.Clean(downloaderclient.TranslateDownloaderPath(config, downloaderID, remote))
		if !filepath.IsAbs(origin) || filepath.Dir(origin) == origin {
			return false
		}
		for name, size := range item.Files {
			if size < 0 || name == "" || name == "." || name == ".." || strings.HasPrefix(name, "../") ||
				path.IsAbs(name) || path.Clean(name) != name || !monthlyStoragePathText(name) {
				return false
			}
			local := filepath.Join(origin, filepath.FromSlash(name))
			mapped := downloaderclient.TranslateDownloaderPath(config, downloaderID, path.Join(remote, name))
			if filepath.Clean(mapped) != local || !monthlyStorageFileSafe(local, size) {
				return false
			}
		}
	}
	return true
}

func monthlyStoragePathText(value string) bool {
	return strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\\:\x00\r\n")
}

// monthlyStorageFileSafe 检查整条本地路径的文件类型，不通过符号链接核对数据。
func monthlyStorageFileSafe(file string, size int64) bool {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return false
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	current, err := os.Lstat(file)
	return err == nil && current.Mode().IsRegular() && current.Size() == size &&
		os.SameFile(info, current) && monthlyStorageSingleLink(file, current)
}
