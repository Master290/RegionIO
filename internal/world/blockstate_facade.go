package world

import (
	"math/rand"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world/blockstate"
)

// blockstate_facade.go preserves 100% backwards-compatible exported and
// internal symbols in package world after extracting static block-state
// registries, properties, tags, collision/outline AABBs, sound groups,
// hardness/tool tables, and item IDs into the leaf package
// internal/world/blockstate.

// Exported type aliases (zero-cost, identical types across package boundaries).
type (
	AABB            = blockstate.AABB
	ItemStack       = blockstate.ItemStack
	BlockSoundGroup = blockstate.BlockSoundGroup
	ToolCategory    = blockstate.ToolCategory
	ToolTier        = blockstate.ToolTier
	ToolSpec        = blockstate.ToolSpec

	stateName        = blockstate.StateName
	propAxis         = blockstate.PropAxis
	blockStateLookup = blockstate.BlockStateLookup
)

// Exported constants mirrored from package blockstate.
const (
	VanillaTotalBlockCount  = blockstate.VanillaTotalBlockCount
	VanillaTotalBlockStates = blockstate.VanillaTotalBlockStates

	ToolNone    = blockstate.ToolNone
	ToolPickaxe = blockstate.ToolPickaxe
	ToolAxe     = blockstate.ToolAxe
	ToolShovel  = blockstate.ToolShovel
	ToolHoe     = blockstate.ToolHoe
	ToolShears  = blockstate.ToolShears
	ToolSword   = blockstate.ToolSword

	TierNone        = blockstate.TierNone
	TierWoodGold    = blockstate.TierWoodGold
	TierStoneCopper = blockstate.TierStoneCopper
	TierIron        = blockstate.TierIron
	TierDiamond     = blockstate.TierDiamond
	TierNetherite   = blockstate.TierNetherite

	TurtleEggMinCount = blockstate.TurtleEggMinCount
	TurtleEggMaxCount = blockstate.TurtleEggMaxCount
	TurtleEggMinHatch = blockstate.TurtleEggMinHatch
	TurtleEggMaxHatch = blockstate.TurtleEggMaxHatch

	flagPropagatesSkylight = blockstate.FlagPropagatesSkylight
	flagCanOcclude         = blockstate.FlagCanOcclude
	flagShapeForOcclusion  = blockstate.FlagShapeForOcclusion
	flagBlocksMotion       = blockstate.FlagBlocksMotion
	flagFluid              = blockstate.FlagFluid
	flagLeaves             = blockstate.FlagLeaves
	flagSolid              = blockstate.FlagSolid

	specialAir           = blockstate.SpecialAir
	specialLava          = blockstate.SpecialLava
	specialNonSpawnFloor = blockstate.SpecialNonSpawnFloor
)

// Zero-copy read-only pointers to immutable tables owned by internal/world/blockstate.
var (
	blockStateFlags  = blockstate.BlockStateFlagsTable()
	blockLightShape  = blockstate.BlockLightShapeTable()
	lightFaceShapes  = blockstate.LightFaceShapesTable()
	blocksReportJSON = blockstate.BlocksReportJSON()
	itemToBlock      = blockstate.ItemToBlockTable()

	stateByIDOnce     sync.Once
	stateByIDTable    *[totalBlockStates]stateName
	stateSpecialTable *[totalBlockStates]uint8
	idsByName         map[string][]uint16
	defaultByName     map[string]uint16
	blockLookupByName map[string]*blockStateLookup
)

func buildStateTable() {
	blockstate.EnsureInitialized()
	stateByIDTable = blockstate.StateByIDTable()
	stateSpecialTable = blockstate.StateSpecialTable()
	idsByName = blockstate.IDsByName()
	defaultByName = blockstate.DefaultByName()
	blockLookupByName = blockstate.BlockLookupByName()
}

// Block-properties helpers.
func lightOpacity(state uint16) byte         { return blockstate.LightOpacity(state) }
func lightEmission(state uint16) byte        { return blockstate.LightEmission(state) }
func stateFlags(state uint16) byte           { return blockstate.StateFlags(state) }
func blocksMotionOrFluid(state uint16) bool  { return blockstate.BlocksMotionOrFluid(state) }
func blocksMotionNoLeaves(state uint16) bool { return blockstate.BlocksMotionNoLeaves(state) }
func isSolidState(state uint16) bool         { return blockstate.IsSolidState(state) }
func isFaceSturdy(state uint16) bool         { return blockstate.IsFaceSturdy(state) }
func lightShapeOccludes(from, into uint16, dir int) bool {
	return blockstate.LightShapeOccludes(from, into, dir)
}

