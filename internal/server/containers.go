// Core container types, window/menu constants, storage and per-player container
// state trackers, block interactions, open/close lifecycle, viewer counts, and
// carried-book state.

package server

import (
	"errors"
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// MenuType registry IDs in BuiltInRegistries.MENU (protocol 775 / 26.1.2).
const (
	MenuTypeHorse        int32 = -2 // Equine/llama inventory screen (opened via PlayHorseScreenOpen 0x29)
	MenuTypeGeneric9x3   int32 = 2  // Single chest / barrel / ender chest (27 chest slots + 36 player slots)
	MenuTypeGeneric9x6   int32 = 5  // Double chest (54 chest slots + 36 player slots)
	MenuTypeAnvil        int32 = 8  // Anvil (2 input + 1 result + 36 player slots)
	MenuTypeBlastFurnace int32 = 10 // Blast furnace (3 furnace slots + 36 player slots)
	MenuTypeCrafting     int32 = 12 // Crafting table (1 result + 9 grid + 36 player slots)
	MenuTypeEnchantment  int32 = 13 // Enchanting table (2 input + 36 player slots)
	MenuTypeFurnace      int32 = 14 // Furnace (3 furnace slots + 36 player slots)
	MenuTypeGrindstone   int32 = 15 // Grindstone (2 input + 1 result + 36 player slots)
	MenuTypeHopper       int32 = 16 // Hopper / Hopper Minecart (5 hopper slots + 36 player slots)
	MenuTypeSmoker       int32 = 22 // Smoker (3 furnace slots + 36 player slots)
)

// ContainerInput click mode IDs in ServerboundContainerClickPacket (protocol 775).
const (
	ContainerInputPickup     int32 = 0
	ContainerInputQuickMove  int32 = 1
	ContainerInputSwap       int32 = 2
	ContainerInputClone      int32 = 3
	ContainerInputThrow      int32 = 4
	ContainerInputQuickCraft int32 = 5
	ContainerInputPickupAll  int32 = 6
)

// Container slot layout constants.
const (
	ChestSlotCount           = 27
	ChestMenuSlotCount       = 63 // 27 chest + 27 main inventory + 9 hotbar
	DoubleChestSlotCount     = 54
	DoubleChestMenuSlotCount = 90 // 54 chest + 27 main inventory + 9 hotbar
	HopperSlotCount          = 5
	HopperMenuSlotCount      = 41 // 5 hopper + 27 main inventory + 9 hotbar
	CraftingGridSlotCount    = 9
	CraftingMenuSlotCount    = 46 // 1 result + 9 grid + 27 main inventory + 9 hotbar
	FurnaceSlotCount         = world.FurnaceSlotCount
	FurnaceMenuSlotCount     = 39 // 3 furnace + 27 main inventory + 9 hotbar
)

// OpenContainerState represents the currently open screen on a PlayerSession.
type OpenContainerState struct {
	ContainerID     int32
	MenuType        int32
	Dimension       string
	BlockX          int
	BlockY          int
	BlockZ          int
	PartnerX        int
	PartnerY        int
	PartnerZ        int
	HasPartner      bool
	IsEnderChest    bool
	IsBarrel        bool
	VehicleEntityID int32
	Crafting        [CraftingGridSlotCount]world.ItemStack
	CraftingSlots   [CraftingGridSlotCount]containerSlotData
	CraftingStars   [CraftingGridSlotCount]FireworkExplosion
	CraftingPotions [CraftingGridSlotCount]string
	Result          world.ItemStack
	EnchantSlots    [2]world.ItemStack
	CombinerInputs  [2]world.ItemStack
	AnvilRename     string
	EnchantCosts    [3]int16
	EnchantClues    [3]int16
	LevelClues      [3]int16
	AnvilCost       int16
}

type chestKey struct {
	x, y, z int
}

type serverChestState struct {
	mu     sync.Mutex
	chests map[chestKey]*[ChestSlotCount]world.ItemStack
}

// QuickCraft (drag mode 5) type and header constants matching AbstractContainerMenu.
const (
	QuickCraftTypeCharitable int8 = 0 // Left-drag: split carried stack evenly across dragged slots
	QuickCraftTypeGreedy     int8 = 1 // Right-drag: place 1 item per dragged slot
	QuickCraftTypeClone      int8 = 2 // Middle-drag (Creative): place max-stack clone per dragged slot

	QuickCraftHeaderStart    int8 = 0 // Start drag
	QuickCraftHeaderContinue int8 = 1 // Add slot to drag
	QuickCraftHeaderEnd      int8 = 2 // End drag and distribute items
)

type playerContainerTracker struct {
	syncMu            sync.Mutex // serializes outbound container state/slot sync per session; always acquire before mu
	mu                sync.Mutex
	nextWindow        int32
	carried           world.ItemStack
	open              *OpenContainerState
	invCraft          [4]world.ItemStack
	invCraftStars     [4]FireworkExplosion
	invResult         world.ItemStack
	enderChest        [ChestSlotCount]world.ItemStack
	dragStatus        int8
	dragType          int8
	dragSlots         []int
	remoteContainerID int32
	remoteSlots       []HashedStack
	remoteCarried     HashedStack
	hasRemoteCarried  bool
}

var (
	serverChests     sync.Map // map[*Server]*serverChestState
	playerContainers sync.Map // map[*PlayerSession]*playerContainerTracker
)

func (s *Server) chestState() *serverChestState {
	if v, ok := serverChests.Load(s); ok {
		return v.(*serverChestState)
	}
	actual, _ := serverChests.LoadOrStore(s, &serverChestState{
		chests: make(map[chestKey]*[ChestSlotCount]world.ItemStack),
	})
	return actual.(*serverChestState)
}

func getContainerTracker(session *PlayerSession) *playerContainerTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerContainers.Load(session); ok {
		return v.(*playerContainerTracker)
	}
	actual, _ := playerContainers.LoadOrStore(session, &playerContainerTracker{})
	return actual.(*playerContainerTracker)
}

// OpenContainer returns a snapshot of the player's currently open container,
// or nil if only the default player inventory (container ID 0) is active.
func (session *PlayerSession) OpenContainer() *OpenContainerState {
	if session == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.open == nil {
		return nil
	}
	cp := *tr.open
	return &cp
}

