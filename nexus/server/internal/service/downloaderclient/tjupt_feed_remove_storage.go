package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acquirefetch "github.com/pt-nexus/server/internal/service/acquire/fetch"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// TjuptCleanupStorage 描述已经确认与下载器共享的本地挂载。
// LocalPath 对不受信任的远端路径返回空字符串，SingleLink 核对文件没有其他硬链接。
// SavePath 非空时限定任务的保存目录。RecordIntent 在移除前记录已核实的数据根目录。
type TjuptCleanupStorage struct {
	LocalPath    func(remote string) string
	SingleLink   func(local string, info os.FileInfo) bool
	SavePath     string
	RecordIntent func(remoteRoot string) error
}

// ErrTjuptFeedStorage 表示文件独占性未能核实，未提交删除。
var ErrTjuptFeedStorage = errors.New("无法确认北洋园任务的文件为独占数据")

const tjuptPartialSuffix = ".!qB"

type tjuptStorageRow struct {
	TaggedQBTorrent
	ContentPath  string  `json:"content_path"`
	DownloadPath *string `json:"download_path"`
	AutoManaged  *bool   `json:"auto_tmm"`
}

type tjuptStorageFile struct {
	Name     string   `json:"name"`
	Size     *int64   `json:"size"`
	Progress *float64 `json:"progress"`
}

type tjuptStorageProof struct {
	rows           map[string]tjuptStorageRow
	files          map[string]int64
	origin         string
	root           string
	localRoot      string
	complete       bool
	present        map[string]os.FileInfo
	mounts         []string
	otherFileNames map[string]map[string]bool
}

// prepareTjuptCleanup 用下载器台账和原种文件布局核对目标及外部引用。
func (client *qbClient) prepareTjuptCleanup(ctx context.Context, hash string, addedOn int64, marker string, storage TjuptCleanupStorage) (*tjuptStorageProof, error) {
	rows, err := client.tjuptStorageRows(ctx)
	if err != nil {
		return nil, err
	}
	row, ok := rows[hash]
	if !ok || !row.tjuptFeedOwned(addedOn, marker) {
		return nil, ErrTjuptFeedScope
	}
	if row.AutoManaged == nil || *row.AutoManaged || !tjuptStorageRemovableState(row.State) || row.Progress == nil ||
		*row.Progress < 0 || *row.Progress > 1 || monthlyCleanupProtectedTags(row.Tags) {
		return nil, fmt.Errorf("%w：任务状态或目录不可确认", ErrTjuptFeedStorage)
	}
	save := automationDuplicatePath(row.SavePath)
	temp, validTemp := tjuptStorageDownloadPath(row.DownloadPath)
	content := automationDuplicatePath(row.ContentPath)
	if save == "" || save == "/" || content == "" || !validTemp ||
		storage.SavePath != "" && automationDuplicatePath(storage.SavePath) != save {
		return nil, fmt.Errorf("%w：保存目录或临时目录未确认", ErrTjuptFeedStorage)
	}

	payload, err := client.tjuptStorageRead(ctx, "torrents/export", url.Values{"hash": {hash}}, 16<<20)
	if err != nil {
		return nil, fmt.Errorf("%w：无法读取原种文件清单", ErrTjuptFeedStorage)
	}
	meta, err := acquirefetch.ParseTorrentMeta(payload)
	if err != nil || meta.InfoHash != hash {
		return nil, fmt.Errorf("%w：原种哈希不符", ErrTjuptFeedStorage)
	}
	files, err := acquirefetch.QBExportTorrentFiles(payload, tjuptFeedTrackerURL)
	if err != nil || len(files) == 0 {
		return nil, fmt.Errorf("%w：原种文件布局不可确认", ErrTjuptFeedStorage)
	}
	// 多文件种只有一个条目时，qB 可能报告该文件的完整路径。
	var rootName, single string
	for name := range files {
		if strings.HasSuffix(strings.ToLower(name), strings.ToLower(tjuptPartialSuffix)) {
			return nil, fmt.Errorf("%w：原种文件名与未完成文件标识冲突", ErrTjuptFeedStorage)
		}
		rootName, _, _ = strings.Cut(name, "/")
		single = name
	}
	matchContent := func(origin string) bool {
		return origin != "" && (path.Join(origin, rootName) == content || len(files) == 1 && path.Join(origin, single) == content)
	}
	origin, alternate := save, temp
	if !matchContent(save) {
		if *row.Progress == 1 || !matchContent(temp) {
			return nil, fmt.Errorf("%w：qB 内容路径与原种不符", ErrTjuptFeedStorage)
		}
		origin, alternate = temp, save
	}
	root := path.Join(origin, rootName)
	localRoot := tjuptStorageLocal(storage, root)
	if localRoot == "" || !tjuptStorageMappedChild(storage, origin, rootName, localRoot) {
		return nil, fmt.Errorf("%w：实际数据目录未挂载", ErrTjuptFeedStorage)
	}
	if alternate != "" && alternate != origin {
		// 拒绝同一任务在保存目录与临时目录均有数据，或备用目录无法核实。
		for _, name := range []string{rootName, rootName + tjuptPartialSuffix} {
			other := tjuptStorageLocal(storage, path.Join(alternate, name))
			tree, err := tjuptStorageLocalChain(other)
			if err != nil || tree[other] != nil {
				return nil, fmt.Errorf("%w：任务在其他保存位置可能还有文件", ErrTjuptFeedStorage)
			}
		}
	}
	proof := &tjuptStorageProof{rows: rows, files: files, origin: origin, root: root, localRoot: localRoot, complete: *row.Progress == 1}
	current, err := client.tjuptStorageFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	proof.present, err = proof.inspectLocal(ctx, storage, current)
	if err != nil {
		return nil, err
	}
	if err := client.verifyTjuptStorageExternal(ctx, hash, proof, storage); err != nil {
		return nil, err
	}
	return proof, nil
}

