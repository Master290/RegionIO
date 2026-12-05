package server

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Clientbound set_experience packet ID in Minecraft 26.1.2 (protocol 775).
const PlaySetExperience int32 = 0x67

// ExperienceOrbEntityTypeName is the canonical entity_type identifier for XP orbs.
const ExperienceOrbEntityTypeName = "minecraft:experience_orb"

// DefaultExperienceOrbTypeID is the vanilla 26.1.2 BuiltInRegistries.ENTITY_TYPE
// numeric ID for minecraft:experience_orb used when not present in the minimal
// built-in table.
const DefaultExperienceOrbTypeID = 49

// ExperienceBottleItemID is the canonical item ID for Bottle o' Enchanting.
const ExperienceBottleItemID = "minecraft:experience_bottle"

// SynchedEntityData index for ExperienceOrb.DATA_VALUE (INT serializer = 1).
const EntityDataExperienceOrbValueID byte = 8

// Experience orb gameplay constants (vanilla 26.1.2 ExperienceOrb).
const (
	ExperienceOrbPickupRadius      float64 = 1.75
	ExperienceOrbAttractRadius     float64 = 8.0
	ExperienceOrbMergeRadius       float64 = 0.5
	ExperienceOrbMaxAgeTicks       int     = 6000
	ExperienceOrbScanIntervalTicks int     = 20
	ExperienceOrbDefaultHealth     int32   = 5
	ExperienceBottleMinXP          int32   = 3
	ExperienceBottleMaxXP          int32   = 11
)

// vanillaOrbValues lists the standard experience orb denominations in
// descending order, matching ExperienceOrb.award in vanilla 26.1.2.
var vanillaOrbValues = [...]int32{
	2477, 1237, 617, 307, 149, 73, 37, 17, 7, 3, 1,
}

type playerXPState struct {
	mu          sync.Mutex
	level       int32
	totalXP     int32
	progress    float32
	enchantSeed int32
}

type serverXPOrbState struct {
	mu          sync.Mutex
	activeCount atomic.Int32
	values      map[int32]int32 // entityID -> single-orb XP denomination value
	counts      map[int32]int32 // entityID -> stacked merge count (>= 1)
	health      map[int32]int32 // entityID -> orb health (default 5)
}

const (
	xpBlockPassableOrWater uint8 = 1 << 0
	xpBlockBubble          uint8 = 1 << 1
	xpBlockFluid           uint8 = 1 << 2
)

var (
	xpBlockClassOnce  sync.Once
	xpBlockClassTable [65536]uint8
)

func initXPBlockClassTable() {
	xpBlockClassOnce.Do(func() {
		for id := 0; id < 65536; id++ {
			st := uint16(id)
			var flags uint8
			if isPassableBlock(st) || st == world.StateWater {
				flags |= xpBlockPassableOrWater
			}
			if _, ok := world.IsBubbleColumnDrag(st); ok {
				flags |= xpBlockBubble
			}
			if _, _, _, _, amount, ok := world.ClassifyFluidState(st); ok && amount > 0 {
				flags |= xpBlockFluid
			}
			xpBlockClassTable[st] = flags
		}
	})
}

type xpPlayerSnap struct {
	session       *PlayerSession
	dim           string
	x, y, z       float64
	pcx, pcz      int32
	viewDist      int32
	joined        bool
	livingNonSpec bool
}

type xpTickScratch struct {
	all           []world.Entity
	sessions      []*PlayerSession
	players       []xpPlayerSnap
	pickupPlayers []*PlayerSession
	mergeDims     []string
	mergeVals     []int32
	mergeRemoved  []bool
	pktBuf        []byte
}

var xpTickScratchPool = sync.Pool{
	New: func() any {
		return &xpTickScratch{
			all:           make([]world.Entity, 0, 64),
			sessions:      make([]*PlayerSession, 0, 16),
			players:       make([]xpPlayerSnap, 0, 16),
			pickupPlayers: make([]*PlayerSession, 0, 8),
			mergeDims:     make([]string, 0, 4),
			mergeVals:     make([]int32, 0, 64),
			mergeRemoved:  make([]bool, 0, 64),
			pktBuf:        make([]byte, 0, 32),
		}
	},
}

func acquireXPTickScratch() *xpTickScratch {
	return xpTickScratchPool.Get().(*xpTickScratch)
}

func releaseXPTickScratch(sc *xpTickScratch) {
	if sc == nil {
		return
	}
	clear(sc.sessions)
	sc.sessions = sc.sessions[:0]
	clear(sc.players)
	sc.players = sc.players[:0]
	clear(sc.pickupPlayers)
	sc.pickupPlayers = sc.pickupPlayers[:0]
	clear(sc.mergeDims)
	sc.mergeDims = sc.mergeDims[:0]
	if cap(sc.all) > 4096 {
		sc.all = make([]world.Entity, 0, 64)
	} else {
		sc.all = sc.all[:0]
	}
	if cap(sc.mergeVals) > 4096 {
		sc.mergeVals = make([]int32, 0, 64)
	} else {
		sc.mergeVals = sc.mergeVals[:0]
	}
	if cap(sc.mergeRemoved) > 4096 {
		sc.mergeRemoved = make([]bool, 0, 64)
	} else {
		sc.mergeRemoved = sc.mergeRemoved[:0]
	}
	if cap(sc.pktBuf) > 1024 {
		sc.pktBuf = make([]byte, 0, 32)
	} else {
		sc.pktBuf = sc.pktBuf[:0]
	}
	xpTickScratchPool.Put(sc)
}

func (s *Server) snapshotXPPlayers(sc *xpTickScratch) []xpPlayerSnap {
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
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
		dim := fastNormalizeDim(p.Dimension())
		joined := p.IsJoined()
		p.mu.RLock()
		x, y, z := p.position[0], p.position[1], p.position[2]
		viewDist := int32(p.viewDist)
		gm := p.gameMode
		hp := p.health
		p.mu.RUnlock()
		out = append(out, xpPlayerSnap{
			session:       p,
			dim:           dim,
			x:             x,
			y:             y,
			z:             z,
			pcx:           int32(int64(math.Floor(x)) >> 4),
			pcz:           int32(int64(math.Floor(z)) >> 4),
			viewDist:      viewDist,
			joined:        joined,
			livingNonSpec: hp > 0 && gm != GameModeSpectator,
		})
	}
	sc.players = out
	return out
}

const (
	xpLPVec3MaxValue = 17179869183.0
	xpLPVec3MinValue = 1.0 / 32766.0
)

