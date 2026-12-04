package migrationflow

import (
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/processing/automation"
)

type automationMediaSkipError struct{ reason string }

func (e *automationMediaSkipError) Error() string { return "已跳过：" + e.reason }

// automationStoredMediaCategory 识别草稿中确定的非影视类别，最终发布前仍由源站分类复查。
func automationStoredMediaCategory(row map[string]any) error {
	category := strings.ToLower(strings.TrimSpace(mediaFieldForCompare(row["type"])))
	if strings.HasPrefix(category, "category.") {
		if reason := automation.FilmTVRejection(category); reason != "" {
			return &automationMediaSkipError{reason: reason}
		}
	}
	return nil
}

// skipAutomationMediaTask 停止尚未发布的原任务，保留下载器任务及文件。
func (s *AutomationService) skipAutomationMediaTask(task repository.AutomationTask, reason string) {
	if task.PublishAttempted || task.QueueID != nil {
		return
	}
	_ = s.repo.Advance(task.ID, task.LeaseToken, task.State, map[string]any{
		"state":          repository.AutomationStateSkippedMedia,
		"message":        (&automationMediaSkipError{reason: reason}).Error(),
		"media_retry_at": 0,
	}, s.now())
}
