package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (b *Backend) backupDirPath() string {
	dir := strings.TrimSpace(b.backupDir)
	if dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			return abs
		}
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tplink-mcp", "backups")
	}
	return filepath.Join(os.TempDir(), "tplink-mcp-backups")
}

func writeFileAtomic(dir, name string, data []byte, mode os.FileMode) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".backup-*.part")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	_ = os.Chmod(tmpName, mode)
	dest := filepath.Join(dir, name)
	if err := os.Rename(tmpName, dest); err != nil {
		return "", err
	}
	cleanup = false
	return dest, nil
}

// ConfigBackup downloads the router configuration into a local file. With no
// outputPath it uses the backup directory (~/.tplink-mcp/backups by default).
func (b *Backend) ConfigBackup(ctx context.Context, outputPath string, overwrite bool) (map[string]any, error) {
	var abs string
	var err error
	if strings.TrimSpace(outputPath) == "" {
		dir := b.backupDirPath()
		abs = filepath.Join(dir, "config-"+time.Now().Format("20060102-150405.000")+".bin")
	} else {
		abs, err = filepath.Abs(outputPath)
		if err != nil {
			return nil, fmt.Errorf("invalid output path: %w", err)
		}
	}
	if !overwrite {
		if _, statErr := os.Stat(abs); statErr == nil {
			return nil, fmt.Errorf("output file already exists: %s (set overwrite=true to replace it)", abs)
		}
	}
	backup, err := b.client.BackupConfig(ctx)
	if err != nil {
		return nil, err
	}
	if overwrite {
		_ = os.Remove(abs)
	}
	written, err := writeFileAtomic(filepath.Dir(abs), filepath.Base(abs), backup.Data, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot save config backup: %w", err)
	}
	sum := sha256.Sum256(backup.Data)
	return map[string]any{
		"file":            written,
		"bytes":           len(backup.Data),
		"sha256":          hex.EncodeToString(sum[:]),
		"router_filename": backup.Filename,
	}, nil
}

// autoBackup saves a snapshot before a write. When disabled it is a no-op; a
// failure aborts the write so an unrecoverable change is not attempted blindly.
func (b *Backend) autoBackup(ctx context.Context) (string, error) {
	if !b.autoBackupEnabled {
		return "", nil
	}
	dir := filepath.Join(b.backupDirPath(), "auto")
	backup, err := b.client.BackupConfig(ctx)
	if err != nil {
		return "", err
	}
	name := "pre-write-" + time.Now().Format("20060102-150405.000") + ".bin"
	written, err := writeFileAtomic(dir, name, backup.Data, 0o600)
	if err != nil {
		return "", err
	}
	pruneAutoBackups(dir, 30)
	return written, nil
}

func pruneAutoBackups(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasPrefix(name, "pre-write-") && strings.HasSuffix(name, ".bin") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for len(names) > keep {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

// ConfigRestore uploads a previously saved .bin to the router. It first saves
// a snapshot of the current configuration and requires an explicit phrase.
func (b *Backend) ConfigRestore(ctx context.Context, backupPath, confirmation string) (map[string]any, error) {
	if !b.allowWrite {
		return nil, errors.New("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable config_restore")
	}
	if !b.allowRestore {
		return nil, errors.New("configuration restore is disabled; start the server with TPLINK_MCP_ALLOW_RESTORE=true to enable config_restore")
	}
	if strings.TrimSpace(confirmation) != "RESTORE-CONFIG" {
		return nil, errors.New(`confirmation must be exactly "RESTORE-CONFIG" to restore the router configuration`)
	}
	path := strings.TrimSpace(backupPath)
	if path == "" {
		return nil, errors.New("backup_path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("invalid backup path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("cannot read backup file: %w", err)
	}
	if info.IsDir() {
		return nil, errors.New("backup_path must point to a file, not a directory")
	}
	if info.Size() == 0 {
		return nil, errors.New("backup file is empty")
	}
	if info.Size() > 64<<20 {
		return nil, errors.New("backup file exceeds the supported 64 MiB limit")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("cannot read backup file: %w", err)
	}

	// Always keep a snapshot of the current configuration before overwriting it.
	current, err := b.client.BackupConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not save a safety backup of the current configuration; restore aborted: %w", err)
	}
	dir := filepath.Join(b.backupDirPath(), "pre-restore")
	preName := "pre-restore-" + time.Now().Format("20060102-150405.000") + ".bin"
	preBackup, err := writeFileAtomic(dir, preName, current.Data, 0o600)
	if err != nil {
		return nil, fmt.Errorf("could not save a safety backup of the current configuration; restore aborted: %w", err)
	}

	result, err := b.client.RestoreConfig(ctx, data, filepath.Base(abs))
	if err != nil {
		return nil, fmt.Errorf("configuration restore request failed (the router may be rebooting): %w", err)
	}
	return map[string]any{
		"restored_from":      abs,
		"pre_restore_backup": preBackup,
		"result":             result,
		"note":               "the router will reboot to apply the restored configuration; the MCP connection may drop",
	}, nil
}
