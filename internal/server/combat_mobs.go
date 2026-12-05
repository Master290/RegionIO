package server

import (
	"math/rand"

	"regionio/internal/world"
)

// MobMaxHealth returns the default maximum health for a mob entity type.
func MobMaxHealth(typeName string) float32 {
	return ResolveMobMaxHealth(typeName)
}

// CookLootItemID maps eligible raw meat/fish item IDs to their cooked variants
// when a mob dies while burning (including Fire Aspect hits).
func CookLootItemID(itemID string) string {
	switch normalizeFoodItemID(itemID) {
	case "minecraft:beef":
		return "minecraft:cooked_beef"
	case "minecraft:porkchop":
		return "minecraft:cooked_porkchop"
	case "minecraft:mutton":
		return "minecraft:cooked_mutton"
	case "minecraft:chicken":
		return "minecraft:cooked_chicken"
	case "minecraft:rabbit":
		return "minecraft:cooked_rabbit"
	case "minecraft:cod":
		return "minecraft:cooked_cod"
	case "minecraft:salmon":
		return "minecraft:cooked_salmon"
	default:
		return itemID
	}
}

// CookLootDropsOnFire converts any cookable raw meat/fish stacks in drops to
// their cooked item variants while preserving stack counts.
func CookLootDropsOnFire(drops []world.ItemStack) []world.ItemStack {
	if len(drops) == 0 {
		return drops
	}
	out := make([]world.ItemStack, 0, len(drops))
	for _, st := range drops {
		if st.IsEmpty() {
			continue
		}
		origID := st.ResolvedID()
		cookedID := CookLootItemID(origID)
		if cookedID != origID {
			if cooked := world.NewNamedItemStack(cookedID, st.Count); !cooked.IsEmpty() {
				out = append(out, cooked)
				continue
			}
		}
		out = append(out, st)
	}
	return out
}

func lootingBonusCount(lootingLevel int, rng *rand.Rand) int32 {
	if lootingLevel <= 0 {
		return 0
	}
	if rng == nil {
		return int32(lootingLevel)
	}
	return int32(rng.Intn(lootingLevel + 1))
}

// MobLootDrops returns the item stack(s) dropped when a mob of typeName dies.
// Zombies drop minecraft:rotten_flesh (1..2) and pigs drop minecraft:porkchop (1..3).
func MobLootDrops(typeName string, rng *rand.Rand) []world.ItemStack {
	return MobLootDropsWithOptions(typeName, rng, 0, false)
}

