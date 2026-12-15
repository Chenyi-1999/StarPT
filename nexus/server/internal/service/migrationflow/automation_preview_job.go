package migrationflow

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

const automationWebPreviewTimeout = 14 * time.Minute

type automationPreviewJob struct {
	automationPreviewJobView
	settings    policy.Settings
	generation  int64
	observation taskObservation
}

type automationPreviewJobView struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	Message      string `json:"message"`
	ProgressText string `json:"progress_text"`
	StartedAt    int64  `json:"started_at"`
	UpdatedAt    int64  `json:"updated_at"`
	PreviewedAt  int64  `json:"previewed_at,omitempty"`
}

// WebPreview 接受一份后台扫描。运行中，相同配置复用任务，其他配置等待本次扫描结束。
func (s *AutomationService) WebPreview(ctx context.Context, body map[string]any) (map[string]any, int) {
	settings, err, status := s.previewSettings(ctx, body)
	if err != nil {
		return automationError(err, status)
	}

	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	now := time.Now()
	generation := now.UnixNano()
	if current := s.previewJob; current != nil {
		if current.Status == "running" {
			view := current.view()
			if reflect.DeepEqual(current.settings, settings) {
				return map[string]any{"success": true, "job": view}, 202
			}
			return map[string]any{"success": false, "message": "另一组规则正在预览，请等待扫描完成", "job": view}, 409
		}
		generation = max(generation, current.generation+1)
	}
	job := &automationPreviewJob{
		automationPreviewJobView: automationPreviewJobView{
			ID: automationID("preview"), Status: "running", Message: "已开始后台预览",
			StartedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		},
		settings:    settings,
		generation:  generation,
		observation: s.migrate.observeTask("candidate_preview", "获取预览候选", automationPluginRoute),
	}
	s.previewJob = job
	accepted := job.automationPreviewJobView
	go s.runWebPreview(job, settings)
	return map[string]any{"success": true, "job": accepted}, 202
}

// LatestWebPreview 恢复后台任务及最近成功的快照，不重新访问站点或下载器。
func (s *AutomationService) LatestWebPreview(ctx context.Context) (map[string]any, int) {
	s.previewMu.Lock()
	row, err := s.repo.WithContext(ctx).LatestPreview()
	var job any
	if s.previewJob != nil {
		job = s.previewJob.view()
	}
	s.previewMu.Unlock()
	if err != nil {
		return map[string]any{"success": false, "message": "候选预览读取失败", "job": job}, 500
	}
	preview, err := decodeWebPreview(row)
	if err != nil {
		return map[string]any{"success": false, "message": err.Error(), "job": job}, 500
	}
	result := map[string]any{"success": true, "preview": nil, "job": job}
	if preview != nil {
		result["preview"] = preview
	}
	return result, 200
}

// view 复制网页状态，运行中复用任务监控的进度。调用者持有 previewMu。
func (job *automationPreviewJob) view() automationPreviewJobView {
	view := job.automationPreviewJobView
	if observed := job.observation; view.Status == "running" && observed.state != nil {
		observed.state.mu.Lock()
		task, ok := observed.state.rows[observed.id]
		observed.state.mu.Unlock()
		if ok {
			view.Message, view.ProgressText = task.message, task.progress
			view.UpdatedAt = task.updated.UnixMilli()
		}
	}
	return view
}

// runWebPreview 使用独立的超时，客户端断线后继续扫描，仅在完成后保存展示结果。
func (s *AutomationService) runWebPreview(job *automationPreviewJob, settings policy.Settings) {
	ctx, cancel := context.WithTimeout(context.Background(), automationWebPreviewTimeout)
	defer cancel()
	task := job.observation
	rows, snapshot, err := s.scanPreview(ctx, settings, task)
	var payload []byte
	progress := ""
	if err == nil {
		progress = candidateResultProgress(rows)
		task.update("保存预览结果", progress)
		payload, err = json.Marshal(buildWebPreviewSnapshot(rows, snapshot))
		if err != nil {
			err = errors.New("候选预览格式无效")
		}
	}

	// 同一把锁保证轮询读到的成功状态与数据库快照对应。
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	if ctx.Err() != nil {
		err = errors.New("预览扫描超过时间限制")
	}
	if err == nil {
		previewedAt := s.now().UnixMilli()
		saved, saveErr := s.repo.WithContext(ctx).SavePreview(job.generation, previewedAt, string(payload))
		switch {
		case saveErr != nil:
			err = errors.New("候选预览保存失败")
		case !saved:
			err = errors.New("候选预览已由更新的结果替代")
		default:
			job.PreviewedAt = previewedAt
		}
	}
	job.settings = policy.Settings{}
	job.UpdatedAt = time.Now().UnixMilli()
	if err != nil {
		job.Status, job.Message = "failed", err.Error()
		task.finish(false, job.Message, "")
		return
	}
	job.Status, job.Message, job.ProgressText = "succeeded", "预览完成", progress
	task.finish(true, job.Message, progress)
}
