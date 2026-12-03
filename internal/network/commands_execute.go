package network

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/server"
	"regionio/internal/world"
)

func execExecute(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) == 0 {
		return "Usage: /execute <subcommands...> [run <command>]"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch sub {
	case "run":
		if len(rest) == 0 {
			return "Usage: /execute ... run <command>"
		}
		return ExecuteCommandWithContext(srv, ctx, strings.Join(rest, " "))

	case "as":
		if len(rest) < 1 {
			return "Usage: /execute as <targets> ..."
		}
		targets, err := ResolveTargets(srv, ctx, rest[0])
		if err != nil || len(targets) == 0 {
			return ""
		}
		var lastReply string
		for _, t := range targets {
			if reply := execExecute(srv, ctx.WithTarget(t), rest[1:]); reply != "" {
				lastReply = reply
			}
		}
		return lastReply

	case "at":
		if len(rest) < 1 {
			return "Usage: /execute at <targets> ..."
		}
		targets, err := ResolveTargets(srv, ctx, rest[0])
		if err != nil || len(targets) == 0 {
			return ""
		}
		var lastReply string
		for _, t := range targets {
			if reply := execExecute(srv, ctx.WithAtTarget(t), rest[1:]); reply != "" {
				lastReply = reply
			}
		}
		return lastReply

	case "positioned":
		if len(rest) >= 2 && strings.EqualFold(rest[0], "as") {
			targets, err := ResolveTargets(srv, ctx, rest[1])
			if err != nil || len(targets) == 0 {
				return ""
			}
			var lastReply string
			for _, t := range targets {
				next := ctx
				next.X, next.Y, next.Z = t.Position()
				if reply := execExecute(srv, next, rest[2:]); reply != "" {
					lastReply = reply
				}
			}
			return lastReply
		}
		if len(rest) >= 2 && strings.EqualFold(rest[0], "over") {
			hmType := strings.ToLower(strings.TrimSpace(rest[1]))
			switch hmType {
			case "world_surface", "motion_blocking", "motion_blocking_no_leaves", "ocean_floor":
			default:
				return fmt.Sprintf("Invalid heightmap %q", rest[1])
			}
			next := ctx
			next.Y = float64(computeExecuteHeightmapY(srv, ctx.Dimension, int(math.Floor(ctx.X)), int(math.Floor(ctx.Z)), hmType))
			return execExecute(srv, next, rest[2:])
		}
		if len(rest) < 3 {
			return "Usage: /execute positioned (<x> <y> <z>|as <targets>|over <heightmap>) ..."
		}
		cx, cy, cz, err := ParseVec3Args(rest[0], rest[1], rest[2])
		if err != nil {
			return fmt.Sprintf("Invalid positioned coordinates: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		next := ctx
		next.X, next.Y, next.Z = ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
		return execExecute(srv, next, rest[3:])

	case "on":
		if len(rest) < 1 {
			return "Usage: /execute on (attacker|controller|leasher|origin|owner|passengers|target|vehicle) ..."
		}
		rel := strings.ToLower(strings.TrimSpace(rest[0]))
		related, ok := resolveExecuteOnRelation(srv, ctx, rel)
		if !ok {
			return fmt.Sprintf("Unknown /execute on relation %q", rest[0])
		}
		if len(related) == 0 {
			return ""
		}
		var lastReply string
		for _, t := range related {
			if reply := execExecute(srv, ctx.WithTarget(t), rest[1:]); reply != "" {
				lastReply = reply
			}
		}
		return lastReply

	case "summon":
		if len(rest) < 1 {
			return "Usage: /execute summon <entity> ..."
		}
		ent, err := srv.SummonEntityCommand(ctx.Dimension, rest[0], ctx.X, ctx.Y, ctx.Z)
		if err != nil || ent == nil {
			if err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Unable to summon %s", rest[0])
		}
		return execExecute(srv, ctx.WithTarget(CommandTarget{Entity: *ent}), rest[1:])

	case "store":
		return execExecuteStore(srv, ctx, rest)

	case "rotated":
		if len(rest) >= 2 && strings.EqualFold(rest[0], "as") {
			targets, err := ResolveTargets(srv, ctx, rest[1])
			if err != nil || len(targets) == 0 {
				return ""
			}
			var lastReply string
			for _, t := range targets {
				next := ctx
				next.Yaw, next.Pitch = t.Rotation()
				if reply := execExecute(srv, next, rest[2:]); reply != "" {
					lastReply = reply
				}
			}
			return lastReply
		}
		if len(rest) < 2 {
			return "Usage: /execute rotated (<yaw> <pitch>|as <targets>) ..."
		}
		ya, err := ParseRotArg(rest[0])
		if err != nil {
			return fmt.Sprintf("Invalid yaw rotation: %v", err)
		}
		pa, err := ParseRotArg(rest[1])
		if err != nil {
			return fmt.Sprintf("Invalid pitch rotation: %v", err)
		}
		next := ctx
		next.Yaw = ya.ResolveYaw(ctx.Yaw)
		next.Pitch = pa.ResolvePitch(ctx.Pitch)
		return execExecute(srv, next, rest[2:])

	case "facing":
		if len(rest) >= 2 && strings.EqualFold(rest[0], "entity") {
			if len(rest) < 3 {
				return "Usage: /execute facing entity <targets> (eyes|feet) ..."
			}
			targets, err := ResolveTargets(srv, ctx, rest[1])
			if err != nil || len(targets) == 0 {
				return ""
			}
			anchor := strings.ToLower(strings.TrimSpace(rest[2]))
			consumed := 3
			if anchor != "eyes" && anchor != "feet" {
				anchor = "feet"
				consumed = 2
			}
			fromX, fromY, fromZ := ctx.AnchorOrigin()
			var lastReply string
			for _, t := range targets {
				tx, ty, tz := t.AnchorPosition(anchor)
				next := ctx
				next.Yaw, next.Pitch = ComputeFacingRotation(fromX, fromY, fromZ, tx, ty, tz)
				if reply := execExecute(srv, next, rest[consumed:]); reply != "" {
					lastReply = reply
				}
			}
			return lastReply
		}
		if len(rest) < 3 {
			return "Usage: /execute facing (<x> <y> <z>|entity <targets> (eyes|feet)) ..."
		}
		fx, fy, fz, err := ParseVec3Args(rest[0], rest[1], rest[2])
		if err != nil {
			return fmt.Sprintf("Invalid facing coordinates: %v", err)
		}
		fromX, fromY, fromZ := ctx.AnchorOrigin()
		tx, ty, tz := ResolveVec3(fromX, fromY, fromZ, ctx.Yaw, ctx.Pitch, fx, fy, fz)
		next := ctx
		next.Yaw, next.Pitch = ComputeFacingRotation(fromX, fromY, fromZ, tx, ty, tz)
		return execExecute(srv, next, rest[3:])

	case "align":
		if len(rest) < 1 {
			return "Usage: /execute align <axes> ..."
		}
		axes := strings.ToLower(strings.TrimSpace(rest[0]))
		if axes == "" {
			return "Invalid align axes"
		}
		var seenX, seenY, seenZ bool
		for _, ch := range axes {
			switch ch {
			case 'x':
				seenX = true
			case 'y':
				seenY = true
			case 'z':
				seenZ = true
			default:
				return fmt.Sprintf("Invalid align axes %q", rest[0])
			}
		}
		next := ctx
		if seenX {
			next.X = math.Floor(next.X)
		}
		if seenY {
			next.Y = math.Floor(next.Y)
		}
		if seenZ {
			next.Z = math.Floor(next.Z)
		}
		return execExecute(srv, next, rest[1:])

	case "anchored":
		if len(rest) < 1 {
			return "Usage: /execute anchored (eyes|feet) ..."
		}
		anc := strings.ToLower(strings.TrimSpace(rest[0]))
		if anc != "eyes" && anc != "feet" {
			return fmt.Sprintf("Invalid anchor %q (expected eyes or feet)", rest[0])
		}
		next := ctx
		next.Anchor = anc
		return execExecute(srv, next, rest[1:])

	case "in":
		if len(rest) < 1 {
			return "Usage: /execute in <dimension> ..."
		}
		norm := world.NormalizeDimension(rest[0])
		if !world.IsValidDimension(norm) {
			return fmt.Sprintf("Unknown dimension %q", rest[0])
		}
		next := ctx
		next.Dimension = norm
		return execExecute(srv, next, rest[1:])

	case "if", "unless":
		negate := sub == "unless"
		passed, count, consumed, errMsg := evalExecuteCondition(srv, ctx, rest)
		if errMsg != "" {
			return errMsg
		}
		if negate {
			passed = !passed
		}
		if !passed {
			if len(rest) == consumed {
				return "Test failed"
			}
			return ""
		}
		if len(rest) == consumed {
			if !negate && count > 0 {
				return fmt.Sprintf("Test passed, count: %d", count)
			}
			return "Test passed"
		}
		return execExecute(srv, ctx, rest[consumed:])

	default:
		return fmt.Sprintf("Unknown /execute subcommand %q", sub)
	}
}

func evalExecuteCondition(srv *server.Server, ctx CommandContext, args []string) (passed bool, count int, consumed int, errMsg string) {
	if len(args) == 0 {
		return false, 0, 0, "Usage: /execute (if|unless) (block|blocks|entity|dimension|score) ..."
	}
	kind := strings.ToLower(strings.TrimSpace(args[0]))
	switch kind {
	case "block":
		if len(args) < 5 {
			return false, 0, 0, "Usage: /execute (if|unless) block <x> <y> <z> <block>"
		}
		cx, cy, cz, err := ParseVec3Args(args[1], args[2], args[3])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid block coordinates: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		bx, by, bz := ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
		cache := srv.DimensionChunks(ctx.Dimension)
		if cache == nil {
			return false, 0, 5, ""
		}
		state := cache.GetBlock(int(math.Floor(bx)), int(math.Floor(by)), int(math.Floor(bz)))
		match := matchBlockPredicate(state, args[4])
		if match {
			return true, 1, 5, ""
		}
		return false, 0, 5, ""

	case "blocks":
		if len(args) < 11 {
			return false, 0, 0, "Usage: /execute (if|unless) blocks <start> <end> <destination> (all|masked)"
		}
		sx, sy, sz, err := resolveConditionBlockPos(ctx, args[1], args[2], args[3])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid start coordinates: %v", err)
		}
		ex, ey, ez, err := resolveConditionBlockPos(ctx, args[4], args[5], args[6])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid end coordinates: %v", err)
		}
		dx, dy, dz, err := resolveConditionBlockPos(ctx, args[7], args[8], args[9])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid destination coordinates: %v", err)
		}
		mode := strings.ToLower(strings.TrimSpace(args[10]))
		if mode != "all" && mode != "masked" {
			return false, 0, 0, fmt.Sprintf("Invalid blocks mode %q (expected all or masked)", args[10])
		}
		masked := mode == "masked"
		if sx > ex {
			sx, ex = ex, sx
		}
		if sy > ey {
			sy, ey = ey, sy
		}
		if sz > ez {
			sz, ez = ez, sz
		}
		cache := srv.DimensionChunks(ctx.Dimension)
		if cache == nil {
			return false, 0, 11, ""
		}
		matchedBlocks := 0
		for y := 0; y <= ey-sy; y++ {
			for z := 0; z <= ez-sz; z++ {
				for x := 0; x <= ex-sx; x++ {
					srcState := cache.GetBlock(sx+x, sy+y, sz+z)
					if masked && srcState == world.StateAir {
						continue
					}
					dstState := cache.GetBlock(dx+x, dy+y, dz+z)
					if srcState != dstState {
						return false, 0, 11, ""
					}
					matchedBlocks++
				}
			}
		}
		return true, matchedBlocks, 11, ""

	case "entity":
		if len(args) < 2 {
			return false, 0, 0, "Usage: /execute (if|unless) entity <targets>"
		}
		targets, err := ResolveTargets(srv, ctx, args[1])
		if err != nil {
			return false, 0, 2, ""
		}
		return len(targets) > 0, len(targets), 2, ""

	case "dimension":
		if len(args) < 2 {
			return false, 0, 0, "Usage: /execute (if|unless) dimension <dimension>"
		}
		norm := world.NormalizeDimension(args[1])
		if !world.IsValidDimension(norm) {
			return false, 0, 0, fmt.Sprintf("Unknown dimension %q", args[1])
		}
		if world.NormalizeDimension(ctx.Dimension) == norm {
			return true, 1, 2, ""
		}
		return false, 0, 2, ""

	case "score":
		if len(args) < 5 {
			return false, 0, 0, "Usage: /execute (if|unless) score <target> <targetObjective> (<|<=|=|>=|>|matches) ..."
		}
		holderA, ok := resolveScoreHolder(srv, ctx, args[1])
		if !ok {
			return false, 0, 5, ""
		}
		objA := args[2]
		op := strings.ToLower(strings.TrimSpace(args[3]))
		scoreA, hasA := srv.GetScore(holderA, objA)
		if op == "matches" {
			r, err := parseFloatRange(args[4])
			if err != nil {
				return false, 0, 0, fmt.Sprintf("Invalid score range %q: %v", args[4], err)
			}
			if !hasA {
				return false, 0, 5, ""
			}
			if r.matches(float64(scoreA)) {
				return true, 1, 5, ""
			}
			return false, 0, 5, ""
		}
		if len(args) < 6 {
			return false, 0, 0, "Usage: /execute (if|unless) score <target> <targetObjective> (<|<=|=|>=|>) <source> <sourceObjective>"
		}
		holderB, ok := resolveScoreHolder(srv, ctx, args[4])
		if !ok {
			return false, 0, 6, ""
		}
		objB := args[5]
		scoreB, hasB := srv.GetScore(holderB, objB)
		if !hasA || !hasB {
			return false, 0, 6, ""
		}
		var cmp bool
		switch op {
		case "<":
			cmp = scoreA < scoreB
		case "<=":
			cmp = scoreA <= scoreB
		case "=":
			cmp = scoreA == scoreB
		case ">=":
			cmp = scoreA >= scoreB
		case ">":
			cmp = scoreA > scoreB
		default:
			return false, 0, 0, fmt.Sprintf("Unknown score operator %q", args[3])
		}
		if cmp {
			return true, 1, 6, ""
		}
		return false, 0, 6, ""

	case "biome":
		if len(args) < 5 {
			return false, 0, 0, "Usage: /execute (if|unless) biome <x> <y> <z> <biome>"
		}
		bx, by, bz, err := resolveConditionBlockPos(ctx, args[1], args[2], args[3])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid biome coordinates: %v", err)
		}
		rawBiome := strings.TrimSpace(args[4])
		isTag := strings.HasPrefix(rawBiome, "#")
		wantID, _, ok := lookupBiomeRegistryID(strings.TrimPrefix(rawBiome, "#"))
		if !ok && !isTag {
			return false, 0, 0, fmt.Sprintf("Unknown biome %q", args[4])
		}
		cache := srv.DimensionChunks(ctx.Dimension)
		if cache == nil {
			return false, 0, 5, ""
		}
		actualBiome := cache.GetBiome(bx, by, bz)
		if isTag {
			tagName := strings.TrimPrefix(strings.ToLower(strings.TrimPrefix(rawBiome, "#")), "minecraft:")
			switch tagName {
			case "is_overworld":
				if actualBiome == world.BiomePlains || world.NormalizeDimension(ctx.Dimension) == world.DimensionOverworld {
					return true, 1, 5, ""
				}
			case "is_nether":
				if actualBiome == world.BiomeNetherWastes || world.NormalizeDimension(ctx.Dimension) == world.DimensionNether {
					return true, 1, 5, ""
				}
			case "is_end":
				if actualBiome == world.BiomeTheEnd || world.NormalizeDimension(ctx.Dimension) == world.DimensionEnd {
					return true, 1, 5, ""
				}
			default:
				if ok && actualBiome == wantID {
					return true, 1, 5, ""
				}
			}
			return false, 0, 5, ""
		}
		if actualBiome == wantID {
			return true, 1, 5, ""
		}
		return false, 0, 5, ""

	case "loaded":
		if len(args) < 4 {
			return false, 0, 0, "Usage: /execute (if|unless) loaded <x> <y> <z>"
		}
		bx, _, bz, err := resolveConditionBlockPos(ctx, args[1], args[2], args[3])
		if err != nil {
			return false, 0, 0, fmt.Sprintf("Invalid loaded coordinates: %v", err)
		}
		cx, cz := int32(bx>>4), int32(bz>>4)
		cache := srv.DimensionChunks(ctx.Dimension)
		loaded := srv.IsChunkForceLoaded(ctx.Dimension, cx, cz) || (cache != nil && cache.IsChunkLoaded(cx, cz))
		if loaded {
			return true, 1, 4, ""
		}
		return false, 0, 4, ""

	case "data":
		if len(args) < 4 {
			return false, 0, 0, "Usage: /execute (if|unless) data (block <x> <y> <z>|entity <target>|storage <source>) <path>"
		}
		dKind := strings.ToLower(strings.TrimSpace(args[1]))
		switch dKind {
		case "storage":
			root := srv.CommandStorage(args[2])
			path := args[3]
			if _, ok := root.Get(path); ok {
				return true, 1, 4, ""
			}
			return false, 0, 4, ""
		case "entity":
			targets, err := ResolveTargets(srv, ctx, args[2])
			if err != nil || len(targets) == 0 {
				return false, 0, 4, ""
			}
			path := args[3]
			matched := 0
			for _, t := range targets {
				root := buildEntityDataCompound(srv, t)
				if _, ok := root.Get(path); ok {
					matched++
				}
			}
			return matched > 0, matched, 4, ""
		case "block":
			if len(args) < 6 {
				return false, 0, 0, "Usage: /execute (if|unless) data block <x> <y> <z> <path>"
			}
			bx, by, bz, err := resolveConditionBlockPos(ctx, args[2], args[3], args[4])
			if err != nil {
				return false, 0, 0, fmt.Sprintf("Invalid block position: %v", err)
			}
			path := args[5]
			storageKey := fmt.Sprintf("block:%s:%d:%d:%d", world.NormalizeDimension(ctx.Dimension), bx, by, bz)
			root := srv.CommandStorage(storageKey)
			root.Set("x", nbt.Int(int32(bx)))
			root.Set("y", nbt.Int(int32(by)))
			root.Set("z", nbt.Int(int32(bz)))
			if cache := srv.DimensionChunks(ctx.Dimension); cache != nil {
				root.Set("id", nbt.String(world.BlockName(cache.GetBlock(bx, by, bz))))
			}
			if _, ok := root.Get(path); ok {
				return true, 1, 6, ""
			}
			return false, 0, 6, ""
		default:
			return false, 0, 0, "Usage: /execute (if|unless) data (block|entity|storage) ..."
		}

	case "items":
		if len(args) < 5 {
			return false, 0, 0, "Usage: /execute (if|unless) items (block <x> <y> <z>|entity <targets>) <slots> <item_predicate>"
		}
		iKind := strings.ToLower(strings.TrimSpace(args[1]))
		switch iKind {
		case "entity":
			targets, err := ResolveTargetSessions(srv, ctx, args[2])
			if err != nil || len(targets) == 0 {
				return false, 0, 5, ""
			}
			slotPat := args[3]
			itemPred := args[4]
			matchedCount := 0
			for _, p := range targets {
				slots := expandExecutePlayerSlots(p, slotPat)
				for _, sl := range slots {
					st := p.InventorySlot(sl)
					if matchExecuteItemPredicate(p, sl, st, itemPred) {
						matchedCount += int(max(1, st.Count))
					}
				}
			}
			return matchedCount > 0, matchedCount, 5, ""
		case "block":
			if len(args) < 7 {
				return false, 0, 0, "Usage: /execute (if|unless) items block <x> <y> <z> <slots> <item_predicate>"
			}
			bx, by, bz, err := resolveConditionBlockPos(ctx, args[2], args[3], args[4])
			if err != nil {
				return false, 0, 0, fmt.Sprintf("Invalid block position: %v", err)
			}
			slotPat := args[5]
			itemPred := args[6]
			slots := expandExecuteBlockSlots(slotPat)
			matchedCount := 0
			for _, sl := range slots {
				st, _, err := srv.GetBlockContainerSlotItem(ctx.Dimension, bx, by, bz, sl)
				if err == nil && matchExecuteItemPredicate(nil, sl, st, itemPred) {
					matchedCount += int(max(1, st.Count))
				}
			}
			return matchedCount > 0, matchedCount, 7, ""
		default:
			return false, 0, 0, "Usage: /execute (if|unless) items (block|entity) ..."
		}

	case "predicate":
		if len(args) < 2 {
			return false, 0, 0, "Usage: /execute (if|unless) predicate <predicate>"
		}
		pred := strings.ToLower(strings.TrimSpace(args[1]))
		ok := evalExecutePredicate(srv, ctx, pred)
		if ok {
			return true, 1, 2, ""
		}
		return false, 0, 2, ""

	case "function":
		if len(args) < 2 {
			return false, 0, 0, "Usage: /execute (if|unless) function <name>"
		}
		ok, count := evalExecuteFunction(srv, ctx, args[1])
		if ok {
			return true, count, 2, ""
		}
		return false, 0, 2, ""

	default:
		return false, 0, 0, fmt.Sprintf("Unknown condition type %q", kind)
	}
}

