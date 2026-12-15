package server

import "sync/atomic"

// serverWorldManagerState holds the remaining 20 per-Server world, mob,
// villager, vehicle, storage, boss, and projectile managers directly on Server
// (replacing the last 20 legacy *Server-keyed package-level sync.Maps) so
// multiple Server instances remain strictly isolated and release memory
// deterministically on Server.Close().
type serverWorldManagerState struct {
	netherMobs      atomic.Pointer[netherMobManager]
	droppedPotions  atomic.Pointer[serverDroppedPotionTracker]
	lingeringClouds atomic.Pointer[serverLingeringCloudState]
	rangedWeapons   atomic.Pointer[rangedWeaponsManager]
	showcases       atomic.Pointer[serverShowcaseTracker]
	sniffers        atomic.Pointer[serverSnifferManager]
	storages        atomic.Pointer[serverStorageState]
	droppedShulkers atomic.Pointer[serverDroppedShulkerStore]
	tadpoles        atomic.Pointer[serverTadpoleManager]
	tamedMobs       atomic.Pointer[tamedMobManager]
	trialVaults     atomic.Pointer[serverTrialVaultState]
	undead          atomic.Pointer[serverUndeadManager]
	vehicles        atomic.Pointer[serverVehicleManager]
	villagers       atomic.Pointer[serverVillagerTracker]
	villagerSocial  atomic.Pointer[serverVillagerSocialManager]
	wardens         atomic.Pointer[serverWardenManager]
	windCharges     atomic.Pointer[serverWindChargeManager]
	withers         atomic.Pointer[serverWitherManager]
	wildCatScares   atomic.Pointer[wildCatScareTracker]
	petDetails      atomic.Pointer[petDetailManager]
}

// reset clears all 20 per-Server world/mob manager pointers on Server.Close().
func (w *serverWorldManagerState) reset() {
	w.netherMobs.Store(nil)
	w.droppedPotions.Store(nil)
	w.lingeringClouds.Store(nil)
	w.rangedWeapons.Store(nil)
	w.showcases.Store(nil)
	w.sniffers.Store(nil)
	w.storages.Store(nil)
	w.droppedShulkers.Store(nil)
	w.tadpoles.Store(nil)
	w.tamedMobs.Store(nil)
	w.trialVaults.Store(nil)
	w.undead.Store(nil)
	w.vehicles.Store(nil)
	w.villagers.Store(nil)
	w.villagerSocial.Store(nil)
	w.wardens.Store(nil)
	w.windCharges.Store(nil)
	w.withers.Store(nil)
	w.wildCatScares.Store(nil)
	w.petDetails.Store(nil)
}
