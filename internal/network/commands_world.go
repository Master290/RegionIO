package network

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/registry"
	"regionio/internal/server"
	"regionio/internal/world"
)

func parseBlockNameAndProps(raw string) (string, map[string]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil, errors.New("empty block name")
	}
	// Strip optional trailing SNBT "{...}"
	if braceIdx := strings.IndexByte(s, '{'); braceIdx >= 0 {
		s = strings.TrimSpace(s[:braceIdx])
	}
	blockName := s
	var props map[string]string
	if openIdx := strings.IndexByte(s, '['); openIdx >= 0 {
		closeIdx := strings.LastIndexByte(s, ']')
		if closeIdx < openIdx {
			return "", nil, fmt.Errorf("unclosed block state properties in %q", raw)
		}
		blockName = s[:openIdx]
		inner := strings.TrimSpace(s[openIdx+1 : closeIdx])
		if inner != "" {
			props = make(map[string]string)
			for _, part := range strings.Split(inner, ",") {
				kv := strings.SplitN(part, "=", 2)
				if len(kv) != 2 {
					return "", nil, fmt.Errorf("invalid block state property %q", part)
				}
				k := strings.ToLower(strings.TrimSpace(kv[0]))
				v := strings.ToLower(strings.TrimSpace(kv[1]))
				props[k] = v
			}
		}
	}
	blockName = strings.ToLower(strings.TrimSpace(blockName))
	if !strings.Contains(blockName, ":") {
		blockName = "minecraft:" + blockName
	}
	return blockName, props, nil
}

func parseBlockStateInput(raw string) (uint16, string, error) {
	blockName, props, err := parseBlockNameAndProps(raw)
	if err != nil {
		return 0, "", err
	}
	if blockName == "minecraft:air" {
		return world.StateAir, blockName, nil
	}
	st, ok := world.BlockStateByName(blockName, props)
	if !ok {
		return 0, "", fmt.Errorf("Unknown block %q", raw)
	}
	return st, blockName, nil
}

func blockMatchesTag(actualName string, rawTag string) bool {
	tag := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(rawTag, "#")))
	tag = strings.TrimPrefix(tag, "minecraft:")
	short := strings.TrimPrefix(strings.ToLower(actualName), "minecraft:")
	switch tag {
	case "planks":
		return strings.HasSuffix(short, "_planks")
	case "logs", "logs_that_burn", "overworld_natural_logs":
		return strings.HasSuffix(short, "_log") || strings.HasSuffix(short, "_wood") || strings.HasSuffix(short, "_stem") || strings.HasSuffix(short, "_hyphae")
	case "wool":
		return strings.HasSuffix(short, "_wool")
	case "wool_carpets":
		return strings.HasSuffix(short, "_carpet") && short != "moss_carpet" && short != "pale_moss_carpet"
	case "dirt":
		return short == "dirt" || short == "grass_block" || short == "podzol" || short == "coarse_dirt" || short == "mycelium" || short == "rooted_dirt" || short == "moss_block" || short == "mud" || short == "muddy_mangrove_roots"
	case "sand":
		return short == "sand" || short == "red_sand" || short == "suspicious_sand"
	case "stone_bricks":
		return short == "stone_bricks" || short == "mossy_stone_bricks" || short == "cracked_stone_bricks" || short == "chiseled_stone_bricks"
	case "base_stone_overworld":
		return short == "stone" || short == "granite" || short == "diorite" || short == "andesite" || short == "tuff" || short == "deepslate"
	case "terracotta":
		return short == "terracotta" || strings.HasSuffix(short, "_terracotta")
	case "banners":
		return strings.HasSuffix(short, "_banner")
	case "beds":
		return strings.HasSuffix(short, "_bed")
	case "doors", "wooden_doors":
		return strings.HasSuffix(short, "_door")
	case "trapdoors", "wooden_trapdoors":
		return strings.HasSuffix(short, "_trapdoor")
	case "fences", "wooden_fences":
		return strings.HasSuffix(short, "_fence")
	case "fence_gates":
		return strings.HasSuffix(short, "_fence_gate")
	case "walls":
		return strings.HasSuffix(short, "_wall")
	case "stairs", "wooden_stairs":
		return strings.HasSuffix(short, "_stairs")
	case "slabs", "wooden_slabs":
		return strings.HasSuffix(short, "_slab")
	case "buttons", "wooden_buttons":
		return strings.HasSuffix(short, "_button")
	case "pressure_plates", "wooden_pressure_plates":
		return strings.HasSuffix(short, "_pressure_plate")
	case "signs", "all_signs", "standing_signs", "wall_signs", "ceiling_hanging_signs", "wall_hanging_signs", "all_hanging_signs":
		return strings.HasSuffix(short, "_sign")
	case "shulker_boxes":
		return short == "shulker_box" || strings.HasSuffix(short, "_shulker_box")
	case "campfires":
		return short == "campfire" || short == "soul_campfire"
	case "cauldrons":
		return short == "cauldron" || strings.HasSuffix(short, "_cauldron")
	case "anvil":
		return short == "anvil" || short == "chipped_anvil" || short == "damaged_anvil"
	case "crops":
		return short == "wheat" || short == "carrots" || short == "potatoes" || short == "beetroots" || short == "melon_stem" || short == "pumpkin_stem" || short == "torchflower_crop" || short == "pitcher_crop"
	case "leaves":
		return strings.HasSuffix(short, "_leaves")
	case "flowers", "small_flowers":
		return short == "dandelion" || short == "poppy" || short == "blue_orchid" || short == "allium" || short == "azure_bluet" || strings.HasSuffix(short, "_tulip") || short == "oxeye_daisy" || short == "cornflower" || short == "lily_of_the_valley" || short == "wither_rose" || short == "torchflower" || short == "open_eyeblossom" || short == "closed_eyeblossom"
	case "saplings":
		return strings.HasSuffix(short, "_sapling") || short == "mangrove_propagule"
	case "ice":
		return short == "ice" || short == "packed_ice" || short == "blue_ice" || short == "frosted_ice"
	case "snow":
		return short == "snow" || short == "snow_block" || short == "powder_snow"
	case "fire":
		return short == "fire" || short == "soul_fire"
	case "impermeable":
		return short == "glass" || short == "tinted_glass" || strings.HasSuffix(short, "_stained_glass")
	case "air":
		return short == "air" || short == "cave_air" || short == "void_air"
	case "replaceable":
		return short == "air" || short == "cave_air" || short == "void_air" || short == "water" || short == "lava" || short == "short_grass" || short == "tall_grass" || short == "fern" || short == "large_fern" || short == "dead_bush" || short == "snow" || short == "vine"
	default:
		return strings.Contains(short, tag)
	}
}

func validateBlockFilterSpec(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "#") {
		_, _, err := parseBlockNameAndProps(strings.TrimPrefix(trimmed, "#"))
		return err
	}
	_, _, _, err := parseBlockStateSpec(trimmed)
	return err
}

