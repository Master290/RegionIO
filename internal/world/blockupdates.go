// Core block-update scheduler, result and event types, priority tick queue,
// cache cleanup hook, tick dispatch, and Anvil block_ticks / fluid_ticks NBT
// persistence.

package world

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

// BlockPos identifies a block in world coordinates.
type BlockPos struct {
	X, Y, Z int
}

// BlockUpdateKind classifies a scheduled runtime block update.
type BlockUpdateKind uint8

const (
	// UpdateNeighbor re-evaluates block support, survival, and immediate reactions.
	UpdateNeighbor BlockUpdateKind = iota
	// UpdateFalling steps gravity-affected blocks (sand, gravel, concrete powder, anvils).
	UpdateFalling
	// UpdateFluid steps runtime fluid propagation and drainage (water, lava).
	UpdateFluid
	// UpdateRedstone steps delayed redstone components (buttons, pressure plates, repeaters, torches).
	UpdateRedstone
	// UpdateFire steps fire aging, burnout, rain extinguishment, and spread ticks.
	UpdateFire
)

// Vanilla game-tick delays for runtime block physics.
const (
	FallingBlockTickDelay = 2  // FallingBlock.getDelayAfterPlace (2 game ticks)
	WaterTickDelay        = 5  // WaterFluid.getTickDelay (5 game ticks)
	LavaTickDelay         = 30 // LavaFluid.getTickDelay in the overworld (30 game ticks)

	maxUpdatesPerTick = 4096
)

// BlockChange records a single block state transition caused by a player edit,
// neighbor support cascade, falling block step, or fluid flow tick.
type BlockChange struct {
	Pos          BlockPos
	OldState     uint16
	NewState     uint16
	LightChanged []ChunkPos
}

// FallingBlockLanding records a gravity-affected block landing on a supporting
// surface (or shattering on a partial block / BrushableBlock) after falling.
type FallingBlockLanding struct {
	Pos               BlockPos
	EntityX           float64
	EntityY           float64
	EntityZ           float64
	State             uint16
	FallDistance      int
	ExactFallDistance float64
	Placed            bool
	BrokenAfterFall   bool
	DroppedItemIndex  int
	HurtEntities      bool
	DamagePerDistance float32
	DamageMax         int
}

// EntityPushUp records an upward collision push (`Block.pushEntitiesUp`) when a
// partial-height block (`farmland` 15/16 or `mud` 14/16) transforms in place
// into a full-cube block (`dirt` or `clay` 16/16).
type EntityPushUp struct {
	Pos     BlockPos
	OldTopY float64
	NewTopY float64
}

// FallingAnvilLandingHook is an optional callback invoked when a falling anvil
// block lands at pos after falling fallDistance blocks. If handled is true,
// newState replaces the landed anvil state (e.g. chipped/damaged anvil or StateAir).
type FallingAnvilLandingHook func(c *Cache, pos BlockPos, state uint16, fallDistance int) (newState uint16, handled bool)

// BlockPosDrop records an item stack dropped at Pos when a runtime block update
// destroys a block (e.g. `WaterFluid.beforeDestroyingBlock` or `SpongeBlock`
// removing aquatic plants).
type BlockPosDrop struct {
	Pos   BlockPos
	Stack ItemStack
}

// BlockUpdateResult aggregates all block transitions, deduplicated
// light-dirty chunks, falling-block landings, item drops, and entity push-ups
// produced by a block edit or tick pass.
type BlockUpdateResult struct {
	Changes       []BlockChange
	LightChanged  []ChunkPos
	Landings      []FallingBlockLanding
	Drops         []BlockPosDrop
	EntityPushUps []EntityPushUp
}

func (r *BlockUpdateResult) appendChange(pos BlockPos, oldState, newState uint16, light []ChunkPos) {
	r.Changes = append(r.Changes, BlockChange{
		Pos:          pos,
		OldState:     oldState,
		NewState:     newState,
		LightChanged: light,
	})
	for _, cp := range light {
		r.addLightChunk(cp)
	}
}

func (r *BlockUpdateResult) addLightChunk(cp ChunkPos) {
	for _, existing := range r.LightChanged {
		if existing == cp {
			return
		}
	}
	r.LightChanged = append(r.LightChanged, cp)
}

