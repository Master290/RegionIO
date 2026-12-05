package server

import (
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// Villager entity constants and protocol 775 (26.1.2) metadata IDs.
const (
	MobTypeVillager = "minecraft:villager"

	// EntityTypeVillagerID is BuiltInRegistries.ENTITY_TYPE ID for "minecraft:villager"
	// in Minecraft 26.1.2 (protocol 775), used as fallback if ids.go does not list it.
	EntityTypeVillagerID int32 = 139

	// VillagerWanderSpeed is the passive wandering speed for villagers (blocks/tick).
	VillagerWanderSpeed = 0.08

	// DefaultVillagerMaxHealth is the vanilla max health of a villager (20 HP = 10 hearts).
	DefaultVillagerMaxHealth float32 = 20.0

	// Villager badge levels: 1 (Novice), 2 (Apprentice), 3 (Journeyman), 4 (Expert), 5 (Master).
	MinVillagerLevel = 1
	MaxVillagerLevel = 5

	// PlaySetEntityDataCB is ClientboundSetEntityDataPacket (0x63 in protocol 775).
	PlaySetEntityDataCB int32 = 0x63

	// EntityDataVillagerDataID is the SynchedEntityData accessor ID for
	// Villager.DATA_VILLAGER_DATA in Minecraft 26.1.2 (19).
	EntityDataVillagerDataID byte = 19

	// EntityDataSerializerVillagerData is EntityDataSerializers.VILLAGER_DATA ID
	// in Minecraft 26.1.2 (18).
	EntityDataSerializerVillagerData int32 = 18

	// EntityEventVillagerHappy is ClientboundEntityEventPacket (0x22) event ID
	// for happy villager particles (green stars on level-up).
	EntityEventVillagerHappy byte = 14

	// Vanilla villager work schedule and daily restock parameters.
	VillagerWorkStartTicks    int64 = 2000
	VillagerWorkEndTicks      int64 = 9000
	MaxVillagerRestocksPerDay int   = 2
	MinRestockIntervalTicks   int64 = 2400
)

// Vanilla 26.1.2 Villager Profession identifiers (BuiltInRegistries.VILLAGER_PROFESSION 0..14).
const (
	VillagerProfessionNone          = "minecraft:none"
	VillagerProfessionArmorer       = "minecraft:armorer"
	VillagerProfessionButcher       = "minecraft:butcher"
	VillagerProfessionCartographer  = "minecraft:cartographer"
	VillagerProfessionCleric        = "minecraft:cleric"
	VillagerProfessionFarmer        = "minecraft:farmer"
	VillagerProfessionFisherman     = "minecraft:fisherman"
	VillagerProfessionFletcher      = "minecraft:fletcher"
	VillagerProfessionLeatherworker = "minecraft:leatherworker"
	VillagerProfessionLibrarian     = "minecraft:librarian"
	VillagerProfessionMason         = "minecraft:mason"
	VillagerProfessionNitwit        = "minecraft:nitwit"
	VillagerProfessionShepherd      = "minecraft:shepherd"
	VillagerProfessionToolsmith     = "minecraft:toolsmith"
	VillagerProfessionWeaponsmith   = "minecraft:weaponsmith"
)

// Vanilla 26.1.2 Villager Biome Type identifiers (BuiltInRegistries.VILLAGER_TYPE 0..6).
const (
	VillagerTypeDesert  = "minecraft:desert"
	VillagerTypeJungle  = "minecraft:jungle"
	VillagerTypePlains  = "minecraft:plains"
	VillagerTypeSavanna = "minecraft:savanna"
	VillagerTypeSnow    = "minecraft:snow"
	VillagerTypeSwamp   = "minecraft:swamp"
	VillagerTypeTaiga   = "minecraft:taiga"
)

var villagerProfessionsOrdered = [15]string{
	VillagerProfessionNone,          // 0
	VillagerProfessionArmorer,       // 1
	VillagerProfessionButcher,       // 2
	VillagerProfessionCartographer,  // 3
	VillagerProfessionCleric,        // 4
	VillagerProfessionFarmer,        // 5
	VillagerProfessionFisherman,     // 6
	VillagerProfessionFletcher,      // 7
	VillagerProfessionLeatherworker, // 8
	VillagerProfessionLibrarian,     // 9
	VillagerProfessionMason,         // 10
	VillagerProfessionNitwit,        // 11
	VillagerProfessionShepherd,      // 12
	VillagerProfessionToolsmith,     // 13
	VillagerProfessionWeaponsmith,   // 14
}

var tradingVillagerProfessions = [13]string{
	VillagerProfessionArmorer,
	VillagerProfessionButcher,
	VillagerProfessionCartographer,
	VillagerProfessionCleric,
	VillagerProfessionFarmer,
	VillagerProfessionFisherman,
	VillagerProfessionFletcher,
	VillagerProfessionLeatherworker,
	VillagerProfessionLibrarian,
	VillagerProfessionMason,
	VillagerProfessionShepherd,
	VillagerProfessionToolsmith,
	VillagerProfessionWeaponsmith,
}

var villagerTypesOrdered = [7]string{
	VillagerTypeDesert,  // 0
	VillagerTypeJungle,  // 1
	VillagerTypePlains,  // 2
	VillagerTypeSavanna, // 3
	VillagerTypeSnow,    // 4
	VillagerTypeSwamp,   // 5
	VillagerTypeTaiga,   // 6
}

// AllVillagerProfessions returns a copy of all 15 vanilla 26.1.2 villager
// profession identifiers in registry order (0..14).
func AllVillagerProfessions() []string {
	out := make([]string, len(villagerProfessionsOrdered))
	copy(out, villagerProfessionsOrdered[:])
	return out
}

// TradingVillagerProfessions returns a copy of the 13 villager professions that
// have datapack trade tables in vanilla 26.1.2.
func TradingVillagerProfessions() []string {
	out := make([]string, len(tradingVillagerProfessions))
	copy(out, tradingVillagerProfessions[:])
	return out
}

// fastCanonicalVillagerProfession avoids strings.ToLower/TrimSpace allocations
// when profession is already one of the canonical minecraft:* constants.
func fastCanonicalVillagerProfession(profession string) string {
	switch profession {
	case VillagerProfessionNone,
		VillagerProfessionArmorer,
		VillagerProfessionButcher,
		VillagerProfessionCartographer,
		VillagerProfessionCleric,
		VillagerProfessionFarmer,
		VillagerProfessionFisherman,
		VillagerProfessionFletcher,
		VillagerProfessionLeatherworker,
		VillagerProfessionLibrarian,
		VillagerProfessionMason,
		VillagerProfessionNitwit,
		VillagerProfessionShepherd,
		VillagerProfessionToolsmith,
		VillagerProfessionWeaponsmith:
		return profession
	default:
		return canonicalResourceName(profession)
	}
}

// VillagerProfessionID returns the BuiltInRegistries.VILLAGER_PROFESSION ID (0..14)
// for profession, defaulting to 0 (minecraft:none) if unknown.
func VillagerProfessionID(profession string) int32 {
	switch profession {
	case VillagerProfessionNone:
		return 0
	case VillagerProfessionArmorer:
		return 1
	case VillagerProfessionButcher:
		return 2
	case VillagerProfessionCartographer:
		return 3
	case VillagerProfessionCleric:
		return 4
	case VillagerProfessionFarmer:
		return 5
	case VillagerProfessionFisherman:
		return 6
	case VillagerProfessionFletcher:
		return 7
	case VillagerProfessionLeatherworker:
		return 8
	case VillagerProfessionLibrarian:
		return 9
	case VillagerProfessionMason:
		return 10
	case VillagerProfessionNitwit:
		return 11
	case VillagerProfessionShepherd:
		return 12
	case VillagerProfessionToolsmith:
		return 13
	case VillagerProfessionWeaponsmith:
		return 14
	}
	norm := canonicalResourceName(profession)
	for i, p := range villagerProfessionsOrdered {
		if p == norm {
			return int32(i)
		}
	}
	return 0
}

// VillagerProfessionByID returns the canonical profession identifier for a
// registry ID (0..14), or "minecraft:none" if out of range.
func VillagerProfessionByID(id int32) string {
	if id < 0 || int(id) >= len(villagerProfessionsOrdered) {
		return VillagerProfessionNone
	}
	return villagerProfessionsOrdered[id]
}

// CanProfessionTrade reports whether a villager with profession can open a
// merchant trading window (all valid professions except none and nitwit).
func CanProfessionTrade(profession string) bool {
	id := VillagerProfessionID(profession)
	return id > 0 && id != 11 // 11 == VillagerProfessionNitwit
}

// VillagerProfessionTitle returns the human-readable screen title for a
// villager's merchant UI (e.g. "Farmer", "Librarian").
func VillagerProfessionTitle(profession string) string {
	short := strings.TrimPrefix(canonicalResourceName(profession), "minecraft:")
	if short == "" || short == "none" {
		return "Villager"
	}
	return strings.ToUpper(short[:1]) + short[1:]
}

// VillagerTypeID returns the BuiltInRegistries.VILLAGER_TYPE ID (0..6) for
// villagerType, defaulting to 2 (minecraft:plains) if unknown.
func VillagerTypeID(villagerType string) int32 {
	switch villagerType {
	case VillagerTypeDesert:
		return 0
	case VillagerTypeJungle:
		return 1
	case VillagerTypePlains:
		return 2
	case VillagerTypeSavanna:
		return 3
	case VillagerTypeSnow:
		return 4
	case VillagerTypeSwamp:
		return 5
	case VillagerTypeTaiga:
		return 6
	}
	norm := canonicalResourceName(villagerType)
	for i, t := range villagerTypesOrdered {
		if t == norm {
			return int32(i)
		}
	}
	return 2 // minecraft:plains
}

// VillagerTypeByID returns the canonical villager biome type identifier for a
// registry ID (0..6), or "minecraft:plains" if out of range.
func VillagerTypeByID(id int32) string {
	if id < 0 || int(id) >= len(villagerTypesOrdered) {
		return VillagerTypePlains
	}
	return villagerTypesOrdered[id]
}

// ResolveVillagerEntityTypeID returns the protocol 775 entity_type registry ID
// for "minecraft:villager" (139).
func ResolveVillagerEntityTypeID() int32 {
	if idx := registry.EntityTypeIndex(MobTypeVillager); idx >= 0 {
		return int32(idx)
	}
	return EntityTypeVillagerID
}

// EncodeVillagerEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// carrying the villager's VillagerData (biome type, profession, badge level).
func EncodeVillagerEntityDataPacket(entityID, villagerTypeID, professionID, level int32) []byte {
	if level < MinVillagerLevel {
		level = MinVillagerLevel
	}
	if level > MaxVillagerLevel {
		level = MaxVillagerLevel
	}
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataVillagerDataID)
	w.VarInt(EntityDataSerializerVillagerData)
	w.VarInt(villagerTypeID)
	w.VarInt(professionID)
	w.VarInt(level)
	w.Byte(0xFF) // SynchedEntityData pack end marker
	return w.Bytes()
}

// DecodeVillagerEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeVillagerEntityDataPacket.
func DecodeVillagerEntityDataPacket(r *protocol.Reader) (entityID, villagerTypeID, professionID, level int32, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	dataID, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if dataID != EntityDataVillagerDataID {
		return 0, 0, 0, 0, errors.New("unexpected entity data accessor ID")
	}
	serID, err := r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if serID != EntityDataSerializerVillagerData {
		return 0, 0, 0, 0, errors.New("unexpected entity data serializer ID")
	}
	villagerTypeID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	professionID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	level, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	endByte, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if endByte != 0xFF {
		return 0, 0, 0, 0, errors.New("missing 0xFF terminator in entity data packet")
	}
	return entityID, villagerTypeID, professionID, level, nil
}

// VillagerState holds the authoritative server-side profession, badge level,
// experience, trade offers, and daily restock state for a villager entity.
type VillagerState struct {
	EntityID                        int32
	VillagerType                    string
	Profession                      string
	Level                           int
	XP                              int32
	Offers                          []MerchantOffer
	LastRestockGameTime             int64
	LastRestockDay                  int64
	RestocksToday                   int
	UpdateMerchantTimer             int
	IncreaseProfessionLevelOnUpdate bool
}

// Clone returns a deep copy of VillagerState (including its Offers slice).
func (v VillagerState) Clone() VillagerState {
	cp := v
	if len(v.Offers) > 0 {
		cp.Offers = make([]MerchantOffer, len(v.Offers))
		copy(cp.Offers, v.Offers)
	}
	return cp
}

type serverVillagerTracker struct {
	mu        sync.Mutex
	villagers map[int32]*VillagerState
	rng       *rand.Rand
}

var serverVillagers sync.Map // map[*Server]*serverVillagerTracker

func (s *Server) villagerTracker() *serverVillagerTracker {
	if v, ok := serverVillagers.Load(s); ok {
		return v.(*serverVillagerTracker)
	}
	actual, _ := serverVillagers.LoadOrStore(s, &serverVillagerTracker{
		villagers: make(map[int32]*VillagerState),
		rng:       rand.New(rand.NewSource(time.Now().UnixNano())),
	})
	return actual.(*serverVillagerTracker)
}

func (s *Server) ensureVillagerState(entityID int32) *VillagerState {
	if s == nil || s.entities == nil {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || (ent.TypeName != MobTypeVillager && canonicalResourceName(ent.TypeName) != MobTypeWanderingTrader) {
		return nil
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	defer vtr.mu.Unlock()
	if vs, ok := vtr.villagers[entityID]; ok && vs != nil {
		return vs
	}
	if canonicalResourceName(ent.TypeName) == MobTypeWanderingTrader {
		offers := RollWanderingTraderOffers(vtr.rng)
		vs := &VillagerState{
			EntityID:       entityID,
			VillagerType:   VillagerTypePlains,
			Profession:     VillagerProfessionFarmer,
			Level:          MinVillagerLevel,
			XP:             0,
			Offers:         offers,
			LastRestockDay: -1,
		}
		vtr.villagers[entityID] = vs
		return vs
	}
	// Default a newly discovered villager entity to a Novice profession with
	// rolled offers from the 26.1.2 datapack.
	prof := tradingVillagerProfessions[int(entityID)%len(tradingVillagerProfessions)]
	offers := DefaultTradeBook().RollOffers(prof, MinVillagerLevel, vtr.rng)
	vs := &VillagerState{
		EntityID:       entityID,
		VillagerType:   VillagerTypePlains,
		Profession:     prof,
		Level:          MinVillagerLevel,
		XP:             0,
		Offers:         offers,
		LastRestockDay: -1,
	}
	vtr.villagers[entityID] = vs
	return vs
}

// SpawnVillager spawns a villager entity at (x, y, z) with the given profession
// and badge level (1..5), rolling trade offers from the 26.1.2 datapack for
// each level up to level, and broadcasts its spawn and VillagerData metadata.
func (s *Server) SpawnVillager(x, y, z float64, profession string, level int) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity list")
	}
	if level < MinVillagerLevel {
		level = MinVillagerLevel
	}
	if level > MaxVillagerLevel {
		level = MaxVillagerLevel
	}
	profNorm := canonicalResourceName(profession)
	if VillagerProfessionID(profNorm) == 0 && profNorm != VillagerProfessionNone {
		profNorm = VillagerProfessionFarmer
	}

	typeID := ResolveVillagerEntityTypeID()
	entityID := s.entities.Add(&world.Entity{
		TypeID:   int(typeID),
		TypeName: MobTypeVillager,
		X:        x,
		Y:        y,
		Z:        z,
		OnGround: true,
	})

	vtr := s.villagerTracker()
	vtr.mu.Lock()
	var offers []MerchantOffer
	if CanProfessionTrade(profNorm) {
		book := DefaultTradeBook()
		for lvl := MinVillagerLevel; lvl <= level; lvl++ {
			offers = append(offers, book.RollOffers(profNorm, lvl, vtr.rng)...)
		}
	}
	var initialXP int32
	if level > MinVillagerLevel {
		initialXP = VillagerLevelXPThresholds[level-1]
	}
	vs := &VillagerState{
		EntityID:       entityID,
		VillagerType:   VillagerTypePlains,
		Profession:     profNorm,
		Level:          level,
		XP:             initialXP,
		Offers:         offers,
		LastRestockDay: -1,
	}
	vtr.villagers[entityID] = vs
	vtr.mu.Unlock()

	if ent := s.entities.Get(entityID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastChunk(cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vs.VillagerType), VillagerProfessionID(vs.Profession), int32(vs.Level)))
	}
	return entityID, nil
}

// VillagerState returns a snapshot of the villager's state for entityID.
func (s *Server) VillagerState(entityID int32) (VillagerState, bool) {
	if s == nil || s.entities == nil {
		return VillagerState{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || (ent.TypeName != MobTypeVillager && canonicalResourceName(ent.TypeName) != MobTypeWanderingTrader) {
		return VillagerState{}, false
	}
	vs := s.ensureVillagerState(entityID)
	if vs == nil {
		return VillagerState{}, false
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	cp := vs.Clone()
	vtr.mu.Unlock()
	return cp, true
}

// SetVillagerState replaces the authoritative VillagerState for entityID and
// broadcasts updated VillagerData metadata to nearby players.
func (s *Server) SetVillagerState(entityID int32, state VillagerState) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != MobTypeVillager {
		return false
	}
	cp := state.Clone()
	cp.EntityID = entityID
	if cp.Level < MinVillagerLevel {
		cp.Level = MinVillagerLevel
	}
	if cp.Level > MaxVillagerLevel {
		cp.Level = MaxVillagerLevel
	}
	if cp.VillagerType == "" {
		cp.VillagerType = VillagerTypePlains
	}
	cp.VillagerType = canonicalResourceName(cp.VillagerType)
	cp.Profession = canonicalResourceName(cp.Profession)

	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vtr.villagers[entityID] = &cp
	vtr.mu.Unlock()

	chunkPos := ent.ChunkPos()
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, PlaySetEntityDataCB,
		EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(cp.VillagerType), VillagerProfessionID(cp.Profession), int32(cp.Level)))
	return true
}