func resolveConditionBlockPos(ctx CommandContext, rx, ry, rz string) (int, int, int, error) {
	cx, cy, cz, err := ParseVec3Args(rx, ry, rz)
	if err != nil {
		return 0, 0, 0, err
	}
	ox, oy, oz := ctx.X, ctx.Y, ctx.Z
	if cx.Local {
		ox, oy, oz = ctx.AnchorOrigin()
	}
	x, y, z := ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
	return int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z)), nil
}

func computeExecuteHeightmapY(srv *server.Server, dim string, bx, bz int, hmType string) int {
	dt, _ := srv.DimensionType(dim)
	cache := srv.DimensionChunks(dim)
	if cache == nil {
		return dt.MinY
	}
	for y := dt.MaxY() - 1; y >= dt.MinY; y-- {
		st := cache.GetBlock(bx, y, bz)
		if st == world.StateAir {
			continue
		}
		bName := strings.TrimPrefix(strings.ToLower(world.BlockName(st)), "minecraft:")
		if bName == "air" || bName == "cave_air" || bName == "void_air" {
			continue
		}
		switch hmType {
		case "world_surface":
			return y + 1
		case "ocean_floor":
			if bName == "water" || bName == "lava" || bName == "bubble_column" || bName == "kelp" || bName == "kelp_plant" || bName == "seagrass" || bName == "tall_seagrass" {
				continue
			}
			return y + 1
		case "motion_blocking":
			if bName == "short_grass" || bName == "tall_grass" || bName == "fern" || bName == "large_fern" || bName == "dead_bush" || strings.HasSuffix(bName, "_sapling") || bName == "dandelion" || bName == "poppy" || bName == "torch" || bName == "wall_torch" {
				continue
			}
			return y + 1
		case "motion_blocking_no_leaves":
			if strings.HasSuffix(bName, "_leaves") || bName == "short_grass" || bName == "tall_grass" || bName == "fern" || bName == "large_fern" || bName == "dead_bush" || strings.HasSuffix(bName, "_sapling") || bName == "dandelion" || bName == "poppy" || bName == "torch" || bName == "wall_torch" {
				continue
			}
			return y + 1
		}
	}
	return dt.MinY
}

