// Core block-update scheduler, result and event types, priority tick queue,
// cache cleanup hook, tick dispatch, and Anvil block_ticks / fluid_ticks NBT
// persistence.

package world

import (
	"cmp"
	"slices"
	"sort"
	"strconv"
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

func (c *Cache) scheduledEntryFromUpdateLocked(s *BlockUpdateScheduler, u scheduledUpdate) ScheduledBlockTickEntry {
	delay := 1
	if u.dueTick > s.tick {
		delay = int(u.dueTick - s.tick)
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
		FallDistance: s.fallDist[u.pos],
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
	s := c.BlockUpdates()
	s.mu.Lock()
	raw := make([]scheduledUpdate, 0, len(s.pending))
	for _, u := range s.pending {
		raw = append(raw, u)
	}
	out := make([]ScheduledBlockTickEntry, 0, len(raw))
	for _, u := range raw {
		out = append(out, c.scheduledEntryFromUpdateLocked(s, u))
	}
	s.mu.Unlock()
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
	s := c.BlockUpdates()
	s.mu.Lock()
	var out []ScheduledBlockTickEntry
	for _, u := range s.pending {
		if int32(u.pos.X>>4) == cx && int32(u.pos.Z>>4) == cz {
			out = append(out, c.scheduledEntryFromUpdateLocked(s, u))
		}
	}
	s.mu.Unlock()
	sortScheduledTickEntries(out)
	return out
}

// UnloadChunkScheduledBlockTicks extracts and removes all pending scheduled
// block and fluid ticks belonging to chunk (cx, cz) when the chunk is unloaded.
func (c *Cache) UnloadChunkScheduledBlockTicks(cx, cz int32) []ScheduledBlockTickEntry {
	if c == nil {
		return nil
	}
	s := c.BlockUpdates()
	s.mu.Lock()
	var out []ScheduledBlockTickEntry
	for key, u := range s.pending {
		if int32(u.pos.X>>4) == cx && int32(u.pos.Z>>4) == cz {
			out = append(out, c.scheduledEntryFromUpdateLocked(s, u))
			delete(s.pending, key)
			delete(s.fallDist, u.pos)
		}
	}
	s.mu.Unlock()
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

// --- Flat [totalBlockStates] lookup tables, chunk-cached reader, and pooled open-addressing sets ---

const (
	buDirWest  uint8 = 0 // -1,  0,  0
	buDirEast  uint8 = 1 // +1,  0,  0
	buDirDown  uint8 = 2 //  0, -1,  0
	buDirUp    uint8 = 3 //  0, +1,  0
	buDirNorth uint8 = 4 //  0,  0, -1
	buDirSouth uint8 = 5 //  0,  0, +1
	buDirNone  uint8 = 6
)

var buDirOffsets = [6][3]int{
	{-1, 0, 0},
	{1, 0, 0},
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
}

func buDirFromOffset(dx, dy, dz int) uint8 {
	switch {
	case dx == -1 && dy == 0 && dz == 0:
		return buDirWest
	case dx == 1 && dy == 0 && dz == 0:
		return buDirEast
	case dx == 0 && dy == -1 && dz == 0:
		return buDirDown
	case dx == 0 && dy == 1 && dz == 0:
		return buDirUp
	case dx == 0 && dy == 0 && dz == -1:
		return buDirNorth
	case dx == 0 && dy == 0 && dz == 1:
		return buDirSouth
	default:
		return buDirNone
	}
}

const (
	buFlagAir uint64 = 1 << iota
	buFlagConductiveSolid
	buFlagRedstoneComponent
	buFlagHasAnalogOutput
	buFlagSturdySupport
	buFlagSoilOrFarmland
	buFlagSugarCaneSoil
	buFlagSnowBlockOrLayer
	buFlagFallingBlock
	buFlagConcretePowder
	buFlagCanFluidReplaceNonFluid
	buFlagSponge
	buFlagWetSponge
	buFlagRedstoneWire
	buFlagObserver
	buFlagNoteBlock
	buFlagTNT
	buFlagCopperBulb
	buFlagBell
	buFlagFenceGate
	buFlagNeedsPlacementReaction
	buFlagScheduleCandidate
	buFlagHasPartnerBreak
	buFlagNeedsOldStateCleanup
	buFlagPostPlacementSpecial
	buFlagPistonDestroyOnPush
	buFlagCanPistonPush
	buFlagNetherPortal
	buFlagBubbleColumn
	buFlagTripwireOrHook
	buFlagHasRedstoneSupport
	buFlagPoweredOrLit
	buFlagLockedOrSubtract
	buFlagAnvil
	buFlagDispenserOrDropper
	buFlagTrappedChest
	buFlagBarrel
	buFlagEnderChest
	buFlagPairableChest
	buFlagProjectileButton
	buFlagMobOnlyPlate
	buFlagButton
	buFlagPressurePlate
	buFlagLightningRod
	buFlagWeightedPlate
	buFlagLiveCoral
	buFlagRemovableAquatic
	buFlagWaterReplacement
	buFlagUpperHalf
	buFlagDoor
	buFlagTrapdoor
	buFlagRepeater
	buFlagComparator
	buFlagRedstoneTorch
	buFlagRedstoneWallTorch
	buFlagPistonBase
	buFlagSugarCane
	buFlagCactus
	buFlagFrostedIce
	buFlagSandOrRedSand
	buFlagPointedDripstone
)

const buFlagReactiveNeighborMask = buFlagObserver | buFlagNoteBlock | buFlagTNT | buFlagCopperBulb | buFlagBell | buFlagFenceGate

const (
	buFluidKindMask   uint8 = 0x03
	buFluidLevelShift uint8 = 2
	buFluidLevelMask  uint8 = 0x0f
	buFluidStandalone uint8 = 0x40
	buFluidWaterlog   uint8 = 0x80
)

const (
	supportNone uint8 = iota
	supportNetherPortal
	supportPistonHead
	supportSnowy
	supportNoteBlock
	supportCampfire
	supportCandle
	supportSoulFire
	supportFire
	supportStairs
	supportFence
	supportPaneOrBars
	supportWall
	supportFenceGate
	supportBell
	supportVine
	supportGlowLichen
	supportSculkVein
	supportPaleHangingMoss
	supportAmethyst
	supportChorus
	supportPointedDripstone
	supportWallMounted
	supportCeiling
	supportCactus
	supportSugarCane
	supportKelp
	supportDoubleHeight
	supportPitcherCrop
	supportPlant
	supportCocoa
	supportFarmland
	supportFloor
)

const (
	mechNone uint8 = iota
	mechRedstoneTorch
	mechRepeater
	mechComparator
	mechDoor
	mechTrapdoor
	mechFenceGate
	mechRedstoneLamp
	mechNoteBlock
	mechDispenser
	mechCrafter
	mechCommandBlock
	mechStructureBlock
	mechHopper
	mechRail
	mechPiston
	mechSkull
)

const (
	rsSourceNone uint8 = iota
	rsSourceWeakOnly
	rsSourceDirOnly
	rsSourceAttached
	rsSourceTorch
	rsSourceWire
	rsSourceCalibSculk
	rsSourceComparator
	rsSourceJukebox
	rsSourceTrappedChest
)

const (
	rsTickNone uint8 = iota
	rsTickButton
	rsTickPressurePlate
	rsTickRedstoneLamp
	rsTickObserver
	rsTickTarget
	rsTickLightningRod
	rsTickTripwire
	rsTickTripwireHook
	rsTickPiston
	rsTickRepeater
	rsTickComparator
	rsTickRedstoneTorch
	rsTickDispenser
	rsTickCrafter
	rsTickCommandBlock
	rsTickComposter
	rsTickCauldron
	rsTickFarmland
	rsTickFrostedIce
	rsTickEyeblossom
)

const (
	wireConnNone uint8 = 0
	wireConnSide uint8 = 1
	wireConnUp   uint8 = 2
)

type buStateMeta struct {
	flags            uint64
	blockTypeID      uint16
	toggleState      uint16
	auxState         uint16
	fluidInfo        uint8
	supportKind      uint8
	supportDir       uint8
	mechKind         uint8
	rsSourceKind     uint8
	rsPower          uint8
	rsDir            uint8
	wireMasks        uint8 // bits 0..3: wireConnectMask (N,S,W,E); bits 4..7: wirePointMask (N,S,W,E)
	redstoneTickKind uint8
	extraByte        uint8 // repeater delay (1..4) or button delay (20/30)
}

var (
	buTableOnce           sync.Once
	buStateTable          [totalBlockStates]buStateMeta
	waterLevelStates      [16]uint16
	lavaLevelStates       [16]uint16
	wireStateTable        [3][3][3][3][16]uint16
	stateObsidian         uint16
	stateCobblestone      uint16
	stateWetSponge        uint16
	stateDrySponge        uint16
	stateKelpTip          uint16
	stateCaveVinesTip     [2]uint16 // 0=berries false, 1=berries true
	stateWeepingVinesTip  uint16
	stateTwistingVinesTip uint16
	stateMelonStem7       uint16
	statePumpkinStem7     uint16
)

func ensureBlockUpdateTables() {
	buTableOnce.Do(buildBlockUpdateTables)
}

func buWireConnIdx(s string) uint8 {
	switch s {
	case "side":
		return wireConnSide
	case "up":
		return wireConnUp
	default:
		return wireConnNone
	}
}

func lookupSinglePropOverride(lookup *blockStateLookup, props map[string]string, key, value string) (uint16, bool) {
	if lookup == nil {
		return StateAir, false
	}
	idx := 0
	for i := range lookup.axes {
		ax := &lookup.axes[i]
		valIdx := ax.defaultIdx
		var override string
		var present bool
		if ax.key == key {
			override = value
			present = true
		} else if props != nil {
			override, present = props[ax.key]
		}
		if present {
			if ax.valueMap != nil {
				vi, ok := ax.valueMap[override]
				if !ok {
					return lookup.defaultID, true
				}
				valIdx = vi
			} else {
				found := -1
				for j, v := range ax.values {
					if v == override {
						found = j
						break
					}
				}
				if found < 0 {
					return lookup.defaultID, true
				}
				valIdx = found
			}
		}
		idx += valIdx * ax.stride
	}
	if idx < len(lookup.table) {
		if encoded := lookup.table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.defaultID, true
}

func buildBlockUpdateTables() {
	stateByIDOnce.Do(buildStateTable)

	if id, ok := defaultByName["minecraft:obsidian"]; ok {
		stateObsidian = id
	}
	if id, ok := defaultByName["minecraft:cobblestone"]; ok {
		stateCobblestone = id
	} else {
		stateCobblestone = StateStone
	}
	if id, ok := defaultByName["minecraft:wet_sponge"]; ok {
		stateWetSponge = id
	}
	if id, ok := defaultByName["minecraft:sponge"]; ok {
		stateDrySponge = id
	}
	if id, ok := defaultByName["minecraft:kelp"]; ok {
		stateKelpTip = id
	}
	if id, ok := nameToStateID("minecraft:cave_vines", map[string]string{"berries": "false"}); ok {
		stateCaveVinesTip[0] = id
	}
	if id, ok := nameToStateID("minecraft:cave_vines", map[string]string{"berries": "true"}); ok {
		stateCaveVinesTip[1] = id
	}
	if id, ok := defaultByName["minecraft:weeping_vines"]; ok {
		stateWeepingVinesTip = id
	}
	if id, ok := defaultByName["minecraft:twisting_vines"]; ok {
		stateTwistingVinesTip = id
	}
	if id, ok := nameToStateID("minecraft:melon_stem", map[string]string{"age": "7"}); ok {
		stateMelonStem7 = id
	}
	if id, ok := nameToStateID("minecraft:pumpkin_stem", map[string]string{"age": "7"}); ok {
		statePumpkinStem7 = id
	}

	nameToTypeID := make(map[string]uint16, len(defaultByName))
	var nextTypeID uint16 = 1

	for rawID := 0; rawID < totalBlockStates; rawID++ {
		id := uint16(rawID)
		info := stateByIDTable[rawID]
		name := info.Name
		if name == "" {
			continue
		}
		props := info.Properties
		lookup := blockLookupByName[name]

		typeID := nameToTypeID[name]
		if typeID == 0 {
			typeID = nextTypeID
			nextTypeID++
			nameToTypeID[name] = typeID
		}

		var m buStateMeta
		m.blockTypeID = typeID
		m.supportDir = buDirNone
		m.rsDir = buDirNone

		var flags uint64
		air := isAirState(id)
		if air {
			flags |= buFlagAir
		}

		// --- Fluid classification ---
		var fk fluidKind
		var flvl int
		var standalone bool
		waterlogged := props["waterlogged"] == "true"
		switch name {
		case "minecraft:water":
			fk = fluidWater
			flvl, _ = strconv.Atoi(props["level"])
			standalone = true
			if flvl >= 0 && flvl < 16 {
				waterLevelStates[flvl] = id
			}
		case "minecraft:lava":
			fk = fluidLava
			flvl, _ = strconv.Atoi(props["level"])
			standalone = true
			if flvl >= 0 && flvl < 16 {
				lavaLevelStates[flvl] = id
			}
		case "minecraft:bubble_column", "minecraft:kelp", "minecraft:kelp_plant",
			"minecraft:seagrass", "minecraft:tall_seagrass":
			fk = fluidWater
			flvl = 0
		default:
			if waterlogged {
				fk = fluidWater
				flvl = 0
			}
		}
		fi := uint8(fk) & buFluidKindMask
		fi |= (uint8(flvl) & buFluidLevelMask) << buFluidLevelShift
		if standalone {
			fi |= buFluidStandalone
		}
		if waterlogged {
			fi |= buFluidWaterlog
		}
		m.fluidInfo = fi

		// --- canFluidReplace (non-standalone-fluid case) ---
		if air || IsPowderSnowBlock(id) || IsSnowLayerBlock(id) {
			flags |= buFlagCanFluidReplaceNonFluid
		} else if !standalone && stateFlags(id)&flagBlocksMotion == 0 && props["waterlogged"] == "" &&
			!strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_sign") && !strings.HasSuffix(name, "_banner") {
			switch name {
			case "minecraft:ladder", "minecraft:sugar_cane", "minecraft:bubble_column",
				"minecraft:nether_portal", "minecraft:end_portal", "minecraft:end_gateway",
				"minecraft:structure_void",
				"minecraft:cactus", "minecraft:kelp", "minecraft:kelp_plant",
				"minecraft:seagrass", "minecraft:tall_seagrass":
			default:
				flags |= buFlagCanFluidReplaceNonFluid
			}
		}

		// --- Sturdy / soil / snow / falling / concrete powder ---
		if !air && !standalone {
			if isFaceSturdy(id) || isSolidState(id) ||
				strings.HasSuffix(name, "_leaves") || strings.HasSuffix(name, "_glass") {
				flags |= buFlagSturdySupport
			}
		}
		switch name {
		case "minecraft:grass_block", "minecraft:dirt", "minecraft:coarse_dirt",
			"minecraft:podzol", "minecraft:rooted_dirt", "minecraft:mycelium",
			"minecraft:farmland", "minecraft:mud", "minecraft:muddy_mangrove_roots",
			"minecraft:moss_block", "minecraft:pale_moss_block":
			flags |= buFlagSoilOrFarmland | buFlagSugarCaneSoil
		case "minecraft:sand", "minecraft:red_sand", "minecraft:suspicious_sand":
			flags |= buFlagSugarCaneSoil
		}
		if name == "minecraft:sand" || name == "minecraft:red_sand" {
			flags |= buFlagSandOrRedSand
		}
		switch name {
		case "minecraft:snow", "minecraft:snow_block", "minecraft:powder_snow":
			flags |= buFlagSnowBlockOrLayer
		}
		switch name {
		case "minecraft:sand", "minecraft:red_sand", "minecraft:gravel",
			"minecraft:suspicious_sand", "minecraft:suspicious_gravel",
			"minecraft:dragon_egg",
			"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil":
			flags |= buFlagFallingBlock
		default:
			if strings.HasSuffix(name, "_concrete_powder") {
				flags |= buFlagFallingBlock | buFlagConcretePowder
				if concID, ok := defaultByName[strings.TrimSuffix(name, "_powder")]; ok {
					m.toggleState = concID
				}
			}
		}
		if name == "minecraft:anvil" || name == "minecraft:chipped_anvil" || name == "minecraft:damaged_anvil" {
			flags |= buFlagAnvil
		}
		if name == "minecraft:sponge" {
			flags |= buFlagSponge
		}
		if name == "minecraft:wet_sponge" {
			flags |= buFlagWetSponge
		}
		if name == "minecraft:redstone_wire" {
			flags |= buFlagRedstoneWire
			n := buWireConnIdx(props["north"])
			s := buWireConnIdx(props["south"])
			e := buWireConnIdx(props["east"])
			w := buWireConnIdx(props["west"])
			p, _ := strconv.Atoi(props["power"])
			if p >= 0 && p <= MaxRedstonePower {
				wireStateTable[n][s][e][w][p] = id
			}
		}
		if name == "minecraft:observer" {
			flags |= buFlagObserver
		}
		if name == "minecraft:note_block" {
			flags |= buFlagNoteBlock
		}
		if IsTNTBlock(id) {
			flags |= buFlagTNT
		}
		if IsCopperBulbBlock(id) {
			flags |= buFlagCopperBulb
		}
		if IsBellBlock(id) {
			flags |= buFlagBell
		}
		if IsFenceGateBlock(id) {
			flags |= buFlagFenceGate
		}
		if name == "minecraft:nether_portal" {
			flags |= buFlagNetherPortal
		}
		if IsBubbleColumnBlock(id) {
			flags |= buFlagBubbleColumn
		}
		if name == "minecraft:tripwire" || name == "minecraft:tripwire_hook" {
			flags |= buFlagTripwireOrHook
		}
		if name == "minecraft:dispenser" || name == "minecraft:dropper" {
			flags |= buFlagDispenserOrDropper
		}
		if name == "minecraft:trapped_chest" {
			flags |= buFlagTrappedChest
		}
		if name == "minecraft:barrel" {
			flags |= buFlagBarrel
		}
		if name == "minecraft:ender_chest" {
			flags |= buFlagEnderChest
		}
		if name == "minecraft:chest" || name == "minecraft:trapped_chest" || IsCopperChestBlock(id) {
			flags |= buFlagPairableChest
		}
		if strings.HasSuffix(name, "_button") {
			flags |= buFlagButton
			if name == "minecraft:stone_button" || name == "minecraft:polished_blackstone_button" {
				m.extraByte = StoneButtonTickDelay
			} else {
				flags |= buFlagProjectileButton
				m.extraByte = WoodButtonTickDelay
			}
		}
		if strings.HasSuffix(name, "_pressure_plate") {
			flags |= buFlagPressurePlate
			if name == "minecraft:stone_pressure_plate" || name == "minecraft:polished_blackstone_pressure_plate" {
				flags |= buFlagMobOnlyPlate
			}
			if name == "minecraft:light_weighted_pressure_plate" || name == "minecraft:heavy_weighted_pressure_plate" {
				flags |= buFlagWeightedPlate
			}
		}
		if strings.HasSuffix(name, "lightning_rod") {
			flags |= buFlagLightningRod
		}
		if IsLiveCoralAny(id) {
			flags |= buFlagLiveCoral
		}
		if isRemovableAquaticPlant(id) {
			flags |= buFlagRemovableAquatic
		}
		if waterlogged || name == "minecraft:seagrass" || name == "minecraft:tall_seagrass" ||
			name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
			flags |= buFlagWaterReplacement
		}
		if props["half"] == "upper" {
			flags |= buFlagUpperHalf
		}
		if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
			flags |= buFlagDoor
		}
		if strings.HasSuffix(name, "_trapdoor") {
			flags |= buFlagTrapdoor
		}
		if name == "minecraft:repeater" {
			flags |= buFlagRepeater
			d, err := strconv.Atoi(props["delay"])
			if err != nil || d < 1 {
				d = 1
			} else if d > 4 {
				d = 4
			}
			m.extraByte = uint8(d)
		}
		if name == "minecraft:comparator" {
			flags |= buFlagComparator
		}
		if name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" {
			flags |= buFlagRedstoneTorch
			if name == "minecraft:redstone_wall_torch" {
				flags |= buFlagRedstoneWallTorch
			}
		}
		if name == "minecraft:piston" || name == "minecraft:sticky_piston" {
			flags |= buFlagPistonBase
		}
		if name == "minecraft:sugar_cane" {
			flags |= buFlagSugarCane
		}
		if name == "minecraft:cactus" {
			flags |= buFlagCactus
		}
		if name == "minecraft:frosted_ice" {
			flags |= buFlagFrostedIce
		}
		if name == "minecraft:pointed_dripstone" {
			flags |= buFlagPointedDripstone
		}

		// --- Redstone component & conductive solid & analog output ---
		rsComp := isRedstoneComponentName(name)
		if rsComp {
			flags |= buFlagRedstoneComponent
		}
		if !air && fk == fluidNone {
			conductive := true
			if rsComp &&
				name != "minecraft:note_block" &&
				name != "minecraft:dispenser" &&
				name != "minecraft:dropper" &&
				name != "minecraft:crafter" &&
				name != "minecraft:redstone_lamp" &&
				name != "minecraft:target" &&
				!IsCommandBlockName(name) &&
				name != "minecraft:structure_block" {
				conductive = false
			}
			if conductive && (strings.HasSuffix(name, "_glass") || strings.HasSuffix(name, "_stained_glass") ||
				strings.HasSuffix(name, "_glass_pane") || strings.HasSuffix(name, "_leaves") ||
				strings.HasSuffix(name, "_slab") || strings.HasSuffix(name, "_stairs") ||
				strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_fence_gate") ||
				strings.HasSuffix(name, "_wall") || strings.HasSuffix(name, "_carpet") ||
				strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
				strings.HasSuffix(name, "_bed") || strings.HasSuffix(name, "_candle") ||
				strings.HasSuffix(name, "_amethyst_bud")) {
				conductive = false
			}
			if conductive {
				switch name {
				case "minecraft:glowstone", "minecraft:sea_lantern", "minecraft:ice",
					"minecraft:frosted_ice", "minecraft:beacon", "minecraft:conduit",
					"minecraft:TNT", "minecraft:tnt", "minecraft:Hopper", "minecraft:hopper",
					"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron",
					"minecraft:powder_snow_cauldron", "minecraft:scaffolding", "minecraft:ladder",
					"minecraft:cobweb", "minecraft:snow", "minecraft:Azalea", "minecraft:azalea",
					"minecraft:flowering_azalea", "minecraft:spawner", "minecraft:trial_spawner",
					"minecraft:vault", "minecraft:end_portal_frame", "minecraft:enchanting_table",
					"minecraft:lectern", "minecraft:composter", "minecraft:bamboo",
					"minecraft:cactus", "minecraft:sugar_cane", "minecraft:anvil",
					"minecraft:chipped_anvil", "minecraft:damaged_anvil", "minecraft:farmland",
					"minecraft:dirt_path", "minecraft:sculk_shrieker", "minecraft:decorated_pot":
					conductive = false
				}
			}
			if conductive && isSolidState(id) {
				flags |= buFlagConductiveSolid
			}
		}

		// --- hasAnalogOutputSignal ---
		switch name {
		case "minecraft:jukebox", "minecraft:lectern", "minecraft:composter",
			"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron",
			"minecraft:cake", "minecraft:end_portal_frame", "minecraft:respawn_anchor",
			"minecraft:beehive", "minecraft:bee_nest", "minecraft:brewing_stand",
			"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
			"minecraft:dispenser", "minecraft:dropper", "minecraft:hopper",
			"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
			"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
			"minecraft:chiseled_bookshelf", "minecraft:decorated_pot", "minecraft:crafter",
			"minecraft:command_block", "minecraft:repeating_command_block", "minecraft:chain_command_block",
			"minecraft:detector_rail":
			flags |= buFlagHasAnalogOutput
		default:
			if IsCandleCakeBlockName(name) || IsCopperBulbBlock(id) || IsCopperGolemStatueBlock(id) ||
				IsCopperChestBlock(id) || strings.HasSuffix(name, "shulker_box") {
				flags |= buFlagHasAnalogOutput
			}
		}

		// --- Piston push / destroy rules ---
		if computePistonDestroyOnPush(id, name, air, standalone) {
			flags |= buFlagPistonDestroyOnPush
		}
		if computeCanPistonPush(id, name, props, air) {
			flags |= buFlagCanPistonPush
		}

		// --- Placement / Schedule / Cleanup / Post-placement / Partner-break fast gates ---
		if flags&buFlagConcretePowder != 0 || IsFireBlock(id) || IsSoulFireBlock(id) ||
			IsNoteBlock(id) || CanBlockBeWaterlogged(id) ||
			(strings.HasSuffix(name, "_slab") && props["type"] == "double" && props["waterlogged"] == "true") ||
			IsScaffoldingBlock(id) || IsPointedDripstoneBlock(id) || name == "minecraft:farmland" ||
			IsLanternBlock(id) || IsCandleBlock(id) || IsStairsBlock(id) || IsFenceBlock(id) ||
			IsPaneOrBarsBlock(id) || IsWallBlock(id) || IsSkullOrHeadBlock(id) || IsFenceGateBlock(id) ||
			IsBellBlock(id) || IsPaleHangingMossBlock(id) || IsCopperBulbBlock(id) ||
			name == "minecraft:campfire" || name == "minecraft:soul_campfire" ||
			IsChorusPlantBlock(id) || IsMultifaceGrowthBlock(id) || props["snowy"] != "" {
			flags |= buFlagNeedsPlacementReaction
		}

		if flags&buFlagFallingBlock != 0 || IsScaffoldingBlock(id) || IsPointedDripstoneBlock(id) ||
			name == "minecraft:farmland" || (name == "minecraft:composter" && props["level"] == "7") ||
			flags&buFlagLiveCoral != 0 || fk != fluidNone ||
			name == "minecraft:soul_sand" || name == "minecraft:magma_block" || IsFireBlock(id) {
			flags |= buFlagScheduleCandidate
		}

		if name == "minecraft:piston" || name == "minecraft:sticky_piston" ||
			name == "minecraft:piston_head" || name == "minecraft:moving_piston" ||
			flags&buFlagPairableChest != 0 || strings.HasSuffix(name, "_bed") ||
			((props["half"] == "lower" || props["half"] == "upper") && (isDoubleHeightBlock(name) || name == "minecraft:pitcher_crop")) {
			flags |= buFlagHasPartnerBreak
		}

		if name == "minecraft:observer" || name == "minecraft:piston" || name == "minecraft:sticky_piston" ||
			name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" ||
			name == "minecraft:nether_portal" || IsCommandBlock(id) || IsStructureBlock(id) ||
			IsJigsawBlock(id) || IsBrushableBlock(id) {
			flags |= buFlagNeedsOldStateCleanup
		}

		if IsAnyFireBlock(id) || IsFrostedIceBlock(id) || name == "minecraft:wet_sponge" ||
			name == "minecraft:sponge" || fk != fluidNone ||
			name == "minecraft:blue_ice" || name == "minecraft:soul_soil" ||
			IsCopperDoorBlock(id) || IsCopperChestBlock(id) || flags&buFlagHasPartnerBreak != 0 ||
			flags&buFlagTripwireOrHook != 0 || IsPointedDripstoneBlock(id) ||
			isLogOrStemBlock(id) || isLeafBlock(id) ||
			IsCopperBulbBlock(id) || IsCopperGolemStatueBlock(id) {
			flags |= buFlagPostPlacementSpecial
		}

		// --- Support kind & direction ---
		switch {
		case name == "minecraft:nether_portal":
			m.supportKind = supportNetherPortal
		case name == "minecraft:piston_head":
			m.supportKind = supportPistonHead
		case props["snowy"] != "":
			m.supportKind = supportSnowy
			if props["snowy"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "snowy", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "snowy", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:note_block":
			m.supportKind = supportNoteBlock
		case name == "minecraft:campfire" || name == "minecraft:soul_campfire":
			m.supportKind = supportCampfire
		case IsCandleBlockName(name):
			m.supportKind = supportCandle
			if waterlogged && props["lit"] == "true" {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:soul_fire":
			m.supportKind = supportSoulFire
		case name == "minecraft:fire":
			m.supportKind = supportFire
		case IsStairsBlock(id):
			m.supportKind = supportStairs
		case IsFenceBlock(id):
			m.supportKind = supportFence
		case IsPaneOrBarsBlock(id):
			m.supportKind = supportPaneOrBars
		case IsWallBlock(id):
			m.supportKind = supportWall
		case IsFenceGateBlock(id):
			m.supportKind = supportFenceGate
		case name == "minecraft:bell":
			m.supportKind = supportBell
		case name == "minecraft:vine":
			m.supportKind = supportVine
		case name == "minecraft:glow_lichen":
			m.supportKind = supportGlowLichen
		case name == "minecraft:sculk_vein" || name == "minecraft:resin_clump":
			m.supportKind = supportSculkVein
		case name == "minecraft:pale_hanging_moss":
			m.supportKind = supportPaleHangingMoss
		case IsAmethystBudOrClusterBlock(id):
			m.supportKind = supportAmethyst
		case IsChorusPlantBlock(id) || IsChorusFlowerBlock(id):
			m.supportKind = supportChorus
		case name == "minecraft:pointed_dripstone":
			m.supportKind = supportPointedDripstone
		default:
			if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
				m.supportKind = supportWallMounted
				m.supportDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
			} else if requiresCeilingSupport(name, props) {
				m.supportKind = supportCeiling
			} else if name == "minecraft:cactus" {
				m.supportKind = supportCactus
			} else if name == "minecraft:sugar_cane" {
				m.supportKind = supportSugarCane
			} else if name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
				m.supportKind = supportKelp
			} else if isDoubleHeightBlock(name) {
				m.supportKind = supportDoubleHeight
			} else if name == "minecraft:pitcher_crop" {
				m.supportKind = supportPitcherCrop
			} else if isPlantRequiringSoil(name) {
				m.supportKind = supportPlant
			} else if name == "minecraft:cocoa" {
				m.supportKind = supportCocoa
			} else if name == "minecraft:farmland" {
				m.supportKind = supportFarmland
			} else if requiresFloorSupport(name, props) {
				m.supportKind = supportFloor
			}
		}

		// --- Redstone wire connect mask (bits 0..3) & wire point mask (bits 4..7) ---
		var wireMasks uint8
		for i, d := range cardinalDirs {
			if computeCanWireConnectHorizontally(name, props, d.name) {
				wireMasks |= 1 << uint(i)
			}
		}
		if name == "minecraft:redstone_wire" {
			for i, d := range cardinalDirs {
				if isWirePointingToward(props, d.name, d.opposite) {
					wireMasks |= 1 << uint(i+4)
				}
			}
		}
		m.wireMasks = wireMasks

		// --- Redstone mechanism kind (propagateRedstoneAround) ---
		switch {
		case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
			m.mechKind = mechRedstoneTorch
			if props["lit"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:repeater":
			m.mechKind = mechRepeater
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
			if props["locked"] == "true" {
				flags |= buFlagLockedOrSubtract
				if flipped, ok := lookupSinglePropOverride(lookup, props, "locked", "false"); ok {
					m.auxState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "locked", "true"); ok {
					m.auxState = flipped
				}
			}
		case name == "minecraft:comparator":
			m.mechKind = mechComparator
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
			if props["mode"] == "subtract" {
				flags |= buFlagLockedOrSubtract
				if flipped, ok := lookupSinglePropOverride(lookup, props, "mode", "compare"); ok {
					m.auxState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "mode", "subtract"); ok {
					m.auxState = flipped
				}
			}
		case flags&buFlagDoor != 0:
			m.mechKind = mechDoor
		case flags&buFlagTrapdoor != 0:
			m.mechKind = mechTrapdoor
		case flags&buFlagFenceGate != 0:
			m.mechKind = mechFenceGate
		case name == "minecraft:redstone_lamp":
			m.mechKind = mechRedstoneLamp
			if props["lit"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:note_block":
			m.mechKind = mechNoteBlock
		case name == "minecraft:dispenser" || name == "minecraft:dropper":
			m.mechKind = mechDispenser
			if props["triggered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "triggered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "triggered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:crafter":
			m.mechKind = mechCrafter
		case IsCommandBlockName(name):
			m.mechKind = mechCommandBlock
		case name == "minecraft:structure_block":
			m.mechKind = mechStructureBlock
		case name == "minecraft:hopper":
			m.mechKind = mechHopper
			if props["enabled"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "enabled", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "enabled", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:powered_rail" || name == "minecraft:activator_rail":
			m.mechKind = mechRail
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:piston" || name == "minecraft:sticky_piston":
			m.mechKind = mechPiston
		case IsSkullOrHeadBlockName(name):
			m.mechKind = mechSkull
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		}

		// Additional toggle states for inputs/sensors
		switch {
		case name == "minecraft:lever":
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case flags&buFlagButton != 0 || flags&buFlagLightningRod != 0:
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:target":
			if zero, ok := lookupSinglePropOverride(lookup, props, "power", "0"); ok {
				m.toggleState = zero
			}
		case flags&buFlagPressurePlate != 0:
			if flags&buFlagWeightedPlate != 0 {
				if zero, ok := lookupSinglePropOverride(lookup, props, "power", "0"); ok {
					m.toggleState = zero
				}
			} else if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		}

		// --- Redstone source metadata (emittedSignalFromSource) ---
		switch name {
		case "minecraft:redstone_block":
			m.rsSourceKind = rsSourceWeakOnly
			m.rsPower = MaxRedstonePower
		case "minecraft:jukebox":
			m.rsSourceKind = rsSourceJukebox
		case "minecraft:target", "minecraft:daylight_detector":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceWeakOnly
			}
		case "minecraft:observer":
			if props["powered"] == "true" {
				bx, by, bz := ObserverOutputPos(0, 0, 0, props["facing"])
				m.rsSourceKind = rsSourceDirOnly
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirFromOffset(bx, by, bz)
			}
		case "minecraft:lightning_rod":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
					m.rsDir = buDirFromOffset(dx, dy, dz)
				}
			}
		case "minecraft:tripwire_hook":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:lectern", "minecraft:detector_rail":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirDown
			}
		case "minecraft:trapped_chest":
			m.rsSourceKind = rsSourceTrappedChest
		case "minecraft:lever":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if sup, ok := attachedSupportPos(0, 0, 0, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:redstone_torch":
			if props["lit"] == "true" {
				m.rsSourceKind = rsSourceTorch
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirDown
			}
		case "minecraft:redstone_wall_torch":
			if props["lit"] == "true" {
				m.rsSourceKind = rsSourceTorch
				m.rsPower = MaxRedstonePower
				if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:repeater":
			outDX, outDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(outDX, 0, outDZ)
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceDirOnly
				m.rsPower = MaxRedstonePower
			}
		case "minecraft:comparator":
			outDX, outDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(outDX, 0, outDZ)
			m.rsSourceKind = rsSourceComparator
		case "minecraft:light_weighted_pressure_plate", "minecraft:heavy_weighted_pressure_plate",
			"minecraft:sculk_sensor":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceAttached
				m.rsDir = buDirDown
			}
		case "minecraft:calibrated_sculk_sensor":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			inDX, inDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(inDX, 0, inDZ)
			if p > 0 {
				m.rsSourceKind = rsSourceCalibSculk
			}
		case "minecraft:redstone_wire":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceWire
			}
		default:
			if flags&buFlagLightningRod != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
						m.rsDir = buDirFromOffset(dx, dy, dz)
					}
				}
			} else if flags&buFlagButton != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					if sup, ok := attachedSupportPos(0, 0, 0, props); ok {
						m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
					}
				}
			} else if flags&buFlagPressurePlate != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					m.rsDir = buDirDown
				}
			}
		}

		// --- redstoneSupportOf direction ---
		// Note: supportDir is used for wallSupportPos on supportWallMounted blocks;
		// for redstone blocks that are NOT wall-mounted (e.g. repeater, observer, floor lever,
		// standing redstone_torch, pressure_plate, lightning_rod), store redstoneSupportOf dir in supportDir
		// ONLY if m.supportKind != supportWallMounted; wait: wall-mounted lever/button/tripwire_hook/wall_torch
		// have redstoneSupportOf == wallSupportPos (except redstone_wall_torch where redstoneSupportOf is UP!).
		// To avoid any collision with wallSupportPos, redstoneSupportOf for redstone_wall_torch is always (0, +1, 0),
		// handled explicitly! Let's record buFlagHasRedstoneSupport and compute dir cleanly.
		if sup, ok := computeRedstoneSupportOf(name, props); ok {
			flags |= buFlagHasRedstoneSupport
			if m.supportKind != supportWallMounted {
				m.supportDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
			}
		}

		// --- UpdateRedstone scheduled tick dispatch kind ---
		switch {
		case flags&buFlagButton != 0:
			m.redstoneTickKind = rsTickButton
		case flags&buFlagPressurePlate != 0:
			m.redstoneTickKind = rsTickPressurePlate
		case name == "minecraft:redstone_lamp":
			m.redstoneTickKind = rsTickRedstoneLamp
		case name == "minecraft:observer":
			m.redstoneTickKind = rsTickObserver
		case name == "minecraft:target":
			m.redstoneTickKind = rsTickTarget
		case flags&buFlagLightningRod != 0:
			m.redstoneTickKind = rsTickLightningRod
		case name == "minecraft:tripwire":
			m.redstoneTickKind = rsTickTripwire
		case name == "minecraft:tripwire_hook":
			m.redstoneTickKind = rsTickTripwireHook
		case name == "minecraft:piston" || name == "minecraft:sticky_piston":
			m.redstoneTickKind = rsTickPiston
		case name == "minecraft:repeater":
			m.redstoneTickKind = rsTickRepeater
		case name == "minecraft:comparator":
			m.redstoneTickKind = rsTickComparator
		case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
			m.redstoneTickKind = rsTickRedstoneTorch
		case name == "minecraft:dispenser" || name == "minecraft:dropper":
			m.redstoneTickKind = rsTickDispenser
		case name == "minecraft:crafter":
			m.redstoneTickKind = rsTickCrafter
		case IsCommandBlockName(name):
			m.redstoneTickKind = rsTickCommandBlock
		case name == "minecraft:composter":
			m.redstoneTickKind = rsTickComposter
		case name == "minecraft:cauldron" || name == "minecraft:water_cauldron":
			m.redstoneTickKind = rsTickCauldron
		case name == "minecraft:farmland":
			m.redstoneTickKind = rsTickFarmland
		case name == "minecraft:frosted_ice":
			m.redstoneTickKind = rsTickFrostedIce
		case name == "minecraft:open_eyeblossom" || name == "minecraft:closed_eyeblossom":
			m.redstoneTickKind = rsTickEyeblossom
		}

		m.flags = flags
		buStateTable[rawID] = m
	}
}

