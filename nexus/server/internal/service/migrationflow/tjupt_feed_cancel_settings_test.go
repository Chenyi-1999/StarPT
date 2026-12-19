package migrationflow

import (
	"context"
	"encoding/json"
	"testing"
)

func TestTjuptFeedCancelCleanupSettingIsIndependentAndPersistent(t *testing.T) {
	ctx := context.Background()
	db, plugin, dir := newTjuptFeedTest(t)
	feed, err := NewTjuptFeed(db, plugin, dir)
	if err != nil {
		t.Fatal(err)
	}
	input := configureTjuptFeedTest(t, feed)
	confirmed := true
	input.CleanupFilesConfirmed = &confirmed
	input.CleanupEnabled = nil
	input.CancelCleanupEnabled = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	view, err := feed.View(ctx)
	if err != nil || !view.Settings.CancelCleanupEnabled || view.Settings.CleanupEnabled {
		t.Fatalf("cancel cleanup should persist independently: %+v, %v", view.Settings, err)
	}
	var legacy TjuptFeedInput
	if err := json.Unmarshal([]byte(`{"cleanup_enabled":false}`), &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.TjuptFeedSettings = input.TjuptFeedSettings
	if err := feed.Save(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	view, err = feed.View(ctx)
	if err != nil || !view.Settings.CancelCleanupEnabled || view.Settings.CleanupEnabled {
		t.Fatalf("legacy client changed cleanup switches: %+v %v", view.Settings, err)
	}
	if legacy.CancelCleanupEnabled != nil {
		t.Fatalf("omitted cancel cleanup setting must remain unset: %+v", legacy)
	}
}

func TestTjuptFeedCancelCleanupRequiresHNRToken(t *testing.T) {
	ctx := context.Background()
	db, plugin, dir := newTjuptFeedTest(t)
	feed, err := NewTjuptFeed(db, plugin, dir)
	if err != nil {
		t.Fatal(err)
	}
	input := configureTjuptFeedTest(t, feed)
	confirmed := true
	input.CleanupFilesConfirmed = &confirmed
	input.ClearHNRToken = true
	input.CancelCleanupEnabled = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err == nil {
		t.Fatal("cancel cleanup must require a saved H&R token")
	}
}

func TestTjuptFeedCleanupFilesRequiresExplicitConfirmation(t *testing.T) {
	ctx := context.Background()
	db, plugin, dir := newTjuptFeedTest(t)
	feed, err := NewTjuptFeed(db, plugin, dir)
	if err != nil {
		t.Fatal(err)
	}
	input := configureTjuptFeedTest(t, feed)
	input.CleanupEnabled = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err == nil {
		t.Fatal("enabling file cleanup without the explicit confirmation pointer must fail")
	}
	confirmed := true
	input.CleanupFilesConfirmed = &confirmed
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	view, err := feed.View(ctx)
	if err != nil || !view.Settings.CleanupFilesConfirmed {
		t.Fatalf("confirmation must be persisted: %+v, %v", view.Settings, err)
	}
}

func TestTjuptFeedCleanupConfirmationRequiredForSecondModeAndClearedWhenDisabled(t *testing.T) {
	ctx := context.Background()
	db, plugin, dir := newTjuptFeedTest(t)
	feed, err := NewTjuptFeed(db, plugin, dir)
	if err != nil {
		t.Fatal(err)
	}
	input := configureTjuptFeedTest(t, feed)
	confirmed := true
	input.CleanupFilesConfirmed = &confirmed
	input.CleanupEnabled = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.CleanupEnabled = func() *bool { value := false; return &value }()
	input.CancelCleanupEnabled = func() *bool { value := true; return &value }()
	input.CleanupFilesConfirmed = nil
	if err := feed.Save(ctx, input); err == nil {
		t.Fatal("enabling the second cleanup mode must require a fresh explicit confirmation")
	}
	confirmed = true
	input.CleanupFilesConfirmed = &confirmed
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.CancelCleanupEnabled = func() *bool { value := false; return &value }()
	input.CleanupFilesConfirmed = nil
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	view, err := feed.View(ctx)
	if err != nil || view.Settings.CleanupFilesConfirmed {
		t.Fatalf("confirmation must clear when both cleanup modes are off: %+v, %v", view.Settings, err)
	}
}

func TestTjuptFeedLegacyCleanupCanSaveWithoutAuthorizingFiles(t *testing.T) {
	ctx := context.Background()
	db, plugin, dir := newTjuptFeedTest(t)
	feed, err := NewTjuptFeed(db, plugin, dir)
	if err != nil {
		t.Fatal(err)
	}
	input := configureTjuptFeedTest(t, feed)
	input.CleanupEnabled = func() *bool { value := true; return &value }()
	input.CleanupFilesConfirmed = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	row, err := feed.repo.Control(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var settings TjuptFeedSettings
	if err := json.Unmarshal([]byte(row.Policy), &settings); err != nil {
		t.Fatal(err)
	}
	settings.CleanupFilesConfirmed = false
	policy, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	row.Policy = string(policy)
	if ok, err := feed.repo.Save(ctx, row, 1<<62); err != nil || !ok {
		t.Fatalf("seed legacy cleanup policy: saved=%v err=%v", ok, err)
	}
	legacyInput := configureTjuptFeedTest(t, feed)
	legacyInput.CleanupEnabled = func() *bool { value := true; return &value }()
	legacyInput.CleanupFilesConfirmed = nil
	if err := feed.Save(ctx, legacyInput); err != nil {
		t.Fatalf("unchanged legacy cleanup setting should remain editable: %v", err)
	}
	view, err := feed.View(ctx)
	if err != nil || view.Settings.CleanupFilesConfirmed {
		t.Fatalf("legacy clients must not implicitly authorize data deletion: %+v, %v", view.Settings, err)
	}
}
