// Dispenser and dropper block-entity state, constants, types, slot accessors,
// shulker-box inventory helpers, and comparator signal calculations.

package server

import (
	"math"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/world"
	"regionio/internal/worldgen"
)

// Dispenser and Dropper menu, slot, timing, and LevelEvent constants for Minecraft 26.1.2 (protocol 775).
const (
	// MenuTypeGeneric3x3 is BuiltInRegistries.MENU ID 6 (minecraft:generic_3x3)
	// used by both Dispenser and Dropper (9 container slots + 36 player slots).
	MenuTypeGeneric3x3 int32 = 6

	// DispenserSlotCount is the 3x3 inventory size (9 slots: 0..8) of a dispenser or dropper.
	DispenserSlotCount = 9
	// DispenserMenuSlotCount is the total number of slots in a generic_3x3 screen (9 + 27 + 9 = 45).
	DispenserMenuSlotCount = 45

	// DispenserRedstoneDelayTicks is the 4-game-tick (2 redstone tick) activation delay.
	DispenserRedstoneDelayTicks = world.DispenserTickDelay

	// Vanilla LevelEvent IDs for dispenser / dropper sounds and particles.
	LevelEventSoundDispense         int32 = 1000 // SOUND_DISPENSER_DISPENSE
	LevelEventSoundFailDispense     int32 = 1001 // SOUND_DISPENSER_FAIL
	LevelEventSoundLaunchProjectile int32 = 1002 // SOUND_DISPENSER_PROJECTILE_LAUNCH
	LevelEventSoundFireworkShoot    int32 = 1004 // SOUND_FIREWORK_SHOOT
	LevelEventSoundFireChargeShoot  int32 = 1018 // SOUND_BLAZE_FIREBALL
	LevelEventParticlesBoneMeal     int32 = 1505 // PARTICLES_PLANT_GROWTH
	LevelEventParticlesShootSmoke   int32 = 2000 // PARTICLES_SHOOT_SMOKE (data = 3D direction 0..5)
	LevelEventParticlesPotionSplash int32 = 2002 // PARTICLES_SPELL_POTION_SPLASH
	LevelEventParticlesWaxOn        int32 = 3003 // PARTICLES_AND_SOUND_WAX_ON

	// Default projectile launch parameters from ProjectileDispenseBehavior.
	DispenserDefaultProjectilePower       = 1.1
	DispenserDefaultProjectileUncertainty = 6.0
	DispenserPotionProjectilePower        = 0.55 // 1.1 * 0.5
	DispenserPotionProjectileUncertainty  = 3.0  // 6.0 * 0.5

	// Primed TNT default fuse duration (80 ticks = 4.0 seconds).
	DefaultPrimedTNTFuseTicks = 80
	// Primed TNT explosion radius (4.0 blocks).
	DefaultPrimedTNTExplosionRadius = 4.0

	// Tool max durabilities in vanilla 26.1.2 when used inside a dispenser.
	FlintAndSteelMaxDurability int32 = 64
	ShearsMaxDurability        int32 = 238
)

// Dispenser entity type identifiers for projectiles, vehicles, and primed TNT.
const (
	EntityTypeSpectralArrow    = "minecraft:spectral_arrow"
	EntityTypeSnowball         = "minecraft:snowball"
	EntityTypeEgg              = "minecraft:egg"
	EntityTypeSplashPotion     = "minecraft:splash_potion"
	EntityTypeLingeringPotion  = "minecraft:lingering_potion"
	EntityTypeExperienceBottle = "minecraft:experience_bottle"
	EntityTypeSmallFireball    = "minecraft:small_fireball"
	EntityTypeWindCharge       = "minecraft:wind_charge"
	EntityTypeTNT              = "minecraft:tnt"
	EntityTypeMinecart         = "minecraft:minecart"
	EntityTypeChestMinecart    = "minecraft:chest_minecart"
	EntityTypeFurnaceMinecart  = "minecraft:furnace_minecart"
	EntityTypeTNTMinecart      = "minecraft:tnt_minecart"
	EntityTypeHopperMinecart   = "minecraft:hopper_minecart"
	EntityTypeBoat             = "minecraft:oak_boat"
	EntityTypeChestBoat        = "minecraft:oak_chest_boat"
)

type dispenserBlockKey struct {
	dim     string
	x, y, z int
}

