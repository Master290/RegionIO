package server

import (
	"math"
	"math/rand"
	"sync"

	"regionio/internal/world"
)

// Mob entity type identifiers and AI parameters.
const (
	MobTypeZombie = "minecraft:zombie"
	MobTypePig    = "minecraft:pig"

	// Movement speeds in blocks per game tick (20 TPS).
	ZombieChaseSpeed  = 0.15
	ZombieWanderSpeed = 0.08
	PigWanderSpeed    = 0.09

	// Hostile zombie detection and melee combat parameters.
	ZombieAggroRange          = 32.0
	ZombieAttackReach         = 1.8
	ZombieAttackVerticalReach = 2.0
	ZombieAttackStopDist      = 1.1
	ZombieAttackDamage        = float32(3.0)
	ZombieAttackCooldownTicks = 20

	// Passive/idle wandering parameters.
	WanderRadius        = 8
	WanderMinMoveTicks  = 40
	WanderMaxMoveTicks  = 120
	WanderMinIdleTicks  = 20
	WanderMaxIdleTicks  = 80
	WanderGoalReachDist = 0.6

	// Pathfinding bounds.
	MaxPathSearchNodes      = 128
	MaxPathWaypoints        = 32
	PathRepathIntervalTicks = 10
	MaxStepDownBlocks       = 3
	waypointAdvanceDist     = 0.25
)

type mobBehaviorState uint8

const (
	mobStateIdle mobBehaviorState = iota
	mobStateWander
	mobStateChase
)

// PathNode represents a 3D block coordinate on a mob's navigation path (where Y
// is the feet-level block Y, one block above the supporting floor).
type PathNode struct {
	X, Y, Z int
}

type mobMemory struct {
	state                  mobBehaviorState
	stateTicks             int
	goalX                  float64
	goalY                  float64
	goalZ                  float64
	waypoints              []PathNode
	waypointIdx            int
	cachedPath             MobPath
	repathCooldown         int
	attackCooldown         int
	leapCooldown           int
	creeperFuseTicks       int
	creeperSwellDir        int8
	creeperIgnited         bool
	creeperMaxSwell        int
	creeperExplosionRadius int
	creeperCustomRadiusSet bool
	provoked               bool
	panicTicks             int
	panicSourceX           float64
	panicSourceZ           float64
	hasPanicSource         bool
	inLoveTicks            int
	breedCooldown          int
	ageTicks               int
	loveCause              *PlayerSession
	eggTimer               int
	sheared                bool
	woolRegrowTimer        int
	seenTick               uint64
	healthInit             bool
	health                 float32
	lastHealth             float32
	// Physics, drowning, and environmental hazard state.
	fallDistance       float64
	pendingFallDamage  float32
	airInit            bool
	airSupply          int
	drownTickTimer     int
	hazardHurtCooldown int
	fireBurnTimer      int
	voidTickTimer      int
	lastEnvX           float64
	lastEnvY           float64
	lastEnvZ           float64
	hasLastEnvPos      bool
	petPathOverride    bool
	petOverrideX       float64
	petOverrideY       float64
	petOverrideZ       float64
	petOverrideYaw     float32
}

type playerTarget struct {
	session       *PlayerSession
	uuid          [16]byte
	dim           string
	x, y, z       float64
	gameMode      uint8
	health        float32
	heldItemID    string
	offhandItemID string
}

// IsHostileMob reports whether typeName is a hostile mob that chases and
// attacks (or explodes near) players.
func IsHostileMob(typeName string) bool {
	switch typeName {
	case MobTypeZombie, MobTypeSkeleton, MobTypeBogged, MobTypeCreeper, MobTypeSpider, MobTypeCaveSpider, MobTypePhantom, MobTypeBreeze,
		MobTypeBlaze, MobTypeGhast, MobTypeMagmaCube, MobTypeSlime:
		return true
	default:
		return false
	}
}

// IsPassiveMob reports whether typeName is a passive wandering mob or animal.
func IsPassiveMob(typeName string) bool {
	switch typeName {
	case MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken, MobTypeVillager, MobTypeWanderingTrader,
		MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeLlama, MobTypeTraderLlama,
		MobTypeSniffer, MobTypeArmadillo, MobTypeCamel,
		MobTypeAllay, MobTypeFrog, MobTypeTadpole, MobTypeAxolotl, MobTypeGoat, MobTypeBee:
		return true
	default:
		return false
	}
}

func (s *Server) appendPlayerTargets(dst []playerTarget) []playerTarget {
	s.playersMu.RLock()
	for _, session := range s.players {
		if session == nil || !session.IsJoined() || session.IsDead() {
			continue
		}
		session.mu.RLock()
		pos := session.position
		gm := session.gameMode
		hp := session.health
		uuid := session.Profile.UUID
		sel := int(session.selectedSlot)
		if sel < 0 || sel >= world.HotbarSlotCount {
			sel = 0
		}
		held := session.inventory[world.HotbarContainerOffset+sel]
		if held.IsEmpty() {
			held = session.inventory[sel]
		}
		offhand := session.inventory[world.PlayerInventorySlots-1]
		session.mu.RUnlock()
		dim := world.NormalizeDimension(session.Dimension())
		if hp <= 0 || gm == GameModeSpectator {
			continue
		}
		var heldID, offhandID string
		if !held.IsEmpty() {
			heldID = held.ResolvedID()
		}
		if !offhand.IsEmpty() {
			offhandID = offhand.ResolvedID()
		}
		dst = append(dst, playerTarget{
			session:       session,
			uuid:          uuid,
			dim:           dim,
			x:             pos[0],
			y:             pos[1],
			z:             pos[2],
			gameMode:      gm,
			health:        hp,
			heldItemID:    heldID,
			offhandItemID: offhandID,
		})
	}
	s.playersMu.RUnlock()
	return dst
}

