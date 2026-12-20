package downloaderclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// AutomationDeletionIdentity 绑定一次手动删除的 qB 地址与下载器标识，不持久化地址或凭据。
func (d Downloader) AutomationDeletionIdentity() string {
	identity := d.ID + "\n" + d.Type + "\n" + strings.TrimRight(normalizeHost(d.Host), "/")
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// DeleteAutomationSourceWithFiles 以原种文件清单、qB 任务归属和共享挂载核实独占载荷。
// authorize 在发送唯一请求前冻结完整载荷根。只在 qB 明确接受删除文件的请求后返回成功。
func (d Downloader) DeleteAutomationSourceWithFiles(ctx context.Context, hash, taskID, expectedSavePath string, storage TjuptCleanupStorage, original map[string]int64, authorize func(string) error) error {
	tag := automationSourceOwnershipTag(taskID)
	hash = strings.ToLower(hash)
	origin := automationDuplicatePath(expectedSavePath)
	if authorize == nil || tag == "" || !automationSourceHash.MatchString(hash) || origin == "" || origin == "/" {
		return errors.New("缺少源种删除授权、哈希或保存路径")
	}
	if storage.LocalPath == nil || storage.SingleLink == nil ||
		storage.SavePath != "" && automationDuplicatePath(storage.SavePath) != origin {
		return errors.New("没有可核实的 qB 数据挂载，无法删除文件")
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return err
	}
	rows, err := automationSourceDeletionRows(client, "")
	if err != nil {
		return err
	}
	source := rows[hash]
	if err := verifyAutomationSourceDeleteOwner(source, tag, origin, d.automationSourceAddedOn); err != nil {
		return err
	}
	layout, normalized, err := automationSourceDeleteLayout(original)
	if err != nil {
		return err
	}
	errIncomplete := errors.New("原种含 .!qB 后缀，需确认 qB 已完整下载且没有临时文件")
	if normalized && !source.readyForCleanup() {
		return errIncomplete
	}
	content, err := automationSourceDeleteRoot(origin, automationDuplicatePath(source.ContentPath), layout)
	if err != nil {
		return err
	}
	otherFiles := make(map[string][]string)
	if err := verifyAutomationSourceUnshared(client, rows, hash, content, storage, otherFiles); err != nil {
		return err
	}
	return postAutomationDeletion(client, hash, func() error {
		if d.effectGuard != nil {
			if err := d.effectGuard(); err != nil {
				return err
			}
		}
		for other, prior := range otherFiles {
			current, err := monthlyCleanupFiles(client, other, nil)
			if err != nil || !slices.Equal(prior, current) {
				return errors.New("核对期间其他种子的文件清单已变化，请重新核对")
			}
		}
		files, err := client.tjuptStorageFiles(ctx, hash)
		if err != nil {
			return errors.New("无法读取完整的 qB 源种文件清单")
		}
		if err := verifyAutomationSourceStorage(ctx, storage, origin, content, layout, files, normalized); err != nil {
			return err
		}
		current, err := automationSourceDeletionRows(client, "")
		if err != nil {
			return err
		}
		if !sameAutomationSourceDeleteLocations(rows, current) {
			return errors.New("核对期间 qB 种子身份或保存位置已变化，请重新核对")
		}
		if err := verifyAutomationSourceDeleteOwner(current[hash], tag, origin, d.automationSourceAddedOn); err != nil {
			return err
		}
		if normalized && !current[hash].readyForCleanup() {
			return errIncomplete
		}
		return authorize(content)
	})
}

// verifyAutomationSourceDeleteOwner 确认源种仍为同一个自动转种任务，且不会由 qB 自动移位。
func verifyAutomationSourceDeleteOwner(row automationDuplicateTorrent, tag, origin string, addedOn int64) error {
	if !row.matchesSourceOwnership(tag, addedOn) || row.AutoManaged == nil || *row.AutoManaged ||
		row.State == "" || slices.Contains([]string{"moving", "allocating", "checkingDL", "checkingUP", "checkingResumeData", "unknown", "metaDL", "forcedMetaDL"}, row.State) {
		return errors.New("qB 源种归属未确认或正在变更")
	}
	if automationDuplicatePath(row.SavePath) != origin || (row.DownloadPath != "" && automationDuplicatePath(row.DownloadPath) != origin) {
		return errors.New("qB 源种数据路径不明确或已改变")
	}
	return nil
}

// sameAutomationSourceDeleteLocations 使文件证据只对当时读取的任务实例与路径生效。
func sameAutomationSourceDeleteLocations(before, after map[string]automationDuplicateTorrent) bool {
	if len(before) != len(after) {
		return false
	}
	for hash, old := range before {
		current, exists := after[hash]
		if !exists || current.AddedOn != old.AddedOn || current.SavePath != old.SavePath ||
			current.ContentPath != old.ContentPath || current.DownloadPath != old.DownloadPath ||
			current.State == "" || current.State == "moving" || current.State == "unknown" {
			return false
		}
	}
	return true
}

// postAutomationDeletion 验证 qB 状态码和完整回执，避免将请求中断当作空的成功响应。
func postAutomationDeletion(client *qbClient, hash string, guard func() error) error {
	form := url.Values{"hashes": {hash}, "deleteFiles": {"true"}}
	req, err := http.NewRequestWithContext(client.requestContext(), http.MethodPost, client.host+"/api/v2/torrents/delete", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", client.host)
	if err := guard(); err != nil {
		return err
	}
	resp, err := client.client.Do(req)
	if err != nil {
		return errors.New("未收到完整的 qB 删除回执")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return errors.New("qB 未确认删除文件请求")
	}
	const maxReceipt = 256
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReceipt+1))
	if err != nil || len(body) > maxReceipt {
		return errors.New("未收到完整的 qB 删除回执")
	}
	switch strings.TrimSpace(string(body)) {
	case "", "Ok", "Ok.":
		return nil
	}
	return errors.New("qB 未明确接受删除文件请求")
}

