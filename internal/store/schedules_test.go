package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestScheduleInputRejectsInvalidIntervalWithoutDatabase(t *testing.T) {
	cases := []struct {
		name  string
		kind  string
		value int
	}{
		{name: "zero interval", kind: "interval", value: 0},
		{name: "interval too long", kind: "interval", value: 365*24*60*60 + 1},
		{name: "interval overflow", kind: "interval", value: 1 << 62},
		{name: "cron interval overflow", kind: "cron", value: 1 << 62},
		{name: "one-time interval overflow", kind: "once", value: 1 << 62},
	}
	for _, testCase := range cases {
		input := ScheduleInput{
			Name: "interval validation", Kind: testCase.kind, IntervalSeconds: testCase.value,
			Timezone: "UTC", StartsAt: time.Now().UTC().Add(time.Hour),
		}
		if testCase.kind == "cron" {
			input.CronExpression = "0 * * * *"
		}
		if testCase.kind == "once" {
			onceAt := input.StartsAt
			input.OnceAt = &onceAt
		}
		store := &Store{}
		if _, err := store.CreateSchedule(context.Background(), input); !errors.Is(err, ErrInvalidSchedule) || !strings.Contains(err.Error(), "interval_seconds") {
			t.Errorf("CreateSchedule %s returned %v, want ErrInvalidSchedule", testCase.name, err)
		}
		if _, err := store.UpdateSchedule(context.Background(), uuid.Nil, uuid.Nil, input); !errors.Is(err, ErrInvalidSchedule) || !strings.Contains(err.Error(), "interval_seconds") {
			t.Errorf("UpdateSchedule %s returned %v, want ErrInvalidSchedule", testCase.name, err)
		}
	}
}