// selectZombieTarget finds the nearest valid player within ZombieAggroRange.
// Survival and Adventure players take priority over Creative players; dead and
// Spectator players are ignored.
func selectZombieTarget(targets []playerTarget, x, y, z float64) (playerTarget, bool) {
	maxDistSq := ZombieAggroRange * ZombieAggroRange
	bestSurvivalIdx := -1
	bestSurvivalDistSq := maxDistSq
	bestFallbackIdx := -1
	bestFallbackDistSq := maxDistSq

	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq > maxDistSq {
			continue
		}
		if pt.gameMode == GameModeSurvival || pt.gameMode == GameModeAdventure {
			if bestSurvivalIdx < 0 || distSq < bestSurvivalDistSq {
				bestSurvivalIdx = i
				bestSurvivalDistSq = distSq
			}
		} else if bestFallbackIdx < 0 || distSq < bestFallbackDistSq {
			bestFallbackIdx = i
			bestFallbackDistSq = distSq
		}
	}
	if bestSurvivalIdx >= 0 {
		return targets[bestSurvivalIdx], true
	}
	if bestFallbackIdx >= 0 {
		return targets[bestFallbackIdx], true
	}
	return playerTarget{}, false
}

func isPassableBlock(state uint16) bool {
	if state == world.StateAir || state == world.StateSnow {
		return true
	}
	return world.IsInstantBreakBlock(state)
}

func isHazardBlock(state uint16) bool {
	return state == world.StateWater || state == world.StateLava || state == world.StatePowderSnow
}

func isSolidGroundBlock(state uint16) bool {
	return !isPassableBlock(state) && !isHazardBlock(state)
}

// blockReader reads block states for the walkability helpers. With a nil memo
// it reads straight through to the chunk cache; FindPath attaches a per-call
// memo so the many overlapping neighbour probes of one search read each block
// once instead of re-entering the cache for every probe.
type blockReader struct {
	chunks *world.Cache
	memo   *blockMemo
}

func (r blockReader) get(x, y, z int) uint16 {
	if r.memo != nil {
		return r.memo.get(r.chunks, x, y, z)
	}
	return r.chunks.GetBlock(x, y, z)
}

func isColumnPassableAt(chunks *world.Cache, x, feetY, z int) bool {
	return isColumnPassableAtR(blockReader{chunks: chunks}, x, feetY, z)
}

func isColumnPassableAtR(r blockReader, x, feetY, z int) bool {
	if r.chunks == nil {
		return true
	}
	return isPassableBlock(r.get(x, feetY, z)) &&
		isPassableBlock(r.get(x, feetY+1, z))
}

// resolveStepY determines the resulting feet-level Y when a mob at (fromX, fromY, fromZ)
// steps into neighbor column (toX, toZ). It allows walking at the same height,
// stepping down up to maxDrop blocks onto solid non-hazard ground, or stepping
// up 1 block when head clearance permits.
func resolveStepY(chunks *world.Cache, fromX, fromY, fromZ, toX, toZ, maxDrop int) (int, bool) {
	return resolveStepYR(blockReader{chunks: chunks}, fromX, fromY, fromZ, toX, toZ, maxDrop)
}

func resolveStepYR(r blockReader, fromX, fromY, fromZ, toX, toZ, maxDrop int) (int, bool) {
	if r.chunks == nil {
		return fromY, true
	}
	if fromY <= world.MinY+1 || fromY >= world.MinY+world.WorldHeight-2 {
		return 0, false
	}

	// 1. Same height or step-down into (toX, toZ).
	if isColumnPassableAtR(r, toX, fromY, toZ) {
		for drop := 0; drop <= maxDrop; drop++ {
			candFeetY := fromY - drop
			if candFeetY <= world.MinY+1 {
				break
			}
			if drop > 0 && !isPassableBlock(r.get(toX, candFeetY, toZ)) {
				break
			}
			floorState := r.get(toX, candFeetY-1, toZ)
			if isHazardBlock(floorState) {
				return 0, false
			}
			if isSolidGroundBlock(floorState) {
				return candFeetY, true
			}
		}
		return 0, false
	}

	// 2. Step-up 1 block onto (toX, fromY+1, toZ).
	stepBlock := r.get(toX, fromY, toZ)
	if isSolidGroundBlock(stepBlock) {
		if isPassableBlock(r.get(fromX, fromY+2, fromZ)) &&
			isColumnPassableAtR(r, toX, fromY+1, toZ) {
			return fromY + 1, true
		}
	}

	return 0, false
}

