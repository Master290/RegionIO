package network

import (
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"strings"

	"regionio/internal/server"
	"regionio/internal/world"
)

func parseToolItemMeta(srv *server.Server, ctx CommandContext, tok string) server.ItemMeta {
	s := strings.ToLower(strings.TrimSpace(tok))
	if s == "" || s == "mainhand" || s == "offhand" {
		p := ctx.ExecutorPlayer
		if p == nil {
			p = ctx.Sender
		}
		if p != nil {
			if s == "offhand" {
				return server.GetSlotItemMeta(p, 45)
			}
			sel := int(p.SelectedSlot())
			if sel < 0 || sel >= world.HotbarSlotCount {
				sel = 0
			}
			return server.GetSlotItemMeta(p, world.HotbarContainerOffset+sel)
		}
		return server.ItemMeta{}
	}
	if spec, err := server.ParseItemArgument(tok); err == nil {
		return spec.Meta
	}
	return server.ItemMeta{}
}

func evaluateLootCommandSource(srv *server.Server, ctx CommandContext, args []string) ([]world.ItemStack, error) {
	if len(args) == 0 {
		return nil, errors.New("missing loot source (fish|loot|kill|mine)")
	}
	srcKind := strings.ToLower(strings.TrimSpace(args[0]))
	rng := rand.New(rand.NewSource(srv.Config().WorldSeed ^ 0x5DEECE66D))
	switch srcKind {
	case "loot":
		if len(args) < 2 {
			return nil, errors.New("Usage: ... loot <loot_table>")
		}
		return generateLootFromTableID(srv, args[1], rng), nil

	case "fish":
		if len(args) < 5 {
			return nil, errors.New("Usage: ... fish <loot_table> <x> <y> <z> [<tool>|mainhand|offhand]")
		}
		if _, _, _, err := resolveConditionBlockPos(ctx, args[2], args[3], args[4]); err != nil {
			return nil, fmt.Errorf("invalid fish position: %v", err)
		}
		var meta server.ItemMeta
		if len(args) >= 6 {
			meta = parseToolItemMeta(srv, ctx, args[5])
		}
		luck := meta.EnchantmentLevel("minecraft:luck_of_the_sea")
		res := server.RollFishingLoot(rng, float32(luck), true, false)
		if !res.Stack.IsEmpty() {
			return []world.ItemStack{res.Stack}, nil
		}
		return generateLootFromTableID(srv, args[1], rng), nil

	case "kill":
		if len(args) < 2 {
			return nil, errors.New("Usage: ... kill <target> [<tool>|mainhand|offhand]")
		}
		targets, err := ResolveTargets(srv, ctx, args[1])
		if err != nil || len(targets) != 1 {
			return nil, errors.New("No target entity was found for kill loot")
		}
		var meta server.ItemMeta
		if len(args) >= 3 {
			meta = parseToolItemMeta(srv, ctx, args[2])
		}
		looting := meta.EnchantmentLevel("minecraft:looting")
		return generateEntityLootDrops(targets[0].TypeName(), looting), nil

	case "mine":
		if len(args) < 4 {
			return nil, errors.New("Usage: ... mine <x> <y> <z> [<tool>|mainhand|offhand]")
		}
		bx, by, bz, err := resolveConditionBlockPos(ctx, args[1], args[2], args[3])
		if err != nil {
			return nil, fmt.Errorf("invalid mine position: %v", err)
		}
		cache := srv.DimensionChunks(ctx.Dimension)
		if cache == nil {
			return nil, nil
		}
		st := cache.GetBlock(bx, by, bz)
		if st == world.StateAir {
			return nil, nil
		}
		var meta server.ItemMeta
		if len(args) >= 5 {
			meta = parseToolItemMeta(srv, ctx, args[4])
		}
		if drop, ok := server.ApplyBlockDropEnchantments(st, meta, rng); ok && !drop.IsEmpty() {
			return []world.ItemStack{drop}, nil
		}
		return nil, nil

	default:
		return nil, fmt.Errorf("unknown loot source %q", args[0])
	}
}

