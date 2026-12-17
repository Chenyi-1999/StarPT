package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	acquireextract "github.com/pt-nexus/server/internal/service/acquire/extract"
	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"golang.org/x/net/html"
)

// Profile 是扫描所需的无秘密站点声明；Cookie 与订阅地址分别注入。
type Profile struct {
	ID             string   `json:"id"`
	BaseURL        string   `json:"base_url"`
	OfficialGroups []string `json:"official_groups"`
	AnnounceHosts  []string `json:"announce_hosts"`
	Paths          struct {
		Listing  string `json:"listing"`
		Detail   string `json:"detail"`
		Download string `json:"download"`
		Search   string `json:"search"`
	} `json:"paths"`
	Selectors struct {
		Table              string `json:"table"`
		DetailLink         string `json:"detail_link"`
		Title              string `json:"title"`
		Description        string `json:"description"`
		DownloadLink       string `json:"download_link"`
		Tags               string `json:"tags"`
		Peers              string `json:"peers"`
		RestrictionAllowed string `json:"restriction_allowed"`
		RestrictionDenied  string `json:"restriction_denied"`
		SearchEmpty        string `json:"search_empty"`
		SearchResults      string `json:"search_results"`
		Seeders            string `json:"seeders"`
		Leechers           string `json:"leechers"`
		Official           string `json:"official"`
	} `json:"selectors"`
}

// Scanner 只使用 GET 读取站点和种子元信息；不保存文件、不改配额、不调用下载器。
type Scanner struct{ Client *http.Client }

type inspectionStage uint8

const (
	inspectPreview inspectionStage = iota
	inspectDownload
	inspectPublish
)

// NewScanner 创建有界请求的读取器，使用全局受保护传输层。
func NewScanner() *Scanner { return &Scanner{Client: &http.Client{Timeout: 30 * time.Second}} }

// ProfileFrom 将公共站点声明转成扫描视图，避免持有凭据。
func ProfileFrom(value any) (Profile, error) {
	var p Profile
	raw, err := json.Marshal(value)
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(raw, &p)
	return p, err
}

// ScanOptions 将候选限制在选中标识内，并排除已处理标识；空的选中集合表示扫描全部候选。
type ScanOptions struct {
	SelectedIDs map[string]bool
	ExcludedIDs map[string]bool
}

