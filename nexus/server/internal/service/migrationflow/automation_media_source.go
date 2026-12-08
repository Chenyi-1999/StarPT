package migrationflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	processingmedia "github.com/pt-nexus/server/internal/service/processing/media"
	processingrepair "github.com/pt-nexus/server/internal/service/processing/repair"
)

type automationMediaVideo struct {
	file string
	size int64
}

type automationMediaSource struct {
	file        string
	remote      automationMediaClient
	verifyLocal func() error
	recheck     func() error
}

// openAutomationMedia 根据当前下载器模式定位同哈希、完整下载的单个视频。
// 远程仅向既有 HTTPS 领单服务询问文件，本地只检查挂载文件，不扫描保存目录。
func (s *AutomationService) openAutomationMedia(ctx context.Context, downloader automationDownloader, task repository.AutomationTask, guard func() error) (automationMediaSource, error) {
	source := automationMediaSource{}
	finder, ok := downloader.(automationMediaPathFinder)
	if !ok {
		return source, errors.New("下载器无法核对种子的视频文件清单")
	}
	native, isNative := downloader.(downloaderclient.Downloader)
	local := isNative && !native.UseProxy
	if !local {
		client, ok := downloader.(automationMediaClient)
		if !ok || (isNative && !isPublishedEditPullHub(native.Host)) {
			return source, errors.New("远程下载器需要配置 HTTPS 媒体领单")
		}
		source.remote = client
	}
	video, err := checkAutomationMediaPath(downloader, finder, task, guard)
	if err != nil {
		return source, err
	}
	source.file = video.file
	if local {
		localFile, original, err := s.localAutomationVideo(task, video)
		if err != nil {
			return source, err
		}
		source.file = localFile
		source.verifyLocal = func() error {
			if err := guard(); err != nil {
				return err
			}
			file, info, err := s.localAutomationVideo(task, video)
			if err != nil || file != localFile || !os.SameFile(original, info) ||
				original.Size() != info.Size() || !original.ModTime().Equal(info.ModTime()) {
				return errors.New("本地视频文件已变化，等待重新核对")
			}
			return nil
		}
	} else {
		if err := guard(); err != nil {
			return source, err
		}
		checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		available, err := source.remote.CheckMediaPathByProxy(checkCtx, video.file)
		if err != nil || !available {
			return source, errors.New("远程媒体客户端暂时无法读取该种子的完整视频")
		}
	}
	source.recheck = func() error {
		current, err := checkAutomationMediaPath(downloader, finder, task, guard)
		if err != nil {
			return err
		}
		if current != video {
			return errors.New("媒体回填前视频路径已变化，等待重新核对")
		}
		if local {
			return source.verifyLocal()
		}
		return nil
	}
	return source, nil
}

// checkAutomationMediaPath 要求冻结的 qB 哈希、目录及文件清单一致，不允许读取共用目录。
func checkAutomationMediaPath(downloader automationDownloader, finder automationMediaPathFinder, task repository.AutomationTask, guard func() error) (automationMediaVideo, error) {
	if err := guard(); err != nil {
		return automationMediaVideo{}, err
	}
	status, err := downloader.TorrentStatus(task.InfoHash)
	if err != nil || !status.Found || !strings.EqualFold(status.Hash, task.InfoHash) ||
		status.Progress != 1 || status.AmountLeft != 0 || !sameAutomationSavePath(status.SavePath, task.SavePath) {
		return automationMediaVideo{}, errors.New("下载器未确认原始种子已在冻结目录完整下载")
	}
	contentPath, err := preparedMediaPath(status)
	if err != nil {
		return automationMediaVideo{}, err
	}
	if err := guard(); err != nil {
		return automationMediaVideo{}, err
	}
	if d, isNative := finder.(downloaderclient.Downloader); isNative && !d.UseProxy {
		file, size, err := d.CompletedMediaFile(task.InfoHash, status.SavePath, contentPath)
		return automationMediaVideo{file: file, size: size}, err
	}
	file, err := finder.CompletedMediaPath(task.InfoHash, status.SavePath, contentPath)
	return automationMediaVideo{file: file}, err
}

