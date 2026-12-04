package server

import (
	"math/rand"
	"sync"
	"time"

	"regionio/internal/world"
)

// Entity type identifiers, item identifiers, and vanilla 26.1.2 (protocol 775)
// BuiltInRegistries.ENTITY_TYPE numeric network IDs for decorative entities.
const (
	EntityTypeArmorStand    = "minecraft:armor_stand"
	EntityTypeGlowItemFrame = "minecraft:glow_item_frame"
	EntityTypeItemFrame     = "minecraft:item_frame"
	EntityTypePainting      = "minecraft:painting"

	EntityTypeArmorStandID    int = 5
	EntityTypeGlowItemFrameID int = 60
	EntityTypeItemFrameID     int = 73
	EntityTypePaintingID      int = 93

	ItemFrameItemID     = "minecraft:item_frame"
	GlowItemFrameItemID = "minecraft:glow_item_frame"
	ArmorStandItemID    = "minecraft:armor_stand"
	PaintingItemID      = "minecraft:painting"

	// 3D Direction ordinals matching net.minecraft.core.Direction.get3DDataValue().
	DirectionDown  int = 0
	DirectionUp    int = 1
	DirectionNorth int = 2
	DirectionSouth int = 3
	DirectionWest  int = 4
	DirectionEast  int = 5

	// Item frame rotation steps (0..7).
	ItemFrameRotationSteps = 8

	// SynchedEntityData indices and EntityDataSerializers IDs in protocol 775 (26.1.2).
	// HangingEntity extends BlockAttachedEntity (no fields) -> Entity (indices 0..7).
	EntityDataHangingDirectionID byte = 8  // HangingEntity.DATA_DIRECTION (DIRECTION serializer = 12)
	EntityDataItemFrameItemID    byte = 9  // ItemFrame.DATA_ITEM (ITEM_STACK serializer = 7)
	EntityDataItemFrameRotID     byte = 10 // ItemFrame.DATA_ROTATION (INT serializer = 1)
	EntityDataPaintingVariantID  byte = 9  // Painting.DATA_PAINTING_VARIANT_ID (PAINTING_VARIANT serializer = 34)

	// ArmorStand extends LivingEntity (indices 0..14).
	EntityDataArmorStandFlagsID    byte = 15 // ArmorStand.DATA_CLIENT_FLAGS (BYTE serializer = 0)
	EntityDataArmorStandHeadPoseID byte = 16 // ArmorStand.DATA_HEAD_POSE (ROTATIONS serializer = 9)
	EntityDataArmorStandBodyPoseID byte = 17 // ArmorStand.DATA_BODY_POSE (ROTATIONS serializer = 9)
	EntityDataArmorStandLArmPoseID byte = 18 // ArmorStand.DATA_LEFT_ARM_POSE (ROTATIONS serializer = 9)
	EntityDataArmorStandRArmPoseID byte = 19 // ArmorStand.DATA_RIGHT_ARM_POSE (ROTATIONS serializer = 9)
	EntityDataArmorStandLLegPoseID byte = 20 // ArmorStand.DATA_LEFT_LEG_POSE (ROTATIONS serializer = 9)
	EntityDataArmorStandRLegPoseID byte = 21 // ArmorStand.DATA_RIGHT_LEG_POSE (ROTATIONS serializer = 9)

	// ArmorStand client flag bits (ArmorStand.DATA_CLIENT_FLAGS).
	ArmorStandFlagSmall       byte = 0x01
	ArmorStandFlagShowArms    byte = 0x04
	ArmorStandFlagNoBasePlate byte = 0x08
	ArmorStandFlagMarker      byte = 0x10

	// Protocol 775 EntityDataSerializers registry indices.
	EntityDataSerializerFloat           int32 = 3
	EntityDataSerializerItemStack       int32 = 7
	EntityDataSerializerRotations       int32 = 9
	EntityDataSerializerDirection       int32 = 12
	EntityDataSerializerPaintingVariant int32 = 34

	// EquipmentSlot ordinals matching net.minecraft.world.entity.EquipmentSlot in 26.1.2.
	EquipmentSlotMainHand int = 0
	EquipmentSlotOffHand  int = 1
	EquipmentSlotFeet     int = 2
	EquipmentSlotLegs     int = 3
	EquipmentSlotChest    int = 4
	EquipmentSlotHead     int = 5
	EquipmentSlotCount    int = 6

	// ClientboundEntityEventPacket (0x22) event IDs for ArmorStand.
	EntityEventArmorStandHit byte = 32

	// Vanilla ArmorStand two-hit destruction window in ticks (75 ticks = 3.75s at 20 TPS).
	ArmorStandTwoHitWindowTicks int64 = 75
)

