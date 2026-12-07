package web

import (
	"fmt"
	"testing"
	"time"
)

func TestLoginLimit(t *testing.T) {
	var limit loginLimiter
	now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	if wait := limit.reserve("first@example.test", now); wait != 0 {
		t.Fatalf("first request delayed by %v", wait)
	}
	if wait := limit.reserve("first@example.test", now.Add(time.Second)); wait != 59*time.Second {
		t.Fatalf("repeat request delay = %v", wait)
	}
	for n := 1; n < loginDailyLimit; n++ {
		if wait := limit.reserve(fmt.Sprintf("test-%d@example.test", n), now); wait != 0 {
			t.Fatalf("request %d delayed by %v", n+1, wait)
		}
	}
	if wait := limit.reserve("last@example.test", now); wait != 12*time.Hour {
		t.Fatalf("global quota delay = %v", wait)
	}
	if wait := limit.reserve("last@example.test", now.Add(12*time.Hour)); wait != 0 {
		t.Fatalf("request after midnight UTC delayed by %v", wait)
	}
}
