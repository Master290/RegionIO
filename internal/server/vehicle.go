// Core vehicle types, constants, manager state, entity classification, wire
// packet codecs, spawning, tick dispatch, and vehicle damage/destruction.
package server

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"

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
	BoatFrictionSlime     float64 = 0.80
	BoatFrictionLand      float64 = 0.45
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
	FuseTicks       int
	FallDistance    float64
	LastImpactSpeed float64

	// Hopper minecart fields.
	HopperEnabled    bool
	TransferCooldown int

	kind vehicleKind
}

type vehicleKind uint8

const (
	vehicleKindUnknown vehicleKind = iota
	vehicleKindMinecart
	vehicleKindChestMinecart
	vehicleKindFurnaceMinecart
	vehicleKindTNTMinecart
	vehicleKindHopperMinecart
	vehicleKindOtherMinecart
	vehicleKindBoat
	vehicleKindChestBoat
)

func (k vehicleKind) isMinecart() bool {
	return k >= vehicleKindMinecart && k <= vehicleKindOtherMinecart
}

func (k vehicleKind) isBoat() bool {
	return k == vehicleKindBoat || k == vehicleKindChestBoat
}

func (k vehicleKind) maxPassengers() int {
	switch k {
	case vehicleKindMinecart:
		return MaxMinecartPassengers
	case vehicleKindChestBoat:
		return MaxChestBoatPassengers
	case vehicleKindBoat:
		return MaxBoatPassengers
	default:
		return 0
	}
}

func fastCanonicalVehicleName(s string) string {
	if len(s) > 10 && s[0] == 'm' && s[9] == ':' && s[:10] == "minecraft:" {
		clean := true
		for i := 10; i < len(s); i++ {
			c := s[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' {
				clean = false
				break
			}
		}
		if clean {
			return s
		}
	}
	return canonicalResourceName(s)
}

func classifyVehicleKind(typeName string) vehicleKind {
	norm := fastCanonicalVehicleName(typeName)
	switch norm {
	case EntityTypeMinecart:
		return vehicleKindMinecart
	case EntityTypeChestMinecart:
		return vehicleKindChestMinecart
	case EntityTypeFurnaceMinecart:
		return vehicleKindFurnaceMinecart
	case EntityTypeTNTMinecart:
		return vehicleKindTNTMinecart
	case EntityTypeHopperMinecart:
		return vehicleKindHopperMinecart
	case EntityTypeSpawnerMinecart, EntityTypeCommandBlockMinecart:
		return vehicleKindOtherMinecart
	}
	if strings.HasSuffix(norm, "_chest_boat") || strings.HasSuffix(norm, "_chest_raft") {
		return vehicleKindChestBoat
	}
	if strings.HasSuffix(norm, "_boat") || strings.HasSuffix(norm, "_raft") {
		return vehicleKindBoat
	}
	return vehicleKindUnknown
}

// --- Precomputed [65536] Block-State LUT for Vehicle Physics ---

const (
	// Bits 0..3: rail shape (0..9)
	vblkRailShapeMask uint16 = 0x000F

	vblkRailShapeNS       uint16 = 0
	vblkRailShapeEW       uint16 = 1
	vblkRailShapeAscEast  uint16 = 2
	vblkRailShapeAscWest  uint16 = 3
	vblkRailShapeAscNorth uint16 = 4
	vblkRailShapeAscSouth uint16 = 5
	vblkRailShapeSE       uint16 = 6
	vblkRailShapeSW       uint16 = 7
	vblkRailShapeNW       uint16 = 8
	vblkRailShapeNE       uint16 = 9

	// Bits 4..6: rail kind (0 = none, 1 = rail, 2 = powered_rail, 3 = detector_rail, 4 = activator_rail)
	vblkRailKindShift uint16 = 4
	vblkRailKindMask  uint16 = 0x0070

	vblkRailKindNone      uint16 = 0 << vblkRailKindShift
	vblkRailKindNormal    uint16 = 1 << vblkRailKindShift
	vblkRailKindPowered   uint16 = 2 << vblkRailKindShift
	vblkRailKindDetector  uint16 = 3 << vblkRailKindShift
	vblkRailKindActivator uint16 = 4 << vblkRailKindShift

	// Bit 7: block state property powered == "true"
	vblkPoweredBit uint16 = 1 << 7

	// Bits 8..10: boat/vehicle surface or hazard class
	vblkSurfaceShift uint16 = 8
	vblkSurfaceMask  uint16 = 0x0700

	vblkSurfaceNone       uint16 = 0 << vblkSurfaceShift
	vblkSurfaceWater      uint16 = 1 << vblkSurfaceShift
	vblkSurfaceBubbleUp   uint16 = 2 << vblkSurfaceShift
	vblkSurfaceBubbleDrag uint16 = 3 << vblkSurfaceShift
	vblkSurfaceBlueIce    uint16 = 4 << vblkSurfaceShift
	vblkSurfaceIce        uint16 = 5 << vblkSurfaceShift
	vblkSurfaceLilyPad    uint16 = 6 << vblkSurfaceShift
	vblkSurfaceTNTIgnite  uint16 = 7 << vblkSurfaceShift

	// Bit 11: isPassableBlock(state)
	vblkPassableBit uint16 = 1 << 11

	// Bit 12: waterlogged == "true"
	vblkWaterloggedBit uint16 = 1 << 12

	// Bit 13: minecraft:slime_block (boat slipperiness = 0.80)
	vblkSlimeBit uint16 = 1 << 13
)

