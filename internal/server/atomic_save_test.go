package server

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/world"
)

func assertNoTempFiles(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.Contains(name, ".tmp") {
			t.Errorf("unexpected leftover temp file: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%s): %v", root, err)
	}
}

func TestWriteFileAtomicCreateReplaceAndPermissions(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "nested", "data", "state.dat")

	// 1. Creates missing parent directories and writes initial content.
	initial := []byte("first-version-payload\n")
	if err := writeFileAtomic(target, initial, 0o644); err != nil {
		t.Fatalf("writeFileAtomic(initial): %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(initial): %v", err)
	}
	if !bytes.Equal(got, initial) {
		t.Fatalf("initial content = %q, want %q", got, initial)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("Stat(initial): %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Fatalf("mode = %#o, want 0644", perm)
		}
	}
	assertNoTempFiles(t, base)

	// 2. Atomically replaces existing file with smaller content, then empty content.
	for _, next := range [][]byte{[]byte("v2"), []byte("longer-third-version-payload-0123456789"), {}} {
		if err := writeFileAtomic(target, next, 0o644); err != nil {
			t.Fatalf("writeFileAtomic(len=%d): %v", len(next), err)
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("ReadFile(len=%d): %v", len(next), err)
		}
		if !bytes.Equal(got, next) {
			t.Fatalf("replaced content = %q, want %q", got, next)
		}
		assertNoTempFiles(t, base)
	}

	// 3. writeFileAtomicWithBackup rotates existing file to backupPath.
	v1 := []byte("level-v1")
	v2 := []byte("level-v2")
	lvl := filepath.Join(base, "level.dat")
	lvlOld := lvl + "_old"
	if err := writeFileAtomicWithBackup(lvl, lvlOld, v1, 0o644); err != nil {
		t.Fatalf("writeFileAtomicWithBackup(v1): %v", err)
	}
	if _, err := os.Stat(lvlOld); !os.IsNotExist(err) {
		t.Fatalf("expected no backup file on initial write, stat err = %v", err)
	}
	if err := writeFileAtomicWithBackup(lvl, lvlOld, v2, 0o644); err != nil {
		t.Fatalf("writeFileAtomicWithBackup(v2): %v", err)
	}
	if got, err := os.ReadFile(lvl); err != nil || !bytes.Equal(got, v2) {
		t.Fatalf("level.dat = (%q, %v), want %q", got, err, v2)
	}
	if got, err := os.ReadFile(lvlOld); err != nil || !bytes.Equal(got, v1) {
		t.Fatalf("level.dat_old = (%q, %v), want %q", got, err, v1)
	}
	assertNoTempFiles(t, base)
}

func TestWriteFileAtomicFailureCleanup(t *testing.T) {
	base := t.TempDir()

	// 1. Empty path is rejected without creating any temp file.
	if err := writeFileAtomic("", []byte("x"), 0o644); err == nil {
		t.Fatal("expected error for empty path")
	}

	// 2. Parent path is a regular file (invalid directory) -> fails cleanly with no leftover temps.
	blockingFile := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("blocker"), 0o644); err != nil {
		t.Fatalf("setup blockingFile: %v", err)
	}
	if err := writeFileAtomic(filepath.Join(blockingFile, "child.dat"), []byte("payload"), 0o644); err == nil {
		t.Fatal("expected error when parent path is a regular file")
	}
	assertNoTempFiles(t, base)

	// 3. Target path is an existing directory -> CreateTemp/Write/Sync/Close succeed,
	// Rename fails deterministically (even as root), and temp file is removed by defer.
	targetDir := filepath.Join(base, "existing-dir")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(targetDir): %v", err)
	}
	if err := writeFileAtomic(targetDir, []byte("cannot-overwrite-dir"), 0o644); err == nil {
		t.Fatal("expected error when target path is an existing directory")
	}
	assertNoTempFiles(t, base)
}

