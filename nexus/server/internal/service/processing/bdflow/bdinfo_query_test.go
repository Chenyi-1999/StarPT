package bdflow

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/pt-nexus/server/internal/service/processing/persist"
	"gorm.io/gorm"
)

func TestQueryBDInfoRecordsScopesByFullSeedID(t *testing.T) {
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

	exec := func(query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE sites (site TEXT PRIMARY KEY, nickname TEXT)")
	exec(`CREATE TABLE seed_parameters (
		hash TEXT, torrent_id TEXT, site_name TEXT, title TEXT, type TEXT,
		mediainfo_status TEXT, bdinfo_task_id TEXT, bdinfo_started_at TEXT,
		bdinfo_completed_at TEXT, bdinfo_error TEXT, mediainfo TEXT,
		PRIMARY KEY (hash, torrent_id, site_name)
	)`)
	exec("INSERT INTO sites VALUES (?, ?)", "testpt", "测试站")
	insert := func(hash, torrentID, site, title, status string, taskID any, report string) {
		t.Helper()
		exec(`INSERT INTO seed_parameters (hash, torrent_id, site_name, title, type, mediainfo_status,
			bdinfo_task_id, mediainfo) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			hash, torrentID, site, title, "category.movie", status, taskID, report)
	}
	const report = "DISC INFO:\nDisc Title: Test\nPLAYLIST REPORT:\nVIDEO:\nAUDIO:"
	insert("tracked-hash", "42", "testpt", "tracked", "failed", "task-42", "")
	insert("tracked-hash", "42", "otherpt", "other site", "failed", "other-task", "")
	insert("tracked-hash", "43", "testpt", "other id", "failed", "other-id-task", "")
	insert("imported-hash", "42", "testpt", "imported", "pending", nil, report)
	insert("mediainfo-hash", "42", "testpt", "ordinary media", "completed", nil, "General\nVideo\nAudio")
	insert("untouched-hash", "42", "testpt", "no report", "queued", nil, "")

	query := func(seedID, filter string, page int) BDInfoRecordsQueryResult {
		t.Helper()
		result, err := QueryBDInfoRecords(db, filter, page, 20, false, seedID)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	trackedID := persist.ComposeSeedID("tracked-hash", "42", "testpt")
	importedID := persist.ComposeSeedID("imported-hash", "42", "testpt")
	t.Run("tracked task uses the exact hash ID and site", func(t *testing.T) {
		result := query(trackedID, "failed", 1)
		if result.Total != 1 || len(result.Records) != 1 {
			t.Fatalf("want one tracked record, got %#v", result)
		}
		record := result.Records[0]
		if record["seed_id"] != trackedID || record["bdinfo_task_id"] != "task-42" || record["nickname"] != "测试站" {
			t.Fatalf("unexpected tracked record: %#v", record)
		}
	})
	t.Run("imported report is visible even without a task", func(t *testing.T) {
		for _, filter := range []string{"", "completed"} {
			result := query(importedID, filter, 1)
			if result.Total != 1 || len(result.Records) != 1 {
				t.Fatalf("want one imported record, got %#v", result)
			}
			record := result.Records[0]
			if record["seed_id"] != importedID || record["is_bdinfo"] != true ||
				record["mediainfo"] != report || record["mediainfo_status"] != "completed" {
				t.Fatalf("unexpected imported record: %#v", record)
			}
		}
		result := query(importedID, "", 2)
		if result.Total != 1 || len(result.Records) != 0 {
			t.Fatalf("want page two empty with one total, got %#v", result)
		}
	})
	t.Run("unknown samples cannot return another seed", func(t *testing.T) {
		for _, hash := range []string{"missing-hash", "mediainfo-hash", "untouched-hash"} {
			result := query(persist.ComposeSeedID(hash, "42", "testpt"), "", 1)
			if result.Total != 0 || len(result.Records) != 0 {
				t.Fatalf("%s returned an unrelated record: %#v", hash, result)
			}
		}
		result := query(importedID, "failed", 1)
		if result.Total != 0 || len(result.Records) != 0 {
			t.Fatalf("unexpected failed import result: %#v", result)
		}
	})
	t.Run("legacy list keeps tracked records and existing status filter", func(t *testing.T) {
		result := query("", "failed", 1)
		if result.Total != 3 || len(result.Records) != 3 {
			t.Fatalf("want three legacy task records, got %#v", result)
		}
	})
	t.Run("malformed scope is rejected", func(t *testing.T) {
		if _, err := QueryBDInfoRecords(db, "", 1, 20, false, "invalid"); !errors.Is(err, ErrInvalidSeedID) {
			t.Fatalf("expected invalid seed ID, got %v", err)
		}
	})
}
