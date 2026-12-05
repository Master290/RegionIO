package server

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world"
	"regionio/internal/worldgen"
)

// Vanilla 26.1.2 constants for `minecraft:trial_spawner` and `minecraft:vault`.
const (
	// Trial spawner block states (`trial_spawner_state` property).
	TrialSpawnerStateInactive                 = "inactive"
	TrialSpawnerStateWaitingForPlayers        = "waiting_for_players"
	TrialSpawnerStateActive                   = "active"
	TrialSpawnerStateWaitingForRewardEjection = "waiting_for_reward_ejection"
	TrialSpawnerStateEjectingReward           = "ejecting_reward"
	TrialSpawnerStateCooldown                 = "cooldown"

	// Trial spawner vanilla parameters.
	TrialSpawnerRequiredPlayerRange         = 14.0
	TrialSpawnerCooldownTicks               = 36000 // 30 minutes (36,000 game ticks)
	TrialSpawnerRewardDelayTicks            = 40    // 2 seconds before ejecting rewards
	TrialSpawnerEjectIntervalTicks          = 20    // 1 second between each player reward roll
	TrialOmenBaseDurationTicks        int32 = 18000 // 15 minutes per Bad Omen level
	TrialSpawnerDefaultTotalMobs            = 6.0
	TrialSpawnerDefaultAddedPerPlayer       = 2.0
	TrialSpawnerDefaultSimulMobs            = 2.0
	TrialSpawnerDefaultSimulAdded           = 1.0
	TrialSpawnerDefaultSpawnInterval        = 40

	// Default trial spawner reward loot tables.
	DefaultTrialSpawnerNormalLootTable  = "minecraft:spawners/trial_chamber/key"
	DefaultTrialSpawnerOminousLootTable = "minecraft:spawners/ominous/trial_chamber/key"

	// Vault block states (`vault_state` property).
	VaultStateInactive  = "inactive"
	VaultStateActive    = "active"
	VaultStateUnlocking = "unlocking"
	VaultStateEjecting  = "ejecting"

	// Vault vanilla parameters.
	VaultActivationRange        = 4.0
	VaultUnlockingDurationTicks = 14
	VaultEjectIntervalTicks     = 20
	VaultMaxRewardedPlayers     = 128

	// Vault key item IDs and default loot tables.
	ItemTrialKey                 = "minecraft:trial_key"
	ItemOminousTrialKey          = "minecraft:ominous_trial_key"
	DefaultVaultNormalLootTable  = "minecraft:chests/trial_chambers/reward"
	DefaultVaultOminousLootTable = "minecraft:chests/trial_chambers/reward_ominous"

	// Sound events for trial_spawner and vault.
	SoundTrialSpawnerDetectPlayer = "minecraft:block.trial_spawner.detect_player"
	SoundTrialSpawnerOminous      = "minecraft:block.trial_spawner.ominous_activate"
	SoundTrialSpawnerSpawnMob     = "minecraft:block.trial_spawner.spawn_mob"
	SoundTrialSpawnerOpenShutter  = "minecraft:block.trial_spawner.open_shutter"
	SoundTrialSpawnerCloseShutter = "minecraft:block.trial_spawner.close_shutter"
	SoundTrialSpawnerEjectItem    = "minecraft:block.trial_spawner.eject_item"
	SoundVaultActivate            = "minecraft:block.vault.activate"
	SoundVaultDeactivate          = "minecraft:block.vault.deactivate"
	SoundVaultInsertItem          = "minecraft:block.vault.insert_item"
	SoundVaultInsertItemFail      = "minecraft:block.vault.insert_item_fail"
	SoundVaultOpenShutter         = "minecraft:block.vault.open_shutter"
	SoundVaultCloseShutter        = "minecraft:block.vault.close_shutter"
	SoundVaultEjectItem           = "minecraft:block.vault.eject_item"
)

// TrialSpawnerMobSpawnHookFunc is Agent A's callback to spawn a trial spawner
// mob (`entityTypeID`, e.g. `"minecraft:breeze"`, `"minecraft:bogged"`,
// `"minecraft:zombie"`) near (spawnX, spawnY, spawnZ) in `dim`, returning the
// spawned entityID (> 0) and true on success.
type TrialSpawnerMobSpawnHookFunc func(
	dim string,
	spawnerX, spawnerY, spawnerZ int,
	entityTypeID string,
	equipmentLootTable string,
	ominous bool,
	spawnX, spawnY, spawnZ float64,
) (entityID int32, ok bool)

// TrialSpawnerMobAlivePredicateFunc is Agent A's optional callback to check
// whether a tracked mob `entityID` is still alive in `dim`.
type TrialSpawnerMobAlivePredicateFunc func(dim string, entityID int32) bool

// TrialSpawnerMobDespawnHookFunc is Agent A's optional callback invoked when a
// trial spawner upgrades from normal to ominous and despawns its existing wave mobs.
type TrialSpawnerMobDespawnHookFunc func(dim string, entityID int32)

// TrialSpawnerBlockEntity holds the runtime and persistent state of a
// `minecraft:trial_spawner` block.
type TrialSpawnerBlockEntity struct {
	Dimension              string   `json:"dimension"`
	X                      int      `json:"x"`
	Y                      int      `json:"y"`
	Z                      int      `json:"z"`
	State                  string   `json:"state"`
	Ominous                bool     `json:"ominous"`
	NormalConfig           string   `json:"normal_config,omitempty"`
	OminousConfig          string   `json:"ominous_config,omitempty"`
	SpawnerEntityID        string   `json:"spawner_entity_id,omitempty"`
	DetectedPlayers        []string `json:"detected_players,omitempty"`
	CurrentMobs            []int32  `json:"current_mobs,omitempty"`
	TotalMobsSpawned       int      `json:"total_mobs_spawned"`
	TicksUntilNextSpawn    int      `json:"ticks_until_next_spawn"`
	RewardTimerTicks       int      `json:"reward_timer_ticks"`
	RewardsRemaining       int      `json:"rewards_remaining"`
	EjectingLootTable      string   `json:"ejecting_loot_table,omitempty"`
	CooldownTicksRemaining int      `json:"cooldown_ticks_remaining"`
}

// VaultBlockEntity holds the runtime and persistent state of a `minecraft:vault` block.
type VaultBlockEntity struct {
	Dimension       string                   `json:"dimension"`
	X               int                      `json:"x"`
	Y               int                      `json:"y"`
	Z               int                      `json:"z"`
	Facing          string                   `json:"facing"`
	Ominous         bool                     `json:"ominous"`
	State           string                   `json:"state"`
	LootTable       string                   `json:"loot_table,omitempty"`
	KeyItem         string                   `json:"key_item,omitempty"`
	LootTableSeed   int64                    `json:"loot_table_seed,omitempty"`
	RewardedPlayers []string                 `json:"rewarded_players,omitempty"`
	ItemsToEject    []worldgen.LootItemStack `json:"items_to_eject,omitempty"`
	StepTimerTicks  int                      `json:"step_timer_ticks"`
	DisplayItem     string                   `json:"display_item,omitempty"`
}

type tvPlayerScanEntry struct {
	entityID     int32
	rawName      string
	normKey      string
	dim          string
	px, py, pz   int
	nextScanTick uint64
	seenTick     uint64
}

const trialVaultVolumeRescanInterval uint64 = 20

type serverTrialVaultState struct {
	mu             sync.Mutex
	loadedDisk     bool
	tickSeq        uint64
	rng            *rand.Rand
	nextSynthID    int32
	spawners       map[brewingKey]*TrialSpawnerBlockEntity
	vaults         map[brewingKey]*VaultBlockEntity
	playerScans    []tvPlayerScanEntry
	mobSpawnHook   TrialSpawnerMobSpawnHookFunc
	mobAliveHook   TrialSpawnerMobAlivePredicateFunc
	mobDespawnHook TrialSpawnerMobDespawnHookFunc
}

const (
	tvMetaKindMask    uint8 = 0x03
	tvMetaKindSpawner uint8 = 1
	tvMetaKindVault   uint8 = 2
)

var (
	tvBlockTablesOnce   sync.Once
	tvBlockMetaTable    [65536]uint8
	tvSpawnerStateLUT   [6][2]uint16
	tvVaultStateLUT     [4][4][2]uint16
	tvSpawnerStateNames = [6]string{
		TrialSpawnerStateInactive,
		TrialSpawnerStateWaitingForPlayers,
		TrialSpawnerStateActive,
		TrialSpawnerStateWaitingForRewardEjection,
		TrialSpawnerStateEjectingReward,
		TrialSpawnerStateCooldown,
	}
	tvVaultStateNames = [4]string{
		VaultStateInactive,
		VaultStateActive,
		VaultStateUnlocking,
		VaultStateEjecting,
	}
	tvVaultFacingNames = [4]string{"north", "south", "west", "east"}
)

func tvSpawnerStateIndex(spawnerState string) int {
	switch spawnerState {
	case TrialSpawnerStateInactive:
		return 0
	case TrialSpawnerStateWaitingForPlayers:
		return 1
	case TrialSpawnerStateActive:
		return 2
	case TrialSpawnerStateWaitingForRewardEjection:
		return 3
	case TrialSpawnerStateEjectingReward:
		return 4
	case TrialSpawnerStateCooldown:
		return 5
	default:
		return 1 // TrialSpawnerStateWaitingForPlayers (matches world.MakeTrialSpawnerBlockState)
	}
}

func tvVaultStateIndex(vaultState string) int {
	switch vaultState {
	case VaultStateInactive:
		return 0
	case VaultStateActive:
		return 1
	case VaultStateUnlocking:
		return 2
	case VaultStateEjecting:
		return 3
	default:
		return 0 // VaultStateInactive (matches world.MakeVaultBlockState)
	}
}

