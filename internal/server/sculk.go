package server

import (
	"cmp"
	"context"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/world"
)

// Vanilla 26.1.2 Sculk, Vibration, Shrieker, and Catalyst constants.
const (
	// SculkSensorRadius is the listening radius (8 blocks) of a normal minecraft:sculk_sensor.
	SculkSensorRadius = 8.0
	// CalibratedSculkSensorRadius is the listening radius (16 blocks) of a minecraft:calibrated_sculk_sensor.
	CalibratedSculkSensorRadius = 16.0

	// SculkSensorActiveTicks is the active phase duration (30 ticks = 1.5s) of a normal sculk_sensor.
	SculkSensorActiveTicks = 30
	// CalibratedSculkSensorActiveTicks is the active phase duration (10 ticks = 0.5s) of a calibrated_sculk_sensor.
	CalibratedSculkSensorActiveTicks = 10
	// SculkSensorCooldownTicks is the cooldown phase duration (10 ticks = 0.5s) for both sensor types.
	SculkSensorCooldownTicks = 10

	// SculkSensorPhase values for the "sculk_sensor_phase" block state property.
	SculkSensorPhaseInactive = "inactive"
	SculkSensorPhaseActive   = "active"
	SculkSensorPhaseCooldown = "cooldown"

	// SculkShriekerRelayRadius is the maximum distance (8 blocks) at which an
	// activating sculk sensor's tendrils_clicking reaches a sculk_shrieker.
	SculkShriekerRelayRadius = 8.0
	// SculkShriekerDurationTicks is the duration (90 ticks = 4.5s) a sculk_shrieker stays shrieking=true.
	SculkShriekerDurationTicks = 90
	// SculkShriekerDarknessRadius is the radius (40 blocks) within which players receive Darkness.
	SculkShriekerDarknessRadius = 40.0
	// SculkShriekerDarknessDurationTicks is the duration (260 ticks = 13s) of Darkness applied by a shrieker.
	SculkShriekerDarknessDurationTicks = 260

	// WardenWarningMaxLevel is the maximum player warning level (4) before a Warden summon is attempted.
	WardenWarningMaxLevel = 4
	// WardenWarningCooldownTicks is the 200-tick (10s) cooldown between player warning level increments.
	WardenWarningCooldownTicks = 200
	// WardenWarningDecayTicks is the 12000-tick (10min) interval after which a player's warning level decays by 1.
	WardenWarningDecayTicks = 12000
	// WardenWarningCopyRadius is the 48-block check diameter (`WARNING_CHECK_DIAMETER = 48`) for nearby Wardens.
	WardenWarningCopyRadius = 48.0
	// WardenPlayerSearchRadius is `WardenSpawnTracker.PLAYER_SEARCH_RADIUS` (`16.0` blocks)
	// within which nearby players share warning levels.
	WardenPlayerSearchRadius = 16.0

	// SculkCatalystListenRadius is the radius (8 blocks) within which a sculk_catalyst absorbs mob death XP.
	SculkCatalystListenRadius = 8.0
	// SculkCatalystBloomTicks is the duration (8 ticks) a sculk_catalyst stays bloom=true after absorbing XP.
	SculkCatalystBloomTicks = 8
	// SculkActivatorChargeThreshold is `SculkSpreader.GROWTH_SPAWN_COST` (`10`).
	SculkActivatorChargeThreshold = 10

	// Sound events for sculk blocks.
	SoundSculkSensorClicking     = "minecraft:block.sculk_sensor.clicking"
	SoundSculkSensorClickingStop = "minecraft:block.sculk_sensor.clicking_stop"
	SoundAmethystBlockResonate   = "minecraft:block.amethyst_block.resonate"
	SoundSculkShriekerShriek     = "minecraft:block.sculk_shrieker.shriek"
	SoundSculkCatalystBloom      = "minecraft:block.sculk_catalyst.bloom"
	SoundSculkBlockSpread        = "minecraft:block.sculk.spread"
)