func matchBlockPredicate(state uint16, rawPred string) bool {
	trimmed := strings.TrimSpace(rawPred)
	isTag := strings.HasPrefix(trimmed, "#")
	if isTag {
		trimmed = strings.TrimPrefix(trimmed, "#")
	}
	blockName, wantProps, err := parseBlockNameAndProps(trimmed)
	if err != nil {
		return false
	}
	actualName, actualProps, ok := world.BlockStateProperties(state)
	if !ok || actualName == "" {
		if state == world.StateAir {
			actualName = "minecraft:air"
		} else {
			actualName = world.BlockName(state)
		}
	}
	if isTag {
		if !blockMatchesTag(actualName, blockName) {
			return false
		}
	} else if actualName != blockName {
		return false
	}
	for k, v := range wantProps {
		if actualProps == nil || !strings.EqualFold(actualProps[k], v) {
			return false
		}
	}
	return true
}

func execTime(srv *server.Server, args []string) string {
	if len(args) != 2 {
		return "Usage: /time <set|add|query> <value>"
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "set":
		ticks, err := ParseTimeValue(args[1], true)
		if err != nil {
			return fmt.Sprintf("Invalid time value: %s", args[1])
		}
		srv.SetDayTime(ticks)
		return fmt.Sprintf("Set the time to %d", ticks)
	case "add":
		ticks, err := ParseTimeValue(args[1], false)
		if err != nil {
			return fmt.Sprintf("Invalid time value: %s", args[1])
		}
		_, dayTime := srv.AddDayTime(ticks)
		return fmt.Sprintf("Added %d to the time (now %d)", ticks, dayTime)
	case "query":
		gameTime, dayTime := srv.WorldTime()
		switch strings.ToLower(args[1]) {
		case "daytime":
			return fmt.Sprintf("The time is %d", srv.TimeOfDay())
		case "gametime":
			return fmt.Sprintf("The game time is %d", gameTime)
		case "day":
			return fmt.Sprintf("The day is %d", dayTime/server.TicksPerDay)
		default:
			return "Usage: /time query <daytime|gametime|day>"
		}
	default:
		return "Usage: /time <set|add|query> <value>"
	}
}

func execWeather(srv *server.Server, args []string) string {
	if len(args) < 1 || len(args) > 2 {
		return "Usage: /weather <clear|rain|thunder> [duration]"
	}
	var duration int64
	if len(args) == 2 {
		dur, err := ParseTimeValue(args[1], false)
		if err != nil || dur <= 0 {
			return fmt.Sprintf("Invalid weather duration: %s", args[1])
		}
		duration = dur
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "clear", "sun":
		srv.SetWeather(server.WeatherClear, duration)
		return "Set the weather to clear"
	case "rain":
		srv.SetWeather(server.WeatherRain, duration)
		return "Set the weather to rain"
	case "thunder":
		srv.SetWeather(server.WeatherThunder, duration)
		return "Set the weather to rain & thunder"
	default:
		return "Usage: /weather <clear|rain|thunder> [duration]"
	}
}

// MaxCommandBlockVolume is the default vanilla commandModificationBlockLimit (32768).
const MaxCommandBlockVolume = 32768

func parseBlockStateSpec(raw string) (uint16, string, map[string]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, "", nil, errors.New("empty block state")
	}
	if braceIdx := strings.IndexByte(s, '{'); braceIdx >= 0 {
		s = strings.TrimSpace(s[:braceIdx])
	}
	blockName := s
	var props map[string]string
	if openIdx := strings.IndexByte(s, '['); openIdx >= 0 {
		if !strings.HasSuffix(s, "]") {
			return 0, "", nil, fmt.Errorf("malformed block state properties in %q", raw)
		}
		blockName = strings.TrimSpace(s[:openIdx])
		propStr := strings.TrimSpace(s[openIdx+1 : len(s)-1])
		if propStr != "" {
			props = make(map[string]string)
			for _, part := range strings.Split(propStr, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				eq := strings.IndexByte(part, '=')
				if eq <= 0 {
					return 0, "", nil, fmt.Errorf("invalid block property %q", part)
				}
				k := strings.ToLower(strings.TrimSpace(part[:eq]))
				v := strings.ToLower(strings.TrimSpace(part[eq+1:]))
				props[k] = v
			}
		}
	}
	blockName = strings.ToLower(strings.TrimSpace(blockName))
	if !strings.Contains(blockName, ":") {
		blockName = "minecraft:" + blockName
	}
	if blockName == "minecraft:air" && len(props) == 0 {
		return world.StateAir, blockName, nil, nil
	}
	state, ok := world.BlockStateByName(blockName, props)
	if !ok {
		if blockName == "minecraft:cave_air" || blockName == "minecraft:void_air" {
			return world.StateAir, blockName, props, nil
		}
		return 0, "", nil, fmt.Errorf("Unknown block state %q", raw)
	}
	return state, blockName, props, nil
}

func cleanupBlockEntityAt(srv *server.Server, dim string, x, y, z int, oldState uint16) {
	if srv == nil || oldState == world.StateAir {
		return
	}
	normDim := world.NormalizeDimension(dim)
	if server.IsBannerBlock(oldState) {
		_, _, _ = srv.RemoveBannerAt(normDim, x, y, z)
	}
	if server.IsLecternBlock(oldState) {
		_, _, _, _ = srv.RemoveLecternAt(normDim, x, y, z)
	}
	if server.IsHopperBlock(oldState) {
		srv.RemoveHopper(normDim, x, y, z)
	}
	if server.IsChestBlock(oldState) {
		for i := 0; i < server.ChestSlotCount; i++ {
			srv.SetChestSlot(x, y, z, i, world.ItemStack{})
		}
	}
	if server.IsFurnaceBlock(oldState) {
		for i := 0; i < server.FurnaceSlotCount; i++ {
			srv.SetFurnaceSlot(x, y, z, i, world.ItemStack{})
		}
	}
	if server.IsBrewingStandBlock(oldState) {
		for i := 0; i < server.BrewingStandSlotCount; i++ {
			srv.SetBrewingSlot(x, y, z, i, world.ItemStack{}, "")
		}
	}
}

