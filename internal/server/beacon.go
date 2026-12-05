package server

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// Protocol 775 (Minecraft 26.1.2) beacon container, packet, data property,
// sound, and gameplay constants.
const (
	// MenuTypeBeacon is BuiltInRegistries.MENU index 9 ("minecraft:beacon").
	MenuTypeBeacon int32 = 9

	// PlaySetBeaconSB is ServerboundSetBeaconPacket (0x34 in protocol 775).
	PlaySetBeaconSB int32 = 0x34

	// BlockEntityTypeBeacon is BuiltInRegistries.BLOCK_ENTITY_TYPE index 15 ("minecraft:beacon").
	BlockEntityTypeBeacon int32 = 15

	// BeaconSlotPayment is slot 0 in BeaconMenu (max stack size 1).
	BeaconSlotPayment     = 0
	BeaconSlotCount       = 1
	BeaconMenuSlotCount   = 37 // 1 payment slot + 27 main inventory + 9 hotbar
	BeaconMaxLevel        = 4
	BeaconTickInterval    = 80  // server ticks between pyramid/sky checks and effect pulses (4s)
	BeaconDefaultMaxBuild = 319 // default Overworld top Y for sky check

	// BeaconMenu ContainerSetData property indices (ClientboundContainerSetDataPacket 0x13).
	BeaconDataLevels          int16 = 0
	BeaconDataPrimaryEffect   int16 = 1
	BeaconDataSecondaryEffect int16 = 2

	// Vanilla 26.1.2 beacon sound event identifiers.
	SoundBeaconActivate    = "minecraft:block.beacon.activate"
	SoundBeaconDeactivate  = "minecraft:block.beacon.deactivate"
	SoundBeaconAmbient     = "minecraft:block.beacon.ambient"
	SoundBeaconPowerSelect = "minecraft:block.beacon.power_select"
)

// BeaconBeamSection represents one colored vertical segment of a beacon's beam.
type BeaconBeamSection struct {
	Color  [3]float32 // RGB components in [0, 1]
	Height int        // Height in blocks of this beam segment
}

// BeaconBlockEntity represents the server-side state of a minecraft:beacon block entity.
type BeaconBlockEntity struct {
	ID              string // "minecraft:beacon"
	Dimension       string // e.g. "minecraft:overworld"
	X, Y, Z         int
	Levels          int                 // Active pyramid level (0..4; 0 if sky is blocked or no pyramid)
	PrimaryEffect   string              // Canonical mob_effect ID (e.g. "minecraft:speed") or ""
	SecondaryEffect string              // Canonical mob_effect ID (e.g. "minecraft:regeneration" or same as PrimaryEffect for Level II) or ""
	CustomName      string              // Optional custom container title
	CustomNameTag   nbt.Tag             // Preserved 26.1.2 ComponentSerialization.CODEC CustomName tag
	Lock            string              // Optional lock custom-name string
	LockTag         nbt.Tag             // Preserved 26.1.2 LockCode.CODEC "lock" tag
	BeamSections    []BeaconBeamSection // Active vertical beam sections when sky is clear and Levels > 0
	TickCounter     int                 // Ticks accumulated toward BeaconTickInterval (80)
	LastBuilder     *PlayerSession      // Optional player who placed/updated the beacon
}

// Clone returns a deep copy of b.
func (b BeaconBlockEntity) Clone() BeaconBlockEntity {
	cp := b
	if b.Dimension == "" {
		cp.Dimension = world.DimensionOverworld
	}
	if b.ID == "" {
		cp.ID = "minecraft:beacon"
	}
	if b.CustomNameTag != nil {
		cp.CustomNameTag = world.CloneNBTTag(b.CustomNameTag)
	}
	if b.LockTag != nil {
		cp.LockTag = world.CloneNBTTag(b.LockTag)
	}
	if len(b.BeamSections) > 0 {
		cp.BeamSections = make([]BeaconBeamSection, len(b.BeamSections))
		copy(cp.BeamSections, b.BeamSections)
	}
	return cp
}