func resolveExecuteOnRelation(srv *server.Server, ctx CommandContext, rel string) ([]CommandTarget, bool) {
	self, hasSelf := ctx.Target()
	switch rel {
	case "vehicle":
		if !hasSelf {
			return nil, true
		}
		vid := srv.MountedVehicleOfEntity(self.Player, self.EntityID())
		if t, ok := findTargetByEntityID(srv, vid); ok {
			return []CommandTarget{t}, true
		}
		return nil, true

	case "passengers":
		if !hasSelf {
			return nil, true
		}
		pids := srv.PassengersOfEntity(self.EntityID())
		out := make([]CommandTarget, 0, len(pids))
		for _, id := range pids {
			if t, ok := findTargetByEntityID(srv, id); ok {
				out = append(out, t)
			}
		}
		return out, true

	case "controller":
		if !hasSelf {
			return nil, true
		}
		if did := srv.VehicleDriverEntityID(self.EntityID()); did > 0 {
			if t, ok := findTargetByEntityID(srv, did); ok {
				return []CommandTarget{t}, true
			}
		}
		pids := srv.PassengersOfEntity(self.EntityID())
		if len(pids) > 0 {
			if t, ok := findTargetByEntityID(srv, pids[0]); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	case "attacker":
		if !hasSelf {
			return nil, true
		}
		if aid := srv.EntityAttacker(self.EntityID()); aid > 0 {
			if t, ok := findTargetByEntityID(srv, aid); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	case "target":
		if !hasSelf {
			return nil, true
		}
		if tid := srv.EntityTarget(self.EntityID()); tid > 0 {
			if t, ok := findTargetByEntityID(srv, tid); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	case "leasher":
		if !hasSelf {
			return nil, true
		}
		if lid := srv.EntityLeasher(self.EntityID()); lid > 0 {
			if t, ok := findTargetByEntityID(srv, lid); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	case "origin":
		if !hasSelf {
			return nil, true
		}
		if oid := srv.EntityOrigin(self.EntityID()); oid > 0 {
			if t, ok := findTargetByEntityID(srv, oid); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	case "owner":
		if !hasSelf {
			return nil, true
		}
		if oid := srv.EntityOwner(self.EntityID()); oid > 0 {
			if t, ok := findTargetByEntityID(srv, oid); ok {
				return []CommandTarget{t}, true
			}
		}
		return nil, true

	default:
		return nil, false
	}
}

func evaluateReplySuccessAndResult(reply string) (success int32, result int32) {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return 0, 0
	}
	lower := strings.ToLower(trimmed)
	for _, failPrefix := range []string{
		"usage:", "unknown ", "invalid ", "no ", "could not", "can't", "cannot",
		"unable to", "nothing changed", "test failed", "failed", "too many",
		"that position is out of", "source and destination can not", "only one",
		"you do not have permission", "error:", "target has no", "target(s) do not",
		"found no elements", "missing ",
	} {
		if strings.HasPrefix(lower, failPrefix) {
			return 0, 0
		}
	}
	if strings.HasPrefix(trimmed, "Returned ") {
		if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(trimmed, "Returned ")), 10, 32); err == nil {
			return 1, int32(v)
		}
	}
	if idx := strings.LastIndex(trimmed, "count: "); idx >= 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(trimmed[idx+7:]), 10, 32); err == nil {
			return 1, int32(v)
		}
	}
	fields := strings.Fields(trimmed)
	for i := len(fields) - 1; i >= 0; i-- {
		tok := strings.Trim(fields[i], "[],():.")
		if v, err := strconv.ParseInt(tok, 10, 32); err == nil {
			return 1, int32(v)
		}
		if len(tok) > 1 {
			lastCh := tok[len(tok)-1]
			if lastCh == 'b' || lastCh == 'B' || lastCh == 's' || lastCh == 'S' || lastCh == 'l' || lastCh == 'L' || lastCh == 'f' || lastCh == 'F' || lastCh == 'd' || lastCh == 'D' {
				if f, err := strconv.ParseFloat(tok[:len(tok)-1], 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
					return 1, int32(math.Floor(f))
				}
			}
		}
	}
	return 1, 1
}