func (r *BlockUpdateResult) merge(other BlockUpdateResult) {
	if len(other.Changes) > 0 {
		r.Changes = append(r.Changes, other.Changes...)
	}
	for _, cp := range other.LightChanged {
		r.addLightChunk(cp)
	}
	if len(other.Landings) > 0 {
		r.Landings = append(r.Landings, other.Landings...)
	}
	if len(other.Drops) > 0 {
		r.Drops = append(r.Drops, other.Drops...)
	}
	if len(other.EntityPushUps) > 0 {
		r.EntityPushUps = append(r.EntityPushUps, other.EntityPushUps...)
	}
}

type scheduledUpdateKey struct {
	pos  BlockPos
	kind BlockUpdateKind
}

// TickPriority represents the execution priority of a scheduled block or fluid
// tick within the same game tick (`net.minecraft.world.ticks.TickPriority`).
// Lower numeric values execute first.
type TickPriority int8

const (
	TickPriorityExtremelyHigh TickPriority = -3 // EXTREMELY_HIGH (-3): diode facing another diode
	TickPriorityVeryHigh      TickPriority = -2 // VERY_HIGH (-2): repeater turning off
	TickPriorityHigh          TickPriority = -1 // HIGH (-1): repeater turning on, or comparator facing another diode
	TickPriorityNormal        TickPriority = 0  // NORMAL (0): default priority
	TickPriorityLow           TickPriority = 1  // LOW (1)
	TickPriorityVeryLow       TickPriority = 2  // VERY_LOW (2)
	TickPriorityExtremelyLow  TickPriority = 3  // EXTREMELY_LOW (3)

	// DefaultMaxChainedNeighborUpdates matches vanilla `max-chained-neighbor-updates`
	// in `server.properties` (`CollectingNeighborUpdater`).
	DefaultMaxChainedNeighborUpdates = 1000000
)

type scheduledUpdate struct {
	pos      BlockPos
	kind     BlockUpdateKind
	dueTick  uint64
	priority TickPriority
	seq      uint64
}

const tickWheelSize = 64
const tickWheelMask = tickWheelSize - 1

// BlockUpdateScheduler manages the per-world tick queue for gravity, fluid flow,
// and neighbor block updates on a Cache.
type BlockUpdateScheduler struct {
	c                         *Cache
	mu                        sync.Mutex
	tick                      uint64
	inTick                    bool
	nextSeq                   uint64
	pending                   map[scheduledUpdateKey]scheduledUpdate
	wheel                     [tickWheelSize][]scheduledUpdateKey
	farDue                    []scheduledUpdateKey
	minFarDue                 uint64
	fallDist                  map[BlockPos]int
	fallingEntities           []*FallingBlockEntitySnapshot
	brushableResets           map[BlockPos]brushableResetState
	brushableCallback         BrushableResetCallback
	anvilLanding              FallingAnvilLandingHook
	maxChainedNeighborUpdates int
	chainedDepth              int
	chainedCount              int
	suppressedNeighborUpdates int
}

func (s *BlockUpdateScheduler) enqueueWheelLocked(key scheduledUpdateKey, due uint64) {
	if due <= s.tick+tickWheelMask {
		slot := due & tickWheelMask
		s.wheel[slot] = append(s.wheel[slot], key)
		return
	}
	s.farDue = append(s.farDue, key)
	if s.minFarDue == 0 || due < s.minFarDue {
		s.minFarDue = due
	}
}

var dueSlicePool = sync.Pool{
	New: func() any {
		buf := make([]scheduledUpdate, 0, 64)
		return &buf
	},
}

var cacheSchedulers sync.Map // map[*Cache]*BlockUpdateScheduler

func init() {
	registerCacheCleanup(func(c *Cache) {
		cacheSchedulers.Delete(c)
	})
}

// BlockUpdates returns the BlockUpdateScheduler bound to c, creating it on
// first use.
func (c *Cache) BlockUpdates() *BlockUpdateScheduler {
	if s, ok := cacheSchedulers.Load(c); ok {
		return s.(*BlockUpdateScheduler)
	}
	c.ensureCopperComparatorProvider()
	created := &BlockUpdateScheduler{
		c:                         c,
		pending:                   make(map[scheduledUpdateKey]scheduledUpdate),
		fallDist:                  make(map[BlockPos]int),
		maxChainedNeighborUpdates: DefaultMaxChainedNeighborUpdates,
	}
	actual, _ := cacheSchedulers.LoadOrStore(c, created)
	return actual.(*BlockUpdateScheduler)
}