// localAutomationVideo 使用当前下载器的路径映射，并确认真实文件位于映射后的下载目录。
func (s *AutomationService) localAutomationVideo(task repository.AutomationTask, video automationMediaVideo) (string, os.FileInfo, error) {
	var root map[string]any
	if s.cfg != nil {
		root = s.cfg.Get()
	}
	saveDir := downloaderclient.TranslateDownloaderPath(root, task.DownloaderID, task.SavePath)
	videoFile := downloaderclient.TranslateDownloaderPath(root, task.DownloaderID, video.file)
	if !filepath.IsAbs(saveDir) || !filepath.IsAbs(videoFile) {
		return "", nil, errors.New("本地下载目录路径无效，请检查下载器路径映射")
	}
	relative, err := filepath.Rel(saveDir, videoFile)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", nil, errors.New("本地视频不在映射后的种子保存目录内")
	}
	realDir, err := filepath.EvalSymlinks(saveDir)
	if err != nil {
		return "", nil, errors.New("服务端无法读取本地下载目录，请检查挂载或路径映射")
	}
	realFile, err := filepath.EvalSymlinks(videoFile)
	if err != nil {
		return "", nil, errors.New("服务端找不到本地视频，请检查挂载或路径映射")
	}
	resolved, err := filepath.Rel(filepath.Join(realDir, relative), realFile)
	if err != nil || resolved != "." {
		return "", nil, errors.New("映射后的种子文件实际指向其他路径")
	}
	info, err := os.Stat(realFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", nil, errors.New("本地视频不是可读的完整文件")
	}
	if info.Size() != video.size {
		return "", nil, errors.New("本地视频大小与下载器已完成文件清单不一致")
	}
	return realFile, info, nil
}

// report 只从已核对的具体视频提取报告，并检查报告是否对应此文件。
func (s automationMediaSource) report(ctx context.Context) (string, error) {
	if s.remote != nil {
		report, bdmv, err := s.remote.FetchMediaInfoByProxyContext(ctx, s.file, path.Base(s.file))
		if err != nil || bdmv || !validAutomationMediaReport(report, s.file) {
			return "", fmt.Errorf("%w：远程客户端尚未返回属于此视频的有效 MediaInfo", errAutomationMediaReport)
		}
		return report, nil
	}
	if err := s.verifyLocal(); err != nil {
		return "", err
	}
	report, err := processingmedia.ExtractMediaInfoContext(ctx, s.file)
	if err != nil || !validAutomationMediaReport(report, filepath.ToSlash(s.file)) {
		return "", fmt.Errorf("%w：服务端未能从已挂载的视频取得有效 MediaInfo", errAutomationMediaReport)
	}
	return report, nil
}

// screenshots 使用相同的视频来源截图，调用方负责校验 Pixhost 结果和持久化。
func (s automationMediaSource) screenshots(ctx context.Context) (string, error) {
	if s.remote != nil {
		raw, err := s.remote.FetchScreenshotsByProxyContext(ctx, s.file, path.Base(s.file), nil)
		if err != nil {
			return "", fmt.Errorf("%w：远程客户端尚未完成截图或上传", errAutomationScreenshotUpload)
		}
		return raw, nil
	}
	if err := s.verifyLocal(); err != nil {
		return "", err
	}
	urls, err := processingrepair.GenerateAndUploadLocalScreenshotsContext(ctx, s.file, s.verifyLocal)
	if err != nil {
		if errors.Is(err, processingrepair.ErrLocalScreenshotCapture) || ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("%w：本地截图上传未完成", errAutomationScreenshotUpload)
	}
	return processingrepair.ToBBCodeImages(urls), nil
}

func (s automationMediaSource) mode() string {
	if s.remote != nil {
		return "远程"
	}
	return "本地"
}