var (
	vehicleBlockTableOnce sync.Once
	vehicleBlockTable     [65536]uint16
	// detectorRailToggleTable[shape][waterlogged][powered] -> detector_rail block state ID
	detectorRailToggleTable [10][2][2]uint16
	railShapeNames          = [10]string{
		vblkRailShapeNS:       "north_south",
		vblkRailShapeEW:       "east_west",
		vblkRailShapeAscEast:  "ascending_east",
		vblkRailShapeAscWest:  "ascending_west",
		vblkRailShapeAscNorth: "ascending_north",
		vblkRailShapeAscSouth: "ascending_south",
		vblkRailShapeSE:       "south_east",
		vblkRailShapeSW:       "south_west",
		vblkRailShapeNW:       "north_west",
		vblkRailShapeNE:       "north_east",
	}
)

func initVehicleBlockTable() {
	vehicleBlockTableOnce.Do(func() {
		for id := 0; id < 65536; id++ {
			st := uint16(id)
			var info uint16
			if isPassableBlock(st) {
				info |= vblkPassableBit
			}
			name, props, ok := world.BlockStateProperties(st)
			if !ok || name == "" {
				vehicleBlockTable[id] = info
				continue
			}
			if props["powered"] == "true" {
				info |= vblkPoweredBit
			}
			if props["waterlogged"] == "true" {
				info |= vblkWaterloggedBit
			}
			var railKind uint16
			switch name {
			case "minecraft:rail":
				railKind = vblkRailKindNormal
			case "minecraft:powered_rail":
				railKind = vblkRailKindPowered
			case "minecraft:detector_rail":
				railKind = vblkRailKindDetector
			case "minecraft:activator_rail":
				railKind = vblkRailKindActivator
			case "minecraft:water":
				info |= vblkSurfaceWater
			case "minecraft:bubble_column":
				if props["drag"] == "true" {
					info |= vblkSurfaceBubbleDrag
				} else {
					info |= vblkSurfaceBubbleUp
				}
			case "minecraft:blue_ice":
				info |= vblkSurfaceBlueIce
			case "minecraft:ice", "minecraft:packed_ice", "minecraft:frosted_ice":
				info |= vblkSurfaceIce
			case "minecraft:slime_block":
				info |= vblkSlimeBit
			case "minecraft:lily_pad":
				info |= vblkSurfaceLilyPad
			case "minecraft:fire", "minecraft:soul_fire", "minecraft:lava":
				info |= vblkSurfaceTNTIgnite
			}
			if railKind != 0 {
				var shape uint16
				switch props["shape"] {
				case "east_west":
					shape = vblkRailShapeEW
				case "ascending_east":
					shape = vblkRailShapeAscEast
				case "ascending_west":
					shape = vblkRailShapeAscWest
				case "ascending_north":
					shape = vblkRailShapeAscNorth
				case "ascending_south":
					shape = vblkRailShapeAscSouth
				case "south_east":
					shape = vblkRailShapeSE
				case "south_west":
					shape = vblkRailShapeSW
				case "north_west":
					shape = vblkRailShapeNW
				case "north_east":
					shape = vblkRailShapeNE
				default:
					shape = vblkRailShapeNS
				}
				info |= railKind | shape
				if railKind == vblkRailKindDetector && shape < 10 {
					wl := 0
					if info&vblkWaterloggedBit != 0 {
						wl = 1
					}
					pw := 0
					if info&vblkPoweredBit != 0 {
						pw = 1
					}
					detectorRailToggleTable[shape][wl][pw] = st
				}
			}
			vehicleBlockTable[id] = info
		}
	})
}

func isVehicleRailState(state uint16) bool {
	initVehicleBlockTable()
	return vehicleBlockTable[state]&vblkRailKindMask != 0
}

func vehicleColStateAt(col []uint16, loY, hiY, y int) uint16 {
	if y >= loY && y <= hiY {
		return col[y-loY]
	}
	return 0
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
	byVehiclePlayers    map[int32][]*PlayerSession
	playerInputs        map[*PlayerSession]PlayerInput
	activeDetectorRails map[dimBlockKey]int
	hopperHook          HopperMinecartTransferHook
	detectorRailHook    DetectorRailStateHook
	vehicleCount        atomic.Int32
	detectorRailCount   atomic.Int32
}

var serverVehicleManagers sync.Map // map[*Server]*serverVehicleManager