// Canonical vanilla 26.1.2 GameEvent identifiers.
const (
	// Frequency 1: Movement in any medium
	GameEventStep       = "minecraft:step"
	GameEventSwim       = "minecraft:swim"
	GameEventFlap       = "minecraft:flap"
	GameEventEntityMove = "minecraft:entity_move"
	GameEventResonate1  = "minecraft:resonate_1"

	// Frequency 2: Landing on any surface
	GameEventHitGround      = "minecraft:hit_ground"
	GameEventSplash         = "minecraft:splash"
	GameEventProjectileLand = "minecraft:projectile_land"
	GameEventResonate2      = "minecraft:resonate_2"

	// Frequency 3: Item interactions / shooting projectiles / playing instruments
	GameEventItemInteractStart  = "minecraft:item_interact_start"
	GameEventItemInteractFinish = "minecraft:item_interact_finish"
	GameEventProjectileShoot    = "minecraft:projectile_shoot"
	GameEventInstrumentPlay     = "minecraft:instrument_play"
	GameEventResonate3          = "minecraft:resonate_3"

	// Frequency 4: Gliding with elytra, unequip, or unique mob actions
	GameEventElytraGlide  = "minecraft:elytra_glide"
	GameEventUnequip      = "minecraft:unequip"
	GameEventEntityAction = "minecraft:entity_action"
	GameEventEntityRoar   = "minecraft:entity_roar"
	GameEventEntityShake  = "minecraft:entity_shake"
	GameEventResonate4    = "minecraft:resonate_4"

	// Frequency 5: Dismounting a mob or equipping gear
	GameEventEntityDismount = "minecraft:entity_dismount"
	GameEventEquip          = "minecraft:equip"
	GameEventResonate5      = "minecraft:resonate_5"

	// Frequency 6: Mounting a mob, shearing, or interacting with a mob
	GameEventEntityMount    = "minecraft:entity_mount"
	GameEventEntityInteract = "minecraft:entity_interact"
	GameEventShear          = "minecraft:shear"
	GameEventResonate6      = "minecraft:resonate_6"

	// Frequency 7: A mob or player taking damage
	GameEventEntityDamage = "minecraft:entity_damage"
	GameEventResonate7    = "minecraft:resonate_7"

	// Frequency 8: Consuming items (drinking or eating)
	GameEventDrink     = "minecraft:drink"
	GameEventEat       = "minecraft:eat"
	GameEventResonate8 = "minecraft:resonate_8"

	// Frequency 9: Blocks "deactivating" (closing containers/doors, unpressing buttons/plates)
	GameEventContainerClose  = "minecraft:container_close"
	GameEventBlockClose      = "minecraft:block_close"
	GameEventBlockDeactivate = "minecraft:block_deactivate"
	GameEventBlockDetach     = "minecraft:block_detach"
	GameEventResonate9       = "minecraft:resonate_9"

	// Frequency 10: Blocks "activating" (opening containers/doors, pressing buttons/plates, note blocks, fuse)
	GameEventContainerOpen = "minecraft:container_open"
	GameEventBlockOpen     = "minecraft:block_open"
	GameEventBlockActivate = "minecraft:block_activate"
	GameEventBlockAttach   = "minecraft:block_attach"
	GameEventNoteBlockPlay = "minecraft:note_block_play"
	GameEventPrimeFuse     = "minecraft:prime_fuse"
	GameEventJukeboxPlay   = "minecraft:jukebox_play"
	GameEventResonate10    = "minecraft:resonate_10"

	// Frequency 11: Blocks changing
	GameEventBlockChange = "minecraft:block_change"
	GameEventJukeboxStop = "minecraft:jukebox_stop_play"
	GameEventResonate11  = "minecraft:resonate_11"

	// Frequency 12: Blocks being destroyed or picking up fluids
	GameEventBlockDestroy = "minecraft:block_destroy"
	GameEventFluidPickup  = "minecraft:fluid_pickup"
	GameEventResonate12   = "minecraft:resonate_12"

	// Frequency 13: Blocks or fluids being placed
	GameEventBlockPlace = "minecraft:block_place"
	GameEventFluidPlace = "minecraft:fluid_place"
	GameEventResonate13 = "minecraft:resonate_13"

	// Frequency 14: Entities being created, teleporting, or lightning strike
	GameEventEntityPlace     = "minecraft:entity_place"
	GameEventLightningStrike = "minecraft:lightning_strike"
	GameEventTeleport        = "minecraft:teleport"
	GameEventResonate14      = "minecraft:resonate_14"

	// Frequency 15: Entities dying or explosions
	GameEventEntityDie  = "minecraft:entity_die"
	GameEventExplode    = "minecraft:explode"
	GameEventResonate15 = "minecraft:resonate_15"

	// Non-sensor sculk / Warden game events (frequency 0 in VIBRATION_FREQUENCY_FOR_EVENT):
	GameEventShriek                      = "minecraft:shriek"
	GameEventSculkSensorTendrilsClicking = "minecraft:sculk_sensor_tendrils_clicking"
)

func canonicalGameEvent(event string) string {
	// Fast path for already-canonical "minecraft:<lowercase_ident>" constants.
	if strings.HasPrefix(event, "minecraft:") && len(event) > len("minecraft:") {
		clean := true
		for i := len("minecraft:"); i < len(event); i++ {
			c := event[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
				clean = false
				break
			}
		}
		if clean {
			return event
		}
	}
	s := strings.ToLower(strings.TrimSpace(event))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}

// Read-only canonical vibration frequency lookup mirroring vanilla 26.1.2
// `VIBRATION_FREQUENCY_FOR_EVENT` (55 entries) to avoid strings.ToLower/TrimSpace
// on already-canonical game event constants.
var sculkFreqByCanonicalEvent = map[string]int{
	GameEventStep:               1,
	GameEventSwim:               1,
	GameEventFlap:               1,
	GameEventResonate1:          1,
	GameEventProjectileLand:     2,
	GameEventHitGround:          2,
	GameEventSplash:             2,
	GameEventResonate2:          2,
	GameEventItemInteractFinish: 3,
	GameEventProjectileShoot:    3,
	GameEventInstrumentPlay:     3,
	GameEventResonate3:          3,
	GameEventEntityAction:       4,
	GameEventElytraGlide:        4,
	GameEventUnequip:            4,
	GameEventResonate4:          4,
	GameEventEntityDismount:     5,
	GameEventEquip:              5,
	GameEventResonate5:          5,
	GameEventEntityInteract:     6,
	GameEventShear:              6,
	GameEventEntityMount:        6,
	GameEventResonate6:          6,
	GameEventEntityDamage:       7,
	GameEventResonate7:          7,
	GameEventDrink:              8,
	GameEventEat:                8,
	GameEventResonate8:          8,
	GameEventContainerClose:     9,
	GameEventBlockClose:         9,
	GameEventBlockDeactivate:    9,
	GameEventBlockDetach:        9,
	GameEventResonate9:          9,
	GameEventContainerOpen:      10,
	GameEventBlockOpen:          10,
	GameEventBlockActivate:      10,
	GameEventBlockAttach:        10,
	GameEventPrimeFuse:          10,
	GameEventNoteBlockPlay:      10,
	GameEventResonate10:         10,
	GameEventBlockChange:        11,
	GameEventResonate11:         11,
	GameEventBlockDestroy:       12,
	GameEventFluidPickup:        12,
	GameEventResonate12:         12,
	GameEventBlockPlace:         13,
	GameEventFluidPlace:         13,
	GameEventResonate13:         13,
	GameEventEntityPlace:        14,
	GameEventLightningStrike:    14,
	GameEventTeleport:           14,
	GameEventResonate14:         14,
	GameEventEntityDie:          15,
	GameEventExplode:            15,
	GameEventResonate15:         15,
}

var resonateEventByFreq = [16]string{
	1:  GameEventResonate1,
	2:  GameEventResonate2,
	3:  GameEventResonate3,
	4:  GameEventResonate4,
	5:  GameEventResonate5,
	6:  GameEventResonate6,
	7:  GameEventResonate7,
	8:  GameEventResonate8,
	9:  GameEventResonate9,
	10: GameEventResonate10,
	11: GameEventResonate11,
	12: GameEventResonate12,
	13: GameEventResonate13,
	14: GameEventResonate14,
	15: GameEventResonate15,
}

