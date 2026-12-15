package server

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Warden (minecraft:warden) constants, attributes, anger thresholds, poses,
// entity events, and sounds for Minecraft 26.1.2 (protocol 775).
const (
	MobTypeWarden       = "minecraft:warden"
	EntityTypeWardenID  = 143
	SculkCatalystItemID = "minecraft:sculk_catalyst"

	// Vanilla 26.1.2 Warden attributes.
	DefaultWardenMaxHealth    float32 = 500.0
	WardenCalmWalkSpeed       float64 = 0.30
	WardenChaseSpeed          float64 = 0.38
	WardenAttackDamageEasy    float32 = 16.0
	WardenAttackDamageNormal  float32 = 30.0
	WardenAttackDamageHard    float32 = 45.0
	WardenAttackKnockback     float64 = 1.5
	WardenKnockbackResistance float64 = 1.0
	WardenMeleeReach          float64 = 2.2
	WardenMeleeVerticalReach  float64 = 3.0
	WardenMeleeCooldownTicks  int     = 18  // 0.9s between melee swings
	WardenShieldDisableTicks  int     = 100 // 5.0s shield disable on Warden melee hit
	WardenDeathXP             int32   = 5

	// Summoning, Emerging, Digging, Roaring, and Sniffing durations (in ticks at 20 TPS).
	WardenSummonCheckRadius       float64 = 48.0 // Do not summon if an alive Warden is within 48 blocks
	WardenEmergingDurationTicks   int     = 134  // 6.7s emerging animation
	WardenDiggingDurationTicks    int     = 100  // 5.0s digging back into the ground
	WardenCalmDigTimeoutTicks     int     = 1200 // 60.0s without anger/suspects before digging
	WardenRoarDurationTicks       int     = 84   // 4.2s roar animation when crossing >= 80 anger
	WardenSniffDurationTicks      int     = 84   // 4.2s sniffing animation
	WardenSniffIntervalTicks      int     = 100  // 5.0s cooldown between idle sniffs
	WardenDisturbanceTimeoutTicks int     = 200  // 10.0s investigating a disturbance without reaching it before resetting

	// Anger Management per suspect (0..150).
	WardenMinAnger                    int = 0
	WardenAgitatedAngerThreshold      int = 40
	WardenAngryThreshold              int = 80
	WardenMaxAnger                    int = 150
	WardenAngerDecayIntervalTicks     int = 20  // -1 anger per second (20 ticks) for all suspects
	WardenVibrationAngerBoost         int = 35  // Standard vibration anger increase
	WardenRoarAngerBoost              int = 20  // Extra +20 anger when roaring at a new target
	WardenSniffAngerBoost             int = 35  // +35 anger to nearest smelled entity on sniff completion
	WardenTouchAngerBoost             int = 35  // +35 anger when an entity collides with the Warden
	WardenHurtAngerBoost              int = 100 // +100 anger when attacked by an entity/player
	WardenProjectileDistractAnger     int = 10  // +10 anger on first projectile distraction
	WardenProjectileRepeatAnger       int = 35  // +35 anger on second projectile within 100 ticks (5s)
	WardenProjectileRepeatWindowTicks int = 100 // 5.0s window for repeated projectile anger

	// Warden sensory detection ranges.
	WardenVibrationListenRadius float64 = 16.0
	WardenVibrationCooldown     int     = 40 // 2.0s listener cooldown after absorbing a vibration
	WardenSniffHorizontalRadius float64 = 6.0
	WardenSniffVerticalRadius   float64 = 20.0
	WardenSmellDetectRadius     float64 = 24.0
	WardenTouchCollisionRadius  float64 = 1.2

	// Sonic Boom ranged beam attack parameters.
	WardenSonicBoomHorizRange    float64 = 15.0
	WardenSonicBoomVertRange     float64 = 20.0
	WardenSonicBoomMinDist       float64 = 4.0
	WardenSonicBoomChargeTicks   int     = 34 // 1.7s wind-up before firing beam
	WardenSonicBoomTotalTicks    int     = 60 // 3.0s total sonic boom state duration
	WardenSonicBoomCooldownTicks int     = 40 // 2.0s cooldown after SonicBoom.stop() / melee hit (vanilla SonicBoom.COOLDOWN=40)
	WardenSonicBoomDamage        float32 = 10.0
	WardenSonicBoomHorizKB       float64 = 2.5
	WardenSonicBoomVertKB        float64 = 0.5

	// Darkness pulse parameters.
	WardenDarknessPulseIntervalTicks  int     = 120 // Every 6.0s (120 ticks)
	WardenDarknessPulseRadius         float64 = 20.0
	WardenDarknessEffectDurationTicks int32   = 260 // 13.0s Darkness duration

	// SynchedEntityData indices and serializers in Minecraft 26.1.2 (protocol 775).
	EntityDataPoseID              byte  = 6  // Entity.DATA_POSE (POSE serializer = 20)
	EntityDataSerializerPose      int32 = 20 // EntityDataSerializers.POSE
	EntityDataWardenClientAngerID byte  = 16 // Warden.CLIENT_ANGER_LEVEL (INT serializer = 1)

	// net.minecraft.world.entity.Pose enum ordinals in Minecraft 26.1.2.
	PoseStanding    byte = 0
	PoseFallFlying  byte = 1
	PoseSleeping    byte = 2
	PoseSwimming    byte = 3
	PoseSpinAttack  byte = 4
	PoseCrouching   byte = 5
	PoseLongJumping byte = 6
	PoseDying       byte = 7
	PoseCroaking    byte = 8
	PoseUsingTongue byte = 9
	PoseSitting     byte = 10
	PoseRoaring     byte = 11
	PoseSniffing    byte = 12
	PoseEmerging    byte = 13
	PoseDigging     byte = 14
	PoseSliding     byte = 15
	PoseShooting    byte = 16
	PoseInhaling    byte = 17

	// ClientboundEntityEventPacket (0x22) event IDs for Warden animations.
	EntityEventWardenTendrilShaking byte = 61 // EntityEvent.TENDRIL_SHAKING
	EntityEventWardenSonicBoom      byte = 62 // EntityEvent.SONIC_ATTACK

	// Canonical Warden sound events.
	SoundWardenEmerge         = "minecraft:entity.warden.emerge"
	SoundWardenDig            = "minecraft:entity.warden.dig"
	SoundWardenRoar           = "minecraft:entity.warden.roar"
	SoundWardenSniff          = "minecraft:entity.warden.sniff"
	SoundWardenListening      = "minecraft:entity.warden.listening"
	SoundWardenListeningAngry = "minecraft:entity.warden.listening_angry"
	SoundWardenTendrilClicks  = "minecraft:entity.warden.tendril_clicks"
	SoundWardenHeartbeat      = "minecraft:entity.warden.heartbeat"
	SoundWardenAttackImpact   = "minecraft:entity.warden.attack_impact"
	SoundWardenSonicCharge    = "minecraft:entity.warden.sonic_charge"
	SoundWardenSonicBoom      = "minecraft:entity.warden.sonic_boom"
	SoundWardenHurt           = "minecraft:entity.warden.hurt"
	SoundWardenDeath          = "minecraft:entity.warden.death"
	SoundWardenStep           = "minecraft:entity.warden.step"
	SoundWardenAmbient        = "minecraft:entity.warden.ambient"
	SoundWardenAgitated       = "minecraft:entity.warden.agitated"
	SoundWardenAngry          = "minecraft:entity.warden.angry"
	SoundWardenNearbyClose    = "minecraft:entity.warden.nearby_close"
	SoundWardenNearbyCloser   = "minecraft:entity.warden.nearby_closer"
	SoundWardenNearbyClosest  = "minecraft:entity.warden.nearby_closest"
)

