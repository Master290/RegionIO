package server

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

const (
	// MobTypeBee is the canonical 26.1.2 entity identifier for bees (`minecraft:bee`, ID 11).
	MobTypeBee = "minecraft:bee"

	// EntityTypeBeeID is the protocol 775 numeric entity type ID for `minecraft:bee`.
	EntityTypeBeeID int = 11

	// DefaultBeeMaxHealth is the vanilla 26.1.2 max health of a bee (10 HP = 5 hearts).
	DefaultBeeMaxHealth float32 = 10.0

	// BeeCollisionWidth and BeeCollisionHeight are the vanilla adult bee AABB dimensions.
	BeeCollisionWidth  = 0.7
	BeeCollisionHeight = 0.6

	// Bee SynchedEntityData metadata indices (protocol 775 / MC 26.1.2):
	//  - Index 16 (AgeableMob DATA_BABY_ID, boolean): is baby
	//  - Index 17 (AgeableMob AGE_LOCKED, boolean): age locked
	//  - Index 18 (Bee DATA_FLAGS_ID, byte): 0x02 = isRolling, 0x04 = hasStung, 0x08 = hasNectar
	//  - Index 19 (Bee DATA_ANGER_END_TIME, long / VarLong): anger end gameTime (-1L when calm)
	BeeMetaIndexBaby         byte = 16
	BeeMetaIndexAgeLocked    byte = 17
	BeeMetaIndexFlags        byte = 18
	BeeMetaIndexAngerEndTime byte = 19
	BeeMetaIndexAngerTime    byte = BeeMetaIndexAngerEndTime

	BeeFlagIsRolling byte = 0x02
	BeeFlagHasStung  byte = 0x04
	BeeFlagHasNectar byte = 0x08

	// Pollination & hive constants (vanilla 26.1.2).
	BeePollinateTargetTicks        = 400  // 20 seconds minimum flower pollination (`successfulPollinatingTicks > 400`)
	BeePollinateMaxDurationTicks   = 600  // max 30 seconds per pollination attempt
	BeePollinateCooldownTicks      = 200  // cooldown after pollination attempt (`COOLDOWN_BEFORE_LOCATING_NEW_FLOWER`)
	BeeMaxCropsGrownPerPollination = 10   // max crops fertilized while returning with nectar
	BeeCropGrowChance              = 0.05 // crop fertilization check while flying over a crop with nectar
	BeeMaxHiveOccupants            = 3    // max 3 bees inside a beehive or bee_nest
	BeeMinOccupationTicksNectar    = 2400 // 2 minutes inside hive when entering with nectar
	BeeMinOccupationTicksNoNectar  = 600  // 30 seconds inside hive when entering without nectar
	BeeMaxHoneyLevel               = 5    // honey_level 0..5
	BeeHiveSearchRadius            = 22   // search radius for hives
	BeeCampfireSmokeMaxDistance    = 5    // campfire up to 5 blocks below calms hive

	// Combat, sting, poison, and post-sting death constants (vanilla 26.1.2).
	BeeBaseAttackDamage          float32 = 2.0
	BeeSwarmAlertRadius          float64 = 22.0
	BeeAngerMinTicks                     = 400  // 20 seconds (`TimeUtil.rangeOfSeconds(20, 39)`)
	BeeAngerMaxTicks                     = 780  // 39 seconds (`TimeUtil.rangeOfSeconds(20, 39)`)
	BeePostStingDeathMinTicks            = 1000 // legacy bound; exact curve uses `1200 - timeSinceSting` every 5 ticks
	BeePostStingDeathMaxTicks            = 1200 // guaranteed post-sting death ceiling (`STING_DEATH_COUNTDOWN = 1200`)
	BeePoisonDurationNormalTicks         = 200  // 10s Poison I on Normal
	BeePoisonDurationHardTicks           = 360  // 18s Poison I on Hard
	BeeFlySpeed                  float64 = 0.24
	BeeAngryFlySpeed             float64 = 0.32
	BeeAttackReach               float64 = 1.6

	// Bee & Beehive sound effects.
	SoundBeeLoop           = "minecraft:entity.bee.loop"
	SoundBeeLoopAggressive = "minecraft:entity.bee.loop_aggressive"
	SoundBeeSting          = "minecraft:entity.bee.sting"
	SoundBeeDeath          = "minecraft:entity.bee.death"
	SoundBeeHurt           = "minecraft:entity.bee.hurt"
	SoundBeePollinate      = "minecraft:entity.bee.pollinate"
	SoundBeehiveEnter      = "minecraft:block.beehive.enter"
	SoundBeehiveExit       = "minecraft:block.beehive.exit"
	SoundBeehiveShear      = "minecraft:block.beehive.shear"
	SoundBeehiveWork       = "minecraft:block.beehive.work"
	SoundHoneyBottleDrink  = "minecraft:item.honey_bottle.drink"

	// Advancements for bees & beehives.
	AdvancementSafelyHarvestHoney = "minecraft:husbandry/safely_harvest_honey"
	CriterionSafelyHarvestHoney   = "safely_harvest_honey"
	AdvancementSilkTouchNest      = "minecraft:husbandry/silk_touch_nest"
	CriterionSilkTouchNest        = "silk_touch_nest"
)

