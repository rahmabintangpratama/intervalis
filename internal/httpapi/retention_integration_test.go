package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRetentionPolicyRoutesAreAdministratorScopedPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "retention_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaCfg := rootCfg.Copy()
	schemaCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &store.Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var admin, viewer uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','viewer') RETURNING id`, uuid.NewString()+"@example.test").Scan(&viewer); err != nil {
		t.Fatal(err)
	}
	const adminSession, adminCSRF = "retention-admin-session", "retention-admin-csrf"
	const viewerSession, viewerCSRF = "retention-viewer-session", "retention-viewer-csrf"
	if err := st.CreateSession(ctx, admin, auth.HashToken(adminSession), auth.HashToken(adminCSRF), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, viewer, auth.HashToken(viewerSession), auth.HashToken(viewerCSRF), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}
	handler := srv.Handler()
	request := func(method, path, body, session, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		if method != http.MethodGet {
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
			req.Header.Set(csrfHeaderName, csrf)
			req.Header.Set("Origin", "https://intervalis.example")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if got := request(http.MethodGet, "/api/v1/system/retention", "", adminSession, adminCSRF); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"execution_history_days":90`) {
		t.Fatalf("admin policy GET status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(http.MethodGet, "/api/v1/system/retention", "", viewerSession, viewerCSRF); got.Code != http.StatusForbidden {
		t.Fatalf("viewer read retention policy: status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(http.MethodPut, "/api/v1/system/retention", `{"execution_history_days":14,"artifact_days":4}`, adminSession, adminCSRF); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"artifact_days":4`) {
		t.Fatalf("admin policy PUT status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(http.MethodPut, "/api/v1/system/retention", `{"execution_history_days":0,"artifact_days":4}`, adminSession, adminCSRF); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid retention policy status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(http.MethodPost, "/api/v1/system/retention/preview", `{}`, adminSession, adminCSRF); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"terminal_attempts":0`) {
		t.Fatalf("admin retention preview status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(http.MethodPost, "/api/v1/system/retention/preview", `{}`, viewerSession, viewerCSRF); got.Code != http.StatusForbidden {
		t.Fatalf("viewer requested retention preview: status=%d body=%s", got.Code, got.Body.String())
	}
}
