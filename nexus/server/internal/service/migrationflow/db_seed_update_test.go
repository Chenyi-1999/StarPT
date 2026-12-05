package migrationflow

import (
	"net/http"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/pt-nexus/server/internal/repository"
	"gorm.io/gorm"
)

func TestUpdateDBSeedInfoKeepsMaintenanceOnSelectedSeed(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	store := &repository.Store{DB: db, DBType: "sqlite"}
	if err := repository.NewSchemaManager(store).EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewMigrateRepository(store)
	service := NewMigrateService(repo, nil)

	originalHash := strings.Repeat("a", 40)
	unrelatedHash := strings.Repeat("b", 40)
	insert := func(hash, title, body, report, date string) {
		t.Helper()
		if err := db.Exec(`INSERT INTO seed_parameters
			(hash, torrent_id, site_name, title, body, mediainfo, screenshot_review_status, created_at, updated_at)
			VALUES (?, '42', 'zmpt', ?, ?, ?, 'confirmed', ?, ?)`,
			hash, title, body, report, date, date).Error; err != nil {
			t.Fatal(err)
		}
	}
	insert(originalHash, "Original", "original body", "newly enriched report", "2026-12-01 00:00:00")
	insert(unrelatedHash, "Unrelated", "other body", "other report", "2026-12-02 00:00:00")

	read := func(hash string) map[string]any {
		t.Helper()
		row, err := repo.GetSeedParameterByKey(hash, "42", "zmpt")
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	result, status := service.UpdateDBSeedInfo(map[string]any{
		"torrent_id": "42", "site_name": "zmpt", "maintenance_target_hash": originalHash,
		"updated_parameters":     map[string]any{"body": "edited body", "mediainfo": "old form report", "title": "Original"},
		"maintenance_media_base": map[string]any{"mediainfo": "old form report"},
	})
	if status != http.StatusOK {
		t.Fatalf("maintenance save returned %d: %#v", status, result)
	}
	original := read(originalHash)
	if original["body"] != "edited body" || original["mediainfo"] != "newly enriched report" {
		t.Fatalf("wrong body or background MediaInfo was lost: %#v", original)
	}
	unrelated := read(unrelatedHash)
	if unrelated["body"] != "other body" || unrelated["mediainfo"] != "other report" {
		t.Fatalf("other seed was changed: %#v", unrelated)
	}

	result, status = service.UpdateDBSeedInfo(map[string]any{
		"torrent_id": "42", "site_name": "zmpt", "maintenance_target_hash": strings.Repeat("c", 40),
		"updated_parameters":     map[string]any{"body": "stale save"},
		"maintenance_media_base": map[string]any{},
	})
	if status != http.StatusConflict || result["success"] != false || read(unrelatedHash)["body"] != "other body" {
		t.Fatalf("missing exact hash was not rejected: %d %#v", status, result)
	}

	writer := &exactMaintenanceUpdateRepo{MigrateRepository: repo, previous: original}
	if err := repo.UpdateSeedParameterByKey(originalHash, "42", "zmpt", map[string]any{"body": "concurrent edit"}); err != nil {
		t.Fatal(err)
	}
	if err := writer.UpsertSeedParameter(map[string]any{"body": "stale overwrite"}); err == nil ||
		!writer.conflict || read(originalHash)["body"] != "concurrent edit" {
		t.Fatalf("stale maintenance update was not rejected: %v", err)
	}
}