// recheckTjuptCleanup 在移除请求前复核全部身份与位置、目标布局和文件身份。
func (client *qbClient) recheckTjuptCleanup(ctx context.Context, hash string, proof *tjuptStorageProof, storage TjuptCleanupStorage) (*TaggedQBTorrent, error) {
	files, err := client.tjuptStorageFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	for other, before := range proof.otherFileNames {
		files, err := client.tjuptStorageFiles(ctx, other)
		if err != nil || !maps.Equal(before, tjuptStorageNames(files)) {
			return nil, fmt.Errorf("%w：其他 qB 任务的文件路径已改变", ErrTjuptFeedStorage)
		}
	}
	present, err := proof.inspectLocal(ctx, storage, files)
	if err != nil {
		return nil, err
	}
	rows, err := client.tjuptStorageRows(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(proof.rows) {
		return nil, fmt.Errorf("%w：qB 任务清单已改变", ErrTjuptFeedStorage)
	}
	for hash, old := range proof.rows {
		row, ok := rows[hash]
		nowPath, nowOK := tjuptStorageDownloadPath(row.DownloadPath)
		prevPath, prevOK := tjuptStorageDownloadPath(old.DownloadPath)
		if !ok || row.AddedOn != old.AddedOn || row.SavePath != old.SavePath || row.ContentPath != old.ContentPath ||
			!nowOK || !prevOK || nowPath != prevPath || !tjuptStorageStableState(row.State) {
			return nil, fmt.Errorf("%w：qB 任务身份或位置已改变", ErrTjuptFeedStorage)
		}
	}
	row := rows[hash]
	if row.AutoManaged == nil || *row.AutoManaged || !tjuptStorageRemovableState(row.State) ||
		row.Progress == nil || *row.Progress < 0 || *row.Progress > 1 ||
		(*row.Progress == 1) != proof.complete || monthlyCleanupProtectedTags(row.Tags) {
		return nil, fmt.Errorf("%w：目标状态已改变", ErrTjuptFeedStorage)
	}
	if len(present) != len(proof.present) {
		return nil, fmt.Errorf("%w：本地文件已改变", ErrTjuptFeedStorage)
	}
	for p, before := range proof.present {
		if after := present[p]; after == nil || !os.SameFile(before, after) {
			return nil, fmt.Errorf("%w：本地文件已改变", ErrTjuptFeedStorage)
		}
	}
	mounts, err := tjuptStorageMounts()
	if err != nil || !slices.Equal(mounts, proof.mounts) {
		return nil, fmt.Errorf("%w：存储挂载已改变", ErrTjuptFeedStorage)
	}
	return &row.TaggedQBTorrent, nil
}

// confirmLocalRemoved 等待 qB 完成文件删除，只读本地元数据，不重发删除。
func (proof *tjuptStorageProof) confirmLocalRemoved(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		left := false
		for file, before := range proof.present {
			chain, err := tjuptStorageLocalChain(file)
			if err != nil || chain[file] != nil && !os.SameFile(chain[file], before) {
				return fmt.Errorf("%w：原数据位置已变化", ErrTjuptFeedUnconfirmed)
			}
			left = left || chain[file] != nil
		}
		if !left {
			return nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return fmt.Errorf("%w：qB 已移除任务，原数据仍待核对", ErrTjuptFeedUnconfirmed)
		}
	}
}