func storeScaledNBTValue(comp *nbt.Compound, path string, nbtType string, rawVal int32, scale float64) {
	if comp == nil || path == "" {
		return
	}
	scaled := float64(rawVal) * scale
	var tag nbt.Tag
	switch strings.ToLower(strings.TrimSpace(nbtType)) {
	case "byte":
		tag = nbt.Byte(int8(scaled))
	case "short":
		tag = nbt.Short(int16(scaled))
	case "long":
		tag = nbt.Long(int64(scaled))
	case "float":
		tag = nbt.Float(float32(scaled))
	case "double":
		tag = nbt.Double(scaled)
	default:
		tag = nbt.Int(int32(scaled))
	}
	setNBTPath(comp, path, tag)
}

func formatMacroValue(tag nbt.Tag) string {
	switch v := tag.(type) {
	case nbt.String:
		return string(v)
	case nbt.Byte:
		return strconv.Itoa(int(v))
	case nbt.Short:
		return strconv.Itoa(int(v))
	case nbt.Int:
		return strconv.FormatInt(int64(v), 10)
	case nbt.Long:
		return strconv.FormatInt(int64(v), 10)
	case nbt.Float:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case nbt.Double:
		return strconv.FormatFloat(float64(v), 'f', -1, 64)
	default:
		return formatNBTTagSNBT(tag)
	}
}

