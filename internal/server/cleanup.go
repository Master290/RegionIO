package server

import (
	"sync"

	"regionio/internal/world"
)

func init() {
	registerServerCleanup(cleanupServerGlobalRegistries)
	registerPlayerCleanup(cleanupPlayerGlobalRegistries)
	registerServerPlayerCleanup(cleanupServerPlayerSubMaps)
}

func deleteServerEntitySyncMap(m *sync.Map, s *Server) {
	m.Range(func(k, _ any) bool {
		if key, ok := k.(serverEntityKey); ok && key.srv == s {
			m.Delete(k)
		}
		return true
	})
}

func cleanupServerGlobalRegistries(s *Server) {
	if s == nil {
		return
	}

	// Close lazily created non-overworld dimension caches before removing the
	// server's dimension state entry; Server.Close closes s.chunks itself.
	if v, ok := serverDimensions.LoadAndDelete(s); ok {
		if ds, ok := v.(*serverDimensionState); ok && ds != nil {
			ds.mu.Lock()
			var caches []*world.Cache
			for _, c := range ds.caches {
				if c != nil && c != s.chunks {
					caches = append(caches, c)
				}
			}
			clear(ds.caches)
			ds.mu.Unlock()
			for _, c := range caches {
				c.Close()
			}
		}
	}

	// Package-level sync.Maps keyed by *Server.
	allayManagers.Delete(s)                 // allay.go
	aquaticManagers.Delete(s)               // aquatic_mobs.go
	serverBrushables.Delete(s)              // archaeology.go
	armadilloManagers.Delete(s)             // armadillo.go
	axolotlManagers.Delete(s)               // axolotl.go
	bannerStores.Delete(s)                  // banner.go
	serverBatNautilusTrackers.Delete(s)     // bat_nautilus_golem_polish.go
	serverBeacons.Delete(s)                 // beacon.go
	serverWorldSpawns.Delete(s)             // bed_respawn.go
	serverBells.Delete(s)                   // bell.go
	serverBellRungHooks.Delete(s)           // bell.go
	serverNetherHostileManagers.Delete(s)   // blaze_ghast_magma_creeper.go
	bossBarStores.Delete(s)                 // bossbar.go
	breezeManagers.Delete(s)                // breeze.go
	serverBrewingStands.Delete(s)           // brewing.go
	camelManagers.Delete(s)                 // camel.go
	serverCampfires.Delete(s)               // campfire.go
	serverFireStates.Delete(s)              // cauldron.go
	serverMobSpawnerStores.Delete(s)        // command_structure_jigsaw.go
	serverCustomCmdBlockHandlers.Delete(s)  // command_structure_jigsaw.go
	serverConduits.Delete(s)                // conduit.go
	serverChests.Delete(s)                  // containers.go
	serverDroppedBundles.Delete(s)          // containers.go
	copperGolemReviveHooks.Delete(s)        // copper.go
	copperBlockEntityStores.Delete(s)       // copper.go
	crafterVisualTimers.Delete(s)           // crafter.go
	serverCreakingRabbitManagers.Delete(s)  // creaking_rabbit_polish.go
	serverDecoratedPots.Delete(s)           // decoratedpot.go
	serverDispensers.Delete(s)              // dispenser.go
	serverDragons.Delete(s)                 // dragon.go
	serverEffects.Delete(s)                 // effects.go
	serverEndermanManagers.Delete(s)        // enderman_endermite.go
	serverXPOrbs.Delete(s)                  // experience.go
	serverFarmPolishManagers.Delete(s)      // farm_mobs_polish.go
	serverFireworkManagers.Delete(s)        // firework.go
	serverFishingStates.Delete(s)           // fishing.go
	serverWildPetManagers.Delete(s)         // fox_panda_ocelot.go
	frogManagers.Delete(s)                  // frog.go
	serverFurnaces.Delete(s)                // furnace.go
	serverWorldSettingsMap.Delete(s)        // gamerules.go
	serverSimulationDistanceStore.Delete(s) // gamerules.go
	goatManagers.Delete(s)                  // goat.go
	serverGolemManagers.Delete(s)           // golem.go
	copperGolemStatesMap.Delete(s)          // golem.go
	serverShulkerManagers.Delete(s)         // guardian_elder_shulker.go
	serverDecorationTrackers.Delete(s)      // hanging.go
	happyGhastParchedManagers.Delete(s)     // happy_ghast_parched_patrol_polish.go
	serverHoppers.Delete(s)                 // hopper.go
	equineManagers.Delete(s)                // horse_llama.go
	serverHungerRulesMap.Delete(s)          // hunger.go
	illagerManagers.Delete(s)               // illager_witch_ravager_vex.go
	jukeboxStores.Delete(s)                 // jukebox.go
	lecternStores.Delete(s)                 // lectern.go
	serverChunkTickets.Delete(s)            // level_dat_and_core.go
	serverResilienceMap.Delete(s)           // level_dat_and_core.go
	serverMapsRegistry.Delete(s)            // mapdata.go
	mobSystemsManagers.Delete(s)            // mob_systems_polish.go
	leashManagers.Delete(s)                 // mount_leash_polish.go
	skullSoundStores.Delete(s)              // noteblock.go
	serverPhantomManagers.Delete(s)         // phantom.go
	serverNetherMobManagers.Delete(s)       // piglin_hoglin_strider_barter.go
	serverPortalManagers.Delete(s)          // portal.go
	serverDroppedPotions.Delete(s)          // potion.go
	serverLingeringClouds.Delete(s)         // potion.go
	serverRaids.Delete(s)                   // raid.go
	serverRangedManagers.Delete(s)          // ranged_weapons.go
	serverScoreboards.Delete(s)             // scoreboard.go
	serverSculkStates.Delete(s)             // sculk.go
	serverLinksStore.Delete(s)              // server.go
	showcaseTrackers.Delete(s)              // showcase_persistence.go
	signStores.Delete(s)                    // sign.go
	snifferManagers.Delete(s)               // sniffer.go
	serverTrackers.Delete(s)                // spawner.go
	serverStorages.Delete(s)                // storage_block_entities.go
	serverDroppedShulkers.Delete(s)         // storage_block_entities.go
	serverAuxStates.Delete(s)               // survival.go
	serverTabStates.Delete(s)               // tablist.go
	tadpoleManagers.Delete(s)               // tadpole.go
	serverTamedManagers.Delete(s)           // taming.go
	serverTrialVaultStates.Delete(s)        // trial_spawner_vault.go
	undeadManagers.Delete(s)                // undead_silverfish.go
	serverVehicleManagers.Delete(s)         // vehicle.go
	serverVillagers.Delete(s)               // villager.go
	serverVillagerSocial.Delete(s)          // villager_gossip_poi.go
	serverWardens.Delete(s)                 // warden.go
	windChargeManagers.Delete(s)            // windcharge.go
	serverWithers.Delete(s)                 // wither.go
	serverWildCatScareTrackers.Delete(s)    // wolf_cat_fox_axolotl_tick_parity_2612.go
	serverPetDetailManagers.Delete(s)       // wolf_cat_parrot.go
	serverWorldBorders.Delete(s)            // worldborder.go

	// Package-level sync.Maps with composite keys containing *Server.
	playerDiggingStates.Range(func(k, _ any) bool {
		if key, ok := k.(playerDigKey); ok && key.srv == s {
			playerDiggingStates.Delete(k)
		}
		return true
	})
	deleteServerEntitySyncMap(&droppedBookEntityMetas, s)       // book.go
	deleteServerEntitySyncMap(&spiderClimbingFlags, s)          // hostile_boss_polish.go
	deleteServerEntitySyncMap(&creeperChargedMap, s)            // mobs.go
	deleteServerEntitySyncMap(&boatBubbleColumnTicks, s)        // mobs.go
	deleteServerEntitySyncMap(&serverEntityPowderSnowStates, s) // snow_ice_sponge.go

	// Package-level mutex-protected maps keyed by *Server or serverEntityKey.
	beeManagersMu.Lock()
	delete(beeManagers, s)
	beeManagersMu.Unlock()

	pistonVelMu.Lock()
	delete(pistonVels, s)
	pistonVelMu.Unlock()

	villagerPolishRegMu.Lock()
	delete(villagerPolishReg, s)
	villagerPolishRegMu.Unlock()

	endGatewayBERegMu.Lock()
	delete(endGatewayBEReg, s)
	endGatewayBERegMu.Unlock()

	slimeSplitPropsMu.Lock()
	for k := range slimeSplitPropsByEntity {
		if k.srv == s {
			delete(slimeSplitPropsByEntity, k)
		}
	}
	slimeSplitPropsMu.Unlock()
}