// DispenserBlockEntity stores the 9-slot inventory, LootTable/lock/CustomName,
// and per-slot 26.1.2 component metadata for a `minecraft:dispenser` or
// `minecraft:dropper` block entity.
type DispenserBlockEntity struct {
	Dimension        string
	X, Y, Z          int
	IsDropper        bool
	CustomName       string
	CustomNameTag    nbt.Tag
	Lock             string
	LockTag          nbt.Tag
	LootTable        string
	LootTableSeed    int64
	Slots            [DispenserSlotCount]world.ItemStack
	SlotMeta         [DispenserSlotCount]ItemMeta
	SlotPotions      [DispenserSlotCount]string
	SlotFireworks    [DispenserSlotCount]FireworksComponent
	SlotShulkerItems [DispenserSlotCount][ChestSlotCount]world.ItemStack
	SlotShulkerData  [DispenserSlotCount]*ShulkerBoxItemData
	SlotComponents   [DispenserSlotCount]*nbt.Compound
}

// Clone returns a deep copy of the DispenserBlockEntity.
func (be *DispenserBlockEntity) Clone() *DispenserBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	cp.CustomNameTag = world.CloneNBTTag(be.CustomNameTag)
	cp.LockTag = world.CloneNBTTag(be.LockTag)
	for i := 0; i < DispenserSlotCount; i++ {
		cp.SlotMeta[i] = be.SlotMeta[i].Clone()
		cp.SlotFireworks[i] = be.SlotFireworks[i].Clone()
		cp.SlotShulkerData[i] = be.SlotShulkerData[i].Clone()
		cp.SlotComponents[i] = world.CloneNBTCompound(be.SlotComponents[i])
	}
	return &cp
}

// DispenserProjectile tracks a projectile launched by a dispenser (arrow,
// tipped arrow, spectral arrow, snowball, egg, splash/lingering potion,
// experience bottle, small fireball, or wind charge).
type DispenserProjectile struct {
	EntityID   int32
	TypeName   string
	Dimension  string
	X, Y, Z    float64
	VX, VY, VZ float64
	PotionType string
	Spectral   bool
	BaseDamage float32
	TicksLived int
	MaxTicks   int
	Impacted   bool
}

// PrimedTNTState tracks a primed `minecraft:tnt` entity spawned by a dispenser,
// flint and steel, redstone, or explosion.
type PrimedTNTState struct {
	EntityID   int32
	Dimension  string
	X, Y, Z    float64
	VX, VY, VZ float64
	FuseTicks  int
	IgniterID  int32
}

// DropperContainerTransferFunc is an optional callback that Agent B can register
// to intercept or extend dropper-to-container item transfers.
type DropperContainerTransferFunc func(dim string, x, y, z int, facing string, stack world.ItemStack, meta ItemMeta, potionType string) (transferred bool)

type serverDispenserState struct {
	mu               sync.Mutex
	loadedStore      bool
	loadedChunk      map[storageChunkKey]bool
	blocks           map[dispenserBlockKey]*DispenserBlockEntity
	shulkerBoxes     map[dispenserBlockKey]*[ChestSlotCount]world.ItemStack
	mobEquipment     map[int32][EquipmentSlotCount]world.ItemStack
	horseArmor       map[int32]string
	wolfArmor        map[int32]world.ItemStack
	llamaCarpet      map[int32]string
	chestedAnimal    map[int32]bool
	projectiles      map[int32]*DispenserProjectile
	primedTNTs       map[int32]*PrimedTNTState
	customTransferFn DropperContainerTransferFunc
	rng              *rand.Rand
}

var serverDispensers sync.Map // map[*Server]*serverDispenserState

func (s *Server) dispenserState() *serverDispenserState {
	if v, ok := serverDispensers.Load(s); ok {
		return v.(*serverDispenserState)
	}
	actual, _ := serverDispensers.LoadOrStore(s, &serverDispenserState{
		loadedChunk:   make(map[storageChunkKey]bool),
		blocks:        make(map[dispenserBlockKey]*DispenserBlockEntity),
		shulkerBoxes:  make(map[dispenserBlockKey]*[ChestSlotCount]world.ItemStack),
		mobEquipment:  make(map[int32][EquipmentSlotCount]world.ItemStack),
		horseArmor:    make(map[int32]string),
		wolfArmor:     make(map[int32]world.ItemStack),
		llamaCarpet:   make(map[int32]string),
		chestedAnimal: make(map[int32]bool),
		projectiles:   make(map[int32]*DispenserProjectile),
		primedTNTs:    make(map[int32]*PrimedTNTState),
		rng:           rand.New(rand.NewSource(time.Now().UnixNano())),
	})
	return actual.(*serverDispenserState)
}