func substituteFunctionMacros(line string, macroArgs *nbt.Compound) (string, error) {
	var out strings.Builder
	i := 0
	for i < len(line) {
		idx := strings.Index(line[i:], "$(")
		if idx < 0 {
			out.WriteString(line[i:])
			break
		}
		out.WriteString(line[i : i+idx])
		start := i + idx + 2
		end := strings.IndexByte(line[start:], ')')
		if end < 0 {
			return "", fmt.Errorf("Unclosed macro variable in %q", line)
		}
		key := strings.TrimSpace(line[start : start+end])
		if macroArgs == nil {
			return "", fmt.Errorf("Missing macro arguments for $(%s)", key)
		}
		val, ok := getNBTPath(macroArgs, key)
		if !ok {
			return "", fmt.Errorf("Missing macro argument %q", key)
		}
		out.WriteString(formatMacroValue(val))
		i = start + end + 1
	}
	return out.String(), nil
}

func runFunctionLines(srv *server.Server, ctx CommandContext, fnName string, macroArgs *nbt.Compound) (executed int, returned bool, returnSuccess bool, returnVal int32, errMsg string) {
	lines, ok := srv.GetFunction(fnName)
	if !ok {
		return 0, false, false, 0, fmt.Sprintf("Unknown function %s", fnName)
	}
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "$") {
			subLine, err := substituteFunctionMacros(strings.TrimSpace(line[1:]), macroArgs)
			if err != nil {
				return executed, false, false, 0, err.Error()
			}
			line = subLine
		}
		reply := ExecuteCommandWithContext(srv, ctx, line)
		executed++
		lowerCmd := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "/")))
		if lowerCmd == "return" || strings.HasPrefix(lowerCmd, "return ") {
			succ, res := evaluateReplySuccessAndResult(reply)
			return executed, true, succ > 0, res, ""
		}
	}
	return executed, false, true, int32(executed), ""
}

