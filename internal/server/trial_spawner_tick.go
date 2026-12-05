package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/world"
	"regionio/internal/worldgen"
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

// --- Trial Spawner Block State Construction & Parsing ---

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

// --- Trial Spawner Registration & Wave Tracking ---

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

// --- Trial Spawner Rewards, Omen & Tick State Machine ---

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