// IsDispenserOrDropperBlockEntityID reports whether id is `minecraft:dispenser`
// or `minecraft:dropper`.
func IsDispenserOrDropperBlockEntityID(id string) bool {
	switch canonicalResourceName(id) {
	case "minecraft:dispenser", "minecraft:dropper":
		return true
	default:
		return false
	}
}

func (s *Server) ensureDispensersLoadedLocked(ds *serverDispenserState) {
	if ds.loadedStore {
		return
	}
	ds.loadedStore = true
	if s == nil {
		return
	}
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		var store *world.Store
		if dim == world.DimensionOverworld {
			store = s.activeFurnaceStore()
		}
		if store == nil {
			if cache := s.loadedDimensionCache(dim); cache != nil {
				store = cache.Store()
			}
		}
		if store == nil {
			continue
		}
		comps, err := store.LoadAllBlockEntities(IsDispenserOrDropperBlockEntityID)
		if err != nil {
			continue
		}
		for _, comp := range comps {
			be, ok := DecodeDispenserBlockEntityNBT(comp, dim)
			if !ok || be == nil {
				continue
			}
			key := dispenserBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}
			if _, exists := ds.blocks[key]; !exists {
				ds.blocks[key] = be
			}
			ds.loadedChunk[storageChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
		}
	}
}

func (s *Server) ensureChunkDispensersLoadedLocked(ds *serverDispenserState, dim string, cx, cz int32) {
	s.ensureDispensersLoadedLocked(ds)
	normDim := normalizeDispenserDim(dim)
	ck := storageChunkKey{dim: normDim, cx: cx, cz: cz}
	if ds.loadedChunk[ck] {
		return
	}
	ds.loadedChunk[ck] = true
	if s == nil {
		return
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	if comps, err := cache.LoadChunkBlockEntities(cx, cz, IsDispenserOrDropperBlockEntityID); err == nil {
		for _, comp := range comps {
			be, ok := DecodeDispenserBlockEntityNBT(comp, normDim)
			if !ok || be == nil {
				continue
			}
			key := dispenserBlockKey{dim: normDim, x: be.X, y: be.Y, z: be.Z}
			if _, exists := ds.blocks[key]; !exists {
				ds.blocks[key] = be
			}
		}
	}
	// Hydrate any worldgen StructureBlockEntity (`minecraft:dispenser` / `minecraft:dropper`)
	// without unpacking its LootTable yet so LootTable/LootTableSeed survive until first access.
	for _, sbe := range cache.LoadedChunkStructureBlockEntities(cx, cz) {
		if !IsDispenserOrDropperBlockEntityID(sbe.ID) {
			continue
		}
		key := dispenserBlockKey{dim: normDim, x: sbe.X, y: sbe.Y, z: sbe.Z}
		if _, exists := ds.blocks[key]; exists {
			continue
		}
		be := &DispenserBlockEntity{
			Dimension:     normDim,
			X:             sbe.X,
			Y:             sbe.Y,
			Z:             sbe.Z,
			IsDropper:     canonicalResourceName(sbe.ID) == "minecraft:dropper",
			LootTable:     canonicalResourceName(sbe.LootTable),
			LootTableSeed: sbe.LootTableSeed,
		}
		if sbe.LootTable == "" {
			_ = DefaultRecipeBook()
			for _, it := range sbe.Items {
				if it.Slot < 0 || int(it.Slot) >= DispenserSlotCount || it.ItemID == "" || it.Count <= 0 {
					continue
				}
				be.Slots[it.Slot] = world.NewNamedItemStack(it.ItemID, int32(it.Count))
				if it.PotionID != "" {
					be.SlotPotions[it.Slot] = strings.TrimPrefix(canonicalResourceName(it.PotionID), "minecraft:")
				}
			}
		}
		ds.blocks[key] = be
	}
}

func (s *Server) unpackDispenserLootTableLocked(be *DispenserBlockEntity) bool {
	if be == nil || be.LootTable == "" {
		return false
	}
	lootTable := be.LootTable
	seed := be.LootTableSeed
	be.LootTable = ""
	be.LootTableSeed = 0
	if seed == 0 {
		seed = (int64(be.X)&0x3FFFFFF)<<38 | (int64(be.Y) & 0xFFF) | ((int64(be.Z) & 0x3FFFFFF) << 12)
		if s != nil && s.cfg.WorldSeed != 0 {
			seed ^= s.cfg.WorldSeed
		}
	}
	_ = DefaultRecipeBook()
	if reg, err := worldgen.LoadLootAndSpawnerRegistry(); err == nil && reg != nil {
		items := reg.FillContainer(lootTable, seed, DispenserSlotCount)
		for _, it := range items {
			if it.Slot < 0 || int(it.Slot) >= DispenserSlotCount || it.ItemID == "" || it.Count <= 0 {
				continue
			}
			be.Slots[it.Slot] = world.NewNamedItemStack(it.ItemID, int32(it.Count))
			if it.PotionID != "" {
				be.SlotPotions[it.Slot] = strings.TrimPrefix(canonicalResourceName(it.PotionID), "minecraft:")
			}
		}
	}
	return true
}

func (s *Server) dispenserSlotShulkerDataLocked(be *DispenserBlockEntity, slot int) *ShulkerBoxItemData {
	if be == nil || slot < 0 || slot >= DispenserSlotCount {
		return nil
	}
	if be.SlotShulkerData[slot] != nil && !be.SlotShulkerData[slot].IsEmpty() {
		return be.SlotShulkerData[slot].Clone()
	}
	hasLegacy := false
	for i := 0; i < ChestSlotCount; i++ {
		if !be.SlotShulkerItems[slot][i].IsEmpty() && be.SlotShulkerItems[slot][i].Count > 0 {
			hasLegacy = true
			break
		}
	}
	if !hasLegacy && be.SlotMeta[slot].CustomName == "" {
		return nil
	}
	return &ShulkerBoxItemData{
		Slots:      be.SlotShulkerItems[slot],
		CustomName: be.SlotMeta[slot].CustomName,
	}
}

func normalizeDispenserDim(dim string) string {
	if dim == "" {
		return world.DimensionOverworld
	}
	return world.NormalizeDimension(dim)
}

// IsDispenserBlock reports whether state is `minecraft:dispenser`.
func IsDispenserBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:dispenser"
}

