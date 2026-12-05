package downloaderclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	presenceHashA = "0123456789abcdef0123456789abcdef01234567"
	presenceHashB = "abcdef0123456789abcdef0123456789abcdef01"
)

func TestFindTorrentHashesQBExactWithAuthentication(t *testing.T) {
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			if r.Method != http.MethodPost || r.ParseForm() != nil ||
				r.FormValue("username") != "test-user" || r.FormValue("password") != "fixture" {
				t.Errorf("unexpected qB login request: %s %s", r.Method, r.URL.Path)
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "local-fixture", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		if cookie, err := r.Cookie("SID"); r.Method != http.MethodGet || err != nil || cookie.Value != "local-fixture" {
			t.Errorf("unauthenticated or non-read qB request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.1.2")
		case "/api/v2/torrents/info":
			if got := r.URL.Query().Get("hashes"); got != presenceHashA+"|"+presenceHashB {
				t.Errorf("hash scope = %q", got)
			}
			_, _ = fmt.Fprintf(w, `[{"hash":%q,"state":"pausedUP"}]`, strings.ToUpper(presenceHashA))
		default:
			t.Errorf("unexpected qB operation: %s", r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer qb.Close()
	client := Downloader{Type: "qbittorrent", Host: qb.URL, Username: "test-user", Password: "fixture"}
	found, err := client.FindTorrentHashes(context.Background(), []string{" " + strings.ToUpper(presenceHashA) + " ", presenceHashB})
	if err != nil || !maps.Equal(found, map[string]bool{presenceHashA: true, presenceHashB: false}) {
		t.Fatalf("presence map = %v, error %v", found, err)
	}
}

func TestFindTorrentHashesTransmissionExactWithSession(t *testing.T) {
	transmission := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if r.Method != http.MethodPost || r.URL.Path != "/transmission/rpc" || !ok || user != "test-user" || pass != "fixture" {
			t.Errorf("unexpected Transmission request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Method    string `json:"method"`
			Arguments struct {
				IDs    []string `json:"ids"`
				Fields []string `json:"fields"`
			} `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "torrent-get" ||
			!slices.Equal(req.Arguments.IDs, []string{presenceHashA, presenceHashB}) ||
			!slices.Equal(req.Arguments.Fields, []string{"hashString"}) {
			t.Errorf("unexpected Transmission arguments: %v, error %v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") != "local-session" {
			w.Header().Set("X-Transmission-Session-Id", "local-session")
			w.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = fmt.Fprintf(w, `{"result":"success","arguments":{"torrents":[{"hashString":%q}]}}`, presenceHashB)
	}))
	defer transmission.Close()
	client := Downloader{Type: "transmission", Host: transmission.URL, Username: "test-user", Password: "fixture"}
	found, err := client.FindTorrentHashes(context.Background(), []string{presenceHashA, presenceHashB})
	if err != nil || !maps.Equal(found, map[string]bool{presenceHashA: false, presenceHashB: true}) {
		t.Fatalf("presence map = %v, error %v", found, err)
	}
}

func TestFindTorrentHashesRejectsUnreliableAbsence(t *testing.T) {
	for _, protocol := range []string{"qbittorrent", "transmission"} {
		t.Run(protocol, func(t *testing.T) {
			field := "hash"
			if protocol == "transmission" {
				field = "hashString"
			}
			cases := []struct {
				name, body string
				status     int
				incomplete bool
				valid      bool
			}{
				{name: "explicit empty result", body: `[]`, valid: true},
				{name: "null", body: `null`},
				{name: "object", body: `{}`},
				{name: "malformed array", body: `[{}`},
				{name: "malformed row", body: `[null]`},
				{name: "missing hash", body: `[{}]`},
				{name: "unrequested hash", body: fmt.Sprintf(`[{"%s":"%s"}]`, field, strings.Repeat("a", 40))},
				{name: "duplicate hash", body: fmt.Sprintf(`[{"%s":%q},{"%s":%q}]`, field, presenceHashA, field, strings.ToUpper(presenceHashA))},
				{name: "false negative from truncated transport", body: `[]`, incomplete: true},
				{name: "permission denied", body: `[]`, status: http.StatusUnauthorized},
				{name: "redirect", body: `[]`, status: http.StatusFound},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.Path {
						case "/api/v2/app/version":
							if r.Header.Get("Authorization") != "Bearer fixture" {
								t.Errorf("qB API token missing")
							}
							_, _ = io.WriteString(w, "v5.1.2")
							return
						case "/api/v2/torrents/info", "/transmission/rpc":
						default:
							t.Errorf("unexpected request after redirect: %s", r.URL.Path)
							w.WriteHeader(http.StatusNotFound)
							return
						}
						body := tc.body
						if protocol == "transmission" {
							body = fmt.Sprintf(`{"result":"success","arguments":{"torrents":%s}}`, body)
						}
						if tc.incomplete {
							w.Header().Set("Content-Length", strconv.Itoa(len(body)+5))
						}
						if tc.status == http.StatusFound {
							w.Header().Set("Location", "/do-not-follow")
						}
						if tc.status != 0 {
							w.WriteHeader(tc.status)
						}
						_, _ = io.WriteString(w, body)
					}))
					defer mock.Close()
					found, err := (Downloader{Type: protocol, Host: mock.URL, APIKey: "fixture"}).
						FindTorrentHashes(context.Background(), []string{presenceHashA, presenceHashB})
					if tc.valid {
						if err != nil || !maps.Equal(found, map[string]bool{presenceHashA: false, presenceHashB: false}) {
							t.Fatalf("valid empty result = %v, error %v", found, err)
						}
					} else if err == nil || found != nil {
						t.Fatalf("invalid response produced negative evidence: %v, %v", found, err)
					}
				})
			}
		})
	}
}

func TestFindTorrentHashesValidatesScopeBeforeNetwork(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid scope contacted downloader: %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mock.Close()
	client := Downloader{Type: "qbittorrent", Host: mock.URL, APIKey: "fixture"}
	for _, invalid := range [][]string{
		nil,
		make([]string, 51),
		{presenceHashA + "|" + presenceHashB},
		{strings.Repeat("z", 40)},
		{presenceHashA, strings.ToUpper(presenceHashA)},
	} {
		if found, err := client.FindTorrentHashes(context.Background(), invalid); found != nil || err == nil {
			t.Fatalf("invalid scope returned %v, %v", found, err)
		}
	}
}

func TestFindTorrentHashesRequiresValidQBVersion(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/app/version" {
			t.Errorf("qB replied with an unrecognized version and was still queried: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer mock.Close()
	found, err := (Downloader{Type: "qbittorrent", Host: mock.URL, APIKey: "fixture"}).
		FindTorrentHashes(context.Background(), []string{presenceHashA})
	if found != nil || err == nil {
		t.Fatalf("invalid version returned %v, %v", found, err)
	}
}

func TestFindTorrentHashesCancelsAuthentication(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/auth/login" {
			t.Errorf("unexpected qB operation: %s", r.URL.Path)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer mock.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		found map[string]bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		found, err := (Downloader{Type: "qbittorrent", Host: mock.URL}).FindTorrentHashes(ctx, []string{presenceHashA})
		done <- result{found, err}
	}()
	select {
	case <-started:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("qB authentication request did not start")
	}
	select {
	case got := <-done:
		if got.found != nil || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("canceled lookup returned %v, %v", got.found, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("qB authentication ignored cancellation")
	}
}
