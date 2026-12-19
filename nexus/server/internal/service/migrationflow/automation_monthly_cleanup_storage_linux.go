package migrationflow

import (
	"os"
	"syscall"
)

// monthlyStorageSingleLink 核对 Linux 文件没有其他硬链接。文件系统缺少该信息时跳过。
func monthlyStorageSingleLink(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