func TestWriteFileAtomicConcurrentWriters(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "concurrent.dat")

	const (
		numWriters = 12
		iterations = 20
		payloadLen = 4096
	)
	makePayload := func(writerID, iter int) []byte {
		header := fmt.Sprintf("W%02d-I%03d:", writerID, iter)
		buf := bytes.Repeat([]byte{byte('A' + (writerID % 26))}, payloadLen)
		copy(buf, header)
		copy(buf[len(buf)-len(header):], header)
		return buf
	}
	isValidPayload := func(raw []byte) bool {
		if len(raw) != payloadLen {
			return false
		}
		// Header at start must match footer at end and interior byte must be uniform.
		const hdrLen = 9 // "W00-I000:"
		if !bytes.Equal(raw[:hdrLen], raw[len(raw)-hdrLen:]) {
			return false
		}
		fill := raw[hdrLen]
		for i := hdrLen; i < len(raw)-hdrLen; i++ {
			if raw[i] != fill {
				return false
			}
		}
		return true
	}

	// Seed target so readers immediately observe a valid file.
	if err := writeFileAtomic(target, makePayload(0, 0), 0o644); err != nil {
		t.Fatalf("seed writeFileAtomic: %v", err)
	}

	var done atomic.Bool
	var readerErrMu sync.Mutex
	var readerErr error

	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for !done.Load() {
			raw, err := os.ReadFile(target)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				if runtime.GOOS == "windows" {
					msg := strings.ToLower(err.Error())
					if os.IsPermission(err) || strings.Contains(msg, "used by another process") || strings.Contains(msg, "access is denied") {
						continue
					}
				}
				readerErrMu.Lock()
				if readerErr == nil {
					readerErr = fmt.Errorf("ReadFile during concurrent writes: %w", err)
				}
				readerErrMu.Unlock()
				return
			}
			if !isValidPayload(raw) {
				readerErrMu.Lock()
				if readerErr == nil {
					readerErr = fmt.Errorf("observed torn/corrupted payload (len=%d)", len(raw))
				}
				readerErrMu.Unlock()
				return
			}
		}
	}()

	errCh := make(chan error, numWriters*iterations)
	var writerWG sync.WaitGroup
	for w := 0; w < numWriters; w++ {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			for i := 0; i < iterations; i++ {
				if err := writeFileAtomic(target, makePayload(id, i), 0o644); err != nil {
					errCh <- fmt.Errorf("writer %d iter %d: %w", id, i, err)
					return
				}
			}
		}(w)
	}

	writerWG.Wait()
	done.Store(true)
	readerWG.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent write failed: %v", err)
	}
	if readerErr != nil {
		t.Fatal(readerErr)
	}

	finalRaw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(final): %v", err)
	}
	if !isValidPayload(finalRaw) {
		t.Fatalf("final payload corrupted (len=%d)", len(finalRaw))
	}
	assertNoTempFiles(t, base)
}

