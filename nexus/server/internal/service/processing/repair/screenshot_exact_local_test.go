package repair

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

type localScreenshotTestTransport func(*http.Request) (*http.Response, error)

func (rt localScreenshotTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt(req)
}

// TestGenerateAndUploadLocalScreenshotsContext 验证本地截图只读取指定文件，每次上传受任务校验保护。
func TestGenerateAndUploadLocalScreenshotsContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("模拟媒体工具使用 POSIX shell")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "精确目标.mkv")
	for _, file := range []string{video, filepath.Join(dir, "相邻视频.mkv")} {
		if err := os.WriteFile(file, []byte("synthetic video"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("STARPT_TEST_SCREENSHOT_INPUT", video)
	for _, tool := range []struct {
		env, name, script string
	}{
		{"PTNEXUS_FFPROBE_PATH", "ffprobe", `
[ "$1" = "-protocol_whitelist" ] && [ "$2" = "file,pipe" ] || exit 10
for last do :; done
case "$*" in
  *format=duration*) [ "$last" = "$STARPT_TEST_SCREENSHOT_INPUT" ]; printf '%s\n' 120 ;;
  *stream=color_transfer*) [ "$last" = "$STARPT_TEST_SCREENSHOT_INPUT" ]; printf '%s\n' '{"streams":[{"color_transfer":"bt709"}]}' ;;
  *-select_streams*) [ "$last" = "$STARPT_TEST_SCREENSHOT_INPUT" ]; printf '%s\n' '{"streams":[]}' ;;
  *-show_streams*) [ -f "$last" ]; printf '%s\n' 'color_space=bt709' ;;
  *) exit 11 ;;
esac
`},
		{"PTNEXUS_MPV_PATH", "mpv", `
for flag in --no-config --load-scripts=no --ytdl=no --sub-auto=no --audio-file-auto=no --access-references=no --demuxer-lavf-o=protocol_whitelist=file; do
  case " $* " in *" $flag "*) ;; *) exit 10 ;; esac
done
for arg do
  case "$arg" in --o=*) output="${arg#--o=}" ;; esac
  last="$arg"
done
[ "$last" = "$STARPT_TEST_SCREENSHOT_INPUT" ]
case "${STARPT_TEST_MPV_RESULT:-ok}" in
  failure) exit 3 ;;
  no-frame) exit 0 ;;
  invalid) printf '%s\n' 'invalid frame' > "$output"; exit 0 ;;
esac
printf '%s\n' 'synthetic frame' > "$output"
`},
		{"PTNEXUS_FFMPEG_PATH", "ffmpeg", `
[ "$1" = "-protocol_whitelist" ] && [ "$2" = "file,pipe" ] || exit 10
previous=""
for last do
  if [ "$previous" = "-i" ]; then input="$last"; fi
  previous="$last"
done
if [ "$input" = "$STARPT_TEST_SCREENSHOT_INPUT" ]; then
  [ "${STARPT_TEST_FALLBACK_RESULT:-ok}" != "failure" ] || exit 9
  case " $* " in *' -map 0:V:0 '*) ;; *) exit 12 ;; esac
elif [ "$(cat "$input")" != "synthetic frame" ]; then
  exit 11
fi
printf '%s\n' 'synthetic screenshot' > "$last"
`},
	} {
		path := filepath.Join(dir, tool.name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+tool.script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(tool.env, path)
	}

	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	var checks, uploads, lookups atomic.Int32
	http.DefaultTransport = localScreenshotTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && req.URL.Host == "pixhost.to" && strings.HasPrefix(req.URL.Path, "/show/123/s2_") {
			lookups.Add(1)
			name := filepath.Base(req.URL.Path)
			page := fmt.Sprintf(`<img id="image" src="https://img99.pixhost.to/images/123/%s">`, name)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(page))}, nil
		}
		if req.Method != http.MethodPost || req.URL.String() != pixhostUploadEndpoint {
			return nil, fmt.Errorf("unexpected screenshot request: %s %s", req.Method, req.URL)
		}
		defer req.Body.Close()
		if uploads.Add(1) > checks.Load() {
			return nil, errors.New("upload did not pass its guard")
		}
		reader, err := req.MultipartReader()
		if err != nil {
			return nil, err
		}
		part, err := reader.NextPart()
		if err != nil {
			return nil, err
		}
		name := part.FileName()
		frame, err := io.ReadAll(part)
		if err != nil || part.FormName() != "img" || !strings.HasPrefix(name, "s") || string(frame) != "synthetic screenshot\n" {
			return nil, errors.New("request did not contain the generated screenshot")
		}
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			return nil, err
		}
		body := fmt.Sprintf(`{"show_url":"https://pixhost.to/show/123/%s","image_url":"https://img99.pixhost.to/images/123/%s"}`, name, name)
		if strings.HasPrefix(name, "s2_") {
			body = fmt.Sprintf(`{"show_url":"https://pixhost.to/show/123/%s"}`, name)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	for _, invalid := range []string{"relative.mkv", dir, filepath.Join(dir, "missing.mkv")} {
		if _, err := GenerateAndUploadLocalScreenshotsContext(context.Background(), invalid, nil); err == nil {
			t.Fatalf("accepted invalid exact path %q", invalid)
		}
	}
	urls, err := GenerateAndUploadLocalScreenshotsContext(context.Background(), video, func() error {
		checks.Add(1)
		return nil
	})
	if err != nil || checks.Load() != screenshotTotalCount || uploads.Load() != screenshotTotalCount || len(urls) != screenshotTotalCount || lookups.Load() != 1 {
		t.Fatalf("exact local screenshots = %v, %v, with %d checks, %d uploads and %d display lookups", urls, err, checks.Load(), uploads.Load(), lookups.Load())
	}
	for i, link := range urls {
		prefix := fmt.Sprintf("https://img99.pixhost.to/images/123/s%d_", i+1)
		if !strings.HasPrefix(link, prefix) {
			t.Fatalf("screenshot link %d = %q, want prefix %q", i+1, link, prefix)
		}
	}

	denied := errors.New("task no longer owns the video")
	urls, err = GenerateAndUploadLocalScreenshotsContext(context.Background(), video, func() error { return denied })
	if !errors.Is(err, denied) || len(urls) != 0 || uploads.Load() != screenshotTotalCount {
		t.Fatalf("failed guard = %v, %v, with %d total uploads", urls, err, uploads.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	urls, err = GenerateAndUploadLocalScreenshotsContext(ctx, video, nil)
	if !errors.Is(err, context.Canceled) || len(urls) != 0 || uploads.Load() != screenshotTotalCount {
		t.Fatalf("cancelled screenshots = %v, %v, with %d total uploads", urls, err, uploads.Load())
	}

	for _, mode := range []string{"failure", "no-frame", "invalid"} {
		t.Run("回退/"+mode, func(t *testing.T) {
			t.Setenv("STARPT_TEST_MPV_RESULT", mode)
			before := uploads.Load()
			urls, err := GenerateAndUploadLocalScreenshotsContext(context.Background(), video, func() error {
				checks.Add(1)
				return nil
			})
			if err != nil || len(urls) != screenshotTotalCount || uploads.Load()-before != screenshotTotalCount {
				t.Fatalf("fallback screenshots = %v, %v, uploaded %d", urls, err, uploads.Load()-before)
			}
		})
	}

	t.Setenv("STARPT_TEST_MPV_RESULT", "failure")
	t.Run("两种截帧均失败", func(t *testing.T) {
		t.Setenv("STARPT_TEST_FALLBACK_RESULT", "failure")
		before := uploads.Load()
		urls, err := GenerateAndUploadLocalScreenshotsContext(context.Background(), video, nil)
		if !errors.Is(err, ErrLocalScreenshotCapture) || len(urls) != 0 || uploads.Load() != before {
			t.Fatalf("exhausted screenshots = %v, %v, uploaded %d", urls, err, uploads.Load()-before)
		}
	})

	t.Run("仅图床失败", func(t *testing.T) {
		beforeTransport := http.DefaultTransport
		defer func() { http.DefaultTransport = beforeTransport }()
		http.DefaultTransport = localScreenshotTestTransport(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			return nil, errors.New("test image host offline")
		})
		urls, err := GenerateAndUploadLocalScreenshotsContext(context.Background(), video, nil)
		if err == nil || errors.Is(err, ErrLocalScreenshotCapture) || len(urls) != 0 {
			t.Fatalf("offline image host = %v, %v", urls, err)
		}
	})
}

// TestUploadExactPixhostScreenshotRejectsUntrustedLinks 验证自动截图拒绝不明原图和展示页重定向。
func TestUploadExactPixhostScreenshotRejectsUntrustedLinks(t *testing.T) {
	frame := filepath.Join(t.TempDir(), "frame.png")
	if err := os.WriteFile(frame, []byte("synthetic screenshot"), 0600); err != nil {
		t.Fatal(err)
	}
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	for _, item := range []struct {
		name, reply string
		redirect    bool
		wantCalls   int
	}{
		{"不可信原图", `{"image_url":"https://img99.pixhost.to.example.test/images/123/frame.png"}`, false, 1},
		{"不可信展示页", `{"show_url":"https://example.test/show/123/frame.png"}`, false, 1},
		{"展示页重定向", `{"show_url":"https://pixhost.to/show/123/frame.png"}`, true, 2},
	} {
		t.Run(item.name, func(t *testing.T) {
			calls := 0
			http.DefaultTransport = localScreenshotTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() == pixhostUploadEndpoint && req.Method == http.MethodPost {
					defer req.Body.Close()
					if _, err := io.Copy(io.Discard, req.Body); err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(item.reply))}, nil
				}
				if item.redirect && req.URL.String() == "https://pixhost.to/show/123/frame.png" && req.Method == http.MethodGet {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://example.test/unexpected"}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}
				return nil, fmt.Errorf("unexpected request %s", req.URL)
			})
			got, err := uploadExactPixhostScreenshot(context.Background(), frame, func(string, ...any) {})
			if err == nil || got != "" || calls != item.wantCalls {
				t.Fatalf("screenshot upload = %q, %v, sent %d requests, want %d", got, err, calls, item.wantCalls)
			}
		})
	}
}
