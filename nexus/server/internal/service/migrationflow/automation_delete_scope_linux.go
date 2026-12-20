package migrationflow

import (
	"fmt"
	"os"
	"syscall"
)

// automationDeleteScope 将回执绑定到真实保存目录，挂载被替换时不接受空目录作为删除证明。
func automationDeleteScope(identity, local string) string {
	info, err := os.Lstat(local)
	if err != nil || !info.IsDir() {
		return ""
	}
	stat := info.Sys().(*syscall.Stat_t)
	return tjuptFeedDigest(identity, local, fmt.Sprint(stat.Dev), fmt.Sprint(stat.Ino))
}
