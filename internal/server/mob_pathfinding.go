package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/world"
)

// Bounded 3D A* pathfinding tuning constants.
const (
	DefaultMobPathMaxNodes    = 160
	MaxMobPathBudget          = 256
	DefaultMobPathRepathTicks = 15
	MobPathRepathMoveDist     = 2.0
	MobPathWaterPenalty       = 8.0
	MobPathHazardNearPenalty  = 4.0
	MobPathDoorOpenCost       = 0.5
	MobPathMaxWaypoints       = 48
)

// MobPathOptions configures the bounded 3D A* pathfinder for a specific mob.
type MobPathOptions struct {
	MobType             string
	MaxFall             int
	MaxNodes            int
	CanSwim             bool
	AvoidWater          bool
	CanOpenDoors        bool
	FireImmune          bool
	CanFly              bool
	Aquatic             bool
	RequireLoadedChunks bool
}

// DefaultMobPathOptions returns safe default pathfinding options for a generic
// ground mob operating strictly on loaded chunks.
func DefaultMobPathOptions() MobPathOptions {
	return MobPathOptions{
		MaxFall:             MaxStepDownBlocks,
		MaxNodes:            DefaultMobPathMaxNodes,
		CanSwim:             true,
		AvoidWater:          true,
		CanOpenDoors:        false,
		FireImmune:          false,
		CanFly:              false,
		Aquatic:             false,
		RequireLoadedChunks: true,
	}
}

// CanMobOpenDoors reports whether mobType can open closed wooden/copper doors
// along its path under the given world difficulty (villagers, vindicators,
// pillagers, witches, and zombies on Hard difficulty).
func CanMobOpenDoors(mobType string, difficulty Difficulty) bool {
	switch canonicalNameFast(mobType) {
	case MobTypeVillager, MobTypeVindicator, MobTypePillager, MobTypeWitch:
		return true
	case MobTypeZombie, MobTypeZombieVillager, MobTypeHusk:
		return difficulty == DifficultyHard
	default:
		return false
	}
}

// MobPathOptionsForMob derives vanilla 26.1.2 pathfinding options for mobType
// and server difficulty.
func MobPathOptionsForMob(mobType string, difficulty Difficulty) MobPathOptions {
	norm := canonicalNameFast(mobType)
	opts := DefaultMobPathOptions()
	opts.MobType = norm
	opts.FireImmune = IsFireImmuneMob(norm)
	opts.CanOpenDoors = CanMobOpenDoors(norm, difficulty)

	switch norm {
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish,
		MobTypeSquid, MobTypeGlowSquid, MobTypeDolphin, MobTypeTadpole,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeNautilus, MobTypeZombieNautilus:
		opts.Aquatic = true
		opts.CanSwim = true
		opts.AvoidWater = false
	case MobTypeAxolotl, MobTypeTurtle, MobTypeFrog, MobTypeDrowned:
		opts.CanSwim = true
		opts.AvoidWater = false
		if norm == MobTypeFrog {
			opts.MaxFall = 8
		}
	case MobTypeBee, MobTypeParrot, MobTypeAllay, MobTypePhantom, MobTypeGhast,
		MobTypeBat, MobTypeVex, MobTypeWither, MobTypeEnderDragon, MobTypeHappyGhast:
		opts.CanFly = true
		opts.MaxFall = 8
		if norm == MobTypeBee {
			opts.CanSwim = false
		}
	case MobTypeBlaze, MobTypeStrider, MobTypeEnderman, MobTypeSnowGolem:
		opts.CanSwim = false
		if norm == MobTypeBlaze {
			opts.CanFly = true
			opts.MaxFall = 8
		}
	case MobTypeGoat:
		opts.MaxFall = 10
	case MobTypeCat, MobTypeOcelot, MobTypeChicken, MobTypeIronGolem, MobTypeBreeze, MobTypeMagmaCube:
		opts.MaxFall = 8
	}
	return opts
}

// MobPath stores a per-mob cached 3D A* path with replan throttling.
type MobPath struct {
	Nodes          []PathNode
	Index          int
	TargetX        float64
	TargetY        float64
	TargetZ        float64
	ReplanCooldown int
	ReachedGoal    bool
	NodesExpanded  int
}

// IsEmpty reports whether the cached path has no remaining waypoints.
func (p *MobPath) IsEmpty() bool {
	return p == nil || p.Index >= len(p.Nodes)
}

// Clear resets the cached path while retaining backing capacity.
func (p *MobPath) Clear() {
	if p == nil {
		return
	}
	p.Nodes = p.Nodes[:0]
	p.Index = 0
	p.ReachedGoal = false
}

// TickCooldown decrements the replan throttle timer by 1 tick.
func (p *MobPath) TickCooldown() {
	if p != nil && p.ReplanCooldown > 0 {
		p.ReplanCooldown--
	}
}