var registerBeeAdvancementsOnce sync.Once

func ensureBeeAdvancementsRegistered() {
	registerBeeAdvancementsOnce.Do(func() {
		reg := DefaultAdvancementRegistry()
		if reg == nil {
			return
		}
		reg.registerIfAbsent(&AdvancementDef{
			ID:       AdvancementSafelyHarvestHoney,
			ParentID: "minecraft:husbandry/root",
			Criteria: []string{CriterionSafelyHarvestHoney},
			Requirements: [][]string{
				{CriterionSafelyHarvestHoney},
			},
		})
		reg.registerIfAbsent(&AdvancementDef{
			ID:       AdvancementSilkTouchNest,
			ParentID: "minecraft:husbandry/root",
			Criteria: []string{CriterionSilkTouchNest},
			Requirements: [][]string{
				{CriterionSilkTouchNest},
			},
		})
	})
}

type beeHivePosKey struct {
	Dimension string
	X, Y, Z   int
}

// BeeState holds per-entity state for a `minecraft:bee` (ID 11).
type BeeState struct {
	EntityID                   int32
	AgeLocked                  bool
	HasNectar                  bool
	HasStung                   bool
	IsRolling                  bool
	AngerTicks                 int
	AngerEndTime               int64
	AngryAtUUID                [16]byte
	HasAngryAtUUID             bool
	TargetSession              *PlayerSession
	TargetMobID                int32
	AttackCooldown             int
	TimeSinceSting             int
	DeathAfterStingTicks       int
	HiveDimension              string
	HasHivePos                 bool
	HiveX, HiveY, HiveZ        int
	HasFlowerPos               bool
	FlowerX, FlowerY, FlowerZ  int
	PollinatingTicks           int
	PollinateAttemptTicks      int
	PollinateCooldown          int
	TicksSincePollination      int
	CropsGrownSincePollination int
	StayOutOfHiveCountdown     int
	CannotEnterHiveTicks       int
	UnderWaterTicks            int
	WanderTicks                int
	WanderX, WanderY, WanderZ  float64
	CustomName                 string
}

// BeehiveOccupant represents a single bee stored inside a `minecraft:beehive` or `minecraft:bee_nest`.
type BeehiveOccupant struct {
	TypeName           string        `json:"id"`
	TicksInHive        int           `json:"ticks_in_hive"`
	MinOccupationTicks int           `json:"min_occupation_ticks"`
	HasNectar          bool          `json:"has_nectar"`
	Health             float32       `json:"health,omitempty"`
	IsBaby             bool          `json:"is_baby,omitempty"`
	AgeTicks           int           `json:"age_ticks,omitempty"`
	CustomName         string        `json:"custom_name,omitempty"`
	EntityData         *nbt.Compound `json:"-"`
}

// BeehiveBlockEntity stores the server-side block entity state for a `minecraft:beehive` or `minecraft:bee_nest`.
type BeehiveBlockEntity struct {
	Dimension     string
	X, Y, Z       int
	BlockName     string
	Occupants     []BeehiveOccupant
	FlowerPos     *[3]int
	ComponentsTag *nbt.Compound
}

type beeChunkKey struct {
	dim    string
	cx, cz int32
}

// BeeStateManager manages active `minecraft:bee` entities and `minecraft:beehive` / `minecraft:bee_nest` block entities.
type BeeStateManager struct {
	mu          sync.RWMutex
	loadedStore bool
	loadedChunk map[beeChunkKey]bool
	bees        map[int32]*BeeState
	hives       map[beeHivePosKey]*BeehiveBlockEntity
	droppedMeta map[string]string
}

var (
	beeManagersMu sync.Mutex
	beeManagers   = make(map[*Server]*BeeStateManager)
)

// BeeStates returns the server's BeeStateManager.
func (s *Server) BeeStates() *BeeStateManager {
	if s == nil {
		return nil
	}
	beeManagersMu.Lock()
	defer beeManagersMu.Unlock()
	mgr := beeManagers[s]
	if mgr == nil {
		mgr = &BeeStateManager{
			loadedChunk: make(map[beeChunkKey]bool),
			bees:        make(map[int32]*BeeState),
			hives:       make(map[beeHivePosKey]*BeehiveBlockEntity),
			droppedMeta: make(map[string]string),
		}
		beeManagers[s] = mgr
	}
	return mgr
}

