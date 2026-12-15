package anvil

import (
	"container/list"
	"sync"
	"sync/atomic"
)

// DefaultMaxOpenRegions bounds the total number of simultaneously open Anvil
// .mca file descriptors shared across a root store and all of its dimension /
// entity / POI sub-stores.
const DefaultMaxOpenRegions = 192

// RegionKind identifies the sub-directory category of a region file in a
// RegionPool.
const (
	RegionKindChunk uint8 = iota
	RegionKindEntity
	RegionKindPOI
)

// RegionPoolKey uniquely identifies an open RegionFile inside a RegionPool.
// Owner is an opaque comparable handle (for example, a *world.Store) so a
// single pool can safely share an FD budget across multiple stores/dimensions.
type RegionPoolKey struct {
	Owner any
	Kind  uint8
	RX    int
	RZ    int
}

type regionPoolEntry struct {
	key     RegionPoolKey
	rf      *RegionFile
	refs    int
	elem    *list.Element
	evicted bool
}

// RegionPoolHooks provides optional lifecycle callbacks invoked while inserting
// or evicting pool entries (for example, to maintain an external mirror map).
// Callbacks are called with the pool mutex held and must not re-enter the pool.
type RegionPoolHooks struct {
	OnInsert func(key RegionPoolKey, rf *RegionFile)
	OnEvict  func(key RegionPoolKey, rf *RegionFile)
}

// RegionPool manages a shared refcounted LRU of open Anvil RegionFiles so total
// open file descriptors stay bounded without ever closing an in-use handle.
type RegionPool struct {
	mu         sync.Mutex
	maxOpen    int
	syncWrites atomic.Bool
	entries    map[RegionPoolKey]*regionPoolEntry
	order      *list.List // MRU front -> LRU back
	hooks      RegionPoolHooks
}

// NewRegionPool creates a shared refcounted LRU pool capped at maxOpen open
// RegionFiles (defaulting to DefaultMaxOpenRegions when maxOpen <= 0).
func NewRegionPool(maxOpen int, hooks RegionPoolHooks) *RegionPool {
	if maxOpen <= 0 {
		maxOpen = DefaultMaxOpenRegions
	}
	p := &RegionPool{
		maxOpen: maxOpen,
		entries: make(map[RegionPoolKey]*regionPoolEntry),
		order:   list.New(),
		hooks:   hooks,
	}
	p.syncWrites.Store(true)
	return p
}

// SetMaxOpen updates the pool's FD cap and closes any excess unpinned handles.
func (p *RegionPool) SetMaxOpen(maxOpen int) {
	if maxOpen <= 0 {
		maxOpen = DefaultMaxOpenRegions
	}
	p.mu.Lock()
	p.maxOpen = maxOpen
	toClose := p.evictOverflowLocked()
	p.mu.Unlock()
	for _, rf := range toClose {
		_ = rf.Close()
	}
}

// OpenCount returns the number of RegionFiles currently tracked in the pool.
func (p *RegionPool) OpenCount() int {
	p.mu.Lock()
	n := len(p.entries)
	p.mu.Unlock()
	return n
}

// SyncWrites reports the default synchronous fsync mode for RegionFiles in p.
func (p *RegionPool) SyncWrites() bool {
	return p.syncWrites.Load()
}

// SetSyncWrites updates the synchronous fsync mode for future opens and every
// RegionFile currently held in the pool.
func (p *RegionPool) SetSyncWrites(enabled bool) {
	p.syncWrites.Store(enabled)
	p.mu.Lock()
	pinned := make([]*regionPoolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		e.refs++
		pinned = append(pinned, e)
	}
	p.mu.Unlock()
	for _, e := range pinned {
		e.rf.SetSyncWrites(enabled)
		p.releaseEntry(e)
	}
}

