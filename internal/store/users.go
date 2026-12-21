package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Individual Staff Accounts, RBAC & DB-Backed Brute-Force Lockout
// Replaces single-credential admin-only auth with role-based staff accounts
// (ADMIN, MANAGER, CASHIER, PACKING), mandatory initial password replacement,
// strong password policy, 5-attempt account lockout, and immutable system audit trail.
const (
	maxFailedLoginAttempts = 5
	accountLockoutDuration = 5 * time.Minute
)

// ensureDefaultAdminUser migrates any legacy v3 admin credentials or seeds the
// initial ADMIN account with must_change_password = 1.
func (s *Store) ensureDefaultAdminUser(ctx context.Context) error {
	var userCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users;").Scan(&userCount); err != nil {
		return err
	}
	if userCount > 0 {
		return nil
	}

	username := DefaultAdminUsername
	var hash string
	mustChange := true

	// Migrate existing v3 settings-based admin hash seamlessly if present.
	rows, err := s.db.QueryContext(ctx, `
		SELECT key, value FROM settings WHERE key IN (?, ?, ?);
	`, adminKeyUsername, adminKeyPasswordHash, adminKeyUsingDefault)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if scanErr := rows.Scan(&k, &v); scanErr != nil {
				break
			}
			switch k {
			case adminKeyUsername:
				if clean := normalizeUsername(v); clean != "" {
					username = clean
				}
			case adminKeyPasswordHash:
				hash = strings.TrimSpace(v)
			case adminKeyUsingDefault:
				mustChange = strings.TrimSpace(v) == "true"
			}
		}
	}

	if hash == "" {
		h, err := hashAdminPassword(DefaultAdminPassword)
		if err != nil {
			return fmt.Errorf("hash default admin password: %w", err)
		}
		hash = h
		mustChange = true
	}

	now := s.nowUTC()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO users (
			username, display_name, role, password_hash, active, must_change_password,
			password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		) VALUES (?, 'Administrator', 'ADMIN', ?, 1, ?, 1, 0, '', '', ?, ?);
	`, username, hash, boolToInt(mustChange), now, now)
	return err
}

// AuthenticateUser verifies credentials with DB-backed brute-force lockout and audit logging.
func (s *Store) AuthenticateUser(ctx context.Context, username, password, ipAddr string) (domain.User, error) {
	normUser := normalizeUsername(username)
	if normUser == "" || password == "" {
		return domain.User{}, domain.ErrUnauthorized
	}

	var u domain.User
	var hash string
	var active, mustChange int
	var role string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, username, display_name, role, password_hash, active, must_change_password,
		       password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM users WHERE LOWER(username) = ?;
	`, normUser).Scan(
		&u.ID, &u.Username, &u.DisplayName, &role, &hash, &active, &mustChange,
		&u.PasswordVersion, &u.FailedLoginCount, &u.LockedUntil, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		_ = s.LogSystemAudit(ctx, domain.SystemAuditEvent{
			ActorUsername: normUser,
			Action:        "LOGIN_FAILED",
			TargetType:    "user",
			TargetID:      normUser,
			Detail:        "unknown username",
			IPAddr:        ipAddr,
		})
		return domain.User{}, domain.ErrUnauthorized
	}
	if err != nil {
		return domain.User{}, err
	}
	u.Role = domain.UserRole(role)
	u.Active = active != 0
	u.MustChangePassword = mustChange != 0

	if !u.Active {
		_ = s.LogSystemAudit(ctx, domain.SystemAuditEvent{
			ActorUserID:   u.ID,
			ActorUsername: u.Username,
			ActorRole:     string(u.Role),
			Action:        "LOGIN_DENIED_INACTIVE",
			TargetType:    "user",
			TargetID:      fmt.Sprintf("%d", u.ID),
			Detail:        "account disabled",
			IPAddr:        ipAddr,
		})
		return domain.User{}, domain.ErrUnauthorized
	}

	now := s.nowFn().UTC()
	if u.LockedUntil != "" {
		if lockExp, pErr := time.Parse(time.RFC3339, u.LockedUntil); pErr == nil && now.Before(lockExp) {
			_ = s.LogSystemAudit(ctx, domain.SystemAuditEvent{
				ActorUserID:   u.ID,
				ActorUsername: u.Username,
				ActorRole:     string(u.Role),
				Action:        "LOGIN_LOCKED",
				TargetType:    "user",
				TargetID:      fmt.Sprintf("%d", u.ID),
				Detail:        fmt.Sprintf("locked until %s", u.LockedUntil),
				IPAddr:        ipAddr,
			})
			return domain.User{}, domain.ErrAccountLocked
		}
	}

	if !verifyAdminPassword(password, hash) {
		nextFails := u.FailedLoginCount + 1
		lockedUntil := ""
		action := "LOGIN_FAILED"
		detail := fmt.Sprintf("invalid password (attempt %d/%d)", nextFails, maxFailedLoginAttempts)
		if nextFails >= maxFailedLoginAttempts {
			lockedUntil = now.Add(accountLockoutDuration).Format(time.RFC3339)
			action = "ACCOUNT_LOCKED"
			detail = fmt.Sprintf("locked for %v after %d failed attempts", accountLockoutDuration, nextFails)
		}
		_, _ = s.db.ExecContext(ctx, `
			UPDATE users SET failed_login_count = ?, locked_until = ?, updated_at = ? WHERE id = ?;
		`, nextFails, lockedUntil, now.Format(time.RFC3339), u.ID)
		_ = s.LogSystemAudit(ctx, domain.SystemAuditEvent{
			ActorUserID:   u.ID,
			ActorUsername: u.Username,
			ActorRole:     string(u.Role),
			Action:        action,
			TargetType:    "user",
			TargetID:      fmt.Sprintf("%d", u.ID),
			Detail:        detail,
			IPAddr:        ipAddr,
		})
		if lockedUntil != "" {
			return domain.User{}, domain.ErrAccountLocked
		}
		return domain.User{}, domain.ErrUnauthorized
	}

	nowStr := now.Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx, `
		UPDATE users
		SET failed_login_count = 0, locked_until = '', last_login_at = ?, updated_at = ?
		WHERE id = ?;
	`, nowStr, nowStr, u.ID)
	if err != nil {
		return domain.User{}, err
	}
	u.FailedLoginCount = 0
	u.LockedUntil = ""
	u.LastLoginAt = nowStr
	u.UpdatedAt = nowStr

	_ = s.LogSystemAudit(ctx, domain.SystemAuditEvent{
		ActorUserID:   u.ID,
		ActorUsername: u.Username,
		ActorRole:     string(u.Role),
		Action:        "LOGIN_SUCCESS",
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", u.ID),
		Detail:        fmt.Sprintf("role=%s must_change_password=%v", u.Role, u.MustChangePassword),
		IPAddr:        ipAddr,
	})
	return u, nil
}