func newServerVehicleManager() *serverVehicleManager {
	return &serverVehicleManager{
		vehicles:            make(map[int32]*VehicleState),
		byPassengerPlayer:   make(map[*PlayerSession]int32),
		byPassengerEntity:   make(map[int32]int32),
		byVehiclePlayers:    make(map[int32][]*PlayerSession),
		playerInputs:        make(map[*PlayerSession]PlayerInput),
		activeDetectorRails: make(map[dimBlockKey]int),
	}
}

func (s *Server) vehicleManager() *serverVehicleManager {
	if s == nil {
		return newServerVehicleManager()
	}
	if v, ok := serverVehicleManagers.Load(s); ok {
		return v.(*serverVehicleManager)
	}
	initMgr := newServerVehicleManager()
	actual, _ := serverVehicleManagers.LoadOrStore(s, initMgr)
	return actual.(*serverVehicleManager)
}

func (s *Server) peekVehicleManager() *serverVehicleManager {
	if s == nil {
		return nil
	}
	if v, ok := serverVehicleManagers.Load(s); ok {
		return v.(*serverVehicleManager)
	}
	return nil
}

// addVehiclePlayerLocked records session in byVehiclePlayers[vehicleID]. Caller must hold mgr.mu.
func (mgr *serverVehicleManager) addVehiclePlayerLocked(vehicleID int32, session *PlayerSession) {
	if mgr.byVehiclePlayers == nil {
		mgr.byVehiclePlayers = make(map[int32][]*PlayerSession)
	}
	list := mgr.byVehiclePlayers[vehicleID]
	for _, existing := range list {
		if existing == session {
			return
		}
	}
	mgr.byVehiclePlayers[vehicleID] = append(list, session)
}

// removeVehiclePlayerLocked removes session from byVehiclePlayers[vehicleID]. Caller must hold mgr.mu.
func (mgr *serverVehicleManager) removeVehiclePlayerLocked(vehicleID int32, session *PlayerSession) {
	list := mgr.byVehiclePlayers[vehicleID]
	for i, existing := range list {
		if existing == session {
			list[i] = list[len(list)-1]
			list[len(list)-1] = nil
			list = list[:len(list)-1]
			if len(list) == 0 {
				delete(mgr.byVehiclePlayers, vehicleID)
			} else {
				mgr.byVehiclePlayers[vehicleID] = list
			}
			return
		}
	}
}

// collectVehiclePlayersLocked copies active mounted player sessions for vehicleID
// into dst, lazily pruning any session removed via cleanupServerPlayerSubMaps.
// Caller must hold mgr.mu.
func (mgr *serverVehicleManager) collectVehiclePlayersLocked(vehicleID int32, dst []*PlayerSession) []*PlayerSession {
	list := mgr.byVehiclePlayers[vehicleID]
	if len(list) == 0 {
		return dst
	}
	writeIdx := 0
	for i := 0; i < len(list); i++ {
		sess := list[i]
		if sess != nil && mgr.byPassengerPlayer[sess] == vehicleID {
			list[writeIdx] = sess
			writeIdx++
			dst = append(dst, sess)
		}
	}
	if writeIdx != len(list) {
		for i := writeIdx; i < len(list); i++ {
			list[i] = nil
		}
		if writeIdx == 0 {
			delete(mgr.byVehiclePlayers, vehicleID)
		} else {
			mgr.byVehiclePlayers[vehicleID] = list[:writeIdx]
		}
	}
	return dst
}

// --- Pooled Per-Tick Scratch Buffers & Lightweight Player Broadcasts ---

type vehiclePlayerSnap struct {
	session  *PlayerSession
	dim      string
	pcx, pcz int32
	viewDist int32
}

type vehicleTickScratch struct {
	ids            []int32
	entIdx         map[int32]int
	entities       []world.Entity
	mobIdxs        []int
	itemIdxs       []int
	hasAllEntities bool
	itemsDirty     bool
	detectorKeys   []dimBlockKey
	pickupIDs      []int32
	sessions       []*PlayerSession
	players        []vehiclePlayerSnap
	pktBuf         []byte
	overworldCache *world.Cache
	lastDim        string
	lastCache      *world.Cache
}

func newVehicleTickScratch() any {
	return &vehicleTickScratch{
		ids:          make([]int32, 0, 32),
		entIdx:       make(map[int32]int, 32),
		entities:     make([]world.Entity, 0, 64),
		mobIdxs:      make([]int, 0, 32),
		itemIdxs:     make([]int, 0, 16),
		detectorKeys: make([]dimBlockKey, 0, 8),
		pickupIDs:    make([]int32, 0, 8),
		sessions:     make([]*PlayerSession, 0, 16),
		players:      make([]vehiclePlayerSnap, 0, 16),
		pktBuf:       make([]byte, 0, 80),
	}
}

var vehicleTickScratchPool = sync.Pool{
	New: newVehicleTickScratch,
}

