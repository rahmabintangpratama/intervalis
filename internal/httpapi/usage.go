package httpapi

import (
	"net/http"
	"time"
)

func RegisterUsageRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/system/usage", s.public(s.adminOnly(http.HandlerFunc(s.getUsageReport))))
}

func (s *Server) getUsageReport(w http.ResponseWriter, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "7d"
	}
	var duration time.Duration
	switch window {
	case "24h":
		duration = 24 * time.Hour
	case "7d":
		duration = 7 * 24 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	default:
		writeError(w, http.StatusBadRequest, "window must be one of 24h, 7d, or 30d")
		return
	}
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "usage reporting is unavailable")
		return
	}
	asOf := time.Now().UTC()
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	report, err := s.Store.GetUsageReport(ctx, asOf.Add(-duration), asOf, window)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not load usage report")
		return
	}
	writeJSON(w, http.StatusOK, report)
}
