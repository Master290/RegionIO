package server

import (
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// Raider mob entity type identifiers and protocol 775 (Minecraft 26.1.2)
// BuiltInRegistries.ENTITY_TYPE network IDs.
const (
	MobTypePillager   = "minecraft:pillager"
	MobTypeVindicator = "minecraft:vindicator"
	MobTypeEvoker     = "minecraft:evoker"
	MobTypeRavager    = "minecraft:ravager"
	MobTypeWitch      = "minecraft:witch"

	EntityTypeEvokerID     int = 46
	EntityTypePillagerID   int = 101
	EntityTypeRavagerID    int = 106
	EntityTypeVindicatorID int = 140
	EntityTypeWitchID      int = 143

	// Vanilla 26.1.2 raider max health values.
	DefaultPillagerMaxHealth   float32 = 24.0
	DefaultVindicatorMaxHealth float32 = 24.0
	DefaultEvokerMaxHealth     float32 = 24.0
	DefaultRavagerMaxHealth    float32 = 100.0
	DefaultWitchMaxHealth      float32 = 26.0

	// Vanilla 26.1.2 raider base attack damages (Normal difficulty).
	PillagerBaseDamage   float32 = 4.0
	VindicatorBaseDamage float32 = 7.5
	EvokerBaseDamage     float32 = 6.0
	RavagerBaseDamage    float32 = 12.0
	WitchBaseDamage      float32 = 6.0

	// Raider movement and combat parameters.
	RaiderChaseSpeed          = 0.16
	RaiderWanderSpeed         = 0.09
	RaiderAggroRange          = 48.0
	RaiderMeleeReach          = 2.0
	RaiderRangedReach         = 14.0
	RaiderAttackCooldownTicks = 25
)

// Ominous bottle, Bad Omen, Raid Omen, Hero of the Village, and Raid lifecycle constants.
const (
	ItemOminousBottle = "minecraft:ominous_bottle"
	ItemWhiteBanner   = "minecraft:white_banner"

	// OminousBottleDurationTicks is 100 minutes (6000s = 120000 ticks) of Bad Omen.
	OminousBottleDurationTicks int32 = 120000

	// RaidOmenDurationTicks is 30 seconds (600 ticks) before Raid Omen triggers a raid in 26.1.2.
	RaidOmenDurationTicks int32 = 600

	// HeroOfTheVillageDurationTicks is 40 minutes (2400s = 48000 ticks).
	HeroOfTheVillageDurationTicks int32 = 48000

	// MaxBadOmenAmplifier is the highest 0-based Bad Omen / Raid Omen amplifier (level V = 4).
	MaxBadOmenAmplifier int32 = 4

	// MaxBadOmenLevel is the maximum raid Bad Omen level (1..5).
	MaxBadOmenLevel int = 5

	// Village and Raid radii (in blocks).
	VillageDetectionRadius = 48.0
	DefaultRaidRadius      = 96.0
	RaidWaveSpawnMinRadius = 20.0
	RaidWaveSpawnMaxRadius = 32.0

	// Raid timing constants (in game ticks at 20 TPS).
	RaidPreWaveWarmupTicks      int32 = 300   // 15 seconds warmup before each wave
	RaidPostEndCelebrationTicks int32 = 200   // 10 seconds victory/defeat display before removal
	RaidMaxActiveTicks          int64 = 48000 // 40 minutes raid timeout
)

// RaidStatus represents the lifecycle state of a Raid.
type RaidStatus string

const (
	RaidStatusOngoing RaidStatus = "ongoing"
	RaidStatusVictory RaidStatus = "victory"
	RaidStatusDefeat  RaidStatus = "defeat"
	RaidStatusStopped RaidStatus = "stopped"
)

var (
	raiderMobTypes = [5]string{
		MobTypePillager,
		MobTypeVindicator,
		MobTypeEvoker,
		MobTypeRavager,
		MobTypeWitch,
	}
	fallbackRaiderEntityTypeIDs = map[string]int{
		MobTypeEvoker:     EntityTypeEvokerID,
		MobTypePillager:   EntityTypePillagerID,
		MobTypeRavager:    EntityTypeRavagerID,
		MobTypeVindicator: EntityTypeVindicatorID,
		MobTypeWitch:      EntityTypeWitchID,
	}
)

// AllRaiderMobTypes returns a copy of the 5 vanilla raider mob type identifiers.
func AllRaiderMobTypes() []string {
	out := make([]string, len(raiderMobTypes))
	copy(out, raiderMobTypes[:])
	return out
}

// IsRaiderMobType reports whether typeName is a raid member mob (pillager,
// vindicator, evoker, ravager, or witch).
func IsRaiderMobType(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeRavager, MobTypeWitch:
		return true
	default:
		return false
	}
}

