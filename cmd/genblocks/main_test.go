package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const sampleBlocksJSON = `{
  "minecraft:stone": {
    "states": [
      {"id": 1, "default": true}
    ]
  },
  "minecraft:air": {
    "states": [
      {"id": 0, "default": true}
    ]
  },
  "minecraft:oak_log": {
    "states": [
      {"id": 136},
      {"id": 137, "default": true},
      {"id": 138}
    ]
  },
  "minecraft:deepslate": {
    "states": [
      {"id": 23415},
      {"id": 23416, "default": true},
      {"id": 23417}
    ]
  },
  "minecraft:water": {
    "states": [
      {"id": 80, "default": true},
      {"id": 81}
    ]
  }
}`

func TestGenerateBlocksDeterministicAndValidGo(t *testing.T) {
	var first bytes.Buffer
	if err := generateBlocks(strings.NewReader(sampleBlocksJSON), &first); err != nil {
		t.Fatalf("generateBlocks: %v", err)
	}
	want := first.String()

	// Verify byte-for-byte determinism across repeated runs.
	for i := 0; i < 20; i++ {
		var next bytes.Buffer
		if err := generateBlocks(strings.NewReader(sampleBlocksJSON), &next); err != nil {
			t.Fatalf("run %d: generateBlocks: %v", i, err)
		}
		if next.String() != want {
			t.Fatalf("run %d produced non-deterministic output:\ngot:\n%s\nwant:\n%s", i, next.String(), want)
		}
	}

	// Verify valid Go syntax and sorted entries via go/parser.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "generated_blocks.go", want, parser.ParseComments)
	if err != nil {
		t.Fatalf("output is not valid Go: %v\n%s", err, want)
	}
	if file.Name.Name != "worldgen" {
		t.Fatalf("package name = %q, want %q", file.Name.Name, "worldgen")
	}

	var keys []string
	got := make(map[string]int)
	ast.Inspect(file, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		kLit, ok1 := kv.Key.(*ast.BasicLit)
		vLit, ok2 := kv.Value.(*ast.BasicLit)
		if !ok1 || !ok2 {
			t.Fatalf("unexpected map entry AST: %#v", kv)
		}
		k, err := strconv.Unquote(kLit.Value)
		if err != nil {
			t.Fatalf("unquote key %q: %v", kLit.Value, err)
		}
		v, err := strconv.Atoi(vLit.Value)
		if err != nil {
			t.Fatalf("parse value %q: %v", vLit.Value, err)
		}
		keys = append(keys, k)
		got[k] = v
		return false
	})

	wantOrder := []string{
		"minecraft:air",
		"minecraft:deepslate",
		"minecraft:oak_log",
		"minecraft:stone",
		"minecraft:water",
	}
	if len(keys) != len(wantOrder) {
		t.Fatalf("got %d keys (%v), want %d (%v)", len(keys), keys, len(wantOrder), wantOrder)
	}
	for i, wk := range wantOrder {
		if keys[i] != wk {
			t.Fatalf("keys[%d] = %q, want %q (full order: %v)", i, keys[i], wk, keys)
		}
	}

	wantIDs := map[string]int{
		"minecraft:air":       0,
		"minecraft:deepslate": 23416,
		"minecraft:oak_log":   137,
		"minecraft:stone":     1,
		"minecraft:water":     80,
	}
	for k, wid := range wantIDs {
		if got[k] != wid {
			t.Errorf("defaultBlockIDs[%q] = %d, want %d", k, got[k], wid)
		}
	}
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestGenerateBlocksErrors(t *testing.T) {
	t.Run("invalid json", func(t *testing.T) {
		var out bytes.Buffer
		if err := generateBlocks(strings.NewReader("{not json"), &out); err == nil {
			t.Fatal("expected error for invalid JSON, got nil")
		}
	})

	t.Run("out of range state id", func(t *testing.T) {
		for _, raw := range []string{
			`{"minecraft:bad": {"states": [{"id": -1, "default": true}]}}`,
			`{"minecraft:bad": {"states": [{"id": 70000, "default": true}]}}`,
		} {
			var out bytes.Buffer
			if err := generateBlocks(strings.NewReader(raw), &out); err == nil {
				t.Fatalf("expected range error for %s, got nil", raw)
			}
		}
	})

	t.Run("writer failure", func(t *testing.T) {
		wantErr := errors.New("disk full")
		err := generateBlocks(strings.NewReader(sampleBlocksJSON), failingWriter{err: wantErr})
		if !errors.Is(err, wantErr) {
			t.Fatalf("got error %v, want wrapped %v", err, wantErr)
		}
	})
}

func TestGenerateBlocksFile(t *testing.T) {
	dir := t.TempDir()
	inPath := filepath.Join(dir, "blocks.json")
	outPath := filepath.Join(dir, "generated_blocks.go")

	if err := os.WriteFile(inPath, []byte(sampleBlocksJSON), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}

	if err := generateBlocksFile(inPath, outPath); err != nil {
		t.Fatalf("generateBlocksFile: %v", err)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, outPath, data, parser.ParseComments); err != nil {
		t.Fatalf("written file is not valid Go: %v", err)
	}

	t.Run("missing input", func(t *testing.T) {
		if err := generateBlocksFile(filepath.Join(dir, "missing.json"), outPath); err == nil {
			t.Fatal("expected error for missing input file, got nil")
		}
	})

	t.Run("uncreatable output path", func(t *testing.T) {
		badOut := filepath.Join(dir, "no-such-subdir", "generated_blocks.go")
		if err := generateBlocksFile(inPath, badOut); err == nil {
			t.Fatal("expected error for missing output directory, got nil")
		}
	})

	t.Run("bad input does not create output", func(t *testing.T) {
		badIn := filepath.Join(dir, "bad.json")
		untouchedOut := filepath.Join(dir, "untouched.go")
		if err := os.WriteFile(badIn, []byte("not-json"), 0o644); err != nil {
			t.Fatalf("write bad input: %v", err)
		}
		if err := generateBlocksFile(badIn, untouchedOut); err == nil {
			t.Fatal("expected error for bad JSON input, got nil")
		}
		if _, err := os.Stat(untouchedOut); !os.IsNotExist(err) {
			t.Fatalf("expected %s not to be created on decode error, stat err = %v", untouchedOut, err)
		}
	})
}
