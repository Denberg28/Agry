package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Local Admin Account Credentials
// Default admin login is username "admin" / password "admin" so operators can
// manage products offline out of the box and change the password from the UI.
// Stored as PBKDF2-HMAC-SHA256 in the existing settings table (no schema change).
const (
	DefaultAdminUsername = "admin"
	DefaultAdminPassword = "admin"

	adminKeyUsername     = "admin_username"
	adminKeyPasswordHash = "admin_password_hash"
	adminKeyUsingDefault = "admin_using_default"

	adminHashPrefix     = "pbkdf2-sha256"
	adminHashIterations = 60000
	adminSaltBytes      = 16
	adminKeyBytes       = 32
	minAdminPasswordLen = 4
	maxAdminPasswordLen = 128
)

// ensureDefaultAdminAccount seeds hashed admin/admin credentials once if absent.
func (s *Store) ensureDefaultAdminAccount(ctx context.Context) error {
	var existing string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?;", adminKeyPasswordHash).Scan(&existing)
	if err == nil && strings.TrimSpace(existing) != "" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	hashed, err := hashAdminPassword(DefaultAdminPassword)
	if err != nil {
		return fmt.Errorf("hash default admin password: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := [][2]string{
		{adminKeyUsername, DefaultAdminUsername},
		{adminKeyPasswordHash, hashed},
		{adminKeyUsingDefault, "true"},
	}
	for _, kv := range pairs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, kv[0], kv[1]); err != nil {
			return fmt.Errorf("seed admin setting %s: %w", kv[0], err)
		}
	}
	return tx.Commit()
}

// AdminInfo returns the configured admin username and whether the default password is still active.
func (s *Store) AdminInfo(ctx context.Context) (username string, usingDefault bool, err error) {
	username = DefaultAdminUsername
	usingDefault = true

	rows, err := s.db.QueryContext(ctx, `
		SELECT key, value FROM settings WHERE key IN (?, ?);
	`, adminKeyUsername, adminKeyUsingDefault)
	if err != nil {
		return username, usingDefault, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return username, usingDefault, err
		}
		switch k {
		case adminKeyUsername:
			if strings.TrimSpace(v) != "" {
				username = strings.TrimSpace(v)
			}
		case adminKeyUsingDefault:
			if parsed, pErr := strconv.ParseBool(strings.TrimSpace(v)); pErr == nil {
				usingDefault = parsed
			}
		}
	}
	return username, usingDefault, rows.Err()
}

// VerifyAdminCredentials checks username + password using constant-time verification.
func (s *Store) VerifyAdminCredentials(ctx context.Context, username, password string) (valid bool, usingDefault bool, err error) {
	storedUser, storedHash, storedDefault, err := s.loadAdminRecord(ctx)
	if err != nil {
		return false, false, err
	}

	cleanUser := strings.TrimSpace(username)
	userOK := subtle.ConstantTimeCompare([]byte(strings.ToLower(cleanUser)), []byte(strings.ToLower(storedUser))) == 1
	passOK := verifyAdminPassword(password, storedHash)
	if !userOK || !passOK {
		return false, storedDefault, nil
	}
	return true, storedDefault, nil
}

// ChangeAdminPassword validates the current password and atomically saves a new hashed password.
func (s *Store) ChangeAdminPassword(ctx context.Context, currentPassword, newPassword string) error {
	_, storedHash, _, err := s.loadAdminRecord(ctx)
	if err != nil {
		return err
	}
	if !verifyAdminPassword(currentPassword, storedHash) {
		return fmt.Errorf("%w: current admin password is incorrect", domain.ErrUnauthorized)
	}
	if len(newPassword) < minAdminPasswordLen || len(newPassword) > maxAdminPasswordLen || strings.TrimSpace(newPassword) == "" {
		return fmt.Errorf("%w: new password must be %d..%d characters", domain.ErrInvalidInput, minAdminPasswordLen, maxAdminPasswordLen)
	}

	newHash, err := hashAdminPassword(newPassword)
	if err != nil {
		return fmt.Errorf("hash new admin password: %w", err)
	}
	usingDefault := strconv.FormatBool(newPassword == DefaultAdminPassword)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, kv := range [][2]string{
		{adminKeyPasswordHash, newHash},
		{adminKeyUsingDefault, usingDefault},
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, kv[0], kv[1]); err != nil {
			return fmt.Errorf("update admin setting %s: %w", kv[0], err)
		}
	}
	return tx.Commit()
}

func (s *Store) loadAdminRecord(ctx context.Context) (username, hash string, usingDefault bool, err error) {
	username = DefaultAdminUsername
	usingDefault = true

	rows, err := s.db.QueryContext(ctx, `
		SELECT key, value FROM settings WHERE key IN (?, ?, ?);
	`, adminKeyUsername, adminKeyPasswordHash, adminKeyUsingDefault)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return "", "", false, err
		}
		switch k {
		case adminKeyUsername:
			if strings.TrimSpace(v) != "" {
				username = strings.TrimSpace(v)
			}
		case adminKeyPasswordHash:
			hash = strings.TrimSpace(v)
		case adminKeyUsingDefault:
			if parsed, pErr := strconv.ParseBool(strings.TrimSpace(v)); pErr == nil {
				usingDefault = parsed
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, err
	}
	if hash == "" {
		if err := s.ensureDefaultAdminAccount(ctx); err != nil {
			return "", "", false, err
		}
		return s.loadAdminRecord(ctx)
	}
	return username, hash, usingDefault, nil
}

// Store — Pure-Go PBKDF2-HMAC-SHA256 Password Hashing
// Zero external dependencies so agry.exe stays a single static binary.
func hashAdminPassword(password string) (string, error) {
	salt := make([]byte, adminSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	derived := pbkdf2HMACSHA256([]byte(password), salt, adminHashIterations, adminKeyBytes)
	return fmt.Sprintf("%s$%d$%s$%s",
		adminHashPrefix,
		adminHashIterations,
		hex.EncodeToString(salt),
		hex.EncodeToString(derived),
	), nil
}

func verifyAdminPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != adminHashPrefix {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 1000 || iters > 1_000_000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := hex.DecodeString(parts[3])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual := pbkdf2HMACSHA256([]byte(password), salt, iters, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// pbkdf2HMACSHA256 implements RFC 2898 PBKDF2 using Go's standard library HMAC-SHA256.
func pbkdf2HMACSHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)
	var blockIdx [4]byte

	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)

		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