func tvVaultFacingIndex(facing string) int {
	switch facing {
	case "north":
		return 0
	case "south":
		return 1
	case "west":
		return 2
	case "east":
		return 3
	}
	switch strings.ToLower(strings.TrimSpace(facing)) {
	case "north":
		return 0
	case "south":
		return 1
	case "west":
		return 2
	case "east":
		return 3
	default:
		return 0 // north (matches world.MakeVaultBlockState)
	}
}

func initTrialVaultBlockTables() {
	tvBlockTablesOnce.Do(func() {
		for sIdx, sName := range tvSpawnerStateNames {
			for omIdx := 0; omIdx < 2; omIdx++ {
				om := omIdx == 1
				st := world.MakeTrialSpawnerBlockState(sName, om)
				tvSpawnerStateLUT[sIdx][omIdx] = st
			}
		}
		for sIdx, sName := range tvVaultStateNames {
			for fIdx, fName := range tvVaultFacingNames {
				for omIdx := 0; omIdx < 2; omIdx++ {
					om := omIdx == 1
					st := world.MakeVaultBlockState(sName, fName, om)
					tvVaultStateLUT[sIdx][fIdx][omIdx] = st
				}
			}
		}
		for id := 0; id < 65536; id++ {
			st := uint16(id)
			if spState, om, ok := world.ParseTrialSpawnerBlockState(st); ok {
				sIdx := tvSpawnerStateIndex(spState)
				meta := tvMetaKindSpawner | uint8(sIdx<<2)
				if om {
					meta |= 1 << 5
				}
				tvBlockMetaTable[st] = meta
			} else if vState, facing, om, ok := world.ParseVaultBlockState(st); ok {
				sIdx := tvVaultStateIndex(vState)
				fIdx := tvVaultFacingIndex(facing)
				meta := tvMetaKindVault | uint8(sIdx<<2) | uint8(fIdx<<4)
				if om {
					meta |= 1 << 6
				}
				tvBlockMetaTable[st] = meta
			}
		}
	})
}

type cachedTrialSpawnerConfig struct {
	totalMobs       float32
	addedPerPlayer  float32
	simulMobs       float32
	simulAdded      float32
	ticksBetween    int
	primaryEntityID string
	equipTable      string
	lootTable       string
}

var (
	tvSpawnerConfigOnce sync.Once
	tvSpawnerConfigLUT  map[string]cachedTrialSpawnerConfig
)

func initTrialSpawnerConfigLUT() {
	tvSpawnerConfigOnce.Do(func() {
		reg, err := worldgen.LoadLootAndSpawnerRegistry()
		if err != nil || reg == nil {
			return
		}
		lut := make(map[string]cachedTrialSpawnerConfig, len(reg.TrialSpawners)*2)
		for key, cfg := range reg.TrialSpawners {
			if cfg == nil {
				continue
			}
			entry := cachedTrialSpawnerConfig{
				totalMobs:       cfg.TotalMobs,
				addedPerPlayer:  cfg.TotalMobsAddedPerPlayer,
				simulMobs:       cfg.SimultaneousMobs,
				simulAdded:      cfg.SimultaneousMobsAddedPerPlayer,
				ticksBetween:    cfg.TicksBetweenSpawn,
				primaryEntityID: cfg.PrimaryEntityID(),
				equipTable:      cfg.EquipmentLootTable(),
			}
			if len(cfg.LootTablesToEject) > 0 && cfg.LootTablesToEject[0].Data != "" {
				entry.lootTable = cfg.LootTablesToEject[0].Data
			}
			lut[key] = entry
			if trimmed, ok := strings.CutPrefix(key, "minecraft:"); ok {
				lut[trimmed] = entry
			}
		}
		tvSpawnerConfigLUT = lut
	})
}

type tvDimChunk struct {
	dim string
	cx  int32
	cz  int32
}

type tvPlayerSnap struct {
	session      *PlayerSession
	entityID     int32
	dim          string
	key          string
	x, y, z      float64
	gameMode     uint8
	checkedOmen  bool
	hasBadOmen   bool
	badOmenAmp   int32
	hasTrialOmen bool
}

type tvTickScratch struct {
	sessions       []*PlayerSession
	players        []tvPlayerSnap
	seenChunks     []tvDimChunk
	spawnerKeys    []brewingKey
	vaultKeys      []brewingKey
	nearbyIdx      []int
	pendingScanIdx []int
}

var tvTickScratchPool = sync.Pool{
	New: func() any {
		return &tvTickScratch{
			sessions:       make([]*PlayerSession, 0, 16),
			players:        make([]tvPlayerSnap, 0, 16),
			seenChunks:     make([]tvDimChunk, 0, 36),
			spawnerKeys:    make([]brewingKey, 0, 32),
			vaultKeys:      make([]brewingKey, 0, 32),
			nearbyIdx:      make([]int, 0, 8),
			pendingScanIdx: make([]int, 0, 16),
		}
	},
}

func acquireTVTickScratch() *tvTickScratch {
	return tvTickScratchPool.Get().(*tvTickScratch)
}

func releaseTVTickScratch(sc *tvTickScratch) {
	if sc == nil {
		return
	}
	clear(sc.sessions)
	sc.sessions = sc.sessions[:0]
	clear(sc.players)
	sc.players = sc.players[:0]
	clear(sc.seenChunks)
	sc.seenChunks = sc.seenChunks[:0]
	clear(sc.spawnerKeys)
	sc.spawnerKeys = sc.spawnerKeys[:0]
	clear(sc.vaultKeys)
	sc.vaultKeys = sc.vaultKeys[:0]
	sc.nearbyIdx = sc.nearbyIdx[:0]
	sc.pendingScanIdx = sc.pendingScanIdx[:0]
	tvTickScratchPool.Put(sc)
}

func cloneTrialSpawnerSnapshot(be *TrialSpawnerBlockEntity) *TrialSpawnerBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	if len(be.DetectedPlayers) > 0 {
		cp.DetectedPlayers = append([]string(nil), be.DetectedPlayers...)
	}
	if len(be.CurrentMobs) > 0 {
		cp.CurrentMobs = append([]int32(nil), be.CurrentMobs...)
	}
	return &cp
}

func cloneVaultSnapshot(be *VaultBlockEntity) *VaultBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	if len(be.RewardedPlayers) > 0 {
		cp.RewardedPlayers = append([]string(nil), be.RewardedPlayers...)
	}
	if len(be.ItemsToEject) > 0 {
		cp.ItemsToEject = append([]worldgen.LootItemStack(nil), be.ItemsToEject...)
	}
	return &cp
}

var serverTrialVaultStates sync.Map // map[*Server]*serverTrialVaultState

func (s *Server) trialVaultState() *serverTrialVaultState {
	if v, ok := serverTrialVaultStates.Load(s); ok {
		return v.(*serverTrialVaultState)
	}
	actual, _ := serverTrialVaultStates.LoadOrStore(s, &serverTrialVaultState{
		rng:         rand.New(rand.NewSource(0x7269616C53706177)),
		nextSynthID: 900000,
		spawners:    make(map[brewingKey]*TrialSpawnerBlockEntity),
		vaults:      make(map[brewingKey]*VaultBlockEntity),
	})
	return actual.(*serverTrialVaultState)
}

// SetTrialSpawnerMobSpawnHook registers Agent A's callback for spawning trial
// spawner wave mobs. If nil, the block state machine uses synthetic entity IDs
// so wave progression and tests work standalone.
func (s *Server) SetTrialSpawnerMobSpawnHook(fn TrialSpawnerMobSpawnHookFunc) {
	if s == nil {
		return
	}
	tv := s.trialVaultState()
	tv.mu.Lock()
	tv.mobSpawnHook = fn
	tv.mu.Unlock()
}

// SetTrialSpawnerMobAliveHook registers Agent A's predicate for checking if a
// trial spawner mob is still alive.
func (s *Server) SetTrialSpawnerMobAliveHook(fn TrialSpawnerMobAlivePredicateFunc) {
	if s == nil {
		return
	}
	tv := s.trialVaultState()
	tv.mu.Lock()
	tv.mobAliveHook = fn
	tv.mu.Unlock()
}

// SetTrialSpawnerMobDespawnHook registers Agent A's optional callback invoked
// when a trial spawner upgrades to ominous and despawns its non-ominous mobs.
func (s *Server) SetTrialSpawnerMobDespawnHook(fn TrialSpawnerMobDespawnHookFunc) {
	if s == nil {
		return
	}
	tv := s.trialVaultState()
	tv.mu.Lock()
	tv.mobDespawnHook = fn
	tv.mu.Unlock()
}

// --- Block State Construction & Parsing ---

// IsTrialSpawnerBlock reports whether state is `minecraft:trial_spawner`.
func IsTrialSpawnerBlock(state uint16) bool {
	initTrialVaultBlockTables()
	return tvBlockMetaTable[state]&tvMetaKindMask == tvMetaKindSpawner
}

// ParseTrialSpawnerBlockState extracts `trial_spawner_state` and `ominous` from state.
func ParseTrialSpawnerBlockState(state uint16) (spawnerState string, ominous bool, ok bool) {
	initTrialVaultBlockTables()
	meta := tvBlockMetaTable[state]
	if meta&tvMetaKindMask != tvMetaKindSpawner {
		return "", false, false
	}
	return tvSpawnerStateNames[(meta>>2)&0x07], (meta & (1 << 5)) != 0, true
}