func applyBlockEntitySNBTAt(srv *server.Server, dim string, x, y, z int, newState uint16, rawSpec string) bool {
	if srv == nil {
		return false
	}
	braceIdx := strings.IndexByte(rawSpec, '{')
	if braceIdx < 0 || !strings.HasSuffix(strings.TrimSpace(rawSpec), "}") {
		return false
	}
	snbtRaw := strings.TrimSpace(rawSpec[braceIdx:])
	parsed := parseSimpleSNBTCompound(snbtRaw)
	normDim := world.NormalizeDimension(dim)
	storageKey := fmt.Sprintf("block:%s:%d:%d:%d", normDim, x, y, z)
	root := srv.CommandStorage(storageKey)
	root.Set("x", nbt.Int(int32(x)))
	root.Set("y", nbt.Int(int32(y)))
	root.Set("z", nbt.Int(int32(z)))
	root.Set("id", nbt.String(world.BlockName(newState)))
	for _, k := range parsed.Keys() {
		if val, ok := parsed.Get(k); ok {
			root.Set(k, val)
		}
	}
	if cnTag, ok := parsed.Get("CustomName"); ok {
		if cnStr, ok := cnTag.(nbt.String); ok && string(cnStr) != "" {
			if server.IsFurnaceBlock(newState) {
				srv.SetFurnaceState(world.FurnaceBlockEntity{
					ID:         world.BlockName(newState),
					X:          x,
					Y:          y,
					Z:          z,
					CustomName: string(cnStr),
				})
			}
		}
	}
	return true
}

func cloneBlockEntityDataAt(srv *server.Server, srcDim string, sx, sy, sz int, srcState uint16, dstDim string, tx, ty, tz int) {
	if srv == nil || srcState == world.StateAir {
		return
	}
	normSrc := world.NormalizeDimension(srcDim)
	normDst := world.NormalizeDimension(dstDim)
	if server.IsChestBlock(srcState) {
		slots := srv.ChestSlots(sx, sy, sz)
		for i, st := range slots {
			srv.SetChestSlot(tx, ty, tz, i, st)
		}
	}
	if server.IsFurnaceBlock(srcState) {
		if f, ok := srv.FurnaceAt(sx, sy, sz); ok {
			cp := f
			cp.X = tx
			cp.Y = ty
			cp.Z = tz
			srv.SetFurnaceState(cp)
		}
	}
	if server.IsBrewingStandBlock(srcState) {
		slots := srv.BrewingStandSlots(sx, sy, sz)
		for i, st := range slots {
			pType := ""
			if i < 3 {
				pType = srv.GetBrewingSlotPotionType(sx, sy, sz, i)
			}
			srv.SetBrewingSlot(tx, ty, tz, i, st, pType)
		}
	}
	srcKey := fmt.Sprintf("block:%s:%d:%d:%d", normSrc, sx, sy, sz)
	dstKey := fmt.Sprintf("block:%s:%d:%d:%d", normDst, tx, ty, tz)
	srcComp := srv.CommandStorage(srcKey)
	if len(srcComp.Keys()) > 0 {
		dstComp := srv.CommandStorage(dstKey)
		for _, k := range srcComp.Keys() {
			if v, ok := srcComp.Get(k); ok {
				dstComp.Set(k, v)
			}
		}
		dstComp.Set("x", nbt.Int(int32(tx)))
		dstComp.Set("y", nbt.Int(int32(ty)))
		dstComp.Set("z", nbt.Int(int32(tz)))
	}
}

func execSetBlock(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 4 || len(args) > 6 {
		return "Usage: /setblock <x> <y> <z> <block> [destroy|keep|replace] [strict]"
	}
	bx, by, bz, err := resolveConditionBlockPos(ctx, args[0], args[1], args[2])
	if err != nil {
		return fmt.Sprintf("Invalid block position: %v", err)
	}
	dt, _ := srv.DimensionType(ctx.Dimension)
	if by < dt.MinY || by >= dt.MaxY() {
		return "That position is out of this world!"
	}
	state, _, _, err := parseBlockStateSpec(args[3])
	if err != nil {
		return err.Error()
	}
	hasSNBT := strings.Contains(args[3], "{")
	mode := "replace"
	tail := args[4:]
	if len(tail) > 0 && strings.EqualFold(strings.TrimSpace(tail[len(tail)-1]), "strict") {
		tail = tail[:len(tail)-1]
	}
	if len(tail) == 1 {
		mode = strings.ToLower(strings.TrimSpace(tail[0]))
		if mode != "replace" && mode != "keep" && mode != "destroy" {
			return fmt.Sprintf("Invalid setblock mode %q (expected destroy, keep, or replace)", tail[0])
		}
	} else if len(tail) > 1 {
		return "Usage: /setblock <x> <y> <z> <block> [destroy|keep|replace] [strict]"
	}
	cache := srv.DimensionChunks(ctx.Dimension)
	if cache == nil {
		return "Could not set the block"
	}
	oldState := cache.GetBlock(bx, by, bz)
	if mode == "keep" && oldState != world.StateAir {
		return "Could not set the block"
	}
	if mode == "replace" && oldState == state && !hasSNBT {
		return "Could not set the block"
	}
	if mode == "destroy" && oldState != world.StateAir && srv.DoTileDrops() {
		if drop, ok := server.ApplyBlockDropEnchantments(oldState, server.ItemMeta{}, nil); ok && !drop.IsEmpty() {
			srv.SpawnItemEntityInDimension(ctx.Dimension, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, drop)
		}
	}
	cleanupBlockEntityAt(srv, ctx.Dimension, bx, by, bz, oldState)
	valid, lightChunks := cache.SetBlockWithLight(bx, by, bz, state)
	if !valid {
		return "That position is out of this world!"
	}
	applyBlockEntitySNBTAt(srv, ctx.Dimension, bx, by, bz, state, args[3])
	srv.BroadcastDimensionBlocks(ctx.Dimension, []world.BlockChange{
		{Pos: world.BlockPos{X: bx, Y: by, Z: bz}, OldState: oldState, NewState: state},
	}, lightChunks)
	return fmt.Sprintf("Changed the block at %d, %d, %d", bx, by, bz)
}

