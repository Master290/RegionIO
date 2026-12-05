package server

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Ender Dragon, End Crystal, Dragon Fireball, and Area Effect Cloud constants
// for Minecraft 26.1.2 (protocol 775).
const (
	MobTypeEnderDragon        = "minecraft:ender_dragon"
	EntityTypeEndCrystal      = "minecraft:end_crystal"
	EntityTypeDragonFireball  = "minecraft:dragon_fireball"
	EntityTypeAreaEffectCloud = "minecraft:area_effect_cloud"

	// Vanilla 26.1.2 BuiltInRegistries.ENTITY_TYPE numeric network IDs (protocol 775).
	EntityTypeAreaEffectCloudID int = 3
	EntityTypeDragonFireballID  int = 37
	EntityTypeEnderDragonID     int = 43
	EntityTypeEndCrystalID      int = 45

	// Canonical item and block IDs for the End Dragon fight.
	EndCrystalItemID   = "minecraft:end_crystal"
	DragonEggBlockID   = "minecraft:dragon_egg"
	EndPortalBlockID   = "minecraft:end_portal"
	EndGatewayBlockID  = "minecraft:end_gateway"
	DragonBreathItemID = "minecraft:dragon_breath"

	// Ender Dragon health, healing, and combat parameters (vanilla EnderDragon / EndDragonFight).
	DefaultEnderDragonMaxHealth         float32 = 200.0
	EnderDragonCrystalRange             float64 = 32.0
	EnderDragonCrystalHealInterval      int     = 10
	EnderDragonCrystalHealAmount        float32 = 1.0
	EnderDragonCrystalDestructionDamage float32 = 10.0
	EndCrystalExplosionRadius           float64 = 6.0
	EnderDragonBossBarRange             float64 = 192.0
	EnderDragonFlySpeed                 float64 = 0.65
	EnderDragonChargeSpeed              float64 = 0.95
	EnderDragonOrbitRadius              float64 = 40.0
	EnderDragonMeleeDamage              float32 = 10.0
	EnderDragonWingDamage               float32 = 5.0
	EnderDragonBreathDamage             float32 = 6.0
	DragonFireballSpeed                 float64 = 0.90
	DragonBreathCloudRadius             float64 = 3.0
	DragonBreathCloudDurationTicks      int     = 200
	EnderDragonSittingTicks             int     = 100
	EnderDragonDyingDurationTicks       int     = 200
	EnderDragonRespawnDurationTicks     int     = 100
	EnderDragonFirstKillXP              int32   = 12000
	EnderDragonSubsequentKillXP         int32   = 500
	EnderDragonMaxGateways              int     = 20
	EnderDragonGatewayRadius            float64 = 96.0
	EnderDragonGatewayY                 int     = 75
	EnderDragonDefaultPortalY           int     = 64

	// SynchedEntityData indices for EnderDragon and EndCrystal in 26.1.2 (protocol 775).
	EntityDataEnderDragonPhaseID     byte  = 16 // EnderDragon.DATA_PHASE (INT serializer = 1)
	EntityDataEndCrystalBeamTargetID byte  = 8  // EndCrystal.DATA_BEAM_TARGET (OPTIONAL_BLOCK_POS serializer = 15)
	EntityDataEndCrystalShowBottomID byte  = 9  // EndCrystal.DATA_SHOW_BOTTOM (BOOLEAN serializer = 8)
	EntityDataSerializerOptBlockPos  int32 = 15 // EntityDataSerializers.OPTIONAL_BLOCK_POS
)

// EnderDragonPhase represents the 11 phase IDs in EnderDragonPhase (0..10).
type EnderDragonPhase int32

