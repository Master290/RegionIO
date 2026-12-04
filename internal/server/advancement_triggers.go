package server

import (
	"math"
	"strings"

	"regionio/internal/world"
)

// --- Gameplay Trigger Hooks ---

// TriggerInventoryChanged evaluates all inventory_changed advancement criteria
// against session's current inventory and cursor item, and unlocks any recipes
// associated with held items.
func (s *Server) TriggerInventoryChanged(session *PlayerSession) {
	if session == nil {
		return
	}
	inv := session.Inventory()
	present := make(map[string]bool, len(inv)+1)
	for _, st := range inv {
		if !st.IsEmpty() {
			present[st.ResolvedID()] = true
		}
	}
	if carried := session.CarriedItem(); !carried.IsEmpty() {
		present[carried.ResolvedID()] = true
	}
	for id := range present {
		s.triggerItemIDPresent(session, id)
	}
	if s != nil {
		s.UnlockRecipesForInventory(session)
	}
}

// TriggerItemAcquired evaluates inventory_changed advancement criteria and
// recipe unlocks for a newly acquired item stack.
func (s *Server) TriggerItemAcquired(session *PlayerSession, stack world.ItemStack) {
	if session == nil || stack.IsEmpty() {
		return
	}
	s.triggerItemIDPresent(session, stack.ResolvedID())
	if s != nil {
		s.UnlockRecipesForItem(session, stack)
	}
}

func (s *Server) triggerItemIDPresent(session *PlayerSession, itemID string) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemID)), "minecraft:")
	if strings.HasSuffix(name, "_pottery_sherd") {
		s.GrantCriterion(session, "minecraft:adventure/salvage_sherd", "has_sherd")
	}
	switch name {
	case "crafting_table":
		s.GrantCriterion(session, "minecraft:story/root", "crafting_table")
	case "cobblestone", "cobbled_deepslate", "blackstone":
		s.GrantCriterion(session, "minecraft:story/mine_stone", "get_stone")
	case "stone_pickaxe":
		s.GrantCriterion(session, "minecraft:story/upgrade_tools", "stone_pickaxe")
	case "iron_ingot":
		s.GrantCriterion(session, "minecraft:story/smelt_iron", "iron")
	case "iron_helmet", "iron_chestplate", "iron_leggings", "iron_boots":
		s.GrantCriterion(session, "minecraft:story/obtain_armor", name)
	case "iron_pickaxe":
		s.GrantCriterion(session, "minecraft:story/iron_tools", "iron_pickaxe")
	case "lava_bucket":
		s.GrantCriterion(session, "minecraft:story/lava_bucket", "lava_bucket")
	case "obsidian":
		s.GrantCriterion(session, "minecraft:story/form_obsidian", "obsidian")
	case "diamond":
		s.GrantCriterion(session, "minecraft:story/mine_diamond", "diamond")
	case "diamond_helmet", "diamond_chestplate", "diamond_leggings", "diamond_boots":
		s.GrantCriterion(session, "minecraft:story/shiny_gear", name)
	case "netherite_hoe":
		s.GrantCriterion(session, "minecraft:husbandry/obtain_netherite_hoe", "netherite_hoe")
	case "tadpole_bucket":
		s.GrantCriterion(session, "minecraft:husbandry/tadpole_in_a_bucket", "tadpole_bucket")
	case "axolotl_bucket":
		s.GrantCriterion(session, "minecraft:husbandry/axolotl_in_a_bucket", "axolotl_bucket")
	case "sniffer_egg":
		s.GrantCriterion(session, "minecraft:husbandry/obtain_sniffer_egg", "obtain_sniffer_egg")
	case "ancient_debris":
		s.GrantCriterion(session, "minecraft:nether/obtain_ancient_debris", "ancient_debris")
	case "netherite_helmet", "netherite_chestplate", "netherite_leggings", "netherite_boots":
		s.GrantCriterion(session, "minecraft:nether/netherite_armor", name)
	case "blaze_rod":
		s.GrantCriterion(session, "minecraft:nether/obtain_blaze_rod", "blaze_rod")
	case "wither_skeleton_skull":
		s.GrantCriterion(session, "minecraft:nether/get_wither_skull", "wither_skeleton_skull")
	case "dragon_egg":
		s.GrantCriterion(session, "minecraft:end/dragon_egg", "dragon_egg")
	case "dragon_breath":
		s.GrantCriterion(session, "minecraft:end/dragon_breath", "dragon_breath")
	case "elytra":
		s.GrantCriterion(session, "minecraft:end/elytra", "elytra")
	}
}