func computeCanWireConnectHorizontally(name string, props map[string]string, dirFromWireToNeighbor string) bool {
	switch name {
	case "minecraft:redstone_wire", "minecraft:redstone_block",
		"minecraft:lever", "minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:comparator", "minecraft:jukebox", "minecraft:target", "minecraft:daylight_detector",
		"minecraft:trapped_chest", "minecraft:lectern", "minecraft:tripwire_hook",
		"minecraft:lightning_rod", "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:detector_rail":
		return true
	case "minecraft:repeater":
		facing := props["facing"]
		return facing == dirFromWireToNeighbor || oppositeDirection(facing) == dirFromWireToNeighbor
	case "minecraft:observer":
		return props["facing"] == dirFromWireToNeighbor
	}
	return strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") || strings.HasSuffix(name, "lightning_rod")
}

func computeRedstoneSupportOf(name string, props map[string]string) (BlockPos, bool) {
	if name == "minecraft:lever" || strings.HasSuffix(name, "_button") {
		return attachedSupportPos(0, 0, 0, props)
	}
	if name == "minecraft:tripwire_hook" {
		return wallSupportPos(0, 0, 0, name, props)
	}
	if name == "minecraft:observer" {
		bx, by, bz := ObserverOutputPos(0, 0, 0, props["facing"])
		return BlockPos{X: bx, Y: by, Z: bz}, true
	}
	if strings.HasSuffix(name, "lightning_rod") {
		if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
			return BlockPos{X: dx, Y: dy, Z: dz}, true
		}
	}
	if strings.HasSuffix(name, "_pressure_plate") || name == "minecraft:detector_rail" ||
		name == "minecraft:lectern" || name == "minecraft:sculk_sensor" || name == "minecraft:calibrated_sculk_sensor" {
		return BlockPos{X: 0, Y: -1, Z: 0}, true
	}
	if name == "minecraft:repeater" || name == "minecraft:comparator" {
		dx, dz := RepeaterOutputOffset(props["facing"])
		return BlockPos{X: dx, Y: 0, Z: dz}, true
	}
	if name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" {
		return BlockPos{X: 0, Y: 1, Z: 0}, true
	}
	return BlockPos{}, false
}