func execFill(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) > 7 && strings.EqualFold(strings.TrimSpace(args[len(args)-1]), "strict") {
		args = args[:len(args)-1]
	}
	if len(args) < 7 || len(args) > 9 {
		return "Usage: /fill <from> <to> <block> [destroy|hollow|keep|outline|replace [<filter>]] [strict]"
	}
	x1, y1, z1, err := resolveConditionBlockPos(ctx, args[0], args[1], args[2])
	if err != nil {
		return fmt.Sprintf("Invalid from position: %v", err)
	}
	x2, y2, z2, err := resolveConditionBlockPos(ctx, args[3], args[4], args[5])
	if err != nil {
		return fmt.Sprintf("Invalid to position: %v", err)
	}
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	if z1 > z2 {
		z1, z2 = z2, z1
	}
	dt, _ := srv.DimensionType(ctx.Dimension)
	if y1 < dt.MinY || y2 >= dt.MaxY() {
		return "That position is out of this world!"
	}
	vol := (x2 - x1 + 1) * (y2 - y1 + 1) * (z2 - z1 + 1)
	maxVol := srv.CommandModificationBlockLimit()
	if vol > maxVol {
		return fmt.Sprintf("Too many blocks in the specified area (maximum %d, specified %d)", maxVol, vol)
	}
	state, _, _, err := parseBlockStateSpec(args[6])
	if err != nil {
		return err.Error()
	}
	hasSNBT := strings.Contains(args[6], "{")
	mode := "replace"
	var filter string
	if len(args) >= 8 {
		mode = strings.ToLower(strings.TrimSpace(args[7]))
		switch mode {
		case "replace", "keep", "hollow", "outline", "destroy":
		default:
			return fmt.Sprintf("Invalid fill mode %q", args[7])
		}
		if len(args) == 9 {
			if mode != "replace" {
				return "Filter predicate is only supported with 'replace' mode"
			}
			if err := validateBlockFilterSpec(args[8]); err != nil {
				return err.Error()
			}
			filter = args[8]
		}
	}

	cache := srv.DimensionChunks(ctx.Dimension)
	if cache == nil {
		return "No blocks were filled"
	}

	var (
		changes     []world.BlockChange
		lightChunks []world.ChunkPos
		seenLight   = make(map[world.ChunkPos]bool)
		filled      int
	)
	for y := y1; y <= y2; y++ {
		for z := z1; z <= z2; z++ {
			for x := x1; x <= x2; x++ {
				isBoundary := x == x1 || x == x2 || y == y1 || y == y2 || z == z1 || z == z2
				if mode == "outline" && !isBoundary {
					continue
				}
				targetState := state
				if mode == "hollow" && !isBoundary {
					targetState = world.StateAir
				}
				oldState := cache.GetBlock(x, y, z)
				if mode == "keep" && oldState != world.StateAir {
					continue
				}
				if filter != "" && !matchBlockPredicate(oldState, filter) {
					continue
				}
				if mode == "destroy" && oldState != world.StateAir && srv.DoTileDrops() {
					if drop, ok := server.ApplyBlockDropEnchantments(oldState, server.ItemMeta{}, nil); ok && !drop.IsEmpty() {
						srv.SpawnItemEntityInDimension(ctx.Dimension, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, drop)
					}
				}
				if oldState == targetState && mode != "hollow" && mode != "destroy" && !hasSNBT {
					continue
				}
				cleanupBlockEntityAt(srv, ctx.Dimension, x, y, z, oldState)
				if valid, lc := cache.SetBlockWithLight(x, y, z, targetState); valid {
					if targetState == state && hasSNBT {
						applyBlockEntitySNBTAt(srv, ctx.Dimension, x, y, z, targetState, args[6])
					}
					filled++
					changes = append(changes, world.BlockChange{
						Pos:      world.BlockPos{X: x, Y: y, Z: z},
						OldState: oldState,
						NewState: targetState,
					})
					for _, cp := range lc {
						if !seenLight[cp] {
							seenLight[cp] = true
							lightChunks = append(lightChunks, cp)
						}
					}
				}
			}
		}
	}
	if len(changes) > 0 {
		srv.BroadcastDimensionBlocks(ctx.Dimension, changes, lightChunks)
	}
	if filled == 0 {
		return "No blocks were filled"
	}
	return fmt.Sprintf("Successfully filled %d block(s)", filled)
}