// MakeTrialSpawnerBlockState constructs the state ID for `minecraft:trial_spawner`.
func MakeTrialSpawnerBlockState(spawnerState string, ominous bool) uint16 {
	initTrialVaultBlockTables()
	omIdx := 0
	if ominous {
		omIdx = 1
	}
	return tvSpawnerStateLUT[tvSpawnerStateIndex(spawnerState)][omIdx]
}

// ResolveTrialSpawnerPlacementState returns the initial block state for a placed
// `minecraft:trial_spawner`.
func ResolveTrialSpawnerPlacementState(ominous bool) uint16 {
	return MakeTrialSpawnerBlockState(TrialSpawnerStateInactive, ominous)
}

// IsVaultBlock reports whether state is `minecraft:vault`.
func IsVaultBlock(state uint16) bool {
	initTrialVaultBlockTables()
	return tvBlockMetaTable[state]&tvMetaKindMask == tvMetaKindVault
}

// ParseVaultBlockState extracts `vault_state`, `facing`, and `ominous` from state.
func ParseVaultBlockState(state uint16) (vaultState string, facing string, ominous bool, ok bool) {
	initTrialVaultBlockTables()
	meta := tvBlockMetaTable[state]
	if meta&tvMetaKindMask != tvMetaKindVault {
		return "", "", false, false
	}
	return tvVaultStateNames[(meta>>2)&0x03], tvVaultFacingNames[(meta>>4)&0x03], (meta & (1 << 6)) != 0, true
}

// MakeVaultBlockState constructs the state ID for `minecraft:vault`.
func MakeVaultBlockState(vaultState, facing string, ominous bool) uint16 {
	initTrialVaultBlockTables()
	omIdx := 0
	if ominous {
		omIdx = 1
	}
	return tvVaultStateLUT[tvVaultStateIndex(vaultState)][tvVaultFacingIndex(facing)][omIdx]
}

// ResolveVaultPlacementState returns the initial block state for a player-placed
// `minecraft:vault`, orienting its keyhole opposite to `playerHorizontalFacing`.
func ResolveVaultPlacementState(playerHorizontalFacing string, ominous bool) uint16 {
	return world.ResolveVaultPlacementState(playerHorizontalFacing, ominous)
}

func (s *Server) setTrialOrVaultBlockState(dim string, cache *world.Cache, x, y, z int, nextState uint16) {
	if cache == nil {
		return
	}
	if cache.GetBlock(x, y, z) == nextState {
		return
	}
	if valid, lightChunks := cache.SetBlockWithLight(x, y, z, nextState); valid {
		s.broadcastBlockAndLightUpdate(x, y, z, nextState, lightChunks)
	} else {
		cache.SetBlock(x, y, z, nextState)
	}
}

func normalizePlayerTrialKey(session *PlayerSession) string {
	if session == nil {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(session.Profile.Name))
	if name != "" {
		return name
	}
	return "player"
}

func containsStringKey(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// --- Registration & Initialization from Chunk StructureBlockEntities ---

// EnsureTrialSpawnerAt returns or initializes the TrialSpawnerBlockEntity at
// (dim, x, y, z).
func (s *Server) EnsureTrialSpawnerAt(dim string, x, y, z int) *TrialSpawnerBlockEntity {
	if s == nil {
		return nil
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	stState, ominous, ok := ParseTrialSpawnerBlockState(cache.GetBlock(x, y, z))
	if !ok {
		return nil
	}

	tv := s.trialVaultState()
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	key := makeBrewingKey(normDim, x, y, z)
	be := tv.spawners[key]
	if be == nil {
		if stState == TrialSpawnerStateInactive {
			stState = TrialSpawnerStateWaitingForPlayers
		}
		be = &TrialSpawnerBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			State:     stState,
			Ominous:   ominous,
		}
		tv.spawners[key] = be
	}
	cp := cloneTrialSpawnerSnapshot(be)
	tv.mu.Unlock()
	return cp
}

// EnsureVaultAt returns or initializes the VaultBlockEntity at (dim, x, y, z).
func (s *Server) EnsureVaultAt(dim string, x, y, z int) *VaultBlockEntity {
	if s == nil {
		return nil
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	vs, facing, ominous, ok := ParseVaultBlockState(cache.GetBlock(x, y, z))
	if !ok {
		return nil
	}

	tv := s.trialVaultState()
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	key := makeBrewingKey(normDim, x, y, z)
	be := tv.vaults[key]
	if be == nil {
		be = &VaultBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Facing:    facing,
			Ominous:   ominous,
			State:     vs,
		}
		if be.KeyItem == "" {
			if ominous {
				be.KeyItem = ItemOminousTrialKey
			} else {
				be.KeyItem = ItemTrialKey
			}
		}
		if be.LootTable == "" {
			if ominous {
				be.LootTable = DefaultVaultOminousLootTable
			} else {
				be.LootTable = DefaultVaultNormalLootTable
			}
		}
		tv.vaults[key] = be
	}
	cp := cloneVaultSnapshot(be)
	tv.mu.Unlock()
	return cp
}

func (s *Server) ensureTrialSpawnerRegisteredFromBlock(tv *serverTrialVaultState, normDim string, x, y, z int, blockState uint16) {
	stState, ominous, ok := ParseTrialSpawnerBlockState(blockState)
	if !ok {
		return
	}
	key := makeBrewingKey(normDim, x, y, z)
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	if tv.spawners[key] == nil {
		if stState == TrialSpawnerStateInactive {
			stState = TrialSpawnerStateWaitingForPlayers
		}
		tv.spawners[key] = &TrialSpawnerBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			State:     stState,
			Ominous:   ominous,
		}
	}
	tv.mu.Unlock()
}

func (s *Server) ensureVaultRegisteredFromBlock(tv *serverTrialVaultState, normDim string, x, y, z int, blockState uint16) {
	vs, facing, ominous, ok := ParseVaultBlockState(blockState)
	if !ok {
		return
	}
	key := makeBrewingKey(normDim, x, y, z)
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	if tv.vaults[key] == nil {
		keyItem := ItemTrialKey
		lootTable := DefaultVaultNormalLootTable
		if ominous {
			keyItem = ItemOminousTrialKey
			lootTable = DefaultVaultOminousLootTable
		}
		tv.vaults[key] = &VaultBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Facing:    facing,
			Ominous:   ominous,
			State:     vs,
			KeyItem:   keyItem,
			LootTable: lootTable,
		}
	}
	tv.mu.Unlock()
}

// ApplyTrialOrVaultStructureBlockEntity hydrates a `minecraft:trial_spawner` or
// `minecraft:vault` block entity at (dim, sbe.X, sbe.Y, sbe.Z) from a chunk's
// generated `world.StructureBlockEntity`.
func (s *Server) ApplyTrialOrVaultStructureBlockEntity(dim string, sbe world.StructureBlockEntity) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	switch sbe.ID {
	case "minecraft:trial_spawner":
		_ = s.EnsureTrialSpawnerAt(normDim, sbe.X, sbe.Y, sbe.Z)
		s.ConfigureTrialSpawnerAt(normDim, sbe.X, sbe.Y, sbe.Z, sbe.NormalConfig, sbe.OminousConfig, sbe.SpawnerEntityID)
		return true
	case "minecraft:vault":
		_ = s.EnsureVaultAt(normDim, sbe.X, sbe.Y, sbe.Z)
		tv := s.trialVaultState()
		tv.mu.Lock()
		if be := tv.vaults[makeBrewingKey(normDim, sbe.X, sbe.Y, sbe.Z)]; be != nil {
			if sbe.LootTable != "" {
				be.LootTable = sbe.LootTable
			}
			if sbe.KeyItem != "" {
				be.KeyItem = sbe.KeyItem
			}
			if sbe.LootTableSeed != 0 {
				be.LootTableSeed = sbe.LootTableSeed
			}
			if len(sbe.Items) > 0 && be.DisplayItem == "" {
				be.DisplayItem = sbe.Items[0].ItemID
			}
		}
		tv.mu.Unlock()
		return true
	default:
		return false
	}
}

