package scheduler

import (
	"errors"
	"fmt"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

type Kind string

const (
	KindCron     Kind = "cron"
	KindInterval Kind = "interval"
	KindOnce     Kind = "once"
)

type MisfirePolicy string

const (
	MisfireCatchUp MisfirePolicy = "catch_up"
	MisfireSkip    MisfirePolicy = "skip"
)

type OverlapPolicy string

const (
	OverlapAllow  OverlapPolicy = "allow"
	OverlapForbid OverlapPolicy = "forbid"
)

type Spec struct {
	Kind           Kind
	CronExpression string
	Interval       time.Duration
	Timezone       string
	StartsAt       time.Time
	OnceAt         *time.Time
	MisfirePolicy  MisfirePolicy
	MisfireGrace   time.Duration
	CatchupLimit   int
	OverlapPolicy  OverlapPolicy
	MaxConcurrent  int
}

func Validate(spec Spec) error {
	loc, err := time.LoadLocation(spec.Timezone)
	if err != nil {
		return fmt.Errorf("invalid IANA timezone: %w", err)
	}
	_ = loc
	if spec.Kind != KindOnce && spec.StartsAt.IsZero() {
		return errors.New("starts_at is required")
	}
	if spec.CatchupLimit < 1 || spec.CatchupLimit > 100 {
		return errors.New("catchup_limit must be between 1 and 100")
	}
	if spec.MisfireGrace < 0 || spec.MisfireGrace > 24*time.Hour {
		return errors.New("misfire_grace must be between zero and 24 hours")
	}
	if spec.MisfirePolicy != MisfireCatchUp && spec.MisfirePolicy != MisfireSkip {
		return errors.New("misfire_policy must be catch_up or skip")
	}
	if spec.OverlapPolicy != OverlapAllow && spec.OverlapPolicy != OverlapForbid {
		return errors.New("overlap_policy must be allow or forbid")
	}
	if spec.MaxConcurrent < 1 || spec.MaxConcurrent > 100 {
		return errors.New("max_concurrent must be between 1 and 100")
	}
	switch spec.Kind {
	case KindCron:
		if spec.CronExpression == "" || spec.Interval != 0 || spec.OnceAt != nil {
			return errors.New("cron requires only cron_expression")
		}
		if _, err := newCron(spec.CronExpression); err != nil {
			return err
		}
	case KindInterval:
		if spec.Interval < time.Second || spec.Interval > 365*24*time.Hour || spec.CronExpression != "" || spec.OnceAt != nil {
			return errors.New("interval requires interval from 1 second to 365 days")
		}
	case KindOnce:
		if spec.OnceAt == nil || spec.CronExpression != "" || spec.Interval != 0 {
			return errors.New("once requires only once_at")
		}
	default:
		return fmt.Errorf("unsupported schedule kind %q", spec.Kind)
	}
	return nil
}

// FirstOccurrence returns the first scheduled instant strictly after StartsAt, except
// intervals which include StartsAt as their first instant when it has not passed.
func FirstOccurrence(spec Spec) (time.Time, error) {
	if err := Validate(spec); err != nil {
		return time.Time{}, err
	}
	loc, _ := time.LoadLocation(spec.Timezone)
	start := spec.StartsAt.In(loc)
	switch spec.Kind {
	case KindCron:
		c, _ := newCron(spec.CronExpression)
		next := c.Next(start)
		if next.IsZero() {
			return time.Time{}, errors.New("cron expression has no occurrence in the supported calendar range")
		}
		return next, nil
	case KindInterval:
		return start, nil
	case KindOnce:
		return spec.OnceAt.In(loc), nil
	default:
		panic("validated schedule kind")
	}
}

// NextOccurrence advances from a durable cursor; execution outcome is deliberately absent.
func NextOccurrence(spec Spec, previous time.Time) (time.Time, bool, error) {
	if err := Validate(spec); err != nil {
		return time.Time{}, false, err
	}
	loc, _ := time.LoadLocation(spec.Timezone)
	switch spec.Kind {
	case KindCron:
		c, _ := newCron(spec.CronExpression)
		next := c.Next(previous.In(loc))
		if next.IsZero() {
			return time.Time{}, false, nil
		}
		return next, true, nil
	case KindInterval:
		return previous.Add(spec.Interval), true, nil
	case KindOnce:
		return time.Time{}, false, nil
	default:
		panic("validated schedule kind")
	}
}

func newCron(expression string) (cron.Schedule, error) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(expression)
	if err != nil {
		return nil, fmt.Errorf("invalid five-field cron expression: %w", err)
	}
	return schedule, nil
}
