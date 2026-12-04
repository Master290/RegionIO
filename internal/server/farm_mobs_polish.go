package server

import (
	"sync"

	"regionio/internal/world"
)

// Vanilla 26.1.2 (protocol 775) constants for Wolf, Cat, Ocelot, Parrot, Goat,
// Mooshroom, Sheep, Cow, Chicken, and Pig behaviors.
const (
	// Mooshroom (MushroomCow) entity type and SynchedEntityData constants.
	MobTypeMooshroom                = "minecraft:mooshroom"
	EntityTypeMooshroomID     int   = 86
	DefaultMooshroomMaxHealth       = float32(10.0)
	EntityDataMooshroomTypeID byte  = 17 // MushroomCow.DATA_TYPE (INT: 0=red, 1=brown)
	MooshroomVariantRed       int32 = 0
	MooshroomVariantBrown     int32 = 1
	MooshroomMutateChance     int   = 1024 // 1/1024 mutation chance when breeding same-variant parents

	// Pig ItemBasedSteering (DATA_BOOST_TIME) constants.
	EntityDataPigBoostTimeID byte    = 17 // Pig.DATA_BOOST_TIME (INT serializer = 1)
	PigBoostMinTicks         int     = 140
	PigBoostRandomRangeTicks int     = 841 // 140 + nextInt(841) -> 140..980 ticks
	PigRiddenBaseSpeedFactor float64 = 0.225
	PigBoostMaxExtraFactor   float64 = 1.15
	CarrotOnAStickItemID             = "minecraft:carrot_on_a_stick"
	CarrotOnAStickMaxDamage  int32   = 25
	CarrotOnAStickBoostWear  int32   = 7

	// Wolf water shake, begging, tail angle, and llama avoidance constants (Wolf.java).
	EntityEventWolfCancelShake byte    = 56 // EntityEvent.CANCEL_SHAKE_WETNESS
	WolfShakeDurationTicks     int     = 40 // 0.0 -> 2.0 at +0.05/tick
	WolfShakeAnimStep          float32 = 0.05
	WolfShakeParticleThreshold float32 = 0.4
	WolfBegLookupRange         float64 = 8.0
	WolfAvoidLlamaDistance     float64 = 24.0
	WolfAngryTailAngle         float32 = 1.5393804  // 0.49 * pi
	WolfWildTailAngle          float32 = 0.62831855 // 0.20 * pi
	WolfTameBoneItemID                 = "minecraft:bone"
	SoundWolfShake                     = "minecraft:entity.wolf.shake"

	// Wolf sound variants in 26.1.2 (WolfSoundVariants.java).
	WolfSoundVariantClassic = "minecraft:classic"
	WolfSoundVariantPuglin  = "minecraft:puglin"
	WolfSoundVariantSad     = "minecraft:sad"
	WolfSoundVariantAngry   = "minecraft:angry"
	WolfSoundVariantGrumpy  = "minecraft:grumpy"
	WolfSoundVariantBig     = "minecraft:big"
	WolfSoundVariantCute    = "minecraft:cute"

	// Cat sound variants & bed/block goal constants in 26.1.2 (CatSoundVariants.java, CatRelaxOnOwnerGoal.java).
	CatSoundVariantClassic          = "minecraft:classic"
	CatSoundVariantRoyal            = "minecraft:royal"
	CatRelaxOnBedTicksThreshold int = 40
	CatMorningGiftSleepTimerMin int = 100
	CatSitOnBlockSearchRadius   int = 8

	// Ocelot movement speed modifiers and avoidance range (Ocelot.java).
	OcelotCrouchSpeedMod   float64 = 0.6
	OcelotWalkSpeedMod     float64 = 0.8
	OcelotSprintSpeedMod   float64 = 1.33
	OcelotAvoidPlayerRange float64 = 16.0

	// Parrot ShoulderRidingEntity constants (ShoulderRidingEntity.java, LandOnOwnersShoulderGoal.java).
	ParrotRideCooldownTicks       int     = 100
	ParrotDismountFallDistanceMin float64 = 0.5
	ParrotFlapFallMultiplier      float64 = 0.6

	// Goat ramming preparation and horn spawn constants (Goat.java, GoatAi.java).
	GoatRamPrepareTicks             int     = 40
	EntityEventGoatLowerHead        byte    = 58 // EntityEvent.GOAT_LOWER_HEAD
	EntityEventGoatStopLowerHead    byte    = 59 // EntityEvent.GOAT_STOP_LOWERING_HEAD
	GoatLowerHeadMaxTicks           int     = 20
	GoatAdultMissingHornSpawnChance float32 = 0.10

	// Vanilla 16 DyeColor ordinals (0..15).
	DyeColorWhite     byte = 0
	DyeColorOrange    byte = 1
	DyeColorMagenta   byte = 2
	DyeColorLightBlue byte = 3
	DyeColorYellow    byte = 4
	DyeColorLime      byte = 5
	DyeColorPink      byte = 6
	DyeColorGray      byte = 7
	DyeColorLightGray byte = 8
	DyeColorCyan      byte = 9
	DyeColorPurple    byte = 10
	DyeColorBlue      byte = 11
	DyeColorBrown     byte = 12
	DyeColorGreen     byte = 13
	DyeColorRed       byte = 14
	DyeColorBlack     byte = 15

	// Sheep EatBlockGoal constants (EatBlockGoal.java).
	EntityEventEatGrass         byte = 10
	SheepEatGrassAnimationTicks int  = 40
	SheepBabyEatGrassAgeBonus   int  = 1200 // 60 seconds (1200 ticks)
	SheepSpawnClimateTemperate       = "temperate"
	SheepSpawnClimateWarm            = "warm"
	SheepSpawnClimateCold            = "cold"
	SoundSheepDye                    = "minecraft:entity.sheep.dye"

	// Farm animal 26.1.2 temperature variants (CowVariants, ChickenVariants, PigVariants).
	FarmAnimalTempTemperate = "minecraft:temperate"
	FarmAnimalTempWarm      = "minecraft:warm"
	FarmAnimalTempCold      = "minecraft:cold"

	// Cow, Chicken, and Pig sound variants in 26.1.2.
	CowSoundVariantClassic     = "minecraft:classic"
	CowSoundVariantMoody       = "minecraft:moody"
	ChickenSoundVariantClassic = "minecraft:classic"
	ChickenSoundVariantPicky   = "minecraft:picky"
	PigSoundVariantClassic     = "minecraft:classic"
	PigSoundVariantMini        = "minecraft:mini"
	PigSoundVariantBig         = "minecraft:big"

	// Chicken 26.1.2 variant eggs (gameplay/chicken_lay.json) and jockey XP.
	EggItemID            = "minecraft:egg"
	BrownEggItemID       = "minecraft:brown_egg"
	BlueEggItemID        = "minecraft:blue_egg"
	ChickenJockeyXPValue = 10

	// Mooshroom sounds in 26.1.2.
	SoundMooshroomConvert          = "minecraft:entity.mooshroom.convert"
	SoundMooshroomEat              = "minecraft:entity.mooshroom.eat"
	SoundMooshroomMilk             = "minecraft:entity.mooshroom.milk"
	SoundMooshroomMilkSuspiciously = "minecraft:entity.mooshroom.milk_suspiciously"
	SoundMooshroomShear            = "minecraft:entity.mooshroom.shear"
	SoundPigSaddle                 = "minecraft:entity.pig.saddle"
)