// Current returns the active waypoint, if any.
func (p *MobPath) Current() (PathNode, bool) {
	if p == nil || p.Index >= len(p.Nodes) {
		return PathNode{}, false
	}
	return p.Nodes[p.Index], true
}

// AdvanceIfReached advances the waypoint index when the mob is within threshold
// horizontal blocks (and within 1.25 vertical blocks) of the current waypoint.
func (p *MobPath) AdvanceIfReached(x, y, z, threshold float64) bool {
	if p == nil {
		return false
	}
	advanced := false
	for p.Index < len(p.Nodes) {
		wp := p.Nodes[p.Index]
		wx := float64(wp.X) + 0.5
		wz := float64(wp.Z) + 0.5
		if math.Hypot(wx-x, wz-z) <= threshold && math.Abs(float64(wp.Y)-y) <= 1.25 {
			p.Index++
			advanced = true
			continue
		}
		break
	}
	return advanced
}

// NeedsReplan reports whether the cached path should be recomputed because the
// cooldown expired, the path is exhausted, or the target moved more than
// MobPathRepathMoveDist (2 blocks) from the last planned destination.
func (p *MobPath) NeedsReplan(targetX, targetY, targetZ float64) bool {
	if p == nil || p.Index >= len(p.Nodes) {
		return p == nil || p.ReplanCooldown <= 0 || len(p.Nodes) == 0
	}
	dx := targetX - p.TargetX
	dy := targetY - p.TargetY
	dz := targetZ - p.TargetZ
	if dx*dx+dy*dy+dz*dz > MobPathRepathMoveDist*MobPathRepathMoveDist {
		return true
	}
	return p.ReplanCooldown <= 0
}

// Replan recomputes p toward (goalX, goalY, goalZ) from (startX, startY, startZ)
// using bounded 3D A* and resets the replan cooldown.
func (p *MobPath) Replan(
	chunks *world.Cache,
	startX, startY, startZ int,
	goalX, goalY, goalZ float64,
	opts MobPathOptions,
) bool {
	if p == nil {
		return false
	}
	gx := int(math.Floor(goalX))
	gy := int(math.Floor(goalY + 0.01))
	gz := int(math.Floor(goalZ))
	nodes, reached, expanded := FindMobPath3D(chunks, startX, startY, startZ, gx, gy, gz, opts)
	p.Nodes = append(p.Nodes[:0], nodes...)
	p.Index = 0
	p.TargetX = goalX
	p.TargetY = goalY
	p.TargetZ = goalZ
	p.ReplanCooldown = DefaultMobPathRepathTicks
	p.ReachedGoal = reached
	p.NodesExpanded = expanded
	return len(p.Nodes) > 0
}

// --- Loaded-chunk-only block memo & pooled A* scratch ---

const (
	chunkLoadedMemoSlots = 64
	chunkLoadedMemoMask  = chunkLoadedMemoSlots - 1
)

type chunkLoadedSlot struct {
	cx, cz int32
	gen    uint32
	loaded bool
}

type loadedBlockReader struct {
	chunks        *world.Cache
	memo          *blockMemo
	chunkMemo     *[chunkLoadedMemoSlots]chunkLoadedSlot
	chunkGen      uint32
	requireLoaded bool
	lastCX        int32
	lastCZ        int32
	lastLoaded    bool
	hasLastChunk  bool
}

func (r *loadedBlockReader) isChunkLoaded(cx, cz int32) bool {
	if r.chunks == nil || !r.requireLoaded {
		return true
	}
	if r.hasLastChunk && r.lastCX == cx && r.lastCZ == cz {
		return r.lastLoaded
	}
	if r.chunkMemo != nil {
		h := uint32(uint64(uint32(cx))*0x9E3779B1 ^ uint64(uint32(cz))*0x85EBCA77)
		pos := h & chunkLoadedMemoMask
		for probes := 0; probes < 8; probes++ {
			slot := &r.chunkMemo[pos]
			if slot.gen != r.chunkGen {
				loaded := r.chunks.IsChunkLoaded(cx, cz)
				*slot = chunkLoadedSlot{cx: cx, cz: cz, gen: r.chunkGen, loaded: loaded}
				r.lastCX, r.lastCZ, r.lastLoaded, r.hasLastChunk = cx, cz, loaded, true
				return loaded
			}
			if slot.cx == cx && slot.cz == cz {
				r.lastCX, r.lastCZ, r.lastLoaded, r.hasLastChunk = cx, cz, slot.loaded, true
				return slot.loaded
			}
			pos = (pos + 1) & chunkLoadedMemoMask
		}
	}
	loaded := r.chunks.IsChunkLoaded(cx, cz)
	r.lastCX, r.lastCZ, r.lastLoaded, r.hasLastChunk = cx, cz, loaded, true
	return loaded
}