// SetVillagerProfession updates a villager's profession and badge level (1..5),
// re-rolling trade offers from the 26.1.2 datapack and broadcasting updated
// VillagerData metadata.
func (s *Server) SetVillagerProfession(entityID int32, profession string, level int) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != MobTypeVillager {
		return false
	}
	if level < MinVillagerLevel {
		level = MinVillagerLevel
	}
	if level > MaxVillagerLevel {
		level = MaxVillagerLevel
	}
	profNorm := canonicalResourceName(profession)

	vtr := s.villagerTracker()
	vtr.mu.Lock()
	var offers []MerchantOffer
	if CanProfessionTrade(profNorm) {
		book := DefaultTradeBook()
		for lvl := MinVillagerLevel; lvl <= level; lvl++ {
			offers = append(offers, book.RollOffers(profNorm, lvl, vtr.rng)...)
		}
	}
	var xp int32
	if level > MinVillagerLevel {
		xp = VillagerLevelXPThresholds[level-1]
	}
	vs, ok := vtr.villagers[entityID]
	if !ok || vs == nil {
		vs = &VillagerState{
			EntityID:       entityID,
			VillagerType:   VillagerTypePlains,
			LastRestockDay: -1,
		}
		vtr.villagers[entityID] = vs
	}
	vs.Profession = profNorm
	vs.Level = level
	vs.XP = xp
	vs.Offers = offers
	vType := vs.VillagerType
	vtr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vType), VillagerProfessionID(profNorm), int32(level)))
	return true
}

// VillagerEntityDataPacket returns the encoded ClientboundSetEntityDataPacket (0x63)
// for a villager entity's current VillagerData.
func (s *Server) VillagerEntityDataPacket(entityID int32) []byte {
	vs, ok := s.VillagerState(entityID)
	if !ok {
		return EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(VillagerTypePlains), VillagerProfessionID(VillagerProfessionFarmer), MinVillagerLevel)
	}
	return EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vs.VillagerType), VillagerProfessionID(vs.Profession), int32(vs.Level))
}

// AddVillagerXP adds xp to the villager with entityID, advancing its badge
// level (1..5) and unlocking new trade tiers from the 26.1.2 datapack when
// XP thresholds are crossed.
func (s *Server) AddVillagerXP(entityID int32, xp int32) (newLevel int, leveledUp bool) {
	if s == nil || xp <= 0 {
		return 0, false
	}
	vs := s.ensureVillagerState(entityID)
	if vs == nil {
		return 0, false
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vs.XP += xp
	for CanVillagerLevelUp(vs.Level, vs.XP) {
		vs.Level++
		leveledUp = true
		vs.Offers = append(vs.Offers, DefaultTradeBook().RollOffers(vs.Profession, vs.Level, vtr.rng)...)
	}
	newLevel = vs.Level
	vType := vs.VillagerType
	vProf := vs.Profession
	vXP := vs.XP
	offers := make([]MerchantOffer, len(vs.Offers))
	copy(offers, vs.Offers)
	vtr.mu.Unlock()

	if leveledUp {
		s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectRegeneration, VillagerLevelUpRegenTicks, 0), 1.0)
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vType), VillagerProfessionID(vProf), int32(newLevel)))
			s.BroadcastChunk(cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventVillagerHappy))
		}
	}
	s.syncMerchantOffersToViewers(entityID, offers, int32(newLevel), vXP)
	return newLevel, leveledUp
}

// RestockVillager resets Uses to 0 on all offers of the villager with entityID
// (updating demand using vanilla's restock formula), records the restock time,
// and pushes updated ClientboundMerchantOffersPacket to any open trading UI.
func (s *Server) RestockVillager(entityID int32) bool {
	if s == nil {
		return false
	}
	vs := s.ensureVillagerState(entityID)
	if vs == nil {
		return false
	}
	gameTime, dayTime := s.WorldTime()
	curDay := dayTime / TicksPerDay

	vtr := s.villagerTracker()
	vtr.mu.Lock()
	restockedAny := false
	for i := range vs.Offers {
		vs.Offers[i].UpdateDemand()
		if vs.Offers[i].Uses > 0 {
			vs.Offers[i].ResetUses()
			restockedAny = true
		}
	}
	if vs.LastRestockDay != curDay {
		vs.LastRestockDay = curDay
		vs.RestocksToday = 0
	}
	if restockedAny {
		vs.RestocksToday++
		vs.LastRestockGameTime = gameTime
	}
	offers := make([]MerchantOffer, len(vs.Offers))
	copy(offers, vs.Offers)
	vLevel := int32(vs.Level)
	vXP := vs.XP
	vProf := vs.Profession
	vtr.mu.Unlock()

	if restockedAny {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(VillagerProfessionWorkSound(vProf), SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
		s.syncMerchantOffersToViewers(entityID, offers, vLevel, vXP)
	}
	return restockedAny
}

func (s *Server) syncMerchantOffersToViewers(entityID int32, offers []MerchantOffer, level, xp int32) {
	if s == nil {
		return
	}
	s.playersMu.RLock()
	if len(s.players) == 0 {
		s.playersMu.RUnlock()
		return
	}
	var sessions []*PlayerSession
	for _, sess := range s.players {
		if sess != nil {
			open := sess.OpenContainer()
			if open != nil && open.MenuType == MenuTypeMerchant && int32(open.BlockX) == entityID {
				sessions = append(sessions, sess)
			}
		}
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open == nil || open.MenuType != MenuTypeMerchant || int32(open.BlockX) != entityID {
			continue
		}
		s.UpdateVillagerSpecialPricesForPlayer(sess, entityID)
		effOffers := s.EffectiveOffersForPlayer(sess, entityID, offers)
		if sess.send != nil {
			_ = sess.send(PlayMerchantOffersCB, EncodeMerchantOffersPacket(open.ContainerID, effOffers, level, xp, true, true))
		}
	}
}

func (s *Server) stepVillagerPendingLevelUp(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vs := vtr.villagers[entityID]
	if vs == nil || vs.UpdateMerchantTimer <= 0 {
		vtr.mu.Unlock()
		return
	}
	vtr.mu.Unlock()

	if s.IsVillagerTrading(entityID) {
		return
	}

	vtr.mu.Lock()
	vs = vtr.villagers[entityID]
	if vs == nil || vs.UpdateMerchantTimer <= 0 {
		vtr.mu.Unlock()
		return
	}
	vs.UpdateMerchantTimer--
	if vs.UpdateMerchantTimer > 0 {
		vtr.mu.Unlock()
		return
	}
	leveledUp := false
	if vs.IncreaseProfessionLevelOnUpdate {
		vs.IncreaseProfessionLevelOnUpdate = false
		for CanVillagerLevelUp(vs.Level, vs.XP) {
			vs.Level++
			leveledUp = true
			vs.Offers = append(vs.Offers, DefaultTradeBook().RollOffers(vs.Profession, vs.Level, vtr.rng)...)
		}
	}
	newLevel := vs.Level
	vType := vs.VillagerType
	vProf := vs.Profession
	vXP := vs.XP
	var offers []MerchantOffer
	if leveledUp {
		offers = make([]MerchantOffer, len(vs.Offers))
		copy(offers, vs.Offers)
	}
	vtr.mu.Unlock()

	if leveledUp {
		s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectRegeneration, VillagerLevelUpRegenTicks, 0), 1.0)
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vType), VillagerProfessionID(vProf), int32(newLevel)))
			s.BroadcastChunk(cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventVillagerHappy))
		}
		s.syncMerchantOffersToViewers(entityID, offers, int32(newLevel), vXP)
	}
}

const (
	villagerPOIProfMask uint8 = 0x0F // 1..14 = VillagerProfessionID for workstation blocks
	villagerPOIBell     uint8 = 0x10 // minecraft:bell
	villagerPOIBed      uint8 = 0x20 // *_bed
	villagerPOIFarmland uint8 = 0x40 // minecraft:farmland
	villagerPOIScanMask uint8 = villagerPOIProfMask | villagerPOIBell | villagerPOIBed
)

