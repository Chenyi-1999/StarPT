package downloaderclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

// TestAutomationDownloadOptions 验证只读取分类及目录，保留没有明确目录的分类。
func TestAutomationDownloadOptions(t *testing.T) {
	var categoryCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected method or auth for %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.3.1")
		case "/api/v2/app/preferences":
			fmt.Fprint(w, `{"save_path":"/nas/default/","unneeded":"fixture-value"}`)
		case "/api/v2/torrents/categories":
			categoryCalls.Add(1)
			fmt.Fprint(w, `{
				"relative":{"savePath":"review/movies"},
				"absolute":{"savePath":"/nas/store/films"},
				"inherit":{"savePath":""},
				"escape":{"savePath":"../parent"},
				"bad\nname":{"savePath":"/unexpected"}
			}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	d := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}

	plain, err := d.AutomationDownloadOptions(context.Background(), false)
	if err != nil || plain.DefaultSavePath != "/nas/default/" || categoryCalls.Load() != 0 {
		t.Fatalf("default-only options = %+v, error = %v, category calls = %d", plain, err, categoryCalls.Load())
	}

	options, err := d.AutomationDownloadOptions(context.Background(), true)
	want := []AutomationDownloadCategory{
		{Name: "absolute", SavePath: "/nas/store/films"},
		{Name: "escape"},
		{Name: "inherit"},
		{Name: "relative", SavePath: "/nas/default/review/movies"},
	}
	if err != nil || options.DefaultSavePath != "/nas/default/" || !reflect.DeepEqual(options.Categories, want) || categoryCalls.Load() != 1 {
		t.Fatalf("download options = %+v, error = %v, category calls = %d", options, err, categoryCalls.Load())
	}
}

// TestTjuptFeedCategories 仅调用 qB 分类 GET，并稳定排序空或非空结果。
func TestTjuptFeedCategories(t *testing.T) {
	var categoryBody atomic.Value
	categoryBody.Store(`{"zeta":{},"alpha":{},"bad\nname":{}}`)
	var categoriesCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected method or auth for %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.3.1")
		case "/api/v2/torrents/categories":
			categoriesCalls.Add(1)
			fmt.Fprint(w, categoryBody.Load().(string))
		default:
			t.Errorf("unexpected qB request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	d := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}

	names, err := d.TjuptFeedCategories(context.Background())
	if err != nil || !reflect.DeepEqual(names, []string{"alpha", "zeta"}) || categoriesCalls.Load() != 1 {
		t.Fatalf("categories = %v, error = %v, calls = %d", names, err, categoriesCalls.Load())
	}
	categoryBody.Store(`{}`)
	names, err = d.TjuptFeedCategories(context.Background())
	if err != nil || names == nil || len(names) != 0 || categoriesCalls.Load() != 2 {
		t.Fatalf("empty categories = %#v, error = %v, calls = %d", names, err, categoriesCalls.Load())
	}
}

// TestQBCategorySavePathKeepsRemotePathStyle 覆盖服务端系统不同及盘符、网络路径和根目录。
func TestQBCategorySavePathKeepsRemotePathStyle(t *testing.T) {
	for _, tc := range []struct{ base, relative, want string }{
		{"/", "Films", "/Films"},
		{`C:\Downloads\`, "Movies/2026", `C:\Downloads\Movies\2026`},
		{"D:/", `Movies\2026`, "D:/Movies/2026"},
		{`\\srv\share\qB`, "Movies", `\\srv\share\qB\Movies`},
		{"/media", `..\Escape`, ""},
		{"D:/qB", `\Escape`, ""},
		{"D:/qB", "D:Escape", ""},
		{"", "relative", ""},
		{"", "/absolute", "/absolute"},
	} {
		if actual := qbCategorySavePath(tc.base, tc.relative); actual != tc.want {
			t.Errorf("category path of %q and %q = %q, want %q", tc.base, tc.relative, actual, tc.want)
		}
	}
}

// TestAutomationTargetTags 核对空列表、损坏响应、重复及内部标签，且只准发起读请求。
func TestAutomationTargetTags(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{`["北洋园"," 电影 ","电影","a,b","starpt-auto-abc","starpt-target-auto-abc","starpt-tjupt-trial-abc",""]`, []string{"北洋园", "电影"}},
		{"[]", []string{}},
		{"null", nil},
		{"{}", nil},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-key" {
				t.Errorf("unexpected method or authentication")
			}
			switch r.URL.Path {
			case "/api/v2/app/version":
				fmt.Fprint(w, "v5.3.1")
			case "/api/v2/torrents/tags":
				fmt.Fprint(w, tc.body)
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		d := Downloader{Type: "qbittorrent", Host: server.URL, APIKey: "fixture-key"}
		got, err := d.AutomationTargetTags(context.Background())
		server.Close()
		if (err != nil) != (tc.want == nil) || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got %v and %v for %s", got, err, tc.body)
		}
	}
}