// WardenPhase identifies the current behavioral state of a Warden.
type WardenPhase uint8

const (
	WardenPhaseEmerging WardenPhase = iota
	WardenPhaseCalm
	WardenPhaseInvestigating
	WardenPhaseSniffing
	WardenPhaseRoaring
	WardenPhaseChasing
	WardenPhaseSonicBoom
	WardenPhaseDigging
)

// String returns a human-readable name for the Warden's current phase.
func (p WardenPhase) String() string {
	switch p {
	case WardenPhaseEmerging:
		return "emerging"
	case WardenPhaseCalm:
		return "calm"
	case WardenPhaseInvestigating:
		return "investigating"
	case WardenPhaseSniffing:
		return "sniffing"
	case WardenPhaseRoaring:
		return "roaring"
	case WardenPhaseChasing:
		return "chasing"
	case WardenPhaseSonicBoom:
		return "sonic_boom"
	case WardenPhaseDigging:
		return "digging"
	default:
		return "calm"
	}
}

// WardenAngerStage classifies the Warden's anger level into Calm (0..39),
// Agitated (40..79), or Angry (80..150).
type WardenAngerStage uint8

const (
	WardenAngerStageCalm WardenAngerStage = iota
	WardenAngerStageAgitated
	WardenAngerStageAngry
)

