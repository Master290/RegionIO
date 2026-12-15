package network

import (
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"regionio/internal/server"
)

type horizCollisionEntry struct {
	collided bool
	handler  weak.Pointer[handler]
}

// serverNetState isolates mutable network-layer state for a single *server.Server
// so independent servers and Listeners in the same process never share locks,
// active-handler registries, or command state.
type serverNetState struct {
	id      uint64
	cleanup runtime.Cleanup

	mu        sync.RWMutex
	listeners map[*Listener]struct{}
	handlers  map[*handler]struct{} // standalone Play handlers not owned by a Listener

	horizMu         sync.RWMutex
	horizCollisions map[weak.Pointer[server.PlayerSession]]horizCollisionEntry

	waypointMu    sync.RWMutex
	waypointIcons map[[16]byte]WaypointIcon

	randomMu   sync.Mutex
	randomSeqs map[string]*rand.Rand

	autoSaveMu       sync.RWMutex
	autoSaveDisabled bool

	stopwatchMu sync.Mutex
	stopwatches map[string]time.Time
}

type serverNetStateCleanupArg struct {
	key weak.Pointer[server.Server]
	id  uint64
}

// serverNetStates maps live *server.Server instances to their isolated
// serverNetState via weak keys so servers are never retained past GC.
// Lock ordering: serverNetStatesMu -> st.mu -> st.horizMu -> st.waypointMu ->
// st.randomMu -> st.autoSaveMu -> st.stopwatchMu.
var (
	serverNetStatesMu sync.RWMutex
	serverNetStates   = make(map[weak.Pointer[server.Server]]*serverNetState)
	serverNetStateSeq atomic.Uint64
)

func cleanupServerNetState(arg serverNetStateCleanupArg) {
	serverNetStatesMu.Lock()
	if cur, ok := serverNetStates[arg.key]; ok && cur.id == arg.id {
		delete(serverNetStates, arg.key)
	}
	serverNetStatesMu.Unlock()
}

func peekServerNetState(srv *server.Server) *serverNetState {
	if srv == nil {
		return nil
	}
	key := weak.Make(srv)
	serverNetStatesMu.RLock()
	st := serverNetStates[key]
	serverNetStatesMu.RUnlock()
	return st
}

func getServerNetState(srv *server.Server) *serverNetState {
	if srv == nil {
		return nil
	}
	key := weak.Make(srv)
	serverNetStatesMu.RLock()
	st := serverNetStates[key]
	serverNetStatesMu.RUnlock()
	if st != nil {
		return st
	}

	serverNetStatesMu.Lock()
	defer serverNetStatesMu.Unlock()
	if st = serverNetStates[key]; st != nil {
		return st
	}
	id := serverNetStateSeq.Add(1)
	st = &serverNetState{id: id}
	st.cleanup = runtime.AddCleanup(srv, cleanupServerNetState, serverNetStateCleanupArg{key: key, id: id})
	serverNetStates[key] = st
	return st
}

func (st *serverNetState) isEmpty() bool {
	st.mu.RLock()
	hasActive := len(st.listeners) > 0 || len(st.handlers) > 0
	st.mu.RUnlock()
	if hasActive {
		return false
	}

	st.horizMu.RLock()
	hasHoriz := len(st.horizCollisions) > 0
	st.horizMu.RUnlock()
	if hasHoriz {
		return false
	}

	st.waypointMu.RLock()
	hasWaypoints := len(st.waypointIcons) > 0
	st.waypointMu.RUnlock()
	if hasWaypoints {
		return false
	}

	st.randomMu.Lock()
	hasRandom := len(st.randomSeqs) > 0
	st.randomMu.Unlock()
	if hasRandom {
		return false
	}

	st.autoSaveMu.RLock()
	autoSaveOff := st.autoSaveDisabled
	st.autoSaveMu.RUnlock()
	if autoSaveOff {
		return false
	}

	st.stopwatchMu.Lock()
	hasStopwatches := len(st.stopwatches) > 0
	st.stopwatchMu.Unlock()
	return !hasStopwatches
}

func maybePruneServerNetState(srv *server.Server, st *serverNetState) {
	if srv == nil || st == nil {
		return
	}
	key := weak.Make(srv)
	serverNetStatesMu.Lock()
	defer serverNetStatesMu.Unlock()
	cur, ok := serverNetStates[key]
	if !ok || cur != st {
		return
	}
	if st.isEmpty() {
		st.cleanup.Stop()
		delete(serverNetStates, key)
	}
}

func bindListenerServerState(srv *server.Server, l *Listener) *serverNetState {
	if srv == nil || l == nil {
		return nil
	}
	st := getServerNetState(srv)
	st.mu.Lock()
	if st.listeners == nil {
		st.listeners = make(map[*Listener]struct{})
	}
	st.listeners[l] = struct{}{}
	st.mu.Unlock()
	return st
}

func unbindListenerServerState(srv *server.Server, l *Listener) {
	if srv == nil || l == nil {
		return
	}
	st := peekServerNetState(srv)
	if st == nil {
		return
	}
	st.mu.Lock()
	delete(st.listeners, l)
	st.mu.Unlock()
	maybePruneServerNetState(srv, st)
}