// IsActive reports whether the beacon has at least 1 valid pyramid level and
// an unobstructed beam to the sky.
func (b BeaconBlockEntity) IsActive() bool {
	return b.Levels > 0 && len(b.BeamSections) > 0
}

// EffectRadius returns the horizontal/downward effect radius in blocks for the
// beacon's current level: Levels*10 + 10 (20, 30, 40, 50 blocks for levels 1..4),
// or 0 when inactive.
func (b BeaconBlockEntity) EffectRadius() float64 {
	if b.Levels <= 0 {
		return 0
	}
	return float64(b.Levels*10 + 10)
}

// EffectDurationTicks returns the status effect duration in ticks for the
// beacon's current level: (9 + Levels*2) * 20 (220, 260, 300, 340 ticks for
// levels 1..4), matching vanilla BeaconBlockEntity.applyEffects.
func (b BeaconBlockEntity) EffectDurationTicks() int32 {
	if b.Levels <= 0 {
		return 0
	}
	return int32((9 + b.Levels*2) * 20)
}

func fastBeaconEffectID(effectID string) string {
	switch effectID {
	case "",
		EffectSpeed,
		EffectHaste,
		EffectResistance,
		EffectJumpBoost,
		EffectStrength,
		EffectRegeneration:
		return effectID
	default:
		return canonicalEffectID(effectID)
	}
}

func fastNormalizeDim(dim string) string {
	switch dim {
	case world.DimensionOverworld, world.DimensionNether, world.DimensionEnd:
		return dim
	case "":
		return world.DimensionOverworld
	default:
		return world.NormalizeDimension(dim)
	}
}

func (s *Server) fastDimensionChunks(normDim string) *world.Cache {
	if s == nil {
		return nil
	}
	if normDim == world.DimensionOverworld && s.chunks != nil {
		return s.chunks
	}
	return s.DimensionChunks(normDim)
}

// PrimaryAmplifier returns 1 (Level II) when the beacon is at level 4 and
// SecondaryEffect equals PrimaryEffect, or 0 (Level I) otherwise.
func (b BeaconBlockEntity) PrimaryAmplifier() int32 {
	if b.Levels >= BeaconMaxLevel && b.PrimaryEffect != "" &&
		fastBeaconEffectID(b.SecondaryEffect) == fastBeaconEffectID(b.PrimaryEffect) {
		return 1
	}
	return 0
}

// HasDistinctSecondary reports whether the beacon is at level 4 and has a
// secondary effect distinct from PrimaryEffect (e.g. Regeneration I).
func (b BeaconBlockEntity) HasDistinctSecondary() bool {
	if b.Levels < BeaconMaxLevel || b.SecondaryEffect == "" {
		return false
	}
	return fastBeaconEffectID(b.SecondaryEffect) != fastBeaconEffectID(b.PrimaryEffect)
}

// --- Beacon Block, Pyramid Base, Sky/Beam & Payment Validation ---

const (
	beaconMetaIsBeacon      uint8 = 1 << 0
	beaconMetaIsBase        uint8 = 1 << 1
	beaconMetaIsPassable    uint8 = 1 << 2
	beaconMetaStainedOffset uint8 = 3 // bits 3..7 store 1..16 stained glass color index
)

var (
	beaconTablesOnce      sync.Once
	beaconBlockMetaTable  [65536]uint8
	beaconStainedColorLUT [17][3]float32
)