const (
	DragonPhaseHoldingPattern   EnderDragonPhase = 0  // Circles around the obsidian pillars
	DragonPhaseStrafePlayer     EnderDragonPhase = 1  // Flies toward player and shoots a dragon_fireball
	DragonPhaseLandingApproach  EnderDragonPhase = 2  // Approaches the exit portal center
	DragonPhaseLanding          EnderDragonPhase = 3  // Descends onto the exit portal podium
	DragonPhaseTakeoff          EnderDragonPhase = 4  // Leaves the exit portal back to HoldingPattern
	DragonPhaseSittingFlaming   EnderDragonPhase = 5  // Perched on portal breathing dragon breath (arrow immune)
	DragonPhaseSittingScanning  EnderDragonPhase = 6  // Perched on portal scanning for players (arrow immune)
	DragonPhaseSittingAttacking EnderDragonPhase = 7  // Perched on portal roaring/wing-knockback (arrow immune)
	DragonPhaseChargingPlayer   EnderDragonPhase = 8  // Dives at target player
	DragonPhaseDying            EnderDragonPhase = 9  // Flies to portal and plays 200-tick death sequence
	DragonPhaseHovering         EnderDragonPhase = 10 // Hovering in place
)

// IsSitting reports whether the phase is one of the perched sitting phases
// (SittingFlaming, SittingScanning, SittingAttacking), during which arrows and
// projectiles bounce off the Ender Dragon and deal 0 damage.
func (p EnderDragonPhase) IsSitting() bool {
	return p == DragonPhaseSittingFlaming || p == DragonPhaseSittingScanning || p == DragonPhaseSittingAttacking
}

// String returns the canonical phase name.
func (p EnderDragonPhase) String() string {
	switch p {
	case DragonPhaseHoldingPattern:
		return "HoldingPattern"
	case DragonPhaseStrafePlayer:
		return "StrafePlayer"
	case DragonPhaseLandingApproach:
		return "LandingApproach"
	case DragonPhaseLanding:
		return "Landing"
	case DragonPhaseTakeoff:
		return "Takeoff"
	case DragonPhaseSittingFlaming:
		return "SittingFlaming"
	case DragonPhaseSittingScanning:
		return "SittingScanning"
	case DragonPhaseSittingAttacking:
		return "SittingAttacking"
	case DragonPhaseChargingPlayer:
		return "ChargingPlayer"
	case DragonPhaseDying:
		return "Dying"
	case DragonPhaseHovering:
		return "Hovering"
	default:
		return "HoldingPattern"
	}
}

// EndCrystalState holds the server state of a spawned minecraft:end_crystal.
type EndCrystalState struct {
	EntityID      int32
	Dimension     string
	X, Y, Z       float64
	ShowsBottom   bool
	HasBeamTarget bool
	BeamX         int
	BeamY         int
	BeamZ         int
	SpikeIndex    int // 0..9 if on an End obsidian pillar, -1 if player-placed
}

// DragonFireballProjectile holds the state of an in-flight minecraft:dragon_fireball.
type DragonFireballProjectile struct {
	EntityID      int32
	OwnerEntityID int32
	Dimension     string
	X, Y, Z       float64
	VX, VY, VZ    float64
	AgeTicks      int
}

// DragonBreathCloud holds the state of an active Dragon's Breath area_effect_cloud.
type DragonBreathCloud struct {
	EntityID       int32
	OwnerEntityID  int32
	Dimension      string
	X, Y, Z        float64
	Radius         float64
	RemainingTicks int
}

// EnderDragonFightState holds the state of the Ender Dragon and the EndDragonFight
// manager in minecraft:the_end.
type EnderDragonFightState struct {
	Initialized               bool
	DragonEntityID            int32
	DragonAlive               bool
	DragonKilled              bool
	PreviouslyKilled          bool
	PortalY                   int
	Health                    float32
	MaxHealth                 float32
	Phase                     EnderDragonPhase
	PhaseTicks                int
	DeathTicks                int
	OrbitAngle                float64
	OrbitClockwise            bool
	TargetX, TargetY, TargetZ float64
	TargetPlayerID            int32
	NearestCrystalID          int32
	CrystalsAlive             int
	SittingDamageTaken        float32
	TickCounter               int
	BossBarUUID               [16]byte
	GatewaysSpawned           int
	Respawning                bool
	RespawnTicks              int
	RespawnCrystalIDs         []int32
}