func acquireVehicleTickScratch() *vehicleTickScratch {
	sc := vehicleTickScratchPool.Get().(*vehicleTickScratch)
	sc.ids = sc.ids[:0]
	clear(sc.entIdx)
	sc.entities = sc.entities[:0]
	sc.mobIdxs = sc.mobIdxs[:0]
	sc.itemIdxs = sc.itemIdxs[:0]
	sc.hasAllEntities = false
	sc.itemsDirty = false
	sc.detectorKeys = sc.detectorKeys[:0]
	sc.pickupIDs = sc.pickupIDs[:0]
	sc.sessions = sc.sessions[:0]
	sc.players = sc.players[:0]
	sc.pktBuf = sc.pktBuf[:0]
	sc.overworldCache = nil
	sc.lastDim = ""
	sc.lastCache = nil
	return sc
}

func releaseVehicleTickScratch(sc *vehicleTickScratch) {
	if cap(sc.ids) > 1024 {
		sc.ids = make([]int32, 0, 32)
	} else {
		sc.ids = sc.ids[:0]
	}
	if len(sc.entIdx) > 1024 {
		sc.entIdx = make(map[int32]int, 32)
	} else {
		clear(sc.entIdx)
	}
	clear(sc.entities)
	if cap(sc.entities) > 1024 {
		sc.entities = make([]world.Entity, 0, 64)
	} else {
		sc.entities = sc.entities[:0]
	}
	if cap(sc.mobIdxs) > 512 {
		sc.mobIdxs = make([]int, 0, 32)
	} else {
		sc.mobIdxs = sc.mobIdxs[:0]
	}
	if cap(sc.itemIdxs) > 512 {
		sc.itemIdxs = make([]int, 0, 16)
	} else {
		sc.itemIdxs = sc.itemIdxs[:0]
	}
	sc.hasAllEntities = false
	sc.itemsDirty = false
	if cap(sc.detectorKeys) > 256 {
		sc.detectorKeys = make([]dimBlockKey, 0, 8)
	} else {
		sc.detectorKeys = sc.detectorKeys[:0]
	}
	if cap(sc.pickupIDs) > 256 {
		sc.pickupIDs = make([]int32, 0, 8)
	} else {
		sc.pickupIDs = sc.pickupIDs[:0]
	}
	clear(sc.sessions)
	if cap(sc.sessions) > 256 {
		sc.sessions = make([]*PlayerSession, 0, 16)
	} else {
		sc.sessions = sc.sessions[:0]
	}
	clear(sc.players)
	if cap(sc.players) > 256 {
		sc.players = make([]vehiclePlayerSnap, 0, 16)
	} else {
		sc.players = sc.players[:0]
	}
	if cap(sc.pktBuf) > 1024 {
		sc.pktBuf = make([]byte, 0, 80)
	} else {
		sc.pktBuf = sc.pktBuf[:0]
	}
	sc.overworldCache = nil
	sc.lastDim = ""
	sc.lastCache = nil
	vehicleTickScratchPool.Put(sc)
}

func (s *Server) snapshotVehiclePlayers(sc *vehicleTickScratch) {
	sc.players = sc.players[:0]
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	sessions := sc.sessions[:0]
	for _, p := range s.players {
		if p != nil && p.IsJoined() && p.send != nil {
			sessions = append(sessions, p)
		}
	}
	s.playersMu.RUnlock()
	sc.sessions = sessions

	for _, p := range sessions {
		p.mu.RLock()
		px := p.position[0]
		pz := p.position[2]
		vd := int32(p.viewDist)
		p.mu.RUnlock()
		sc.players = append(sc.players, vehiclePlayerSnap{
			session:  p,
			dim:      p.Dimension(),
			pcx:      int32(int64(math.Floor(px)) >> 4),
			pcz:      int32(int64(math.Floor(pz)) >> 4),
			viewDist: vd,
		})
	}
}

func (sc *vehicleTickScratch) updatePlayerChunkPos(sess *PlayerSession, vx, vz float64) {
	if len(sc.players) == 0 {
		return
	}
	ncx := int32(int64(math.Floor(vx)) >> 4)
	ncz := int32(int64(math.Floor(vz)) >> 4)
	for i := range sc.players {
		if sc.players[i].session == sess {
			sc.players[i].pcx = ncx
			sc.players[i].pcz = ncz
			return
		}
	}
}

func (s *Server) vehicleDimensionCache(sc *vehicleTickScratch, dim string) *world.Cache {
	if dim == "" || dim == world.DimensionOverworld {
		if sc.overworldCache != nil {
			return sc.overworldCache
		}
		c := s.DimensionChunks(world.DimensionOverworld)
		sc.overworldCache = c
		return c
	}
	if sc.lastCache != nil && sc.lastDim == dim {
		return sc.lastCache
	}
	c := s.DimensionChunks(dim)
	sc.lastDim = dim
	sc.lastCache = c
	return c
}

func broadcastVehicleTeleport(sc *vehicleTickScratch, dim string, cx, cz int32, e *world.Entity) {
	if len(sc.players) == 0 {
		return
	}
	var body []byte
	for i := range sc.players {
		p := &sc.players[i]
		if p.dim != dim || chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = encodeTeleportEntityPacket(sc.pktBuf[:0], e)
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlayTeleportEntity, body)
	}
}