// GetUser fetches one user record by ID (without password hash).
func (s *Store) GetUser(ctx context.Context, id int64) (domain.User, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, display_name, role, active, must_change_password,
		       password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM users WHERE id = ?;
	`, id)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return u, domain.ErrNotFound
	}
	return u, err
}

// ListUsers returns all configured staff and administrator accounts ordered by role and username.
func (s *Store) ListUsers(ctx context.Context) ([]domain.User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, username, display_name, role, active, must_change_password,
		       password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM users ORDER BY id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.User, 0, 8)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DefaultAdminNeedsPasswordChange reports whether the primary admin account still requires password rotation.
func (s *Store) DefaultAdminNeedsPasswordChange(ctx context.Context) (bool, error) {
	var mustChange int
	err := s.db.QueryRowContext(ctx, `
		SELECT must_change_password FROM users WHERE role = 'ADMIN' ORDER BY id ASC LIMIT 1;
	`).Scan(&mustChange)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return mustChange != 0, err
}

// CreateUser creates a new individual staff account enforcing strong password policy and unique username.
func (s *Store) CreateUser(ctx context.Context, in domain.CreateUserInput, actor domain.User, ipAddr string) (domain.User, error) {
	username := normalizeUsername(in.Username)
	if len(username) < 3 || len(username) > 32 || !isValidUsername(username) {
		return domain.User{}, fmt.Errorf("%w: username must be 3..32 lowercase letters, digits, '_', '-', or '.'", domain.ErrInvalidInput)
	}
	displayName := sanitizePlainText(in.DisplayName, 64)
	if displayName == "" {
		displayName = username
	}
	role, err := domain.ValidateUserRole(in.Role)
	if err != nil {
		return domain.User{}, err
	}
	if err := domain.ValidateStrongPassword(username, in.Password); err != nil {
		return domain.User{}, err
	}
	hash, err := hashAdminPassword(in.Password)
	if err != nil {
		return domain.User{}, err
	}

	now := s.nowUTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO users (
			username, display_name, role, password_hash, active, must_change_password,
			password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, 1, 1, 1, 0, '', '', ?, ?);
	`, username, displayName, string(role), hash, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.User{}, fmt.Errorf("%w: %s", domain.ErrDuplicateUsername, username)
		}
		return domain.User{}, err
	}
	id, _ := res.LastInsertId()

	if err := insertSystemAuditTx(ctx, tx, domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "USER_CREATED",
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", id),
		Detail:        fmt.Sprintf("username=%s role=%s", username, role),
		IPAddr:        ipAddr,
		CreatedAt:     now,
	}); err != nil {
		return domain.User{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, id)
}