func computePistonDestroyOnPush(state uint16, name string, air, standaloneFluid bool) bool {
	if air || standaloneFluid || IsBubbleColumnBlock(state) {
		return true
	}
	if isPlantRequiringSoil(name) || isLeafBlock(state) || IsCopperGolemStatueBlock(state) {
		return true
	}
	if strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_bed") ||
		strings.HasSuffix(name, "_candle") || strings.HasSuffix(name, "_amethyst_bud") ||
		strings.HasSuffix(name, "_coral_fan") || strings.HasSuffix(name, "_coral_wall_fan") ||
		(strings.HasSuffix(name, "_head") && name != "minecraft:piston_head") ||
		strings.HasSuffix(name, "_skull") ||
		(strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor")) ||
		strings.HasSuffix(name, "shulker_box") ||
		strings.HasSuffix(name, "_lantern") ||
		strings.HasPrefix(name, "minecraft:potted_") ||
		IsCandleCakeBlockName(name) ||
		IsCoralPlantOrFloorFanName(name) {
		return true
	}
	switch name {
	case "minecraft:fire", "minecraft:soul_fire", "minecraft:cobweb", "minecraft:snow",
		"minecraft:moss_carpet", "minecraft:pale_moss_carpet",
		"minecraft:torch", "minecraft:wall_torch", "minecraft:soul_torch", "minecraft:soul_wall_torch",
		"minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:copper_torch", "minecraft:copper_wall_torch",
		"minecraft:redstone_wire", "minecraft:repeater", "minecraft:comparator",
		"minecraft:lever", "minecraft:tripwire", "minecraft:tripwire_hook",
		"minecraft:ladder", "minecraft:vine", "minecraft:glow_lichen", "minecraft:sculk_vein", "minecraft:resin_clump",
		"minecraft:tall_grass", "minecraft:large_fern", "minecraft:sunflower",
		"minecraft:lilac", "minecraft:rose_bush", "minecraft:peony", "minecraft:pitcher_plant", "minecraft:pitcher_crop",
		"minecraft:Chorus_plant", "minecraft:chorus_plant", "minecraft:chorus_flower",
		"minecraft:pointed_dripstone", "minecraft:hanging_roots", "minecraft:spore_blossom",
		"minecraft:cave_vines", "minecraft:cave_vines_plant",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:sugar_cane", "minecraft:cactus", "minecraft:cactus_flower", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass",
		"minecraft:bamboo", "minecraft:bamboo_sapling", "minecraft:mangrove_propagule", "minecraft:sea_pickle",
		"minecraft:cocoa", "minecraft:nether_wart", "minecraft:golden_dandelion",
		"minecraft:pumpkin", "minecraft:carved_pumpkin", "minecraft:jack_o_lantern", "minecraft:melon",
		"minecraft:flower_pot", "minecraft:candle", "minecraft:bell", "minecraft:dragon_egg",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel", "minecraft:structure_void",
		"minecraft:moss_block", "minecraft:pale_moss_block", "minecraft:pale_hanging_moss",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:big_dripleaf", "minecraft:big_dripleaf_stem", "minecraft:small_dripleaf",
		"minecraft:pink_petals", "minecraft:wildflowers", "minecraft:leaf_litter",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush", "minecraft:firefly_bush",
		"minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:decorated_pot", "minecraft:amethyst_cluster", "minecraft:budding_amethyst",
		"minecraft:lily_pad", "minecraft:lantern", "minecraft:soul_lantern",
		"minecraft:scaffolding", "minecraft:cake",
		"minecraft:frogspawn", "minecraft:turtle_egg":
		return true
	}
	return false
}

func computeCanPistonPush(state uint16, name string, props map[string]string, air bool) bool {
	if air || state == StateBedrock {
		return false
	}
	if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
		return false
	}
	if strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_hanging_sign") || strings.HasSuffix(name, "_shelf") ||
		strings.HasSuffix(name, "shulker_box") {
		return false
	}
	if IsCopperChestBlock(state) || IsCopperGolemStatueBlock(state) {
		return false
	}
	switch name {
	case "minecraft:bedrock", "minecraft:obsidian", "minecraft:crying_obsidian",
		"minecraft:respawn_anchor", "minecraft:reinforced_deepslate",
		"minecraft:barrier", "minecraft:light", "minecraft:structure_block",
		"minecraft:test_block", "minecraft:test_instance_block",
		"minecraft:command_block", "minecraft:chain_command_block", "minecraft:repeating_command_block",
		"minecraft:jigsaw", "minecraft:end_portal_frame", "minecraft:end_portal",
		"minecraft:end_gateway", "minecraft:nether_portal",
		"minecraft:spawner", "minecraft:trial_spawner", "minecraft:vault",
		"minecraft:enchanting_table", "minecraft:ender_chest", "minecraft:beacon",
		"minecraft:conduit", "minecraft:lodestone", "minecraft:grindstone",
		"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:lectern", "minecraft:sculk_catalyst", "minecraft:sculk_shrieker",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor", "minecraft:creaking_heart",
		"minecraft:piston_head", "minecraft:moving_piston",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:hopper", "minecraft:dropper", "minecraft:dispenser",
		"minecraft:brewing_stand", "minecraft:jukebox", "minecraft:campfire",
		"minecraft:soul_campfire", "minecraft:chiseled_bookshelf", "minecraft:decorated_pot",
		"minecraft:crafter", "minecraft:bell", "minecraft:daylight_detector",
		"minecraft:beehive", "minecraft:bee_nest", "minecraft:Suspicious_sand",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		return props["extended"] != "true"
	}
	return true
}