// BeeStateFor returns a snapshot of the bee state for entityID.
func (s *Server) BeeStateFor(entityID int32) (BeeState, bool) {
	mgr := s.BeeStates()
	if mgr == nil {
		return BeeState{}, false
	}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.bees[entityID]
	if !ok || st == nil {
		return BeeState{}, false
	}
	return *st, true
}

func (s *Server) ensureBeeState(entityID int32) *BeeState {
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st, ok := mgr.bees[entityID]
	if !ok || st == nil {
		st = &BeeState{
			EntityID:             entityID,
			DeathAfterStingTicks: 1100,
		}
		mgr.bees[entityID] = st
	}
	return st
}

// RemoveBeeState removes tracking for a despawned or dead bee.
func (s *Server) RemoveBeeState(entityID int32) {
	mgr := s.BeeStates()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	delete(mgr.bees, entityID)
	mgr.mu.Unlock()
}

// SetBeeHasNectar sets whether a bee is currently carrying nectar and broadcasts its metadata.
func (s *Server) SetBeeHasNectar(entityID int32, hasNectar bool) {
	if s == nil {
		return
	}
	st := s.ensureBeeState(entityID)
	if st == nil {
		return
	}
	mgr := s.BeeStates()
	mgr.mu.Lock()
	st.HasNectar = hasNectar
	if hasNectar {
		st.CropsGrownSincePollination = 0
		st.TicksSincePollination = 0
	}
	mgr.mu.Unlock()
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			s.broadcastBeeMetadata(ent)
		}
	}
}

// SetBeeCustomName sets a custom name on a bee entity, preserved across beehive entry/exit.
func (s *Server) SetBeeCustomName(entityID int32, customName string) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return false
	}
	st := s.ensureBeeState(entityID)
	if st == nil {
		return false
	}
	mgr := s.BeeStates()
	mgr.mu.Lock()
	st.CustomName = strings.TrimSpace(customName)
	mgr.mu.Unlock()
	return true
}

// BeeCustomName returns the custom name of a bee entity, if any.
func (s *Server) BeeCustomName(entityID int32) string {
	st, ok := s.BeeStateFor(entityID)
	if !ok {
		return ""
	}
	return st.CustomName
}

// EncodeBeeDataPacket builds the ClientboundSetEntityDataPacket (0x63) payload for a `minecraft:bee` (ID 11).
func EncodeBeeDataPacket(entityID int32, isBaby bool, st BeeState) []byte {
	var flags byte
	if st.IsRolling {
		flags |= BeeFlagIsRolling
	}
	if st.HasStung {
		flags |= BeeFlagHasStung
	}
	if st.HasNectar {
		flags |= BeeFlagHasNectar
	}
	angerEnd := int64(-1)
	if st.AngerEndTime > 0 {
		angerEnd = st.AngerEndTime
	} else if st.AngerTicks > 0 {
		angerEnd = int64(st.AngerTicks)
	}
	w := protocol.NewWriter(32)
	w.VarInt(entityID)
	w.Byte(BeeMetaIndexBaby)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(isBaby)
	w.Byte(BeeMetaIndexAgeLocked)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(st.AgeLocked)
	w.Byte(BeeMetaIndexFlags)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(BeeMetaIndexAngerEndTime)
	w.VarInt(EntityDataSerializerLong)
	w.VarLong(angerEnd)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeBeeDataPacket decodes a ClientboundSetEntityDataPacket (0x63) payload produced by EncodeBeeDataPacket.
func DecodeBeeDataPacket(r *protocol.Reader) (entityID int32, isBaby bool, st BeeState, err error) {
	if r == nil {
		return 0, false, BeeState{}, errors.New("bee: nil protocol reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, BeeState{}, err
	}
	st.EntityID = entityID
	st.AngerEndTime = -1
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, BeeState{}, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, BeeState{}, err
		}
		switch idx {
		case BeeMetaIndexBaby:
			if ser != EntityDataSerializerBool {
				return 0, false, BeeState{}, errors.New("bee: unexpected baby serializer")
			}
			isBaby, err = r.Bool()
			if err != nil {
				return 0, false, BeeState{}, err
			}
		case BeeMetaIndexAgeLocked:
			if ser != EntityDataSerializerBool {
				return 0, false, BeeState{}, errors.New("bee: unexpected age_locked serializer")
			}
			st.AgeLocked, err = r.Bool()
			if err != nil {
				return 0, false, BeeState{}, err
			}
		case BeeMetaIndexFlags:
			if ser != EntityDataSerializerByte {
				return 0, false, BeeState{}, errors.New("bee: unexpected flags serializer")
			}
			flags, err := r.ReadByte()
			if err != nil {
				return 0, false, BeeState{}, err
			}
			st.IsRolling = (flags & BeeFlagIsRolling) != 0
			st.HasStung = (flags & BeeFlagHasStung) != 0
			st.HasNectar = (flags & BeeFlagHasNectar) != 0
		case BeeMetaIndexAngerEndTime:
			if ser != EntityDataSerializerLong {
				return 0, false, BeeState{}, errors.New("bee: unexpected anger_end_time serializer")
			}
			angerEnd, err := r.VarLong()
			if err != nil {
				return 0, false, BeeState{}, err
			}
			st.AngerEndTime = angerEnd
			if angerEnd > 0 {
				st.AngerTicks = int(angerEnd)
			} else {
				st.AngerTicks = 0
			}
		default:
			return 0, false, BeeState{}, fmt.Errorf("bee: unexpected metadata index %d", idx)
		}
	}
	return entityID, isBaby, st, nil
}

