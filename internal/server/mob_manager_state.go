package server

import "sync/atomic"

// serverMobManagerState holds per-Server mob, entity, projectile, and world
// gameplay manager stores directly on Server (replacing 28 legacy package-level
// sync.Maps) so multiple Server instances remain strictly isolated and release
// memory deterministically on Server.Close().
type serverMobManagerState struct {
	allays                atomic.Pointer[serverAllayManager]
	aquatic               atomic.Pointer[serverAquaticManager]
	armadillos            atomic.Pointer[serverArmadilloManager]
	axolotls              atomic.Pointer[serverAxolotlManager]
	batNautilus           atomic.Pointer[batNautilusGolemTracker]
	netherHostiles        atomic.Pointer[netherHostileManager]
	breezes               atomic.Pointer[serverBreezeManager]
	camels                atomic.Pointer[serverCamelManager]
	copperGolemReviveHook atomic.Pointer[CopperGolemStatueReviveHook]
	creakingRabbits       atomic.Pointer[creakingRabbitManager]
	dragons               atomic.Pointer[serverDragonManager]
	endermen              atomic.Pointer[endermanEndermiteManager]
	farmPolish            atomic.Pointer[farmMobPolishManager]
	fireworks             atomic.Pointer[fireworkRocketManager]
	fishing               atomic.Pointer[serverFishingTracker]
	wildPets              atomic.Pointer[wildPetManager]
	frogs                 atomic.Pointer[serverFrogManager]
	goats                 atomic.Pointer[serverGoatManager]
	golems                atomic.Pointer[golemManager]
	copperGolems          atomic.Pointer[copperGolemManager]
	shulkers              atomic.Pointer[shulkerManager]
	decorations           atomic.Pointer[decorationTracker]
	happyGhastParched     atomic.Pointer[happyGhastParchedPolishManager]
	equines               atomic.Pointer[serverEquineManager]
	illagers              atomic.Pointer[serverIllagerManager]
	mobSystems            atomic.Pointer[serverMobSystemsManager]
	leashes               atomic.Pointer[serverLeashManager]
	phantoms              atomic.Pointer[phantomManager]
}

// reset clears all 28 per-Server mob/entity manager pointers on Server.Close().
func (m *serverMobManagerState) reset() {
	m.allays.Store(nil)
	m.aquatic.Store(nil)
	m.armadillos.Store(nil)
	m.axolotls.Store(nil)
	m.batNautilus.Store(nil)
	m.netherHostiles.Store(nil)
	m.breezes.Store(nil)
	m.camels.Store(nil)
	m.copperGolemReviveHook.Store(nil)
	m.creakingRabbits.Store(nil)
	m.dragons.Store(nil)
	m.endermen.Store(nil)
	m.farmPolish.Store(nil)
	m.fireworks.Store(nil)
	m.fishing.Store(nil)
	m.wildPets.Store(nil)
	m.frogs.Store(nil)
	m.goats.Store(nil)
	m.golems.Store(nil)
	m.copperGolems.Store(nil)
	m.shulkers.Store(nil)
	m.decorations.Store(nil)
	m.happyGhastParched.Store(nil)
	m.equines.Store(nil)
	m.illagers.Store(nil)
	m.mobSystems.Store(nil)
	m.leashes.Store(nil)
	m.phantoms.Store(nil)
}