// Scan 从 RSS 或列表扫描候选，读取详情与完整种子验证查重和资格，仅在结果中保留元数据。
// 某些读取暂时失败时，同时返回已核验的候选和错误，由调用方在下载历史核对后决定是否重试。
func (s *Scanner) Scan(ctx context.Context, source, target Profile, sourceCookie, targetCookie, rss string, settings policy.Settings, options ...ScanOptions) ([]policy.Candidate, error) {
	var scope ScanOptions
	if len(options) > 0 {
		scope = options[0]
	}
	base, zmpt := zmptListing(source)
	failures := &scanReadFailures{}
	ctx = context.WithValue(ctx, scanReadFailuresKey{}, failures)
	hasEligible := false
	// 默认保持 50 条详情请求的上限，较大的月度配置允许读取更多筛选后的条目。
	detailLimit := 50
	if zmpt {
		detailLimit = min(200, max(detailLimit, settings.MonthlyLimit*2))
	}
	seen := map[string]bool{}
	rows := []policy.Candidate{}
	inspected, listedSkips := 0, 0
	remaining := len(scope.SelectedIDs)
	selectedOnly := remaining > 0
	// 已找到的选中项不再驱动翻页，即使它在列表中已被排除。
	canContinue := func() bool {
		return inspected < detailLimit && (!selectedOnly || remaining > 0)
	}
	consume := func(entries []sourceListingEntry) {
		for _, entry := range entries {
			if ctx.Err() != nil || !canContinue() {
				break
			}
			if seen[entry.id] {
				continue
			}
			seen[entry.id] = true
			if selectedOnly {
				if !scope.SelectedIDs[entry.id] {
					continue
				}
				remaining--
			}
			if scope.ExcludedIDs[entry.id] {
				continue
			}
			var reasons []string
			if zmpt {
				reasons = entry.flags.zmptListingRejections()
			}
			if len(reasons) > 0 {
				if listedSkips < 50 {
					seeders := -1
					if entry.seedersKnown {
						seeders = entry.seeders
					}
					c := policy.Candidate{
						ID: entry.id, Title: entry.title, Seeders: seeders, Leechers: -1,
						Reasons: reasons, Eligible: false,
					}
					applySourceEvidence(&c, entry.flags)
					rows = append(rows, c)
					listedSkips++
				}
				continue
			}
			inspected++
			reportScanProgress(ctx, ScanProgress{Stage: "detail", Current: inspected, Completed: inspected - 1})
			c, err := s.inspect(ctx, source, target, sourceCookie, targetCookie, entry, inspectPreview)
			reportScanProgress(ctx, ScanProgress{Stage: "detail", Completed: inspected})
			if err != nil {
				c.Reasons = []string{"详情或查重读取失败"}
			} else {
				c = policy.Evaluate(c, settings)
				hasEligible = hasEligible || c.Eligible
			}
			// 预留只使用已验证的元数据，正式下载前会重新获取完整种子。
			c.Torrent = nil
			rows = append(rows, c)
		}
	}
	if zmpt {
		for page := 0; page < zmptListingPageLimit && canContinue(); page++ {
			reportScanProgress(ctx, ScanProgress{Stage: "listing", Page: page + 1, Completed: inspected})
			doc, err := s.readListing(ctx, zmptListingURL(base, settings, page), sourceCookie)
			if err != nil {
				var temporary *TemporaryReadError
				if hasEligible && errors.As(err, &temporary) {
					break
				}
				return nil, err
			}
			entries := zmptListingEntries(doc, source)
			if len(entries) == 0 {
				break
			}
			before := len(seen)
			consume(entries)
			if len(seen) == before {
				break
			}
		}
	} else {
		reportScanProgress(ctx, ScanProgress{Stage: "listing"})
		entries, err := s.genericSourceEntries(ctx, source, sourceCookie, rss)
		if err != nil {
			return nil, err
		}
		consume(entries)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasEligible && failures.first != nil {
		return nil, failures.first
	}
	for i := range rows {
		rows[i].DetailURL = candidateDetailURL(source, rows[i].ID)
	}
	policy.Rank(rows, settings)
	return rows, failures.first
}

// Inspect 读取详情中的明确权限、做种数和完整 torrent。未知结构保持拒绝。
func (s *Scanner) Inspect(ctx context.Context, source, target Profile, sourceCookie, targetCookie, id string) (policy.Candidate, error) {
	return s.inspect(ctx, source, target, sourceCookie, targetCookie, sourceListingEntry{id: id}, inspectDownload)
}

// InspectForPublish 复核已完成任务的源站资格和载荷。按发布回执判重的目标不再查询搜索页。
// 它允许已跟踪任务读取完整证据，保留源站的已下载标记给调用方。
func (s *Scanner) InspectForPublish(ctx context.Context, source, target Profile, sourceCookie, targetCookie, id string) (policy.Candidate, error) {
	return s.inspect(ctx, source, target, sourceCookie, targetCookie, sourceListingEntry{id: id}, inspectPublish)
}

func (s *Scanner) inspect(ctx context.Context, source, target Profile, sourceCookie, targetCookie string, entry sourceListingEntry, stage inspectionStage) (policy.Candidate, error) {
	c := policy.Candidate{ID: entry.id, Title: entry.title, Seeders: -1, Leechers: -1}
	if entry.seedersKnown {
		c.Seeders = entry.seeders
	}
	listedEntry := entry
	doc, _, err := s.sourceDetail(ctx, source, sourceCookie, entry.id)
	if err != nil {
		return c, err
	}
	listing, zmpt := zmptListing(source)
	titles := Select(doc, source.Selectors.Title)
	if zmpt {
		if headings := Select(doc, "h1#top"); len(headings) > 0 {
			titles = headings
		}
	}
	if len(titles) > 0 {
		title := strings.TrimSpace(text(titles[0]))
		if zmpt {
			title = zmptTitle(titles[0])
		}
		if title != "" {
			c.Title = title
		}
	}
	c.SourceCategory = declaredSourceCategory(doc, source)
	c.RestrictionsKnown, c.Allowed = Restrictions(doc, source)
	applySourceEvidence(&c, entry.flags)
	applySourceEvidence(&c, detailSourceEvidence(doc, source, zmpt))
	if zmpt && stage != inspectPreview && c.RestrictionsKnown && c.Allowed && !c.Episode {
		row, rowErr := s.recheckZmptListingEntry(ctx, listing, source, sourceCookie, entry.id, c.Title)
		if rowErr != nil {
			return c, rowErr
		}
		applySourceEvidence(&c, row.flags)
		listedEntry = row
	}
	seedSelector := source.Selectors.Seeders
	if seedSelector == "" {
		seedSelector = source.Selectors.Peers
	}
	if nodes := Select(doc, seedSelector); len(nodes) > 0 {
		match := regexp.MustCompile(`\d+`).FindString(strings.ReplaceAll(text(nodes[0]), ",", ""))
		if match != "" {
			c.Seeders, _ = strconv.Atoi(match)
		}
	}
	if nodes := Select(doc, source.Selectors.Leechers); len(nodes) > 0 {
		match := regexp.MustCompile(`\d+`).FindString(strings.ReplaceAll(text(nodes[0]), ",", ""))
		if match != "" {
			c.Leechers, _ = strconv.Atoi(match)
		}
	}
	nativeSeeders, nativeLeechers := PeerCounts(doc)
	if source.Selectors.Seeders == "" && nativeSeeders >= 0 {
		c.Seeders = nativeSeeders
	}
	if zmpt && listedEntry.seedersKnown {
		c.Seeders = listedEntry.seeders
	}
	if source.Selectors.Leechers == "" && nativeLeechers >= 0 {
		c.Leechers = nativeLeechers
	}
	if !zmpt {
		c.Official = c.Official || len(Select(doc, source.Selectors.Official)) > 0
		for _, group := range source.OfficialGroups {
			if strings.HasSuffix(strings.ToLower(c.Title), "-"+strings.ToLower(strings.TrimSpace(group))) {
				c.Official = true
			}
		}
	}
	checked := c
	if stage == inspectPublish {
		checked.PreviouslyDownloaded = false
	}
	if len(policy.SourceRejection(checked)) > 0 {
		return c, nil
	}
	data, meta, err := s.sourceTorrent(ctx, source, sourceCookie, entry.id, doc)
	if err != nil {
		return c, err
	}
	c.Torrent = data
	c.Size = meta.Size
	c.InfoHash = meta.InfoHash
	if c.Title == "" {
		c.Title = meta.Name
	}
	if stage == inspectPublish && target.UsesPublishReceiptForDuplicates() {
		return c, nil
	}
	if isNovaHD(target) {
		c.DuplicateKnown, c.Duplicate = s.novaHDDuplicate(ctx, source, target, targetCookie, doc, c)
		return c, nil
	}
	search, err := Endpoint(target, target.Paths.Search, entry.id, c.Title, c.InfoHash)
	if err != nil {
		return c, err
	}
	body, err := s.get(ctx, search, targetCookie, 4<<20)
	if err != nil {
		return c, err
	}
	doc, err = html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return c, err
	}
	c.DuplicateKnown, c.Duplicate = DuplicateEvidence(doc, target)
	return c, nil
}

