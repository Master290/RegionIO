package server

import (
	"path/filepath"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

func TestGeneratorVersionSync(t *testing.T) {
	if RegionIOGenVersion2612 != world.GeneratorVersion {
		t.Fatalf("RegionIOGenVersion2612 = %d, want world.GeneratorVersion (%d)", RegionIOGenVersion2612, world.GeneratorVersion)
	}
	if got := currentWorldGeneratorVersion(); got != world.GeneratorVersion {
		t.Fatalf("currentWorldGeneratorVersion() = %d, want %d", got, world.GeneratorVersion)
	}

	// Verify the on-disk NBT stamp written by world.Store matches both constants.
	tmpDir := t.TempDir()
	st, err := world.NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.SaveChunk(world.NewChunk(0, 0, 0)); err != nil {
		_ = st.Close()
		t.Fatalf("SaveChunk: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}

	rf, err := world.OpenRegion(filepath.Join(tmpDir, "region"), 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	raw, err := rf.ReadChunk(0, 0)
	if err != nil {
		t.Fatalf("ReadChunk: %v", err)
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed: %v", err)
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok {
		t.Fatalf("chunk NBT root is %T, want *nbt.Compound", tag)
	}
	v, ok := nbtInt32(comp, world.GeneratorVersionTag)
	if !ok {
		t.Fatalf("chunk NBT missing %q", world.GeneratorVersionTag)
	}
	if v != RegionIOGenVersion2612 {
		t.Fatalf("chunk NBT %s = %d, want RegionIOGenVersion2612 (%d)", world.GeneratorVersionTag, v, RegionIOGenVersion2612)
	}
}
