package downloaderclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// TorrentUploadState is the ratio and tracker identity reported by the downloader
// for one completed torrent.
type TorrentUploadState struct {
	Ratio    float64
	Trackers []string
}

// ApplyTorrentUploadLimits applies a positive per-torrent limit in MiB/s
// selected by decide. It leaves an equal or tighter limit in place.
func (d Downloader) ApplyTorrentUploadLimits(ctx context.Context, decide func(TorrentUploadState) int) (int, error) {
	if !d.Enabled {
		return 0, nil
	}
	if decide == nil {
		return 0, errors.New("出种限速缺少站点规则")
	}
	switch d.Type {
	case "qbittorrent":
		return d.applyQBTorrentUploadLimits(ctx, decide)
	case "transmission":
		return d.applyTransmissionTorrentUploadLimits(ctx, decide)
	default:
		return 0, errors.New("下载器类型不支持出种限速")
	}
}

func (d Downloader) applyQBTorrentUploadLimits(ctx context.Context, decide func(TorrentUploadState) int) (int, error) {
	client, err := newQBClient(d)
	if err != nil {
		return 0, errors.New("qB 连接配置无效")
	}
	defer client.client.CloseIdleConnections()
	if err := client.login(ctx); err != nil {
		return 0, torrentUploadRequestError(ctx, "qB 出种限速认证失败")
	}
	body, err := client.get(ctx, "torrents/info", nil)
	if err != nil {
		return 0, torrentUploadRequestError(ctx, "qB 出种限速无法读取种子")
	}
	var torrents []struct {
		Hash     string   `json:"hash"`
		Ratio    *float64 `json:"ratio"`
		Progress *float64 `json:"progress"`
		Tracker  string   `json:"tracker"`
		UpLimit  *int64   `json:"up_limit"`
	}
	if err := json.Unmarshal(body, &torrents); err != nil || torrents == nil {
		return 0, errors.New("qB 出种限速无法识别种子列表")
	}
	changed := 0
	for _, torrent := range torrents {
		hash := torrentUploadHash(torrent.Hash)
		if hash == "" || torrent.UpLimit == nil || !validTorrentUploadState(torrent.Ratio, torrent.Progress) ||
			strings.TrimSpace(torrent.Tracker) == "" {
			continue
		}
		state := TorrentUploadState{Ratio: *torrent.Ratio, Trackers: []string{torrent.Tracker}}
		if !lowersQBTorrentLimit(*torrent.UpLimit, torrentUploadCapBytes(decide(state))) {
			continue
		}
		// qB's torrent list exposes one current tracker, which is not proof of
		// ownership when the torrent announces to several sites.
		trackers, err := client.torrentUploadTrackers(ctx, hash)
		if err != nil {
			return changed, err
		}
		if len(trackers) == 0 {
			continue
		}
		state.Trackers = trackers
		limit := torrentUploadCapBytes(decide(state))
		if !lowersQBTorrentLimit(*torrent.UpLimit, limit) {
			continue
		}
		_, err = client.postForm(ctx, "torrents/setUploadLimit", url.Values{
			"hashes": {hash}, "limit": {strconv.FormatInt(limit, 10)},
		})
		if err != nil {
			return changed, torrentUploadRequestError(ctx, "qB 出种限速写入未获确认")
		}
		changed++
	}
	return changed, ctx.Err()
}

func lowersQBTorrentLimit(current, desired int64) bool {
	return desired > 0 && (current <= 0 || current > desired)
}

func (client *qbClient) torrentUploadTrackers(ctx context.Context, hash string) ([]string, error) {
	body, err := client.get(ctx, "torrents/trackers", url.Values{"hash": {hash}})
	if err != nil {
		return nil, torrentUploadRequestError(ctx, "qB 出种限速无法核对 Tracker")
	}
	var rows []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
		return nil, errors.New("qB 出种限速无法识别 Tracker 列表")
	}
	trackers := make([]string, 0, len(rows))
	for _, row := range rows {
		switch row.URL {
		case "** [DHT] **", "** [PeX] **", "** [LSD] **", "[DHT]", "[PeX]", "[LSD]":
			continue
		}
		link, err := url.Parse(row.URL)
		if err != nil || link.User != nil || link.Hostname() == "" || link.Fragment != "" {
			return nil, nil
		}
		switch link.Scheme {
		case "http", "https", "udp", "ws", "wss":
			trackers = append(trackers, row.URL)
		default:
			return nil, nil
		}
	}
	return trackers, nil
}

func (d Downloader) applyTransmissionTorrentUploadLimits(ctx context.Context, decide func(TorrentUploadState) int) (int, error) {
	client := newTransmissionClient(d)
	defer client.client.CloseIdleConnections()
	reply, err := client.call(ctx, "torrent-get", map[string]any{
		"fields": []string{"hashString", "uploadRatio", "percentDone", "trackers", "uploadLimited", "uploadLimit"},
	}, nil)
	if err != nil {
		return 0, torrentUploadRequestError(ctx, "Transmission 出种限速无法读取种子")
	}
	torrents, ok := toMap(reply["arguments"])["torrents"].([]any)
	if !ok {
		return 0, errors.New("Transmission 出种限速无法识别种子列表")
	}
	changed := 0
	for _, raw := range torrents {
		torrent := toMap(raw)
		hash := torrentUploadHash(toString(torrent["hashString"], ""))
		ratio, ratioKnown := torrent["uploadRatio"].(float64)
		progress, progressKnown := torrent["percentDone"].(float64)
		currentlyLimited, limitKnown := torrent["uploadLimited"].(bool)
		currentLimit, limitValueKnown := torrent["uploadLimit"].(float64)
		if hash == "" || !ratioKnown || !progressKnown || !limitKnown ||
			(currentlyLimited && (!limitValueKnown || currentLimit < 0 || math.Trunc(currentLimit) != currentLimit)) ||
			!validTorrentUploadState(&ratio, &progress) {
			continue
		}
		trackers := transmissionUploadTrackers(torrent["trackers"])
		if len(trackers) == 0 {
			continue
		}
		limitKiB := torrentUploadCapBytes(decide(TorrentUploadState{Ratio: ratio, Trackers: trackers})) / 1024
		if limitKiB == 0 || (currentlyLimited && currentLimit <= float64(limitKiB)) {
			continue
		}
		if _, err := client.call(ctx, "torrent-set", map[string]any{
			"ids": []string{hash}, "uploadLimited": true, "uploadLimit": limitKiB,
		}, d.effectGuard); err != nil {
			return changed, torrentUploadRequestError(ctx, "Transmission 出种限速写入未获确认")
		}
		changed++
	}
	return changed, ctx.Err()
}

func transmissionUploadTrackers(raw any) []string {
	var trackers []string
	for _, row := range toSlice(raw) {
		value, ok := toMap(row)["announce"].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil
		}
		trackers = append(trackers, value)
	}
	return trackers
}

func validTorrentUploadState(ratio, progress *float64) bool {
	return ratio != nil && *ratio >= 0 && !math.IsInf(*ratio, 0) && progress != nil && *progress == 1
}

func torrentUploadHash(hash string) string {
	if len(hash) != 40 && len(hash) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return ""
	}
	return strings.ToLower(hash)
}

func torrentUploadCapBytes(mib int) int64 {
	const bytesPerMiB = 1024 * 1024
	if mib <= 0 || int64(mib) > math.MaxInt64/bytesPerMiB {
		return 0
	}
	return int64(mib) * bytesPerMiB
}

func torrentUploadRequestError(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}