// declaredSourceCategory 读取种子详情分类。织梦只取基本信息，排除其它版本区域。
func declaredSourceCategory(doc *html.Node, source Profile) string {
	ignored := `form, nav, header, #kdescr, #description, #descr, .torrent-description, .description, textarea, template, [hidden], [aria-hidden="true"]`
	basicInfoOnly := IsZmPTSource(source)
	if basicInfoOnly {
		ignored += ", #kothercopy"
	}
	if source.Selectors.Description != "" {
		ignored += ", " + source.Selectors.Description
	}
	excluded := map[*html.Node]bool{}
	for _, node := range Select(doc, ignored) {
		excluded[node] = true
	}
	return acquireextract.DeclaredSourceCategory(doc, source.ID, excluded, basicInfoOnly)
}

// TorrentAt 下载指定目标详情页对应的种子，用于核对，绝不上传或编辑。
func (s *Scanner) TorrentAt(ctx context.Context, p Profile, cookie, detail string) ([]byte, string, error) {
	u, err := sameOrigin(p.BaseURL, detail)
	if err != nil {
		return nil, "", err
	}
	id := torrentID(u)
	if id == "" {
		return nil, "", errors.New("目标详情地址缺少种子标识")
	}
	body, err := s.get(ctx, u, cookie, 4<<20)
	if err != nil {
		return nil, "", err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, "", err
	}
	download, err := Endpoint(p, p.Paths.Download, id, "", "")
	if err != nil {
		return nil, "", err
	}
	if nodes := Select(doc, p.Selectors.DownloadLink); len(nodes) > 0 {
		download, err = sameOrigin(p.BaseURL, attr(nodes[0], "href"))
		if err != nil {
			return nil, "", err
		}
	}
	data, err := s.get(ctx, download, cookie, 8<<20)
	return data, u, err
}