// IsDropperBlock reports whether state is `minecraft:dropper`.
func IsDropperBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:dropper"
}

// IsDispenserOrDropperBlock reports whether state is `minecraft:dispenser` or `minecraft:dropper`.
func IsDispenserOrDropperBlock(state uint16) bool {
	name := world.BlockName(state)
	return name == "minecraft:dispenser" || name == "minecraft:dropper"
}

// IsShulkerBoxItemOrBlock reports whether name is `minecraft:shulker_box` or any
// of the 16 dyed `minecraft:<color>_shulker_box` variants.
func IsShulkerBoxItemOrBlock(name string) bool {
	norm := canonicalResourceName(name)
	if norm == "minecraft:shulker_box" {
		return true
	}
	return strings.HasPrefix(norm, "minecraft:") && strings.HasSuffix(norm, "_shulker_box")
}

func (s *Server) getOrCreateDispenserLocked(ds *serverDispenserState, dim string, x, y, z int) *DispenserBlockEntity {
	normDim := normalizeDispenserDim(dim)
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	key := dispenserBlockKey{dim: normDim, x: x, y: y, z: z}
	if be, ok := ds.blocks[key]; ok && be != nil {
		if cache := s.DimensionChunks(normDim); cache != nil {
			bn := world.BlockName(cache.GetBlock(x, y, z))
			if bn == "minecraft:dropper" {
				be.IsDropper = true
			} else if bn == "minecraft:dispenser" {
				be.IsDropper = false
			}
		}
		return be
	}
	isDropper := false
	if cache := s.DimensionChunks(normDim); cache != nil {
		if world.BlockName(cache.GetBlock(x, y, z)) == "minecraft:dropper" {
			isDropper = true
		}
	}
	be := &DispenserBlockEntity{
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		IsDropper: isDropper,
	}
	ds.blocks[key] = be
	return be
}