// canStepBetween checks whether a mob can move directly between adjacent block
// columns (fromX, fromZ) and (toX, toZ). Diagonal moves require both shared
// cardinal columns to be passable and supported so mobs never clip corners.
func canStepBetween(chunks *world.Cache, fromX, fromY, fromZ, toX, toZ int) (int, bool) {
	return canStepBetweenR(blockReader{chunks: chunks}, fromX, fromY, fromZ, toX, toZ)
}

func canStepBetweenR(r blockReader, fromX, fromY, fromZ, toX, toZ int) (int, bool) {
	nextY, ok := resolveStepYR(r, fromX, fromY, fromZ, toX, toZ, MaxStepDownBlocks)
	if !ok {
		return 0, false
	}
	dx := toX - fromX
	dz := toZ - fromZ
	if dx != 0 && dz != 0 {
		// Disallow diagonal step-up so 1-block ledges are climbed cardinally.
		if nextY > fromY {
			return 0, false
		}
		if !isColumnPassableAtR(r, fromX+dx, fromY, fromZ) ||
			!isColumnPassableAtR(r, fromX, fromY, fromZ+dz) {
			return 0, false
		}
		if _, ok1 := resolveStepYR(r, fromX, fromY, fromZ, fromX+dx, fromZ, MaxStepDownBlocks); !ok1 {
			return 0, false
		}
		if _, ok2 := resolveStepYR(r, fromX, fromY, fromZ, fromX, fromZ+dz, MaxStepDownBlocks); !ok2 {
			return 0, false
		}
	}
	return nextY, true
}

// hasDirectWalkableLine checks whether the straight line in XZ from
// (startX, startZ) at feetY to (goalX, goalZ) is unobstructed and walkable.
func hasDirectWalkableLine(chunks *world.Cache, startX float64, feetY int, startZ, goalX, goalZ float64) bool {
	if chunks == nil {
		return true
	}
	dx := goalX - startX
	dz := goalZ - startZ
	dist := math.Hypot(dx, dz)
	if dist < 1e-4 {
		return true
	}
	if dist > 16.0 {
		return false
	}
	steps := int(math.Ceil(dist / 0.25))
	if steps < 1 {
		steps = 1
	}
	curBX := int(math.Floor(startX))
	curBZ := int(math.Floor(startZ))
	curY := feetY

	for i := 1; i <= steps; i++ {
		frac := float64(i) / float64(steps)
		px := startX + dx*frac
		pz := startZ + dz*frac
		nbx := int(math.Floor(px))
		nbz := int(math.Floor(pz))
		if nbx == curBX && nbz == curBZ {
			continue
		}
		ny, ok := canStepBetween(chunks, curBX, curY, curBZ, nbx, nbz)
		if !ok {
			return false
		}
		curBX = nbx
		curBZ = nbz
		curY = ny
	}
	return true
}

type astarNode struct {
	x, y, z int
	g, f, h float64
	parent  int
	closed  bool
}

var neighborDirs = [8][3]int{
	{1, 0, 0},
	{-1, 0, 0},
	{0, 0, 1},
	{0, 0, -1},
	{1, 0, 1},
	{1, 0, -1},
	{-1, 0, 1},
	{-1, 0, -1},
}

func pathHeuristic(x, y, z, gx, gy, gz int) float64 {
	dx := math.Abs(float64(gx - x))
	dz := math.Abs(float64(gz - z))
	dy := math.Abs(float64(gy - y))
	minXZ := dx
	maxXZ := dz
	if dz < dx {
		minXZ = dz
		maxXZ = dx
	}
	return (maxXZ - minXZ) + minXZ*math.Sqrt2 + dy*0.5
}

const (
	// blockMemoSlots is the (power-of-two) size of the per-search block-state
	// memo. At most half of it is ever filled; once full, lookups simply read
	// through to the chunk cache again, so the memo never changes a result.
	blockMemoSlots = 4096
	blockMemoMask  = blockMemoSlots - 1

	// Scratch buffers that grew beyond these capacities (only possible with an
	// unusually large maxNodes) are dropped instead of being pooled.
	pathPoolMaxNodes = 2048
	pathPoolMaxOpen  = 8192
	pathPoolMaxTable = 8192
)

type blockMemoSlot struct {
	x, y, z int32
	gen     uint32
	state   uint16
}

// blockMemo memoizes chunk-cache block reads for the duration of one FindPath
// search. Slots are invalidated by bumping gen rather than by clearing the
// table, so reuse costs O(1); the table is cleared outright only if the
// generation counter wraps.
type blockMemo struct {
	slots [blockMemoSlots]blockMemoSlot
	gen   uint32
	count int
}

func (m *blockMemo) reset() {
	m.gen++
	m.count = 0
	if m.gen == 0 {
		clear(m.slots[:])
		m.gen = 1
	}
}

