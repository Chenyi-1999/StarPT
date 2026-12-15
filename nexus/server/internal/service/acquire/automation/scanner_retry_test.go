package automation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	policy "github.com/pt-nexus/server/internal/service/processing/automation"
)

// TestScanRetryWhenNoCandidateSurvivesTemporaryRead 验证详情读取故障不会伪装成正常空列表。
func TestScanRetryWhenNoCandidateSurvivesTemporaryRead(t *testing.T) {
	source := testProfile("https://source.example.com")
	source.OfficialGroups = []string{"GROUP"}
	target := testProfile("https://target.example.com")
	s := NewScanner()
	oneReachable := false
	s.Client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		status := http.StatusOK
		var body string
		switch {
		case req.URL.Host == "target.example.com":
			body = "<html><p>没有找到相关种子</p></html>"
		case req.URL.Path == "/details.php" && oneReachable && req.URL.Query().Get("id") == "1":
			body = `<h1>Movie-GROUP</h1><div id="kdescr">影片介绍</div><table><tr><td>基本信息 做种者: 5 下载者: 2</td></tr><tr><th>类型</th><td>category.movie</td></tr></table><a href="/download.php?id=1">download</a>`
		case req.URL.Path == "/details.php":
			status = http.StatusServiceUnavailable
		case req.URL.Path == "/download.php":
			body = "d8:announce35:https://source.example.com/announce4:infod6:lengthi1073741824e4:name4:test12:piece lengthi1073741824e6:pieces20:xxxxxxxxxxxxxxxxxxxx7:privatei1eee"
		default:
			body = `<a href="/details.php?id=1">Movie one</a><a href="/details.php?id=2">Movie two</a>`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	ctx := context.Background()
	rows, err := s.Scan(ctx, source, target, "source-cookie", "target-cookie", "", policy.Defaults())
	var temporary *TemporaryReadError
	if !errors.As(err, &temporary) || len(rows) != 0 {
		t.Fatalf("temporary detail failures appeared as completed scan: %+v, %v", rows, err)
	}
	oneReachable = true
	rows, err = s.Scan(ctx, source, target, "source-cookie", "target-cookie", "", policy.Defaults())
	if !errors.As(err, &temporary) || len(rows) != 2 || !rows[0].Eligible || rows[1].Eligible {
		t.Fatalf("known good candidate did not survive another detail failure: %+v, %v", rows, err)
	}
}