// VibrationFrequency returns the exact vanilla 26.1.2 `VIBRATION_FREQUENCY_FOR_EVENT`
// (`1..15`) for gameEvent, or `0` if gameEvent is not in `#minecraft:vibrations`.
func VibrationFrequency(gameEvent string) int {
	if f, ok := sculkFreqByCanonicalEvent[gameEvent]; ok {
		return f
	}
	// Fast reject for known non-vibration canonical events and empty strings.
	if gameEvent == "" || gameEvent == GameEventShriek || gameEvent == GameEventSculkSensorTendrilsClicking {
		return 0
	}
	if strings.HasPrefix(gameEvent, "minecraft:") {
		// Check if already canonical lowercase (if so, absent from table => 0).
		clean := true
		for i := len("minecraft:"); i < len(gameEvent); i++ {
			c := gameEvent[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
				clean = false
				break
			}
		}
		if clean {
			return 0
		}
	}
	return world.VibrationFrequency(gameEvent)
}

// ResonateGameEvent returns the canonical "minecraft:resonate_<1..15>" game
// event identifier for a vibration frequency in 1..15.
func ResonateGameEvent(freq int) string {
	if freq < 1 || freq > 15 {
		return ""
	}
	return resonateEventByFreq[freq]
}

// SculkSensorSignalForDistance calculates the redstone power output (1..15) of a
// sculk sensor or calibrated sculk sensor for a vibration at distance dist
// within maxDist, matching vanilla `VibrationSystem.getRedstoneStrengthForDistance`:
//
//	max(1, 15 - floor((15.0 / maxDist) * float32(dist)))
func SculkSensorSignalForDistance(dist, maxDist float64) int {
	return world.SculkSensorSignalForDistance(dist, maxDist)
}

// VibrationTravelTicks returns the total travel delay in game ticks from emission
// for a vibration traveling distance blocks (`max(1, floor(float32(distance)))`).
func VibrationTravelTicks(distance float64) int {
	if distance <= 1.0 {
		return 1
	}
	return int(math.Floor(float64(float32(distance))))
}

// --- Sculk Block State Wrappers & Zero-Alloc Lookup Tables ---

const (
	sculkMetaKindShift     = 14
	sculkMetaKindMask      = 3 << sculkMetaKindShift
	sculkMetaKindSensor    = 1 << sculkMetaKindShift
	sculkMetaKindShrieker  = 2 << sculkMetaKindShift
	sculkMetaKindWool      = 3 << sculkMetaKindShift
	sculkMetaWoolBit       = 1 << 0
	sculkMetaWoolCarpetBit = 1 << 1
)

var (
	sculkFastTablesOnce        sync.Once
	sculkSensorStateTable      [3][16][2]uint16
	calibratedSensorStateTable [4][3][16][2]uint16
	sculkShriekerStateTable    [2][2][2]uint16
	sculkBlockMetaTable        [65536]uint16
	sculkPhaseNames            = [3]string{SculkSensorPhaseInactive, SculkSensorPhaseActive, SculkSensorPhaseCooldown}
	sculkFacingNames           = [4]string{"north", "south", "west", "east"}
)

func initSculkFastTables() {
	sculkFastTablesOnce.Do(func() {
		for pi, phase := range sculkPhaseNames {
			for p := 0; p <= 15; p++ {
				for wi := 0; wi <= 1; wi++ {
					wl := wi == 1
					st := world.SculkSensorBlockState(phase, p, wl)
					sculkSensorStateTable[pi][p][wi] = st
					if st != world.StateAir {
						meta := uint16(sculkMetaKindSensor) | uint16(p) | (uint16(pi) << 4)
						if wl {
							meta |= 1 << 6
						}
						sculkBlockMetaTable[st] = meta
					}
					for fi, facing := range sculkFacingNames {
						cst := world.CalibratedSculkSensorBlockState(facing, phase, p, wl)
						calibratedSensorStateTable[fi][pi][p][wi] = cst
						if cst != world.StateAir {
							meta := uint16(sculkMetaKindSensor) | uint16(p) | (uint16(pi) << 4) | (1 << 7) | (uint16(fi) << 8)
							if wl {
								meta |= 1 << 6
							}
							sculkBlockMetaTable[cst] = meta
						}
					}
				}
			}
		}
		for ci := 0; ci <= 1; ci++ {
			for si := 0; si <= 1; si++ {
				for wi := 0; wi <= 1; wi++ {
					st := world.SculkShriekerBlockState(ci == 1, si == 1, wi == 1)
					sculkShriekerStateTable[ci][si][wi] = st
					if st != world.StateAir {
						sculkBlockMetaTable[st] = uint16(sculkMetaKindShrieker) | uint16(ci) | (uint16(si) << 1) | (uint16(wi) << 2)
					}
				}
			}
		}
		colors := [16]string{
			"white", "orange", "magenta", "light_blue",
			"yellow", "lime", "pink", "gray",
			"light_gray", "cyan", "purple", "blue",
			"brown", "green", "red", "black",
		}
		for _, c := range colors {
			if st, ok := world.BlockStateIDByProperties("minecraft:"+c+"_wool", nil); ok && st != world.StateAir {
				sculkBlockMetaTable[st] = uint16(sculkMetaKindWool) | sculkMetaWoolBit | sculkMetaWoolCarpetBit
			}
			if st, ok := world.BlockStateIDByProperties("minecraft:"+c+"_carpet", nil); ok && st != world.StateAir {
				sculkBlockMetaTable[st] = uint16(sculkMetaKindWool) | sculkMetaWoolCarpetBit
			}
		}
	})
}

func sculkPhaseIndex(phase string) int {
	switch phase {
	case SculkSensorPhaseActive:
		return 1
	case SculkSensorPhaseCooldown:
		return 2
	default:
		return 0
	}
}

func sculkFacingIndex(facing string) int {
	switch facing {
	case "south":
		return 1
	case "west":
		return 2
	case "east":
		return 3
	default:
		return 0
	}
}

// SculkBlockState returns the block state ID for `minecraft:sculk`.
func SculkBlockState() uint16 {
	return world.SculkBlockState()
}

// SculkCatalystBlockState returns the block state ID for `minecraft:sculk_catalyst`
// with the given `bloom` property.
func SculkCatalystBlockState(bloom bool) uint16 {
	return world.SculkCatalystBlockState(bloom)
}

// ParseSculkCatalystState reports whether state is a `minecraft:sculk_catalyst`
// and whether its `bloom` property is true.
func ParseSculkCatalystState(state uint16) (bloom, ok bool) {
	return world.ParseSculkCatalystState(state)
}

// IsSculkCatalystBlock reports whether state is `minecraft:sculk_catalyst`.
func IsSculkCatalystBlock(state uint16) bool {
	return world.IsSculkCatalystBlock(state)
}