func (m *blockMemo) get(chunks *world.Cache, x, y, z int) uint16 {
	x32, y32, z32 := int32(x), int32(y), int32(z)
	if int(x32) != x || int(y32) != y || int(z32) != z {
		return chunks.GetBlock(x, y, z)
	}
	h := uint64(uint32(x32))*0x9E3779B97F4A7C15 ^ uint64(uint32(y32))*0xC2B2AE3D27D4EB4F ^ uint64(uint32(z32))*0x165667B19E3779F9
	pos := uint32(h^(h>>32)) & blockMemoMask
	for {
		slot := &m.slots[pos]
		if slot.gen != m.gen {
			state := chunks.GetBlock(x, y, z)
			if m.count < blockMemoSlots/2 {
				*slot = blockMemoSlot{x: x32, y: y32, z: z32, gen: m.gen, state: state}
				m.count++
			}
			return state
		}
		if slot.x == x32 && slot.y == y32 && slot.z == z32 {
			return slot.state
		}
		pos = (pos + 1) & blockMemoMask
	}
}

// openEntry is one binary-heap record in the A* open set. The heap orders by
// (f, idx) so ties pop the lowest node index first, exactly like the linear
// "first node with the strictly smallest f" scan it replaces.
type openEntry struct {
	f   float64
	idx int32
}

func openLess(a, b openEntry) bool {
	return a.f < b.f || (a.f == b.f && a.idx < b.idx)
}

// pathScratch holds every reusable buffer of one A* search. Instances are
// owned by exactly one FindPath call at a time (sync.Pool hands out unique
// ownership), so no locking is needed.
type pathScratch struct {
	nodes []astarNode
	open  []openEntry
	// table is an open-addressing hash from (x, y, z) to node index + 1
	// (0 = empty). tab is the active power-of-two prefix; it is all zero
	// between searches.
	table    []int32
	tab      []int32
	tabMask  uint32
	tabInUse bool
	memo     blockMemo
}

var pathScratchPool = sync.Pool{New: func() any { return new(pathScratch) }}

func acquirePathScratch(maxNodes int) *pathScratch {
	s := pathScratchPool.Get().(*pathScratch)
	nodeCap := maxNodes * 2
	if cap(s.nodes) < nodeCap {
		s.nodes = make([]astarNode, 0, nodeCap)
	}
	size := 16
	for size < nodeCap*2 {
		size <<= 1
	}
	if len(s.table) < size {
		s.table = make([]int32, size)
	}
	s.tab = s.table[:size]
	s.tabMask = uint32(size - 1)
	s.tabInUse = true
	s.memo.reset()
	return s
}

func (s *pathScratch) release() {
	if s.tabInUse {
		clear(s.tab)
		s.tabInUse = false
	}
	s.tab = nil
	clear(s.nodes[:cap(s.nodes)][:len(s.nodes)])
	s.nodes = s.nodes[:0]
	s.open = s.open[:0]
	if cap(s.nodes) > pathPoolMaxNodes || cap(s.open) > pathPoolMaxOpen || len(s.table) > pathPoolMaxTable {
		return
	}
	pathScratchPool.Put(s)
}

func tabHash(x, y, z int) uint32 {
	h := uint64(int64(x))*0x9E3779B97F4A7C15 ^ uint64(int64(y))*0xC2B2AE3D27D4EB4F ^ uint64(int64(z))*0x165667B19E3779F9
	return uint32(h ^ (h >> 32))
}

// lookup returns the table slot for (x, y, z) and the node index stored there,
// or -1 when the position has not been discovered yet (slot is then the empty
// slot to insert into).
func (s *pathScratch) lookup(x, y, z int) (slot uint32, idx int) {
	slot = tabHash(x, y, z) & s.tabMask
	for {
		v := s.tab[slot]
		if v == 0 {
			return slot, -1
		}
		n := &s.nodes[v-1]
		if n.x == x && n.y == y && n.z == z {
			return slot, int(v - 1)
		}
		slot = (slot + 1) & s.tabMask
	}
}

func (s *pathScratch) pushOpen(e openEntry) {
	s.open = append(s.open, e)
	i := len(s.open) - 1
	for i > 0 {
		parent := (i - 1) / 2
		if !openLess(s.open[i], s.open[parent]) {
			break
		}
		s.open[i], s.open[parent] = s.open[parent], s.open[i]
		i = parent
	}
}

func (s *pathScratch) popOpen() openEntry {
	top := s.open[0]
	last := len(s.open) - 1
	s.open[0] = s.open[last]
	s.open = s.open[:last]
	i := 0
	for {
		l := 2*i + 1
		if l >= last {
			break
		}
		m := l
		if r := l + 1; r < last && openLess(s.open[r], s.open[l]) {
			m = r
		}
		if !openLess(s.open[m], s.open[i]) {
			break
		}
		s.open[i], s.open[m] = s.open[m], s.open[i]
		i = m
	}
	return top
}

