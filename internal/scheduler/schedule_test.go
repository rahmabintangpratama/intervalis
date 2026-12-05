package scheduler

import (
	"testing"
	"time"
)

func baseSpec() Spec {
	return Spec{Kind: KindCron, CronExpression: "30 2 * * *", Timezone: "America/New_York", StartsAt: time.Date(2025, 3, 8, 0, 0, 0, 0, time.UTC), MisfirePolicy: MisfireCatchUp, CatchupLimit: 3, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
}

func TestCronSkipsNonexistentDSTWallTime(t *testing.T) {
	spec := baseSpec()
	got, err := FirstOccurrence(spec)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2025, 3, 8, 2, 30, 0, 0, mustLocation(t, "America/New_York"))
	if !got.Equal(want) {
		t.Fatalf("first occurrence = %s, want %s", got, want)
	}
	next, ok, err := NextOccurrence(spec, got)
	if err != nil || !ok {
		t.Fatalf("next occurrence: %v %v", next, err)
	}
	want = time.Date(2025, 3, 10, 2, 30, 0, 0, mustLocation(t, "America/New_York"))
	if !next.Equal(want) {
		t.Fatalf("DST gap occurrence = %s, want %s", next, want)
	}
}

func TestCronFallFoldUsesOneOccurrencePerInstant(t *testing.T) {
	spec := baseSpec()
	spec.CronExpression = "30 1 * * *"
	spec.StartsAt = time.Date(2025, 11, 2, 0, 0, 0, 0, mustLocation(t, "America/New_York"))
	first, err := FirstOccurrence(spec)
	if err != nil {
		t.Fatal(err)
	}
	loc := mustLocation(t, "America/New_York")
	if first.Hour() != 1 || first.Minute() != 30 {
		t.Fatalf("first fold occurrence = %s", first)
	}
	second, ok, err := NextOccurrence(spec, first)
	if err != nil || !ok {
		t.Fatalf("next: %v %v", second, err)
	}
	_, secondOffset := second.In(loc).Zone()
	if !second.After(first) || second.In(loc).Day() != 2 || second.In(loc).Hour() != 1 || secondOffset != -5*60*60 {
		t.Fatalf("fold behavior should materialize both distinct 01:30 instants; got %s then %s", first, second)
	}
	third, ok, err := NextOccurrence(spec, second)
	if err != nil || !ok || third.In(loc).Day() != 3 || third.In(loc).Hour() != 1 {
		t.Fatalf("after both fold instants expected next day 01:30, got %s (%v)", third, err)
	}
}

