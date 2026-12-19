//go:build linux

package downloaderclient

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// tjuptStorageMounts 从当前挂载命名空间读取所有挂载点与身份。
func tjuptStorageMounts() ([]string, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	escape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var mounts []string
	rows := bufio.NewScanner(file)
	for rows.Scan() {
		fields := strings.Fields(rows.Text())
		if len(fields) < 6 {
			return nil, ErrTjuptFeedStorage
		}
		mount := escape.Replace(fields[4])
		if !filepath.IsAbs(mount) || filepath.Clean(mount) != mount {
			return nil, ErrTjuptFeedStorage
		}
		mounts = append(mounts, mount+"\x00"+strings.Join(fields[:4], " "))
	}
	if err := rows.Err(); err != nil || len(mounts) == 0 {
		return nil, ErrTjuptFeedStorage
	}
	slices.Sort(mounts)
	return mounts, nil
}
