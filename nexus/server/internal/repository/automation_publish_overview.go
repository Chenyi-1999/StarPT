package repository

// AutomationPublishOverviewRow 是首页发布状态所需的持久证据。仅服务层可访问冻结快照。
type AutomationPublishOverviewRow struct {
	ID               string
	SourceTaskID     string
	RunID            string
	SourceID         string
	InfoHash         string
	Title            string
	Target           string
	State            string
	Snapshot         string
	PublishAttempted bool
	PublishAccepted  bool
	ManualMedia      bool
	BatchDuplicate   bool
}

// PublishOverviewTasks 读取所有源组的精简发布证据，较新任务及更新优先。
func (r *AutomationRepository) PublishOverviewTasks() ([]AutomationPublishOverviewRow, error) {
	rows := []AutomationPublishOverviewRow{}
	err := r.db.Model(&AutomationTask{}).
		Select(`id, source_task_id, run_id, source_id, info_hash, title, target, state, publish_attempted, batch_duplicate,
		` + automationSuccessfulQueueExpr + ` AS publish_accepted,
		` + automationManualMediaExpr + ` AS manual_media,
		CASE WHEN COALESCE(source_task_id, '') = '' THEN snapshot ELSE '' END AS snapshot`).
		Where("COALESCE(monthly_cleanup, '') = ''").Order("updated_at DESC").Order("id ASC").Find(&rows).Error
	return rows, err
}

// PublishOverviewRuns 读取旧源组缺失的冻结目标与候选证据，分批保持查询参数有界。
func (r *AutomationRepository) PublishOverviewRuns(ids []string) ([]AutomationRun, error) {
	rows := []AutomationRun{}
	const batchSize = 200
	for start := 0; start < len(ids); start += batchSize {
		var batch []AutomationRun
		result := r.db.Select("id", "snapshot", "candidates_json").Where("id IN ?", ids[start:min(start+batchSize, len(ids))]).Find(&batch)
		if result.Error != nil {
			return nil, result.Error
		}
		rows = append(rows, batch...)
	}
	return rows, nil
}
