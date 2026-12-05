package server

import (
	"errors"
	"sync/atomic"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// Mob entity type identifiers and vanilla 26.1.2 BuiltInRegistries.ENTITY_TYPE IDs.
const (
	MobTypeSkeleton         = "minecraft:skeleton"
	MobTypeCreeper          = "minecraft:creeper"
	MobTypeSpider           = "minecraft:spider"
	MobTypeCow              = "minecraft:cow"
	MobTypeSheep            = "minecraft:sheep"
	MobTypeChicken          = "minecraft:chicken"
	MobTypeArrow            = "minecraft:arrow"
	EntityTypeFishingBobber = "minecraft:fishing_bobber"

	// Vanilla 26.1.2 BuiltInRegistries.ENTITY_TYPE numeric network IDs (protocol 775).
	EntityTypeArrowID         int = 6
	EntityTypeChickenID       int = 26
	EntityTypeCowID           int = 30
	EntityTypeCreeperID       int = 32
	EntityTypePigID           int = 100
	EntityTypeSheepID         int = 111
	EntityTypeSkeletonID      int = 115
	EntityTypeSpiderID        int = 124
	EntityTypeZombieID        int = 150
	EntityTypeFishingBobberID int = 156

	// Default Mob Max Health values (vanilla 26.1.2).
	DefaultSkeletonMaxHealth float32 = 20.0
	DefaultCreeperMaxHealth  float32 = 20.0
	DefaultSpiderMaxHealth   float32 = 16.0
	DefaultCowMaxHealth      float32 = 10.0
	DefaultSheepMaxHealth    float32 = 8.0
	DefaultChickenMaxHealth  float32 = 4.0

	// Hostile Skeleton parameters (ranged bow combat + movement).
	SkeletonChaseSpeed         = 0.14
	SkeletonWanderSpeed        = 0.08
	SkeletonAggroRange         = 32.0
	SkeletonBowRange           = 15.0
	SkeletonIdealStopDist      = 8.0
	SkeletonShootCooldownTicks = 40
	SkeletonArrowBaseDamage    = float32(3.0)

	// Hostile Creeper parameters (swell / fuse / explosion).
	CreeperChaseSpeed             = 0.13
	CreeperWanderSpeed            = 0.08
	CreeperAggroRange             = 32.0
	CreeperIgniteRange            = 3.0
	CreeperCancelRange            = 7.0
	CreeperFuseDurationTicks      = 30 // 1.5s at 20 TPS
	CreeperExplosionRadius        = 3.0
	ChargedCreeperExplosionRadius = 6.0
	GhastFireballExplosionRadius  = 1.0
	CreeperMaxBaseDamage          = float32(43.0)

	// Hostile/Neutral Spider parameters (light-dependent aggro + leap + bite).
	SpiderChaseSpeed          = 0.18
	SpiderWanderSpeed         = 0.10
	SpiderAggroRange          = 16.0
	SpiderHostileMaxLight     = byte(11)
	SpiderAttackReach         = 1.9
	SpiderAttackVerticalReach = 1.6
	SpiderAttackStopDist      = 1.0
	SpiderAttackDamage        = float32(2.0)
	SpiderAttackCooldownTicks = 20
	SpiderLeapMinDist         = 2.0
	SpiderLeapMaxDist         = 4.0
	SpiderLeapSpeed           = 0.38
	SpiderLeapCooldownTicks   = 25

	// Passive Animal parameters (Cow, Sheep, Chicken, Pig).
	CowWanderSpeed              = 0.08
	SheepWanderSpeed            = 0.08
	ChickenWanderSpeed          = 0.09
	AnimalPanicSpeedMult        = 1.5
	AnimalPanicDurationTicks    = 80
	AnimalPanicMaxDurationTicks = 100
	AnimalTemptRange            = 10.0
	AnimalTemptStopDist         = 1.75
	FollowParentRange           = 8.0
	FollowParentStopDist        = 2.5
	AnimalBreedRange            = 8.0
	AnimalLoveDurationTicks     = 600  // 30s in love
	AnimalBreedCooldownTicks    = 6000 // 5m breeding cooldown
	ChickenEggMinTicks          = 6000 // 5m..10m egg timer
	ChickenEggMaxTicks          = 12000
	ChickenMaxFallVelocity      = int16(-400) // slow flapping fall
	SheepWoolRegrowTicks        = 1200

	// Mob physics, drowning, and environmental hazard constants (vanilla 26.1.2).
	MobGravityPerTick          = 0.08
	MobVerticalDrag            = 0.98
	MobAirHorizontalDrag       = 0.91
	MobWaterDrag               = 0.80
	MobWaterBuoyancyPerTick    = 0.04
	MobSlowFallTerminalVY      = -0.05
	MobAirSupplyMax            = 300
	MobDrownIntervalTicks      = 20
	MobDrownDamage             = float32(2.0)
	MobLavaDamage              = float32(4.0)
	MobLavaFireTicks           = 300 // 15 seconds at 20 TPS
	MobFireContactTicks        = 160 // 8 seconds at 20 TPS
	MobHazardHurtCooldownTicks = 10
	MobVoidDamageIntervalTicks = 10
	MobVoidDamage              = float32(4.0)

	// SynchedEntityData constants for Creeper and Sheep in Minecraft 26.1.2 (protocol 775).
	EntityDataCreeperSwellDirID byte  = 17 // Creeper.DATA_SWELL_DIR (INT serializer = 1)
	EntityDataCreeperPoweredID  byte  = 18 // Creeper.DATA_IS_POWERED (BOOLEAN serializer = 8)
	EntityDataCreeperIgnitedID  byte  = 19 // Creeper.DATA_IS_IGNITED (BOOLEAN serializer = 8)
	EntityDataSheepWoolID       byte  = 18 // Sheep.DATA_WOOL_ID (BYTE serializer = 0: color | 0x10 sheared)
	EntityDataSerializerByte    int32 = 0
	EntityDataSerializerInt     int32 = 1
	EntityDataSerializerBool    int32 = 8

	// ClientboundEntityEventPacket (0x22) event ID for breeding hearts.
	EntityEventLoveHearts byte = 18
)

var (
	hostileMobTypes = [4]string{
		MobTypeZombie,
		MobTypeSkeleton,
		MobTypeCreeper,
		MobTypeSpider,
	}
	passiveAnimalTypes = [4]string{
		MobTypePig,
		MobTypeCow,
		MobTypeSheep,
		MobTypeChicken,
	}
	fallbackEntityTypeIDs = map[string]int{
		MobTypeArrow:               EntityTypeArrowID,
		MobTypeCat:                 EntityTypeCatID,
		MobTypeChicken:             EntityTypeChickenID,
		MobTypeCow:                 EntityTypeCowID,
		MobTypeCreeper:             EntityTypeCreeperID,
		MobTypeDonkey:              EntityTypeDonkeyID,
		MobTypeHorse:               EntityTypeHorseID,
		MobTypeIronGolem:           EntityTypeIronGolemID,
		MobTypeLlama:               EntityTypeLlamaID,
		MobTypeMule:                EntityTypeMuleID,
		MobTypeParrot:              EntityTypeParrotID,
		MobTypePhantom:             EntityTypePhantomID,
		MobTypePig:                 EntityTypePigID,
		MobTypeSheep:               EntityTypeSheepID,
		MobTypeSkeleton:            EntityTypeSkeletonID,
		MobTypeSnowGolem:           EntityTypeSnowGolemID,
		MobTypeSpider:              EntityTypeSpiderID,
		MobTypeTraderLlama:         EntityTypeTraderLlamaID,
		MobTypeVillager:            int(EntityTypeVillagerID),
		MobTypeWolf:                EntityTypeWolfID,
		MobTypeZombie:              EntityTypeZombieID,
		MobTypeZombieVillager:      EntityTypeZombieVillagerID,
		EntityTypeFishingBobber:    EntityTypeFishingBobberID,
		EntityTypeArmorStand:       EntityTypeArmorStandID,
		EntityTypeGlowItemFrame:    EntityTypeGlowItemFrameID,
		EntityTypeItemFrame:        EntityTypeItemFrameID,
		EntityTypePainting:         EntityTypePaintingID,
		EntityTypeAreaEffectCloud:  EntityTypeAreaEffectCloudID,
		EntityTypeDragonFireball:   EntityTypeDragonFireballID,
		MobTypeEnderDragon:         EntityTypeEnderDragonID,
		EntityTypeEndCrystal:       EntityTypeEndCrystalID,
		MobTypeEvoker:              EntityTypeEvokerID,
		MobTypePillager:            EntityTypePillagerID,
		MobTypeRavager:             EntityTypeRavagerID,
		MobTypeVindicator:          EntityTypeVindicatorID,
		MobTypeWarden:              EntityTypeWardenID,
		MobTypeWitch:               EntityTypeWitchID,
		MobTypeWither:              EntityTypeWitherID,
		MobTypeWitherSkeleton:      EntityTypeWitherSkeletonID,
		EntityTypeWitherSkull:      EntityTypeWitherSkullID,
		EntityTypeFireworkRocket:   EntityTypeFireworkRocketID,
		MobTypeArmadillo:           EntityTypeArmadilloID,
		MobTypeBogged:              EntityTypeBoggedID,
		MobTypeBreeze:              EntityTypeBreezeID,
		BreezeWindChargeEntityType: EntityTypeBreezeWindChargeID,
		MobTypeCamel:               EntityTypeCamelID,
		MobTypeSniffer:             EntityTypeSnifferID,
		WindChargeEntityType:       EntityTypeWindChargeID,
		MobTypeAllay:               EntityTypeAllayID,
		MobTypeAxolotl:             EntityTypeAxolotlID,
		MobTypeFrog:                EntityTypeFrogID,
		MobTypeGoat:                EntityTypeGoatID,
		MobTypeMagmaCube:           EntityTypeMagmaCubeID,
		MobTypeSlime:               EntityTypeSlimeID,
		MobTypeTadpole:             EntityTypeTadpoleID,
		MobTypeSkeletonHorse:       EntityTypeSkeletonHorseID,
		MobTypeZombieHorse:         EntityTypeZombieHorseID,
		MobTypeWanderingTrader:     EntityTypeWanderingTraderID,
		EntityTypeLlamaSpit:        EntityTypeLlamaSpitID,
		MobTypeBee:                 EntityTypeBeeID,
		MobTypeCopperGolem:         EntityTypeCopperGolemID,
		MobTypeFox:                 EntityTypeFoxID,
		MobTypePanda:               EntityTypePandaID,
		MobTypeOcelot:              EntityTypeOcelotID,
		MobTypePiglin:              EntityTypePiglinID,
		MobTypePiglinBrute:         EntityTypePiglinBruteID,
		MobTypeZombifiedPiglin:     EntityTypeZombifiedPiglinID,
		MobTypeHoglin:              EntityTypeHoglinID,
		MobTypeZoglin:              EntityTypeZoglinID,
		MobTypeStrider:             EntityTypeStriderID,
		MobTypeDolphin:             EntityTypeDolphinID,
		MobTypeTurtle:              EntityTypeTurtleID,
		MobTypeSquid:               EntityTypeSquidID,
		MobTypeGlowSquid:           EntityTypeGlowSquidID,
		MobTypeCod:                 EntityTypeCodID,
		MobTypeSalmon:              EntityTypeSalmonID,
		MobTypeTropicalFish:        EntityTypeTropicalFishID,
		MobTypePufferfish:          EntityTypePufferfishID,
		MobTypeGuardian:            EntityTypeGuardianID,
		MobTypeElderGuardian:       EntityTypeElderGuardianID,
		MobTypeShulker:             EntityTypeShulkerID,
		EntityTypeShulkerBullet:    EntityTypeShulkerBulletID,
		MobTypeCreaking:            EntityTypeCreakingID,
		MobTypeRabbit:              EntityTypeRabbitID,
		MobTypeVex:                 EntityTypeVexID,
		EntityTypeEvokerFangs:      EntityTypeEvokerFangsID,
		MobTypeIllusioner:          EntityTypeIllusionerID,
		MobTypeHusk:                EntityTypeHuskID,
		MobTypeDrowned:             EntityTypeDrownedID,
		MobTypeStray:               EntityTypeStrayID,
		MobTypeSilverfish:          EntityTypeSilverfishID,
		MobTypeEnderman:            EntityTypeEndermanID,
		MobTypeEndermite:           EntityTypeEndermiteID,
		MobTypeBlaze:               EntityTypeBlazeID,
		MobTypeGhast:               EntityTypeGhastID,
		EntityTypeFireball:         EntityTypeFireballID,
		EntityTypeSmallFireball:    EntityTypeSmallFireballID,
		MobTypeMooshroom:           EntityTypeMooshroomID,
		MobTypeCaveSpider:          EntityTypeCaveSpiderID,
		MobTypeBat:                 EntityTypeBatID,
		MobTypeNautilus:            EntityTypeNautilusID,
		MobTypeZombieNautilus:      EntityTypeZombieNautilusID,
		MobTypeHappyGhast:          EntityTypeHappyGhastID,
		MobTypeParched:             EntityTypeParchedID,
		MobTypeCamelHusk:           EntityTypeCamelHuskID,
		MobTypePolarBear:           EntityTypePolarBearID,
		MobTypeGiant:               EntityTypeGiantID,
		EntityTypeMannequin:        EntityTypeMannequinID,
	}
	creeperGriefingDisabled atomic.Bool
)

// AllHostileMobTypes returns a copy of the 4 hostile mob type identifiers
// (zombie, skeleton, creeper, spider).
func AllHostileMobTypes() []string {
	out := make([]string, len(hostileMobTypes))
	copy(out, hostileMobTypes[:])
	return out
}

// AllPassiveAnimalTypes returns a copy of the 4 passive farm animal type
// identifiers (pig, cow, sheep, chicken).
func AllPassiveAnimalTypes() []string {
	out := make([]string, len(passiveAnimalTypes))
	copy(out, passiveAnimalTypes[:])
	return out
}

// IsPassiveAnimal reports whether typeName is a breedable passive farm/wild animal
// (pig, cow, mooshroom, sheep, chicken, bee, fox, panda, ocelot, rabbit, or strider).
func IsPassiveAnimal(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken, MobTypeBee, MobTypeFox, MobTypePanda, MobTypeOcelot, MobTypeStrider, MobTypeRabbit:
		return true
	default:
		return false
	}
}

