package persistence

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"regionio/internal/nbt"
)

// WriteFileAtomic writes data to path via a crash-safe temp-file -> Chmod ->
// Sync -> Close -> Rename sequence in the target directory so crashes or
// SIGKILL mid-write cannot truncate or corrupt existing persistence files.
//
// Each call uses a unique temporary filename (.<base>.tmp-*) so concurrent
// writers in the same directory never collide, and removes the temporary file
// if any step fails.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return WriteFileAtomicWithBackup(path, "", data, perm)
}

// WriteFileAtomicWithBackup performs the same crash-safe atomic write as
// WriteFileAtomic, rotating any existing file at path to backupPath right
// before moving the synced temporary file into place (used for level.dat ->
// level.dat_old rotation).
func WriteFileAtomicWithBackup(path, backupPath string, data []byte, perm os.FileMode) error {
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
			_ = renameAtomic(path, backupPath)
		}
	}
	if err := renameAtomic(tmpPath, path); err != nil {
		return err
	}
	renamed = true
	return nil
}

// renameAtomic performs os.Rename directly on POSIX platforms. On Windows NTFS,
// concurrent MoveFileExW replacements or concurrent readers of dst can
// transiently return ERROR_ACCESS_DENIED / ERROR_SHARING_VIOLATION; retry
// briefly unless dst is an existing directory.
func renameAtomic(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	if info, statErr := os.Stat(dst); statErr == nil && info.IsDir() {
		return err
	}
	backoff := time.Millisecond
	for attempt := 0; attempt < 40; attempt++ {
		if !isTransientWindowsRenameErr(err) {
			return err
		}
		time.Sleep(backoff)
		if backoff < 20*time.Millisecond {
			backoff *= 2
			if backoff > 20*time.Millisecond {
				backoff = 20 * time.Millisecond
			}
		}
		err = os.Rename(src, dst)
		if err == nil {
			return nil
		}
		if info, statErr := os.Stat(dst); statErr == nil && info.IsDir() {
			return err
		}
	}
	return err
}

func isTransientWindowsRenameErr(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "access is denied") ||
		strings.Contains(msg, "used by another process") ||
		strings.Contains(msg, "sharing violation")
}

// MarshalGzipNBT encodes root as a gzip-compressed named NBT document (with an
// empty root tag name, matching Minecraft vanilla .dat files).
func MarshalGzipNBT(root *nbt.Compound) ([]byte, error) {
	if root == nil {
		root = nbt.NewCompound()
	}
	rawNBT := nbt.MarshalNamed("", root)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(rawNBT); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// UnmarshalGzipNBT decodes a root NBT compound from either gzip-compressed or
// raw uncompressed NBT bytes (supporting both named and anonymous roots).
func UnmarshalGzipNBT(raw []byte) (*nbt.Compound, error) {
	if len(raw) == 0 {
		return nil, errors.New("persistence: empty NBT payload")
	}
	payload := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("persistence: gunzip NBT: %w", err)
		}
		decompressed, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			return nil, fmt.Errorf("persistence: read gunzipped NBT: %w", err)
		}
		payload = decompressed
	}
	_, tag, err := nbt.UnmarshalNamed(payload)
	if err != nil {
		tag, err = nbt.Unmarshal(payload)
		if err != nil {
			return nil, fmt.Errorf("persistence: decode NBT: %w", err)
		}
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok || comp == nil {
		return nil, errors.New("persistence: NBT root tag is not a compound")
	}
	return comp, nil
}

// WriteGzipNBTFileAtomic atomically writes root as a gzip-compressed named NBT file.
func WriteGzipNBTFileAtomic(path string, root *nbt.Compound, perm os.FileMode) error {
	encoded, err := MarshalGzipNBT(root)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, encoded, perm)
}

// WriteGzipNBTFileAtomicWithBackup atomically writes root as gzip-compressed NBT,
// rotating any existing file at path to backupPath.
func WriteGzipNBTFileAtomicWithBackup(path, backupPath string, root *nbt.Compound, perm os.FileMode) error {
	encoded, err := MarshalGzipNBT(root)
	if err != nil {
		return err
	}
	return WriteFileAtomicWithBackup(path, backupPath, encoded, perm)
}

// ReadGzipNBTFile reads and decodes a gzipped (or raw) NBT compound from path.
func ReadGzipNBTFile(path string) (*nbt.Compound, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return UnmarshalGzipNBT(raw)
}

// WriteJSONFileAtomic marshals v to indented JSON and writes it atomically to path.
func WriteJSONFileAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, data, perm)
}

// ReadJSONFile reads and unmarshals JSON from path into dst.
func ReadJSONFile(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
