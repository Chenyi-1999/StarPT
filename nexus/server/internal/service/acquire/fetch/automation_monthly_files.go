package fetch

import (
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// AutomationTorrentFiles 从已保存的私有种子提取原始文件布局，含顶层名称及每个文件的字节数。
// 路径与 qB 一样相对保存目录，以斜杠分隔。验证失败或布局不明确时返回错误，无网络请求或写入。
func AutomationTorrentFiles(data []byte) (map[string]int64, error) {
	if _, err := TorrentNetworkURLs(data); err != nil {
		return nil, err
	}
	p := &bdecodeParser{data: data}
	value, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	// TorrentNetworkURLs 已验证字典、文件列表、体积和每个原始路径组件的类型。
	info := value.(map[string]any)["info"].(map[string]any)
	root := string(info["name"].([]byte))
	if alternate, ok := info["name.utf-8"].([]byte); ok {
		root = string(alternate)
	}
	errLayout := errors.New("原种的文件布局无效或不明确")
	if !automationTorrentFilePart(root) || automationTorrentSymbolicLink(info) {
		return nil, errLayout
	}
	rows, multi := info["files"].([]any)
	if !multi {
		return map[string]int64{root: info["length"].(int64)}, nil
	}

	fold := cases.Fold()
	files := make(map[string]int64, len(rows))
	names := make(map[string]bool, len(rows))
	for _, entry := range rows {
		row := entry.(map[string]any)
		if automationTorrentSymbolicLink(row) {
			return nil, errLayout
		}
		parts := row["path"].([]any)
		if alternate, ok := row["path.utf-8"].([]any); ok {
			parts = alternate
		}
		segments := make([]string, 1, len(parts)+1)
		segments[0] = root
		for _, part := range parts {
			segment := string(part.([]byte))
			if !automationTorrentFilePart(segment) {
				return nil, errLayout
			}
			segments = append(segments, segment)
		}
		name := strings.Join(segments, "/")
		key := norm.NFC.String(fold.String(name))
		if names[key] {
			return nil, errLayout
		}
		names[key] = true
		files[name] = row["length"].(int64)
	}
	for key := range names {
		for parent := path.Dir(key); parent != "."; parent = path.Dir(parent) {
			if names[parent] {
				return nil, errLayout
			}
		}
	}
	return files, nil
}

// automationTorrentSymbolicLink 识别种子中声明的符号链接，避免按普通文件处理链接载荷。
func automationTorrentSymbolicLink(row map[string]any) bool {
	if _, exists := row["symlink path"]; exists {
		return true
	}
	if value, exists := row["attr"]; exists {
		attr, ok := value.([]byte)
		return !ok || strings.ContainsRune(string(attr), 'l')
	}
	return false
}

// automationTorrentFilePart 拒绝路径分隔符、控制字符及可能被不同文件系统解释为别名的路径组件。
func automationTorrentFilePart(part string) bool {
	return part != "" && part != "." && part != ".." && utf8.ValidString(part) &&
		strings.TrimSpace(part) == part && !strings.HasSuffix(part, ".") && !strings.ContainsAny(part, "/\\:\x00\r\n")
}
