package server

import "sync/atomic"

type customCmdBlockHandler func(dim string, x, y, z int, cmd string) (int, string, bool)

// serverBlockEntityState holds per-Server block-entity, container, and world
// auxiliary subsystem stores directly on Server (replacing 25 legacy
// package-level sync.Maps) so multiple Server instances remain strictly
// isolated and release memory deterministically on Server.Close().
type serverBlockEntityState struct {
	brushables          atomic.Pointer[serverBrushableStore]
	banners             atomic.Pointer[serverBannerStore]
	beacons             atomic.Pointer[serverBeaconState]
	bells               atomic.Pointer[serverBellStore]
	bellRungHook        atomic.Pointer[BellRungHook]
	brewingStands       atomic.Pointer[serverBrewingState]
	campfires           atomic.Pointer[serverCampfireState]
	fireStates          atomic.Pointer[serverFireState]
	mobSpawners         atomic.Pointer[mobSpawnerRuntimeStore]
	customCmdBlockHook  atomic.Pointer[customCmdBlockHandler]
	conduits            atomic.Pointer[serverConduitState]
	chests              atomic.Pointer[serverChestState]
	droppedBundles      atomic.Pointer[serverDroppedBundleStore]
	copperBlockEntities atomic.Pointer[serverCopperBlockEntityStore]
	crafterVisualTimers atomic.Pointer[crafterTimerMap]
	decoratedPots       atomic.Pointer[serverDecoratedPotStore]
	dispensers          atomic.Pointer[serverDispenserState]
	furnaces            atomic.Pointer[serverFurnaceState]
	hoppers             atomic.Pointer[serverHopperState]
	jukeboxes           atomic.Pointer[serverJukeboxStore]
	lecterns            atomic.Pointer[serverLecternStore]
	mapsRegistry        atomic.Pointer[serverMapStore]
	skullSounds         atomic.Pointer[serverSkullSoundStore]
	sculkStates         atomic.Pointer[serverSculkState]
	signs               atomic.Pointer[serverSignStore]
}

// reset clears all 25 per-Server block-entity subsystem pointers on Server.Close().
func (b *serverBlockEntityState) reset() {
	b.brushables.Store(nil)
	b.banners.Store(nil)
	b.beacons.Store(nil)
	b.bells.Store(nil)
	b.bellRungHook.Store(nil)
	b.brewingStands.Store(nil)
	b.campfires.Store(nil)
	b.fireStates.Store(nil)
	b.mobSpawners.Store(nil)
	b.customCmdBlockHook.Store(nil)
	b.conduits.Store(nil)
	b.chests.Store(nil)
	b.droppedBundles.Store(nil)
	b.copperBlockEntities.Store(nil)
	b.crafterVisualTimers.Store(nil)
	b.decoratedPots.Store(nil)
	b.dispensers.Store(nil)
	b.furnaces.Store(nil)
	b.hoppers.Store(nil)
	b.jukeboxes.Store(nil)
	b.lecterns.Store(nil)
	b.mapsRegistry.Store(nil)
	b.skullSounds.Store(nil)
	b.sculkStates.Store(nil)
	b.signs.Store(nil)
}