// UpdateUser updates display name, role, and active status while preventing removal of the last active ADMIN.
func (s *Store) UpdateUser(ctx context.Context, id int64, in domain.UpdateUserInput, actor domain.User, ipAddr string) (domain.User, error) {
	role, err := domain.ValidateUserRole(in.Role)
	if err != nil {
		return domain.User{}, err
	}
	displayName := sanitizePlainText(in.DisplayName, 64)
	if displayName == "" {
		return domain.User{}, fmt.Errorf("%w: display_name is required", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanUser(tx.QueryRowContext(ctx, `
		SELECT id, username, display_name, role, active, must_change_password,
		       password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM users WHERE id = ?;
	`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, err
	}

	if existing.Role == domain.RoleAdmin && existing.Active && (role != domain.RoleAdmin || !in.Active) {
		var otherAdmins int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM users WHERE role = 'ADMIN' AND active = 1 AND id != ?;
		`, id).Scan(&otherAdmins); err != nil {
			return domain.User{}, err
		}
		if otherAdmins == 0 {
			return domain.User{}, fmt.Errorf("%w: cannot deactivate or demote the last active administrator", domain.ErrInvalidInput)
		}
	}

	now := s.nowUTC()
	bumpVer := 0
	if !in.Active || existing.Role != role {
		bumpVer = 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET display_name = ?, role = ?, active = ?, password_version = password_version + ?, updated_at = ?
		WHERE id = ?;
	`, displayName, string(role), boolToInt(in.Active), bumpVer, now, id); err != nil {
		return domain.User{}, err
	}

	if err := insertSystemAuditTx(ctx, tx, domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "USER_UPDATED",
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", id),
		Detail:        fmt.Sprintf("username=%s role=%s->%s active=%v->%v", existing.Username, existing.Role, role, existing.Active, in.Active),
		IPAddr:        ipAddr,
		CreatedAt:     now,
	}); err != nil {
		return domain.User{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, id)
}

// ChangeUserPassword validates currentPassword, enforces strong password policy, clears must_change_password,
// and increments password_version to invalidate all other sessions for that account.
func (s *Store) ChangeUserPassword(ctx context.Context, userID int64, currentPassword, newPassword, ipAddr string) (domain.User, error) {
	var username, role, storedHash string
	err := s.db.QueryRowContext(ctx, `
		SELECT username, role, password_hash FROM users WHERE id = ? AND active = 1;
	`, userID).Scan(&username, &role, &storedHash)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, err
	}

	if !verifyAdminPassword(currentPassword, storedHash) {
		return domain.User{}, fmt.Errorf("%w: current password is incorrect", domain.ErrUnauthorized)
	}
	if err := domain.ValidateStrongPassword(username, newPassword); err != nil {
		return domain.User{}, err
	}
	newHash, err := hashAdminPassword(newPassword)
	if err != nil {
		return domain.User{}, err
	}

	now := s.nowUTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET password_hash = ?, must_change_password = 0, password_version = password_version + 1,
		    failed_login_count = 0, locked_until = '', updated_at = ?
		WHERE id = ?;
	`, newHash, now, userID); err != nil {
		return domain.User{}, err
	}

	if err := insertSystemAuditTx(ctx, tx, domain.SystemAuditEvent{
		ActorUserID:   userID,
		ActorUsername: username,
		ActorRole:     role,
		Action:        "PASSWORD_CHANGED",
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", userID),
		Detail:        "password rotated; other sessions revoked",
		IPAddr:        ipAddr,
		CreatedAt:     now,
	}); err != nil {
		return domain.User{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, userID)
}

// ResetUserPassword lets an ADMIN set a temporary strong password and force rotation on next login.
func (s *Store) ResetUserPassword(ctx context.Context, targetID int64, tempPassword string, actor domain.User, ipAddr string) (domain.User, error) {
	target, err := s.GetUser(ctx, targetID)
	if err != nil {
		return domain.User{}, err
	}
	if err := domain.ValidateStrongPassword(target.Username, tempPassword); err != nil {
		return domain.User{}, err
	}
	newHash, err := hashAdminPassword(tempPassword)
	if err != nil {
		return domain.User{}, err
	}

	now := s.nowUTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET password_hash = ?, must_change_password = 1, password_version = password_version + 1,
		    failed_login_count = 0, locked_until = '', updated_at = ?
		WHERE id = ?;
	`, newHash, now, targetID); err != nil {
		return domain.User{}, err
	}

	if err := insertSystemAuditTx(ctx, tx, domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PASSWORD_RESET",
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", targetID),
		Detail:        fmt.Sprintf("reset password for %s; forced rotation enabled", target.Username),
		IPAddr:        ipAddr,
		CreatedAt:     now,
	}); err != nil {
		return domain.User{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, targetID)
}

// LogSystemAudit appends an immutable security/administrative audit entry.
func (s *Store) LogSystemAudit(ctx context.Context, ev domain.SystemAuditEvent) error {
	if ev.CreatedAt == "" {
		ev.CreatedAt = s.nowUTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO system_audit_events (
			actor_user_id, actor_username, actor_role, action, target_type, target_id, detail, ip_addr, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
	`,
		ev.ActorUserID,
		normalizeActor(ev.ActorUsername, "system"),
		sanitizePlainText(ev.ActorRole, 24),
		sanitizePlainText(ev.Action, 48),
		sanitizePlainText(ev.TargetType, 32),
		sanitizePlainText(ev.TargetID, 64),
		sanitizePlainText(ev.Detail, 320),
		sanitizePlainText(ev.IPAddr, 64),
		ev.CreatedAt,
	)
	return err
}

func insertSystemAuditTx(ctx context.Context, tx *sql.Tx, ev domain.SystemAuditEvent) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO system_audit_events (
			actor_user_id, actor_username, actor_role, action, target_type, target_id, detail, ip_addr, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
	`,
		ev.ActorUserID,
		normalizeActor(ev.ActorUsername, "system"),
		sanitizePlainText(ev.ActorRole, 24),
		sanitizePlainText(ev.Action, 48),
		sanitizePlainText(ev.TargetType, 32),
		sanitizePlainText(ev.TargetID, 64),
		sanitizePlainText(ev.Detail, 320),
		sanitizePlainText(ev.IPAddr, 64),
		ev.CreatedAt,
	)
	return err
}

// ListSystemAudit returns the most recent security, administrative, and inventory audit events.
func (s *Store) ListSystemAudit(ctx context.Context, limit int) ([]domain.SystemAuditEvent, error) {
	if limit <= 0 || limit > 250 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, actor_user_id, actor_username, actor_role, action, target_type, target_id, detail, ip_addr, created_at
		FROM system_audit_events ORDER BY id DESC LIMIT ?;
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.SystemAuditEvent, 0, limit)
	for rows.Next() {
		var ev domain.SystemAuditEvent
		if err := rows.Scan(
			&ev.ID, &ev.ActorUserID, &ev.ActorUsername, &ev.ActorRole,
			&ev.Action, &ev.TargetType, &ev.TargetID, &ev.Detail, &ev.IPAddr, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func scanUser(r rowScanner) (domain.User, error) {
	var u domain.User
	var role string
	var active, mustChange int
	err := r.Scan(
		&u.ID, &u.Username, &u.DisplayName, &role, &active, &mustChange,
		&u.PasswordVersion, &u.FailedLoginCount, &u.LockedUntil, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	u.Role = domain.UserRole(role)
	u.Active = active != 0
	u.MustChangePassword = mustChange != 0
	return u, err
}

func normalizeUsername(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func isValidUsername(u string) bool {
	for _, r := range u {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}