func broadcastVehicleEntityData(sc *vehicleTickScratch, dim string, cx, cz, entityID, hurtTime, hurtDir int32, damage float32) {
	if len(sc.players) == 0 {
		return
	}
	var body []byte
	for i := range sc.players {
		p := &sc.players[i]
		if p.dim != dim || chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = appendVehicleEntityDataPacket(sc.pktBuf[:0], entityID, hurtTime, hurtDir, damage)
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlaySetEntityData, body)
	}
}

func broadcastBoatPaddleData(sc *vehicleTickScratch, dim string, cx, cz, entityID int32, leftPaddle, rightPaddle bool, bubbleTime int32) {
	if len(sc.players) == 0 {
		return
	}
	var body []byte
	for i := range sc.players {
		p := &sc.players[i]
		if p.dim != dim || chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = appendBoatPaddleDataPacket(sc.pktBuf[:0], entityID, leftPaddle, rightPaddle, bubbleTime)
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlaySetEntityData, body)
	}
}

func broadcastFurnaceMinecartData(sc *vehicleTickScratch, dim string, cx, cz, entityID int32, lit bool) {
	if len(sc.players) == 0 {
		return
	}
	var body []byte
	for i := range sc.players {
		p := &sc.players[i]
		if p.dim != dim || chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = appendFurnaceMinecartDataPacket(sc.pktBuf[:0], entityID, lit)
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlaySetEntityData, body)
	}
}

func broadcastVehicleRemoveEntity(sc *vehicleTickScratch, dim string, cx, cz, entityID int32) {
	if len(sc.players) == 0 {
		return
	}
	var body []byte
	var ids [1]int32
	ids[0] = entityID
	for i := range sc.players {
		p := &sc.players[i]
		if p.dim != dim || chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = encodeRemoveEntitiesPacket(sc.pktBuf[:0], ids[:])
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlayRemoveEntities, body)
	}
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
	norm := fastCanonicalVehicleName(typeName)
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
	norm := fastCanonicalVehicleName(typeName)
	return strings.HasSuffix(norm, "_boat") || strings.HasSuffix(norm, "_raft")
}

// IsChestBoatEntity reports whether typeName is a chest boat or chest raft entity.
func IsChestBoatEntity(typeName string) bool {
	norm := fastCanonicalVehicleName(typeName)
	return strings.HasSuffix(norm, "_chest_boat") || strings.HasSuffix(norm, "_chest_raft")
}

// IsVehicleEntity reports whether typeName is a minecart or boat/raft entity.
func IsVehicleEntity(typeName string) bool {
	return classifyVehicleKind(typeName) != vehicleKindUnknown
}

// IsRideableVehicleEntity reports whether a player or mob can mount the vehicle
// (rideable `minecraft:minecart` or any boat/raft).
func IsRideableVehicleEntity(typeName string) bool {
	k := classifyVehicleKind(typeName)
	return k == vehicleKindMinecart || k.isBoat()
}

// IsBoatItem reports whether itemID is a boat or raft item.
func IsBoatItem(itemID string) bool {
	return IsBoatEntity(itemID)
}

// IsContainerVehicleEntity reports whether the vehicle has an inventory screen
// (`minecraft:chest_minecart`, `minecraft:hopper_minecart`, or `*_chest_boat`/`*_chest_raft`).
func IsContainerVehicleEntity(typeName string) bool {
	k := classifyVehicleKind(typeName)
	return k == vehicleKindChestMinecart || k == vehicleKindHopperMinecart || k == vehicleKindChestBoat
}

// IsVehicleContainerEntity is an alias for IsContainerVehicleEntity.
func IsVehicleContainerEntity(typeName string) bool {
	return IsContainerVehicleEntity(typeName)
}

// MaxVehiclePassengers returns the maximum number of simultaneous passengers for typeName.
func MaxVehiclePassengers(typeName string) int {
	return classifyVehicleKind(typeName).maxPassengers()
}

// VehicleEntityTypeForItem maps a minecart or boat/raft item ID to its entity_type ID.
func VehicleEntityTypeForItem(itemID string) (string, bool) {
	norm := fastCanonicalVehicleName(itemID)
	if classifyVehicleKind(norm) != vehicleKindUnknown {
		return norm, true
	}
	return "", false
}

// VehicleDropItemForType returns the primary item ID dropped when a vehicle breaks.
func VehicleDropItemForType(typeName string) string {
	norm := fastCanonicalVehicleName(typeName)
	switch norm {
	case EntityTypeSpawnerMinecart, EntityTypeCommandBlockMinecart:
		return EntityTypeMinecart
	default:
		if classifyVehicleKind(norm) != vehicleKindUnknown {
			return norm
		}
		return ""
	}
}

