package automation

import (
	"encoding/json"
	"errors"
	"math"
	"path"
	"sort"
	"strings"
	"time"
)

const GiB int64 = 1024 * 1024 * 1024

// MaxBatchIntervalSeconds 将等待时间保持在各平台可表示的整数秒范围内。
const MaxBatchIntervalSeconds = math.MaxInt32

// Settings 定义安全默认值。全局执行与自动发布开关相互独立。
type Settings struct {
	Enabled                bool    `json:"enabled"`
	AutoPublish            bool    `json:"auto_publish"`
	ScheduleEnabled        bool    `json:"schedule_enabled"`
	ScheduleDay            int     `json:"schedule_day"`
	ScheduleTime           string  `json:"schedule_time"`
	Timezone               string  `json:"timezone"`
	MonthlyLimit           int     `json:"monthly_limit"`
	BatchSize              int     `json:"batch_size"`
	BatchIntervalSeconds   int     `json:"batch_interval_seconds"`
	DuplicateAction        string  `json:"duplicate_action"`
	DuplicateDirectory     string  `json:"duplicate_directory"`
	MinSizeGiB             float64 `json:"min_size_gib"`
	MaxSizeGiB             float64 `json:"max_size_gib"`
	MinSeeders             int     `json:"min_seeders"`
	MinLeechers            int     `json:"min_leechers"`
	ReserveSpaceGiB        float64 `json:"reserve_space_gib"`
	PreferOfficial         bool    `json:"prefer_official"`        // 兼容旧客户端；官种资格始终验证。
	TargetAbsentPriority   bool    `json:"target_absent_priority"` // 兼容旧客户端；目标查重始终验证。
	SourceSite             string  `json:"source_site"`
	TargetSite             string  `json:"target_site"`
	DownloaderID           string  `json:"downloader_id"`
	SavePath               string  `json:"save_path"`
	SourceDownloadCategory string  `json:"source_download_category"`
	SourceUseCategoryPath  bool    `json:"source_use_category_path"`
	TargetTags             string  `json:"target_tags"`
	TargetCategory         string  `json:"target_category"`
	TargetSavePath         string  `json:"target_save_path"`

	TargetSites []string `json:"target_sites"`
}

// Candidate 为只读扫描结果；种子字节只在内存处理，不向 API 导出。
type Candidate struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	SourceCategory       string   `json:"source_category,omitempty"`
	Size                 int64    `json:"size"`
	InfoHash             string   `json:"info_hash"`
	Seeders              int      `json:"seeders"`
	Leechers             int      `json:"leechers"`
	Official             bool     `json:"official"`
	Episode              bool     `json:"episode"`
	PreviouslyDownloaded bool     `json:"previously_downloaded"`
	RestrictionsKnown    bool     `json:"restrictions_known"`
	Allowed              bool     `json:"allowed"`
	DuplicateKnown       bool     `json:"duplicate_known"`
	Duplicate            bool     `json:"duplicate"`
	Eligible             bool     `json:"eligible"`
	Reasons              []string `json:"reasons"`
	Torrent              []byte   `json:"-"`
	DetailURL            string   `json:"detail_url,omitempty"`

	Targets []TargetCheck `json:"targets,omitempty"`
}

// TargetCheck 记录同一源资源对单个目标站的独立只读检查结果。
type TargetCheck struct {
	Site      string   `json:"site"`
	Eligible  bool     `json:"eligible"`
	Reasons   []string `json:"reasons"`
	Pending   bool     `json:"pending,omitempty"`
	Duplicate bool     `json:"duplicate,omitempty"`
}

// TargetIDs 返回按配置顺序排列的目标站，并兼容旧的单目标配置。
func (s Settings) TargetIDs() []string {
	if s.TargetSites != nil {
		return s.TargetSites
	}
	return []string{s.TargetSite}
}

// Defaults 返回关闭执行和调度的首装配置。
func Defaults() Settings {
	return Settings{ScheduleDay: 1, ScheduleTime: "02:00", Timezone: "Asia/Shanghai", MonthlyLimit: 6, BatchSize: 20, DuplicateAction: "keep", MinSizeGiB: 1, MaxSizeGiB: 10, MinSeeders: 3, PreferOfficial: true, TargetAbsentPriority: true, SourceSite: "zmpt", TargetSite: "novahd"}
}

// DecodeSettings 读取完整配置并校验边界，损坏配置不会启用模块。
func DecodeSettings(raw string) (Settings, error) {
	v := Defaults()
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return v, err
		}
	}
	v.normalizeTargets()
	return v, Validate(v)
}

