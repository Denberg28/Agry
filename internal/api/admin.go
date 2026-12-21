package api

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// API — Individual Staff Session Auth & RBAC Enforcement
// Supports ADMIN, MANAGER, CASHIER, and PACKING accounts with mandatory initial
// password rotation, strong password policy, DB-backed brute-force lockout,
// live password_version session validation, and immutable system audit trails.
const (
	adminSessionCookieName = "agry_admin_session"
	adminTokenHeader       = "X-Agry-Admin-Token"
	authTokenHeader        = "X-Agry-Auth-Token"
	adminSessionTTL        = 8 * time.Hour
	adminMaxSessions       = 256
)

type adminSession struct {
	userID          int64
	username        string
	role            domain.UserRole
	passwordVersion int64
	expiresAt       time.Time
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

func (m *adminSessionManager) create(u domain.User) (string, time.Time, error) {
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
		userID:          u.ID,
		username:        u.Username,
		role:            u.Role,
		passwordVersion: u.PasswordVersion,
		expiresAt:       exp,
	}
	return token, exp, nil
}

func (m *adminSessionManager) lookup(token string) (adminSession, bool) {
	t := strings.TrimSpace(token)
	if t == "" {
		return adminSession{}, false
	}
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()

	sess, ok := m.sessions[t]
	if !ok {
		return adminSession{}, false
	}
	if !now.Before(sess.expiresAt) {
		delete(m.sessions, t)
		return adminSession{}, false
	}
	return sess, true
}

func (m *adminSessionManager) updatePasswordVersion(token string, newVer int64) {
	t := strings.TrimSpace(token)
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess, ok := m.sessions[t]; ok {
		sess.passwordVersion = newVer
		m.sessions[t] = sess
	}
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

func (m *adminSessionManager) revokeUserExcept(userID int64, keepToken string) {
	keep := strings.TrimSpace(keepToken)
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, sess := range m.sessions {
		if sess.userID == userID && k != keep {
			delete(m.sessions, k)
		}
	}
}

func (s *Server) adminTokenFromRequest(r *http.Request) string {
	if hdr := strings.TrimSpace(r.Header.Get(authTokenHeader)); hdr != "" {
		return hdr
	}
	if hdr := strings.TrimSpace(r.Header.Get(adminTokenHeader)); hdr != "" {
		return hdr
	}
	if c, err := r.Cookie(adminSessionCookieName); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func (s *Server) resolveSessionUser(r *http.Request) (domain.User, bool) {
	tok := s.adminTokenFromRequest(r)
	if tok == "" {
		return domain.User{}, false
	}
	sess, ok := s.adminSessions.lookup(tok)
	if !ok {
		return domain.User{}, false
	}
	u, err := s.store.GetUser(r.Context(), sess.userID)
	if err != nil || !u.Active || u.PasswordVersion != sess.passwordVersion {
		s.adminSessions.revoke(tok)
		return domain.User{}, false
	}
	return u, true
}

func (s *Server) requireUser(w http.ResponseWriter, r *http.Request, allowPendingPasswordChange bool) (domain.User, bool) {
	u, ok := s.resolveSessionUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "sign-in required")
		return domain.User{}, false
	}
	if !allowPendingPasswordChange && u.MustChangePassword {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "initial password must be changed before continuing",
			"code":  "password_change_required",
		})
		return domain.User{}, false
	}
	return u, true
}

func (s *Server) requireRoles(w http.ResponseWriter, r *http.Request, allowed ...domain.UserRole) (domain.User, bool) {
	u, ok := s.requireUser(w, r, false)
	if !ok {
		return domain.User{}, false
	}
	for _, role := range allowed {
		if u.Role == role {
			return u, true
		}
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   u.ID,
		ActorUsername: u.Username,
		ActorRole:     string(u.Role),
		Action:        "ACCESS_DENIED",
		TargetType:    "endpoint",
		TargetID:      r.Method + " " + r.URL.Path,
		Detail:        fmt.Sprintf("role %s not permitted", u.Role),
		IPAddr:        clientIP(r),
	})
	writeError(w, http.StatusForbidden, fmt.Sprintf("insufficient role permissions (role %s cannot perform this action)", u.Role))
	return domain.User{}, false
}