// ResolveRaiderEntityTypeID returns the protocol 775 BuiltInRegistries.ENTITY_TYPE
// numeric ID for a raider mob type (or any mob supported by ResolveEntityTypeID).
func ResolveRaiderEntityTypeID(typeName string) int {
	norm := canonicalResourceName(typeName)
	if id := ResolveEntityTypeID(norm); id >= 0 {
		return id
	}
	if idx := registry.EntityTypeIndex(norm); idx >= 0 {
		return idx
	}
	if id, ok := fallbackRaiderEntityTypeIDs[norm]; ok {
		return id
	}
	return -1
}

// RaiderMaxHealth returns the vanilla 26.1.2 maximum health for a raider mob.
func RaiderMaxHealth(typeName string) float32 {
	switch canonicalResourceName(typeName) {
	case MobTypePillager:
		return DefaultPillagerMaxHealth
	case MobTypeVindicator:
		return DefaultVindicatorMaxHealth
	case MobTypeEvoker:
		return DefaultEvokerMaxHealth
	case MobTypeRavager:
		return DefaultRavagerMaxHealth
	case MobTypeWitch:
		return DefaultWitchMaxHealth
	default:
		return ResolveMobMaxHealth(typeName)
	}
}

// RaiderBaseAttackDamage returns the base attack damage (Normal difficulty) for a raider mob.
func RaiderBaseAttackDamage(typeName string) float32 {
	switch canonicalResourceName(typeName) {
	case MobTypePillager:
		return PillagerBaseDamage
	case MobTypeVindicator:
		return VindicatorBaseDamage
	case MobTypeEvoker:
		return EvokerBaseDamage
	case MobTypeRavager:
		return RavagerBaseDamage
	case MobTypeWitch:
		return WitchBaseDamage
	default:
		return ZombieAttackDamage
	}
}

// --- Ominous Bottle Item & Per-Slot Amplifier Metadata ---

// IsOminousBottleItem reports whether stack is a minecraft:ominous_bottle.
func IsOminousBottleItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && canonicalResourceName(stack.ResolvedID()) == ItemOminousBottle
}

type playerOminousBottleMeta struct {
	mu         sync.Mutex
	amplifiers [world.PlayerInventorySlots]int32
	hasCustom  [world.PlayerInventorySlots]bool
}

var playerOminousBottles sync.Map // map[*PlayerSession]*playerOminousBottleMeta

func getOminousBottleMeta(session *PlayerSession) *playerOminousBottleMeta {
	if session == nil {
		return nil
	}
	if v, ok := playerOminousBottles.Load(session); ok {
		return v.(*playerOminousBottleMeta)
	}
	actual, _ := playerOminousBottles.LoadOrStore(session, &playerOminousBottleMeta{})
	return actual.(*playerOminousBottleMeta)
}

// GetSlotOminousBottleAmplifier returns the 0-based Bad Omen amplifier (0..4)
// stored on an ominous_bottle in session's inventory slot (0..45). Defaults to 0.
func GetSlotOminousBottleAmplifier(session *PlayerSession, slot int) int32 {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return 0
	}
	if !IsOminousBottleItem(session.InventorySlot(slot)) {
		return 0
	}
	tr := getOminousBottleMeta(session)
	tr.mu.Lock()
	amp := int32(0)
	if tr.hasCustom[slot] {
		amp = tr.amplifiers[slot]
	}
	tr.mu.Unlock()
	return clampBadOmenAmplifier(amp)
}

