package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"regionio/internal/world"
)

func TestMustBlockStateID(t *testing.T) {
	for _, name := range []string{
		"minecraft:stone",
		"minecraft:deepslate",
		"minecraft:terracotta",
		"minecraft:red_terracotta",
	} {
		want, ok := world.DefaultBlockStateID(name)
		if !ok {
			t.Fatalf("expected %q to exist in block registry", name)
		}
		if got := mustBlockStateID(name); got != want {
			t.Errorf("mustBlockStateID(%q) = %d, want %d", name, got, want)
		}
	}

	t.Run("unknown block panics", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected panic for unknown block name, got nil")
			}
			msg := fmt.Sprint(r)
			if !strings.Contains(msg, "unknown block") {
				t.Fatalf("unexpected panic message: %q", msg)
			}
		}()
		mustBlockStateID("minecraft:definitely_not_a_real_block")
	})
}

func TestGlyph(t *testing.T) {
	tests := []struct {
		name  string
		state uint16
		want  string
	}{
		{"air", world.StateAir, "."},
		{"water", world.StateWater, "~"},
		{"lava", world.StateLava, "!"},
		{"stone", world.StateStone, "#"},
		{"dirt", world.StateDirt, "d"},
		{"grass", world.StateGrass, "g"},
		{"sand", world.StateSand, "s"},
		{"bedrock", world.StateBedrock, "B"},
		{"oak_log", world.StateOakLog, "L"},
		{"oak_leaf", world.StateOakLeaf, "o"},
		{"unknown", mustBlockStateID("minecraft:deepslate"), "?"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := glyph(tc.state); got != tc.want {
				t.Errorf("glyph(%d) = %q, want %q", tc.state, got, tc.want)
			}
		})
	}
}

func TestIsInland(t *testing.T) {
	t.Run("empty air chunk is not inland", func(t *testing.T) {
		c := world.NewChunk(0, 0, 0)
		if isInland(c) {
			t.Fatal("empty chunk should not be inland")
		}
	})

	t.Run("ocean chunk topped with water at sea level is not inland", func(t *testing.T) {
		c := world.NewChunk(0, 0, 0)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				c.SetBlock(lx, 40, lz, world.StateStone)
				c.SetBlock(lx, world.SeaLevel, lz, world.StateWater)
			}
		}
		if isInland(c) {
			t.Fatal("water-capped ocean chunk should not be inland")
		}
	})

	t.Run("solid land chunk above sea level is inland", func(t *testing.T) {
		c := world.NewChunk(0, 0, 0)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				c.SetBlock(lx, world.SeaLevel+2, lz, world.StateGrass)
			}
		}
		if !isInland(c) {
			t.Fatal("land chunk above sea level should be inland")
		}
	})

	t.Run("threshold boundary 48 vs 49 sampled columns", func(t *testing.T) {
		makeWithCols := func(n int) *world.Chunk {
			c := world.NewChunk(0, 0, 0)
			placed := 0
			for lx := 0; lx < 16; lx += 2 {
				for lz := 0; lz < 16; lz += 2 {
					if placed < n {
						c.SetBlock(lx, world.SeaLevel, lz, world.StateStone)
						placed++
					} else {
						c.SetBlock(lx, world.SeaLevel, lz, world.StateWater)
					}
				}
			}
			return c
		}
		if isInland(makeWithCols(48)) {
			t.Error("48/64 above-sea columns should not be inland (requires > 48)")
		}
		if !isInland(makeWithCols(49)) {
			t.Error("49/64 above-sea columns should be inland")
		}
	})
}

func TestWriteCrossSection(t *testing.T) {
	c := world.NewChunk(0, 0, 0)
	// Populate a known strip at z=8 across x=0..15 for specific Y levels.
	for lx := 0; lx < 16; lx++ {
		c.SetBlock(lx, 40, 8, world.StateStone)
		c.SetBlock(lx, 62, 8, world.StateWater)
		c.SetBlock(lx, 63, 8, world.StateGrass)
	}
	c.SetBlock(0, 64, 8, world.StateOakLog)
	c.SetBlock(1, 64, 8, world.StateOakLeaf)
	c.SetBlock(2, 64, 8, world.StateSand)
	c.SetBlock(3, 64, 8, world.StateDirt)
	c.SetBlock(4, 64, 8, world.StateLava)
	c.SetBlock(5, 64, 8, world.StateBedrock)
	// Off-slice block at z=7 should not affect z=8 output.
	c.SetBlock(0, 130, 7, world.StateStone)

	var buf bytes.Buffer
	writeCrossSection(&buf, c)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")

	// y=130 down to y=40 inclusive -> 91 rows.
	if len(lines) != 91 {
		t.Fatalf("writeCrossSection emitted %d lines, want 91", len(lines))
	}
	if lines[0] != " 130 ................" {
		t.Errorf("top row (y=130) = %q, want %q", lines[0], " 130 ................")
	}
	// y=64 is at index 130-64 = 66
	if lines[130-64] != "  64 Losd!B.........." {
		t.Errorf("y=64 row = %q, want %q", lines[130-64], "  64 Losd!B..........")
	}
	if lines[130-63] != "  63 gggggggggggggggg" {
		t.Errorf("y=63 row = %q, want %q", lines[130-63], "  63 gggggggggggggggg")
	}
	if lines[130-62] != "  62 ~~~~~~~~~~~~~~~~" {
		t.Errorf("y=62 row = %q, want %q", lines[130-62], "  62 ~~~~~~~~~~~~~~~~")
	}
	if lines[90] != "  40 ################" {
		t.Errorf("bottom row (y=40) = %q, want %q", lines[90], "  40 ################")
	}
}

func TestWriteSorted(t *testing.T) {
	var buf bytes.Buffer
	writeSorted(&buf, map[string]int{
		"minecraft:plains": 10,
		"minecraft:desert": 25,
		"minecraft:taiga":  10,
		"minecraft:forest": 5,
	})
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4:\n%s", len(lines), buf.String())
	}
	wantPrefixes := []string{
		"  minecraft:desert",
		"  minecraft:plains",
		"  minecraft:taiga",
		"  minecraft:forest",
	}
	wantCounts := []string{" 25", " 10", " 10", " 5"}
	for i := range wantPrefixes {
		if !strings.HasPrefix(lines[i], wantPrefixes[i]) || !strings.HasSuffix(lines[i], wantCounts[i]) {
			t.Errorf("line[%d] = %q, want prefix %q and suffix %q", i, lines[i], wantPrefixes[i], wantCounts[i])
		}
	}
}

func TestWriteSortedU(t *testing.T) {
	var buf bytes.Buffer
	writeSortedU(&buf, map[uint16]int{
		world.StateStone: 100,
		world.StateGrass: 40,
		world.StateDirt:  40,
	})
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], world.BlockName(world.StateStone)) || !strings.HasSuffix(lines[0], " 100") {
		t.Errorf("first line = %q, want stone with count 100", lines[0])
	}
	// Tied counts (40) should sort deterministically by ascending block state ID.
	firstTied, secondTied := world.StateGrass, world.StateDirt
	if secondTied < firstTied {
		firstTied, secondTied = secondTied, firstTied
	}
	if !strings.Contains(lines[1], world.BlockName(firstTied)) || !strings.HasSuffix(lines[1], " 40") {
		t.Errorf("second line = %q, want %s with count 40", lines[1], world.BlockName(firstTied))
	}
	if !strings.Contains(lines[2], world.BlockName(secondTied)) || !strings.HasSuffix(lines[2], " 40") {
		t.Errorf("third line = %q, want %s with count 40", lines[2], world.BlockName(secondTied))
	}
}