// SculkSensorBlockState returns the block state ID for `minecraft:sculk_sensor`.
func SculkSensorBlockState(phase string, power int, waterlogged bool) uint16 {
	initSculkFastTables()
	if power < 0 {
		power = 0
	} else if power > 15 {
		power = 15
	}
	wi := 0
	if waterlogged {
		wi = 1
	}
	return sculkSensorStateTable[sculkPhaseIndex(phase)][power][wi]
}

// CalibratedSculkSensorBlockState returns the block state ID for
// `minecraft:calibrated_sculk_sensor`.
func CalibratedSculkSensorBlockState(facing, phase string, power int, waterlogged bool) uint16 {
	initSculkFastTables()
	if power < 0 {
		power = 0
	} else if power > 15 {
		power = 15
	}
	wi := 0
	if waterlogged {
		wi = 1
	}
	return calibratedSensorStateTable[sculkFacingIndex(facing)][sculkPhaseIndex(phase)][power][wi]
}

// ParseSculkSensorState extracts the properties of a `minecraft:sculk_sensor`
// or `minecraft:calibrated_sculk_sensor` block state.
func ParseSculkSensorState(state uint16) (phase string, power int, waterlogged, calibrated bool, facing string, ok bool) {
	initSculkFastTables()
	meta := sculkBlockMetaTable[state]
	if meta&sculkMetaKindMask != sculkMetaKindSensor {
		return "", 0, false, false, "", false
	}
	power = int(meta & 0xF)
	phase = sculkPhaseNames[(meta>>4)&3]
	waterlogged = (meta & (1 << 6)) != 0
	calibrated = (meta & (1 << 7)) != 0
	if calibrated {
		facing = sculkFacingNames[(meta>>8)&3]
	}
	return phase, power, waterlogged, calibrated, facing, true
}

// IsSculkSensorBlock reports whether state is `minecraft:sculk_sensor` or
// `minecraft:calibrated_sculk_sensor`.
func IsSculkSensorBlock(state uint16) bool {
	initSculkFastTables()
	return sculkBlockMetaTable[state]&sculkMetaKindMask == sculkMetaKindSensor
}

// IsCalibratedSculkSensorBlock reports whether state is `minecraft:calibrated_sculk_sensor`.
func IsCalibratedSculkSensorBlock(state uint16) bool {
	initSculkFastTables()
	meta := sculkBlockMetaTable[state]
	return meta&sculkMetaKindMask == sculkMetaKindSensor && (meta&(1<<7)) != 0
}

// SculkShriekerBlockState returns the block state ID for `minecraft:sculk_shrieker`.
func SculkShriekerBlockState(canSummon, shrieking, waterlogged bool) uint16 {
	initSculkFastTables()
	ci, si, wi := 0, 0, 0
	if canSummon {
		ci = 1
	}
	if shrieking {
		si = 1
	}
	if waterlogged {
		wi = 1
	}
	return sculkShriekerStateTable[ci][si][wi]
}

// ParseSculkShriekerState extracts the properties of a `minecraft:sculk_shrieker` block state.
func ParseSculkShriekerState(state uint16) (canSummon, shrieking, waterlogged, ok bool) {
	initSculkFastTables()
	meta := sculkBlockMetaTable[state]
	if meta&sculkMetaKindMask != sculkMetaKindShrieker {
		return false, false, false, false
	}
	return (meta & 1) != 0, (meta & 2) != 0, (meta & 4) != 0, true
}

// IsSculkShriekerBlock reports whether state is `minecraft:sculk_shrieker`.
func IsSculkShriekerBlock(state uint16) bool {
	initSculkFastTables()
	return sculkBlockMetaTable[state]&sculkMetaKindMask == sculkMetaKindShrieker
}

// SculkVeinBlockState returns the block state ID for `minecraft:sculk_vein`
// with the specified attached faces ("down", "up", "north", "south", "west", "east")
// and waterlogged flag. At least one face must be true (defaults to "down": "true").
func SculkVeinBlockState(faces map[string]bool, waterlogged bool) uint16 {
	down := faces != nil && faces["down"]
	up := faces != nil && faces["up"]
	north := faces != nil && faces["north"]
	south := faces != nil && faces["south"]
	east := faces != nil && faces["east"]
	west := faces != nil && faces["west"]
	if !down && !up && !north && !south && !west && !east {
		down = true
	}
	return world.SculkVeinBlockState(down, up, north, south, east, west, waterlogged)
}

// IsSculkReplaceableBlock reports whether state is in vanilla `#minecraft:sculk_replaceable`
// and can be converted into `minecraft:sculk` by a `sculk_catalyst`.
func IsSculkReplaceableBlock(state uint16) bool {
	return world.IsSculkReplaceableBlock(state)
}

// IsWoolBlock reports whether state is one of the 16 wool blocks (`*_wool`,
// `#minecraft:occludes_vibration_signals`).
func IsWoolBlock(state uint16) bool {
	initSculkFastTables()
	meta := sculkBlockMetaTable[state]
	return meta&sculkMetaKindMask == sculkMetaKindWool && (meta&sculkMetaWoolBit) != 0
}

// IsWoolOrCarpetBlock reports whether state is a wool block (`*_wool`) or wool
// carpet (`*_carpet`) in vanilla `#minecraft:dampens_vibrations`.
func IsWoolOrCarpetBlock(state uint16) bool {
	initSculkFastTables()
	meta := sculkBlockMetaTable[state]
	return meta&sculkMetaKindMask == sculkMetaKindWool && (meta&sculkMetaWoolCarpetBit) != 0
}

// IsWoolOrCarpetName reports whether blockOrItemName is a wool block or wool carpet.
func IsWoolOrCarpetName(blockOrItemName string) bool {
	return world.IsWoolOrCarpetName(blockOrItemName)
}

// IsVibrationOccluded checks whether all 6 nudged rays between the block centers
// of (srcX, srcY, srcZ) and (dstX, dstY, dstZ) are occluded by `#minecraft:occludes_vibration_signals`
// (`*_wool`), matching `VibrationSystem.Listener.isOccluded` in `26.1.2.jar`.
func IsVibrationOccluded(getBlock func(x, y, z int) uint16, srcX, srcY, srcZ, dstX, dstY, dstZ float64) bool {
	return world.IsVibrationOccluded(getBlock, srcX, srcY, srcZ, dstX, dstY, dstZ)
}

// --- Sculk Runtime State, Pending Vibrations, Warning Tracker & Persistence ---

