package store

import (
	"testing"
	"time"

	"github.com/intervalis/intervalis/internal/scheduler"
)

func TestFirstBackfillCronPreservesWallClockAcrossDST(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	spec := scheduler.Spec{Kind: scheduler.KindCron, CronExpression: "0 9 * * *", Timezone: "America/New_York", StartsAt: time.Date(2026, 3, 1, 0, 0, 0, 0, location), MisfirePolicy: scheduler.MisfireCatchUp, CatchupLimit: 3, OverlapPolicy: scheduler.OverlapForbid, MaxConcurrent: 1}
	from := time.Date(2026, 3, 7, 0, 0, 0, 0, location)
	first, exists, err := firstBackfillOccurrence(spec, from)
	if err != nil || !exists {
		t.Fatalf("first occurrence: %s %t %v", first, exists, err)
	}
	if local := first.In(location); local.Day() != 7 || local.Hour() != 9 {
		t.Fatalf("backfill changed cron wall time: %s", local)
	}
	next, exists, err := scheduler.NextOccurrence(spec, first)
	if err != nil || !exists {
		t.Fatalf("next occurrence: %s %t %v", next, exists, err)
	}
	if gap := next.Sub(first); gap != 23*time.Hour {
		t.Fatalf("spring DST interval = %s, want 23h", gap)
	}
}

func TestFirstBackfillIntervalIsInclusiveAndAligned(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spec := scheduler.Spec{Kind: scheduler.KindInterval, Interval: time.Hour, Timezone: "UTC", StartsAt: start, MisfirePolicy: scheduler.MisfireCatchUp, CatchupLimit: 3, OverlapPolicy: scheduler.OverlapForbid, MaxConcurrent: 1}
	for _, test := range []struct{ from, want time.Time }{
		{start, start},
		{start.Add(90 * time.Minute), start.Add(2 * time.Hour)},
		{start.Add(2 * time.Hour), start.Add(2 * time.Hour)},
	} {
		got, exists, err := firstBackfillOccurrence(spec, test.from)
		if err != nil || !exists || !got.Equal(test.want) {
			t.Fatalf("firstBackfillOccurrence(%s) = %s,%t,%v; want %s", test.from, got, exists, err, test.want)
		}
	}
}
