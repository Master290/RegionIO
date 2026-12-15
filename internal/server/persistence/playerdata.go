package persistence

import (
	"os"
	"path/filepath"

	"regionio/internal/world"
)

// PlayerDataFilePath returns `<worldDir>/playerdata/<uuid>.dat`, or "" if worldDir is empty.
func PlayerDataFilePath(worldDir string, uuid [16]byte) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "playerdata", world.FormatPlayerUUID(uuid)+".dat")
}

// PlayerAdvancementsFilePath returns `<worldDir>/advancements/<uuid>.json`, or "" if worldDir is empty.
func PlayerAdvancementsFilePath(worldDir string, uuid [16]byte) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "advancements", world.FormatPlayerUUID(uuid)+".json")
}

// PlayerStatsFilePath returns `<worldDir>/stats/<uuid>.json`, or "" if worldDir is empty.
func PlayerStatsFilePath(worldDir string, uuid [16]byte) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "stats", world.FormatPlayerUUID(uuid)+".json")
}

// SavePlayerDataFile marshals data as vanilla playerdata NBT and writes it
// atomically to `<worldDir>/playerdata/<uuid>.dat`.
func SavePlayerDataFile(worldDir string, uuid [16]byte, data world.PlayerData) error {
	target := PlayerDataFilePath(worldDir, uuid)
	if target == "" {
		return nil
	}
	encoded, err := world.MarshalPlayerDataNBT(data)
	if err != nil {
		return err
	}
	return WriteFileAtomic(target, encoded, 0o644)
}

// LoadPlayerDataFile reads and decodes `<worldDir>/playerdata/<uuid>.dat`.
// Returns (zero, false, nil) if worldDir is empty or the file does not exist.
func LoadPlayerDataFile(worldDir string, uuid [16]byte) (world.PlayerData, bool, error) {
	target := PlayerDataFilePath(worldDir, uuid)
	if target == "" {
		return world.PlayerData{}, false, nil
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return world.PlayerData{}, false, nil
		}
		return world.PlayerData{}, false, err
	}
	pd, err := world.UnmarshalPlayerDataNBT(raw)
	if err != nil {
		return world.PlayerData{}, false, err
	}
	return pd, true, nil
}