// VibrationSource describes the optional actor/context that caused a game event.
type VibrationSource struct {
	Player        *PlayerSession
	EntityID      int32
	Sneaking      bool
	BlockOrItemID string // optional block/item identifier involved in the event (e.g. placed/broken block)
}

// PendingVibration represents an in-flight or candidate vibration traveling toward a sculk sensor.
type PendingVibration struct {
	Event          string
	Frequency      int
	SourceX        float64
	SourceY        float64
	SourceZ        float64
	Distance       float64
	MaxDistance    float64
	TicksRemaining int
	Player         *PlayerSession
	EntityID       int32
	IsResonance    bool
}

// SculkSensorBlockEntity tracks the persistent and in-flight state of a
// `minecraft:sculk_sensor` or `minecraft:calibrated_sculk_sensor`.
type SculkSensorBlockEntity struct {
	Dimension              string
	X, Y, Z                int
	Calibrated             bool
	Phase                  string
	PhaseTicks             int
	Power                  int
	LastVibrationFrequency int
	Pending                *PendingVibration
	Listener               world.VibrationSystemData
}

// SculkShriekerBlockEntity tracks the `warning_level`, `listener`, and shrieking
// timer of a `minecraft:sculk_shrieker`.
type SculkShriekerBlockEntity struct {
	Dimension      string
	X, Y, Z        int
	CanSummon      bool
	WarningLevel   int
	ShriekingTicks int
	CooldownTicks  int
	TargetPlayer   *PlayerSession
	Listener       world.VibrationSystemData
}

// SculkCatalystBlockEntity tracks the `bloom` timer and `SculkSpreader` cursors
// of a `minecraft:sculk_catalyst`.
type SculkCatalystBlockEntity struct {
	Dimension  string
	X, Y, Z    int
	BloomTicks int
	Cursors    []world.SculkChargeCursor
	rng        *rand.Rand
}

// PlayerWardenTracker tracks a player's vanilla `warden_spawn_tracker` state
// (warning level 0..4, 200-tick cooldown, and 12000-tick decay timer).
type PlayerWardenTracker struct {
	mu                    sync.Mutex
	WarningLevel          int
	CooldownTicks         int
	TicksSinceLastWarning int
	active                atomic.Bool
}

// WardenSummonHookFunc is the callback signature for Agent A to spawn a Warden
// when a `can_summon=true` sculk shrieker reaches warning level 4.
type WardenSummonHookFunc func(dim string, spawnX, spawnY, spawnZ float64, shriekerX, shriekerY, shriekerZ int, triggerPlayer *PlayerSession) bool

// WardenPresentPredicateFunc reports whether an active Warden already exists
// within `radius` blocks of (x, y, z) in `dim` (vanilla WardenSpawnTracker
// suppresses warning escalation when a Warden is within 48 blocks).
type WardenPresentPredicateFunc func(dim string, x, y, z float64, radius float64) bool

type sculkChunkKey struct {
	dim string
	cx  int32
	cz  int32
}

type indexedSculkSensor struct {
	x, y, z    int
	calibrated bool
	phase      string
	power      int
}

type indexedSculkShrieker struct {
	x, y, z   int
	canSummon bool
	shrieking bool
}

type sculkSectionSnapshot struct {
	sensors   []indexedSculkSensor
	shriekers []indexedSculkShrieker
	woolBits  *[64]uint64 // nil when !hasWool or uncached fallback
	woolMinX  uint8
	woolMaxX  uint8
	woolMinY  uint8
	woolMaxY  uint8
	woolMinZ  uint8
	woolMaxZ  uint8
	hasWool   bool
}

var emptySculkSectionSnapshot = &sculkSectionSnapshot{}

type sculkChunkSections struct {
	frame    []byte
	sections [world.SectionCount]*sculkSectionSnapshot
}

type serverSculkState struct {
	mu                  sync.Mutex
	loadedDisk          bool
	tickCounter         int64
	sensors             map[brewingKey]*SculkSensorBlockEntity
	shriekers           map[brewingKey]*SculkShriekerBlockEntity
	catalysts           map[brewingKey]*SculkCatalystBlockEntity
	wardenSummonHook    WardenSummonHookFunc
	wardenPresentHook   WardenPresentPredicateFunc
	wardenHooksReady    atomic.Bool
	overworldDimBound   atomic.Bool
	boundRedstoneDims   atomic.Uint32
	boundRedstoneCustom map[string]bool

	chunkIndexMu sync.RWMutex
	chunkIndex   map[sculkChunkKey]*sculkChunkSections
}

var (
	playerWardenTrackers sync.Map // map[*PlayerSession]*PlayerWardenTracker

	sculkBrewingKeySlicePool = sync.Pool{
		New: func() any {
			s := make([]brewingKey, 0, 32)
			return &s
		},
	}
)

func getSculkKeySlice() *[]brewingKey {
	p := sculkBrewingKeySlicePool.Get().(*[]brewingKey)
	*p = (*p)[:0]
	return p
}

func putSculkKeySlice(p *[]brewingKey) {
	if p == nil {
		return
	}
	s := *p
	clear(s)
	if cap(s) <= 4096 {
		*p = s[:0]
		sculkBrewingKeySlicePool.Put(p)
	}
}

func (s *Server) sculkState() *serverSculkState {
	if s == nil {
		return &serverSculkState{
			sensors:    make(map[brewingKey]*SculkSensorBlockEntity),
			shriekers:  make(map[brewingKey]*SculkShriekerBlockEntity),
			catalysts:  make(map[brewingKey]*SculkCatalystBlockEntity),
			chunkIndex: make(map[sculkChunkKey]*sculkChunkSections),
		}
	}
	return loadOrInitCore(&s.blockEntities.sculkStates, func() *serverSculkState {
		return &serverSculkState{
			sensors:    make(map[brewingKey]*SculkSensorBlockEntity),
			shriekers:  make(map[brewingKey]*SculkShriekerBlockEntity),
			catalysts:  make(map[brewingKey]*SculkCatalystBlockEntity),
			chunkIndex: make(map[sculkChunkKey]*sculkChunkSections),
		}
	})
}

func normalizeSculkDim(dim string) string {
	switch dim {
	case world.DimensionOverworld, world.DimensionNether, world.DimensionEnd:
		return dim
	case "":
		return world.DimensionOverworld
	default:
		return world.NormalizeDimension(dim)
	}
}