func sanitizeXPLPVec3(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	if v < -xpLPVec3MaxValue {
		return -xpLPVec3MaxValue
	}
	if v > xpLPVec3MaxValue {
		return xpLPVec3MaxValue
	}
	return v
}

func packXPLPVec3Axis(value, fScale float64) uint64 {
	normalized := value / fScale
	return uint64(math.Floor((normalized*0.5+0.5)*32766.0 + 0.5))
}

func appendSetEntityMotionPacket(dst []byte, entityID int32, vx, vy, vz float64) []byte {
	dst = protocol.AppendVarInt(dst, entityID)
	x := sanitizeXPLPVec3(vx)
	y := sanitizeXPLPVec3(vy)
	z := sanitizeXPLPVec3(vz)
	maxAbs := math.Abs(x)
	if ay := math.Abs(y); ay > maxAbs {
		maxAbs = ay
	}
	if az := math.Abs(z); az > maxAbs {
		maxAbs = az
	}
	if maxAbs < xpLPVec3MinValue {
		return append(dst, 0)
	}
	scale := uint64(math.Ceil(maxAbs))
	header := scale
	continuation := scale > 3
	if continuation {
		header = scale&3 | 4
	}
	fScale := float64(scale)
	packed := header | packXPLPVec3Axis(x, fScale)<<3 | packXPLPVec3Axis(y, fScale)<<18 | packXPLPVec3Axis(z, fScale)<<33
	dst = append(dst,
		byte(packed),
		byte(packed>>8),
		byte(packed>>40),
		byte(packed>>32),
		byte(packed>>24),
		byte(packed>>16),
	)
	if continuation {
		dst = protocol.AppendVarInt(dst, int32(scale>>2))
	}
	return dst
}

func broadcastXPChunkMotion(players []xpPlayerSnap, sc *xpTickScratch, dim string, cx, cz, entityID int32, vx, vy, vz float64) {
	var body []byte
	for i := range players {
		p := &players[i]
		if !p.joined || p.session.send == nil || p.dim != dim {
			continue
		}
		if chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = appendSetEntityMotionPacket(sc.pktBuf[:0], entityID, vx, vy, vz)
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlaySetEntityMotion, body)
	}
}

func broadcastXPChunkRemove(players []xpPlayerSnap, sc *xpTickScratch, dim string, cx, cz, entityID int32) {
	var body []byte
	var ids [1]int32
	ids[0] = entityID
	for i := range players {
		p := &players[i]
		if !p.joined || p.session.send == nil || p.dim != dim {
			continue
		}
		if chunkDistance(p.pcx, p.pcz, cx, cz) > p.viewDist {
			continue
		}
		if body == nil {
			sc.pktBuf = encodeRemoveEntitiesPacket(sc.pktBuf[:0], ids[:])
			body = sc.pktBuf
		}
		_ = p.session.send(protocol.PlayRemoveEntities, body)
	}
}

var (
	playerXPStates sync.Map // map[*PlayerSession]*playerXPState
	serverXPOrbs   sync.Map // map[*Server]*serverXPOrbState
)

func getPlayerXPState(session *PlayerSession) *playerXPState {
	if session == nil {
		return nil
	}
	if v, ok := playerXPStates.Load(session); ok {
		return v.(*playerXPState)
	}
	seed := initialEnchantmentSeed(session)
	actual, _ := playerXPStates.LoadOrStore(session, &playerXPState{
		enchantSeed: seed,
	})
	return actual.(*playerXPState)
}

func initialEnchantmentSeed(session *PlayerSession) int32 {
	if session == nil {
		return 1
	}
	u := session.Profile.UUID
	h := int32(u[0])<<24 | int32(u[1])<<16 | int32(u[2])<<8 | int32(u[3])
	h ^= int32(u[4])<<24 | int32(u[5])<<16 | int32(u[6])<<8 | int32(u[7])
	h ^= session.EntityID * 0x45d9f3b
	if h == 0 {
		h = 0x13579bdf
	}
	return h
}

func (s *Server) xpOrbState() *serverXPOrbState {
	if v, ok := serverXPOrbs.Load(s); ok {
		return v.(*serverXPOrbState)
	}
	actual, _ := serverXPOrbs.LoadOrStore(s, &serverXPOrbState{
		values: make(map[int32]int32),
		counts: make(map[int32]int32),
		health: make(map[int32]int32),
	})
	return actual.(*serverXPOrbState)
}

// XPForNextLevel returns the experience points required to advance from level
// to level+1, matching vanilla Player.getXpNeededForNextLevel().
func XPForNextLevel(level int32) int32 {
	if level < 0 {
		return 7
	}
	if level >= 30 {
		return 112 + (level-30)*9
	}
	if level >= 15 {
		return 37 + (level-15)*5
	}
	return 7 + level*2
}

// TotalXPForLevel returns the cumulative experience points required to reach
// the start of level from level 0.
func TotalXPForLevel(level int32) int32 {
	if level <= 0 {
		return 0
	}
	if level <= 16 {
		return level*level + 6*level
	}
	if level <= 31 {
		return (5*level*level - 81*level + 720) / 2
	}
	return (9*level*level - 325*level + 4440) / 2
}

// LevelAndProgressFromTotalXP converts a cumulative totalXP value into the
// corresponding experience level, fractional bar progress in [0, 1), and
// leftover XP points within the current level.
func LevelAndProgressFromTotalXP(totalXP int32) (level int32, progress float32, xpInLevel int32) {
	if totalXP <= 0 {
		return 0, 0, 0
	}
	rem := totalXP
	for {
		needed := XPForNextLevel(level)
		if rem < needed {
			return level, float32(rem) / float32(needed), rem
		}
		rem -= needed
		level++
	}
}

// SplitExperienceOrbValues splits a positive totalXP amount into vanilla
// experience orb denominations (2477 down to 1).
func SplitExperienceOrbValues(totalXP int32) []int32 {
	if totalXP <= 0 {
		return nil
	}
	var out []int32
	rem := totalXP
	for rem > 0 {
		step := int32(1)
		for _, v := range vanillaOrbValues {
			if rem >= v {
				step = v
				break
			}
		}
		out = append(out, step)
		rem -= step
	}
	return out
}

// ExperienceOrbValueIcon returns the vanilla ExperienceOrb.getIcon() size
// index (0..10) for an orb with XP value.
func ExperienceOrbValueIcon(value int32) int {
	switch {
	case value >= 2477:
		return 10
	case value >= 1237:
		return 9
	case value >= 617:
		return 8
	case value >= 307:
		return 7
	case value >= 149:
		return 6
	case value >= 73:
		return 5
	case value >= 37:
		return 4
	case value >= 17:
		return 3
	case value >= 7:
		return 2
	case value >= 3:
		return 1
	default:
		return 0
	}
}