// TriggerRecipeCrafted fires advancement criteria when session crafts result.
func (s *Server) TriggerRecipeCrafted(session *PlayerSession, result world.ItemStack) {
	s.TriggerItemAcquired(session, result)
}

// TriggerItemSmelted fires advancement criteria when session takes result from
// a furnace, blast furnace, or smoker.
func (s *Server) TriggerItemSmelted(session *PlayerSession, result world.ItemStack) {
	s.TriggerItemAcquired(session, result)
}

// TriggerEntityKilled fires player_killed_entity advancement criteria when
// session kills an entity of entityType.
func (s *Server) TriggerEntityKilled(session *PlayerSession, entityType string) {
	if session == nil {
		return
	}
	et := canonicalAdvancementID(entityType)
	if et == "" {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/root", "killed_something")
	s.GrantCriterion(session, "minecraft:adventure/kill_a_mob", et)
	s.GrantCriterion(session, "minecraft:adventure/kill_all_mobs", et)
	if et == "minecraft:ender_dragon" {
		s.GrantCriterion(session, "minecraft:end/kill_dragon", "killed_dragon")
	}
}

// TriggerKilledByEntity fires entity_killed_player advancement criteria when
// session is killed by an entity.
func (s *Server) TriggerKilledByEntity(session *PlayerSession, entityType string) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/root", "killed_by_something")
}

// TriggerConsumeItem fires consume_item advancement criteria when session eats
// or consumes item.
func (s *Server) TriggerConsumeItem(session *PlayerSession, item world.ItemStack) {
	if session == nil || item.IsEmpty() {
		return
	}
	name := strings.TrimPrefix(strings.ToLower(item.ResolvedID()), "minecraft:")
	s.GrantCriterion(session, "minecraft:husbandry/root", "consumed_item")
	s.GrantCriterion(session, "minecraft:husbandry/balanced_diet", name)
}

// TriggerChangeDimension fires changed_dimension advancement criteria when
// session travels to toDim.
func (s *Server) TriggerChangeDimension(session *PlayerSession, toDim string) {
	if session == nil {
		return
	}
	switch world.NormalizeDimension(toDim) {
	case world.DimensionNether:
		s.GrantCriterion(session, "minecraft:story/enter_the_nether", "entered_nether")
		s.GrantCriterion(session, "minecraft:nether/root", "entered_nether")
	case world.DimensionEnd:
		s.GrantCriterion(session, "minecraft:story/enter_the_end", "entered_end")
		s.GrantCriterion(session, "minecraft:end/root", "entered_end")
	}
}

// TriggerSleptInBed fires slept_in_bed advancement criteria for session.
func (s *Server) TriggerSleptInBed(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/sleep_in_bed", "slept_in_bed")
}

// TriggerEnchantedItem fires enchanted_item advancement criteria for session.
func (s *Server) TriggerEnchantedItem(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:story/enchant_item", "enchanted_item")
}

// TriggerVillagerTrade fires villager_trade advancement criteria for session.
func (s *Server) TriggerVillagerTrade(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/trade", "traded")
}

