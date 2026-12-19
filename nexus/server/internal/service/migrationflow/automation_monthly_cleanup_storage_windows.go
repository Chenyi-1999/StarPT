package migrationflow

import (
	"os"
	"syscall"
)

// monthlyStorageSingleLink 读取同一个 Windows 文件实例的链接计数。
func monthlyStorageSingleLink(file string, info os.FileInfo) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	var identity syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &identity) == nil && identity.NumberOfLinks == 1
}