var (
	allWolfSoundVariants = []string{
		WolfSoundVariantClassic,
		WolfSoundVariantPuglin,
		WolfSoundVariantSad,
		WolfSoundVariantAngry,
		WolfSoundVariantGrumpy,
		WolfSoundVariantBig,
		WolfSoundVariantCute,
	}

	allCatSoundVariants = []string{
		CatSoundVariantClassic,
		CatSoundVariantRoyal,
	}

	allFarmAnimalTempVariants = []string{
		FarmAnimalTempTemperate,
		FarmAnimalTempWarm,
		FarmAnimalTempCold,
	}

	allCowSoundVariants = []string{
		CowSoundVariantClassic,
		CowSoundVariantMoody,
	}

	allChickenSoundVariants = []string{
		ChickenSoundVariantClassic,
		ChickenSoundVariantPicky,
	}

	allPigSoundVariants = []string{
		PigSoundVariantClassic,
		PigSoundVariantMini,
		PigSoundVariantBig,
	}

	// Exact 42 entries from Parrot.MOB_SOUND_MAP in Minecraft 26.1.2.
	parrotMobSoundMap2612 = map[string]string{
		"minecraft:blaze":           "minecraft:entity.parrot.imitate.blaze",
		"minecraft:bogged":          "minecraft:entity.parrot.imitate.bogged",
		"minecraft:breeze":          "minecraft:entity.parrot.imitate.breeze",
		"minecraft:camel_husk":      "minecraft:entity.parrot.imitate.camel_husk",
		"minecraft:cave_spider":     "minecraft:entity.parrot.imitate.spider",
		"minecraft:creaking":        "minecraft:entity.parrot.imitate.creaking",
		"minecraft:creeper":         "minecraft:entity.parrot.imitate.creeper",
		"minecraft:drowned":         "minecraft:entity.parrot.imitate.drowned",
		"minecraft:elder_guardian":  "minecraft:entity.parrot.imitate.elder_guardian",
		"minecraft:ender_dragon":    "minecraft:entity.parrot.imitate.ender_dragon",
		"minecraft:endermite":       "minecraft:entity.parrot.imitate.endermite",
		"minecraft:evoker":          "minecraft:entity.parrot.imitate.evoker",
		"minecraft:ghast":           "minecraft:entity.parrot.imitate.ghast",
		"minecraft:happy_ghast":     "minecraft:empty",
		"minecraft:guardian":        "minecraft:entity.parrot.imitate.guardian",
		"minecraft:hoglin":          "minecraft:entity.parrot.imitate.hoglin",
		"minecraft:husk":            "minecraft:entity.parrot.imitate.husk",
		"minecraft:illusioner":      "minecraft:entity.parrot.imitate.illusioner",
		"minecraft:magma_cube":      "minecraft:entity.parrot.imitate.magma_cube",
		"minecraft:parched":         "minecraft:entity.parrot.imitate.parched",
		"minecraft:phantom":         "minecraft:entity.parrot.imitate.phantom",
		"minecraft:piglin":          "minecraft:entity.parrot.imitate.piglin",
		"minecraft:piglin_brute":    "minecraft:entity.parrot.imitate.piglin_brute",
		"minecraft:pillager":        "minecraft:entity.parrot.imitate.pillager",
		"minecraft:ravager":         "minecraft:entity.parrot.imitate.ravager",
		"minecraft:shulker":         "minecraft:entity.parrot.imitate.shulker",
		"minecraft:silverfish":      "minecraft:entity.parrot.imitate.silverfish",
		"minecraft:skeleton":        "minecraft:entity.parrot.imitate.skeleton",
		"minecraft:slime":           "minecraft:entity.parrot.imitate.slime",
		"minecraft:spider":          "minecraft:entity.parrot.imitate.spider",
		"minecraft:stray":           "minecraft:entity.parrot.imitate.stray",
		"minecraft:vex":             "minecraft:entity.parrot.imitate.vex",
		"minecraft:vindicator":      "minecraft:entity.parrot.imitate.vindicator",
		"minecraft:warden":          "minecraft:entity.parrot.imitate.warden",
		"minecraft:witch":           "minecraft:entity.parrot.imitate.witch",
		"minecraft:wither":          "minecraft:entity.parrot.imitate.wither",
		"minecraft:wither_skeleton": "minecraft:entity.parrot.imitate.wither_skeleton",
		"minecraft:zoglin":          "minecraft:entity.parrot.imitate.zoglin",
		"minecraft:zombie":          "minecraft:entity.parrot.imitate.zombie",
		"minecraft:zombie_horse":    "minecraft:entity.parrot.imitate.zombie_horse",
		"minecraft:zombie_nautilus": "minecraft:entity.parrot.imitate.zombie_nautilus",
		"minecraft:zombie_villager": "minecraft:entity.parrot.imitate.zombie_villager",
	}

	sheepWoolByColor = [16]string{
		"minecraft:white_wool",
		"minecraft:orange_wool",
		"minecraft:magenta_wool",
		"minecraft:light_blue_wool",
		"minecraft:yellow_wool",
		"minecraft:lime_wool",
		"minecraft:pink_wool",
		"minecraft:gray_wool",
		"minecraft:light_gray_wool",
		"minecraft:cyan_wool",
		"minecraft:purple_wool",
		"minecraft:blue_wool",
		"minecraft:brown_wool",
		"minecraft:green_wool",
		"minecraft:red_wool",
		"minecraft:black_wool",
	}
)