// ResolveEntityTypeID returns the protocol 775 BuiltInRegistries.ENTITY_TYPE
// numeric ID for typeName, consulting registry.EntityTypeIndex first and
// falling back to the verified 26.1.2 built-in table.
func ResolveEntityTypeID(typeName string) int {
	norm := canonicalResourceName(typeName)
	if idx := registry.EntityTypeIndex(norm); idx >= 0 {
		return idx
	}
	if idx, ok := fallbackEntityTypeIDs[norm]; ok {
		return idx
	}
	if id, ok := EntityTypeRegistryID(norm); ok {
		return int(id)
	}
	return -1
}

// ResolveMobMaxHealth returns the vanilla 26.1.2 maximum health for a mob type.
func ResolveMobMaxHealth(typeName string) float32 {
	switch canonicalResourceName(typeName) {
	case MobTypeZombie:
		return DefaultZombieMaxHealth
	case MobTypeZombieVillager:
		return DefaultZombieVillagerMaxHealth
	case MobTypeSkeleton:
		return DefaultSkeletonMaxHealth
	case MobTypeBogged:
		return DefaultBoggedMaxHealth
	case MobTypeCreeper:
		return DefaultCreeperMaxHealth
	case MobTypeSpider:
		return DefaultSpiderMaxHealth
	case MobTypeCaveSpider:
		return DefaultCaveSpiderMaxHealth
	case MobTypeBreeze:
		return DefaultBreezeMaxHealth
	case MobTypePig:
		return DefaultPigMaxHealth
	case MobTypeCow:
		return DefaultCowMaxHealth
	case MobTypeMooshroom:
		return DefaultMooshroomMaxHealth
	case MobTypeSheep:
		return DefaultSheepMaxHealth
	case MobTypeChicken:
		return DefaultChickenMaxHealth
	case MobTypeSniffer:
		return DefaultSnifferMaxHealth
	case MobTypeArmadillo:
		return DefaultArmadilloMaxHealth
	case MobTypeCamel, MobTypeCamelHusk:
		return DefaultCamelMaxHealth
	case MobTypeAllay:
		return DefaultAllayMaxHealth
	case MobTypeFrog:
		return DefaultFrogMaxHealth
	case MobTypeTadpole:
		return DefaultTadpoleMaxHealth
	case MobTypeAxolotl:
		return DefaultAxolotlMaxHealth
	case MobTypeGoat:
		return DefaultGoatMaxHealth
	case MobTypeVillager:
		return DefaultVillagerMaxHealth
	case MobTypeWolf:
		return DefaultWolfWildMaxHealth
	case MobTypeCat:
		return DefaultCatMaxHealth
	case MobTypeParrot:
		return DefaultParrotMaxHealth
	case MobTypeHorse:
		return DefaultHorseMaxHealth
	case MobTypeDonkey:
		return DefaultDonkeyMaxHealth
	case MobTypeMule:
		return DefaultMuleMaxHealth
	case MobTypeSkeletonHorse:
		return DefaultSkeletonHorseMaxHealth
	case MobTypeZombieHorse:
		return DefaultZombieHorseMaxHealth
	case MobTypeLlama, MobTypeTraderLlama:
		return DefaultLlamaMaxHealth
	case MobTypeWanderingTrader:
		return DefaultWanderingTraderMaxHealth
	case MobTypeIronGolem:
		return DefaultIronGolemMaxHealth
	case MobTypeSnowGolem:
		return DefaultSnowGolemMaxHealth
	case MobTypeCopperGolem:
		return DefaultCopperGolemMaxHealth
	case MobTypePhantom:
		return DefaultPhantomMaxHealth
	case MobTypePillager:
		return DefaultPillagerMaxHealth
	case MobTypeVindicator:
		return DefaultVindicatorMaxHealth
	case MobTypeEvoker:
		return DefaultEvokerMaxHealth
	case MobTypeRavager:
		return DefaultRavagerMaxHealth
	case MobTypeWarden:
		return DefaultWardenMaxHealth
	case MobTypeWitch:
		return DefaultWitchMaxHealth
	case MobTypeWither:
		return DefaultWitherMaxHealth
	case MobTypeWitherSkeleton:
		return DefaultWitherSkeletonMaxHealth
	case MobTypeEnderDragon:
		return DefaultEnderDragonMaxHealth
	case MobTypeBee:
		return DefaultBeeMaxHealth
	case MobTypeFox:
		return DefaultFoxMaxHealth
	case MobTypePanda:
		return DefaultPandaMaxHealth
	case MobTypeOcelot:
		return DefaultOcelotMaxHealth
	case MobTypePiglin:
		return DefaultPiglinMaxHealth
	case MobTypePiglinBrute:
		return DefaultPiglinBruteMaxHealth
	case MobTypeZombifiedPiglin:
		return DefaultZombifiedPiglinMaxHealth
	case MobTypeHoglin:
		return DefaultHoglinMaxHealth
	case MobTypeZoglin:
		return DefaultZoglinMaxHealth
	case MobTypeStrider:
		return DefaultStriderMaxHealth
	case MobTypeDolphin:
		return DefaultDolphinMaxHealth
	case MobTypeTurtle:
		return DefaultTurtleMaxHealth
	case MobTypeSquid:
		return DefaultSquidMaxHealth
	case MobTypeGlowSquid:
		return DefaultGlowSquidMaxHealth
	case MobTypeCod:
		return DefaultCodMaxHealth
	case MobTypeSalmon:
		return DefaultSalmonMaxHealth
	case MobTypeTropicalFish:
		return DefaultTropicalFishMaxHealth
	case MobTypePufferfish:
		return DefaultPufferfishMaxHealth
	case MobTypeGuardian:
		return DefaultGuardianMaxHealth
	case MobTypeElderGuardian:
		return DefaultElderGuardianMaxHealth
	case MobTypeShulker:
		return DefaultShulkerMaxHealth
	case MobTypeCreaking:
		return DefaultCreakingMaxHealth
	case MobTypeRabbit:
		return DefaultRabbitMaxHealth
	case MobTypeVex:
		return DefaultVexMaxHealth
	case MobTypeIllusioner:
		return DefaultIllusionerMaxHealth
	case MobTypeHusk:
		return DefaultHuskMaxHealth
	case MobTypeDrowned:
		return DefaultDrownedMaxHealth
	case MobTypeStray:
		return DefaultStrayMaxHealth
	case MobTypeSilverfish:
		return DefaultSilverfishMaxHealth
	case MobTypeEnderman:
		return DefaultEndermanMaxHealth
	case MobTypeEndermite:
		return DefaultEndermiteMaxHealth
	case MobTypeBlaze:
		return DefaultBlazeMaxHealth
	case MobTypeGhast:
		return DefaultGhastMaxHealth
	case MobTypeMagmaCube, MobTypeSlime:
		return float32(MagmaCubeSizeLarge * MagmaCubeSizeLarge)
	case MobTypeBat:
		return DefaultBatMaxHealth
	case MobTypeNautilus:
		return DefaultNautilusMaxHealth
	case MobTypeZombieNautilus:
		return DefaultZombieNautilusMaxHealth
	case MobTypeHappyGhast:
		return DefaultHappyGhastMaxHealth
	case MobTypeParched:
		return DefaultParchedMaxHealth
	case MobTypePolarBear:
		return DefaultPolarBearMaxHealth
	case MobTypeGiant:
		return DefaultGiantMaxHealth
	case EntityTypeMannequin:
		return DefaultMannequinMaxHealth
	default:
		return DefaultMobMaxHealth
	}
}