// TriggerPlantedSeed fires placed_block crop advancement criteria for session.
func (s *Server) TriggerPlantedSeed(session *PlayerSession, blockOrSeedName string) {
	if session == nil {
		return
	}
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(blockOrSeedName)), "minecraft:")
	switch name {
	case "wheat_seeds", "wheat":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "wheat")
	case "pumpkin_seeds", "pumpkin_stem":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "pumpkin_stem")
	case "melon_seeds", "melon_stem":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "melon_stem")
	case "beetroot_seeds", "beetroots":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "beetroots")
	case "nether_wart":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "nether_wart")
	case "carrot", "carrots":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "carrots")
	case "potato", "potatoes":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "potatoes")
	case "cocoa_beans", "cocoa":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "cocoa")
	case "sweet_berries", "sweet_berry_bush":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "sweet_berry_bush")
	case "torchflower_seeds", "torchflower_crop", "torchflower":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "torchflower")
	case "pitcher_pod", "pitcher_crop", "pitcher_plant":
		s.GrantCriterion(session, "minecraft:husbandry/plant_seed", "pitcher_crop")
	}
}

// TriggerDeflectedProjectile fires entity_hurt_player shield deflection criteria.
func (s *Server) TriggerDeflectedProjectile(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:story/deflect_arrow", "deflected_projectile")
}

// TriggerBrewedPotion fires brewed_potion advancement criteria ("Local Brewery")
// when session brews or removes a potion from a brewing stand.
func (s *Server) TriggerBrewedPotion(session *PlayerSession, potionID string) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:nether/brew_potion", "potion")
}

// FuriousCocktailEffects returns the canonical list of 17 potion-brewable status
// effects required simultaneously for "A Furious Cocktail" (minecraft:nether/all_potions).
func FuriousCocktailEffects() []string {
	return []string{
		EffectSpeed,
		EffectSlowness,
		EffectStrength,
		EffectJumpBoost,
		EffectRegeneration,
		EffectFireResistance,
		EffectWaterBreathing,
		EffectInvisibility,
		EffectNightVision,
		EffectWeakness,
		EffectPoison,
		EffectSlowFalling,
		EffectResistance,
		EffectWindCharged,
		EffectWeaving,
		EffectOozing,
		EffectInfested,
	}
}

// TriggerEffectsChanged fires effects_changed advancement criteria (such as
// "A Furious Cocktail") whenever session's active status effects change.
func (s *Server) TriggerEffectsChanged(session *PlayerSession) {
	if session == nil {
		return
	}
	for _, effID := range FuriousCocktailEffects() {
		if !session.HasPlayerEffect(effID) {
			return
		}
	}
	s.GrantCriterion(session, "minecraft:nether/all_potions", "all_effects")
}

// TriggerPlayJukeboxInMeadows fires the "Sound of Music" advancement
// (minecraft:adventure/play_jukebox_in_meadows) when session inserts a music
// disc into a jukebox located in a minecraft:meadow biome.
func (s *Server) TriggerPlayJukeboxInMeadows(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/play_jukebox_in_meadows", "play_jukebox_in_meadows")
}

// TriggerVoluntaryExile fires the "Voluntary Exile" advancement
// (minecraft:adventure/voluntary_exile) when session kills a raid captain.
func (s *Server) TriggerVoluntaryExile(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/voluntary_exile", "voluntary_exile")
}

// TriggerHeroOfTheVillage fires the "Hero of the Village" advancement
// (minecraft:adventure/hero_of_the_village) when session successfully defends
// a village from a raid.
func (s *Server) TriggerHeroOfTheVillage(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/hero_of_the_village", "hero_of_the_village")
}

// TriggerConstructBeacon fires the "Bring Home the Beacon"
// (minecraft:nether/create_beacon) advancement when a beacon activates at
// level >= 1, and "Beaconator" (minecraft:nether/create_full_beacon) when a
// beacon reaches full power (level >= 4).
func (s *Server) TriggerConstructBeacon(session *PlayerSession, level int) {
	if session == nil || level <= 0 {
		return
	}
	s.GrantCriterion(session, "minecraft:nether/create_beacon", "construct_beacon")
	if level >= 4 {
		s.GrantCriterion(session, "minecraft:nether/create_full_beacon", "construct_beacon")
	}
}

