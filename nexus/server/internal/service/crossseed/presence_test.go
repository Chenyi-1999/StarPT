package crossseed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pt-nexus/server/internal/repository"
)

func TestPresenceRecheckQueuesOnlyDoubleAbsence(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	present, late, missing, hidden := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	var requests atomic.Int32
	downloader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.1.0")
		case "/api/v2/torrents/info":
			match := present
			if requests.Add(1) == 2 {
				match = late
			}
			if !strings.Contains(r.URL.Query().Get("hashes"), match) {
				t.Errorf("the request did not include expected hash %s", match)
			}
			_ = json.NewEncoder(w).Encode([]map[string]string{{"hash": match}})
		default:
			t.Errorf("unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer downloader.Close()
	settings := map[string]any{"downloaders": []any{
		map[string]any{"id": "qb", "type": "qbittorrent", "host": downloader.URL, "api_key": "fixture"},
		map[string]any{"id": "former", "type": "qbittorrent", "enabled": false},
	}}
	if err := service.InitPresenceRecheck(func() map[string]any { return settings }); err != nil {
		t.Fatal(err)
	}
	for index, hash := range []string{present, late, missing, hidden} {
		mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?)`,
			hash, fmt.Sprint(index+1), "fixture")
	}
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents(hash,name,downloader_id,is_hidden) VALUES (?,?,?,1)`,
		hidden, "held", "former")

	result, status := service.RecheckMissingSeedRecords(context.Background())
	if status != http.StatusOK || result["checked"] != 4 || result["found"] != 2 ||
		result["pending_delete"] != 1 || result["unknown"] != 1 || requests.Load() != 2 {
		t.Fatalf("unexpected recheck: %d %+v requests=%d", status, result, requests.Load())
	}
	want := map[string]string{present: "present", late: "present", missing: "pending_delete", hidden: "unknown"}
	response, err := service.QueryData(CrossSeedQueryParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range response["data"].([]map[string]any) {
		if got := row["seeding_status"]; got != want[row["hash"].(string)] {
			t.Fatalf("unexpected status %+v", row)
		}
	}
	filtered, err := service.QueryData(CrossSeedQueryParams{SeedingStatus: "pending_delete"})
	if err != nil || filtered["total"] != 1 {
		t.Fatalf("pending query = %+v, err=%v", filtered, err)
	}
	// A subsequent cache hit takes precedence over the old absence receipt.
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents(hash,name,downloader_id,is_hidden) VALUES (?,?,?,0)`,
		missing, "returned", "qb")
	filtered, err = service.QueryData(CrossSeedQueryParams{SeedingStatus: "pending_delete"})
	if err != nil || filtered["total"] != 0 {
		t.Fatalf("verified old absence overrode active cache: %+v, %v", filtered, err)
	}
	settings["network_proxy"] = map[string]any{"mode": "changed"}
	filtered, err = service.QueryData(CrossSeedQueryParams{SeedingStatus: "present"})
	if err != nil || filtered["total"] != 0 {
		t.Fatalf("receipt from a previous downloader configuration remained visible: %+v, %v", filtered, err)
	}
}

func TestPresenceRecheckPreservesUnknownOnLookupFailure(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	hash := strings.Repeat("a", 40)
	var requests atomic.Int32
	downloader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path == "/api/v2/app/version" {
			_, _ = io.WriteString(w, "v5.1.0")
			return
		}
		if requests.Add(1) == 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer downloader.Close()
	if err := service.InitPresenceRecheck(func() map[string]any {
		return map[string]any{"downloaders": []any{
			map[string]any{"id": "qb", "type": "qbittorrent", "host": downloader.URL, "api_key": "fixture"},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?)`,
		hash, "1", "fixture")
	result, status := service.RecheckMissingSeedRecords(context.Background())
	if status != http.StatusOK || result["checked"] != 1 || result["pending_delete"] != 0 || result["unknown"] != 1 || requests.Load() != 2 {
		t.Fatalf("failed lookup was treated as absence: %d %+v, requests %d", status, result, requests.Load())
	}
}

func TestQueryDataRanksOneActualDownloaderRow(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	const hash = "test-hash"
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?)`, hash, "1", "fixture")
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents(hash,name,downloader_id,state,last_seen) VALUES (?,?,?,?,?),(?,?,?,?,?)`,
		hash, "active", "first", "做种中", "2026-12-01 10:00:00", hash, "new paused", "second", "已暂停", "2026-12-02 10:00:00")
	data, err := service.QueryData(CrossSeedQueryParams{})
	if err != nil {
		t.Fatal(err)
	}
	rows := data["data"].([]map[string]any)
	if len(rows) != 1 || rows[0]["is_deleted"] != false || rows[0]["downloader_id"] != "first" ||
		rows[0]["seeding_status"] != "recorded" {
		t.Fatalf("older active row was incorrectly lost: %+v", rows)
	}
}
