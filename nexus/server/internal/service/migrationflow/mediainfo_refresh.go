package migrationflow

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/platform/logx"
	parser "github.com/pt-nexus/server/internal/service/acquire/extract"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	processingmedia "github.com/pt-nexus/server/internal/service/processing/media"
	processingpersist "github.com/pt-nexus/server/internal/service/processing/persist"
)

const (
	mediainfoRefreshLogModule = "媒体信息刷新"
)

func (s *MigrateService) refreshMediainfoAsync(payload map[string]any) (map[string]any, int) {
	rootConfig := map[string]any{}
	if s != nil && s.cfg != nil {
		rootConfig = s.cfg.Get()
	}
	return processingmedia.RefreshMediainfoAsync(
		payload,
		s.repo,
		processingmedia.RefreshMediainfoDeps{
			LogModule:       mediainfoRefreshLogModule,
			ParseSeedID:     processingpersist.ParseSeedID,
			StartBDInfoTask: s.startBDInfoTask,
			ResolveMissingLocation: func(hash, selectedID string) (processingmedia.MediaRefreshLocation, error) {
				return s.resolveMissingMediaRefreshLocation(rootConfig, hash, selectedID)
			},
			FetchProxyMediaInfo: func(downloaderID, remotePath, contentName string) processingmedia.ProxyMediaInfoProbe {
				trimmedID := strings.TrimSpace(downloaderID)
				trimmedPath := strings.TrimSpace(remotePath)
				if trimmedID == "" || trimmedPath == "" {
					return processingmedia.ProxyMediaInfoProbe{StatusCode: 0}
				}

				downloader, decision, err := downloaderclient.DecideProxy(rootConfig, trimmedID)
				if !decision.Enabled {
					if err != nil {
						logx.Warnf(mediainfoRefreshLogModule, "盒子代理提取跳过：downloader_id=%s reason=%s err=%v", trimmedID, strings.TrimSpace(decision.Reason), err)
					}
					return processingmedia.ProxyMediaInfoProbe{StatusCode: 0}
				}

				mediaInfo, isBDMV, err := downloader.FetchMediaInfoByProxy(trimmedPath, strings.TrimSpace(contentName))
				if err != nil {
					if apiErr, ok := err.(*downloaderclient.ProxyAPIError); ok && apiErr != nil {
						return processingmedia.ProxyMediaInfoProbe{
							StatusCode: apiErr.StatusCode,
							Success:    false,
							Message:    apiErr.Message,
						}
					}
					return processingmedia.ProxyMediaInfoProbe{
						StatusCode: 500,
						Success:    false,
						Message:    err.Error(),
					}
				}
				if isBDMV {
					return processingmedia.ProxyMediaInfoProbe{
						StatusCode: 200,
						Success:    true,
						IsBDMV:     true,
						Message:    "检测到蓝光原盘目录",
					}
				}
				return processingmedia.ProxyMediaInfoProbe{
					StatusCode: 200,
					Success:    true,
					MediaInfo:  strings.TrimSpace(mediaInfo),
					IsBDMV:     false,
					Message:    "MediaInfo 获取成功",
				}
			},
			TranslateDownloaderPath: func(downloaderID string, savePath string) string {
				return strings.TrimSpace(downloaderclient.TranslateDownloaderPath(rootConfig, downloaderID, savePath))
			},
			AfterPersist: func(hash, torrentID, siteName string, row map[string]any, savePath string, torrentName string, mediainfo string) {
				now := time.Now()
				seedID := processingpersist.ComposeSeedID(hash, torrentID, siteName)
				if processingpersist.BoolFromAny(row["is_reviewed"]) {
					logx.Infof(mediainfoRefreshLogModule, "标题组件回写跳过：seed_id=%s is_reviewed=true", seedID)
				} else {
					processingpersist.RewriteSeedTitleComponentsByMediaInfo(
						mediainfoRefreshLogModule,
						s.repo,
						hash,
						torrentID,
						siteName,
						now,
						row,
						mediainfo,
					)
				}

				title := strings.TrimSpace(toStringAny(row["title"]))
				if title == "" {
					title = strings.TrimSpace(toStringAny(row["name"]))
				}
				body := strings.TrimSpace(toStringAny(row["body"]))
				inferred := parser.InferStandardizedValues(title, strings.TrimSpace(mediainfo), body)
				standardUpdates := map[string]any{}
				for _, key := range []string{"video_codec", "audio_codec", "resolution"} {
					candidate := strings.TrimSpace(inferred[key])
					if candidate == "" || strings.HasSuffix(candidate, ".other") {
						continue
					}
					current := strings.TrimSpace(toStringAny(row[key]))
					if current == candidate {
						continue
					}
					standardUpdates[key] = candidate
				}
				if len(standardUpdates) > 0 {
					standardUpdates["updated_at"] = now.Format("2006-01-02 15:04:05")
					if err := s.repo.UpdateSeedParameterByKey(hash, torrentID, siteName, standardUpdates); err != nil {
						logx.Warnf(
							mediainfoRefreshLogModule,
							"标准参数回写失败：seed_id=%s video_codec=%s audio_codec=%s resolution=%s err=%v",
							seedID,
							strings.TrimSpace(toStringAny(standardUpdates["video_codec"])),
							strings.TrimSpace(toStringAny(standardUpdates["audio_codec"])),
							strings.TrimSpace(toStringAny(standardUpdates["resolution"])),
							err,
						)
					} else {
						logx.Infof(
							mediainfoRefreshLogModule,
							"标准参数回写完成：seed_id=%s video_codec=%s audio_codec=%s resolution=%s",
							seedID,
							strings.TrimSpace(toStringAny(standardUpdates["video_codec"])),
							strings.TrimSpace(toStringAny(standardUpdates["audio_codec"])),
							strings.TrimSpace(toStringAny(standardUpdates["resolution"])),
						)
					}
				}
				// 对齐 Python：媒体文本刷新后，重新补全 tags 并写回（仅未审核时生效）。
				s.recomputeAndPersistTags(hash, torrentID, siteName, savePath, torrentName, "MediaInfo刷新")
			},
		},
	)
}