func initBeaconLookupTables() {
	beaconTablesOnce.Do(func() {
		colorToIdx := make(map[[3]float32]uint8, 16)
		nextIdx := uint8(1)
		for _, col := range stainedGlassRGB {
			if _, ok := colorToIdx[col]; !ok {
				colorToIdx[col] = nextIdx
				beaconStainedColorLUT[nextIdx] = col
				nextIdx++
			}
		}
		for id := 0; id < 65536; id++ {
			st := uint16(id)
			if st == world.StateAir {
				beaconBlockMetaTable[st] = beaconMetaIsPassable
				continue
			}
			name := world.BlockName(st)
			if name == "" {
				beaconBlockMetaTable[st] = beaconMetaIsPassable
				continue
			}
			var meta uint8
			if name == "minecraft:beacon" {
				meta |= beaconMetaIsBeacon
			}
			if IsBeaconBaseBlockName(name) {
				meta |= beaconMetaIsBase
			}
			if IsBeaconBeamPassableBlockName(name) {
				meta |= beaconMetaIsPassable
			}
			if col, ok := stainedGlassRGB[canonicalBeaconResource(name)]; ok {
				if idx := colorToIdx[col]; idx != 0 {
					meta |= idx << beaconMetaStainedOffset
				}
			}
			beaconBlockMetaTable[st] = meta
		}
	})
}

// IsBeaconBlock reports whether state is a minecraft:beacon block.
func IsBeaconBlock(state uint16) bool {
	initBeaconLookupTables()
	return (beaconBlockMetaTable[state] & beaconMetaIsBeacon) != 0
}

// IsBeaconBaseBlockName reports whether blockName is one of the 5 vanilla
// `#minecraft:beacon_base_blocks` (iron, gold, emerald, diamond, netherite block).
func IsBeaconBaseBlockName(blockName string) bool {
	switch canonicalBeaconResource(blockName) {
	case "minecraft:iron_block",
		"minecraft:gold_block",
		"minecraft:emerald_block",
		"minecraft:diamond_block",
		"minecraft:netherite_block":
		return true
	default:
		return false
	}
}

// IsBeaconBaseBlockState reports whether state is a valid beacon pyramid base block.
func IsBeaconBaseBlockState(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	initBeaconLookupTables()
	return (beaconBlockMetaTable[state] & beaconMetaIsBase) != 0
}

// IsBeaconPaymentItemName reports whether itemName is one of the 5 vanilla
// `#minecraft:beacon_payment_items` (iron_ingot, gold_ingot, emerald, diamond,
// netherite_ingot).
func IsBeaconPaymentItemName(itemName string) bool {
	switch canonicalBeaconResource(itemName) {
	case "minecraft:iron_ingot",
		"minecraft:gold_ingot",
		"minecraft:emerald",
		"minecraft:diamond",
		"minecraft:netherite_ingot":
		return true
	default:
		return false
	}
}

// IsBeaconPaymentItem reports whether stack is a valid beacon payment item.
func IsBeaconPaymentItem(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	return IsBeaconPaymentItemName(stack.ResolvedID())
}