// FindPath computes a bounded A* path of block coordinates from
// (startX, startY, startZ) toward (goalX, goalY, goalZ). If the exact goal is
// unreachable within maxNodes expansions, FindPath returns the path to the
// closest reachable node that makes progress toward the goal.
func FindPath(chunks *world.Cache, startX, startY, startZ, goalX, goalY, goalZ, maxNodes int) []PathNode {
	if startX == goalX && startZ == goalZ {
		return nil
	}
	if maxNodes <= 0 {
		maxNodes = MaxPathSearchNodes
	}

	s := acquirePathScratch(maxNodes)
	defer s.release()
	reader := blockReader{chunks: chunks}
	if chunks != nil {
		reader.memo = &s.memo
	}

	startH := pathHeuristic(startX, startY, startZ, goalX, goalY, goalZ)
	s.nodes = append(s.nodes, astarNode{
		x:      startX,
		y:      startY,
		z:      startZ,
		g:      0,
		h:      startH,
		f:      startH,
		parent: -1,
	})
	startSlot, _ := s.lookup(startX, startY, startZ)
	s.tab[startSlot] = 1
	s.pushOpen(openEntry{f: startH, idx: 0})

	bestIdx := 0
	bestH := startH
	expanded := 0

	for expanded < maxNodes {
		// Pop the open node with the smallest (f, index). Entries made stale
		// by a later f improvement (or by closing the node) are skipped.
		currIdx := -1
		for len(s.open) > 0 {
			e := s.popOpen()
			n := &s.nodes[e.idx]
			if n.closed || e.f != n.f {
				continue
			}
			currIdx = int(e.idx)
			break
		}
		if currIdx < 0 {
			break
		}

		curr := s.nodes[currIdx]
		s.nodes[currIdx].closed = true
		expanded++

		if curr.h < bestH-1e-4 {
			bestH = curr.h
			bestIdx = currIdx
		}
		if curr.x == goalX && curr.z == goalZ {
			bestIdx = currIdx
			break
		}

		for _, dir := range neighborDirs {
			nx := curr.x + dir[0]
			nz := curr.z + dir[2]
			ny, ok := canStepBetweenR(reader, curr.x, curr.y, curr.z, nx, nz)
			if !ok {
				continue
			}

			stepCost := 1.0
			if dir[0] != 0 && dir[2] != 0 {
				stepCost = math.Sqrt2
			}
			if ny != curr.y {
				stepCost += 0.5
			}
			tentativeG := curr.g + stepCost

			slot, existingIdx := s.lookup(nx, ny, nz)
			if existingIdx >= 0 {
				n := &s.nodes[existingIdx]
				if !n.closed && tentativeG < n.g {
					n.g = tentativeG
					n.f = tentativeG + n.h
					n.parent = currIdx
					s.pushOpen(openEntry{f: n.f, idx: int32(existingIdx)})
				}
				continue
			}
			if len(s.nodes) >= maxNodes*2 {
				continue
			}
			h := pathHeuristic(nx, ny, nz, goalX, goalY, goalZ)
			newIdx := len(s.nodes)
			s.nodes = append(s.nodes, astarNode{
				x:      nx,
				y:      ny,
				z:      nz,
				g:      tentativeG,
				h:      h,
				f:      tentativeG + h,
				parent: currIdx,
			})
			s.tab[slot] = int32(newIdx + 1)
			s.pushOpen(openEntry{f: tentativeG + h, idx: int32(newIdx)})
		}
	}

	if bestIdx == 0 {
		return nil
	}

	n := 0
	for idx := bestIdx; idx > 0 && n < MaxPathWaypoints; idx = s.nodes[idx].parent {
		n++
	}
	out := make([]PathNode, n)
	i := n - 1
	for idx := bestIdx; i >= 0; idx = s.nodes[idx].parent {
		nd := &s.nodes[idx]
		out[i] = PathNode{X: nd.x, Y: nd.y, Z: nd.z}
		i--
	}
	return out
}

func (t *EntityTracker) mobStateFor(id int32, tickID uint64) *mobMemory {
	if t.mobStates == nil {
		t.mobStates = make(map[int32]*mobMemory)
	}
	st := t.mobStates[id]
	if st == nil {
		st = &mobMemory{}
		t.mobStates[id] = st
	}
	st.seenTick = tickID
	return st
}

func (t *EntityTracker) pruneMobStates(tickID uint64) {
	for id, st := range t.mobStates {
		if st.seenTick != tickID {
			delete(t.mobStates, id)
		}
	}
}

func yawToward(dx, dz float64) float32 {
	return float32(math.Atan2(-dx, dz) * (180.0 / math.Pi))
}

