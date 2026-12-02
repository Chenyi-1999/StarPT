package uploader

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestNovaHDUploadRecognizesOnlyAuthoritativeReceipts 通过离线上传传输验证拒绝、成功和不确定回执。
func TestNovaHDUploadRecognizesOnlyAuthoritativeReceipts(t *testing.T) {
	const base = "https://pt.novahd.top"
	const verifiedURL = base + "/details.php?id=123"
	previous := uploadHTTPClientFactory
	t.Cleanup(func() { uploadHTTPClientFactory = previous })
	tests := []struct {
		name               string
		status             int
		location, body     string
		url                string
		existing, rejected bool
	}{
		{name: "conflict without URL", status: 409, body: "该种子已经存在！", existing: true},
		{name: "duplicate NexusPHP page", status: 200, body: "<html><title>上传失败</title><table><tr><td>此种子已存在！ <a href='/details.php?id=123'>详情</a></td></tr></table></html>", existing: true},
		{name: "duplicate redirect", status: 302, location: "/details.php?id=123&existed=1", url: verifiedURL, existing: true},
		{name: "duplicate conflict marker", status: 409, location: "/details.php?id=123&exist=1", url: verifiedURL, existing: true},
		{name: "success redirect", status: 302, location: "details.php?id=123&uploaded=1", url: verifiedURL},
		{name: "success location with default port", status: 201, location: "https://pt.novahd.top:443/details.php?id=123", url: verifiedURL},
		{name: "unrelated existing entity", status: 409, body: "The username already exists.", rejected: true},
		{name: "unrelated nested marker", status: 302, location: "/note.php?to=details.php?id=123&existed=1", rejected: true},
		{name: "external detail redirect", status: 302, location: "https://elsewhere.example/details.php?id=123&existed=1", rejected: true},
		{name: "details with ambiguous identity", status: 302, location: "/details.php?id=123&id=124&exist=1", rejected: true},
		{name: "details with conflicting markers", status: 302, location: "/details.php?id=123&exist=0&existed=1", rejected: true},
		{name: "login redirect", status: 302, location: "/login.php?returnto=/details.php?id=123&existed=1", body: "Torrent already exists", rejected: true},
		{name: "login form", status: 200, body: "<p>该种子已存在</p><form><input type=password></form>", rejected: true},
		{name: "server error with apparent duplicate", status: 502, body: "该种子已存在", location: "/details.php?id=123&exist=1", rejected: true},
		{name: "unauthorized apparent duplicate", status: 403, body: "该种子已存在", rejected: true},
		{name: "script or navigation text", status: 200, body: "<script>var msg = '该种子已存在';</script><nav><a>Duplicate torrent</a></nav>", rejected: true},
		{name: "unscoped detail link", status: 200, body: "<html><title>上传失败</title><a href='/details.php?id=123'>详情</a></html>", rejected: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			uploadHTTPClientFactory = func() *http.Client {
				return &http.Client{
					CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
					Transport: automationUploadTransport(func(req *http.Request) (*http.Response, error) {
						requests++
						if req.Method != http.MethodPost || req.URL.String() != base+"/takeupload.php" {
							t.Fatalf("unexpected upload: %s %s", req.Method, req.URL)
						}
						header := make(http.Header)
						if test.location != "" {
							header.Set("Location", test.location)
						}
						return &http.Response{StatusCode: test.status, Header: header, Body: io.NopCloser(strings.NewReader(test.body))}, nil
					}),
				}
			}
			gotURL, existing, _, err := TryUploadTorrent(
				base+"/takeupload.php", base, "session=fixture", "file", []byte("test"), "test.torrent", nil,
			)
			if gotURL != test.url || existing != test.existing || (err != nil) != test.rejected || requests != 1 {
				t.Fatalf("unexpected receipt: url=%q existing=%t err=%v requests=%d", gotURL, existing, err, requests)
			}
		})
	}
}

func TestOtherTargetsKeepLegacyUploadResponseHandling(t *testing.T) {
	const base = "https://target.example"
	previous := uploadHTTPClientFactory
	t.Cleanup(func() { uploadHTTPClientFactory = previous })
	uploadHTTPClientFactory = func() *http.Client {
		return &http.Client{Transport: automationUploadTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("already exists")),
			}, nil
		})}
	}
	_, existing, _, err := TryUploadTorrent(base+"/takeupload.php", base, "", "file", []byte("test"), "test.torrent", nil)
	if !existing || err != nil {
		t.Fatalf("legacy handling changed: existing=%t err=%v", existing, err)
	}
}

func TestConfirmedPublicDuplicateRequiresExplicitUploadEvidence(t *testing.T) {
	const base = "https://target.example"
	for _, test := range []struct {
		name, location, body string
		code                 int
		want                 bool
	}{
		{"same origin flag", "/details.php?id=42&existed=1", "", 303, true},
		{"rejected torrent", "", "<p>This torrent already exists.</p>", 409, true},
		{"cross origin flag", "https://other.example/details.php?id=42&existed=1", "", 302, false},
		{"nested query flag", "/details.php?id=42&return=existed%3D1", "", 302, false},
		{"theme detail", "", "<p>Tag already exists</p>", 409, false},
		{"reflected HTML title", "", "<title>This torrent already exists</title>", 409, false},
		{"login input", "", "<p>This torrent already exists</p><input type=password>", 409, false},
		{"incomplete response", "", "<p>This torrent already exists</p>", 503, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, got := confirmedPublicDuplicate(base, base+"/takeupload.php", test.location, test.code, []byte(test.body))
			if got != test.want {
				t.Fatalf("duplicate confirmation = %v, want %v", got, test.want)
			}
		})
	}
}
