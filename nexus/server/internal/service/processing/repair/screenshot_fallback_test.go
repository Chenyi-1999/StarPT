package repair

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLocalScreenshotFFmpegFallbackMedia 通过真实媒体工具验证封装探测、HDR 转换和所选字幕的像素输出。
func TestLocalScreenshotFFmpegFallbackMedia(t *testing.T) {
	ffmpeg, err := resolveBinary("ffmpeg", "PTNEXUS_FFMPEG_PATH")
	if err != nil {
		t.Skip("需要 FFmpeg")
	}
	ffprobe, err := resolveBinary("ffprobe", "PTNEXUS_FFPROBE_PATH")
	if err != nil {
		t.Skip("需要 ffprobe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	run := func(t *testing.T, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, ffmpeg, append([]string{"-nostdin", "-v", "error", "-y", "-filter_threads", "1"}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("生成测试媒体失败: %v\n%s", err, output)
		}
	}

	t.Run("误标扩展名的 HDR HEVC TS", func(t *testing.T) {
		dir := t.TempDir()
		video := filepath.Join(dir, "素材 [HDR].mp4")
		run(t, "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=5:duration=4",
			"-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-shortest",
			"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-preset", "ultrafast", "-c:a", "aac",
			"-x265-params", "log-level=error:pools=1:frame-threads=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc",
			"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc",
			"-f", "mpegts", video)
		fallback, err := prepareLocalScreenshotFallback(ctx, ffmpeg, ffprobe, video, dir, 0, subtitleStreamCandidate{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(fallback.videoFilter, "tin=smpte2084") || !strings.Contains(fallback.videoFilter, "tonemap=hable") {
			t.Fatalf("HDR 滤镜没有使用源文件的传递函数: %s", fallback.videoFilter)
		}
		sdr := localScreenshotFallback{videoFilter: "format=rgb24"}
		mapped := testCaptureFallbackPNG(t, ctx, fallback, ffmpeg, video, dir, "hdr.png", 2)
		unmapped := testCaptureFallbackPNG(t, ctx, sdr, ffmpeg, video, dir, "unmapped.png", 2)
		if mapped.Bounds() != image.Rect(0, 0, 160, 90) || !fallbackScreenshotPixelsDiffer(mapped, unmapped) {
			t.Fatal("HDR 输出尺寸不正确或未应用色调映射")
		}

		manifest := filepath.Join(dir, "manifest.mp4")
		contents := "ffconcat version 1.0\nfile '" + filepath.Base(video) + "'\n"
		if err := os.WriteFile(manifest, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareLocalScreenshotFallback(ctx, ffmpeg, ffprobe, manifest, dir, 0, subtitleStreamCandidate{}); err == nil {
			t.Fatal("探测接受了引用其他文件的清单")
		}
		if err := fallback.capture(ctx, ffmpeg, manifest, 2, filepath.Join(dir, "manifest.png")); err == nil {
			t.Fatal("截帧接受了引用其他文件的清单")
		}
	})

	t.Run("原时间轴上的文字和位图字幕", func(t *testing.T) {
		dir := t.TempDir()
		srt := filepath.Join(dir, "text.srt")
		sub := filepath.Join(dir, "bitmap.sup")
		video := filepath.Join(dir, "movie ['subtitle'].mkv")
		if err := os.WriteFile(srt, []byte("1\n00:00:02,000 --> 00:00:06,000\nSelected text\n\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sub, fallbackScreenshotPGSFixture(), 0600); err != nil {
			t.Fatal(err)
		}
		run(t, "-f", "lavfi", "-i", "color=black:size=320x180:rate=25:duration=9",
			"-i", srt, "-itsoffset", "2", "-f", "sup", "-i", sub, "-map", "0:v", "-map", "1:s", "-map", "2:s",
			"-c:v", "libx264", "-threads", "2", "-c:s", "copy", "-output_ts_offset", "7", video)
		plain := localScreenshotFallback{videoFilter: "format=rgb24"}
		unsubtitled := testCaptureFallbackPNG(t, ctx, plain, ffmpeg, video, dir, "plain.png", 4.5)
		rendered := make([]image.Image, 0, 2)
		for _, selected := range []subtitleStreamCandidate{
			{SubtitleSID: 1, StreamIndex: 1, CodecName: "subrip"},
			{SubtitleSID: 2, StreamIndex: 2, CodecName: "hdmv_pgs_subtitle"},
		} {
			tmp := t.TempDir()
			fallback, err := prepareLocalScreenshotFallback(ctx, ffmpeg, ffprobe, video, tmp, selected.SubtitleSID, selected)
			if err != nil {
				t.Fatal(err)
			}
			before := testCaptureFallbackPNG(t, ctx, fallback, ffmpeg, video, tmp, "before.png", 1.5)
			during := testCaptureFallbackPNG(t, ctx, fallback, ffmpeg, video, tmp, "during.png", 4.5)
			after := testCaptureFallbackPNG(t, ctx, fallback, ffmpeg, video, tmp, "after.png", 7.5)
			if fallbackScreenshotPixelsDiffer(before, unsubtitled) || !fallbackScreenshotPixelsDiffer(during, unsubtitled) ||
				fallbackScreenshotPixelsDiffer(after, unsubtitled) {
				t.Fatalf("字幕轨 %d 在错误的时间显示或缺失", selected.SubtitleSID)
			}
			rendered = append(rendered, during)
		}
		if !fallbackScreenshotPixelsDiffer(rendered[0], rendered[1]) {
			t.Fatal("不同字幕轨输出相同，未保留选轨")
		}
	})
}

// testCaptureFallbackPNG 通过正式回退实现生成并解码单帧。
func testCaptureFallbackPNG(t *testing.T, ctx context.Context, fallback localScreenshotFallback, ffmpeg, media, dir, name string, second float64) image.Image {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := fallback.capture(ctx, ffmpeg, media, second, path); err != nil {
		t.Fatalf("FFmpeg 截取 %.2f 秒失败: %v", second, err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	frame, err := png.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func fallbackScreenshotPixelsDiffer(first, second image.Image) bool {
	if first.Bounds() != second.Bounds() {
		return true
	}
	for y := first.Bounds().Min.Y; y < first.Bounds().Max.Y; y++ {
		for x := first.Bounds().Min.X; x < first.Bounds().Max.X; x++ {
			if first.At(x, y) != second.At(x, y) {
				return true
			}
		}
	}
	return false
}

// fallbackScreenshotPGSFixture 构造 2 到 6 秒出现白色矩形的一段位图字幕。
func fallbackScreenshotPGSFixture() []byte {
	var stream bytes.Buffer
	appendSegment := func(second int, kind byte, body []byte) {
		pts := uint32(second * 90000)
		stream.WriteString("PG")
		stream.Write(binary.BigEndian.AppendUint32(nil, pts))
		stream.Write(binary.BigEndian.AppendUint32(nil, pts))
		stream.WriteByte(kind)
		stream.Write(binary.BigEndian.AppendUint16(nil, uint16(len(body))))
		stream.Write(body)
	}
	appendSegment(2, 0x16, []byte{1, 64, 0, 180, 0x10, 0, 0, 0x80, 0, 0, 1, 0, 0, 0, 0, 0, 80, 0, 108})
	appendSegment(2, 0x17, []byte{1, 0, 0, 80, 0, 108, 0, 32, 0, 14})
	appendSegment(2, 0x14, []byte{0, 0, 0, 16, 128, 128, 0, 1, 235, 128, 128, 255})
	line := append(bytes.Repeat([]byte{1}, 32), 0, 0)
	body := append([]byte{0, 0, 0, 0xc0, 0, 1, 224, 0, 32, 0, 14}, bytes.Repeat(line, 14)...)
	appendSegment(2, 0x15, body)
	appendSegment(2, 0x80, nil)
	appendSegment(6, 0x16, []byte{1, 64, 0, 180, 0x10, 0, 1, 0, 0, 0, 0})
	appendSegment(6, 0x80, nil)
	return stream.Bytes()
}