// inspectLocal 校验原始文件、当前 qB 文件及可见磁盘文件，并拒绝混入的其他内容。
func (proof *tjuptStorageProof) inspectLocal(ctx context.Context, storage TjuptCleanupStorage, rows []tjuptStorageFile) (map[string]os.FileInfo, error) {
	if len(rows) != len(proof.files) {
		return nil, fmt.Errorf("%w：qB 文件数量与原种不符", ErrTjuptFeedStorage)
	}
	present := make(map[string]os.FileInfo, len(rows))
	seen := make(map[string]bool, len(rows))
	errFiles := fmt.Errorf("%w：qB 文件布局与本地数据未匹配", ErrTjuptFeedStorage)
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := row.Name
		size, exists := proof.files[name]
		if !exists || seen[name] || row.Size == nil || *row.Size != size || row.Progress == nil ||
			*row.Progress < 0 || *row.Progress > 1 || proof.complete && *row.Progress != 1 {
			return nil, errFiles
		}
		seen[name] = true
		base := tjuptStorageLocal(storage, path.Join(proof.origin, name))
		partial := tjuptStorageLocal(storage, path.Join(proof.origin, name+tjuptPartialSuffix))
		if !tjuptStorageMappedChild(storage, proof.origin, name, base) || partial != base+tjuptPartialSuffix {
			return nil, errFiles
		}
		plainInfo, partialInfo, err := tjuptStorageFileVariants(base, partial)
		if err != nil || plainInfo != nil && partialInfo != nil || proof.complete && partialInfo != nil {
			return nil, errFiles
		}
		file, info := base, plainInfo
		if partialInfo != nil {
			file, info = partial, partialInfo
		}
		if info == nil {
			if *row.Progress != 0 || proof.complete {
				return nil, errFiles
			}
			continue
		}
		if *row.Progress == 0 || !info.Mode().IsRegular() || info.Size() > size || *row.Progress == 1 && info.Size() != size ||
			!storage.SingleLink(file, info) {
			return nil, errFiles
		}
		present[file] = info
	}
	// 校验可移除的原种根目录内没有附加文件、别名或未登记的空目录。
	if err := proof.verifyLocalTree(present); err != nil {
		return nil, err
	}
	// 无载荷时也需要可验证的根目录映射，且 qB 声明的所有文件进度都为零。
	return present, nil
}

func (proof *tjuptStorageProof) verifyLocalTree(present map[string]os.FileInfo) error {
	tree, err := tjuptStorageLocalChain(proof.localRoot)
	errTree := fmt.Errorf("%w：数据目录有其他文件、链接或未核实内容", ErrTjuptFeedStorage)
	if err != nil {
		return errTree
	}
	if info := tree[proof.localRoot]; info == nil || !info.IsDir() {
		return nil
	}
	directories := map[string]bool{proof.localRoot: true}
	for file := range present {
		for parent := filepath.Dir(file); parent != proof.localRoot && localPathWithin(parent, proof.localRoot); parent = filepath.Dir(parent) {
			directories[parent] = true
		}
	}
	if err := filepath.WalkDir(proof.localRoot, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() && !directories[p] || !entry.IsDir() && present[p] == nil {
			return errTree
		}
		if !entry.IsDir() {
			info, err := entry.Info()
			if err != nil || !os.SameFile(present[p], info) {
				return errTree
			}
		}
		return nil
	}); err != nil {
		return errTree
	}
	return nil
}

func tjuptStorageReadAllowedPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p && filepath.Dir(p) != p &&
		!strings.ContainsAny(p, "\x00\r\n")
}

func tjuptStorageLocal(storage TjuptCleanupStorage, remote string) string {
	if remote == "" {
		return ""
	}
	p := storage.LocalPath(remote)
	if !tjuptStorageReadAllowedPath(p) {
		return ""
	}
	return p
}

