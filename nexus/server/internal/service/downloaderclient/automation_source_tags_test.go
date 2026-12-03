package downloaderclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

const automationTestAddedOn int64 = 1700000000

func TestReadAutomationSourceReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, hash, path, tags string
		addedOn, want          int64
		missing, wantErr       bool
	}{
		{name: "exact marker", hash: duplicateTestHash, path: "/nas/data/", tags: "个人, " + duplicateTestTag, addedOn: automationTestAddedOn, want: automationTestAddedOn},
		{name: "source absent", missing: true},
		{name: "no receipt", hash: duplicateTestHash, path: "/nas/data", tags: automationSourceDisplayTag, addedOn: automationTestAddedOn},
		{name: "similar marker is not a receipt", hash: duplicateTestHash, path: "/nas/data", tags: duplicateTestTag + "-other", addedOn: automationTestAddedOn},
		{name: "marker on wrong directory", hash: duplicateTestHash, path: "/nas/other", tags: duplicateTestTag, addedOn: automationTestAddedOn, wantErr: true},
		{name: "marker has no timestamp", hash: duplicateTestHash, path: "/nas/data", tags: duplicateTestTag, wantErr: true},
		{name: "wrong hash from qB", hash: duplicateTestOtherHash, path: "/nas/data", tags: duplicateTestTag, addedOn: automationTestAddedOn, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/torrents/info" || r.URL.Query().Get("hashes") != duplicateTestHash {
					t.Errorf("unexpected receipt request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if tc.missing {
					fmt.Fprint(w, "[]")
					return
				}
				duplicateTestRespond(w, automationDuplicateTorrent{Hash: tc.hash, SavePath: tc.path, AddedOn: tc.addedOn, Tags: tc.tags})
			})
			got, err := duplicateTestDownloader(server.URL).ReadAutomationSourceReceipt(strings.ToUpper(duplicateTestHash), duplicateTestTask, "/nas/data")
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("addedOn = %d, err = %v, want %d, want err %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestNormalizeAutomationSourceTags(t *testing.T) {
	guardDenied := errors.New("authorization revoked")
	for _, tc := range []struct {
		name                string
		startTags, wantTags []string
		shared, absent      bool
		addedOn, expected   int64
		denyOn              int
		keepGlobal, wantErr bool
		wantWrites          []string
	}{
		{
			name: "legacy conversion preserves user tags", startTags: []string{duplicateTestTag, "个人", duplicateTestTag + "-other"},
			wantTags: []string{"个人", duplicateTestTag + "-other", automationSourceDisplayTag},
			addedOn:  automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"addTags", "removeTags", "deleteTags"},
		},
		{
			name: "new task already has common tag", startTags: []string{automationSourceDisplayTag, duplicateTestTag, "个人"},
			wantTags: []string{automationSourceDisplayTag, "个人"},
			addedOn:  automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"removeTags", "deleteTags"},
		},
		{
			name: "qB source disappeared", absent: true, expected: automationTestAddedOn, wantWrites: []string{"deleteTags"},
		},
		{
			name: "unowned source only permits pruning unused global marker", startTags: []string{"个人"}, wantTags: []string{"个人"},
			addedOn: automationTestAddedOn, wantWrites: []string{"deleteTags"},
		},
		{
			name: "zero receipt cannot modify task", startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag},
			addedOn: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "same hash readded", startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag},
			addedOn: automationTestAddedOn + 1, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "marker is also attached to unrelated torrent", startTags: []string{automationSourceDisplayTag, duplicateTestTag},
			wantTags: []string{automationSourceDisplayTag}, shared: true,
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true, wantWrites: []string{"removeTags"},
		},
		{
			name: "revoked before receipt tag removal keeps it", startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag, automationSourceDisplayTag},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, denyOn: 2, keepGlobal: true, wantErr: true, wantWrites: []string{"addTags"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			sourceTags := slices.Clone(tc.startTags)
			globalTags := []string{duplicateTestTag, duplicateTestTag + "-other", "个人"}
			var writes []string
			server := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				name := strings.TrimPrefix(r.URL.Path, "/api/v2/torrents/")
				switch name {
				case "info":
					source := automationDuplicateTorrent{Hash: duplicateTestHash, SavePath: "/nas/data", AddedOn: tc.addedOn, Tags: strings.Join(sourceTags, ",")}
					switch {
					case r.URL.Query().Get("hashes") == duplicateTestHash && !tc.absent:
						duplicateTestRespond(w, source)
					case r.URL.Query().Get("hashes") == duplicateTestHash:
						fmt.Fprint(w, "[]")
					case r.URL.Query().Get("tag") == duplicateTestTag && !tc.absent && slices.Contains(sourceTags, duplicateTestTag):
						duplicateTestRespond(w, source)
					case r.URL.Query().Get("tag") == duplicateTestTag && tc.shared:
						duplicateTestRespond(w, automationDuplicateTorrent{Hash: duplicateTestOtherHash, Tags: duplicateTestTag})
					case r.URL.Query().Get("tag") == duplicateTestTag:
						fmt.Fprint(w, "[]")
					default:
						t.Errorf("unexpected scope %q", r.URL.RawQuery)
						w.WriteHeader(http.StatusNotFound)
					}
				case "tags":
					_ = json.NewEncoder(w).Encode(globalTags)
				case "addTags", "removeTags", "deleteTags":
					writes = append(writes, name)
					if r.Method != http.MethodPost || r.ParseForm() != nil {
						t.Errorf("unexpected write %s %s", r.Method, r.URL)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if name == "deleteTags" {
						if r.PostForm.Get("tags") != duplicateTestTag || r.PostForm.Has("hashes") || tc.shared || slices.Contains(sourceTags, duplicateTestTag) {
							t.Errorf("unexpected global deletion %v", r.PostForm)
						}
						globalTags = slices.DeleteFunc(globalTags, func(tag string) bool { return tag == duplicateTestTag })
						return
					}
					if r.PostForm.Get("hashes") != duplicateTestHash {
						t.Errorf("unexpected task hash %v", r.PostForm)
					}
					if name == "addTags" {
						if r.PostForm.Get("tags") != automationSourceDisplayTag {
							t.Errorf("unexpected tag addition %v", r.PostForm)
						}
						sourceTags = append(sourceTags, automationSourceDisplayTag)
					} else {
						if r.PostForm.Get("tags") != duplicateTestTag {
							t.Errorf("unexpected tag removal %v", r.PostForm)
						}
						sourceTags = slices.DeleteFunc(sourceTags, func(tag string) bool { return tag == duplicateTestTag })
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			var calls int
			guard := func() error {
				calls++
				if calls == tc.denyOn {
					return guardDenied
				}
				return nil
			}
			d := duplicateTestDownloader(server.URL).WithEffectGuard(guard)
			err := d.NormalizeAutomationSourceTags(duplicateTestHash, duplicateTestTask, "/nas/data", tc.expected)
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.wantErr || !slices.Equal(writes, tc.wantWrites) || !slices.Equal(sourceTags, tc.wantTags) {
				t.Errorf("tag normalization = %v, writes = %v, tags = %v", err, writes, sourceTags)
			}
			if slices.Contains(globalTags, duplicateTestTag) != tc.keepGlobal || !slices.Contains(globalTags, duplicateTestTag+"-other") ||
				!slices.Contains(globalTags, "个人") {
				t.Errorf("wrong remaining global tags %v", globalTags)
			}
			if tc.denyOn != 0 && !errors.Is(err, guardDenied) {
				t.Errorf("expected revoked authorization, got %v", err)
			}
		})
	}
}