// stainedGlassRGB maps stained glass / stained glass pane block names to their
// vanilla DyeColor textureDiffuseColors RGB values in [0, 1].
var stainedGlassRGB = map[string][3]float32{
	"minecraft:white_stained_glass":           {0.976, 1.000, 0.996},
	"minecraft:white_stained_glass_pane":      {0.976, 1.000, 0.996},
	"minecraft:orange_stained_glass":          {0.976, 0.502, 0.114},
	"minecraft:orange_stained_glass_pane":     {0.976, 0.502, 0.114},
	"minecraft:magenta_stained_glass":         {0.780, 0.306, 0.741},
	"minecraft:magenta_stained_glass_pane":    {0.780, 0.306, 0.741},
	"minecraft:light_blue_stained_glass":      {0.227, 0.702, 0.855},
	"minecraft:light_blue_stained_glass_pane": {0.227, 0.702, 0.855},
	"minecraft:yellow_stained_glass":          {0.996, 0.847, 0.239},
	"minecraft:yellow_stained_glass_pane":     {0.996, 0.847, 0.239},
	"minecraft:lime_stained_glass":            {0.502, 0.780, 0.122},
	"minecraft:lime_stained_glass_pane":       {0.502, 0.780, 0.122},
	"minecraft:pink_stained_glass":            {0.953, 0.545, 0.667},
	"minecraft:pink_stained_glass_pane":       {0.953, 0.545, 0.667},
	"minecraft:gray_stained_glass":            {0.278, 0.310, 0.322},
	"minecraft:gray_stained_glass_pane":       {0.278, 0.310, 0.322},
	"minecraft:light_gray_stained_glass":      {0.616, 0.616, 0.592},
	"minecraft:light_gray_stained_glass_pane": {0.616, 0.616, 0.592},
	"minecraft:cyan_stained_glass":            {0.086, 0.612, 0.612},
	"minecraft:cyan_stained_glass_pane":       {0.086, 0.612, 0.612},
	"minecraft:purple_stained_glass":          {0.537, 0.196, 0.722},
	"minecraft:purple_stained_glass_pane":     {0.537, 0.196, 0.722},
	"minecraft:blue_stained_glass":            {0.235, 0.267, 0.667},
	"minecraft:blue_stained_glass_pane":       {0.235, 0.267, 0.667},
	"minecraft:brown_stained_glass":           {0.514, 0.329, 0.196},
	"minecraft:brown_stained_glass_pane":      {0.514, 0.329, 0.196},
	"minecraft:green_stained_glass":           {0.369, 0.486, 0.086},
	"minecraft:green_stained_glass_pane":      {0.369, 0.486, 0.086},
	"minecraft:red_stained_glass":             {0.690, 0.180, 0.149},
	"minecraft:red_stained_glass_pane":        {0.690, 0.180, 0.149},
	"minecraft:black_stained_glass":           {0.114, 0.114, 0.129},
	"minecraft:black_stained_glass_pane":      {0.114, 0.114, 0.129},
}

// StainedGlassBeamColor returns the RGB beam color for a stained glass or
// stained glass pane block name, if applicable.
func StainedGlassBeamColor(blockName string) ([3]float32, bool) {
	col, ok := stainedGlassRGB[canonicalBeaconResource(blockName)]
	return col, ok
}

// IsBeaconBeamPassableBlockName reports whether a beacon beam can pass through
// blockName. In vanilla 26.1.2, air, glass, stained glass, glass panes, water,
// bedrock (for Nether ceiling parity), and non-occluding transparent blocks
// allow the beam through, whereas tinted_glass and opaque solid blocks block it.
func IsBeaconBeamPassableBlockName(blockName string) bool {
	name := canonicalBeaconResource(blockName)
	if name == "" || name == "minecraft:air" || name == "minecraft:cave_air" || name == "minecraft:void_air" {
		return true
	}
	if name == "minecraft:tinted_glass" {
		return false
	}
	if _, ok := stainedGlassRGB[name]; ok {
		return true
	}
	switch name {
	case "minecraft:glass",
		"minecraft:glass_pane",
		"minecraft:bedrock",
		"minecraft:water",
		"minecraft:bubble_column",
		"minecraft:iron_bars",
		"minecraft:chain",
		"minecraft:end_rod",
		"minecraft:lightning_rod",
		"minecraft:ladder",
		"minecraft:vine",
		"minecraft:scaffolding",
		"minecraft:torch",
		"minecraft:wall_torch",
		"minecraft:soul_torch",
		"minecraft:soul_wall_torch",
		"minecraft:redstone_torch",
		"minecraft:redstone_wall_torch",
		"minecraft:lever",
		"minecraft:redstone_wire",
		"minecraft:repeater",
		"minecraft:comparator",
		"minecraft:tripwire",
		"minecraft:tripwire_hook",
		"minecraft:conduit",
		"minecraft:beacon":
		return true
	}
	if strings.HasSuffix(name, "_carpet") ||
		strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_sign") ||
		strings.HasSuffix(name, "_button") ||
		strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_fence") ||
		strings.HasSuffix(name, "_fence_gate") ||
		strings.HasSuffix(name, "_wall") ||
		strings.HasSuffix(name, "_trapdoor") ||
		strings.HasSuffix(name, "_door") ||
		strings.HasSuffix(name, "_pane") {
		return true
	}
	return false
}