// TriggerAvoidVibration fires the "Sneak 100" advancement
// (minecraft:adventure/avoid_vibration) when session sneaks near a sculk sensor
// or warden to prevent vibration detection.
func (s *Server) TriggerAvoidVibration(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/avoid_vibration", "avoid_vibration")
}

// TriggerKillMobNearSculkCatalyst fires the "It Spreads" advancement
// (minecraft:adventure/kill_mob_near_sculk_catalyst) when session kills a mob
// whose experience is absorbed by a nearby sculk catalyst.
func (s *Server) TriggerKillMobNearSculkCatalyst(session *PlayerSession) {
	if session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/kill_mob_near_sculk_catalyst", "kill_mob_near_sculk_catalyst")
}

// TriggerFishingRodHooked fires the minecraft:fishing_rod_hooked advancement
// trigger ("Fishy Business", minecraft:husbandry/fishy_business) for session by
// inspecting s.LastCaughtFishingLoot(session).
func (s *Server) TriggerFishingRodHooked(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	drop, ok := s.LastCaughtFishingLoot(session)
	if !ok || drop.Stack.IsEmpty() {
		return
	}
	s.TriggerFishingRodHookedItem(session, drop.Stack)
}

// TriggerFishingRodHookedItem fires the minecraft:fishing_rod_hooked advancement
// criteria for a caught item stack.
func (s *Server) TriggerFishingRodHookedItem(session *PlayerSession, item world.ItemStack) {
	if s == nil || session == nil || item.IsEmpty() {
		return
	}
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item.ResolvedID())), "minecraft:")
	switch name {
	case "cod", "salmon", "tropical_fish", "pufferfish":
		s.GrantCriterion(session, "minecraft:husbandry/fishy_business", name)
	}
	s.TriggerItemAcquired(session, item)
}

// TriggerCuredZombieVillager fires the minecraft:cured_zombie_villager
// advancement trigger ("Zombie Doctor", minecraft:story/cure_zombie_villager)
// for session.
func (s *Server) TriggerCuredZombieVillager(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:story/cure_zombie_villager", "cured_zombie")
}

// TriggerCuredZombieVillagerByUUID fires the minecraft:cured_zombie_villager
// advancement trigger ("Zombie Doctor", minecraft:story/cure_zombie_villager)
// for the online player matching curerUUID (intended to be called from
// CompleteZombieVillagerCure).
func (s *Server) TriggerCuredZombieVillagerByUUID(curerUUID [16]byte) {
	if s == nil || curerUUID == ([16]byte{}) {
		return
	}
	s.playersMu.RLock()
	var target *PlayerSession
	for _, sess := range s.players {
		if sess != nil && sess.Profile.UUID == curerUUID {
			target = sess
			break
		}
	}
	s.playersMu.RUnlock()
	if target != nil {
		s.TriggerCuredZombieVillager(target)
	}
}

// TriggerUsedEnderEye fires the minecraft:used_ender_eye / stronghold advancement
// trigger ("Eye Spy", minecraft:story/follow_ender_eye) for session.
func (s *Server) TriggerUsedEnderEye(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:story/follow_ender_eye", "in_stronghold")
}

// TriggerShotArrow fires the "Take Aim" (minecraft:adventure/shoot_arrow)
// advancement trigger, and if targetEntityType is "minecraft:skeleton" at
// distance >= 50.0 blocks, also fires "Sniper Duel" (minecraft:adventure/sniper_duel).
func (s *Server) TriggerShotArrow(session *PlayerSession, targetEntityType string, killed bool, distance float64) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/shoot_arrow", "shot_arrow")
	if killed && canonicalAdvancementID(targetEntityType) == "minecraft:skeleton" && distance >= 50.0 {
		s.GrantCriterion(session, "minecraft:adventure/sniper_duel", "killed_skeleton")
	}
}

