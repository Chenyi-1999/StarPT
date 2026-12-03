package migrationflow

import (
	"encoding/json"
	"strings"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
)

// addAutomationDownloaderStatus fills the API rows from the automation ledger, including records from before
// downloader status was shown. Polling the page only reads the database.
func (s *MigrateService) addAutomationDownloaderStatus(rows []repository.PublishLogEntry) {
	if s.automation == nil || s.automation.repo == nil {
		return
	}
	var queueIDs []int64
	for _, row := range rows {
		if row.Trigger == "automation" && row.QueueTaskID != nil && *row.QueueTaskID > 0 {
			queueIDs = append(queueIDs, *row.QueueTaskID)
		}
	}
	tasks, err := s.automation.repo.PublishAddRows(queueIDs)
	if err != nil {
		logx.Warnf(publishLogModule, "读取自动转种的下载器状态失败：%v", err)
		return
	}
	byQueue := make(map[int64]repository.AutomationPublishAddRow, len(tasks))
	for _, task := range tasks {
		byQueue[task.QueueID] = task
	}
	for i, row := range rows {
		if row.Trigger != "automation" || row.QueueTaskID == nil {
			continue
		}
		task, ok := byQueue[*row.QueueTaskID]
		if !ok || task.TargetSite == "" || !strings.EqualFold(strings.TrimSpace(row.TargetSite), strings.TrimSpace(task.TargetSite)) ||
			(row.TorrentID != "" && task.SourceID != "" && row.TorrentID != task.SourceID) {
			continue
		}
		if status := automationDownloaderStatus(row.Status, task); status != "" {
			rows[i].AutoAddResult = status
		}
	}
}

func automationDownloaderStatus(publishStatus string, task repository.AutomationPublishAddRow) string {
	switch {
	case publishStatus == "exists" || task.State == repository.AutomationStateAlreadyExists:
		return `{"state":"duplicate","skipped":true,"message":"目标站已存在"}`
	case task.State == "succeeded":
		var evidence struct {
			SamePayload           bool `json:"same_payload"`
			TargetTrackerVerified bool `json:"target_tracker_verified"`
		}
		if task.TargetHash != "" && json.Unmarshal([]byte(task.ResultJSON), &evidence) == nil &&
			evidence.SamePayload && evidence.TargetTrackerVerified {
			return `{"success":true,"message":"目标种子完整，Tracker 做种已确认"}`
		}
		return `{"state":"needs_review","message":"缺少目标种子做种确认记录"}`
	case task.State == "published" || task.State == "seeding" || task.State == "reconciling":
		return `{"state":"pending","message":"等待确认目标种子已在下载器做种"}`
	case task.State == "needs_review" && (publishStatus == "success" || task.TargetHash != ""):
		return `{"state":"needs_review","message":"下载器中的目标做种尚未核实"}`
	default:
		return ""
	}
}