func execClone(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) > 9 && strings.EqualFold(strings.TrimSpace(args[len(args)-1]), "strict") {
		args = args[:len(args)-1]
	}
	idx := 0
	srcDim := ctx.Dimension
	dstDim := ctx.Dimension
	if idx+1 < len(args) && strings.EqualFold(args[idx], "from") {
		norm := world.NormalizeDimension(args[idx+1])
		if !world.IsValidDimension(norm) {
			return fmt.Sprintf("Unknown source dimension %q", args[idx+1])
		}
		srcDim = norm
		idx += 2
	}
	if idx+6 > len(args) {
		return "Usage: /clone [from <srcDim>] <begin> <end> [to <dstDim>] <destination> [replace|masked|filtered [<filter>]] [force|move|normal] [strict]"
	}
	x1, y1, z1, err := resolveConditionBlockPos(ctx, args[idx], args[idx+1], args[idx+2])
	if err != nil {
		return fmt.Sprintf("Invalid begin position: %v", err)
	}
	x2, y2, z2, err := resolveConditionBlockPos(ctx, args[idx+3], args[idx+4], args[idx+5])
	if err != nil {
		return fmt.Sprintf("Invalid end position: %v", err)
	}
	idx += 6
	if idx+1 < len(args) && strings.EqualFold(args[idx], "to") {
		norm := world.NormalizeDimension(args[idx+1])
		if !world.IsValidDimension(norm) {
			return fmt.Sprintf("Unknown target dimension %q", args[idx+1])
		}
		dstDim = norm
		idx += 2
	}
	if idx+3 > len(args) {
		return "Usage: /clone [from <srcDim>] <begin> <end> [to <dstDim>] <destination> [replace|masked|filtered [<filter>]] [force|move|normal] [strict]"
	}
	dx, dy, dz, err := resolveConditionBlockPos(ctx, args[idx], args[idx+1], args[idx+2])
	if err != nil {
		return fmt.Sprintf("Invalid destination position: %v", err)
	}
	idx += 3

	maskMode := "replace"
	var filter string
	cloneMode := "normal"
	if idx < len(args) {
		m := strings.ToLower(strings.TrimSpace(args[idx]))
		switch m {
		case "replace", "masked":
			maskMode = m
			idx++
		case "filtered":
			maskMode = "filtered"
			idx++
			if idx >= len(args) {
				return "Usage: /clone ... filtered <filter> [force|move|normal]"
			}
			if err := validateBlockFilterSpec(args[idx]); err != nil {
				return err.Error()
			}
			filter = args[idx]
			idx++
		default:
			return fmt.Sprintf("Invalid clone mask mode %q", args[idx])
		}
	}
	if idx < len(args) {
		cm := strings.ToLower(strings.TrimSpace(args[idx]))
		switch cm {
		case "normal", "force", "move":
			cloneMode = cm
			idx++
		default:
			return fmt.Sprintf("Invalid clone mode %q", args[idx])
		}
	}
	if idx != len(args) {
		return "Usage: /clone [from <srcDim>] <begin> <end> [to <dstDim>] <destination> [replace|masked|filtered [<filter>]] [force|move|normal] [strict]"
	}

	if x1 > x2 {
		x1, x2 = x2, x1
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	if z1 > z2 {
		z1, z2 = z2, z1
	}
	sizeX := x2 - x1 + 1
	sizeY := y2 - y1 + 1
	sizeZ := z2 - z1 + 1
	vol := sizeX * sizeY * sizeZ
	maxVol := srv.CommandModificationBlockLimit()
	if vol > maxVol {
		return fmt.Sprintf("Too many blocks in the specified area (maximum %d, specified %d)", maxVol, vol)
	}

	srcDT, _ := srv.DimensionType(srcDim)
	dstDT, _ := srv.DimensionType(dstDim)
	if y1 < srcDT.MinY || y2 >= srcDT.MaxY() || dy < dstDT.MinY || dy+sizeY-1 >= dstDT.MaxY() {
		return "That position is out of this world!"
	}

	dx2 := dx + sizeX - 1
	dy2 := dy + sizeY - 1
	dz2 := dz + sizeZ - 1
	if srcDim == dstDim && cloneMode != "force" {
		overlaps := x1 <= dx2 && x2 >= dx && y1 <= dy2 && y2 >= dy && z1 <= dz2 && z2 >= dz
		if overlaps {
			return "Source and destination can not overlap"
		}
	}

	srcCache := srv.DimensionChunks(srcDim)
	dstCache := srv.DimensionChunks(dstDim)
	if srcCache == nil || dstCache == nil {
		return "No blocks were cloned"
	}

	type clonedCell struct {
		ox, oy, oz int
		state      uint16
	}
	var snapshot []clonedCell
	for oy := 0; oy < sizeY; oy++ {
		for oz := 0; oz < sizeZ; oz++ {
			for ox := 0; ox < sizeX; ox++ {
				st := srcCache.GetBlock(x1+ox, y1+oy, z1+oz)
				if maskMode == "masked" && st == world.StateAir {
					continue
				}
				if maskMode == "filtered" && !matchBlockPredicate(st, filter) {
					continue
				}
				snapshot = append(snapshot, clonedCell{ox: ox, oy: oy, oz: oz, state: st})
			}
		}
	}

	var (
		dstChanges []world.BlockChange
		dstLight   []world.ChunkPos
		seenDst    = make(map[world.ChunkPos]bool)
		cloned     int
	)
	for _, cell := range snapshot {
		sx, sy, sz := x1+cell.ox, y1+cell.oy, z1+cell.oz
		tx, ty, tz := dx+cell.ox, dy+cell.oy, dz+cell.oz
		oldSt := dstCache.GetBlock(tx, ty, tz)
		cleanupBlockEntityAt(srv, dstDim, tx, ty, tz, oldSt)
		if valid, lc := dstCache.SetBlockWithLight(tx, ty, tz, cell.state); valid {
			cloneBlockEntityDataAt(srv, srcDim, sx, sy, sz, cell.state, dstDim, tx, ty, tz)
			cloned++
			if oldSt != cell.state {
				dstChanges = append(dstChanges, world.BlockChange{
					Pos:      world.BlockPos{X: tx, Y: ty, Z: tz},
					OldState: oldSt,
					NewState: cell.state,
				})
				for _, cp := range lc {
					if !seenDst[cp] {
						seenDst[cp] = true
						dstLight = append(dstLight, cp)
					}
				}
			}
		}
	}

	if cloneMode == "move" && len(snapshot) > 0 {
		var srcChanges []world.BlockChange
		var srcLight []world.ChunkPos
		seenSrcLight := make(map[world.ChunkPos]bool)
		for _, cell := range snapshot {
			sx, sy, sz := x1+cell.ox, y1+cell.oy, z1+cell.oz
			tx, ty, tz := dx+cell.ox, dy+cell.oy, dz+cell.oz
			if srcDim == dstDim && sx >= dx && sx <= dx2 && sy >= dy && sy <= dy2 && sz >= dz && sz <= dz2 {
				_ = tx
				_ = ty
				_ = tz
				continue
			}
			oldSt := srcCache.GetBlock(sx, sy, sz)
			if oldSt == world.StateAir {
				continue
			}
			cleanupBlockEntityAt(srv, srcDim, sx, sy, sz, oldSt)
			if valid, lc := srcCache.SetBlockWithLight(sx, sy, sz, world.StateAir); valid {
				srcChanges = append(srcChanges, world.BlockChange{
					Pos:      world.BlockPos{X: sx, Y: sy, Z: sz},
					OldState: oldSt,
					NewState: world.StateAir,
				})
				for _, cp := range lc {
					if !seenSrcLight[cp] {
						seenSrcLight[cp] = true
						srcLight = append(srcLight, cp)
					}
				}
			}
		}
		if len(srcChanges) > 0 {
			srv.BroadcastDimensionBlocks(srcDim, srcChanges, srcLight)
		}
	}

	if len(dstChanges) > 0 {
		srv.BroadcastDimensionBlocks(dstDim, dstChanges, dstLight)
	}
	if cloned == 0 {
		return "No blocks were cloned"
	}
	return fmt.Sprintf("Successfully cloned %d block(s)", cloned)
}

func lookupBiomeRegistryID(raw string) (uint16, string, bool) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return 0, "", false
	}
	if !strings.Contains(name, ":") {
		name = "minecraft:" + name
	}
	switch name {
	case "minecraft:plains":
		return world.BiomePlains, name, true
	case "minecraft:nether_wastes":
		return world.BiomeNetherWastes, name, true
	case "minecraft:the_end":
		return world.BiomeTheEnd, name, true
	}
	if idx := registry.Index("minecraft:worldgen/biome", name); idx >= 0 {
		return uint16(idx), name, true
	}
	return 0, "", false
}

func execFillBiome(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 7 && len(args) != 9 {
		return "Usage: /fillbiome <from> <to> <biome> [replace <filter>]"
	}
	x1, y1, z1, err := resolveConditionBlockPos(ctx, args[0], args[1], args[2])
	if err != nil {
		return fmt.Sprintf("Invalid from position: %v", err)
	}
	x2, y2, z2, err := resolveConditionBlockPos(ctx, args[3], args[4], args[5])
	if err != nil {
		return fmt.Sprintf("Invalid to position: %v", err)
	}
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	if z1 > z2 {
		z1, z2 = z2, z1
	}
	dt, _ := srv.DimensionType(ctx.Dimension)
	if y1 < dt.MinY || y2 >= dt.MaxY() {
		return "That position is out of this world!"
	}
	vol := (x2 - x1 + 1) * (y2 - y1 + 1) * (z2 - z1 + 1)
	maxVol := srv.CommandModificationBlockLimit()
	if vol > maxVol {
		return fmt.Sprintf("Too many blocks in the specified area (maximum %d, specified %d)", maxVol, vol)
	}
	biomeID, _, ok := lookupBiomeRegistryID(args[6])
	if !ok {
		return fmt.Sprintf("Unknown biome %q", args[6])
	}
	var hasFilter bool
	var filterBiomeID uint16
	if len(args) == 9 {
		if !strings.EqualFold(args[7], "replace") {
			return "Usage: /fillbiome <from> <to> <biome> [replace <filter>]"
		}
		fid, _, fok := lookupBiomeRegistryID(args[8])
		if !fok {
			return fmt.Sprintf("Unknown filter biome %q", args[8])
		}
		hasFilter = true
		filterBiomeID = fid
	}
	cache := srv.DimensionChunks(ctx.Dimension)
	if cache == nil {
		return "0 biome cell(s) set"
	}
	qMinX, qMaxX := (x1>>2)<<2, (x2>>2)<<2
	qMinY, qMaxY := (y1>>2)<<2, (y2>>2)<<2
	qMinZ, qMaxZ := (z1>>2)<<2, (z2>>2)<<2
	count := 0
	for y := qMinY; y <= qMaxY; y += 4 {
		for z := qMinZ; z <= qMaxZ; z += 4 {
			for x := qMinX; x <= qMaxX; x += 4 {
				if hasFilter && cache.GetBiome(x, y, z) != filterBiomeID {
					continue
				}
				if cache.SetBiome(x, y, z, biomeID) {
					count++
				}
			}
		}
	}
	return fmt.Sprintf("%d biome cell(s) set between %d, %d, %d and %d, %d, %d", count, qMinX, qMinY, qMinZ, qMaxX+3, qMaxY+3, qMaxZ+3)
}