// Rotations3f represents a 3-axis Euler rotation (pitch, yaw, roll in degrees)
// used for ArmorStand pose metadata.
type Rotations3f [3]float32

// Default ArmorStand pose angles from net.minecraft.world.entity.decoration.ArmorStand.
var (
	DefaultArmorStandHeadPose = Rotations3f{0, 0, 0}
	DefaultArmorStandBodyPose = Rotations3f{0, 0, 0}
	DefaultArmorStandLArmPose = Rotations3f{-10, 0, -10}
	DefaultArmorStandRArmPose = Rotations3f{-15, 0, 10}
	DefaultArmorStandLLegPose = Rotations3f{-1, 0, -1}
	DefaultArmorStandRLegPose = Rotations3f{1, 0, 1}
)

// IsDecorationEntity reports whether typeName is an item frame, glow item frame,
// armor stand, or painting.
func IsDecorationEntity(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame, EntityTypeArmorStand, EntityTypePainting:
		return true
	default:
		return false
	}
}

// IsHangingEntity reports whether typeName is a block-attached hanging entity
// (item frame, glow item frame, or painting).
func IsHangingEntity(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame, EntityTypePainting:
		return true
	default:
		return false
	}
}

// IsDecorationItem reports whether itemID is an item_frame, glow_item_frame,
// armor_stand, or painting item.
func IsDecorationItem(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case ItemFrameItemID, GlowItemFrameItemID, ArmorStandItemID, PaintingItemID:
		return true
	default:
		return false
	}
}

// DirectionOffset returns the unit block step (dx, dy, dz) for a 3D Direction (0..5).
func DirectionOffset(dir int) (dx, dy, dz int) {
	switch dir {
	case DirectionDown:
		return 0, -1, 0
	case DirectionUp:
		return 0, 1, 0
	case DirectionNorth:
		return 0, 0, -1
	case DirectionSouth:
		return 0, 0, 1
	case DirectionWest:
		return -1, 0, 0
	case DirectionEast:
		return 1, 0, 0
	default:
		return 0, 0, 1
	}
}

// OppositeDirection returns the opposite 3D Direction ordinal (0..5).
func OppositeDirection(dir int) int {
	switch dir {
	case DirectionDown:
		return DirectionUp
	case DirectionUp:
		return DirectionDown
	case DirectionNorth:
		return DirectionSouth
	case DirectionSouth:
		return DirectionNorth
	case DirectionWest:
		return DirectionEast
	case DirectionEast:
		return DirectionWest
	default:
		return DirectionNorth
	}
}

// IsHorizontalDirection reports whether dir is NORTH (2), SOUTH (3), WEST (4), or EAST (5).
func IsHorizontalDirection(dir int) bool {
	return dir >= DirectionNorth && dir <= DirectionEast
}

// CounterClockWiseDirection returns the horizontal direction rotated 90 degrees
// counter-clockwise around the Y axis (matching Direction.getCounterClockWise()).
func CounterClockWiseDirection(dir int) int {
	switch dir {
	case DirectionNorth:
		return DirectionWest
	case DirectionSouth:
		return DirectionEast
	case DirectionWest:
		return DirectionSouth
	case DirectionEast:
		return DirectionNorth
	default:
		return DirectionEast
	}
}

// HangingDirectionYawPitch returns the vanilla entity yaw and pitch for a
// hanging entity facing dir (0..5).
func HangingDirectionYawPitch(dir int) (yaw, pitch float32) {
	switch dir {
	case DirectionDown:
		return 0, 90
	case DirectionUp:
		return 0, -90
	case DirectionNorth:
		return 180, 0
	case DirectionSouth:
		return 0, 0
	case DirectionWest:
		return 90, 0
	case DirectionEast:
		return 270, 0
	default:
		return 0, 0
	}
}

