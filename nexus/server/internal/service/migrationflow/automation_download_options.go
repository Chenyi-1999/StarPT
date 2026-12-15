package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/pt-nexus/server/internal/repository"
)

// DownloadOptions 返回所选 qB 下载器的默认目录、分类和标签，配置与下载任务保持原样。
func (s *AutomationService) DownloadOptions(ctx context.Context, downloaderID string) (map[string]any, int) {
	downloaderID = strings.TrimSpace(downloaderID)
	if downloaderID == "" {
		return automationError(errors.New("请先选择 qB 下载器"), 400)
	}
	d, err := s.downloader(downloaderID)
	if err != nil {
		return automationError(err, 400)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// 两类只读查询并行，目录权限不足时仍可选择标签，标签失败也不清空分类。
	var tags []string
	var tagsErr error
	var wg sync.WaitGroup
	if reader, ok := d.(interface {
		AutomationTargetTags(context.Context) ([]string, error)
	}); ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tags, tagsErr = reader.AutomationTargetTags(ctx)
		}()
	}
	options, err := d.AutomationDownloadOptions(ctx, true)
	wg.Wait()
	result := map[string]any{"success": true, "default_save_path": options.DefaultSavePath, "categories": options.Categories}
	if err != nil {
		if tags == nil {
			return automationError(err, 502)
		}
		result["categories_error"] = "读取 qB 下载分类或目录失败"
	}
	if tagsErr != nil {
		result["tags_error"] = "读取 qB 标签失败"
	} else {
		result["tags"] = tags
	}
	return result, 200
}

// freezeAutomationSourcePath 在预留任务前核实隐式目录，后续批次使用同一已解析路径。
func (s *AutomationService) freezeAutomationSourcePath(ctx context.Context, run repository.AutomationRun, snapshot *automationRunSnapshot) error {
	settings := &snapshot.Route.Settings
	if snapshot.SourcePathResolved || (!settings.SourceUseCategoryPath && strings.TrimSpace(settings.SavePath) != "") {
		return nil
	}
	d, err := s.downloader(settings.DownloaderID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	options, err := d.AutomationDownloadOptions(ctx, settings.SourceUseCategoryPath)
	if err != nil {
		return err
	}
	sourcePath := options.DefaultSavePath
	if settings.SourceUseCategoryPath {
		sourcePath = ""
		for _, category := range options.Categories {
			if category.Name == settings.SourceDownloadCategory {
				sourcePath = category.SavePath
				break
			}
		}
		if sourcePath == "" {
			return errors.New("qB 分类目录不可用，请核对分类的保存路径")
		}
	}
	if sourcePath == "" {
		return errors.New("qB 默认保存目录不可用，请核对下载器设置或指定目录")
	}
	if settings.DuplicateAction == "move" && sameAutomationSavePath(sourcePath, settings.DuplicateDirectory) {
		return errors.New("重复目录须与源种保存目录不同")
	}
	settings.SavePath = sourcePath
	snapshot.SourcePathResolved = true
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return errors.New("无法保存运行的源种下载路径")
	}
	if err := s.repo.FreezeRunSnapshot(run, string(raw), s.now()); err != nil {
		return errors.New("无法冻结运行的源种下载路径")
	}
	return nil
}