func evalExecuteFunction(srv *server.Server, ctx CommandContext, name string) (bool, int) {
	norm := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "#")))
	if !strings.Contains(norm, ":") {
		norm = "minecraft:" + norm
	}
	_, returned, retSucc, retVal, errMsg := runFunctionLines(srv, ctx, norm, nil)
	if errMsg != "" {
		return false, 0
	}
	if returned {
		if !retSucc || retVal <= 0 {
			return false, 0
		}
		return true, int(retVal)
	}
	return true, 1
}

func ensureScheduledFunctionRunner(srv *server.Server) {
	if srv == nil {
		return
	}
	srv.SetScheduledFunctionRunner(func(fnName string) {
		ctx := NewCommandContext(srv, nil)
		_, _, _, _, _ = runFunctionLines(srv, ctx, fnName, nil)
	})
}

func execFunction(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /function <name> [<arguments>|with (block <pos>|entity <target>|storage <source>) [<path>]]"
	}
	ensureScheduledFunctionRunner(srv)
	fnName := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[0], "#")))
	if !strings.Contains(fnName, ":") {
		fnName = "minecraft:" + fnName
	}
	var macroArgs *nbt.Compound
	if len(args) > 1 {
		if strings.EqualFold(args[1], "with") {
			_, _, srcRoot, _, _, afterIdx, errMsg := resolveDataTargetCompound(srv, ctx, args, 2)
			if errMsg != "" {
				return errMsg
			}
			if afterIdx < len(args) {
				tag, ok := getNBTPath(srcRoot, args[afterIdx])
				if !ok {
					return fmt.Sprintf("Found no elements matching %s", args[afterIdx])
				}
				comp, ok := tag.(*nbt.Compound)
				if !ok || comp == nil {
					return fmt.Sprintf("Path %s is not a compound tag", args[afterIdx])
				}
				macroArgs = comp
			} else {
				macroArgs = srcRoot
			}
		} else {
			snbt := strings.Join(args[1:], " ")
			macroArgs = parseSimpleSNBTCompound(snbt)
		}
	}
	executed, returned, retSucc, retVal, errMsg := runFunctionLines(srv, ctx, fnName, macroArgs)
	if errMsg != "" {
		return errMsg
	}
	if returned {
		if !retSucc {
			return fmt.Sprintf("Function %s failed", fnName)
		}
		return fmt.Sprintf("Returned %d", retVal)
	}
	return fmt.Sprintf("Executed %d command(s) from function '%s'", executed, fnName)
}

func execSchedule(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 2 {
		return "Usage: /schedule (function <function> <time> [append|replace] | clear <function>)"
	}
	ensureScheduledFunctionRunner(srv)
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "function":
		if len(args) < 3 || len(args) > 4 {
			return "Usage: /schedule function <function> <time> [append|replace]"
		}
		fnName := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[1], "#")))
		if !strings.Contains(fnName, ":") {
			fnName = "minecraft:" + fnName
		}
		ticks, err := ParseTimeValue(args[2], false)
		if err != nil || ticks <= 0 {
			return fmt.Sprintf("Invalid schedule time %q (must be > 0)", args[2])
		}
		appendMode := false
		if len(args) == 4 {
			mode := strings.ToLower(strings.TrimSpace(args[3]))
			switch mode {
			case "append":
				appendMode = true
			case "replace":
				appendMode = false
			default:
				return fmt.Sprintf("Invalid schedule mode %q (expected append or replace)", args[3])
			}
		}
		targetTick, err := srv.ScheduleFunction(fnName, ticks, appendMode)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Scheduled function %s in %d tick(s) at gametime %d", fnName, ticks, targetTick)

	case "clear":
		if len(args) != 2 {
			return "Usage: /schedule clear <function>"
		}
		fnName := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[1], "#")))
		if !strings.Contains(fnName, ":") {
			fnName = "minecraft:" + fnName
		}
		removed := srv.ClearScheduledFunction(fnName)
		if removed == 0 {
			return fmt.Sprintf("No scheduled function %s was found", fnName)
		}
		return fmt.Sprintf("Removed %d schedule(s) for %s", removed, fnName)

	default:
		return "Usage: /schedule (function <function> <time> [append|replace] | clear <function>)"
	}
}