// CarriedItem returns the item stack currently held on the player's cursor.
func (session *PlayerSession) CarriedItem() world.ItemStack {
	if session == nil {
		return world.ItemStack{}
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.carried
}

// SetCarriedItem sets the item stack currently held on the player's cursor.
func (session *PlayerSession) SetCarriedItem(stack world.ItemStack) {
	if session == nil {
		return
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.carried = stack
	tr.mu.Unlock()
	if stack.IsEmpty() {
		SetCarriedItemMeta(session, ItemMeta{})
		SetCarriedPotionType(session, "")
		SetCarriedArmorTrim(session, ArmorTrim{})
		SetCarriedMapID(session, 0, false)
		SetCarriedWritableBook(session, WritableBookContent{}, false)
		SetCarriedWrittenBook(session, WrittenBookContent{}, false)
		SetCarriedGoatHornInstrument(session, "")
		SetCarriedBundleContents(session, nil)
		SetCarriedLodestoneTracker(session, LodestoneTracker{}, false)
		SetCarriedShulkerBoxData(session, nil)
		setCarriedFireworkStar(session, nil)
		setCarriedFireworks(session, nil)
	}
}

func (s *Server) resolveLegacyStorageDim(x, y, z int) string {
	if s == nil {
		return world.DimensionOverworld
	}
	if ow := s.loadedDimensionCache(world.DimensionOverworld); ow != nil && ow.IsChunkLoaded(int32(x>>4), int32(z>>4)) {
		if _, ok := StorageBlockEntityIDForBlockName(world.BlockName(ow.GetBlock(x, y, z))); ok {
			return world.DimensionOverworld
		}
	}
	for _, dim := range []string{world.DimensionNether, world.DimensionEnd} {
		cache := s.loadedDimensionCache(dim)
		if cache != nil && cache.IsChunkLoaded(int32(x>>4), int32(z>>4)) {
			if _, ok := StorageBlockEntityIDForBlockName(world.BlockName(cache.GetBlock(x, y, z))); ok {
				return dim
			}
		}
	}
	return world.DimensionOverworld
}

// ChestSlots returns a copy of the 27 slots stored in the chest at (x, y, z).
func (s *Server) ChestSlots(x, y, z int) [ChestSlotCount]world.ItemStack {
	if s == nil {
		return [ChestSlotCount]world.ItemStack{}
	}
	return s.ChestSlotsInDim(s.resolveLegacyStorageDim(x, y, z), x, y, z)
}

// SetChestSlot updates a single slot (0..26) in the chest at (x, y, z).
func (s *Server) SetChestSlot(x, y, z, slot int, stack world.ItemStack) bool {
	if s == nil || slot < 0 || slot >= ChestSlotCount {
		return false
	}
	return s.SetChestSlotInDim(s.resolveLegacyStorageDim(x, y, z), x, y, z, slot, stack)
}

// EnderChestSlots returns a copy of the player's personal 27-slot ender chest inventory.
func (session *PlayerSession) EnderChestSlots() [ChestSlotCount]world.ItemStack {
	if session == nil {
		return [ChestSlotCount]world.ItemStack{}
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.enderChest
}

// EnderChestSlot returns a single slot (0..26) from the player's personal ender chest inventory.
func (session *PlayerSession) EnderChestSlot(slot int) world.ItemStack {
	if session == nil || slot < 0 || slot >= ChestSlotCount {
		return world.ItemStack{}
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.enderChest[slot]
}

// SetEnderChestSlot updates a single slot (0..26) in the player's personal ender chest inventory.
func (session *PlayerSession) SetEnderChestSlot(slot int, stack world.ItemStack) bool {
	if session == nil || slot < 0 || slot >= ChestSlotCount {
		return false
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if stack.IsEmpty() {
		tr.enderChest[slot] = world.ItemStack{}
	} else {
		tr.enderChest[slot] = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}
	return true
}

// SetEnderChestSlots replaces the player's personal 27-slot ender chest inventory.
func (session *PlayerSession) SetEnderChestSlots(slots [ChestSlotCount]world.ItemStack) {
	if session == nil {
		return
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.enderChest = slots
	tr.mu.Unlock()
}

// DropChestContents removes any stored chest inventory at (x, y, z) and spawns
// its non-empty stacks as item entities in the world.
func (s *Server) DropChestContents(x, y, z int) {
	if s == nil {
		return
	}
	s.DropChestContentsInDim(s.resolveLegacyStorageDim(x, y, z), x, y, z)
}

// IsChestBlock reports whether state is a chest block (chest, trapped_chest, or copper_chest).
func IsChestBlock(state uint16) bool {
	switch world.BlockName(state) {
	case "minecraft:chest", "minecraft:trapped_chest":
		return true
	default:
		return world.IsCopperChestBlock(state)
	}
}

// IsBarrelBlock reports whether state is a barrel block.
func IsBarrelBlock(state uint16) bool {
	return world.IsBarrelBlock(state)
}

// IsEnderChestBlock reports whether state is an ender_chest block.
func IsEnderChestBlock(state uint16) bool {
	return world.IsEnderChestBlock(state)
}

// PlaceChestAt places a chest, trapped_chest, or copper_chest at (x, y, z) for
// session, pairing it into a double chest ("left" / "right") when placed
// without sneaking adjacent to a matching single chest with the same facing.
func (s *Server) PlaceChestAt(session *PlayerSession, x, y, z int, baseState uint16) (uint16, bool) {
	if s == nil || session == nil {
		return 0, false
	}
	dim := world.NormalizeDimension(session.Dimension())
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, false
	}
	snap := session.Snapshot()
	horizLookDir := HorizontalFacingFromYaw(snap.Yaw)
	placedState, partnerPos, partnerState, hasPartner := cache.ResolveChestPlacementStateAt(
		x, y, z, baseState, horizLookDir, session.IsSneaking(),
	)
	applied, res := cache.ApplyBlockWithUpdates(x, y, z, placedState)
	if !applied {
		return 0, false
	}
	s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
	if hasPartner {
		if pApplied, pRes := cache.ApplyBlockWithUpdates(partnerPos.X, partnerPos.Y, partnerPos.Z, partnerState); pApplied {
			s.broadcastDimensionBlockChanges(dim, cache, pRes.Changes, pRes.LightChanged)
		}
	}
	if invSlot := session.HeldInventorySlot(); invSlot >= 0 {
		if customName := GetSlotItemMeta(session, invSlot).CustomName; customName != "" {
			s.SetStorageCustomName(dim, x, y, z, customName)
		}
	}
	s.notifyStorageComparators(dim, x, y, z)
	return placedState, true
}

// IsCraftingTableBlock reports whether state is a crafting_table block.
func IsCraftingTableBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:crafting_table"
}

// SpawnPlayerDroppedItem spawns a minecraft:item entity dropped by session matching
// vanilla LivingEntity.createItemStackToDrop(stack, false, true):
// pickupDelay = 40 ticks, spawned at eyeY - 0.3 with look-direction velocity vector,
// and preserving all 26.1.2 item components on server tracking and broadcast packets.
func (s *Server) SpawnPlayerDroppedItem(session *PlayerSession, d containerSlotData) (int32, *world.Entity) {
	if s == nil || session == nil || s.entities == nil || d.IsEmpty() {
		return 0, nil
	}
	itemID := d.Stack.ResolvedItemID()
	if itemID <= 0 {
		return 0, nil
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	eyeHeight := 1.62
	if session.IsSneaking() {
		eyeHeight = 1.27
	}
	spawnX := snap.X
	spawnY := snap.Y + eyeHeight - 0.3
	spawnZ := snap.Z

	pitchRad := float64(snap.Pitch) * (math.Pi / 180.0)
	yawRad := float64(snap.Yaw) * (math.Pi / 180.0)
	sinPitch, cosPitch := math.Sin(pitchRad), math.Cos(pitchRad)
	sinYaw, cosYaw := math.Sin(yawRad), math.Cos(yawRad)
	randAngle := rand.Float64() * 2.0 * math.Pi
	randMag := 0.02 * rand.Float64()
	vx := -sinYaw*cosPitch*0.3 + math.Cos(randAngle)*randMag
	vy := -sinPitch*0.3 + 0.1 + (rand.Float64()-rand.Float64())*0.1
	vz := cosYaw*cosPitch*0.3 + math.Sin(randAngle)*randMag

	normalized := world.NewItemStack(itemID, d.Stack.Count)
	typeID := ResolveEntityTypeID(world.ItemEntityTypeName)
	if typeID < 0 {
		typeID = 0
	}
	ent := world.NewItemEntity(spawnX, spawnY, spawnZ, normalized, typeID)
	ent.Dimension = dim
	ent.OnGround = false
	ent.PickupDelay = 40
	ent.VelocityX = int16(math.Round(vx * 8000.0))
	ent.VelocityY = int16(math.Round(vy * 8000.0))
	ent.VelocityZ = int16(math.Round(vz * 8000.0))
	if ent.VelocityX == 0 && ent.VelocityY == 0 && ent.VelocityZ == 0 {
		ent.VelocityY = 800
	}

	id := s.entities.Add(ent)
	saved := s.entities.Get(id)
	if saved == nil || id <= 0 {
		return id, saved
	}
	if !d.Meta.IsEmpty() {
		ft := s.fishingTracker()
		ft.mu.Lock()
		ft.droppedMeta[id] = d.Meta.Clone()
		ft.mu.Unlock()
	}
	canonID := canonicalItemName(normalized.ResolvedID())
	if d.Horn != "" && canonID == GoatHornItemID {
		s.AssociateDroppedGoatHornEntity(id, d.Horn)
	}
	if d.HasMap && canonID == FilledMapItemID {
		s.AssociateDroppedMapEntity(id, d.MapID)
	}
	if len(d.Bundle) > 0 && IsBundleItem(normalized.ResolvedID()) {
		s.AssociateDroppedBundleEntity(id, d.Bundle)
	}
	if d.Potion != "" && IsPotionOrTippedArrowItem(normalized) {
		s.AssociateDroppedPotionEntity(id, d.Potion)
	}
	if d.Shulker != nil && IsShulkerBoxItemOrBlock(normalized.ResolvedID()) {
		s.AssociateDroppedShulkerBoxEntity(id, d.Shulker)
	}

	dw := protocol.NewWriter(32)
	dw.VarInt(id)
	dw.Byte(8)   // ItemEntity.DATA_ITEM accessor ID
	dw.VarInt(7) // EntityDataSerializers.ITEM_STACK
	d.WithCount(normalized.Count).WriteProtocolSlot(dw)
	dw.Byte(0xFF)

	pos := saved.ChunkPos()
	s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
	s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlaySetEntityData, dw.Bytes())
	return id, saved
}

// InteractBlock checks whether the block at (x, y, z) is an interactive
// container or workstation and triggers its main-hand interaction for session.
func (s *Server) InteractBlock(session *PlayerSession, x, y, z int) (opened bool, containerID int32, err error) {
	dim := ""
	if session != nil {
		dim = session.Dimension()
	}
	return s.InteractBlockWithHand(session, dim, x, y, z, 0, int(HandMain))
}

// InteractBlockWithHand checks whether the block at (dim, x, y, z) is an
// interactive container, workstation, or utility block and handles interaction
// with the given hand (0=main hand, 1=off-hand) and clicked block face.
func (s *Server) InteractBlockWithHand(session *PlayerSession, dim string, x, y, z, face, hand int) (opened bool, containerID int32, err error) {
	_ = face
	if s == nil || session == nil || session.IsDead() {
		return false, 0, nil
	}
	normDim := dim
	if normDim == "" {
		normDim = session.Dimension()
	}
	normDim = world.NormalizeDimension(normDim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		cache = s.PlayerChunks(session)
	}
	if cache == nil {
		return false, 0, nil
	}
	hand32 := HandMain
	if hand == int(HandOffHand) {
		hand32 = HandOffHand
	}
	sneakBypass := session.IsSneaking() && (!session.HeldItem().IsEmpty() || !session.InventorySlot(OffHandContainerSlot).IsEmpty())

	state := cache.GetBlock(x, y, z)
	blockName := world.BlockName(state)
	switch {
	case IsChestBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		if cache.IsChestBlockedAbove(x, y, z) || s.IsCatSittingOnChestAt(normDim, x, y, z) {
			return true, 0, nil
		}
		if px, py, pz, _, ok := cache.DoubleChestPartnerAt(x, y, z); ok && (cache.IsChestBlockedAbove(px, py, pz) || s.IsCatSittingOnChestAt(normDim, px, py, pz)) {
			return true, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenChest(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsBarrelBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenBarrel(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsShulkerBoxItemOrBlock(blockName):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenShulkerBox(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsEnderChestBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		if cache.IsChestBlockedAbove(x, y, z) {
			return true, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenEnderChest(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsCraftingTableBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenCraftingTable(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsFurnaceBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenFurnaceInDim(session, normDim, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsEnchantingTableBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		cid, err := s.OpenEnchantingTable(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsAnvilBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenAnvil(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsGrindstoneBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenGrindstone(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsBrewingStandBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenBrewingStand(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsCartographyTableBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenCartographyTable(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsLoomBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenLoom(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsStonecutterBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenStonecutter(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsSmithingTableBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenSmithingTable(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsBeaconBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenBeacon(session, x, y, z)
		if err == nil {
			s.EmitPlayerBlockVibration(session, GameEventContainerOpen, normDim, x, y, z, blockName)
		}
		return err == nil, cid, err
	case IsJukeboxBlock(state):
		handled, _ := s.InteractJukebox(session, hand32, x, y, z)
		return handled, 0, nil
	case world.IsNoteBlock(state):
		handled, _ := s.InteractNoteBlock(session, x, y, z)
		if handled {
			s.AwardCustomStat(session, StatTuneNoteBlock, 1)
		}
		return handled, 0, nil
	case IsCauldronBlock(state):
		invSlot, _ := session.handSlotAndStack(hand32)
		var prevItem string
		var prevHasDyed bool
		if invSlot >= 0 {
			prevItem = session.InventorySlot(invSlot).ResolvedID()
			prevHasDyed = HasSlotDyedColor(session, invSlot)
		}
		if handled, _ := s.InteractCauldronAtInDim(session, normDim, x, y, z, invSlot); handled {
			s.RecordCauldronInteractionStat(session, prevItem, prevHasDyed, state)
			return true, 0, nil
		}
		if blockName == "minecraft:water_cauldron" {
			if cleaned := s.CleanBannerInCauldron(session, hand32, x, y, z); cleaned {
				s.AwardCustomStat(session, StatCleanBanner, 1)
				return true, 0, nil
			}
		}
		return false, 0, nil
	case IsBedBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		headPos, footPos, hasPartner := ResolveBedPositions(cache, x, y, z)
		if dt, _ := world.LookupDimensionType(normDim); !dt.BedWorks {
			s.WakePlayersInBedAt(normDim, headPos.X, headPos.Y, headPos.Z)
			if broken, upd := cache.BreakBlockWithUpdates(headPos.X, headPos.Y, headPos.Z); broken {
				s.broadcastDimensionBlockChanges(normDim, cache, upd.Changes, upd.LightChanged)
			}
			if hasPartner {
				if broken, upd := cache.BreakBlockWithUpdates(footPos.X, footPos.Y, footPos.Z); broken {
					s.broadcastDimensionBlockChanges(normDim, cache, upd.Changes, upd.LightChanged)
				}
			}
			s.ExplodeBlock(normDim, headPos.X, headPos.Y, headPos.Z, 5.0, true)
			return true, 0, nil
		}
		if vid, ok := s.BedOwnerAt(normDim, headPos.X, headPos.Y, headPos.Z); ok && s.IsVillagerSleeping(vid) {
			s.WakeSleepingVillager(vid)
		} else if hasPartner {
			if vid, ok := s.BedOwnerAt(normDim, footPos.X, footPos.Y, footPos.Z); ok && s.IsVillagerSleeping(vid) {
				s.WakeSleepingVillager(vid)
			}
		}
		s.InteractBed(session, x, y, z)
		return true, 0, nil
	case IsRespawnAnchorBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		charges := RespawnAnchorCharges(state)
		_, heldStack := session.handSlotAndStack(hand32)
		if !(IsGlowstoneItem(heldStack) && charges < MaxRespawnAnchorCharges) && charges > 0 {
			if dt, _ := world.LookupDimensionType(normDim); !dt.RespawnAnchorWorks {
				inWater := cache.IsRespawnAnchorExplosionInWater(x, y, z)
				if broken, upd := cache.BreakBlockWithUpdates(x, y, z); broken {
					s.broadcastDimensionBlockChanges(normDim, cache, upd.Changes, upd.LightChanged)
				}
				breakBlocks := !inWater
				s.DetonateExplosion(ExplosionOptions{
					Dimension:   normDim,
					X:           float64(x) + 0.5,
					Y:           float64(y) + 0.5,
					Z:           float64(z) + 0.5,
					Radius:      5.0,
					Category:    ExplosionSourceBlock,
					DamageCause: "bad_respawn_point",
					Activator:   session,
					CausesFire:  !inWater,
					BreakBlocks: &breakBlocks,
				})
				return true, 0, nil
			}
		}
		if hand32 == HandOffHand {
			snap := session.Snapshot()
			if snap.GameMode == GameModeSpectator {
				return false, 0, nil
			}
			if IsGlowstoneItem(heldStack) && charges < MaxRespawnAnchorCharges {
				if snap.GameMode == GameModeSurvival {
					if !s.consumeHandItemOne(session, hand32) {
						return false, 0, nil
					}
				}
				_, ok := s.ChargeRespawnAnchor(session, normDim, x, y, z)
				return ok, 0, nil
			}
			if charges <= 0 {
				return false, 0, nil
			}
			if dt, _ := world.LookupDimensionType(normDim); dt.RespawnAnchorWorks {
				spawnChanged := !snap.HasSpawn ||
					snap.SpawnX != int32(x) ||
					snap.SpawnY != int32(y) ||
					snap.SpawnZ != int32(z) ||
					world.NormalizeDimension(snap.SpawnDimension) != normDim ||
					snap.SpawnForced
				s.SetPlayerDimensionSpawnPoint(session, normDim, int32(x), int32(y), int32(z), snap.Yaw, snap.Pitch, false)
				if spawnChanged {
					_ = s.SendSystemChat(session, MsgRespawnPointSet)
					s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlaySoundPacketID,
						EncodeSoundPacket("minecraft:block.respawn_anchor.set_spawn", SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
				}
				return true, 0, nil
			}
		}
		return s.InteractRespawnAnchor(session, x, y, z), 0, nil
	case world.IsLodestoneBlock(state):
		return s.UseCompassOnLodestone(session, hand32, x, y, z), 0, nil
	case world.IsBellBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		if s.InteractBell(session, normDim, x, y, z, world.DefaultBellRingDirection(state), 0.5) {
			return true, 0, nil
		}
		return false, 0, nil
	case IsDispenserOrDropperBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		s.RecordContainerOpenStat(session, blockName)
		cid, err := s.OpenDispenserOrDropper(session, x, y, z)
		return err == nil, cid, err
	case IsHopperBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		cid, err := s.OpenHopper(session, x, y, z)
		return err == nil, cid, err
	case IsCrafterBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		cid, err := s.OpenCrafter(session, x, y, z)
		return err == nil, cid, err
	case IsDecoratedPotBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		_, wobbled := s.InteractDecoratedPot(session, normDim, x, y, z)
		return wobbled, 0, nil
	case IsCampfireBlock(state):
		_, ok := s.InteractCampfireWithHand(session, hand32, x, y, z)
		return ok, 0, nil
	case blockName == "minecraft:daylight_detector":
		if sneakBypass {
			return false, 0, nil
		}
		ok, _ := s.InteractDaylightDetector(session, x, y, z)
		return ok, 0, nil
	case IsLecternBlock(state):
		s.RecordContainerOpenStat(session, blockName)
		return s.InteractWithLectern(session, hand32, x, y, z), 0, nil
	case IsSignBlock(state):
		return s.InteractWithSign(session, hand32, x, y, z, true), 0, nil
	case world.IsDragonEggBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		_, ok := s.TeleportDragonEggBlock(normDim, x, y, z, nil)
		return ok, 0, nil
	case world.IsMovingPistonBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		ok, res := cache.InteractMovingPistonBlockAt(x, y, z)
		if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
			s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
		}
		return ok, 0, nil
	case world.IsFlowerPotBlock(state):
		if sneakBypass {
			return false, 0, nil
		}
		_, _, ok := s.InteractWithFlowerPot(session, normDim, x, y, z, hand32)
		return ok, 0, nil
	case world.IsCakeBlock(state) || world.IsCandleCakeBlock(state) || world.IsCandleBlock(state) || blockName == "minecraft:composter":
		if sneakBypass {
			return false, 0, nil
		}
		_, ok := s.InteractWithCakeCandleOrComposter(session, normDim, x, y, z, hand32)
		return ok, 0, nil
	default:
		return false, 0, nil
	}
}

// OpenChest opens the 27-slot single chest or 54-slot double chest screen at
// (x, y, z) for session and sends open_screen + container_set_content.
func (s *Server) OpenChest(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	dim := world.NormalizeDimension(session.Dimension())
	cache := s.DimensionChunks(dim)
	if (cache != nil && cache.IsChestBlockedAbove(x, y, z)) || s.IsCatSittingOnChestAt(dim, x, y, z) {
		return 0, errors.New("server: chest is blocked above")
	}
	firstX, firstY, firstZ := x, y, z
	secondX, secondY, secondZ := 0, 0, 0
	hasPartner := false
	if cache != nil {
		if px, py, pz, thisFirst, ok := cache.DoubleChestPartnerAt(x, y, z); ok {
			if cache.IsChestBlockedAbove(px, py, pz) || s.IsCatSittingOnChestAt(dim, px, py, pz) {
				return 0, errors.New("server: double chest partner is blocked above")
			}
			hasPartner = true
			if thisFirst {
				secondX, secondY, secondZ = px, py, pz
			} else {
				firstX, firstY, firstZ = px, py, pz
				secondX, secondY, secondZ = x, y, z
			}
		}
	}

	if be, ok := s.StorageBlockEntityAt(dim, firstX, firstY, firstZ); ok && be != nil && !s.CheckStorageUnlocked(session, be.Lock) {
		return 0, errors.New("server: container is locked")
	}
	if hasPartner {
		if pbe, ok := s.StorageBlockEntityAt(dim, secondX, secondY, secondZ); ok && pbe != nil && !s.CheckStorageUnlocked(session, pbe.Lock) {
			return 0, errors.New("server: container is locked")
		}
	}

	_ = s.CloseContainer(session, 0, false)

	menuType := MenuTypeGeneric9x3
	titleComp := TranslatableComponent("container.chest")
	if hasPartner {
		menuType = MenuTypeGeneric9x6
		titleComp = TranslatableComponent("container.chestDouble")
		if be1, ok := s.StorageBlockEntityAt(dim, firstX, firstY, firstZ); ok && be1 != nil && be1.CustomName != "" {
			titleComp = TextComponent(be1.CustomName)
		} else if be2, ok := s.StorageBlockEntityAt(dim, secondX, secondY, secondZ); ok && be2 != nil && be2.CustomName != "" {
			titleComp = TextComponent(be2.CustomName)
		}
	} else if be, ok := s.StorageBlockEntityAt(dim, firstX, firstY, firstZ); ok && be != nil && be.CustomName != "" {
		titleComp = TextComponent(be.CustomName)
	}

	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()

	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    menuType,
		Dimension:   dim,
		BlockX:      firstX,
		BlockY:      firstY,
		BlockZ:      firstZ,
		PartnerX:    secondX,
		PartnerY:    secondY,
		PartnerZ:    secondZ,
		HasPartner:  hasPartner,
	}
	carriedData := getCarriedSlotDataLocked(session, tr)
	tr.mu.Unlock()

	_ = s.ChestSlotsInDim(dim, firstX, firstY, firstZ)
	if hasPartner {
		_ = s.ChestSlotsInDim(dim, secondX, secondY, secondZ)
	}
	s.HydrateChestExplorerMaps(firstX, firstY, firstZ, "buried_treasure")
	if hasPartner {
		s.HydrateChestExplorerMaps(secondX, secondY, secondZ, "buried_treasure")
	}
	s.updateContainerViewerState(dim, firstX, firstY, firstZ)

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreenComponent(cid, menuType, titleComp)); err != nil {
			return cid, err
		}
		var slotData []containerSlotData
		if hasPartner {
			slotData = s.buildDoubleChestMenuSlotDataInDim(session, dim, firstX, firstY, firstZ, secondX, secondY, secondZ)
		} else {
			slotData = s.buildChestMenuSlotDataInDim(session, dim, firstX, firstY, firstZ)
		}
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slotData, carriedData)); err != nil {
			return cid, err
		}
		setTrackerRemoteSnapshot(tr, cid, slotData, carriedData)
		if !hasPartner {
			for i := 0; i < ChestSlotCount; i++ {
				if slotData[i].HasMap && slotData[i].Stack.ResolvedID() == FilledMapItemID {
					if data, exists := s.GetMapData(slotData[i].MapID); exists && data != nil {
						s.refreshMapDecorations(data)
						_ = session.send(PlayMapItemDataCB, EncodeMapItemDataPacket(slotData[i].MapID, data.Scale, data.Locked, data.DecorationList(), data.FullMapColorPatch()))
					}
				}
			}
		}
	}
	return cid, nil
}

// OpenBarrel opens the 27-slot barrel screen at (x, y, z) for session,
// sets open="true" on the barrel block state, and sends open_screen +
// container_set_content.
func (s *Server) OpenBarrel(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	dim := world.NormalizeDimension(session.Dimension())
	if be, ok := s.StorageBlockEntityAt(dim, x, y, z); ok && be != nil && !s.CheckStorageUnlocked(session, be.Lock) {
		return 0, errors.New("server: container is locked")
	}
	_ = s.CloseContainer(session, 0, false)

	titleComp := TranslatableComponent("container.barrel")
	if be, ok := s.StorageBlockEntityAt(dim, x, y, z); ok && be != nil && be.CustomName != "" {
		titleComp = TextComponent(be.CustomName)
	}

	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()

	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeGeneric9x3,
		Dimension:   dim,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
		IsBarrel:    true,
	}
	carriedData := getCarriedSlotDataLocked(session, tr)
	tr.mu.Unlock()

	_ = s.ChestSlotsInDim(dim, x, y, z)
	s.updateContainerViewerState(dim, x, y, z)

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreenComponent(cid, MenuTypeGeneric9x3, titleComp)); err != nil {
			return cid, err
		}
		slotData := s.buildChestMenuSlotDataInDim(session, dim, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slotData, carriedData)); err != nil {
			return cid, err
		}
		setTrackerRemoteSnapshot(tr, cid, slotData, carriedData)
	}
	return cid, nil
}

// OpenEnderChest opens the player's personal 27-slot ender chest screen at
// (x, y, z) for session and sends open_screen + container_set_content.
func (s *Server) OpenEnderChest(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	dim := world.NormalizeDimension(session.Dimension())
	if cache := s.DimensionChunks(dim); cache != nil && cache.IsChestBlockedAbove(x, y, z) {
		return 0, errors.New("server: ender chest is blocked above")
	}
	_ = s.CloseContainer(session, 0, false)

	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()

	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID:  cid,
		MenuType:     MenuTypeGeneric9x3,
		Dimension:    dim,
		BlockX:       x,
		BlockY:       y,
		BlockZ:       z,
		IsEnderChest: true,
	}
	carriedData := getCarriedSlotDataLocked(session, tr)
	slotData := s.buildEnderChestMenuSlotData(session, tr)
	tr.mu.Unlock()

	s.updateContainerViewerState(dim, x, y, z)

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreenComponent(cid, MenuTypeGeneric9x3, TranslatableComponent("container.enderchest"))); err != nil {
			return cid, err
		}
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slotData, carriedData)); err != nil {
			return cid, err
		}
		setTrackerRemoteSnapshot(tr, cid, slotData, carriedData)
	}
	return cid, nil
}

// OpenCraftingTable opens the 3x3 crafting table screen at (x, y, z) for
// session and sends open_screen + container_set_content.
func (s *Server) OpenCraftingTable(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)
	dim := world.NormalizeDimension(session.Dimension())

	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()

	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	openState := &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeCrafting,
		Dimension:   dim,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	tr.open = openState
	carriedData := getCarriedSlotDataLocked(session, tr)
	slotData := s.buildCraftingMenuSlotData(session, openState)
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreenComponent(cid, MenuTypeCrafting, TranslatableComponent("container.crafting"))); err != nil {
			return cid, err
		}
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slotData, carriedData)); err != nil {
			return cid, err
		}
		setTrackerRemoteSnapshot(tr, cid, slotData, carriedData)
	}
	return cid, nil
}

// ContainerViewerCountAt returns the number of active non-spectator players
// currently viewing the container block at (dim, x, y, z) (or its paired
// double-chest half).
func (s *Server) ContainerViewerCountAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	px, py, pz := 0, 0, 0
	hasPartner := false
	if cache := s.DimensionChunks(normDim); cache != nil {
		if partnerX, partnerY, partnerZ, _, ok := cache.DoubleChestPartnerAt(x, y, z); ok {
			px, py, pz = partnerX, partnerY, partnerZ
			hasPartner = true
		}
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	count := 0
	for _, sess := range sessions {
		if sess == nil || sess.IsDead() || sess.Snapshot().GameMode == GameModeSpectator {
			continue
		}
		open := sess.OpenContainer()
		if open == nil || open.VehicleEntityID != 0 {
			continue
		}
		openDim := world.NormalizeDimension(open.Dimension)
		if openDim == "" {
			openDim = world.NormalizeDimension(sess.Dimension())
		}
		if openDim != normDim {
			continue
		}
		if open.MenuType != MenuTypeGeneric9x3 && open.MenuType != MenuTypeGeneric9x6 && open.MenuType != MenuTypeShulkerBox {
			continue
		}
		matchesThis := open.BlockX == x && open.BlockY == y && open.BlockZ == z
		matchesPartner := (open.HasPartner && open.PartnerX == x && open.PartnerY == y && open.PartnerZ == z) ||
			(hasPartner && open.BlockX == px && open.BlockY == py && open.BlockZ == pz)
		if matchesThis || matchesPartner {
			count++
		}
	}
	return count
}

func (s *Server) updateContainerViewerState(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return
	}
	state := cache.GetBlock(x, y, z)
	name := world.BlockName(state)
	openCount := s.ContainerViewerCountAt(normDim, x, y, z)
	switch {
	case name == "minecraft:barrel":
		wantOpen := "false"
		if openCount > 0 {
			wantOpen = "true"
		}
		if nextSt, ok := world.WithBlockProperty(state, "open", wantOpen); ok && nextSt != state {
			if applied, res := cache.ApplyBlockWithUpdates(x, y, z, nextSt); applied {
				s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
			}
		}
	case IsChestBlock(state) || name == "minecraft:ender_chest" || IsShulkerBoxItemOrBlock(name):
		actionParam := byte(0)
		if openCount > 255 {
			actionParam = 255
		} else if openCount > 0 {
			actionParam = byte(openCount)
		}
		blockID, _ := world.BlockRegistryID(name)
		s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayBlockEventCB,
			EncodeBlockEventPacket(x, y, z, blockID, 1, actionParam))
		if px, py, pz, _, hasPartner := cache.DoubleChestPartnerAt(x, y, z); hasPartner {
			pState := cache.GetBlock(px, py, pz)
			pBlockID, _ := world.BlockRegistryID(world.BlockName(pState))
			s.BroadcastDimensionChunk(normDim, int32(px>>4), int32(pz>>4), PlayBlockEventCB,
				EncodeBlockEventPacket(px, py, pz, pBlockID, 1, actionParam))
		}
		if name == "minecraft:trapped_chest" {
			res := cache.SetTrappedChestOpenCount(x, y, z, openCount)
			if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
				s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
			}
		} else if world.IsCopperChestBlock(state) {
			cache.SetCopperChestOpenCount(x, y, z, openCount)
		}
	}
}