// localBlockReader caches up to 4 recently accessed chunks and holds at most
// ONE chunk RLock at a time during a short, read-only local neighborhood scan.
// Callers MUST call release() before any block mutation or returning.
type localBlockReader struct {
	c          *Cache
	minY, maxY int
	keys       [4][2]int32
	chunks     [4]*Chunk
	count      int
	locked     *Chunk
	lockedCX   int32
	lockedCZ   int32
}

func (c *Cache) newLocalBlockReader() localBlockReader {
	minY, maxY := c.yBounds()
	return localBlockReader{
		c:    c,
		minY: minY,
		maxY: maxY,
	}
}

func (r *localBlockReader) release() {
	if r.locked != nil {
		r.locked.mu.RUnlock()
		r.locked = nil
	}
}

func (r *localBlockReader) get(x, y, z int) uint16 {
	if y < r.minY || y >= r.maxY {
		return StateAir
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	if r.locked != nil && cx == r.lockedCX && cz == r.lockedCZ {
		return r.locked.getBlock(x, y, z)
	}
	return r.getSlow(x, y, z, cx, cz)
}

func (r *localBlockReader) getSlow(x, y, z int, cx, cz int32) uint16 {
	if r.locked != nil {
		r.locked.mu.RUnlock()
		r.locked = nil
	}
	key := [2]int32{cx, cz}
	var ch *Chunk
	for i := 0; i < r.count; i++ {
		if r.keys[i] == key {
			ch = r.chunks[i]
			break
		}
	}
	if ch == nil {
		r.c.mu.RLock()
		ch = r.c.chunks[key]
		if ch != nil {
			r.c.markReadLocked(key)
		}
		r.c.mu.RUnlock()
		if ch == nil {
			r.c.startUse(key)
			loaded, err := r.c.chunkAtErr(cx, cz)
			r.c.endUse(key)
			if err != nil || loaded == nil {
				return StateAir
			}
			ch = loaded
		}
		if r.count < len(r.chunks) {
			r.keys[r.count] = key
			r.chunks[r.count] = ch
			r.count++
		} else {
			r.keys[0] = key
			r.chunks[0] = ch
		}
	}
	ch.mu.RLock()
	r.locked = ch
	r.lockedCX = cx
	r.lockedCZ = cz
	return ch.getBlock(x, y, z)
}

func hashBlockPos(p BlockPos) uint32 {
	h := uint64(uint32(p.X))*0x9e3779b185ebca87 ^
		uint64(uint32(p.Y))*0xc2b2ae3d27d4eb4f ^
		uint64(uint32(p.Z))*0x165667b19e3779f9
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	return uint32(h >> 32)
}

// posSet is a reusable, generation-stamped open-addressing hash set for BlockPos.
type posSet struct {
	keys []BlockPos
	gens []uint32
	gen  uint32
	mask uint32
	used int
}

func (s *posSet) initCap(capacity int) {
	size := 64
	for size < capacity {
		size <<= 1
	}
	s.keys = make([]BlockPos, size)
	s.gens = make([]uint32, size)
	s.gen = 1
	s.mask = uint32(size - 1)
	s.used = 0
}

func (s *posSet) reset() {
	if len(s.keys) == 0 {
		s.initCap(128)
		return
	}
	s.used = 0
	s.gen++
	if s.gen == 0 {
		clear(s.gens)
		s.gen = 1
	}
}

func (s *posSet) grow() {
	oldKeys := s.keys
	oldGens := s.gens
	oldGen := s.gen
	newSize := len(oldKeys) << 1
	if newSize < 64 {
		newSize = 64
	}
	s.keys = make([]BlockPos, newSize)
	s.gens = make([]uint32, newSize)
	s.gen = 1
	s.mask = uint32(newSize - 1)
	s.used = 0
	for i, g := range oldGens {
		if g == oldGen {
			s.add(oldKeys[i])
		}
	}
}

func (s *posSet) add(p BlockPos) bool {
	if len(s.keys) == 0 {
		s.initCap(128)
	}
	if s.used*2 >= len(s.keys) {
		s.grow()
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			s.keys[idx] = p
			s.gens[idx] = gen
			s.used++
			return true
		}
		if s.keys[idx] == p {
			return false
		}
		idx = (idx + 1) & mask
	}
}