// EncodeSetExperience encodes a clientbound set_experience (0x67) packet body.
func EncodeSetExperience(progress float32, level, totalXP int32) []byte {
	if progress < 0 {
		progress = 0
	} else if progress > 1 {
		progress = 1
	}
	w := protocol.NewWriter(16)
	w.Float32(progress)
	w.VarInt(level)
	w.VarInt(totalXP)
	return w.Bytes()
}

// DecodeSetExperience decodes a clientbound set_experience (0x67) packet body.
func DecodeSetExperience(r *protocol.Reader) (progress float32, level, totalXP int32, err error) {
	if r == nil {
		return 0, 0, 0, errors.New("server: nil reader")
	}
	progress, err = r.Float32()
	if err != nil {
		return 0, 0, 0, err
	}
	level, err = r.VarInt()
	if err != nil {
		return progress, 0, 0, err
	}
	totalXP, err = r.VarInt()
	if err != nil {
		return progress, level, 0, err
	}
	return progress, level, totalXP, nil
}

// Experience returns the player's current experience level, cumulative total
// XP, and fractional progress toward the next level.
func (session *PlayerSession) Experience() (level, totalXP int32, progress float32) {
	if session == nil {
		return 0, 0, 0
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.level, st.totalXP, st.progress
}

// ExperienceLevel returns the player's current experience level.
func (session *PlayerSession) ExperienceLevel() int32 {
	level, _, _ := session.Experience()
	return level
}

// TotalExperience returns the player's cumulative experience points.
func (session *PlayerSession) TotalExperience() int32 {
	_, totalXP, _ := session.Experience()
	return totalXP
}

// ExperienceProgress returns the player's fractional progress [0, 1) toward the
// next experience level.
func (session *PlayerSession) ExperienceProgress() float32 {
	_, _, progress := session.Experience()
	return progress
}

// EnchantmentSeed returns the player's current deterministic enchantment table seed.
func (session *PlayerSession) EnchantmentSeed() int32 {
	if session == nil {
		return 0
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.enchantSeed
}

// SetEnchantmentSeed sets the player's enchantment table seed.
func (session *PlayerSession) SetEnchantmentSeed(seed int32) {
	if session == nil {
		return
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	if seed == 0 {
		seed = 1
	}
	st.enchantSeed = seed
	st.mu.Unlock()
}

// RollEnchantmentSeed advances the player's enchantment seed after an
// enchantment is performed, matching vanilla Player.onEnchantmentPerformed.
func (session *PlayerSession) RollEnchantmentSeed() int32 {
	if session == nil {
		return 0
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	next := st.enchantSeed*1664525 + 1013904223
	if next == 0 {
		next = 1
	}
	st.enchantSeed = next
	st.mu.Unlock()
	return next
}

// SendPlayerExperience sends a clientbound set_experience (0x67) packet with
// session's current experience progress, level, and total XP.
func (s *Server) SendPlayerExperience(session *PlayerSession) error {
	if session == nil || session.send == nil {
		return nil
	}
	level, totalXP, progress := session.Experience()
	return session.send(PlaySetExperience, EncodeSetExperience(progress, level, totalXP))
}

func (s *Server) notifyExperienceUpdated(session *PlayerSession, oldLevel, newLevel int32) {
	if s == nil || session == nil {
		return
	}
	s.SyncPlayerStateObjectives(session)
	if newLevel > oldLevel && newLevel/5 > oldLevel/5 {
		snap := session.Snapshot()
		dim := world.NormalizeDimension(snap.Dimension)
		vol := float32(0.75)
		if newLevel < 30 {
			vol = float32(newLevel) / 30.0 * 0.75
		}
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.player.levelup", SoundSourcePlayers, snap.X, snap.Y, snap.Z, vol, 1.0, 0))
	}
}

// SetPlayerExperience sets session's experience state explicitly and sends
// set_experience to the client.
func (s *Server) SetPlayerExperience(session *PlayerSession, level, totalXP int32, progress float32) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	if level < 0 {
		level = 0
	}
	if totalXP < 0 {
		totalXP = 0
	}
	if progress < 0 {
		progress = 0
	} else if progress >= 1 {
		progress = 0.9999
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	oldLevel := st.level
	st.level = level
	st.totalXP = totalXP
	st.progress = progress
	st.mu.Unlock()
	s.notifyExperienceUpdated(session, oldLevel, level)
	return s.SendPlayerExperience(session)
}

// SetPlayerTotalExperience sets the player's total XP, recalculates their
// level and progress bar, and synchronizes the client.
func (s *Server) SetPlayerTotalExperience(session *PlayerSession, totalXP int32) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	if totalXP < 0 {
		totalXP = 0
	}
	level, progress, _ := LevelAndProgressFromTotalXP(totalXP)
	return s.SetPlayerExperience(session, level, totalXP, progress)
}

// AddPlayerExperience adds (or subtracts) experience points for session.
// Positive XP points first repair any damaged Mending-enchanted equipment
// (2 durability repaired per 1 XP point, matching vanilla ExperienceOrb),
// and the remaining points are added to the player's experience bar.
func (s *Server) AddPlayerExperience(session *PlayerSession, points int32) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	if points > 0 {
		if s != nil {
			points, _ = s.RepairPlayerMendingItems(session, points)
		} else {
			points = applyMendingOnXP(session, points)
		}
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	oldLevel := st.level
	newTotal := st.totalXP + points
	if newTotal < 0 {
		newTotal = 0
	}
	level, progress, _ := LevelAndProgressFromTotalXP(newTotal)
	st.totalXP = newTotal
	st.level = level
	st.progress = progress
	st.mu.Unlock()
	s.notifyExperienceUpdated(session, oldLevel, level)
	return s.SendPlayerExperience(session)
}

// AddPlayerExperienceLevels adds (or deducts) whole experience levels while
// preserving the player's fractional progress bar, matching vanilla
// Player.giveExperienceLevels.
func (s *Server) AddPlayerExperienceLevels(session *PlayerSession, deltaLevels int32) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	st := getPlayerXPState(session)
	st.mu.Lock()
	oldLevel := st.level
	newLevel := st.level + deltaLevels
	progress := st.progress
	if newLevel < 0 {
		newLevel = 0
		progress = 0
	}
	needed := XPForNextLevel(newLevel)
	inLevel := int32(math.Floor(float64(progress) * float64(needed)))
	newTotal := TotalXPForLevel(newLevel) + inLevel
	st.level = newLevel
	st.totalXP = newTotal
	st.progress = progress
	st.mu.Unlock()
	s.notifyExperienceUpdated(session, oldLevel, newLevel)
	return s.SendPlayerExperience(session)
}

// RepairPlayerMendingItems repairs damaged Mending-enchanted items in session's
// 6 equipment slots (MainHand, OffHand, Helmet, Chestplate, Leggings, Boots).
// Only damaged items (Damage > 0) with minecraft:mending are eligible, so
// undamaged Mending items never waste XP rolls (vanilla 26.1.2 ItemStack::isDamaged
// filter). Each 1 XP point repairs up to 2 durability damage. Repaired slots
// are synchronized to the client via PlayContainerSetSlot.
func (s *Server) RepairPlayerMendingItems(session *PlayerSession, points int32) (remainingXP, repairedDurability int32) {
	return s.RepairPlayerMendingItemsWithRng(session, points, nil)
}

// RepairPlayerMendingItemsWithRng repairs damaged Mending-enchanted items in
// session's 6 equipment slots, selecting eligible damaged Mending slots in a
// randomized order using rng (or the global PRNG when rng == nil).
func (s *Server) RepairPlayerMendingItemsWithRng(session *PlayerSession, points int32, rng *rand.Rand) (remainingXP, repairedDurability int32) {
	if session == nil || points <= 0 {
		return points, 0
	}
	snap := session.Snapshot()
	mainSlot := int(snap.SelectedSlot) + world.HotbarContainerOffset
	if session.InventorySlot(mainSlot).IsEmpty() && int(snap.SelectedSlot) >= 0 && int(snap.SelectedSlot) < world.HotbarSlotCount {
		if !session.InventorySlot(int(snap.SelectedSlot)).IsEmpty() {
			mainSlot = int(snap.SelectedSlot)
		}
	}
	allSlots := []int{mainSlot, 45, 5, 6, 7, 8}
	candidateSlots := make([]int, 0, len(allSlots))
	for _, slot := range allSlots {
		stack := session.InventorySlot(slot)
		if stack.IsEmpty() {
			continue
		}
		meta := GetSlotItemMeta(session, slot)
		if meta.Damage <= 0 || meta.EnchantmentLevel("minecraft:mending") <= 0 {
			continue
		}
		candidateSlots = append(candidateSlots, slot)
	}
	if len(candidateSlots) > 1 {
		if rng != nil {
			rng.Shuffle(len(candidateSlots), func(i, j int) {
				candidateSlots[i], candidateSlots[j] = candidateSlots[j], candidateSlots[i]
			})
		} else {
			rand.Shuffle(len(candidateSlots), func(i, j int) {
				candidateSlots[i], candidateSlots[j] = candidateSlots[j], candidateSlots[i]
			})
		}
	}
	remXP := points

	for _, slot := range candidateSlots {
		if remXP <= 0 {
			break
		}
		stack := session.InventorySlot(slot)
		if stack.IsEmpty() {
			continue
		}
		meta := GetSlotItemMeta(session, slot)
		if meta.Damage <= 0 || meta.EnchantmentLevel("minecraft:mending") <= 0 {
			continue
		}
		repairPossible := remXP * 2
		repairAmount := meta.Damage
		if repairAmount > repairPossible {
			repairAmount = repairPossible
		}
		meta.Damage -= repairAmount
		SetSlotItemMeta(session, slot, meta)
		repairedDurability += repairAmount
		xpUsed := (repairAmount + 1) / 2
		remXP -= xpUsed
		if s != nil && session.send != nil {
			stateID := session.NextContainerStateID()
			trim, _ := GetSlotArmorTrim(session, slot)
			_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlotWithMeta(0, stateID, slot, stack, meta, trim))
		}
	}
	if remXP < 0 {
		remXP = 0
	}
	return remXP, repairedDurability
}

// applyMendingOnXP checks the player's held item (selected hotbar slot),
// offhand slot (45), and armor slots (5..8) for damaged items with
// minecraft:mending. Each 1 XP point repairs up to 2 durability damage.
func applyMendingOnXP(session *PlayerSession, points int32) int32 {
	var srv *Server
	rem, _ := srv.RepairPlayerMendingItems(session, points)
	return rem
}

// TryMergeExperienceOrb attempts to merge an orb of value at (x, y, z) in dim
// into an existing nearby experience orb of the same denomination within
// ExperienceOrbMergeRadius (0.5 blocks), matching vanilla ExperienceOrb.tryMergeToExisting.
func (s *Server) TryMergeExperienceOrb(dim string, x, y, z float64, value int32) (int32, bool) {
	if s == nil || s.entities == nil || value <= 0 {
		return 0, false
	}
	v, ok := serverXPOrbs.Load(s)
	if !ok {
		return 0, false
	}
	orbs := v.(*serverXPOrbState)
	if orbs.activeCount.Load() == 0 {
		return 0, false
	}
	normDim := fastNormalizeDim(dim)
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	sc := acquireXPTickScratch()
	defer releaseXPTickScratch(sc)
	nearby := s.entities.AppendInChunkRange(sc.all[:0], cx, cz, 1)
	sc.all = nearby
	maxDistSq := ExperienceOrbMergeRadius * ExperienceOrbMergeRadius

	for i := range nearby {
		ent := &nearby[i]
		if ent.TypeName != ExperienceOrbEntityTypeName || ent.EffectiveDimension() != normDim {
			continue
		}
		dx := ent.X - x
		dy := ent.Y - y
		dz := ent.Z - z
		if dx*dx+dy*dy+dz*dz > maxDistSq {
			continue
		}
		orbs.mu.Lock()
		existingVal := orbs.values[ent.ID]
		if existingVal == value {
			if orbs.counts[ent.ID] <= 0 {
				orbs.counts[ent.ID] = 1
			}
			orbs.counts[ent.ID]++
			orbs.mu.Unlock()
			s.entities.Update(ent.ID, func(e *world.Entity) {
				e.Age = 0
			})
			return ent.ID, true
		}
		orbs.mu.Unlock()
	}
	return 0, false
}

// MergeNearbyExperienceOrbsInDimension scans active experience orbs in dim and
// merges any pair of orbs with the same denomination within ExperienceOrbMergeRadius
// (0.5 blocks), incrementing the surviving orb's stack count and removing the
// merged orb entity.
func (s *Server) MergeNearbyExperienceOrbsInDimension(dim string) int {
	if s == nil || s.entities == nil {
		return 0
	}
	v, ok := serverXPOrbs.Load(s)
	if !ok {
		return 0
	}
	orbs := v.(*serverXPOrbState)
	if orbs.activeCount.Load() < 2 {
		return 0
	}
	sc := acquireXPTickScratch()
	defer releaseXPTickScratch(sc)
	return s.mergeNearbyExperienceOrbsWithScratch(fastNormalizeDim(dim), orbs, sc, nil, false)
}

func (s *Server) mergeNearbyExperienceOrbsWithScratch(
	normDim string,
	orbs *serverXPOrbState,
	sc *xpTickScratch,
	viewers []xpPlayerSnap,
	hasViewers bool,
) int {
	all := s.entities.AppendAll(sc.all[:0])
	n := 0
	for i := range all {
		if all[i].TypeName == ExperienceOrbEntityTypeName && all[i].EffectiveDimension() == normDim {
			if n != i {
				all[n] = all[i]
			}
			n++
		}
	}
	sc.all = all
	if n < 2 {
		return 0
	}
	dimOrbs := all[:n]
	slices.SortFunc(dimOrbs, func(a, b world.Entity) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})

	vals := sc.mergeVals[:0]
	if cap(vals) < n {
		vals = make([]int32, n)
	} else {
		vals = vals[:n]
	}
	sc.mergeVals = vals

	removed := sc.mergeRemoved[:0]
	if cap(removed) < n {
		removed = make([]bool, n)
	} else {
		removed = removed[:n]
		clear(removed)
	}
	sc.mergeRemoved = removed

	orbs.mu.Lock()
	for i := 0; i < n; i++ {
		vals[i] = orbs.values[dimOrbs[i].ID]
	}
	orbs.mu.Unlock()

	maxDistSq := ExperienceOrbMergeRadius * ExperienceOrbMergeRadius
	mergedCount := 0
	var removeIDs [1]int32

	for i := 0; i < n; i++ {
		if removed[i] {
			continue
		}
		valA := vals[i]
		if valA <= 0 {
			continue
		}
		a := &dimOrbs[i]

		for j := i + 1; j < n; j++ {
			if removed[j] || vals[j] != valA {
				continue
			}
			b := &dimOrbs[j]
			dx := a.X - b.X
			dy := a.Y - b.Y
			dz := a.Z - b.Z
			if dx*dx+dy*dy+dz*dz > maxDistSq {
				continue
			}
			orbs.mu.Lock()
			if orbs.values[a.ID] == valA && orbs.values[b.ID] == valA {
				cntA := orbs.counts[a.ID]
				if cntA <= 0 {
					cntA = 1
				}
				cntB := orbs.counts[b.ID]
				if cntB <= 0 {
					cntB = 1
				}
				orbs.counts[a.ID] = cntA + cntB
				delete(orbs.values, b.ID)
				delete(orbs.counts, b.ID)
				delete(orbs.health, b.ID)
				orbs.activeCount.Store(int32(len(orbs.values)))
				orbs.mu.Unlock()

				removed[j] = true
				mergedCount++
				s.entities.Remove(b.ID)
				bAge := b.Age
				s.entities.Update(a.ID, func(e *world.Entity) {
					if bAge < e.Age {
						e.Age = bAge
					}
				})
				pos := b.ChunkPos()
				if hasViewers {
					broadcastXPChunkRemove(viewers, sc, normDim, pos.X, pos.Z, b.ID)
				} else {
					removeIDs[0] = b.ID
					sc.pktBuf = encodeRemoveEntitiesPacket(sc.pktBuf[:0], removeIDs[:])
					s.BroadcastDimensionChunk(normDim, pos.X, pos.Z, protocol.PlayRemoveEntities, sc.pktBuf)
				}
			} else {
				orbs.mu.Unlock()
			}
		}
	}
	return mergedCount
}