// IsRailBlockState reports whether state is any vanilla rail block (`rail`,
// `powered_rail`, `detector_rail`, `activator_rail`).
func IsRailBlockState(state uint16) bool {
	return isVehicleRailState(state)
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

func appendVehicleEntityDataPacket(dst []byte, entityID, hurtTime, hurtDir int32, damage float32) []byte {
	dst = protocol.AppendVarInt(dst, entityID)
	dst = append(dst, EntityDataVehicleHurtID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerInt)
	dst = protocol.AppendVarInt(dst, hurtTime)
	dst = append(dst, EntityDataVehicleHurtDirID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerInt)
	dst = protocol.AppendVarInt(dst, hurtDir)
	dst = append(dst, EntityDataVehicleDamageID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerFloat)
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(damage))
	return append(dst, 0xFF)
}

// EncodeVehicleEntityDataPacket encodes VehicleEntity hurt/damage synched entity
// data (indices 8, 9, 10).
func EncodeVehicleEntityDataPacket(entityID, hurtTime, hurtDir int32, damage float32) []byte {
	return appendVehicleEntityDataPacket(make([]byte, 0, 24), entityID, hurtTime, hurtDir, damage)
}

func appendBoatPaddleDataPacket(dst []byte, entityID int32, leftPaddle, rightPaddle bool, bubbleTime int32) []byte {
	dst = protocol.AppendVarInt(dst, entityID)
	dst = append(dst, EntityDataBoatLeftPaddleID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerBool)
	dst = appendBoolByte(dst, leftPaddle)
	dst = append(dst, EntityDataBoatRightPaddleID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerBool)
	dst = appendBoolByte(dst, rightPaddle)
	dst = append(dst, EntityDataBoatBubbleTimeID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerInt)
	dst = protocol.AppendVarInt(dst, bubbleTime)
	return append(dst, 0xFF)
}

// EncodeBoatPaddleDataPacket encodes AbstractBoat paddle turning and bubble time
// synched entity data (indices 11, 12, 13).
func EncodeBoatPaddleDataPacket(entityID int32, leftPaddle, rightPaddle bool, bubbleTime int32) []byte {
	return appendBoatPaddleDataPacket(make([]byte, 0, 20), entityID, leftPaddle, rightPaddle, bubbleTime)
}

func appendFurnaceMinecartDataPacket(dst []byte, entityID int32, lit bool) []byte {
	dst = protocol.AppendVarInt(dst, entityID)
	dst = append(dst, EntityDataFurnaceMinecartFuelID)
	dst = protocol.AppendVarInt(dst, EntityDataSerializerBool)
	dst = appendBoolByte(dst, lit)
	return append(dst, 0xFF)
}