// ItemFrameState holds the server-side state of an item_frame or glow_item_frame entity.
type ItemFrameState struct {
	EntityID       int32
	Glow           bool
	Dimension      string
	BlockX         int
	BlockY         int
	BlockZ         int
	Direction      int // 0..5
	Item           world.ItemStack
	ItemMeta       ItemMeta
	MapID          int32
	HasMapID       bool
	Rotation       int // 0..7
	Fixed          bool
	Invisible      bool
	hadWallSupport bool
}

// AnalogOutput returns the redstone comparator signal strength (0..8) emitted
// by this item frame, matching vanilla ItemFrame.getAnalogOutput():
// 0 when empty, or (Rotation % 8) + 1 (1..8) when holding an item.
func (st ItemFrameState) AnalogOutput() int {
	if st.Item.IsEmpty() {
		return 0
	}
	rot := st.Rotation % ItemFrameRotationSteps
	if rot < 0 {
		rot += ItemFrameRotationSteps
	}
	return rot + 1
}

// ArmorStandState holds the server-side state and equipment of an armor_stand entity.
type ArmorStandState struct {
	EntityID      int32
	Dimension     string
	Flags         byte // ArmorStandFlagSmall, ArmorStandFlagShowArms, ArmorStandFlagNoBasePlate, ArmorStandFlagMarker
	HeadPose      Rotations3f
	BodyPose      Rotations3f
	LeftArmPose   Rotations3f
	RightArmPose  Rotations3f
	LeftLegPose   Rotations3f
	RightLegPose  Rotations3f
	Equipment     [EquipmentSlotCount]world.ItemStack
	EquipmentMeta [EquipmentSlotCount]ItemMeta
	DisabledSlots int32
	Invisible     bool
	NoGravity     bool
	Invulnerable  bool
	FireTicks     int
	Health        float32
	LastHitTick   int64
}

// PaintingState holds the server-side state of a painting entity.
type PaintingState struct {
	EntityID       int32
	Dimension      string
	BlockX         int
	BlockY         int
	BlockZ         int
	Direction      int // 2..5 (NORTH, SOUTH, WEST, EAST)
	Variant        PaintingVariantDef
	hadWallSupport bool
}

type interactAtKey struct {
	playerUUID [16]byte
	entityID   int32
}

type decorationTracker struct {
	mu          sync.RWMutex
	itemFrames  map[int32]*ItemFrameState
	armorStands map[int32]*ArmorStandState
	paintings   map[int32]*PaintingState
	lastHitY    map[interactAtKey]float64
	rng         *rand.Rand
	loadedDisk  bool
}

var serverDecorationTrackers sync.Map // map[*Server]*decorationTracker