// CloseContainer closes session's open container (or clears player inventory
// crafting slots), returning any crafting grid and cursor items to the player's
// inventory (or dropping overflow in the world).
func (s *Server) CloseContainer(session *PlayerSession, containerID int32, notifyClient bool) error {
	return s.closeContainerInternal(session, containerID, notifyClient, false)
}

func (s *Server) closeContainerInternal(session *PlayerSession, containerID int32, notifyClient, dropAllOnDisconnect bool) error {
	if s == nil || session == nil {
		return nil
	}
	s.CloseLecternIfOpen(session)
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()
	tr.mu.Lock()
	var returnItems []containerSlotData
	if !tr.carried.IsEmpty() {
		returnItems = append(returnItems, getCarriedSlotDataLocked(session, tr))
		setCarriedSlotDataLocked(session, tr, containerSlotData{})
	}
	closedID := containerID
	hadOpen := false
	var closedX, closedY, closedZ int
	var partnerX, partnerY, partnerZ int
	var hasPartner bool
	var closedDim string
	if tr.open != nil && (containerID == 0 || containerID == tr.open.ContainerID) {
		hadOpen = true
		closedID = tr.open.ContainerID
		closedX, closedY, closedZ = tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		partnerX, partnerY, partnerZ = tr.open.PartnerX, tr.open.PartnerY, tr.open.PartnerZ
		hasPartner = tr.open.HasPartner
		closedDim = tr.open.Dimension
		var smithingMetas [3]ItemMeta
		var smithingTrims [3]ArmorTrim
		if tr.open.MenuType == MenuTypeSmithing {
			if ts := getPlayerArmorTrimState(session); ts != nil {
				ts.mu.Lock()
				smithingMetas = ts.smithingInputMeta
				smithingTrims = ts.smithingInputTrim
				ts.smithingInputMeta = [SmithingInputSlotCount]ItemMeta{}
				ts.smithingInputTrim = [SmithingInputSlotCount]ArmorTrim{}
				ts.mu.Unlock()
			}
		}
		for i := range tr.open.Crafting {
			if !tr.open.Crafting[i].IsEmpty() {
				var entry containerSlotData
				if (tr.open.MenuType == MenuTypeCrafting || tr.open.MenuType == MenuTypeMerchant || tr.open.MenuType == MenuTypeStonecutter) &&
					!tr.open.CraftingSlots[i].IsEmpty() &&
					tr.open.CraftingSlots[i].Stack.ResolvedItemID() == tr.open.Crafting[i].ResolvedItemID() {
					entry = tr.open.CraftingSlots[i].WithCount(tr.open.Crafting[i].Count)
				} else {
					entry = containerSlotData{
						Stack:  tr.open.Crafting[i],
						Potion: tr.open.CraftingPotions[i],
					}
					if tr.open.MenuType == MenuTypeSmithing && i < 3 {
						entry.Meta = smithingMetas[i].Clone()
						entry.Trim = smithingTrims[i]
					}
					if len(tr.open.CraftingStars[i].Colors) > 0 || len(tr.open.CraftingStars[i].FadeColors) > 0 {
						cp := tr.open.CraftingStars[i].Clone()
						entry.Star = &cp
					}
				}
				returnItems = append(returnItems, entry)
			}
		}
		metaTr := getItemMetaTracker(session)
		metaTr.mu.Lock()
		for i := range tr.open.EnchantSlots {
			if !tr.open.EnchantSlots[i].IsEmpty() {
				returnItems = append(returnItems, containerSlotData{
					Stack: tr.open.EnchantSlots[i],
					Meta:  metaTr.enchantMeta[i].Clone(),
					Trim:  metaTr.enchantTrim[i],
				})
				metaTr.enchantMeta[i] = ItemMeta{}
				metaTr.enchantTrim[i] = ArmorTrim{}
			}
		}
		for i := range tr.open.CombinerInputs {
			if !tr.open.CombinerInputs[i].IsEmpty() {
				returnItems = append(returnItems, containerSlotData{
					Stack: tr.open.CombinerInputs[i],
					Meta:  metaTr.combinerMeta[i].Clone(),
					Trim:  metaTr.combinerTrim[i],
				})
				metaTr.combinerMeta[i] = ItemMeta{}
				metaTr.combinerTrim[i] = ArmorTrim{}
			}
		}
		metaTr.resultMeta = ItemMeta{}
		metaTr.resultTrim = ArmorTrim{}
		metaTr.mu.Unlock()
		tr.open = nil
	}
	for i := range tr.invCraft {
		if !tr.invCraft[i].IsEmpty() {
			returnItems = append(returnItems, containerSlotData{Stack: tr.invCraft[i]})
			tr.invCraft[i] = world.ItemStack{}
		}
	}
	tr.invResult = world.ItemStack{}
	tr.dragStatus = 0
	tr.dragType = 0
	tr.dragSlots = nil
	session.SetInventorySlot(0, world.ItemStack{})
	for i := 1; i <= 4; i++ {
		session.SetInventorySlot(i, world.ItemStack{})
	}
	tr.remoteContainerID = 0
	tr.remoteSlots = nil
	tr.hasRemoteCarried = false
	tr.mu.Unlock()

	for _, entry := range returnItems {
		if entry.IsEmpty() {
			continue
		}
		if dropAllOnDisconnect {
			_, _ = s.SpawnPlayerDroppedItem(session, entry)
			continue
		}
		if entry.Shulker == nil && entry.Potion == "" && !entry.HasMap && len(entry.Bundle) == 0 && entry.Horn == "" && entry.Writable == nil && entry.Written == nil && entry.Fireworks == nil && entry.Star == nil && entry.Lodestone == nil && entry.Banner.IsEmpty() && (!entry.Meta.IsEmpty() || entry.Trim.IsValid()) {
			placed := returnStackWithMetaAndTrimToInventory(session, entry.Stack, entry.Meta, entry.Trim)
			if rem := entry.Stack.Count - placed; rem > 0 {
				_, _ = s.SpawnPlayerDroppedItem(session, entry.WithCount(rem))
			}
			continue
		}
		added, changedSlots := session.AddItemToInventory(entry.Stack)
		if len(changedSlots) > 0 {
			dst := changedSlots[0]
			if !entry.Meta.IsEmpty() {
				SetSlotItemMeta(session, dst, entry.Meta)
			}
			if entry.Potion != "" {
				SetSlotPotionType(session, dst, entry.Potion)
			}
			if entry.Trim.IsValid() {
				SetSlotArmorTrim(session, dst, entry.Trim)
			}
			if entry.Shulker != nil {
				SetSlotShulkerBoxData(session, dst, entry.Shulker)
			}
			if entry.HasMap && entry.Stack.ResolvedID() == FilledMapItemID {
				SetSlotMapID(session, dst, entry.MapID)
			}
			if len(entry.Bundle) > 0 && IsBundleItem(entry.Stack.ResolvedID()) {
				SetSlotBundleContents(session, dst, entry.Bundle)
			}
			if entry.Horn != "" {
				SetSlotGoatHornInstrument(session, dst, entry.Horn)
			}
			if entry.Writable != nil {
				SetSlotWritableBook(session, dst, *entry.Writable)
			}
			if entry.Written != nil {
				SetSlotWrittenBook(session, dst, *entry.Written)
			}
			if entry.Fireworks != nil {
				SetSlotFireworks(session, dst, *entry.Fireworks)
			}
			if entry.Star != nil {
				SetSlotFireworkStar(session, dst, *entry.Star)
			}
			if entry.Lodestone != nil {
				SetSlotLodestoneTracker(session, dst, *entry.Lodestone)
			}
		}
		if rem := entry.Stack.Count - added; rem > 0 {
			_, _ = s.SpawnPlayerDroppedItem(session, entry.WithCount(rem))
		}
	}

	if hadOpen {
		if closedDim == "" {
			closedDim = session.Dimension()
		}
		s.updateContainerViewerState(closedDim, closedX, closedY, closedZ)
		if hasPartner {
			s.updateContainerViewerState(closedDim, partnerX, partnerY, partnerZ)
		}
		s.EmitPlayerBlockVibration(session, GameEventContainerClose, closedDim, closedX, closedY, closedZ, "")
	}

	if session.send != nil && (notifyClient || hadOpen || len(returnItems) > 0) && !dropAllOnDisconnect {
		if notifyClient && closedID > 0 {
			_ = session.send(protocol.PlayContainerClose, EncodeContainerClose(closedID))
		}
		_ = s.syncPlayerInventoryContainerLocked(session, tr)
	}
	return nil
}