// TriggerShotCrossbow fires the "Ol' Betsy" (minecraft:adventure/ol_betsy)
// advancement trigger, and optionally "Who's the Pillager Now?" or "Arbalistic".
func (s *Server) TriggerShotCrossbow(session *PlayerSession, killedTypes []string) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/ol_betsy", "shot_crossbow")
	unique := make(map[string]bool, len(killedTypes))
	for _, kt := range killedTypes {
		canon := canonicalAdvancementID(kt)
		if canon == "" {
			continue
		}
		unique[canon] = true
		if canon == "minecraft:pillager" {
			s.GrantCriterion(session, "minecraft:adventure/whos_the_pillager_now", "kill_pillager")
		}
	}
	if len(unique) >= 5 {
		s.GrantCriterion(session, "minecraft:adventure/arbalistic", "arbalistic")
	}
}

// TriggerTargetHit fires the minecraft:target_hit advancement trigger ("Bullseye",
// minecraft:adventure/bullseye) when signalStrength == 15 and distance >= 30.0,
// and increments the minecraft:target_hit custom statistic.
func (s *Server) TriggerTargetHit(session *PlayerSession, signalStrength int, distance float64) {
	if s == nil || session == nil {
		return
	}
	s.RecordTargetHitStat(session)
	if signalStrength >= 15 && distance >= 30.0 {
		s.GrantCriterion(session, "minecraft:adventure/bullseye", "bullseye")
	}
}

// TriggerSlideDownBlock fires the minecraft:slide_down_block advancement trigger
// ("Sticky Situation", minecraft:adventure/honey_block_slide) when blockName is honey_block.
func (s *Server) TriggerSlideDownBlock(session *PlayerSession, blockName string) {
	if s == nil || session == nil {
		return
	}
	if canonicalAdvancementID(blockName) == "minecraft:honey_block" {
		s.GrantCriterion(session, "minecraft:adventure/honey_block_slide", "honey_block_slide")
	}
}

// TriggerEnterBlock fires the minecraft:enter_block trigger for session:
//   - Entering minecraft:water unlocks all vanilla boat & chest-boat recipes
//   - Entering minecraft:honey_block triggers "Sticky Situation"
func (s *Server) TriggerEnterBlock(session *PlayerSession, blockName string) {
	if s == nil || session == nil {
		return
	}
	switch canonicalAdvancementID(blockName) {
	case "minecraft:water":
		s.UnlockWaterBoatRecipes(session)
	case "minecraft:honey_block":
		s.GrantCriterion(session, "minecraft:adventure/honey_block_slide", "honey_block_slide")
	}
}

// TriggerWalkOnPowderSnowWithLeatherBoots fires "Light as a Rabbit"
// (minecraft:adventure/walk_on_powder_snow_with_leather_boots).
func (s *Server) TriggerWalkOnPowderSnowWithLeatherBoots(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/walk_on_powder_snow_with_leather_boots", "walk_on_powder_snow_with_leather_boots")
}

// TriggerFallFromHeight fires "Caves & Cliffs" (minecraft:adventure/fall_from_world_height)
// when session falls at least 379 blocks (e.g. from Y >= 319 to Y <= -60) and survives.
func (s *Server) TriggerFallFromHeight(session *PlayerSession, startY, endY float64) {
	if s == nil || session == nil || session.IsDead() {
		return
	}
	if startY-endY >= 379.0 && startY >= 319.0 && endY <= -60.0 {
		s.GrantCriterion(session, "minecraft:adventure/fall_from_world_height", "fall_from_world_height")
	}
}

// TriggerLightningStrike fires "Surge Protector"
// (minecraft:adventure/lightning_rod_with_villager_no_fire) when lightning strikes
// a lightning rod with a villager nearby and no fire spawned.
func (s *Server) TriggerLightningStrike(session *PlayerSession, hitLightningRod, villagerNearby, fireSpawned bool) {
	if s == nil || session == nil {
		return
	}
	if hitLightningRod && villagerNearby && !fireSpawned {
		s.GrantCriterion(session, "minecraft:adventure/lightning_rod_with_villager_no_fire", "lightning_rod_with_villager_no_fire")
	}
}

