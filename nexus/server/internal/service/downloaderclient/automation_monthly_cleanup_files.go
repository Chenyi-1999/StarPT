package downloaderclient

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// verifyMonthlyCleanupExternalFiles 检查同一 qB 的其他种子。
// 同组可以共用载荷。外部种子与本组共用目录时，再核对一次各自的实际文件清单。
func verifyMonthlyCleanupExternalFiles(client *qbClient, rows []automationDuplicateTorrent, wanted map[string]bool, contents []string, group []MonthlyCleanupTorrent) error {
	fold := cases.Fold()
	key := func(p string) string { return norm.NFC.String(fold.String(p)) }
	folded := make([]string, 0, len(contents))
	for _, content := range contents {
		folded = append(folded, key(content))
	}
	overlaps := func(p string) bool {
		p = key(p)
		for _, content := range folded {
			if automationDuplicateOverlap(p, content) {
				return true
			}
		}
		return false
	}
	type layout struct {
		origin string
		root   string
		names  map[string]bool
	}
	layouts := make([]layout, 0, len(group))
	for i, item := range group {
		known := layout{origin: key(automationDuplicatePath(item.SavePath)), root: path.Base(folded[i]), names: make(map[string]bool, len(item.Files))}
		for name := range item.Files {
			known.names[key(path.Base(name))] = true
		}
		layouts = append(layouts, known)
	}
	aliases := func(p, origin string) bool {
		p, origin = key(p), key(origin)
		segments, name := strings.Split(p, "/"), path.Base(p)
		for _, known := range layouts {
			if group[0].LocalPath == nil && origin != known.origin && (slices.Contains(segments, known.root) || known.names[name]) {
				return true
			}
		}
		return false
	}
	// 针对同一文件或目录通过不同名称挂载的情况，也按设备号和文件标识比较。
	var roots []os.FileInfo
	local := group[0].LocalPath
	if local != nil {
		for i, p := range contents {
			info, err := os.Stat(local(p))
			if err != nil {
				return errors.New("无法核实本组数据的本地挂载路径")
			}
			roots = append(roots, info)
			for name := range group[i].Files {
				file, err := os.Stat(local(path.Join(group[i].SavePath, name)))
				if err != nil {
					return errors.New("无法核实本组的本地文件")
				}
				roots = append(roots, file)
			}
		}
	}
	checkIdentity := func(p string) error {
		if local == nil || p == "" {
			return nil
		}
		info, err := os.Stat(local(p))
		if err != nil {
			return errors.New("其他 qB 种子的文件或目录不可见，无法核实是否共用")
		}
		if slices.ContainsFunc(roots, func(root os.FileInfo) bool { return os.SameFile(info, root) }) {
			return errors.New("同组数据被其他 qB 种子共用")
		}
		return nil
	}
	errShared := errors.New("同组数据可能被其他 qB 种子共用")
	for _, row := range rows {
		if wanted[strings.ToLower(row.Hash)] {
			continue
		}
		origin, content := automationDuplicatePath(row.SavePath), automationDuplicatePath(row.ContentPath)
		if origin == "" || row.State == "" || row.State == "moving" || row.State == "unknown" {
			return errors.New("其他 qB 种子的位置未确认或正在移动")
		}
		if row.DownloadPath != "" {
			temporary := automationDuplicatePath(row.DownloadPath)
			if err := checkIdentity(temporary); err != nil {
				return err
			}
			if temporary == "" || key(temporary) != key(origin) && (overlaps(temporary) || aliases(temporary, temporary)) {
				return errShared
			}
		}
		if row.ContentPath != "" && (content == "" || !automationDuplicateWithin(key(content), key(origin))) {
			return errors.New("其他 qB 种子的数据位置未确认")
		}
		if content != "" && content != origin && (overlaps(content) || aliases(content, origin)) {
			return errShared
		}
		if err := checkIdentity(content); err != nil {
			return err
		}
		if err := checkIdentity(origin); err != nil {
			return err
		}
		if aliases(origin, origin) {
			return errShared
		}
		if local == nil && !overlaps(origin) && content != "" && content != origin {
			continue
		}
		files, err := monthlyCleanupFiles(client, row.Hash, nil)
		if err != nil {
			return errors.New("无法核对共用下载目录的其他 qB 文件")
		}
		for _, name := range files {
			file := path.Join(origin, name)
			if err := checkIdentity(file); err != nil {
				return err
			}
			if overlaps(file) || aliases(file, origin) {
				return errShared
			}
		}
	}
	return nil
}

// monthlyCleanupFiles 只接受规范的相对文件路径。
// 对准备删除的种子，所有文件必须完整且与原种的相对路径、大小逐项一致。
func monthlyCleanupFiles(client *qbClient, hash string, expected map[string]int64) ([]string, error) {
	errFiles := errors.New("qB 文件清单不完整或路径不明确")
	body, err := monthlyCleanupGetFresh(client, "torrents/files", url.Values{"hash": {hash}})
	var rows []struct {
		Name     string   `json:"name"`
		Progress *float64 `json:"progress"`
		Size     *int64   `json:"size"`
	}
	if err != nil || json.Unmarshal(body, &rows) != nil || len(rows) == 0 {
		return nil, errFiles
	}
	seen := make(map[string]bool, len(rows))
	files := make([]string, 0, len(rows))
	errLayout := errors.New("qB 文件清单与原种路径或大小不符")
	if expected != nil && len(rows) != len(expected) {
		return nil, errLayout
	}
	for _, row := range rows {
		name := row.Name
		if !monthlyCleanupRelativePath(name) || seen[name] ||
			expected != nil && (row.Progress == nil || *row.Progress != 1) {
			return nil, errFiles
		}
		if expected != nil {
			size, tracked := expected[name]
			if !tracked || row.Size == nil || *row.Size != size {
				return nil, errLayout
			}
		}
		seen[name] = true
		files = append(files, name)
	}
	return files, nil
}

// monthlyCleanupRelativePath 拒绝绝对路径和经过清理后含义发生变化的相对路径。
func monthlyCleanupRelativePath(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") &&
		utf8.ValidString(name) && !path.IsAbs(name) && path.Clean(name) == name && !strings.ContainsAny(name, "\\:\x00\r\n")
}

// MonthlyCleanupSingleDownloader 另一下载器的目录快照不能证明没有共享挂载。
func MonthlyCleanupSingleDownloader(root map[string]any, id string) bool {
	enabled := 0
	for _, raw := range toSlice(root["downloaders"]) {
		entry := toMap(raw)
		if toBool(entry["enabled"], true) {
			if toString(entry["id"], "") != id {
				return false
			}
			enabled++
		}
	}
	return enabled == 1
}