func tjuptStorageMappedChild(storage TjuptCleanupStorage, origin, relative, local string) bool {
	parent := tjuptStorageLocal(storage, origin)
	return parent != "" && local != "" && local == filepath.Join(parent, filepath.FromSlash(relative))
}

func localPathWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// tjuptStorageLocalChain 检查从本机根到文件的每个路径组件，禁止符号链接。
func tjuptStorageLocalChain(p string) (map[string]os.FileInfo, error) {
	if !tjuptStorageReadAllowedPath(p) {
		return nil, ErrTjuptFeedStorage
	}
	out := make(map[string]os.FileInfo)
	for name := p; ; name = filepath.Dir(name) {
		info, err := os.Lstat(name)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil || info.Mode()&os.ModeSymlink != 0 || name != p && !info.IsDir():
			return nil, ErrTjuptFeedStorage
		default:
			out[name] = info
		}
		if filepath.Dir(name) == name {
			return out, nil
		}
	}
}

func tjuptStorageFileVariants(base, partial string) (os.FileInfo, os.FileInfo, error) {
	plain, err := tjuptStorageLocalChain(base)
	if err != nil {
		return nil, nil, err
	}
	suffix, err := tjuptStorageLocalChain(partial)
	if err != nil {
		return nil, nil, err
	}
	return plain[base], suffix[partial], nil
}

func tjuptStorageDownloadPath(value *string) (string, bool) {
	if value == nil {
		return "", false
	}
	p := automationDuplicatePath(*value)
	return p, *value == "" || p != "" && p != "/"
}

func tjuptStorageStableState(state string) bool {
	if tjuptStorageRemovableState(state) {
		return true
	}
	switch state {
	case "checkingUP", "checkingDL", "metaDL", "forcedMetaDL", "checkingResumeData", "allocating", "missingFiles", "error":
		return true
	}
	return false
}

func tjuptStorageRemovableState(state string) bool {
	switch state {
	case "uploading", "stalledUP", "forcedUP", "queuedUP", "pausedUP", "stoppedUP",
		"downloading", "stalledDL", "forcedDL", "queuedDL", "pausedDL", "stoppedDL":
		return true
	}
	return false
}

// tjuptStorageKey 统一大小写和 Unicode 形式用于保守检测文件路径重合。
func tjuptStorageKey(p string) string { return norm.NFC.String(cases.Fold().String(p)) }

func (client *qbClient) tjuptStorageRead(ctx context.Context, endpoint string, params url.Values, limit int64) ([]byte, error) {
	address := client.host + "/api/v2/" + endpoint
	if len(params) != 0 {
		address += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, ErrTjuptFeedStorage
	}
	req.Header.Set("Referer", client.host)
	req.Header.Set("Cache-Control", "no-cache, no-store")
	resp, err := client.client.Do(req)
	if err != nil {
		return nil, ErrTjuptFeedStorage
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrTjuptFeedStorage
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrTjuptFeedStorage
	}
	return data, nil
}

func (client *qbClient) tjuptStorageRows(ctx context.Context) (map[string]tjuptStorageRow, error) {
	errRows := fmt.Errorf("%w：无法读取完整 qB 任务清单", ErrTjuptFeedStorage)
	body, err := client.tjuptStorageRead(ctx, "torrents/info", nil, 32<<20)
	var rows []tjuptStorageRow
	if err != nil || json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, errRows
	}
	out := make(map[string]tjuptStorageRow, len(rows))
	for _, row := range rows {
		hash := strings.ToLower(row.Hash)
		if (!automationSourceHash.MatchString(hash) && !(len(hash) == 64 && strings.Trim(hash, "0123456789abcdef") == "")) ||
			out[hash].Hash != "" || row.AddedOn <= 0 {
			return nil, errRows
		}
		out[hash] = row
	}
	return out, nil
}

func (client *qbClient) tjuptStorageFiles(ctx context.Context, hash string) ([]tjuptStorageFile, error) {
	body, err := client.tjuptStorageRead(ctx, "torrents/files", url.Values{"hash": {hash}}, 4<<20)
	var rows []tjuptStorageFile
	if err != nil || json.Unmarshal(body, &rows) != nil || len(rows) == 0 {
		return nil, fmt.Errorf("%w：qB 文件清单不完整", ErrTjuptFeedStorage)
	}
	return rows, nil
}