// CloseCraftingTableViewersAt closes the open crafting table screen (and returns
// grid + cursor items) for all sessions currently viewing the crafting_table at (dim, x, y, z).
func (s *Server) CloseCraftingTableViewersAt(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open == nil || open.MenuType != MenuTypeCrafting {
			continue
		}
		openDim := world.NormalizeDimension(open.Dimension)
		if open.Dimension == "" {
			openDim = world.NormalizeDimension(sess.Dimension())
		}
		if openDim == normDim && open.BlockX == x && open.BlockY == y && open.BlockZ == z {
			_ = s.CloseContainer(sess, open.ContainerID, true)
		}
	}
}

type sessionCarriedBookTracker struct {
	mu       sync.Mutex
	writable *WritableBookContent
	written  *WrittenBookContent
}

var playerCarriedBooks sync.Map // map[*PlayerSession]*sessionCarriedBookTracker

func getCarriedBookTracker(session *PlayerSession) *sessionCarriedBookTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerCarriedBooks.Load(session); ok {
		return v.(*sessionCarriedBookTracker)
	}
	actual, _ := playerCarriedBooks.LoadOrStore(session, &sessionCarriedBookTracker{})
	return actual.(*sessionCarriedBookTracker)
}

// ClearSlotWritableBook clears any WritableBookContent on player inventory slot (0..45).
func ClearSlotWritableBook(session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.writable[slot] = nil
	tr.mu.Unlock()
}