// HydrateChunkTrialSpawnersAndVaults inspects all `world.StructureBlockEntity`
// entries on the loaded chunk (dim, cx, cz) and registers any `minecraft:trial_spawner`
// or `minecraft:vault` block entities that have not yet been initialized.
func (s *Server) HydrateChunkTrialSpawnersAndVaults(dim string, cx, cz int32) int {
	if s == nil {
		return 0
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	return s.hydrateChunkTrialSpawnersAndVaultsWithCache(s.trialVaultState(), normDim, cache, cx, cz)
}

func (s *Server) hydrateChunkTrialSpawnersAndVaultsWithCache(tv *serverTrialVaultState, normDim string, cache *world.Cache, cx, cz int32) int {
	sbes := cache.LoadedChunkStructureBlockEntities(cx, cz)
	if len(sbes) == 0 {
		return 0
	}
	count := 0
	for i := range sbes {
		sbe := &sbes[i]
		switch sbe.ID {
		case "minecraft:trial_spawner":
			key := makeBrewingKey(normDim, sbe.X, sbe.Y, sbe.Z)
			tv.mu.Lock()
			s.ensureTrialVaultLoadedLocked(tv)
			be := tv.spawners[key]
			alreadyHydrated := be != nil &&
				(sbe.NormalConfig == "" || be.NormalConfig == sbe.NormalConfig) &&
				(sbe.OminousConfig == "" || be.OminousConfig == sbe.OminousConfig) &&
				(sbe.SpawnerEntityID == "" || be.SpawnerEntityID == sbe.SpawnerEntityID)
			tv.mu.Unlock()
			if alreadyHydrated {
				count++
				continue
			}
			if s.ApplyTrialOrVaultStructureBlockEntity(normDim, *sbe) {
				count++
			}
		case "minecraft:vault":
			key := makeBrewingKey(normDim, sbe.X, sbe.Y, sbe.Z)
			tv.mu.Lock()
			s.ensureTrialVaultLoadedLocked(tv)
			be := tv.vaults[key]
			alreadyHydrated := be != nil &&
				(sbe.LootTable == "" || be.LootTable == sbe.LootTable) &&
				(sbe.KeyItem == "" || be.KeyItem == sbe.KeyItem) &&
				(sbe.LootTableSeed == 0 || be.LootTableSeed == sbe.LootTableSeed) &&
				(len(sbe.Items) == 0 || be.DisplayItem != "")
			tv.mu.Unlock()
			if alreadyHydrated {
				count++
				continue
			}
			if s.ApplyTrialOrVaultStructureBlockEntity(normDim, *sbe) {
				count++
			}
		}
	}
	return count
}

// ConfigureTrialSpawnerAt configures the normal/ominous config resource IDs and
// fallback mob entity ID on the `minecraft:trial_spawner` at (dim, x, y, z).
func (s *Server) ConfigureTrialSpawnerAt(dim string, x, y, z int, normalConfig, ominousConfig, spawnerEntityID string) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	_ = s.EnsureTrialSpawnerAt(normDim, x, y, z)
	tv := s.trialVaultState()
	tv.mu.Lock()
	if be := tv.spawners[makeBrewingKey(normDim, x, y, z)]; be != nil {
		if normalConfig != "" {
			be.NormalConfig = normalConfig
		}
		if ominousConfig != "" {
			be.OminousConfig = ominousConfig
		}
		if spawnerEntityID != "" {
			be.SpawnerEntityID = spawnerEntityID
		}
	}
	tv.mu.Unlock()
}

// IsTrialSpawnerWaveMob reports whether `entityID` in `dim` is currently tracked
// as an active wave mob of a `minecraft:trial_spawner`, returning the parent
// spawner coordinates and whether the wave is ominous (hook for Agent A).
func (s *Server) IsTrialSpawnerWaveMob(dim string, entityID int32) (spawnerX, spawnerY, spawnerZ int, ominous bool, ok bool) {
	if s == nil || entityID <= 0 {
		return 0, 0, 0, false, false
	}
	normDim := world.NormalizeDimension(dim)
	tv := s.trialVaultState()
	tv.mu.Lock()
	defer tv.mu.Unlock()
	s.ensureTrialVaultLoadedLocked(tv)
	for _, be := range tv.spawners {
		if be == nil || be.Dimension != normDim {
			continue
		}
		for _, id := range be.CurrentMobs {
			if id == entityID {
				return be.X, be.Y, be.Z, be.Ominous, true
			}
		}
	}
	return 0, 0, 0, false, false
}

// NotifyTrialSpawnerMobDefeated removes `entityID` from the active wave mob list
// of the `minecraft:trial_spawner` at (dim, x, y, z) (or any trial spawner in
// `dim` tracking `entityID` if x/y/z are not known).
func (s *Server) NotifyTrialSpawnerMobDefeated(dim string, x, y, z int, entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	tv := s.trialVaultState()
	tv.mu.Lock()
	defer tv.mu.Unlock()
	s.ensureTrialVaultLoadedLocked(tv)

	removeFrom := func(be *TrialSpawnerBlockEntity) bool {
		if be == nil {
			return false
		}
		for i, id := range be.CurrentMobs {
			if id == entityID {
				be.CurrentMobs = append(be.CurrentMobs[:i], be.CurrentMobs[i+1:]...)
				return true
			}
		}
		return false
	}

	if be := tv.spawners[makeBrewingKey(normDim, x, y, z)]; removeFrom(be) {
		return true
	}
	for _, be := range tv.spawners {
		if be.Dimension == normDim && removeFrom(be) {
			return true
		}
	}
	return false
}

// --- Vault Player Unlock Interaction ---

// HasPlayerUnlockedVault reports whether `player` (or player name/UUID key) has
// already unlocked and received rewards from the `minecraft:vault` at (dim, x, y, z).
func (s *Server) HasPlayerUnlockedVault(dim string, x, y, z int, player *PlayerSession) bool {
	if s == nil || player == nil {
		return false
	}
	be := s.EnsureVaultAt(dim, x, y, z)
	if be == nil {
		return false
	}
	return containsStringKey(be.RewardedPlayers, normalizePlayerTrialKey(player))
}

// InteractWithVault handles a player right-clicking a `minecraft:vault` at
// (dim, x, y, z) with `hand`:
//   - Requires the vault to be in `"active"` or `"inactive"` state (not mid-unlock/eject).
//   - Requires the player to hold the matching key (`minecraft:trial_key` for normal
//     vault, `minecraft:ominous_trial_key` for ominous vault).
//   - Rejects players who have already unlocked this vault (`RewardedPlayers`),
//     playing `minecraft:block.vault.insert_item_fail`.
//   - On valid unlock: consumes 1 key (unless creative), records the player in
//     `RewardedPlayers`, rolls the vault's loot table (`ItemsToEject`), transitions
//     the block to `vault_state="unlocking"` (14 ticks -> `"ejecting"`), and
//     returns `("unlock", true)`.
func (s *Server) InteractWithVault(
	session *PlayerSession,
	dim string,
	x, y, z int,
	hand int32,
) (action string, ok bool) {
	if s == nil || session == nil || session.IsDead() {
		return "", false
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return "", false
	}
	vs, facing, ominous, isVault := ParseVaultBlockState(cache.GetBlock(x, y, z))
	if !isVault {
		return "", false
	}
	_ = s.EnsureVaultAt(normDim, x, y, z)

	slot, held := session.handSlotAndStack(hand)
	heldID := ""
	if !held.IsEmpty() {
		heldID = strings.ToLower(strings.TrimSpace(held.ResolvedID()))
		if heldID != "" && !strings.HasPrefix(heldID, "minecraft:") {
			heldID = "minecraft:" + heldID
		}
	}
	playerKey := normalizePlayerTrialKey(session)
	cx, cz := int32(x>>4), int32(z>>4)

	tv := s.trialVaultState()
	tv.mu.Lock()
	be := tv.vaults[makeBrewingKey(normDim, x, y, z)]
	if be == nil {
		tv.mu.Unlock()
		return "", false
	}
	wantKey := be.KeyItem
	if wantKey == "" {
		if ominous {
			wantKey = ItemOminousTrialKey
		} else {
			wantKey = ItemTrialKey
		}
	}
	if vs == VaultStateUnlocking || vs == VaultStateEjecting || be.State == VaultStateUnlocking || be.State == VaultStateEjecting {
		tv.mu.Unlock()
		return "busy", false
	}
	if heldID != wantKey || containsStringKey(be.RewardedPlayers, playerKey) {
		tv.mu.Unlock()
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundVaultInsertItemFail, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		return "reject", false
	}

	// Valid key and first-time unlock for this player!
	be.RewardedPlayers = append(be.RewardedPlayers, playerKey)
	if len(be.RewardedPlayers) > VaultMaxRewardedPlayers {
		be.RewardedPlayers = be.RewardedPlayers[len(be.RewardedPlayers)-VaultMaxRewardedPlayers:]
	}
	seed := be.LootTableSeed
	if seed == 0 {
		seed = tv.rng.Int63()
	} else {
		seed += int64(len(be.RewardedPlayers)) * 0x517CC1B727220A95
	}
	lootItems := evaluateVaultLootItems(be.LootTable, ominous, seed)
	be.ItemsToEject = lootItems
	if len(lootItems) > 0 {
		be.DisplayItem = lootItems[0].ItemID
	}
	be.State = VaultStateUnlocking
	be.StepTimerTicks = VaultUnlockingDurationTicks
	tv.mu.Unlock()

	consumeOneHandItemOrDamageIgniter(s, session, slot, held, false)
	s.setTrialOrVaultBlockState(normDim, cache, x, y, z, MakeVaultBlockState(VaultStateUnlocking, facing, ominous))
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundVaultInsertItem, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundVaultOpenShutter, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitGameEvent(normDim, GameEventBlockActivate, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{Player: session})
	_ = s.SaveTrialSpawnersAndVaults()
	return "unlock", true
}

func evaluateVaultLootItems(lootTable string, ominous bool, seed int64) []worldgen.LootItemStack {
	if lootTable == "" {
		if ominous {
			lootTable = DefaultVaultOminousLootTable
		} else {
			lootTable = DefaultVaultNormalLootTable
		}
	}
	if reg, err := worldgen.LoadLootAndSpawnerRegistry(); err == nil && reg != nil {
		if items := reg.GenerateLoot(lootTable, seed); len(items) > 0 {
			return items
		}
	}
	if ominous {
		return []worldgen.LootItemStack{
			{ItemID: "minecraft:emerald", Count: 4},
			{ItemID: "minecraft:golden_apple", Count: 1},
			{ItemID: "minecraft:wind_charge", Count: 8},
		}
	}
	return []worldgen.LootItemStack{
		{ItemID: "minecraft:emerald", Count: 2},
		{ItemID: "minecraft:iron_ingot", Count: 3},
		{ItemID: "minecraft:wind_charge", Count: 4},
	}
}

