package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
)

func TestSecretWriteWithoutCoreKeyFailsClosedWithoutEcho(t *testing.T) {
	const secretValue = "synthetic-secret-that-must-not-be-echoed"
	srv := &Server{Config: config.Config{}}
	request := httptest.NewRequest(http.MethodPut, "/api/v1/connections/"+uuid.NewString()+"/secrets/API_TOKEN", strings.NewReader(`{"value":"`+secretValue+`"}`))
	request.SetPathValue("id", uuid.NewString())
	request.SetPathValue("name", "API_TOKEN")
	request = request.WithContext(context.WithValue(request.Context(), authUserContextKey{}, store.AuthUser{ID: uuid.New(), Role: "operator"}))
	response := httptest.NewRecorder()
	srv.putConnectionSecret(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing Core secret key returned %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secretValue) {
		t.Fatal("secret plaintext was echoed in the failure response")
	}
}