// BeeEntityDataPacket returns the encoded ClientboundSetEntityDataPacket (0x63) for an active bee entity.
func (s *Server) BeeEntityDataPacket(entityID int32) []byte {
	if s == nil || s.entities == nil {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return nil
	}
	st, _ := s.BeeStateFor(entityID)
	if st.AngerTicks > 0 && st.AngerEndTime <= 0 {
		gt, _ := s.WorldTime()
		st.AngerEndTime = gt + int64(st.AngerTicks)
	}
	return EncodeBeeDataPacket(entityID, s.IsMobBaby(entityID), st)
}

func (s *Server) broadcastBeeMetadata(ent *world.Entity) {
	if s == nil || ent == nil {
		return
	}
	st, _ := s.BeeStateFor(ent.ID)
	if st.AngerTicks > 0 && st.AngerEndTime <= 0 {
		gt, _ := s.WorldTime()
		st.AngerEndTime = gt + int64(st.AngerTicks)
	}
	isBaby := s.IsMobBaby(ent.ID)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeBeeDataPacket(ent.ID, isBaby, st))
}

// SpawnBee spawns a `minecraft:bee` (ID 11) in dimension at (x, y, z).
func (s *Server) SpawnBee(dimension string, x, y, z float64, isBaby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, fmt.Errorf("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeBee)
	if typeID < 0 {
		typeID = EntityTypeBeeID
	}
	entityID := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeBee,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.ensureBeeState(entityID)

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultBeeMaxHealth
	mem.lastHealth = DefaultBeeMaxHealth
	if isBaby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	if ent := s.entities.Get(entityID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.broadcastBeeMetadata(ent)
	}
	return entityID, nil
}

// IsBeehiveOrNestBlockState reports whether state is `minecraft:beehive` or `minecraft:bee_nest`.
func IsBeehiveOrNestBlockState(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	return IsBeehiveOrNestBlock(world.BlockName(state))
}

// IsBeehiveOrNestBlock returns true if blockStateName is `minecraft:beehive` or `minecraft:bee_nest`.
func IsBeehiveOrNestBlock(stateName string) bool {
	base := canonicalResourceName(strings.SplitN(stateName, "[", 2)[0])
	return base == "minecraft:beehive" || base == "minecraft:bee_nest"
}

// HydrateNaturalBeehiveAt checks whether a worldgen `StructureBlockEntity` with
// `ID == "minecraft:beehive"` exists at (x, y, z) in dimension (such as a natural
// `minecraft:bee_nest` generated by `BeehiveDecorator` on oak/birch/cherry/mangrove trees)
// and populates 2..3 adult bees inside the `BeehiveBlockEntity`, removing the consumed
// `StructureBlockEntity` so it is only hydrated once.
func (s *Server) HydrateNaturalBeehiveAt(dimension string, x, y, z int, rng *rand.Rand) *BeehiveBlockEntity {
	if s == nil {
		return nil
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	s.ensureChunkBeehivesLoaded(normDim, int32(x>>4), int32(z>>4))
	cache := s.DimensionChunks(normDim)
	if cache != nil {
		if sbe, exists := cache.StructureBlockEntityAt(x, y, z); exists && canonicalResourceName(sbe.ID) == "minecraft:beehive" {
			cache.RemoveStructureBlockEntity(x, y, z)
			key := beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z}
			mgr.mu.Lock()
			be := mgr.hives[key]
			if be == nil {
				blockName := "minecraft:bee_nest"
				if st := cache.GetBlock(x, y, z); IsBeehiveOrNestBlockState(st) {
					blockName = canonicalResourceName(world.BlockName(st))
				}
				be = &BeehiveBlockEntity{
					Dimension: normDim,
					X:         x,
					Y:         y,
					Z:         z,
					BlockName: blockName,
				}
				mgr.hives[key] = be
			}
			if len(be.Occupants) == 0 {
				if len(sbe.Bees) > 0 {
					for _, sb := range sbe.Bees {
						if len(be.Occupants) >= BeeMaxHiveOccupants {
							break
						}
						entID := sb.EntityID
						if entID == "" {
							entID = MobTypeBee
						}
						minTicks := sb.MinTicksInHive
						if minTicks <= 0 {
							minTicks = BeeMinOccupationTicksNoNectar
						}
						be.Occupants = append(be.Occupants, BeehiveOccupant{
							TypeName:           canonicalResourceName(entID),
							TicksInHive:        sb.TicksInHive,
							MinOccupationTicks: minTicks,
							Health:             DefaultBeeMaxHealth,
							EntityData:         nbt.NewCompound().Set("id", nbt.String(canonicalResourceName(entID))),
						})
					}
				} else {
					numBees := 2
					if rng != nil {
						numBees = 2 + rng.Intn(2)
					} else {
						numBees = 3
					}
					for i := 0; i < numBees && len(be.Occupants) < BeeMaxHiveOccupants; i++ {
						ticksIn := 200 * (i + 1)
						if rng != nil {
							ticksIn = rng.Intn(599)
						}
						be.Occupants = append(be.Occupants, BeehiveOccupant{
							TypeName:           MobTypeBee,
							TicksInHive:        ticksIn,
							MinOccupationTicks: BeeMinOccupationTicksNoNectar,
							HasNectar:          false,
							Health:             DefaultBeeMaxHealth,
							EntityData:         nbt.NewCompound().Set("id", nbt.String(MobTypeBee)),
						})
					}
				}
			}
			mgr.mu.Unlock()
			return be
		}
	}
	return nil
}

// HydrateChunkNaturalBeehives scans a loaded chunk (cx, cz) in dimension for any
// worldgen `StructureBlockEntity` with `ID == "minecraft:beehive"` and hydrates
// each into a `BeehiveBlockEntity` containing 2..3 adult bees.
func (s *Server) HydrateChunkNaturalBeehives(dimension string, cx, cz int32, rng *rand.Rand) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	baseX, baseZ := int(cx)<<4, int(cz)<<4
	count := 0
	for y := 50; y <= 140; y++ {
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				wx, wz := baseX+lx, baseZ+lz
				if IsBeehiveOrNestBlockState(cache.GetBlock(wx, y, wz)) {
					if s.HydrateNaturalBeehiveAt(normDim, wx, y, wz, rng) != nil {
						count++
					}
				}
			}
		}
	}
	return count
}

