package server

import (
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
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

// InteractWithEntity handles right-click entity interactions with the main hand
// (opening the merchant window for a villager or wandering trader, curing a
// zombie villager, interacting with item frames/armor stands, applying name
// tags, igniting creepers, feeding rabbits, tying/unleashing leash knots,
// taming/feeding/sitting pets, repairing iron golems, or breeding farm animals).
func (s *Server) InteractWithEntity(session *PlayerSession, targetEntityID int32) (opened bool, containerID int32, err error) {
	return s.InteractWithEntityHand(session, targetEntityID, HandMain)
}

// InteractWithEntityHand handles right-click entity interactions using the
// specified hand (HandMain = 0, HandOffHand = 1).
func (s *Server) InteractWithEntityHand(session *PlayerSession, targetEntityID int32, hand int32) (opened bool, containerID int32, err error) {
	if s == nil || s.entities == nil || session == nil {
		return false, 0, nil
	}
	ent := s.entities.Get(targetEntityID)
	if ent == nil {
		return false, 0, nil
	}
	normType := canonicalResourceName(ent.TypeName)

	// 1. Leash Knot (works with either hand).
	if normType == EntityTypeLeashKnot {
		_, _, handled := s.InteractWithLeashKnot(session, targetEntityID)
		return handled, 0, nil
	}

	// 2. Renamed minecraft:name_tag in active hand (NameTagItem.interactLivingEntity).
	slotIdx, held := session.handSlotAndStack(hand)
	if slotIdx >= 0 && !held.IsEmpty() && canonicalResourceName(held.ResolvedID()) == NameTagItemID {
		meta := GetSlotItemMeta(session, slotIdx)
		if strings.TrimSpace(meta.CustomName) != "" {
			var applied bool
			if hand == HandMain {
				applied = s.ApplyNameTagToMob(session, targetEntityID, meta.CustomName)
				if applied && session.InventorySlot(slotIdx).IsEmpty() {
					SetSlotItemMeta(session, slotIdx, ItemMeta{})
				}
			} else {
				applied = s.ApplyNameTagToMob(nil, targetEntityID, meta.CustomName)
				if applied && session.Snapshot().GameMode != GameModeCreative {
					if held.Count <= 1 {
						session.SetInventorySlot(slotIdx, world.ItemStack{})
						SetSlotItemMeta(session, slotIdx, ItemMeta{})
					} else {
						held.Count--
						session.SetInventorySlot(slotIdx, held)
					}
				}
			}
			if applied {
				if normType == MobTypeRabbit {
					s.ApplyRabbitCustomName(targetEntityID, meta.CustomName)
				}
				if session.send != nil {
					sendPlayerSlotUpdate(session, slotIdx)
				}
				return true, 0, nil
			}
		}
	}

	// 3. Creeper ignition with flint_and_steel or fire_charge (main hand or off-hand).
	if normType == MobTypeCreeper {
		if hand == HandMain {
			return s.InteractWithCreeper2612(session, targetEntityID), 0, nil
		}
		if slotIdx >= 0 && !held.IsEmpty() {
			itemID := canonicalResourceName(held.ResolvedID())
			if itemID == "minecraft:fire_charge" || itemID == "minecraft:flint_and_steel" {
				if s.IgniteCreeper(targetEntityID, session) {
					snap := session.Snapshot()
					if snap.GameMode != GameModeCreative && snap.GameMode != GameModeSpectator {
						if itemID == "minecraft:fire_charge" {
							if held.Count <= 1 {
								session.SetInventorySlot(slotIdx, world.ItemStack{})
								SetSlotItemMeta(session, slotIdx, ItemMeta{})
							} else {
								held.Count--
								session.SetInventorySlot(slotIdx, held)
							}
							if session.send != nil {
								sendPlayerSlotUpdate(session, slotIdx)
							}
						} else {
							s.DamagePlayerItem(session, slotIdx, 1)
						}
					}
					return true, 0, nil
				}
			}
		}
		return false, 0, nil
	}

	// 4. Rabbit feeding/breeding with carrot, golden_carrot, or dandelion (main hand or off-hand).
	if normType == MobTypeRabbit {
		if hand == HandMain {
			handled, _ := s.InteractWithRabbit(session, targetEntityID, nil)
			return handled, 0, nil
		}
		if slotIdx >= 0 && !held.IsEmpty() {
			heldID := canonicalResourceName(held.ResolvedID())
			if IsRabbitFoodItem(heldID) {
				if s.IsMobBaby(targetEntityID) {
					fed, _ := s.FeedBabyMob(nil, targetEntityID, heldID)
					if fed && session.Snapshot().GameMode != GameModeCreative {
						if held.Count <= 1 {
							session.SetInventorySlot(slotIdx, world.ItemStack{})
							SetSlotItemMeta(session, slotIdx, ItemMeta{})
						} else {
							held.Count--
							session.SetInventorySlot(slotIdx, held)
						}
						if session.send != nil {
							sendPlayerSlotUpdate(session, slotIdx)
						}
					}
					return fed, 0, nil
				}
				if s.MobBreedCooldown(targetEntityID) <= 0 && s.MobInLoveTicks(targetEntityID) <= 0 {
					if session.Snapshot().GameMode != GameModeCreative {
						if held.Count <= 1 {
							session.SetInventorySlot(slotIdx, world.ItemStack{})
							SetSlotItemMeta(session, slotIdx, ItemMeta{})
						} else {
							held.Count--
							session.SetInventorySlot(slotIdx, held)
						}
						if session.send != nil {
							sendPlayerSlotUpdate(session, slotIdx)
						}
					}
					s.SetMobInLove(targetEntityID, AnimalLoveDurationTicks, session)
					_, _ = s.TryBreedMobWithNearbyMate(targetEntityID, AnimalBreedRange, nil)
					return true, 0, nil
				}
			}
		}
		return false, 0, nil
	}

	if ent.TypeName == MobTypeVillager {
		return s.InteractWithVillager(session, targetEntityID)
	}
	if normType == MobTypeWanderingTrader {
		return s.InteractWithWanderingTrader(session, targetEntityID)
	}
	if normType == MobTypeZombieVillager {
		handled := s.InteractWithZombieVillager(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if IsDecorationEntity(ent.TypeName) {
		handled := s.InteractWithDecoration(session, targetEntityID, hand)
		return handled, 0, nil
	}
	if IsTameableMob(ent.TypeName) {
		handled, _ := s.InteractWithTameableMob(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if normType == MobTypeIronGolem {
		handled := s.InteractWithIronGolem(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeSnowGolem {
		sheared, _ := s.InteractWithSnowGolem(session, targetEntityID)
		return sheared, 0, nil
	}
	if normType == MobTypeCopperGolem {
		_, handled := s.InteractWithCopperGolem2612(session, targetEntityID)
		return handled, 0, nil
	}
	if IsNautilusMobType(ent.TypeName) {
		handled, _, _ := s.InteractWithNautilus(session, targetEntityID, nil)
		return handled, 0, nil
	}
	if normType == MobTypeSniffer {
		handled, _ := s.InteractWithSniffer(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeArmadillo {
		handled, _ := s.InteractWithArmadillo(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeCamel {
		handled, _ := s.InteractWithCamel(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeCamelHusk {
		handled, _ := s.InteractWithCamelHusk(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeHappyGhast {
		handled, _ := s.InteractWithHappyGhast(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeBogged {
		handled := s.InteractWithBogged(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeAllay {
		handled, _ := s.InteractWithAllay(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeFrog {
		handled, _ := s.InteractWithFrog(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeTadpole {
		handled, _ := s.InteractWithTadpole(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeAxolotl {
		handled, _ := s.InteractWithAxolotl(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeGoat {
		handled, _ := s.InteractWithGoat(session, targetEntityID)
		return handled, 0, nil
	}
	if normType == MobTypeBee {
		handled, _ := s.InteractWithBee(session, targetEntityID)
		return handled, 0, nil
	}
	switch normType {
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
