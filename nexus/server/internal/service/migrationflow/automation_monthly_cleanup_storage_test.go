package migrationflow

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

func monthlyStorageTestMappings(entries ...map[string]any) map[string]any {
	return map[string]any{"downloaders": []map[string]any{{"id": "qb", "path_mappings": entries}}}
}

func monthlyStorageTestFile(t *testing.T, root, name string) string {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestMonthlyCleanupStoragePaths 核验源与目标可以分别映射，缺失和越界时整组跳过。
func TestMonthlyCleanupStoragePaths(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("该系统未启用硬链接回查")
	}
	source, target, outside := t.TempDir(), t.TempDir(), t.TempDir()
	const name = "Film/movie.mkv"
	for _, root := range []string{source, target, outside} {
		monthlyStorageTestFile(t, root, name)
	}
	sourceMap, targetMap := map[string]any{"remote": "/source", "local": source}, map[string]any{"remote": "/target", "local": target}
	mappings := monthlyStorageTestMappings(sourceMap, targetMap)
	items := []downloaderclient.MonthlyCleanupTorrent{
		{SavePath: "/source", Files: map[string]int64{name: 4}},
		{SavePath: "/target", Files: map[string]int64{name: 4}},
	}
	if !monthlyStorageSafe(mappings, "qb", items) {
		t.Fatal("源和目标映射到各自独占目录时未通过")
	}
	nested := monthlyStorageTestMappings(sourceMap, targetMap, map[string]any{"remote": "/target/Film", "local": filepath.Join(outside, "Film")})
	if monthlyStorageSafe(nested, "qb", items) {
		t.Fatal("接受嵌套映射转向授权保存目录以外")
	}
	items[1].Files = map[string]int64{"../Film/movie.mkv": 4}
	if monthlyStorageSafe(mappings, "qb", items) {
		t.Fatal("接受越界的相对路径")
	}
	items[1].Files = map[string]int64{name: 5}
	if monthlyStorageSafe(mappings, "qb", items) {
		t.Fatal("接受大小不符的文件")
	}
	items[1].Files = map[string]int64{"Film/absent.mkv": 4}
	if monthlyStorageSafe(mappings, "qb", items) {
		t.Fatal("接受不存在的文件")
	}
	if runtime.GOOS == "linux" {
		items[1].SavePath, items[1].Files = target, map[string]int64{name: 4}
		if !monthlyStorageSafe(monthlyStorageTestMappings(sourceMap), "qb", items) {
			t.Fatal("同路径直接挂载无法读取")
		}
	}
}

// TestMonthlyCleanupStorageRejectsHardLink 确保同一数据还有其他硬链接时不会被清理。
func TestMonthlyCleanupStorageRejectsHardLink(t *testing.T) {
	root := t.TempDir()
	file := monthlyStorageTestFile(t, root, "Film/movie.mkv")
	if err := os.Link(file, filepath.Join(root, "other.mkv")); err != nil {
		t.Skipf("无法建立测试硬链接 %v", err)
	}
	items := []downloaderclient.MonthlyCleanupTorrent{{SavePath: "/source", Files: map[string]int64{"Film/movie.mkv": 4}}}
	if monthlyStorageSafe(monthlyStorageTestMappings(map[string]any{"remote": "/source", "local": root}), "qb", items) {
		t.Fatal("接受数据有多个硬链接")
	}
}

// TestMonthlyCleanupStorageRejectsSymlinks 验证文件链接和目录链接均无法形成删除证据。
func TestMonthlyCleanupStorageRejectsSymlinks(t *testing.T) {
	for _, directory := range []bool{false, true} {
		root, outside := t.TempDir(), t.TempDir()
		file := monthlyStorageTestFile(t, outside, "Film/movie.mkv")
		from, to := file, filepath.Join(root, "Film", "movie.mkv")
		if directory {
			from, to = filepath.Dir(from), filepath.Dir(to)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(from, to); err != nil {
			t.Skipf("无法建立测试符号链接 %v", err)
		}
		items := []downloaderclient.MonthlyCleanupTorrent{{SavePath: "/source", Files: map[string]int64{"Film/movie.mkv": 4}}}
		if monthlyStorageSafe(monthlyStorageTestMappings(map[string]any{"remote": "/source", "local": root}), "qb", items) {
			t.Fatalf("接受符号链接目录=%t", directory)
		}
	}
}