func generateLootFromTableID(srv *server.Server, tableID string, rng *rand.Rand) []world.ItemStack {
	t := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tableID)), "minecraft:")
	if strings.HasPrefix(t, "archaeology/") {
		st := world.EvaluateArchaeologyLoot(tableID, rng.Int63())
		if !st.IsEmpty() {
			return []world.ItemStack{st}
		}
	}
	if strings.HasPrefix(t, "entities/") {
		return generateEntityLootDrops("minecraft:"+strings.TrimPrefix(t, "entities/"), 0)
	}
	if strings.HasPrefix(t, "blocks/") {
		blockName := "minecraft:" + strings.TrimPrefix(t, "blocks/")
		if st, ok := world.BlockStateByName(blockName, nil); ok {
			if drop, ok := server.ApplyBlockDropEnchantments(st, server.ItemMeta{}, rng); ok && !drop.IsEmpty() {
				return []world.ItemStack{drop}
			}
		}
	}
	if strings.HasPrefix(t, "gameplay/fishing") {
		res := server.RollFishingLoot(rng, 0, true, false)
		if !res.Stack.IsEmpty() {
			return []world.ItemStack{res.Stack}
		}
	}
	if strings.HasPrefix(t, "chests/") {
		return []world.ItemStack{
			world.NewNamedItemStack("minecraft:iron_ingot", int32(1+rng.Intn(4))),
			world.NewNamedItemStack("minecraft:bread", int32(1+rng.Intn(3))),
			world.NewNamedItemStack("minecraft:emerald", int32(1+rng.Intn(2))),
		}
	}
	if st := world.NewNamedItemStack("minecraft:emerald", 1); !st.IsEmpty() {
		return []world.ItemStack{st}
	}
	return nil
}

func generateEntityLootDrops(typeName string, looting int) []world.ItemStack {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(typeName)), "minecraft:")
	bonus := int32(max(0, looting))
	var itemName string
	count := int32(1) + bonus
	switch short {
	case "zombie", "husk", "drowned":
		itemName = "minecraft:rotten_flesh"
	case "skeleton", "stray", "bogged":
		itemName = "minecraft:bone"
	case "creeper":
		itemName = "minecraft:gunpowder"
	case "spider", "cave_spider":
		itemName = "minecraft:string"
	case "enderman":
		itemName = "minecraft:ender_pearl"
	case "blaze":
		itemName = "minecraft:blaze_rod"
	case "ghast":
		itemName = "minecraft:ghast_tear"
	case "slime":
		itemName = "minecraft:slime_ball"
	case "magma_cube":
		itemName = "minecraft:magma_cream"
	case "witch":
		itemName = "minecraft:redstone"
	case "warden":
		itemName = "minecraft:sculk_catalyst"
		count = 1
	case "wither":
		itemName = "minecraft:nether_star"
		count = 1
	case "iron_golem":
		itemName = "minecraft:iron_ingot"
		count = 3 + bonus
	case "cow", "mooshroom":
		itemName = "minecraft:beef"
	case "pig":
		itemName = "minecraft:porkchop"
	case "sheep":
		itemName = "minecraft:mutton"
	case "chicken":
		itemName = "minecraft:chicken"
	case "rabbit":
		itemName = "minecraft:rabbit"
	case "cod", "salmon", "tropical_fish", "pufferfish":
		itemName = "minecraft:" + short
		count = 1
	default:
		itemName = "minecraft:bone"
	}
	st := world.NewNamedItemStack(itemName, count)
	if st.IsEmpty() {
		return nil
	}
	return []world.ItemStack{st}
}

