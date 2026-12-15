package server

import (
	"os"

	"regionio/internal/server/persistence"
)

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return persistence.WriteFileAtomic(path, data, perm)
}

func writeFileAtomicWithBackup(path, backupPath string, data []byte, perm os.FileMode) error {
	return persistence.WriteFileAtomicWithBackup(path, backupPath, data, perm)
}