// SetSlotOminousBottleAmplifier sets the 0-based Bad Omen amplifier (0..4) for
// an ominous_bottle in session's inventory slot (0..45).
func SetSlotOminousBottleAmplifier(session *PlayerSession, slot int, amplifier int32) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	amp := clampBadOmenAmplifier(amplifier)
	tr := getOminousBottleMeta(session)
	tr.mu.Lock()
	tr.amplifiers[slot] = amp
	tr.hasCustom[slot] = true
	tr.mu.Unlock()
}

func clearSlotOminousBottleAmplifier(session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getOminousBottleMeta(session)
	tr.mu.Lock()
	tr.amplifiers[slot] = 0
	tr.hasCustom[slot] = false
	tr.mu.Unlock()
}

// SwapSlotOminousBottleAmplifier swaps any tracked ominous_bottle amplifier
// metadata between slotA and slotB on session.
func SwapSlotOminousBottleAmplifier(session *PlayerSession, slotA, slotB int) {
	if session == nil || slotA == slotB ||
		slotA < 0 || slotA >= world.PlayerInventorySlots ||
		slotB < 0 || slotB >= world.PlayerInventorySlots {
		return
	}
	tr := getOminousBottleMeta(session)
	tr.mu.Lock()
	tr.amplifiers[slotA], tr.amplifiers[slotB] = tr.amplifiers[slotB], tr.amplifiers[slotA]
	tr.hasCustom[slotA], tr.hasCustom[slotB] = tr.hasCustom[slotB], tr.hasCustom[slotA]
	tr.mu.Unlock()
}

// AssociateDroppedOminousBottleAmplifier records the Bad Omen amplifier (0..4)
// on a spawned ominous_bottle item entity so picking it up restores the amplifier.
func (s *Server) AssociateDroppedOminousBottleAmplifier(itemEntityID int32, amplifier int32) {
	if s == nil || itemEntityID <= 0 {
		return
	}
	amp := clampBadOmenAmplifier(amplifier)
	rm := s.raidManager()
	rm.mu.Lock()
	if rm.droppedOminousBottles == nil {
		rm.droppedOminousBottles = make(map[int32]int32)
	}
	rm.droppedOminousBottles[itemEntityID] = amp
	rm.mu.Unlock()
}

// DroppedOminousBottleAmplifier returns the Bad Omen amplifier (0..4) associated
// with a dropped ominous_bottle item entity, if any.
func (s *Server) DroppedOminousBottleAmplifier(itemEntityID int32) (int32, bool) {
	if s == nil || itemEntityID <= 0 {
		return 0, false
	}
	rm := s.raidManager()
	rm.mu.Lock()
	amp, ok := rm.droppedOminousBottles[itemEntityID]
	rm.mu.Unlock()
	return clampBadOmenAmplifier(amp), ok
}

// TakeDroppedOminousBottleAmplifier removes and returns the Bad Omen amplifier
// (0..4) associated with a dropped ominous_bottle item entity, if any.
func (s *Server) TakeDroppedOminousBottleAmplifier(itemEntityID int32) (int32, bool) {
	if s == nil || itemEntityID <= 0 {
		return 0, false
	}
	rm := s.raidManager()
	rm.mu.Lock()
	amp, ok := rm.droppedOminousBottles[itemEntityID]
	if ok {
		delete(rm.droppedOminousBottles, itemEntityID)
	}
	rm.mu.Unlock()
	return clampBadOmenAmplifier(amp), ok
}