// GetOrCreateBeehive returns (or creates) the BeehiveBlockEntity for a beehive/bee_nest at (x, y, z).
func (s *Server) GetOrCreateBeehive(dimension string, x, y, z int) *BeehiveBlockEntity {
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	_ = s.HydrateNaturalBeehiveAt(normDim, x, y, z, nil)
	key := beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	be := mgr.hives[key]
	if be == nil {
		blockName := "minecraft:beehive"
		if cache := s.DimensionChunks(normDim); cache != nil {
			if st := cache.GetBlock(x, y, z); IsBeehiveOrNestBlockState(st) {
				blockName = canonicalResourceName(world.BlockName(st))
			}
		}
		be = &BeehiveBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			BlockName: blockName,
		}
		mgr.hives[key] = be
	}
	return be
}

// BeehiveFlowerPos returns the remembered flower position of a beehive/bee_nest at (x, y, z), if any.
func (s *Server) BeehiveFlowerPos(dimension string, x, y, z int) (fx, fy, fz int, ok bool) {
	mgr := s.BeeStates()
	if mgr == nil {
		return 0, 0, 0, false
	}
	normDim := world.NormalizeDimension(dimension)
	s.ensureChunkBeehivesLoaded(normDim, int32(x>>4), int32(z>>4))
	key := beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	be := mgr.hives[key]
	if be == nil || be.FlowerPos == nil {
		return 0, 0, 0, false
	}
	return be.FlowerPos[0], be.FlowerPos[1], be.FlowerPos[2], true
}

// SetBeehiveFlowerPos sets the remembered flower position of a beehive/bee_nest at (x, y, z).
func (s *Server) SetBeehiveFlowerPos(dimension string, x, y, z, fx, fy, fz int) {
	be := s.GetOrCreateBeehive(dimension, x, y, z)
	if be == nil {
		return
	}
	mgr := s.BeeStates()
	mgr.mu.Lock()
	pos := [3]int{fx, fy, fz}
	be.FlowerPos = &pos
	mgr.mu.Unlock()
}