type serverDragonManager struct {
	mu        sync.RWMutex
	fight     EnderDragonFightState
	crystals  map[int32]*EndCrystalState
	fireballs map[int32]*DragonFireballProjectile
	clouds    map[int32]*DragonBreathCloud
}

var serverDragons sync.Map // map[*Server]*serverDragonManager

func (s *Server) dragonManager() *serverDragonManager {
	if v, ok := serverDragons.Load(s); ok {
		return v.(*serverDragonManager)
	}
	mgr := &serverDragonManager{
		fight: EnderDragonFightState{
			PortalY:   EnderDragonDefaultPortalY,
			MaxHealth: DefaultEnderDragonMaxHealth,
		},
		crystals:  make(map[int32]*EndCrystalState),
		fireballs: make(map[int32]*DragonFireballProjectile),
		clouds:    make(map[int32]*DragonBreathCloud),
	}
	actual, _ := serverDragons.LoadOrStore(s, mgr)
	return actual.(*serverDragonManager)
}

// SpawnEnderDragon spawns a minecraft:ender_dragon boss at (x, y, z) in
// minecraft:the_end, initializes its phase machine in HoldingPattern, and
// creates its pink "Ender Dragon" boss bar.
func (s *Server) SpawnEnderDragon(x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	typeID := ResolveEntityTypeID(MobTypeEnderDragon)
	if typeID < 0 {
		typeID = EntityTypeEnderDragonID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeEnderDragon,
		Dimension: world.DimensionEnd,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultEnderDragonMaxHealth
	mem.lastHealth = DefaultEnderDragonMaxHealth
	tr.mu.Unlock()

	// Create pink Ender Dragon boss bar (PlayBossMusic=true, CreateWorldFog=true).
	bar := s.CreateEntityBossBar(
		id,
		ChatComponent{Translate: "entity.minecraft.ender_dragon"},
		BossBarColorPink,
		BossBarOverlayProgress,
		false, // darkenScreen
		true,  // playBossMusic
		true,  // createWorldFog
	)
	s.UpdateRuntimeBossBarHealth(bar.UUID, DefaultEnderDragonMaxHealth, DefaultEnderDragonMaxHealth)
	s.SyncRuntimeBossBarPlayersInRange(bar.UUID, world.DimensionEnd, 0, 128, 0, EnderDragonBossBarRange)

	mgr := s.dragonManager()
	mgr.mu.Lock()
	if mgr.fight.PortalY <= 0 {
		mgr.fight.PortalY = s.ResolveEndPortalY()
	}
	aliveCrystals := 0
	for _, cr := range mgr.crystals {
		if cr != nil && cr.Dimension == world.DimensionEnd && cr.SpikeIndex >= 0 {
			aliveCrystals++
		}
	}
	mgr.fight.Initialized = true
	mgr.fight.DragonEntityID = id
	mgr.fight.DragonAlive = true
	mgr.fight.DragonKilled = false
	mgr.fight.Health = DefaultEnderDragonMaxHealth
	mgr.fight.MaxHealth = DefaultEnderDragonMaxHealth
	mgr.fight.Phase = DragonPhaseHoldingPattern
	mgr.fight.PhaseTicks = 0
	mgr.fight.DeathTicks = 0
	mgr.fight.OrbitAngle = 0
	mgr.fight.NearestCrystalID = 0
	mgr.fight.CrystalsAlive = aliveCrystals
	mgr.fight.SittingDamageTaken = 0
	mgr.fight.BossBarUUID = bar.UUID
	mgr.fight.Respawning = false
	mgr.fight.RespawnTicks = 0
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(world.DimensionEnd, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(world.DimensionEnd, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeEnderDragonEntityDataPacket(id, DefaultEnderDragonMaxHealth, DragonPhaseHoldingPattern))
	}
	_ = s.SaveDragonFightFile()
	return id, nil
}

// GetEnderDragonFightState returns a snapshot of the EndDragonFight state.
func (s *Server) GetEnderDragonFightState() EnderDragonFightState {
	if s == nil {
		return EnderDragonFightState{}
	}
	mgr := s.dragonManager()
	mgr.mu.RLock()
	out := mgr.fight
	mgr.mu.RUnlock()
	return out
}

// SetEnderDragonPhase transitions the active Ender Dragon to phase and broadcasts
// the updated DATA_PHASE SynchedEntityData packet.
func (s *Server) SetEnderDragonPhase(phase EnderDragonPhase) bool {
	if s == nil {
		return false
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if !mgr.fight.DragonAlive || mgr.fight.DragonEntityID <= 0 {
		mgr.mu.Unlock()
		return false
	}
	mgr.fight.Phase = phase
	mgr.fight.PhaseTicks = 0
	if phase.IsSitting() {
		mgr.fight.SittingDamageTaken = 0
	}
	id := mgr.fight.DragonEntityID
	hp := mgr.fight.Health
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(world.DimensionEnd, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeEnderDragonEntityDataPacket(id, hp, phase))
	}
	return true
}

// EncodeEnderDragonEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an EnderDragon in protocol 775:
//   - index 9  (FLOAT): DATA_HEALTH_ID
//   - index 16 (INT):   DATA_PHASE (0..10)
func EncodeEnderDragonEntityDataPacket(entityID int32, health float32, phase EnderDragonPhase) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)

	w.Byte(EntityDataLivingHealthID)
	w.VarInt(EntityDataSerializerFloat)
	w.Float32(health)

	w.Byte(EntityDataEnderDragonPhaseID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(int32(phase))

	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeEndCrystalEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an EndCrystal in protocol 775:
//   - index 8 (OPTIONAL_BLOCK_POS = 15): DATA_BEAM_TARGET (bool + optional Position)
//   - index 9 (BOOLEAN = 8):             DATA_SHOW_BOTTOM
func EncodeEndCrystalEntityDataPacket(entityID int32, hasBeamTarget bool, beamX, beamY, beamZ int, showBottom bool) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)

	w.Byte(EntityDataEndCrystalBeamTargetID)
	w.VarInt(EntityDataSerializerOptBlockPos)
	w.Bool(hasBeamTarget)
	if hasBeamTarget {
		w.Position(beamX, beamY, beamZ)
	}

	w.Byte(EntityDataEndCrystalShowBottomID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(showBottom)

	w.Byte(0xFF)
	return w.Bytes()
}