// SetGrantBadOmenOnCaptainKill configures whether killing a Raid/Patrol Captain
// also directly grants or upgrades EffectBadOmen on the killer in addition to
// dropping an ominous_bottle.
func (s *Server) SetGrantBadOmenOnCaptainKill(enabled bool) {
	if s == nil {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	rm.grantBadOmenOnCaptainKill = enabled
	rm.mu.Unlock()
}

// GrantBadOmenOnCaptainKill reports whether killing a Raid/Patrol Captain
// directly grants EffectBadOmen on the killer.
func (s *Server) GrantBadOmenOnCaptainKill() bool {
	if s == nil {
		return false
	}
	rm := s.raidManager()
	rm.mu.Lock()
	enabled := rm.grantBadOmenOnCaptainKill
	rm.mu.Unlock()
	return enabled
}

// GrantBadOmenFromCaptainKill grants or upgrades EffectBadOmen (120000 ticks = 100m,
// clamped to amplifier 0..4 = Bad Omen I..V) on session when killing a captain.
func (s *Server) GrantBadOmenFromCaptainKill(session *PlayerSession, captainAmplifier int32) int32 {
	if s == nil || session == nil || session.IsDead() {
		return 0
	}
	amp := clampBadOmenAmplifier(captainAmplifier)
	if existing, ok := session.PlayerEffect(EffectBadOmen); ok {
		next := existing.Amplifier + 1
		if amp > next {
			next = amp
		}
		amp = clampBadOmenAmplifier(next)
	}
	eff := NewStatusEffectInstance(EffectBadOmen, OminousBottleDurationTicks, amp)
	s.ApplyPlayerEffect(session, eff)
	return amp
}

func clampBadOmenAmplifier(amp int32) int32 {
	if amp < 0 {
		return 0
	}
	if amp > MaxBadOmenAmplifier {
		return MaxBadOmenAmplifier
	}
	return amp
}

// DrinkOminousBottle consumes one minecraft:ominous_bottle from session's
// specified hand (HandMain or HandOffHand), grants minecraft:bad_omen for
// 100 minutes (120000 ticks) at the bottle's amplifier (0..4), plays the
// ominous bottle dispose sound, and fires consume_item advancements.
// Unlike regular potions, ominous bottles shatter on use and do not leave a glass bottle.
func (s *Server) DrinkOminousBottle(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if !IsOminousBottleItem(stack) {
		return false
	}
	amp := GetSlotOminousBottleAmplifier(session, slot)
	snap := session.Snapshot()
	if snap.GameMode != GameModeCreative {
		rem := stack.Count - 1
		if rem <= 0 {
			clearSlotOminousBottleAmplifier(session, slot)
			session.SetInventorySlot(slot, world.ItemStack{})
		} else {
			session.SetInventorySlot(slot, world.NewItemStack(stack.ResolvedItemID(), rem))
		}
	}
	if session.send != nil {
		_ = session.send(protocol.PlayEntityEvent, EncodeEntityEventPacket(session.EntityID, EntityEventUseItemComplete))
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotPacket(stateID, slot, session.InventorySlot(slot)))
	}

	s.DrinkOminousBottleWithAmplifier(session, amp)
	return true
}