// AutomationSourceDeletionComplete 在同一 qB 上只读核对指定哈希已不存在。
// 调用方还须核对磁盘，才能记录种子和文件均已移除。
func (d Downloader) AutomationSourceDeletionComplete(ctx context.Context, hash string) (bool, error) {
	hash = strings.ToLower(hash)
	if !automationSourceHash.MatchString(hash) {
		return false, errors.New("源种哈希无效")
	}
	client, err := d.automationQBContext(ctx)
	if err != nil {
		return false, err
	}
	rows, err := automationSourceDeletionRows(client, hash)
	return err == nil && len(rows) == 0, err
}

// automationSourceDeletionRows 只接受新鲜、完整的 HTTP 200 JSON 数组且每个身份可识别。
func automationSourceDeletionRows(client *qbClient, hash string) (map[string]automationDuplicateTorrent, error) {
	var query url.Values
	if hash != "" {
		query = url.Values{"hashes": {hash}}
	}
	body, err := client.tjuptStorageRead(client.requestContext(), "torrents/info", query, 32<<20)
	var rows []automationDuplicateTorrent
	if err != nil || json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, errors.New("无法读取完整的 qB 种子清单")
	}
	index, err := indexMonthlyCleanupRows(rows)
	if err != nil {
		return nil, err
	}
	if hash != "" && len(index) > 0 && (len(index) != 1 || index[hash].Hash == "") {
		return nil, errors.New("qB 返回的种子与所查哈希不符")
	}
	return index, nil
}

// automationSourceDeleteLayout 仅对原种的文件名去掉一次精确的临时后缀。
// 不改写原种、目录或 qB 返回的路径。兼容时要求完整下载，且结果必须一一对应。
func automationSourceDeleteLayout(original map[string]int64) (map[string]int64, bool, error) {
	normalize := false
	for name := range original {
		if strings.HasSuffix(name, tjuptPartialSuffix) {
			normalize = true
			break
		}
	}
	if !normalize {
		return original, false, nil
	}
	layout := make(map[string]int64, len(original))
	keys := make(map[string]bool, len(original))
	for name, size := range original {
		plain := strings.TrimSuffix(name, tjuptPartialSuffix)
		leaf := path.Base(plain)
		key := tjuptStorageKey(plain)
		if !monthlyCleanupRelativePath(plain) || strings.TrimSpace(leaf) != leaf || strings.HasSuffix(leaf, ".") || keys[key] {
			return nil, false, errors.New("原种去除 .!qB 后文件名无效或重名")
		}
		keys[key] = true
		layout[plain] = size
	}
	for key := range keys {
		for parent := path.Dir(key); parent != "."; parent = path.Dir(parent) {
			if keys[parent] {
				return nil, false, errors.New("原种去除 .!qB 后文件名与目录冲突")
			}
		}
	}
	return layout, true, nil
}