func execExecuteStore(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 3 {
		return "Usage: /execute store (result|success) (score|bossbar|entity|block|storage) ..."
	}
	mode := strings.ToLower(strings.TrimSpace(args[0]))
	if mode != "result" && mode != "success" {
		return fmt.Sprintf("Invalid /execute store mode %q (expected result or success)", args[0])
	}
	dest := strings.ToLower(strings.TrimSpace(args[1]))
	switch dest {
	case "score":
		if len(args) < 5 {
			return "Usage: /execute store (result|success) score <targets> <objective> ..."
		}
		targetTok := args[2]
		objName := args[3]
		var holders []string
		if resolved, err := ResolveTargets(srv, ctx, targetTok); err == nil && len(resolved) > 0 {
			for _, t := range resolved {
				holders = append(holders, t.Name())
			}
		} else if !strings.HasPrefix(targetTok, "@") {
			holders = []string{targetTok}
		}
		reply := execExecute(srv, ctx, args[4:])
		succ, res := evaluateReplySuccessAndResult(reply)
		val := res
		if mode == "success" {
			val = succ
		}
		for _, h := range holders {
			_, _ = srv.SetScore(h, objName, val)
		}
		return reply

	case "bossbar":
		if len(args) < 5 {
			return "Usage: /execute store (result|success) bossbar <id> (value|max) ..."
		}
		barID := args[2]
		prop := strings.ToLower(strings.TrimSpace(args[3]))
		reply := execExecute(srv, ctx, args[4:])
		succ, res := evaluateReplySuccessAndResult(reply)
		val := res
		if mode == "success" {
			val = succ
		}
		if prop == "max" {
			if val < 1 {
				val = 1
			}
			_, _ = srv.SetCustomBossBarMax(barID, val)
		} else {
			if val < 0 {
				val = 0
			}
			_, _ = srv.SetCustomBossBarValue(barID, val)
		}
		return reply

	case "storage":
		if len(args) < 7 {
			return "Usage: /execute store (result|success) storage <target> <path> <type> <scale> ..."
		}
		targetID := args[2]
		path := args[3]
		nbtType := args[4]
		scale, err := strconv.ParseFloat(args[5], 64)
		if err != nil {
			return fmt.Sprintf("Invalid store scale %q", args[5])
		}
		reply := execExecute(srv, ctx, args[6:])
		succ, res := evaluateReplySuccessAndResult(reply)
		val := res
		if mode == "success" {
			val = succ
		}
		storeScaledNBTValue(srv.CommandStorage(targetID), path, nbtType, val, scale)
		return reply

	case "block":
		if len(args) < 9 {
			return "Usage: /execute store (result|success) block <x> <y> <z> <path> <type> <scale> ..."
		}
		bx, by, bz, err := resolveConditionBlockPos(ctx, args[2], args[3], args[4])
		if err != nil {
			return fmt.Sprintf("Invalid block position: %v", err)
		}
		path := args[5]
		nbtType := args[6]
		scale, err := strconv.ParseFloat(args[7], 64)
		if err != nil {
			return fmt.Sprintf("Invalid store scale %q", args[7])
		}
		reply := execExecute(srv, ctx, args[8:])
		succ, res := evaluateReplySuccessAndResult(reply)
		val := res
		if mode == "success" {
			val = succ
		}
		storageKey := fmt.Sprintf("block:%s:%d:%d:%d", world.NormalizeDimension(ctx.Dimension), bx, by, bz)
		storeScaledNBTValue(srv.CommandStorage(storageKey), path, nbtType, val, scale)
		return reply

	case "entity":
		if len(args) < 7 {
			return "Usage: /execute store (result|success) entity <target> <path> <type> <scale> ..."
		}
		targets, err := ResolveTargets(srv, ctx, args[2])
		if err != nil || len(targets) != 1 {
			return ""
		}
		path := args[3]
		nbtType := args[4]
		scale, err := strconv.ParseFloat(args[5], 64)
		if err != nil {
			return fmt.Sprintf("Invalid store scale %q", args[5])
		}
		reply := execExecute(srv, ctx, args[6:])
		succ, res := evaluateReplySuccessAndResult(reply)
		val := res
		if mode == "success" {
			val = succ
		}
		if !targets[0].IsPlayer() && targets[0].Entity.ID > 0 {
			storageKey := fmt.Sprintf("entity:%d", targets[0].Entity.ID)
			store := srv.CommandStorage(storageKey)
			storeScaledNBTValue(store, path, nbtType, val, scale)
			applyEntityNBTToServer(srv, targets[0].Entity.ID, store)
		}
		return reply

	default:
		return fmt.Sprintf("Unknown /execute store destination %q", dest)
	}
}

func expandExecutePlayerSlots(session *server.PlayerSession, slotPattern string) []int {
	s := strings.ToLower(strings.TrimSpace(slotPattern))
	switch s {
	case "hotbar.*", "hotbar":
		out := make([]int, world.HotbarSlotCount)
		for i := 0; i < world.HotbarSlotCount; i++ {
			out[i] = world.HotbarContainerOffset + i
		}
		return out
	case "inventory.*", "inventory":
		out := make([]int, 27)
		for i := 0; i < 27; i++ {
			out[i] = 9 + i
		}
		return out
	case "armor.*", "armor":
		return []int{server.ArmorSlotHead, server.ArmorSlotChest, server.ArmorSlotLegs, server.ArmorSlotFeet}
	case "weapon.*":
		sel := 0
		if session != nil {
			sel = int(session.SelectedSlot())
			if sel < 0 || sel >= world.HotbarSlotCount {
				sel = 0
			}
		}
		return []int{world.HotbarContainerOffset + sel, 45}
	case "container.*", "contents":
		out := make([]int, 0, world.PlayerInventorySlots)
		for i := 0; i < world.PlayerInventorySlots; i++ {
			out = append(out, i)
		}
		return out
	}
	if sl, err := server.ResolvePlayerInventorySlot(session, s); err == nil {
		return []int{sl}
	}
	return nil
}

