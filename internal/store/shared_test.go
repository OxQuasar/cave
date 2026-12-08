package store

import (
	"testing"
	"time"
)

// Shared-account caps reset at Monday 00:00 UTC.
func TestWeekStart(t *testing.T) {
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, now := range []time.Time{
		monday,
		time.Date(2026, 12, 9, 15, 4, 5, 0, time.UTC),
		time.Date(2026, 12, 13, 23, 59, 59, 0, time.UTC),                    // Sunday night
		time.Date(2026, 12, 7, 2, 0, 0, 0, time.FixedZone("UTC+3", 3*3600)), // Sunday 23:00 UTC
	} {
		want := monday
		if now.UTC().Before(monday) {
			want = monday.AddDate(0, 0, -7)
		}
		if got := weekStart(now); !got.Equal(want) {
			t.Errorf("weekStart(%s) = %s, want %s", now, got, want)
		}
	}
}