// moveMobToward advances a mob from (curX, curY, curZ) toward (targetX, targetY, targetZ)
// at speed, using direct line-of-sight movement when clear and A* waypoints when
// obstructed.
func moveMobToward(
	chunks *world.Cache,
	mem *mobMemory,
	curX float64,
	curY int,
	curZ float64,
	targetX float64,
	targetY int,
	targetZ float64,
	speed float64,
	stopDist float64,
) (nextX, nextY, nextZ float64, nextYaw float32, moved bool) {
	nextX = curX
	nextY = float64(curY)
	nextZ = curZ

	dxGoal := targetX - curX
	dzGoal := targetZ - curZ
	distGoal := math.Hypot(dxGoal, dzGoal)
	if distGoal > 1e-4 {
		nextYaw = yawToward(dxGoal, dzGoal)
	}
	if distGoal <= stopDist || speed <= 0 {
		return nextX, nextY, nextZ, nextYaw, false
	}

	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))
	goalBX := int(math.Floor(targetX))
	goalBZ := int(math.Floor(targetZ))

	var steerX, steerZ float64
	if hasDirectWalkableLine(chunks, curX, curY, curZ, targetX, targetZ) {
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
		steerX = targetX
		steerZ = targetZ
	} else {
		needRepath := mem.repathCooldown <= 0 ||
			mem.waypointIdx >= len(mem.waypoints) ||
			math.Hypot(targetX-mem.goalX, targetZ-mem.goalZ) > 1.5
		if needRepath {
			mem.waypoints = FindPath(chunks, curBX, curY, curBZ, goalBX, targetY, goalBZ, MaxPathSearchNodes)
			mem.waypointIdx = 0
			mem.goalX = targetX
			mem.goalY = float64(targetY)
			mem.goalZ = targetZ
			mem.repathCooldown = PathRepathIntervalTicks
		}

		for mem.waypointIdx < len(mem.waypoints) {
			wp := mem.waypoints[mem.waypointIdx]
			wpX := float64(wp.X) + 0.5
			wpZ := float64(wp.Z) + 0.5
			if mem.waypointIdx < len(mem.waypoints)-1 && math.Hypot(wpX-curX, wpZ-curZ) <= waypointAdvanceDist {
				mem.waypointIdx++
				continue
			}
			break
		}

		if mem.waypointIdx < len(mem.waypoints) {
			wp := mem.waypoints[mem.waypointIdx]
			if mem.waypointIdx == len(mem.waypoints)-1 && wp.X == goalBX && wp.Z == goalBZ {
				steerX = targetX
				steerZ = targetZ
			} else {
				steerX = float64(wp.X) + 0.5
				steerZ = float64(wp.Z) + 0.5
			}
		} else {
			return nextX, nextY, nextZ, nextYaw, false
		}
	}

	dx := steerX - curX
	dz := steerZ - curZ
	dist := math.Hypot(dx, dz)
	if dist <= 1e-4 {
		return nextX, nextY, nextZ, nextYaw, false
	}

	step := speed
	if dist < step {
		step = dist
	}
	if distGoal-stopDist < step && steerX == targetX && steerZ == targetZ {
		step = distGoal - stopDist
	}
	if step <= 1e-4 {
		return nextX, nextY, nextZ, nextYaw, false
	}

	stepX := (dx / dist) * step
	stepZ := (dz / dist) * step
	nextYaw = yawToward(dx, dz)

	if nx, ny, nz, ok := tryApplyHorizontalStep(chunks, curX, curY, curZ, curX+stepX, curZ+stepZ); ok {
		return nx, float64(ny), nz, nextYaw, true
	}
	// Axis-aligned wall-slide fallback if diagonal movement hit an obstacle edge.
	if math.Abs(stepX) > 1e-4 {
		if nx, ny, nz, ok := tryApplyHorizontalStep(chunks, curX, curY, curZ, curX+stepX, curZ); ok {
			mem.repathCooldown = 0
			return nx, float64(ny), nz, nextYaw, true
		}
	}
	if math.Abs(stepZ) > 1e-4 {
		if nx, ny, nz, ok := tryApplyHorizontalStep(chunks, curX, curY, curZ, curX, curZ+stepZ); ok {
			mem.repathCooldown = 0
			return nx, float64(ny), nz, nextYaw, true
		}
	}

	mem.repathCooldown = 0
	return nextX, nextY, nextZ, nextYaw, false
}

func tryApplyHorizontalStep(chunks *world.Cache, curX float64, curY int, curZ, candX, candZ float64) (float64, int, float64, bool) {
	if chunks == nil {
		return candX, curY, candZ, true
	}
	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))
	candBX := int(math.Floor(candX))
	candBZ := int(math.Floor(candZ))
	if candBX == curBX && candBZ == curBZ {
		return candX, curY, candZ, true
	}
	ny, ok := canStepBetween(chunks, curBX, curY, curBZ, candBX, candBZ)
	if !ok {
		return curX, curY, curZ, false
	}
	return candX, ny, candZ, true
}

func pickWanderGoal(chunks *world.Cache, rng *rand.Rand, curX float64, curY int, curZ float64) (goalX float64, goalY int, goalZ float64, ok bool) {
	if rng == nil {
		return 0, 0, 0, false
	}
	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))

	for attempt := 0; attempt < 8; attempt++ {
		dx := rng.Intn(2*WanderRadius+1) - WanderRadius
		dz := rng.Intn(2*WanderRadius+1) - WanderRadius
		if dx == 0 && dz == 0 {
			dx = 1
		}
		tx := curBX + dx
		tz := curBZ + dz
		if chunks == nil {
			return float64(tx) + 0.5, curY, float64(tz) + 0.5, true
		}
		if ny, valid := findWalkableColumnNearY(chunks, tx, curY, tz); valid {
			return float64(tx) + 0.5, ny, float64(tz) + 0.5, true
		}
	}
	return 0, 0, 0, false
}

func findWalkableColumnNearY(chunks *world.Cache, bx, refY, bz int) (int, bool) {
	for dy := 2; dy >= -MaxStepDownBlocks; dy-- {
		feetY := refY + dy
		if feetY <= world.MinY+1 || feetY >= world.MinY+world.WorldHeight-2 {
			continue
		}
		floor := chunks.GetBlock(bx, feetY-1, bz)
		if !isSolidGroundBlock(floor) {
			continue
		}
		if isColumnPassableAt(chunks, bx, feetY, bz) {
			return feetY, true
		}
	}
	return 0, false
}