// resolveMissingMediaRefreshLocation 只根据已存在草稿的哈希查询 qB，不沿用表单目录或同名资源。
func (s *MigrateService) resolveMissingMediaRefreshLocation(root map[string]any, hash, selectedID string) (processingmedia.MediaRefreshLocation, error) {
	var location processingmedia.MediaRefreshLocation
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !maintenanceTorrentHashPattern.MatchString(hash) {
		return location, errors.New("维护记录没有可核验的种子哈希，请重新读取源种子资料或手动填写 MediaInfo")
	}
	id, err := s.mediaRefreshDownloaderID(root, hash, selectedID)
	if err != nil {
		return location, err
	}
	downloader, err := downloaderclient.FromConfig(root, id)
	if err != nil || downloader.Type != "qbittorrent" {
		return location, errors.New("这条种子没有可用的 qB 下载器配置，请检查下载器设置")
	}
	status, err := downloader.TorrentStatus(hash)
	if err != nil {
		return location, errors.New("无法核对这条种子的 qB 状态，请检查下载器连接后重试")
	}
	if !status.Found || !strings.EqualFold(status.Hash, hash) {
		return location, errors.New("qB 中找不到这条种子，请核对文件是否仍在，或手动填写 MediaInfo")
	}
	if !status.ProgressKnown || status.Progress != 1 || status.AmountLeft != 0 {
		return location, errors.New("qB 尚未确认这条种子已完整下载，请下载完成后重试")
	}
	contentPath, err := preparedMediaPath(status)
	if err != nil {
		return location, err
	}
	return processingmedia.MediaRefreshLocation{
		DownloaderID: id, SavePath: path.Clean(status.SavePath), TorrentName: status.Name, ContentPath: contentPath,
	}, nil
}

// mediaRefreshDownloaderID 优先使用同哈希的缓存归属，旧草稿可回退到已选或唯一可用 qB。
func (s *MigrateService) mediaRefreshDownloaderID(root map[string]any, hash, selectedID string) (string, error) {
	isEnabledQB := func(id string) bool {
		d, err := downloaderclient.FromConfig(root, id)
		return err == nil && d.Type == "qbittorrent"
	}
	if selectedID != "" {
		if id, err := s.repo.FindMaintenanceMediaDownloader(hash, selectedID); err == nil && isEnabledQB(id) {
			return id, nil
		}
	}
	if id, err := s.repo.FindMaintenanceMediaDownloader(hash, ""); err == nil && isEnabledQB(id) {
		return id, nil
	}
	if selectedID != "" && isEnabledQB(selectedID) {
		return selectedID, nil
	}
	rows, _ := root["downloaders"].([]any)
	unique := ""
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		id := strings.TrimSpace(toStringAny(row["id"]))
		if id == "" {
			continue
		}
		if isEnabledQB(id) {
			if unique != "" && id != unique {
				return "", errors.New("无法确认这条种子所属的下载器，请在种子列表刷新下载器数据后重试")
			}
			unique = id
		}
	}
	if unique == "" {
		return "", errors.New("没有可用的 qB 下载器，请检查下载器设置，或手动填写 MediaInfo")
	}
	return unique, nil
}

func toStringAny(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		if value == nil {
			return ""
		}
		return fmt.Sprintf("%v", value)
	}
}