func TestIntervalCursorAndOneTime(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spec := Spec{Kind: KindInterval, Interval: 15 * time.Minute, Timezone: "UTC", StartsAt: start, MisfirePolicy: MisfireCatchUp, CatchupLimit: 2, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	first, err := FirstOccurrence(spec)
	if err != nil || !first.Equal(start) {
		t.Fatalf("first interval = %s, %v", first, err)
	}
	next, ok, err := NextOccurrence(spec, first)
	if err != nil || !ok || !next.Equal(start.Add(15*time.Minute)) {
		t.Fatalf("next interval = %s, %v, %v", next, ok, err)
	}
	once := start.Add(time.Hour)
	spec = Spec{Kind: KindOnce, Timezone: "UTC", StartsAt: start, OnceAt: &once, MisfirePolicy: MisfireCatchUp, CatchupLimit: 1, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	first, err = FirstOccurrence(spec)
	if err != nil || !first.Equal(once) {
		t.Fatalf("once = %s, %v", first, err)
	}
	if _, ok, err = NextOccurrence(spec, first); err != nil || ok {
		t.Fatalf("one-time schedule should be exhausted: ok=%v err=%v", ok, err)
	}
}

func TestDataIntervalBoundaries(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spec := Spec{Kind: KindInterval, Interval: 15 * time.Minute, Timezone: "UTC", StartsAt: start, MisfirePolicy: MisfireCatchUp, CatchupLimit: 2, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	gotStart, gotEnd, err := DataInterval(spec, start)
	if err != nil || !gotStart.Equal(start.Add(-15*time.Minute)) || !gotEnd.Equal(start) {
		t.Fatalf("first fixed interval = [%s,%s), %v", gotStart, gotEnd, err)
	}

	loc := mustLocation(t, "America/New_York")
	cronSpec := Spec{Kind: KindCron, CronExpression: "0 9 * * *", Timezone: loc.String(), StartsAt: time.Date(2026, 3, 7, 0, 0, 0, 0, loc), MisfirePolicy: MisfireCatchUp, CatchupLimit: 2, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	first, err := FirstOccurrence(cronSpec)
	if err != nil {
		t.Fatal(err)
	}
	gotStart, gotEnd, err = DataInterval(cronSpec, first)
	if err != nil || !gotStart.Equal(cronSpec.StartsAt) || !gotEnd.Equal(first) {
		t.Fatalf("first cron interval = [%s,%s), %v", gotStart, gotEnd, err)
	}
	second, ok, err := NextOccurrence(cronSpec, first)
	if err != nil || !ok {
		t.Fatalf("next cron occurrence: %s %v %v", second, ok, err)
	}
	gotStart, gotEnd, err = DataInterval(cronSpec, second)
	if err != nil || !gotStart.Equal(first.UTC()) || !gotEnd.Equal(second.UTC()) || second.Sub(first) != 23*time.Hour {
		t.Fatalf("DST cron interval = [%s,%s), occurrence gap %s, error %v", gotStart, gotEnd, second.Sub(first), err)
	}

	once := start.Add(time.Hour)
	oneSpec := Spec{Kind: KindOnce, Timezone: "UTC", OnceAt: &once, MisfirePolicy: MisfireCatchUp, CatchupLimit: 1, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	gotStart, gotEnd, err = DataInterval(oneSpec, once)
	if err != nil || !gotStart.Equal(once) || !gotEnd.Equal(once) {
		t.Fatalf("one-time interval = [%s,%s), %v", gotStart, gotEnd, err)
	}
}

func TestCronDataIntervalBeyondUnixNanoRange(t *testing.T) {
	start := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	spec := Spec{Kind: KindCron, CronExpression: "0 0 * * *", Timezone: "UTC", StartsAt: start, MisfirePolicy: MisfireCatchUp, CatchupLimit: 2, OverlapPolicy: OverlapForbid, MaxConcurrent: 1}
	first, err := FirstOccurrence(spec)
	if err != nil {
		t.Fatal(err)
	}
	second, ok, err := NextOccurrence(spec, first)
	if err != nil || !ok {
		t.Fatalf("next cron occurrence: %s %v %v", second, ok, err)
	}
	intervalStart, intervalEnd, err := DataInterval(spec, second)
	if err != nil || !intervalStart.Equal(first.UTC()) || !intervalEnd.Equal(second.UTC()) {
		t.Fatalf("year 2500 interval = [%s,%s), error %v", intervalStart, intervalEnd, err)
	}
}

func TestPreviewOccurrencesIsBoundedAndReturnsNominalInstants(t *testing.T) {
	spec := baseSpec()
	got, err := PreviewOccurrences(spec, 3)
	if err != nil || len(got) != 3 {
		t.Fatalf("preview = %v, %v", got, err)
	}
	if !got[0].Before(got[1]) || !got[1].Before(got[2]) {
		t.Fatalf("preview instants are not increasing: %v", got)
	}
	if _, err := PreviewOccurrences(spec, 21); err == nil {
		t.Fatal("preview accepted more than 20 occurrences")
	}
	if _, err := PreviewOccurrences(spec, 0); err == nil {
		t.Fatal("preview accepted a zero count")
	}
}

func TestValidationRejectsBadTimezoneAndCron(t *testing.T) {
	spec := baseSpec()
	spec.Timezone = "Mars/Olympus"
	if err := Validate(spec); err == nil {
		t.Fatal("invalid timezone was accepted")
	}
	spec = baseSpec()
	spec.CronExpression = "not cron"
	if err := Validate(spec); err == nil {
		t.Fatal("invalid cron was accepted")
	}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}
