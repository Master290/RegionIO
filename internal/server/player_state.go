package server

import "sync/atomic"

// playerSessionState holds per-PlayerSession subsystem trackers directly on
// PlayerSession (replacing legacy *PlayerSession-keyed package-level sync.Maps)
// so player disconnect deterministically releases state without global map
// contention or cross-session leaks.
type playerSessionState struct {
	advancements  atomic.Pointer[playerAdvancementTracker]
	bannerMetas   atomic.Pointer[sessionBannerMetaTracker]
	bookMetas     atomic.Pointer[sessionBookMetaTracker]
	dyedColors    atomic.Pointer[sessionDyedColorTracker]
	combat        atomic.Pointer[playerCombatState]
	containers    atomic.Pointer[playerContainerTracker]
	bundles       atomic.Pointer[sessionBundleTracker]
	carriedBooks  atomic.Pointer[sessionCarriedBookTracker]
	itemMetas     atomic.Pointer[sessionItemMetaTracker]
	effects       atomic.Pointer[playerEffectTracker]
	elytra        atomic.Pointer[playerElytraState]
	xp            atomic.Pointer[playerXPState]
	fireworkSlots atomic.Pointer[playerFireworkSlotState]
}

// reset clears all migrated per-PlayerSession tracker pointers on UnregisterPlayer.
func (p *playerSessionState) reset() {
	p.advancements.Store(nil)
	p.bannerMetas.Store(nil)
	p.bookMetas.Store(nil)
	p.dyedColors.Store(nil)
	p.combat.Store(nil)
	p.containers.Store(nil)
	p.bundles.Store(nil)
	p.carriedBooks.Store(nil)
	p.itemMetas.Store(nil)
	p.effects.Store(nil)
	p.elytra.Store(nil)
	p.xp.Store(nil)
	p.fireworkSlots.Store(nil)
}