// ClearSlotWrittenBook clears any WrittenBookContent on player inventory slot (0..45).
func ClearSlotWrittenBook(session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.written[slot] = nil
	tr.mu.Unlock()
}

// GetCarriedWritableBook returns the WritableBookContent on the player's cursor, if any.
func GetCarriedWritableBook(session *PlayerSession) (WritableBookContent, bool) {
	if session == nil {
		return WritableBookContent{}, false
	}
	tr := getCarriedBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.writable == nil {
		return WritableBookContent{}, false
	}
	return tr.writable.Clone(), true
}

// SetCarriedWritableBook sets or clears the WritableBookContent on the player's cursor.
func SetCarriedWritableBook(session *PlayerSession, content WritableBookContent, has bool) {
	if session == nil {
		return
	}
	tr := getCarriedBookTracker(session)
	tr.mu.Lock()
	if !has {
		tr.writable = nil
	} else {
		cp := content.Clone()
		tr.writable = &cp
	}
	tr.mu.Unlock()
}

// GetCarriedWrittenBook returns the WrittenBookContent on the player's cursor, if any.
func GetCarriedWrittenBook(session *PlayerSession) (WrittenBookContent, bool) {
	if session == nil {
		return WrittenBookContent{}, false
	}
	tr := getCarriedBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.written == nil {
		return WrittenBookContent{}, false
	}
	return tr.written.Clone(), true
}

// SetCarriedWrittenBook sets or clears the WrittenBookContent on the player's cursor.
func SetCarriedWrittenBook(session *PlayerSession, content WrittenBookContent, has bool) {
	if session == nil {
		return
	}
	tr := getCarriedBookTracker(session)
	tr.mu.Lock()
	if !has {
		tr.written = nil
	} else {
		cp := content.Clone()
		tr.written = &cp
	}
	tr.mu.Unlock()
}