// IsBeaconBeamPassableBlockState reports whether state allows a beacon beam to pass.
func IsBeaconBeamPassableBlockState(state uint16) bool {
	if state == world.StateAir {
		return true
	}
	initBeaconLookupTables()
	return (beaconBlockMetaTable[state] & beaconMetaIsPassable) != 0
}

// ValidBeaconPrimaryEffectsForLevel returns the allowed primary effect IDs for
// a beacon of the given pyramid level (1..4).
func ValidBeaconPrimaryEffectsForLevel(level int) []string {
	if level < 1 {
		return nil
	}
	out := []string{EffectSpeed, EffectHaste}
	if level >= 2 {
		out = append(out, EffectResistance, EffectJumpBoost)
	}
	if level >= 3 {
		out = append(out, EffectStrength)
	}
	return out
}

// IsValidBeaconPrimaryEffect reports whether effectID is a valid primary beacon
// power at the given pyramid level (1..4). Empty string ("") is allowed when
// clearing/leaving primary unset.
func IsValidBeaconPrimaryEffect(level int, effectID string) bool {
	if effectID == "" {
		return true
	}
	if level < 1 {
		return false
	}
	id := fastBeaconEffectID(effectID)
	switch id {
	case EffectSpeed, EffectHaste:
		return level >= 1
	case EffectResistance, EffectJumpBoost:
		return level >= 2
	case EffectStrength:
		return level >= 3
	default:
		return false
	}
}

// IsValidBeaconSecondaryEffect reports whether secondaryID is a valid secondary
// beacon power at the given pyramid level and primaryID.
// At level 4, secondary may be EffectRegeneration ("minecraft:regeneration") or
// identical to a valid non-empty primaryID (upgrading primary to Level II).
func IsValidBeaconSecondaryEffect(level int, primaryID, secondaryID string) bool {
	if secondaryID == "" {
		return true
	}
	if level < BeaconMaxLevel {
		return false
	}
	sec := fastBeaconEffectID(secondaryID)
	if sec == EffectRegeneration {
		return true
	}
	prim := fastBeaconEffectID(primaryID)
	return prim != "" && IsValidBeaconPrimaryEffect(level, prim) && sec == prim
}

// --- Server-Side Beacon Registry, Persistence, Tick & Container UI ---

type beaconKey struct {
	dim     string
	x, y, z int
}

type beaconEntry struct {
	key beaconKey
	b   *BeaconBlockEntity
}

func compareBeaconKey(a, b beaconKey) int {
	if c := cmp.Compare(a.dim, b.dim); c != 0 {
		return c
	}
	if c := cmp.Compare(a.y, b.y); c != 0 {
		return c
	}
	if c := cmp.Compare(a.z, b.z); c != 0 {
		return c
	}
	return cmp.Compare(a.x, b.x)
}

func compareBeaconEntry(a, b beaconEntry) int {
	return compareBeaconKey(a.key, b.key)
}

type serverBeaconState struct {
	mu            sync.Mutex
	loaded        bool
	beacons       map[beaconKey]*BeaconBlockEntity
	cachedEntries []beaconEntry
	entriesGen    uint64
	cachedGen     uint64
}

func (bs *serverBeaconState) rebuildCachedEntriesLocked() {
	n := len(bs.beacons)
	if cap(bs.cachedEntries) < n {
		bs.cachedEntries = make([]beaconEntry, 0, n)
	} else {
		clear(bs.cachedEntries)
		bs.cachedEntries = bs.cachedEntries[:0]
	}
	for k, b := range bs.beacons {
		bs.cachedEntries = append(bs.cachedEntries, beaconEntry{key: k, b: b})
	}
	slices.SortFunc(bs.cachedEntries, compareBeaconEntry)
	bs.cachedGen = bs.entriesGen
}