// ClassifyWardenAnger returns the WardenAngerStage for a raw anger value.
func ClassifyWardenAnger(anger int) WardenAngerStage {
	if anger >= WardenAngryThreshold {
		return WardenAngerStageAngry
	}
	if anger >= WardenAgitatedAngerThreshold {
		return WardenAngerStageAgitated
	}
	return WardenAngerStageCalm
}

// String returns a human-readable label ("calm", "agitated", or "angry") for s.
func (s WardenAngerStage) String() string {
	switch s {
	case WardenAngerStageAngry:
		return "angry"
	case WardenAngerStageAgitated:
		return "agitated"
	default:
		return "calm"
	}
}

// WardenHeartbeatIntervalTicks returns the client/server heartbeat interval in
// ticks corresponding to the Warden's synced client anger level (0..150),
// matching vanilla 26.1.2 `Warden.getHeartBeatDelay()`:
//
//	40 - floor(clamp(anger / 80.0, 0.0, 1.0) * 30.0)
func WardenHeartbeatIntervalTicks(anger int) int {
	return WardenHeartbeatInterval2612(anger)
}

// VibrationEvent describes a world game event / vibration emitted by an entity,
// player, projectile, or block action.
type VibrationEvent struct {
	Dimension          string
	Type               string
	X, Y, Z            float64
	SourceEntityID     int32
	ProjectileEntityID int32
	Player             *PlayerSession
	Sneaking           bool
	BlockOrItemID      string
}

// WardenSuspectEntry stores the anger level and metadata for a single suspect
// tracked by a Warden's AngerManagement.
type WardenSuspectEntry struct {
	EntityID       int32
	IsPlayer       bool
	PlayerUUID     [16]byte
	Anger          int
	LastKnownX     float64
	LastKnownY     float64
	LastKnownZ     float64
	HasRoaredAt    bool
	LastProjectile int // TickCounter of the most recent projectile distraction from this suspect
}

// WardenState holds the authoritative server-side AI state for an active
// minecraft:warden entity.
type WardenState struct {
	EntityID  int32
	Dimension string
	X, Y, Z   float64
	Yaw       float32
	Health    float32
	MaxHealth float32

	Phase                 WardenPhase
	Pose                  byte
	PhaseTicks            int
	TickCounter           int
	TicksWithoutAnger     int
	MeleeCooldown         int
	SniffCooldown         int
	VibrationCooldown     int
	TouchCooldown         int
	RecentProjectileTicks int
	ChasingNoMeleeTicks   int
	SonicBoomCooldown     int
	SonicBoomTicks        int
	SonicBoomTargetID     int32
	DarknessPulseTicker   int
	HeartbeatTicker       int
	PersistenceRequired   bool

	HasDisturbancePos bool
	DisturbanceX      float64
	DisturbanceY      float64
	DisturbanceZ      float64
	DisturbanceTicks  int

	ActiveTargetID       int32
	ActiveTargetIsPlayer bool
	ClientAngerLevel     int
	Suspects             map[int32]*WardenSuspectEntry
	AngerByUUID          map[[16]byte]int `json:"-"`
}

