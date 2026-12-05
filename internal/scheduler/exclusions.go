package scheduler

import (
	"fmt"
	"sort"
	"time"
)

const MaxExcludedDates = 366

// NormalizeExcludedDates validates date-only exceptions and returns a stable
// ascending copy suitable for persistence and revision snapshots.
func NormalizeExcludedDates(values []string) ([]string, error) {
	if len(values) > MaxExcludedDates {
		return nil, fmt.Errorf("excluded_dates cannot contain more than %d dates", MaxExcludedDates)
	}
	normalized := append([]string(nil), values...)
	seen := make(map[string]struct{}, len(normalized))
	for _, value := range normalized {
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil || parsed.Format("2006-01-02") != value {
			return nil, fmt.Errorf("excluded date %q must be a valid YYYY-MM-DD date", value)
		}
		if _, exists := seen[value]; exists {
			return nil, fmt.Errorf("excluded_dates contains duplicate date %q", value)
		}
		seen[value] = struct{}{}
	}
	sort.Strings(normalized)
	if normalized == nil {
		normalized = []string{}
	}
	return normalized, nil
}

// IsExcludedDate checks the nominal occurrence's local calendar date in the
// schedule timezone. It does not change the nominal instant or cursor.
func IsExcludedDate(occurrence time.Time, timezone string, excludedDates []string) (bool, error) {
	if len(excludedDates) == 0 {
		return false, nil
	}
	if _, err := NormalizeExcludedDates(excludedDates); err != nil {
		return false, err
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return false, fmt.Errorf("invalid IANA timezone: %w", err)
	}
	localDate := occurrence.In(location).Format("2006-01-02")
	for _, excluded := range excludedDates {
		if excluded == localDate {
			return true, nil
		}
	}
	return false, nil
}

type OccurrencePreview struct {
	OccurrenceAt time.Time `json:"occurrence_at"`
	Excluded     bool      `json:"excluded"`
	Reason       string    `json:"reason,omitempty"`
}

// PreviewOccurrencesWithExclusions returns nominal instants with the local
// calendar exclusion result, without predicting overlap or capacity outcomes.
func PreviewOccurrencesWithExclusions(spec Spec, count int) ([]OccurrencePreview, error) {
	excludedDates, err := NormalizeExcludedDates(spec.ExcludedDates)
	if err != nil {
		return nil, err
	}
	times, err := PreviewOccurrences(spec, count)
	if err != nil {
		return nil, err
	}
	items := make([]OccurrencePreview, 0, len(times))
	for _, nominal := range times {
		excluded, err := IsExcludedDate(nominal, spec.Timezone, excludedDates)
		if err != nil {
			return nil, err
		}
		item := OccurrencePreview{OccurrenceAt: nominal, Excluded: excluded}
		if excluded {
			item.Reason = "calendar_exception"
		}
		items = append(items, item)
	}
	return items, nil
}