// SpawnExperienceOrb spawns a single minecraft:experience_orb entity carrying
// value XP points at (x, y, z) in the Overworld.
func (s *Server) SpawnExperienceOrb(x, y, z float64, value int32) (int32, *world.Entity) {
	return s.SpawnExperienceOrbInDimension(world.DimensionOverworld, x, y, z, value)
}

// SpawnExperienceOrbInDimension spawns a single minecraft:experience_orb entity
// carrying value XP points at (x, y, z) in dim and broadcasts its creation and
// DATA_VALUE entity metadata to nearby players.
func (s *Server) SpawnExperienceOrbInDimension(dim string, x, y, z float64, value int32) (int32, *world.Entity) {
	if s == nil || s.entities == nil || value <= 0 {
		return 0, nil
	}
	dim = world.NormalizeDimension(dim)
	typeID := ResolveEntityTypeID(ExperienceOrbEntityTypeName)
	if typeID < 0 {
		typeID = DefaultExperienceOrbTypeID
	}
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  ExperienceOrbEntityTypeName,
		Dimension: dim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	}
	id := s.entities.Add(ent)
	orbs := s.xpOrbState()
	orbs.mu.Lock()
	orbs.values[id] = value
	orbs.counts[id] = 1
	orbs.health[id] = ExperienceOrbDefaultHealth
	orbs.activeCount.Store(int32(len(orbs.values)))
	orbs.mu.Unlock()

	saved := s.entities.Get(id)
	if saved != nil {
		pos := saved.ChunkPos()
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayAddEntity, s.EncodeExperienceOrbAddEntityPacket(nil, saved))
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, PlaySetEntityDataCB, EncodeExperienceOrbDataPacket(id, value))
	}
	return id, saved
}

