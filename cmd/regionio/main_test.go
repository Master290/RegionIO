package main

import (
	"bytes"
	"flag"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"regionio/internal/server"
	"regionio/internal/world"
)

func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestParseSeedEnv(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		fallback    int64
		want        int64
		wantErrLogs bool
	}{
		{name: "empty uses positive fallback", raw: "", fallback: 12345, want: 12345},
		{name: "empty uses negative fallback", raw: "", fallback: -99, want: -99},
		{name: "empty uses zero fallback", raw: "", fallback: 0, want: 0},
		{name: "decimal positive", raw: "42", fallback: 7, want: 42},
		{name: "decimal zero", raw: "0", fallback: 7, want: 0},
		{name: "decimal negative", raw: "-9876543210", fallback: 7, want: -9876543210},
		{name: "max int64", raw: "9223372036854775807", fallback: 7, want: math.MaxInt64},
		{name: "min int64", raw: "-9223372036854775808", fallback: 7, want: math.MinInt64},
		{name: "hex lowercase prefix", raw: "0x1a2b", fallback: 7, want: 0x1a2b},
		{name: "hex uppercase prefix", raw: "0XFF", fallback: 7, want: 0xff},
		{name: "negative hex", raw: "-0x2a", fallback: 7, want: -42},
		{name: "invalid letters", raw: "not-a-seed", fallback: 555, want: 555, wantErrLogs: true},
		{name: "invalid trailing chars", raw: "123abc", fallback: -12, want: -12, wantErrLogs: true},
		{name: "leading whitespace rejected", raw: " 123", fallback: 88, want: 88, wantErrLogs: true},
		{name: "int64 overflow rejected", raw: "99999999999999999999999", fallback: 99, want: 99, wantErrLogs: true},
		{name: "bare hex prefix rejected", raw: "0x", fallback: 33, want: 33, wantErrLogs: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			got := parseSeedEnv(tc.raw, tc.fallback, newTestLogger(&logs))
			if got != tc.want {
				t.Fatalf("parseSeedEnv(%q, %d) = %d, want %d", tc.raw, tc.fallback, got, tc.want)
			}
			hasErrLog := strings.Contains(logs.String(), "invalid REGIONIO_SEED")
			if hasErrLog != tc.wantErrLogs {
				t.Fatalf("parseSeedEnv(%q) logged error = %v, want %v (logs=%q)", tc.raw, hasErrLog, tc.wantErrLogs, logs.String())
			}
		})
	}
}

func TestRegisterFlags(t *testing.T) {
	t.Run("defaults and env seed fallback", func(t *testing.T) {
		var logs bytes.Buffer
		base := server.DefaultConfig()
		base.WorldSeed = 111
		base.Port = 25565
		base.WorldDir = "world"
		base.MaxCachedChunks = 256
		base.MaxViewDistance = 10
		base.OnlineMode = false

		fs := flag.NewFlagSet("regionio", flag.ContinueOnError)
		apply := registerFlags(fs, "0x100", base, newTestLogger(&logs))
		if err := fs.Parse(nil); err != nil {
			t.Fatalf("fs.Parse: %v", err)
		}
		got, pregen := apply()
		if got.WorldSeed != 256 {
			t.Errorf("WorldSeed = %d, want 256 (from env)", got.WorldSeed)
		}
		if got.Port != 25565 || got.WorldDir != "world" || got.MaxCachedChunks != 256 || got.MaxViewDistance != 10 {
			t.Errorf("unexpected default config values: %+v", got)
		}
		if got.GenWorkers != world.DefaultGeneratorWorkers() {
			t.Errorf("GenWorkers = %d, want %d", got.GenWorkers, world.DefaultGeneratorWorkers())
		}
		if got.OnlineMode {
			t.Errorf("OnlineMode = true, want false")
		}
		if pregen != 0 {
			t.Errorf("pregenerate = %d, want 0", pregen)
		}
	})

	t.Run("cli flags override env and config", func(t *testing.T) {
		var logs bytes.Buffer
		base := server.DefaultConfig()

		fs := flag.NewFlagSet("regionio", flag.ContinueOnError)
		apply := registerFlags(fs, "99999", base, newTestLogger(&logs))
		args := []string{
			"-seed", "-4242",
			"-port", "25570",
			"-world", "",
			"-maxcache", "512",
			"-viewdistance", "12",
			"-workers", "3",
			"-online=true",
			"-pregenerate", "4",
		}
		if err := fs.Parse(args); err != nil {
			t.Fatalf("fs.Parse: %v", err)
		}
		got, pregen := apply()
		if got.WorldSeed != -4242 {
			t.Errorf("WorldSeed = %d, want -4242", got.WorldSeed)
		}
		if got.Port != 25570 {
			t.Errorf("Port = %d, want 25570", got.Port)
		}
		if got.WorldDir != "" {
			t.Errorf("WorldDir = %q, want empty", got.WorldDir)
		}
		if got.MaxCachedChunks != 512 {
			t.Errorf("MaxCachedChunks = %d, want 512", got.MaxCachedChunks)
		}
		if got.MaxViewDistance != 12 {
			t.Errorf("MaxViewDistance = %d, want 12", got.MaxViewDistance)
		}
		if got.GenWorkers != 3 {
			t.Errorf("GenWorkers = %d, want 3", got.GenWorkers)
		}
		if !got.OnlineMode {
			t.Errorf("OnlineMode = false, want true")
		}
		if pregen != 4 {
			t.Errorf("pregenerate = %d, want 4", pregen)
		}
	})
}

func TestLoadServerConfig(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing properties file uses defaults", func(t *testing.T) {
		cfg, err := loadServerConfig(filepath.Join(dir, "nonexistent.properties"))
		if err != nil {
			t.Fatalf("loadServerConfig missing file: %v", err)
		}
		if cfg.OpsFile != "ops.json" || cfg.WhitelistFile != "whitelist.json" {
			t.Errorf("expected default ops/whitelist files, got ops=%q whitelist=%q", cfg.OpsFile, cfg.WhitelistFile)
		}
	})

	t.Run("existing properties file overrides defaults", func(t *testing.T) {
		propsPath := filepath.Join(dir, "server.properties")
		content := "server-port=25600\nlevel-seed=123456\nonline-mode=true\nview-distance=8\n"
		if err := os.WriteFile(propsPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write properties: %v", err)
		}
		cfg, err := loadServerConfig(propsPath)
		if err != nil {
			t.Fatalf("loadServerConfig: %v", err)
		}
		if cfg.Port != 25600 {
			t.Errorf("Port = %d, want 25600", cfg.Port)
		}
		if cfg.WorldSeed != 123456 {
			t.Errorf("WorldSeed = %d, want 123456", cfg.WorldSeed)
		}
		if !cfg.OnlineMode {
			t.Errorf("OnlineMode = false, want true")
		}
		if cfg.MaxViewDistance != 8 {
			t.Errorf("MaxViewDistance = %d, want 8", cfg.MaxViewDistance)
		}
		if cfg.OpsFile != "ops.json" || cfg.WhitelistFile != "whitelist.json" {
			t.Errorf("expected ops/whitelist files preserved, got ops=%q whitelist=%q", cfg.OpsFile, cfg.WhitelistFile)
		}
	})
}