func animalWanderSpeed(typeName string) float64 {
	switch canonicalResourceName(typeName) {
	case MobTypeCow, MobTypeMooshroom:
		return CowWanderSpeed
	case MobTypeSheep:
		return SheepWanderSpeed
	case MobTypeChicken:
		return ChickenWanderSpeed
	case MobTypeSniffer:
		return SnifferWanderSpeed
	case MobTypeArmadillo:
		return ArmadilloWanderSpeed
	case MobTypeCamel, MobTypeCamelHusk:
		return CamelWalkSpeed
	case MobTypeAllay:
		return AllayFlySpeed
	case MobTypeFrog:
		return FrogWanderSpeed
	case MobTypeTadpole:
		return TadpoleSwimSpeed
	case MobTypeAxolotl:
		return AxolotlSwimSpeed
	case MobTypeGoat:
		return GoatWanderSpeed
	case MobTypeBee:
		return BeeFlySpeed
	case MobTypeFox:
		return FoxWanderSpeed
	case MobTypePanda:
		return PandaWanderSpeed
	case MobTypeOcelot:
		return OcelotWanderSpeed
	case MobTypePiglin:
		return PiglinWanderSpeed
	case MobTypePiglinBrute:
		return PiglinBruteSpeed
	case MobTypeHoglin:
		return HoglinWanderSpeed
	case MobTypeZoglin:
		return ZoglinChaseSpeed
	case MobTypeStrider:
		return StriderLandSpeed
	case MobTypeDolphin:
		return DolphinSwimSpeed
	case MobTypeTurtle:
		return TurtleLandSpeed
	case MobTypeSquid, MobTypeGlowSquid:
		return SquidJetSpeed
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		return FishSwimSpeed
	case MobTypeGuardian:
		return GuardianSwimSpeed
	case MobTypeElderGuardian:
		return ElderGuardianSwimSpeed
	case MobTypeVex:
		return VexFlySpeed
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner, MobTypeWitch, MobTypeRavager:
		return RaiderWanderSpeed
	case MobTypeHusk, MobTypeDrowned:
		return ZombieWanderSpeed
	case MobTypeStray:
		return SkeletonWanderSpeed
	case MobTypeSilverfish:
		return SilverfishWanderSpeed
	case MobTypeEnderman:
		return EndermanWanderSpeed
	case MobTypeEndermite:
		return EndermiteWanderSpeed
	case MobTypeSpider, MobTypeCaveSpider:
		return SpiderWanderSpeed
	case MobTypeVillager, MobTypeWanderingTrader:
		return VillagerWanderSpeed
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse, MobTypeLlama, MobTypeTraderLlama:
		return DonkeyDefaultSpeed
	default:
		return PigWanderSpeed
	}
}

