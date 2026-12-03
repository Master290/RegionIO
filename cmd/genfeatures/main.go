// Command genfeatures extracts the vanilla feature datapack subset from the
// Mojang bundler jar into one deterministic archive embedded by worldgen.
package main

import (
	"archive/zip"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const minDatapackFiles = 500

var prefixes = []string{
	"data/minecraft/worldgen/configured_feature/",
	"data/minecraft/worldgen/placed_feature/",
	"data/minecraft/worldgen/biome/",
	"data/minecraft/tags/block/",
}

func main() {
	server := flag.String("server", "server.jar", "Mojang bundler server.jar")
	output := flag.String("output", "internal/worldgen/feature_data.zip", "output archive")
	flag.Parse()

	count, err := extractFeatureData(*server, *output, minDatapackFiles)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("wrote %s with %d vanilla datapack files\n", *output, count)
}

// extractFeatureData opens the Mojang bundler jar at serverJar, extracts the
// selected worldgen datapack JSON files from its nested server jar, and writes
// them into a deterministic zip archive at output (sorted entries, zero UTC
// timestamps). It fails if fewer than minFiles entries are found.
func extractFeatureData(serverJar, output string, minFiles int) (int, error) {
	outer, err := zip.OpenReader(serverJar)
	if err != nil {
		return 0, err
	}
	defer outer.Close()

	var innerBytes []byte
	for _, file := range outer.File {
		if strings.HasPrefix(file.Name, "META-INF/versions/") && strings.HasSuffix(file.Name, ".jar") {
			innerBytes, err = readZipFile(file)
			if err != nil {
				return 0, err
			}
			break
		}
	}
	if len(innerBytes) == 0 {
		return 0, fmt.Errorf("%s contains no inner server jar", serverJar)
	}

	inner, err := zip.NewReader(bytes.NewReader(innerBytes), int64(len(innerBytes)))
	if err != nil {
		return 0, err
	}

	type entry struct {
		name string
		data []byte
	}
	entries := make([]entry, 0, 1024)
	for _, file := range inner.File {
		if file.FileInfo().IsDir() || !strings.HasSuffix(file.Name, ".json") || !selected(file.Name) {
			continue
		}
		data, err := readZipFile(file)
		if err != nil {
			return 0, err
		}
		entries = append(entries, entry{name: file.Name, data: data})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	if len(entries) < minFiles {
		return 0, fmt.Errorf("only %d feature datapack files found; wrong server version", len(entries))
	}

	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return 0, err
	}
	tmp := output + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(tmp)
		}
	}()

	zw := zip.NewWriter(f)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetModTime(time.Unix(0, 0).UTC())
		writer, err := zw.CreateHeader(header)
		if err != nil {
			return 0, err
		}
		if _, err := writer.Write(entry.data); err != nil {
			return 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, output); err != nil {
		return 0, err
	}
	ok = true
	return len(entries), nil
}

func selected(name string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func readZipFile(file *zip.File) ([]byte, error) {
	r, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "genfeatures:", err)
	os.Exit(1)
}