// State-name & registry helpers.
func stateLabel(id uint16) string               { return blockstate.StateLabel(id) }
func stateByID(id uint16) (stateName, bool)     { return blockstate.StateByID(id) }
func isNonSpawnFloorName(name string) bool      { return blockstate.IsNonSpawnFloorName(name) }
func supportsEntitySpawn(id uint16) bool        { return blockstate.SupportsEntitySpawn(id) }
func blockPaletteEntry(id uint16) *nbt.Compound { return blockstate.BlockPaletteEntry(id) }
func nameToStateID(name string, props map[string]string) (uint16, bool) {
	return blockstate.NameToStateID(name, props)
}
func propsMatchOverlay(cand, base, overrides map[string]string) bool {
	return blockstate.PropsMatchOverlay(cand, base, overrides)
}
func propsMatch(a, b map[string]string) bool { return blockstate.PropsMatch(a, b) }
func parseBlocksJSONInto(
	data []byte,
	byID *[totalBlockStates]stateName,
	special *[totalBlockStates]uint8,
) (map[string][]uint16, map[string]uint16, map[string]*blockStateLookup, error) {
	return blockstate.ParseBlocksJSONInto(data, byID, special)
}
func expandBlockTagNames(rawByTag map[string][]string, tag string, visiting map[string]bool) []string {
	return blockstate.ExpandBlockTagNames(rawByTag, tag, visiting)
}
func ensureBlockTagsLoaded() { blockstate.EnsureBlockTagsLoaded() }

func BlockRegistryID(name string) (int32, bool) { return blockstate.BlockRegistryID(name) }
func BlockRegistryName(id int32) (string, bool) { return blockstate.BlockRegistryName(id) }
func IsInstantBreakBlock(state uint16) bool     { return blockstate.IsInstantBreakBlock(state) }

// Items & ItemStack helpers.
func ItemToBlock(itemID int32) (uint16, bool)          { return blockstate.ItemToBlock(itemID) }
func NewItemStack(itemID int32, count int32) ItemStack { return blockstate.NewItemStack(itemID, count) }
func NewNamedItemStack(id string, count int32) ItemStack {
	return blockstate.NewNamedItemStack(id, count)
}
func RegisterItems(items map[string]int32)   { blockstate.RegisterItems(items) }
func normalizeItemName(name string) string   { return blockstate.NormalizeItemName(name) }
func ItemIDToName(itemID int32) string       { return blockstate.ItemIDToName(itemID) }
func ItemNameByID(itemID int32) string       { return blockstate.ItemNameByID(itemID) }
func ItemNameToID(name string) (int32, bool) { return blockstate.ItemNameToID(name) }

// AABB constructors.
func PlayerAABB(x, y, z float64) AABB       { return blockstate.PlayerAABB(x, y, z) }
func EntityAABB(x, y, z, w, h float64) AABB { return blockstate.EntityAABB(x, y, z, w, h) }

// Registry completeness, tags, collision/outline boxes, and sound groups.
func TotalBlockCount() int      { return blockstate.TotalBlockCount() }
func TotalBlockStateCount() int { return blockstate.TotalBlockStateCount() }
func AllBlockNames() []string   { return blockstate.AllBlockNames() }
func DefaultBlockStateID(blockName string) (uint16, bool) {
	return blockstate.DefaultBlockStateID(blockName)
}
func BlockStateIDsForBlock(blockName string) []uint16 {
	return blockstate.BlockStateIDsForBlock(blockName)
}
func BlockStatePropertyMap(state uint16) map[string]string {
	return blockstate.BlockStatePropertyMap(state)
}
func AuditBlockRegistryAgainstVanillaReport() error {
	return blockstate.AuditBlockRegistryAgainstVanillaReport()
}
func AllBlockTagNames() []string                 { return blockstate.AllBlockTagNames() }
func HasBlockNameTag(blockName, tag string) bool { return blockstate.HasBlockNameTag(blockName, tag) }
func HasBlockTag(state uint16, tag string) bool  { return blockstate.HasBlockTag(state, tag) }
func BlockNamesInTag(tag string) []string        { return blockstate.BlockNamesInTag(tag) }
func BlockStatesInTag(tag string) []uint16       { return blockstate.BlockStatesInTag(tag) }
func IsReplaceableBlock(state uint16) bool       { return blockstate.IsReplaceableBlock(state) }
func OffsetAABBs(boxes []AABB, dx, dy, dz float64) []AABB {
	return blockstate.OffsetAABBs(boxes, dx, dy, dz)
}
func BlockCollisionBoxesAt(x, y, z int, state uint16) []AABB {
	return blockstate.BlockCollisionBoxesAt(x, y, z, state)
}
func BlockOutlineBoxesAt(x, y, z int, state uint16) []AABB {
	return blockstate.BlockOutlineBoxesAt(x, y, z, state)
}
func BlockCollisionBoxes(state uint16) []AABB { return blockstate.BlockCollisionBoxes(state) }
func BlockOutlineBoxes(state uint16) []AABB   { return blockstate.BlockOutlineBoxes(state) }
func hasEmptyCollisionShape(state uint16, name string, props map[string]string) bool {
	return blockstate.HasEmptyCollisionShape(state, name, props)
}
func BlockSoundGroupForState(state uint16) BlockSoundGroup {
	return blockstate.BlockSoundGroupForState(state)
}
func BlockBreakParticleState(state uint16) uint16 { return blockstate.BlockBreakParticleState(state) }
func BlockBreakLevelEventData(state uint16) int32 { return blockstate.BlockBreakLevelEventData(state) }