// EnderDragonEntityDataPacket returns the SynchedEntityData packet payload for
// the active Ender Dragon, or nil if entityID does not match.
func (s *Server) EnderDragonEntityDataPacket(entityID int32) []byte {
	st := s.GetEnderDragonFightState()
	if !st.DragonAlive || st.DragonEntityID != entityID {
		return nil
	}
	return EncodeEnderDragonEntityDataPacket(entityID, st.Health, st.Phase)
}

// EndCrystalEntityDataPacket returns the SynchedEntityData packet payload for
// an End Crystal entity, or nil if unknown.
func (s *Server) EndCrystalEntityDataPacket(entityID int32) []byte {
	cr, ok := s.GetEndCrystalState(entityID)
	if !ok {
		return nil
	}
	return EncodeEndCrystalEntityDataPacket(entityID, cr.HasBeamTarget, cr.BeamX, cr.BeamY, cr.BeamZ, cr.ShowsBottom)
}

// DamageEnderDragon applies damage to the Ender Dragon:
//   - While perched (Phase.IsSitting()), arrows and projectiles bounce off and deal 0 damage!
//   - While perched, taking >= 50 HP cumulative melee damage causes the dragon to take off (`DragonPhaseTakeoff`).
//   - When Health reaches 0, transitions to `DragonPhaseDying` (or completes death if already dying).
func (s *Server) DamageEnderDragon(entityID int32, damage float32, attacker *PlayerSession, isProjectile bool) (dealt float32, killed bool) {
	if s == nil || s.entities == nil || damage <= 0 {
		return 0, false
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if !mgr.fight.DragonAlive || mgr.fight.DragonEntityID != entityID {
		mgr.mu.Unlock()
		return 0, false
	}
	// Perched Ender Dragon is immune to arrows and projectiles (vanilla EnderDragon.hurt).
	if isProjectile && mgr.fight.Phase.IsSitting() {
		mgr.mu.Unlock()
		return 0, false
	}
	if mgr.fight.Phase == DragonPhaseDying {
		mgr.mu.Unlock()
		return 0, false
	}

	mgr.fight.Health -= damage
	if mgr.fight.Phase.IsSitting() {
		mgr.fight.SittingDamageTaken += damage
		if mgr.fight.SittingDamageTaken >= 50.0 && mgr.fight.Health > 0 {
			mgr.fight.Phase = DragonPhaseTakeoff
			mgr.fight.PhaseTicks = 0
			mgr.fight.SittingDamageTaken = 0
		}
	}
	if attacker != nil && attacker.EntityID != 0 {
		mgr.fight.TargetPlayerID = attacker.EntityID
	}

	enteredDying := false
	if mgr.fight.Health <= 0 {
		mgr.fight.Health = 0
		mgr.fight.Phase = DragonPhaseDying
		mgr.fight.PhaseTicks = 0
		mgr.fight.DeathTicks = 0
		enteredDying = true
	}
	hp := mgr.fight.Health
	maxHP := mgr.fight.MaxHealth
	phase := mgr.fight.Phase
	barUUID := mgr.fight.BossBarUUID
	mgr.mu.Unlock()

	s.SetMobHealth(entityID, hp)
	s.UpdateRuntimeBossBarHealth(barUUID, hp, maxHP)

	ent := s.entities.Get(entityID)
	var cx, cz int32
	var ex, ey, ez float64
	if ent != nil {
		cp := ent.ChunkPos()
		cx, cz = cp.X, cp.Z
		ex, ey, ez = ent.X, ent.Y, ent.Z
	}
	var attackerID int32
	if attacker != nil {
		attackerID = attacker.EntityID
	}
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, protocol.PlayHurtAnimation, EncodeHurtAnimation(entityID, 0))
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, protocol.PlayDamageEvent, EncodeDamageEventPacket(entityID, attackerID))
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySetEntityDataCB,
		EncodeEnderDragonEntityDataPacket(entityID, hp, phase))

	if !enteredDying {
		s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.ender_dragon.hurt", SoundSourceHostile, ex, ey, ez, 5.0, 1.0, 0))
		return damage, false
	}

	// Complete the dragon death sequence immediately when killed by direct attack so
	// callers/tests observe the portal, dragon egg, XP, and advancement right away
	// (or TickEnderDragons also completes it if triggered via tick).
	s.completeEnderDragonDeath(attacker)
	return damage, true
}