// requireOperationalRole enforces RBAC whenever a user session is active, and
// requires sign-in on exposed LAN stations (while keeping local 127.0.0.1 single-PC
// drive-thru cashier operation frictionless when no user is signed in).
func (s *Server) requireOperationalRole(w http.ResponseWriter, r *http.Request, allowed ...domain.UserRole) (domain.User, bool) {
	if s.adminTokenFromRequest(r) != "" {
		return s.requireRoles(w, r, allowed...)
	}
	if s.cfg.IsLANExposed() && s.cfg.LANPin == "" {
		writeError(w, http.StatusUnauthorized, "staff sign-in required on LAN stations")
		return domain.User{}, false
	}
	return domain.User{Username: "local-station", Role: allowed[0]}, true
}

// API — Auth & Session Handlers (mounted at both /api/v1/auth/* and /api/v1/admin/*)
func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	defaultNeedsChange, _ := s.store.DefaultAdminNeedsPasswordChange(r.Context())
	u, ok := s.resolveSessionUser(r)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":          false,
			"username":               "admin",
			"role":                   "",
			"must_change_password":   defaultNeedsChange,
			"using_default_password": defaultNeedsChange,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":          true,
		"user":                   u,
		"username":               u.Username,
		"role":                   u.Role,
		"must_change_password":   u.MustChangePassword,
		"using_default_password": u.MustChangePassword,
	})
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !s.adminLoginLimiter.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts from this IP; please wait a minute and retry")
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

	u, err := s.store.AuthenticateUser(r.Context(), in.Username, in.Password, clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}

	token, exp, err := s.adminSessions.create(u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create session failed")
		return
	}

	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPS,
		MaxAge:   int(adminSessionTTL.Seconds()),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":          true,
		"user":                   u,
		"username":               u.Username,
		"role":                   u.Role,
		"token":                  token,
		"expires_at":             exp.UTC().Format(time.RFC3339),
		"must_change_password":   u.MustChangePassword,
		"using_default_password": u.MustChangePassword,
	})
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.resolveSessionUser(r); ok {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   u.ID,
			ActorUsername: u.Username,
			ActorRole:     string(u.Role),
			Action:        "LOGOUT",
			TargetType:    "user",
			TargetID:      fmt.Sprintf("%d", u.ID),
			IPAddr:        clientIP(r),
		})
	}
	if tok := s.adminTokenFromRequest(r); tok != "" {
		s.adminSessions.revoke(tok)
	}
	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPS,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
	})
}

func (s *Server) handleAdminChangePassword(w http.ResponseWriter, r *http.Request) {
	u, ok := s.requireUser(w, r, true)
	if !ok {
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
	updated, err := s.store.ChangeUserPassword(r.Context(), u.ID, in.CurrentPassword, in.NewPassword, clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}

	curTok := s.adminTokenFromRequest(r)
	s.adminSessions.updatePasswordVersion(curTok, updated.PasswordVersion)
	s.adminSessions.revokeUserExcept(updated.ID, curTok)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"user":                   updated,
		"must_change_password":   updated.MustChangePassword,
		"using_default_password": updated.MustChangePassword,
	})
}

// API — Individual Staff Account Management (ADMIN only)
func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin); !ok {
		return
	}
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
	var in domain.CreateUserInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid user JSON: "+err.Error())
		return
	}
	created, err := s.store.CreateUser(r.Context(), in, actor, clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.UpdateUserInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid user update JSON: "+err.Error())
		return
	}
	updated, err := s.store.UpdateUser(r.Context(), id, in, actor, clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !updated.Active {
		s.adminSessions.revokeUserExcept(updated.ID, "")
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in struct {
		TemporaryPassword string `json:"temporary_password"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid reset JSON: "+err.Error())
		return
	}
	updated, err := s.store.ResetUserPassword(r.Context(), id, in.TemporaryPassword, actor, clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.adminSessions.revokeUserExcept(updated.ID, "")
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListSystemAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 250 {
			limit = n
		}
	}
	events, err := s.store.ListSystemAudit(r.Context(), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}