// SpawnMob spawns a mob entity of typeName at (x, y, z) in the Overworld,
// initializes its AI and health state, and broadcasts PlayAddEntity to nearby viewers.
func (s *Server) SpawnMob(x, y, z float64, typeName string) (int32, error) {
	return s.SpawnMobInDimension(world.DimensionOverworld, x, y, z, typeName)
}

// SpawnMobInDimension spawns a mob entity of typeName at (x, y, z) in dimension,
// initializes its AI and health state, and broadcasts PlayAddEntity to nearby viewers.
func (s *Server) SpawnMobInDimension(dimension string, x, y, z float64, typeName string) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	s.EnsureWardenSummonHook()
	s.EnsureCopperGolemStatueReviveHook()
	normDim := world.NormalizeDimension(dimension)
	norm := canonicalResourceName(typeName)
	if norm == MobTypeVillager {
		return s.SpawnVillager(x, y, z, VillagerProfessionFarmer, MinVillagerLevel)
	}
	if norm == MobTypeWanderingTrader {
		traderID, _, err := s.SpawnWanderingTrader(normDim, x, y, z, false, nil)
		return traderID, err
	}
	if norm == MobTypeWither {
		return s.SpawnWither(normDim, x, y, z, true)
	}
	if norm == MobTypeEnderDragon {
		return s.SpawnEnderDragon(x, y, z)
	}
	if norm == MobTypeWarden {
		return s.SpawnWarden(normDim, x, y, z, false)
	}
	if norm == MobTypeIronGolem {
		return s.SpawnIronGolem(normDim, x, y, z, false)
	}
	if norm == MobTypeCopperGolem {
		return s.SpawnCopperGolem(normDim, x, y, z, "north")
	}
	if norm == MobTypePhantom {
		return s.SpawnPhantom(normDim, x, y, z, nil)
	}
	if norm == MobTypeSniffer {
		return s.SpawnSniffer(normDim, x, y, z, false)
	}
	if norm == MobTypeArmadillo {
		return s.SpawnArmadillo(normDim, x, y, z, false)
	}
	if norm == MobTypeCamel {
		return s.SpawnCamel(normDim, x, y, z, false)
	}
	if norm == MobTypeCamelHusk {
		return s.SpawnCamelHusk(normDim, x, y, z)
	}
	if norm == MobTypeBreeze {
		return s.SpawnBreeze(normDim, x, y, z)
	}
	if norm == MobTypeBogged {
		return s.SpawnBogged(normDim, x, y, z)
	}
	if norm == MobTypeAllay {
		return s.SpawnAllay(normDim, x, y, z)
	}
	if norm == MobTypeFrog {
		return s.SpawnFrog(normDim, x, y, z, -1)
	}
	if norm == MobTypeTadpole {
		return s.SpawnTadpole(normDim, x, y, z)
	}
	if norm == MobTypeAxolotl {
		return s.SpawnAxolotl(normDim, x, y, z, -1, false)
	}
	if norm == MobTypeGoat {
		return s.SpawnGoat(normDim, x, y, z, false, false)
	}
	if norm == MobTypeBee {
		return s.SpawnBee(normDim, x, y, z, false)
	}
	if norm == MobTypeFox {
		return s.SpawnFox(normDim, x, y, z, false)
	}
	if norm == MobTypePanda {
		return s.SpawnPanda(normDim, x, y, z, false, PandaGeneNormal, PandaGeneNormal, nil)
	}
	if norm == MobTypeOcelot {
		return s.SpawnOcelot(normDim, x, y, z, false)
	}
	if norm == MobTypePiglin {
		return s.SpawnPiglin(normDim, x, y, z, false)
	}
	if norm == MobTypePiglinBrute {
		return s.SpawnPiglinBrute(normDim, x, y, z)
	}
	if norm == MobTypeZombifiedPiglin {
		return s.SpawnZombifiedPiglin(normDim, x, y, z, false)
	}
	if norm == MobTypeHoglin {
		return s.SpawnHoglin(normDim, x, y, z, false)
	}
	if norm == MobTypeZoglin {
		return s.SpawnZoglin(normDim, x, y, z, false)
	}
	if norm == MobTypeStrider {
		return s.SpawnStrider(normDim, x, y, z, false)
	}
	if norm == MobTypeDolphin {
		return s.SpawnDolphin(normDim, x, y, z)
	}
	if norm == MobTypeTurtle {
		return s.SpawnTurtle(normDim, x, y, z, false)
	}
	if norm == MobTypeSquid {
		return s.SpawnSquid(normDim, x, y, z)
	}
	if norm == MobTypeGlowSquid {
		return s.SpawnGlowSquid(normDim, x, y, z)
	}
	if IsFishMobType(norm) {
		return s.SpawnFish(normDim, x, y, z, norm, false, nil)
	}
	if norm == MobTypeGuardian {
		return s.SpawnGuardian(normDim, x, y, z)
	}
	if norm == MobTypeElderGuardian {
		return s.SpawnElderGuardian(normDim, x, y, z)
	}
	if norm == MobTypeShulker {
		return s.SpawnShulker(normDim, x, y, z)
	}
	if norm == MobTypeCreaking {
		return s.SpawnCreaking(normDim, x, y, z)
	}
	if norm == MobTypeRabbit {
		return s.SpawnRabbit(normDim, x, y, z, false, -1, nil)
	}
	if norm == MobTypeVex {
		return s.SpawnVex(normDim, x, y, z, 0)
	}
	if norm == MobTypeIllusioner {
		return s.SpawnIllusioner(normDim, x, y, z)
	}
	if norm == MobTypeHusk {
		return s.SpawnHusk(normDim, x, y, z, false)
	}
	if norm == MobTypeDrowned {
		return s.SpawnDrowned(normDim, x, y, z, false, false)
	}
	if norm == MobTypeStray {
		return s.SpawnStray(normDim, x, y, z)
	}
	if norm == MobTypeSilverfish {
		return s.SpawnSilverfish(normDim, x, y, z)
	}
	if norm == MobTypeEnderman {
		return s.SpawnEnderman(normDim, x, y, z)
	}
	if norm == MobTypeEndermite {
		return s.SpawnEndermite(normDim, x, y, z, false)
	}
	if norm == MobTypeBlaze {
		return s.SpawnBlaze(normDim, x, y, z)
	}
	if norm == MobTypeGhast {
		return s.SpawnGhast(normDim, x, y, z)
	}
	if norm == MobTypeMagmaCube {
		return s.SpawnMagmaCube(normDim, x, y, z, MagmaCubeSizeSmall)
	}
	if norm == MobTypeSlime {
		return s.SpawnSlime(normDim, x, y, z, MagmaCubeSizeSmall)
	}
	if norm == MobTypeMooshroom {
		return s.SpawnMooshroom(normDim, x, y, z, MooshroomVariantRed, false)
	}
	if norm == MobTypeCaveSpider {
		return s.SpawnCaveSpider(normDim, x, y, z)
	}
	if norm == MobTypeBat {
		return s.SpawnBat(normDim, x, y, z, true)
	}
	if norm == MobTypeNautilus {
		return s.SpawnNautilus(normDim, x, y, z, false)
	}
	if norm == MobTypeZombieNautilus {
		return s.SpawnZombieNautilus(normDim, x, y, z, ZombieNautilusVariantTemperate)
	}
	if norm == MobTypeHappyGhast {
		return s.SpawnHappyGhast(normDim, x, y, z, false)
	}
	if norm == MobTypeParched {
		return s.SpawnParched(normDim, x, y, z)
	}
	if norm == MobTypeCamelHusk {
		return s.SpawnCamelHusk(normDim, x, y, z)
	}
	typeID := ResolveEntityTypeID(norm)
	if typeID < 0 {
		return 0, errors.New("server: unknown mob entity type " + norm)
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  norm,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	if IsRaiderMobType(norm) || IsIllagerMob(norm) {
		s.ensureIllagerOrRaiderState(id, norm, false)
	}
	if IsZombieFamilyMob(norm) || IsSkeletonFamilyMob(norm) {
		s.ensureUndeadState(id, norm, nil)
	}
	if IsTameableMob(norm) {
		_ = s.ensureTamedMobState(id, norm)
		switch norm {
		case MobTypeWolf:
			_ = s.ensureWolfDetailState(id)
		case MobTypeCat:
			_ = s.ensureCatDetailState(id, nil)
		case MobTypeParrot:
			_ = s.ensureParrotDetailState(id, nil)
		}
	}
	if IsEquineOrLlamaMob(norm) {
		s.initEquineOrLlamaOnSpawn(id, norm, nil)
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	if IsEquineOrLlamaMob(norm) {
		mem.health = s.EquineMaxHealth(id)
	} else {
		mem.health = ResolveMobMaxHealth(norm)
	}
	mem.lastHealth = mem.health
	if norm == MobTypeChicken && mem.eggTimer <= 0 {
		mem.eggTimer = ChickenEggMinTicks
	}
	tr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	return id, nil
}

// MobBoundingBox returns the vanilla 26.1.2 AABB (width, height) in blocks for
// typeName, scaled by 0.5 when isBaby is true.
func MobBoundingBox(typeName string, isBaby bool) (width, height float64) {
	switch canonicalNameFast(typeName) {
	case MobTypeChicken:
		width, height = 0.4, 0.7
	case MobTypeRabbit:
		width, height = 0.4, 0.5
	case MobTypePig:
		width, height = 0.9, 0.9
	case MobTypeCow, MobTypeMooshroom:
		width, height = 0.9, 1.4
	case MobTypeSheep:
		width, height = 0.9, 1.3
	case MobTypeWolf:
		width, height = 0.6, 0.85
	case MobTypeCat, MobTypeOcelot:
		width, height = 0.6, 0.7
	case MobTypeParrot, MobTypeBat, MobTypeAllay, MobTypeVex:
		width, height = 0.5, 0.9
	case MobTypeBee:
		width, height = 0.7, 0.6
	case MobTypeFox:
		width, height = 0.6, 0.7
	case MobTypePanda:
		width, height = 1.3, 1.25
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse:
		width, height = 1.3965, 1.6
	case MobTypeLlama, MobTypeTraderLlama:
		width, height = 0.9, 1.87
	case MobTypeCamel, MobTypeCamelHusk:
		width, height = 1.7, 2.375
	case MobTypeGoat:
		width, height = 0.9, 1.3
	case MobTypeFrog:
		width, height = 0.5, 0.5
	case MobTypeTadpole:
		width, height = 0.4, 0.3
	case MobTypeAxolotl:
		width, height = 0.75, 0.42
	case MobTypeTurtle:
		width, height = 1.2, 0.4
	case MobTypeSniffer:
		width, height = 1.9, 1.75
	case MobTypeArmadillo:
		width, height = 0.7, 0.65
	case MobTypeSpider:
		width, height = 1.4, 0.9
	case MobTypeCaveSpider:
		width, height = 0.7, 0.5
	case MobTypeCreeper:
		width, height = 0.6, 1.7
	case MobTypeEnderman:
		width, height = 0.6, 2.9
	case MobTypeIronGolem:
		width, height = 1.4, 2.7
	case MobTypeSnowGolem:
		width, height = 0.7, 1.9
	case MobTypeGhast, MobTypeHappyGhast:
		width, height = 4.0, 4.0
	case MobTypeRavager:
		width, height = 1.95, 2.2
	case MobTypeWarden:
		width, height = 0.9, 2.9
	case MobTypeHoglin, MobTypeZoglin:
		width, height = 1.3965, 1.4
	case MobTypeStrider:
		width, height = 0.9, 1.7
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		width, height = 0.5, 0.4
	case MobTypeSquid, MobTypeGlowSquid:
		width, height = 0.8, 0.8
	case MobTypeDolphin:
		width, height = 0.9, 0.6
	case MobTypeSilverfish, MobTypeEndermite:
		width, height = 0.4, 0.3
	default:
		width, height = 0.6, 1.95
	}
	if isBaby {
		width *= 0.5
		height *= 0.5
	}
	return width, height
}
