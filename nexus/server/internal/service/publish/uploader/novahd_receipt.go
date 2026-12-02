package uploader

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const (
	novaHDUploadHost    = "pt.novahd.top"
	novaHDUploadBodyMax = 1 << 20
)

var (
	novaHDDetailID     = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	novaHDExistsNotice = regexp.MustCompile(`(?i)^(?:` +
		`(?:该|这(?:个|条|份)|此|本)?种子(?:文件)?(?:已|已经)存在(?:了)?|` +
		`(?:已|已经)?存在相同的种子|重复种子|种子重复|` +
		`(?:(?:the|this|a matching|an identical) )?torrent (?:already exists(?: on (?:the|this) (?:site|tracker))?|has already been uploaded)|` +
		`(?:a )?torrent with the same info[ -]?hash already exists|duplicate torrent` +
		`)(?:[。！.!])?(?:\s*(?:谢谢|thank you)[。！.!]?)?$`)
)

// isNovaHDUpload 仅在已支持的站点和上传端点启用专属回执规则。
func isNovaHDUpload(uploadURL, baseURL string) bool {
	base, baseErr := url.Parse(baseURL)
	upload, uploadErr := url.Parse(uploadURL)
	return baseErr == nil && uploadErr == nil && isNovaHDOrigin(base) && isNovaHDOrigin(upload) &&
		(base.EscapedPath() == "" || base.EscapedPath() == "/") &&
		upload.EscapedPath() == "/takeupload.php" && upload.RawQuery == "" && upload.Fragment == ""
}

func isNovaHDOrigin(u *url.URL) bool {
	return u.Scheme == "https" && strings.EqualFold(u.Hostname(), novaHDUploadHost) &&
		(u.Port() == "" || u.Port() == "443") && u.User == nil
}

// readNovaHDUploadReceipt 只认站点明确的查重拒绝或详情页回执，无法识别的结果交给上层核对。
func readNovaHDUploadReceipt(resp *http.Response) (string, bool, error) {
	code := resp.StatusCode
	accepted := code == http.StatusOK || code == http.StatusCreated || code == http.StatusFound || code == http.StatusSeeOther
	rejected := code == http.StatusBadRequest || code == http.StatusConflict || code == http.StatusUnprocessableEntity
	if !accepted && !rejected {
		return "", false, fmt.Errorf("NovaHD 未确认发布结果（HTTP %d）", code)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, novaHDUploadBodyMax+1))
	if err != nil || len(body) > novaHDUploadBodyMax {
		return "", false, errors.New("NovaHD 上传回执未完整读取")
	}
	location := strings.TrimSpace(resp.Header.Get("Location"))
	if looksLikeUploadLoginResult(location, body) || looksLikeUploadFormPage(string(body)) {
		return "", false, errors.New("NovaHD 返回登录或上传表单")
	}
	existsNotice, hasLoginForm := novaHDReceiptNotices(body)
	if hasLoginForm {
		return "", false, errors.New("NovaHD 返回登录表单")
	}
	detail, existsFlag := novaHDReceiptLocation(location)
	if location != "" && detail == "" {
		return "", false, errors.New("NovaHD 上传回执包含未识别的跳转地址")
	}
	if existsNotice || existsFlag {
		return detail, true, nil
	}
	if accepted && detail != "" && !looksLikeUploadFailurePage(string(body)) {
		return detail, false, nil
	}
	return "", false, fmt.Errorf("NovaHD 未提供明确的发布回执（HTTP %d）", code)
}

// novaHDReceiptLocation 确认同源详情页和独立的查重参数，只返回无其他查询参数的详情链接。
func novaHDReceiptLocation(location string) (string, bool) {
	if location == "" {
		return "", false
	}
	base := &url.URL{Scheme: "https", Host: novaHDUploadHost, Path: "/takeupload.php"}
	return uploadReceiptLocation(base, location)
}

func uploadReceiptLocation(base *url.URL, location string) (string, bool) {
	target, err := base.Parse(location)
	if err != nil || !sameUploadOrigin(base, target) || target.EscapedPath() != "/details.php" || target.Fragment != "" {
		return "", false
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil || len(query["id"]) != 1 || !novaHDDetailID.MatchString(query.Get("id")) {
		return "", false
	}
	var existingFlag string
	for _, name := range []string{"existed", "exist"} {
		values, ok := query[name]
		if !ok {
			continue
		}
		if len(values) != 1 || (values[0] != "0" && values[0] != "1") ||
			(existingFlag != "" && existingFlag != values[0]) {
			return "", false
		}
		existingFlag = values[0]
	}
	detail := &url.URL{Scheme: "https", Host: base.Hostname(), Path: "/details.php", RawQuery: "id=" + query.Get("id")}
	return detail.String(), existingFlag == "1"
}

// novaHDReceiptNotices 只读可见的完整提示文本，排除脚本、模板及登录表单。
func novaHDReceiptNotices(body []byte) (existing, loginForm bool) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		switch node.Type {
		case html.ElementNode:
			switch node.Data {
			case "head", "script", "style", "template", "noscript", "textarea", "a", "nav", "aside", "footer":
				return
			case "input":
				for _, attr := range node.Attr {
					if attr.Key == "type" && strings.EqualFold(attr.Val, "password") {
						loginForm = true
					}
				}
			}
		case html.TextNode:
			if novaHDExistsNotice.MatchString(strings.Join(strings.Fields(node.Data), " ")) {
				existing = true
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	return
}

// confirmedPublicDuplicate authorizes cleanup only for a same-origin detail redirect with
// an exact duplicate parameter or an explicit torrent rejection from the upload endpoint.
func confirmedPublicDuplicate(baseURL, uploadURL, location string, code int, body []byte) (string, bool) {
	base, baseErr := url.Parse(baseURL)
	upload, uploadErr := url.Parse(uploadURL)
	if baseErr != nil || uploadErr != nil || !sameUploadOrigin(base, upload) ||
		upload.EscapedPath() != "/takeupload.php" || upload.RawQuery != "" || upload.Fragment != "" ||
		len(body) > novaHDUploadBodyMax || looksLikeUploadLoginResult(location, body) || looksLikeUploadFormPage(string(body)) {
		return "", false
	}
	detail, flagged := uploadReceiptLocation(upload, location)
	if location != "" && detail == "" {
		return "", false
	}
	existsNotice, loginForm := novaHDReceiptNotices(body)
	if loginForm {
		return "", false
	}
	switch code {
	case http.StatusFound, http.StatusSeeOther:
		return detail, flagged
	case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
		return detail, existsNotice
	}
	return "", false
}

func sameUploadOrigin(base, target *url.URL) bool {
	return base.Scheme == "https" && target.Scheme == base.Scheme &&
		base.User == nil && target.User == nil && base.Hostname() != "" &&
		strings.EqualFold(base.Hostname(), target.Hostname()) &&
		(base.Port() == "" || base.Port() == "443") && (target.Port() == "" || target.Port() == "443")
}
