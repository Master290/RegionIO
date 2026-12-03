// Command genblocks reads generated/reports/blocks.json from the vanilla data
// generator and writes internal/worldgen/generated_blocks.go mapping block
// names to their default block-state IDs.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
)

const (
	defaultInputPath  = "generated/reports/blocks.json"
	defaultOutputPath = "internal/worldgen/generated_blocks.go"
)

type blockReport struct {
	States []struct {
		ID      int  `json:"id"`
		Default bool `json:"default"`
	} `json:"states"`
}

func main() {
	if err := generateBlocksFile(defaultInputPath, defaultOutputPath); err != nil {
		fmt.Fprintf(os.Stderr, "genblocks: %v\n", err)
		os.Exit(1)
	}
}

// generateBlocksFile reads a vanilla blocks.json report at inPath and writes
// a deterministic Go source file to outPath.
func generateBlocksFile(inPath, outPath string) (err error) {
	in, err := os.Open(inPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", inPath, err)
	}
	defer in.Close()

	var buf bytes.Buffer
	if err := generateBlocks(in, &buf); err != nil {
		return err
	}

	out, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	defer func() {
		if closeErr := out.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %s: %w", outPath, closeErr)
		}
	}()

	if _, err := out.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	return nil
}

// generateBlocks decodes a vanilla blocks.json stream and writes a sorted,
// byte-reproducible Go source file defining defaultBlockIDs.
func generateBlocks(in io.Reader, out io.Writer) error {
	var data map[string]blockReport
	if err := json.NewDecoder(in).Decode(&data); err != nil {
		return fmt.Errorf("decode blocks json: %w", err)
	}

	names := make([]string, 0, len(data))
	for name := range data {
		names = append(names, name)
	}
	slices.Sort(names)

	var buf bytes.Buffer
	buf.WriteString("package worldgen\n\n")
	buf.WriteString("// defaultBlockIDs maps block names to their default state ID.\n")
	buf.WriteString("var defaultBlockIDs = map[string]uint16{\n")

	for _, name := range names {
		for _, state := range data[name].States {
			if !state.Default {
				continue
			}
			if state.ID < 0 || state.ID > math.MaxUint16 {
				return fmt.Errorf("block %q default state ID %d out of uint16 range", name, state.ID)
			}
			fmt.Fprintf(&buf, "\t%q: %d,\n", name, state.ID)
		}
	}
	buf.WriteString("}\n")

	if _, err := out.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("write generated blocks: %w", err)
	}
	return nil
}