// MergeSettings 只保留受支持的字段，忽略旧客户端提交的月度体积预算。
func MergeSettings(current Settings, patch map[string]any) (Settings, error) {
	data, _ := json.Marshal(current)
	all := map[string]any{}
	_ = json.Unmarshal(data, &all)
	for key, val := range patch {
		if key == "monthly_budget_gib" {
			continue
		}
		if _, ok := all[key]; !ok {
			return current, errors.New("未知自动化设置字段: " + key)
		}
		if key == "batch_interval_seconds" && val == nil {
			return current, errors.New("批次间隔需填写非负整数秒")
		}
		all[key] = val
	}
	if _, legacy := patch["target_site"]; legacy {
		if _, multi := patch["target_sites"]; !multi {
			all["target_sites"] = nil
		}
	}
	data, err := json.Marshal(all)
	if err != nil {
		return current, err
	}
	var next Settings
	if err = json.Unmarshal(data, &next); err != nil {
		return current, errors.New("自动化设置类型错误")
	}
	next.SourceDownloadCategory = strings.TrimSpace(next.SourceDownloadCategory)
	next.TargetTags = strings.TrimSpace(next.TargetTags)
	next.TargetCategory = strings.TrimSpace(next.TargetCategory)
	next.TargetSavePath = strings.TrimSpace(next.TargetSavePath)
	next.normalizeTargets()
	return next, Validate(next)
}

func (s *Settings) normalizeTargets() {
	s.SourceSite = strings.TrimSpace(s.SourceSite)
	s.TargetSite = strings.TrimSpace(s.TargetSite)
	for i := range s.TargetSites {
		s.TargetSites[i] = strings.TrimSpace(s.TargetSites[i])
	}
	if len(s.TargetSites) > 0 {
		s.TargetSite = s.TargetSites[0]
	}
}

// Validate 拒绝会破坏配额、调度或路径约束的配置。
func Validate(s Settings) error {
	if strings.ContainsAny(s.SourceDownloadCategory+s.SavePath, "\x00\r\n") {
		return errors.New("源种下载设置不能包含换行或空字符")
	}
	if s.SourceUseCategoryPath && strings.TrimSpace(s.SourceDownloadCategory) == "" {
		return errors.New("使用分类目录前需选择源种下载分类")
	}
	if strings.ContainsAny(s.TargetTags+s.TargetCategory+s.TargetSavePath, "\x00\r\n") {
		return errors.New("目标做种设置不能包含换行或空字符")
	}
	for _, tag := range strings.Split(s.TargetTags, ",") {
		name := strings.TrimSpace(tag)
		if strings.HasPrefix(name, "starpt-target-auto-") || strings.HasPrefix(name, "starpt-auto-") {
			return errors.New("不能将自动任务归属标记设置为目标标签")
		}
	}
	if s.MonthlyLimit < 1 || s.MonthlyLimit > 100 || s.MinSeeders < 0 || s.MinSeeders > 100000 || s.MinLeechers < 0 || s.MinLeechers > 100000 {
		return errors.New("月度次数需为 1–100，做种数不可为负")
	}
	if s.BatchSize < 1 || s.BatchSize > 100 {
		return errors.New("每批种子数量需为 1–100")
	}
	if s.BatchIntervalSeconds < 0 || s.BatchIntervalSeconds > MaxBatchIntervalSeconds {
		return errors.New("批次间隔需为 0–2147483647 秒")
	}
	switch s.DuplicateAction {
	case "keep", "delete":
	case "move":
		destination := strings.TrimRight(s.DuplicateDirectory, "/")
		if !path.IsAbs(destination) || path.Clean(destination) != destination || strings.TrimSpace(s.DuplicateDirectory) != s.DuplicateDirectory || strings.ContainsAny(destination, "\\:\x00\r\n") {
			return errors.New("移动重复种子需要填写下载器内规范的 Linux 绝对目录")
		}
		if !s.SourceUseCategoryPath && destination == strings.TrimRight(s.SavePath, "/") {
			return errors.New("重复目录须与下载保存目录不同")
		}
	default:
		return errors.New("请选择有效的重复种子处理方式")
	}
	for _, n := range []float64{s.MinSizeGiB, s.MaxSizeGiB} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n > 100000 {
			return errors.New("体积必须为有限正数")
		}
	}
	if math.IsNaN(s.ReserveSpaceGiB) || math.IsInf(s.ReserveSpaceGiB, 0) || s.ReserveSpaceGiB < 0 || s.ReserveSpaceGiB > 100000 {
		return errors.New("保留空间需为有限非负数")
	}
	if s.MinSizeGiB > s.MaxSizeGiB {
		return errors.New("最小种子体积不能大于最大种子体积")
	}
	if s.Timezone != "Asia/Shanghai" || s.ScheduleDay < 1 || s.ScheduleDay > 28 {
		return errors.New("调度必须使用上海时区且日期为 1–28")
	}
	if _, err := time.Parse("15:04", s.ScheduleTime); err != nil {
		return errors.New("调度时间应为 HH:mm")
	}
	targets := s.TargetIDs()
	if len(targets) == 0 || len(targets) > 5 {
		return errors.New("请选择 1–5 个目标站")
	}
	if strings.TrimSpace(s.SourceSite) == "" {
		return errors.New("请选择不同的源站和目标站")
	}
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(s.SourceSite)): true}
	for _, target := range targets {
		key := strings.ToLower(strings.TrimSpace(target))
		if key == "" || seen[key] {
			return errors.New("目标站不能重复，也不能与源站相同")
		}
		seen[key] = true
	}
	if len(targets) > 1 && s.DuplicateAction != "keep" {
		return errors.New("多目标同时转种时，重复处理请选择保留下载")
	}
	if s.Enabled && strings.TrimSpace(s.DownloaderID) == "" {
		return errors.New("启用前需选择原生下载器")
	}
	return nil
}

