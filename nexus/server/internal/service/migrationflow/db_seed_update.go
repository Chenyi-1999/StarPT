package migrationflow

import (
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/pt-nexus/server/internal/platform/logx"
	"github.com/pt-nexus/server/internal/repository"
	processingpersist "github.com/pt-nexus/server/internal/service/processing/persist"
	processingshared "github.com/pt-nexus/server/internal/service/processing/shared"
	"gorm.io/gorm"
)

const updateDBSeedLogModule = "迁移-种子更新"

// UpdateDBSeedInfo 写入用户在转种面板中手工调整后的参数，并生成标准化参数供发布映射使用。
// 参数/返回：payload 包含种子身份及编辑后的资料，返回标准化参数与映射预览数据。
// 失败场景：参数无效、数据库读写失败或指定的维护记录发生变化。
// 副作用：写入 seed_parameters，将 is_reviewed 置为 true；指定维护哈希时只更新对应记录。
func (s *MigrateService) UpdateDBSeedInfo(payload map[string]any) (map[string]any, int) {
	s.maintenanceMediaWrites.Lock()
	defer s.maintenanceMediaWrites.Unlock()
	var repo processingpersist.ManualUpdateRepo = s.repo
	var scoped *exactMaintenanceUpdateRepo
	if rawHash, provided := payload["maintenance_target_hash"]; provided {
		hash, ok := rawHash.(string)
		hash = strings.TrimSpace(hash)
		torrentID := strings.TrimSpace(processingshared.ToString(payload["torrent_id"], ""))
		siteName := strings.TrimSpace(processingshared.ToString(payload["site_name"], ""))
		if !ok || hash == "" || torrentID == "" || siteName == "" {
			return map[string]any{"success": false, "message": "种子哈希、编号和站点不能为空"}, http.StatusBadRequest
		}
		previous, err := s.repo.GetSeedParameterByKey(hash, torrentID, siteName)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return map[string]any{"success": false, "message": "维护记录已变化，请刷新后再保存"}, http.StatusConflict
		}
		if err != nil {
			logx.Errorf(updateDBSeedLogModule, "读取维护记录失败 torrent_id=%s site_name=%s err=%v", torrentID, siteName, err)
			return map[string]any{"success": false, "message": "数据库读取失败"}, http.StatusInternalServerError
		}
		scoped = &exactMaintenanceUpdateRepo{MigrateRepository: s.repo, previous: previous}
		repo = scoped
	}

	result, status := processingpersist.ApplyManualUpdateFromPayload(repo, payload, s.newID, s.reverseMappings())
	if scoped != nil && scoped.conflict {
		return map[string]any{"success": false, "message": "维护记录已变化，请刷新后再保存"}, http.StatusConflict
	}
	if status >= 500 {
		torrentID := strings.TrimSpace(processingshared.ToString(payload["torrent_id"], ""))
		siteName := strings.TrimSpace(processingshared.ToString(payload["site_name"], ""))
		logx.Errorf(updateDBSeedLogModule, "写入 seed_parameters 失败 torrent_id=%s site_name=%s message=%s", torrentID, siteName, processingshared.ToString(result["message"], ""))
	}
	return result, status
}

// exactMaintenanceUpdateRepo 让手工保存流程使用固定的维护记录，并在写入前校验同一快照。
type exactMaintenanceUpdateRepo struct {
	*repository.MigrateRepository
	previous map[string]any
	conflict bool
}

// GetSeedParameter 返回已按完整身份查询的维护快照。
func (r *exactMaintenanceUpdateRepo) GetSeedParameter(string, string) (map[string]any, error) {
	return r.previous, nil
}

// UpsertSeedParameter 在快照仍匹配时更新同一行，不创建新维护记录。
func (r *exactMaintenanceUpdateRepo) UpsertSeedParameter(record map[string]any) error {
	updates := maps.Clone(record)
	for _, field := range []string{"hash", "torrent_id", "site_name", "created_at"} {
		delete(updates, field)
	}
	ok, err := r.UpdateMaintenanceSeed(r.previous, updates)
	if err != nil {
		return err
	}
	if !ok {
		r.conflict = true
		return errors.New("维护记录已变化")
	}
	return nil
}