func (s *Server) decorationTracker() *decorationTracker {
	if tr, ok := serverDecorationTrackers.Load(s); ok {
		return tr.(*decorationTracker)
	}
	initTr := &decorationTracker{
		itemFrames:  make(map[int32]*ItemFrameState),
		armorStands: make(map[int32]*ArmorStandState),
		paintings:   make(map[int32]*PaintingState),
		lastHitY:    make(map[interactAtKey]float64),
		rng:         rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	actual, _ := serverDecorationTrackers.LoadOrStore(s, initTr)
	return actual.(*decorationTracker)
}

func (s *Server) recordInteractAtY(session *PlayerSession, entityID int32, targetY float64) {
	if s == nil || session == nil {
		return
	}
	dt := s.decorationTracker()
	dt.mu.Lock()
	dt.lastHitY[interactAtKey{playerUUID: session.Profile.UUID, entityID: entityID}] = targetY
	dt.mu.Unlock()
}

func (s *Server) consumeInteractAtY(session *PlayerSession, entityID int32) (float64, bool) {
	if s == nil || session == nil {
		return 0, false
	}
	dt := s.decorationTracker()
	dt.mu.Lock()
	defer dt.mu.Unlock()
	k := interactAtKey{playerUUID: session.Profile.UUID, entityID: entityID}
	v, ok := dt.lastHitY[k]
	if ok {
		delete(dt.lastHitY, k)
	}
	return v, ok
}

// IsSolidSupportBlock reports whether state can support an attached item frame
// or painting on its face (solid non-air, non-liquid block).
func IsSolidSupportBlock(state uint16) bool {
	if state == world.StateAir || state == world.StateWater || state == world.StateLava {
		return false
	}
	if isPassableBlock(state) {
		return false
	}
	return true
}

// IsUnobstructedHangingAir reports whether the block state at a hanging entity's
// air cell allows an item frame or painting to exist inside it.
func IsUnobstructedHangingAir(state uint16) bool {
	if state == world.StateAir || state == world.StateWater {
		return true
	}
	return isPassableBlock(state)
}

func (s *Server) isSupportBlockSolidAt(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	cache := s.DimensionChunks(dim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return false
	}
	return IsSolidSupportBlock(cache.GetBlock(x, y, z))
}

func (s *Server) isHangingCellUnobstructedAt(dim string, x, y, z int) bool {
	if s == nil {
		return true
	}
	cache := s.DimensionChunks(dim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return true
	}
	return IsUnobstructedHangingAir(cache.GetBlock(x, y, z))
}

// hasConflictingHangingLocked checks if an existing item frame or painting in dim
// overlaps any of the given (x, y, z) cells on the same wall plane/direction.
// Caller must hold dt.mu (at least RLock).
func (s *Server) hasConflictingHangingLocked(dt *decorationTracker, excludeEntityID int32, dim string, direction int, cells [][3]int) bool {
	dim = world.NormalizeDimension(dim)
	for id, st := range dt.itemFrames {
		if id == excludeEntityID || world.NormalizeDimension(st.Dimension) != dim {
			continue
		}
		if st.Direction != direction && st.BlockX == cells[0][0] && st.BlockY == cells[0][1] && st.BlockZ == cells[0][2] {
			// Two item frames can occupy different faces inside the same air block unless both are horizontal/same face.
			continue
		}
		for _, c := range cells {
			if st.BlockX == c[0] && st.BlockY == c[1] && st.BlockZ == c[2] && st.Direction == direction {
				return true
			}
		}
	}
	for id, pt := range dt.paintings {
		if id == excludeEntityID || world.NormalizeDimension(pt.Dimension) != dim {
			continue
		}
		if pt.Direction != direction {
			continue
		}
		ptCells := PaintingCoveredBlocks(pt.BlockX, pt.BlockY, pt.BlockZ, pt.Direction, pt.Variant.Width, pt.Variant.Height)
		for _, pc := range ptCells {
			for _, c := range cells {
				if pc[0] == c[0] && pc[1] == c[1] && pc[2] == c[2] {
					return true
				}
			}
		}
	}
	return false
}

// UseDecorationItemOn attempts to place an item_frame, glow_item_frame,
// armor_stand, or painting when session right-clicks block (blockX, blockY, blockZ)
// on face (0..5) using hand (0 = main hand, 1 = offhand).
func (s *Server) UseDecorationItemOn(session *PlayerSession, hand int32, blockX, blockY, blockZ, face int) (entityID int32, placed bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	_, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return 0, false
	}
	switch canonicalResourceName(stack.ResolvedID()) {
	case ItemFrameItemID:
		return s.PlaceItemFrame(session, blockX, blockY, blockZ, face, false)
	case GlowItemFrameItemID:
		return s.PlaceItemFrame(session, blockX, blockY, blockZ, face, true)
	case ArmorStandItemID:
		return s.PlaceArmorStand(session, blockX, blockY, blockZ, face)
	case PaintingItemID:
		id, _, ok := s.PlacePainting(session, blockX, blockY, blockZ, face)
		return id, ok
	default:
		return 0, false
	}
}

// InteractWithDecoration dispatches right-click interaction on an item frame,
// glow item frame, or armor stand.
func (s *Server) InteractWithDecoration(session *PlayerSession, entityID int32, hand int32) bool {
	clickY, hasY := s.consumeInteractAtY(session, entityID)
	return s.InteractWithDecorationAt(session, entityID, hand, 0, clickY, 0, hasY)
}

