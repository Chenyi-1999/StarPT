package automation

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// TestScanSelectedZmptUsesListingEvidence 验证大量非选中列表项不消耗详情次数，列表和目标站限制仍生效。
func TestScanSelectedZmptUsesListingEvidence(t *testing.T) {
	source := testProfile("https://zmpt.cc")
	target := testProfile("https://target.example.com")
	settings := policy.Defaults()
	settings.MonthlyLimit = 70
	selected := map[string]bool{"201": true, "202": true, "203": true, "204": true, "205": true, "206": true}
	official := zmptTestTag("官方")
	var pages, details, torrents, searches []string
	s := NewScanner()
	s.Client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatalf("unexpected method %s", req.Method)
		}
		q := req.URL.Query()
		id := q.Get("id")
		if req.URL.Host == "target.example.com" {
			title := q.Get("search")
			searches = append(searches, title)
			switch title {
			case "Movie 201":
				return zmptTestResponse(`<p>没有找到相关种子</p>`), nil
			case "Movie 204":
				return zmptTestResponse(`<a href="/details.php?id=90">Existing torrent</a>`), nil
			case "Movie 205":
				return zmptTestResponse(`<p>Unrecognized evidence</p>`), nil
			default:
				t.Fatalf("target search for unexpected candidate %q", title)
			}
		}
		if req.URL.Host != "zmpt.cc" {
			t.Fatalf("unexpected host %q", req.URL.Host)
		}
		switch req.URL.Path {
		case "/torrents.php":
			page := q.Get("page")
			pages = append(pages, page)
			if q.Get("tag_id") != "3" || q.Get("sort") != "5" || q.Get("type") != "asc" ||
				q.Get("size_begin") != "1" || q.Get("size_end") != "10" || q.Get("seeders_begin") != "3" {
				t.Fatalf("source listing lost configured filters: %s", req.URL.RawQuery)
			}
			var entries strings.Builder
			switch page {
			case "0", "1":
				for i := 0; i < 70; i++ {
					entries.WriteString(zmptTestRow(page+fmt.Sprintf("%02d", i+10), "Unselected", official))
				}
				if page == "1" {
					entries.WriteString(zmptTestRow("201", "Movie 201", official))
				}
			case "2":
				entries.WriteString(zmptTestRow("201", "Repeated pin", official))
				entries.WriteString(zmptTestRow("202", "Restricted", official+zmptTestTag("禁转")))
				entries.WriteString(zmptTestRow("203", "Previously downloaded", official+zmptTestBar("seeding 100%")))
				entries.WriteString(zmptTestRow("204", "Movie 204", official))
				entries.WriteString(zmptTestRow("205", "Movie 205", official))
				entries.WriteString(zmptTestRow("206", "Already handled", official))
			default:
				t.Fatalf("read page %q after finding the selection", page)
			}
			return zmptTestResponse(`<table class="torrents">` + entries.String() + `</table>`), nil
		case "/details.php", "/download.php":
			if id != "201" && id != "204" && id != "205" {
				t.Fatalf("unexpected request %s", req.URL)
			}
			if req.URL.Path == "/details.php" {
				details = append(details, id)
				return zmptTestResponse(zmptTestDetail(id, "Movie "+id)), nil
			}
			torrents = append(torrents, id)
			return zmptTestResponse(zmptTestTorrent(policy.GiB)), nil
		default:
			t.Fatalf("unexpected request %s", req.URL)
		}
		return nil, nil
	})
	rows, err := s.Scan(context.Background(), source, target, "", "", "https://zmpt.cc/rss.php", settings,
		ScanOptions{SelectedIDs: selected, ExcludedIDs: map[string]bool{"206": true}})
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]policy.Candidate)
	for _, row := range rows {
		if len(row.Torrent) != 0 {
			t.Fatalf("scan retained torrent bytes for candidate %s", row.ID)
		}
		byID[row.ID] = row
	}
	if len(rows) != 5 || !byID["201"].Eligible || byID["202"].Eligible || !byID["202"].RestrictionsKnown || byID["202"].Allowed ||
		byID["203"].Eligible || !byID["203"].PreviouslyDownloaded || byID["204"].Eligible || !byID["204"].Duplicate ||
		byID["205"].Eligible || byID["205"].DuplicateKnown {
		t.Fatalf("candidate evidence lost: %+v", rows)
	}
	if !slices.Equal(pages, []string{"0", "1", "2"}) || !slices.Equal(details, []string{"201", "204", "205"}) ||
		!slices.Equal(torrents, details) || !slices.Equal(searches, []string{"Movie 201", "Movie 204", "Movie 205"}) {
		t.Fatalf("unexpected requests: pages %v, details %v, torrents %v, searches %v", pages, details, torrents, searches)
	}
}

// TestScanSelectedZmptMissingIDKeepsPagingBounded 验证缺失标识从未取得资格，并保留列表停止条件。
func TestScanSelectedZmptMissingIDKeepsPagingBounded(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		repeat    bool
		wantPages int
	}{
		{name: "new unselected rows", wantPages: zmptListingPageLimit},
		{name: "repeated page", repeat: true, wantPages: 2},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			source := testProfile("https://zmpt.cc")
			target := testProfile("https://target.example.com")
			pages := 0
			s := NewScanner()
			s.Client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "zmpt.cc" || req.URL.Path != "/torrents.php" || pages >= scenario.wantPages {
					t.Fatalf("unexpected request %s", req.URL)
				}
				pages++
				id := fmt.Sprint(pages)
				if scenario.repeat {
					id = "1"
				}
				return zmptTestResponse(`<table class="torrents">` + zmptTestRow(id, "Unselected", zmptTestTag("官方")) + `</table>`), nil
			})
			rows, err := s.Scan(context.Background(), source, target, "", "", "", policy.Defaults(), ScanOptions{SelectedIDs: map[string]bool{"999": true}})
			if err != nil || len(rows) != 0 || pages != scenario.wantPages {
				t.Fatalf("missing candidate returned %+v, %v after %d pages", rows, err, pages)
			}
		})
	}
}