func (s *Server) completeEnderDragonDeath(killer *PlayerSession) {
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if !mgr.fight.DragonAlive {
		mgr.mu.Unlock()
		return
	}
	entityID := mgr.fight.DragonEntityID
	firstKill := !mgr.fight.PreviouslyKilled
	portalY := mgr.fight.PortalY
	if portalY <= 0 {
		portalY = EnderDragonDefaultPortalY
		mgr.fight.PortalY = portalY
	}
	// Clear any crystal beam target pointing at the dead dragon.
	for _, cr := range mgr.crystals {
		if cr != nil && cr.HasBeamTarget {
			cr.HasBeamTarget = false
		}
	}
	mgr.fight.DragonAlive = false
	mgr.fight.DragonKilled = true
	mgr.fight.PreviouslyKilled = true
	mgr.fight.Health = 0
	mgr.fight.NearestCrystalID = 0
	mgr.mu.Unlock()

	tr := s.entityTracker()
	tr.mu.Lock()
	delete(tr.mobStates, entityID)
	tr.mu.Unlock()

	s.RemoveEntityBossBar(entityID)

	var ex, ey, ez float64 = 0.5, float64(portalY + 4), 0.5
	if ent := s.entities.Get(entityID); ent != nil {
		ex, ey, ez = ent.X, ent.Y, ent.Z
	}
	cx := int32(int64(math.Floor(ex)) >> 4)
	cz := int32(int64(math.Floor(ez)) >> 4)

	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.ender_dragon.death", SoundSourceHostile, ex, ey, ez, 5.0, 1.0, 0))
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventDeath))
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	// Activate Exit Portal at (0, portalY, 0) and place Dragon Egg at (0, portalY+4, 0) on first kill!
	if cache := s.DimensionChunks(world.DimensionEnd); cache != nil {
		changes := PlaceEndPodium(cache, portalY, true, firstKill)
		s.broadcastDimensionBlockChanges(world.DimensionEnd, cache, changes, nil)
	}

	// Spawn a new End Gateway on the outer ring (up to 20 gateways).
	s.SpawnNextEndGateway()

	// Award 12,000 XP on first kill, or 500 XP on subsequent kills.
	xp := EnderDragonSubsequentKillXP
	if firstKill {
		xp = EnderDragonFirstKillXP
	}
	s.SpawnExperienceOrbsInDimension(world.DimensionEnd, 0.5, float64(portalY+5), 0.5, xp)

	if killer != nil {
		s.TriggerEntityKilled(killer, MobTypeEnderDragon)
		s.GrantCriterion(killer, "minecraft:end/kill_dragon", "killed_dragon")
		s.IncrementCriteriaObjectives(killer.Profile.Name, "totalKillCount", 1)
	}
	_ = s.SaveDragonFightFile()
}

