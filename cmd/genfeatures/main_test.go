package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type zipItem struct {
	name    string
	content string
	isDir   bool
	modTime time.Time
}

func buildZipBytes(t *testing.T, items []zipItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, item := range items {
		h := &zip.FileHeader{
			Name:   item.name,
			Method: zip.Deflate,
		}
		if !item.modTime.IsZero() {
			h.SetModTime(item.modTime)
		}
		if item.isDir {
			h.SetMode(os.ModeDir | 0o755)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create zip header %q: %v", item.name, err)
		}
		if !item.isDir {
			if _, err := io.WriteString(w, item.content); err != nil {
				t.Fatalf("write zip entry %q: %v", item.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func writeBundlerJar(t *testing.T, path string, innerName string, innerBytes []byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if innerName != "" {
		w, err := zw.Create(innerName)
		if err != nil {
			t.Fatalf("create bundler entry %q: %v", innerName, err)
		}
		if _, err := w.Write(innerBytes); err != nil {
			t.Fatalf("write bundler entry %q: %v", innerName, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close bundler zip: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write bundler jar %s: %v", path, err)
	}
}

func TestSelected(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"data/minecraft/worldgen/configured_feature/oak.json", true},
		{"data/minecraft/worldgen/placed_feature/oak_checked.json", true},
		{"data/minecraft/worldgen/biome/plains.json", true},
		{"data/minecraft/tags/block/base_stone_overworld.json", true},
		{"data/minecraft/worldgen/structure/village_plains.json", false},
		{"data/minecraft/tags/item/logs.json", false},
		{"version.json", false},
	}
	for _, tc := range cases {
		if got := selected(tc.name); got != tc.want {
			t.Errorf("selected(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExtractFeatureDataDeterministic(t *testing.T) {
	dir := t.TempDir()

	t1 := time.Date(2025, 3, 14, 15, 9, 26, 0, time.UTC)
	t2 := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)

	// Intentionally unsorted order across all four prefixes, plus noise entries
	// that must be skipped.
	itemsA := []zipItem{
		{name: "data/minecraft/tags/block/base_stone_overworld.json", content: `{"values":["minecraft:stone"]}`, modTime: t1},
		{name: "data/minecraft/worldgen/biome/", isDir: true, modTime: t1},
		{name: "data/minecraft/worldgen/biome/plains.json", content: `{"features":[]}`, modTime: t2},
		{name: "data/minecraft/worldgen/biome/README.txt", content: "ignored", modTime: t1},
		{name: "data/minecraft/worldgen/placed_feature/oak_checked.json", content: `{"feature":"minecraft:oak","placement":[]}`, modTime: t1},
		{name: "data/minecraft/worldgen/configured_feature/oak.json", content: `{"type":"minecraft:tree"}`, modTime: t2},
		{name: "data/minecraft/worldgen/biome/desert.json", content: `{"features":[],"temperature":2.0}`, modTime: t1},
		{name: "data/minecraft/worldgen/structure/village_plains.json", content: `{"type":"minecraft:jigsaw"}`, modTime: t1},
		{name: "version.json", content: `{"id":"26.1.2"}`, modTime: t1},
	}
	// Reverse order and different timestamps to prove deterministic output.
	itemsB := make([]zipItem, len(itemsA))
	for i := range itemsA {
		it := itemsA[len(itemsA)-1-i]
		it.modTime = t2.Add(time.Duration(i) * time.Hour)
		itemsB[i] = it
	}

	jarA := filepath.Join(dir, "server-a.jar")
	jarB := filepath.Join(dir, "server-b.jar")
	writeBundlerJar(t, jarA, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, itemsA))
	writeBundlerJar(t, jarB, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, itemsB))

	outA := filepath.Join(dir, "sub", "feature_data_a.zip")
	outB := filepath.Join(dir, "sub", "feature_data_b.zip")

	countA, err := extractFeatureData(jarA, outA, 5)
	if err != nil {
		t.Fatalf("extractFeatureData(jarA): %v", err)
	}
	countB, err := extractFeatureData(jarB, outB, 5)
	if err != nil {
		t.Fatalf("extractFeatureData(jarB): %v", err)
	}
	if countA != 5 || countB != 5 {
		t.Fatalf("counts = (%d, %d), want (5, 5)", countA, countB)
	}

	bytesA, err := os.ReadFile(outA)
	if err != nil {
		t.Fatalf("read %s: %v", outA, err)
	}
	bytesB, err := os.ReadFile(outB)
	if err != nil {
		t.Fatalf("read %s: %v", outB, err)
	}
	if !bytes.Equal(bytesA, bytesB) {
		t.Fatalf("extracted archives differ across differently-ordered input jars (%d vs %d bytes)", len(bytesA), len(bytesB))
	}

	// Verify sorted entry names, exact contents, and zero UTC timestamps.
	zr, err := zip.NewReader(bytes.NewReader(bytesA), int64(len(bytesA)))
	if err != nil {
		t.Fatalf("open output zip: %v", err)
	}
	wantNames := []string{
		"data/minecraft/tags/block/base_stone_overworld.json",
		"data/minecraft/worldgen/biome/desert.json",
		"data/minecraft/worldgen/biome/plains.json",
		"data/minecraft/worldgen/configured_feature/oak.json",
		"data/minecraft/worldgen/placed_feature/oak_checked.json",
	}
	wantContent := map[string]string{
		"data/minecraft/tags/block/base_stone_overworld.json":     `{"values":["minecraft:stone"]}`,
		"data/minecraft/worldgen/biome/desert.json":               `{"features":[],"temperature":2.0}`,
		"data/minecraft/worldgen/biome/plains.json":               `{"features":[]}`,
		"data/minecraft/worldgen/configured_feature/oak.json":     `{"type":"minecraft:tree"}`,
		"data/minecraft/worldgen/placed_feature/oak_checked.json": `{"feature":"minecraft:oak","placement":[]}`,
	}

	var gotNames []string
	wantEpoch := time.Unix(0, 0).UTC()
	for _, f := range zr.File {
		gotNames = append(gotNames, f.Name)
		if !f.Modified.UTC().Equal(wantEpoch) {
			t.Errorf("entry %q Modified = %v, want %v", f.Name, f.Modified.UTC(), wantEpoch)
		}
		if f.ModifiedTime != 0 {
			t.Errorf("entry %q DOS mod time = %d, want 0", f.Name, f.ModifiedTime)
		}
		raw, err := readZipFile(f)
		if err != nil {
			t.Fatalf("read entry %q: %v", f.Name, err)
		}
		if string(raw) != wantContent[f.Name] {
			t.Errorf("entry %q content = %q, want %q", f.Name, string(raw), wantContent[f.Name])
		}
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("output entries = %v, want %v", gotNames, wantNames)
	}

	// Ensure no leftover .tmp files exist.
	for _, p := range []string{outA + ".tmp", outB + ".tmp"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("unexpected leftover temp file %s", p)
		}
	}
}

func TestExtractFeatureDataErrors(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing server jar", func(t *testing.T) {
		out := filepath.Join(dir, "missing_out.zip")
		if _, err := extractFeatureData(filepath.Join(dir, "does-not-exist.jar"), out, 1); err == nil {
			t.Fatal("expected error for missing server jar, got nil")
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("output %s should not exist on error", out)
		}
	})

	t.Run("invalid outer zip", func(t *testing.T) {
		badJar := filepath.Join(dir, "corrupt.jar")
		if err := os.WriteFile(badJar, []byte("not a zip archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "corrupt_out.zip")
		if _, err := extractFeatureData(badJar, out, 1); err == nil {
			t.Fatal("expected error for invalid zip jar, got nil")
		}
	})

	t.Run("missing inner server jar", func(t *testing.T) {
		emptyBundler := filepath.Join(dir, "no-inner.jar")
		writeBundlerJar(t, emptyBundler, "META-INF/MANIFEST.MF", []byte("Manifest-Version: 1.0\n"))
		out := filepath.Join(dir, "no_inner_out.zip")
		if _, err := extractFeatureData(emptyBundler, out, 1); err == nil {
			t.Fatal("expected error when bundler jar lacks META-INF/versions/*.jar, got nil")
		}
	})

	t.Run("corrupt inner server jar", func(t *testing.T) {
		badInner := filepath.Join(dir, "bad-inner.jar")
		writeBundlerJar(t, badInner, "META-INF/versions/26.1.2/server-26.1.2.jar", []byte("not a zip"))
		out := filepath.Join(dir, "bad_inner_out.zip")
		if _, err := extractFeatureData(badInner, out, 1); err == nil {
			t.Fatal("expected error for corrupt inner server jar, got nil")
		}
	})

	t.Run("fewer than minimum datapack files", func(t *testing.T) {
		smallJar := filepath.Join(dir, "small.jar")
		inner := buildZipBytes(t, []zipItem{
			{name: "data/minecraft/worldgen/biome/plains.json", content: `{}`},
		})
		writeBundlerJar(t, smallJar, "META-INF/versions/26.1.2/server-26.1.2.jar", inner)
		out := filepath.Join(dir, "too_few_out.zip")
		if _, err := extractFeatureData(smallJar, out, minDatapackFiles); err == nil {
			t.Fatal("expected error when fewer than minDatapackFiles entries found, got nil")
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("output %s should not exist when below minFiles", out)
		}
		if _, err := os.Stat(out + ".tmp"); !os.IsNotExist(err) {
			t.Fatalf("temp file %s.tmp should not exist when below minFiles", out)
		}
	})
}
