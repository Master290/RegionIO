package server

func buildVanillaAdvancementRegistry() *AdvancementRegistry {
	var defs []*AdvancementDef
	add := func(
		id, parent, title, desc, icon string,
		frame int32,
		bg string,
		toast, chat, hidden bool,
		x, y float32,
		criteria []string,
		reqs [][]string,
		rewardXP int32,
	) {
		defs = append(defs, &AdvancementDef{
			ID:       id,
			ParentID: parent,
			Display: &AdvancementDisplay{
				Title:          title,
				Description:    desc,
				IconItem:       icon,
				Frame:          frame,
				Background:     bg,
				ShowToast:      toast,
				AnnounceToChat: chat,
				Hidden:         hidden,
				X:              x,
				Y:              y,
			},
			Criteria:            criteria,
			Requirements:        reqs,
			RewardXP:            rewardXP,
			SendsTelemetryEvent: true,
		})
	}

	// --- Story tab (minecraft:story/*) ---
	cRoot, rRoot := allOfCriteria("crafting_table")
	add("minecraft:story/root", "", "Minecraft", "The heart and story of the game",
		"minecraft:grass_block", AdvancementFrameTask, AdvancementBgStone,
		false, false, false, 0, 0, cRoot, rRoot, 0)

	cStone, rStone := allOfCriteria("get_stone")
	add("minecraft:story/mine_stone", "minecraft:story/root", "Stone Age", "Mine stone with your new pickaxe",
		"minecraft:wooden_pickaxe", AdvancementFrameTask, "",
		true, true, false, 1, 0, cStone, rStone, 0)

	cUpgrade, rUpgrade := allOfCriteria("stone_pickaxe")
	add("minecraft:story/upgrade_tools", "minecraft:story/mine_stone", "Getting an Upgrade", "Construct a better pickaxe",
		"minecraft:stone_pickaxe", AdvancementFrameTask, "",
		true, true, false, 2, 0, cUpgrade, rUpgrade, 0)

	cIron, rIron := allOfCriteria("iron")
	add("minecraft:story/smelt_iron", "minecraft:story/upgrade_tools", "Acquire Hardware", "Smelt an iron ingot",
		"minecraft:iron_ingot", AdvancementFrameTask, "",
		true, true, false, 3, 0, cIron, rIron, 0)

	cArmor, rArmor := anyOfCriteria("iron_helmet", "iron_chestplate", "iron_leggings", "iron_boots")
	add("minecraft:story/obtain_armor", "minecraft:story/smelt_iron", "Suit Up", "Protect yourself with a piece of iron armor",
		"minecraft:iron_chestplate", AdvancementFrameTask, "",
		true, true, false, 4, -1, cArmor, rArmor, 0)

	cLava, rLava := allOfCriteria("lava_bucket")
	add("minecraft:story/lava_bucket", "minecraft:story/smelt_iron", "Hot Stuff", "Fill a bucket with lava",
		"minecraft:lava_bucket", AdvancementFrameTask, "",
		true, true, false, 4, 1, cLava, rLava, 0)

	cObsidian, rObsidian := allOfCriteria("obsidian")
	add("minecraft:story/form_obsidian", "minecraft:story/lava_bucket", "Ice Bucket Challenge", "Obtain a block of Obsidian",
		"minecraft:obsidian", AdvancementFrameTask, "",
		true, true, false, 5, 2, cObsidian, rObsidian, 0)

	cIronPick, rIronPick := allOfCriteria("iron_pickaxe")
	add("minecraft:story/iron_tools", "minecraft:story/smelt_iron", "Isn't It Iron Pick", "Upgrade your pickaxe",
		"minecraft:iron_pickaxe", AdvancementFrameTask, "",
		true, true, false, 4, 0, cIronPick, rIronPick, 0)

	cDeflect, rDeflect := allOfCriteria("deflected_projectile")
	add("minecraft:story/deflect_arrow", "minecraft:story/obtain_armor", "Not Today, Thank You", "Deflect a projectile with a shield",
		"minecraft:shield", AdvancementFrameTask, "",
		true, true, false, 5, -1, cDeflect, rDeflect, 0)

	cDiamond, rDiamond := allOfCriteria("diamond")
	add("minecraft:story/mine_diamond", "minecraft:story/iron_tools", "Diamonds!", "Acquire diamonds",
		"minecraft:diamond", AdvancementFrameTask, "",
		true, true, false, 5, 0, cDiamond, rDiamond, 0)

	cEnterNether, rEnterNether := allOfCriteria("entered_nether")
	add("minecraft:story/enter_the_nether", "minecraft:story/lava_bucket", "We Need to Go Deeper", "Build, light and enter a Nether Portal",
		"minecraft:flint_and_steel", AdvancementFrameTask, "",
		true, true, false, 5, 1, cEnterNether, rEnterNether, 0)

	cShiny, rShiny := anyOfCriteria("diamond_helmet", "diamond_chestplate", "diamond_leggings", "diamond_boots")
	add("minecraft:story/shiny_gear", "minecraft:story/mine_diamond", "Cover Me with Diamonds", "Diamond armor saves lives",
		"minecraft:diamond_chestplate", AdvancementFrameTask, "",
		true, true, false, 6, -1, cShiny, rShiny, 0)

	cEnchant, rEnchant := allOfCriteria("enchanted_item")
	add("minecraft:story/enchant_item", "minecraft:story/mine_diamond", "Enchanter", "Enchant an item at an Enchantment Table",
		"minecraft:enchanted_book", AdvancementFrameTask, "",
		true, true, false, 6, 0, cEnchant, rEnchant, 0)

	cCureZV, rCureZV := allOfCriteria("cured_zombie")
	add("minecraft:story/cure_zombie_villager", "minecraft:story/enter_the_nether", "Zombie Doctor", "Weaken and then cure a Zombie Villager",
		"minecraft:golden_apple", AdvancementFrameGoal, "",
		true, true, false, 6, 2, cCureZV, rCureZV, 0)

	cEye, rEye := allOfCriteria("in_stronghold")
	add("minecraft:story/follow_ender_eye", "minecraft:story/enter_the_nether", "Eye Spy", "Follow an Eye of Ender",
		"minecraft:ender_eye", AdvancementFrameTask, "",
		true, true, false, 6, 1, cEye, rEye, 0)

	cEnd, rEnd := allOfCriteria("entered_end")
	add("minecraft:story/enter_the_end", "minecraft:story/follow_ender_eye", "The End?", "Enter the End Portal",
		"minecraft:end_stone", AdvancementFrameTask, "",
		true, true, false, 7, 1, cEnd, rEnd, 0)

	// --- Adventure tab (minecraft:adventure/*) ---
	cAdvRoot, rAdvRoot := anyOfCriteria("killed_something", "killed_by_something")
	add("minecraft:adventure/root", "", "Adventure", "Adventure, exploration and combat",
		"minecraft:map", AdvancementFrameTask, AdvancementBgAdventure,
		false, false, false, 0, 0, cAdvRoot, rAdvRoot, 0)

	cSleep, rSleep := allOfCriteria("slept_in_bed")
	add("minecraft:adventure/sleep_in_bed", "minecraft:adventure/root", "Sweet Dreams", "Sleep in a bed to change your respawn point",
		"minecraft:red_bed", AdvancementFrameTask, "",
		true, true, false, 1, -1, cSleep, rSleep, 0)

	hostileMobs := []string{
		"minecraft:zombie",
		"minecraft:skeleton",
		"minecraft:spider",
		"minecraft:creeper",
		"minecraft:enderman",
		"minecraft:witch",
		"minecraft:slime",
		"minecraft:blaze",
		"minecraft:ghast",
		"minecraft:wither_skeleton",
		"minecraft:pillager",
		"minecraft:vindicator",
		"minecraft:evoker",
		"minecraft:ravager",
	}
	cKillMob, rKillMob := anyOfCriteria(hostileMobs...)
	add("minecraft:adventure/kill_a_mob", "minecraft:adventure/root", "Monster Hunter", "Kill any hostile monster",
		"minecraft:iron_sword", AdvancementFrameTask, "",
		true, true, false, 1, 0, cKillMob, rKillMob, 0)

	cTrade, rTrade := allOfCriteria("traded")
	add("minecraft:adventure/trade", "minecraft:adventure/root", "What a Deal!", "Successfully trade with a Villager",
		"minecraft:emerald", AdvancementFrameTask, "",
		true, true, false, 1, 1, cTrade, rTrade, 0)

	cKillAll, rKillAll := allOfCriteria(hostileMobs...)
	add("minecraft:adventure/kill_all_mobs", "minecraft:adventure/kill_a_mob", "Monsters Hunted", "Kill one of every hostile monster",
		"minecraft:diamond_sword", AdvancementFrameChallenge, "",
		true, true, false, 2, 0, cKillAll, rKillAll, 500)

	cJukeboxMeadow, rJukeboxMeadow := allOfCriteria("play_jukebox_in_meadows")
	add("minecraft:adventure/play_jukebox_in_meadows", "minecraft:adventure/sleep_in_bed", "Sound of Music", "Make the Meadows come alive with the sound of music from a Jukebox",
		"minecraft:jukebox", AdvancementFrameTask, "",
		true, true, false, 2, -1, cJukeboxMeadow, rJukeboxMeadow, 0)

	cVolExile, rVolExile := allOfCriteria("voluntary_exile")
	add("minecraft:adventure/voluntary_exile", "minecraft:adventure/root", "Voluntary Exile", "Kill a raid captain. Maybe consider staying away from villages for the time being...",
		"minecraft:white_banner", AdvancementFrameTask, "",
		true, true, true, 1, 2, cVolExile, rVolExile, 0)

	cHeroVillage, rHeroVillage := allOfCriteria("hero_of_the_village")
	add("minecraft:adventure/hero_of_the_village", "minecraft:adventure/voluntary_exile", "Hero of the Village", "Successfully defend a village from a raid",
		"minecraft:white_banner", AdvancementFrameChallenge, "",
		true, true, true, 2, 2, cHeroVillage, rHeroVillage, 100)

	cAvoidVib, rAvoidVib := allOfCriteria("avoid_vibration")
	add("minecraft:adventure/avoid_vibration", "minecraft:adventure/root", "Sneak 100", "Sneak near a Sculk Sensor or Warden to prevent it from detecting you",
		"minecraft:sculk_sensor", AdvancementFrameTask, "",
		true, true, false, 1, 3, cAvoidVib, rAvoidVib, 0)

	cItSpreads, rItSpreads := allOfCriteria("kill_mob_near_sculk_catalyst")
	add("minecraft:adventure/kill_mob_near_sculk_catalyst", "minecraft:adventure/kill_a_mob", "It Spreads", "Kill a mob near a Sculk Catalyst",
		"minecraft:sculk_catalyst", AdvancementFrameChallenge, "",
		true, true, false, 2, 1, cItSpreads, rItSpreads, 0)

	cTotem, rTotem := allOfCriteria("used_totem")
	add("minecraft:adventure/totem_of_undying", "minecraft:adventure/kill_a_mob", "Postmortal", "Use a Totem of Undying to cheat death",
		"minecraft:totem_of_undying", AdvancementFrameGoal, "",
		true, true, false, 2, -2, cTotem, rTotem, 0)

	cShootArrow, rShootArrow := allOfCriteria("shot_arrow")
	add("minecraft:adventure/shoot_arrow", "minecraft:adventure/kill_a_mob", "Take Aim", "Shoot something with an arrow",
		"minecraft:bow", AdvancementFrameTask, "",
		true, true, false, 2, 2, cShootArrow, rShootArrow, 0)

	cSniperDuel, rSniperDuel := allOfCriteria("killed_skeleton")
	add("minecraft:adventure/sniper_duel", "minecraft:adventure/shoot_arrow", "Sniper Duel", "Kill a Skeleton from at least 50 meters away",
		"minecraft:arrow", AdvancementFrameChallenge, "",
		true, true, false, 3, 2, cSniperDuel, rSniperDuel, 50)

	cBullseye, rBullseye := allOfCriteria("bullseye")
	add("minecraft:adventure/bullseye", "minecraft:adventure/shoot_arrow", "Bullseye", "Hit the bullseye of a Target block from at least 30 meters away",
		"minecraft:target", AdvancementFrameChallenge, "",
		true, true, false, 3, 3, cBullseye, rBullseye, 50)

	cOlBetsy, rOlBetsy := allOfCriteria("shot_crossbow")
	add("minecraft:adventure/ol_betsy", "minecraft:adventure/root", "Ol' Betsy", "Shoot a crossbow",
		"minecraft:crossbow", AdvancementFrameTask, "",
		true, true, false, 1, 4, cOlBetsy, rOlBetsy, 0)

	cWhosPillager, rWhosPillager := allOfCriteria("kill_pillager")
	add("minecraft:adventure/whos_the_pillager_now", "minecraft:adventure/ol_betsy", "Who's the Pillager Now?", "Give a Pillager a taste of their own medicine",
		"minecraft:crossbow", AdvancementFrameTask, "",
		true, true, false, 2, 4, cWhosPillager, rWhosPillager, 0)

	cArbalistic, rArbalistic := allOfCriteria("arbalistic")
	add("minecraft:adventure/arbalistic", "minecraft:adventure/ol_betsy", "Arbalistic", "Kill five unique mobs with one crossbow shot",
		"minecraft:crossbow", AdvancementFrameChallenge, "",
		true, true, true, 2, 5, cArbalistic, rArbalistic, 85)

	cHoneySlide, rHoneySlide := allOfCriteria("honey_block_slide")
	add("minecraft:adventure/honey_block_slide", "minecraft:adventure/root", "Sticky Situation", "Jump into a Honey Block to break your fall",
		"minecraft:honey_block", AdvancementFrameTask, "",
		true, true, false, 1, -2, cHoneySlide, rHoneySlide, 0)

	cPowderSnowWalk, rPowderSnowWalk := allOfCriteria("walk_on_powder_snow_with_leather_boots")
	add("minecraft:adventure/walk_on_powder_snow_with_leather_boots", "minecraft:adventure/sleep_in_bed", "Light as a Rabbit", "Walk on Powder Snow... without sinking in it",
		"minecraft:leather_boots", AdvancementFrameTask, "",
		true, true, false, 2, -3, cPowderSnowWalk, rPowderSnowWalk, 0)

	cSurgeProt, rSurgeProt := allOfCriteria("lightning_rod_with_villager_no_fire")
	add("minecraft:adventure/lightning_rod_with_villager_no_fire", "minecraft:adventure/root", "Surge Protector", "Protect a Villager from an undesired shock without starting a fire",
		"minecraft:lightning_rod", AdvancementFrameTask, "",
		true, true, false, 1, -3, cSurgeProt, rSurgeProt, 0)

	cFallWorldHeight, rFallWorldHeight := allOfCriteria("fall_from_world_height")
	add("minecraft:adventure/fall_from_world_height", "minecraft:adventure/sleep_in_bed", "Caves & Cliffs", "Free fall from the top of the world (build limit) to the bottom of the world and survive",
		"minecraft:water_bucket", AdvancementFrameTask, "",
		true, true, false, 2, -4, cFallWorldHeight, rFallWorldHeight, 0)

	cSalvageSherd, rSalvageSherd := allOfCriteria("has_sherd")
	add("minecraft:adventure/salvage_sherd", "minecraft:adventure/root", "Respecting the Remnants", "Brush a Suspicious block to obtain a Pottery Sherd",
		"minecraft:brush", AdvancementFrameTask, "",
		true, true, false, 1, -4, cSalvageSherd, rSalvageSherd, 0)

	cCarefulRest, rCarefulRest := allOfCriteria("pot_crafted_using_only_sherds")
	add("minecraft:adventure/craft_decorated_pot_using_only_sherds", "minecraft:adventure/salvage_sherd", "Careful Restoration", "Make a Decorated Pot out of 4 Pottery Sherds",
		"minecraft:decorated_pot", AdvancementFrameTask, "",
		true, true, false, 2, -5, cCarefulRest, rCarefulRest, 0)

	cSpyParrot, rSpyParrot := allOfCriteria("look_at_parrot")
	add("minecraft:adventure/spyglass_at_parrot", "minecraft:adventure/root", "Is It a Bird?", "Look at a Parrot through a Spyglass",
		"minecraft:spyglass", AdvancementFrameTask, "",
		true, true, false, 1, 5, cSpyParrot, rSpyParrot, 0)

	cSpyGhast, rSpyGhast := allOfCriteria("look_at_ghast")
	add("minecraft:adventure/spyglass_at_ghast", "minecraft:adventure/spyglass_at_parrot", "Is It a Balloon?", "Look at a Ghast through a Spyglass",
		"minecraft:spyglass", AdvancementFrameTask, "",
		true, true, false, 2, 6, cSpyGhast, rSpyGhast, 0)

	cSpyDragon, rSpyDragon := allOfCriteria("look_at_dragon")
	add("minecraft:adventure/spyglass_at_dragon", "minecraft:adventure/spyglass_at_ghast", "Is It a Plane?", "Look at the Ender Dragon through a Spyglass",
		"minecraft:spyglass", AdvancementFrameTask, "",
		true, true, false, 3, 6, cSpyDragon, rSpyDragon, 0)

	cThrowTrident, rThrowTrident := allOfCriteria("shot_trident")
	add("minecraft:adventure/throw_trident", "minecraft:adventure/kill_a_mob", "A Throwaway Joke", "Throw a Trident at something. Note: Throwing away your only weapon is not a good idea.",
		"minecraft:trident", AdvancementFrameTask, "",
		true, true, false, 2, 3, cThrowTrident, rThrowTrident, 0)

	cVeryFright, rVeryFright := allOfCriteria("struck_villager")
	add("minecraft:adventure/very_very_frightening", "minecraft:adventure/throw_trident", "Very Very Frightening", "Strike a Villager with lightning",
		"minecraft:trident", AdvancementFrameTask, "",
		true, true, false, 3, 4, cVeryFright, rVeryFright, 0)

	cSummonGolem, rSummonGolem := allOfCriteria("summoned_golem")
	add("minecraft:adventure/summon_iron_golem", "minecraft:adventure/trade", "Hired Help", "Summon an Iron Golem to help defend a village",
		"minecraft:carved_pumpkin", AdvancementFrameGoal, "",
		true, true, false, 2, 7, cSummonGolem, rSummonGolem, 0)

	cReadPowerBook, rReadPowerBook := allOfCriteria("chiseled_bookshelf")
	add("minecraft:adventure/read_power_from_chiseled_bookshelf", "minecraft:adventure/root", "The Power of Books", "Read the power signal of a Chiseled Bookshelf using a Comparator",
		"minecraft:chiseled_bookshelf", AdvancementFrameTask, "",
		true, true, false, 1, 6, cReadPowerBook, rReadPowerBook, 0)

	cBrushArmadillo, rBrushArmadillo := allOfCriteria("brush_armadillo")
	add("minecraft:adventure/brush_armadillo", "minecraft:adventure/root", "Isn't It Scute?", "Get Armadillo Scutes from an Armadillo using a Brush",
		"minecraft:armadillo_scute", AdvancementFrameTask, "",
		true, true, false, 1, 7, cBrushArmadillo, rBrushArmadillo, 0)

	cCrafterCrafter, rCrafterCrafter := allOfCriteria("crafter_crafted_crafter")
	add("minecraft:adventure/crafters_crafting_crafters", "minecraft:adventure/root", "Crafters Crafting Crafters", "Be near a Crafter when it crafts a Crafter",
		"minecraft:crafter", AdvancementFrameTask, "",
		true, true, false, 1, 8, cCrafterCrafter, rCrafterCrafter, 0)

	cLightenUp, rLightenUp := allOfCriteria("lighten_up")
	add("minecraft:adventure/lighten_up", "minecraft:adventure/root", "Lighten Up", "Scrape a Copper Bulb with an Axe to make it brighter",
		"minecraft:copper_bulb", AdvancementFrameTask, "",
		true, true, false, 1, 9, cLightenUp, rLightenUp, 0)

	cWhoNeedsRockets, rWhoNeedsRockets := allOfCriteria("who_needs_rockets")
	add("minecraft:adventure/who_needs_rockets", "minecraft:adventure/root", "Who Needs Rockets?", "Use a Wind Charge to launch yourself upward at least 8 blocks",
		"minecraft:wind_charge", AdvancementFrameTask, "",
		true, true, false, 1, 10, cWhoNeedsRockets, rWhoNeedsRockets, 0)

	cOverOverkill, rOverOverkill := allOfCriteria("overoverkill")
	add("minecraft:adventure/overoverkill", "minecraft:adventure/root", "Over-Overkill", "Deal 50 hearts of damage in a single hit using the Mace",
		"minecraft:mace", AdvancementFrameChallenge, "",
		true, true, false, 1, 11, cOverOverkill, rOverOverkill, 50)

	// --- Husbandry tab (minecraft:husbandry/*) ---
	cHusbRoot, rHusbRoot := allOfCriteria("consumed_item")
	add("minecraft:husbandry/root", "", "Husbandry", "The world is full of friends and food",
		"minecraft:hay_block", AdvancementFrameTask, AdvancementBgHusbandry,
		false, false, false, 0, 0, cHusbRoot, rHusbRoot, 0)

	cSeed, rSeed := anyOfCriteria("wheat", "pumpkin_stem", "melon_stem", "beetroots", "nether_wart", "carrots", "potatoes", "cocoa", "sweet_berry_bush", "torchflower", "pitcher_crop")
	add("minecraft:husbandry/plant_seed", "minecraft:husbandry/root", "A Seedy Place", "Plant a seed and watch it grow",
		"minecraft:wheat", AdvancementFrameTask, "",
		true, true, false, 1, 0, cSeed, rSeed, 0)

	dietFoods := []string{
		"apple", "golden_apple", "bread", "cooked_porkchop", "cooked_beef",
		"cooked_chicken", "cooked_mutton", "cooked_cod", "cooked_salmon",
		"carrot", "baked_potato", "melon_slice", "cookie", "pumpkin_pie", "rotten_flesh",
	}
	cDiet, rDiet := allOfCriteria(dietFoods...)
	add("minecraft:husbandry/balanced_diet", "minecraft:husbandry/plant_seed", "A Balanced Diet", "Eat everything that is edible, even if it's not good for you",
		"minecraft:apple", AdvancementFrameChallenge, "",
		true, true, false, 2, -1, cDiet, rDiet, 100)

	cNetheriteHoe, rNetheriteHoe := allOfCriteria("netherite_hoe")
	add("minecraft:husbandry/obtain_netherite_hoe", "minecraft:husbandry/plant_seed", "Serious Dedication", "Use a Netherite Ingot to upgrade a Hoe, and then reevaluate your life choices",
		"minecraft:netherite_hoe", AdvancementFrameChallenge, "",
		true, true, false, 2, 1, cNetheriteHoe, rNetheriteHoe, 100)

	cFishy, rFishy := anyOfCriteria("cod", "salmon", "tropical_fish", "pufferfish")
	add("minecraft:husbandry/fishy_business", "minecraft:husbandry/root", "Fishy Business", "Catch a fish",
		"minecraft:fishing_rod", AdvancementFrameTask, "",
		true, true, false, 1, 2, cFishy, rFishy, 0)

	cBreed, rBreed := allOfCriteria("bred")
	add("minecraft:husbandry/breed_an_animal", "minecraft:husbandry/root", "The Parrots and the Bats", "Breed two animals together",
		"minecraft:wheat", AdvancementFrameTask, "",
		true, true, false, 1, -1, cBreed, rBreed, 0)

	cTame, rTame := allOfCriteria("tamed_animal")
	add("minecraft:husbandry/tame_an_animal", "minecraft:husbandry/root", "Best Friends Forever", "Tame an animal",
		"minecraft:lead", AdvancementFrameTask, "",
		true, true, false, 1, 1, cTame, rTame, 0)

	cSafeHoney, rSafeHoney := allOfCriteria("safely_harvest_honey")
	add("minecraft:husbandry/safely_harvest_honey", "minecraft:husbandry/root", "Bee Our Guest", "Use a Campfire to collect Honey from a Beehive using a Bottle without aggravating the bees",
		"minecraft:honey_bottle", AdvancementFrameTask, "",
		true, true, false, 1, 3, cSafeHoney, rSafeHoney, 0)

	cSilkNest, rSilkNest := allOfCriteria("silk_touch_nest")
	add("minecraft:husbandry/silk_touch_nest", "minecraft:husbandry/root", "Total Beelocation", "Move a Bee Nest or Beehive, with 3 bees inside, using Silk Touch",
		"minecraft:bee_nest", AdvancementFrameTask, "",
		true, true, false, 1, 4, cSilkNest, rSilkNest, 0)

	cWaxOn, rWaxOn := allOfCriteria("wax_on")
	add("minecraft:husbandry/wax_on", "minecraft:husbandry/safely_harvest_honey", "Wax On", "Apply Honeycomb to a Copper block!",
		"minecraft:honeycomb", AdvancementFrameTask, "",
		true, true, false, 2, 3, cWaxOn, rWaxOn, 0)

	cWaxOff, rWaxOff := allOfCriteria("wax_off")
	add("minecraft:husbandry/wax_off", "minecraft:husbandry/wax_on", "Wax Off", "Scrape Wax off of a Copper block!",
		"minecraft:stone_axe", AdvancementFrameTask, "",
		true, true, false, 3, 3, cWaxOff, rWaxOff, 0)

	cGlowSign, rGlowSign := allOfCriteria("make_a_sign_glow")
	add("minecraft:husbandry/make_a_sign_glow", "minecraft:husbandry/root", "Glow and Behold!", "Make the text of any kind of sign glow",
		"minecraft:glow_ink_sac", AdvancementFrameTask, "",
		true, true, false, 1, 5, cGlowSign, rGlowSign, 0)

	cBoatGoat, rBoatGoat := allOfCriteria("ride_a_boat_with_a_goat")
	add("minecraft:husbandry/ride_a_boat_with_a_goat", "minecraft:husbandry/root", "Whatever Floats Your Goat!", "Get in a Boat and float with a Goat",
		"minecraft:oak_boat", AdvancementFrameTask, "",
		true, true, false, 1, 6, cBoatGoat, rBoatGoat, 0)

	cTadpoleBucket, rTadpoleBucket := allOfCriteria("tadpole_bucket")
	add("minecraft:husbandry/tadpole_in_a_bucket", "minecraft:husbandry/fishy_business", "Bukkit Bukkit", "Catch a Tadpole in a Bucket",
		"minecraft:tadpole_bucket", AdvancementFrameTask, "",
		true, true, false, 2, 2, cTadpoleBucket, rTadpoleBucket, 0)

	cAxolotlBucket, rAxolotlBucket := allOfCriteria("axolotl_bucket")
	add("minecraft:husbandry/axolotl_in_a_bucket", "minecraft:husbandry/fishy_business", "The Cutest Predator", "Catch an Axolotl in a Bucket",
		"minecraft:axolotl_bucket", AdvancementFrameTask, "",
		true, true, false, 2, 4, cAxolotlBucket, rAxolotlBucket, 0)

	cSnifferEgg, rSnifferEgg := allOfCriteria("obtain_sniffer_egg")
	add("minecraft:husbandry/obtain_sniffer_egg", "minecraft:husbandry/root", "Smells Interesting", "Obtain a Sniffer Egg",
		"minecraft:sniffer_egg", AdvancementFrameTask, "",
		true, true, true, 1, 7, cSnifferEgg, rSnifferEgg, 0)

	// --- Nether tab (minecraft:nether/*) ---
	cNetherRoot, rNetherRoot := allOfCriteria("entered_nether")
	add("minecraft:nether/root", "", "Nether", "Bring summer clothes",
		"minecraft:red_nether_bricks", AdvancementFrameTask, AdvancementBgNether,
		false, false, false, 0, 0, cNetherRoot, rNetherRoot, 0)

	cDebris, rDebris := allOfCriteria("ancient_debris")
	add("minecraft:nether/obtain_ancient_debris", "minecraft:nether/root", "Hidden in the Depths", "Obtain Ancient Debris",
		"minecraft:ancient_debris", AdvancementFrameTask, "",
		true, true, false, 1, 0, cDebris, rDebris, 0)

	cNetheriteArmor, rNetheriteArmor := allOfCriteria("netherite_helmet", "netherite_chestplate", "netherite_leggings", "netherite_boots")
	add("minecraft:nether/netherite_armor", "minecraft:nether/obtain_ancient_debris", "Cover Me in Debris", "Get a full suit of Netherite armor",
		"minecraft:netherite_chestplate", AdvancementFrameChallenge, "",
		true, true, false, 2, 0, cNetheriteArmor, rNetheriteArmor, 100)

	cBlazeRod, rBlazeRod := allOfCriteria("blaze_rod")
	add("minecraft:nether/obtain_blaze_rod", "minecraft:nether/root", "Into Fire", "Relieve a Blaze of its rod",
		"minecraft:blaze_rod", AdvancementFrameTask, "",
		true, true, false, 1, -1, cBlazeRod, rBlazeRod, 0)

	cBrew, rBrew := allOfCriteria("potion")
	add("minecraft:nether/brew_potion", "minecraft:nether/root", "Local Brewery", "Brew a potion",
		"minecraft:potion", AdvancementFrameTask, "",
		true, true, false, 1, 1, cBrew, rBrew, 0)

	cAllPotions, rAllPotions := allOfCriteria("all_effects")
	add("minecraft:nether/all_potions", "minecraft:nether/brew_potion", "A Furious Cocktail", "Have every potion effect applied at the same time",
		"minecraft:milk_bucket", AdvancementFrameChallenge, "",
		true, true, false, 2, 1, cAllPotions, rAllPotions, 100)

	cCreateBeacon, rCreateBeacon := allOfCriteria("construct_beacon")
	add("minecraft:nether/create_beacon", "minecraft:nether/root", "Bring Home the Beacon", "Construct and place a Beacon",
		"minecraft:beacon", AdvancementFrameTask, "",
		true, true, false, 1, 2, cCreateBeacon, rCreateBeacon, 0)

	cFullBeacon, rFullBeacon := allOfCriteria("construct_beacon")
	add("minecraft:nether/create_full_beacon", "minecraft:nether/create_beacon", "Beaconator", "Bring a Beacon to full power",
		"minecraft:beacon", AdvancementFrameGoal, "",
		true, true, false, 2, 2, cFullBeacon, rFullBeacon, 0)

	cReturnSender, rReturnSender := allOfCriteria("killed_ghast")
	add("minecraft:nether/return_to_sender", "minecraft:nether/root", "Return to Sender", "Destroy a Ghast with a fireball",
		"minecraft:fire_charge", AdvancementFrameChallenge, "",
		true, true, false, 1, -2, cReturnSender, rReturnSender, 50)

	cFastTravel, rFastTravel := allOfCriteria("travelled")
	add("minecraft:nether/fast_travel", "minecraft:nether/root", "Subspace Bubble", "Use the Nether to travel 7 km in the Overworld",
		"minecraft:map", AdvancementFrameChallenge, "",
		true, true, false, 1, -3, cFastTravel, rFastTravel, 100)

	cWitherSkull, rWitherSkull := allOfCriteria("wither_skeleton_skull")
	add("minecraft:nether/get_wither_skull", "minecraft:nether/root", "Spooky Scary Skeleton", "Obtain a Wither Skeleton's skull",
		"minecraft:wither_skeleton_skull", AdvancementFrameTask, "",
		true, true, false, 1, 3, cWitherSkull, rWitherSkull, 0)

	cSummonWither, rSummonWither := allOfCriteria("summoned")
	add("minecraft:nether/summon_wither", "minecraft:nether/get_wither_skull", "Withering Heights", "Summon the Wither",
		"minecraft:nether_star", AdvancementFrameTask, "",
		true, true, false, 2, 3, cSummonWither, rSummonWither, 0)

	cChargeAnchor, rChargeAnchor := allOfCriteria("charge_respawn_anchor")
	add("minecraft:nether/charge_respawn_anchor", "minecraft:nether/root", "Not Quite \"Nine\" Lives", "Charge a Respawn Anchor to the maximum",
		"minecraft:respawn_anchor", AdvancementFrameTask, "",
		true, true, false, 1, 4, cChargeAnchor, rChargeAnchor, 0)

	cUseLodestone, rUseLodestone := allOfCriteria("use_lodestone")
	add("minecraft:nether/use_lodestone", "minecraft:nether/obtain_ancient_debris", "Country Lode, Take Me Home", "Use a Compass on a Lodestone",
		"minecraft:lodestone", AdvancementFrameTask, "",
		true, true, false, 2, -1, cUseLodestone, rUseLodestone, 0)

	cRideStrider, rRideStrider := allOfCriteria("used_warped_fungus_on_a_stick")
	add("minecraft:nether/ride_strider", "minecraft:nether/root", "This Boat Has Legs", "Ride a Strider with a Warped Fungus on a Stick",
		"minecraft:warped_fungus_on_a_stick", AdvancementFrameTask, "",
		true, true, false, 1, 5, cRideStrider, rRideStrider, 0)

	cRideStriderLava, rRideStriderLava := allOfCriteria("ride_entity_distance")
	add("minecraft:nether/ride_strider_in_overworld_lava", "minecraft:nether/ride_strider", "Feels Like Home", "Take a Strider for a loooong ride on a lava lake in the Overworld",
		"minecraft:warped_fungus_on_a_stick", AdvancementFrameTask, "",
		true, true, false, 2, 5, cRideStriderLava, rRideStriderLava, 0)

	// --- End tab (minecraft:end/*) ---
	cEndRoot, rEndRoot := allOfCriteria("entered_end")
	add("minecraft:end/root", "", "The End", "Or the beginning?",
		"minecraft:end_stone", AdvancementFrameTask, AdvancementBgEnd,
		false, false, false, 0, 0, cEndRoot, rEndRoot, 0)

	cKillDragon, rKillDragon := allOfCriteria("killed_dragon")
	add("minecraft:end/kill_dragon", "minecraft:end/root", "Free the End", "Good luck",
		"minecraft:dragon_head", AdvancementFrameTask, "",
		true, true, false, 1, 0, cKillDragon, rKillDragon, 0)

	cDragonEgg, rDragonEgg := allOfCriteria("dragon_egg")
	add("minecraft:end/dragon_egg", "minecraft:end/kill_dragon", "The Next Generation", "Hold the Dragon Egg",
		"minecraft:dragon_egg", AdvancementFrameGoal, "",
		true, true, false, 2, -1, cDragonEgg, rDragonEgg, 0)

	cEndGateway, rEndGateway := allOfCriteria("entered_end_gateway")
	add("minecraft:end/enter_end_gateway", "minecraft:end/kill_dragon", "Remote Getaway", "Escape the island",
		"minecraft:ender_pearl", AdvancementFrameTask, "",
		true, true, false, 2, 0, cEndGateway, rEndGateway, 0)

	cRespawnDragon, rRespawnDragon := allOfCriteria("summoned_dragon")
	add("minecraft:end/respawn_dragon", "minecraft:end/kill_dragon", "The End... Again...", "Respawn the Ender Dragon",
		"minecraft:end_crystal", AdvancementFrameGoal, "",
		true, true, false, 2, 1, cRespawnDragon, rRespawnDragon, 0)

	cDragonBreath, rDragonBreath := allOfCriteria("dragon_breath")
	add("minecraft:end/dragon_breath", "minecraft:end/kill_dragon", "You Need a Mint", "Collect Dragon's Breath in a Glass Bottle",
		"minecraft:dragon_breath", AdvancementFrameGoal, "",
		true, true, false, 2, 2, cDragonBreath, rDragonBreath, 0)

	cElytra, rElytra := allOfCriteria("elytra")
	add("minecraft:end/elytra", "minecraft:end/enter_end_gateway", "Sky's the Limit", "Find Elytra",
		"minecraft:elytra", AdvancementFrameGoal, "",
		true, true, false, 3, 0, cElytra, rElytra, 0)

	cLevitate, rLevitate := allOfCriteria("levitated")
	add("minecraft:end/levitate", "minecraft:end/enter_end_gateway", "Great View From Up Here", "Levitate up 50 blocks from the attacks of a Shulker",
		"minecraft:shulker_shell", AdvancementFrameChallenge, "",
		true, true, false, 3, 1, cLevitate, rLevitate, 50)

	reg := &AdvancementRegistry{
		defs:     defs,
		byID:     make(map[string]*AdvancementDef, len(defs)),
		children: make(map[string][]*AdvancementDef),
	}
	for _, d := range defs {
		reg.byID[d.ID] = d
		if d.ParentID != "" {
			reg.children[d.ParentID] = append(reg.children[d.ParentID], d)
		}
	}
	return reg
}