// automationSourceDeleteRoot 按文件清单确认载荷根，不能只凭种子名称推断磁盘位置。
func automationSourceDeleteRoot(origin, content string, original map[string]int64) (string, error) {
	errLayout := errors.New("qB 内容路径与原种文件布局不符")
	root := ""
	for name, size := range original {
		if !monthlyCleanupRelativePath(name) || size < 0 || strings.HasSuffix(strings.ToLower(name), strings.ToLower(tjuptPartialSuffix)) {
			return "", errLayout
		}
		top, _, _ := strings.Cut(name, "/")
		candidate := path.Join(origin, top)
		if strings.HasSuffix(strings.ToLower(top), strings.ToLower(tjuptPartialSuffix)) || root != "" && root != candidate ||
			content != candidate && !(len(original) == 1 && content == path.Join(origin, name)) {
			return "", errLayout
		}
		root = candidate
	}
	if root == "" {
		return "", errLayout
	}
	return root, nil
}

// verifyAutomationSourceStorage 检查可见挂载中的已下载文件。仅普通清单允许零进度文件尚未落盘或存在合法临时文件。
func verifyAutomationSourceStorage(ctx context.Context, storage TjuptCleanupStorage, origin, content string, original map[string]int64, files []tjuptStorageFile, requireComplete bool) error {
	errMount := errors.New("qB 数据目录的实际挂载无法确认")
	localOrigin := tjuptStorageLocal(storage, origin)
	localRoot := tjuptStorageLocal(storage, content)
	chain, err := tjuptStorageLocalChain(localOrigin)
	if parent := chain[localOrigin]; err != nil || parent == nil || !parent.IsDir() ||
		!tjuptStorageMappedChild(storage, origin, path.Base(content), localRoot) ||
		tjuptStorageLocal(storage, content+tjuptPartialSuffix) != localRoot+tjuptPartialSuffix {
		return errMount
	}
	mounts, err := tjuptStorageMounts()
	if err != nil || tjuptStorageMountUnder(localRoot, mounts, true) || tjuptStorageMountUnder(localRoot+tjuptPartialSuffix, mounts, true) {
		return errMount
	}
	proof := tjuptStorageProof{files: original, origin: origin, root: content, localRoot: localRoot, complete: requireComplete}
	present, err := proof.inspectLocal(ctx, storage, files)
	if err != nil {
		return errors.New("qB 文件清单与磁盘不符，或存在共用、链接或未登记的文件")
	}
	// 多文件种可能没有本地普通根，但其同名临时目录仍需明确排除。
	otherRoot := localRoot + tjuptPartialSuffix
	partial, err := tjuptStorageLocalChain(otherRoot)
	if err != nil || partial[otherRoot] != nil && present[otherRoot] == nil {
		return errors.New("qB 原目录旁存在未登记的同名临时数据")
	}
	return nil
}

// verifyAutomationSourceUnshared 识别同一 qB 中共用载荷的其他任务，包括临时目录与重命名文件。
func verifyAutomationSourceUnshared(client *qbClient, rows map[string]automationDuplicateTorrent, hash, content string, storage TjuptCleanupStorage, otherFiles map[string][]string) error {
	root := tjuptStorageKey(content)
	partial := tjuptStorageKey(content + tjuptPartialSuffix)
	overlapsLocal := automationSourceLocalOverlap(storage, content)
	overlaps := func(p string) bool {
		key := tjuptStorageKey(p)
		return automationDuplicateOverlap(root, key) || automationDuplicateOverlap(partial, key) ||
			overlapsLocal(tjuptStorageLocal(storage, p))
	}
	errUnknown := errors.New("qB 清单存在位置未确认的其他种子")
	errShared := errors.New("源数据可能与其他 qB 种子共用")
	mounts, err := tjuptStorageMounts()
	if err != nil {
		return errUnknown
	}
	seen := make(map[string]bool)
	inspectRoot := func(remote string) error {
		return inspectAutomationOtherTree(client.requestContext(), tjuptStorageLocal(storage, remote), mounts, seen, overlapsLocal)
	}
	for otherHash, row := range rows {
		if otherHash == hash {
			continue
		}
		savePath := automationDuplicatePath(row.SavePath)
		if row.State == "" || row.State == "moving" || row.State == "unknown" || savePath == "" || tjuptStorageLocal(storage, savePath) == "" {
			return errUnknown
		}
		location := automationDuplicatePath(row.ContentPath)
		if location == "" || !automationDuplicateWithin(location, savePath) {
			location = savePath
		}
		if overlaps(location) {
			return errShared
		}
		if location != savePath {
			if err := inspectRoot(location); err != nil {
				return err
			}
		}
		origins := []string{savePath}
		if row.DownloadPath != "" {
			temporary := automationDuplicatePath(row.DownloadPath)
			if temporary == "" || tjuptStorageLocal(storage, temporary) == "" {
				return errUnknown
			}
			if temporary != savePath {
				if overlaps(temporary) {
					return errShared
				}
				if location != savePath {
					temporaryRoot := path.Join(temporary, strings.TrimPrefix(location, savePath+"/"))
					if err := inspectRoot(temporaryRoot); err != nil {
						return err
					}
				}
				origins = append(origins, temporary)
			}
		}
		coarseRoot := location == savePath
		if !slices.ContainsFunc(origins, func(p string) bool {
			return overlaps(p) || coarseRoot && tjuptStorageLocal(storage, p) != ""
		}) {
			continue
		}
		files, err := monthlyCleanupFiles(client, otherHash, nil)
		if err != nil {
			return errors.New("无法核对共用下载目录的其他 qB 文件")
		}
		otherFiles[otherHash] = files
		for _, origin := range origins {
			localOrigin := tjuptStorageLocal(storage, origin)
			for _, name := range files {
				file := path.Join(origin, name)
				for _, candidate := range []string{file, file + tjuptPartialSuffix} {
					if overlaps(candidate) {
						return errShared
					}
					if local := tjuptStorageLocal(storage, candidate); local == "" || coarseRoot &&
						automationOtherFileUsesSubmount(local, localOrigin, mounts) {
						return errUnknown
					}
				}
			}
		}
	}
	return nil
}