func cleanupPlayerGlobalRegistries(session *PlayerSession) {
	if session == nil {
		return
	}

	// Package-level sync.Maps keyed by *PlayerSession.
	playerAdvancements.Delete(session)      // advancement.go
	playerBannerMetas.Delete(session)       // banner.go
	playerActiveBeds.Delete(session)        // bed_respawn.go
	playerBookMetas.Delete(session)         // book.go
	playerDyedColors.Delete(session)        // cauldron.go
	playerCombatStates.Delete(session)      // combat.go
	playerContainers.Delete(session)        // containers.go
	playerBundles.Delete(session)           // containers.go
	playerCarriedBooks.Delete(session)      // containers.go
	playerDimensions.Delete(session)        // dimension.go
	playerEffects.Delete(session)           // effects.go
	playerElytraStates.Delete(session)      // elytra.go
	playerItemMetas.Delete(session)         // enchanting.go
	playerXPStates.Delete(session)          // experience.go
	playerFireworkSlots.Delete(session)     // firework.go
	activePlayerEnderPearls.Delete(session) // gamerules.go
	playerClientInfoStore.Delete(session)   // gamerules.go
	playerHungerStates.Delete(session)      // hunger.go
	playerLodestoneSlots.Delete(session)    // lodestone.go
	playerMapMetas.Delete(session)          // mapdata.go
	playerCommonNetStates.Delete(session)   // network_common.go
	playerPortals.Delete(session)           // portal.go
	playerPotionMetas.Delete(session)       // potion.go
	playerOminousBottles.Delete(session)    // raid.go
	playerRecipeBooks.Delete(session)       // recipebook.go
	playerAirSupplyMap.Delete(session)      // scoreboard.go
	playerWardenTrackers.Delete(session)    // sculk.go
	playerStatsMap.Delete(session)          // stats.go
	playerSwimmingMap.Delete(session)       // stats.go
	playerShulkerSlots.Delete(session)      // storage_block_entities.go
	playerSurvivalStates.Delete(session)    // survival.go
	playerGoatHorns.Delete(session)         // survival.go

	// Package-level mutex-protected map keyed by *PlayerSession.
	playerArmorTrimMu.Lock()
	delete(playerArmorTrims, session)
	playerArmorTrimMu.Unlock()
}

