package client

import (
	"testing"
	"time"
)

func TestNextChangedSince(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	newest := now.Add(-time.Minute)
	cases := []struct {
		name   string
		missed []time.Time
		want   time.Time
	}{
		{name: "everything written", want: newest},
		{name: "goes back to a missed match", missed: []time.Time{now.Add(-10 * time.Minute)}, want: now.Add(-10 * time.Minute)},
		{
			name:   "goes back to the oldest one",
			missed: []time.Time{now.Add(-5 * time.Minute), now.Add(-20 * time.Minute)},
			want:   now.Add(-20 * time.Minute),
		},
		{name: "gives up on an old one", missed: []time.Time{now.Add(-2 * time.Hour)}, want: newest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextChangedSince(newest, tc.missed, now); !got.Equal(tc.want) {
				t.Fatalf("nextChangedSince = %s, want %s", got, tc.want)
			}
		})
	}
}
