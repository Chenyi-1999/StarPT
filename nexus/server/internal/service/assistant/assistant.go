package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pt-nexus/server/internal/config"
	"github.com/pt-nexus/server/internal/platform/netproxy"
	"gorm.io/gorm"
)

const (
	maxMessageRunes  = 2000
	maxReplyRunes    = 3000
	maxProviderBytes = 128 << 10
	assistantTimeout = 35 * time.Second
)

var (
	ErrInvalidMessage      = errors.New("指令不能为空，且最多 2000 个字符")
	ErrDisabled            = errors.New("请先配置并启用 AI 助手")
	ErrBusy                = errors.New("AI 助手正在处理其他请求，请稍后再试")
	ErrSummaryUnavailable  = errors.New("无法读取当前项目概况")
	ErrProviderUnavailable = errors.New("模型接口暂时无法使用")
	ErrProviderAuth        = errors.New("模型接口拒绝了身份认证，请检查 API Key")
	ErrProviderLimit       = errors.New("模型接口请求过多或额度不足，请稍后再试")
	ErrProviderTimeout     = errors.New("模型响应超时，请稍后再试")
	ErrProviderReply       = errors.New("模型接口没有返回可用回复")
)

type Service struct {
	settingsPath string
	settingsMu   sync.Mutex
	parallel     chan struct{}
	client       *http.Client
	snapshot     func(context.Context) (projectSnapshot, error)
}

func NewService(dataDir string, db *gorm.DB, downloaders func(bool) []map[string]any, automation func(context.Context) map[string]any) *Service {
	return &Service{
		settingsPath: filepath.Join(dataDir, "assistant-settings.json"),
		parallel:     make(chan struct{}, 4),
		client:       modelClient(),
		snapshot: func(ctx context.Context) (projectSnapshot, error) {
			return readProjectSnapshot(ctx, db, downloaders, automation)
		},
	}
}

type ChatInput struct {
	Message string `json:"message"`
	Page    string `json:"page"`
}

type Action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type Response struct {
	Reply   string   `json:"reply"`
	Actions []Action `json:"actions"`
}

var actionLabels = map[string]string{
	"open_maintenance": "打开种子维护",
	"open_automation":  "打开自动转种",
	"open_downloaders": "打开下载器设置",
	"recheck_missing":  "复核无做种记录",
}

var assistantPages = map[string]string{
	"/": "做种检索", "/torrents": "种子列表", "/data": "种子资料", "/seed-maintenance": "种子维护",
	"/plugins": "插件", "/publish-logs": "发布记录", "/sites": "站点维护",
	"/settings": "系统设置", "/settings/downloader": "下载器设置", "/settings/api": "API 管理",
}

const assistantInstruction = `你是 STARPT 的项目管理助手，用简明中文回答。
只使用提供的本地统计，区分站点配置、下载器启用状态与缓存数据。未提供的站点详情、下载器在线情况或实时数据不要推测。
你可以建议固定操作，操作由用户在面板中选择。不要声称执行过项目变更，不要尝试删除数据、发种、操作外部站点或运行命令。
如果用户想核对下载器无做种记录，可以建议复核；复核仍无记录时只登记待删除。
只输出 JSON 对象，格式为 {"reply":"回复","actions":["操作标识"]}。actions 可留空，只允许下面四个标识：
open_maintenance（打开种子维护）、open_automation（打开自动转种）、open_downloaders（打开下载器设置）、recheck_missing（复核无做种记录）。`

// Chat only reads local counts and sends the operator's message to the provider.
// Proposed action identifiers are data, and have no server-side effects.
func (s *Service) Chat(ctx context.Context, input ChatInput) (Response, error) {
	message := strings.TrimSpace(input.Message)
	if message == "" || utf8.RuneCountInString(message) > maxMessageRunes {
		return Response{}, ErrInvalidMessage
	}
	settings, err := s.loadSettings()
	if err != nil {
		return Response{}, err
	}
	if !settings.Enabled {
		return Response{}, ErrDisabled
	}
	select {
	case s.parallel <- struct{}{}:
		defer func() { <-s.parallel }()
	default:
		return Response{}, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, assistantTimeout)
	defer cancel()
	snapshot, err := s.snapshot(ctx)
	if err != nil {
		return Response{}, ErrSummaryUnavailable
	}
	snapshot.CurrentPage = assistantPages[input.Page]
	return s.complete(ctx, settings, snapshot, message)
}

type modelMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (s *Service) complete(ctx context.Context, settings storedSettings, snapshot projectSnapshot, message string) (Response, error) {
	// projectSnapshot is a typed allowlist of application counts and switches.
	summary, err := json.Marshal(snapshot)
	if err != nil {
		return Response{}, ErrSummaryUnavailable
	}
	payload := struct {
		Model     string         `json:"model"`
		Messages  []modelMessage `json:"messages"`
		MaxTokens int            `json:"max_tokens"`
	}{
		Model: settings.Model,
		Messages: []modelMessage{
			{Role: "system", Content: assistantInstruction + "\nSTARPT 当前本地概况：" + string(summary)},
			{Role: "user", Content: message},
		},
		MaxTokens: 900,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Response{}, ErrInvalidMessage
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, settings.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Response{}, ErrProviderUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if settings.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+settings.APIKey)
	}
	res, err := s.client.Do(req)
	if err != nil {
		var netErr net.Error
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			return Response{}, ErrProviderTimeout
		}
		return Response{}, ErrProviderUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return Response{}, ErrProviderAuth
	case http.StatusTooManyRequests:
		return Response{}, ErrProviderLimit
	default:
		return Response{}, ErrProviderUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxProviderBytes+1))
	if err != nil || len(raw) > maxProviderBytes {
		return Response{}, ErrProviderReply
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &completion); err != nil || len(completion.Choices) == 0 {
		return Response{}, ErrProviderReply
	}
	return parseReply(completion.Choices[0].Message.Content, settings.APIKey)
}

func parseReply(content, apiKey string) (Response, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return Response{}, ErrProviderReply
	}
	result := Response{Actions: []Action{}}
	// Accept a Markdown JSON fence from otherwise compatible providers.
	structured := content
	if strings.HasSuffix(structured, "```") {
		if rest, ok := strings.CutPrefix(structured, "```json"); ok {
			structured = strings.TrimSpace(strings.TrimSuffix(rest, "```"))
		}
	}
	var decoded struct {
		Reply   string   `json:"reply"`
		Actions []string `json:"actions"`
	}
	result.Reply = content
	if err := json.Unmarshal([]byte(structured), &decoded); err == nil && strings.TrimSpace(decoded.Reply) != "" {
		result.Reply = strings.TrimSpace(decoded.Reply)
		seen := make(map[string]bool, len(actionLabels))
		for _, id := range decoded.Actions {
			if label, ok := actionLabels[id]; ok && !seen[id] {
				result.Actions = append(result.Actions, Action{ID: id, Label: label})
				seen[id] = true
			}
		}
	}
	if apiKey != "" {
		result.Reply = strings.ReplaceAll(result.Reply, apiKey, "[已隐藏的密钥]")
	}
	if runes := []rune(result.Reply); len(runes) > maxReplyRunes {
		result.Reply = string(runes[:maxReplyRunes]) + "…"
	}
	return result, nil
}

func modelClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext:            dialPublicProvider,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    8 * time.Second,
			IdleConnTimeout:        60 * time.Second,
			MaxIdleConns:           4,
			MaxResponseHeaderBytes: 64 << 10,
		},
		Timeout: assistantTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func dialPublicProvider(ctx context.Context, network, endpoint string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, ErrProviderUnavailable
	}
	var addresses []netip.Addr
	if addr, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{addr}
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(addresses) == 0 {
			return nil, ErrProviderUnavailable
		}
	}
	for _, addr := range addresses {
		if addr.Zone() != "" || !config.IsPTGenPublicAddress(addr) {
			return nil, ErrProviderUnavailable
		}
	}
	for _, addr := range addresses {
		// Pin the validated numeric address. No environment proxy or redirect can
		// bypass this resolution check or the project's protected-server guard.
		conn, err := netproxy.ProtectedDialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrProviderUnavailable
}
