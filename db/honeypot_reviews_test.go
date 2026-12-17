package db

import "testing"

func TestHoneypotReviewStatusValidation(t *testing.T) {
	for _, ok := range []string{"suspected", "reviewing", "confirmed_decoy", "dismissed"} {
		if !validHoneypotReviewStatusValue(ok) {
			t.Fatalf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "confirmed", "auto_stop", "running"} {
		if validHoneypotReviewStatusValue(bad) {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}