// MobLootDropsWithOptions returns the item stack(s) dropped when a mob of
// typeName dies, applying vanilla Looting (0..lootingLevel bonus rolls on
// common drops and boosted rare drop chances) and Fire Aspect / on-fire cooking.
func MobLootDropsWithOptions(typeName string, rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	var drops []world.ItemStack
	switch normalizeFoodItemID(typeName) {
	case MobTypeZombie:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(2)) // 1..2 rotten flesh
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:rotten_flesh", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
		if rng != nil && rng.Float64() < 0.025+0.01*float64(lootingLevel) {
			rareItems := [3]string{"minecraft:iron_ingot", "minecraft:carrot", "minecraft:potato"}
			if rare := world.NewNamedItemStack(rareItems[rng.Intn(len(rareItems))], 1); !rare.IsEmpty() {
				drops = append(drops, rare)
			}
		}
	case MobTypePig:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(3)) // 1..3 raw porkchop
		}
		count += lootingBonusCount(lootingLevel, rng)
		meatID := "minecraft:porkchop"
		if onFire {
			meatID = "minecraft:cooked_porkchop"
		}
		if stack := world.NewNamedItemStack(meatID, count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case "minecraft:cow":
		drops = RollCowDeathLoot(rng, lootingLevel, onFire)
	case "minecraft:chicken":
		drops = RollChickenDeathLoot(rng, lootingLevel, onFire)
	case "minecraft:sheep":
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(2)) // 1..2 mutton
		}
		count += lootingBonusCount(lootingLevel, rng)
		meatID := "minecraft:mutton"
		if onFire {
			meatID = "minecraft:cooked_mutton"
		}
		if stack := world.NewNamedItemStack(meatID, count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case "minecraft:spider", MobTypeCaveSpider:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(2))
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:string", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
		if rng != nil {
			eyeCount := int32(rng.Intn(3)-1) + lootingBonusCount(lootingLevel, rng)
			if eyeCount > 0 {
				if eye := world.NewNamedItemStack("minecraft:spider_eye", eyeCount); !eye.IsEmpty() {
					drops = append(drops, eye)
				}
			}
		}
	case "minecraft:skeleton":
		bones := int32(1)
		if rng != nil {
			bones = int32(1 + rng.Intn(2))
		}
		bones += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:bone", bones); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
		if rng != nil {
			arrows := int32(rng.Intn(3)) + lootingBonusCount(lootingLevel, rng)
			if arrows > 0 {
				if a := world.NewNamedItemStack("minecraft:arrow", arrows); !a.IsEmpty() {
					drops = append(drops, a)
				}
			}
		}
	case "minecraft:creeper":
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(2))
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:gunpowder", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeIronGolem:
		ingots := int32(3)
		if rng != nil {
			ingots += int32(rng.Intn(3)) // 3..5 iron_ingot
		}
		if s1 := world.NewNamedItemStack("minecraft:iron_ingot", ingots); !s1.IsEmpty() {
			drops = append(drops, s1)
		}
		poppies := int32(1)
		if rng != nil {
			poppies = int32(rng.Intn(3)) // 0..2 poppy
		}
		if poppies > 0 {
			if s2 := world.NewNamedItemStack("minecraft:poppy", poppies); !s2.IsEmpty() {
				drops = append(drops, s2)
			}
		}
	case MobTypePhantom:
		count := int32(1) + lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:phantom_membrane", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeEnderman:
		drops = RollEndermanDeathLoot(rng, lootingLevel, world.StateAir)
	case MobTypeBlaze:
		drops = RollBlazeDeathLoot(rng, lootingLevel, true)
	case MobTypeGhast:
		drops = RollGhastDeathLoot(rng, lootingLevel)
	case MobTypeHoglin:
		drops = RollHoglinDeathLoot(rng, lootingLevel, onFire)
	case MobTypeZoglin:
		drops = RollZoglinDeathLoot(rng, lootingLevel)
	case MobTypeStrider:
		drops = RollStriderDeathLoot(rng, lootingLevel, false)
	case MobTypeZombifiedPiglin:
		drops = RollZombifiedPiglinDeathLoot(rng, lootingLevel)
	case MobTypeParrot:
		feathers := int32(1)
		if rng != nil {
			feathers = int32(1 + rng.Intn(2))
		}
		feathers += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:feather", feathers); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeLlama, MobTypeTraderLlama:
		count := int32(1) + lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:leather", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeSkeletonHorse:
		count := int32(1) + lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:bone", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeZombieHorse:
		count := int32(1) + lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:rotten_flesh", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeCat:
		drops = RollCatDeathLoot(rng, lootingLevel)
	case MobTypeWither:
		if stack := world.NewNamedItemStack(NetherStarItemID, 1); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeWitherSkeleton:
		drops = RollWitherSkeletonDeathLoot(rng, lootingLevel, false)
	case MobTypeHusk:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(2))
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack("minecraft:rotten_flesh", count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeDrowned:
		drops = RollDrownedDeathLoot(rng, lootingLevel, true, UndeadGearState{})
	case MobTypeStray:
		drops = RollStrayDeathLoot(rng, true)
		if lootingLevel > 0 {
			for i := range drops {
				drops[i].Count += lootingBonusCount(lootingLevel, rng)
			}
		}
	case MobTypeWarden:
		if stack := world.NewNamedItemStack(SculkCatalystItemID, 1); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeBreeze:
		if stack := RollBreezeRodDrops(rng, int32(lootingLevel)); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeBogged:
		drops = RollBoggedDeathLootWithLooting(rng, true, int32(lootingLevel))
	case MobTypeSquid:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(3)) // 1..3 ink_sac
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack(InkSacItemID, count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeGlowSquid:
		count := int32(1)
		if rng != nil {
			count = int32(1 + rng.Intn(3)) // 1..3 glow_ink_sac
		}
		count += lootingBonusCount(lootingLevel, rng)
		if stack := world.NewNamedItemStack(GlowInkSacItemID, count); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		normFish := canonicalResourceName(typeName)
		if onFire {
			normFish = CookLootItemID(normFish)
		}
		if stack := world.NewNamedItemStack(normFish, 1); !stack.IsEmpty() {
			drops = append(drops, stack)
		}
	case MobTypeGuardian:
		drops = RollGuardianDeathLoot(rng, lootingLevel, onFire, true)
	case MobTypeElderGuardian:
		drops = RollElderGuardianDeathLoot(rng, lootingLevel, onFire, true)
	case MobTypeShulker:
		drops = RollShulkerDeathLoot(rng, lootingLevel)
	case MobTypeRabbit:
		drops = RollRabbitDeathLoot(rng, lootingLevel, onFire)
	case MobTypePanda:
		drops = RollPandaDeathLoot(rng)
	case MobTypeMooshroom:
		drops = RollMooshroomDeathLoot(rng, lootingLevel, onFire)
	case MobTypeGoat:
		drops = RollGoatDeathLoot(rng, lootingLevel, onFire)
	case MobTypeEvoker:
		drops = RollEvokerDeathLoot2612(true, rng, lootingLevel)
	case MobTypeVindicator:
		drops = RollVindicatorDeathLoot2612(true, rng, lootingLevel)
	case MobTypePillager:
		drops = RollPillagerDeathLoot2612(rng, lootingLevel)
	case MobTypeRavager:
		drops = RollRavagerDeathLoot2612()
	case MobTypeWitch:
		drops = RollWitchDeathLoot2612(rng, lootingLevel)
	case MobTypeBat:
		drops = RollBatDeathLoot2612()
	case MobTypeSnowGolem:
		drops = RollSnowGolemDeathLoot2612(rng)
	case MobTypeNautilus:
		drops = RollNautilusDeathLoot2612(true, lootingLevel, rng)
	case MobTypeZombieNautilus:
		drops = RollZombieNautilusDeathLoot2612(true, lootingLevel, rng)
	case MobTypePolarBear:
		drops = RollPolarBearDeathLoot2612(onFire, lootingLevel, rng)
	case MobTypeDolphin:
		drops = RollDolphinDeathLoot2612(onFire, rng, lootingLevel)
	}
	if onFire && len(drops) > 0 {
		return CookLootDropsOnFire(drops)
	}
	return drops
}