var serverBeacons sync.Map // map[*Server]*serverBeaconState

func (s *Server) beaconState() *serverBeaconState {
	if v, ok := serverBeacons.Load(s); ok {
		return v.(*serverBeaconState)
	}
	actual, _ := serverBeacons.LoadOrStore(s, &serverBeaconState{
		beacons: make(map[beaconKey]*BeaconBlockEntity),
	})
	return actual.(*serverBeaconState)
}

func (s *Server) getOrCreateBeaconLocked(bs *serverBeaconState, dim string, x, y, z int) *BeaconBlockEntity {
	s.ensureBeaconsLoadedLocked(bs)
	normDim := fastNormalizeDim(dim)
	key := beaconKey{dim: normDim, x: x, y: y, z: z}
	b := bs.beacons[key]
	if b == nil {
		b = &BeaconBlockEntity{
			ID:        "minecraft:beacon",
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
		}
		bs.beacons[key] = b
		bs.entriesGen++
	}
	return b
}

// BeaconAtInDim returns a snapshot of the beacon block entity at (x, y, z) in dim.
func (s *Server) BeaconAtInDim(dim string, x, y, z int) (BeaconBlockEntity, bool) {
	if s == nil {
		return BeaconBlockEntity{}, false
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	b := bs.beacons[beaconKey{dim: normDim, x: x, y: y, z: z}]
	if b == nil {
		bs.mu.Unlock()
		cache := s.DimensionChunks(normDim)
		if cache != nil && IsBeaconBlock(cache.GetBlock(x, y, z)) {
			return BeaconBlockEntity{
				ID:        "minecraft:beacon",
				Dimension: normDim,
				X:         x,
				Y:         y,
				Z:         z,
			}, true
		}
		return BeaconBlockEntity{}, false
	}
	cp := b.Clone()
	bs.mu.Unlock()
	return cp, true
}

// BeaconAt returns a snapshot of the beacon block entity at (x, y, z) in the Overworld.
func (s *Server) BeaconAt(x, y, z int) (BeaconBlockEntity, bool) {
	return s.BeaconAtInDim(world.DimensionOverworld, x, y, z)
}

// SetBeaconState replaces or inserts the beacon block entity at (b.Dimension, b.X, b.Y, b.Z)
// and persists it.
func (s *Server) SetBeaconState(b BeaconBlockEntity) {
	if s == nil {
		return
	}
	cp := b.Clone()
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	bs.beacons[beaconKey{dim: cp.Dimension, x: cp.X, y: cp.Y, z: cp.Z}] = &cp
	bs.entriesGen++
	bs.mu.Unlock()
	s.syncShowcaseChunkInMemory(cp.Dimension, cp.X, cp.Z)
	_ = s.SaveBeacons()
}

// RemoveBeacon removes the beacon block entity at (x, y, z) in dim, closes any
// open BeaconMenu screens targeting it, and plays the deactivation sound if it
// was active.
func (s *Server) RemoveBeaconInDim(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	key := beaconKey{dim: normDim, x: x, y: y, z: z}
	prev := bs.beacons[key]
	if prev != nil {
		delete(bs.beacons, key)
		bs.entriesGen++
	}
	bs.mu.Unlock()

	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeBeacon &&
			open.BlockX == x && open.BlockY == y && open.BlockZ == z {
			_ = s.CloseContainer(sess, open.ContainerID, true)
		}
	}

	if prev != nil {
		s.syncShowcaseChunkInMemory(normDim, x, z)
		if prev.Levels > 0 {
			s.playBeaconSound(normDim, x, y, z, SoundBeaconDeactivate)
		}
		_ = s.SaveBeacons()
	}
}

// RemoveBeacon removes the beacon block entity at (x, y, z) in the Overworld.
func (s *Server) RemoveBeacon(x, y, z int) {
	s.RemoveBeaconInDim(world.DimensionOverworld, x, y, z)
}