// DispenserAt returns a snapshot of the DispenserBlockEntity at (dim, x, y, z)
// WITHOUT unpacking its LootTable.
func (s *Server) DispenserAt(dim string, x, y, z int) (DispenserBlockEntity, bool) {
	if s == nil {
		return DispenserBlockEntity{}, false
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be, ok := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if !ok || be == nil {
		return DispenserBlockEntity{}, false
	}
	cp := be.Clone()
	return *cp, true
}

// DispenserSlotsInDimension returns the 9 inventory slots of the dispenser or
// dropper at (dim, x, y, z), unpacking any pending LootTable on first access.
func (s *Server) DispenserSlotsInDimension(dim string, x, y, z int) [DispenserSlotCount]world.ItemStack {
	if s == nil {
		return [DispenserSlotCount]world.ItemStack{}
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		ds.mu.Unlock()
		return [DispenserSlotCount]world.ItemStack{}
	}
	unpacked := s.unpackDispenserLootTableLocked(be)
	slots := be.Slots
	ds.mu.Unlock()
	if unpacked {
		_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	}
	return slots
}

// DispenserSlots returns the 9 inventory slots of the dispenser or dropper at
// (x, y, z) in the Overworld.
func (s *Server) DispenserSlots(x, y, z int) [DispenserSlotCount]world.ItemStack {
	return s.DispenserSlotsInDimension(world.DimensionOverworld, x, y, z)
}

// DispenserSlotPotion returns the potion ID stored on slot (0..8) of the
// dispenser/dropper at (dim, x, y, z).
func (s *Server) DispenserSlotPotion(dim string, x, y, z, slot int) string {
	if s == nil || slot < 0 || slot >= DispenserSlotCount {
		return ""
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		ds.mu.Unlock()
		return ""
	}
	_ = s.unpackDispenserLootTableLocked(be)
	pot := be.SlotPotions[slot]
	ds.mu.Unlock()
	return pot
}

// DispenserSlotMeta returns the ItemMeta stored on slot (0..8) of the
// dispenser/dropper at (dim, x, y, z).
func (s *Server) DispenserSlotMeta(dim string, x, y, z, slot int) ItemMeta {
	if s == nil || slot < 0 || slot >= DispenserSlotCount {
		return ItemMeta{}
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		ds.mu.Unlock()
		return ItemMeta{}
	}
	_ = s.unpackDispenserLootTableLocked(be)
	meta := be.SlotMeta[slot].Clone()
	ds.mu.Unlock()
	return meta
}

// SetDispenserSlotInDimension sets slot (0..8) of the dispenser/dropper at
// (dim, x, y, z) and refreshes adjacent redstone comparators.
func (s *Server) SetDispenserSlotInDimension(dim string, x, y, z, slot int, stack world.ItemStack) bool {
	return s.SetDispenserSlotFull(dim, x, y, z, slot, stack, ItemMeta{}, "", FireworksComponent{})
}

// SetDispenserSlot sets slot (0..8) of the dispenser/dropper at (x, y, z) in
// the Overworld.
func (s *Server) SetDispenserSlot(x, y, z, slot int, stack world.ItemStack) bool {
	return s.SetDispenserSlotInDimension(world.DimensionOverworld, x, y, z, slot, stack)
}

// SetDispenserSlotWithPotion sets slot (0..8) of the dispenser/dropper at
// (dim, x, y, z) along with its potion ID (for potions, splash/lingering
// potions, or tipped arrows).
func (s *Server) SetDispenserSlotWithPotion(dim string, x, y, z, slot int, stack world.ItemStack, potionType string) bool {
	return s.SetDispenserSlotFull(dim, x, y, z, slot, stack, ItemMeta{}, potionType, FireworksComponent{})
}

// SetDispenserSlotWithMeta sets slot (0..8) of the dispenser/dropper at
// (dim, x, y, z) along with its ItemMeta (durability damage, enchantments, custom name).
func (s *Server) SetDispenserSlotWithMeta(dim string, x, y, z, slot int, stack world.ItemStack, meta ItemMeta) bool {
	return s.SetDispenserSlotFull(dim, x, y, z, slot, stack, meta, "", FireworksComponent{})
}

// SetDispenserSlotWithFirework sets slot (0..8) of the dispenser/dropper at
// (dim, x, y, z) along with its firework flight duration and explosions.
func (s *Server) SetDispenserSlotWithFirework(dim string, x, y, z, slot int, stack world.ItemStack, fw FireworksComponent) bool {
	return s.SetDispenserSlotFull(dim, x, y, z, slot, stack, ItemMeta{}, "", fw)
}

// SetDispenserSlotShulkerItems attaches 27-slot shulker box contents to slot
// (0..8) of the dispenser/dropper at (dim, x, y, z).
func (s *Server) SetDispenserSlotShulkerItems(dim string, x, y, z, slot int, items [ChestSlotCount]world.ItemStack) bool {
	if s == nil || slot < 0 || slot >= DispenserSlotCount {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	be := s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
	_ = s.unpackDispenserLootTableLocked(be)
	be.SlotShulkerItems[slot] = items
	if be.SlotShulkerData[slot] == nil {
		be.SlotShulkerData[slot] = &ShulkerBoxItemData{}
	}
	be.SlotShulkerData[slot].Slots = items
	ds.mu.Unlock()
	_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	return true
}

// SetDispenserSlotFull sets slot (0..8) of the dispenser/dropper at (dim, x, y, z)
// with full metadata and updates comparators.
func (s *Server) SetDispenserSlotFull(
	dim string,
	x, y, z, slot int,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
	fw FireworksComponent,
) bool {
	if s == nil || slot < 0 || slot >= DispenserSlotCount {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	be := s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
	_ = s.unpackDispenserLootTableLocked(be)
	if stack.IsEmpty() {
		be.Slots[slot] = world.ItemStack{}
		be.SlotMeta[slot] = ItemMeta{}
		be.SlotPotions[slot] = ""
		be.SlotFireworks[slot] = FireworksComponent{}
		be.SlotShulkerItems[slot] = [ChestSlotCount]world.ItemStack{}
		be.SlotShulkerData[slot] = nil
		be.SlotComponents[slot] = nil
	} else {
		normStack := world.NewItemStack(stack.ResolvedItemID(), stack.Count)
		if normStack.IsEmpty() {
			normStack = world.NewNamedItemStack(stack.ResolvedID(), stack.Count)
		}
		be.Slots[slot] = normStack
		be.SlotMeta[slot] = meta.Clone()
		be.SlotPotions[slot] = potionType
		be.SlotFireworks[slot] = fw.Clone()
	}
	ds.mu.Unlock()

	_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
	return true
}

func (s *Server) updateDispenserComparatorsAndBroadcast(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return
	}
	res := cache.UpdateComparatorsAround(x, y, z)
	if len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
	}
}

// DropDispenserContentsInDimension removes the dispenser/dropper block entity
// at (dim, x, y, z) and drops all non-empty slot contents into the world.
func (s *Server) DropDispenserContentsInDimension(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	key := dispenserBlockKey{dim: normDim, x: x, y: y, z: z}
	be := ds.blocks[key]
	if be != nil {
		_ = s.unpackDispenserLootTableLocked(be)
	}
	delete(ds.blocks, key)
	ds.mu.Unlock()

	if cache := s.DimensionChunks(normDim); cache != nil {
		cache.RemoveStructureBlockEntity(x, y, z)
	}
	_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	if be == nil {
		return
	}
	for i := 0; i < DispenserSlotCount; i++ {
		if !be.Slots[i].IsEmpty() && be.Slots[i].Count > 0 {
			entID, _ := s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, be.Slots[i])
			if entID > 0 {
				if !be.SlotMeta[i].IsEmpty() {
					ft := s.fishingTracker()
					ft.mu.Lock()
					ft.droppedMeta[entID] = be.SlotMeta[i].Clone()
					ft.mu.Unlock()
				}
				if be.SlotPotions[i] != "" && IsPotionOrTippedArrowItem(be.Slots[i]) {
					s.AssociateDroppedPotionEntity(entID, be.SlotPotions[i])
				}
				if shData := s.dispenserSlotShulkerDataLocked(be, i); shData != nil && IsShulkerBoxItemOrBlock(be.Slots[i].ResolvedID()) {
					s.AssociateDroppedShulkerBoxEntity(entID, shData)
				}
			}
		}
	}
	s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
}