func expandExecuteBlockSlots(slotPattern string) []int {
	s := strings.ToLower(strings.TrimSpace(slotPattern))
	if s == "container.*" || s == "contents" {
		out := make([]int, server.ChestSlotCount)
		for i := 0; i < server.ChestSlotCount; i++ {
			out[i] = i
		}
		return out
	}
	if sl, err := server.ParseBlockContainerSlot(s); err == nil {
		return []int{sl}
	}
	return nil
}

func matchExecuteItemPredicate(session *server.PlayerSession, slot int, st world.ItemStack, rawPred string) bool {
	p := strings.TrimSpace(rawPred)
	if p == "*" {
		return !st.IsEmpty()
	}
	if st.IsEmpty() {
		return p == "minecraft:air" || p == "air"
	}
	if strings.HasPrefix(p, "#") {
		tag := strings.TrimPrefix(strings.ToLower(strings.TrimPrefix(p, "#")), "minecraft:")
		short := strings.TrimPrefix(strings.ToLower(st.ResolvedID()), "minecraft:")
		switch tag {
		case "swords":
			return strings.HasSuffix(short, "_sword")
		case "pickaxes":
			return strings.HasSuffix(short, "_pickaxe")
		case "axes":
			return strings.HasSuffix(short, "_axe")
		case "shovels":
			return strings.HasSuffix(short, "_shovel")
		case "hoes":
			return strings.HasSuffix(short, "_hoe")
		case "planks":
			return strings.HasSuffix(short, "_planks")
		case "logs":
			return strings.HasSuffix(short, "_log") || strings.HasSuffix(short, "_wood")
		case "wool":
			return strings.HasSuffix(short, "_wool")
		case "arrows":
			return short == "arrow" || short == "spectral_arrow" || short == "tipped_arrow"
		default:
			return strings.Contains(short, tag)
		}
	}
	spec, err := server.ParseItemArgument(p)
	if err != nil {
		return false
	}
	if st.ResolvedItemID() != spec.NumericID {
		return false
	}
	if session != nil {
		meta := server.GetSlotItemMeta(session, slot)
		if spec.HasDamageSpec && meta.Damage != spec.Meta.Damage {
			return false
		}
		if spec.HasNameSpec && meta.CustomName != spec.Meta.CustomName {
			return false
		}
		if spec.HasEnchSpec {
			for k, wantLvl := range spec.Meta.Enchantments {
				if meta.EnchantmentLevel(k) != wantLvl {
					return false
				}
			}
		}
	}
	return true
}

func evalExecutePredicate(srv *server.Server, ctx CommandContext, pred string) bool {
	p := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pred)), "minecraft:")
	switch p {
	case "weather_check", "is_raining", "raining":
		return srv.Weather().Raining
	case "is_thundering", "thundering":
		return srv.Weather().Thundering
	case "is_day", "day":
		tod := srv.TimeOfDay() % 24000
		return tod >= 0 && tod < 12000
	case "is_night", "night":
		tod := srv.TimeOfDay() % 24000
		return tod >= 12000
	case "is_sneaking", "sneaking":
		if t, ok := ctx.Target(); ok && t.IsPlayer() {
			return t.Player.IsSneaking()
		}
		return false
	case "is_sprinting", "sprinting":
		if t, ok := ctx.Target(); ok && t.IsPlayer() {
			return t.Player.IsSprinting()
		}
		return false
	case "always_false", "false":
		return false
	default:
		return true
	}
}

func execReturn(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) == 0 {
		return "Usage: /return (<value>|fail|run <command>)"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "fail" {
		return "Test failed"
	}
	if sub == "run" {
		if len(args) < 2 {
			return "Usage: /return run <command>"
		}
		return ExecuteCommandWithContext(srv, ctx, strings.Join(args[1:], " "))
	}
	val, err := strconv.ParseInt(args[0], 10, 32)
	if err != nil {
		return fmt.Sprintf("Invalid return value %q", args[0])
	}
	return fmt.Sprintf("Returned %d", val)
}

func execTrigger(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 1 && len(args) != 3 {
		return "Usage: /trigger <objective> [add <value>|set <value>]"
	}
	player := ctx.ExecutorPlayer
	if player == nil {
		player = ctx.Sender
	}
	if player == nil {
		return "Only players can use /trigger"
	}
	objName := strings.TrimSpace(args[0])
	obj, exists := srv.Objective(objName)
	if !exists || obj == nil {
		return fmt.Sprintf("Unknown scoreboard objective %q", objName)
	}
	if !strings.EqualFold(obj.Criteria, "trigger") {
		return "You can only trigger objectives that are 'trigger' type"
	}
	holder := player.Profile.Name
	entry, ok := srv.GetScoreEntry(holder, objName)
	if !ok || entry == nil || entry.Locked {
		return "You cannot trigger this objective yet"
	}
	if len(args) == 1 {
		sc, err := srv.AddScore(holder, objName, 1)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Triggered [%s] (added 1, now %d)", objName, sc.Value)
	}
	op := strings.ToLower(strings.TrimSpace(args[1]))
	val64, err := strconv.ParseInt(strings.TrimSpace(args[2]), 10, 32)
	if err != nil {
		return fmt.Sprintf("Invalid trigger value %q", args[2])
	}
	switch op {
	case "add":
		sc, err := srv.AddScore(holder, objName, int32(val64))
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Triggered [%s] (added %d, now %d)", objName, val64, sc.Value)
	case "set":
		sc, err := srv.SetScore(holder, objName, int32(val64))
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Triggered [%s] (set to %d)", objName, sc.Value)
	default:
		return "Usage: /trigger <objective> [add <value>|set <value>]"
	}
}
