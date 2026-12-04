// Core vehicle types, constants, manager state, entity classification, wire
// packet codecs, spawning, tick dispatch, and vehicle damage/destruction.
package server

import (
	"errors"
	"math"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// Vehicle packet IDs for Minecraft 26.1.2 (protocol 775).
const (
	PlayMoveVehicleCB  int32 = protocol.PlayMoveVehicle
	PlayMoveVehicleSB  int32 = protocol.PlayMoveVehicleSB
	PlayPaddleBoatSB   int32 = protocol.PlayPaddleBoatSB
	PlayPlayerInputSB  int32 = protocol.PlayPlayerInputSB
	PlayVehicleMountCB int32 = protocol.PlaySetPassengers
)

// Additional minecart and boat/raft entity_type identifiers for 26.1.2.
const (
	EntityTypeSpawnerMinecart      = "minecraft:spawner_minecart"
	EntityTypeCommandBlockMinecart = "minecraft:command_block_minecart"

	EntityTypeOakBoat           = "minecraft:oak_boat"
	EntityTypeSpruceBoat        = "minecraft:spruce_boat"
	EntityTypeBirchBoat         = "minecraft:birch_boat"
	EntityTypeJungleBoat        = "minecraft:jungle_boat"
	EntityTypeAcaciaBoat        = "minecraft:acacia_boat"
	EntityTypeCherryBoat        = "minecraft:cherry_boat"
	EntityTypeDarkOakBoat       = "minecraft:dark_oak_boat"
	EntityTypeMangroveBoat      = "minecraft:mangrove_boat"
	EntityTypePaleOakBoat       = "minecraft:pale_oak_boat"
	EntityTypeBambooRaft        = "minecraft:bamboo_raft"
	EntityTypeOakChestBoat      = "minecraft:oak_chest_boat"
	EntityTypeSpruceChestBoat   = "minecraft:spruce_chest_boat"
	EntityTypeBirchChestBoat    = "minecraft:birch_chest_boat"
	EntityTypeJungleChestBoat   = "minecraft:jungle_chest_boat"
	EntityTypeAcaciaChestBoat   = "minecraft:acacia_chest_boat"
	EntityTypeCherryChestBoat   = "minecraft:cherry_chest_boat"
	EntityTypeDarkOakChestBoat  = "minecraft:dark_oak_chest_boat"
	EntityTypeMangroveChestBoat = "minecraft:mangrove_chest_boat"
	EntityTypePaleOakChestBoat  = "minecraft:pale_oak_chest_boat"
	EntityTypeBambooChestRaft   = "minecraft:bamboo_chest_raft"
)

// ServerboundPlayerInputPacket (0x2b) bitflags in Minecraft 26.1.2 (protocol 775).
const (
	PlayerInputFlagForward  byte = 1 << 0
	PlayerInputFlagBackward byte = 1 << 1
	PlayerInputFlagLeft     byte = 1 << 2
	PlayerInputFlagRight    byte = 1 << 3
	PlayerInputFlagJump     byte = 1 << 4
	PlayerInputFlagShift    byte = 1 << 5
	PlayerInputFlagSprint   byte = 1 << 6
)

// SynchedEntityData indices for VehicleEntity, AbstractBoat, AbstractMinecart,
// and MinecartFurnace in Minecraft 26.1.2 (protocol 775).
const (
	EntityDataVehicleHurtID         byte = 8  // INT serializer (1)
	EntityDataVehicleHurtDirID      byte = 9  // INT serializer (1)
	EntityDataVehicleDamageID       byte = 10 // FLOAT serializer (3)
	EntityDataBoatLeftPaddleID      byte = 11 // BOOLEAN serializer (8)
	EntityDataBoatRightPaddleID     byte = 12 // BOOLEAN serializer (8)
	EntityDataBoatBubbleTimeID      byte = 13 // INT serializer (1)
	EntityDataMinecartDisplayBlock  byte = 11 // OPTIONAL_BLOCK_STATE serializer (15)
	EntityDataMinecartDisplayOffset byte = 12 // INT serializer (1)
	EntityDataFurnaceMinecartFuelID byte = 13 // BOOLEAN serializer (8)
)

// Vehicle physics, capacity, fuel, fuse, and damage constants (vanilla 26.1.2).
const (
	MaxBoatPassengers      = 2
	MaxChestBoatPassengers = 1
	MaxMinecartPassengers  = 1

	HopperMinecartSlotCount = 5
	VehicleChestSlotCount   = 27

	// VehicleEntity break threshold: when accumulated wobble damage exceeds 40.0
	// (equivalent to 4.0 HP * 10), the vehicle breaks and drops its item(s).
	VehicleBreakDamageThreshold float32 = 40.0
	VehicleDamageDecayPerTick   float32 = 1.0
	VehicleHurtDurationTicks    int32   = 10

	// Minecart rail physics constants.
	MinecartMaxRailSpeed          float64 = 0.4 // 8.0 m/s
	MinecartWaterMaxRailSpeed     float64 = 0.2 // 4.0 m/s when waterlogged
	MinecartSlopeGravity          float64 = 0.0078125
	MinecartPoweredRailBoost      float64 = 0.06
	MinecartPoweredRailLaunch     float64 = 0.02
	MinecartUnpoweredRailBrake    float64 = 0.5
	MinecartDragOccupied          float64 = 0.997
	MinecartDragEmpty             float64 = 0.96
	MinecartDragContainer         float64 = 0.95
	MinecartDragFurnace           float64 = 0.94
	MinecartOffRailGravity        float64 = 0.04
	MinecartOffRailGroundFriction float64 = 0.5
	MinecartOffRailAirDrag        float64 = 0.95

	// Furnace minecart fuel constants (coal / charcoal).
	FurnaceMinecartFuelPerCoal = 3600
	FurnaceMinecartMaxFuel     = 32000
	FurnaceMinecartPushAccel   = 0.04

	// TNT minecart fuse constants.
	TNTMinecartDefaultFuseTicks = 80
	TNTMinecartRailPrimeTicks   = 80
	TNTMinecartExplosionRadius  = 4.0

	// Detector rail check interval (20 ticks = 1.0s).
	DetectorRailCheckIntervalTicks = 20

	// Boat medium friction & buoyancy constants (AbstractBoat.getWaterLevelAbove / floatBoat).
	BoatFrictionWater     float64 = 0.90
	BoatFrictionIce       float64 = 0.98
	BoatFrictionBlueIce   float64 = 0.989
	BoatFrictionLand      float64 = 0.60
	BoatFrictionAir       float64 = 0.90
	BoatGravity           float64 = 0.04
	BoatForwardAccel      float64 = 0.04
	BoatBackwardAccel     float64 = 0.005
	BoatTurnAccelDeg      float32 = 4.0
	BoatYawDecay          float32 = 0.8
	BoatMaxSubmergedTicks int     = 60
)

// PlayerInput represents a decoded ServerboundPlayerInputPacket (0x2b).
type PlayerInput struct {
	Forward  bool
	Backward bool
	Left     bool
	Right    bool
	Jump     bool
	Shift    bool
	Sprint   bool
}

// Flags returns the 26.1.2 1-byte bitfield representation of PlayerInput.
func (in PlayerInput) Flags() byte {
	var b byte
	if in.Forward {
		b |= PlayerInputFlagForward
	}
	if in.Backward {
		b |= PlayerInputFlagBackward
	}
	if in.Left {
		b |= PlayerInputFlagLeft
	}
	if in.Right {
		b |= PlayerInputFlagRight
	}
	if in.Jump {
		b |= PlayerInputFlagJump
	}
	if in.Shift {
		b |= PlayerInputFlagShift
	}
	if in.Sprint {
		b |= PlayerInputFlagSprint
	}
	return b
}

// VehicleState holds the server-side state for any active minecart or boat/raft entity.
type VehicleState struct {
	EntityID    int32
	TypeName    string
	Dimension   string
	Passengers  []int32
	Damage      float32
	HurtTime    int32
	HurtDir     int32
	CustomName  string
	LeftPaddle  bool
	RightPaddle bool
	BubbleTime  int32
	DeltaRot    float32
	Submerged   int

	// Container inventory (27 slots for chest_minecart / *_chest_boat, 5 slots for hopper_minecart).
	Items [VehicleChestSlotCount]world.ItemStack

	// Furnace minecart fields.
	Fuel  int
	PushX float64
	PushZ float64

	// TNT minecart fields (-1 when not primed).
	FuseTicks int

	// Hopper minecart fields.
	HopperEnabled    bool
	TransferCooldown int
}

// Clone returns a deep copy of VehicleState.
func (v VehicleState) Clone() VehicleState {
	cp := v
	if len(v.Passengers) > 0 {
		cp.Passengers = make([]int32, len(v.Passengers))
		copy(cp.Passengers, v.Passengers)
	}
	return cp
}

// HopperMinecartTransferHook is an optional callback that Agent C's hopper system
// can register to perform per-tick item transfers between a hopper_minecart and
// blocks/containers above or below it.
type HopperMinecartTransferHook func(s *Server, entityID int32, dim string, x, y, z float64) bool

// DetectorRailStateHook is an optional callback that Agent C's redstone system
// can register to be notified when a detector_rail changes its powered state.
type DetectorRailStateHook func(s *Server, dim string, x, y, z int, powered bool)

type serverVehicleManager struct {
	mu                  sync.Mutex
	vehicles            map[int32]*VehicleState
	byPassengerPlayer   map[*PlayerSession]int32 // session -> vehicleEntityID
	byPassengerEntity   map[int32]int32          // passengerEntityID -> vehicleEntityID
	playerInputs        map[*PlayerSession]PlayerInput
	activeDetectorRails map[dimBlockKey]int
	hopperHook          HopperMinecartTransferHook
	detectorRailHook    DetectorRailStateHook
}

var serverVehicleManagers sync.Map // map[*Server]*serverVehicleManager

func (s *Server) vehicleManager() *serverVehicleManager {
	if s == nil {
		return &serverVehicleManager{
			vehicles:            make(map[int32]*VehicleState),
			byPassengerPlayer:   make(map[*PlayerSession]int32),
			byPassengerEntity:   make(map[int32]int32),
			playerInputs:        make(map[*PlayerSession]PlayerInput),
			activeDetectorRails: make(map[dimBlockKey]int),
		}
	}
	if v, ok := serverVehicleManagers.Load(s); ok {
		return v.(*serverVehicleManager)
	}
	initMgr := &serverVehicleManager{
		vehicles:            make(map[int32]*VehicleState),
		byPassengerPlayer:   make(map[*PlayerSession]int32),
		byPassengerEntity:   make(map[int32]int32),
		playerInputs:        make(map[*PlayerSession]PlayerInput),
		activeDetectorRails: make(map[dimBlockKey]int),
	}
	actual, _ := serverVehicleManagers.LoadOrStore(s, initMgr)
	return actual.(*serverVehicleManager)
}

// RegisterHopperMinecartHook registers a callback invoked every tick for each
// enabled `minecraft:hopper_minecart` so the hopper subsystem can pull from
// containers above or push into hoppers below.
func (s *Server) RegisterHopperMinecartHook(hook HopperMinecartTransferHook) {
	if s == nil {
		return
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.hopperHook = hook
	mgr.mu.Unlock()
}

// RegisterDetectorRailHook registers a callback invoked whenever a
// `minecraft:detector_rail` changes its `powered` state due to a minecart.
func (s *Server) RegisterDetectorRailHook(hook DetectorRailStateHook) {
	if s == nil {
		return
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.detectorRailHook = hook
	mgr.mu.Unlock()
}

// --- Vehicle Classification & Item Mapping ---

// IsMinecartEntity reports whether typeName is a minecart entity type.
func IsMinecartEntity(typeName string) bool {
	norm := canonicalResourceName(typeName)
	switch norm {
	case EntityTypeMinecart, EntityTypeChestMinecart, EntityTypeFurnaceMinecart,
		EntityTypeTNTMinecart, EntityTypeHopperMinecart,
		EntityTypeSpawnerMinecart, EntityTypeCommandBlockMinecart:
		return true
	default:
		return false
	}
}

// IsBoatEntity reports whether typeName is any boat or raft entity (including chest boats/rafts).
func IsBoatEntity(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return strings.HasSuffix(norm, "_boat") || strings.HasSuffix(norm, "_raft")
}

// IsChestBoatEntity reports whether typeName is a chest boat or chest raft entity.
func IsChestBoatEntity(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return strings.HasSuffix(norm, "_chest_boat") || strings.HasSuffix(norm, "_chest_raft")
}

// IsVehicleEntity reports whether typeName is a minecart or boat/raft entity.
func IsVehicleEntity(typeName string) bool {
	return IsMinecartEntity(typeName) || IsBoatEntity(typeName)
}

// IsRideableVehicleEntity reports whether a player or mob can mount the vehicle
// (rideable `minecraft:minecart` or any boat/raft).
func IsRideableVehicleEntity(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return norm == EntityTypeMinecart || IsBoatEntity(norm)
}

// IsBoatItem reports whether itemID is a boat or raft item.
func IsBoatItem(itemID string) bool {
	return IsBoatEntity(itemID)
}

// IsContainerVehicleEntity reports whether the vehicle has an inventory screen
// (`minecraft:chest_minecart`, `minecraft:hopper_minecart`, or `*_chest_boat`/`*_chest_raft`).
func IsContainerVehicleEntity(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return norm == EntityTypeChestMinecart || norm == EntityTypeHopperMinecart || IsChestBoatEntity(norm)
}

// IsVehicleContainerEntity is an alias for IsContainerVehicleEntity.
func IsVehicleContainerEntity(typeName string) bool {
	return IsContainerVehicleEntity(typeName)
}

// MaxVehiclePassengers returns the maximum number of simultaneous passengers for typeName.
func MaxVehiclePassengers(typeName string) int {
	norm := canonicalResourceName(typeName)
	switch {
	case norm == EntityTypeMinecart:
		return MaxMinecartPassengers
	case IsChestBoatEntity(norm):
		return MaxChestBoatPassengers
	case IsBoatEntity(norm):
		return MaxBoatPassengers
	default:
		return 0
	}
}

// VehicleEntityTypeForItem maps a minecart or boat/raft item ID to its entity_type ID.
func VehicleEntityTypeForItem(itemID string) (string, bool) {
	norm := canonicalResourceName(itemID)
	if IsMinecartEntity(norm) || IsBoatEntity(norm) {
		return norm, true
	}
	return "", false
}

// VehicleDropItemForType returns the primary item ID dropped when a vehicle breaks.
func VehicleDropItemForType(typeName string) string {
	norm := canonicalResourceName(typeName)
	switch norm {
	case EntityTypeSpawnerMinecart, EntityTypeCommandBlockMinecart:
		return EntityTypeMinecart
	default:
		if IsVehicleEntity(norm) {
			return norm
		}
		return ""
	}
}

// IsRailBlockState reports whether state is any vanilla rail block (`rail`,
// `powered_rail`, `detector_rail`, `activator_rail`).
func IsRailBlockState(state uint16) bool {
	return isRailBlock(state)
}

// --- Packet Encoding & Decoding (Protocol 775 / 26.1.2) ---

// EncodePlayerInputPacket encodes a 26.1.2 ServerboundPlayerInputPacket (0x2b).
func EncodePlayerInputPacket(in PlayerInput) []byte {
	return []byte{in.Flags()}
}

// DecodePlayerInputPacket decodes a ServerboundPlayerInputPacket (0x2b),
// supporting both the 26.1.2 1-byte bitfield format and the legacy 9-byte
// (float32 xxa, float32 zza, byte flags) format.
func DecodePlayerInputPacket(r *protocol.Reader) (PlayerInput, error) {
	if r == nil || r.Remaining() == 0 {
		return PlayerInput{}, errors.New("vehicle: empty player_input packet")
	}
	if r.Remaining() >= 9 {
		xxa, err := r.Float32()
		if err != nil {
			return PlayerInput{}, err
		}
		zza, err := r.Float32()
		if err != nil {
			return PlayerInput{}, err
		}
		flags, err := r.ReadByte()
		if err != nil {
			return PlayerInput{}, err
		}
		return PlayerInput{
			Forward:  zza > 0 || (flags&PlayerInputFlagForward) != 0,
			Backward: zza < 0 || (flags&PlayerInputFlagBackward) != 0,
			Left:     xxa > 0 || (flags&PlayerInputFlagLeft) != 0,
			Right:    xxa < 0 || (flags&PlayerInputFlagRight) != 0,
			Jump:     (flags & 0x01) != 0,
			Shift:    (flags & 0x02) != 0,
		}, nil
	}
	flags, err := r.ReadByte()
	if err != nil {
		return PlayerInput{}, err
	}
	return PlayerInput{
		Forward:  (flags & PlayerInputFlagForward) != 0,
		Backward: (flags & PlayerInputFlagBackward) != 0,
		Left:     (flags & PlayerInputFlagLeft) != 0,
		Right:    (flags & PlayerInputFlagRight) != 0,
		Jump:     (flags & PlayerInputFlagJump) != 0,
		Shift:    (flags & PlayerInputFlagShift) != 0,
		Sprint:   (flags & PlayerInputFlagSprint) != 0,
	}, nil
}

// EncodeMoveVehiclePacket encodes a clientbound (0x39) or serverbound (0x22)
// move_vehicle packet: Float64(x), Float64(y), Float64(z), Float32(yaw), Float32(pitch).
func EncodeMoveVehiclePacket(x, y, z float64, yaw, pitch float32) []byte {
	w := protocol.NewWriter(32)
	w.Float64(x)
	w.Float64(y)
	w.Float64(z)
	w.Float32(yaw)
	w.Float32(pitch)
	return w.Bytes()
}

// DecodeMoveVehiclePacket decodes a move_vehicle packet.
func DecodeMoveVehiclePacket(r *protocol.Reader) (x, y, z float64, yaw, pitch float32, onGround bool, err error) {
	if r == nil {
		return 0, 0, 0, 0, 0, false, errors.New("vehicle: nil reader")
	}
	if x, err = r.Float64(); err != nil {
		return
	}
	if y, err = r.Float64(); err != nil {
		return
	}
	if z, err = r.Float64(); err != nil {
		return
	}
	if yaw, err = r.Float32(); err != nil {
		return
	}
	if pitch, err = r.Float32(); err != nil {
		return
	}
	if r.Remaining() > 0 {
		onGround, _ = r.Bool()
	}
	return
}

// EncodePaddleBoatPacket encodes a ServerboundPaddleBoatPacket (0x23):
// Bool(leftPaddleTurning), Bool(rightPaddleTurning).
func EncodePaddleBoatPacket(leftPaddle, rightPaddle bool) []byte {
	w := protocol.NewWriter(2)
	w.Bool(leftPaddle)
	w.Bool(rightPaddle)
	return w.Bytes()
}

// DecodePaddleBoatPacket decodes a ServerboundPaddleBoatPacket (0x23).
func DecodePaddleBoatPacket(r *protocol.Reader) (leftPaddle, rightPaddle bool, err error) {
	if r == nil {
		return false, false, errors.New("vehicle: nil reader")
	}
	if leftPaddle, err = r.Bool(); err != nil {
		return false, false, err
	}
	if rightPaddle, err = r.Bool(); err != nil {
		return false, false, err
	}
	return leftPaddle, rightPaddle, nil
}

// EncodeVehiclePassengersPacket encodes a ClientboundSetPassengersPacket (0x6b):
// VarInt(vehicleEntityID), VarInt(len(passengerIDs)), VarInt(passengerID)...
func EncodeVehiclePassengersPacket(vehicleEntityID int32, passengerIDs []int32) []byte {
	w := protocol.NewWriter(8 + len(passengerIDs)*4)
	w.VarInt(vehicleEntityID)
	w.VarInt(int32(len(passengerIDs)))
	for _, pid := range passengerIDs {
		w.VarInt(pid)
	}
	return w.Bytes()
}

// DecodeVehiclePassengersPacket decodes a ClientboundSetPassengersPacket (0x6b).
func DecodeVehiclePassengersPacket(r *protocol.Reader) (vehicleEntityID int32, passengerIDs []int32, err error) {
	if r == nil {
		return 0, nil, errors.New("vehicle: nil reader")
	}
	vehicleEntityID, err = r.VarInt()
	if err != nil {
		return 0, nil, err
	}
	n, err := r.VarInt()
	if err != nil || n < 0 || n > 16 {
		return 0, nil, errors.New("vehicle: invalid passenger count")
	}
	passengerIDs = make([]int32, n)
	for i := int32(0); i < n; i++ {
		passengerIDs[i], err = r.VarInt()
		if err != nil {
			return 0, nil, err
		}
	}
	return vehicleEntityID, passengerIDs, nil
}

// EncodeVehicleEntityDataPacket encodes VehicleEntity hurt/damage synched entity
// data (indices 8, 9, 10).
func EncodeVehicleEntityDataPacket(entityID, hurtTime, hurtDir int32, damage float32) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)
	w.Byte(EntityDataVehicleHurtID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(hurtTime)
	w.Byte(EntityDataVehicleHurtDirID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(hurtDir)
	w.Byte(EntityDataVehicleDamageID)
	w.VarInt(EntityDataSerializerFloat)
	w.Float32(damage)
	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeBoatPaddleDataPacket encodes AbstractBoat paddle turning and bubble time
// synched entity data (indices 11, 12, 13).
func EncodeBoatPaddleDataPacket(entityID int32, leftPaddle, rightPaddle bool, bubbleTime int32) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataBoatLeftPaddleID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(leftPaddle)
	w.Byte(EntityDataBoatRightPaddleID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(rightPaddle)
	w.Byte(EntityDataBoatBubbleTimeID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(bubbleTime)
	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeFurnaceMinecartDataPacket encodes MinecartFurnace lit fuel synched entity
// data (index 13).
func EncodeFurnaceMinecartDataPacket(entityID int32, lit bool) []byte {
	w := protocol.NewWriter(10)
	w.VarInt(entityID)
	w.Byte(EntityDataFurnaceMinecartFuelID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(lit)
	w.Byte(0xFF)
	return w.Bytes()
}

// VehicleEntityDataPackets returns the PlaySetEntityData packets reflecting the
// live wobble/hurt state, boat paddle/bubble-time state, or furnace minecart
// lit state for entityID.
func (s *Server) VehicleEntityDataPackets(entityID int32) [][]byte {
	if s == nil || entityID <= 0 {
		return nil
	}
	st, ok := s.VehicleStateByID(entityID)
	if !ok {
		return [][]byte{EncodeVehicleEntityDataPacket(entityID, 0, 1, 0.0)}
	}
	hurtDir := st.HurtDir
	if hurtDir == 0 {
		hurtDir = 1
	}
	pkts := [][]byte{
		EncodeVehicleEntityDataPacket(entityID, st.HurtTime, hurtDir, st.Damage),
	}
	if IsBoatEntity(st.TypeName) && (st.LeftPaddle || st.RightPaddle || st.BubbleTime > 0) {
		pkts = append(pkts, EncodeBoatPaddleDataPacket(entityID, st.LeftPaddle, st.RightPaddle, st.BubbleTime))
	} else if st.TypeName == EntityTypeFurnaceMinecart && st.Fuel > 0 {
		pkts = append(pkts, EncodeFurnaceMinecartDataPacket(entityID, true))
	}
	return pkts
}

// --- Spawning & State Accessors ---

// SpawnVehicle spawns a minecart or boat/raft entity of typeName in dim at
// (x, y, z) with initial yaw and tracks its VehicleState.
func (s *Server) SpawnVehicle(dim, typeName string, x, y, z float64, yaw float32) (int32, *world.Entity) {
	if s == nil || s.entities == nil {
		return 0, nil
	}
	normType := canonicalResourceName(typeName)
	if !IsVehicleEntity(normType) {
		return 0, nil
	}
	normDim := world.NormalizeDimension(dim)
	typeID := registry.EntityTypeIndex(normType)
	if typeID < 0 {
		typeID = 0
	}

	// If spawning a minecart on a rail block, snap Y to the rail height.
	if IsMinecartEntity(normType) {
		if cache := s.DimensionChunks(normDim); cache != nil {
			bx := int(math.Floor(x))
			by := int(math.Floor(y))
			bz := int(math.Floor(z))
			if isRailBlock(cache.GetBlock(bx, by, bz)) {
				y = railElevationAt(cache.GetBlock(bx, by, bz), x, by, z)
			}
		}
	}

	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  normType,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yaw,
		HeadYaw:   yaw,
		OnGround:  true,
		Health:    6.0,
		MaxHealth: 6.0,
	}
	entityID := s.entities.Add(ent)

	st := &VehicleState{
		EntityID:      entityID,
		TypeName:      normType,
		Dimension:     normDim,
		HurtDir:       1,
		FuseTicks:     -1,
		HopperEnabled: true,
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.vehicles[entityID] = st
	mgr.mu.Unlock()

	saved := s.entities.Get(entityID)
	if saved != nil {
		cp := saved.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEntityData,
			EncodeVehicleEntityDataPacket(entityID, 0, 1, 0))
	}

	// If a minecart spawns directly on a detector_rail or activator_rail, evaluate immediately.
	if IsMinecartEntity(normType) {
		s.evaluateMinecartRailTriggers(entityID)
	}
	return entityID, saved
}

func (s *Server) ensureVehicleState(entityID int32) *VehicleState {
	if s == nil || s.entities == nil || entityID <= 0 {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsVehicleEntity(ent.TypeName) {
		return nil
	}
	normType := canonicalResourceName(ent.TypeName)
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st, ok := mgr.vehicles[entityID]
	if !ok || st == nil {
		st = &VehicleState{
			EntityID:      entityID,
			TypeName:      normType,
			Dimension:     ent.EffectiveDimension(),
			HurtDir:       1,
			FuseTicks:     -1,
			HopperEnabled: true,
		}
		mgr.vehicles[entityID] = st
	}
	return st
}

// VehicleStateByID returns a snapshot of the VehicleState for entityID.
func (s *Server) VehicleStateByID(entityID int32) (VehicleState, bool) {
	if s == nil || entityID <= 0 {
		return VehicleState{}, false
	}
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return VehicleState{}, false
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return st.Clone(), true
}

// UseVehicleItemOnBlock handles placing a minecart on a rail block or a boat/raft
// on water/ground when right-clicking a block in handleUseItemOn.
func (s *Server) UseVehicleItemOnBlock(
	session *PlayerSession,
	hand int32,
	blockX, blockY, blockZ int,
	face int32,
	cursorX, cursorY, cursorZ float32,
) (int32, bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	_, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return 0, false
	}
	vehType, ok := VehicleEntityTypeForItem(stack.ResolvedID())
	if !ok {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, false
	}

	clickedState := cache.GetBlock(blockX, blockY, blockZ)
	if IsMinecartEntity(vehType) {
		// Minecarts can only be placed directly on rail blocks.
		if !isRailBlock(clickedState) {
			return 0, false
		}
		if !s.consumeHandItemOne(session, hand) {
			return 0, false
		}
		s.RecordItemUsed(session, vehType, 1)
		spawnX := float64(blockX) + 0.5
		spawnY := railElevationAt(clickedState, spawnX, blockY, float64(blockZ)+0.5)
		spawnZ := float64(blockZ) + 0.5
		id, _ := s.SpawnVehicle(dim, vehType, spawnX, spawnY, spawnZ, snap.Yaw)
		s.EmitVibration(VibrationEvent{
			Dimension:      dim,
			Type:           GameEventEntityPlace,
			X:              spawnX,
			Y:              spawnY,
			Z:              spawnZ,
			Player:         session,
			SourceEntityID: snap.EntityID,
			Sneaking:       session.IsSneaking(),
			BlockOrItemID:  vehType,
		})
		return id, id != 0
	}

	// Boats / rafts: place on top of the clicked block (or on water surface).
	var offX, offY, offZ int
	switch face {
	case 0:
		offY = -1
	case 1:
		offY = 1
	case 2:
		offZ = -1
	case 3:
		offZ = 1
	case 4:
		offX = -1
	case 5:
		offX = 1
	}
	targetX := blockX + offX
	targetY := blockY + offY
	targetZ := blockZ + offZ
	if world.BlockName(clickedState) == "minecraft:water" {
		targetX, targetY, targetZ = blockX, blockY+1, blockZ
	}
	spawnX := float64(targetX) + 0.5
	spawnY := float64(targetY)
	spawnZ := float64(targetZ) + 0.5
	if world.BlockName(cache.GetBlock(targetX, targetY-1, targetZ)) == "minecraft:water" {
		spawnY = float64(targetY) - 0.1
	}
	if !s.consumeHandItemOne(session, hand) {
		return 0, false
	}
	s.RecordItemUsed(session, vehType, 1)
	id, _ := s.SpawnVehicle(dim, vehType, spawnX, spawnY, spawnZ, snap.Yaw)
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityPlace,
		X:              spawnX,
		Y:              spawnY,
		Z:              spawnZ,
		Player:         session,
		SourceEntityID: snap.EntityID,
		Sneaking:       session.IsSneaking(),
		BlockOrItemID:  vehType,
	})
	return id, id != 0
}

// --- Per-Tick Vehicle Physics (TickVehicles) ---

// TickVehicles advances all active minecart and boat/raft entities by one server tick:
//   - Decays vehicle wobble damage and hurt timers
//   - Steps TNT minecart fuse timers and triggers detonation at 0
//   - Steps furnace minecart fuel and self-propulsion along rails
//   - Steps hopper minecart item pickup and invokes HopperMinecartTransferHook
//   - Steps minecart rail physics (powered rail boost/brake, slopes, curves, detector/activator rails)
//   - Steps boat water buoyancy, ice/land friction, and driver steering inputs
//   - Updates active detector rails
func (s *Server) TickVehicles() {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if len(mgr.vehicles) == 0 && len(mgr.activeDetectorRails) == 0 {
		mgr.mu.Unlock()
		return
	}
	ids := make([]int32, 0, len(mgr.vehicles))
	for id := range mgr.vehicles {
		ids = append(ids, id)
	}
	mgr.mu.Unlock()

	for _, id := range ids {
		s.tickSingleVehicle(id)
	}
	s.tickDetectorRails()
}

func (s *Server) tickSingleVehicle(entityID int32) {
	ent := s.entities.Get(entityID)
	if ent == nil || !IsVehicleEntity(ent.TypeName) {
		s.RemoveVehicle(entityID)
		return
	}

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st, ok := mgr.vehicles[entityID]
	if !ok || st == nil {
		mgr.mu.Unlock()
		return
	}

	// 1. Decay hurt timer and wobble damage.
	metaChanged := false
	if st.HurtTime > 0 {
		st.HurtTime--
		metaChanged = true
	}
	if st.Damage > 0 {
		st.Damage -= VehicleDamageDecayPerTick
		if st.Damage < 0 {
			st.Damage = 0
		}
		metaChanged = true
	}
	hurtTime, hurtDir, dmg := st.HurtTime, st.HurtDir, st.Damage

	// 2. Check TNT minecart fuse countdown.
	if st.TypeName == EntityTypeTNTMinecart && st.FuseTicks >= 0 {
		st.FuseTicks--
		if st.FuseTicks <= 0 {
			mgr.mu.Unlock()
			s.DetonateTNTMinecart(entityID)
			return
		}
	}
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	if metaChanged {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityData,
			EncodeVehicleEntityDataPacket(entityID, hurtTime, hurtDir, dmg))
	}

	if IsMinecartEntity(ent.TypeName) {
		s.tickSingleMinecart(entityID, ent)
	} else if IsBoatEntity(ent.TypeName) {
		s.tickSingleBoat(entityID, ent)
	}
}

func (s *Server) tryPickupMobIntoVehicle(vehicleID int32, dim string, x, y, z float64) {
	cx, cz := int32(int64(math.Floor(x))>>4), int32(int64(math.Floor(z))>>4)
	nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
	for i := range nearby {
		other := &nearby[i]
		if other.ID == vehicleID || other.IsItem() || other.IsExperienceOrb() ||
			IsVehicleEntity(other.TypeName) || IsDecorationEntity(other.TypeName) ||
			other.EffectiveDimension() != dim {
			continue
		}
		if math.Abs(other.X-x) <= 0.8 && math.Abs(other.Y-y) <= 0.8 && math.Abs(other.Z-z) <= 0.8 {
			if _, ok := s.MountEntityOnVehicle(other.ID, vehicleID); ok {
				return
			}
		}
	}
}

// --- Vehicle Damage, Destruction & Item Drops (6) ---

// DamageVehicle applies damage to a minecart or boat/raft entity:
//   - In Creative mode (attacker in Creative) or when accumulated wobble damage
//     exceeds 40.0 (or damage * 10 > 40.0), destroys the vehicle immediately,
//     dismounts all passengers, and drops the vehicle item + any container contents.
//   - Returns true if the vehicle was destroyed.
func (s *Server) DamageVehicle(entityID int32, damage float32, attacker *PlayerSession) (destroyed bool) {
	if s == nil || s.entities == nil || entityID <= 0 || damage <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsVehicleEntity(ent.TypeName) {
		return false
	}
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return false
	}

	creativeInstantBreak := attacker != nil && attacker.Snapshot().GameMode == GameModeCreative
	wobbleDelta := damage * 10.0

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st.HurtDir = -st.HurtDir
	if st.HurtDir == 0 {
		st.HurtDir = 1
	}
	st.HurtTime = VehicleHurtDurationTicks
	st.Damage += wobbleDelta
	curDamage := st.Damage
	hurtDir := st.HurtDir
	typeName := st.TypeName
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityDamage,
		X:              ent.X,
		Y:              ent.Y,
		Z:              ent.Z,
		Player:         attacker,
		SourceEntityID: entityID,
	})

	if !creativeInstantBreak && curDamage <= VehicleBreakDamageThreshold {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityData,
			EncodeVehicleEntityDataPacket(entityID, VehicleHurtDurationTicks, hurtDir, curDamage))
		return false
	}

	// Vehicle broke!
	if typeName == EntityTypeTNTMinecart && damage >= 4.0 && !creativeInstantBreak {
		s.PrimeTNTMinecart(entityID, 20)
		return true
	}
	s.DestroyVehicle(entityID, !creativeInstantBreak)
	return true
}

