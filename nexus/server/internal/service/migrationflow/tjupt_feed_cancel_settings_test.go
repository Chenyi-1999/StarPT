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
	input.ClearHNRToken = true
	input.CancelCleanupEnabled = func() *bool { value := true; return &value }()
	if err := feed.Save(ctx, input); err == nil {
		t.Fatal("cancel cleanup must require a saved H&R token")
	}
}