func stepWanderAI(
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	curX float64,
	curY int,
	curZ float64,
	curYaw float32,
	speed float64,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	nextX = curX
	nextY = float64(curY)
	nextZ = curZ
	nextYaw = curYaw

	if rng == nil {
		return nextX, nextY, nextZ, nextYaw
	}

	if mem.state == mobStateChase {
		mem.state = mobStateIdle
		mem.stateTicks = 0
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
	}

	if mem.state == mobStateIdle {
		if mem.stateTicks > 0 {
			mem.stateTicks--
			return nextX, nextY, nextZ, nextYaw
		}
		gx, gy, gz, ok := pickWanderGoal(chunks, rng, curX, curY, curZ)
		if !ok {
			mem.stateTicks = WanderMinIdleTicks
			return nextX, nextY, nextZ, nextYaw
		}
		mem.state = mobStateWander
		mem.stateTicks = WanderMinMoveTicks + rng.Intn(WanderMaxMoveTicks-WanderMinMoveTicks+1)
		mem.goalX = gx
		mem.goalY = float64(gy)
		mem.goalZ = gz
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
		mem.repathCooldown = 0
	}

	mem.stateTicks--
	nx, ny, nz, yaw, moved := moveMobToward(
		chunks,
		mem,
		curX,
		curY,
		curZ,
		mem.goalX,
		int(mem.goalY),
		mem.goalZ,
		speed,
		0.1,
	)
	if moved {
		nextX, nextY, nextZ, nextYaw = nx, ny, nz, yaw
	}
	if !moved || mem.stateTicks <= 0 || math.Hypot(mem.goalX-nextX, mem.goalZ-nextZ) <= WanderGoalReachDist {
		mem.state = mobStateIdle
		mem.stateTicks = WanderMinIdleTicks + rng.Intn(WanderMaxIdleTicks-WanderMinIdleTicks+1)
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
	}
	return nextX, nextY, nextZ, nextYaw
}

func stepHostileZombieAI(
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	curX float64,
	curY int,
	curZ float64,
	curYaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession) {
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	target, hasTarget := selectZombieTarget(targets, curX, float64(curY), curZ)
	if !hasTarget {
		nx, ny, nz, yaw := stepWanderAI(chunks, rng, mem, curX, curY, curZ, curYaw, ZombieWanderSpeed)
		return nx, ny, nz, yaw, nil
	}

	mem.state = mobStateChase
	targetFeetY := int(math.Floor(target.y + 0.01))
	nextX, nextY, nextZ, nextYaw, _ = moveMobToward(
		chunks,
		mem,
		curX,
		curY,
		curZ,
		target.x,
		targetFeetY,
		target.z,
		ZombieChaseSpeed,
		ZombieAttackStopDist,
	)

	// Always orient toward the chased player when close.
	dx := target.x - nextX
	dz := target.z - nextZ
	horizDist := math.Hypot(dx, dz)
	if horizDist > 1e-4 && horizDist <= ZombieAttackReach*1.5 {
		nextYaw = yawToward(dx, dz)
	}

	vertDist := math.Abs(target.y - nextY)
	if horizDist <= ZombieAttackReach && vertDist <= ZombieAttackVerticalReach && mem.attackCooldown <= 0 &&
		hasCreeperLineOfSight(chunks, nextX, nextY, nextZ, target.x, target.y, target.z) {
		mem.attackCooldown = ZombieAttackCooldownTicks
		attackTarget = target.session
	}
	return nextX, nextY, nextZ, nextYaw, attackTarget
}

func (s *Server) stepWanderAI3D(
	dim string,
	mobType string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	curX float64,
	curY int,
	curZ float64,
	curYaw float32,
	speed float64,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	nextX = curX
	nextY = float64(curY)
	nextZ = curZ
	nextYaw = curYaw

	if rng == nil {
		return nextX, nextY, nextZ, nextYaw
	}

	if mem.state == mobStateChase {
		mem.state = mobStateIdle
		mem.stateTicks = 0
		mem.cachedPath.Clear()
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
	}

	if mem.state == mobStateIdle {
		if mem.stateTicks > 0 {
			mem.stateTicks--
			return nextX, nextY, nextZ, nextYaw
		}
		gx, gy, gz, ok := pickWanderGoalLoaded(chunks, rng, curX, curY, curZ)
		if !ok {
			mem.stateTicks = WanderMinIdleTicks
			return nextX, nextY, nextZ, nextYaw
		}
		mem.state = mobStateWander
		mem.stateTicks = WanderMinMoveTicks + rng.Intn(WanderMaxMoveTicks-WanderMinMoveTicks+1)
		mem.goalX = gx
		mem.goalY = float64(gy)
		mem.goalZ = gz
		mem.cachedPath.Clear()
		mem.cachedPath.ReplanCooldown = 0
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
		mem.repathCooldown = 0
	}

	mem.stateTicks--
	diff := DifficultyNormal
	if s != nil {
		diff = s.Difficulty()
	}
	wanderOpts := MobPathOptionsForMob(mobType, diff)
	if wanderOpts.AvoidWater {
		// Vanilla WaterAvoidingRandomStrollGoal: casual land wandering never steps into water.
		wanderOpts.CanSwim = false
	}
	nx, ny, nz, yaw, moved := s.moveMobToward3DWithOpts(
		dim, mobType, chunks, mem,
		curX, curY, curZ,
		mem.goalX, int(mem.goalY), mem.goalZ,
		speed, 0.1, wanderOpts,
	)
	if moved {
		nextX, nextY, nextZ, nextYaw = nx, ny, nz, yaw
	}
	if !moved || mem.stateTicks <= 0 || math.Hypot(mem.goalX-nextX, mem.goalZ-nextZ) <= WanderGoalReachDist {
		mem.state = mobStateIdle
		mem.stateTicks = WanderMinIdleTicks + rng.Intn(WanderMaxIdleTicks-WanderMinIdleTicks+1)
		mem.cachedPath.Clear()
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
	}
	return nextX, nextY, nextZ, nextYaw
}