type wolfPolishState struct {
	soundVariant     string
	isWet            bool
	isShaking        bool
	shakeAnim        float32
	shakeAnimO       float32
	interested       bool
	interestedAngle  float32
	interestedAngleO float32
}

type catPolishState struct {
	soundVariant string
	onBedTicks   int
	sittingBlock [3]int
	onBlock      bool
}

type parrotPolishState struct {
	rideCooldownTicks int
}

type goatPolishState struct {
	preparingRam  bool
	prepareTicks  int
	lowerHeadTick int
}

type mooshroomState struct {
	EntityID     int32
	Variant      int32 // 0 = red, 1 = brown
	StewEffectID string
	StewDuration int32
	LastBoltUUID [16]byte
	HasLastBolt  bool
}

type sheepPolishState struct {
	color         byte // 0..15 DyeColor
	eatGrassTicks int
}

type farmVariantState struct {
	tempVariant   string // minecraft:temperate, minecraft:warm, minecraft:cold
	soundVariant  string
	chickenJockey bool
	pigSaddled    bool
	pigBoostTime  int
	pigBoostTotal int
}

type farmMobPolishManager struct {
	mu          sync.RWMutex
	wolves      map[int32]*wolfPolishState
	cats        map[int32]*catPolishState
	parrots     map[int32]*parrotPolishState
	goats       map[int32]*goatPolishState
	mooshrooms  map[int32]*mooshroomState
	sheep       map[int32]*sheepPolishState
	farmAnimals map[int32]*farmVariantState
}