// InteractWithDecorationAt dispatches right-click interaction on a decoration
// entity with an optional local hit offset (clickX, clickY, clickZ).
func (s *Server) InteractWithDecorationAt(session *PlayerSession, entityID int32, hand int32, clickX, clickY, clickZ float64, hasClickPos bool) bool {
	if s == nil || s.entities == nil || session == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	switch canonicalResourceName(ent.TypeName) {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		return s.InteractWithItemFrame(session, entityID, hand)
	case EntityTypeArmorStand:
		return s.InteractWithArmorStand(session, entityID, hand, clickY, hasClickPos)
	default:
		return false
	}
}

// AttackDecoration dispatches left-click attack on an item frame, glow item frame,
// armor stand, or painting.
func (s *Server) AttackDecoration(session *PlayerSession, entityID int32) (handled bool, broken bool) {
	if s == nil || s.entities == nil {
		return false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false, false
	}
	switch canonicalResourceName(ent.TypeName) {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		return s.AttackItemFrame(session, entityID)
	case EntityTypeArmorStand:
		return s.AttackArmorStand(session, entityID)
	case EntityTypePainting:
		return s.AttackPainting(session, entityID)
	default:
		return false, false
	}
}

// CheckHangingSupport validates whether the hanging entity (item frame, glow
// item frame, or painting) with entityID still has valid solid wall/block
// support; if not, it breaks the entity and drops its items.
func (s *Server) CheckHangingSupport(entityID int32) (broken bool) {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	dt := s.decorationTracker()
	switch canonicalResourceName(ent.TypeName) {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		dt.mu.Lock()
		st := dt.itemFrames[entityID]
		if st == nil || st.Fixed {
			dt.mu.Unlock()
			return false
		}
		dx, dy, dz := DirectionOffset(st.Direction)
		supX, supY, supZ := st.BlockX-dx, st.BlockY-dy, st.BlockZ-dz
		if s.isSupportBlockSolidAt(st.Dimension, supX, supY, supZ) &&
			s.isHangingCellUnobstructedAt(st.Dimension, st.BlockX, st.BlockY, st.BlockZ) {
			st.hadWallSupport = true
			dt.mu.Unlock()
			return false
		}
		glow := st.Glow
		contained := st.Item
		hadMap := st.HasMapID
		mapID := st.MapID
		bx, by, bz := st.BlockX, st.BlockY, st.BlockZ
		delete(dt.itemFrames, entityID)
		dt.mu.Unlock()

		if hadMap {
			s.RemoveItemFrameFromMap(mapID, entityID, bx, by, bz)
		}
		s.breakAndRemoveItemFrame(ent, glow, contained, true)
		if hadMap && !contained.IsEmpty() {
			for _, e := range s.entities.All() {
				if e.IsItem() && canonicalResourceName(e.Item.ResolvedID()) == FilledMapItemID {
					if _, exists := s.DroppedMapEntityID(e.ID); !exists {
						s.AssociateDroppedMapEntity(e.ID, mapID)
						break
					}
				}
			}
		}
		return true

	case EntityTypePainting:
		dt.mu.Lock()
		pt := dt.paintings[entityID]
		if pt == nil {
			dt.mu.Unlock()
			return false
		}
		if s.doesPaintingSurviveOnWall(pt.Dimension, pt.BlockX, pt.BlockY, pt.BlockZ, pt.Direction, pt.Variant.Width, pt.Variant.Height) {
			pt.hadWallSupport = true
			dt.mu.Unlock()
			return false
		}
		delete(dt.paintings, entityID)
		dt.mu.Unlock()

		s.breakAndRemovePainting(ent, true)
		return true
	}
	return false
}

// CheckHangingEntitiesAroundBlock checks all hanging entities in dim attached to
// or overlapping (x, y, z) after a block break/change, breaking any that lost support.
func (s *Server) CheckHangingEntitiesAroundBlock(dim string, x, y, z int) (brokenCount int) {
	if s == nil || s.entities == nil {
		return 0
	}
	dim = world.NormalizeDimension(dim)
	dt := s.decorationTracker()
	dt.mu.RLock()
	var ids []int32
	for id, st := range dt.itemFrames {
		if st != nil && world.NormalizeDimension(st.Dimension) == dim {
			ids = append(ids, id)
		}
	}
	for id, pt := range dt.paintings {
		if pt != nil && world.NormalizeDimension(pt.Dimension) == dim {
			ids = append(ids, id)
		}
	}
	dt.mu.RUnlock()

	for _, id := range ids {
		if s.CheckHangingSupport(id) {
			brokenCount++
		}
	}
	return brokenCount
}