// Hardness, tool mining speed, XP, infested blocks, and turtle-egg states.
func ParseToolItem(itemID string) ToolSpec            { return blockstate.ParseToolItem(itemID) }
func IsUnbreakableBlock(state uint16) bool            { return blockstate.IsUnbreakableBlock(state) }
func IsInstantBreakBlockState(state uint16) bool      { return blockstate.IsInstantBreakBlockState(state) }
func BlockHardness(state uint16) float64              { return blockstate.BlockHardness(state) }
func EffectiveToolForBlock(state uint16) ToolCategory { return blockstate.EffectiveToolForBlock(state) }
func isWoodenBlockName(name string) bool              { return blockstate.IsWoodenBlockName(name) }
func isPickaxeMineableBlockName(name string) bool     { return blockstate.IsPickaxeMineableBlockName(name) }
func MinimumToolTierForBlock(state uint16) ToolTier   { return blockstate.MinimumToolTierForBlock(state) }
func RequiresCorrectToolForDrops(state uint16) bool {
	return blockstate.RequiresCorrectToolForDrops(state)
}
func CanHarvestBlockWithTool(state uint16, toolItemID string) bool {
	return blockstate.CanHarvestBlockWithTool(state, toolItemID)
}
func ToolSpeedMultiplierOnBlock(state uint16, toolItemID string) float64 {
	return blockstate.ToolSpeedMultiplierOnBlock(state, toolItemID)
}
func BlockDestroySpeed(state uint16, toolItemID string, efficiencyLevel, hasteLevel, miningFatigueLevel int, underwaterNoAquaAffinity, notOnGround bool) float64 {
	return blockstate.BlockDestroySpeed(state, toolItemID, efficiencyLevel, hasteLevel, miningFatigueLevel, underwaterNoAquaAffinity, notOnGround)
}
func BlockDestroyProgressPerTick(state uint16, toolItemID string, efficiencyLevel, hasteLevel, miningFatigueLevel int, underwaterNoAquaAffinity, notOnGround bool) float64 {
	return blockstate.BlockDestroyProgressPerTick(state, toolItemID, efficiencyLevel, hasteLevel, miningFatigueLevel, underwaterNoAquaAffinity, notOnGround)
}
func BlockTicksToBreak(state uint16, toolItemID string, efficiencyLevel, hasteLevel, miningFatigueLevel int, underwaterNoAquaAffinity, notOnGround bool) int {
	return blockstate.BlockTicksToBreak(state, toolItemID, efficiencyLevel, hasteLevel, miningFatigueLevel, underwaterNoAquaAffinity, notOnGround)
}
func OreDropsMultiplier(fortuneLevel int, rng *rand.Rand) int {
	return blockstate.OreDropsMultiplier(fortuneLevel, rng)
}
func BlockBreakExperience(state uint16, toolItemID string, hasSilkTouch bool, rng *rand.Rand) int {
	return blockstate.BlockBreakExperience(state, toolItemID, hasSilkTouch, rng)
}
func IsInfestedBlock(state uint16) bool                { return blockstate.IsInfestedBlock(state) }
func HostBlockForInfested(state uint16) (uint16, bool) { return blockstate.HostBlockForInfested(state) }
func InfestedBlockForHost(state uint16) (uint16, bool) { return blockstate.InfestedBlockForHost(state) }
func ShouldSpawnSilverfishOnBreak(state uint16, hasSilkTouch, doTileDrops bool) bool {
	return blockstate.ShouldSpawnSilverfishOnBreak(state, hasSilkTouch, doTileDrops)
}
func IsTurtleEggBlock(state uint16) bool { return blockstate.IsTurtleEggBlock(state) }
func TurtleEggCountAndHatch(state uint16) (eggs int, hatch int, ok bool) {
	return blockstate.TurtleEggCountAndHatch(state)
}
func TurtleEggState(eggs, hatch int) uint16 { return blockstate.TurtleEggState(eggs, hatch) }