// --- Persistence (<WorldDir>/data/end_dragon_fight.dat) ---

func (s *Server) dragonFightFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "data", "end_dragon_fight.dat")
}

// SaveDragonFightToNBT serializes the EndDragonFight state into an NBT compound,
// writing both RegionIO's `DragonFight` keys and vanilla 26.1.2 `EnderDragonFight.CODEC`
// keys (`needs_state_scanning`, `dragon_killed`, `previously_killed`, `exit_portal_location`).
func (s *Server) SaveDragonFightToNBT() *nbt.Compound {
	st := s.GetEnderDragonFightState()
	root := nbt.NewCompound()
	root.Set("DataVersion", nbt.Int(mapDataVersion26_1_2))
	var needsScanByte, killedByte, prevKilledByte byte
	if !st.Initialized {
		needsScanByte = 1
	}
	if st.DragonKilled {
		killedByte = 1
	}
	if st.PreviouslyKilled {
		prevKilledByte = 1
	}
	fightTag := nbt.NewCompound().
		Set("NeedsStateScanning", nbt.Byte(needsScanByte)).
		Set("DragonKilled", nbt.Byte(killedByte)).
		Set("PreviouslyKilled", nbt.Byte(prevKilledByte)).
		Set("PortalY", nbt.Int(int32(st.PortalY))).
		Set("GatewaysSpawned", nbt.Int(int32(st.GatewaysSpawned))).
		Set("needs_state_scanning", nbt.Byte(needsScanByte)).
		Set("dragon_killed", nbt.Byte(killedByte)).
		Set("previously_killed", nbt.Byte(prevKilledByte))
	if st.PortalY > 0 {
		fightTag.Set("exit_portal_location", nbt.IntArray{0, int32(st.PortalY), 0})
	}
	root.Set("DragonFight", fightTag)
	return root
}

func readDragonFightNBTBool2612(comp *nbt.Compound, keys ...string) (val bool, ok bool) {
	for _, k := range keys {
		t, exists := comp.Get(k)
		if !exists {
			continue
		}
		switch v := t.(type) {
		case nbt.Byte:
			return v != 0, true
		case nbt.Int:
			return v != 0, true
		}
	}
	return false, false
}