func cleanupServerPlayerSubMaps(s *Server, session *PlayerSession) {
	if s == nil || session == nil {
		return
	}

	// Composite-key digging state (in case ClearPlayerDiggingState wasn't called directly).
	playerDiggingStates.Delete(playerDigKey{srv: s, uuid: session.Profile.UUID})

	// Per-server manager structs holding *PlayerSession-keyed sub-maps.
	// Use Load(s) directly so cleanup never lazily allocates managers for unused subsystems.
	if v, ok := aquaticManagers.Load(s); ok {
		mgr := v.(*serverAquaticManager)
		mgr.mu.Lock()
		delete(mgr.bucketedFish, session)
		mgr.mu.Unlock()
	}
	if v, ok := axolotlManagers.Load(s); ok {
		mgr := v.(*serverAxolotlManager)
		mgr.mu.Lock()
		delete(mgr.bucketedMap, session)
		mgr.mu.Unlock()
	}
	if v, ok := bossBarStores.Load(s); ok {
		st := v.(*serverBossBarStore)
		st.mu.Lock()
		for _, bar := range st.runtimeBars {
			if bar != nil {
				delete(bar.viewers, session)
			}
		}
		st.mu.Unlock()
	}
	if v, ok := serverFireStates.Load(s); ok {
		fs := v.(*serverFireState)
		fs.mu.Lock()
		delete(fs.playerTicks, session)
		fs.mu.Unlock()
	}
	if v, ok := serverDecoratedPots.Load(s); ok {
		st := v.(*serverDecoratedPotStore)
		st.mu.Lock()
		delete(st.slotSherds, session)
		st.mu.Unlock()
	}
	if v, ok := serverFishingStates.Load(s); ok {
		ft := v.(*serverFishingTracker)
		ft.mu.Lock()
		delete(ft.byOwner, session)
		delete(ft.lastCatch, session)
		ft.mu.Unlock()
	}
	if v, ok := goatManagers.Load(s); ok {
		mgr := v.(*serverGoatManager)
		mgr.mu.Lock()
		delete(mgr.playerHornTick, session)
		mgr.mu.Unlock()
	}
	if v, ok := serverShulkerManagers.Load(s); ok {
		mgr := v.(*shulkerManager)
		mgr.mu.Lock()
		delete(mgr.levitationStartY, session)
		mgr.mu.Unlock()
	}
	if v, ok := lecternStores.Load(s); ok {
		st := v.(*serverLecternStore)
		st.mu.Lock()
		delete(st.openBy, session)
		st.mu.Unlock()
	}
	if v, ok := serverMapsRegistry.Load(s); ok {
		st := v.(*serverMapStore)
		st.mu.Lock()
		delete(st.holding, session)
		st.mu.Unlock()
	}
	if v, ok := serverRangedManagers.Load(s); ok {
		mgr := v.(*rangedWeaponsManager)
		mgr.mu.Lock()
		delete(mgr.players, session)
		mgr.mu.Unlock()
	}
	if v, ok := tadpoleManagers.Load(s); ok {
		mgr := v.(*serverTadpoleManager)
		mgr.mu.Lock()
		delete(mgr.bucketedAge, session)
		mgr.mu.Unlock()
	}
	if v, ok := serverVehicleManagers.Load(s); ok {
		mgr := v.(*serverVehicleManager)
		mgr.mu.Lock()
		delete(mgr.byPassengerPlayer, session)
		delete(mgr.playerInputs, session)
		mgr.mu.Unlock()
	}
	if v, ok := serverWardens.Load(s); ok {
		mgr := v.(*serverWardenManager)
		mgr.mu.Lock()
		delete(mgr.shieldLocks, session)
		mgr.mu.Unlock()
	}
	if v, ok := serverWorldBorders.Load(s); ok {
		st := v.(*serverWorldBorderState)
		st.damageTick.Delete(session)
	}
}
