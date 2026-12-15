package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

// API — Admin Session Auth (Product Management Protection)
// Protects product add/edit/remove and catalog CSV import behind the local admin
// account (default: admin / admin). Uses cryptographically random in-memory session
// tokens delivered via both HttpOnly SameSite=Strict cookie and X-Agry-Admin-Token.
const (
	adminSessionCookieName = "agry_admin_session"
	adminTokenHeader       = "X-Agry-Admin-Token"
	adminSessionTTL        = 8 * time.Hour
	adminMaxSessions       = 128
)

type adminSession struct {
	username  string
	expiresAt time.Time
}

type adminSessionManager struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]adminSession
}

func newAdminSessionManager(ttl time.Duration) *adminSessionManager {
	if ttl <= 0 {
		ttl = adminSessionTTL
	}
	return &adminSessionManager{
		ttl:      ttl,
		sessions: make(map[string]adminSession),
	}
}

func (m *adminSessionManager) create(username string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(raw)
	now := time.Now()
	exp := now.Add(m.ttl)

	m.mu.Lock()
	defer m.mu.Unlock()

	for k, sess := range m.sessions {
		if !now.Before(sess.expiresAt) {
			delete(m.sessions, k)
		}
	}
	if len(m.sessions) >= adminMaxSessions {
		// Evict oldest expiring session to keep memory strictly bounded.
		var oldestKey string
		var oldestExp time.Time
		for k, sess := range m.sessions {
			if oldestKey == "" || sess.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = sess.expiresAt
			}
		}
		if oldestKey != "" {
			delete(m.sessions, oldestKey)
		}
	}

	m.sessions[token] = adminSession{
		username:  username,
		expiresAt: exp,
	}
	return token, exp, nil
}

func (m *adminSessionManager) validate(token string) (string, bool) {
	t := strings.TrimSpace(token)
	if t == "" {
		return "", false
	}
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()

	sess, ok := m.sessions[t]
	if !ok {
		return "", false
	}
	if !now.Before(sess.expiresAt) {
		delete(m.sessions, t)
		return "", false
	}
	return sess.username, true
}

func (m *adminSessionManager) revoke(token string) {
	t := strings.TrimSpace(token)
	if t == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, t)
}

func (m *adminSessionManager) revokeAllExcept(keepToken string) {
	keep := strings.TrimSpace(keepToken)
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.sessions {
		if k != keep {
			delete(m.sessions, k)
		}
	}
}

func (s *Server) adminTokenFromRequest(r *http.Request) string {
	if hdr := strings.TrimSpace(r.Header.Get(adminTokenHeader)); hdr != "" {
		return hdr
	}
	if c, err := r.Cookie(adminSessionCookieName); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	token := s.adminTokenFromRequest(r)
	user, ok := s.adminSessions.validate(token)
	if !ok {
		writeError(w, http.StatusUnauthorized, "admin login required to edit products")
		return "", false
	}
	return user, true
}

// API — Admin Auth Handlers
func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	defaultUser, usingDefault, err := s.store.AdminInfo(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	user, ok := s.adminSessions.validate(s.adminTokenFromRequest(r))
	if !ok {
		user = defaultUser
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":          ok,
		"username":               user,
		"using_default_password": usingDefault,
	})
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !s.adminLoginLimiter.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many admin login attempts; please wait a minute and retry")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid login JSON: "+err.Error())
		return
	}

	valid, usingDefault, err := s.store.VerifyAdminCredentials(r.Context(), in.Username, in.Password)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !valid {
		writeError(w, http.StatusUnauthorized, "invalid admin username or password")
		return
	}

	username, _, _ := s.store.AdminInfo(r.Context())
	token, exp, err := s.adminSessions.create(username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create admin session failed")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
		MaxAge:   int(adminSessionTTL.Seconds()),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":          true,
		"username":               username,
		"token":                  token,
		"expires_at":             exp.UTC().Format(time.RFC3339),
		"using_default_password": usingDefault,
	})
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if tok := s.adminTokenFromRequest(r); tok != "" {
		s.adminSessions.revoke(tok)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
	})
}

func (s *Server) handleAdminChangePassword(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid password JSON: "+err.Error())
		return
	}
	if err := s.store.ChangeAdminPassword(r.Context(), in.CurrentPassword, in.NewPassword); err != nil {
		writeDomainError(w, err)
		return
	}

	// Revoke any other active admin sessions so only this authenticated station stays signed in.
	s.adminSessions.revokeAllExcept(s.adminTokenFromRequest(r))
	_, usingDefault, _ := s.store.AdminInfo(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"using_default_password": usingDefault,
	})
}
