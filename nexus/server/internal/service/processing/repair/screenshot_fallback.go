package repair

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// ErrLocalScreenshotCapture 表示本地自动截图未能生成任何可上传的图片。
var ErrLocalScreenshotCapture = errors.New("本地截帧失败")

const (
	screenshotHDRToneMapTail = "format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=pc"
	screenshotHDRToneMap     = "zscale=t=linear:npl=100," + screenshotHDRToneMapTail

	// 输入由运行时探测封装，排除会再打开其他文件的播放列表和清单。
	fallbackVideoFormats      = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mpegts,mpeg,mpegvideo,avi,asf,flv"
	fallbackSubtitleFile      = "selected-subtitles.mks"
	fallbackSubtitleSizeLimit = 64 << 20
)

type localScreenshotFallback struct {
	videoFilter    string
	subtitle       bool
	bitmapSubtitle bool
}

// prepareLocalScreenshotFallback 按实际视频流确定 HDR 转换方式，并只缓存已选字幕及其字体。
// 文本字幕滤镜只读取由本程序生成的本地 Matroska，避免未经协议限制重新打开原始媒体。
func prepareLocalScreenshotFallback(ctx context.Context, ffmpegPath, ffprobePath, videoPath, tmpDir string, subtitleSID int, selected subtitleStreamCandidate) (localScreenshotFallback, error) {
	probe := localOnlyScreenshotDecode.ffVideoCommand(ctx, ffprobePath, "-v", "error",
		"-select_streams", "V:0",
		"-show_entries", "stream=color_transfer", "-of", "json", videoPath)
	out, err := probe.Output()
	if err != nil {
		return localScreenshotFallback{}, errors.New("无法探测视频色彩")
	}
	var metadata struct {
		Streams []struct {
			Transfer string `json:"color_transfer"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &metadata); err != nil || len(metadata.Streams) != 1 {
		return localScreenshotFallback{}, errors.New("未探测到可用的视频轨")
	}

	fallback := localScreenshotFallback{videoFilter: "format=rgb24"}
	switch transfer := metadata.Streams[0].Transfer; transfer {
	case "smpte2084", "arib-std-b67":
		// 在原视频帧仍带色彩信息时转换，避免由 PNG 猜测传递函数或重复映射。
		fallback.videoFilter = "zscale=t=linear:npl=100:tin=" + transfer + "," + screenshotHDRToneMapTail + ",format=rgb24"
	}
	if subtitleSID <= 0 {
		return fallback, nil
	}
	if selected.SubtitleSID != subtitleSID {
		return localScreenshotFallback{}, errors.New("无法定位已选字幕")
	}

	fallback.subtitle = true
	switch selected.CodecName {
	case "hdmv_pgs_subtitle", "dvb_subtitle", "dvd_subtitle", "xsub":
		fallback.bitmapSubtitle = true
	}
	path := filepath.Join(tmpDir, fallbackSubtitleFile)
	args := []string{
		"-nostdin", "-v", "error", "-copyts", "-i", videoPath,
		"-map", fmt.Sprintf("0:%d", selected.StreamIndex), "-map_metadata", "-1", "-map_chapters", "-1",
	}
	if fallback.bitmapSubtitle {
		args = append(args, "-c:s", "copy")
	} else {
		args = append(args, "-c:s", "ass", "-map", "0:t?", "-c:t", "copy")
	}
	args = append(args, "-abort_on", "empty_output", "-fs", strconv.Itoa(fallbackSubtitleSizeLimit),
		"-avoid_negative_ts", "disabled", "-f", "matroska", path)
	extract := localOnlyScreenshotDecode.ffVideoCommand(ctx, ffmpegPath, args...)
	if err := extract.Run(); err != nil {
		return localScreenshotFallback{}, errors.New("无法保留已选字幕")
	}
	if size := fileSizeBytes(path); size <= 0 || size >= fallbackSubtitleSizeLimit {
		return localScreenshotFallback{}, errors.New("已选字幕文件不完整")
	}

	return fallback, nil
}

// capture 使用 FFmpeg 从同一视频和已选字幕生成最终 PNG，失败时保留任务待核对。
// 视频直接定位到截图点。两路输入保留原始时间轴，避免独立位图字幕从零开始或丢失更早的事件。
func (fallback localScreenshotFallback) capture(ctx context.Context, ffmpegPath, videoPath string, second float64, dstPNG string) error {
	if err := os.Remove(dstPNG); err != nil && !os.IsNotExist(err) {
		return errors.New("无法清除未完成的截图")
	}
	args := []string{
		"-nostdin", "-v", "error", "-y", "-copyts",
		"-ss", fmt.Sprintf("%.3f", second), "-threads", "2", "-i", videoPath,
	}
	if fallback.bitmapSubtitle {
		args = append(args, "-protocol_whitelist", "file,pipe", "-f", "matroska", "-i", fallbackSubtitleFile)
		graph := "[0:V:0]" + fallback.videoFilter + "[vid];" +
			"[1:s:0][vid]scale2ref=w=iw:h=ih[sub][base];" +
			"[base][sub]overlay=eof_action=pass:repeatlast=0:format=auto,format=rgb24[out]"
		args = append(args, "-filter_complex_threads", "1", "-filter_complex", graph, "-map", "[out]")
	} else {
		filter := fallback.videoFilter
		if fallback.subtitle {
			filter += ",subtitles=filename=" + fallbackSubtitleFile
		}
		args = append(args, "-filter_threads", "1", "-map", "0:V:0", "-vf", filter)
	}
	args = append(args, "-abort_on", "empty_output", "-frames:v", "1", "-c:v", "png", "-threads", "1", "-compression_level", "4",
		"-pred", "mixed", "-f", "image2", "-update", "1", dstPNG)
	ffmpegPath, err := filepath.Abs(ffmpegPath)
	if err != nil {
		return errors.New("无法定位 FFmpeg")
	}
	cmd := localOnlyScreenshotDecode.ffVideoCommand(ctx, ffmpegPath, args...)
	cmd.Dir = filepath.Dir(dstPNG)
	if err := cmd.Run(); err != nil {
		return errors.New("ffmpeg 执行失败")
	}
	if fileSizeBytes(dstPNG) <= 0 {
		return errors.New("FFmpeg 未生成截图")
	}
	return nil
}