// TriggerThrownTridentHit fires "A Throwaway Joke" (minecraft:adventure/throw_trident)
// and, if struckVillagerWithChanneling is true, "Very Very Frightening"
// (minecraft:adventure/very_very_frightening).
func (s *Server) TriggerThrownTridentHit(session *PlayerSession, struckVillagerWithChanneling bool) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/throw_trident", "shot_trident")
	if struckVillagerWithChanneling {
		s.GrantCriterion(session, "minecraft:adventure/very_very_frightening", "struck_villager")
	}
}

// TriggerSummonedEntity fires the minecraft:summoned_entity advancement trigger
// ("Hired Help" for iron_golem, "Withering Heights" for wither, "The End... Again..." for ender_dragon).
func (s *Server) TriggerSummonedEntity(session *PlayerSession, entityType string) {
	if s == nil || session == nil {
		return
	}
	switch canonicalAdvancementID(entityType) {
	case "minecraft:iron_golem":
		s.GrantCriterion(session, "minecraft:adventure/summon_iron_golem", "summoned_golem")
	case "minecraft:wither":
		s.GrantCriterion(session, "minecraft:nether/summon_wither", "summoned")
	case "minecraft:ender_dragon":
		s.GrantCriterion(session, "minecraft:end/respawn_dragon", "summoned_dragon")
	}
}

// TriggerCrafterRecipeCrafted fires the minecraft:crafter_recipe_crafted advancement
// trigger ("Crafters Crafting Crafters", minecraft:adventure/crafters_crafting_crafters).
func (s *Server) TriggerCrafterRecipeCrafted(session *PlayerSession, recipeID string) {
	if s == nil || session == nil {
		return
	}
	if canonicalAdvancementID(recipeID) == "minecraft:crafter" {
		s.GrantCriterion(session, "minecraft:adventure/crafters_crafting_crafters", "crafter_crafted_crafter")
	}
}

// TriggerBredAnimals fires the minecraft:bred_animals advancement trigger
// ("The Parrots and the Bats", minecraft:husbandry/breed_an_animal) and increments
// the minecraft:animals_bred statistic.
func (s *Server) TriggerBredAnimals(session *PlayerSession, parentType string) {
	if s == nil || session == nil {
		return
	}
	s.RecordAnimalsBred(session)
	s.GrantCriterion(session, "minecraft:husbandry/breed_an_animal", "bred")
}

// TriggerTamedAnimal fires the minecraft:tame_animal advancement trigger
// ("Best Friends Forever", minecraft:husbandry/tame_an_animal).
func (s *Server) TriggerTamedAnimal(session *PlayerSession, entityType string) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/tame_an_animal", "tamed_animal")
}

// TriggerSafelyHarvestHoney fires "Bee Our Guest" (minecraft:husbandry/safely_harvest_honey).
func (s *Server) TriggerSafelyHarvestHoney(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/safely_harvest_honey", "safely_harvest_honey")
}