// SetFallingAnvilLandingHook registers an optional hook called when a falling
// anvil lands on a supporting block in c.
func (c *Cache) SetFallingAnvilLandingHook(hook FallingAnvilLandingHook) {
	if c == nil {
		return
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	s.anvilLanding = hook
	s.mu.Unlock()
}

// CurrentBlockTick returns the scheduler's current game tick counter.
func (c *Cache) CurrentBlockTick() uint64 {
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tick
}

// PendingBlockUpdates returns the number of scheduled block updates waiting to
// run on future ticks.
func (c *Cache) PendingBlockUpdates() int {
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// ScheduleBlockUpdate queues a block update at (x, y, z) to execute after
// delayTicks game ticks (minimum 1) with TickPriorityNormal. Duplicate schedules
// for the same position and kind keep the earliest due tick.
func (c *Cache) ScheduleBlockUpdate(x, y, z int, kind BlockUpdateKind, delayTicks int) {
	c.ScheduleBlockUpdateWithPriority(x, y, z, kind, delayTicks, TickPriorityNormal)
}

// ScheduleBlockUpdateWithPriority queues a block update at (x, y, z) to execute
// after delayTicks game ticks (minimum 1) with the given TickPriority. Duplicate
// schedules for the same position and kind keep the earliest due tick (upgrading
// priority when scheduled for the same due tick with a higher priority).
func (c *Cache) ScheduleBlockUpdateWithPriority(x, y, z int, kind BlockUpdateKind, delayTicks int, priority TickPriority) {
	if c == nil || !c.inYBounds(y) {
		return
	}
	if delayTicks < 1 {
		delayTicks = 1
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	due := s.tick + uint64(delayTicks)
	key := scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind}
	if existing, ok := s.pending[key]; ok {
		if kind == UpdateFluid {
			return
		}
		if existing.dueTick < due {
			return
		}
		if existing.dueTick == due {
			if priority < existing.priority {
				existing.priority = priority
				s.pending[key] = existing
			}
			return
		}
	}
	s.nextSeq++
	s.pending[key] = scheduledUpdate{
		pos:      key.pos,
		kind:     kind,
		dueTick:  due,
		priority: priority,
		seq:      s.nextSeq,
	}
	s.enqueueWheelLocked(key, due)
}

// RescheduleBlockUpdate queues or refreshes a block update at (x, y, z) to
// execute after delayTicks game ticks (minimum 1) with TickPriorityNormal,
// overwriting any existing due tick for the same position and kind.
func (c *Cache) RescheduleBlockUpdate(x, y, z int, kind BlockUpdateKind, delayTicks int) {
	c.RescheduleBlockUpdateWithPriority(x, y, z, kind, delayTicks, TickPriorityNormal)
}

// RescheduleBlockUpdateWithPriority queues or refreshes a block update at
// (x, y, z) to execute after delayTicks game ticks (minimum 1) with the given
// TickPriority, overwriting any existing due tick for the same position and kind.
func (c *Cache) RescheduleBlockUpdateWithPriority(x, y, z int, kind BlockUpdateKind, delayTicks int, priority TickPriority) {
	if c == nil || !c.inYBounds(y) {
		return
	}
	if delayTicks < 1 {
		delayTicks = 1
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	due := s.tick + uint64(delayTicks)
	key := scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind}
	s.nextSeq++
	s.pending[key] = scheduledUpdate{
		pos:      key.pos,
		kind:     kind,
		dueTick:  due,
		priority: priority,
		seq:      s.nextSeq,
	}
	s.enqueueWheelLocked(key, due)
}

// ScheduledBlockUpdatePriority returns the TickPriority of the pending scheduled
// update of kind at (x, y, z), or (0, false) if none is queued.
func (c *Cache) ScheduledBlockUpdatePriority(x, y, z int, kind BlockUpdateKind) (TickPriority, bool) {
	if c == nil {
		return 0, false
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.pending[scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind}]
	if !ok {
		return 0, false
	}
	return u.priority, true
}

// CancelScheduledBlockUpdate removes any pending scheduled update of kind at (x, y, z).
func (c *Cache) CancelScheduledBlockUpdate(x, y, z int, kind BlockUpdateKind) {
	if c == nil {
		return
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	delete(s.pending, scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind})
	s.mu.Unlock()
}

func (c *Cache) isHandlingBlockTick() bool {
	if c == nil {
		return false
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	v := s.inTick
	s.mu.Unlock()
	return v
}

// TickBlockUpdates advances the block update scheduler by one game tick and
// executes all updates due on or before that tick, followed by active
// `PistonMovingBlockEntity` (`minecraft:moving_piston`) progression.
func (c *Cache) TickBlockUpdates() BlockUpdateResult {
	ensureBlockUpdateTables()
	s := c.BlockUpdates()
	duePtr := dueSlicePool.Get().(*[]scheduledUpdate)
	due := (*duePtr)[:0]

	s.mu.Lock()
	s.tick++
	now := s.tick
	hasFalling := len(s.fallingEntities) > 0
	if len(s.pending) > 0 {
		slot := now & tickWheelMask
		if keys := s.wheel[slot]; len(keys) > 0 {
			for _, k := range keys {
				if u, ok := s.pending[k]; ok && u.dueTick <= now {
					due = append(due, u)
					delete(s.pending, k)
				}
			}
			s.wheel[slot] = keys[:0]
		}
		if len(s.farDue) > 0 && now >= s.minFarDue {
			kept := s.farDue[:0]
			var nextMin uint64
			for _, k := range s.farDue {
				u, ok := s.pending[k]
				if !ok {
					continue
				}
				if u.dueTick <= now {
					due = append(due, u)
					delete(s.pending, k)
				} else if u.dueTick <= now+tickWheelMask {
					s.wheel[u.dueTick&tickWheelMask] = append(s.wheel[u.dueTick&tickWheelMask], k)
				} else {
					kept = append(kept, k)
					if nextMin == 0 || u.dueTick < nextMin {
						nextMin = u.dueTick
					}
				}
			}
			s.farDue = kept
			s.minFarDue = nextMin
		}
	} else {
		slot := now & tickWheelMask
		if len(s.wheel[slot]) > 0 {
			s.wheel[slot] = s.wheel[slot][:0]
		}
		if len(s.farDue) > 0 {
			s.farDue = s.farDue[:0]
			s.minFarDue = 0
		}
	}
	if len(due) > 0 {
		s.inTick = true
	}
	s.mu.Unlock()

	var res BlockUpdateResult
	if len(due) > 0 {
		if len(due) > 1 {
			slices.SortFunc(due, func(a, b scheduledUpdate) int {
				if d := cmp.Compare(a.dueTick, b.dueTick); d != 0 {
					return d
				}
				if d := cmp.Compare(a.priority, b.priority); d != 0 {
					return d
				}
				return cmp.Compare(a.seq, b.seq)
			})
		}
		if len(due) > maxUpdatesPerTick {
			s.mu.Lock()
			for _, extra := range due[maxUpdatesPerTick:] {
				key := scheduledUpdateKey{pos: extra.pos, kind: extra.kind}
				if _, exists := s.pending[key]; !exists {
					s.pending[key] = extra
					s.enqueueWheelLocked(key, now+1)
				}
			}
			s.mu.Unlock()
			due = due[:maxUpdatesPerTick]
		}

		for _, u := range due {
			switch u.kind {
			case UpdateNeighbor:
				c.runNeighborSupportPass(u.pos.X, u.pos.Y, u.pos.Z, &res)
			case UpdateFalling:
				c.stepFallingBlock(u.pos.X, u.pos.Y, u.pos.Z, &res)
			case UpdateFluid:
				c.stepFluid(u.pos.X, u.pos.Y, u.pos.Z, &res)
			case UpdateRedstone:
				c.dispatchRedstoneTick(u.pos.X, u.pos.Y, u.pos.Z, &res)
			case UpdateFire:
				c.stepFireUpdate(u.pos.X, u.pos.Y, u.pos.Z, &res)
			}
		}

		s.mu.Lock()
		s.inTick = false
		hasFalling = len(s.fallingEntities) > 0
		s.mu.Unlock()
	}

	if cap(due) <= maxUpdatesPerTick {
		*duePtr = due[:0]
		dueSlicePool.Put(duePtr)
	}

	if hasFalling {
		c.stepAllFallingBlocks(&res)
	}
	c.stepAllMovingPistons(now, &res)
	return res
}

func (c *Cache) dispatchRedstoneTick(x, y, z int, res *BlockUpdateResult) {
	if !c.inYBounds(y) {
		return
	}
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates {
		return
	}
	switch buStateTable[state].redstoneTickKind {
	case rsTickNone:
		return
	case rsTickComposter:
		c.stepComposterUpdate(x, y, z, res)
	case rsTickCauldron:
		c.stepCauldronDripUpdate(x, y, z, res)
	case rsTickFarmland:
		c.stepFarmlandUpdate(x, y, z, res)
	case rsTickFrostedIce:
		c.stepFrostedIceUpdate(x, y, z, res)
	case rsTickEyeblossom:
		c.stepEyeblossomUpdate(x, y, z, res)
	default:
		c.stepRedstoneUpdateWithState(x, y, z, state, res)
	}
}

// StepBlockUpdates advances n game ticks and returns the combined block and
// lighting updates.
func (c *Cache) StepBlockUpdates(ticks int) BlockUpdateResult {
	var total BlockUpdateResult
	for i := 0; i < ticks; i++ {
		step := c.TickBlockUpdates()
		total.merge(step)
	}
	return total
}

// FlushBlockUpdates advances ticks until no scheduled updates, falling blocks,
// or moving pistons remain or maxTicks is reached.
func (c *Cache) FlushBlockUpdates(maxTicks int) BlockUpdateResult {
	var total BlockUpdateResult
	for i := 0; i < maxTicks && (c.PendingBlockUpdates() > 0 || c.ActiveMovingPistonCount() > 0 || c.ActiveFallingBlockCount() > 0); i++ {
		step := c.TickBlockUpdates()
		total.merge(step)
	}
	return total
}

// sixNeighborOffsets follows vanilla's NeighborUpdater.UPDATE_ORDER:
// west (-X), east (+X), down (-Y), up (+Y), north (-Z), south (+Z).
var sixNeighborOffsets = [6][3]int{
	{-1, 0, 0},
	{1, 0, 0},
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
}

var horizontalOffsets = [4][3]int{
	{-1, 0, 0},
	{1, 0, 0},
	{0, 0, -1},
	{0, 0, 1},
}

// --- Scheduled Block & Fluid Tick Persistence (Vanilla 26.1.2 `block_ticks` / `fluid_ticks`) ---

// ScheduledBlockTickEntry represents a single persisted scheduled block or
// fluid tick (vanilla Anvil `block_ticks` / `fluid_ticks` compound entry).
type ScheduledBlockTickEntry struct {
	X, Y, Z      int
	Kind         BlockUpdateKind
	Delay        int    // remaining game ticks (>= 1)
	Priority     int    // vanilla tick priority (0 = normal)
	BlockID      string // canonical block or fluid identifier (`i`)
	FallDistance int    // optional in-flight fall distance for UpdateFalling
}

// HasPendingBlockUpdate reports whether a scheduled update of `kind` is
// currently queued at (x, y, z).
func (c *Cache) HasPendingBlockUpdate(x, y, z int, kind BlockUpdateKind) bool {
	if c == nil {
		return false
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.pending[scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind}]
	return ok
}

// RemainingBlockUpdateDelay returns the remaining game ticks (>= 1) until the
// scheduled update of `kind` at (x, y, z) fires, or (0, false) if none is queued.
func (c *Cache) RemainingBlockUpdateDelay(x, y, z int, kind BlockUpdateKind) (int, bool) {
	if c == nil {
		return 0, false
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.pending[scheduledUpdateKey{pos: BlockPos{X: x, Y: y, Z: z}, kind: kind}]
	if !ok {
		return 0, false
	}
	rem := 1
	if u.dueTick > s.tick {
		rem = int(u.dueTick - s.tick)
	}
	return rem, true
}

func (c *Cache) scheduledEntryFromUpdate(tick uint64, fallDist int, u scheduledUpdate) ScheduledBlockTickEntry {
	delay := 1
	if u.dueTick > tick {
		delay = int(u.dueTick - tick)
	}
	blockID := "minecraft:air"
	if c != nil {
		st := c.GetBlock(u.pos.X, u.pos.Y, u.pos.Z)
		if u.kind == UpdateFluid {
			if fk, lvl, ok := classifyFluidState(st); ok {
				if fk == fluidLava {
					if lvl == 0 {
						blockID = "minecraft:lava"
					} else {
						blockID = "minecraft:flowing_lava"
					}
				} else {
					if lvl == 0 {
						blockID = "minecraft:water"
					} else {
						blockID = "minecraft:flowing_water"
					}
				}
			} else if info, ok := stateByID(st); ok && info.Name != "" {
				blockID = info.Name
			}
		} else if info, ok := stateByID(st); ok && info.Name != "" {
			blockID = info.Name
		}
	}
	return ScheduledBlockTickEntry{
		X:            u.pos.X,
		Y:            u.pos.Y,
		Z:            u.pos.Z,
		Kind:         u.kind,
		Delay:        delay,
		Priority:     int(u.priority),
		BlockID:      blockID,
		FallDistance: fallDist,
	}
}

func sortScheduledTickEntries(entries []ScheduledBlockTickEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Delay != entries[j].Delay {
			return entries[i].Delay < entries[j].Delay
		}
		if entries[i].Priority != entries[j].Priority {
			return entries[i].Priority < entries[j].Priority
		}
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		if entries[i].Y != entries[j].Y {
			return entries[i].Y < entries[j].Y
		}
		if entries[i].Z != entries[j].Z {
			return entries[i].Z < entries[j].Z
		}
		return entries[i].X < entries[j].X
	})
}

// ExportScheduledBlockTicks returns a deterministic snapshot of all pending
// scheduled block and fluid ticks across the cache.
func (c *Cache) ExportScheduledBlockTicks() []ScheduledBlockTickEntry {
	if c == nil {
		return nil
	}
	type pendingSnap struct {
		u        scheduledUpdate
		fallDist int
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	tick := s.tick
	raw := make([]pendingSnap, 0, len(s.pending))
	for _, u := range s.pending {
		raw = append(raw, pendingSnap{u: u, fallDist: s.fallDist[u.pos]})
	}
	s.mu.Unlock()

	out := make([]ScheduledBlockTickEntry, 0, len(raw))
	for _, item := range raw {
		out = append(out, c.scheduledEntryFromUpdate(tick, item.fallDist, item.u))
	}
	sortScheduledTickEntries(out)
	return out
}

// ImportScheduledBlockTicks queues all given scheduled block/fluid tick entries
// onto c's BlockUpdateScheduler, preserving their remaining delays and any
// in-flight falling-block distance.
func (c *Cache) ImportScheduledBlockTicks(entries []ScheduledBlockTickEntry) int {
	if c == nil || len(entries) == 0 {
		return 0
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fallDist == nil {
		s.fallDist = make(map[BlockPos]int)
	}
	imported := 0
	minY, maxY := c.yBounds()
	for _, e := range entries {
		if e.Y < minY || e.Y >= maxY {
			continue
		}
		delay := e.Delay
		if delay < 1 {
			delay = 1
		}
		due := s.tick + uint64(delay)
		pos := BlockPos{X: e.X, Y: e.Y, Z: e.Z}
		key := scheduledUpdateKey{pos: pos, kind: e.Kind}
		if existing, ok := s.pending[key]; ok && existing.dueTick <= due {
			continue
		}
		s.nextSeq++
		s.pending[key] = scheduledUpdate{
			pos:      pos,
			kind:     e.Kind,
			dueTick:  due,
			priority: TickPriority(e.Priority),
			seq:      s.nextSeq,
		}
		s.enqueueWheelLocked(key, due)
		if e.Kind == UpdateFalling && e.FallDistance > 0 {
			s.fallDist[pos] = e.FallDistance
		}
		imported++
	}
	return imported
}

// ExportChunkScheduledBlockTicks returns all pending scheduled block and fluid
// ticks located within chunk (cx, cz).
func (c *Cache) ExportChunkScheduledBlockTicks(cx, cz int32) []ScheduledBlockTickEntry {
	if c == nil {
		return nil
	}
	type pendingSnap struct {
		u        scheduledUpdate
		fallDist int
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	tick := s.tick
	var raw []pendingSnap
	for _, u := range s.pending {
		if int32(u.pos.X>>4) == cx && int32(u.pos.Z>>4) == cz {
			raw = append(raw, pendingSnap{u: u, fallDist: s.fallDist[u.pos]})
		}
	}
	s.mu.Unlock()

	out := make([]ScheduledBlockTickEntry, 0, len(raw))
	for _, item := range raw {
		out = append(out, c.scheduledEntryFromUpdate(tick, item.fallDist, item.u))
	}
	sortScheduledTickEntries(out)
	return out
}

// UnloadChunkScheduledBlockTicks extracts and removes all pending scheduled
// block and fluid ticks belonging to chunk (cx, cz) when the chunk is unloaded.
func (c *Cache) UnloadChunkScheduledBlockTicks(cx, cz int32) []ScheduledBlockTickEntry {
	if c == nil {
		return nil
	}
	type pendingSnap struct {
		u        scheduledUpdate
		fallDist int
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	tick := s.tick
	var raw []pendingSnap
	for key, u := range s.pending {
		if int32(u.pos.X>>4) == cx && int32(u.pos.Z>>4) == cz {
			raw = append(raw, pendingSnap{u: u, fallDist: s.fallDist[u.pos]})
			delete(s.pending, key)
			delete(s.fallDist, u.pos)
		}
	}
	s.mu.Unlock()

	out := make([]ScheduledBlockTickEntry, 0, len(raw))
	for _, item := range raw {
		out = append(out, c.scheduledEntryFromUpdate(tick, item.fallDist, item.u))
	}
	sortScheduledTickEntries(out)
	return out
}

// ImportChunkScheduledBlockTicks imports scheduled ticks belonging to chunk (cx, cz).
func (c *Cache) ImportChunkScheduledBlockTicks(cx, cz int32, entries []ScheduledBlockTickEntry) int {
	if c == nil || len(entries) == 0 {
		return 0
	}
	filtered := make([]ScheduledBlockTickEntry, 0, len(entries))
	for _, e := range entries {
		if int32(e.X>>4) == cx && int32(e.Z>>4) == cz {
			filtered = append(filtered, e)
		}
	}
	return c.ImportScheduledBlockTicks(filtered)
}

func inferUpdateKindFromBlockID(blockID string, isFluidList bool) BlockUpdateKind {
	if isFluidList {
		return UpdateFluid
	}
	norm := strings.ToLower(strings.TrimSpace(blockID))
	if norm != "" && !strings.HasPrefix(norm, "minecraft:") {
		norm = "minecraft:" + norm
	}
	switch norm {
	case "minecraft:water", "minecraft:lava", "minecraft:flowing_water", "minecraft:flowing_lava":
		return UpdateFluid
	case "minecraft:fire", "minecraft:soul_fire":
		return UpdateFire
	case "minecraft:sand", "minecraft:red_sand", "minecraft:gravel",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel",
		"minecraft:dragon_egg", "minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:scaffolding", "minecraft:pointed_dripstone":
		return UpdateFalling
	default:
		if strings.HasSuffix(norm, "_concrete_powder") {
			return UpdateFalling
		}
		return UpdateRedstone
	}
}

// EncodeScheduledBlockTicksNBT encodes a slice of ScheduledBlockTickEntry into
// a vanilla 26.1.2 `block_ticks` / `fluid_ticks` NBT list (`i`, `x`, `y`, `z`,
// `t`, `p`, plus `kind` and `fall_dist`).
func EncodeScheduledBlockTicksNBT(entries []ScheduledBlockTickEntry) nbt.List {
	if len(entries) == 0 {
		return nbt.List{ElemID: nbt.TagEnd}
	}
	elems := make([]nbt.Tag, 0, len(entries))
	for _, e := range entries {
		id := e.BlockID
		if id == "" {
			if e.Kind == UpdateFluid {
				id = "minecraft:water"
			} else {
				id = "minecraft:stone"
			}
		}
		delay := e.Delay
		if delay < 1 {
			delay = 1
		}
		comp := nbt.NewCompound().
			Set("i", nbt.String(id)).
			Set("x", nbt.Int(int32(e.X))).
			Set("y", nbt.Int(int32(e.Y))).
			Set("z", nbt.Int(int32(e.Z))).
			Set("t", nbt.Int(int32(delay))).
			Set("p", nbt.Int(int32(e.Priority))).
			Set("kind", nbt.Byte(int8(e.Kind)))
		if e.FallDistance > 0 {
			comp.Set("fall_dist", nbt.Int(int32(e.FallDistance)))
		}
		elems = append(elems, comp)
	}
	return nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	}
}

// DecodeScheduledBlockTicksNBT decodes a vanilla 26.1.2 `block_ticks` or
// `fluid_ticks` NBT list into ScheduledBlockTickEntry values.
func DecodeScheduledBlockTicksNBT(list nbt.List, isFluidList bool) []ScheduledBlockTickEntry {
	if len(list.Elems) == 0 {
		return nil
	}
	out := make([]ScheduledBlockTickEntry, 0, len(list.Elems))
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		var blockID string
		if tag, ok := comp.Get("i"); ok {
			if s, ok := tag.(nbt.String); ok {
				blockID = string(s)
			}
		}
		x := int(nbtAsInt(comp, "x"))
		y := int(nbtAsInt(comp, "y"))
		z := int(nbtAsInt(comp, "z"))
		delay := int(nbtAsInt(comp, "t"))
		if delay < 1 {
			delay = 1
		}
		prio := int(nbtAsInt(comp, "p"))
		fallDist := int(nbtAsInt(comp, "fall_dist"))

		kind := inferUpdateKindFromBlockID(blockID, isFluidList)
		if kTag, ok := comp.Get("kind"); ok {
			switch v := kTag.(type) {
			case nbt.Byte:
				if BlockUpdateKind(v) <= UpdateFire {
					kind = BlockUpdateKind(v)
				}
			case nbt.Int:
				if v >= 0 && BlockUpdateKind(v) <= UpdateFire {
					kind = BlockUpdateKind(v)
				}
			}
		}
		out = append(out, ScheduledBlockTickEntry{
			X:            x,
			Y:            y,
			Z:            z,
			Kind:         kind,
			Delay:        delay,
			Priority:     prio,
			BlockID:      blockID,
			FallDistance: fallDist,
		})
	}
	return out
}

// SaveChunkScheduledTicksToNBT writes the chunk's pending `block_ticks` and
// `fluid_ticks` lists onto an Anvil chunk NBT root compound.
func (c *Cache) SaveChunkScheduledTicksToNBT(cx, cz int32, chunkRoot *nbt.Compound) {
	if c == nil || chunkRoot == nil {
		return
	}
	all := c.ExportChunkScheduledBlockTicks(cx, cz)
	var blockEntries, fluidEntries []ScheduledBlockTickEntry
	for _, e := range all {
		if e.Kind == UpdateFluid {
			fluidEntries = append(fluidEntries, e)
		} else {
			blockEntries = append(blockEntries, e)
		}
	}
	chunkRoot.Set("block_ticks", EncodeScheduledBlockTicksNBT(blockEntries))
	chunkRoot.Set("fluid_ticks", EncodeScheduledBlockTicksNBT(fluidEntries))
}

// LoadChunkScheduledTicksFromNBT restores `block_ticks` and `fluid_ticks` from
// an Anvil chunk NBT root compound onto c's BlockUpdateScheduler.
func (c *Cache) LoadChunkScheduledTicksFromNBT(cx, cz int32, chunkRoot *nbt.Compound) int {
	if c == nil || chunkRoot == nil {
		return 0
	}
	imported := 0
	if btTag, ok := chunkRoot.Get("block_ticks"); ok {
		if list, ok := btTag.(nbt.List); ok {
			imported += c.ImportChunkScheduledBlockTicks(cx, cz, DecodeScheduledBlockTicksNBT(list, false))
		}
	}
	if ftTag, ok := chunkRoot.Get("fluid_ticks"); ok {
		if list, ok := ftTag.(nbt.List); ok {
			imported += c.ImportChunkScheduledBlockTicks(cx, cz, DecodeScheduledBlockTicksNBT(list, true))
		}
	}
	return imported
}