// DropDispenserContents removes the dispenser/dropper block entity at (x, y, z)
// in the Overworld and drops all non-empty slot contents.
func (s *Server) DropDispenserContents(x, y, z int) {
	s.DropDispenserContentsInDimension(world.DimensionOverworld, x, y, z)
}

// ShulkerBoxSlots returns the 27 inventory slots stored in a placed shulker box
// block entity at (dim, x, y, z).
func (s *Server) ShulkerBoxSlots(dim string, x, y, z int) [ChestSlotCount]world.ItemStack {
	if s == nil {
		return [ChestSlotCount]world.ItemStack{}
	}
	normDim := normalizeDispenserDim(dim)
	slots := s.ChestSlotsInDim(normDim, x, y, z)
	for i := 0; i < ChestSlotCount; i++ {
		if !slots[i].IsEmpty() {
			return slots
		}
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	arr := ds.shulkerBoxes[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	ds.mu.Unlock()
	if arr != nil {
		return *arr
	}
	return slots
}

// SetShulkerBoxSlots stores the 27-slot inventory for a placed shulker box
// block entity at (dim, x, y, z).
func (s *Server) SetShulkerBoxSlots(dim string, x, y, z int, slots [ChestSlotCount]world.ItemStack) {
	if s == nil {
		return
	}
	normDim := normalizeDispenserDim(dim)
	ss := s.storageState()
	ss.mu.Lock()
	be := s.getOrCreateStorageLocked(ss, normDim, x, y, z, "minecraft:shulker_box")
	be.ID = "minecraft:shulker_box"
	be.LootTable = ""
	be.LootTableSeed = 0
	be.Slots = slots
	for i := 0; i < ChestSlotCount; i++ {
		if slots[i].IsEmpty() || slots[i].Count <= 0 {
			be.SlotMeta[i] = ItemMeta{}
			be.SlotPotions[i] = ""
			be.SlotShulker[i] = nil
			be.SlotComponents[i] = nil
		}
	}
	ss.mu.Unlock()
	s.notifyStorageComparators(normDim, x, y, z)
}

// DispenserComparatorSignalAt returns the vanilla redstone comparator signal
// (0..15) for a dispenser or dropper at (dim, x, y, z), matching
// AbstractContainerMenu.getRedstoneSignalFromContainer over 9 slots.
func (s *Server) DispenserComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	if cache := s.DimensionChunks(normDim); cache != nil {
		if !IsDispenserOrDropperBlock(cache.GetBlock(x, y, z)) {
			return 0
		}
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		ds.mu.Unlock()
		return 0
	}
	unpacked := s.unpackDispenserLootTableLocked(be)
	slots := be.Slots
	ds.mu.Unlock()
	if unpacked {
		_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	}
	return CalculateContainerComparatorSignal(slots[:])
}

// ContainerComparatorSignalAt returns the redstone comparator signal (0..15)
// for a chest, trapped_chest, barrel, shulker_box, or furnace/blast_furnace/smoker
// at (dim, x, y, z).
func (s *Server) ContainerComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	state := cache.GetBlock(x, y, z)
	name := world.BlockName(state)
	switch {
	case IsChestBlock(state) || world.IsCopperChestBlock(state):
		if px, py, pz, thisFirst, ok := cache.DoubleChestPartnerAt(x, y, z); ok {
			thisSlots := s.ChestSlotsInDim(normDim, x, y, z)
			partnerSlots := s.ChestSlotsInDim(normDim, px, py, pz)
			var combined [ChestSlotCount * 2]world.ItemStack
			if thisFirst {
				copy(combined[0:ChestSlotCount], thisSlots[:])
				copy(combined[ChestSlotCount:ChestSlotCount*2], partnerSlots[:])
			} else {
				copy(combined[0:ChestSlotCount], partnerSlots[:])
				copy(combined[ChestSlotCount:ChestSlotCount*2], thisSlots[:])
			}
			return CalculateContainerComparatorSignal(combined[:])
		}
		slots := s.ChestSlotsInDim(normDim, x, y, z)
		return CalculateContainerComparatorSignal(slots[:])
	case name == "minecraft:barrel":
		slots := s.ChestSlotsInDim(normDim, x, y, z)
		return CalculateContainerComparatorSignal(slots[:])
	case IsShulkerBoxItemOrBlock(name):
		slots := s.ShulkerBoxSlots(normDim, x, y, z)
		return CalculateContainerComparatorSignal(slots[:])
	case name == "minecraft:beehive", name == "minecraft:bee_nest":
		return BeehiveHoneyLevelState(state)
	case IsFurnaceBlock(state):
		slots := s.FurnaceSlots(x, y, z)
		return CalculateContainerComparatorSignal(slots[:])
	case name == "minecraft:hopper":
		return s.HopperComparatorSignalAt(normDim, x, y, z)
	case name == "minecraft:chiseled_bookshelf":
		return s.ChiseledBookshelfComparatorSignalAt(normDim, x, y, z)
	case name == "minecraft:crafter":
		return s.CrafterComparatorSignalAt(normDim, x, y, z)
	default:
		return 0
	}
}