func evaluateTrialSpawnerRewardItems(lootTable string, ominous bool, seed int64) []worldgen.LootItemStack {
	if lootTable == "" {
		if ominous {
			lootTable = DefaultTrialSpawnerOminousLootTable
		} else {
			lootTable = DefaultTrialSpawnerNormalLootTable
		}
	}
	if reg, err := worldgen.LoadLootAndSpawnerRegistry(); err == nil && reg != nil {
		if items := reg.GenerateLoot(lootTable, seed); len(items) > 0 {
			return items
		}
	}
	if ominous {
		return []worldgen.LootItemStack{{ItemID: ItemOminousTrialKey, Count: 1}}
	}
	return []worldgen.LootItemStack{{ItemID: ItemTrialKey, Count: 1}}
}

// --- Server Tick for Trial Spawners & Vaults ---

// TickTrialSpawnersAndVaults advances all active `minecraft:trial_spawner` and
// `minecraft:vault` block entities by 1 game tick (20 TPS).
func (s *Server) TickTrialSpawnersAndVaults() {
	if s == nil {
		return
	}
	initTrialVaultBlockTables()
	tv := s.trialVaultState()
	sc := acquireTVTickScratch()
	defer releaseTVTickScratch(sc)

	// Snapshot living non-spectator players once per tick without copying 46-slot inventories.
	players := s.snapshotTVPlayers(sc)
	if len(players) > 0 {
		s.discoverNearbyTrialSpawnersAndVaultsFast(tv, sc, players)
	}

	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	nSpawners := len(tv.spawners)
	nVaults := len(tv.vaults)
	if nSpawners == 0 && nVaults == 0 {
		tv.mu.Unlock()
		return
	}
	spawnerKeys := sc.spawnerKeys[:0]
	for k := range tv.spawners {
		spawnerKeys = append(spawnerKeys, k)
	}
	vaultKeys := sc.vaultKeys[:0]
	for k := range tv.vaults {
		vaultKeys = append(vaultKeys, k)
	}
	tv.mu.Unlock()
	sc.spawnerKeys = spawnerKeys
	sc.vaultKeys = vaultKeys

	var (
		lastDim   string
		lastCache *world.Cache
		dirty     bool
	)
	for _, k := range spawnerKeys {
		if s.tickSingleTrialSpawnerFast(k, tv, sc, players, &lastDim, &lastCache) {
			dirty = true
		}
	}
	for _, k := range vaultKeys {
		if s.tickSingleVaultFast(k, tv, sc, players, &lastDim, &lastCache) {
			dirty = true
		}
	}
	if dirty {
		_ = s.SaveTrialSpawnersAndVaults()
	}
}

func (s *Server) snapshotTVPlayers(sc *tvTickScratch) []tvPlayerSnap {
	s.playersMu.RLock()
	if len(s.players) == 0 {
		s.playersMu.RUnlock()
		return sc.players[:0]
	}
	sessions := sc.sessions[:0]
	for _, p := range s.players {
		if p != nil {
			sessions = append(sessions, p)
		}
	}
	s.playersMu.RUnlock()
	sc.sessions = sessions

	out := sc.players[:0]
	for _, p := range sessions {
		p.mu.RLock()
		hp := p.health
		gm := p.gameMode
		x, y, z := p.position[0], p.position[1], p.position[2]
		p.mu.RUnlock()
		if hp <= 0 || gm == GameModeSpectator {
			continue
		}
		out = append(out, tvPlayerSnap{
			session:  p,
			entityID: p.EntityID,
			dim:      fastNormalizeDim(p.Dimension()),
			x:        x,
			y:        y,
			z:        z,
			gameMode: gm,
		})
	}
	sc.players = out
	return out
}

func (s *Server) discoverNearbyTrialSpawnersAndVaultsFast(tv *serverTrialVaultState, sc *tvTickScratch, players []tvPlayerSnap) {
	pendingScanIdx := sc.pendingScanIdx[:0]

	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	tv.tickSeq++
	curTick := tv.tickSeq
	scans := tv.playerScans

	for i := range players {
		p := &players[i]
		px, py, pz := int(math.Floor(p.x)), int(math.Floor(p.y)), int(math.Floor(p.z))
		rawName := p.session.Profile.Name
		foundIdx := -1
		for j := range scans {
			if scans[j].entityID == p.entityID {
				foundIdx = j
				break
			}
		}
		if foundIdx >= 0 {
			entry := &scans[foundIdx]
			if entry.rawName != rawName {
				entry.rawName = rawName
				entry.normKey = normalizePlayerTrialKey(p.session)
			}
			p.key = entry.normKey
			entry.seenTick = curTick
			if entry.dim != p.dim || entry.px != px || entry.py != py || entry.pz != pz || curTick >= entry.nextScanTick {
				entry.dim = p.dim
				entry.px, entry.py, entry.pz = px, py, pz
				entry.nextScanTick = curTick + trialVaultVolumeRescanInterval
				pendingScanIdx = append(pendingScanIdx, i)
			}
		} else {
			nk := normalizePlayerTrialKey(p.session)
			p.key = nk
			scans = append(scans, tvPlayerScanEntry{
				entityID:     p.entityID,
				rawName:      rawName,
				normKey:      nk,
				dim:          p.dim,
				px:           px,
				py:           py,
				pz:           pz,
				nextScanTick: curTick + trialVaultVolumeRescanInterval,
				seenTick:     curTick,
			})
			pendingScanIdx = append(pendingScanIdx, i)
		}
	}
	// Prune disconnected players so tv.playerScans never retains stale entries.
	nKeep := 0
	for j := range scans {
		if scans[j].seenTick == curTick {
			if nKeep != j {
				scans[nKeep] = scans[j]
			}
			nKeep++
		}
	}
	if nKeep < len(scans) {
		clear(scans[nKeep:])
		scans = scans[:nKeep]
	}
	tv.playerScans = scans
	tv.mu.Unlock()
	sc.pendingScanIdx = pendingScanIdx

	seenChunks := sc.seenChunks[:0]
	var (
		lastDim   string
		lastCache *world.Cache
	)
	for i := range players {
		p := &players[i]
		if p.dim != lastDim {
			lastDim = p.dim
			lastCache = s.fastDimensionChunks(p.dim)
		}
		cache := lastCache
		if cache == nil {
			continue
		}
		pcx := int32(int(math.Floor(p.x)) >> 4)
		pcz := int32(int(math.Floor(p.z)) >> 4)
		for dz := int32(-1); dz <= 1; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				dc := tvDimChunk{dim: p.dim, cx: pcx + dx, cz: pcz + dz}
				dup := false
				for _, existing := range seenChunks {
					if existing == dc {
						dup = true
						break
					}
				}
				if dup {
					continue
				}
				seenChunks = append(seenChunks, dc)
				s.hydrateChunkTrialSpawnersAndVaultsWithCache(tv, p.dim, cache, dc.cx, dc.cz)
			}
		}
	}
	sc.seenChunks = seenChunks

	// Also auto-discover any player-placed vault or trial_spawner within 4 blocks
	// whenever a player is newly seen, moves to a new block, or reaches the 20-tick rescan interval.
	for _, pi := range pendingScanIdx {
		p := &players[pi]
		if p.dim != lastDim {
			lastDim = p.dim
			lastCache = s.fastDimensionChunks(p.dim)
		}
		cache := lastCache
		if cache == nil {
			continue
		}
		px, py, pz := int(math.Floor(p.x)), int(math.Floor(p.y)), int(math.Floor(p.z))
		minCX, maxCX := int32((px-4)>>4), int32((px+4)>>4)
		minCZ, maxCZ := int32((pz-4)>>4), int32((pz+4)>>4)
		var loaded [2][2]bool
		anyLoaded := false
		for cz := minCZ; cz <= maxCZ; cz++ {
			for cx := minCX; cx <= maxCX; cx++ {
				if cache.IsChunkLoaded(cx, cz) {
					loaded[cz-minCZ][cx-minCX] = true
					anyLoaded = true
				}
			}
		}
		if !anyLoaded {
			continue
		}
		yMin := py - 2
		if yMin < world.MinY {
			yMin = world.MinY
		}
		yMax := py + 3
		if top := world.MinY + world.WorldHeight - 1; yMax > top {
			yMax = top
		}
		for y := yMin; y <= yMax; y++ {
			for dz := -4; dz <= 4; dz++ {
				z := pz + dz
				czIdx := int32(z>>4) - minCZ
				for dx := -4; dx <= 4; dx++ {
					x := px + dx
					cxIdx := int32(x>>4) - minCX
					if !loaded[czIdx][cxIdx] {
						continue
					}
					st := cache.GetBlock(x, y, z)
					if st == world.StateAir {
						continue
					}
					kind := tvBlockMetaTable[st] & tvMetaKindMask
					if kind == tvMetaKindSpawner {
						s.ensureTrialSpawnerRegisteredFromBlock(tv, p.dim, x, y, z, st)
					} else if kind == tvMetaKindVault {
						s.ensureVaultRegisteredFromBlock(tv, p.dim, x, y, z, st)
					}
				}
			}
		}
	}
}

func (s *Server) checkPlayerOmenFast(p *tvPlayerSnap) bool {
	if !p.checkedOmen {
		p.checkedOmen = true
		if badOmen, hasBad := p.session.PlayerEffect(EffectBadOmen); hasBad {
			p.hasBadOmen = true
			p.badOmenAmp = int32(badOmen.Amplifier)
		} else if p.session.HasPlayerEffect(EffectTrialOmen) {
			p.hasTrialOmen = true
		}
	}
	if p.hasBadOmen {
		lvl := p.badOmenAmp + 1
		if lvl < 1 {
			lvl = 1
		}
		s.RemovePlayerEffect(p.session, EffectBadOmen)
		s.ApplyPlayerEffect(p.session, NewStatusEffectInstance(EffectTrialOmen, TrialOmenBaseDurationTicks*lvl, 0))
		p.hasBadOmen = false
		p.hasTrialOmen = true
		return true
	}
	return p.hasTrialOmen
}

