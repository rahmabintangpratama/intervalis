package httpapi

import (
	"context"
	"encoding/json"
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

func TestAdminBootstrapSessionCSRFAndRevocationPostgres(t *testing.T) {
	databaseURL := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "auth_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaConfig := rootConfig.Copy()
	schemaConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &store.Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var defaultWorkspaceID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&defaultWorkspaceID); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: st, Config: config.Config{
		AllowedOrigins:      []string{"https://intervalis.example"},
		SessionCookieSecure: true,
		SetupToken:          "one-time-install-secret",
		AllowedImages:       []string{"python@sha256:" + strings.Repeat("a", 64)},
	}}
	handler := srv.Handler()
	origin := "https://intervalis.example"
	request := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if strings.HasPrefix(path, "/api/v1/runs") || strings.HasPrefix(path, "/api/v1/scripts") || strings.HasPrefix(path, "/api/v1/workflows") || strings.HasPrefix(path, "/api/v1/workflow-") || strings.HasPrefix(path, "/api/v1/schedules") || strings.HasPrefix(path, "/api/v1/workspace/") {
			req.Header.Set("X-Intervalis-Workspace-ID", defaultWorkspaceID.String())
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet {
			req.Header.Set("Origin", origin)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
			if cookie.Name == csrfCookieName && method != http.MethodGet {
				req.Header.Set(csrfHeaderName, cookie.Value)
			}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	status := request(http.MethodGet, "/api/v1/auth/status", "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"setup_required":true`) {
		t.Fatalf("unexpected initial auth status: %d %s", status.Code, status.Body.String())
	}
	wrongSetupToken := request(http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.com","password":"correct horse battery staple","setup_token":"incorrect"}`)
	if wrongSetupToken.Code != http.StatusForbidden {
		t.Fatalf("incorrect setup token returned %d, expected 403", wrongSetupToken.Code)
	}
	setup := request(http.MethodPost, "/api/v1/auth/setup", `{"email":"Admin@Example.com","password":"correct horse battery staple","setup_token":"one-time-install-secret"}`)
	if setup.Code != http.StatusCreated {
		t.Fatalf("admin setup failed: %d %s", setup.Code, setup.Body.String())
	}
	if strings.Contains(setup.Body.String(), "one-time-install-secret") || setup.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("setup response exposed its bootstrap credential or was cacheable")
	}
	var userPayload struct {
		User store.AuthUser `json:"user"`
	}
	if err := json.Unmarshal(setup.Body.Bytes(), &userPayload); err != nil || userPayload.User.Role != "admin" || userPayload.User.Email != "admin@example.com" {
		t.Fatalf("unexpected administrator response: %#v, err=%v", userPayload, err)
	}
	cookies := setup.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("setup set %d cookies, expected session and CSRF", len(cookies))
	}
	var session, csrf *http.Cookie
	for _, cookie := range cookies {
		switch cookie.Name {
		case sessionCookieName:
			session = cookie
		case csrfCookieName:
			csrf = cookie
		}
		if !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
			t.Errorf("cookie %s lacks required security attributes: %#v", cookie.Name, cookie)
		}
	}
	if session == nil || !session.HttpOnly || csrf == nil || csrf.HttpOnly {
		t.Fatal("session must be HttpOnly and CSRF cookie must be readable by same-origin UI")
	}
	if delta := time.Until(session.Expires); delta < 11*time.Hour || delta > 12*time.Hour {
		t.Fatalf("session lifetime is outside expected 12-hour window: %s", delta)
	}
	secondSetup := request(http.MethodPost, "/api/v1/auth/setup", `{"email":"other@example.com","password":"another valid password"}`)
	if secondSetup.Code != http.StatusConflict {
		t.Fatalf("second admin setup returned %d, expected 409", secondSetup.Code)
	}
	me := request(http.MethodGet, "/api/v1/auth/me", "", session)
	if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"role":"admin"`) {
		t.Fatalf("authenticated profile failed: %d %s", me.Code, me.Body.String())
	}
	resourcePolicy := request(http.MethodGet, "/api/v1/system/resource-policy", "", session)
	if resourcePolicy.Code != http.StatusOK || !strings.Contains(resourcePolicy.Body.String(), `"editable":false`) {
		t.Fatalf("administrator resource policy read failed: %d %s", resourcePolicy.Code, resourcePolicy.Body.String())
	}
	createdWorkspace := request(http.MethodPost, "/api/v1/workspaces", `{"name":"Restricted workspace"}`, session, csrf)
	if createdWorkspace.Code != http.StatusCreated {
		t.Fatalf("administrator could not create a workspace: %d %s", createdWorkspace.Code, createdWorkspace.Body.String())
	}
	var workspacePayload struct {
		Workspace store.Workspace `json:"workspace"`
	}
	if err := json.Unmarshal(createdWorkspace.Body.Bytes(), &workspacePayload); err != nil {
		t.Fatal(err)
	}
	renamedWorkspace := request(http.MethodPut, "/api/v1/workspaces/"+workspacePayload.Workspace.ID.String(), `{"name":"Renamed workspace"}`, session, csrf)
	if renamedWorkspace.Code != http.StatusOK || !strings.Contains(renamedWorkspace.Body.String(), `"name":"Renamed workspace"`) {
		t.Fatalf("workspace owner could not rename its workspace: %d %s", renamedWorkspace.Code, renamedWorkspace.Body.String())
	}
	createdUser := request(http.MethodPost, "/api/v1/users", `{"email":"viewer@example.com","password":"a secure initial password","role":"viewer"}`, session, csrf)
	if createdUser.Code != http.StatusCreated || strings.Contains(createdUser.Body.String(), "a secure initial password") {
		t.Fatalf("administrator could not create a safe viewer account: %d %s", createdUser.Code, createdUser.Body.String())
	}
	var viewerPayload struct {
		User store.ManagedUser `json:"user"`
	}
	if err := json.Unmarshal(createdUser.Body.Bytes(), &viewerPayload); err != nil || viewerPayload.User.Role != "viewer" {
		t.Fatalf("unexpected created user: %#v, err=%v", viewerPayload, err)
	}
	if viewerList := request(http.MethodGet, "/api/v1/users", "", session, csrf); viewerList.Code != http.StatusOK {
		t.Fatalf("administrator user list failed: %d %s", viewerList.Code, viewerList.Body.String())
	}
	if lastAdmin := request(http.MethodPatch, "/api/v1/users/"+userPayload.User.ID.String(), `{"is_active":false}`, session, csrf); lastAdmin.Code != http.StatusConflict {
		t.Fatalf("last active administrator could be disabled: %d %s", lastAdmin.Code, lastAdmin.Body.String())
	}
	viewerLogin := request(http.MethodPost, "/api/v1/auth/login", `{"email":"viewer@example.com","password":"a secure initial password"}`)
	if viewerLogin.Code != http.StatusOK {
		t.Fatalf("viewer login failed: %d %s", viewerLogin.Code, viewerLogin.Body.String())
	}
	var viewerSession, viewerCSRF *http.Cookie
	for _, cookie := range viewerLogin.Result().Cookies() {
		if cookie.Name == sessionCookieName {
			viewerSession = cookie
		}
		if cookie.Name == csrfCookieName {
			viewerCSRF = cookie
		}
	}
	if viewerSession == nil || viewerCSRF == nil {
		t.Fatal("viewer login did not issue session and CSRF cookies")
	}
	if forbidden := request(http.MethodGet, "/api/v1/system/resource-policy", "", viewerSession); forbidden.Code != http.StatusForbidden {
		t.Fatalf("non-administrator resource policy read returned %d, expected 403", forbidden.Code)
	}
	foreignRename := request(http.MethodPut, "/api/v1/workspaces/"+workspacePayload.Workspace.ID.String(), `{"name":"Unauthorized rename"}`, viewerSession, viewerCSRF)
	if foreignRename.Code != http.StatusNotFound {
		t.Fatalf("non-member could rename a foreign workspace: %d %s", foreignRename.Code, foreignRename.Body.String())
	}
	foreignWorkspaceRead := httptest.NewRequest(http.MethodGet, "/api/v1/scripts", nil)
	foreignWorkspaceRead.Header.Set("X-Intervalis-Workspace-ID", workspacePayload.Workspace.ID.String())
	foreignWorkspaceRead.AddCookie(viewerSession)
	foreignWorkspaceResponse := httptest.NewRecorder()
	handler.ServeHTTP(foreignWorkspaceResponse, foreignWorkspaceRead)
	if foreignWorkspaceResponse.Code != http.StatusNotFound {
		t.Fatalf("viewer accessed an unjoined workspace: %d %s", foreignWorkspaceResponse.Code, foreignWorkspaceResponse.Body.String())
	}
	foreignWorkspaceAudit := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/audit-events", nil)
	foreignWorkspaceAudit.Header.Set("X-Intervalis-Workspace-ID", workspacePayload.Workspace.ID.String())
	foreignWorkspaceAudit.AddCookie(viewerSession)
	foreignWorkspaceAuditResponse := httptest.NewRecorder()
	handler.ServeHTTP(foreignWorkspaceAuditResponse, foreignWorkspaceAudit)
	if foreignWorkspaceAuditResponse.Code != http.StatusNotFound {
		t.Fatalf("viewer accessed audit history from an unjoined workspace: %d %s", foreignWorkspaceAuditResponse.Code, foreignWorkspaceAuditResponse.Body.String())
	}
	addMembership := request(http.MethodPost, "/api/v1/workspaces/"+workspacePayload.Workspace.ID.String()+"/members", `{"email":"viewer@example.com","role":"viewer"}`, session, csrf)
	if addMembership.Code != http.StatusNoContent {
		t.Fatalf("administrator could not grant workspace membership: %d %s", addMembership.Code, addMembership.Body.String())
	}
	workspaceAuditRequest := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/audit-events", nil)
	workspaceAuditRequest.Header.Set("X-Intervalis-Workspace-ID", workspacePayload.Workspace.ID.String())
	workspaceAuditRequest.AddCookie(viewerSession)
	workspaceAuditResponse := httptest.NewRecorder()
	handler.ServeHTTP(workspaceAuditResponse, workspaceAuditRequest)
	workspaceAudit := workspaceAuditResponse
	if workspaceAudit.Code != http.StatusOK || !strings.Contains(workspaceAudit.Body.String(), "workspace.member_updated") || !strings.Contains(workspaceAudit.Body.String(), "workspace.renamed") || !strings.Contains(workspaceAudit.Body.String(), "old_name") || !strings.Contains(workspaceAudit.Body.String(), "new_name") {
		t.Fatalf("workspace member could not inspect scoped audit history: %d %s", workspaceAudit.Code, workspaceAudit.Body.String())
	}
	searchRequest := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/audit-events?q=workspace.renamed", nil)
	searchRequest.Header.Set("X-Intervalis-Workspace-ID", workspacePayload.Workspace.ID.String())
	searchRequest.AddCookie(viewerSession)
	searchResponse := httptest.NewRecorder()
	handler.ServeHTTP(searchResponse, searchRequest)
	if searchResponse.Code != http.StatusOK || !strings.Contains(searchResponse.Body.String(), "workspace.renamed") || strings.Contains(searchResponse.Body.String(), "workspace.member_updated") {
		t.Fatalf("workspace audit search did not filter events within its scope: %d %s", searchResponse.Code, searchResponse.Body.String())
	}
	longAuditSearch := request(http.MethodGet, "/api/v1/workspace/audit-events?q="+strings.Repeat("x", 121), "", viewerSession)
	if longAuditSearch.Code != http.StatusBadRequest {
		t.Fatalf("oversized workspace audit search returned %d, expected 400", longAuditSearch.Code)
	}
	lastOwnerRemoval := request(http.MethodDelete, "/api/v1/workspaces/"+defaultWorkspaceID.String()+"/members/"+userPayload.User.ID.String(), "", session, csrf)
	if lastOwnerRemoval.Code != http.StatusConflict {
		t.Fatalf("last workspace owner could be removed: %d %s", lastOwnerRemoval.Code, lastOwnerRemoval.Body.String())
	}
	if readable := request(http.MethodGet, "/api/v1/runs", "", viewerSession); readable.Code != http.StatusOK {
		t.Fatalf("viewer should be able to inspect runs: %d %s", readable.Code, readable.Body.String())
	}
	if denied := request(http.MethodPost, "/api/v1/runs", `{"image":"python@sha256:`+strings.Repeat("a", 64)+`","script":"print(1)"}`, viewerSession, viewerCSRF); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could submit work: %d %s", denied.Code, denied.Body.String())
	}
	unlimitedBody := `{"image":"python@sha256:` + strings.Repeat("a", 64) + `","script":"print(1)","unlimited_duration":true}`
	if denied := request(http.MethodPost, "/api/v1/runs", unlimitedBody, viewerSession, viewerCSRF); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could request unlimited execution: %d %s", denied.Code, denied.Body.String())
	}
	unlimited := request(http.MethodPost, "/api/v1/runs", unlimitedBody, session, csrf)
	if unlimited.Code != http.StatusAccepted {
		t.Fatalf("administrator could not request unlimited execution: %d %s", unlimited.Code, unlimited.Body.String())
	}
	var unlimitedAttempt struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(unlimited.Body.Bytes(), &unlimitedAttempt); err != nil {
		t.Fatal(err)
	}
	var storedTimeout int
	if err := pool.QueryRow(ctx, `SELECT timeout_seconds FROM execution_attempts WHERE id=$1`, unlimitedAttempt.ID).Scan(&storedTimeout); err != nil || storedTimeout != 0 {
		t.Fatalf("administrator unlimited timeout stored as %d: %v", storedTimeout, err)
	}
	if denied := request(http.MethodGet, "/api/v1/audit-events", "", viewerSession); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could inspect administrative audit events: %d %s", denied.Code, denied.Body.String())
	}
	if denied := request(http.MethodPost, "/api/v1/schedules/"+uuid.NewString()+"/backfill", `{"from":"2026-01-01T00:00:00Z","through":"2026-01-01T01:00:00Z","limit":1}`, viewerSession, viewerCSRF); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could request a schedule backfill: %d %s", denied.Code, denied.Body.String())
	}
	if denied := request(http.MethodPost, "/api/v1/workflow-runs/"+uuid.NewString()+"/cancel", "{}", viewerSession, viewerCSRF); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could request workflow cancellation: %d %s", denied.Code, denied.Body.String())
	}
	privateWorkspace, err := st.CreateWorkspace(ctx, userPayload.User.ID, "Private workspace")
	if err != nil {
		t.Fatal(err)
	}
	foreignWorkspaceCtx := store.WithWorkspace(ctx, privateWorkspace)
	foreignAttempt, err := st.Create(foreignWorkspaceCtx, "python@sha256:"+strings.Repeat("a", 64), "print('private')", 30)
	if err != nil {
		t.Fatal(err)
	}
	cancellable, err := st.Create(ctx, "python@sha256:"+strings.Repeat("a", 64), "print('cancel me')", 30)
	if err != nil {
		t.Fatal(err)
	}
	foreignRunRead := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+foreignAttempt.ID.String(), nil)
	foreignRunRead.Header.Set("X-Intervalis-Workspace-ID", privateWorkspace.ID.String())
	foreignRunRead.AddCookie(viewerSession)
	foreignRunReadResponse := httptest.NewRecorder()
	handler.ServeHTTP(foreignRunReadResponse, foreignRunRead)
	if foreignRunReadResponse.Code != http.StatusNotFound {
		t.Fatalf("viewer read a run by foreign workspace ID: %d %s", foreignRunReadResponse.Code, foreignRunReadResponse.Body.String())
	}
	foreignRunCancel := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+foreignAttempt.ID.String()+"/cancel", strings.NewReader(`{}`))
	foreignRunCancel.Header.Set("Content-Type", "application/json")
	foreignRunCancel.Header.Set("Origin", origin)
	foreignRunCancel.Header.Set(csrfHeaderName, viewerCSRF.Value)
	foreignRunCancel.Header.Set("X-Intervalis-Workspace-ID", privateWorkspace.ID.String())
	foreignRunCancel.AddCookie(viewerSession)
	foreignRunCancel.AddCookie(viewerCSRF)
	foreignRunCancelResponse := httptest.NewRecorder()
	handler.ServeHTTP(foreignRunCancelResponse, foreignRunCancel)
	if foreignRunCancelResponse.Code != http.StatusNotFound {
		t.Fatalf("viewer cancelled a run by foreign workspace ID: %d %s", foreignRunCancelResponse.Code, foreignRunCancelResponse.Body.String())
	}
	stillQueued, err := st.Get(ctx, cancellable.ID)
	if err != nil || stillQueued.State != "queued" {
		t.Fatalf("foreign cancellation changed attempt state: state=%q err=%v", stillQueued.State, err)
	}
	privilegeEscalation := request(http.MethodPut, "/api/v1/workspaces/"+defaultWorkspaceID.String()+"/members/"+viewerPayload.User.ID.String(), `{"role":"owner"}`, viewerSession, viewerCSRF)
	if privilegeEscalation.Code != http.StatusForbidden {
		t.Fatalf("workspace viewer changed their role: %d %s", privilegeEscalation.Code, privilegeEscalation.Body.String())
	}
	if denied := request(http.MethodPost, "/api/v1/runs/"+cancellable.ID.String()+"/cancel", "{}", viewerSession, viewerCSRF); denied.Code != http.StatusForbidden {
		t.Fatalf("viewer could cancel execution: %d %s", denied.Code, denied.Body.String())
	}
	if cancelled := request(http.MethodPost, "/api/v1/runs/"+cancellable.ID.String()+"/cancel", "{}", session, csrf); cancelled.Code != http.StatusOK || !strings.Contains(cancelled.Body.String(), `"state":"cancelled"`) {
		t.Fatalf("operator could not cancel queued execution: %d %s", cancelled.Code, cancelled.Body.String())
	}
	if disabled := request(http.MethodPatch, "/api/v1/users/"+viewerPayload.User.ID.String(), `{"is_active":false}`, session, csrf); disabled.Code != http.StatusOK {
		t.Fatalf("administrator could not disable a viewer: %d %s", disabled.Code, disabled.Body.String())
	}
	if revoked := request(http.MethodGet, "/api/v1/runs", "", viewerSession); revoked.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user's session remained active: %d %s", revoked.Code, revoked.Body.String())
	}
	audit := request(http.MethodGet, "/api/v1/audit-events", "", session)
	if audit.Code != http.StatusOK || strings.Contains(audit.Body.String(), "a secure initial password") || !strings.Contains(audit.Body.String(), "user.created") {
		t.Fatalf("audit events missing or leaked credentials: %d %s", audit.Code, audit.Body.String())
	}
	legacy := httptest.NewRequest(http.MethodGet, "/api/v1/runtime-images", nil)
	legacy.Header.Set("Authorization", "Bearer legacy-api-token")
	legacyResponse := httptest.NewRecorder()
	handler.ServeHTTP(legacyResponse, legacy)
	if legacyResponse.Code != http.StatusUnauthorized {
		t.Fatalf("legacy bearer token bypassed session auth: %d", legacyResponse.Code)
	}
	csrfMissing := request(http.MethodPost, "/api/v1/runs", `{"image":"python@sha256:`+strings.Repeat("a", 64)+`","script":"print(1)"}`, session)
	if csrfMissing.Code != http.StatusForbidden {
		t.Fatalf("write without CSRF token returned %d, expected 403", csrfMissing.Code)
	}
	csrfHeaderRequest := httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader(`{"image":"python@sha256:`+strings.Repeat("a", 64)+`","script":"print(1)"}`))
	csrfHeaderRequest.Header.Set("Content-Type", "application/json")
	csrfHeaderRequest.Header.Set("Origin", origin)
	csrfHeaderRequest.Header.Set(csrfHeaderName, csrf.Value)
	csrfHeaderRequest.Header.Set("X-Intervalis-Workspace-ID", defaultWorkspaceID.String())
	csrfHeaderRequest.AddCookie(session)
	csrfHeaderRequest.AddCookie(csrf)
	csrfHeaderResponse := httptest.NewRecorder()
	handler.ServeHTTP(csrfHeaderResponse, csrfHeaderRequest)
	if csrfHeaderResponse.Code != http.StatusAccepted {
		t.Fatalf("valid CSRF-protected write failed: %d %s", csrfHeaderResponse.Code, csrfHeaderResponse.Body.String())
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(csrfHeaderResponse.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `DELETE FROM execution_attempts WHERE id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	wrongOrigin := httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader(`{}`))
	wrongOrigin.Header.Set("Origin", "https://attacker.invalid")
	wrongOrigin.Header.Set(csrfHeaderName, csrf.Value)
	wrongOrigin.AddCookie(session)
	wrongOrigin.AddCookie(csrf)
	wrongOriginResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongOriginResponse, wrongOrigin)
	if wrongOriginResponse.Code != http.StatusForbidden {
		t.Fatalf("cross-origin mutation returned %d, expected 403", wrongOriginResponse.Code)
	}
	logout := request(http.MethodPost, "/api/v1/auth/logout", "{}", session, csrf)
	logout.Header().Set(csrfHeaderName, csrf.Value)
	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout failed: %d %s", logout.Code, logout.Body.String())
	}
	meAfterLogout := request(http.MethodGet, "/api/v1/auth/me", "", session)
	if meAfterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session remains valid: %d", meAfterLogout.Code)
	}
	login := request(http.MethodPost, "/api/v1/auth/login", `{"email":"admin@example.com","password":"correct horse battery staple"}`)
	if login.Code != http.StatusOK || len(login.Result().Cookies()) != 2 {
		t.Fatalf("valid login failed: %d %s", login.Code, login.Body.String())
	}
	badLogin := request(http.MethodPost, "/api/v1/auth/login", `{"email":"admin@example.com","password":"wrong password"}`)
	if badLogin.Code != http.StatusUnauthorized || strings.Contains(badLogin.Body.String(), "wrong") {
		t.Fatalf("invalid login response disclosed credentials or had wrong status: %d %s", badLogin.Code, badLogin.Body.String())
	}
	passwordHashSlots <- struct{}{}
	knownBusy := request(http.MethodPost, "/api/v1/auth/login", `{"email":"admin@example.com","password":"wrong password"}`)
	unknownBusy := request(http.MethodPost, "/api/v1/auth/login", `{"email":"missing@example.com","password":"wrong password"}`)
	<-passwordHashSlots
	if knownBusy.Code != http.StatusServiceUnavailable || unknownBusy.Code != knownBusy.Code || unknownBusy.Body.String() != knownBusy.Body.String() {
		t.Fatalf("saturated login responses differ: known=%d %s unknown=%d %s", knownBusy.Code, knownBusy.Body.String(), unknownBusy.Code, unknownBusy.Body.String())
	}
	badOrigin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.com","password":"correct horse battery staple"}`))
	badOrigin.Header.Set("Content-Type", "application/json")
	badOrigin.Header.Set("Origin", "https://attacker.invalid")
	badOriginResponse := httptest.NewRecorder()
	handler.ServeHTTP(badOriginResponse, badOrigin)
	if badOriginResponse.Code != http.StatusForbidden {
		t.Fatalf("login CSRF origin check returned %d, expected 403", badOriginResponse.Code)
	}
	loginCookies := login.Result().Cookies()
	var loginSession *http.Cookie
	for _, cookie := range loginCookies {
		if cookie.Name == sessionCookieName {
			loginSession = cookie
		}
	}
	if loginSession == nil {
		t.Fatal("login response did not issue a session cookie")
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE intervalis_sessions SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, auth.HashToken(loginSession.Value)); err != nil {
		t.Fatal(err)
	}
	expired := request(http.MethodGet, "/api/v1/auth/me", "", loginSession)
	if expired.Code != http.StatusUnauthorized {
		t.Fatalf("expired session remained valid: %d", expired.Code)
	}
}