// DestroyVehicle dismounts all passengers, drops the vehicle item and any stored
// container items (when dropItems is true and doTileDrops is enabled), and
// removes the vehicle entity from the world.
func (s *Server) DestroyVehicle(entityID int32, dropItems bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsVehicleEntity(ent.TypeName) {
		return false
	}
	dim := ent.EffectiveDimension()
	vx, vy, vz := ent.X, ent.Y, ent.Z
	typeName := canonicalResourceName(ent.TypeName)

	st, hadState := s.VehicleStateByID(entityID)
	s.DismountAllVehiclePassengers(entityID)
	s.RemoveVehicle(entityID)

	if dropItems && s.DoTileDrops() {
		if dropID := VehicleDropItemForType(typeName); dropID != "" {
			s.SpawnItemEntityInDimension(dim, vx, vy+0.25, vz, world.NewNamedItemStack(dropID, 1))
		}
		if hadState && IsContainerVehicleEntity(typeName) {
			slotCount := VehicleChestSlotCount
			if typeName == EntityTypeHopperMinecart {
				slotCount = HopperMinecartSlotCount
			}
			for i := 0; i < slotCount; i++ {
				if !st.Items[i].IsEmpty() {
					s.SpawnItemEntityInDimension(dim, vx, vy+0.25, vz, st.Items[i])
				}
			}
		}
	}
	return true
}

// RemoveVehicle removes a vehicle entity and cleans up its VehicleState.
func (s *Server) RemoveVehicle(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	s.DismountAllVehiclePassengers(entityID)
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	delete(mgr.vehicles, entityID)
	mgr.mu.Unlock()

	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			dim := ent.EffectiveDimension()
			cp := ent.ChunkPos()
			s.entities.Remove(entityID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{entityID}))
		}
	}
}