// SpawnExperienceOrbs splits totalXP into vanilla orb denominations and spawns
// (or merges) the resulting experience orbs at (x, y, z) in the Overworld.
func (s *Server) SpawnExperienceOrbs(x, y, z float64, totalXP int32) []int32 {
	return s.SpawnExperienceOrbsInDimension(world.DimensionOverworld, x, y, z, totalXP)
}

// SpawnExperienceOrbsInDimension splits totalXP into vanilla orb denominations
// and spawns (or merges via TryMergeExperienceOrb) the resulting experience
// orbs at (x, y, z) in dim.
func (s *Server) SpawnExperienceOrbsInDimension(dim string, x, y, z float64, totalXP int32) []int32 {
	values := SplitExperienceOrbValues(totalXP)
	if len(values) == 0 {
		return nil
	}
	ids := make([]int32, 0, len(values))
	seen := make(map[int32]bool, len(values))
	for _, val := range values {
		if mergedID, ok := s.TryMergeExperienceOrb(dim, x, y, z, val); ok {
			if !seen[mergedID] {
				seen[mergedID] = true
				ids = append(ids, mergedID)
			}
			continue
		}
		if id, _ := s.SpawnExperienceOrbInDimension(dim, x, y, z, val); id != 0 {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// ExperienceOrbValue returns the single-orb XP denomination stored for an
// experience orb entity ID, or 0 if unknown.
func (s *Server) ExperienceOrbValue(entityID int32) int32 {
	if s == nil || entityID == 0 {
		return 0
	}
	orbs := s.xpOrbState()
	orbs.mu.Lock()
	val := orbs.values[entityID]
	orbs.mu.Unlock()
	return val
}

// ExperienceOrbCount returns the merged stack count (>= 1) stored for an
// experience orb entity ID, or 0 if unknown.
func (s *Server) ExperienceOrbCount(entityID int32) int32 {
	if s == nil || entityID == 0 {
		return 0
	}
	orbs := s.xpOrbState()
	orbs.mu.Lock()
	cnt := orbs.counts[entityID]
	_, exists := orbs.values[entityID]
	orbs.mu.Unlock()
	if !exists {
		return 0
	}
	if cnt <= 0 {
		return 1
	}
	return cnt
}

// ExperienceOrbTotalXP returns the total XP (value * count) stored in an
// experience orb entity ID, or 0 if unknown.
func (s *Server) ExperienceOrbTotalXP(entityID int32) int32 {
	if s == nil || entityID == 0 {
		return 0
	}
	orbs := s.xpOrbState()
	orbs.mu.Lock()
	val := orbs.values[entityID]
	cnt := orbs.counts[entityID]
	orbs.mu.Unlock()
	if val <= 0 {
		return 0
	}
	if cnt <= 0 {
		cnt = 1
	}
	return val * cnt
}

// TickExperienceOrbs advances all active experience orbs by one server tick (50ms):
//   - Decrements PickupDelay and increments Age (despawning at 6000 ticks).
//   - Applies gravity, water/lava buoyancy, and bubble column velocity.
//   - Attracts orbs toward the nearest living non-Spectator player within 8.0 blocks
//     using vanilla ExperienceOrb acceleration (d1 = 1 - dist/8, accel = d1^2 * 0.1).
//   - Periodically merges nearby same-value orbs within 0.5 blocks.
//   - Automatically collects orbs that reach ExperienceOrbPickupRadius (1.75 blocks) of a player.
func (s *Server) TickExperienceOrbs() {
	if s == nil || s.entities == nil {
		return
	}
	v, ok := serverXPOrbs.Load(s)
	if !ok {
		return
	}
	orbs := v.(*serverXPOrbState)
	if orbs.activeCount.Load() == 0 {
		return
	}

	initXPBlockClassTable()
	sc := acquireXPTickScratch()
	defer releaseXPTickScratch(sc)

	all := s.entities.AppendAll(sc.all[:0])
	nOrbs := 0
	for i := range all {
		if all[i].TypeName == ExperienceOrbEntityTypeName {
			if nOrbs != i {
				all[nOrbs] = all[i]
			}
			nOrbs++
		}
	}
	sc.all = all
	if nOrbs == 0 {
		orbs.mu.Lock()
		if len(orbs.values) > 0 {
			clear(orbs.values)
			clear(orbs.counts)
			clear(orbs.health)
			orbs.activeCount.Store(0)
		}
		orbs.mu.Unlock()
		return
	}
	orbEnts := all[:nOrbs]

	players := s.snapshotXPPlayers(sc)
	const (
		attractMaxSq = ExperienceOrbAttractRadius * ExperienceOrbAttractRadius
		pickupMaxSq  = ExperienceOrbPickupRadius * ExperienceOrbPickupRadius
	)
	mergeDims := sc.mergeDims[:0]
	pickupPlayers := sc.pickupPlayers[:0]

	var (
		lastDim   string
		lastCache *world.Cache
		lastMinY  int
		lastMaxY  int
	)

	for i := range orbEnts {
		snap := &orbEnts[i]
		dim := snap.EffectiveDimension()
		newAge := snap.Age + 1
		if newAge >= ExperienceOrbMaxAgeTicks {
			s.entities.Remove(snap.ID)
			orbs.mu.Lock()
			delete(orbs.values, snap.ID)
			delete(orbs.counts, snap.ID)
			delete(orbs.health, snap.ID)
			orbs.activeCount.Store(int32(len(orbs.values)))
			orbs.mu.Unlock()
			pos := snap.ChunkPos()
			broadcastXPChunkRemove(players, sc, dim, pos.X, pos.Z, snap.ID)
			continue
		}
		if newAge%ExperienceOrbScanIntervalTicks == 0 && nOrbs >= 2 {
			found := false
			for _, md := range mergeDims {
				if md == dim {
					found = true
					break
				}
			}
			if !found {
				mergeDims = append(mergeDims, dim)
			}
		}

		vx := float64(snap.VelocityX) / 8000.0
		vy := float64(snap.VelocityY) / 8000.0
		vz := float64(snap.VelocityZ) / 8000.0
		nextX, nextY, nextZ := snap.X, snap.Y, snap.Z
		onGround := snap.OnGround

		if dim != lastDim {
			lastDim = dim
			lastCache = s.fastDimensionChunks(dim)
			if lastCache != nil {
				lastMinY = lastCache.MinY()
				lastMaxY = lastCache.MaxY()
			}
		}
		cache := lastCache

		bx, by, bz := int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
		inBubble := false
		inFluid := false
		var blockAt uint16
		hasBlockAt := false
		if cache != nil && by >= lastMinY && by < lastMaxY {
			blockAt = cache.GetBlock(bx, by, bz)
			hasBlockAt = true
			if blockAt != world.StateAir {
				cls := xpBlockClassTable[blockAt]
				if cls&xpBlockBubble != 0 {
					if nvx, nvy, nvz, ok := cache.BubbleColumnVelocityAt(bx, by, bz, vx, vy, vz); ok {
						vx, vy, vz = nvx, nvy, nvz
						inBubble = true
						onGround = false
					}
				} else if cls&xpBlockFluid != 0 {
					inFluid = true
					// Vanilla ExperienceOrb.setUnderwaterMovement: float gently upward.
					vy += 0.005
					if vy > 0.06 {
						vy = 0.06
					}
					vx *= 0.99
					vz *= 0.99
					onGround = false
				}
			}
		}

		// Find nearest living non-Spectator player within 8.0 blocks in the same dimension.
		nearestIdx := -1
		bestDistSq := attractMaxSq
		var bestDX, bestDY, bestDZ float64
		for pi := range players {
			p := &players[pi]
			if !p.livingNonSpec || p.dim != dim {
				continue
			}
			dx := p.x - nextX
			dy := (p.y + 0.81) - nextY
			dz := p.z - nextZ
			distSq := dx*dx + dy*dy + dz*dz
			if distSq < bestDistSq {
				bestDistSq = distSq
				nearestIdx = pi
				bestDX, bestDY, bestDZ = dx, dy, dz
			}
		}

		attracted := false
		if nearestIdx >= 0 && bestDistSq > 1e-8 {
			dist := math.Sqrt(bestDistSq)
			d1 := 1.0 - dist/ExperienceOrbAttractRadius
			if d1 > 0 {
				accel := d1 * d1 * 0.1
				vx += (bestDX / dist) * accel
				vy += (bestDY / dist) * accel
				vz += (bestDZ / dist) * accel
				attracted = true
				onGround = false
			}
		}

		hasBlockBelow1 := false
		var bb1Y int
		var bb1State uint16
		if !inBubble && !attracted && cache != nil {
			yBelow := int(math.Floor(nextY - 0.1))
			var blockBelow uint16
			if hasBlockAt && yBelow == by {
				blockBelow = blockAt
			} else {
				blockBelow = cache.GetBlock(bx, yBelow, bz)
			}
			hasBlockBelow1 = true
			bb1Y = yBelow
			bb1State = blockBelow
			if xpBlockClassTable[blockBelow]&xpBlockPassableOrWater != 0 {
				onGround = false
				if !inFluid {
					vy -= 0.03
					if vy < -0.5 {
						vy = -0.5
					}
				}
			} else {
				onGround = true
				if vy < 0 {
					vy = 0
				}
				nextY = float64(yBelow + 1)
			}
		}

		nextX += vx
		nextY += vy
		nextZ += vz
		if cache != nil {
			nxBX := int(math.Floor(nextX))
			yBelow := int(math.Floor(nextY - 0.05))
			nxBZ := int(math.Floor(nextZ))
			var blockBelow uint16
			if nxBX == bx && nxBZ == bz {
				if hasBlockBelow1 && yBelow == bb1Y {
					blockBelow = bb1State
				} else if hasBlockAt && yBelow == by {
					blockBelow = blockAt
				} else {
					blockBelow = cache.GetBlock(nxBX, yBelow, nxBZ)
				}
			} else {
				blockBelow = cache.GetBlock(nxBX, yBelow, nxBZ)
			}
			if xpBlockClassTable[blockBelow]&xpBlockPassableOrWater == 0 && nextY < float64(yBelow+1) {
				nextY = float64(yBelow + 1)
				if vy < 0 {
					vy = 0
				}
				onGround = true
			}
		}

		drag := 0.98
		if onGround {
			drag = 0.588
		}
		vx *= drag
		vy *= 0.98
		vz *= drag
		if math.Abs(vx) < 1e-4 {
			vx = 0
		}
		if math.Abs(vy) < 1e-4 {
			vy = 0
		}
		if math.Abs(vz) < 1e-4 {
			vz = 0
		}

		vxShort := clampVelocityShort(vx)
		vyShort := clampVelocityShort(vy)
		vzShort := clampVelocityShort(vz)
		moved := math.Abs(nextX-snap.X) > 1e-4 || math.Abs(nextY-snap.Y) > 1e-4 || math.Abs(nextZ-snap.Z) > 1e-4
		newPickupDelay := snap.PickupDelay
		if newPickupDelay > 0 {
			newPickupDelay--
		}
		s.entities.Update(snap.ID, func(e *world.Entity) {
			e.X, e.Y, e.Z = nextX, nextY, nextZ
			e.VelocityX, e.VelocityY, e.VelocityZ = vxShort, vyShort, vzShort
			e.OnGround = onGround
			if e.PickupDelay > 0 {
				e.PickupDelay--
			}
			newPickupDelay = e.PickupDelay
			e.Age = newAge
		})

		if moved && attracted {
			cpX := int32(int64(math.Floor(nextX)) >> 4)
			cpZ := int32(int64(math.Floor(nextZ)) >> 4)
			broadcastXPChunkMotion(players, sc, dim, cpX, cpZ, snap.ID, vx, vy, vz)
		}

		if nearestIdx >= 0 && newPickupDelay <= 0 {
			pTarget := &players[nearestIdx]
			dx := nextX - pTarget.x
			dy := nextY - pTarget.y
			dz := nextZ - pTarget.z
			if dx*dx+dz*dz <= pickupMaxSq && math.Abs(dy) <= ExperienceOrbPickupRadius {
				seen := false
				for _, pp := range pickupPlayers {
					if pp == pTarget.session {
						seen = true
						break
					}
				}
				if !seen {
					pickupPlayers = append(pickupPlayers, pTarget.session)
				}
			}
		}
	}

	sc.mergeDims = mergeDims
	sc.pickupPlayers = pickupPlayers

	if len(mergeDims) > 0 && orbs.activeCount.Load() >= 2 {
		for _, dim := range mergeDims {
			s.mergeNearbyExperienceOrbsWithScratch(dim, orbs, sc, players, true)
		}
	}
	for _, p := range pickupPlayers {
		s.PickupNearbyExperienceOrbs(p)
	}
}

// PickupNearbyExperienceOrbs checks for experience orbs within
// ExperienceOrbPickupRadius of session, collects them (including stacked merge
// counts), applies Mending priority and XP gain, broadcasts take_item_entity +
// remove_entities + experience_orb.pickup sound, and returns the total XP collected.
func (s *Server) PickupNearbyExperienceOrbs(session *PlayerSession) int32 {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0
	}
	v, ok := serverXPOrbs.Load(s)
	if !ok {
		return 0
	}
	orbs := v.(*serverXPOrbState)
	if orbs.activeCount.Load() == 0 {
		return 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0
	}
	dim := fastNormalizeDim(snap.Dimension)

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	sc := acquireXPTickScratch()
	defer releaseXPTickScratch(sc)
	nearby := s.entities.AppendInChunkRange(sc.all[:0], cx, cz, 1)
	sc.all = nearby

	var collectedTotal int32
	var pickedUpAny bool
	var removeIDs [1]int32
	for i := range nearby {
		ent := &nearby[i]
		if ent.TypeName != ExperienceOrbEntityTypeName {
			continue
		}
		if ent.EffectiveDimension() != dim {
			continue
		}
		if ent.PickupDelay > 0 {
			continue
		}
		dx := ent.X - snap.X
		dy := ent.Y - snap.Y
		dz := ent.Z - snap.Z
		if dx*dx+zcSq(dz) > ExperienceOrbPickupRadius*ExperienceOrbPickupRadius ||
			math.Abs(dy) > ExperienceOrbPickupRadius {
			continue
		}
		live := s.entities.Get(ent.ID)
		if live == nil || live.TypeName != ExperienceOrbEntityTypeName || live.EffectiveDimension() != dim {
			continue
		}
		s.entities.Remove(live.ID)

		orbs.mu.Lock()
		val := orbs.values[live.ID]
		cnt := orbs.counts[live.ID]
		delete(orbs.values, live.ID)
		delete(orbs.counts, live.ID)
		delete(orbs.health, live.ID)
		orbs.activeCount.Store(int32(len(orbs.values)))
		orbs.mu.Unlock()
		if val <= 0 {
			val = 1
		}
		if cnt <= 0 {
			cnt = 1
		}
		collectedTotal += val * cnt
		pickedUpAny = true

		pos := live.ChunkPos()
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayTakeItemEntity, EncodeTakeItemEntity(live.ID, session.EntityID, 1))
		removeIDs[0] = live.ID
		sc.pktBuf = encodeRemoveEntitiesPacket(sc.pktBuf[:0], removeIDs[:])
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayRemoveEntities, sc.pktBuf)
	}

	if pickedUpAny {
		s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.experience_orb.pickup", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.1, 0.9, 0))
	}
	if collectedTotal > 0 {
		_ = s.AddPlayerExperience(session, collectedTotal)
	}
	return collectedTotal
}