// getBlockLoaded returns the block state at (x, y, z) without EVER forcing
// generation or loading of an unloaded chunk when requireLoaded is true.
func (r *loadedBlockReader) getBlockLoaded(x, y, z int) (uint16, bool) {
	if r.chunks == nil {
		return world.StateAir, true
	}
	if y < world.MinY || y >= world.MinY+world.WorldHeight {
		return world.StateAir, false
	}
	if r.requireLoaded {
		cx := int32(x >> 4)
		cz := int32(z >> 4)
		if !r.isChunkLoaded(cx, cz) {
			return world.StateAir, false
		}
	}
	if r.memo != nil {
		return r.memo.get(r.chunks, x, y, z), true
	}
	return r.chunks.GetBlock(x, y, z), true
}

type mobPathScratch struct {
	nodes     []astarNode
	open      []openEntry
	table     []int32
	tab       []int32
	tabMask   uint32
	tabInUse  bool
	memo      blockMemo
	chunkMemo [chunkLoadedMemoSlots]chunkLoadedSlot
	chunkGen  uint32
}

var mobPathScratchPool = sync.Pool{New: func() any { return new(mobPathScratch) }}

func acquireMobPathScratch(maxNodes int) *mobPathScratch {
	s := mobPathScratchPool.Get().(*mobPathScratch)
	nodeCap := maxNodes * 3
	if nodeCap < 64 {
		nodeCap = 64
	}
	if cap(s.nodes) < nodeCap {
		s.nodes = make([]astarNode, 0, nodeCap)
	}
	size := 32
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
	s.chunkGen++
	if s.chunkGen == 0 {
		clear(s.chunkMemo[:])
		s.chunkGen = 1
	}
	return s
}

func (s *mobPathScratch) release() {
	if s.tabInUse {
		clear(s.tab)
		s.tabInUse = false
	}
	s.tab = nil
	s.nodes = s.nodes[:0]
	s.open = s.open[:0]
	if cap(s.nodes) > pathPoolMaxNodes || cap(s.open) > pathPoolMaxOpen || len(s.table) > pathPoolMaxTable {
		return
	}
	mobPathScratchPool.Put(s)
}

