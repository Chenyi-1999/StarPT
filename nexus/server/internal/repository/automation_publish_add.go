package repository

// AutomationPublishAddRow contains the persisted evidence needed for the publish log's downloader column.
type AutomationPublishAddRow struct {
	QueueID    int64
	TargetSite string
	SourceID   string
	State      string
	TargetHash string
	ResultJSON string
}

// PublishAddRows reads the target tasks for one page of automated publish logs.
func (r *AutomationRepository) PublishAddRows(queueIDs []int64) ([]AutomationPublishAddRow, error) {
	var rows []AutomationPublishAddRow
	if len(queueIDs) == 0 {
		return rows, nil
	}
	err := r.db.Model(&AutomationTask{}).
		Select("automation_tasks.queue_id, queue.target_site, automation_tasks.source_id, automation_tasks.state, automation_tasks.target_hash, automation_tasks.result_json").
		Joins("JOIN publish_queue_tasks AS queue ON queue.id = automation_tasks.queue_id AND queue.publish_trigger = ?", "automation").
		Where("automation_tasks.queue_id IN ?", queueIDs).
		Find(&rows).Error
	return rows, err
}