// UseExperienceBottle handles a player right-clicking with a Bottle o' Enchanting
// (minecraft:experience_bottle): consumes 1 bottle (in non-Creative), awards
// StatTypeUsed, plays minecraft:entity.experience_bottle.throw, traces projectile
// impact, broadcasts potion break particles (2002), and spawns 3..11 XP in orbs.
func (s *Server) UseExperienceBottle(session *PlayerSession, hand int32, rng *rand.Rand) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false
	}
	slot := world.HotbarContainerOffset + int(snap.SelectedSlot)
	if hand == HandOffHand {
		slot = OffHandContainerSlot
	}
	stack := session.InventorySlot(slot)
	if stack.IsEmpty() || canonicalResourceName(stack.ResolvedID()) != ExperienceBottleItemID {
		return false
	}
	if snap.GameMode != GameModeCreative {
		if !s.consumeHandItemOne(session, hand) {
			return false
		}
	}
	s.RecordItemUsed(session, ExperienceBottleItemID, 1)

	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.experience_bottle.throw", SoundSourceNeutral, snap.X, snap.Y+1.5, snap.Z, 0.5, 0.4, 0))
	s.EmitVibration(VibrationEvent{
		Dimension:     dim,
		Type:          GameEventProjectileShoot,
		X:             snap.X,
		Y:             snap.Y + 1.5,
		Z:             snap.Z,
		Player:        session,
		Sneaking:      session.IsSneaking(),
		BlockOrItemID: ExperienceBottleItemID,
	})

	yawRad := -float64(snap.Yaw) * (math.Pi / 180.0)
	pitchRad := -float64(snap.Pitch) * (math.Pi / 180.0)
	dirX := math.Sin(yawRad) * math.Cos(pitchRad)
	dirY := math.Sin(pitchRad)
	dirZ := math.Cos(yawRad) * math.Cos(pitchRad)

	hitX, hitY, hitZ := snap.X+dirX*2.0, snap.Y+1.5+dirY*2.0, snap.Z+dirZ*2.0
	if cache := s.DimensionChunks(dim); cache != nil {
		for step := 0.5; step <= 8.0; step += 0.5 {
			tx := snap.X + dirX*step
			ty := snap.Y + 1.5 + dirY*step - 0.03*step*step
			tz := snap.Z + dirZ*step
			bx, by, bz := int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))
			if by < world.MinY || by >= world.MinY+world.WorldHeight {
				break
			}
			if !isPassableBlock(cache.GetBlock(bx, by, bz)) {
				hitX, hitY, hitZ = tx, ty, tz
				break
			}
			hitX, hitY, hitZ = tx, ty, tz
		}
	}

	xp := int32(7)
	if rng != nil {
		xp = ExperienceBottleMinXP + int32(rng.Intn(5)+rng.Intn(5))
	}
	hbx, hby, hbz := int(math.Floor(hitX)), int(math.Floor(hitY)), int(math.Floor(hitZ))
	s.BroadcastDimensionChunk(dim, int32(hbx>>4), int32(hbz>>4), PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventParticlesSpellPotionBreak, hbx, hby, hbz, DefaultPotionWaterColorRGB, false))
	s.SpawnExperienceOrbsInDimension(dim, hitX, hitY+0.25, hitZ, xp)
	return true
}