type wardenStateJSON struct {
	wardenStateAlias
	AngerByUUID map[string]int `json:"AngerByUUID,omitempty"`
}

type wardenStateAlias WardenState

// MarshalJSON encodes WardenState with AngerByUUID keys serialized as 32-char
// lowercase hex strings so encoding/json does not fail on map[[16]byte]int.
func (w WardenState) MarshalJSON() ([]byte, error) {
	wire := wardenStateJSON{
		wardenStateAlias: wardenStateAlias(w),
	}
	if len(w.AngerByUUID) > 0 {
		wire.AngerByUUID = make(map[string]int, len(w.AngerByUUID))
		for u, anger := range w.AngerByUUID {
			wire.AngerByUUID[hex.EncodeToString(u[:])] = anger
		}
	}
	return json.Marshal(wire)
}

// UnmarshalJSON decodes WardenState and parses hex/dashed UUID keys back into
// AngerByUUID.
func (w *WardenState) UnmarshalJSON(data []byte) error {
	var wire wardenStateJSON
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*w = WardenState(wire.wardenStateAlias)
	if len(wire.AngerByUUID) > 0 {
		w.AngerByUUID = make(map[[16]byte]int, len(wire.AngerByUUID))
		for k, anger := range wire.AngerByUUID {
			clean := strings.ReplaceAll(strings.TrimSpace(k), "-", "")
			b, err := hex.DecodeString(clean)
			if err != nil || len(b) != 16 {
				continue
			}
			var u [16]byte
			copy(u[:], b)
			w.AngerByUUID[u] = anger
		}
	}
	return nil
}

// Clone returns a deep copy of w (including cloned Suspects and AngerByUUID maps).
func (w WardenState) Clone() WardenState {
	out := w
	if len(w.Suspects) > 0 {
		out.Suspects = make(map[int32]*WardenSuspectEntry, len(w.Suspects))
		for k, v := range w.Suspects {
			if v != nil {
				cp := *v
				out.Suspects[k] = &cp
			}
		}
	} else {
		out.Suspects = make(map[int32]*WardenSuspectEntry)
	}
	if len(w.AngerByUUID) > 0 {
		out.AngerByUUID = make(map[[16]byte]int, len(w.AngerByUUID))
		for k, v := range w.AngerByUUID {
			out.AngerByUUID[k] = v
		}
	} else {
		out.AngerByUUID = make(map[[16]byte]int)
	}
	return out
}

type serverWardenManager struct {
	mu          sync.RWMutex
	wardens     map[int32]*WardenState
	shieldLocks map[*PlayerSession]int // remaining ticks of disabled shield
}

func (s *Server) wardenManager() *serverWardenManager {
	if s == nil {
		return &serverWardenManager{
			wardens:     make(map[int32]*WardenState),
			shieldLocks: make(map[*PlayerSession]int),
		}
	}
	if mgr := s.worldManagers.wardens.Load(); mgr != nil {
		return mgr
	}
	mgr := &serverWardenManager{
		wardens:     make(map[int32]*WardenState),
		shieldLocks: make(map[*PlayerSession]int),
	}
	if s.worldManagers.wardens.CompareAndSwap(nil, mgr) {
		s.EnsureWardenSummonHook()
		return mgr
	}
	return s.worldManagers.wardens.Load()
}

// EnsureWardenSummonHook registers s.SummonWardenFromShrieker and
// s.HasWardenWithinRadius with Agent C's sculk shrieker system if no custom
// hooks have been set on s yet.
func (s *Server) EnsureWardenSummonHook() {
	if s == nil {
		return
	}
	st := s.sculkState()
	st.mu.Lock()
	hasSummon := st.wardenSummonHook != nil
	hasPresent := st.wardenPresentHook != nil
	st.mu.Unlock()
	if !hasSummon {
		s.SetWardenSummonHook(s.SummonWardenFromShrieker)
	}
	if !hasPresent {
		s.SetWardenPresentHook(s.HasWardenWithinRadius)
	}
}