// SyncAll durably flushes all RegionFiles currently held in the pool.
func (p *RegionPool) SyncAll() error {
	p.mu.Lock()
	pinned := make([]*regionPoolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		e.refs++
		pinned = append(pinned, e)
	}
	p.mu.Unlock()
	var firstErr error
	for _, e := range pinned {
		if err := e.rf.Sync(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.releaseEntry(e)
	}
	return firstErr
}

// GetPinned looks up key in the pool and, if found, pins it (preventing LRU
// eviction) and returns the RegionFile alongside its release callback.
func (p *RegionPool) GetPinned(key RegionPoolKey) (*RegionFile, func()) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if !ok {
		p.mu.Unlock()
		return nil, nil
	}
	e.refs++
	p.order.MoveToFront(e.elem)
	p.mu.Unlock()
	return e.rf, func() { p.releaseEntry(e) }
}

// InsertOrGetPinned inserts rf under key (or closes rf and returns the existing
// entry if another goroutine raced to insert it first), pinning the returned
// handle until its release callback is invoked.
func (p *RegionPool) InsertOrGetPinned(key RegionPoolKey, rf *RegionFile) (*RegionFile, func()) {
	p.mu.Lock()
	if existing, dup := p.entries[key]; dup {
		existing.refs++
		p.order.MoveToFront(existing.elem)
		p.mu.Unlock()
		_ = rf.Close()
		return existing.rf, func() { p.releaseEntry(existing) }
	}
	e := &regionPoolEntry{
		key:  key,
		rf:   rf,
		refs: 1,
	}
	e.elem = p.order.PushFront(e)
	p.entries[key] = e
	if p.hooks.OnInsert != nil {
		p.hooks.OnInsert(key, rf)
	}
	toClose := p.evictOverflowLocked()
	p.mu.Unlock()
	for _, oldRF := range toClose {
		_ = oldRF.Close()
	}
	return e.rf, func() { p.releaseEntry(e) }
}

func (p *RegionPool) releaseEntry(e *regionPoolEntry) {
	if e == nil {
		return
	}
	var toClose []*RegionFile
	p.mu.Lock()
	e.refs--
	if e.refs <= 0 {
		e.refs = 0
		if e.evicted {
			toClose = append(toClose, e.rf)
		} else if len(p.entries) > p.maxOpen {
			toClose = p.evictOverflowLocked()
		}
	}
	p.mu.Unlock()
	for _, rf := range toClose {
		_ = rf.Close()
	}
}

// evictOverflowLocked removes the coldest unpinned entries while len > maxOpen.
// Caller holds p.mu. Returned RegionFiles must be closed outside p.mu.
func (p *RegionPool) evictOverflowLocked() []*RegionFile {
	if len(p.entries) <= p.maxOpen {
		return nil
	}
	var toClose []*RegionFile
	for el := p.order.Back(); el != nil && len(p.entries) > p.maxOpen; {
		prev := el.Prev()
		e := el.Value.(*regionPoolEntry)
		if e.refs == 0 {
			p.order.Remove(el)
			delete(p.entries, e.key)
			e.evicted = true
			if p.hooks.OnEvict != nil {
				p.hooks.OnEvict(e.key, e.rf)
			}
			toClose = append(toClose, e.rf)
		}
		el = prev
	}
	return toClose
}

// CloseOwner detaches all open RegionFiles owned by owner from the pool and
// closes every unpinned handle (pinned handles close upon final release).
func (p *RegionPool) CloseOwner(owner any) error {
	if p == nil || owner == nil {
		return nil
	}
	var toClose []*RegionFile
	p.mu.Lock()
	for k, e := range p.entries {
		if k.Owner != owner {
			continue
		}
		p.order.Remove(e.elem)
		delete(p.entries, k)
		e.evicted = true
		if p.hooks.OnEvict != nil {
			p.hooks.OnEvict(e.key, e.rf)
		}
		if e.refs == 0 {
			toClose = append(toClose, e.rf)
		}
	}
	p.mu.Unlock()
	var firstErr error
	for _, rf := range toClose {
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