// LoadDragonFightFromNBT restores the EndDragonFight state from an NBT compound
// (`DragonFight` or vanilla 26.1.2 `data` compound), ensuring `fight.Initialized`
// (`!needs_state_scanning`) is restored so restarting with `DragonKilled=true`
// or `PreviouslyKilled=true` never restarts the fight or wipes the active exit portal!
func (s *Server) LoadDragonFightFromNBT(root *nbt.Compound) {
	if s == nil || root == nil {
		return
	}
	var comp *nbt.Compound
	if tag, ok := root.Get("DragonFight"); ok {
		comp, _ = tag.(*nbt.Compound)
	}
	if comp == nil {
		if tag, ok := root.Get("data"); ok {
			comp, _ = tag.(*nbt.Compound)
		}
	}
	if comp == nil {
		if _, ok := root.Get("DragonKilled"); ok {
			comp = root
		} else if _, ok := root.Get("dragon_killed"); ok {
			comp = root
		} else if _, ok := root.Get("NeedsStateScanning"); ok {
			comp = root
		} else if _, ok := root.Get("needs_state_scanning"); ok {
			comp = root
		}
	}
	if comp == nil {
		return
	}

	mgr := s.dragonManager()
	mgr.mu.Lock()
	if killed, ok := readDragonFightNBTBool2612(comp, "DragonKilled", "dragon_killed"); ok {
		mgr.fight.DragonKilled = killed
	}
	if prevKilled, ok := readDragonFightNBTBool2612(comp, "PreviouslyKilled", "previously_killed"); ok {
		mgr.fight.PreviouslyKilled = prevKilled
	}
	if p, ok := comp.Get("PortalY"); ok {
		if v, ok := p.(nbt.Int); ok && v > 0 {
			mgr.fight.PortalY = int(v)
		}
	} else if loc, ok := comp.Get("exit_portal_location"); ok {
		switch lv := loc.(type) {
		case nbt.IntArray:
			if len(lv) >= 3 && lv[1] > 0 {
				mgr.fight.PortalY = int(lv[1])
			}
		case *nbt.Compound:
			if yTag, ok := lv.Get("Y"); ok {
				if yInt, ok := yTag.(nbt.Int); ok && yInt > 0 {
					mgr.fight.PortalY = int(yInt)
				}
			}
		}
	}
	if g, ok := comp.Get("GatewaysSpawned"); ok {
		if v, ok := g.(nbt.Int); ok && v >= 0 {
			mgr.fight.GatewaysSpawned = int(v)
		}
	} else if gw, ok := comp.Get("gateways"); ok {
		rem := -1
		switch gv := gw.(type) {
		case nbt.List:
			rem = len(gv.Elems)
		case *nbt.List:
			if gv != nil {
				rem = len(gv.Elems)
			}
		case nbt.IntArray:
			rem = len(gv)
		}
		if rem >= 0 && rem <= EnderDragonMaxGateways {
			mgr.fight.GatewaysSpawned = EnderDragonMaxGateways - rem
		}
	}

	if needsScan, hasNeedsScan := readDragonFightNBTBool2612(comp, "NeedsStateScanning", "needs_state_scanning"); hasNeedsScan {
		mgr.fight.Initialized = !needsScan
	}
	if mgr.fight.DragonKilled || mgr.fight.PreviouslyKilled || mgr.fight.GatewaysSpawned > 0 {
		mgr.fight.Initialized = true
	}
	if mgr.fight.DragonKilled {
		mgr.fight.DragonAlive = false
		mgr.fight.DragonEntityID = 0
		mgr.fight.Health = 0
		mgr.fight.Respawning = false
		mgr.fight.RespawnTicks = 0
		mgr.fight.RespawnCrystalIDs = nil
	}
	mgr.mu.Unlock()
}

// SaveDragonFightFile writes <WorldDir>/data/end_dragon_fight.dat if WorldDir is configured.
func (s *Server) SaveDragonFightFile() error {
	path := s.dragonFightFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data := nbt.MarshalNamed("", s.SaveDragonFightToNBT())
	return writeFileAtomic(path, data, 0o644)
}

// LoadDragonFightFile reads <WorldDir>/data/end_dragon_fight.dat if it exists.
func (s *Server) LoadDragonFightFile() error {
	path := s.dragonFightFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, root, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	if comp, ok := root.(*nbt.Compound); ok {
		s.LoadDragonFightFromNBT(comp)
	}
	return nil
}