// BeehiveOccupantCount returns the number of bees currently stored in the hive at (x, y, z).
func (s *Server) BeehiveOccupantCount(dimension string, x, y, z int) int {
	mgr := s.BeeStates()
	if mgr == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	_ = s.HydrateNaturalBeehiveAt(normDim, x, y, z, nil)
	key := beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	be := mgr.hives[key]
	if be == nil {
		return 0
	}
	return len(be.Occupants)
}

// BeehiveOccupants returns a copy of the occupants stored inside the hive at (x, y, z).
func (s *Server) BeehiveOccupants(dimension string, x, y, z int) []BeehiveOccupant {
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	_ = s.HydrateNaturalBeehiveAt(normDim, x, y, z, nil)
	key := beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	be := mgr.hives[key]
	if be == nil || len(be.Occupants) == 0 {
		return nil
	}
	out := make([]BeehiveOccupant, len(be.Occupants))
	for i := range be.Occupants {
		out[i] = be.Occupants[i]
		out[i].EntityData = world.CloneNBTCompound(be.Occupants[i].EntityData)
	}
	return out
}

// IsBeeNightOrRain returns true when bees in dimension should return to their hive
// because it is night (time of day 12542..23459 in Overworld) or raining/thundering.
func (s *Server) IsBeeNightOrRain(dimension string) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dimension)
	if s.IsRaining() || s.IsThundering() {
		return true
	}
	if normDim != world.DimensionOverworld {
		return false
	}
	_, dayTime := s.WorldTime()
	tod := ((dayTime % 24000) + 24000) % 24000
	return tod >= 12542 && tod < 23460
}

// TryEnterBeehive attempts to move a living `minecraft:bee` entity into the beehive/bee_nest at (hx, hy, hz).
// Returns true if the bee entered the hive and was despawned from the world.
func (s *Server) TryEnterBeehive(beeEntityID int32, dimension string, hx, hy, hz int) bool {
	if s == nil || s.entities == nil {
		return false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}
	hiveState := cache.GetBlock(hx, hy, hz)
	if !IsBeehiveOrNestBlockState(hiveState) {
		return false
	}
	ent := s.entities.Get(beeEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee || ent.EffectiveDimension() != normDim {
		return false
	}
	st, _ := s.BeeStateFor(beeEntityID)
	if st.HasStung || st.AngerTicks > 0 || st.CannotEnterHiveTicks > 0 || st.StayOutOfHiveCountdown > 0 || s.IsBeehiveFireNearby(normDim, hx, hy, hz) {
		return false
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return false
	}
	_ = s.HydrateNaturalBeehiveAt(normDim, hx, hy, hz, nil)
	key := beeHivePosKey{Dimension: normDim, X: hx, Y: hy, Z: hz}
	isBaby := s.IsMobBaby(beeEntityID)
	ageTicks := s.MobAge(beeEntityID)
	hp := s.MobHealth(beeEntityID)
	if hp <= 0 {
		hp = DefaultBeeMaxHealth
	}
	minTicks := BeeMinOccupationTicksNoNectar
	if st.HasNectar {
		minTicks = BeeMinOccupationTicksNectar
	}
	mgr.mu.Lock()
	be := mgr.hives[key]
	if be == nil {
		be = &BeehiveBlockEntity{
			Dimension: normDim,
			X:         hx,
			Y:         hy,
			Z:         hz,
			BlockName: canonicalResourceName(world.BlockName(hiveState)),
		}
		mgr.hives[key] = be
	}
	if len(be.Occupants) >= BeeMaxHiveOccupants {
		mgr.mu.Unlock()
		return false
	}
	if st.HasFlowerPos {
		fp := [3]int{st.FlowerX, st.FlowerY, st.FlowerZ}
		be.FlowerPos = &fp
	}
	entData := nbt.NewCompound().
		Set("id", nbt.String(MobTypeBee)).
		Set("Health", nbt.Float(hp)).
		Set("Age", nbt.Int(int32(ageTicks)))
	if st.HasNectar {
		entData.Set("HasNectar", nbt.Byte(1))
	} else {
		entData.Set("HasNectar", nbt.Byte(0))
	}
	entData.Set("HasStung", nbt.Byte(0))
	if st.HasFlowerPos {
		entData.Set("flower_pos", nbt.IntArray{int32(st.FlowerX), int32(st.FlowerY), int32(st.FlowerZ)})
	}
	if st.CustomName != "" {
		entData.Set("CustomName", nbt.String(st.CustomName))
	}
	be.Occupants = append(be.Occupants, BeehiveOccupant{
		TypeName:           MobTypeBee,
		TicksInHive:        0,
		MinOccupationTicks: minTicks,
		HasNectar:          st.HasNectar,
		Health:             hp,
		IsBaby:             isBaby,
		AgeTicks:           ageTicks,
		CustomName:         st.CustomName,
		EntityData:         entData,
	})
	delete(mgr.bees, beeEntityID)
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.entities.Remove(beeEntityID)
	tr := s.entityTracker()
	tr.mu.Lock()
	delete(tr.mobStates, beeEntityID)
	tr.mu.Unlock()

	s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{beeEntityID}))
	s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundBeehiveEnter, SoundSourceBlocks, float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension: normDim,
		Type:      GameEventBlockChange,
		X:         float64(hx) + 0.5,
		Y:         float64(hy) + 0.5,
		Z:         float64(hz) + 0.5,
	})
	return true
}