var (
	villagerPOITableOnce sync.Once
	villagerPOIByState   [65536]uint8
)

func initVillagerPOITable() {
	for st := 1; st < len(villagerPOIByState); st++ {
		name := world.BlockName(uint16(st))
		if name == "" {
			continue
		}
		var flags uint8
		if prof, ok := workstationBlockToProfession[name]; ok {
			flags |= uint8(VillagerProfessionID(prof)) & villagerPOIProfMask
		} else if name == "minecraft:bell" {
			flags |= villagerPOIBell
		} else if name == "minecraft:farmland" {
			flags |= villagerPOIFarmland
		}
		if IsBedBlock(uint16(st)) {
			flags |= villagerPOIBed
		}
		villagerPOIByState[st] = flags
	}
}

func villagerPOIFlags(state uint16) uint8 {
	villagerPOITableOnce.Do(initVillagerPOITable)
	return villagerPOIByState[state]
}

func isVillagerPOIScanState(state uint16) bool {
	return (villagerPOIByState[state] & villagerPOIScanMask) != 0
}

type villagerPOIChunkKey struct {
	dim string
	cx  int32
	cz  int32
}

type villagerPOIBlock struct {
	x, y, z int
	flags   uint8
}

type villagerTickScratch struct {
	ids                  []int32
	allEnts              []world.Entity
	entIdxByID           map[int32]int
	golemIndices         []int
	itemIndices          []int
	adultVillagerIndices []int
	toRestock            []int32
	removed              []int32
	poiArena             []villagerPOIBlock
	poiChunks            map[villagerPOIChunkKey][]villagerPOIBlock
}

var villagerTickScratchPool = sync.Pool{
	New: func() any {
		return &villagerTickScratch{
			entIdxByID: make(map[int32]int, 64),
			poiChunks:  make(map[villagerPOIChunkKey][]villagerPOIBlock, 16),
		}
	},
}

func acquireVillagerTickScratch() *villagerTickScratch {
	sc := villagerTickScratchPool.Get().(*villagerTickScratch)
	sc.ids = sc.ids[:0]
	sc.allEnts = sc.allEnts[:0]
	sc.golemIndices = sc.golemIndices[:0]
	sc.itemIndices = sc.itemIndices[:0]
	sc.adultVillagerIndices = sc.adultVillagerIndices[:0]
	sc.toRestock = sc.toRestock[:0]
	sc.removed = sc.removed[:0]
	sc.poiArena = sc.poiArena[:0]
	clear(sc.entIdxByID)
	clear(sc.poiChunks)
	return sc
}

func releaseVillagerTickScratch(sc *villagerTickScratch) {
	if sc == nil {
		return
	}
	clear(sc.allEnts)
	sc.allEnts = sc.allEnts[:0]
	sc.poiArena = sc.poiArena[:0]
	clear(sc.entIdxByID)
	clear(sc.poiChunks)
	villagerTickScratchPool.Put(sc)
}

func (s *Server) villagerChunksForDimension(dim string) *world.Cache {
	if s == nil {
		return nil
	}
	if (dim == "" || dim == world.DimensionOverworld) && s.chunks != nil {
		return s.chunks
	}
	norm := world.NormalizeDimension(dim)
	if norm == world.DimensionOverworld && s.chunks != nil {
		return s.chunks
	}
	return s.DimensionChunks(norm)
}

// collectLoadedPOIChunks ensures every chunk in the horizontal radius around
// (bx0, bz0) is loaded and populated into sc.poiChunks. Returns false if any
// chunk in that range is not yet loaded so callers can fall back to the exact
// block-loading scan.
func collectLoadedPOIChunks(cache *world.Cache, dim string, bx0, bz0, rad int, sc *villagerTickScratch) (minCX, maxCX, minCZ, maxCZ int32, allLoaded bool) {
	villagerPOITableOnce.Do(initVillagerPOITable)
	minCX = int32((bx0 - rad) >> 4)
	maxCX = int32((bx0 + rad) >> 4)
	minCZ = int32((bz0 - rad) >> 4)
	maxCZ = int32((bz0 + rad) >> 4)
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			key := villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}
			if _, ok := sc.poiChunks[key]; ok {
				continue
			}
			if !cache.IsChunkLoaded(cx, cz) {
				return 0, 0, 0, 0, false
			}
			matches := cache.LoadedChunkMatchingBlocks(cx, cz, isVillagerPOIScanState)
			var entries []villagerPOIBlock
			if len(matches) > 0 {
				start := len(sc.poiArena)
				for _, m := range matches {
					sc.poiArena = append(sc.poiArena, villagerPOIBlock{
						x:     m[0],
						y:     m[1],
						z:     m[2],
						flags: villagerPOIByState[uint16(m[3])],
					})
				}
				entries = sc.poiArena[start:len(sc.poiArena)]
			}
			sc.poiChunks[key] = entries
		}
	}
	return minCX, maxCX, minCZ, maxCZ, true
}

func poiLexBetter(distSq, bestDistSq float64, dy, dx, dz, bestDy, bestDx, bestDz int, found bool) bool {
	if !found || distSq < bestDistSq {
		return true
	}
	if distSq > bestDistSq {
		return false
	}
	if dy != bestDy {
		return dy < bestDy
	}
	if dx != bestDx {
		return dx < bestDx
	}
	return dz < bestDz
}

func (s *Server) validateVillagerWorkstationFast(entityID int32, sm *serverVillagerSocialManager) bool {
	sm.mu.Lock()
	site, ok := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return true
	}
	st := cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)
	profID := villagerPOIFlags(st) & villagerPOIProfMask
	if profID != 0 && VillagerProfessionByID(int32(profID)) == site.Profession {
		return true
	}
	s.ReleaseVillagerWorkstation(entityID)
	return false
}

func (s *Server) validateVillagerMeetingPointFast(entityID int32, sm *serverVillagerSocialManager) bool {
	sm.mu.Lock()
	site, ok := sm.meetingByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return true
	}
	if (villagerPOIFlags(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)) & villagerPOIBell) != 0 {
		return true
	}
	s.ReleaseVillagerMeetingPoint(entityID)
	return false
}

func (s *Server) validateVillagerBedFast(entityID int32, sm *serverVillagerSocialManager) (VillagerPOISite, bool) {
	sm.mu.Lock()
	site, ok := sm.bedByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return VillagerPOISite{}, false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return site, true
	}
	if (villagerPOIFlags(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)) & villagerPOIBed) != 0 {
		return site, true
	}
	s.ReleaseVillagerBed(entityID)
	return VillagerPOISite{}, false
}

