package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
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
		Items []string `json:"items"`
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
