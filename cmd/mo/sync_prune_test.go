package main

import (
	"testing"
	"time"
)

// mo sync prune --older-than: days ("30d"), a Go duration, or 0.
func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30d": 30 * 24 * time.Hour,
		"0d":  0,
		"72h": 72 * time.Hour,
		"0":   0,
	} {
		got, err := parseAge(in)
		if err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "x", "-3d", "3 days", "-1h"} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("parseAge(%q): want an error", bad)
		}
	}
}