// TriggerSilkTouchBeeNest fires "Total Beelocation" (minecraft:husbandry/silk_touch_nest)
// when beesCount >= 3.
func (s *Server) TriggerSilkTouchBeeNest(session *PlayerSession, beesCount int) {
	if s == nil || session == nil || beesCount < 3 {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/silk_touch_nest", "silk_touch_nest")
}

// TriggerWaxOn fires "Wax On" (minecraft:husbandry/wax_on).
func (s *Server) TriggerWaxOn(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/wax_on", "wax_on")
}

// TriggerWaxOff fires "Wax Off" (minecraft:husbandry/wax_off).
func (s *Server) TriggerWaxOff(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/wax_off", "wax_off")
}

// TriggerMakeSignGlow fires "Glow and Behold!" (minecraft:husbandry/make_a_sign_glow).
func (s *Server) TriggerMakeSignGlow(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/make_a_sign_glow", "make_a_sign_glow")
}

// TriggerRideBoatWithGoat fires "Whatever Floats Your Goat!"
// (minecraft:husbandry/ride_a_boat_with_a_goat).
func (s *Server) TriggerRideBoatWithGoat(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:husbandry/ride_a_boat_with_a_goat", "ride_a_boat_with_a_goat")
}

// TriggerNetherTravel fires "Subspace Bubble" (minecraft:nether/fast_travel)
// when the horizontal Overworld distance between Nether entry and exit is >= 7000 blocks.
func (s *Server) TriggerNetherTravel(session *PlayerSession, entryOverworldX, entryOverworldZ, exitOverworldX, exitOverworldZ float64) {
	if s == nil || session == nil {
		return
	}
	if math.Hypot(exitOverworldX-entryOverworldX, exitOverworldZ-entryOverworldZ) >= 7000.0 {
		s.GrantCriterion(session, "minecraft:nether/fast_travel", "travelled")
	}
}

// TriggerChargeRespawnAnchor fires "Not Quite \"Nine\" Lives"
// (minecraft:nether/charge_respawn_anchor) when charges >= 4.
func (s *Server) TriggerChargeRespawnAnchor(session *PlayerSession, charges int) {
	if s == nil || session == nil || charges < 4 {
		return
	}
	s.GrantCriterion(session, "minecraft:nether/charge_respawn_anchor", "charge_respawn_anchor")
}

// TriggerUseLodestone fires "Country Lode, Take Me Home" (minecraft:nether/use_lodestone).
func (s *Server) TriggerUseLodestone(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:nether/use_lodestone", "use_lodestone")
}

// TriggerRideStrider fires "This Boat Has Legs" (minecraft:nether/ride_strider).
func (s *Server) TriggerRideStrider(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:nether/ride_strider", "used_warped_fungus_on_a_stick")
}

// TriggerRideStriderInLava fires "Feels Like Home"
// (minecraft:nether/ride_strider_in_overworld_lava) when total Overworld lava ride
// distance reaches >= 50 blocks (5000 cm).
func (s *Server) TriggerRideStriderInLava(session *PlayerSession, dim string, totalDistCm int32) {
	if s == nil || session == nil {
		return
	}
	if world.NormalizeDimension(dim) == world.DimensionOverworld && totalDistCm >= 5000 {
		s.GrantCriterion(session, "minecraft:nether/ride_strider_in_overworld_lava", "ride_entity_distance")
	}
}

// TriggerEnterEndGateway fires "Remote Getaway" (minecraft:end/enter_end_gateway).
func (s *Server) TriggerEnterEndGateway(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:end/enter_end_gateway", "entered_end_gateway")
}

// TriggerLevitationDistance fires "Great View From Up Here" (minecraft:end/levitate)
// when verticalBlocks >= 50.0.
func (s *Server) TriggerLevitationDistance(session *PlayerSession, verticalBlocks float64) {
	if s == nil || session == nil || verticalBlocks < 50.0 {
		return
	}
	s.GrantCriterion(session, "minecraft:end/levitate", "levitated")
}

// TriggerBrushArmadillo fires "Isn't It Scute?" (minecraft:adventure/brush_armadillo).
func (s *Server) TriggerBrushArmadillo(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/brush_armadillo", "brush_armadillo")
}

// TriggerLightenUpCopperBulb fires "Lighten Up" (minecraft:adventure/lighten_up).
func (s *Server) TriggerLightenUpCopperBulb(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/lighten_up", "lighten_up")
}

// TriggerWhoNeedsRockets fires "Who Needs Rockets?" (minecraft:adventure/who_needs_rockets)
// when verticalRise >= 8.0 blocks after a wind charge launch.
func (s *Server) TriggerWhoNeedsRockets(session *PlayerSession, verticalRise float64) {
	if s == nil || session == nil || verticalRise < 8.0 {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/who_needs_rockets", "who_needs_rockets")
}

// TriggerMaceOverOverkill fires "Over-Overkill" (minecraft:adventure/overoverkill)
// when damageDealt >= 100.0 (50 hearts) in a single Mace smash hit.
func (s *Server) TriggerMaceOverOverkill(session *PlayerSession, damageDealt float32) {
	if s == nil || session == nil || damageDealt < 100.0 {
		return
	}
	s.GrantCriterion(session, "minecraft:adventure/overoverkill", "overoverkill")
}
