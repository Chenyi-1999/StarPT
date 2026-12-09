package automation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBatchIntervalSettingsCompatibility(t *testing.T) {
	settings, err := DecodeSettings(`{"batch_size":3}`)
	if err != nil || settings.BatchIntervalSeconds != 0 {
		t.Fatalf("older settings should be immediate: %+v, %v", settings, err)
	}
	updated, err := MergeSettings(settings, map[string]any{"batch_interval_seconds": 7})
	if err != nil || updated.BatchIntervalSeconds != 7 {
		t.Fatalf("could not save delay: %+v, %v", updated, err)
	}
	for _, value := range []any{-1, 1.5, "3", nil, int64(MaxBatchIntervalSeconds) + 1} {
		if _, err := MergeSettings(updated, map[string]any{"batch_interval_seconds": value}); err == nil {
			t.Errorf("invalid interval accepted: %#v", value)
		}
	}
	zero, err := MergeSettings(updated, map[string]any{"batch_interval_seconds": 0})
	if err != nil || zero.BatchIntervalSeconds != 0 {
		t.Fatalf("zero should remove the delay: %+v, %v", zero, err)
	}
}

func TestDefaultsDisabledAndShanghaiMonthlySchedule(t *testing.T) {
	s := Defaults()
	if s.Enabled || s.AutoPublish || s.ScheduleEnabled {
		t.Fatal("new module enabled")
	}
	now := time.Date(2026, 11, 1, 1, 59, 0, 0, time.FixedZone("Asia/Shanghai", 8*3600))
	s.Enabled = true
	s.ScheduleEnabled = true
	if Due(now, s) || !Due(now.Add(time.Minute), s) {
		t.Fatal("Shanghai month day 1 02:00 schedule wrong")
	}
	if Month(time.Date(2026, 10, 31, 16, 1, 0, 0, time.UTC)) != "2026-11" {
		t.Fatal("month used server timezone")
	}
}