func (s *Server) sculkDimensionCache(normDim string) *world.Cache {
	if s == nil {
		return nil
	}
	if normDim == world.DimensionOverworld && s.chunks != nil {
		st := s.sculkState()
		if !st.overworldDimBound.Load() && st.overworldDimBound.CompareAndSwap(false, true) {
			s.chunks.SetDimensionType(world.OverworldDimensionType)
		}
		return s.chunks
	}
	ds := s.dimState()
	ds.mu.Lock()
	c := ds.caches[normDim]
	ds.mu.Unlock()
	if c != nil {
		return c
	}
	return s.DimensionChunks(normDim)
}

func (s *Server) ensureSculkRedstoneBound(normDim string) {
	if s == nil {
		return
	}
	s.ensureSculkRedstoneBoundWithState(s.sculkState(), normDim)
}

func (s *Server) ensureSculkRedstoneBoundWithState(st *serverSculkState, normDim string) {
	if s == nil || st == nil {
		return
	}
	var bit uint32
	switch normDim {
	case world.DimensionOverworld:
		bit = 1 << 0
	case world.DimensionNether:
		bit = 1 << 1
	case world.DimensionEnd:
		bit = 1 << 2
	}
	if bit != 0 {
		if st.boundRedstoneDims.Load()&bit != 0 {
			return
		}
		s.BindNoteBlockAndJukeboxRedstone(normDim)
		for {
			old := st.boundRedstoneDims.Load()
			if old&bit != 0 || st.boundRedstoneDims.CompareAndSwap(old, old|bit) {
				break
			}
		}
		return
	}
	st.mu.Lock()
	if st.boundRedstoneCustom != nil && st.boundRedstoneCustom[normDim] {
		st.mu.Unlock()
		return
	}
	st.mu.Unlock()
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	st.mu.Lock()
	if st.boundRedstoneCustom == nil {
		st.boundRedstoneCustom = make(map[string]bool, 2)
	}
	st.boundRedstoneCustom[normDim] = true
	st.mu.Unlock()
}

func (s *Server) hasAnyActiveWardens() bool {
	if s == nil {
		return false
	}
	v, ok := serverWardens.Load(s)
	if !ok {
		return false
	}
	mgr := v.(*serverWardenManager)
	mgr.mu.RLock()
	n := len(mgr.wardens)
	mgr.mu.RUnlock()
	return n > 0
}

func getPlayerWardenTracker(session *PlayerSession) *PlayerWardenTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerWardenTrackers.Load(session); ok {
		return v.(*PlayerWardenTracker)
	}
	actual, _ := playerWardenTrackers.LoadOrStore(session, &PlayerWardenTracker{})
	return actual.(*PlayerWardenTracker)
}

func (s *Server) playerByUUID(uuid [16]byte) *PlayerSession {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	sess := s.players[uuid]
	s.playersMu.RUnlock()
	return sess
}

func (s *Server) resolveVibrationPlayer(info *world.VibrationInfoData, fallback *PlayerSession) *PlayerSession {
	if fallback != nil {
		return fallback
	}
	if s == nil || info == nil {
		return nil
	}
	if info.HasProjectileOwnerUUID {
		if p := s.playerByUUID(info.ProjectileOwnerUUID); p != nil {
			return p
		}
	}
	if info.HasSourceUUID {
		if p := s.playerByUUID(info.SourceUUID); p != nil {
			return p
		}
	}
	if info.SourceEntityID != 0 {
		if p := s.playerByEntityID(info.SourceEntityID); p != nil {
			return p
		}
	}
	return nil
}

func (s *Server) syncSensorPendingFromListener(be *SculkSensorBlockEntity, playerHint *PlayerSession) {
	if be == nil {
		return
	}
	maxR := SculkSensorRadius
	if be.Calibrated {
		maxR = CalibratedSculkSensorRadius
	}
	var src *world.VibrationInfoData
	var ticks int
	if be.Listener.Current != nil {
		src = be.Listener.Current
		ticks = be.Listener.TravelTimeInTicks
	} else if be.Listener.Selector.Candidate != nil {
		src = be.Listener.Selector.Candidate
		ticks = VibrationTravelTicks(float64(src.Distance))
	}
	if src == nil {
		be.Pending = nil
		return
	}
	var prevEntityID int32
	var prevResonance bool
	var prevPlayer *PlayerSession
	if be.Pending != nil {
		prevEntityID = be.Pending.EntityID
		prevResonance = be.Pending.IsResonance
		prevPlayer = be.Pending.Player
	}
	p := s.resolveVibrationPlayer(src, playerHint)
	if p == nil {
		p = prevPlayer
	}
	entID := src.SourceEntityID
	if entID == 0 {
		entID = prevEntityID
	}
	if entID == 0 && p != nil {
		entID = p.EntityID
	}
	if be.Pending == nil {
		be.Pending = &PendingVibration{}
	}
	be.Pending.Event = src.GameEvent
	be.Pending.Frequency = VibrationFrequency(src.GameEvent)
	be.Pending.SourceX = src.Pos[0]
	be.Pending.SourceY = src.Pos[1]
	be.Pending.SourceZ = src.Pos[2]
	be.Pending.Distance = float64(src.Distance)
	be.Pending.MaxDistance = maxR
	be.Pending.TicksRemaining = ticks
	be.Pending.Player = p
	be.Pending.EntityID = entID
	be.Pending.IsResonance = prevResonance || strings.HasPrefix(src.GameEvent, "minecraft:resonate_")
}

func ensureSensorListenerSynced(be *SculkSensorBlockEntity) {
	if be == nil {
		return
	}
	if be.Listener.Current == nil && be.Listener.Selector.Candidate == nil && be.Pending != nil {
		p := be.Pending
		var srcUUID [16]byte
		var hasUUID bool
		if p.Player != nil {
			srcUUID = p.Player.Profile.UUID
			hasUUID = true
		}
		be.Listener.Current = &world.VibrationInfoData{
			GameEvent:      canonicalGameEvent(p.Event),
			Distance:       float32(p.Distance),
			Pos:            [3]float64{p.SourceX, p.SourceY, p.SourceZ},
			HasSourceUUID:  hasUUID,
			SourceUUID:     srcUUID,
			SourceEntityID: p.EntityID,
		}
		be.Listener.TravelTimeInTicks = p.TicksRemaining
		be.Listener.Selector = world.NewVibrationSelectorData()
	}
}