func beehiveFrontSpawnPos(hiveState uint16, hx, hy, hz int) (float64, float64, float64, int, int) {
	props := world.BlockProperties(hiveState)
	dx, dz := 0, -1
	switch props["facing"] {
	case "south":
		dx, dz = 0, 1
	case "west":
		dx, dz = -1, 0
	case "east":
		dx, dz = 1, 0
	default:
		dx, dz = 0, -1
	}
	return float64(hx) + 0.5 + float64(dx)*0.75, float64(hy) + 0.25, float64(hz) + 0.5 + float64(dz)*0.75, dx, dz
}

func (s *Server) canReleaseBeeInFrontOfHive(cache *world.Cache, hiveState uint16, hx, hy, hz int) bool {
	if cache == nil {
		return true
	}
	_, _, _, dx, dz := beehiveFrontSpawnPos(hiveState, hx, hy, hz)
	frontState := cache.GetBlock(hx+dx, hy, hz+dz)
	return isPassableBlock(frontState)
}

func (s *Server) spawnBeeFromOccupant(dimension string, hx, hy, hz int, hiveState uint16, occ BeehiveOccupant, emergency bool) int32 {
	sx, sy, sz, _, _ := beehiveFrontSpawnPos(hiveState, hx, hy, hz)
	if emergency {
		sx, sy, sz = float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5
	}
	beeID, err := s.SpawnBee(dimension, sx, sy, sz, occ.IsBaby)
	if err != nil || beeID <= 0 {
		return 0
	}
	hp := occ.Health
	if hp <= 0 {
		hp = DefaultBeeMaxHealth
	}
	s.SetMobHealth(beeID, hp)
	if occ.IsBaby && occ.AgeTicks < 0 {
		newAge := occ.AgeTicks + occ.TicksInHive
		if newAge >= 0 {
			s.SetMobAge(beeID, 0)
		} else {
			s.SetMobAge(beeID, newAge)
		}
	}
	normDim := world.NormalizeDimension(dimension)
	mgr := s.BeeStates()
	if mgr != nil {
		mgr.mu.Lock()
		var sharedFlower *[3]int
		if be := mgr.hives[beeHivePosKey{Dimension: normDim, X: hx, Y: hy, Z: hz}]; be != nil && be.FlowerPos != nil {
			fp := *be.FlowerPos
			sharedFlower = &fp
		}
		if st := mgr.bees[beeID]; st != nil {
			st.HiveDimension = normDim
			st.HasHivePos = true
			st.HiveX, st.HiveY, st.HiveZ = hx, hy, hz
			st.StayOutOfHiveCountdown = 400
			st.CannotEnterHiveTicks = 400
			st.TicksSincePollination = 0
			st.CropsGrownSincePollination = 0
			st.CustomName = occ.CustomName
			if sharedFlower != nil {
				st.HasFlowerPos = true
				st.FlowerX, st.FlowerY, st.FlowerZ = sharedFlower[0], sharedFlower[1], sharedFlower[2]
			}
			if emergency {
				st.HasNectar = occ.HasNectar
			}
		}
		mgr.mu.Unlock()
	}
	if ent := s.entities.Get(beeID); ent != nil {
		s.broadcastBeeMetadata(ent)
	}
	return beeID
}

