package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5"
)

const (
	sessionCookieName = "intervalis_session"
	csrfCookieName    = "intervalis_csrf"
	csrfHeaderName    = "X-Intervalis-CSRF"
	sessionLifetime   = 12 * time.Hour
)

type authUserContextKey struct{}

type credentialsRequest struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	SetupToken string `json:"setup_token,omitempty"`
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "authentication store is unavailable")
		return
	}
	ctx, cancel := httpTimeout(r, 3*time.Second)
	defer cancel()
	hasUsers, err := s.Store.HasUsers(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read authentication status")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"setup_required": !hasUsers})
}

func (s *Server) authSetup(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "authentication store is unavailable")
		return
	}
	if !s.validOrigin(r) {
		writeError(w, http.StatusForbidden, "request origin is not allowed")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	hasUsers, err := s.Store.HasUsers(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read authentication status")
		return
	}
	if hasUsers {
		writeError(w, http.StatusConflict, "initial administrator is already configured")
		return
	}
	var req credentialsRequest
	if err := decode(r, &req); err != nil || !validEmail(req.Email) || !validNewPassword(req.Password) {
		writeError(w, http.StatusBadRequest, "provide a valid email and a password of at least 12 characters")
		return
	}
	if len(req.SetupToken) > 1024 || s.Config.SetupToken == "" || !constantStringEqual(req.SetupToken, s.Config.SetupToken) {
		writeError(w, http.StatusForbidden, "invalid setup credential")
		return
	}
	passwordHash, err := hashPassword(ctx, req.Password)
	if err != nil {
		if errors.Is(err, errPasswordCapacity) || ctx.Err() != nil {
			writeError(w, http.StatusServiceUnavailable, "authentication capacity is busy")
		} else {
			writeError(w, http.StatusInternalServerError, "could not initialize administrator credentials")
		}
		return
	}
	sessionToken, err := auth.NewOpaqueToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not establish session")
		return
	}
	csrfToken, err := auth.NewOpaqueToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not establish session")
		return
	}
	expires := time.Now().Add(sessionLifetime)
	user, err := s.Store.CreateInitialAdmin(ctx, normalizeEmail(req.Email), passwordHash,
		auth.HashToken(sessionToken), auth.HashToken(csrfToken), expires)
	if errors.Is(err, store.ErrAdminAlreadyInitialized) {
		writeError(w, http.StatusConflict, "initial administrator is already configured")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not initialize administrator")
		return
	}
	s.setSessionCookies(w, sessionToken, csrfToken, expires)
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "authentication store is unavailable")
		return
	}
	if !s.validOrigin(r) {
		writeError(w, http.StatusForbidden, "request origin is not allowed")
		return
	}
	var req credentialsRequest
	if err := decode(r, &req); err != nil || !validEmail(req.Email) || len(req.Password) > 1024 {
		writeError(w, http.StatusBadRequest, "invalid credentials request")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	user, passwordHash, err := s.Store.PasswordHashByEmail(ctx, normalizeEmail(req.Email))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := verifyPassword(ctx, "invalid", req.Password); err != nil {
			writeError(w, http.StatusServiceUnavailable, "authentication capacity is busy")
			return
		}
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not authenticate")
		return
	}
	verified, err := verifyPassword(ctx, passwordHash, req.Password)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "authentication capacity is busy")
		return
	}
	if !verified {
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	sessionToken, err := auth.NewOpaqueToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not establish session")
		return
	}
	csrfToken, err := auth.NewOpaqueToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not establish session")
		return
	}
	expires := time.Now().Add(sessionLifetime)
	if err := s.Store.CreateSession(ctx, user.ID, auth.HashToken(sessionToken), auth.HashToken(csrfToken), expires); err != nil {
		writeError(w, http.StatusInternalServerError, "could not establish session")
		return
	}
	s.setSessionCookies(w, sessionToken, csrfToken, expires)
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "authentication store is unavailable")
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		ctx, cancel := httpTimeout(r, 3*time.Second)
		defer cancel()
		if err := s.Store.RevokeSession(ctx, auth.HashToken(cookie.Value)); err != nil {
			writeError(w, http.StatusInternalServerError, "could not revoke session")
			return
		}
	}
	s.clearSessionCookies(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	user, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) setSessionCookies(w http.ResponseWriter, session, csrf string, expires time.Time) {
	secure := s.Config.SessionCookieSecure
	maxAge := int(time.Until(expires).Seconds())
	for _, cookie := range []*http.Cookie{
		{Name: sessionCookieName, Value: session, Path: "/", Expires: expires, MaxAge: maxAge, HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode},
		{Name: csrfCookieName, Value: csrf, Path: "/", Expires: expires, MaxAge: maxAge, Secure: secure, SameSite: http.SameSiteStrictMode},
	} {
		http.SetCookie(w, cookie)
	}
}

func (s *Server) clearSessionCookies(w http.ResponseWriter) {
	for _, name := range []string{sessionCookieName, csrfCookieName} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: name == sessionCookieName, Secure: s.Config.SessionCookieSecure, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) validOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	got := canonicalOrigin(parsed.Scheme, parsed.Host)
	if len(s.Config.AllowedOrigins) > 0 {
		for _, allowed := range s.Config.AllowedOrigins {
			if got == canonicalOriginFromString(allowed) {
				return true
			}
		}
		return false
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return got == canonicalOrigin(scheme, r.Host)
}

var passwordHashSlots = make(chan struct{}, 1)
var errPasswordCapacity = errors.New("authentication capacity is busy")

func hashPassword(ctx context.Context, password string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case passwordHashSlots <- struct{}{}:
		defer func() { <-passwordHashSlots }()
		return auth.HashPassword(password)
	default:
		return "", errPasswordCapacity
	}
}

func verifyPassword(ctx context.Context, encoded, password string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case passwordHashSlots <- struct{}{}:
		defer func() { <-passwordHashSlots }()
		return auth.VerifyPassword(encoded, password), nil
	default:
		return false, errPasswordCapacity
	}
}

func canonicalOriginFromString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return canonicalOrigin(u.Scheme, u.Host)
}

func canonicalOrigin(scheme, host string) string {
	scheme = strings.ToLower(scheme)
	host = strings.ToLower(host)
	if scheme == "http" && strings.HasSuffix(host, ":80") {
		host = strings.TrimSuffix(host, ":80")
	}
	if scheme == "https" && strings.HasSuffix(host, ":443") {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host
}

func isUnsafeMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func constantStringEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func setNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func validEmail(email string) bool {
	if len(email) > 254 || strings.ContainsAny(email, "\r\n\x00") {
		return false
	}
	parsed, err := mail.ParseAddress(strings.TrimSpace(email))
	return err == nil && parsed.Address == strings.TrimSpace(email) && strings.Contains(parsed.Address, "@")
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func validNewPassword(password string) bool {
	return utf8.ValidString(password) && utf8.RuneCountInString(password) >= 12 && len(password) <= 1024
}