// Endpoint 严格限制声明路径在当前站点同源，避免从正文跳转到其他服务。
func Endpoint(p Profile, path, id, query, hash string) (string, error) {
	if path == "" {
		return "", errors.New("站点缺少自动化路径")
	}
	path = strings.NewReplacer("{id}", url.QueryEscape(id), "{query}", url.QueryEscape(query), "{hash}", url.QueryEscape(hash)).Replace(path)
	return sameOrigin(p.BaseURL, path)
}
func sameOrigin(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil || b.Host == "" {
		return "", errors.New("站点地址无效")
	}
	u, err := url.Parse(ref)
	if err != nil {
		return "", errors.New("站点路径无效")
	}
	u = b.ResolveReference(u)
	if u.Scheme != b.Scheme || !strings.EqualFold(u.Host, b.Host) || u.User != nil || u.Fragment != "" {
		return "", errors.New("站点链接必须保持同源")
	}
	return u.String(), nil
}

// ReadTransportFailureMessage 也是旧版本记录的读取失败原因，供升级后识别可恢复的批次。
const ReadTransportFailureMessage = "站点读取失败，请检查凭据和网络保护设置"

// TemporaryReadError 表示只读站点请求可按退避重试，不含原始地址或凭据。
type TemporaryReadError struct{ message string }

func (e *TemporaryReadError) Error() string { return e.message }

type scanReadFailuresKey struct{}
type scanReadFailures struct{ first error }

// temporaryReadError 记录本次扫描中可能被逐条查重隐藏的临时错误，仍保留已核验的合格候选。
func temporaryReadError(ctx context.Context, message string) error {
	err := &TemporaryReadError{message: message}
	if failures, ok := ctx.Value(scanReadFailuresKey{}).(*scanReadFailures); ok && failures.first == nil {
		failures.first = err
	}
	return err
}

// get 限制读取体积并拒绝跨站或不匹配的重定向，只为可恢复的读取错误标记重试。
func (s *Scanner) get(ctx context.Context, target, cookie string, limit int64, acceptURL ...func(*url.URL) bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("读取地址无效")
	}
	if len(acceptURL) > 0 && !acceptURL[0](req.URL) {
		return nil, errors.New("读取地址的种子标识无效")
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", "PTNexus-Automation/1.0")
	client := *s.Client
	redirectRejected := false
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			redirectRejected = true
			return errors.New("站点重定向过多")
		}
		if req.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.User != nil || req.URL.Fragment != "" {
			redirectRejected = true
			return errors.New("拒绝跨站重定向")
		}
		if len(acceptURL) > 0 && !acceptURL[0](req.URL) {
			redirectRejected = true
			return errors.New("拒绝跳转到其他源站资源")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		if redirectRejected {
			return nil, errors.New("站点重定向未通过安全校验")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, temporaryReadError(ctx, ReadTransportFailureMessage)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		message := fmt.Sprintf("站点返回状态 %d", resp.StatusCode)
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode >= 500 && resp.StatusCode <= 599) {
			return nil, temporaryReadError(ctx, message)
		}
		return nil, errors.New(message)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, temporaryReadError(ctx, "站点响应读取失败")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("站点响应超出限制")
	}
	return data, nil
}
func torrentID(link string) string {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return ""
	}
	for _, key := range []string{"id", "torrent_id"} {
		if v := u.Query().Get(key); regexp.MustCompile(`^[0-9]+$`).MatchString(v) {
			return v
		}
	}
	m := regexp.MustCompile(`/(?:details|torrent|torrents)/(\d+)(?:/|$)`).FindStringSubmatch(u.Path)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func text(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(text(c))
		b.WriteByte(' ')
	}
	return b.String()
}