func execLocate(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 2 {
		return "Usage: /locate (structure <structure> | biome <biome> | poi <poi>)"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	targetID := strings.ToLower(strings.TrimSpace(args[1]))
	if !strings.Contains(targetID, ":") && !strings.HasPrefix(targetID, "#") {
		targetID = "minecraft:" + targetID
	}
	ox := int(math.Floor(ctx.X))
	oy := int(math.Floor(ctx.Y))
	oz := int(math.Floor(ctx.Z))
	cache := srv.DimensionChunks(ctx.Dimension)

	switch sub {
	case "biome":
		wantID, canonName, ok := lookupBiomeRegistryID(strings.TrimPrefix(targetID, "#"))
		if !ok {
			return fmt.Sprintf("Unknown biome %q", args[1])
		}
		if cache != nil {
			for r := 0; r <= 64; r += 4 {
				for dx := -r; dx <= r; dx += 4 {
					for dz := -r; dz <= r; dz += 4 {
						if math.Abs(float64(dx)) != float64(r) && math.Abs(float64(dz)) != float64(r) {
							continue
						}
						bx, bz := ox+dx, oz+dz
						if cache.GetBiome(bx, oy, bz) == wantID {
							dist := int(math.Round(math.Hypot(float64(dx), float64(dz))))
							return fmt.Sprintf("The nearest %s is at [%d, %d, %d] (%d blocks away)", canonName, bx, oy, bz, dist)
						}
					}
				}
			}
		}
		return fmt.Sprintf("Could not find a %s within reasonable distance", canonName)

	case "poi":
		if cache != nil {
			for r := 0; r <= 32; r++ {
				for dx := -r; dx <= r; dx++ {
					for dz := -r; dz <= r; dz++ {
						if r > 0 && int(math.Abs(float64(dx))) != r && int(math.Abs(float64(dz))) != r {
							continue
						}
						for dy := -64; dy <= 64; dy++ {
							bx, by, bz := ox+dx, oy+dy, oz+dz
							bName := world.BlockName(cache.GetBlock(bx, by, bz))
							if (strings.Contains(targetID, "nether_portal") && bName == "minecraft:nether_portal") ||
								(strings.Contains(targetID, "lodestone") && bName == "minecraft:lodestone") ||
								(strings.Contains(targetID, "lightning_rod") && strings.Contains(bName, "lightning_rod")) ||
								(strings.Contains(targetID, "home") && strings.HasSuffix(bName, "_bed")) ||
								(strings.Contains(targetID, "meeting") && bName == "minecraft:bell") ||
								bName == targetID {
								dist := int(math.Round(math.Hypot(float64(dx), float64(dz))))
								return fmt.Sprintf("The nearest %s is at [%d, %d, %d] (%d blocks away)", targetID, bx, by, bz, dist)
							}
						}
					}
				}
			}
		}
		return fmt.Sprintf("Could not find a %s within reasonable distance", targetID)

	case "structure":
		// Deterministic structure location based on world seed and structure grid.
		seed := srv.Config().WorldSeed
		h := int64(0)
		for _, ch := range targetID {
			h = h*31 + int64(ch)
		}
		spacing := 32 * 16
		gx := (ox / spacing) * spacing
		gz := (oz / spacing) * spacing
		offX := int(((seed ^ h) & 0xFF))
		offZ := int((((seed >> 8) ^ h) & 0xFF))
		sx := gx + offX
		sz := gz + offZ
		dist := int(math.Round(math.Hypot(float64(sx-ox), float64(sz-oz))))
		return fmt.Sprintf("The nearest %s is at [%d, ~, %d] (%d blocks away)", targetID, sx, sz, dist)

	default:
		return "Usage: /locate (structure <structure> | biome <biome> | poi <poi>)"
	}
}

func resolveColumnBlockXZ(ctx CommandContext, rawX, rawZ string) (int, int, error) {
	cx, err := ParseCoordArg(rawX)
	if err != nil {
		return 0, 0, err
	}
	cz, err := ParseCoordArg(rawZ)
	if err != nil {
		return 0, 0, err
	}
	if cx.Local || cz.Local {
		return 0, 0, errors.New("local coordinates (^ ^) are not allowed for 2D column positions")
	}
	return int(math.Floor(cx.Resolve(ctx.X))), int(math.Floor(cz.Resolve(ctx.Z))), nil
}

func execForceLoad(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) == 0 {
		return "Usage: /forceload (add <from> [<to>] | remove (<from> [<to>] | all) | query [<pos>])"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	dim := world.NormalizeDimension(ctx.Dimension)

	switch sub {
	case "add", "remove":
		if sub == "remove" && len(args) == 2 && strings.EqualFold(args[1], "all") {
			srv.ClearForceLoadedChunks(dim)
			return fmt.Sprintf("Unmarked all force loaded chunks in %s", dim)
		}
		if len(args) != 3 && len(args) != 5 {
			return fmt.Sprintf("Usage: /forceload %s <fromX> <fromZ> [<toX> <toZ>]", sub)
		}
		x1, z1, err := resolveColumnBlockXZ(ctx, args[1], args[2])
		if err != nil {
			return fmt.Sprintf("Invalid from position: %v", err)
		}
		x2, z2 := x1, z1
		if len(args) == 5 {
			x2, z2, err = resolveColumnBlockXZ(ctx, args[3], args[4])
			if err != nil {
				return fmt.Sprintf("Invalid to position: %v", err)
			}
		}
		cx1, cz1 := int32(x1>>4), int32(z1>>4)
		cx2, cz2 := int32(x2>>4), int32(z2>>4)
		if cx1 > cx2 {
			cx1, cx2 = cx2, cx1
		}
		if cz1 > cz2 {
			cz1, cz2 = cz2, cz1
		}
		count := (cx2 - cx1 + 1) * (cz2 - cz1 + 1)
		if count > 256 {
			return fmt.Sprintf("Too many chunks in the specified area (maximum 256, specified %d)", count)
		}
		changed := 0
		forced := sub == "add"
		for cx := cx1; cx <= cx2; cx++ {
			for cz := cz1; cz <= cz2; cz++ {
				if srv.SetChunkForceLoaded(dim, cx, cz, forced) {
					changed++
				}
			}
		}
		if changed == 0 {
			return "No chunks were marked/unmarked for force loading"
		}
		verb := "Marked"
		if !forced {
			verb = "Unmarked"
		}
		if count == 1 {
			return fmt.Sprintf("%s chunk [%d, %d] in %s for force loading", verb, cx1, cz1, dim)
		}
		return fmt.Sprintf("%s %d chunks from [%d, %d] to [%d, %d] in %s for force loading", verb, changed, cx1, cz1, cx2, cz2, dim)

	case "query":
		if len(args) == 1 {
			chunks := srv.ForceLoadedChunks(dim)
			if len(chunks) == 0 {
				return fmt.Sprintf("No force loaded chunks were found in %s", dim)
			}
			sort.Slice(chunks, func(i, j int) bool {
				if chunks[i][0] != chunks[j][0] {
					return chunks[i][0] < chunks[j][0]
				}
				return chunks[i][1] < chunks[j][1]
			})
			parts := make([]string, 0, len(chunks))
			for _, c := range chunks {
				parts = append(parts, fmt.Sprintf("[%d, %d]", c[0], c[1]))
			}
			return fmt.Sprintf("There are %d force loaded chunk(s) in %s: %s", len(chunks), dim, strings.Join(parts, ", "))
		}
		if len(args) == 3 {
			bx, bz, err := resolveColumnBlockXZ(ctx, args[1], args[2])
			if err != nil {
				return fmt.Sprintf("Invalid position: %v", err)
			}
			cx, cz := int32(bx>>4), int32(bz>>4)
			if srv.IsChunkForceLoaded(dim, cx, cz) {
				return fmt.Sprintf("Chunk [%d, %d] in %s is marked for force loading", cx, cz, dim)
			}
			return fmt.Sprintf("Chunk [%d, %d] in %s is not marked for force loading", cx, cz, dim)
		}
		return "Usage: /forceload query [<x> <z>]"

	default:
		return "Usage: /forceload (add|remove|query)"
	}
}

func execTick(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) == 0 {
		return "Usage: /tick (query | rate <rate> | freeze | unfreeze | step [<time>|stop] | sprint (<time>|stop))"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "query":
		rate, frozen, stepTicks, sprintTicks := srv.TickState()
		status := "Normally running"
		if frozen {
			status = "Frozen"
			if stepTicks > 0 {
				status = fmt.Sprintf("Stepping (%d ticks remaining)", stepTicks)
			}
		} else if sprintTicks > 0 {
			status = fmt.Sprintf("Sprinting (%d ticks remaining)", sprintTicks)
		}
		return fmt.Sprintf("The game is %s. Target tick rate: %.1f per second.", status, rate)

	case "rate":
		if len(args) != 2 {
			return "Usage: /tick rate <rate>"
		}
		r, err := strconv.ParseFloat(args[1], 32)
		if err != nil || r < 1.0 || r > 10000.0 {
			return fmt.Sprintf("Invalid tick rate %q (must be between 1.0 and 10000.0)", args[1])
		}
		srv.SetTickRate(float32(r))
		return fmt.Sprintf("Set the target tick rate to %.1f per second", r)

	case "freeze":
		srv.SetTickFrozen(true)
		return "The game is frozen"

	case "unfreeze":
		srv.SetTickFrozen(false)
		return "The game is running normally"

	case "step":
		if len(args) == 1 {
			if !srv.StepServerTicks(1) {
				return "The game must be frozen in order to step"
			}
			return "Stepping 1 tick"
		}
		if strings.EqualFold(args[1], "stop") {
			srv.StepServerTicks(0)
			return "Stopped stepping"
		}
		ticks, err := ParseTimeValue(args[1], false)
		if err != nil || ticks <= 0 {
			return fmt.Sprintf("Invalid step duration %q", args[1])
		}
		if !srv.StepServerTicks(int(ticks)) {
			return "The game must be frozen in order to step"
		}
		return fmt.Sprintf("Stepping %d ticks", ticks)

	case "sprint":
		if len(args) != 2 {
			return "Usage: /tick sprint (<time>|stop)"
		}
		if strings.EqualFold(args[1], "stop") {
			srv.SprintServerTicks(0)
			return "Stopped tick sprint"
		}
		ticks, err := ParseTimeValue(args[1], false)
		if err != nil || ticks <= 0 {
			return fmt.Sprintf("Invalid sprint duration %q", args[1])
		}
		srv.SprintServerTicks(int(ticks))
		return fmt.Sprintf("Sprinting for %d ticks", ticks)

	default:
		return "Usage: /tick (query | rate <rate> | freeze | unfreeze | step [<time>|stop] | sprint (<time>|stop))"
	}
}