// TickDecorations ticks support validation for hanging entities (item frames and
// paintings) and gravity + environmental fire/lava damage for armor stands.
func (s *Server) TickDecorations() {
	if s == nil || s.entities == nil {
		return
	}
	dt := s.decorationTracker()
	dt.mu.Lock()
	if !dt.loadedDisk && s.cfg.WorldDir != "" {
		dt.loadedDisk = true
		dt.mu.Unlock()
		_ = s.LoadDecorationsFile()
		dt.mu.Lock()
	}

	if len(dt.itemFrames) == 0 && len(dt.paintings) == 0 && len(dt.armorStands) == 0 {
		dt.mu.Unlock()
		return
	}

	var checkFrames []int32
	for id, st := range dt.itemFrames {
		if st == nil {
			delete(dt.itemFrames, id)
			continue
		}
		if s.entities.Get(id) == nil {
			delete(dt.itemFrames, id)
			continue
		}
		dx, dy, dz := DirectionOffset(st.Direction)
		if s.isSupportBlockSolidAt(st.Dimension, st.BlockX-dx, st.BlockY-dy, st.BlockZ-dz) {
			st.hadWallSupport = true
		} else if st.hadWallSupport {
			checkFrames = append(checkFrames, id)
		}
	}

	var checkPaintings []int32
	for id, pt := range dt.paintings {
		if pt == nil {
			delete(dt.paintings, id)
			continue
		}
		if s.entities.Get(id) == nil {
			delete(dt.paintings, id)
			continue
		}
		if s.doesPaintingSurviveOnWall(pt.Dimension, pt.BlockX, pt.BlockY, pt.BlockZ, pt.Direction, pt.Variant.Width, pt.Variant.Height) {
			pt.hadWallSupport = true
		} else if pt.hadWallSupport {
			checkPaintings = append(checkPaintings, id)
		}
	}

	var standIDs []int32
	for id, st := range dt.armorStands {
		if st == nil || s.entities.Get(id) == nil {
			delete(dt.armorStands, id)
			continue
		}
		standIDs = append(standIDs, id)
	}
	dt.mu.Unlock()

	for _, id := range checkFrames {
		s.CheckHangingSupport(id)
	}
	for _, id := range checkPaintings {
		s.CheckHangingSupport(id)
	}
	for _, id := range standIDs {
		s.tickArmorStandEnvironmentAndGravity(id)
	}
}

func isWithinDecorationReach(snap PlayerSnapshot, ent *world.Entity) bool {
	if snap.GameMode == GameModeCreative {
		return true
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	return (dx*dx + dy*dy + dz*dz) <= MaxMeleeAttackReach*MaxMeleeAttackReach
}

func (s *Server) consumeDecorationItemFromPlayer(session *PlayerSession, itemID string) {
	if session == nil {
		return
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative {
		return
	}
	norm := canonicalResourceName(itemID)
	mainSlot := session.HeldInventorySlot()
	if mainSlot >= 0 {
		held := session.InventorySlot(mainSlot)
		if !held.IsEmpty() && canonicalResourceName(held.ResolvedID()) == norm {
			rem := held.Count - 1
			if rem <= 0 {
				session.SetInventorySlot(mainSlot, world.ItemStack{})
				SetSlotItemMeta(session, mainSlot, ItemMeta{})
			} else {
				session.SetInventorySlot(mainSlot, world.NewItemStack(held.ResolvedItemID(), rem))
			}
			return
		}
	}
	offHeld := session.InventorySlot(45)
	if !offHeld.IsEmpty() && canonicalResourceName(offHeld.ResolvedID()) == norm {
		rem := offHeld.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(45, world.ItemStack{})
			SetSlotItemMeta(session, 45, ItemMeta{})
		} else {
			session.SetInventorySlot(45, world.NewItemStack(offHeld.ResolvedItemID(), rem))
		}
	}
}