// CalculateContainerComparatorSignal computes the vanilla comparator analog
// output (0..15) for a container slice using
// floor(sum(count / maxStackSize) / len(slots) * 14) + 1 when non-empty.
func CalculateContainerComparatorSignal(slots []world.ItemStack) int {
	if len(slots) == 0 {
		return 0
	}
	var sum float64
	nonEmpty := false
	for _, st := range slots {
		if st.IsEmpty() || st.Count <= 0 {
			continue
		}
		nonEmpty = true
		maxStack := DispenserItemMaxStackSize(st)
		if maxStack <= 0 {
			maxStack = 64
		}
		frac := float64(st.Count) / float64(maxStack)
		if frac > 1.0 {
			frac = 1.0
		}
		sum += frac
	}
	if !nonEmpty {
		return 0
	}
	sig := int(math.Floor((sum/float64(len(slots)))*14.0)) + 1
	if sig > 15 {
		sig = 15
	}
	return sig
}

// RefreshItemFrameComparators binds comparator signal providers for the item
// frame's dimension and updates any redstone comparators reading either the
// item frame's cell or its supporting block, returning all resulting block changes.
func (s *Server) RefreshItemFrameComparators(entityID int32) world.BlockUpdateResult {
	var out world.BlockUpdateResult
	if s == nil {
		return out
	}
	st, ok := s.ItemFrameState(entityID)
	if !ok {
		return out
	}
	normDim := normalizeDispenserDim(st.Dimension)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return out
	}
	res1 := cache.UpdateComparatorsAround(st.BlockX, st.BlockY, st.BlockZ)
	out.Changes = append(out.Changes, res1.Changes...)
	out.LightChanged = append(out.LightChanged, res1.LightChanged...)

	dx, dy, dz := DirectionOffset(st.Direction)
	supX, supY, supZ := st.BlockX-dx, st.BlockY-dy, st.BlockZ-dz
	res2 := cache.UpdateComparatorsAround(supX, supY, supZ)
	out.Changes = append(out.Changes, res2.Changes...)
	out.LightChanged = append(out.LightChanged, res2.LightChanged...)

	if len(out.Changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, out.Changes, out.LightChanged)
	}
	return out
}

