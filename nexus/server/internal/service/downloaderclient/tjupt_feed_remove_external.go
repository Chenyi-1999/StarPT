package downloaderclient

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// verifyTjuptStorageExternal 核对清单中的其他种子。qB 内容根已覆盖实际文件布局时，
// 只检查根目录和挂载标识，避免为所有种子逐一查询文件列表。
func (client *qbClient) verifyTjuptStorageExternal(ctx context.Context, hash string, proof *tjuptStorageProof, storage TjuptCleanupStorage) error {
	errShared := fmt.Errorf("%w：有其他 qB 任务可能使用相同文件或目录", ErrTjuptFeedStorage)
	errUnknown := fmt.Errorf("%w：其他 qB 任务的位置未确认", ErrTjuptFeedStorage)
	mounts, err := tjuptStorageMounts()
	if err != nil {
		return errUnknown
	}
	proof.mounts = mounts
	proof.otherFileNames = make(map[string]map[string]bool)
	meta := make(map[string]map[string]os.FileInfo)
	scanned := make(map[string]bool)
	inspect := func(local string) (map[string]os.FileInfo, error) {
		if chain, ok := meta[local]; ok {
			return chain, nil
		}
		chain, err := tjuptStorageLocalChain(local)
		if err == nil {
			meta[local] = chain
		}
		return chain, err
	}
	targetRoots := []string{proof.localRoot, proof.localRoot + tjuptPartialSuffix}
	rootStats := make(map[string]os.FileInfo)
	for _, p := range targetRoots {
		if tjuptStorageMountUnder(p, mounts, true) {
			return errUnknown
		}
		chain, err := inspect(p)
		if err != nil {
			return errUnknown
		}
		for ancestor, info := range chain {
			rootStats[ancestor] = info
		}
	}
	// 本地根或文件可能经由另一条挂载路径访问，比较路径、根标识和祖先标识。
	shared := func(remote string) (bool, error) {
		local := tjuptStorageLocal(storage, remote)
		chain, err := inspect(local)
		if err != nil {
			return false, errUnknown
		}
		remote = tjuptStorageKey(remote)
		for _, root := range targetRoots {
			if localPathWithin(tjuptStorageKey(local), tjuptStorageKey(root)) || localPathWithin(tjuptStorageKey(root), tjuptStorageKey(local)) {
				return true, nil
			}
			if id := rootStats[root]; id != nil {
				for _, ancestor := range chain {
					if os.SameFile(id, ancestor) {
						return true, nil
					}
				}
			}
		}
		if automationDuplicateOverlap(remote, tjuptStorageKey(proof.root)) ||
			automationDuplicateOverlap(remote, tjuptStorageKey(proof.root+tjuptPartialSuffix)) {
			return true, nil
		}
		if root := chain[local]; root != nil {
			for _, ancestor := range rootStats {
				if os.SameFile(root, ancestor) {
					return true, nil
				}
			}
			for _, original := range proof.present {
				if os.SameFile(root, original) {
					return true, nil
				}
			}
		}
		// 通过另一挂载树里的子挂载可绕开父目录标识比较。内容目录中有子挂载时跳过。
		if tjuptStorageMountUnder(local, mounts, false) {
			return false, errUnknown
		}
		if root := chain[local]; root != nil && root.IsDir() && !scanned[local] {
			// 根目录不同也可能由其子链接引用同一份载荷。遍历去重，不跟随链接。
			if err := filepath.WalkDir(local, func(p string, entry fs.DirEntry, readErr error) error {
				if readErr != nil {
					return errUnknown
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if entry.IsDir() {
					if scanned[p] {
						return fs.SkipDir
					}
					scanned[p] = true
				} else if !entry.Type().IsRegular() {
					return errUnknown
				}
				return nil
			}); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	fileLookups := 0
	for otherHash, row := range proof.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if hash == otherHash {
			continue
		}
		save := automationDuplicatePath(row.SavePath)
		temp, known := tjuptStorageDownloadPath(row.DownloadPath)
		content := automationDuplicatePath(row.ContentPath)
		if save == "" || save == "/" || !known || !tjuptStorageStableState(row.State) || row.ContentPath != "" && content == "" {
			return errUnknown
		}
		origins := []string{save}
		if temp != "" && temp != save {
			origins = append(origins, temp)
		}
		actual := ""
		for _, origin := range origins {
			if content != "" && automationDuplicateWithin(content, origin) && len(origin) > len(actual) {
				actual = origin
			}
		}
		if content != "" && actual == "" {
			return errUnknown
		}
		// 内容路径为独立根时不请求文件列表，但检查临时与正式位置的对应根。
		if content != "" && content != actual {
			suffix := strings.TrimPrefix(content, actual+"/")
			for _, origin := range origins {
				remote := path.Join(origin, suffix)
				for _, candidate := range []string{remote, remote + tjuptPartialSuffix} {
					overlap, err := shared(candidate)
					if err != nil {
						return err
					}
					if overlap {
						return errShared
					}
				}
			}
			continue
		}
		// 无单独根目录的任务仅在保存或临时目录重叠时查询文件路径。
		relevant := false
		for _, origin := range origins {
			overlap, err := shared(origin)
			if err != nil {
				return err
			}
			relevant = relevant || overlap
		}
		if !relevant {
			continue
		}
		fileLookups++
		if content == "" || fileLookups > 24 {
			return errUnknown
		}
		files, err := client.tjuptStorageFiles(ctx, otherHash)
		if err != nil {
			return errUnknown
		}
		names := tjuptStorageNames(files)
		if len(names) != len(files) {
			return errUnknown
		}
		proof.otherFileNames[otherHash] = names
		for _, file := range files {
			if !monthlyCleanupRelativePath(file.Name) {
				return errUnknown
			}
			for _, origin := range origins {
				remote := path.Join(origin, file.Name)
				for _, candidate := range []string{remote, remote + tjuptPartialSuffix} {
					overlap, err := shared(candidate)
					if err != nil {
						return err
					}
					if overlap {
						return errShared
					}
				}
			}
		}
	}
	return nil
}

func tjuptStorageMountUnder(root string, mounts []string, includeRoot bool) bool {
	root = filepath.Clean(root)
	for _, entry := range mounts {
		mount, _, _ := strings.Cut(entry, "\x00")
		if (includeRoot || mount != root) && localPathWithin(mount, root) {
			return true
		}
	}
	return false
}

func tjuptStorageNames(files []tjuptStorageFile) map[string]bool {
	names := make(map[string]bool, len(files))
	for _, file := range files {
		names[file.Name] = true
	}
	return names
}
