package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// AutomationDownloadOptions 返回自动转种可用的源种分类与下载器默认目录。
type AutomationDownloadOptions struct {
	DefaultSavePath string                       `json:"default_save_path"`
	Categories      []AutomationDownloadCategory `json:"categories"`
}

// AutomationDownloadCategory 的保存目录为空表示无法从 qB 配置直接确认。
type AutomationDownloadCategory struct {
	Name     string `json:"name"`
	SavePath string `json:"save_path"`
}

// AutomationDownloadOptions 读取 qB 配置和可选分类，只使用当前请求的连接上下文。
func (d Downloader) AutomationDownloadOptions(ctx context.Context, includeCategories bool) (AutomationDownloadOptions, error) {
	result := AutomationDownloadOptions{Categories: []AutomationDownloadCategory{}}
	c, err := d.automationQBContext(ctx)
	if err != nil {
		return result, err
	}
	defer c.client.CloseIdleConnections()
	result.DefaultSavePath, err = qbDefaultSavePath(c)
	if err != nil {
		return result, err
	}
	if !includeCategories {
		return result, nil
	}
	categories, err := readQBCategories(c)
	if err != nil {
		return result, err
	}
	for name, category := range categories {
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\x00\r\n") {
			continue
		}
		result.Categories = append(result.Categories, AutomationDownloadCategory{
			Name: name, SavePath: qbCategorySavePath(result.DefaultSavePath, category.SavePath),
		})
	}
	sort.Slice(result.Categories, func(i, j int) bool { return result.Categories[i].Name < result.Categories[j].Name })
	return result, nil
}

// AutomationTargetTags 返回可按逗号分隔保存的 qB 标签，排除内部临时归属标记。
func (d Downloader) AutomationTargetTags(ctx context.Context) ([]string, error) {
	c, err := d.automationQBContext(ctx)
	if err != nil {
		return nil, err
	}
	defer c.client.CloseIdleConnections()
	tags, err := automationSourceTags(c)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		name := strings.TrimSpace(tag)
		if name == "" || strings.Contains(name, ",") || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
			strings.HasPrefix(name, "starpt-auto-") || strings.HasPrefix(name, "starpt-target-auto-") || strings.HasPrefix(name, "starpt-tjupt-trial-") {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// TjuptFeedCategories 只读取 qB 已有分类名称，不访问偏好设置或修改下载器。
func (d Downloader) TjuptFeedCategories(ctx context.Context) ([]string, error) {
	c, err := d.automationQBContext(ctx)
	if err != nil {
		return nil, err
	}
	defer c.client.CloseIdleConnections()
	categories, err := readQBCategories(c)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(categories))
	for name := range categories {
		if !validTjuptFeedCategoryName(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

type qbCategory struct {
	SavePath string `json:"savePath"`
}

// readQBCategories 读取一次 qB 分类响应，供只读分类列表和目录计算共用。
func readQBCategories(c *qbClient) (map[string]qbCategory, error) {
	body, err := c.Get("torrents/categories", nil)
	if err != nil {
		return nil, errors.New("读取 qB 下载分类失败")
	}
	var categories map[string]qbCategory
	if json.Unmarshal(body, &categories) != nil || categories == nil {
		return nil, errors.New("qB 下载分类响应无效")
	}
	return categories, nil
}

// validTjuptFeedCategoryName 排除 RSS 配置无法原样保存的 qB 分类名称。
func validTjuptFeedCategoryName(name string) bool {
	return name != "" && len(name) <= 128 && strings.TrimSpace(name) == name &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

func qbDefaultSavePath(c *qbClient) (string, error) {
	body, err := c.Get("app/preferences", nil)
	if err != nil {
		return "", errors.New("读取 qB 默认保存目录失败")
	}
	var prefs *struct {
		SavePath string `json:"save_path"`
	}
	if json.Unmarshal(body, &prefs) != nil || prefs == nil {
		return "", errors.New("qB 默认保存目录响应无效")
	}
	return usableQBAbsolutePath(prefs.SavePath), nil
}

// qbCategorySavePath 按 qB 的默认保存目录解析明确配置的相对路径。
// 空配置可能继承父分类的目录，无法由单条分类资料确认。
func qbCategorySavePath(defaultPath, configured string) string {
	if absolute := usableQBAbsolutePath(configured); absolute != "" {
		return absolute
	}
	if defaultPath == "" || !usableQBPath(configured) || strings.HasPrefix(configured, "/") ||
		strings.ContainsRune(configured, ':') || strings.HasPrefix(configured, `\`) {
		return ""
	}
	separator := "/"
	if !strings.HasPrefix(defaultPath, "/") && strings.ContainsRune(defaultPath, '\\') {
		separator = `\`
		configured = strings.ReplaceAll(configured, "/", separator)
	} else if strings.ContainsRune(configured, '\\') {
		if strings.HasPrefix(defaultPath, "/") {
			return ""
		}
		configured = strings.ReplaceAll(configured, `\`, separator)
	}
	return strings.TrimRight(defaultPath, `/\`) + separator + configured
}

// usableQBAbsolutePath 识别下载器操作系统的路径，不依赖服务端自己的操作系统。
func usableQBAbsolutePath(value string) string {
	if !usableQBPath(value) {
		return ""
	}
	if strings.HasPrefix(value, "/") {
		return value
	}
	if len(value) >= 3 && value[1] == ':' && (value[2] == '/' || value[2] == '\\') {
		drive := value[0] | 0x20
		if drive >= 'a' && drive <= 'z' {
			return value
		}
	}
	if strings.HasPrefix(value, `\\`) {
		parts := strings.FieldsFunc(value, qbPathSeparator)
		if len(parts) >= 2 && parts[0] != "?" {
			return value
		}
	}
	return ""
}

func usableQBPath(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	for _, segment := range strings.FieldsFunc(value, qbPathSeparator) {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func qbPathSeparator(r rune) bool { return r == '/' || r == '\\' }
