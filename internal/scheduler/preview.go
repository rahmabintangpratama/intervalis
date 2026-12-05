package scheduler

import (
	"errors"
	"time"
)

// PreviewOccurrences returns nominal scheduled instants, not a prediction of
// execution: misfire, overlap, and runner capacity can prevent an occurrence.
func PreviewOccurrences(spec Spec, count int) ([]time.Time, error) {
	if count < 1 || count > 20 {
		return nil, errors.New("count must be between 1 and 20")
	}
	first, err := FirstOccurrence(spec)
	if err != nil {
		return nil, err
	}
	items := make([]time.Time, 0, count)
	items = append(items, first)
	for len(items) < count {
		next, ok, err := NextOccurrence(spec, items[len(items)-1])
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		items = append(items, next)
	}
	return items, nil
}
