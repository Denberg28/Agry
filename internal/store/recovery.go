package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Power-Interruption Fail-Safe, Integrity Self-Check & Auto-Backup
// Protects offline agricultural POS data against sudden brownouts, disk glitches,
// and mid-upgrade interruptions via startup quick_check, atomic VACUUM INTO snapshots,
// and rotating daily local backups.
const maxAutoBackupRetention = 7

func (s *Store) isDiskBacked() bool {
	return s.dbPath != "" && s.dbPath != ":memory:" && !strings.HasPrefix(s.dbPath, "file:")
}

// verifyStartupIntegrity runs SQLite PRAGMA quick_check immediately on Open() so
// page corruption after a hard power cut fails loudly rather than corrupting sales.
func (s *Store) verifyStartupIntegrity(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&result); err != nil {
		return fmt.Errorf("sqlite startup quick_check failed: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(result), "ok") {
		return fmt.Errorf("sqlite database corruption detected on startup: %s (restore latest backup from backups/ folder)", result)
	}
	return nil
}

// createPreMigrationBackup creates a standalone snapshot beside the DB before upgrading schema versions.
func (s *Store) createPreMigrationBackup(ctx context.Context, fromVer, toVer int) error {
	if !s.isDiskBacked() {
		return nil
	}
	dest := fmt.Sprintf("%s.pre-v%d-to-v%d.bak", s.dbPath, fromVer, toVer)
	return s.BackupTo(ctx, dest)
}

// ensureDailyAutoBackup writes one verified atomic SQLite snapshot per day into
// <db-dir>/backups/agry-auto-YYYY-MM-DD.db and retains the latest 7 daily snapshots.
func (s *Store) ensureDailyAutoBackup(ctx context.Context) error {
	if !s.isDiskBacked() {
		return nil
	}
	backupDir := filepath.Join(filepath.Dir(s.dbPath), "backups")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(backupDir, fmt.Sprintf("agry-auto-%s.db", s.businessDate()))
	if info, err := os.Stat(target); err == nil && info.Size() > 0 {
		return nil
	}
	if err := s.BackupTo(ctx, target); err != nil {
		return err
	}
	pruneOldBackups(backupDir, maxAutoBackupRetention)
	return nil
}

func pruneOldBackups(backupDir string, keep int) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "agry-auto-") && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names)
	for _, old := range names[:len(names)-keep] {
		_ = os.Remove(filepath.Join(backupDir, old))
	}
}

// VerifyIntegrity runs a full SQLite PRAGMA integrity_check and foreign_key_check,
// reports WAL durability settings, and inspects the local automatic backup folder.
func (s *Store) VerifyIntegrity(ctx context.Context) (domain.DBIntegrityReport, error) {
	rep := domain.DBIntegrityReport{
		CheckedAtUTC: time.Now().UTC().Format(time.RFC3339),
	}

	// Full B-tree & page checksum verification.
	rows, err := s.db.QueryContext(ctx, "PRAGMA integrity_check;")
	if err != nil {
		return rep, fmt.Errorf("integrity_check query: %w", err)
	}
	var messages []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			rows.Close()
			return rep, err
		}
		messages = append(messages, strings.TrimSpace(msg))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rep.IntegrityCheck = strings.Join(messages, "; ")

	// Foreign-key consistency verification across orders, items, audit, and stock movements.
	fkRows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return rep, fmt.Errorf("foreign_key_check query: %w", err)
	}
	for fkRows.Next() {
		var tbl, parent string
		var rowid, fkid any
		_ = fkRows.Scan(&tbl, &rowid, &parent, &fkid)
		rep.ForeignKeyIssues++
	}
	fkRows.Close()

	_ = s.db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&rep.JournalMode)
	_ = s.db.QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&rep.SynchronousMode)
	_ = s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations;").Scan(&rep.SchemaVersion)

	if s.isDiskBacked() {
		if fi, err := os.Stat(s.dbPath); err == nil {
			rep.DBSizeBytes = fi.Size()
		}
		if fi, err := os.Stat(s.dbPath + "-wal"); err == nil {
			rep.WALSizeBytes = fi.Size()
		}
		backupDir := filepath.Join(filepath.Dir(s.dbPath), "backups")
		if entries, err := os.ReadDir(backupDir); err == nil {
			var names []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasPrefix(e.Name(), "agry-auto-") && strings.HasSuffix(e.Name(), ".db") {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			rep.AutoBackupCount = len(names)
			if len(names) > 0 {
				rep.LatestAutoBackup = names[len(names)-1]
			}
		}
	}

	if !strings.EqualFold(rep.JournalMode, "wal") && s.isDiskBacked() {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("journal_mode is %q instead of WAL", rep.JournalMode))
	}
	if rep.SynchronousMode < 2 {
		rep.Warnings = append(rep.Warnings, "synchronous mode is below FULL (2)")
	}
	if rep.ForeignKeyIssues > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d foreign-key issue(s) found", rep.ForeignKeyIssues))
	}
	rep.OK = strings.EqualFold(rep.IntegrityCheck, "ok") && rep.ForeignKeyIssues == 0
	return rep, nil
}

// sanitizePlainText strips control characters and clamps length while preserving valid UTF-8.
func sanitizePlainText(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if !utf8.ValidString(cleaned) {
		cleaned = strings.ToValidUTF8(cleaned, "")
	}
	return trimMax(cleaned, maxRunes)
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