func mobHurtSound(typeName string) (sound string, source int32) {
	switch normalizeFoodItemID(typeName) {
	case MobTypeZombie:
		return "minecraft:entity.zombie.hurt", SoundSourceHostile
	case MobTypeBogged:
		return SoundBoggedHurt, SoundSourceHostile
	case MobTypeBreeze:
		return SoundBreezeHurt, SoundSourceHostile
	case MobTypePig:
		return "minecraft:entity.pig.hurt", SoundSourceNeutral
	case MobTypeSniffer:
		return SoundSnifferHurt, SoundSourceNeutral
	case MobTypeArmadillo:
		return SoundArmadilloHurt, SoundSourceNeutral
	case MobTypeCamel:
		return SoundCamelHurt, SoundSourceNeutral
	case MobTypeAllay:
		return SoundAllayHurt, SoundSourceNeutral
	case MobTypeFrog:
		return SoundFrogHurt, SoundSourceNeutral
	case MobTypeTadpole:
		return SoundTadpoleHurt, SoundSourceNeutral
	case MobTypeAxolotl:
		return SoundAxolotlHurt, SoundSourceNeutral
	case MobTypeGoat:
		return SoundGoatHurt, SoundSourceNeutral
	case MobTypeBee:
		return SoundBeeHurt, SoundSourceNeutral
	case MobTypeVillager:
		return "minecraft:entity.villager.hurt", SoundSourceNeutral
	case MobTypeWanderingTrader:
		return SoundWanderingTraderHurt, SoundSourceNeutral
	case MobTypeWolf:
		return "minecraft:entity.wolf.hurt", SoundSourceNeutral
	case MobTypeCat:
		return "minecraft:entity.cat.hurt", SoundSourceNeutral
	case MobTypeParrot:
		return "minecraft:entity.parrot.hurt", SoundSourceNeutral
	case MobTypeFox:
		return SoundFoxHurt, SoundSourceNeutral
	case MobTypePanda:
		return SoundPandaHurt, SoundSourceNeutral
	case MobTypeOcelot:
		return SoundOcelotHurt, SoundSourceNeutral
	case MobTypePiglin:
		return SoundPiglinHurt, SoundSourceHostile
	case MobTypePiglinBrute:
		return SoundPiglinBruteHurt, SoundSourceHostile
	case MobTypeZombifiedPiglin:
		return SoundZombifiedPiglinHurt, SoundSourceHostile
	case MobTypeHoglin:
		return SoundHoglinHurt, SoundSourceHostile
	case MobTypeZoglin:
		return SoundZoglinHurt, SoundSourceHostile
	case MobTypeStrider:
		return SoundStriderHurt, SoundSourceNeutral
	case MobTypeDolphin:
		return SoundDolphinHurt, SoundSourceNeutral
	case MobTypeTurtle:
		return SoundTurtleHurt, SoundSourceNeutral
	case MobTypeSquid:
		return SoundSquidHurt, SoundSourceNeutral
	case MobTypeGlowSquid:
		return SoundGlowSquidHurt, SoundSourceNeutral
	case MobTypeCod:
		return SoundCodHurt, SoundSourceNeutral
	case MobTypeSalmon:
		return SoundSalmonHurt, SoundSourceNeutral
	case MobTypeTropicalFish:
		return SoundTropicalFishHurt, SoundSourceNeutral
	case MobTypePufferfish:
		return SoundPufferfishHurt, SoundSourceNeutral
	case MobTypeGuardian:
		return SoundGuardianHurt, SoundSourceHostile
	case MobTypeElderGuardian:
		return SoundElderGuardianHurt, SoundSourceHostile
	case MobTypeShulker:
		return SoundShulkerHurt, SoundSourceHostile
	case MobTypeCreaking:
		return SoundCreakingSway, SoundSourceHostile
	case MobTypeRabbit:
		return SoundRabbitHurt, SoundSourceNeutral
	case MobTypePillager:
		return SoundPillagerHurt, SoundSourceHostile
	case MobTypeVindicator:
		return SoundVindicatorHurt, SoundSourceHostile
	case MobTypeEvoker:
		return SoundEvokerHurt, SoundSourceHostile
	case MobTypeIllusioner:
		return SoundIllusionerHurt, SoundSourceHostile
	case MobTypeVex:
		return SoundVexHurt, SoundSourceHostile
	case MobTypeWitch:
		return SoundWitchHurt, SoundSourceHostile
	case MobTypeRavager:
		return SoundRavagerHurt, SoundSourceHostile
	case MobTypeHusk:
		return SoundHuskHurt, SoundSourceHostile
	case MobTypeDrowned:
		return SoundDrownedHurt, SoundSourceHostile
	case MobTypeStray:
		return SoundStrayHurt, SoundSourceHostile
	case MobTypeWitherSkeleton:
		return SoundWitherSkeletonHurt, SoundSourceHostile
	case MobTypeSilverfish:
		return SoundSilverfishHurt, SoundSourceHostile
	case MobTypeEnderman:
		return SoundEndermanHurt, SoundSourceHostile
	case MobTypeEndermite:
		return SoundEndermiteHurt, SoundSourceHostile
	case MobTypeBlaze:
		return SoundBlazeHurt, SoundSourceHostile
	case MobTypeGhast:
		return SoundGhastHurt, SoundSourceHostile
	case MobTypeMagmaCube:
		return SoundMagmaCubeHurt, SoundSourceHostile
	case MobTypeSlime:
		return SoundSlimeHurt, SoundSourceHostile
	case MobTypeHorse:
		return SoundHorseHurt, SoundSourceNeutral
	case MobTypeDonkey:
		return SoundDonkeyHurt, SoundSourceNeutral
	case MobTypeMule:
		return SoundMuleHurt, SoundSourceNeutral
	case MobTypeSkeletonHorse:
		return SoundSkeletonHorseHurt, SoundSourceNeutral
	case MobTypeZombieHorse:
		return SoundZombieHorseHurt, SoundSourceNeutral
	case MobTypeLlama, MobTypeTraderLlama:
		return SoundLlamaHurt, SoundSourceNeutral
	case MobTypeIronGolem:
		return "minecraft:entity.iron_golem.hurt", SoundSourceNeutral
	case MobTypePhantom:
		return "minecraft:entity.phantom.hurt", SoundSourceHostile
	case MobTypeWarden:
		return SoundWardenHurt, SoundSourceHostile
	case MobTypeWither:
		return "minecraft:entity.wither.hurt", SoundSourceHostile
	case MobTypeEnderDragon:
		return "minecraft:entity.ender_dragon.hurt", SoundSourceHostile
	case MobTypeSpider, MobTypeCaveSpider:
		return "minecraft:entity.spider.hurt", SoundSourceHostile
	case MobTypeBat:
		return SoundBatHurt, SoundSourceNeutral
	case MobTypeSnowGolem:
		return SoundSnowGolemHurt, SoundSourceNeutral
	case MobTypeCopperGolem:
		return SoundCopperGolemHurt, SoundSourceNeutral
	case MobTypeNautilus:
		return SoundNautilusHurt, SoundSourceNeutral
	case MobTypeZombieNautilus:
		return SoundZombieNautilusHurt, SoundSourceNeutral
	default:
		return "minecraft:entity.generic.hurt", SoundSourceNeutral
	}
}

