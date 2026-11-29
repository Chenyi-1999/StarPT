package uploadlimiter

import (
	"math"
	"testing"
	"time"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
)

func TestTorrentThresholdAndTrackerOwnership(t *testing.T) {
	matcher := newTrackerMatcher([]repository.SiteUploadLimitRule{
		{ID: 1, BaseURL: "tjupt.org", SpecialTrackerDomain: "dept-tracker.edu.cn,alternate", RatioThreshold: 3, SeedSpeedLimit: 5},
		{ID: 2, BaseURL: "second.example.net", RatioThreshold: 4, SeedSpeedLimit: 2},
		{ID: 3, BaseURL: "third.example.net", RatioThreshold: 1.5, SeedSpeedLimit: 3},
		{ID: 4, BaseURL: "no-policy.net", RatioThreshold: 0, SeedSpeedLimit: 5},
	})
	tests := []struct {
		name     string
		ratio    float64
		trackers []string
		want     int
	}{
		{"exact threshold", 3, []string{"https://tjupt.org/random-path"}, 5},
		{"same site across aliases", 3, []string{"https://tjupt.org:443/announce", "https://tracker.tjupt.org/x", "udp://dept-tracker.edu.cn:80/x"}, 5},
		{"known tracker label", 4, []string{"https://tracker.alternate.example/x"}, 5},
		{"below threshold", 2.99, []string{"https://tjupt.org/announce"}, 0},
		{"no tracker", 8, nil, 0},
		{"redirect lookalike", 8, []string{"https://tjupt.org.forged.example/announce"}, 0},
		{"distinct trackers", 8, []string{"https://tjupt.org/announce", "https://second.example.net/announce"}, 0},
		{"unknown tracker", 8, []string{"https://tjupt.org/announce", "https://unknown.example/announce"}, 0},
		{"unique hostname", 4, []string{"https://second.example.net/announce"}, 2},
		{"ambiguous shared domain", 8, []string{"https://tracker.example.net/announce"}, 0},
		{"invalid rule", 10, []string{"https://no-policy.net/announce"}, 0},
		{"invalid ratio", math.NaN(), []string{"https://tjupt.org/announce"}, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := matcher.limit(downloaderclient.TorrentUploadState{Ratio: test.ratio, Trackers: test.trackers}); got != test.want {
				t.Fatalf("cap = %d, want %d", got, test.want)
			}
		})
	}
}

func TestDownloaderOptInAndInterval(t *testing.T) {
	record := func(id string, enabled, optedIn any) map[string]any {
		return map[string]any{"id": id, "enabled": enabled, "enable_ratio_limiter": optedIn, "type": "qbittorrent", "host": "127.0.0.1:8721"}
	}
	root := map[string]any{"downloaders": []any{
		record("valid", true, true), record("disabled", false, true), record("opt-out", true, false),
		record("text-flag", true, "true"), record("missing-flag", true, nil),
		record("duplicate", true, true), record("duplicate", true, false),
	}}
	items := enabledDownloaders(root)
	if len(items) != 1 || items[0].ID != "valid" {
		t.Fatal("only the enabled, explicitly opted-in downloader should participate")
	}
	if scanInterval(root) != 30*time.Minute {
		t.Fatal("incorrect default interval")
	}
	root["upload_settings"] = map[string]any{"ratio_limiter_interval_seconds": float64(600)}
	if scanInterval(root) != 10*time.Minute {
		t.Fatal("valid setting ignored")
	}
	root["upload_settings"] = map[string]any{"ratio_limiter_interval_seconds": 1}
	if scanInterval(root) != 30*time.Minute {
		t.Fatal("invalid setting should fall back to configured default")
	}
}