// RegisterWardenSummonHook explicitly registers s.SummonWardenFromShrieker and
// s.HasWardenWithinRadius as the server's Warden callbacks for sculk shriekers.
func (s *Server) RegisterWardenSummonHook() {
	if s == nil {
		return
	}
	s.SetWardenSummonHook(s.SummonWardenFromShrieker)
	s.SetWardenPresentHook(s.HasWardenWithinRadius)
}

// IsWardenEntity reports whether entityID belongs to an active minecraft:warden.
func (s *Server) IsWardenEntity(entityID int32) bool {
	if s == nil || entityID == 0 {
		return false
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	_, ok := mgr.wardens[entityID]
	mgr.mu.RUnlock()
	if ok {
		return true
	}
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			return canonicalResourceName(ent.TypeName) == MobTypeWarden
		}
	}
	return false
}

// CanEntityTriggerSculk reports whether movements or actions by entityID are
// allowed to trigger sculk sensors or shriekers. A Warden's own steps and
// actions never trigger sculk sensors or shriekers.
func (s *Server) CanEntityTriggerSculk(entityID int32) bool {
	if s == nil || entityID == 0 {
		return true
	}
	return !s.IsWardenEntity(entityID)
}

// HasWardenWithinRadius reports whether an alive minecraft:warden already
// exists within radius blocks (3D Euclidean distance) of (x, y, z) in dim.
func (s *Server) HasWardenWithinRadius(dim string, x, y, z, radius float64) bool {
	if s == nil || radius <= 0 {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	rSq := radius * radius

	mgr := s.wardenManager()
	mgr.mu.RLock()
	for _, st := range mgr.wardens {
		if st == nil || st.Health <= 0 || st.Dimension != normDim {
			continue
		}
		dx := st.X - x
		dy := st.Y - y
		dz := st.Z - z
		if dx*dx+dy*dy+dz*dz <= rSq {
			mgr.mu.RUnlock()
			return true
		}
	}
	mgr.mu.RUnlock()

	if s.entities != nil {
		for _, ent := range s.entities.AppendAll(nil) {
			if canonicalResourceName(ent.TypeName) != MobTypeWarden || ent.EffectiveDimension() != normDim {
				continue
			}
			if s.MobHealth(ent.ID) <= 0 {
				continue
			}
			dx := ent.X - x
			dy := ent.Y - y
			dz := ent.Z - z
			if dx*dx+dy*dy+dz*dz <= rSq {
				return true
			}
		}
	}
	return false
}

// SummonWardenFromShrieker is the WardenSummonHookFunc callback invoked by
// sculk_shrieker at warning level >= 4. It checks that no alive Warden is
// already within 48 blocks, resolves a valid spawn position if needed, and
// spawns the Warden in its 134-tick EMERGING pose.
func (s *Server) SummonWardenFromShrieker(
	dim string,
	spawnX, spawnY, spawnZ float64,
	shriekerX, shriekerY, shriekerZ int,
	triggerPlayer *PlayerSession,
) bool {
	if s == nil || s.Difficulty() == DifficultyPeaceful {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	centerX := float64(shriekerX) + 0.5
	centerY := float64(shriekerY)
	centerZ := float64(shriekerZ) + 0.5

	// Vanilla check: do not summon if another alive Warden is within 48 blocks.
	if s.HasWardenWithinRadius(normDim, centerX, centerY, centerZ, WardenSummonCheckRadius) {
		return false
	}

	if spawnX == 0 && spawnY == 0 && spawnZ == 0 {
		var ok bool
		spawnX, spawnY, spawnZ, ok = s.FindWardenSpawnPosition(normDim, shriekerX, shriekerY, shriekerZ)
		if !ok {
			return false
		}
	}

	id, err := s.SpawnWarden(normDim, spawnX, spawnY, spawnZ, true)
	if err != nil || id == 0 {
		return false
	}

	// Orient toward the triggering player if present.
	if triggerPlayer != nil {
		pSnap := triggerPlayer.Snapshot()
		yaw := yawToward(pSnap.X-spawnX, pSnap.Z-spawnZ)
		s.entities.Update(id, func(e *world.Entity) {
			e.Yaw = yaw
			e.HeadYaw = yaw
		})
		mgr := s.wardenManager()
		mgr.mu.Lock()
		if st := mgr.wardens[id]; st != nil {
			st.Yaw = yaw
		}
		mgr.mu.Unlock()
	}
	return true
}

// SpawnWarden spawns a minecraft:warden at (x, y, z) in dimension.
// If startEmerging is true, the Warden begins in PoseEmerging for 134 ticks
// (6.7s) and plays minecraft:entity.warden.emerge; otherwise it starts in
// PoseStanding (Calm phase).
func (s *Server) SpawnWarden(dimension string, x, y, z float64, startEmerging bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	s.EnsureWardenSummonHook()
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeWarden)
	if typeID < 0 {
		typeID = EntityTypeWardenID
	}

	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeWarden,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultWardenMaxHealth
	mem.lastHealth = DefaultWardenMaxHealth
	tr.mu.Unlock()

	phase := WardenPhaseCalm
	pose := PoseStanding
	phaseTicks := 0
	if startEmerging {
		phase = WardenPhaseEmerging
		pose = PoseEmerging
		phaseTicks = WardenEmergingDurationTicks
	}

	st := &WardenState{
		EntityID:      id,
		Dimension:     normDim,
		X:             x,
		Y:             y,
		Z:             z,
		Health:        DefaultWardenMaxHealth,
		MaxHealth:     DefaultWardenMaxHealth,
		Phase:         phase,
		Pose:          pose,
		PhaseTicks:    phaseTicks,
		SniffCooldown: WardenSniffIntervalTicks,
		Suspects:      make(map[int32]*WardenSuspectEntry),
	}

	mgr := s.wardenManager()
	mgr.mu.Lock()
	mgr.wardens[id] = st
	mgr.mu.Unlock()

	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	if ent := s.entities.Get(id); ent != nil {
		s.BroadcastDimensionChunk(normDim, cx, cz, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(id, pose, 0))
	}
	if startEmerging {
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenEmerge, SoundSourceHostile, x, y, z, 5.0, 1.0, 0))
	}
	return id, nil
}

// EncodeWardenEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for a minecraft:warden in protocol 775:
//   - index 6  (POSE, serializer 21): Entity.DATA_POSE (STANDING=0, ROARING=11, SNIFFING=12, EMERGING=13, DIGGING=14, SHOOTING=16)
//   - index 16 (INT, serializer 1):   Warden.CLIENT_ANGER_LEVEL (0..150)
func EncodeWardenEntityDataPacket(entityID int32, pose byte, clientAnger int) []byte {
	if clientAnger < WardenMinAnger {
		clientAnger = WardenMinAnger
	} else if clientAnger > WardenMaxAnger {
		clientAnger = WardenMaxAnger
	}
	w := protocol.NewWriter(20)
	w.VarInt(entityID)

	w.Byte(EntityDataPoseID)
	w.VarInt(EntityDataSerializerPose)
	w.VarInt(int32(pose))

	w.Byte(EntityDataWardenClientAngerID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(int32(clientAnger))

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeWardenEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeWardenEntityDataPacket.
func DecodeWardenEntityDataPacket(r *protocol.Reader) (entityID int32, pose byte, clientAnger int, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, 0, err
		}
		switch {
		case idx == EntityDataPoseID && ser == EntityDataSerializerPose:
			p, err := r.VarInt()
			if err != nil {
				return 0, 0, 0, err
			}
			pose = byte(p)
		case idx == EntityDataWardenClientAngerID && ser == EntityDataSerializerInt:
			a, err := r.VarInt()
			if err != nil {
				return 0, 0, 0, err
			}
			clientAnger = int(a)
		default:
			return 0, 0, 0, errors.New("warden: unexpected SynchedEntityData entry")
		}
	}
	return entityID, pose, clientAnger, nil
}

// WardenEntityDataPacket returns the current SynchedEntityData packet payload
// for a tracked Warden entity, or nil if unknown.
func (s *Server) WardenEntityDataPacket(entityID int32) []byte {
	st, ok := s.GetWardenState(entityID)
	if !ok {
		return nil
	}
	return EncodeWardenEntityDataPacket(entityID, st.Pose, st.ClientAngerLevel)
}

