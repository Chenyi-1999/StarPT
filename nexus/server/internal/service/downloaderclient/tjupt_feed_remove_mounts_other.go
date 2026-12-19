//go:build !linux

package downloaderclient

// tjuptStorageMounts 在非 Linux 系统上由调用方的路径映射确认挂载。
func tjuptStorageMounts() ([]string, error) { return nil, nil }