func (s *mobPathScratch) lookup(x, y, z int) (slot uint32, idx int) {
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

func (s *mobPathScratch) pushOpen(e openEntry) {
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

func (s *mobPathScratch) popOpen() openEntry {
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

// --- Block & Hazard Classification for 3D A* ---

type pathBlockClass uint8

const (
	pbcOpen pathBlockClass = iota
	pbcSolid
	pbcWater
	pbcLava
	pbcFire
	pbcMagma
	pbcCactus
	pbcSweetBerry
	pbcWitherRose
	pbcPowderSnow
	pbcFenceOrWall
	pbcDoorOpen
	pbcDoorWoodClosed
	pbcDoorIronClosed
)

func classifyPathBlock(state uint16) pathBlockClass {
	switch state {
	case world.StateAir, world.StateSnow:
		return pbcOpen
	case world.StateGrass, world.StateDirt, world.StateStone,
		world.StateSand, world.StateBedrock, world.StateOakLog:
		return pbcSolid
	case world.StateWater:
		return pbcWater
	case world.StateLava:
		return pbcLava
	case world.StatePowderSnow:
		return pbcPowderSnow
	}
	name := world.BlockName(state)
	switch name {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
		return pbcOpen
	case "minecraft:water", "minecraft:bubble_column":
		return pbcWater
	case "minecraft:lava":
		return pbcLava
	case "minecraft:fire", "minecraft:soul_fire":
		return pbcFire
	case "minecraft:campfire", "minecraft:soul_campfire":
		if world.BlockProperties(state)["lit"] == "false" {
			return pbcSolid
		}
		return pbcFire
	case "minecraft:magma_block":
		return pbcMagma
	case "minecraft:cactus":
		return pbcCactus
	case "minecraft:sweet_berry_bush":
		return pbcSweetBerry
	case "minecraft:wither_rose":
		return pbcWitherRose
	case "minecraft:powder_snow":
		return pbcPowderSnow
	}
	if strings.HasSuffix(name, "_door") {
		if world.BlockProperties(state)["open"] == "true" {
			return pbcDoorOpen
		}
		if name == "minecraft:iron_door" {
			return pbcDoorIronClosed
		}
		return pbcDoorWoodClosed
	}
	if strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_wall") {
		return pbcFenceOrWall
	}
	if strings.HasSuffix(name, "_fence_gate") {
		if world.BlockProperties(state)["open"] == "true" {
			return pbcOpen
		}
		return pbcFenceOrWall
	}
	if isPassableBlock(state) {
		return pbcOpen
	}
	return pbcSolid
}

func isImmuneToSweetBerry(mobType string) bool {
	return mobType == MobTypeFox || mobType == MobTypeBee
}

func isImmuneToWitherRose(mobType string) bool {
	return mobType == MobTypeWither || mobType == MobTypeWitherSkeleton
}

func isImmuneToPowderSnow(mobType string) bool {
	switch mobType {
	case MobTypeGoat, MobTypeFox, MobTypeStray, MobTypeSnowGolem, MobTypePolarBear:
		return true
	default:
		return false
	}
}

// blockPassCost evaluates whether a mob with opts can occupy a block of class cls
// (at feet or head) and returns any extra traversal cost penalty.
func blockPassCost(cls pathBlockClass, opts MobPathOptions) (extraCost float64, ok bool) {
	switch cls {
	case pbcOpen, pbcDoorOpen:
		return 0, true
	case pbcDoorWoodClosed:
		if opts.CanOpenDoors {
			return MobPathDoorOpenCost, true
		}
		return 0, false
	case pbcWater:
		if !opts.CanSwim {
			return 0, false
		}
		if opts.AvoidWater {
			return MobPathWaterPenalty, true
		}
		return 0, true
	case pbcLava:
		if opts.FireImmune {
			return 0, true
		}
		return 0, false
	case pbcFire:
		if opts.FireImmune {
			return 0, true
		}
		return 0, false
	case pbcSweetBerry:
		if isImmuneToSweetBerry(opts.MobType) {
			return 0, true
		}
		return 0, false
	case pbcWitherRose:
		if isImmuneToWitherRose(opts.MobType) {
			return 0, true
		}
		return 0, false
	case pbcPowderSnow:
		if isImmuneToPowderSnow(opts.MobType) {
			return 0, true
		}
		return 0, false
	default:
		// pbcSolid, pbcMagma, pbcCactus, pbcFenceOrWall, pbcDoorIronClosed
		return 0, false
	}
}

// floorSupportCost checks whether cls at (x, feetY-1, z) is a valid walkable floor
// for a ground/amphibious mob and returns any extra cost penalty.
func floorSupportCost(cls pathBlockClass, opts MobPathOptions) (extraCost float64, ok bool) {
	switch cls {
	case pbcSolid:
		return 0, true
	case pbcMagma:
		if opts.FireImmune {
			return 0, true
		}
		return 0, false
	case pbcFire:
		if opts.FireImmune {
			return 0, true
		}
		return 0, false
	case pbcLava:
		// Striders walk directly on lava; other fire-immune mobs can wade through.
		if opts.MobType == MobTypeStrider {
			return 0, true
		}
		return 0, false
	case pbcPowderSnow:
		if isImmuneToPowderSnow(opts.MobType) {
			return 0, true
		}
		return 0, false
	default:
		// Air, water, cactus, fence/wall (1.5 tall), doors are not solid dry floor.
		return 0, false
	}
}

func isNearDangerousBlock(r *loadedBlockReader, x, y, z int, opts MobPathOptions) bool {
	if r.chunks == nil {
		return false
	}
	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	for _, d := range dirs {
		st, loaded := r.getBlockLoaded(x+d[0], y, z+d[1])
		if !loaded || st == world.StateAir {
			continue
		}
		cls := classifyPathBlock(st)
		switch cls {
		case pbcCactus:
			return true
		case pbcLava, pbcFire:
			if !opts.FireImmune {
				return true
			}
		case pbcSweetBerry:
			if !isImmuneToSweetBerry(opts.MobType) {
				return true
			}
		case pbcWitherRose:
			if !isImmuneToWitherRose(opts.MobType) {
				return true
			}
		}
	}
	return false
}

// canOccupyColumn3D checks feet (x, y, z) and head (x, y+1, z) passability on loaded chunks.
func canOccupyColumn3D(r *loadedBlockReader, x, y, z int, opts MobPathOptions) (extraCost float64, isWater bool, ok bool) {
	feetSt, loaded1 := r.getBlockLoaded(x, y, z)
	if !loaded1 {
		return 0, false, false
	}
	headSt, loaded2 := r.getBlockLoaded(x, y+1, z)
	if !loaded2 {
		return 0, false, false
	}
	feetCls := classifyPathBlock(feetSt)
	headCls := classifyPathBlock(headSt)

	c1, ok1 := blockPassCost(feetCls, opts)
	if !ok1 {
		return 0, false, false
	}
	c2, ok2 := blockPassCost(headCls, opts)
	if !ok2 {
		return 0, false, false
	}
	// If door occupies both feet and head, only charge door cost once.
	if feetCls == pbcDoorWoodClosed && headCls == pbcDoorWoodClosed {
		c2 = 0
	}
	extra := c1
	if c2 > extra {
		extra = c2
	}
	return extra, feetCls == pbcWater || headCls == pbcWater, true
}

// resolveStep3D resolves the resulting feet Y and extra hazard/terrain cost when
// moving from (fromX, fromY, fromZ) to adjacent column (toX, toZ) under opts.
func resolveStep3D(r *loadedBlockReader, fromX, fromY, fromZ, toX, toZ int, opts MobPathOptions) (nextY int, extraCost float64, ok bool) {
	if r.chunks == nil {
		return fromY, 0, true
	}
	if fromY <= world.MinY+1 || fromY >= world.MinY+world.WorldHeight-2 {
		return 0, 0, false
	}

	// Ensure destination chunk is loaded before probing.
	if opts.RequireLoadedChunks && !r.isChunkLoaded(int32(toX>>4), int32(toZ>>4)) {
		return 0, 0, false
	}

	// 1. Same height or step-down into (toX, toZ).
	if colCost, inWater, colOK := canOccupyColumn3D(r, toX, fromY, toZ, opts); colOK {
		if inWater && opts.CanSwim {
			// Swimming through water: stay at same Y (buoyant swim).
			return fromY, colCost, true
		}
		maxDrop := opts.MaxFall
		if maxDrop < 0 {
			maxDrop = 0
		}
		// Allow dropping further if landing safely in water (when mob can swim).
		scanDrop := maxDrop
		if opts.CanSwim && scanDrop < 6 {
			scanDrop = 6
		}
		for drop := 0; drop <= scanDrop; drop++ {
			candY := fromY - drop
			if candY <= world.MinY+1 {
				break
			}
			if drop > 0 {
				st, loaded := r.getBlockLoaded(toX, candY, toZ)
				if !loaded {
					break
				}
				cls := classifyPathBlock(st)
				if cls == pbcWater && opts.CanSwim {
					wc, _ := blockPassCost(pbcWater, opts)
					return candY, wc, true
				}
				if _, passOK := blockPassCost(cls, opts); !passOK {
					break
				}
			}
			floorSt, loaded := r.getBlockLoaded(toX, candY-1, toZ)
			if !loaded {
				return 0, 0, false
			}
			floorCls := classifyPathBlock(floorSt)
			if floorCls == pbcWater && opts.CanSwim {
				// Stepping down into water below feet.
				wc, _ := blockPassCost(pbcWater, opts)
				return candY - 1, wc, true
			}
			if floorCost, solidOK := floorSupportCost(floorCls, opts); solidOK {
				if drop > maxDrop {
					// Cliff deeper than MaxFall onto solid ground!
					return 0, 0, false
				}
				totalExtra := colCost + floorCost
				if isNearDangerousBlock(r, toX, candY, toZ, opts) {
					totalExtra += MobPathHazardNearPenalty
				}
				return candY, totalExtra, true
			}
			// Non-open, non-valid-floor block (e.g., lava, cactus, fence, magma for non-immune): abort drop!
			if floorCls != pbcOpen {
				return 0, 0, false
			}
		}
		return 0, 0, false
	}

	// 2. Step-up 1 block onto (toX, fromY+1, toZ) (solid block, stairs, slab, ledge — never fence/wall!).
	stepSt, loaded := r.getBlockLoaded(toX, fromY, toZ)
	if !loaded {
		return 0, 0, false
	}
	stepCls := classifyPathBlock(stepSt)
	floorCost, stepSolid := floorSupportCost(stepCls, opts)
	if !stepSolid {
		return 0, 0, false
	}
	// Check headroom at (fromX, fromY+2, fromZ).
	headAboveSt, headLoaded := r.getBlockLoaded(fromX, fromY+2, fromZ)
	if !headLoaded {
		return 0, 0, false
	}
	if _, headOK := blockPassCost(classifyPathBlock(headAboveSt), opts); !headOK {
		return 0, 0, false
	}
	if upCost, _, upOK := canOccupyColumn3D(r, toX, fromY+1, toZ, opts); upOK {
		totalExtra := upCost + floorCost
		if isNearDangerousBlock(r, toX, fromY+1, toZ, opts) {
			totalExtra += MobPathHazardNearPenalty
		}
		return fromY + 1, totalExtra, true
	}
	return 0, 0, false
}

// canStepBetween3D checks diagonal corner clearance in addition to resolveStep3D.
func canStepBetween3D(r *loadedBlockReader, fromX, fromY, fromZ, toX, toZ int, opts MobPathOptions) (nextY int, extraCost float64, ok bool) {
	ny, extra, stepOK := resolveStep3D(r, fromX, fromY, fromZ, toX, toZ, opts)
	if !stepOK {
		return 0, 0, false
	}
	dx := toX - fromX
	dz := toZ - fromZ
	if dx != 0 && dz != 0 {
		if ny > fromY {
			// Climb 1-block ledges cardinally only.
			return 0, 0, false
		}
		if _, _, ok1 := canOccupyColumn3D(r, fromX+dx, fromY, fromZ, opts); !ok1 {
			return 0, 0, false
		}
		if _, _, ok2 := canOccupyColumn3D(r, fromX, fromY, fromZ+dz, opts); !ok2 {
			return 0, 0, false
		}
		if _, _, ok1 := resolveStep3D(r, fromX, fromY, fromZ, fromX+dx, fromZ, opts); !ok1 {
			return 0, 0, false
		}
		if _, _, ok2 := resolveStep3D(r, fromX, fromY, fromZ, fromX, fromZ+dz, opts); !ok2 {
			return 0, 0, false
		}
	}
	return ny, extra, true
}

// FindMobPath3D computes a bounded 3D A* path from (startX, startY, startZ)
// toward (goalX, goalY, goalZ) with hazard avoidance, water traversal, wooden
// door support, 1-block step-up, safe drop-down, and strict loaded-chunk-only
// bounds (never force-generating unloaded chunks when RequireLoadedChunks is true).
//
// Returns the path waypoints (excluding start), whether the exact goal was
// reached, and the number of nodes expanded (always <= opts.MaxNodes).
func FindMobPath3D(
	chunks *world.Cache,
	startX, startY, startZ int,
	goalX, goalY, goalZ int,
	opts MobPathOptions,
) (path []PathNode, reached bool, expanded int) {
	if startX == goalX && startY == goalY && startZ == goalZ {
		return nil, true, 0
	}
	if opts.MaxNodes <= 0 {
		opts.MaxNodes = DefaultMobPathMaxNodes
	}
	if opts.MaxNodes > MaxMobPathBudget {
		opts.MaxNodes = MaxMobPathBudget
	}
	if opts.MaxFall == 0 && !opts.CanFly && !opts.Aquatic {
		opts.MaxFall = MaxStepDownBlocks
	}

	s := acquireMobPathScratch(opts.MaxNodes)
	defer s.release()

	reader := loadedBlockReader{
		chunks:        chunks,
		requireLoaded: opts.RequireLoadedChunks,
	}
	if chunks != nil {
		reader.memo = &s.memo
		reader.chunkMemo = &s.chunkMemo
		reader.chunkGen = s.chunkGen
		if opts.RequireLoadedChunks && !reader.isChunkLoaded(int32(startX>>4), int32(startZ>>4)) {
			return nil, false, 0
		}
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

	for expanded < opts.MaxNodes {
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
		if curr.x == goalX && curr.z == goalZ && absInt(curr.y-goalY) <= 1 {
			bestIdx = currIdx
			reached = true
			break
		}

		if opts.Aquatic || opts.CanFly {
			// Full 3D movement (horizontal + vertical dy in {-1, 0, +1}).
			for _, dir := range neighborDirs {
				nx := curr.x + dir[0]
				nz := curr.z + dir[2]
				isDiag := dir[0] != 0 && dir[2] != 0
				for dy := -1; dy <= 1; dy++ {
					if isDiag && dy != 0 {
						continue
					}
					ny := curr.y + dy
					if ny <= world.MinY+1 || ny >= world.MinY+world.WorldHeight-2 {
						continue
					}
					extra, isWater, ok := canOccupyColumn3D(&reader, nx, ny, nz, opts)
					if !ok {
						continue
					}
					if opts.Aquatic && !isWater {
						continue
					}
					stepCost := 1.0
					if isDiag {
						stepCost = math.Sqrt2
					}
					if dy != 0 {
						stepCost += 0.4
					}
					tryRelaxMobNode(s, currIdx, curr.g+stepCost+extra, nx, ny, nz, goalX, goalY, goalZ, opts.MaxNodes)
				}
			}
			// Pure vertical swim/fly up & down.
			for _, dy := range [2]int{1, -1} {
				ny := curr.y + dy
				if ny <= world.MinY+1 || ny >= world.MinY+world.WorldHeight-2 {
					continue
				}
				extra, isWater, ok := canOccupyColumn3D(&reader, curr.x, ny, curr.z, opts)
				if !ok {
					continue
				}
				if opts.Aquatic && !isWater {
					continue
				}
				tryRelaxMobNode(s, currIdx, curr.g+1.0+extra, curr.x, ny, curr.z, goalX, goalY, goalZ, opts.MaxNodes)
			}
			continue
		}

		// Ground & swimming-capable mobs: 8 horizontal directions with step-up, safe drop-down, and swim-up.
		for _, dir := range neighborDirs {
			nx := curr.x + dir[0]
			nz := curr.z + dir[2]
			ny, extra, ok := canStepBetween3D(&reader, curr.x, curr.y, curr.z, nx, nz, opts)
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
			tryRelaxMobNode(s, currIdx, curr.g+stepCost+extra, nx, ny, nz, goalX, goalY, goalZ, opts.MaxNodes)
		}

		// If currently submerged in water and can swim, allow surfacing vertically (+1 Y).
		if opts.CanSwim && chunks != nil {
			if curSt, loaded := reader.getBlockLoaded(curr.x, curr.y, curr.z); loaded && classifyPathBlock(curSt) == pbcWater {
				if upExtra, _, upOK := canOccupyColumn3D(&reader, curr.x, curr.y+1, curr.z, opts); upOK {
					tryRelaxMobNode(s, currIdx, curr.g+1.2+upExtra, curr.x, curr.y+1, curr.z, goalX, goalY, goalZ, opts.MaxNodes)
				}
			}
		}
	}

	if bestIdx == 0 {
		return nil, false, expanded
	}

	n := 0
	for idx := bestIdx; idx > 0 && n < MobPathMaxWaypoints; idx = s.nodes[idx].parent {
		n++
	}
	out := make([]PathNode, n)
	i := n - 1
	for idx := bestIdx; i >= 0; idx = s.nodes[idx].parent {
		nd := &s.nodes[idx]
		out[i] = PathNode{X: nd.x, Y: nd.y, Z: nd.z}
		i--
	}
	return out, reached, expanded
}

func tryRelaxMobNode(s *mobPathScratch, currIdx int, tentativeG float64, nx, ny, nz, gx, gy, gz, maxNodes int) {
	slot, existingIdx := s.lookup(nx, ny, nz)
	if existingIdx >= 0 {
		n := &s.nodes[existingIdx]
		if !n.closed && tentativeG < n.g {
			n.g = tentativeG
			n.f = tentativeG + n.h
			n.parent = currIdx
			s.pushOpen(openEntry{f: n.f, idx: int32(existingIdx)})
		}
		return
	}
	if len(s.nodes) >= maxNodes*3 {
		return
	}
	h := pathHeuristic(nx, ny, nz, gx, gy, gz)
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

// hasDirectWalkableLine3D checks whether a straight horizontal line from
// (startX, feetY, startZ) to (goalX, goalZ) is unobstructed, safe from hazards,
// and stays within loaded chunks (when opts.RequireLoadedChunks is true).
func hasDirectWalkableLine3D(chunks *world.Cache, startX float64, feetY int, startZ, goalX, goalZ float64, opts MobPathOptions) bool {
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
	reader := loadedBlockReader{
		chunks:        chunks,
		requireLoaded: opts.RequireLoadedChunks,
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
		ny, extra, ok := canStepBetween3D(&reader, curBX, curY, curBZ, nbx, nbz, opts)
		if !ok || extra > 0 {
			// If direct line incurs hazard/water/door penalty, delegate to 3D A*
			// so the mob can pick a safer dry route or open doors properly.
			return false
		}
		curBX = nbx
		curBZ = nbz
		curY = ny
	}
	return true
}

// TryOpenDoorAlongPath checks if a mob capable of opening doors (villager,
// vindicator, pillager, witch, or zombie on Hard) is adjacent to or stepping
// into a closed wooden/copper door at (doorX, doorY, doorZ), and opens it.
// Strictly respects loaded chunks.
func (s *Server) TryOpenDoorAlongPath(dim string, mobType string, doorX, doorY, doorZ int) bool {
	if s == nil {
		return false
	}
	if !CanMobOpenDoors(mobType, s.Difficulty()) {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.chunksForDim(normDim)
	if cache == nil || !cache.IsChunkLoaded(int32(doorX>>4), int32(doorZ>>4)) {
		return false
	}
	if doorY < world.MinY || doorY >= world.MinY+world.WorldHeight {
		return false
	}
	st := cache.GetBlock(doorX, doorY, doorZ)
	if classifyPathBlock(st) != pbcDoorWoodClosed {
		return false
	}
	return s.SetDoorOpenAt2612(normDim, doorX, doorY, doorZ, true)
}

// FindNearestWaterBlock3D searches loaded chunks within horizRadius and ±vertRadius
// around (originX, originY, originZ) for the closest water block so burning mobs
// in PanicGoal can extinguish themselves.
func FindNearestWaterBlock3D(chunks *world.Cache, originX, originY, originZ, horizRadius, vertRadius int) (wx, wy, wz int, found bool) {
	if chunks == nil || horizRadius <= 0 {
		return 0, 0, 0, false
	}
	bestDistSq := math.MaxInt
	for dx := -horizRadius; dx <= horizRadius; dx++ {
		bx := originX + dx
		cx := int32(bx >> 4)
		for dz := -horizRadius; dz <= horizRadius; dz++ {
			bz := originZ + dz
			cz := int32(bz >> 4)
			if !chunks.IsChunkLoaded(cx, cz) {
				continue
			}
			for dy := -vertRadius; dy <= vertRadius; dy++ {
				by := originY + dy
				if by <= world.MinY || by >= world.MinY+world.WorldHeight-1 {
					continue
				}
				st := chunks.GetBlock(bx, by, bz)
				if classifyPathBlock(st) == pbcWater {
					dSq := dx*dx + dy*dy + dz*dz
					if dSq < bestDistSq {
						bestDistSq = dSq
						wx, wy, wz = bx, by, bz
						found = true
					}
				}
			}
		}
	}
	return wx, wy, wz, found
}

// moveMobToward3D advances a mob from (curX, curY, curZ) toward (targetX, targetY, targetZ)
// using bounded 3D A* pathfinding with replan throttling, AABB collision resolution,
// and automatic wooden door opening for door-capable mobs.
func (s *Server) moveMobToward3D(
	dim string,
	mobType string,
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
	diff := DifficultyNormal
	if s != nil {
		diff = s.Difficulty()
	}
	opts := MobPathOptionsForMob(mobType, diff)
	return s.moveMobToward3DWithOpts(dim, mobType, chunks, mem, curX, curY, curZ, targetX, targetY, targetZ, speed, stopDist, opts)
}

func (s *Server) moveMobToward3DWithOpts(
	dim string,
	mobType string,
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
	opts MobPathOptions,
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

	// Preserve loaded-chunk-only discipline whenever the mob's own chunk is loaded.
	if chunks != nil && !chunks.IsChunkLoaded(int32(int(math.Floor(curX))>>4), int32(int(math.Floor(curZ))>>4)) {
		opts.RequireLoadedChunks = false
	}

	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))
	goalBX := int(math.Floor(targetX))
	goalBZ := int(math.Floor(targetZ))

	var steerX, steerZ float64
	if math.Abs(float64(targetY-curY)) <= 1 && hasDirectWalkableLine3D(chunks, curX, curY, curZ, targetX, targetZ, opts) {
		mem.cachedPath.Clear()
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
		steerX = targetX
		steerZ = targetZ
	} else {
		if mem.cachedPath.NeedsReplan(targetX, float64(targetY), targetZ) {
			mem.cachedPath.Replan(chunks, curBX, curY, curBZ, targetX, float64(targetY), targetZ, opts)
			mem.waypoints = append(mem.waypoints[:0], mem.cachedPath.Nodes...)
			mem.waypointIdx = 0
			mem.goalX = targetX
			mem.goalY = float64(targetY)
			mem.goalZ = targetZ
			mem.repathCooldown = mem.cachedPath.ReplanCooldown
		}

		mem.cachedPath.AdvanceIfReached(curX, float64(curY), curZ, waypointAdvanceDist)
		mem.waypointIdx = mem.cachedPath.Index

		if wp, ok := mem.cachedPath.Current(); ok {
			// Open closed wooden doors along the planned waypoint if this mob can open doors.
			if opts.CanOpenDoors && s != nil {
				_ = s.TryOpenDoorAlongPath(dim, mobType, wp.X, wp.Y, wp.Z)
			}
			if mem.cachedPath.Index == len(mem.cachedPath.Nodes)-1 && wp.X == goalBX && wp.Z == goalBZ {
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

	// Open closed wooden door directly ahead if stepping into it.
	if opts.CanOpenDoors && s != nil {
		aheadBX := int(math.Floor(curX + stepX))
		aheadBZ := int(math.Floor(curZ + stepZ))
		if aheadBX != curBX || aheadBZ != curBZ {
			_ = s.TryOpenDoorAlongPath(dim, mobType, aheadBX, curY, aheadBZ)
		}
	}

	if nx, ny, nz, ok := tryApplyHorizontalStep3D(chunks, curX, curY, curZ, curX+stepX, curZ+stepZ, opts); ok {
		return nx, float64(ny), nz, nextYaw, true
	}
	if math.Abs(stepX) > 1e-4 {
		if nx, ny, nz, ok := tryApplyHorizontalStep3D(chunks, curX, curY, curZ, curX+stepX, curZ, opts); ok {
			mem.cachedPath.ReplanCooldown = 0
			mem.repathCooldown = 0
			return nx, float64(ny), nz, nextYaw, true
		}
	}
	if math.Abs(stepZ) > 1e-4 {
		if nx, ny, nz, ok := tryApplyHorizontalStep3D(chunks, curX, curY, curZ, curX, curZ+stepZ, opts); ok {
			mem.cachedPath.ReplanCooldown = 0
			mem.repathCooldown = 0
			return nx, float64(ny), nz, nextYaw, true
		}
	}

	mem.cachedPath.ReplanCooldown = 0
	mem.repathCooldown = 0
	return nextX, nextY, nextZ, nextYaw, false
}

func tryApplyHorizontalStep3D(chunks *world.Cache, curX float64, curY int, curZ, candX, candZ float64, opts MobPathOptions) (float64, int, float64, bool) {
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
	reader := loadedBlockReader{
		chunks:        chunks,
		requireLoaded: opts.RequireLoadedChunks,
	}
	ny, _, ok := canStepBetween3D(&reader, curBX, curY, curBZ, candBX, candBZ, opts)
	if !ok {
		return curX, curY, curZ, false
	}
	return candX, ny, candZ, true
}
