package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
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

// BackupEntry describes one local SQLite backup file stored under <db-dir>/backups/.
type BackupEntry struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"` // auto, manual
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
	SHA256     string `json:"sha256"`
}

// RestoreReport summarizes a verified offline database restoration.
type RestoreReport struct {
	BackupPath       string `json:"backup_path"`
	TargetDBPath     string `json:"target_db_path"`
	PreRestoreBackup string `json:"pre_restore_backup,omitempty"`
	SchemaVersion    int    `json:"schema_version"`
	BackupSHA256     string `json:"backup_sha256"`
	RestoredAtUTC    string `json:"restored_at_utc"`
}

func (s *Store) isDiskBacked() bool {
	return s.dbPath != "" && s.dbPath != ":memory:" && !strings.HasPrefix(s.dbPath, "file:")
}

// BackupDir returns the local backups directory beside the active SQLite database.
func (s *Store) BackupDir() string {
	if !s.isDiskBacked() {
		return ""
	}
	return filepath.Join(filepath.Dir(s.dbPath), "backups")
}

// ListLocalBackups enumerates local auto and manual SQLite snapshots newest-first.
func (s *Store) ListLocalBackups(_ context.Context) ([]BackupEntry, error) {
	dir := s.BackupDir()
	if dir == "" {
		return []BackupEntry{}, nil
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []BackupEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]BackupEntry, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(dir, e.Name())
		sum, _ := fileSHA256(full)
		kind := "manual"
		if strings.HasPrefix(e.Name(), "agry-auto-") {
			kind = "auto"
		}
		out = append(out, BackupEntry{
			Name:       e.Name(),
			Kind:       kind,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
			SHA256:     sum,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModifiedAt == out[j].ModifiedAt {
			return out[i].Name > out[j].Name
		}
		return out[i].ModifiedAt > out[j].ModifiedAt
	})
	return out, nil
}

// CreateManualBackup creates a verified hot VACUUM INTO snapshot under <db-dir>/backups/.
func (s *Store) CreateManualBackup(ctx context.Context) (BackupEntry, error) {
	if !s.isDiskBacked() {
		return BackupEntry{}, fmt.Errorf("%w: on-disk backups require a file-backed SQLite database", domain.ErrInvalidInput)
	}
	dir := s.BackupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return BackupEntry{}, err
	}
	name := fmt.Sprintf("agry-manual-%s.db", s.nowFn().In(phLocation).Format("20060102-150405"))
	dest := filepath.Join(dir, name)
	if err := s.BackupTo(ctx, dest); err != nil {
		return BackupEntry{}, err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return BackupEntry{}, err
	}
	sum, err := fileSHA256(dest)
	if err != nil {
		return BackupEntry{}, err
	}
	return BackupEntry{
		Name:       name,
		Kind:       "manual",
		SizeBytes:  info.Size(),
		ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		SHA256:     sum,
	}, nil
}

// RestoreFromBackup verifies a candidate SQLite backup BEFORE touching the live database,
// saves a safety snapshot of the existing live database, atomically replaces targetDBPath,
// removes stale WAL/SHM sidecars, and verifies the restored DB passes quick_check.
func RestoreFromBackup(ctx context.Context, backupPath, targetDBPath string) (RestoreReport, error) {
	backupPath = strings.TrimSpace(backupPath)
	targetDBPath = strings.TrimSpace(targetDBPath)
	if backupPath == "" || targetDBPath == "" {
		return RestoreReport{}, fmt.Errorf("%w: backup path and target DB path are required", domain.ErrInvalidInput)
	}
	fi, err := os.Stat(backupPath)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return RestoreReport{}, fmt.Errorf("backup file %q is missing or empty", backupPath)
	}

	// 1. Validate candidate backup integrity, foreign keys, and schema version before modifying live DB.
	schemaVer, err := verifySQLiteFile(ctx, backupPath)
	if err != nil {
		return RestoreReport{}, fmt.Errorf("backup verification failed (live DB untouched): %w", err)
	}
	if schemaVer <= 0 || schemaVer > currentSchemaVersion {
		return RestoreReport{}, fmt.Errorf("unsupported backup schema version %d (supported 1..%d; live DB untouched)", schemaVer, currentSchemaVersion)
	}
	sum, err := fileSHA256(backupPath)
	if err != nil {
		return RestoreReport{}, err
	}

	if err := os.MkdirAll(filepath.Dir(targetDBPath), 0o755); err != nil {
		return RestoreReport{}, fmt.Errorf("create target db dir: %w", err)
	}

	// 2. Preserve existing live database in a timestamped safety copy before overwriting.
	var preRestore string
	if existing, err := os.Stat(targetDBPath); err == nil && !existing.IsDir() && existing.Size() > 0 {
		preRestore = fmt.Sprintf("%s.pre-restore-%s.bak", targetDBPath, time.Now().UTC().Format("20060102-150405"))
		if err := copyFileAtomic(targetDBPath, preRestore); err != nil {
			return RestoreReport{}, fmt.Errorf("create pre-restore safety backup: %w", err)
		}
	}

	// 3. Atomically stage and replace target DB and clear stale WAL/SHM files.
	if err := copyFileAtomic(backupPath, targetDBPath); err != nil {
		return RestoreReport{}, fmt.Errorf("write restored db: %w", err)
	}
	_ = os.Remove(targetDBPath + "-wal")
	_ = os.Remove(targetDBPath + "-shm")

	// 4. Re-open through store.Open to confirm durability pragmas, migrations, and quick_check succeed.
	restoredStore, err := Open(targetDBPath)
	if err != nil {
		return RestoreReport{}, fmt.Errorf("restored database failed startup verification: %w", err)
	}
	defer restoredStore.Close()

	return RestoreReport{
		BackupPath:       backupPath,
		TargetDBPath:     targetDBPath,
		PreRestoreBackup: preRestore,
		SchemaVersion:    schemaVer,
		BackupSHA256:     sum,
		RestoredAtUTC:    time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func verifySQLiteFile(ctx context.Context, path string) (int, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var quick string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&quick); err != nil {
		return 0, fmt.Errorf("PRAGMA quick_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(quick), "ok") {
		return 0, fmt.Errorf("corrupt SQLite file: %s", quick)
	}

	fkRows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return 0, fmt.Errorf("PRAGMA foreign_key_check: %w", err)
	}
	fkIssues := 0
	for fkRows.Next() {
		fkIssues++
	}
	fkRows.Close()
	if fkIssues > 0 {
		return 0, fmt.Errorf("backup contains %d foreign-key constraint violation(s)", fkIssues)
	}

	var ver int
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations;").Scan(&ver); err != nil {
		return 0, fmt.Errorf("missing or unreadable schema_migrations table: %w", err)
	}
	return ver, nil
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp-restore"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
