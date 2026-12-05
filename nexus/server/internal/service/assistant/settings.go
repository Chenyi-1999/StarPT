package assistant

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/pt-nexus/server/internal/config"
)

const maxSettingsBytes = 12 << 10

var (
	ErrSettingsUnavailable = errors.New("AI 配置无法读取或保存")
	providerHostPattern    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
	providerPathPattern    = regexp.MustCompile(`^(?:/[a-zA-Z0-9._~-]+)*$`)
)

// Settings is the administrator-facing view. APIKey is only present in server storage.
type Settings struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	HasAPIKey bool   `json:"has_api_key"`
}

type SettingsInput struct {
	Enabled     bool   `json:"enabled"`
	BaseURL     string `json:"base_url"`
	Model       string `json:"model"`
	APIKey      string `json:"api_key"`
	ClearAPIKey bool   `json:"clear_api_key"`
}

type storedSettings struct {
	Enabled bool   `json:"enabled"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key,omitempty"`
}

func (s storedSettings) view() Settings {
	return Settings{Enabled: s.Enabled, BaseURL: s.BaseURL, Model: s.Model, HasAPIKey: s.APIKey != ""}
}

func (s *Service) Settings() (Settings, error) {
	config, err := s.loadSettings()
	return config.view(), err
}

// SaveSettings serializes key preservation and replacement. The private file is
// separate from the generic settings APIs and only replaced after a complete write.
func (s *Service) SaveSettings(input SettingsInput) (Settings, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	current, err := s.readSettings()
	if err != nil {
		return Settings{}, err
	}
	next := storedSettings{
		Enabled: input.Enabled, BaseURL: input.BaseURL, Model: input.Model, APIKey: strings.TrimSpace(input.APIKey),
	}
	if input.ClearAPIKey && next.APIKey != "" {
		return Settings{}, errors.New("请选择替换或清除模型 API Key")
	}
	if err := normalizeSettings(&next); err != nil {
		return Settings{}, err
	}
	// 已保存的密钥只用于原模型接口。
	if next.APIKey == "" && !input.ClearAPIKey && next.BaseURL == current.BaseURL {
		next.APIKey = current.APIKey
	}
	if err := writeSettings(s.settingsPath, next); err != nil {
		return Settings{}, ErrSettingsUnavailable
	}
	return next.view(), nil
}

func (s *Service) loadSettings() (storedSettings, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.readSettings()
}

func (s *Service) readSettings() (storedSettings, error) {
	file, err := os.Open(s.settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return storedSettings{}, nil
	}
	if err != nil {
		return storedSettings{}, ErrSettingsUnavailable
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSettingsBytes+1))
	var value *storedSettings
	if err != nil || len(data) > maxSettingsBytes || json.Unmarshal(data, &value) != nil || value == nil || normalizeSettings(value) != nil {
		return storedSettings{}, ErrSettingsUnavailable
	}
	return *value, nil
}

func writeSettings(filename string, value storedSettings) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(filename), ".assistant-settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filename)
}

func normalizeSettings(value *storedSettings) error {
	value.BaseURL = strings.TrimSpace(value.BaseURL)
	value.Model = strings.TrimSpace(value.Model)
	if value.Enabled && (value.BaseURL == "" || value.Model == "") {
		return errors.New("启用 AI 助手前请填写模型接口地址和模型名称")
	}
	if value.BaseURL != "" {
		baseURL, err := normalizeProviderURL(value.BaseURL)
		if err != nil {
			return err
		}
		value.BaseURL = baseURL
	}
	if len(value.Model) > 160 || strings.IndexFunc(value.Model, unicode.IsControl) >= 0 {
		return errors.New("模型名称过长或包含无效字符")
	}
	if len(value.APIKey) > 2048 || strings.IndexFunc(value.APIKey, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return errors.New("模型 API Key 过长或包含无效字符")
	}
	return nil
}

func normalizeProviderURL(raw string) (string, error) {
	endpoint, err := url.Parse(raw)
	if len(raw) > 1024 || err != nil || endpoint.Scheme != "https" || endpoint.User != nil ||
		endpoint.Hostname() == "" || endpoint.Opaque != "" || endpoint.ForceQuery ||
		endpoint.RawQuery != "" || strings.Contains(raw, "#") || strings.ContainsAny(raw, "\r\n\t") {
		return "", errors.New("请填写公网 HTTPS API 地址，密钥单独填写")
	}
	host := strings.ToLower(strings.TrimSuffix(endpoint.Hostname(), "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" || !config.IsPTGenPublicAddress(addr) {
			return "", errors.New("模型接口必须使用公网地址")
		}
	} else if len(host) > 253 || !providerHostPattern.MatchString(host) || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("模型接口必须使用有效的公网域名")
	}
	if port := endpoint.Port(); port != "" && port != "443" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return "", errors.New("模型接口端口无效")
		}
		endpoint.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		endpoint.Host = "[" + host + "]"
	} else {
		endpoint.Host = host
	}
	apiPath := strings.TrimRight(endpoint.Path, "/")
	if endpoint.RawPath != "" || !providerPathPattern.MatchString(apiPath) || (apiPath != "" && path.Clean(apiPath) != apiPath) {
		return "", errors.New("模型接口路径无效")
	}
	endpoint.Path = strings.TrimSuffix(apiPath, "/chat/completions")
	return endpoint.String(), nil
}