func pickWanderGoalLoaded(chunks *world.Cache, rng *rand.Rand, curX float64, curY int, curZ float64) (goalX float64, goalY int, goalZ float64, ok bool) {
	if rng == nil {
		return 0, 0, 0, false
	}
	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))
	requireLoaded := chunks != nil && chunks.IsChunkLoaded(int32(curBX>>4), int32(curBZ>>4))

	for attempt := 0; attempt < 8; attempt++ {
		dx := rng.Intn(2*WanderRadius+1) - WanderRadius
		dz := rng.Intn(2*WanderRadius+1) - WanderRadius
		if dx == 0 && dz == 0 {
			dx = 1
		}
		tx := curBX + dx
		tz := curBZ + dz
		if chunks == nil {
			return float64(tx) + 0.5, curY, float64(tz) + 0.5, true
		}
		if requireLoaded && !chunks.IsChunkLoaded(int32(tx>>4), int32(tz>>4)) {
			continue
		}
		if ny, valid := findWalkableColumnNearY(chunks, tx, curY, tz); valid {
			return float64(tx) + 0.5, ny, float64(tz) + 0.5, true
		}
	}
	return 0, 0, 0, false
}

// stepHostileZombieAI3D advances a melee hostile mob (zombie, bowless skeleton/bogged)
// using bounded 3D A* pathfinding, hazard avoidance, and Hard-difficulty door opening.
func (s *Server) stepHostileZombieAI3D(
	dim string,
	mobType string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	curX float64,
	curY int,
	curZ float64,
	curYaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession) {
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}
	mem.cachedPath.TickCooldown()

	target, hasTarget := selectZombieTargetInDim(targets, dim, curX, float64(curY), curZ)
	if !hasTarget {
		nx, ny, nz, yaw := s.stepWanderAI3D(dim, mobType, chunks, rng, mem, curX, curY, curZ, curYaw, ZombieWanderSpeed)
		return nx, ny, nz, yaw, nil
	}

	mem.state = mobStateChase
	targetFeetY := int(math.Floor(target.y + 0.01))
	nextX, nextY, nextZ, nextYaw, _ = s.moveMobToward3D(
		dim, mobType, chunks, mem,
		curX, curY, curZ,
		target.x, targetFeetY, target.z,
		ZombieChaseSpeed, ZombieAttackStopDist,
	)

	dx := target.x - nextX
	dz := target.z - nextZ
	horizDist := math.Hypot(dx, dz)
	if horizDist > 1e-4 && horizDist <= ZombieAttackReach*1.5 {
		nextYaw = yawToward(dx, dz)
	}

	vertDist := math.Abs(target.y - nextY)
	if horizDist <= ZombieAttackReach && vertDist <= ZombieAttackVerticalReach && mem.attackCooldown <= 0 &&
		hasCreeperLineOfSight(chunks, nextX, nextY, nextZ, target.x, target.y, target.z) {
		mem.attackCooldown = ZombieAttackCooldownTicks
		attackTarget = target.session
	}
	return nextX, nextY, nextZ, nextYaw, attackTarget
}

func selectZombieTargetInDim(targets []playerTarget, dim string, x, y, z float64) (playerTarget, bool) {
	maxDistSq := ZombieAggroRange * ZombieAggroRange
	bestSurvivalIdx := -1
	bestSurvivalDistSq := maxDistSq
	bestFallbackIdx := -1
	bestFallbackDistSq := maxDistSq

	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		if dim != "" && pt.dim != "" && pt.dim != dim {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq > maxDistSq {
			continue
		}
		if pt.gameMode == GameModeSurvival || pt.gameMode == GameModeAdventure {
			if bestSurvivalIdx < 0 || distSq < bestSurvivalDistSq {
				bestSurvivalIdx = i
				bestSurvivalDistSq = distSq
			}
		} else if bestFallbackIdx < 0 || distSq < bestFallbackDistSq {
			bestFallbackIdx = i
			bestFallbackDistSq = distSq
		}
	}
	if bestSurvivalIdx >= 0 {
		return targets[bestSurvivalIdx], true
	}
	if bestFallbackIdx >= 0 {
		return targets[bestFallbackIdx], true
	}
	return playerTarget{}, false
}