// DrinkOminousBottleWithAmplifier applies Bad Omen (120000 ticks, amplifier 0..4)
// to session, broadcasts the ominous bottle dispose sound, and fires consume_item
// advancement criteria.
func (s *Server) DrinkOminousBottleWithAmplifier(session *PlayerSession, amplifier int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	amp := clampBadOmenAmplifier(amplifier)
	if existing, ok := session.PlayerEffect(EffectBadOmen); ok && existing.Amplifier >= amp {
		// In vanilla, drinking an ominous bottle or killing a captain upgrades
		// Bad Omen by +1 up to amplifier 4 (Bad Omen V) if already active.
		amp = clampBadOmenAmplifier(existing.Amplifier + 1)
	}
	eff := NewStatusEffectInstance(EffectBadOmen, OminousBottleDurationTicks, amp)
	s.ApplyPlayerEffect(session, eff)

	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastChunk(cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.ominous_bottle.dispose", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	s.TriggerConsumeItem(session, world.NewNamedItemStack(ItemOminousBottle, 1))
	return true
}

// --- Village Detection (Villagers & Beds) ---

func isBedBlockState(state uint16) bool {
	return IsBedBlock(state)
}

// FindVillageCenterNear searches for a village near (x, y, z) in dim within
// radius by locating living villager entities and/or bed blocks in loaded chunks.
// Returns the centroid (centerX, centerY, centerZ), counts of villagers and beds,
// and whether a valid village was found.
func (s *Server) FindVillageCenterNear(dim string, x, y, z, radius float64) (centerX, centerY, centerZ float64, villagerCount, bedCount int, found bool) {
	if s == nil {
		return 0, 0, 0, 0, 0, false
	}
	if radius <= 0 {
		radius = VillageDetectionRadius
	}
	normDim := world.NormalizeDimension(dim)
	rSq := radius * radius

	var sumX, sumY, sumZ float64
	var weight int

	if s.entities != nil {
		allEnts := s.entities.AppendAll(nil)
		for i := range allEnts {
			ent := &allEnts[i]
			if ent.TypeName != MobTypeVillager || ent.EffectiveDimension() != normDim {
				continue
			}
			dx := ent.X - x
			dy := ent.Y - y
			dz := ent.Z - z
			if dx*dx+dy*dy+dz*dz <= rSq {
				villagerCount++
				sumX += ent.X
				sumY += ent.Y
				sumZ += ent.Z
				weight++
			}
		}
	}

	// Also include any claimed villager beds and claimed workstations in normDim within radius.
	if sm := s.villagerSocial(); sm != nil {
		sm.mu.Lock()
		for _, site := range sm.bedByEntity {
			if world.NormalizeDimension(site.Dimension) != normDim {
				continue
			}
			sx := float64(site.Pos.X) + 0.5
			sy := float64(site.Pos.Y)
			sz := float64(site.Pos.Z) + 0.5
			dx := sx - x
			dy := sy - y
			dz := sz - z
			if dx*dx+dy*dy+dz*dz <= rSq {
				bedCount++
				sumX += sx
				sumY += sy
				sumZ += sz
				weight++
			}
		}
		for _, site := range sm.jobSiteByEntity {
			if world.NormalizeDimension(site.Dimension) != normDim {
				continue
			}
			sx := float64(site.Pos.X) + 0.5
			sy := float64(site.Pos.Y)
			sz := float64(site.Pos.Z) + 0.5
			dx := sx - x
			dy := sy - y
			dz := sz - z
			if dx*dx+dy*dy+dz*dz <= rSq {
				sumX += sx
				sumY += sy
				sumZ += sz
				weight++
			}
		}
		sm.mu.Unlock()
	}

	// If no villagers or claimed POIs were found nearby, also check for bed blocks within a
	// compact neighborhood around (x, y, z) so bed POIs can anchor a village.
	cache := s.DimensionChunks(normDim)
	if weight == 0 && cache != nil {
		bedScanH := int(math.Min(radius, 8))
		bedScanV := 4
		bx0 := int(math.Floor(x))
		by0 := int(math.Floor(y))
		bz0 := int(math.Floor(z))
		for dy := -bedScanV; dy <= bedScanV; dy++ {
			by := by0 + dy
			if by < world.MinY || by >= world.MinY+world.WorldHeight {
				continue
			}
			for dx := -bedScanH; dx <= bedScanH; dx++ {
				for dz := -bedScanH; dz <= bedScanH; dz++ {
					if float64(dx*dx+dy*dy+dz*dz) > rSq {
						continue
					}
					bx, bz := bx0+dx, bz0+dz
					if isBedBlockState(cache.GetBlock(bx, by, bz)) {
						bedCount++
						sumX += float64(bx) + 0.5
						sumY += float64(by)
						sumZ += float64(bz) + 0.5
						weight++
					}
				}
			}
		}
	}

	if weight == 0 {
		return 0, 0, 0, 0, 0, false
	}
	inv := 1.0 / float64(weight)
	return sumX * inv, sumY * inv, sumZ * inv, villagerCount, bedCount, true
}

// HasVillagePresenceAt reports whether at least one living villager or claimed
// bed still exists within radius of (centerX, centerY, centerZ) in dim.
func (s *Server) HasVillagePresenceAt(dim string, centerX, centerY, centerZ, radius float64) bool {
	_, _, _, vCount, bCount, found := s.FindVillageCenterNear(dim, centerX, centerY, centerZ, radius)
	return found && (vCount > 0 || bCount > 0)
}

// --- Raid Struct & Server Raid Manager ---

// RaiderState tracks a single spawned raider entity participating in a Raid or Patrol.
type RaiderState struct {
	EntityID         int32
	TypeName         string
	RaidID           int32
	Wave             int
	IsCaptain        bool
	BadOmenAmplifier int32
	MaxHealth        float32
	AttackCooldown   int
}

// Raid represents an active or recently concluded village raid in a dimension.
type Raid struct {
	ID              int32
	Dimension       string
	CenterX         float64
	CenterY         float64
	CenterZ         float64
	Status          RaidStatus
	BadOmenLevel    int
	GroupsSpawned   int
	TotalWaves      int
	TicksActive     int64
	PreWaveTicks    int32
	PostEndTicks    int32
	TotalWaveHealth float32
	BossBarUUID     [16]byte
	HasBossBar      bool
	Raiders         map[int32]*RaiderState // entityID -> RaiderState
	Heroes          map[[16]byte]bool      // participating player UUIDs
}

// Clone returns a deep copy of r.
func (r *Raid) Clone() *Raid {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Raiders = make(map[int32]*RaiderState, len(r.Raiders))
	for k, v := range r.Raiders {
		if v != nil {
			rv := *v
			cp.Raiders[k] = &rv
		}
	}
	cp.Heroes = make(map[[16]byte]bool, len(r.Heroes))
	for u, ok := range r.Heroes {
		cp.Heroes[u] = ok
	}
	return &cp
}

// AliveRaiderCount returns the number of raiders currently tracked in this raid.
func (r *Raid) AliveRaiderCount() int {
	if r == nil {
		return 0
	}
	return len(r.Raiders)
}

type raidOmenPending struct {
	Dimension string
	CenterX   float64
	CenterY   float64
	CenterZ   float64
	Amplifier int32
}

type serverRaidManager struct {
	mu                        sync.Mutex
	nextRaidID                int32
	raids                     map[int32]*Raid
	raiderIndex               map[int32]*RaiderState       // entityID -> RaiderState (both raid members and patrol captains)
	omenCenters               map[[16]byte]raidOmenPending // player UUID -> pending Raid Omen village center
	droppedOminousBottles     map[int32]int32              // itemEntityID -> Bad Omen amplifier (0..4)
	grantBadOmenOnCaptainKill bool
	rng                       *rand.Rand
}

func (s *Server) raidManager() *serverRaidManager {
	if s == nil {
		return &serverRaidManager{
			raids:                 make(map[int32]*Raid),
			raiderIndex:           make(map[int32]*RaiderState),
			omenCenters:           make(map[[16]byte]raidOmenPending),
			droppedOminousBottles: make(map[int32]int32),
			rng:                   rand.New(rand.NewSource(time.Now().UnixNano())),
		}
	}
	return loadOrInitCore(&s.core.raids, func() *serverRaidManager {
		return &serverRaidManager{
			raids:                 make(map[int32]*Raid),
			raiderIndex:           make(map[int32]*RaiderState),
			omenCenters:           make(map[[16]byte]raidOmenPending),
			droppedOminousBottles: make(map[int32]int32),
			rng:                   rand.New(rand.NewSource(time.Now().UnixNano())),
		}
	})
}

// ActiveRaids returns snapshots of all currently tracked raids sorted by ID.
func (s *Server) ActiveRaids() []*Raid {
	if s == nil {
		return nil
	}
	rm := s.raidManager()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if len(rm.raids) == 0 {
		return nil
	}
	out := make([]*Raid, 0, len(rm.raids))
	for _, r := range rm.raids {
		if r != nil {
			out = append(out, r.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// RaidByID returns a snapshot of the raid with raidID, if present.
func (s *Server) RaidByID(raidID int32) (*Raid, bool) {
	if s == nil {
		return nil, false
	}
	rm := s.raidManager()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil {
		return nil, false
	}
	return r.Clone(), true
}

// RaidAt looks up an active raid whose center is within DefaultRaidRadius (96 blocks)
// of (x, y, z) in dim.
func (s *Server) RaidAt(dim string, x, y, z float64) (*Raid, bool) {
	if s == nil {
		return nil, false
	}
	normDim := world.NormalizeDimension(dim)
	maxDistSq := DefaultRaidRadius * DefaultRaidRadius

	rm := s.raidManager()
	rm.mu.Lock()
	defer rm.mu.Unlock()

	var best *Raid
	bestDistSq := maxDistSq
	for _, r := range rm.raids {
		if r == nil || r.Status == RaidStatusStopped || world.NormalizeDimension(r.Dimension) != normDim {
			continue
		}
		dx := r.CenterX - x
		dy := r.CenterY - y
		dz := r.CenterZ - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= bestDistSq {
			best = r
			bestDistSq = dSq
		}
	}
	if best == nil {
		return nil, false
	}
	return best.Clone(), true
}
