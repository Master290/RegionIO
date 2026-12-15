package persistence

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"regionio/internal/nbt"
)

// MapDataFilePath returns `<worldDir>/data/map_<mapID>.dat`, or "" if worldDir is empty.
func MapDataFilePath(worldDir string, mapID int32) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "data", fmt.Sprintf("map_%d.dat", mapID))
}

// IDCountsFilePath returns `<worldDir>/data/idcounts.dat`, or "" if worldDir is empty.
func IDCountsFilePath(worldDir string) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "data", "idcounts.dat")
}

// SaveMapNBTFile writes a map_<mapID>.dat gzipped NBT file atomically.
func SaveMapNBTFile(worldDir string, mapID int32, root *nbt.Compound) error {
	path := MapDataFilePath(worldDir, mapID)
	if path == "" || root == nil {
		return nil
	}
	return WriteGzipNBTFileAtomic(path, root, 0o644)
}

// LoadMapNBTFile reads and decodes `<worldDir>/data/map_<mapID>.dat`.
func LoadMapNBTFile(worldDir string, mapID int32) (*nbt.Compound, error) {
	path := MapDataFilePath(worldDir, mapID)
	if path == "" {
		return nil, os.ErrNotExist
	}
	return ReadGzipNBTFile(path)
}

// SaveIDCountsFile writes `<worldDir>/data/idcounts.dat` atomically with lastMapID.
func SaveIDCountsFile(worldDir string, lastMapID int32) error {
	path := IDCountsFilePath(worldDir)
	if path == "" {
		return nil
	}
	idRoot := nbt.NewCompound()
	idRoot.Set("DataVersion", nbt.Int(LevelDatDataVersion))
	idData := nbt.NewCompound()
	idData.Set("map", nbt.Int(lastMapID))
	idRoot.Set("data", idData)
	return WriteGzipNBTFileAtomic(path, idRoot, 0o644)
}

// ListMapFileIDs scans `<worldDir>/data` and returns sorted non-negative map IDs
// for all `map_<id>.dat` files present.
func ListMapFileIDs(worldDir string) ([]int32, error) {
	if worldDir == "" {
		return nil, nil
	}
	dir := filepath.Join(worldDir, "data")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []int32
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, "map_") && strings.HasSuffix(name, ".dat") {
			numStr := strings.TrimSuffix(strings.TrimPrefix(name, "map_"), ".dat")
			if id64, err := strconv.ParseInt(numStr, 10, 32); err == nil && id64 >= 0 {
				ids = append(ids, int32(id64))
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
