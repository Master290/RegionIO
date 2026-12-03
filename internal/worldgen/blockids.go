package worldgen

// blockids.go resolves named Minecraft 26.1.2 block-state IDs from the
// generated default-state table (generated_blocks.go, produced by
// cmd/genblocks from vanilla's blocks.json).
//
// All single-state and default-state blocks (including water[level=0],
// lava[level=0], deepslate[axis=y], and snow[layers=1]) come directly from
// defaultBlockIDs. The only non-default states needed by worldgen are the
// snowy=true variants of grass_block, podzol, and mycelium: in vanilla's
// StateDefinition boolean property order, snowy=true immediately precedes the
// default snowy=false state (defaultID - 1). Exact 26.1.2 numeric values are
// pinned by TestWorldgenBlockIDsPinned.

func mustDefaultBlockID(name string) uint16 {
	id, ok := defaultBlockIDs[name]
	if !ok {
		panic("worldgen: missing default block-state ID for " + name)
	}
	return id
}

// Shared block-state IDs used across aquifer, carver, ore-vein, and surface
// system code, derived from generated_blocks.go rather than raw literals.
var (
	blockAir              = mustDefaultBlockID("minecraft:air")
	blockStone            = mustDefaultBlockID("minecraft:stone")
	blockGranite          = mustDefaultBlockID("minecraft:granite")
	blockGrass            = mustDefaultBlockID("minecraft:grass_block")
	blockGrassSnowy       = blockGrass - 1 // grass_block[snowy=true]
	blockDirt             = mustDefaultBlockID("minecraft:dirt")
	blockPodzol           = mustDefaultBlockID("minecraft:podzol")
	blockPodzolSnowy      = blockPodzol - 1 // podzol[snowy=true]
	blockWater            = mustDefaultBlockID("minecraft:water")
	blockLava             = mustDefaultBlockID("minecraft:lava")
	blockSnowBlock        = mustDefaultBlockID("minecraft:snow_block")
	blockMycelium         = mustDefaultBlockID("minecraft:mycelium")
	blockMyceliumSnowy    = blockMycelium - 1 // mycelium[snowy=true]
	blockPackedIce        = mustDefaultBlockID("minecraft:packed_ice")
	blockCaveAir          = mustDefaultBlockID("minecraft:cave_air")
	blockTuff             = mustDefaultBlockID("minecraft:tuff")
	blockCopperOre        = mustDefaultBlockID("minecraft:copper_ore")
	blockRawCopperBlock   = mustDefaultBlockID("minecraft:raw_copper_block")
	blockDeepslateIronOre = mustDefaultBlockID("minecraft:deepslate_iron_ore")
	blockRawIronBlock     = mustDefaultBlockID("minecraft:raw_iron_block")
)

// surfaceBlockID resolves a surface-rule result_state (Name + optional
// Properties) to its network block-state ID. It handles the snowy property on
// snowable blocks and falls back to defaultBlockIDs for every default state.
//
// An unknown name is an error, not a fallback. It used to return 0, which the
// rule application then read as "no block" and skipped — so a name missing from
// this table silently left stone behind. That is exactly how deepslate went
// missing from the entire world: the rule fired, resolved to 0, and was dropped.
func surfaceBlockID(name string, props map[string]string) (uint16, bool) {
	if props["snowy"] == "true" {
		switch name {
		case "minecraft:grass_block":
			return blockGrassSnowy, true
		case "minecraft:podzol":
			return blockPodzolSnowy, true
		case "minecraft:mycelium":
			return blockMyceliumSnowy, true
		}
	}
	id, ok := defaultBlockIDs[name]
	return id, ok
}