func (s *Server) tryAcquireVillagerWorkstationFast(ent *world.Entity, curProf string, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	sm.mu.Lock()
	site, hasSite := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if hasSite {
		if s.validateVillagerWorkstationFast(entityID, sm) {
			return site, true
		}
	}
	if curProf == VillagerProfessionNitwit {
		return VillagerPOISite{}, false
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerWorkstationScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerWorkstation(entityID)
	}

	wantProfID := uint8(0)
	if curProf != VillagerProfessionNone {
		wantProfID = uint8(VillagerProfessionID(curProf))
		if wantProfID == 0 {
			return VillagerPOISite{}, false
		}
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				profID := e.flags & villagerPOIProfMask
				if profID == 0 {
					continue
				}
				if wantProfID != 0 && profID != wantProfID {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerWorkstationScanVertical || dy > VillagerWorkstationScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerWorkstationScanRadius || dx > VillagerWorkstationScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerWorkstationScanRadius || dz > VillagerWorkstationScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				if owner, claimed := s.WorkstationOwnerAt(dim, e.x, e.y, e.z); claimed && owner != entityID {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if _, ok := s.ClaimVillagerWorkstation(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z); !ok {
		return VillagerPOISite{}, false
	}
	return s.VillagerJobSite(entityID)
}

func (s *Server) tryAcquireVillagerMeetingPointFast(ent *world.Entity, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	sm.mu.Lock()
	site, hasSite := sm.meetingByEntity[entityID]
	sm.mu.Unlock()
	if hasSite {
		if s.validateVillagerMeetingPointFast(entityID, sm) {
			return site, true
		}
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerWorkstationScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerMeetingPoint(entityID)
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				if (e.flags & villagerPOIBell) == 0 {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerWorkstationScanVertical || dy > VillagerWorkstationScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerWorkstationScanRadius || dx > VillagerWorkstationScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerWorkstationScanRadius || dz > VillagerWorkstationScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if !s.ClaimVillagerMeetingPoint(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z) {
		return VillagerPOISite{}, false
	}
	return s.VillagerMeetingPoint(entityID)
}

func (s *Server) tryAcquireVillagerBedFast(ent *world.Entity, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	if site, ok := s.validateVillagerBedFast(entityID, sm); ok {
		return site, true
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerBedScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerBed(entityID)
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				if (e.flags & villagerPOIBed) == 0 {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerBedScanVertical || dy > VillagerBedScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerBedScanRadius || dx > VillagerBedScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerBedScanRadius || dz > VillagerBedScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				if owner, claimed := s.BedOwnerAt(dim, e.x, e.y, e.z); claimed && owner != entityID {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if !s.ClaimVillagerBed(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z) {
		return VillagerPOISite{}, false
	}
	return s.VillagerBedSite(entityID)
}

func (s *Server) stepVillagerItemPickupAndFarmingFast(ent *world.Entity, prof string, isBaby, isSleeping bool, tod int64, vtr *serverVillagerTracker, sm *serverVillagerSocialManager, sc *villagerTickScratch) {
	if isSleeping {
		return
	}
	entityID := ent.ID
	dim := ent.EffectiveDimension()

	// 1. `Mob.aiStep` item pickup (`getPickUpBoundingBox` = `inflate(1.0, 0.0, 1.0)`).
	for _, idx := range sc.itemIndices {
		itemEnt := &sc.allEnts[idx]
		if itemEnt.Item.IsEmpty() || itemEnt.EffectiveDimension() != dim {
			continue
		}
		if math.Abs(itemEnt.X-ent.X) > 1.35 || math.Abs(itemEnt.Z-ent.Z) > 1.35 || itemEnt.Y < ent.Y-0.5 || itemEnt.Y > ent.Y+2.2 {
			continue
		}
		if !WantsVillagerToPickUp2612(prof, itemEnt.Item.ResolvedID()) {
			continue
		}
		added, rem := s.AddItemToVillagerInventory(entityID, itemEnt.Item)
		if added <= 0 {
			continue
		}
		cp := itemEnt.ChunkPos()
		if rem.IsEmpty() {
			itemEnt.Item = world.ItemStack{}
			s.entities.Remove(itemEnt.ID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{itemEnt.ID}))
		} else {
			itemEnt.Item = rem
			s.entities.Update(itemEnt.ID, func(e *world.Entity) {
				e.Item = rem
			})
		}
	}

	// 2. Farmer autonomous `HarvestFarmland`, `UseBonemeal`, and `WorkAtComposter` during WORK (`2000..8999`).
	if isBaby || prof != VillagerProfessionFarmer || tod < VillagerWorkStartTick || tod >= VillagerWorkEndTick {
		return
	}
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return
	}
	vtr.mu.Lock()
	rng := vtr.rng
	vtr.mu.Unlock()

	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	inv := s.VillagerInventory(entityID)
	seedSlot := -1
	boneMealSlot := -1
	for i := 0; i < VillagerInventorySlots; i++ {
		if inv[i].IsEmpty() {
			continue
		}
		id := inv[i].ResolvedID()
		if seedSlot < 0 && IsVillagerPlantableSeed2612(id) {
			seedSlot = i
		}
		if boneMealSlot < 0 && id == "minecraft:bone_meal" {
			boneMealSlot = i
		}
	}

	villagerPOITableOnce.Do(initVillagerPOITable)
	actedOnCrop := false
	for dy := -1; dy <= 1 && !actedOnCrop; dy++ {
		cy := by0 + dy
		if cy <= world.MinY+1 || cy >= world.MinY+world.WorldHeight {
			continue
		}
		for dx := -2; dx <= 2 && !actedOnCrop; dx++ {
			for dz := -2; dz <= 2 && !actedOnCrop; dz++ {
				cx := bx0 + dx
				cz := bz0 + dz
				if (villagerPOIByState[cache.GetBlock(cx, cy-1, cz)] & villagerPOIFarmland) == 0 {
					continue
				}
				curSt := cache.GetBlock(cx, cy, cz)
				if world.IsMatureFarmerCropState(curSt) || (curSt == world.StateAir && seedSlot >= 0) {
					var seedStack world.ItemStack
					if seedSlot >= 0 {
						seedStack = inv[seedSlot]
					}
					drops, nextSeed, changed, _ := s.FarmerVillagerHarvestOrPlantAt(dim, cx, cy, cz, seedStack, rng)
					if changed {
						if seedSlot >= 0 {
							s.SetVillagerInventorySlot(entityID, seedSlot, nextSeed)
						}
						for _, dr := range drops {
							if dr.IsEmpty() {
								continue
							}
							_, leftover := s.AddItemToVillagerInventory(entityID, dr)
							if !leftover.IsEmpty() && s.DoTileDrops() {
								s.SpawnItemEntityInDimension(dim, float64(cx)+0.5, float64(cy)+0.25, float64(cz)+0.5, leftover)
							}
						}
						actedOnCrop = true
					}
				} else if boneMealSlot >= 0 && curSt != world.StateAir && !world.IsMatureFarmerCropState(curSt) {
					if consumed, _ := s.FarmerVillagerApplyBoneMealAt(dim, cx, cy, cz, rng); consumed {
						bm := inv[boneMealSlot]
						if bm.Count > 1 {
							bm.Count--
							s.SetVillagerInventorySlot(entityID, boneMealSlot, bm)
						} else {
							s.SetVillagerInventorySlot(entityID, boneMealSlot, world.ItemStack{})
						}
						actedOnCrop = true
					}
				}
			}
		}
	}

	// `WorkAtComposter.makeBread`: when standing near claimed composter, craft `3x wheat -> 1x bread` (up to 36 bread).
	sm.mu.Lock()
	jobSite, hasJob := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if hasJob && jobSite.Dimension == dim {
		jdx := float64(jobSite.Pos.X) + 0.5 - ent.X
		jdy := float64(jobSite.Pos.Y) + 0.5 - ent.Y
		jdz := float64(jobSite.Pos.Z) + 0.5 - ent.Z
		if jdx*jdx+jdy*jdy+jdz*jdz <= 6.25 {
			s.farmerCraftBreadAtComposter(entityID)
		}
	}
}

// TickVillagers checks villager workstation POI validation/acquisition, per-villager
// 24000-tick gossip decay, delayed level-up timer, autonomous farmer tasks,
// work-hour restocking (2000..8999 time of day, up to 2 restocks per day with
// catchUpDemand on new day), zombie villager conversions, and cleans up state
// for removed villager entities.
func (s *Server) TickVillagers() {
	if s == nil || s.entities == nil {
		return
	}
	if _, hasSocial := serverVillagerSocial.Load(s); hasSocial {
		s.TickZombieVillagers(nil)
	}

	vRaw, hasVillagers := serverVillagers.Load(s)
	if !hasVillagers {
		return
	}
	vtr := vRaw.(*serverVillagerTracker)
	vtr.mu.Lock()
	if len(vtr.villagers) == 0 {
		vtr.mu.Unlock()
		return
	}
	sc := acquireVillagerTickScratch()
	defer releaseVillagerTickScratch(sc)

	for entityID := range vtr.villagers {
		sc.ids = append(sc.ids, entityID)
	}
	vtr.mu.Unlock()

	slices.Sort(sc.ids)

	gameTime, dayTime := s.WorldTime()
	tod := s.TimeOfDay()
	curDay := dayTime / TicksPerDay
	inWorkHours := tod >= VillagerWorkStartTicks && tod < VillagerWorkEndTicks
	mobGriefingChecked := false
	mobGriefing := false

	// Snapshot all entities once per tick (eliminates 2*N full-world AppendAll copies
	// and per-villager EntityManager.Get heap allocations).
	sc.allEnts = s.entities.AppendAll(sc.allEnts[:0])
	for i := range sc.allEnts {
		e := &sc.allEnts[i]
		sc.entIdxByID[e.ID] = i
		if e.IsItem() && !e.Item.IsEmpty() {
			sc.itemIndices = append(sc.itemIndices, i)
		} else if e.TypeName == MobTypeIronGolem || (e.TypeName != MobTypeVillager && canonicalResourceName(e.TypeName) == MobTypeIronGolem) {
			sc.golemIndices = append(sc.golemIndices, i)
		} else if e.TypeName == MobTypeVillager && !s.IsMobBaby(e.ID) {
			sc.adultVillagerIndices = append(sc.adultVillagerIndices, i)
		}
	}
	hasItems := len(sc.itemIndices) > 0

	vp := s.villagerPolish()
	sm := s.villagerSocial()

	for _, entityID := range sc.ids {
		entIdx, exists := sc.entIdxByID[entityID]
		if !exists {
			sc.removed = append(sc.removed, entityID)
			continue
		}
		ent := &sc.allEnts[entIdx]
		if ent.TypeName != MobTypeVillager {
			if canonicalResourceName(ent.TypeName) == MobTypeWanderingTrader {
				continue
			}
			sc.removed = append(sc.removed, entityID)
			continue
		}

		// 1. Pending delayed level-up check & initial profession read without cloning Offers.
		vtr.mu.Lock()
		vs := vtr.villagers[entityID]
		if vs == nil {
			vtr.mu.Unlock()
			continue
		}
		hasPendingLevelUp := vs.UpdateMerchantTimer > 0
		prof := fastCanonicalVillagerProfession(vs.Profession)
		vtr.mu.Unlock()

		if hasPendingLevelUp {
			s.stepVillagerPendingLevelUp(entityID)
			vtr.mu.Lock()
			if vs = vtr.villagers[entityID]; vs != nil {
				prof = fastCanonicalVillagerProfession(vs.Profession)
			}
			vtr.mu.Unlock()
		}

		dim := ent.EffectiveDimension()
		isBaby := s.IsMobBaby(entityID)

		// 2. `GolemSensor`: scan only Iron Golems found in this tick's entity snapshot.
		sawGolem := false
		for _, gi := range sc.golemIndices {
			ge := &sc.allEnts[gi]
			if ge.EffectiveDimension() == dim {
				if math.Abs(ge.X-ent.X) <= VillagerGolemSensorBoxHalfSize+1.0 &&
					math.Abs(ge.Y-ent.Y) <= VillagerGolemSensorBoxHalfSize+2.7 &&
					math.Abs(ge.Z-ent.Z) <= VillagerGolemSensorBoxHalfSize+1.0 {
					sawGolem = true
					break
				}
			}
		}

		// 3. Combined polish + gossip-decay + bell-scan state update under a single vp.mu lock.
		sm.mu.Lock()
		_, hadBell := sm.meetingByEntity[entityID]
		sm.mu.Unlock()

		needDecayGossip := false
		shouldScanBell := false

		vp.mu.Lock()
		ve := vp.ensureVillagerLocked(entityID)
		if !ve.HasLastGossipDecay {
			ve.HasLastGossipDecay = true
			ve.LastGossipDecayTick = gameTime
		} else if gameTime >= ve.LastGossipDecayTick+VillagerGossipDecayIntervalTicks {
			ve.LastGossipDecayTick = gameTime
			needDecayGossip = true
		}
		if sawGolem {
			s.markVillagerDetectedGolemLocked(vp, entityID, gameTime)
		}
		if ve.BreedCooldown > 0 {
			ve.BreedCooldown--
		}
		if ve.GiftCooldown > 0 {
			ve.GiftCooldown--
		}
		if ve.PanicTicks > 0 {
			ve.PanicTicks--
		}
		wasSleeping := ve.Sleeping
		inWakeCooldown := ve.HasLastWoken && gameTime >= ve.LastWokenTick && gameTime-ve.LastWokenTick < VillagerWakeReSleepCooldownTicks
		if !isBaby && tod >= 10 && tod < VillagerRestStartTick && !hadBell {
			if !ve.HasBellScanTick || gameTime < ve.LastBellScanTick || gameTime-ve.LastBellScanTick >= 20 || (tod >= VillagerMeetStartTick && tod < VillagerMeetEndTick) {
				ve.HasBellScanTick = true
				ve.LastBellScanTick = gameTime
				shouldScanBell = true
			}
		}
		vp.mu.Unlock()

		if needDecayGossip {
			s.DecayVillagerGossips(entityID)
		}

		// 4. `MEETING_POINT` (`minecraft:bell`) validation / acquisition.
		hasBell := hadBell
		if !isBaby && tod >= 10 && tod < VillagerRestStartTick {
			if hadBell {
				hasBell = s.validateVillagerMeetingPointFast(entityID, sm)
			} else if shouldScanBell {
				_, hasBell = s.tryAcquireVillagerMeetingPointFast(ent, sm, sc)
			}
		}

		// 5. Daily schedule activity (`VillagerScheduleActivity`).
		act := VillagerScheduleActivity(prof, isBaby, tod)
		if act == VillagerActivityMeet && !hasBell {
			act = VillagerActivityIdle
		}

		isSleeping := wasSleeping
		triedWorkstationScan := false

		switch act {
		case VillagerActivityWork:
			if wasSleeping {
				s.WakeSleepingVillager(entityID)
				isSleeping = false
			}
			if !isBaby && prof != VillagerProfessionNitwit {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				triedWorkstationScan = true
			}
		case VillagerActivityIdle, VillagerActivityPlay, VillagerActivityMeet:
			if wasSleeping {
				s.WakeSleepingVillager(entityID)
				isSleeping = false
			}
			if !isBaby && prof == VillagerProfessionNone && tod >= VillagerWorkStartTick && tod < VillagerRestStartTick {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				triedWorkstationScan = true
			}
			if !isBaby {
				inMeetWindow := act == VillagerActivityMeet || (tod >= VillagerMeetStartTick && tod < VillagerMeetEndTick)
				for _, oi := range sc.adultVillagerIndices {
					other := &sc.allEnts[oi]
					if other.ID <= entityID || other.EffectiveDimension() != dim {
						continue
					}
					dx := other.X - ent.X
					dy := other.Y - ent.Y
					dz := other.Z - ent.Z
					if dx*dx+dy*dy+dz*dz > 16.0 {
						continue
					}
					s.stepVillagerTradeExcessFood(entityID, other.ID)
					s.stepVillagerTradeExcessFood(other.ID, entityID)

					if inMeetWindow {
						vp.mu.Lock()
						e1 := vp.ensureVillagerLocked(entityID)
						e2 := vp.ensureVillagerLocked(other.ID)
						ready1 := !e1.HasLastGossiped || gameTime < e1.LastGossipedTick || gameTime-e1.LastGossipedTick >= VillagerGossipTransferCooldownTicks
						ready2 := !e2.HasLastGossiped || gameTime < e2.LastGossipedTick || gameTime-e2.LastGossipedTick >= VillagerGossipTransferCooldownTicks
						vp.mu.Unlock()

						if ready1 {
							s.ShareVillagerGossip(entityID, other.ID)
							s.RecordVillagerGossiped(entityID, gameTime)
						}
						if ready2 {
							s.ShareVillagerGossip(other.ID, entityID)
							s.RecordVillagerGossiped(other.ID, gameTime)
						}
					}
				}
			}
		case VillagerActivityRest:
			if !inWakeCooldown || wasSleeping {
				if site, hasBed := s.tryAcquireVillagerBedFast(ent, sm, sc); hasBed {
					cache := s.villagerChunksForDimension(site.Dimension)
					blocked := false
					if cache != nil && !wasSleeping {
						_, props, propOK := world.BlockStateProperties(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z))
						if propOK && props != nil && props["occupied"] == "true" {
							if owner, ok := s.BedOwnerAt(site.Dimension, site.Pos.X, site.Pos.Y, site.Pos.Z); !ok || owner != entityID {
								blocked = true
							}
						}
					}
					if !blocked {
						vp.mu.Lock()
						vp.ensureVillagerLocked(entityID).Sleeping = true
						vp.mu.Unlock()
						isSleeping = true
						s.setVillagerBedOccupied(site.Dimension, site.Pos.X, site.Pos.Y, site.Pos.Z, true)
						s.RecordVillagerSlept(entityID, gameTime)
					}
				}
			}
		}

		// Re-read profession if a workstation might have just been acquired.
		if triedWorkstationScan {
			vtr.mu.Lock()
			if vs = vtr.villagers[entityID]; vs != nil {
				prof = fastCanonicalVillagerProfession(vs.Profession)
			}
			vtr.mu.Unlock()
		}

		// 6. Item pickup and autonomous farmer tasks.
		needItemOrFarm := hasItems || (!isBaby && prof == VillagerProfessionFarmer && inWorkHours)
		if needItemOrFarm && !isSleeping {
			if !mobGriefingChecked {
				mobGriefing = s.MobGriefing()
				mobGriefingChecked = true
			}
			if mobGriefing {
				s.stepVillagerItemPickupAndFarmingFast(ent, prof, isBaby, isSleeping, tod, vtr, sm, sc)
			}
		}

		// 7. Job-site POI validation & re-acquisition.
		sm.mu.Lock()
		_, hadSite := sm.jobSiteByEntity[entityID]
		sm.mu.Unlock()
		jobSiteInvalidated := false
		if hadSite {
			if !s.validateVillagerWorkstationFast(entityID, sm) {
				jobSiteInvalidated = true
			}
		}

		var syncOffers []MerchantOffer
		var syncLevel, syncXP int32
		didCatchUp := false

		if jobSiteInvalidated {
			vtr.mu.Lock()
			vs = vtr.villagers[entityID]
			if vs == nil {
				vtr.mu.Unlock()
				continue
			}
			prof = fastCanonicalVillagerProfession(vs.Profession)
			vtr.mu.Unlock()
		}

		sm.mu.Lock()
		jobSiteLost := sm.jobSiteLost[entityID]
		sm.mu.Unlock()

		if (prof == VillagerProfessionNone || jobSiteLost) && (!triedWorkstationScan || jobSiteInvalidated) {
			if !isBaby {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				sm.mu.Lock()
				jobSiteLost = sm.jobSiteLost[entityID]
				sm.mu.Unlock()
				vtr.mu.Lock()
				if vs = vtr.villagers[entityID]; vs != nil {
					prof = fastCanonicalVillagerProfession(vs.Profession)
				}
				vtr.mu.Unlock()
			}
		}
		if jobSiteLost || !inWorkHours || !CanProfessionTrade(prof) {
			continue
		}

		// `WorkAtPoi -> Villager.shouldRestock`: only runs during work hours when `JOB_SITE` is valid.
		vtr.mu.Lock()
		vs = vtr.villagers[entityID]
		if vs != nil && vs.LastRestockDay != curDay {
			if vs.LastRestockDay >= 0 && curDay > vs.LastRestockDay {
				missing := MaxVillagerRestocksPerDay - vs.RestocksToday
				if missing > 0 {
					for i := range vs.Offers {
						vs.Offers[i].ResetUses()
					}
					for m := 0; m < missing; m++ {
						for i := range vs.Offers {
							vs.Offers[i].UpdateDemand()
						}
					}
					syncOffers = make([]MerchantOffer, len(vs.Offers))
					copy(syncOffers, vs.Offers)
					syncLevel = int32(vs.Level)
					syncXP = vs.XP
					didCatchUp = true
				}
			}
			vs.LastRestockDay = curDay
			vs.RestocksToday = 0
		}
		allowedToRestock := vs != nil &&
			(vs.RestocksToday == 0 ||
				(vs.RestocksToday < MaxVillagerRestocksPerDay && gameTime > vs.LastRestockGameTime+MinRestockIntervalTicks))
		if allowedToRestock {
			for i := range vs.Offers {
				if vs.Offers[i].Uses > 0 {
					sc.toRestock = append(sc.toRestock, entityID)
					break
				}
			}
		}
		vtr.mu.Unlock()

		if didCatchUp {
			s.syncMerchantOffersToViewers(entityID, syncOffers, syncLevel, syncXP)
		}
	}

	for _, id := range sc.toRestock {
		s.RestockVillager(id)
	}
	for _, id := range sc.removed {
		s.ReleaseAllVillagerPOIs(id)
	}
}

func (s *Server) closeMerchantScreensForVillager(entityID int32) {
	s.playersMu.RLock()
	if len(s.players) == 0 {
		s.playersMu.RUnlock()
		return
	}
	var sessions []*PlayerSession
	for _, sess := range s.players {
		if sess != nil {
			open := sess.OpenContainer()
			if open != nil && open.MenuType == MenuTypeMerchant && int32(open.BlockX) == entityID {
				sessions = append(sessions, sess)
			}
		}
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeMerchant && int32(open.BlockX) == entityID {
			_ = s.CloseMerchantContainer(sess, open.ContainerID, true)
		}
	}
}

// InteractWithVillager handles a player right-clicking a villager entity:
// enforces interaction reach, plays entity.villager.no if the villager is
// unemployed ("minecraft:none") or a nitwit ("minecraft:nitwit"), or opens the
// merchant trade screen and plays entity.villager.trade.
func (s *Server) InteractWithVillager(session *PlayerSession, entityID int32) (opened bool, containerID int32, err error) {
	if s == nil || session == nil || session.IsDead() {
		return false, 0, nil
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, 0, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != MobTypeVillager {
		return false, 0, nil
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, 0, nil
	}

	if s.IsVillagerSleeping(entityID) || s.IsVillagerTrading(entityID) {
		return false, 0, nil
	}
	vs := s.ensureVillagerState(entityID)
	cp := ent.ChunkPos()
	if s.IsMobBaby(entityID) || vs == nil || !CanProfessionTrade(vs.Profession) || len(vs.Offers) == 0 {
		s.BroadcastChunk(cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.villager.no", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return false, 0, nil
	}

	cid, err := s.OpenMerchant(session, entityID)
	if err != nil {
		return false, 0, err
	}
	s.BroadcastChunk(cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.villager.trade", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true, cid, nil
}

// InteractWithEntity handles right-click entity interactions (opening the
// merchant window for a villager or wandering trader, curing a zombie villager,
// interacting with item frames/armor stands, taming/feeding/sitting pets,
// repairing iron golems, or breeding farm animals).
func (s *Server) InteractWithEntity(session *PlayerSession, targetEntityID int32) (opened bool, containerID int32, err error) {
	if s == nil || s.entities == nil || session == nil {
		return false, 0, nil
	}
	ent := s.entities.Get(targetEntityID)
	if ent == nil {
		return false, 0, nil
	}
	if ent.TypeName == MobTypeVillager {
		return s.InteractWithVillager(session, targetEntityID)
	}
	if canonicalResourceName(ent.TypeName) == MobTypeWanderingTrader {
		return s.InteractWithWanderingTrader(session, targetEntityID)
	}
	if canonicalResourceName(ent.TypeName) == MobTypeZombieVillager {
		handled := s.InteractWithZombieVillager(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if IsDecorationEntity(ent.TypeName) {
		handled := s.InteractWithDecoration(session, targetEntityID, 0)
		return handled, 0, nil
	}
	if IsTameableMob(ent.TypeName) {
		handled, _ := s.InteractWithTameableMob(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeIronGolem {
		handled := s.InteractWithIronGolem(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeSnowGolem {
		sheared, _ := s.InteractWithSnowGolem(session, targetEntityID)
		return sheared, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeCopperGolem {
		_, handled := s.InteractWithCopperGolem2612(session, targetEntityID)
		return handled, 0, nil
	}
	if IsNautilusMobType(ent.TypeName) {
		handled, _, _ := s.InteractWithNautilus(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeSniffer {
		handled, _ := s.InteractWithSniffer(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeArmadillo {
		handled, _ := s.InteractWithArmadillo(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeCamel {
		handled, _ := s.InteractWithCamel(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeCamelHusk {
		handled, _ := s.InteractWithCamelHusk(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeHappyGhast {
		handled, _ := s.InteractWithHappyGhast(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeBogged {
		handled := s.InteractWithBogged(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeAllay {
		handled, _ := s.InteractWithAllay(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeFrog {
		handled, _ := s.InteractWithFrog(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeTadpole {
		handled, _ := s.InteractWithTadpole(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeAxolotl {
		handled, _ := s.InteractWithAxolotl(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeGoat {
		handled, _ := s.InteractWithGoat(session, targetEntityID)
		return handled, 0, nil
	}
	if canonicalResourceName(ent.TypeName) == MobTypeBee {
		handled, _ := s.InteractWithBee(session, targetEntityID)
		return handled, 0, nil
	}
	switch canonicalResourceName(ent.TypeName) {
	case MobTypeFox, MobTypePanda, MobTypeOcelot:
		handled, _ := s.InteractWithFoxPandaOrOcelot(session, targetEntityID, nil)
		return handled, 0, nil
	case MobTypePiglin:
		handled := s.InteractWithPiglin(session, targetEntityID)
		return handled, 0, nil
	case MobTypeHoglin:
		handled, _ := s.InteractWithHoglin(session, targetEntityID, nil)
		return handled, 0, nil
	case MobTypeStrider:
		handled, _ := s.InteractWithStrider(session, targetEntityID, nil)
		return handled, 0, nil
	case MobTypeDolphin, MobTypeTurtle, MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		handled := s.InteractWithAquaticMob(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if IsPassiveAnimal(ent.TypeName) {
		handled, _ := s.InteractWithAnimal(session, targetEntityID)
		return handled, 0, nil
	}
	return false, 0, nil
}

func passiveMobWanderSpeed(typeName string) float64 {
	if canonicalResourceName(typeName) == MobTypeVillager {
		return VillagerWanderSpeed
	}
	return PigWanderSpeed
}

// FaceVillagerTowardPlayer rotates a villager to look at a player who just
// opened its trading screen.
func (s *Server) FaceVillagerTowardPlayer(entityID int32, playerX, playerZ float64) {
	if s == nil || s.entities == nil {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	yaw := yawToward(playerX-ent.X, playerZ-ent.Z)
	if math.IsNaN(float64(yaw)) {
		return
	}
	s.entities.Update(entityID, func(e *world.Entity) {
		e.Yaw = yaw
		e.HeadYaw = yaw
	})
}

// SaveVillagersFile persists all living minecraft:villager entities and their
// profession/level/XP/trade offers/restock state to <WorldDir>/data/villagers.dat.
func (s *Server) SaveVillagersFile() error {
	if s == nil || s.cfg.WorldDir == "" || s.entities == nil {
		return nil
	}
	dir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	allEnts := s.entities.AppendAll(nil)
	elems := make([]nbt.Tag, 0, len(allEnts))
	for i := range allEnts {
		e := allEnts[i]
		if canonicalResourceName(e.TypeName) != MobTypeVillager {
			continue
		}
		hp := s.MobHealth(e.ID)
		if hp <= 0 {
			continue
		}
		vs := s.ensureVillagerState(e.ID)
		if vs == nil {
			continue
		}
		vtr := s.villagerTracker()
		vtr.mu.Lock()
		snapVS := vs.Clone()
		vtr.mu.Unlock()

		var babyByte int8
		if s.IsMobBaby(e.ID) {
			babyByte = 1
		}
		var lvlUpByte int8
		if snapVS.IncreaseProfessionLevelOnUpdate {
			lvlUpByte = 1
		}
		uuidCopy := make([]byte, 16)
		copy(uuidCopy, e.UUID[:])

		offerTags := make([]nbt.Tag, 0, len(snapVS.Offers))
		for _, off := range snapVS.Offers {
			oc := nbt.NewCompound().
				Set("Name", nbt.String(off.Name)).
				Set("BaseCostAId", nbt.String(off.BaseCostA.ResolvedID())).
				Set("BaseCostACount", nbt.Int(off.BaseCostA.Count)).
				Set("CostBId", nbt.String(off.CostB.ResolvedID())).
				Set("CostBCount", nbt.Int(off.CostB.Count)).
				Set("ResultId", nbt.String(off.Result.ResolvedID())).
				Set("ResultCount", nbt.Int(off.Result.Count)).
				Set("Uses", nbt.Int(off.Uses)).
				Set("MaxUses", nbt.Int(off.MaxUses)).
				Set("XP", nbt.Int(off.XP)).
				Set("SpecialPriceDiff", nbt.Int(off.SpecialPriceDiff)).
				Set("PriceMultiplier", nbt.Float(off.PriceMultiplier)).
				Set("Demand", nbt.Int(off.Demand))
			offerTags = append(offerTags, oc)
		}

		c := nbt.NewCompound().
			Set("Dimension", nbt.String(e.EffectiveDimension())).
			Set("UUID", nbt.ByteArray(uuidCopy)).
			Set("X", nbt.Double(e.X)).
			Set("Y", nbt.Double(e.Y)).
			Set("Z", nbt.Double(e.Z)).
			Set("Yaw", nbt.Float(e.Yaw)).
			Set("Pitch", nbt.Float(e.Pitch)).
			Set("Health", nbt.Float(hp)).
			Set("Baby", nbt.Byte(babyByte)).
			Set("VillagerType", nbt.String(canonicalResourceName(snapVS.VillagerType))).
			Set("Profession", nbt.String(canonicalResourceName(snapVS.Profession))).
			Set("Level", nbt.Int(int32(snapVS.Level))).
			Set("XP", nbt.Int(snapVS.XP)).
			Set("LastRestockGameTime", nbt.Long(snapVS.LastRestockGameTime)).
			Set("LastRestockDay", nbt.Long(snapVS.LastRestockDay)).
			Set("RestocksToday", nbt.Int(int32(snapVS.RestocksToday))).
			Set("UpdateMerchantTimer", nbt.Int(int32(snapVS.UpdateMerchantTimer))).
			Set("IncreaseProfessionLevelOnUpdate", nbt.Byte(lvlUpByte)).
			Set("Offers", nbt.List{ElemID: nbt.TagCompound, Elems: offerTags})
		elems = append(elems, c)
	}
	root := nbt.NewCompound().Set("Villagers", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	})
	return writeFileAtomic(filepath.Join(dir, "villagers.dat"), nbt.Marshal(root), 0o644)
}

// LoadVillagersFile restores saved villagers and their offers/XP state from
// <WorldDir>/data/villagers.dat.
func (s *Server) LoadVillagersFile() error {
	if s == nil || s.cfg.WorldDir == "" || s.entities == nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.WorldDir, "data", "villagers.dat"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	rootTag, err := nbt.Unmarshal(raw)
	if err != nil || rootTag == nil {
		return err
	}
	root, ok := rootTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	list, ok := nbtListTag(root, "Villagers")
	if !ok {
		return nil
	}
	typeID := int(ResolveVillagerEntityTypeID())
	vtr := s.villagerTracker()

	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		dim := world.NormalizeDimension(nbtStringField(comp, "Dimension"))
		var uuid [16]byte
		if ut, ok := comp.Get("UUID"); ok {
			if ba, ok := ut.(nbt.ByteArray); ok && len(ba) == 16 {
				copy(uuid[:], ba)
			}
		}
		x := nbtDoubleField(comp, "X")
		y := nbtDoubleField(comp, "Y")
		z := nbtDoubleField(comp, "Z")
		yaw := nbtFloatField(comp, "Yaw")
		pitch := nbtFloatField(comp, "Pitch")
		health := nbtFloatField(comp, "Health")
		isBaby := nbtByteField(comp, "Baby") != 0

		entityID := s.entities.Add(&world.Entity{
			UUID:      uuid,
			TypeID:    typeID,
			TypeName:  MobTypeVillager,
			Dimension: dim,
			X:         x,
			Y:         y,
			Z:         z,
			Yaw:       yaw,
			HeadYaw:   yaw,
			Pitch:     pitch,
			OnGround:  true,
		})
		if health > 0 {
			s.SetMobHealth(entityID, health)
		}
		if isBaby {
			s.SetMobBaby(entityID, true)
		}

		vType := canonicalResourceName(nbtStringField(comp, "VillagerType"))
		if vType == "" {
			vType = VillagerTypePlains
		}
		prof := canonicalResourceName(nbtStringField(comp, "Profession"))
		if prof == "" {
			prof = VillagerProfessionNone
		}
		lvl := int(nbtIntField(comp, "Level"))
		if lvl < MinVillagerLevel {
			lvl = MinVillagerLevel
		} else if lvl > MaxVillagerLevel {
			lvl = MaxVillagerLevel
		}
		lastRestockGT, _ := nbtInt64(comp, "LastRestockGameTime")
		lastRestockDay := int64(-1)
		if d, ok := nbtInt64(comp, "LastRestockDay"); ok {
			lastRestockDay = d
		}

		var offers []MerchantOffer
		if offList, ok := nbtListTag(comp, "Offers"); ok {
			offers = make([]MerchantOffer, 0, len(offList.Elems))
			for _, oElem := range offList.Elems {
				oc, ok := oElem.(*nbt.Compound)
				if !ok || oc == nil {
					continue
				}
				var costA, costB, result world.ItemStack
				if id := nbtStringField(oc, "BaseCostAId"); id != "" {
					if cnt := nbtIntField(oc, "BaseCostACount"); cnt > 0 {
						costA = world.NewNamedItemStack(id, cnt)
					}
				}
				if id := nbtStringField(oc, "CostBId"); id != "" {
					if cnt := nbtIntField(oc, "CostBCount"); cnt > 0 {
						costB = world.NewNamedItemStack(id, cnt)
					}
				}
				if id := nbtStringField(oc, "ResultId"); id != "" {
					if cnt := nbtIntField(oc, "ResultCount"); cnt > 0 {
						result = world.NewNamedItemStack(id, cnt)
					}
				}
				offers = append(offers, MerchantOffer{
					Name:             nbtStringField(oc, "Name"),
					BaseCostA:        costA,
					CostB:            costB,
					Result:           result,
					Uses:             nbtIntField(oc, "Uses"),
					MaxUses:          nbtIntField(oc, "MaxUses"),
					XP:               nbtIntField(oc, "XP"),
					SpecialPriceDiff: nbtIntField(oc, "SpecialPriceDiff"),
					PriceMultiplier:  nbtFloatField(oc, "PriceMultiplier"),
					Demand:           nbtIntField(oc, "Demand"),
				})
			}
		}

		vs := &VillagerState{
			EntityID:                        entityID,
			VillagerType:                    vType,
			Profession:                      prof,
			Level:                           lvl,
			XP:                              nbtIntField(comp, "XP"),
			Offers:                          offers,
			LastRestockGameTime:             lastRestockGT,
			LastRestockDay:                  lastRestockDay,
			RestocksToday:                   int(nbtIntField(comp, "RestocksToday")),
			UpdateMerchantTimer:             int(nbtIntField(comp, "UpdateMerchantTimer")),
			IncreaseProfessionLevelOnUpdate: nbtByteField(comp, "IncreaseProfessionLevelOnUpdate") != 0,
		}
		vtr.mu.Lock()
		vtr.villagers[entityID] = vs
		vtr.mu.Unlock()
	}
	return nil
}