// GetWardenState returns a snapshot of the WardenState for entityID.
func (s *Server) GetWardenState(entityID int32) (WardenState, bool) {
	if s == nil || entityID == 0 {
		return WardenState{}, false
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	st, ok := mgr.wardens[entityID]
	var out WardenState
	if ok && st != nil {
		out = st.Clone()
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// ActiveWardens returns snapshots of all currently active Wardens on the server.
func (s *Server) ActiveWardens() []WardenState {
	if s == nil {
		return nil
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	out := make([]WardenState, 0, len(mgr.wardens))
	for _, st := range mgr.wardens {
		if st != nil {
			out = append(out, st.Clone())
		}
	}
	mgr.mu.RUnlock()
	return out
}

type wardenFilePayload struct {
	Wardens []WardenState `json:"wardens"`
}

// SaveWardensFile serializes all active Wardens and their AngerManagement / pose
// state to a JSON file at path.
func (s *Server) SaveWardensFile(path string) error {
	if s == nil {
		return errors.New("server: nil server")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload := wardenFilePayload{
		Wardens: s.ActiveWardens(),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o644)
}

// LoadWardensFile restores active Wardens and their AngerManagement / pose state
// from a JSON file at path, spawning any missing world.Entity entries.
func (s *Server) LoadWardensFile(path string) error {
	if s == nil || s.entities == nil {
		return errors.New("server: nil entity manager")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var payload wardenFilePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}

	s.EnsureWardenSummonHook()
	typeID := ResolveEntityTypeID(MobTypeWarden)
	if typeID < 0 {
		typeID = EntityTypeWardenID
	}

	mgr := s.wardenManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	for _, w := range payload.Wardens {
		if w.Health <= 0 {
			continue
		}
		normDim := world.NormalizeDimension(w.Dimension)
		w.Dimension = normDim
		if w.MaxHealth <= 0 {
			w.MaxHealth = DefaultWardenMaxHealth
		}
		id := w.EntityID
		if id == 0 || s.entities.Get(id) == nil {
			id = s.entities.Add(&world.Entity{
				ID:        w.EntityID,
				TypeID:    typeID,
				TypeName:  MobTypeWarden,
				Dimension: normDim,
				X:         w.X,
				Y:         w.Y,
				Z:         w.Z,
				Yaw:       w.Yaw,
				HeadYaw:   w.Yaw,
				OnGround:  true,
			})
			w.EntityID = id
		}
		tr := s.entityTracker()
		tr.mu.Lock()
		mem := tr.mobStateFor(id, tr.aiTickID)
		mem.healthInit = true
		mem.health = w.Health
		mem.lastHealth = w.Health
		tr.mu.Unlock()

		cloned := w.Clone()
		mgr.wardens[id] = &cloned
	}
	return nil
}

// MobXPReward returns the vanilla 26.1.2 experience orb reward dropped when a
// mob of typeName dies (0 for baby mobs).
func MobXPReward(typeName string, isBaby bool) int {
	if isBaby {
		if canonicalResourceName(typeName) == MobTypeZombie {
			return 12
		}
		return 0
	}
	switch canonicalResourceName(typeName) {
	case MobTypeWither:
		return int(WitherDeathXP)
	case MobTypeRavager:
		return 20
	case MobTypeEvoker, MobTypeBreeze:
		return 10
	case MobTypeZombie, MobTypeSkeleton, MobTypeBogged, MobTypeCreeper, MobTypeSpider,
		MobTypePhantom, MobTypePillager, MobTypeVindicator, MobTypeWitch,
		MobTypeWarden, MobTypeWitherSkeleton:
		return 5
	case MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken,
		MobTypeWolf, MobTypeCat, MobTypeParrot, MobTypeOcelot, MobTypeGoat,
		MobTypeFox, MobTypePanda, MobTypeRabbit,
		MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeLlama, MobTypeTraderLlama,
		MobTypeArmadillo, MobTypeSniffer, MobTypeCamel:
		return 2
	default:
		return 0
	}
}
