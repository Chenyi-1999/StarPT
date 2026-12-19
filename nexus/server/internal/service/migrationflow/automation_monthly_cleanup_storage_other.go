//go:build !linux && !windows

package migrationflow

import "os"

// monthlyStorageSingleLink 当前系统缺少经过验证的硬链接计数，跳过自动删除。
func monthlyStorageSingleLink(_ string, _ os.FileInfo) bool {
	return false
}