func pushSensorToWorldCache(cache *world.Cache, be *SculkSensorBlockEntity) {
	if cache == nil || be == nil {
		return
	}
	ensureSensorListenerSynced(be)
	cache.SetWorldSculkSensorState(world.WorldSculkSensorState{
		X:                      be.X,
		Y:                      be.Y,
		Z:                      be.Z,
		Calibrated:             be.Calibrated,
		LastVibrationFrequency: be.LastVibrationFrequency,
		PhaseTicks:             be.PhaseTicks,
		Listener:               be.Listener.Clone(),
	})
}

func pushShriekerToWorldCache(cache *world.Cache, be *SculkShriekerBlockEntity) {
	if cache == nil || be == nil {
		return
	}
	cache.SetWorldSculkShriekerState(world.WorldSculkShriekerState{
		X:              be.X,
		Y:              be.Y,
		Z:              be.Z,
		WarningLevel:   be.WarningLevel,
		ShriekingTicks: be.ShriekingTicks,
		Listener:       be.Listener.Clone(),
	})
}

func pushCatalystToWorldCache(cache *world.Cache, be *SculkCatalystBlockEntity) {
	if cache == nil || be == nil {
		return
	}
	cache.SetWorldSculkCatalystState(world.WorldSculkCatalystState{
		X:          be.X,
		Y:          be.Y,
		Z:          be.Z,
		BloomTicks: be.BloomTicks,
		Cursors:    be.Cursors,
	})
}

func (s *Server) syncSculkFromWorldCaches() {
	if s == nil {
		return
	}
	type dimCacheEntry struct {
		dim   string
		cache *world.Cache
	}
	var stackBuf [4]dimCacheEntry
	entries := stackBuf[:0]
	if s.chunks != nil {
		entries = append(entries, dimCacheEntry{dim: world.DimensionOverworld, cache: s.chunks})
	}
	ds := s.dimState()
	ds.mu.Lock()
	for d, c := range ds.caches {
		if c == nil {
			continue
		}
		norm := normalizeSculkDim(d)
		replaced := false
		for i := range entries {
			if entries[i].dim == norm {
				entries[i].cache = c
				replaced = true
				break
			}
		}
		if !replaced {
			entries = append(entries, dimCacheEntry{dim: norm, cache: c})
		}
	}
	ds.mu.Unlock()

	for _, dc := range entries {
		dim, cache := dc.dim, dc.cache
		if cache == nil {
			continue
		}
		sensors, shriekers, catalysts := cache.DrainImportedSculkSnapshots()
		if len(sensors) == 0 && len(shriekers) == 0 && len(catalysts) == 0 {
			continue
		}
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		for _, ws := range sensors {
			bState := cache.GetBlock(ws.X, ws.Y, ws.Z)
			phase, power, _, cal, _, ok := ParseSculkSensorState(bState)
			if !ok {
				continue
			}
			listener := ws.Listener.Clone()
			if listener.Selector.Candidate != nil && listener.Selector.Tick > st.tickCounter {
				st.tickCounter = listener.Selector.Tick
			}
			be := &SculkSensorBlockEntity{
				Dimension:              dim,
				X:                      ws.X,
				Y:                      ws.Y,
				Z:                      ws.Z,
				Calibrated:             cal,
				Phase:                  phase,
				PhaseTicks:             ws.PhaseTicks,
				Power:                  power,
				LastVibrationFrequency: ws.LastVibrationFrequency,
				Listener:               listener,
			}
			if (phase == SculkSensorPhaseActive || phase == SculkSensorPhaseCooldown) && be.PhaseTicks <= 0 {
				if phase == SculkSensorPhaseCooldown {
					be.PhaseTicks = SculkSensorCooldownTicks
				} else if cal {
					be.PhaseTicks = CalibratedSculkSensorActiveTicks
				} else {
					be.PhaseTicks = SculkSensorActiveTicks
				}
			}
			s.syncSensorPendingFromListener(be, nil)
			st.sensors[makeBrewingKey(dim, ws.X, ws.Y, ws.Z)] = be
		}
		for _, ws := range shriekers {
			bState := cache.GetBlock(ws.X, ws.Y, ws.Z)
			canSummon, shrieking, _, ok := ParseSculkShriekerState(bState)
			if !ok {
				continue
			}
			listener := ws.Listener.Clone()
			if listener.Selector.Candidate != nil && listener.Selector.Tick > st.tickCounter {
				st.tickCounter = listener.Selector.Tick
			}
			be := &SculkShriekerBlockEntity{
				Dimension:      dim,
				X:              ws.X,
				Y:              ws.Y,
				Z:              ws.Z,
				CanSummon:      canSummon,
				WarningLevel:   ws.WarningLevel,
				ShriekingTicks: ws.ShriekingTicks,
				Listener:       listener,
			}
			if shrieking && be.ShriekingTicks <= 0 {
				be.ShriekingTicks = SculkShriekerDurationTicks
			}
			if listener.Current != nil {
				be.TargetPlayer = s.resolveVibrationPlayer(listener.Current, nil)
			}
			st.shriekers[makeBrewingKey(dim, ws.X, ws.Y, ws.Z)] = be
		}
		for _, ws := range catalysts {
			bState := cache.GetBlock(ws.X, ws.Y, ws.Z)
			bloom, ok := ParseSculkCatalystState(bState)
			if !ok {
				continue
			}
			cursors := make([]world.SculkChargeCursor, len(ws.Cursors))
			for i := range ws.Cursors {
				cursors[i] = ws.Cursors[i].Clone()
			}
			be := &SculkCatalystBlockEntity{
				Dimension:  dim,
				X:          ws.X,
				Y:          ws.Y,
				Z:          ws.Z,
				BloomTicks: ws.BloomTicks,
				Cursors:    cursors,
			}
			if bloom && be.BloomTicks <= 0 {
				be.BloomTicks = SculkCatalystBloomTicks
			}
			st.catalysts[makeBrewingKey(dim, ws.X, ws.Y, ws.Z)] = be
		}
		st.mu.Unlock()
	}
}

// --- Sculk Sensor, Shrieker, Catalyst & Player Warning Ticking ---

// TickAllSculk advances all tracked sculk sensors, calibrated sculk sensors,
// sculk shriekers, sculk catalysts, and player Warden warning trackers by 1 game tick.
func (s *Server) TickAllSculk() {
	if s == nil {
		return
	}
	s.syncSculkFromWorldCaches()
	s.tickPlayerWardenTrackers()
	s.tickSculkBlocks()
}