func resolveTrialSpawnerParams(be *TrialSpawnerBlockEntity) (
	totalMobs float32,
	addedPerPlayer float32,
	simulMobs float32,
	simulAdded float32,
	ticksBetween int,
	entityID string,
	equipTable string,
	lootTable string,
) {
	totalMobs = TrialSpawnerDefaultTotalMobs
	addedPerPlayer = TrialSpawnerDefaultAddedPerPlayer
	simulMobs = TrialSpawnerDefaultSimulMobs
	simulAdded = TrialSpawnerDefaultSimulAdded
	ticksBetween = TrialSpawnerDefaultSpawnInterval
	entityID = be.SpawnerEntityID
	if entityID == "" {
		entityID = "minecraft:zombie"
	}
	if be.Ominous {
		lootTable = DefaultTrialSpawnerOminousLootTable
	} else {
		lootTable = DefaultTrialSpawnerNormalLootTable
	}

	cfgName := be.NormalConfig
	if be.Ominous && be.OminousConfig != "" {
		cfgName = be.OminousConfig
	}
	if cfgName != "" {
		initTrialSpawnerConfigLUT()
		if cfg, ok := tvSpawnerConfigLUT[cfgName]; ok {
			if cfg.totalMobs > 0 {
				totalMobs = cfg.totalMobs
			}
			if cfg.addedPerPlayer > 0 {
				addedPerPlayer = cfg.addedPerPlayer
			}
			if cfg.simulMobs > 0 {
				simulMobs = cfg.simulMobs
			}
			if cfg.simulAdded > 0 {
				simulAdded = cfg.simulAdded
			}
			if cfg.ticksBetween > 0 {
				ticksBetween = cfg.ticksBetween
			}
			if cfg.primaryEntityID != "" {
				entityID = cfg.primaryEntityID
			}
			equipTable = cfg.equipTable
			if cfg.lootTable != "" {
				lootTable = cfg.lootTable
			}
		}
	}
	return
}

func (s *Server) tickSingleTrialSpawnerFast(
	k brewingKey,
	tv *serverTrialVaultState,
	sc *tvTickScratch,
	players []tvPlayerSnap,
	lastDim *string,
	lastCache **world.Cache,
) bool {
	if k.dim != *lastDim {
		*lastDim = k.dim
		*lastCache = s.fastDimensionChunks(k.dim)
	}
	cache := *lastCache
	if cache == nil {
		return false
	}
	blockState := cache.GetBlock(k.x, k.y, k.z)
	if tvBlockMetaTable[blockState]&tvMetaKindMask != tvMetaKindSpawner {
		tv.mu.Lock()
		delete(tv.spawners, k)
		tv.mu.Unlock()
		return true
	}

	sx, sy, sz := float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5
	const r2 = TrialSpawnerRequiredPlayerRange * TrialSpawnerRequiredPlayerRange
	nearbyIdx := sc.nearbyIdx[:0]
	wantsOminous := false
	for i := range players {
		p := &players[i]
		if p.dim != k.dim || p.gameMode == GameModeCreative {
			continue
		}
		dx := p.x - sx
		dy := p.y - sy
		dz := p.z - sz
		if dx*dx+dy*dy+dz*dz > r2 {
			continue
		}
		if !cache.HasTrialSpawnerLineOfSight(sx, sy, sz, p.x, p.y, p.z) {
			continue
		}
		nearbyIdx = append(nearbyIdx, i)
		if s.checkPlayerOmenFast(p) {
			wantsOminous = true
		}
	}
	sc.nearbyIdx = nearbyIdx

	tv.mu.Lock()
	be := tv.spawners[k]
	if be == nil {
		tv.mu.Unlock()
		return false
	}
	spawnHook := tv.mobSpawnHook
	aliveHook := tv.mobAliveHook
	despawnHook := tv.mobDespawnHook

	changed := false
	cx, cz := int32(k.x>>4), int32(k.z>>4)

	// Prune any dead mobs if aliveHook is registered (or if tracked in s.entities).
	if len(be.CurrentMobs) > 0 {
		alive := be.CurrentMobs[:0]
		for _, id := range be.CurrentMobs {
			stillAlive := true
			if aliveHook != nil {
				stillAlive = aliveHook(k.dim, id)
			} else if id < 900000 && s.entities != nil {
				ent := s.entities.Get(id)
				stillAlive = ent != nil && ent.Health > 0
			}
			if stillAlive {
				alive = append(alive, id)
			} else {
				changed = true
			}
		}
		be.CurrentMobs = alive
	}

	// Upgrading from non-ominous to ominous overrides cooldown, despawns existing
	// non-ominous wave mobs, and restarts the wave as ominous!
	if wantsOminous && !be.Ominous {
		oldMobs := append([]int32(nil), be.CurrentMobs...)
		be.Ominous = true
		be.CooldownTicksRemaining = 0
		be.TotalMobsSpawned = 0
		be.CurrentMobs = nil
		be.TicksUntilNextSpawn = 0
		if be.State == TrialSpawnerStateCooldown || be.State == TrialSpawnerStateInactive {
			be.State = TrialSpawnerStateWaitingForPlayers
		}
		changed = true
		tv.mu.Unlock()
		for _, id := range oldMobs {
			if s.entities != nil && id < 900000 {
				s.entities.Remove(id)
			}
			if despawnHook != nil {
				despawnHook(k.dim, id)
			}
		}
		s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundTrialSpawnerOminous, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
		tv.mu.Lock()
		be = tv.spawners[k]
		if be == nil {
			tv.mu.Unlock()
			return changed
		}
	}

	switch be.State {
	case TrialSpawnerStateInactive:
		be.State = TrialSpawnerStateWaitingForPlayers
		changed = true

	case TrialSpawnerStateWaitingForPlayers:
		if len(nearbyIdx) > 0 {
			for _, pi := range nearbyIdx {
				pk := players[pi].key
				if !containsStringKey(be.DetectedPlayers, pk) {
					be.DetectedPlayers = append(be.DetectedPlayers, pk)
				}
			}
			be.State = TrialSpawnerStateActive
			be.TotalMobsSpawned = 0
			be.TicksUntilNextSpawn = 0
			changed = true
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundTrialSpawnerDetectPlayer, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
		}

	case TrialSpawnerStateActive:
		for _, pi := range nearbyIdx {
			pk := players[pi].key
			if !containsStringKey(be.DetectedPlayers, pk) {
				be.DetectedPlayers = append(be.DetectedPlayers, pk)
				changed = true
			}
		}
		totalBase, addedPerPlayer, simulBase, simulAdded, ticksBetween, entityID, equipTable, lootTable := resolveTrialSpawnerParams(be)
		extraPlayers := len(be.DetectedPlayers) - 1
		if extraPlayers < 0 {
			extraPlayers = 0
		}
		targetTotal := int(math.Floor(float64(totalBase + addedPerPlayer*float32(extraPlayers))))
		if targetTotal < 1 {
			targetTotal = 1
		}
		maxSimul := int(math.Floor(float64(simulBase + simulAdded*float32(extraPlayers))))
		if maxSimul < 1 {
			maxSimul = 1
		}

		if be.TotalMobsSpawned >= targetTotal && len(be.CurrentMobs) == 0 {
			be.State = TrialSpawnerStateWaitingForRewardEjection
			be.RewardTimerTicks = TrialSpawnerRewardDelayTicks
			be.RewardsRemaining = len(be.DetectedPlayers)
			if be.RewardsRemaining < 1 {
				be.RewardsRemaining = 1
			}
			be.EjectingLootTable = lootTable
			changed = true
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundTrialSpawnerOpenShutter, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
			break
		}

		if be.TotalMobsSpawned < targetTotal && len(be.CurrentMobs) < maxSimul {
			if be.TicksUntilNextSpawn > 0 {
				be.TicksUntilNextSpawn--
			}
			if be.TicksUntilNextSpawn <= 0 {
				spawnX, spawnY, spawnZ, _ := cache.FindTrialSpawnerMobSpawnPosition(k.x, k.y, k.z, tv.rng)
				var spawnedID int32
				var spawnedOK bool
				if spawnHook != nil {
					isOminous := be.Ominous
					tv.mu.Unlock()
					spawnedID, spawnedOK = spawnHook(k.dim, k.x, k.y, k.z, entityID, equipTable, isOminous, spawnX, spawnY, spawnZ)
					tv.mu.Lock()
					be = tv.spawners[k]
					if be == nil {
						tv.mu.Unlock()
						return changed
					}
				} else {
					tv.nextSynthID++
					spawnedID = tv.nextSynthID
					spawnedOK = true
				}
				if spawnedOK && spawnedID > 0 {
					be.CurrentMobs = append(be.CurrentMobs, spawnedID)
					be.TotalMobsSpawned++
					be.TicksUntilNextSpawn = ticksBetween
					changed = true
					s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
						EncodeSoundPacket(SoundTrialSpawnerSpawnMob, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
				}
			}
		}

	case TrialSpawnerStateWaitingForRewardEjection:
		if be.RewardTimerTicks > 0 {
			be.RewardTimerTicks--
		}
		if be.RewardTimerTicks <= 0 {
			be.State = TrialSpawnerStateEjectingReward
			be.RewardTimerTicks = 0
			changed = true
		}

	case TrialSpawnerStateEjectingReward:
		if be.RewardTimerTicks > 0 {
			be.RewardTimerTicks--
			break
		}
		if be.RewardsRemaining > 0 {
			seed := tv.rng.Int63()
			rewards := evaluateTrialSpawnerRewardItems(be.EjectingLootTable, be.Ominous, seed)
			be.RewardsRemaining--
			be.RewardTimerTicks = TrialSpawnerEjectIntervalTicks
			changed = true
			tv.mu.Unlock()
			for _, it := range rewards {
				cnt := int32(it.Count)
				if cnt <= 0 {
					cnt = 1
				}
				s.SpawnItemEntity(sx, float64(k.y)+1.2, sz, world.NewNamedItemStack(it.ItemID, cnt))
			}
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundTrialSpawnerEjectItem, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
			tv.mu.Lock()
			be = tv.spawners[k]
			if be == nil {
				tv.mu.Unlock()
				return changed
			}
		}
		if be.RewardsRemaining <= 0 {
			be.State = TrialSpawnerStateCooldown
			be.Ominous = false
			be.CooldownTicksRemaining = TrialSpawnerCooldownTicks
			be.DetectedPlayers = nil
			be.CurrentMobs = nil
			be.TotalMobsSpawned = 0
			changed = true
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundTrialSpawnerCloseShutter, SoundSourceBlocks, sx, sy, sz, 1.0, 1.0, 0))
		}

	case TrialSpawnerStateCooldown:
		if be.CooldownTicksRemaining > 0 {
			be.CooldownTicksRemaining--
		}
		if be.CooldownTicksRemaining <= 0 {
			be.State = TrialSpawnerStateWaitingForPlayers
			be.Ominous = false
			changed = true
		}
	}

	targetBlockState := MakeTrialSpawnerBlockState(be.State, be.Ominous)
	tv.mu.Unlock()

	if targetBlockState != blockState {
		s.setTrialOrVaultBlockState(k.dim, cache, k.x, k.y, k.z, targetBlockState)
	}
	return changed
}

