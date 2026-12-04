package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// PickMediaTarget 从保存路径中选择一个可用于提取媒体信息/截图的目标文件。
// 参数/返回：支持传入文件路径或目录路径；返回最合适的视频文件路径。
// 失败场景：路径不存在、目录里没有可识别视频文件时返回错误。
// 副作用：会遍历目录文件系统。
func PickMediaTarget(savePath string) (string, error) {
	target, err := pickMediaEntry(savePath, false)
	if err != nil {
		return "", err
	}
	if isISOPath(target) {
		return "", errors.New("ISO 路径必须先完成挂载后再解析媒体文件")
	}
	return target, nil
}

// ExtractMediaInfo 使用系统工具提取媒体文本信息，优先 mediainfo，回退 ffprobe。
// 参数/返回：输入目标媒体文件路径，返回可写入数据库的媒体文本。
// 失败场景：系统未安装相关工具、命令执行失败或输出为空。
// 副作用：会调用外部命令。
func ExtractMediaInfo(targetFile string) (string, error) {
	return ExtractMediaInfoContext(context.Background(), targetFile)
}

// ExtractMediaInfoContext 在可取消的任务内读取同一个文件的媒体报告。
func ExtractMediaInfoContext(ctx context.Context, targetFile string) (string, error) {
	if output, err := runCommandCaptureWithEnv(ctx, "mediainfo", "PTNEXUS_MEDIAINFO_PATH", targetFile); err == nil && strings.TrimSpace(output) != "" {
		return output, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if output, err := runCommandCaptureWithEnv(ctx, "ffprobe", "PTNEXUS_FFPROBE_PATH", "-hide_banner", "-protocol_whitelist", "file,pipe", "-i", targetFile); err == nil && strings.TrimSpace(output) != "" {
		return output, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", errors.New("无法提取媒体信息，请确认系统已安装 mediainfo 或 ffprobe")
}

func runCommandCaptureWithEnv(ctx context.Context, defaultName string, envKey string, args ...string) (string, error) {
	commandName, err := resolveCommandPath(defaultName, envKey)
	if err != nil {
		return "", err
	}
	return runCommandCapture(ctx, commandName, args...)
}

func resolveCommandPath(defaultName string, envKey string) (string, error) {
	if configured := strings.TrimSpace(os.Getenv(envKey)); configured != "" {
		stat, err := os.Stat(configured)
		if err != nil {
			return "", fmt.Errorf("%s 指向的文件不存在: %s", envKey, configured)
		}
		if stat.IsDir() {
			return "", fmt.Errorf("%s 指向的是目录而不是可执行文件: %s", envKey, configured)
		}
		return configured, nil
	}
	path, err := exec.LookPath(defaultName)
	if err != nil {
		return "", fmt.Errorf("未找到可执行文件: %s", defaultName)
	}
	return path, nil
}

func runCommandCapture(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return "", fmt.Errorf("%s 执行失败: %s", name, text)
	}
	return text, nil
}