func (s *posSet) has(p BlockPos) bool {
	if s.used == 0 {
		return false
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			return false
		}
		if s.keys[idx] == p {
			return true
		}
		idx = (idx + 1) & mask
	}
}

func (s *posSet) delete(p BlockPos) {
	if s.used == 0 {
		return
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			return
		}
		if s.keys[idx] == p {
			break
		}
		idx = (idx + 1) & mask
	}
	s.used--
	hole := idx
	cur := (hole + 1) & mask
	for s.gens[cur] == gen {
		ideal := hashBlockPos(s.keys[cur]) & mask
		if ((cur - ideal) & mask) >= ((cur - hole) & mask) {
			s.keys[hole] = s.keys[cur]
			hole = cur
		}
		cur = (cur + 1) & mask
	}
	s.gens[hole] = 0
}

// posIntMap is a reusable, generation-stamped open-addressing map[BlockPos]int.
type posIntMap struct {
	keys []BlockPos
	vals []int
	gens []uint32
	gen  uint32
	mask uint32
	used int
}

func (m *posIntMap) initCap(capacity int) {
	size := 64
	for size < capacity {
		size <<= 1
	}
	m.keys = make([]BlockPos, size)
	m.vals = make([]int, size)
	m.gens = make([]uint32, size)
	m.gen = 1
	m.mask = uint32(size - 1)
	m.used = 0
}