// EncodeExperienceOrbAddEntityPacket encodes a clientbound add_entity (0x01)
// packet for a minecraft:experience_orb entity, setting the trailing Data
// VarInt field to the orb's XP value.
func (s *Server) EncodeExperienceOrbAddEntityPacket(dst []byte, e *world.Entity) []byte {
	var val int32 = 1
	if s != nil && e != nil {
		if v := s.ExperienceOrbValue(e.ID); v > 0 {
			val = v
		}
	}
	dst = protocol.AppendVarInt(dst, e.ID)
	dst = append(dst, e.UUID[:]...)
	dst = protocol.AppendVarInt(dst, int32(e.TypeID))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.X))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Z))
	if e.VelocityX == 0 && e.VelocityY == 0 && e.VelocityZ == 0 {
		dst = append(dst, 0)
	} else {
		var w protocol.Writer
		w.LPVec3(
			float64(e.VelocityX)/8000.0,
			float64(e.VelocityY)/8000.0,
			float64(e.VelocityZ)/8000.0,
		)
		dst = append(dst, w.Bytes()...)
	}
	dst = append(dst,
		encodeAngleByte(e.Pitch),
		encodeAngleByte(e.Yaw),
		encodeAngleByte(e.HeadYaw),
	)
	dst = protocol.AppendVarInt(dst, val)
	return dst
}

// EncodeExperienceOrbDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// setting an experience orb's DATA_VALUE (index 8, INT serializer = 1).
func EncodeExperienceOrbDataPacket(entityID, value int32) []byte {
	if value <= 0 {
		value = 1
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataExperienceOrbValueID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(value)
	w.Byte(0xFF)
	return w.Bytes()
}

// ExperienceOrbEntityDataPacket returns the ClientboundSetEntityDataPacket
// payload for entityID if it is an active experience orb.
func (s *Server) ExperienceOrbEntityDataPacket(entityID int32) []byte {
	val := s.ExperienceOrbValue(entityID)
	if val <= 0 {
		return nil
	}
	return EncodeExperienceOrbDataPacket(entityID, val)
}

func zcSq(v float64) float64 {
	return v * v
}
