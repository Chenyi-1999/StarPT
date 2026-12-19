package migrationflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

// tjuptCleanupStorage 只在实际挂载中解析 qB 路径，避免把服务容器自己的同名文件当作下载数据。
// 挂载表不可读或路径越界时不提供本地文件证明。
func tjuptCleanupStorage(root map[string]any, id, savePath string) downloaderclient.TjuptCleanupStorage {
	raw, _ := os.ReadFile("/proc/self/mountinfo")
	mounts := tjuptFileMounts(string(raw))
	return downloaderclient.TjuptCleanupStorage{
		SavePath:   savePath,
		SingleLink: monthlyStorageSingleLink,
		LocalPath: func(remote string) string {
			local := downloaderclient.TranslateDownloaderPath(root, id, remote)
			if !filepath.IsAbs(local) || filepath.Clean(local) != local {
				return ""
			}
			for _, mount := range mounts {
				if local == mount || strings.HasPrefix(local, mount+"/") {
					return local
				}
			}
			return ""
		},
	}
}

// tjuptFileMounts 提取可见的数据卷，排除根文件系统、系统目录与 StarPT 自身配置。
func tjuptFileMounts(info string) []string {
	var mounts []string
	for _, line := range strings.Split(info, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		mount := strings.ReplaceAll(fields[4], `\040`, " ")
		if !strings.HasPrefix(mount, "/") || mount == "/" || strings.Contains(mount, `\`) {
			continue
		}
		top, _, _ := strings.Cut(mount[1:], "/")
		switch top {
		case "proc", "sys", "dev", "etc", "app", "run", "boot", "usr", "bin", "sbin", "lib", "lib64":
			continue
		}
		mounts = append(mounts, mount)
	}
	return mounts
}

// removalScope 将授权绑定到已选择下载器、保存路径与目录映射，不信任客户端的摘要。
func (f *TjuptFeed) removalScope(s TjuptFeedSettings) string {
	d, err := f.plugin.downloader(s.DownloaderID)
	if err != nil {
		return ""
	}
	root := f.plugin.cfg.Get()
	mappings, err := json.Marshal(root["downloaders"])
	if err != nil {
		return ""
	}
	return tjuptFeedDigest(d.ID, d.Host, d.Username, s.SavePath, string(mappings))
}

func (f *TjuptFeed) filesConfirmed(s TjuptFeedSettings) bool {
	return s.CleanupFilesConfirmed && s.CleanupFileScope != "" && s.CleanupFileScope == f.removalScope(s)
}

// tjuptPayloadAbsent 只读复核未确认的删除。卸载、目录消失或同名文件仍在时保留待核对。
func tjuptPayloadAbsent(storage downloaderclient.TjuptCleanupStorage, root string) bool {
	if storage.LocalPath == nil {
		return false
	}
	local := storage.LocalPath(root)
	if local == "" {
		return false
	}
	dir := filepath.Dir(local)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return false
	}
	parent, err := os.Lstat(dir)
	if err != nil || !parent.IsDir() {
		return false
	}
	for _, p := range []string{local, local + ".!qB"} {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false
		}
		entries, err := os.ReadDir(p)
		if err != nil || len(entries) != 0 {
			return false
		}
	}
	return true
}