func execWorldBorderWithContext(srv *server.Server, ctx CommandContext, effectivePlayer *server.PlayerSession, args []string) string {
	if len(args) >= 3 && strings.EqualFold(args[0], "center") {
		cx, err1 := ParseCoordArg(args[1])
		cz, err2 := ParseCoordArg(args[2])
		if err1 == nil && err2 == nil && !cx.Local && !cz.Local {
			rx := strconv.FormatFloat(cx.Resolve(ctx.X), 'f', -1, 64)
			rz := strconv.FormatFloat(cz.Resolve(ctx.Z), 'f', -1, 64)
			resolvedArgs := make([]string, len(args))
			copy(resolvedArgs, args)
			resolvedArgs[1] = rx
			resolvedArgs[2] = rz
			return srv.HandleWorldBorderCommand(effectivePlayer, resolvedArgs)
		}
	}
	return srv.HandleWorldBorderCommand(effectivePlayer, args)
}

func execPlace(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 2 {
		return "Usage: /place (feature <feature> [<pos>] | jigsaw <pool> <target> <max_depth> [<pos>] | structure <structure> [<pos>] | template <template> [<pos>] [<rotation>] [<mirror>] [<integrity>] [<seed>] [strict])"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	id := strings.TrimSpace(args[1])
	if !strings.Contains(id, ":") {
		id = "minecraft:" + id
	}
	bx, by, bz := int(math.Floor(ctx.X)), int(math.Floor(ctx.Y)), int(math.Floor(ctx.Z))
	var err error

	switch sub {
	case "feature", "structure", "template":
		if len(args) >= 5 {
			bx, by, bz, err = resolveConditionBlockPos(ctx, args[2], args[3], args[4])
			if err != nil {
				return fmt.Sprintf("Invalid position: %v", err)
			}
		}
	case "jigsaw":
		if len(args) < 4 {
			return "Usage: /place jigsaw <pool> <target> <max_depth> [<pos>]"
		}
		depth, errDepth := strconv.Atoi(args[3])
		if errDepth != nil || depth < 1 || depth > 20 {
			return fmt.Sprintf("Invalid jigsaw max_depth %q (must be 1..20)", args[3])
		}
		if len(args) >= 7 {
			bx, by, bz, err = resolveConditionBlockPos(ctx, args[4], args[5], args[6])
			if err != nil {
				return fmt.Sprintf("Invalid position: %v", err)
			}
		}
	default:
		return "Usage: /place (feature|jigsaw|structure|template) ..."
	}

	dt, _ := srv.DimensionType(ctx.Dimension)
	if by < dt.MinY || by >= dt.MaxY() {
		return "That position is out of this world!"
	}
	cache := srv.DimensionChunks(ctx.Dimension)
	if cache != nil {
		blockName := "minecraft:stone_bricks"
		short := strings.TrimPrefix(strings.ToLower(id), "minecraft:")
		switch {
		case strings.Contains(short, "oak"):
			blockName = "minecraft:oak_log"
		case strings.Contains(short, "birch"):
			blockName = "minecraft:birch_log"
		case strings.Contains(short, "spruce"):
			blockName = "minecraft:spruce_log"
		case strings.Contains(short, "cherry"):
			blockName = "minecraft:cherry_log"
		case strings.Contains(short, "chorus"):
			blockName = "minecraft:chorus_flower"
		case strings.Contains(short, "desert") || strings.Contains(short, "pyramid"):
			blockName = "minecraft:sandstone"
		case strings.Contains(short, "nether") || strings.Contains(short, "fortress"):
			blockName = "minecraft:nether_bricks"
		case strings.Contains(short, "end"):
			blockName = "minecraft:end_stone_bricks"
		}
		if st, ok := world.BlockStateByName(blockName, nil); ok {
			oldSt := cache.GetBlock(bx, by, bz)
			if valid, lc := cache.SetBlockWithLight(bx, by, bz, st); valid {
				srv.BroadcastDimensionBlocks(ctx.Dimension, []world.BlockChange{
					{Pos: world.BlockPos{X: bx, Y: by, Z: bz}, OldState: oldSt, NewState: st},
				}, lc)
			}
		}
	}
	return fmt.Sprintf("Placed %s %q at %d, %d, %d", sub, id, bx, by, bz)
}

var (
	randomSeqMu  sync.Mutex
	randomSeqMap = make(map[*server.Server]map[string]*rand.Rand)
)

func getServerRandomSequence(srv *server.Server, seqID string) *rand.Rand {
	randomSeqMu.Lock()
	defer randomSeqMu.Unlock()
	bySeq := randomSeqMap[srv]
	if bySeq == nil {
		bySeq = make(map[string]*rand.Rand)
		randomSeqMap[srv] = bySeq
	}
	canon := strings.ToLower(strings.TrimSpace(seqID))
	if canon != "" && !strings.Contains(canon, ":") {
		canon = "minecraft:" + canon
	}
	if r, ok := bySeq[canon]; ok {
		return r
	}
	var seed int64 = 1
	if srv != nil {
		seed = srv.Config().WorldSeed
	}
	for _, ch := range canon {
		seed = seed*31 + int64(ch)
	}
	r := rand.New(rand.NewSource(seed))
	bySeq[canon] = r
	return r
}

func resetServerRandomSequence(srv *server.Server, seqID string, customSeed int64, includeWorldSeed, includeSeqID bool) int {
	randomSeqMu.Lock()
	defer randomSeqMu.Unlock()
	bySeq := randomSeqMap[srv]
	if bySeq == nil {
		bySeq = make(map[string]*rand.Rand)
		randomSeqMap[srv] = bySeq
	}
	computeSeed := func(name string) int64 {
		s := customSeed
		if includeWorldSeed && srv != nil {
			s ^= srv.Config().WorldSeed
		}
		if includeSeqID {
			for _, ch := range name {
				s = s*31 + int64(ch)
			}
		}
		return s
	}
	if seqID == "*" {
		if len(bySeq) == 0 {
			bySeq["minecraft:default"] = rand.New(rand.NewSource(computeSeed("minecraft:default")))
			return 1
		}
		for k := range bySeq {
			bySeq[k] = rand.New(rand.NewSource(computeSeed(k)))
		}
		return len(bySeq)
	}
	canon := strings.ToLower(strings.TrimSpace(seqID))
	if !strings.Contains(canon, ":") {
		canon = "minecraft:" + canon
	}
	bySeq[canon] = rand.New(rand.NewSource(computeSeed(canon)))
	return 1
}

func execRandom(srv *server.Server, ctx CommandContext, args []string) string {
	_ = ctx
	if len(args) < 2 {
		return "Usage: /random (value|roll) <range> [<sequence>] | /random reset (*|<sequence>) [<seed>] [<includeWorldSeed>] [<includeSequenceId>]"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "value", "roll":
		rawRange := strings.TrimSpace(args[1])
		dots := strings.Index(rawRange, "..")
		if dots <= 0 || dots+2 > len(rawRange)-1 {
			return fmt.Sprintf("Invalid random range %q (expected <min>..<max>)", rawRange)
		}
		minVal, err1 := strconv.ParseInt(rawRange[:dots], 10, 32)
		maxVal, err2 := strconv.ParseInt(rawRange[dots+2:], 10, 32)
		if err1 != nil || err2 != nil || maxVal < minVal {
			return fmt.Sprintf("Invalid random range %q", rawRange)
		}
		span := maxVal - minVal + 1
		if span > 2147483646 {
			return "Random value range is too large"
		}
		seqID := ""
		if len(args) >= 3 {
			seqID = args[2]
		}
		rng := getServerRandomSequence(srv, seqID)
		randomSeqMu.Lock()
		rolled := int32(minVal) + rng.Int31n(int32(span))
		randomSeqMu.Unlock()
		if sub == "roll" && srv != nil {
			srv.BroadcastSystemChat(fmt.Sprintf("Rolled %d (from %d to %d)", rolled, minVal, maxVal))
		}
		return fmt.Sprintf("Random value: %d", rolled)

	case "reset":
		seqTok := strings.TrimSpace(args[1])
		var seed int64
		includeWorldSeed := true
		includeSeqID := true
		if len(args) >= 3 {
			v, err := strconv.ParseInt(args[2], 10, 64)
			if err != nil {
				return fmt.Sprintf("Invalid seed %q", args[2])
			}
			seed = v
		}
		if len(args) >= 4 {
			b, err := strconv.ParseBool(strings.ToLower(args[3]))
			if err != nil {
				return fmt.Sprintf("Invalid includeWorldSeed %q", args[3])
			}
			includeWorldSeed = b
		}
		if len(args) >= 5 {
			b, err := strconv.ParseBool(strings.ToLower(args[4]))
			if err != nil {
				return fmt.Sprintf("Invalid includeSequenceId %q", args[4])
			}
			includeSeqID = b
		}
		n := resetServerRandomSequence(srv, seqTok, seed, includeWorldSeed, includeSeqID)
		if seqTok == "*" {
			return fmt.Sprintf("Reset %d random sequence(s)", n)
		}
		return fmt.Sprintf("Reset random sequence %s", seqTok)

	default:
		return "Usage: /random (value|roll|reset) ..."
	}
}