func (s *Server) tickSingleVaultFast(
	k brewingKey,
	tv *serverTrialVaultState,
	sc *tvTickScratch,
	players []tvPlayerSnap,
	lastDim *string,
	lastCache **world.Cache,
) bool {
	if k.dim != *lastDim {
		*lastDim = k.dim
		*lastCache = s.fastDimensionChunks(k.dim)
	}
	cache := *lastCache
	if cache == nil {
		return false
	}
	blockState := cache.GetBlock(k.x, k.y, k.z)
	_, facing, ominous, isVault := ParseVaultBlockState(blockState)
	if !isVault {
		tv.mu.Lock()
		delete(tv.vaults, k)
		tv.mu.Unlock()
		return true
	}

	vx, vy, vz := float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5
	const r2 = VaultActivationRange * VaultActivationRange
	nearbyIdx := sc.nearbyIdx[:0]
	for i := range players {
		p := &players[i]
		if p.dim != k.dim {
			continue
		}
		dx := p.x - vx
		dy := p.y - vy
		dz := p.z - vz
		if dx*dx+dy*dy+dz*dz <= r2 {
			nearbyIdx = append(nearbyIdx, i)
		}
	}
	sc.nearbyIdx = nearbyIdx

	tv.mu.Lock()
	be := tv.vaults[k]
	if be == nil {
		tv.mu.Unlock()
		return false
	}
	be.Facing = facing
	be.Ominous = ominous
	cx, cz := int32(k.x>>4), int32(k.z>>4)
	changed := false

	switch be.State {
	case VaultStateInactive, VaultStateActive:
		hasUnrewardedNearby := false
		for _, pi := range nearbyIdx {
			if !containsStringKey(be.RewardedPlayers, players[pi].key) {
				hasUnrewardedNearby = true
				break
			}
		}
		wantState := VaultStateInactive
		if hasUnrewardedNearby {
			wantState = VaultStateActive
		}
		if be.State != wantState {
			be.State = wantState
			changed = true
			snd := SoundVaultDeactivate
			if wantState == VaultStateActive {
				snd = SoundVaultActivate
			}
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(snd, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
		}

	case VaultStateUnlocking:
		if be.StepTimerTicks > 0 {
			be.StepTimerTicks--
		}
		if be.StepTimerTicks <= 0 {
			be.State = VaultStateEjecting
			be.StepTimerTicks = 0
			changed = true
		}

	case VaultStateEjecting:
		if be.StepTimerTicks > 0 {
			be.StepTimerTicks--
			break
		}
		if len(be.ItemsToEject) > 0 {
			nextItem := be.ItemsToEject[0]
			be.ItemsToEject = be.ItemsToEject[1:]
			if len(be.ItemsToEject) > 0 {
				be.DisplayItem = be.ItemsToEject[0].ItemID
			}
			be.StepTimerTicks = VaultEjectIntervalTicks
			changed = true
			cnt := int32(nextItem.Count)
			if cnt <= 0 {
				cnt = 1
			}
			ex, ey, ez, _, _, _ := world.VaultEjectPositionAndVelocity(k.x, k.y, k.z, be.Facing)
			tv.mu.Unlock()
			s.SpawnItemEntity(ex, ey, ez, world.NewNamedItemStack(nextItem.ItemID, cnt))
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundVaultEjectItem, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
			tv.mu.Lock()
			be = tv.vaults[k]
			if be == nil {
				tv.mu.Unlock()
				return changed
			}
		}
		if len(be.ItemsToEject) == 0 {
			hasUnrewardedNearby := false
			for _, pi := range nearbyIdx {
				if !containsStringKey(be.RewardedPlayers, players[pi].key) {
					hasUnrewardedNearby = true
					break
				}
			}
			if hasUnrewardedNearby {
				be.State = VaultStateActive
			} else {
				be.State = VaultStateInactive
			}
			changed = true
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundVaultCloseShutter, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
		}
	}

	targetBlockState := MakeVaultBlockState(be.State, be.Facing, be.Ominous)
	tv.mu.Unlock()

	if targetBlockState != blockState {
		s.setTrialOrVaultBlockState(k.dim, cache, k.x, k.y, k.z, targetBlockState)
	}
	return changed
}

// --- Disk JSON & Chunk Anvil NBT Persistence ---

type trialVaultDiskSnapshot struct {
	Spawners []*TrialSpawnerBlockEntity `json:"trial_spawners,omitempty"`
	Vaults   []*VaultBlockEntity        `json:"vaults,omitempty"`
}

func (s *Server) trialVaultDiskPath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "trial_spawners_vaults.json")
}

func (s *Server) ensureTrialVaultLoadedLocked(tv *serverTrialVaultState) {
	if tv.loadedDisk {
		return
	}
	tv.loadedDisk = true
	path := s.trialVaultDiskPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return
	}
	var snap trialVaultDiskSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return
	}
	for _, sp := range snap.Spawners {
		if sp == nil {
			continue
		}
		sp.Dimension = world.NormalizeDimension(sp.Dimension)
		tv.spawners[makeBrewingKey(sp.Dimension, sp.X, sp.Y, sp.Z)] = sp
	}
	for _, v := range snap.Vaults {
		if v == nil {
			continue
		}
		v.Dimension = world.NormalizeDimension(v.Dimension)
		tv.vaults[makeBrewingKey(v.Dimension, v.X, v.Y, v.Z)] = v
	}
}

// SaveTrialSpawnersAndVaults persists all `minecraft:trial_spawner` and
// `minecraft:vault` block entities to `<worldDir>/trial_spawners_vaults.json`.
func (s *Server) SaveTrialSpawnersAndVaults() error {
	if s == nil {
		return nil
	}
	path := s.trialVaultDiskPath()
	if path == "" {
		return nil
	}
	tv := s.trialVaultState()
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	var snap trialVaultDiskSnapshot
	for _, sp := range tv.spawners {
		snap.Spawners = append(snap.Spawners, cloneTrialSpawnerSnapshot(sp))
	}
	for _, v := range tv.vaults {
		snap.Vaults = append(snap.Vaults, cloneVaultSnapshot(v))
	}
	tv.mu.Unlock()

	sort.Slice(snap.Spawners, func(i, j int) bool {
		if snap.Spawners[i].Dimension != snap.Spawners[j].Dimension {
			return snap.Spawners[i].Dimension < snap.Spawners[j].Dimension
		}
		if snap.Spawners[i].Y != snap.Spawners[j].Y {
			return snap.Spawners[i].Y < snap.Spawners[j].Y
		}
		if snap.Spawners[i].Z != snap.Spawners[j].Z {
			return snap.Spawners[i].Z < snap.Spawners[j].Z
		}
		return snap.Spawners[i].X < snap.Spawners[j].X
	})
	sort.Slice(snap.Vaults, func(i, j int) bool {
		if snap.Vaults[i].Dimension != snap.Vaults[j].Dimension {
			return snap.Vaults[i].Dimension < snap.Vaults[j].Dimension
		}
		if snap.Vaults[i].Y != snap.Vaults[j].Y {
			return snap.Vaults[i].Y < snap.Vaults[j].Y
		}
		if snap.Vaults[i].Z != snap.Vaults[j].Z {
			return snap.Vaults[i].Z < snap.Vaults[j].Z
		}
		return snap.Vaults[i].X < snap.Vaults[j].X
	})

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o644)
}

// LoadTrialSpawnersAndVaults reloads all persisted `minecraft:trial_spawner`
// and `minecraft:vault` block entities from `<worldDir>/trial_spawners_vaults.json`.
func (s *Server) LoadTrialSpawnersAndVaults() error {
	if s == nil {
		return nil
	}
	tv := s.trialVaultState()
	tv.mu.Lock()
	tv.loadedDisk = false
	tv.spawners = make(map[brewingKey]*TrialSpawnerBlockEntity)
	tv.vaults = make(map[brewingKey]*VaultBlockEntity)
	s.ensureTrialVaultLoadedLocked(tv)
	tv.mu.Unlock()
	return nil
}