// IsFilmTVCategory 仅允许站点明确归类为影视的标准类别。
func IsFilmTVCategory(category string) bool {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "category.movie", "category.tv_series", "category.tv_shows", "category.animation",
		"category.documentaries", "category.short_play", "category.playlet":
		return true
	default:
		return false
	}
}

// FilmTVRejection 给出未知类别或非影视类别的候选排除原因。
func FilmTVRejection(category string) string {
	if IsFilmTVCategory(category) {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "":
		return "无法确认源站影视分类"
	case "category.music", "category.mv", "category.audiobook":
		return "源站分类为音乐或音频，已排除"
	default:
		return "源站分类不属于影视，已排除"
	}
}

// SourceRejection 返回可在读取种子元数据前确定的源站排除原因。
// 返回空列表时仍需核验完整体积、做种情况和目标站查重，未确认官方身份的候选不通过。
func SourceRejection(c Candidate) []string {
	reasons := []string{}
	if reason := FilmTVRejection(c.SourceCategory); reason != "" {
		reasons = append(reasons, reason)
	}
	if !c.Official {
		reasons = append(reasons, "未确认源站官种")
	}
	if !c.RestrictionsKnown {
		reasons = append(reasons, "禁转检查未知")
	} else if !c.Allowed {
		reasons = append(reasons, "源站禁止或限制转载")
	}
	if c.Episode {
		reasons = append(reasons, "源站标记为分集")
	}
	if c.PreviouslyDownloaded {
		reasons = append(reasons, "源种子已下载或正在下载")
	}
	return reasons
}

// Evaluate 校验源站资格、目标缺失和完整种子信息，任一条件不满足则拒绝。
func Evaluate(c Candidate, s Settings) Candidate {
	return evaluate(c, s, true)
}

// EvaluateForPublishReceipt 校验源站资格及种子规则，目标站重复由发布回执判定。
func EvaluateForPublishReceipt(c Candidate, s Settings) Candidate {
	return evaluate(c, s, false)
}

func evaluate(c Candidate, s Settings, requireTargetCheck bool) Candidate {
	c.Reasons = SourceRejection(c)
	if len(c.Reasons) > 0 && len(c.Torrent) == 0 {
		// 源站已确定排除，且读取器未访问种子下载或目标查重地址。
		c.Eligible = false
		return c
	}
	if requireTargetCheck && !c.DuplicateKnown {
		c.Reasons = append(c.Reasons, "目标查重未知")
	} else if requireTargetCheck && c.Duplicate {
		c.Reasons = append(c.Reasons, "目标已有种子")
	}
	if c.Size < int64(s.MinSizeGiB*float64(GiB)) || c.Size > int64(s.MaxSizeGiB*float64(GiB)) {
		c.Reasons = append(c.Reasons, "完整种子体积不符合规则")
	}
	if c.Seeders < s.MinSeeders {
		c.Reasons = append(c.Reasons, "做种数不足")
	}
	if s.MinLeechers > 0 && c.Leechers < s.MinLeechers {
		c.Reasons = append(c.Reasons, "下载数未知或不足")
	}
	if len(c.InfoHash) != 40 || len(c.Torrent) == 0 {
		c.Reasons = append(c.Reasons, "缺少完整种子元数据")
	}
	c.Eligible = len(c.Reasons) == 0
	return c
}

// Rank 将合格条目按完整体积升序排列，同体积优先当前做种数较多的条目。
func Rank(rows []Candidate, _ Settings) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Eligible != b.Eligible {
			return a.Eligible
		}
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		return a.Seeders > b.Seeders
	})
}

// Month 按固定上海时区生成配额月份，与宿主机时区无关。
func Month(now time.Time) string {
	return now.In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01")
}

// Due 判断当月计划时刻是否到达；调度默认关闭。
func Due(now time.Time, s Settings) bool {
	if !s.Enabled || !s.ScheduleEnabled {
		return false
	}
	local := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	clock, _ := time.Parse("15:04", s.ScheduleTime)
	due := time.Date(local.Year(), local.Month(), s.ScheduleDay, clock.Hour(), clock.Minute(), 0, 0, local.Location())
	return !local.Before(due)
}