// TestTargetSeedingSettingsRoundTrip 验证旧规则兼容以及目标选项可保存和清空。
func TestTargetSeedingSettingsRoundTrip(t *testing.T) {
	old, err := DecodeSettings(`{"save_path":"/source"}`)
	if err != nil || old.TargetTags != "" || old.TargetCategory != "" || old.TargetSavePath != "" {
		t.Fatalf("legacy rule acquired target overrides: %+v %v", old, err)
	}
	saved, err := MergeSettings(old, map[string]any{
		"target_tags": " 转种,电影 ", "target_category": " 做种 ", "target_save_path": " /seed/movies ",
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := DecodeSettings(string(data))
	if err != nil || loaded.TargetTags != "转种,电影" || loaded.TargetCategory != "做种" || loaded.TargetSavePath != "/seed/movies" {
		t.Fatalf("target overrides failed to round trip: %+v %v", loaded, err)
	}
	cleared, err := MergeSettings(loaded, map[string]any{
		"target_tags": "", "target_category": "  ", "target_save_path": "",
	})
	if err != nil || !reflect.DeepEqual(cleared, old) {
		t.Fatalf("clearing target overrides changed the original settings: %+v %v", cleared, err)
	}
}

func TestAutomationTargetSitesLegacyAndValidation(t *testing.T) {
	legacy, err := DecodeSettings(`{"target_site":"custom"}`)
	if err != nil || !reflect.DeepEqual(legacy.TargetIDs(), []string{"custom"}) {
		t.Fatalf("legacy target did not survive: %+v %v", legacy, err)
	}
	multi, err := MergeSettings(legacy, map[string]any{"target_sites": []string{"13city", "pt0ffcc"}})
	if err != nil || multi.TargetSite != "13city" || !reflect.DeepEqual(multi.TargetIDs(), []string{"13city", "pt0ffcc"}) {
		t.Fatalf("target order not preserved: %+v %v", multi, err)
	}
	legacyAgain, err := MergeSettings(multi, map[string]any{"target_site": "novahd"})
	if err != nil || !reflect.DeepEqual(legacyAgain.TargetIDs(), []string{"novahd"}) {
		t.Fatalf("legacy target update did not replace selection: %+v %v", legacyAgain, err)
	}
	for _, patch := range []map[string]any{
		{"target_sites": []string{}},
		{"target_sites": []string{"13city", "13CITY"}},
		{"target_sites": []string{"13city", "zmpt"}},
		{"target_sites": []string{"a", "b", "c", "d", "e", "f"}},
		{"duplicate_action": "delete"},
	} {
		if _, err := MergeSettings(multi, patch); err == nil {
			t.Fatalf("invalid target configuration accepted: %+v", patch)
		}
	}
}
func TestPolicyUnknownChecksCannotBecomeEligible(t *testing.T) {
	s := Defaults()
	base := Candidate{ID: "1", SourceCategory: "category.movie", Size: GiB, InfoHash: "0123456789012345678901234567890123456789", Torrent: []byte("metadata"), Seeders: 3, Allowed: true, Official: true}
	for _, c := range []Candidate{base, {ID: base.ID, SourceCategory: base.SourceCategory, Size: base.Size, InfoHash: base.InfoHash, Torrent: base.Torrent, Seeders: 3, RestrictionsKnown: true, Allowed: true, Official: true}} {
		if Evaluate(c, s).Eligible {
			t.Fatal("unknown permission/duplicate accepted")
		}
	}
	base.RestrictionsKnown = true
	base.DuplicateKnown = true
	if !Evaluate(base, s).Eligible {
		t.Fatal("affirmative eligible candidate rejected")
	}
	s.MinLeechers = 1
	base.Leechers = -1
	if Evaluate(base, s).Eligible {
		t.Fatal("unknown leecher count accepted")
	}
}

func TestPublishReceiptPolicyStillRequiresSourceEvidence(t *testing.T) {
	settings := Defaults()
	valid := Candidate{
		ID: "40", SourceCategory: "category.movie", Official: true, RestrictionsKnown: true, Allowed: true,
		Size: GiB, InfoHash: strings.Repeat("a", 40), Torrent: []byte("metadata"), Seeders: 3,
	}
	if !EvaluateForPublishReceipt(valid, settings).Eligible || Evaluate(valid, settings).Eligible {
		t.Fatal("only receipt-based publishing can proceed without a target search")
	}
	for _, removeEvidence := range []func(*Candidate){
		func(c *Candidate) { c.SourceCategory = "category.music" },
		func(c *Candidate) { c.SourceCategory = "" },
		func(c *Candidate) { c.RestrictionsKnown = false },
		func(c *Candidate) { c.Allowed = false },
		func(c *Candidate) { c.Torrent = nil },
		func(c *Candidate) { c.Size = 0 },
	} {
		candidate := valid
		removeEvidence(&candidate)
		if EvaluateForPublishReceipt(candidate, settings).Eligible {
			t.Fatalf("invalid source was allowed to reach upload: %+v", candidate)
		}
	}
}

func TestOfficialEpisodeDownloadedAndTargetAbsenceAreMandatory(t *testing.T) {
	settings := Defaults()
	settings.PreferOfficial, settings.TargetAbsentPriority = false, false
	base := Candidate{
		ID: "40", SourceCategory: "category.movie", Official: true, RestrictionsKnown: true, Allowed: true, DuplicateKnown: true,
		Size: GiB, InfoHash: strings.Repeat("a", 40), Torrent: []byte("metadata"), Seeders: 3,
	}
	if !Evaluate(base, settings).Eligible {
		t.Fatal("fully verified official release rejected")
	}
	for _, test := range []struct {
		name string
		set  func(*Candidate)
	}{
		{"未确认源站官种", func(c *Candidate) { c.Official = false }},
		{"源站禁止或限制转载", func(c *Candidate) { c.Allowed = false }},
		{"源站标记为分集", func(c *Candidate) { c.Episode = true }},
		{"源种子已下载或正在下载", func(c *Candidate) { c.PreviouslyDownloaded = true }},
		{"目标已有种子", func(c *Candidate) { c.Duplicate = true }},
		{"目标查重未知", func(c *Candidate) { c.DuplicateKnown = false }},
	} {
		candidate := base
		test.set(&candidate)
		checked := Evaluate(candidate, settings)
		if checked.Eligible || len(checked.Reasons) != 1 || checked.Reasons[0] != test.name {
			t.Fatalf("missing mandatory exclusion %q: %+v", test.name, checked)
		}
	}
}

func TestRankEligibleThenSizeThenPeers(t *testing.T) {
	rows := []Candidate{
		{ID: "larger", Eligible: true, Size: 2 * GiB, Seeders: 90},
		{ID: "small-rejected", Size: GiB / 2, Seeders: 90},
		{ID: "small", Eligible: true, Size: GiB, Seeders: 3},
		{ID: "small-popular", Eligible: true, Size: GiB, Seeders: 4},
	}
	Rank(rows, Defaults())
	for i, expected := range []string{"small-popular", "small", "larger", "small-rejected"} {
		if rows[i].ID != expected {
			t.Fatalf("rank at %d = %q, want %q", i, rows[i].ID, expected)
		}
	}
}

func TestLegacyPreferenceSettingsRemainAccepted(t *testing.T) {
	old, err := DecodeSettings(`{"prefer_official":false,"target_absent_priority":false}`)
	if err != nil || old.PreferOfficial || old.TargetAbsentPriority {
		t.Fatalf("legacy settings failed to decode: %+v, %v", old, err)
	}
	if _, err := MergeSettings(old, map[string]any{"prefer_official": true, "target_absent_priority": false}); err != nil {
		t.Fatalf("legacy settings patch failed to decode: %v", err)
	}
}
func TestSettingsValidateSizeBoundsAndBatchOptions(t *testing.T) {
	s := Defaults()
	for _, patch := range []map[string]any{
		{"password": "secret"}, {"monthly_limit": 0}, {"max_size_gib": 0.5}, {"reserve_space_gib": -1},
		{"schedule_time": "not a time"}, {"batch_size": 0}, {"batch_size": 101},
		{"duplicate_action": "unknown"}, {"duplicate_action": "move", "duplicate_directory": "relative"},
	} {
		if _, err := MergeSettings(s, patch); err == nil {
			t.Fatalf("invalid settings accepted %+v", patch)
		}
	}
	old, err := DecodeSettings(`{"max_size_gib":100,"monthly_budget_gib":1}`)
	if err != nil || old.BatchSize != 20 || old.DuplicateAction != "keep" {
		t.Fatalf("legacy byte cap blocked an otherwise valid setting: %+v, %v", old, err)
	}
	next, err := MergeSettings(s, map[string]any{
		"batch_size": 30, "duplicate_action": "move", "duplicate_directory": "/qb/duplicates",
		"monthly_budget_gib": 1,
	})
	if err != nil || next.BatchSize != 30 {
		t.Fatalf("valid batch options rejected: %v", err)
	}
	raw, err := json.Marshal(next)
	if err != nil || strings.Contains(string(raw), "monthly_budget_gib") {
		t.Fatalf("obsolete monthly size limit exposed by settings JSON: %s, %v", raw, err)
	}
}

// TestSourceDownloadSettingsRoundTrip 验证旧规则、自定义目录与分类选项的兼容。
func TestSourceDownloadSettingsRoundTrip(t *testing.T) {
	old, err := DecodeSettings(`{"enabled":true,"downloader_id":"qb","save_path":"/custom","target_category":"target"}`)
	if err != nil || old.SourceDownloadCategory != "" || old.SourceUseCategoryPath {
		t.Fatalf("legacy rule acquired source overrides: %+v %v", old, err)
	}
	saved, err := MergeSettings(old, map[string]any{
		"source_download_category": " MOVES ", "source_use_category_path": true,
	})
	if err != nil || saved.SourceDownloadCategory != "MOVES" || !saved.SourceUseCategoryPath || saved.SavePath != old.SavePath || saved.TargetCategory != old.TargetCategory {
		t.Fatalf("could not save source options independently: %+v %v", saved, err)
	}
	fallback, err := MergeSettings(saved, map[string]any{
		"source_download_category": "", "source_use_category_path": false, "save_path": "",
	})
	if err != nil || fallback.SavePath != "" || fallback.SourceDownloadCategory != "" || fallback.SourceUseCategoryPath {
		t.Fatalf("could not select default qB path: %+v %v", fallback, err)
	}
	for _, patch := range []map[string]any{
		{"source_use_category_path": true},
		{"source_download_category": "invalid\x00name"},
		{"save_path": "/nas\n/invalid"},
	} {
		if _, err := MergeSettings(fallback, patch); err == nil {
			t.Fatalf("invalid source options accepted: %+v", patch)
		}
	}
}