// DispenserItemMaxStackSize returns the vanilla maximum stack size (1, 16, or 64)
// for stack.
func DispenserItemMaxStackSize(stack world.ItemStack) int32 {
	if stack.IsEmpty() {
		return 64
	}
	id := canonicalResourceName(stack.ResolvedID())
	switch id {
	case "minecraft:snowball", "minecraft:egg", "minecraft:blue_egg", "minecraft:brown_egg",
		"minecraft:ender_pearl", "minecraft:Bucket", "minecraft:bucket", "minecraft:honey_bottle",
		"minecraft:wind_charge", "minecraft:armor_stand":
		return 16
	case "minecraft:water_bucket", "minecraft:lava_bucket", "minecraft:powder_snow_bucket",
		"minecraft:milk_bucket", "minecraft:cod_bucket", "minecraft:salmon_bucket",
		"minecraft:tropical_fish_bucket", "minecraft:pufferfish_bucket",
		"minecraft:axolotl_bucket", "minecraft:tadpole_bucket",
		"minecraft:potion", "minecraft:splash_potion", "minecraft:lingering_potion",
		"minecraft:flint_and_steel", "minecraft:shears", "minecraft:brush", "minecraft:saddle",
		"minecraft:elytra", "minecraft:shield", "minecraft:carved_pumpkin",
		"minecraft:leather_horse_armor", "minecraft:iron_horse_armor",
		"minecraft:golden_horse_armor", "minecraft:diamond_horse_armor",
		"minecraft:copper_horse_armor",
		"minecraft:wolf_armor", "minecraft:trident", "minecraft:mace", "minecraft:bow", "minecraft:crossbow",
		"minecraft:fishing_rod", "minecraft:carrot_on_a_stick", "minecraft:warped_fungus_on_a_stick",
		"minecraft:minecart", "minecraft:chest_minecart", "minecraft:furnace_minecart",
		"minecraft:tnt_minecart", "minecraft:hopper_minecart", "minecraft:command_block_minecart":
		if id == "minecraft:carved_pumpkin" {
			return 64
		}
		return 1
	}
	if strings.HasSuffix(id, "_boat") || strings.HasSuffix(id, "_raft") ||
		strings.HasSuffix(id, "_helmet") || strings.HasSuffix(id, "_chestplate") ||
		strings.HasSuffix(id, "_leggings") || strings.HasSuffix(id, "_boots") ||
		strings.HasSuffix(id, "_sword") || strings.HasSuffix(id, "_pickaxe") ||
		strings.HasSuffix(id, "_axe") || strings.HasSuffix(id, "_shovel") ||
		strings.HasSuffix(id, "_hoe") || strings.HasSuffix(id, "_spear") ||
		strings.HasSuffix(id, "_nautilus_armor") || strings.HasSuffix(id, "_harness") ||
		IsShulkerBoxItemOrBlock(id) || IsMusicDiscItem(stack) {
		return 1
	}
	if strings.HasSuffix(id, "_banner") || strings.HasSuffix(id, "_sign") {
		return 16
	}
	return 64
}

func init() {
	// Ensure strconv is referenced if needed.
	_ = strconv.Itoa
}
