package world

import (
	"sync"
	"sync/atomic"
)

// cacheSubsystems holds all per-Cache runtime subsystem state directly on the
// Cache value instead of package-level global maps. This guarantees 100%
// isolation between multiple independent worlds in the same process and ensures
// Cache.Close releases all references for garbage collection.
//
// Locking rule: mu is strictly a leaf lock. Never acquire Cache.mu, tracker
// mutexes, or invoke user callbacks while holding cacheSubsystems.mu.
type cacheSubsystems struct {
	// Lock-free atomic pointers for lazy per-cache trackers (initialized under mu,
	// cleared to nil in reset).
	scheduler  atomic.Pointer[BlockUpdateScheduler]
	portalPOIs atomic.Pointer[portalPOISet]
	farming    atomic.Pointer[cacheFarmingState]
	fire       atomic.Pointer[cacheFireState]
	fluidRules atomic.Pointer[cacheFluidRules]
	observer   atomic.Pointer[observerTracker]
	piston     atomic.Pointer[pistonRuntimeTracker]
	torch      atomic.Pointer[redstoneTorchTracker]
	sculk      atomic.Pointer[worldSculkTracker]
	snowRules  atomic.Pointer[cacheSnowRules]
	tnt        atomic.Pointer[cacheTNTState]

	mu sync.RWMutex

	// Per-cache listeners, providers, and scalar state.
	bellRingListener          BellRingListener
	noteBlockListener         NoteBlockPlayListener
	pistonBlockEventHandler   func(pistonPos BlockPos, isSticky bool, actionID byte, facing string)
	pistonMoveEntitiesHandler func(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16)
	pistonDestroyBlockHandler func(pos BlockPos, oldState uint16)

	commandBlockExecutor       CommandBlockExecutorFunc
	commandBlockGameTimeGetter func() int64
	commandBlockChainLimit     int
	commandBlockChainLimitSet  bool
	commandBlockAutoTick       int64

	pressurePlateCounter     func(x, y, z int) int
	buttonProjectileCheck    func(x, y, z int) bool
	tripwireEntityCheck      TripwireEntityCheckFunc
	comparatorSignalProvider func(x, y, z int) int
	jukeboxPowerProvider     func(x, y, z int) int
	dispenserFireListener    func(x, y, z int, isDropper bool)
	crafterFireListener      func(x, y, z int)
	railPowerChangeListener  func(x, y, z int, railName string, powered bool)
	daylightContextProvider  DaylightContextProvider

	// Per-cache block-position maps (lazy-initialized on first write).
	copperChestOpenCounts  map[[3]int]int
	trappedChestOpenCounts map[[3]int]int
	commandBlockEntities   map[[3]int]CommandBlockEntityData
	structureBlockEntities map[[3]int]StructureBlockEntityData
	jigsawBlockEntities    map[[3]int]JigsawBlockEntityData

	// Per-cache saved structure templates (keyed by normalized structure name).
	savedStructures map[string]SavedStructureTemplate
}

// reset releases all per-cache subsystem references held by s and decrements
// global piston moving counters if a piston tracker was active.
func (s *cacheSubsystems) reset(c *Cache) {
	s.mu.Lock()
	s.scheduler.Store(nil)
	s.portalPOIs.Store(nil)
	s.farming.Store(nil)
	s.fire.Store(nil)
	s.fluidRules.Store(nil)
	s.observer.Store(nil)
	pistonTr := s.piston.Swap(nil)
	s.torch.Store(nil)
	s.sculk.Store(nil)
	s.snowRules.Store(nil)
	s.tnt.Store(nil)

	s.bellRingListener = nil
	s.noteBlockListener = nil
	s.pistonBlockEventHandler = nil
	s.pistonMoveEntitiesHandler = nil
	s.pistonDestroyBlockHandler = nil

	s.commandBlockExecutor = nil
	s.commandBlockGameTimeGetter = nil
	s.commandBlockChainLimit = 0
	s.commandBlockChainLimitSet = false
	s.commandBlockAutoTick = 0

	s.pressurePlateCounter = nil
	s.buttonProjectileCheck = nil
	s.tripwireEntityCheck = nil
	s.comparatorSignalProvider = nil
	s.jukeboxPowerProvider = nil
	s.dispenserFireListener = nil
	s.crafterFireListener = nil
	s.railPowerChangeListener = nil
	s.daylightContextProvider = nil

	s.copperChestOpenCounts = nil
	s.trappedChestOpenCounts = nil
	s.commandBlockEntities = nil
	s.structureBlockEntities = nil
	s.jigsawBlockEntities = nil
	s.savedStructures = nil
	s.mu.Unlock()

	if pistonTr != nil {
		pistonTr.mu.Lock()
		if pistonTr.trackedMovingCount != 0 {
			globalActiveMovingPistons.Add(-pistonTr.trackedMovingCount)
			pistonTr.trackedMovingCount = 0
			pistonTr.movingHint.Store(0)
		}
		pistonTr.closed = true
		pistonTr.mu.Unlock()
	}

	purgeSavedStructureCompat(c)
}

