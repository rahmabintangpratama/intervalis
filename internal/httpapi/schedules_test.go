package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSchedulePreviewReturnsBoundedNominalOccurrences(t *testing.T) {
	request := `{"kind":"cron","cron_expression":"0 9 * * 1-5","timezone":"UTC","starts_at":"2026-01-01T00:00:00Z","count":3}`
	response := httptest.NewRecorder()
	server := &Server{}
	server.previewSchedule(response, httptest.NewRequest("POST", "/api/v1/schedules/preview", strings.NewReader(request)))
	if response.Code != 200 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Items []struct {
			OccurrenceAt string `json:"occurrence_at"`
			Excluded     bool   `json:"excluded"`
		} `json:"items"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 3 {
		t.Fatalf("got %d occurrences, want 3", len(payload.Items))
	}
}

func TestSchedulePreviewRejectsExcessiveCountAndInterval(t *testing.T) {
	for _, input := range []string{
		`{"kind":"interval","interval_seconds":1,"timezone":"UTC","starts_at":"2026-01-01T00:00:00Z","count":21}`,
		`{"kind":"interval","interval_seconds":31536001,"timezone":"UTC","starts_at":"2026-01-01T00:00:00Z","count":5}`,
	} {
		response := httptest.NewRecorder()
		(&Server{}).previewSchedule(response, httptest.NewRequest("POST", "/api/v1/schedules/preview", strings.NewReader(input)))
		if response.Code != 422 {
			t.Errorf("status=%d body=%s for %s", response.Code, response.Body.String(), input)
		}
	}
}

func TestSchedulePreviewExposesCalendarExceptionsAndRejectsInvalidDates(t *testing.T) {
	request := `{"kind":"interval","interval_seconds":86400,"timezone":"America/Los_Angeles","starts_at":"2025-03-09T07:30:00Z","excluded_dates":["2025-03-08"],"count":2}`
	response := httptest.NewRecorder()
	(&Server{}).previewSchedule(response, httptest.NewRequest("POST", "/api/v1/schedules/preview", strings.NewReader(request)))
	if response.Code != 200 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Items []struct {
			OccurrenceAt time.Time `json:"occurrence_at"`
			Excluded     bool      `json:"excluded"`
			Reason       string    `json:"reason"`
		} `json:"items"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 2 || !payload.Items[0].Excluded || payload.Items[0].Reason != "calendar_exception" || payload.Items[1].Excluded {
		t.Fatalf("unexpected calendar preview: %+v", payload.Items)
	}
	for _, bad := range []string{`["2025-02-29"]`, `["2025-03-08","2025-03-08"]`} {
		response = httptest.NewRecorder()
		body := `{"kind":"interval","interval_seconds":60,"timezone":"UTC","starts_at":"2025-01-01T00:00:00Z","excluded_dates":` + bad + `}`
		(&Server{}).previewSchedule(response, httptest.NewRequest("POST", "/api/v1/schedules/preview", strings.NewReader(body)))
		if response.Code != 422 {
			t.Errorf("invalid dates %s returned status %d body %s", bad, response.Code, response.Body.String())
		}
	}
}
