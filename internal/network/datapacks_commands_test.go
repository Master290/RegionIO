package network

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"regionio/internal/server"
	"regionio/internal/world"
)

func writeNetDatapackFile(t *testing.T, root, relPath, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", full, err)
	}
}

func writeNetDatapackZip(t *testing.T, zipPath string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", zipPath, err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("Create(%s): %v", zipPath, err)
	}
	zw := zip.NewWriter(f)
	for rel, content := range files {
		w, err := zw.Create(rel)
		if err != nil {
			t.Fatalf("zip.Create(%s): %v", rel, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip.Write(%s): %v", rel, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file.Close: %v", err)
	}
}

func TestDatapackReloadTickFunctionTagAndCommands(t *testing.T) {
	worldDir := t.TempDir()
	dpDir := filepath.Join(worldDir, "datapacks")

	// Directory datapack with #minecraft:load, #minecraft:tick, custom #demo:combo tag,
	// macro function, block tag, and weather predicate.
	packDir := filepath.Join(dpDir, "core")
	writeNetDatapackFile(t, packDir, "pack.mcmeta", `{"pack":{"pack_format":94,"description":"Core Pack"}}`)
	writeNetDatapackFile(t, packDir, "data/demo/function/load.mcfunction",
		"# init objective and counter\n"+
			"scoreboard objectives add dp_count dummy\n"+
			"scoreboard players add #global dp_count 10\n")
	writeNetDatapackFile(t, packDir, "data/demo/function/tick.mcfunction",
		"scoreboard players add #global dp_count 1\n")
	writeNetDatapackFile(t, packDir, "data/demo/function/step_a.mcfunction",
		"scoreboard players add #seq dp_count 2\n")
	writeNetDatapackFile(t, packDir, "data/demo/function/step_b.mcfunction",
		"scoreboard players add #seq \\\n  dp_count 5\n")
	writeNetDatapackFile(t, packDir, "data/demo/function/macro_add.mcfunction",
		"$scoreboard players add $(who) dp_count $(val)\n")
	writeNetDatapackFile(t, packDir, "data/minecraft/tags/function/load.json", `{"values":["demo:load"]}`)
	writeNetDatapackFile(t, packDir, "data/minecraft/tags/function/tick.json", `{"values":["demo:tick"]}`)
	writeNetDatapackFile(t, packDir, "data/demo/tags/function/combo.json", `{"values":["demo:step_a","demo:step_b"]}`)
	writeNetDatapackFile(t, packDir, "data/demo/tags/block/shiny_blocks.json", `{"values":["minecraft:emerald_block"]}`)
	writeNetDatapackFile(t, packDir, "data/demo/predicate/raining_only.json", `{"condition":"minecraft:weather_check","raining":true}`)

	// Zip datapack that adds a third step to #demo:combo.
	writeNetDatapackZip(t, filepath.Join(dpDir, "addon.zip"), map[string]string{
		"pack.mcmeta":                          `{"pack":{"pack_format":94,"description":"Addon Zip"}}`,
		"data/demo/function/step_c.mcfunction": "scoreboard players add #seq dp_count 100\n",
		"data/demo/tags/function/combo.json":   `{"replace":false,"values":["demo:step_c"]}`,
	})

	cfg := server.DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	op, err := srv.RegisterPlayer(server.Profile{Name: "Op", UUID: server.OfflineUUID("Op")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.GrantOp(op.Profile)

	// 1. /reload loads datapacks and executes #minecraft:load immediately!
	if got := ExecuteCommand(srv, op, "/reload"); got != "Reloading!" {
		t.Fatalf("/reload = %q, want Reloading!", got)
	}
	if sc, ok := srv.GetScore("#global", "dp_count"); !ok || sc != 10 {
		t.Fatalf("after /reload #global dp_count = (%d, %v), want (10, true)", sc, ok)
	}

	// 2. 20-TPS #minecraft:tick executes demo:tick each server tick.
	for i := 0; i < 3; i++ {
		if n := srv.TickDatapackFunctions(); n != 1 {
			t.Fatalf("TickDatapackFunctions #%d = %d, want 1", i, n)
		}
	}
	if sc, _ := srv.GetScore("#global", "dp_count"); sc != 13 {
		t.Fatalf("after 3 ticks #global dp_count = %d, want 13", sc)
	}

	// 3. /function #<ns:tag> runs all members from both dir pack and zip pack in order!
	tagReply := ExecuteCommand(srv, op, "/function #demo:combo")
	if !strings.Contains(tagReply, "Executed 3 command(s)") {
		t.Fatalf("/function #demo:combo = %q", tagReply)
	}
	if sc, _ := srv.GetScore("#seq", "dp_count"); sc != 107 {
		t.Fatalf("after /function #demo:combo #seq dp_count = %d, want 107", sc)
	}

	// 4. /function <ns:path> with macro arguments from disk datapack.
	macroReply := ExecuteCommand(srv, op, `/function demo:macro_add {who:"#macro",val:25}`)
	if !strings.Contains(macroReply, "Executed 1 command(s)") {
		t.Fatalf("/function demo:macro_add = %q", macroReply)
	}
	if sc, _ := srv.GetScore("#macro", "dp_count"); sc != 25 {
		t.Fatalf("after macro function #macro dp_count = %d, want 25", sc)
	}

	// 5. /execute if block with custom datapack block tag & /execute if predicate with datapack predicate.
	emeraldState, ok := world.BlockStateByName("minecraft:emerald_block", nil)
	if !ok {
		t.Fatal("missing emerald_block state")
	}
	srv.Chunks().SetBlock(10, 65, 10, emeraldState)
	if got := ExecuteCommand(srv, op, "/execute if block 10 65 10 #demo:shiny_blocks"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if block #demo:shiny_blocks = %q, want Test passed", got)
	}
	srv.SetWeather(server.WeatherClear, 1000)
	if got := ExecuteCommand(srv, op, "/execute if predicate demo:raining_only"); got != "Test failed" {
		t.Fatalf("clear weather /execute if predicate demo:raining_only = %q, want Test failed", got)
	}
	srv.SetWeather(server.WeatherRain, 1000)
	if got := ExecuteCommand(srv, op, "/execute if predicate demo:raining_only"); !strings.Contains(got, "Test passed") {
		t.Fatalf("rainy weather /execute if predicate demo:raining_only = %q, want Test passed", got)
	}

	// 6. execDatapackWithContext: list, disable vanilla rejection, disable/enable with priority,
	//    and verify disabled pack's function is NOT callable via /function.
	ctx := NewCommandContext(srv, op)
	listOut := execDatapackWithContext(srv, ctx, []string{"list", "enabled"})
	if !strings.Contains(listOut, "vanilla") || !strings.Contains(listOut, "file/core") || !strings.Contains(listOut, "file/addon.zip") {
		t.Fatalf("datapack list enabled = %q", listOut)
	}
	if got := execDatapackWithContext(srv, ctx, []string{"disable", "vanilla"}); !strings.Contains(got, "cannot be disabled") {
		t.Fatalf("datapack disable vanilla = %q", got)
	}
	if got := execDatapackWithContext(srv, ctx, []string{"disable", "file/addon.zip"}); !strings.Contains(got, "Disabled data pack [file/addon.zip]") {
		t.Fatalf("datapack disable file/addon.zip = %q", got)
	}
	availOut := execDatapackWithContext(srv, ctx, []string{"list", "available"})
	if !strings.Contains(availOut, "file/addon.zip") {
		t.Fatalf("datapack list available = %q", availOut)
	}
	// Disabled pack's function MUST NOT be resolvable!
	if got := ExecuteCommand(srv, op, "/function demo:step_c"); !strings.Contains(got, "Unknown function") {
		t.Fatalf("expected Unknown function for disabled pack function demo:step_c, got %q", got)
	}
	// Re-enable addon.zip with priority "first" -> works again!
	if got := execDatapackWithContext(srv, ctx, []string{"enable", "file/addon.zip", "first"}); !strings.Contains(got, "Enabled data pack [file/addon.zip]") {
		t.Fatalf("datapack enable first = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/function demo:step_c"); !strings.Contains(got, "Executed 1 command(s)") {
		t.Fatalf("re-enabled /function demo:step_c = %q", got)
	}

	// Unknown function tag returns failure message cleanly.
	if got := ExecuteCommand(srv, op, "/function #demo:nonexistent_tag"); !strings.Contains(got, "Unknown function tag") {
		t.Fatalf("unknown function tag = %q", got)
	}
}