// EncodeFurnaceMinecartDataPacket encodes MinecartFurnace lit fuel synched entity
// data (index 13).
func EncodeFurnaceMinecartDataPacket(entityID int32, lit bool) []byte {
	return appendFurnaceMinecartDataPacket(make([]byte, 0, 10), entityID, lit)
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
	normType := fastCanonicalVehicleName(typeName)
	kind := classifyVehicleKind(normType)
	if kind == vehicleKindUnknown {
		return 0, nil
	}
	normDim := world.NormalizeDimension(dim)
	typeID := registry.EntityTypeIndex(normType)
	if typeID < 0 {
		typeID = 0
	}

	// If spawning a minecart on a rail block, snap Y to the rail height.
	if kind.isMinecart() {
		if cache := s.DimensionChunks(normDim); cache != nil {
			bx := int(math.Floor(x))
			by := int(math.Floor(y))
			bz := int(math.Floor(z))
			if railSt := cache.GetBlock(bx, by, bz); isVehicleRailState(railSt) {
				y = railElevationAt(railSt, x, by, z)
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
		kind:          kind,
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.vehicles[entityID] = st
	mgr.vehicleCount.Store(int32(len(mgr.vehicles)))
	mgr.mu.Unlock()

	saved := s.entities.Get(entityID)
	if saved != nil && s.hasConnectedPlayers() {
		cp := saved.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEntityData,
			EncodeVehicleEntityDataPacket(entityID, 0, 1, 0))
	}

	// If a minecart spawns directly on a detector_rail or activator_rail, evaluate immediately.
	if kind.isMinecart() {
		s.evaluateMinecartRailTriggers(entityID)
	}
	return entityID, saved
}

func (s *Server) ensureVehicleState(entityID int32) *VehicleState {
	if s == nil || s.entities == nil || entityID <= 0 {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return nil
	}
	normType := fastCanonicalVehicleName(ent.TypeName)
	kind := classifyVehicleKind(normType)
	if kind == vehicleKindUnknown {
		return nil
	}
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
			kind:          kind,
		}
		mgr.vehicles[entityID] = st
		mgr.vehicleCount.Store(int32(len(mgr.vehicles)))
	} else if st.kind == vehicleKindUnknown {
		st.kind = kind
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
		if !isVehicleRailState(clickedState) {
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
	mgr := s.peekVehicleManager()
	if mgr == nil {
		return
	}
	hasVehicles := mgr.vehicleCount.Load() > 0
	hasDetectors := mgr.detectorRailCount.Load() > 0
	if !hasVehicles && !hasDetectors {
		return
	}
	initVehicleBlockTable()

	sc := acquireVehicleTickScratch()
	defer releaseVehicleTickScratch(sc)

	if hasVehicles {
		mgr.mu.Lock()
		for id := range mgr.vehicles {
			sc.ids = append(sc.ids, id)
		}
		mgr.mu.Unlock()

		if len(sc.ids) > 0 {
			s.snapshotVehiclePlayers(sc)
			// Batch-snapshot all entities into pooled scratch when entity count is
			// reasonable relative to active vehicles, eliminating N heap-allocated
			// EntityManager.Get calls and N*9 chunk-bucket scans for pickup checks.
			entCount := s.entities.Count()
			batchLimit := len(sc.ids) * 8
			if batchLimit < 64 {
				batchLimit = 64
			}
			if batchLimit > 512 {
				batchLimit = 512
			}
			if entCount > 0 && entCount <= batchLimit {
				for _, id := range sc.ids {
					sc.entIdx[id] = -1
				}
				sc.entities = s.entities.AppendAll(sc.entities[:0])
				for i := range sc.entities {
					e := &sc.entities[i]
					if _, isVeh := sc.entIdx[e.ID]; isVeh {
						sc.entIdx[e.ID] = i
					} else if e.IsItem() {
						if !e.IsExperienceOrb() && !e.Item.IsEmpty() {
							sc.itemIdxs = append(sc.itemIdxs, i)
						}
					} else if !e.IsExperienceOrb() && !IsVehicleEntity(e.TypeName) && !IsDecorationEntity(e.TypeName) {
						sc.mobIdxs = append(sc.mobIdxs, i)
					}
				}
				sc.hasAllEntities = true
			}

			for _, id := range sc.ids {
				var ent *world.Entity
				if sc.hasAllEntities {
					if idx := sc.entIdx[id]; idx >= 0 {
						ent = &sc.entities[idx]
					}
				} else {
					ent = s.entities.Get(id)
				}
				s.tickSingleVehicleWithCtx(mgr, sc, id, ent)
			}
		}
	}
	if hasDetectors || mgr.detectorRailCount.Load() > 0 {
		s.tickDetectorRailsWithCtx(mgr, sc)
	}
}

type vehicleTickSnap struct {
	kind             vehicleKind
	passIDs          [MaxBoatPassengers]int32
	extraPassIDs     []int32
	passCount        int
	passSessions     [MaxBoatPassengers]*PlayerSession
	extraSessions    []*PlayerSession
	passSessionCount int
	driverInput      PlayerInput
	hasDriver        bool

	// Boat fields
	deltaRot    float32
	submerged   int
	bubbleTime  int32
	leftPaddle  bool
	rightPaddle bool

	// Minecart fields
	furnaceLitChanged bool
	furnaceNowLit     bool
	furnaceFueled     bool
	furnaceFuelRem    int
	pushX, pushZ      float64
	fallDistance      float64
	hopperEnabled     bool
	hopperHook        HopperMinecartTransferHook
}

func (s *Server) tickSingleVehicleWithCtx(mgr *serverVehicleManager, sc *vehicleTickScratch, entityID int32, ent *world.Entity) {
	if ent == nil {
		s.RemoveVehicle(entityID)
		return
	}

	var snap vehicleTickSnap
	var (
		metaChanged     bool
		hurtTime        int32
		hurtDir         int32
		dmg             float32
		detonateTNTCart bool
		entKind         vehicleKind
	)

	mgr.mu.Lock()
	st, ok := mgr.vehicles[entityID]
	if !ok || st == nil {
		mgr.mu.Unlock()
		return
	}
	kind := st.kind
	if kind == vehicleKindUnknown {
		kind = classifyVehicleKind(st.TypeName)
		st.kind = kind
	}
	if ent.TypeName == st.TypeName {
		entKind = kind
	} else {
		entKind = classifyVehicleKind(ent.TypeName)
	}
	if entKind == vehicleKindUnknown {
		mgr.mu.Unlock()
		s.RemoveVehicle(entityID)
		return
	}
	snap.kind = kind

	// 1. Decay hurt timer and wobble damage.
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
	hurtTime, hurtDir, dmg = st.HurtTime, st.HurtDir, st.Damage

	// 2. Check TNT minecart fuse countdown.
	if kind == vehicleKindTNTMinecart && st.FuseTicks >= 0 {
		st.FuseTicks--
		if st.FuseTicks <= 0 {
			detonateTNTCart = true
		}
	}

	if !detonateTNTCart {
		// 3. Snapshot passengers, mounted player sessions, and driver input in O(1).
		snap.passCount = len(st.Passengers)
		if snap.passCount > 0 {
			if snap.passCount <= len(snap.passIDs) {
				copy(snap.passIDs[:], st.Passengers)
			} else {
				snap.extraPassIDs = append([]int32(nil), st.Passengers...)
			}
			var sessBuf [MaxBoatPassengers]*PlayerSession
			sessions := mgr.collectVehiclePlayersLocked(entityID, sessBuf[:0])
			snap.passSessionCount = len(sessions)
			if snap.passSessionCount <= len(snap.passSessions) {
				copy(snap.passSessions[:], sessions)
			} else {
				snap.extraSessions = append([]*PlayerSession(nil), sessions...)
			}
			driverID := st.Passengers[0]
			for _, sess := range sessions {
				if sess.EntityID == driverID || (sess.EntityID == 0 && driverID == -1) {
					snap.driverInput = mgr.playerInputs[sess]
					snap.hasDriver = true
					break
				}
			}
		}

		// 4. Snapshot subtype-specific fields (and step furnace fuel).
		if kind.isMinecart() {
			if kind == vehicleKindFurnaceMinecart && st.Fuel > 0 {
				snap.furnaceFueled = true
				snap.furnaceFuelRem = st.Fuel
				st.Fuel--
				snap.pushX, snap.pushZ = st.PushX, st.PushZ
				if st.Fuel == 0 {
					st.PushX, st.PushZ = 0, 0
					snap.furnaceLitChanged = true
					snap.furnaceNowLit = false
				}
			} else if kind == vehicleKindTNTMinecart {
				snap.fallDistance = st.FallDistance
			}
			snap.hopperEnabled = st.HopperEnabled
			snap.hopperHook = mgr.hopperHook
		} else {
			snap.deltaRot = st.DeltaRot
			snap.submerged = st.Submerged
			snap.bubbleTime = st.BubbleTime
			snap.leftPaddle = st.LeftPaddle
			snap.rightPaddle = st.RightPaddle
		}
	}
	mgr.mu.Unlock()

	if detonateTNTCart {
		sc.itemsDirty = true
		s.DetonateTNTMinecart(entityID)
		return
	}

	dim := ent.EffectiveDimension()
	if metaChanged {
		cp := ent.ChunkPos()
		broadcastVehicleEntityData(sc, dim, cp.X, cp.Z, entityID, hurtTime, hurtDir, dmg)
	}

	if entKind.isMinecart() {
		s.tickSingleMinecartWithCtx(mgr, sc, entityID, ent, dim, &snap)
	} else if entKind.isBoat() {
		s.tickSingleBoatWithCtx(mgr, sc, entityID, ent, dim, &snap)
	}
}

func (s *Server) tryPickupMobIntoVehicleWithScratch(sc *vehicleTickScratch, vehicleID int32, dim string, x, y, z float64) {
	if sc.hasAllEntities {
		if len(sc.mobIdxs) == 0 {
			return
		}
		for _, idx := range sc.mobIdxs {
			other := &sc.entities[idx]
			if other.ID == vehicleID {
				continue
			}
			if math.Abs(other.X-x) > 0.8 || math.Abs(other.Y-y) > 0.8 || math.Abs(other.Z-z) > 0.8 {
				continue
			}
			if other.EffectiveDimension() != dim {
				continue
			}
			if _, ok := s.MountEntityOnVehicle(other.ID, vehicleID); ok {
				return
			}
		}
		return
	}
	cx, cz := int32(int64(math.Floor(x))>>4), int32(int64(math.Floor(z))>>4)
	candidates := sc.pickupIDs[:0]
	s.entities.ForEachInChunkRange(cx, cz, 1, func(other world.Entity) {
		if other.ID == vehicleID || other.IsItem() || other.IsExperienceOrb() {
			return
		}
		if math.Abs(other.X-x) > 0.8 || math.Abs(other.Y-y) > 0.8 || math.Abs(other.Z-z) > 0.8 {
			return
		}
		if other.EffectiveDimension() != dim || IsVehicleEntity(other.TypeName) || IsDecorationEntity(other.TypeName) {
			return
		}
		candidates = append(candidates, other.ID)
	})
	sc.pickupIDs = candidates
	for _, mobID := range candidates {
		if _, ok := s.MountEntityOnVehicle(mobID, vehicleID); ok {
			return
		}
	}
}

func (s *Server) tryPickupMobIntoVehicle(vehicleID int32, dim string, x, y, z float64) {
	sc := acquireVehicleTickScratch()
	defer releaseVehicleTickScratch(sc)
	s.tryPickupMobIntoVehicleWithScratch(sc, vehicleID, dim, x, y, z)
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

	creativeInstantBreak := false
	if attacker != nil {
		attacker.mu.RLock()
		creativeInstantBreak = attacker.gameMode == GameModeCreative
		attacker.mu.RUnlock()
	}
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
	delete(mgr.byVehiclePlayers, entityID)
	mgr.vehicleCount.Store(int32(len(mgr.vehicles)))
	mgr.mu.Unlock()

	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			dim := ent.EffectiveDimension()
			cp := ent.ChunkPos()
			s.entities.Remove(entityID)
			if s.hasConnectedPlayers() {
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
					encodeRemoveEntitiesPacket(nil, []int32{entityID}))
			}
		}
	}
}
