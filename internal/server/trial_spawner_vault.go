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

// --- Registration & Hydration from Chunk StructureBlockEntities ---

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

// --- Server Tick & Discovery for Trial Spawners & Vaults ---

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
