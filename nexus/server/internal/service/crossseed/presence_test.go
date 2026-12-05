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
	"time"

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

func TestAutomaticPresenceRecheckPreservesUnknownOnLookupFailure(t *testing.T) {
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
	ctx := context.Background()
	result, status := service.recheckMissingSeedRecords(ctx, time.Now())
	if status != http.StatusOK || result["checked"] != 1 || result["pending_delete"] != 0 || result["unknown"] != 1 || requests.Load() != 2 {
		t.Fatalf("failed lookup was treated as absence: %d %+v, requests %d", status, result, requests.Load())
	}
	result, status = service.recheckMissingSeedRecords(ctx, time.Now().Add(presenceRecheckInterval))
	if status != http.StatusOK || result["checked"] != 0 || requests.Load() != 2 {
		t.Fatalf("unknown result retried too soon: %d %+v, requests %d", status, result, requests.Load())
	}
	result, status = service.recheckMissingSeedRecords(ctx, time.Now().Add(presenceUnknownRetry))
	if status != http.StatusOK || result["pending_delete"] != 1 || requests.Load() != 4 {
		t.Fatalf("unknown result did not retry with two new lookups: %d %+v, requests %d", status, result, requests.Load())
	}
}

func TestAutomaticPresenceCandidatesLimitAndRefresh(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	settings := map[string]any{"downloaders": []any{}}
	if err := service.InitPresenceRecheck(func() map[string]any { return settings }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	scope := downloaderPresenceScope(settings)
	for index := 1; index <= presenceBatchSize; index++ {
		mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?)`,
			fmt.Sprintf("%040x", index), fmt.Sprint(index), "fixture")
	}
	fixtures := []struct {
		hash, status, scope string
		checkedAt           time.Time
		cached              bool
		due                 bool
	}{
		{strings.Repeat("a", 40), "present", scope, now.Add(-presenceConfirmedRefresh), false, true},
		{strings.Repeat("b", 40), "pending_delete", scope, now.Add(-presenceConfirmedRefresh), false, true},
		{strings.Repeat("c", 40), "present", scope, now.Add(-presenceConfirmedRefresh + time.Millisecond), false, false},
		{strings.Repeat("d", 40), "unknown", scope, now.Add(-presenceUnknownRetry), false, true},
		{strings.Repeat("e", 40), "unknown", scope, now.Add(-presenceUnknownRetry + time.Millisecond), false, false},
		{strings.Repeat("f", 40), "pending_delete", "previous-config", now, false, true},
		{strings.Repeat("0", 40), "unknown", scope, now.Add(-presenceTTL), true, false},
	}
	for _, item := range fixtures {
		mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?)`,
			item.hash, item.hash, "fixture")
		if err := store.DB.Create(&seedPresenceRecord{Hash: item.hash, Scope: item.scope, Status: item.status, CheckedAt: item.checkedAt.UnixMilli()}).Error; err != nil {
			t.Fatal(err)
		}
		if item.cached {
			mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents(hash,name,downloader_id) VALUES (?,?,?)`, item.hash, "cached", "qb")
		}
	}
	ctx := context.Background()
	selected, remaining, err := service.presenceCandidates(ctx, scope, now)
	if err != nil || len(selected) != presenceBatchSize || remaining != 4 {
		t.Fatalf("candidate bounds: selected=%d, remaining=%d, err=%v", len(selected), remaining, err)
	}
	for index, hash := range selected {
		if want := fmt.Sprintf("%040x", index+1); hash != want {
			t.Fatalf("unchecked hashes must come first: want %q, got %q", want, hash)
		}
		if err := store.DB.Create(&seedPresenceRecord{Hash: hash, Scope: scope, Status: "unknown", CheckedAt: now.UnixMilli()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	selected, remaining, err = service.presenceCandidates(ctx, scope, now)
	if err != nil || len(selected) != 4 || remaining != 0 {
		t.Fatalf("due candidates were not drained: selected=%v, remaining=%d, err=%v", selected, remaining, err)
	}
	for _, item := range fixtures {
		var found bool
		for _, hash := range selected {
			if hash == item.hash {
				found = true
			}
		}
		if found != item.due {
			t.Fatalf("unexpected eligibility for %s: due=%t, selected=%v", item.hash, item.due, selected)
		}
	}
}

func TestPresenceWorkerRechecksOnStartupAndOnlyWritesLedger(t *testing.T) {
	store := newCrossSeedTestStore(t)
	service := NewCrossSeedService(repository.NewCrossSeedRepository(store))
	hash := strings.Repeat("a", 40)
	cached := strings.Repeat("b", 40)
	var lookups atomic.Int32
	downloader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write to downloader: %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.1.0")
		case "/api/v2/torrents/info":
			if got := r.URL.Query().Get("hashes"); got != hash {
				t.Errorf("unexpected hash query %q", got)
			}
			lookups.Add(1)
			_, _ = io.WriteString(w, "[]")
		default:
			t.Errorf("unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer downloader.Close()
	if err := service.InitPresenceRecheck(func() map[string]any {
		return map[string]any{"downloaders": []any{
			map[string]any{"id": "qb", "type": "qbittorrent", "host": downloader.URL, "api_key": "fixture"},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO seed_parameters(hash,torrent_id,site_name) VALUES (?,?,?),(?,?,?)`, hash, "1", "fixture", cached, "2", "fixture")
	mustExecCrossSeedTest(t, store.DB, `INSERT INTO torrents(hash,name,downloader_id) VALUES (?,?,?)`, cached, "cached", "qb")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunPresenceRechecks(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var count int64
		if err := store.DB.Model(&seedPresenceRecord{}).Where("hash = ? AND status = ?", hash, "pending_delete").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker did not write an initial receipt before its first scheduled tick")
		case <-ticker.C:
		}
	}
	for range 2 {
		response, err := service.QueryData(CrossSeedQueryParams{})
		if err != nil || response["total"] != 2 {
			t.Fatalf("maintenance data changed: %+v, %v", response, err)
		}
	}
	if lookups.Load() != 2 {
		t.Fatalf("startup did not use two read-only lookups, or a page query polled the downloader: %d", lookups.Load())
	}
	var torrents, receipts int64
	if err := store.DB.Table("torrents").Count(&torrents).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Model(&seedPresenceRecord{}).Count(&receipts).Error; err != nil {
		t.Fatal(err)
	}
	if torrents != 1 || receipts != 1 {
		t.Fatalf("worker changed existing records: torrents=%d, ledger=%d", torrents, receipts)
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