func (c *Cache) peekScheduler() *BlockUpdateScheduler {
	if c == nil {
		return nil
	}
	return c.sub.scheduler.Load()
}

func (c *Cache) peekPistonTracker() *pistonRuntimeTracker {
	if c == nil {
		return nil
	}
	return c.sub.piston.Load()
}

func (c *Cache) peekSculkTracker() *worldSculkTracker {
	if c == nil {
		return nil
	}
	return c.sub.sculk.Load()
}

func (c *Cache) peekObserverTracker() *observerTracker {
	if c == nil {
		return nil
	}
	return c.sub.observer.Load()
}

// savedStructureCompatEntry backs package-level SavedStructureByName for
// backwards compatibility with callers that do not pass a *Cache (e.g.
// internal/network command handlers). Entries are strictly bounded and purged
// whenever their owning Cache is closed.
const maxSavedStructureCompatEntries = 256

type savedStructureCompatEntry struct {
	owner *Cache
	name  string
	tpl   SavedStructureTemplate
}

var (
	savedStructureCompatMu sync.RWMutex
	savedStructureCompat   []savedStructureCompatEntry
)

func putSavedStructureCompat(owner *Cache, name string, tpl SavedStructureTemplate) {
	savedStructureCompatMu.Lock()
	defer savedStructureCompatMu.Unlock()
	// Update in place (moving to most-recent end) if same owner+name exists.
	for i := range savedStructureCompat {
		if savedStructureCompat[i].owner == owner && savedStructureCompat[i].name == name {
			savedStructureCompat = append(savedStructureCompat[:i], savedStructureCompat[i+1:]...)
			break
		}
	}
	if len(savedStructureCompat) >= maxSavedStructureCompatEntries {
		// Evict oldest entry, zeroing tail slot to avoid retaining pointers.
		copy(savedStructureCompat, savedStructureCompat[1:])
		savedStructureCompat[len(savedStructureCompat)-1] = savedStructureCompatEntry{}
		savedStructureCompat = savedStructureCompat[:len(savedStructureCompat)-1]
	}
	savedStructureCompat = append(savedStructureCompat, savedStructureCompatEntry{
		owner: owner,
		name:  name,
		tpl:   tpl,
	})
}

func lookupSavedStructureCompat(name string) (SavedStructureTemplate, bool) {
	savedStructureCompatMu.RLock()
	defer savedStructureCompatMu.RUnlock()
	for i := len(savedStructureCompat) - 1; i >= 0; i-- {
		if savedStructureCompat[i].name == name {
			return savedStructureCompat[i].tpl, true
		}
	}
	return SavedStructureTemplate{}, false
}

func purgeSavedStructureCompat(owner *Cache) {
	if owner == nil {
		return
	}
	savedStructureCompatMu.Lock()
	defer savedStructureCompatMu.Unlock()
	if len(savedStructureCompat) == 0 {
		return
	}
	n := 0
	for i := range savedStructureCompat {
		if savedStructureCompat[i].owner != owner {
			savedStructureCompat[n] = savedStructureCompat[i]
			n++
		}
	}
	for i := n; i < len(savedStructureCompat); i++ {
		savedStructureCompat[i] = savedStructureCompatEntry{}
	}
	savedStructureCompat = savedStructureCompat[:n]
}
