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
		{name: "no receipt", hash: duplicateTestHash, path: "/nas/data", tags: AutomationSourceTagUnstarted, addedOn: automationTestAddedOn},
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
		name                 string
		status               string
		startTags, wantTags  []string
		wantRemovals         []string
		shared, absent       bool
		markerPruned         bool
		wrongPath, wrongHash bool
		ackOnly              string
		addedOn, expected    int64
		denyOn               int
		keepGlobal, wantErr  bool
		wantWrites           []string
	}{
		{
			name: "legacy conversion preserves user tags", status: AutomationSourceTagCompleted,
			startTags:    []string{duplicateTestTag, automationLegacySourceDisplayTag, "个人", duplicateTestTag + "-other"},
			wantTags:     []string{"个人", duplicateTestTag + "-other", AutomationSourceTagCompleted},
			wantRemovals: []string{duplicateTestTag, automationLegacySourceDisplayTag},
			addedOn:      automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"addTags", "removeTags", "deleteTags"},
		},
		{
			name: "new task already has initial tag", status: AutomationSourceTagUnstarted,
			startTags: []string{AutomationSourceTagUnstarted, duplicateTestTag, "个人"},
			wantTags:  []string{AutomationSourceTagUnstarted, "个人"}, wantRemovals: []string{duplicateTestTag},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"removeTags", "deleteTags"},
		},
		{
			name: "start replaces recorded initial label without marker", status: AutomationSourceTagInProgress,
			startTags: []string{AutomationSourceTagUnstarted, "个人"}, wantTags: []string{"个人", AutomationSourceTagInProgress},
			wantRemovals: []string{AutomationSourceTagUnstarted}, markerPruned: true,
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"addTags", "removeTags"},
		},
		{
			name: "completion recovers from preexisting new and stale labels", status: AutomationSourceTagCompleted,
			startTags: []string{AutomationSourceTagInProgress, AutomationSourceTagUnstarted, AutomationSourceTagCompleted, "个人"},
			wantTags:  []string{AutomationSourceTagCompleted, "个人"}, wantRemovals: []string{AutomationSourceTagUnstarted, AutomationSourceTagInProgress},
			markerPruned: true, addedOn: automationTestAddedOn, expected: automationTestAddedOn, wantWrites: []string{"removeTags"},
		},
		{
			name: "already completed is idempotent", status: AutomationSourceTagCompleted,
			startTags: []string{"个人", AutomationSourceTagCompleted}, wantTags: []string{"个人", AutomationSourceTagCompleted},
			markerPruned: true, addedOn: automationTestAddedOn, expected: automationTestAddedOn,
		},
		{
			name: "qB source disappeared", status: AutomationSourceTagCompleted, absent: true,
			expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name:      "unowned source accepts empty label for unused marker pruning",
			startTags: []string{"个人"}, wantTags: []string{"个人"}, addedOn: automationTestAddedOn, wantWrites: []string{"deleteTags"},
		},
		{
			name: "zero receipt cannot modify task", status: AutomationSourceTagInProgress,
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag}, addedOn: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "same hash readded", status: AutomationSourceTagInProgress,
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag},
			addedOn: automationTestAddedOn + 1, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "matching hash at wrong path", status: AutomationSourceTagInProgress,
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag}, wrongPath: true,
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "qB returns wrong hash", status: AutomationSourceTagCompleted,
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag}, wrongHash: true,
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name:      "owned source requires desired label",
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "invalid desired label", status: "个人",
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true,
		},
		{
			name: "marker is also attached to unrelated torrent", status: AutomationSourceTagUnstarted,
			startTags: []string{AutomationSourceTagUnstarted, duplicateTestTag},
			wantTags:  []string{AutomationSourceTagUnstarted}, wantRemovals: []string{duplicateTestTag}, shared: true,
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, keepGlobal: true, wantErr: true, wantWrites: []string{"removeTags"},
		},
		{
			name: "revoked before receipt tag removal keeps it", status: AutomationSourceTagCompleted,
			startTags: []string{duplicateTestTag}, wantTags: []string{duplicateTestTag, AutomationSourceTagCompleted},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, denyOn: 2, keepGlobal: true, wantErr: true, wantWrites: []string{"addTags"},
		},
		{
			name: "unconfirmed new label preserves previous one", status: AutomationSourceTagCompleted,
			startTags: []string{duplicateTestTag, AutomationSourceTagInProgress}, wantTags: []string{duplicateTestTag, AutomationSourceTagInProgress},
			addedOn: automationTestAddedOn, expected: automationTestAddedOn, ackOnly: "addTags", keepGlobal: true, wantErr: true, wantWrites: []string{"addTags"},
		},
		{
			name: "unconfirmed cleanup remains retryable", status: AutomationSourceTagCompleted,
			startTags: []string{duplicateTestTag, AutomationSourceTagCompleted}, wantTags: []string{duplicateTestTag, AutomationSourceTagCompleted},
			wantRemovals: []string{duplicateTestTag}, addedOn: automationTestAddedOn, expected: automationTestAddedOn,
			ackOnly: "removeTags", keepGlobal: true, wantErr: true, wantWrites: []string{"removeTags"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			sourceTags := slices.Clone(tc.startTags)
			globalTags := []string{duplicateTestTag + "-other", "个人", automationLegacySourceDisplayTag, AutomationSourceTagUnstarted, AutomationSourceTagInProgress, AutomationSourceTagCompleted}
			if !tc.markerPruned {
				globalTags = append(globalTags, duplicateTestTag)
			}
			var writes []string
			server := duplicateTestQB(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				name := strings.TrimPrefix(r.URL.Path, "/api/v2/torrents/")
				switch name {
				case "info":
					source := automationDuplicateTorrent{Hash: duplicateTestHash, SavePath: "/nas/data", AddedOn: tc.addedOn, Tags: strings.Join(sourceTags, ",")}
					if tc.wrongPath {
						source.SavePath = "/nas/other"
					}
					if tc.wrongHash {
						source.Hash = duplicateTestOtherHash
					}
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
					requested := r.PostForm.Get("tags")
					if name == "addTags" {
						if requested != tc.status {
							t.Errorf("unexpected tag addition %v", r.PostForm)
						}
						if tc.ackOnly != name {
							sourceTags = append(sourceTags, requested)
						}
					} else {
						removals := strings.Split(requested, ",")
						if !slices.Equal(removals, tc.wantRemovals) {
							t.Errorf("unexpected tag removal %v", r.PostForm)
						}
						if tc.ackOnly != name {
							sourceTags = slices.DeleteFunc(sourceTags, func(tag string) bool { return slices.Contains(removals, tag) })
						}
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
			err := d.NormalizeAutomationSourceTags(duplicateTestHash, duplicateTestTask, "/nas/data", tc.expected, tc.status)
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.wantErr || !slices.Equal(writes, tc.wantWrites) || !slices.Equal(sourceTags, tc.wantTags) {
				t.Errorf("tag normalization = %v, writes = %v, tags = %v", err, writes, sourceTags)
			}
			if slices.Contains(globalTags, duplicateTestTag) != tc.keepGlobal || !slices.Contains(globalTags, duplicateTestTag+"-other") ||
				!slices.Contains(globalTags, "个人") || !slices.Contains(globalTags, automationLegacySourceDisplayTag) ||
				!slices.Contains(globalTags, AutomationSourceTagUnstarted) || !slices.Contains(globalTags, AutomationSourceTagInProgress) ||
				!slices.Contains(globalTags, AutomationSourceTagCompleted) {
				t.Errorf("wrong remaining global tags %v", globalTags)
			}
			if tc.denyOn != 0 && !errors.Is(err, guardDenied) {
				t.Errorf("expected revoked authorization, got %v", err)
			}
		})
	}
}