// TickBeehives ticks all active `minecraft:beehive` and `minecraft:bee_nest` block entities,
// incrementing occupant time and releasing bees when `TicksInHive >= MinOccupationTicks`
// (during daytime and clear weather), incrementing `honey_level` (+1, max 5) when `HasNectar` is true.
func (s *Server) TickBeehives(rng *rand.Rand) {
	mgr := s.BeeStates()
	if s == nil || mgr == nil {
		return
	}
	s.ensureBeehivesLoaded()
	type releaseItem struct {
		dim       string
		x, y, z   int
		hiveState uint16
		occ       BeehiveOccupant
	}
	var toRelease []releaseItem

	mgr.mu.Lock()
	for key, be := range mgr.hives {
		if be == nil || len(be.Occupants) == 0 {
			continue
		}
		cache := s.DimensionChunks(key.Dimension)
		if cache == nil {
			continue
		}
		hiveState := cache.GetBlock(key.X, key.Y, key.Z)
		if !IsBeehiveOrNestBlockState(hiveState) {
			delete(mgr.hives, key)
			continue
		}
		nightOrRain := s.IsBeeNightOrRain(key.Dimension)
		canExitFront := s.canReleaseBeeInFrontOfHive(cache, hiveState, key.X, key.Y, key.Z)
		remaining := be.Occupants[:0]
		for _, occ := range be.Occupants {
			occ.TicksInHive++
			minTicks := occ.MinOccupationTicks
			if minTicks <= 0 {
				if occ.HasNectar {
					minTicks = BeeMinOccupationTicksNectar
				} else {
					minTicks = BeeMinOccupationTicksNoNectar
				}
			}
			if occ.TicksInHive >= minTicks && !nightOrRain && canExitFront {
				toRelease = append(toRelease, releaseItem{
					dim:       key.Dimension,
					x:         key.X,
					y:         key.Y,
					z:         key.Z,
					hiveState: hiveState,
					occ:       occ,
				})
			} else {
				remaining = append(remaining, occ)
			}
		}
		be.Occupants = remaining
	}
	mgr.mu.Unlock()

	for _, rel := range toRelease {
		if rel.occ.HasNectar {
			curHoney := s.BeehiveHoneyLevelAt(rel.dim, rel.x, rel.y, rel.z)
			if curHoney < BeeMaxHoneyLevel {
				inc := 1
				if rng != nil && curHoney+1 < BeeMaxHoneyLevel && rng.Intn(100) == 0 {
					inc = 2
				}
				nextHoney := curHoney + inc
				if nextHoney > BeeMaxHoneyLevel {
					nextHoney = BeeMaxHoneyLevel
				}
				s.SetBeehiveHoneyLevel(rel.dim, rel.x, rel.y, rel.z, nextHoney)
			}
		}
		s.spawnBeeFromOccupant(rel.dim, rel.x, rel.y, rel.z, rel.hiveState, rel.occ, false)
		cx, cz := int32(rel.x>>4), int32(rel.z>>4)
		s.BroadcastDimensionChunk(rel.dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundBeehiveExit, SoundSourceBlocks, float64(rel.x)+0.5, float64(rel.y)+0.5, float64(rel.z)+0.5, 1.0, 1.0, 0))
		s.EmitVibration(VibrationEvent{
			Dimension: rel.dim,
			Type:      GameEventBlockChange,
			X:         float64(rel.x) + 0.5,
			Y:         float64(rel.y) + 0.5,
			Z:         float64(rel.z) + 0.5,
		})
	}
}

// ReleaseBeesFromHive releases all bees currently inside the hive at (hx, hy, hz).
// If angerAtSession is non-nil (and difficulty != Peaceful), all released bees + nearby bees
// become angry at angerAtSession for 400..800 ticks.
func (s *Server) ReleaseBeesFromHive(dimension string, hx, hy, hz int, angerAtSession *PlayerSession, emergency bool, rng *rand.Rand) []int32 {
	mgr := s.BeeStates()
	if s == nil || mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	_ = s.HydrateNaturalBeehiveAt(normDim, hx, hy, hz, rng)
	key := beeHivePosKey{Dimension: normDim, X: hx, Y: hy, Z: hz}
	var hiveState uint16
	if cache := s.DimensionChunks(normDim); cache != nil {
		hiveState = cache.GetBlock(hx, hy, hz)
	}
	mgr.mu.Lock()
	be := mgr.hives[key]
	if be == nil || len(be.Occupants) == 0 {
		mgr.mu.Unlock()
		return nil
	}
	occupants := make([]BeehiveOccupant, len(be.Occupants))
	copy(occupants, be.Occupants)
	be.Occupants = nil
	mgr.mu.Unlock()

	spawned := make([]int32, 0, len(occupants))
	for _, occ := range occupants {
		id := s.spawnBeeFromOccupant(normDim, hx, hy, hz, hiveState, occ, emergency)
		if id > 0 {
			spawned = append(spawned, id)
			if angerAtSession != nil && s.Difficulty() != DifficultyPeaceful {
				s.AngerBeeAtPlayer(id, angerAtSession, rng)
			}
		}
	}
	return spawned
}