var serverFarmPolishManagers sync.Map // map[*Server]*farmMobPolishManager

func (s *Server) farmPolish() *farmMobPolishManager {
	if v, ok := serverFarmPolishManagers.Load(s); ok {
		return v.(*farmMobPolishManager)
	}
	actual, _ := serverFarmPolishManagers.LoadOrStore(s, &farmMobPolishManager{
		wolves:      make(map[int32]*wolfPolishState),
		cats:        make(map[int32]*catPolishState),
		parrots:     make(map[int32]*parrotPolishState),
		goats:       make(map[int32]*goatPolishState),
		mooshrooms:  make(map[int32]*mooshroomState),
		sheep:       make(map[int32]*sheepPolishState),
		farmAnimals: make(map[int32]*farmVariantState),
	})
	return actual.(*farmMobPolishManager)
}

func (s *Server) ensureWolfPolishState(entityID int32) *wolfPolishState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.wolves[entityID]
	if st == nil {
		st = &wolfPolishState{soundVariant: WolfSoundVariantClassic}
		fm.wolves[entityID] = st
	}
	return st
}

func (s *Server) ensureCatPolishState(entityID int32) *catPolishState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.cats[entityID]
	if st == nil {
		st = &catPolishState{soundVariant: CatSoundVariantClassic}
		fm.cats[entityID] = st
	}
	return st
}

func (s *Server) ensureParrotPolishState(entityID int32) *parrotPolishState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.parrots[entityID]
	if st == nil {
		st = &parrotPolishState{rideCooldownTicks: ParrotRideCooldownTicks + 1}
		fm.parrots[entityID] = st
	}
	return st
}

func (s *Server) ensureGoatPolishState(entityID int32) *goatPolishState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.goats[entityID]
	if st == nil {
		st = &goatPolishState{}
		fm.goats[entityID] = st
	}
	return st
}

func (s *Server) ensureSheepPolishState(entityID int32) *sheepPolishState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.sheep[entityID]
	if st == nil {
		st = &sheepPolishState{color: DyeColorWhite}
		fm.sheep[entityID] = st
	}
	return st
}

func (s *Server) ensureFarmVariantState(entityID int32, mobType string) *farmVariantState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.farmAnimals[entityID]
	if st == nil {
		st = &farmVariantState{
			tempVariant:  FarmAnimalTempTemperate,
			soundVariant: CowSoundVariantClassic,
		}
		fm.farmAnimals[entityID] = st
	}
	return st
}

func consumeOneHeldItemIfSurvival(session *PlayerSession) {
	if session == nil {
		return
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative {
		return
	}
	held := session.HeldItem()
	if held.IsEmpty() {
		return
	}
	slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
	rem := held.Count - 1
	if rem <= 0 {
		session.SetInventorySlot(slotIdx, world.ItemStack{})
	} else {
		session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), rem))
	}
}

func replaceOrAddFilledContainerInHand(session *PlayerSession, filled world.ItemStack) {
	if session == nil || filled.IsEmpty() {
		return
	}
	snap := session.Snapshot()
	held := session.HeldItem()
	slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
	if snap.GameMode != GameModeCreative {
		if held.Count <= 1 {
			session.SetInventorySlot(slotIdx, filled)
		} else {
			session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), held.Count-1))
			_, _ = session.AddItemToInventory(filled)
		}
	} else {
		_, _ = session.AddItemToInventory(filled)
	}
}