func (m *posIntMap) reset() {
	if len(m.keys) == 0 {
		m.initCap(128)
		return
	}
	m.used = 0
	m.gen++
	if m.gen == 0 {
		clear(m.gens)
		m.gen = 1
	}
}

func (m *posIntMap) grow() {
	oldKeys := m.keys
	oldVals := m.vals
	oldGens := m.gens
	oldGen := m.gen
	newSize := len(oldKeys) << 1
	if newSize < 64 {
		newSize = 64
	}
	m.keys = make([]BlockPos, newSize)
	m.vals = make([]int, newSize)
	m.gens = make([]uint32, newSize)
	m.gen = 1
	m.mask = uint32(newSize - 1)
	m.used = 0
	for i, g := range oldGens {
		if g == oldGen {
			m.set(oldKeys[i], oldVals[i])
		}
	}
}

func (m *posIntMap) get(p BlockPos) (int, bool) {
	if m.used == 0 {
		return 0, false
	}
	gen := m.gen
	mask := m.mask
	idx := hashBlockPos(p) & mask
	for {
		if m.gens[idx] != gen {
			return 0, false
		}
		if m.keys[idx] == p {
			return m.vals[idx], true
		}
		idx = (idx + 1) & mask
	}
}

func (m *posIntMap) set(p BlockPos, v int) {
	if len(m.keys) == 0 {
		m.initCap(128)
	}
	if m.used*2 >= len(m.keys) {
		m.grow()
	}
	gen := m.gen
	mask := m.mask
	idx := hashBlockPos(p) & mask
	for {
		if m.gens[idx] != gen {
			m.keys[idx] = p
			m.vals[idx] = v
			m.gens[idx] = gen
			m.used++
			return
		}
		if m.keys[idx] == p {
			m.vals[idx] = v
			return
		}
		idx = (idx + 1) & mask
	}
}
