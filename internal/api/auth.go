package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lijowilson/aegisforge-claude/internal/adminauth"
)

type identityKeyType struct{}

var identityKey identityKeyType

// adminIdentity records how an admin request was authenticated.
type adminIdentity struct {
	Type     string // "session" (cookie) or "token" (bearer)
	Username string
}

func identityFrom(r *http.Request) adminIdentity {
	id, _ := r.Context().Value(identityKey).(adminIdentity)
	return id
}

// actorFrom renders the admin identity as an audit actor.
func actorFrom(r *http.Request) string {
	id := identityFrom(r)
	if id.Type == "session" && id.Username != "" {
		return "admin:" + id.Username
	}
	return "admin:token"
}

// constantTimeEqual compares two strings without leaking length content.
func constantTimeEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (s *Server) tryBearer(r *http.Request) (adminIdentity, bool) {
	tok := bearerToken(r)
	if tok == "" || !constantTimeEqual(tok, s.cfg.AdminToken) {
		return adminIdentity{}, false
	}
	return adminIdentity{Type: "token", Username: "token"}, true
}

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// requireAdmin protects admin endpoints. Two authentication modes are
// accepted:
//
//   - Authorization: Bearer <AEGIS_ADMIN_TOKEN> for CLI/automation (no CSRF
//     requirement because browsers do not attach it cross-site automatically).
//   - The HttpOnly session cookie issued by /api/v1/auth/login. State-changing
//     requests in cookie mode must also present the session's CSRF token in
//     the X-Aegis-CSRF header (defence in depth alongside SameSite=Strict).
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if id, ok := s.tryBearer(r); ok {
			next(w, r.WithContext(context.WithValue(r.Context(), identityKey, id)))
			return
		}
		if c, err := r.Cookie(adminauth.CookieName); err == nil && c.Value != "" {
			sess, aerr := s.auth.Authenticate(r.Context(), c.Value)
			if aerr == nil && sess != nil {
				if !safeMethod(r.Method) {
					csrf := r.Header.Get("X-Aegis-CSRF")
					if csrf == "" || !constantTimeEqual(csrf, sess.CSRFToken) {
						writeJSON(w, http.StatusForbidden, map[string]string{"error": "csrf token missing or invalid"})
						return
					}
				}
				id := adminIdentity{Type: "session", Username: sess.Username}
				next(w, r.WithContext(context.WithValue(r.Context(), identityKey, id)))
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	if r.RemoteAddr == "" {
		return "unknown"
	}
	return r.RemoteAddr
}

func (s *Server) cookieSecure(r *http.Request) bool {
	switch s.cfg.CookieSecure {
	case "true":
		return true
	case "false":
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminauth.CookieName, Value: token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.cookieSecure(r),
		Expires: expires, MaxAge: maxAge,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: adminauth.CookieName, Value: "", Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.cookieSecure(r),
		Expires: time.Unix(0, 0), MaxAge: -1,
	})
}

// handleLogin exchanges admin credentials for a session cookie.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONBody(w, r, 4096, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ip := clientIP(r)
	sess, token, err := s.auth.Login(r.Context(), ip, body.Username, body.Password)
	if err != nil {
		var rl *adminauth.RateLimitError
		if errors.As(err, &rl) {
			retry := int(rl.RetryAfter.Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			s.engine.Audit().Record(r.Context(), nil, nil, "admin:unknown", "admin.login_rate_limited", map[string]any{"ip": ip})
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed login attempts; try again later"})
			return
		}
		if errors.Is(err, adminauth.ErrInvalidCredentials) {
			s.engine.Audit().Record(r.Context(), nil, nil, "admin:unknown", "admin.login_failed", map[string]any{"ip": ip, "username": body.Username})
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid username or password"})
			return
		}
		s.log.Error("login failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}
	_ = s.auth.Cleanup(r.Context())
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.engine.Audit().Record(r.Context(), nil, nil, "admin:"+sess.Username, "admin.login_succeeded", map[string]any{"ip": ip})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true, "auth_type": "session", "username": sess.Username,
		"csrf_token": sess.CSRFToken, "expires_at": sess.ExpiresAt,
	})
}

// handleLogout revokes the current session and clears the cookie. When a live
// session cookie is present the request must carry that session's CSRF token
// so a third-party page cannot force a logout.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(adminauth.CookieName); err == nil && c.Value != "" {
		if sess, aerr := s.auth.Authenticate(r.Context(), c.Value); aerr == nil && sess != nil {
			csrf := r.Header.Get("X-Aegis-CSRF")
			if csrf == "" || !constantTimeEqual(csrf, sess.CSRFToken) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "csrf token missing or invalid"})
				return
			}
			_ = s.auth.Logout(r.Context(), c.Value)
			s.engine.Audit().Record(r.Context(), nil, nil, "admin:"+sess.Username, "admin.logout", map[string]any{})
		}
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSession reports the current authentication state and CSRF token.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.tryBearer(r); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true, "auth_type": id.Type, "username": id.Username, "csrf_token": "",
		})
		return
	}
	if c, err := r.Cookie(adminauth.CookieName); err == nil && c.Value != "" {
		sess, aerr := s.auth.Authenticate(r.Context(), c.Value)
		if aerr == nil && sess != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"authenticated": true, "auth_type": "session", "username": sess.Username,
				"csrf_token": sess.CSRFToken, "expires_at": sess.ExpiresAt,
			})
			return
		}
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{"authenticated": false})
}

// securityHeaders adds browser-hardening headers to every public response.
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