// automationSourceLocalOverlap 识别下载器路径通过本地映射或挂载别名引用同一载荷的情况。
func automationSourceLocalOverlap(storage TjuptCleanupStorage, content string) func(string) bool {
	type root struct {
		path string
		info os.FileInfo
	}
	var roots []root
	for _, remote := range []string{content, content + tjuptPartialSuffix} {
		if local := tjuptStorageLocal(storage, remote); local != "" {
			info, _ := os.Lstat(local)
			roots = append(roots, root{tjuptStorageKey(local), info})
		}
	}
	return func(local string) bool {
		if local == "" {
			return false
		}
		resolved, err := filepath.EvalSymlinks(local)
		for _, candidate := range roots {
			if automationSourceMappedPathsOverlap(local, candidate.path) ||
				err == nil && automationSourceMappedPathsOverlap(resolved, candidate.path) {
				return true
			}
		}
		// 相同目录经不同挂载点可见时，比较原数据根和另一任务的路径及其祖先。
		for p := local; filepath.Dir(p) != p; p = filepath.Dir(p) {
			info, err := os.Stat(p)
			if err == nil && slices.ContainsFunc(roots, func(r root) bool {
				return r.info != nil && os.SameFile(info, r.info)
			}) {
				return true
			}
		}
		return false
	}
}

// automationSourceMappedPathsOverlap 使用本机路径分隔符和归一化名称检查可见空间。
func automationSourceMappedPathsOverlap(local, comparable string) bool {
	key := tjuptStorageKey(local)
	return localPathWithin(key, comparable) || localPathWithin(comparable, key)
}

// inspectAutomationOtherTree 检查其他已挂载载荷里的符号链接及嵌套挂载，普通文件不逐个读取。
func inspectAutomationOtherTree(ctx context.Context, local string, mounts []string, seen map[string]bool, overlapsLocal func(string) bool) error {
	if local == "" {
		return errors.New("其他 qB 任务的目录未挂载，无法确认文件独占")
	}
	if seen[local] {
		return nil
	}
	if tjuptStorageMountUnder(local, mounts, true) {
		return errors.New("其他 qB 载荷内有挂载点，无法确认是否共用文件")
	}
	err := filepath.WalkDir(local, func(p string, entry fs.DirEntry, err error) error {
		if p == local && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return errors.New("无法核对其他 qB 载荷目录")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if seen[p] {
				return fs.SkipDir
			}
			seen[p] = true
		} else if entry.Type()&os.ModeSymlink != 0 && overlapsLocal(p) {
			return errors.New("其他 qB 载荷使用指向源数据的链接")
		}
		return nil
	})
	seen[local] = true
	return err
}

// automationOtherFileUsesSubmount 只检查另一个载荷实际使用的保存子路径，允许保存目录本身是普通数据卷。
func automationOtherFileUsesSubmount(file, origin string, mounts []string) bool {
	for _, entry := range mounts {
		mount, _, _ := strings.Cut(entry, "\x00")
		if (origin == "" || mount != origin && localPathWithin(mount, origin)) && localPathWithin(file, mount) {
			return true
		}
	}
	return false
}