// ExportChunkTrialSpawnersAndVaultsNBT exports all `minecraft:trial_spawner`
// and `minecraft:vault` block entities in chunk (dim, cx, cz) as vanilla 26.1.2
// Anvil `block_entities` NBT compounds (including nested `config` / `server_data`
// / `shared_data` compounds as well as flat compatibility keys).
func (s *Server) ExportChunkTrialSpawnersAndVaultsNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	tv := s.trialVaultState()
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	var out []*nbt.Compound
	for k, sp := range tv.spawners {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			c := nbt.NewCompound().
				Set("id", nbt.String("minecraft:trial_spawner")).
				Set("x", nbt.Int(int32(sp.X))).
				Set("y", nbt.Int(int32(sp.Y))).
				Set("z", nbt.Int(int32(sp.Z))).
				Set("state", nbt.String(sp.State)).
				Set("ominous", boolToNBTByte(sp.Ominous)).
				Set("total_mobs_spawned", nbt.Int(int32(sp.TotalMobsSpawned))).
				Set("cooldown_ticks_remaining", nbt.Int(int32(sp.CooldownTicksRemaining)))
			if sp.NormalConfig != "" {
				c.Set("normal_config", nbt.String(sp.NormalConfig))
			}
			if sp.OminousConfig != "" {
				c.Set("ominous_config", nbt.String(sp.OminousConfig))
			}
			if sp.SpawnerEntityID != "" {
				c.Set("spawner_entity_id", nbt.String(sp.SpawnerEntityID))
				c.Set("spawn_data", nbt.NewCompound().Set("entity", nbt.NewCompound().Set("id", nbt.String(sp.SpawnerEntityID))))
			}
			if len(sp.DetectedPlayers) > 0 {
				dpElems := make([]nbt.Tag, 0, len(sp.DetectedPlayers))
				for _, pk := range sp.DetectedPlayers {
					dpElems = append(dpElems, nbt.String(pk))
				}
				c.Set("registered_players", nbt.List{ElemID: nbt.TagString, Elems: dpElems})
			}
			out = append(out, c)
		}
	}
	for k, v := range tv.vaults {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			pElems := make([]nbt.Tag, 0, len(v.RewardedPlayers))
			for _, pk := range v.RewardedPlayers {
				pElems = append(pElems, nbt.String(pk))
			}
			rewardedList := nbt.List{ElemID: nbt.TagString, Elems: pElems}
			cfgComp := nbt.NewCompound()
			if v.LootTable != "" {
				cfgComp.Set("loot_table", nbt.String(v.LootTable))
			}
			if v.KeyItem != "" {
				cfgComp.Set("key_item", nbt.NewCompound().Set("id", nbt.String(v.KeyItem)).Set("count", nbt.Int(1)))
			}
			srvComp := nbt.NewCompound().
				Set("rewarded_players", rewardedList).
				Set("state_updating_resumes_at", nbt.Long(int64(v.StepTimerTicks)))
			sharedComp := nbt.NewCompound()
			if v.DisplayItem != "" {
				sharedComp.Set("display_item", nbt.NewCompound().Set("id", nbt.String(v.DisplayItem)).Set("count", nbt.Int(1)))
			}
			c := nbt.NewCompound().
				Set("id", nbt.String("minecraft:vault")).
				Set("x", nbt.Int(int32(v.X))).
				Set("y", nbt.Int(int32(v.Y))).
				Set("z", nbt.Int(int32(v.Z))).
				Set("facing", nbt.String(v.Facing)).
				Set("ominous", boolToNBTByte(v.Ominous)).
				Set("state", nbt.String(v.State)).
				Set("rewarded_players", rewardedList).
				Set("config", cfgComp).
				Set("server_data", srvComp).
				Set("shared_data", sharedComp)
			if v.LootTable != "" {
				c.Set("loot_table", nbt.String(v.LootTable))
			}
			if v.KeyItem != "" {
				c.Set("key_item", nbt.String(v.KeyItem))
			}
			out = append(out, c)
		}
	}
	tv.mu.Unlock()
	return out
}

// UnloadChunkTrialSpawnersAndVaults exports and removes all `minecraft:trial_spawner`
// and `minecraft:vault` block entities in chunk (dim, cx, cz).
func (s *Server) UnloadChunkTrialSpawnersAndVaults(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	exported := s.ExportChunkTrialSpawnersAndVaultsNBT(dim, cx, cz)
	normDim := world.NormalizeDimension(dim)
	tv := s.trialVaultState()
	tv.mu.Lock()
	for k := range tv.spawners {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(tv.spawners, k)
		}
	}
	for k := range tv.vaults {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(tv.vaults, k)
		}
	}
	tv.mu.Unlock()
	return exported
}

// ImportChunkTrialSpawnersAndVaultsNBT imports `minecraft:trial_spawner` and
// `minecraft:vault` block entity NBT compounds for chunk (dim, cx, cz),
// supporting both flat keys and vanilla 26.1.2 nested `config` / `server_data`
// / `shared_data` / `spawn_data` compounds.
func (s *Server) ImportChunkTrialSpawnersAndVaultsNBT(dim string, cx, cz int32, compounds []*nbt.Compound) int {
	if s == nil || len(compounds) == 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	tv := s.trialVaultState()
	tv.mu.Lock()
	defer tv.mu.Unlock()
	s.ensureTrialVaultLoadedLocked(tv)
	imported := 0
	for _, c := range compounds {
		if c == nil {
			continue
		}
		id, _ := nbtGetString(c, "id")
		x, _ := nbtGetInt(c, "x")
		y, _ := nbtGetInt(c, "y")
		z, _ := nbtGetInt(c, "z")
		if int32(int(x)>>4) != cx || int32(int(z)>>4) != cz {
			continue
		}
		key := makeBrewingKey(normDim, int(x), int(y), int(z))
		switch id {
		case "minecraft:trial_spawner":
			st, _ := nbtGetString(c, "state")
			if st == "" {
				st = TrialSpawnerStateWaitingForPlayers
			}
			omByte, _ := nbtGetByte(c, "ominous")
			tot, _ := nbtGetInt(c, "total_mobs_spawned")
			cd, _ := nbtGetInt(c, "cooldown_ticks_remaining")
			normCfg, _ := nbtGetString(c, "normal_config")
			omCfg, _ := nbtGetString(c, "ominous_config")
			entID, _ := nbtGetString(c, "spawner_entity_id")
			if entID == "" {
				if sdTag, ok := c.Get("spawn_data"); ok {
					if sdc, ok := sdTag.(*nbt.Compound); ok {
						if entTag, ok := sdc.Get("entity"); ok {
							if ec, ok := entTag.(*nbt.Compound); ok {
								entID, _ = nbtGetString(ec, "id")
							}
						}
					}
				}
			}
			var detected []string
			if elems, ok := nbtGetListElems(c, "registered_players"); ok {
				for _, e := range elems {
					if str, ok := e.(nbt.String); ok && string(str) != "" {
						detected = append(detected, string(str))
					}
				}
			}
			tv.spawners[key] = &TrialSpawnerBlockEntity{
				Dimension:              normDim,
				X:                      int(x),
				Y:                      int(y),
				Z:                      int(z),
				State:                  st,
				Ominous:                omByte != 0,
				NormalConfig:           normCfg,
				OminousConfig:          omCfg,
				SpawnerEntityID:        entID,
				DetectedPlayers:        detected,
				TotalMobsSpawned:       int(tot),
				CooldownTicksRemaining: int(cd),
			}
			imported++
		case "minecraft:vault":
			fc, _ := nbtGetString(c, "facing")
			if fc == "" {
				fc = "north"
			}
			omByte, _ := nbtGetByte(c, "ominous")
			st, _ := nbtGetString(c, "state")
			if st == "" {
				st = VaultStateInactive
			}
			lt, _ := nbtGetString(c, "loot_table")
			ki, _ := nbtGetString(c, "key_item")
			if cfgTag, ok := c.Get("config"); ok {
				if cfgComp, ok := cfgTag.(*nbt.Compound); ok {
					if lt == "" {
						lt, _ = nbtGetString(cfgComp, "loot_table")
					}
					if ki == "" {
						if keyTag, ok := cfgComp.Get("key_item"); ok {
							if kc, ok := keyTag.(*nbt.Compound); ok {
								ki, _ = nbtGetString(kc, "id")
							}
						}
					}
				}
			}
			var rewarded []string
			if elems, ok := nbtGetListElems(c, "rewarded_players"); ok {
				for _, e := range elems {
					if str, ok := e.(nbt.String); ok && string(str) != "" {
						rewarded = append(rewarded, string(str))
					}
				}
			}
			if len(rewarded) == 0 {
				if srvTag, ok := c.Get("server_data"); ok {
					if srvComp, ok := srvTag.(*nbt.Compound); ok {
						if elems, ok := nbtGetListElems(srvComp, "rewarded_players"); ok {
							for _, e := range elems {
								if str, ok := e.(nbt.String); ok && string(str) != "" {
									rewarded = append(rewarded, string(str))
								}
							}
						}
					}
				}
			}
			tv.vaults[key] = &VaultBlockEntity{
				Dimension:       normDim,
				X:               int(x),
				Y:               int(y),
				Z:               int(z),
				Facing:          fc,
				Ominous:         omByte != 0,
				State:           st,
				LootTable:       lt,
				KeyItem:         ki,
				RewardedPlayers: rewarded,
			}
			imported++
		}
	}
	return imported
}
