package downloaderclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/netproxy"
)

const (
	torrentPresenceLimit   = 50
	torrentPresenceTimeout = 12 * time.Second
)

var qbPresenceVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+[a-zA-Z0-9+_.() -]*$`)

// FindTorrentHashes 只读核对本批精确哈希。只有完整的有效响应才返回所有查询项的存在状态。
// 错误时不返回部分结果，false 只表示此次查询在这台下载器上未找到该哈希。
func (d Downloader) FindTorrentHashes(ctx context.Context, hashes []string) (map[string]bool, error) {
	if len(hashes) == 0 || len(hashes) > torrentPresenceLimit {
		return nil, errors.New("每次可核对 1 到 50 个种子哈希")
	}
	presence := make(map[string]bool, len(hashes))
	query := make([]string, 0, len(hashes))
	for _, raw := range hashes {
		hash := strings.TrimSpace(raw)
		if len(hash) != 40 {
			return nil, errors.New("待核对的种子哈希无效")
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return nil, errors.New("待核对的种子哈希无效")
		}
		hash = strings.ToLower(hash)
		if _, exists := presence[hash]; exists {
			return nil, errors.New("待核对的种子哈希重复")
		}
		presence[hash] = false
		query = append(query, hash)
	}

	ctx, cancel := context.WithTimeout(ctx, torrentPresenceTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	transport := netproxy.ConfigureShortLivedTransport(&http.Transport{ForceAttemptHTTP2: true})
	defer transport.CloseIdleConnections()

	var returned []string
	var err error
	switch d.Type {
	case "qbittorrent":
		returned, err = d.findQBHashes(ctx, query, transport)
	case "transmission":
		returned, err = d.findTransmissionHashes(ctx, query, transport)
	default:
		return nil, errors.New("当前下载器不支持精确哈希核对")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	for _, raw := range returned {
		hash := strings.ToLower(raw)
		included, expected := presence[hash]
		if !expected || included {
			return nil, errors.New("下载器返回了意外或重复的种子哈希")
		}
		presence[hash] = true
	}
	return presence, nil
}

func (d Downloader) findQBHashes(ctx context.Context, query []string, transport http.RoundTripper) ([]string, error) {
	client, err := newQBClientWithTransport(d, transport)
	if err != nil {
		return nil, errors.New("qB 连接配置无效")
	}
	if d.APIKey == "" && client.login(ctx) != nil {
		return nil, errors.New("qB 认证失败")
	}
	version, err := client.pluginRequest(ctx, http.MethodGet, "app/version", "", nil)
	if err != nil || len(version) > 96 || !qbPresenceVersion.MatchString(strings.TrimSpace(string(version))) {
		return nil, errors.New("未能通过 qB 版本接口验证下载器连接")
	}
	params := url.Values{"hashes": {strings.Join(query, "|")}}
	body, err := client.pluginRequest(ctx, http.MethodGet, "torrents/info?"+params.Encode(), "", nil)
	if err != nil {
		return nil, errors.New("qB 种子查询失败")
	}
	var rows []struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(body, &rows); err != nil || rows == nil || len(rows) > len(query) {
		return nil, errors.New("qB 种子查询响应无效")
	}
	result := make([]string, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.Hash)
	}
	return result, nil
}

func (d Downloader) findTransmissionHashes(ctx context.Context, query []string, transport http.RoundTripper) ([]string, error) {
	client := newTransmissionClientWithTransport(d, transport)
	client.responseLimit = 1 << 20
	response, err := client.call(ctx, "torrent-get", map[string]any{
		"ids": query, "fields": []string{"hashString"},
	}, nil)
	if err != nil {
		return nil, errors.New("Transmission 种子查询失败")
	}
	rows, ok := toMap(response["arguments"])["torrents"].([]any)
	if !ok || rows == nil || len(rows) > len(query) {
		return nil, errors.New("Transmission 种子查询响应无效")
	}
	result := make([]string, 0, len(rows))
	for _, row := range rows {
		hash, ok := toMap(row)["hashString"].(string)
		if !ok {
			return nil, errors.New("Transmission 种子哈希无效")
		}
		result = append(result, hash)
	}
	return result, nil
}