// StartSculkTicker runs a 20 TPS (50ms) background goroutine ticking all sculk
// blocks and player warning trackers until ctx is cancelled or the server stops.
func (s *Server) StartSculkTicker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s == nil {
		close(done)
		return done
	}
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	go func() {
		defer close(done)
		select {
		case <-ctxDone:
			if !s.closed.Load() {
				_ = s.SaveSculk()
			}
			return
		case <-stopCh:
			if !s.closed.Load() {
				_ = s.SaveSculk()
			}
			return
		default:
		}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctxDone:
				if !s.closed.Load() {
					_ = s.SaveSculk()
				}
				return
			case <-stopCh:
				if !s.closed.Load() {
					_ = s.SaveSculk()
				}
				return
			case <-ticker.C:
				if s.closed.Load() {
					return
				}
				s.TickAllSculk()
			}
		}
	}()
	return done
}

func isSensorIdle(be *SculkSensorBlockEntity) bool {
	return be == nil || (be.Phase == SculkSensorPhaseInactive && be.PhaseTicks <= 0 &&
		be.Listener.Current == nil && be.Listener.Selector.Candidate == nil && be.Pending == nil)
}

func isShriekerIdle(be *SculkShriekerBlockEntity) bool {
	return be == nil || (be.ShriekingTicks <= 0 &&
		be.Listener.Current == nil && be.Listener.Selector.Candidate == nil)
}

func isCatalystIdle(be *SculkCatalystBlockEntity) bool {
	return be == nil || (be.BloomTicks <= 0 && len(be.Cursors) == 0)
}

func (s *Server) tickSculkBlocks() {
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	st.tickCounter++
	currentTick := st.tickCounter

	var (
		sensorKeysPtr   *[]brewingKey
		shriekerKeysPtr *[]brewingKey
		catalystKeysPtr *[]brewingKey
	)
	for k, be := range st.sensors {
		if isSensorIdle(be) {
			continue
		}
		if sensorKeysPtr == nil {
			sensorKeysPtr = getSculkKeySlice()
		}
		*sensorKeysPtr = append(*sensorKeysPtr, k)
	}
	for k, be := range st.shriekers {
		if isShriekerIdle(be) {
			continue
		}
		if shriekerKeysPtr == nil {
			shriekerKeysPtr = getSculkKeySlice()
		}
		*shriekerKeysPtr = append(*shriekerKeysPtr, k)
	}
	for k, be := range st.catalysts {
		if isCatalystIdle(be) {
			continue
		}
		if catalystKeysPtr == nil {
			catalystKeysPtr = getSculkKeySlice()
		}
		*catalystKeysPtr = append(*catalystKeysPtr, k)
	}
	st.mu.Unlock()

	// Fast O(1) exit when all tracked sculk sensors, shriekers, and catalysts are idle.
	if sensorKeysPtr == nil && shriekerKeysPtr == nil && catalystKeysPtr == nil {
		return
	}

	var sensorKeys, shriekerKeys, catalystKeys []brewingKey
	if sensorKeysPtr != nil {
		defer putSculkKeySlice(sensorKeysPtr)
		sensorKeys = *sensorKeysPtr
		if len(sensorKeys) > 1 {
			sortBrewingKeys(sensorKeys)
		}
	}
	if shriekerKeysPtr != nil {
		defer putSculkKeySlice(shriekerKeysPtr)
		shriekerKeys = *shriekerKeysPtr
		if len(shriekerKeys) > 1 {
			sortBrewingKeys(shriekerKeys)
		}
	}
	if catalystKeysPtr != nil {
		defer putSculkKeySlice(catalystKeysPtr)
		catalystKeys = *catalystKeysPtr
		if len(catalystKeys) > 1 {
			sortBrewingKeys(catalystKeys)
		}
	}

	var resonancesBuf [8]resonanceEmission
	resonances := resonancesBuf[:0]
	var clicksBuf [8]tendrilsClickEmission
	clicks := clicksBuf[:0]
	dirty := false
	hasPlayers := s.hasConnectedPlayers()

	var lastDim string
	var lastCache *world.Cache
	resolveDimCache := func(dim string) *world.Cache {
		if dim == lastDim && lastCache != nil {
			return lastCache
		}
		lastDim = dim
		lastCache = s.sculkDimensionCache(dim)
		return lastCache
	}

	for _, k := range sensorKeys {
		var changed, hasClick bool
		var click tendrilsClickEmission
		changed, resonances, click, hasClick = s.tickSingleSculkSensorWithCache(st, k, resolveDimCache(k.dim), currentTick, hasPlayers, resonances)
		if changed {
			dirty = true
		}
		if hasClick {
			clicks = append(clicks, click)
		}
	}

	for _, r := range resonances {
		from := r.fromSensor
		s.emitGameEventInternal(r.dim, ResonateGameEvent(r.freq), r.x, r.y, r.z, VibrationSource{
			Player:   r.player,
			EntityID: r.entityID,
		}, &from)
	}

	for _, cl := range clicks {
		s.emitGameEventInternal(cl.dim, GameEventSculkSensorTendrilsClicking,
			float64(cl.sx)+0.5, float64(cl.sy)+0.5, float64(cl.sz)+0.5,
			VibrationSource{
				Player:   cl.player,
				EntityID: cl.entityID,
			}, nil)
	}

	for _, k := range shriekerKeys {
		if s.tickSingleSculkShriekerWithCache(st, k, resolveDimCache(k.dim), currentTick) {
			dirty = true
		}
	}

	for _, k := range catalystKeys {
		if s.tickSingleSculkCatalyst(k) {
			dirty = true
		}
	}

	if dirty {
		_ = s.SaveSculk()
	}
}

func sortBrewingKeys(keys []brewingKey) {
	slices.SortFunc(keys, func(a, b brewingKey) int {
		if a.dim != b.dim {
			return cmp.Compare(a.dim, b.dim)
		}
		if a.y != b.y {
			if a.y < b.y {
				return -1
			}
			return 1
		}
		if a.z != b.z {
			if a.z < b.z {
				return -1
			}
			return 1
		}
		if a.x < b.x {
			return -1
		}
		if a.x > b.x {
			return 1
		}
		return 0
	})
}
