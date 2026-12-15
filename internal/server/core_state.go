package server

import (
	"sync/atomic"

	"regionio/internal/world"
)

// serverCoreState holds per-Server core subsystem state directly on Server
// (replacing 18 legacy package-level sync.Maps) so multiple Server instances
// are strictly isolated and automatically garbage-collected without relying on
// global map registries.
type serverCoreState struct {
	dimensions         atomic.Pointer[serverDimensionState]
	worldSettings      atomic.Pointer[serverWorldSettings]
	simulationDistance atomic.Int32 // 0 = unset (use Config.SimulationDistance)
	serverLinks        atomic.Pointer[[]ServerLinkEntry]
	worldBorders       atomic.Pointer[serverWorldBorderState]
	worldSpawns        atomic.Pointer[worldSpawnConfig]
	entityTracker      atomic.Pointer[EntityTracker]
	chunkTickets       atomic.Pointer[chunkTicketManager]
	resilience         atomic.Pointer[serverResilienceState]
	scoreboards        atomic.Pointer[scoreboardManager]
	bossBars           atomic.Pointer[serverBossBarStore]
	tabStates          atomic.Pointer[serverTabListState]
	auxStates          atomic.Pointer[serverCommandAuxState]
	hungerRules        atomic.Pointer[serverHungerRules]
	entityEffects      atomic.Pointer[entityEffectTracker]
	portalManagers     atomic.Pointer[serverPortalManager]
	raids              atomic.Pointer[serverRaidManager]
	xpOrbs             atomic.Pointer[serverXPOrbState]
}

// loadOrInitCore returns the existing pointer in slot or atomically installs
// initFn()'s result on first access.
func loadOrInitCore[T any](slot *atomic.Pointer[T], initFn func() *T) *T {
	if v := slot.Load(); v != nil {
		return v
	}
	created := initFn()
	if slot.CompareAndSwap(nil, created) {
		return created
	}
	return slot.Load()
}

// reset closes lazily created non-overworld dimension caches and clears all
// core subsystem pointers so closed Server instances release memory promptly.
func (c *serverCoreState) reset(s *Server) {
	if ds := c.dimensions.Swap(nil); ds != nil {
		ds.mu.Lock()
		var caches []*world.Cache
		for _, ch := range ds.caches {
			if ch != nil && (s == nil || ch != s.chunks) {
				caches = append(caches, ch)
			}
		}
		clear(ds.caches)
		ds.mu.Unlock()
		for _, ch := range caches {
			ch.Close()
		}
	}
	c.worldSettings.Store(nil)
	c.simulationDistance.Store(0)
	c.serverLinks.Store(nil)
	c.worldBorders.Store(nil)
	c.worldSpawns.Store(nil)
	c.entityTracker.Store(nil)
	c.chunkTickets.Store(nil)
	c.resilience.Store(nil)
	c.scoreboards.Store(nil)
	c.bossBars.Store(nil)
	c.tabStates.Store(nil)
	c.auxStates.Store(nil)
	c.hungerRules.Store(nil)
	c.entityEffects.Store(nil)
	c.portalManagers.Store(nil)
	c.raids.Store(nil)
	c.xpOrbs.Store(nil)
}
