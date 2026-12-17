package repository

import (
	"errors"
	"testing"
	"time"
)

// TestConfirmUnpublishedOnlyForUnresolvedAttempts 已确认、已补种、在用及回执发生变化时不得释放。
func TestConfirmUnpublishedOnlyForUnresolvedAttempts(t *testing.T) {
	now := time.Date(2026, 10, 20, 2, 0, 0, 0, time.UTC)
	for name, values := range map[string]map[string]any{
		"accepted":       {"publish_confirmed_at": now.UnixMilli()},
		"link":           {"result_url": "https://target.example/details.php?id=22"},
		"seeding":        {"target_hash": "proof"},
		"source only":    {"publish_attempted": false},
		"reconciling":    {"state": "reconciling"},
		"lease":          {"lease_until": now.Add(time.Minute).UnixMilli()},
		"queue accepted": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := automationTestRepo(t)
			item, queue := claimAutomationPublishQueue(t, r, now)
			if err := r.BeginPublish(queue.ID, now); err != nil {
				t.Fatal(err)
			}
			if err := r.PublishOutcome(queue.ID, "needs_review", "", "{}", now); err != nil {
				t.Fatal(err)
			}
			if values == nil {
				if err := r.db.Model(&queue).Update("status", PublishQueueStatusSuccess).Error; err != nil {
					t.Fatal(err)
				}
			} else if err := r.db.Model(&item).Updates(values).Error; err != nil {
				t.Fatal(err)
			}
			before, err := r.Quota(item.Month)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.ConfirmUnpublished(item.ID, now.UnixMilli(), now); !errors.Is(err, ErrAutomationFence) {
				t.Fatalf("unexpected release: %v", err)
			}
			if q, err := r.Quota(item.Month); err != nil || q != before {
				t.Fatalf("changed quota: %+v %v", q, err)
			}
		})
	}
}