func mobDeathSound(typeName string) (sound string, source int32) {
	switch normalizeFoodItemID(typeName) {
	case MobTypeZombie:
		return "minecraft:entity.zombie.death", SoundSourceHostile
	case MobTypeBogged:
		return SoundBoggedDeath, SoundSourceHostile
	case MobTypeBreeze:
		return SoundBreezeDeath, SoundSourceHostile
	case MobTypePig:
		return "minecraft:entity.pig.death", SoundSourceNeutral
	case MobTypeSniffer:
		return SoundSnifferDeath, SoundSourceNeutral
	case MobTypeArmadillo:
		return SoundArmadilloDeath, SoundSourceNeutral
	case MobTypeCamel:
		return SoundCamelDeath, SoundSourceNeutral
	case MobTypeAllay:
		return SoundAllayDeath, SoundSourceNeutral
	case MobTypeFrog:
		return SoundFrogDeath, SoundSourceNeutral
	case MobTypeTadpole:
		return SoundTadpoleDeath, SoundSourceNeutral
	case MobTypeAxolotl:
		return SoundAxolotlDeath, SoundSourceNeutral
	case MobTypeGoat:
		return SoundGoatDeath, SoundSourceNeutral
	case MobTypeBee:
		return SoundBeeDeath, SoundSourceNeutral
	case MobTypeVillager:
		return "minecraft:entity.villager.death", SoundSourceNeutral
	case MobTypeWanderingTrader:
		return SoundWanderingTraderDeath, SoundSourceNeutral
	case MobTypeWolf:
		return "minecraft:entity.wolf.death", SoundSourceNeutral
	case MobTypeCat:
		return "minecraft:entity.cat.death", SoundSourceNeutral
	case MobTypeParrot:
		return "minecraft:entity.parrot.death", SoundSourceNeutral
	case MobTypeFox:
		return SoundFoxDeath, SoundSourceNeutral
	case MobTypePanda:
		return SoundPandaDeath, SoundSourceNeutral
	case MobTypeOcelot:
		return SoundOcelotDeath, SoundSourceNeutral
	case MobTypePiglin:
		return SoundPiglinDeath, SoundSourceHostile
	case MobTypePiglinBrute:
		return SoundPiglinBruteDeath, SoundSourceHostile
	case MobTypeZombifiedPiglin:
		return SoundZombifiedPiglinDeath, SoundSourceHostile
	case MobTypeHoglin:
		return SoundHoglinDeath, SoundSourceHostile
	case MobTypeZoglin:
		return SoundZoglinDeath, SoundSourceHostile
	case MobTypeStrider:
		return SoundStriderDeath, SoundSourceNeutral
	case MobTypeDolphin:
		return SoundDolphinDeath, SoundSourceNeutral
	case MobTypeTurtle:
		return SoundTurtleDeath, SoundSourceNeutral
	case MobTypeSquid:
		return SoundSquidDeath, SoundSourceNeutral
	case MobTypeGlowSquid:
		return SoundGlowSquidDeath, SoundSourceNeutral
	case MobTypeCod:
		return SoundCodDeath, SoundSourceNeutral
	case MobTypeSalmon:
		return SoundSalmonDeath, SoundSourceNeutral
	case MobTypeTropicalFish:
		return SoundTropicalFishDeath, SoundSourceNeutral
	case MobTypePufferfish:
		return SoundPufferfishDeath, SoundSourceNeutral
	case MobTypeGuardian:
		return SoundGuardianDeath, SoundSourceHostile
	case MobTypeElderGuardian:
		return SoundElderGuardianDeath, SoundSourceHostile
	case MobTypeShulker:
		return SoundShulkerDeath, SoundSourceHostile
	case MobTypeCreaking:
		return SoundCreakingDeath, SoundSourceHostile
	case MobTypeRabbit:
		return SoundRabbitDeath, SoundSourceNeutral
	case MobTypePillager:
		return SoundPillagerDeath, SoundSourceHostile
	case MobTypeVindicator:
		return SoundVindicatorDeath, SoundSourceHostile
	case MobTypeEvoker:
		return SoundEvokerDeath, SoundSourceHostile
	case MobTypeIllusioner:
		return SoundIllusionerDeath, SoundSourceHostile
	case MobTypeVex:
		return SoundVexDeath, SoundSourceHostile
	case MobTypeWitch:
		return SoundWitchDeath, SoundSourceHostile
	case MobTypeRavager:
		return SoundRavagerDeath, SoundSourceHostile
	case MobTypeHusk:
		return SoundHuskDeath, SoundSourceHostile
	case MobTypeDrowned:
		return SoundDrownedDeath, SoundSourceHostile
	case MobTypeStray:
		return SoundStrayDeath, SoundSourceHostile
	case MobTypeWitherSkeleton:
		return SoundWitherSkeletonDeath, SoundSourceHostile
	case MobTypeSilverfish:
		return SoundSilverfishDeath, SoundSourceHostile
	case MobTypeEnderman:
		return SoundEndermanDeath, SoundSourceHostile
	case MobTypeEndermite:
		return SoundEndermiteDeath, SoundSourceHostile
	case MobTypeBlaze:
		return SoundBlazeDeath, SoundSourceHostile
	case MobTypeGhast:
		return SoundGhastDeath, SoundSourceHostile
	case MobTypeMagmaCube:
		return SoundMagmaCubeDeath, SoundSourceHostile
	case MobTypeSlime:
		return SoundSlimeDeath, SoundSourceHostile
	case MobTypeHorse:
		return SoundHorseDeath, SoundSourceNeutral
	case MobTypeDonkey:
		return SoundDonkeyDeath, SoundSourceNeutral
	case MobTypeMule:
		return SoundMuleDeath, SoundSourceNeutral
	case MobTypeSkeletonHorse:
		return SoundSkeletonHorseDeath, SoundSourceNeutral
	case MobTypeZombieHorse:
		return SoundZombieHorseDeath, SoundSourceNeutral
	case MobTypeLlama, MobTypeTraderLlama:
		return SoundLlamaDeath, SoundSourceNeutral
	case MobTypeIronGolem:
		return "minecraft:entity.iron_golem.death", SoundSourceNeutral
	case MobTypePhantom:
		return "minecraft:entity.phantom.death", SoundSourceHostile
	case MobTypeWarden:
		return SoundWardenDeath, SoundSourceHostile
	case MobTypeWither:
		return "minecraft:entity.wither.death", SoundSourceHostile
	case MobTypeEnderDragon:
		return "minecraft:entity.ender_dragon.death", SoundSourceHostile
	case MobTypeSpider, MobTypeCaveSpider:
		return "minecraft:entity.spider.death", SoundSourceHostile
	case MobTypeBat:
		return SoundBatDeath, SoundSourceNeutral
	case MobTypeSnowGolem:
		return SoundSnowGolemDeath, SoundSourceNeutral
	case MobTypeCopperGolem:
		return SoundCopperGolemDeath, SoundSourceNeutral
	case MobTypeNautilus:
		return SoundNautilusDeath, SoundSourceNeutral
	case MobTypeZombieNautilus:
		return SoundZombieNautilusDeath, SoundSourceNeutral
	default:
		return "minecraft:entity.generic.death", SoundSourceNeutral
	}
}

// MobHealth returns the current health of the mob with entityID, or 0 if the
// entity does not exist or is an item entity.
func (s *Server) MobHealth(entityID int32) float32 {
	if s == nil || s.entities == nil {
		return 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.IsItem() {
		return 0
	}
	if IsDecorationEntity(ent.TypeName) {
		return 1000.0
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	mem := tr.mobStates[entityID]
	if mem == nil || !mem.healthInit {
		return MobMaxHealth(ent.TypeName)
	}
	return mem.health
}

// SetMobHealth sets the current health of the mob with entityID.
func (s *Server) SetMobHealth(entityID int32, health float32) {
	if s == nil || s.entities == nil {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.IsItem() {
		return
	}
	if health < 0 {
		health = 0
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	if tr.mobStates == nil {
		tr.mobStates = make(map[int32]*mobMemory)
	}
	mem := tr.mobStates[entityID]
	if mem == nil {
		mem = &mobMemory{seenTick: tr.aiTickID}
		tr.mobStates[entityID] = mem
	}
	mem.healthInit = true
	mem.health = health
	tr.mu.Unlock()
}