// OnBeaconPlaced registers or updates a `minecraft:beacon` block entity at
// (dim, x, y, z) when placed by `builder` (optionally with `customName`),
// immediately evaluates its pyramid/beam state, and broadcasts its BE data.
func (s *Server) OnBeaconPlaced(builder *PlayerSession, dim string, x, y, z int, customName string) BeaconBlockEntity {
	if s == nil {
		return BeaconBlockEntity{}
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.beaconState()
	bs.mu.Lock()
	be := s.getOrCreateBeaconLocked(bs, normDim, x, y, z)
	if customName != "" {
		be.CustomName = customName
	}
	if builder != nil {
		be.LastBuilder = builder
	}
	bs.mu.Unlock()

	updated, _ := s.UpdateBeaconAtInDim(normDim, x, y, z, builder)
	s.BroadcastBeaconBlockEntityData(normDim, x, y, z)
	return updated
}

// HydrateChunkBeacons inspects all `world.StructureBlockEntity` entries on the
// loaded chunk (dim, cx, cz) and registers any `minecraft:beacon` block entities.
func (s *Server) HydrateChunkBeacons(dim string, cx, cz int32) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	sbes := cache.LoadedChunkStructureBlockEntities(cx, cz)
	if len(sbes) == 0 {
		return 0
	}
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	var hydrated [][3]int
	for _, sbe := range sbes {
		if canonicalBeaconResource(sbe.ID) != "minecraft:beacon" {
			continue
		}
		key := beaconKey{dim: normDim, x: sbe.X, y: sbe.Y, z: sbe.Z}
		if _, exists := bs.beacons[key]; exists {
			continue
		}
		be := &BeaconBlockEntity{
			ID:        "minecraft:beacon",
			Dimension: normDim,
			X:         sbe.X,
			Y:         sbe.Y,
			Z:         sbe.Z,
		}
		bs.beacons[key] = be
		bs.entriesGen++
		hydrated = append(hydrated, [3]int{sbe.X, sbe.Y, sbe.Z})
	}
	bs.mu.Unlock()

	for _, pos := range hydrated {
		s.UpdateBeaconAtInDim(normDim, pos[0], pos[1], pos[2], nil)
	}
	return len(hydrated)
}

func (s *Server) playBeaconSoundWithSessions(normDim string, x, y, z int, soundName string, sessions []*PlayerSession) {
	if s == nil || soundName == "" || len(sessions) == 0 {
		return
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	var pkt []byte

	for _, sess := range sessions {
		if sess == nil || sess.send == nil || fastNormalizeDim(sess.Dimension()) != normDim {
			continue
		}
		snap := sess.Snapshot()
		dx := snap.X - (float64(x) + 0.5)
		dz := snap.Z - (float64(z) + 0.5)
		if dx*dx+dz*dz <= 64*64 || (int32(int(math.Floor(snap.X))>>4) == cx && int32(int(math.Floor(snap.Z))>>4) == cz) {
			if pkt == nil {
				pkt = EncodeSoundPacket(soundName, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0)
			}
			_ = sess.send(PlaySoundPacketID, pkt)
		}
	}
}

func (s *Server) playBeaconSound(dim string, x, y, z int, soundName string) {
	if s == nil || soundName == "" || !s.hasConnectedPlayers() {
		return
	}
	normDim := fastNormalizeDim(dim)

	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	s.playBeaconSoundWithSessions(normDim, x, y, z, soundName, sessions)
}

func canonicalBeaconResource(id string) string {
	if id == "" {
		return ""
	}
	// Fast path: already canonical lowercase with namespace and no leading/trailing spaces.
	if len(id) > 10 && id[0] == 'm' && id[:10] == "minecraft:" {
		clean := true
		for i := 10; i < len(id); i++ {
			c := id[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' {
				clean = false
				break
			}
		}
		if clean {
			return id
		}
	}
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}
