package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	ratioTestTracker = "https://tracker.example.test/announce"
	ratioTestCap     = 5 * 1024 * 1024
)

func ratioTestRule(torrent TorrentUploadState) int {
	if torrent.Ratio >= 3 && slices.Equal(torrent.Trackers, []string{ratioTestTracker}) {
		return 5
	}
	return 0
}

func TestApplyQBTorrentUploadLimits(t *testing.T) {
	first := strings.Repeat("a", 40)
	second := strings.Repeat("b", 64)
	hash := func(s string) string { return strings.Repeat(s, 40) }
	row := func(h string, ratio, progress float64, cap int) map[string]any {
		return map[string]any{"hash": h, "ratio": ratio, "progress": progress, "up_limit": cap, "tracker": ratioTestTracker}
	}
	rows := []map[string]any{
		row(first, 3, 1, -1),
		row(second, 4, 1, 10*1024*1024),
		row(hash("c"), 3, 1, ratioTestCap),
		row(hash("d"), 4, 1, 1024*1024),
		row(hash("e"), 2.99, 1, 0),
		row(hash("f"), 100, 0.99, 0),
		row("all", 3, 1, 0),
		row(hash("1"), -1, 1, 0),
		row(hash("2"), 3, 1, 0),
		row(hash("3"), 3, 1, 0),
		row(hash("4"), 3, 1, 0),
		row(hash("5"), 3, 1, 0),
		row(hash("6"), 3, 1, 0),
		row(hash("7"), 3, 1, 0),
	}
	delete(rows[8], "up_limit")
	delete(rows[9], "ratio")
	rows[10]["tracker"] = "https://not-matching.example.test/announce"

	var mu sync.Mutex
	var writes, trackerReads []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing expected bearer header")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			w.Write([]byte("v5.0.0"))
		case "/api/v2/torrents/info":
			json.NewEncoder(w).Encode(rows)
		case "/api/v2/torrents/trackers":
			target := r.URL.Query().Get("hash")
			trackerReads = append(trackerReads, target)
			switch target {
			case first, second:
				fmt.Fprintf(w, `[{"url":"** [DHT] **"},{"url":"** [PeX] **"},{"url":"** [LSD] **"},{"url":%q}]`, ratioTestTracker)
			case hash("5"):
				fmt.Fprintf(w, `[{"url":%q},{"url":"https://another-site.example.test/announce"}]`, ratioTestTracker)
			case hash("6"):
				w.Write([]byte(`[{"url":"** [DHT] **"}]`))
			case hash("7"):
				fmt.Fprintf(w, `[{"url":%q},{"url":"invalid tracker"}]`, ratioTestTracker)
			default:
				t.Errorf("unnecessary tracker read for %s", target)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/api/v2/torrents/setUploadLimit":
			if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("limit") != strconv.Itoa(ratioTestCap) {
				t.Errorf("unexpected qB rate mutation, method %v form %v", r.Method, r.PostForm)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			target := r.PostForm.Get("hashes")
			writes = append(writes, target)
			for _, torrent := range rows {
				if torrent["hash"] == target {
					torrent["up_limit"] = ratioTestCap
				}
			}
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected qB endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	d := Downloader{Type: "qbittorrent", Enabled: true, Host: server.URL, APIKey: "test-key"}
	if count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule); count != 2 || err != nil {
		t.Fatalf("mutation count %d, error %v", count, err)
	}
	if count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule); count != 0 || err != nil {
		t.Fatalf("repeat mutation count %d, error %v", count, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(writes, []string{first, second}) {
		t.Fatalf("unexpected mutated torrents %v", writes)
	}
	if want := []string{first, second, hash("5"), hash("6"), hash("7"), hash("5"), hash("6"), hash("7")}; !slices.Equal(trackerReads, want) {
		t.Fatalf("unexpected tracker reads %v", trackerReads)
	}
}

func TestApplyQBTorrentUploadLimitsHonorsGuardAndContext(t *testing.T) {
	hash := strings.Repeat("e", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":%q,"ratio":3,"progress":1,"tracker":%q,"up_limit":0}]`, hash, ratioTestTracker)
		case "/api/v2/torrents/trackers":
			fmt.Fprintf(w, `[{"url":%q}]`, ratioTestTracker)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	guardCalls := 0
	d := Downloader{Type: "qbittorrent", Enabled: true, Host: server.URL}.WithEffectGuard(func() error {
		guardCalls++
		return errors.New("disabled")
	})
	count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule)
	if count != 0 || err == nil || guardCalls != 1 {
		t.Fatalf("mutation count %d, error %v, guard calls %d", count, err, guardCalls)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	count, err = d.ApplyTorrentUploadLimits(cancelled, ratioTestRule)
	if count != 0 || !errors.Is(err, context.Canceled) || guardCalls != 1 {
		t.Fatalf("cancelled mutation count %d, error %v, guard calls %d", count, err, guardCalls)
	}

	disabled := Downloader{Type: "qbittorrent", Enabled: false, Host: "://invalid"}
	if count, err = disabled.ApplyTorrentUploadLimits(context.Background(), ratioTestRule); count != 0 || err != nil {
		t.Fatalf("disabled mutation count %d, error %v", count, err)
	}
}

func TestApplyQBTorrentUploadLimitsRequiresReadableTrackers(t *testing.T) {
	hash := strings.Repeat("9", 40)
	const secretBody = "fixture passkey that must not appear in the error"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/app/version":
			w.Write([]byte("v5.0.0"))
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":%q,"ratio":3,"progress":1,"tracker":%q,"up_limit":0}]`, hash, ratioTestTracker)
		case "/api/v2/torrents/trackers":
			http.Error(w, secretBody, http.StatusForbidden)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	d := Downloader{Type: "qbittorrent", Enabled: true, Host: server.URL, APIKey: "test-key"}
	count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule)
	if count != 0 || err == nil || strings.Contains(err.Error(), secretBody) {
		t.Fatalf("tracker read failure mutation count %d, error %v", count, err)
	}
}

func TestApplyTransmissionTorrentUploadLimits(t *testing.T) {
	hash := strings.Repeat("3", 40)
	tighterHash := strings.Repeat("4", 40)
	partialHash := strings.Repeat("5", 40)
	multiHash := strings.Repeat("6", 40)
	progress := 1.0
	candidates := []map[string]any{
		{"hashString": hash, "uploadRatio": 3, "percentDone": progress, "uploadLimited": false, "uploadLimit": 1,
			"trackers": []map[string]any{{"announce": ratioTestTracker}}},
		{"hashString": tighterHash, "uploadRatio": 3, "percentDone": progress, "uploadLimited": true, "uploadLimit": 1,
			"trackers": []map[string]any{{"announce": ratioTestTracker}}},
		{"hashString": partialHash, "uploadRatio": 3, "percentDone": 0.99, "uploadLimited": false, "uploadLimit": 1,
			"trackers": []map[string]any{{"announce": ratioTestTracker}}},
		{"hashString": multiHash, "uploadRatio": 3, "percentDone": progress, "uploadLimited": false, "uploadLimit": 1,
			"trackers": []map[string]any{{"announce": ratioTestTracker}, {"announce": "https://other.example.test/announce"}}},
	}
	var mu sync.Mutex
	var writes []string
	setAttempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/transmission/rpc" {
			t.Errorf("unexpected Transmission endpoint %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var call struct {
			Method    string
			Arguments map[string]any
		}
		if json.NewDecoder(r.Body).Decode(&call) != nil {
			t.Error("invalid Transmission RPC")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch call.Method {
		case "torrent-get":
			if r.Header.Get("X-Transmission-Session-Id") != "first-session" {
				w.Header().Set("X-Transmission-Session-Id", "first-session")
				w.WriteHeader(http.StatusConflict)
				return
			}
			var fields []string
			for _, field := range toSlice(call.Arguments["fields"]) {
				fields = append(fields, toString(field, ""))
			}
			if !slices.Equal(fields, []string{"hashString", "uploadRatio", "percentDone", "trackers", "uploadLimited", "uploadLimit"}) {
				t.Errorf("unexpected requested fields %v", fields)
			}
			json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{"torrents": candidates}})
		case "torrent-set":
			setAttempts++
			if r.Header.Get("X-Transmission-Session-Id") != "new-session" {
				w.Header().Set("X-Transmission-Session-Id", "new-session")
				w.WriteHeader(http.StatusConflict)
				return
			}
			ids := toSlice(call.Arguments["ids"])
			if len(ids) != 1 || ids[0] != hash || call.Arguments["uploadLimit"] != float64(5*1024) || call.Arguments["uploadLimited"] != true {
				t.Errorf("unexpected Transmission mutation %v", call.Arguments)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writes = append(writes, hash)
			json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		default:
			t.Errorf("unexpected Transmission RPC %s", call.Method)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	guardCalls := 0
	d := Downloader{Type: "transmission", Enabled: true, Host: server.URL}.WithEffectGuard(func() error {
		guardCalls++
		if guardCalls == 2 {
			return errors.New("disabled while negotiating a session")
		}
		return nil
	})
	if count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule); count != 0 || err == nil || guardCalls != 2 {
		t.Fatalf("guarded Transmission mutation count %d, error %v, guard calls %d", count, err, guardCalls)
	}
	d = d.WithEffectGuard(nil)
	if count, err := d.ApplyTorrentUploadLimits(context.Background(), ratioTestRule); count != 1 || err != nil {
		t.Fatalf("Transmission mutation count %d, error %v", count, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(writes, []string{hash}) || setAttempts != 3 {
		t.Fatalf("unexpected Transmission mutations %v over %d attempts", writes, setAttempts)
	}
}