func (st *serverNetState) registerStandaloneHandler(h *handler) {
	if st == nil || h == nil {
		return
	}
	st.mu.Lock()
	if st.handlers == nil {
		st.handlers = make(map[*handler]struct{})
	}
	st.handlers[h] = struct{}{}
	st.mu.Unlock()
}

func (st *serverNetState) unregisterStandaloneHandler(srv *server.Server, h *handler) {
	if st == nil || h == nil {
		return
	}
	st.mu.Lock()
	delete(st.handlers, h)
	st.mu.Unlock()
	maybePruneServerNetState(srv, st)
}

func (st *serverNetState) snapshotPlayTargets() ([]*Listener, []*handler) {
	if st == nil {
		return nil, nil
	}
	st.mu.RLock()
	listeners := make([]*Listener, 0, len(st.listeners))
	for l := range st.listeners {
		listeners = append(listeners, l)
	}
	handlers := make([]*handler, 0, len(st.handlers))
	for h := range st.handlers {
		handlers = append(handlers, h)
	}
	st.mu.RUnlock()
	return listeners, handlers
}

func (st *serverNetState) setHorizCollision(sess *server.PlayerSession, h *handler, collided bool) {
	if st == nil || sess == nil {
		return
	}
	wp := weak.Make(sess)
	st.horizMu.Lock()
	if collided {
		if st.horizCollisions == nil {
			st.horizCollisions = make(map[weak.Pointer[server.PlayerSession]]horizCollisionEntry)
		}
		if len(st.horizCollisions) > 64 {
			for k := range st.horizCollisions {
				if k.Value() == nil {
					delete(st.horizCollisions, k)
				}
			}
		}
		var hw weak.Pointer[handler]
		if h != nil {
			hw = weak.Make(h)
		}
		st.horizCollisions[wp] = horizCollisionEntry{collided: true, handler: hw}
	} else if st.horizCollisions != nil {
		delete(st.horizCollisions, wp)
	}
	st.horizMu.Unlock()
}

func (st *serverNetState) hasHorizCollision(sess *server.PlayerSession) bool {
	if st == nil || sess == nil {
		return false
	}
	wp := weak.Make(sess)
	st.horizMu.RLock()
	entry := st.horizCollisions[wp]
	st.horizMu.RUnlock()
	return entry.collided
}

func (st *serverNetState) clearHorizCollision(sess *server.PlayerSession) {
	if st == nil || sess == nil {
		return
	}
	wp := weak.Make(sess)
	st.horizMu.Lock()
	if st.horizCollisions != nil {
		if entry, ok := st.horizCollisions[wp]; ok {
			if h := entry.handler.Value(); h != nil {
				h.horizCollision.Store(false)
			}
			delete(st.horizCollisions, wp)
		}
	}
	st.horizMu.Unlock()
}

func snapshotAllServerNetStates() []*serverNetState {
	serverNetStatesMu.RLock()
	out := make([]*serverNetState, 0, len(serverNetStates))
	for _, st := range serverNetStates {
		out = append(out, st)
	}
	serverNetStatesMu.RUnlock()
	return out
}

func (st *serverNetState) rollRandom(srv *server.Server, seqID string, span int32) int32 {
	canon := strings.ToLower(strings.TrimSpace(seqID))
	if canon != "" && !strings.Contains(canon, ":") {
		canon = "minecraft:" + canon
	}
	st.randomMu.Lock()
	defer st.randomMu.Unlock()
	if st.randomSeqs == nil {
		st.randomSeqs = make(map[string]*rand.Rand)
	}
	r, ok := st.randomSeqs[canon]
	if !ok {
		var seed int64 = 1
		if srv != nil {
			seed = srv.Config().WorldSeed
		}
		for _, ch := range canon {
			seed = seed*31 + int64(ch)
		}
		r = rand.New(rand.NewSource(seed))
		st.randomSeqs[canon] = r
	}
	return r.Int31n(span)
}

func (st *serverNetState) resetRandom(srv *server.Server, seqID string, customSeed int64, includeWorldSeed, includeSeqID bool) int {
	st.randomMu.Lock()
	defer st.randomMu.Unlock()
	if st.randomSeqs == nil {
		st.randomSeqs = make(map[string]*rand.Rand)
	}
	computeSeed := func(name string) int64 {
		s := customSeed
		if includeWorldSeed && srv != nil {
			s ^= srv.Config().WorldSeed
		}
		if includeSeqID {
			for _, ch := range name {
				s = s*31 + int64(ch)
			}
		}
		return s
	}
	if seqID == "*" {
		if len(st.randomSeqs) == 0 {
			st.randomSeqs["minecraft:default"] = rand.New(rand.NewSource(computeSeed("minecraft:default")))
			return 1
		}
		for k := range st.randomSeqs {
			st.randomSeqs[k] = rand.New(rand.NewSource(computeSeed(k)))
		}
		return len(st.randomSeqs)
	}
	canon := strings.ToLower(strings.TrimSpace(seqID))
	if !strings.Contains(canon, ":") {
		canon = "minecraft:" + canon
	}
	st.randomSeqs[canon] = rand.New(rand.NewSource(computeSeed(canon)))
	return 1
}