func execLoot(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 3 {
		return "Usage: /loot (give <players> | insert <x> <y> <z> | spawn <x> <y> <z> | replace (entity|block) ...) (fish|loot|kill|mine) ..."
	}
	targetMode := strings.ToLower(strings.TrimSpace(args[0]))
	switch targetMode {
	case "give":
		players, err := ResolveTargetSessions(srv, ctx, args[1])
		if err != nil || len(players) == 0 {
			return "No player was found"
		}
		drops, err := evaluateLootCommandSource(srv, ctx, args[2:])
		if err != nil {
			return err.Error()
		}
		totalStacks := 0
		for _, p := range players {
			for _, st := range drops {
				if st.IsEmpty() {
					continue
				}
				spec := server.ParsedItemSpec{ItemID: st.ResolvedID(), NumericID: st.ResolvedItemID()}
				srv.GivePlayerItemSpec(p, spec, st.Count)
				totalStacks++
			}
		}
		return fmt.Sprintf("Dropped %d item stack(s) to %d player(s)", len(drops), len(players))

	case "spawn":
		if len(args) < 5 {
			return "Usage: /loot spawn <x> <y> <z> (fish|loot|kill|mine) ..."
		}
		cx, cy, cz, err := ParseVec3Args(args[1], args[2], args[3])
		if err != nil {
			return fmt.Sprintf("Invalid spawn position: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		sx, sy, sz := ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
		drops, err := evaluateLootCommandSource(srv, ctx, args[4:])
		if err != nil {
			return err.Error()
		}
		spawned := 0
		for _, st := range drops {
			if !st.IsEmpty() {
				if id, _ := srv.SpawnItemEntityInDimension(ctx.Dimension, sx, sy, sz, st); id != 0 {
					spawned++
				}
			}
		}
		return fmt.Sprintf("Dropped %d item stack(s)", spawned)

	case "insert":
		if len(args) < 5 {
			return "Usage: /loot insert <x> <y> <z> (fish|loot|kill|mine) ..."
		}
		bx, by, bz, err := resolveConditionBlockPos(ctx, args[1], args[2], args[3])
		if err != nil {
			return fmt.Sprintf("Invalid block position: %v", err)
		}
		drops, err := evaluateLootCommandSource(srv, ctx, args[4:])
		if err != nil {
			return err.Error()
		}
		inserted := 0
		slotIdx := 0
		for _, st := range drops {
			if st.IsEmpty() {
				continue
			}
			for slotIdx < server.ChestSlotCount {
				cur, _, err := srv.GetBlockContainerSlotItem(ctx.Dimension, bx, by, bz, slotIdx)
				if err != nil {
					return err.Error()
				}
				if cur.IsEmpty() {
					spec := server.ParsedItemSpec{ItemID: st.ResolvedID(), NumericID: st.ResolvedItemID()}
					_ = srv.SetBlockContainerSlotItem(ctx.Dimension, bx, by, bz, slotIdx, st, spec)
					inserted++
					slotIdx++
					break
				}
				slotIdx++
			}
		}
		return fmt.Sprintf("Dropped %d item stack(s)", inserted)

	case "replace":
		if len(args) < 5 {
			return "Usage: /loot replace (entity <targets> <slot> [<count>] | block <x> <y> <z> <slot> [<count>]) (fish|loot|kill|mine) ..."
		}
		repKind := strings.ToLower(strings.TrimSpace(args[1]))
		switch repKind {
		case "entity":
			players, err := ResolveTargetSessions(srv, ctx, args[2])
			if err != nil || len(players) == 0 {
				return "No entity was found"
			}
			slotTok := args[3]
			srcStart := 4
			slotCount := 1
			if srcStart < len(args) {
				if n, err := strconv.Atoi(args[srcStart]); err == nil && n >= 1 {
					slotCount = n
					srcStart++
				}
			}
			drops, err := evaluateLootCommandSource(srv, ctx, args[srcStart:])
			if err != nil {
				return err.Error()
			}
			for _, p := range players {
				baseSlot, err := server.ResolvePlayerInventorySlot(p, slotTok)
				if err != nil {
					return err.Error()
				}
				for i := 0; i < slotCount && baseSlot+i < world.PlayerInventorySlots; i++ {
					var st world.ItemStack
					if i < len(drops) {
						st = drops[i]
					}
					p.SetInventorySlot(baseSlot+i, st)
				}
			}
			return fmt.Sprintf("Replaced %d slot(s) on %d entity(s)", min(slotCount, len(drops)), len(players))

		case "block":
			if len(args) < 7 {
				return "Usage: /loot replace block <x> <y> <z> <slot> [<count>] (fish|loot|kill|mine) ..."
			}
			bx, by, bz, err := resolveConditionBlockPos(ctx, args[2], args[3], args[4])
			if err != nil {
				return fmt.Sprintf("Invalid block position: %v", err)
			}
			baseSlot, err := server.ParseBlockContainerSlot(args[5])
			if err != nil {
				return err.Error()
			}
			srcStart := 6
			slotCount := 1
			if srcStart < len(args) {
				if n, err := strconv.Atoi(args[srcStart]); err == nil && n >= 1 {
					slotCount = n
					srcStart++
				}
			}
			drops, err := evaluateLootCommandSource(srv, ctx, args[srcStart:])
			if err != nil {
				return err.Error()
			}
			for i := 0; i < slotCount && baseSlot+i < server.ChestSlotCount; i++ {
				var st world.ItemStack
				var spec server.ParsedItemSpec
				if i < len(drops) && !drops[i].IsEmpty() {
					st = drops[i]
					spec = server.ParsedItemSpec{ItemID: st.ResolvedID(), NumericID: st.ResolvedItemID()}
				}
				if err := srv.SetBlockContainerSlotItem(ctx.Dimension, bx, by, bz, baseSlot+i, st, spec); err != nil {
					return err.Error()
				}
			}
			return fmt.Sprintf("Replaced %d slot(s) at (%d, %d, %d)", min(slotCount, len(drops)), bx, by, bz)

		default:
			return "Usage: /loot replace (entity|block) ..."
		}

	default:
		return "Usage: /loot (give|insert|spawn|replace) ..."
	}
}
