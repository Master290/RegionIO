package server

import (
	"io"
	"os"
	"path/filepath"
)

// writeFileAtomic writes data to path via a crash-safe temp-file -> Chmod ->
// Sync -> Close -> Rename sequence in the target directory so crashes or
// SIGKILL mid-write cannot truncate or corrupt existing persistence files.
//
// Each call uses a unique temporary filename (.<base>.tmp-*) so concurrent
// writers in the same directory never collide, and removes the temporary file
// if any step fails.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomicWithBackup(path, "", data, perm)
}

// writeFileAtomicWithBackup performs the same crash-safe atomic write as
// writeFileAtomic, rotating any existing file at path to backupPath right
// before moving the synced temporary file into place (used for level.dat ->
// level.dat_old rotation).
func writeFileAtomicWithBackup(path, backupPath string, data []byte, perm os.FileMode) error {
	if path == "" {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrInvalid}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if len(data) > 0 {
		n, err := tmp.Write(data)
		if err != nil {
			_ = tmp.Close()
			return err
		}
		if n != len(data) {
			_ = tmp.Close()
			return io.ErrShortWrite
		}
	}
	if perm != 0 {
		_ = tmp.Chmod(perm)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if backupPath != "" {
		if _, err := os.Stat(path); err == nil {
			_ = os.Rename(path, backupPath)
		}
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	renamed = true
	return nil
}