func TestAtomicSaveAllRoundTripAndNoLeftoverTemps(t *testing.T) {
	worldDir := t.TempDir()
	cfgDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.WorldSeed = 20260401

	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	// Populate state spanning multiple persistence savers called by SaveAll().
	srv.SetWorldTime(24000, 6000)
	srv.SetWeather(WeatherRain, 1200)
	srv.SetWorldSpawn(32, 70, -16, 45.0)
	srv.SetDifficulty(DifficultyHard)
	srv.SetKeepInventory(true)
	srv.WorldBorder().SetCenter(10, -20)
	srv.WorldBorder().SetSize(1500)

	if _, err := srv.CreateObjective("coins", "dummy", ColoredTextComponent("Coins", "gold")); err != nil {
		t.Fatalf("CreateObjective: %v", err)
	}
	if _, err := srv.SetScore("Steve", "coins", 42); err != nil {
		t.Fatalf("SetScore: %v", err)
	}

	bar, err := srv.CreateCustomBossBar("custom:atomic_test", ChatComponent{Text: "Atomic Boss"})
	if err != nil {
		t.Fatalf("CreateCustomBossBar: %v", err)
	}
	_, _ = srv.SetCustomBossBarMax(bar.ID, 100)
	_, _ = srv.SetCustomBossBarValue(bar.ID, 77)

	player, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("AtomicTester"), Name: "AtomicTester"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetSignAt(&SignBlockEntity{
		Dimension: world.DimensionOverworld,
		X:         4,
		Y:         65,
		Z:         4,
		FrontText: SignText{Messages: [4]ChatComponent{
			{Text: "Atomic"},
			{Text: "Save"},
			{Text: "Test"},
			{Text: "OK"},
		}},
	})

	// Also exercise config/list file savers (properties, ops, whitelist, bans) in cfgDir.
	if err := SavePropertiesFile(filepath.Join(cfgDir, "server.properties"), cfg); err != nil {
		t.Fatalf("SavePropertiesFile: %v", err)
	}
	if err := SaveOpsFile(filepath.Join(cfgDir, "ops.json"), []OpEntry{{Name: "AtomicTester", Level: 4}}); err != nil {
		t.Fatalf("SaveOpsFile: %v", err)
	}
	if err := SaveWhitelistFile(filepath.Join(cfgDir, "whitelist.json"), []WhitelistEntry{{Name: "AtomicTester"}}); err != nil {
		t.Fatalf("SaveWhitelistFile: %v", err)
	}
	if err := SaveBannedPlayersFile(filepath.Join(cfgDir, "banned-players.json"), []BanEntry{{Target: "griefer", Reason: "test"}}); err != nil {
		t.Fatalf("SaveBannedPlayersFile: %v", err)
	}
	if err := SaveBannedIPsFile(filepath.Join(cfgDir, "banned-ips.json"), []BanEntry{{Target: "127.0.0.2", Reason: "test"}}); err != nil {
		t.Fatalf("SaveBannedIPsFile: %v", err)
	}
	assertNoTempFiles(t, cfgDir)

	// Save twice so both create and atomic-replace + level.dat_old rotation paths run.
	if err := srv.SaveAll(); err != nil {
		t.Fatalf("first SaveAll: %v", err)
	}
	srv.SetWorldTime(24100, 6100)
	if err := srv.SaveAll(); err != nil {
		t.Fatalf("second SaveAll: %v", err)
	}

	assertNoTempFiles(t, worldDir)

	// Verify key persisted files exist.
	for _, rel := range []string{
		"level.dat",
		"level.dat_old",
		filepath.Join("data", "gamerules.dat"),
		filepath.Join("data", "scoreboard.dat"),
		filepath.Join("data", "bossbars.dat"),
		filepath.Join("data", "world_border.dat"),
		filepath.Join("data", "signs_lecterns.dat"),
		filepath.Join("playerdata", world.FormatPlayerUUID(player.Profile.UUID)+".dat"),
	} {
		if _, err := os.Stat(filepath.Join(worldDir, rel)); err != nil {
			t.Fatalf("expected persisted file %s to exist: %v", rel, err)
		}
	}

	// Reload into a fresh Server instance on the same WorldDir and verify round-trip.
	srvReload, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(reload): %v", err)
	}
	defer srvReload.Close()

	if err := srvReload.LoadScoreboardFile(); err != nil {
		t.Fatalf("LoadScoreboardFile: %v", err)
	}
	if err := srvReload.LoadBossBarsFile(); err != nil {
		t.Fatalf("LoadBossBarsFile: %v", err)
	}
	if err := srvReload.LoadWorldBorderFile(); err != nil {
		t.Fatalf("LoadWorldBorderFile: %v", err)
	}
	if err := srvReload.LoadSignsAndLecternsFile(); err != nil {
		t.Fatalf("LoadSignsAndLecternsFile: %v", err)
	}

	gt, dt := srvReload.WorldTime()
	if gt != 24100 || dt != 6100 {
		t.Fatalf("reloaded WorldTime = (%d, %d), want (24100, 6100)", gt, dt)
	}
	if srvReload.Difficulty() != DifficultyHard || !srvReload.KeepInventory() {
		t.Fatalf("reloaded difficulty/keepInventory = (%v, %v), want (Hard, true)", srvReload.Difficulty(), srvReload.KeepInventory())
	}
	if val, ok := srvReload.GetScore("Steve", "coins"); !ok || val != 42 {
		t.Fatalf("reloaded score(Steve, coins) = (%d, %v), want (42, true)", val, ok)
	}
	if gotBar, ok := srvReload.GetCustomBossBar("custom:atomic_test"); !ok || gotBar.Value != 77 || gotBar.Max != 100 {
		t.Fatalf("reloaded bossbar = (%+v, %v), want value=77 max=100", gotBar, ok)
	}
	if cx, cz := srvReload.WorldBorder().Center(); cx != 10 || cz != -20 {
		t.Fatalf("reloaded WorldBorder center = (%.1f, %.1f), want (10, -20)", cx, cz)
	}
	if sign, ok := srvReload.GetSignAt(world.DimensionOverworld, 4, 65, 4); !ok || sign == nil || sign.FrontText.Messages[0].PlainText() != "Atomic" {
		t.Fatalf("reloaded sign = (%+v, %v), want FrontText[0]=Atomic", sign, ok)
	}

	// Verify config/list files also round-trip cleanly.
	if loadedOps, err := LoadOpsFile(filepath.Join(cfgDir, "ops.json")); err != nil || len(loadedOps) != 1 || loadedOps[0].Name != "AtomicTester" {
		t.Fatalf("LoadOpsFile = (%+v, %v)", loadedOps, err)
	}
	if loadedWL, err := LoadWhitelistFile(filepath.Join(cfgDir, "whitelist.json")); err != nil || len(loadedWL) != 1 || loadedWL[0].Name != "AtomicTester" {
		t.Fatalf("LoadWhitelistFile = (%+v, %v)", loadedWL, err)
	}
	if loadedBans, err := LoadBannedPlayersFile(filepath.Join(cfgDir, "banned-players.json")); err != nil || len(loadedBans) != 1 {
		t.Fatalf("LoadBannedPlayersFile = (%+v, %v)", loadedBans, err)
	}
	if loadedIPs, err := LoadBannedIPsFile(filepath.Join(cfgDir, "banned-ips.json")); err != nil || len(loadedIPs) != 1 {
		t.Fatalf("LoadBannedIPsFile = (%+v, %v)", loadedIPs, err)
	}
}
