package server

import (
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// SetChickenEggTimer sets the remaining ticks until a chicken entity lays its
// next egg.
func (s *Server) SetChickenEggTimer(entityID int32, ticks int) {
	if s == nil {
		return
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.eggTimer = ticks
	tr.mu.Unlock()
}

// EncodeSheepWoolDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a sheep's DATA_WOOL_ID byte (low 4 bits = color 0..15, 0x10 = sheared).
func EncodeSheepWoolDataPacket(entityID int32, color byte, sheared bool) []byte {
	flags := color & 0x0F
	if sheared {
		flags |= 0x10
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataSheepWoolID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// IsAnimalBreedingFood reports whether itemName is a valid temptation and
// breeding food for a passive animal of typeName in vanilla 26.1.2.
func IsAnimalBreedingFood(typeName, itemName string) bool {
	mob := canonicalResourceName(typeName)
	item := canonicalResourceName(itemName)
	switch mob {
	case MobTypeCow, MobTypeMooshroom, MobTypeSheep:
		return item == "minecraft:wheat"
	case MobTypePig:
		return item == "minecraft:carrot" || item == "minecraft:potato" || item == "minecraft:beetroot"
	case MobTypeChicken:
		switch item {
		case "minecraft:wheat_seeds", "minecraft:beetroot_seeds",
			"minecraft:melon_seeds", "minecraft:pumpkin_seeds",
			"minecraft:torchflower_seeds", "minecraft:pitcher_pod":
			return true
		}
	case MobTypeSniffer:
		return item == TorchflowerSeedsItemID
	case MobTypeArmadillo:
		return item == SpiderEyeItemID
	case MobTypeCamel:
		return item == CactusItemID
	case MobTypeFrog:
		return item == SlimeBallItemID
	case MobTypeAxolotl:
		return item == TropicalFishBucketItemID
	case MobTypeGoat:
		return item == GoatBreedingFoodItemID
	case MobTypeBee:
		return IsBeeBreedItem(item)
	}
	return false
}

// IsMobTemptItem reports whether itemName is a vanilla 26.1.2 TemptGoal item
// for typeName (covering all passive/breedable/tameable farm, wild, aquatic,
// and Nether mobs).
func IsMobTemptItem(typeName, itemName string) bool {
	if IsAnimalBreedingFood(typeName, itemName) {
		return true
	}
	mob := canonicalNameFast(typeName)
	item := canonicalNameFast(itemName)
	switch mob {
	case MobTypePig:
		return item == "minecraft:carrot_on_a_stick"
	case MobTypeRabbit:
		return item == "minecraft:carrot" || item == "minecraft:golden_carrot" || item == "minecraft:dandelion"
	case MobTypeHorse, MobTypeDonkey, MobTypeMule:
		return item == "minecraft:golden_carrot" || item == "minecraft:golden_apple" || item == "minecraft:enchanted_golden_apple" ||
			item == "minecraft:wheat" || item == "minecraft:apple" || item == "minecraft:sugar" || item == "minecraft:hay_block"
	case MobTypeLlama, MobTypeTraderLlama:
		return item == "minecraft:hay_block" || item == "minecraft:wheat"
	case MobTypePanda:
		return item == "minecraft:bamboo"
	case MobTypeTurtle:
		return item == "minecraft:seagrass"
	case MobTypeStrider:
		return item == "minecraft:warped_fungus" || item == "minecraft:warped_fungus_on_a_stick"
	case MobTypeHoglin:
		return item == "minecraft:crimson_fungus"
	case MobTypeCat, MobTypeOcelot:
		return item == "minecraft:cod" || item == "minecraft:salmon"
	case MobTypeFox:
		return item == "minecraft:sweet_berries" || item == "minecraft:glow_berries"
	}
	return false
}

// IsTemptableMob reports whether typeName participates in TemptGoal.
func IsTemptableMob(typeName string) bool {
	switch canonicalNameFast(typeName) {
	case MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypePig, MobTypeChicken,
		MobTypeRabbit, MobTypeHorse, MobTypeDonkey, MobTypeMule,
		MobTypeLlama, MobTypeTraderLlama, MobTypeGoat, MobTypeCamel,
		MobTypePanda, MobTypeFrog, MobTypeAxolotl, MobTypeTurtle,
		MobTypeBee, MobTypeSniffer, MobTypeStrider, MobTypeHoglin,
		MobTypeArmadillo, MobTypeCat, MobTypeOcelot, MobTypeFox:
		return true
	default:
		return false
	}
}

// TriggerMobPanic puts entityID into PanicGoal state for 80..100 ticks and
// optionally records the danger source position (sourceX, sourceZ) to flee from.
func (s *Server) TriggerMobPanic(entityID int32, sourceX, sourceZ float64, hasSource bool, rng *rand.Rand) {
	if s == nil || entityID <= 0 {
		return
	}
	dur := AnimalPanicDurationTicks
	if rng != nil {
		dur += rng.Intn(AnimalPanicMaxDurationTicks - AnimalPanicDurationTicks + 1)
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.panicTicks = dur
	mem.hasPanicSource = hasSource
	mem.panicSourceX = sourceX
	mem.panicSourceZ = sourceZ
	mem.cachedPath.Clear()
	mem.cachedPath.ReplanCooldown = 0
	mem.state = mobStateIdle
	mem.stateTicks = 0
	tr.mu.Unlock()
}

// MobPanicTicks returns the remaining PanicGoal ticks for entityID.
func (s *Server) MobPanicTicks(entityID int32) int {
	if s == nil || entityID <= 0 {
		return 0
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if mem := tr.mobStates[entityID]; mem != nil {
		return mem.panicTicks
	}
	return 0
}

// stepPassiveAnimalAI advances a passive animal (cow, sheep, chicken, pig, etc.)
// or villager by one tick: handles panic fleeing when hurt (seeking water if on
// fire), food temptation toward nearby players, baby FollowParentGoal, sheep
// wool regrowth, chicken egg laying, and idle wandering with door opening.
func (s *Server) stepPassiveAnimalAI(
	entityID int32,
	typeName string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	return s.stepPassiveAnimalAIWithPeers(world.DimensionOverworld, entityID, typeName, chunks, rng, mem, targets, nil, nil, x, feetY, z, yaw)
}

func (s *Server) stepPassiveAnimalAIWithPeers(
	dim string,
	entityID int32,
	typeName string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	peers []world.Entity,
	mobStates map[int32]*mobMemory,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}
	mem.cachedPath.TickCooldown()
	if mem.breedCooldown > 0 {
		mem.breedCooldown--
	}
	if mem.inLoveTicks > 0 {
		mem.inLoveTicks--
	}

	norm := canonicalNameFast(typeName)
	baseSpeed := animalWanderSpeed(norm)

	// Chicken egg-laying timer (skipped for chicken jockeys).
	if norm == MobTypeChicken && !s.IsChickenJockey(entityID) {
		if mem.eggTimer <= 0 {
			mem.eggTimer = ChickenEggMinTicks
			if rng != nil {
				mem.eggTimer += rng.Intn(ChickenEggMaxTicks - ChickenEggMinTicks + 1)
			}
		}
		mem.eggTimer--
		if mem.eggTimer <= 0 {
			if rng != nil {
				mem.eggTimer = ChickenEggMinTicks + rng.Intn(ChickenEggMaxTicks-ChickenEggMinTicks+1)
			} else {
				mem.eggTimer = ChickenEggMinTicks
			}
			if s != nil {
				eggItemID := ChickenEggItemForVariant(s.ChickenVariant(entityID))
				eggStack := world.NewNamedItemStack(eggItemID, 1)
				if !eggStack.IsEmpty() {
					s.SpawnItemEntity(x, float64(feetY)+0.25, z, eggStack)
					cx := int32(int64(math.Floor(x)) >> 4)
					cz := int32(int64(math.Floor(z)) >> 4)
					s.BroadcastChunk(cx, cz, PlaySoundPacketID,
						EncodeSoundPacket("minecraft:entity.chicken.egg", SoundSourceNeutral, x, float64(feetY), z, 1.0, 1.0, 0))
				}
			}
		}
	}

	// Sheep wool regrowth timer when standing on grass.
	if norm == MobTypeSheep && mem.sheared {
		mem.woolRegrowTimer++
		if mem.woolRegrowTimer >= SheepWoolRegrowTicks {
			mem.sheared = false
			mem.woolRegrowTimer = 0
			if s != nil {
				cx := int32(int64(math.Floor(x)) >> 4)
				cz := int32(int64(math.Floor(z)) >> 4)
				s.BroadcastChunk(cx, cz, PlaySetEntityDataCB, EncodeSheepWoolDataPacket(entityID, s.SheepColor(entityID), false))
			}
		}
	}

	// 1. PanicGoal: flee away from danger (or into nearest water if on fire!) at 1.5x speed.
	if mem.panicTicks > 0 {
		mem.panicTicks--
		return s.stepPanicGoal(dim, norm, entityID, chunks, rng, mem, x, feetY, z, yaw, baseSpeed)
	}

	// 2. TemptGoal: follow nearest player within AnimalTemptRange (10 blocks) holding tempt item.
	if len(targets) > 0 && IsTemptableMob(norm) {
		if temptTarget, ok := findTemptingPlayerInDim(targets, dim, norm, x, float64(feetY), z); ok {
			targetFeetY := int(math.Floor(temptTarget.y + 0.01))
			nx, ny, nz, nyaw, _ := s.moveMobToward3D(
				dim, norm, chunks, mem,
				x, feetY, z,
				temptTarget.x, targetFeetY, temptTarget.z,
				baseSpeed*1.1, AnimalTemptStopDist,
			)
			return nx, ny, nz, nyaw
		}
	}

	// 3. FollowParentGoal: baby animals follow nearest adult of same species within 8 blocks (stop at 2.5).
	if s != nil && mem.ageTicks < 0 {
		if nx, ny, nz, nyaw, followed := s.stepFollowParentGoal(dim, norm, entityID, chunks, mem, peers, mobStates, x, feetY, z, yaw, baseSpeed); followed {
			return nx, ny, nz, nyaw
		}
	}

	// 4. Default passive wander (with bounded 3D A* and wooden door opening for Villagers).
	return s.stepWanderAI3D(dim, norm, chunks, rng, mem, x, feetY, z, yaw, baseSpeed)
}

func (s *Server) stepPanicGoal(
	dim string,
	mobType string,
	entityID int32,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	x float64,
	feetY int,
	z float64,
	yaw float32,
	baseSpeed float64,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	panicSpeed := baseSpeed * AnimalPanicSpeedMult
	// If on fire, seek nearest water block within 6 blocks to extinguish!
	if s != nil && s.IsEntityOnFire(entityID) && chunks != nil {
		curBX := int(math.Floor(x))
		curBZ := int(math.Floor(z))
		if wx, wy, wz, found := FindNearestWaterBlock3D(chunks, curBX, feetY, curBZ, 6, 2); found {
			// Allow stepping into water even though land mobs normally avoid it.
			opts := MobPathOptionsForMob(mobType, s.Difficulty())
			opts.AvoidWater = false
			opts.CanSwim = true
			if chunks != nil && !chunks.IsChunkLoaded(int32(curBX>>4), int32(curBZ>>4)) {
				opts.RequireLoadedChunks = false
			}
			goalX := float64(wx) + 0.5
			goalZ := float64(wz) + 0.5
			if mem.cachedPath.NeedsReplan(goalX, float64(wy), goalZ) {
				mem.cachedPath.Replan(chunks, curBX, feetY, curBZ, goalX, float64(wy), goalZ, opts)
			}
			mem.cachedPath.AdvanceIfReached(x, float64(feetY), z, waypointAdvanceDist)
			steerX, steerZ := goalX, goalZ
			if wp, ok := mem.cachedPath.Current(); ok {
				steerX = float64(wp.X) + 0.5
				steerZ = float64(wp.Z) + 0.5
			}
			dx := steerX - x
			dz := steerZ - z
			dist := math.Hypot(dx, dz)
			if dist > 1e-4 {
				step := panicSpeed
				if step > dist {
					step = dist
				}
				nyaw := yawToward(dx, dz)
				if nx, ny, nz, ok := tryApplyHorizontalStep3D(chunks, x, feetY, z, x+(dx/dist)*step, z+(dz/dist)*step, opts); ok {
					return nx, float64(ny), nz, nyaw
				}
			}
		}
	}

	// Pick a flee goal away from panic source (or random safe target if none set).
	if mem.state != mobStateWander || mem.stateTicks <= 0 || math.Hypot(mem.goalX-x, mem.goalZ-z) <= WanderGoalReachDist {
		if gx, gy, gz, ok := pickPanicFleeGoal(chunks, rng, x, feetY, z, mem.panicSourceX, mem.panicSourceZ, mem.hasPanicSource); ok {
			mem.state = mobStateWander
			mem.stateTicks = 40
			mem.goalX = gx
			mem.goalY = float64(gy)
			mem.goalZ = gz
			mem.cachedPath.Clear()
			mem.cachedPath.ReplanCooldown = 0
		} else {
			return s.stepWanderAI3D(dim, mobType, chunks, rng, mem, x, feetY, z, yaw, panicSpeed)
		}
	}
	mem.stateTicks--
	nx, ny, nz, nyaw, moved := s.moveMobToward3D(dim, mobType, chunks, mem, x, feetY, z, mem.goalX, int(mem.goalY), mem.goalZ, panicSpeed, 0.2)
	if !moved {
		mem.stateTicks = 0
		return x, float64(feetY), z, yaw
	}
	return nx, ny, nz, nyaw
}

func pickPanicFleeGoal(chunks *world.Cache, rng *rand.Rand, curX float64, curY int, curZ, srcX, srcZ float64, hasSource bool) (float64, int, float64, bool) {
	curBX := int(math.Floor(curX))
	curBZ := int(math.Floor(curZ))
	requireLoaded := chunks != nil && chunks.IsChunkLoaded(int32(curBX>>4), int32(curBZ>>4))

	if hasSource {
		awayX := curX - srcX
		awayZ := curZ - srcZ
		awayDist := math.Hypot(awayX, awayZ)
		if awayDist < 1e-4 {
			awayX, awayZ, awayDist = 1.0, 0.0, 1.0
		}
		dirX := awayX / awayDist
		dirZ := awayZ / awayDist
		for _, dist := range [3]float64{6.0, 4.0, 8.0} {
			tx := int(math.Floor(curX + dirX*dist))
			tz := int(math.Floor(curZ + dirZ*dist))
			if chunks == nil {
				return float64(tx) + 0.5, curY, float64(tz) + 0.5, true
			}
			if requireLoaded && !chunks.IsChunkLoaded(int32(tx>>4), int32(tz>>4)) {
				continue
			}
			if ny, valid := findWalkableColumnNearY(chunks, tx, curY, tz); valid {
				return float64(tx) + 0.5, ny, float64(tz) + 0.5, true
			}
		}
	}
	if rng != nil {
		return pickWanderGoalLoaded(chunks, rng, curX, curY, curZ)
	}
	// Deterministic fallback flee target when rng is nil.
	for _, off := range [4][2]int{{5, 0}, {-5, 0}, {0, 5}, {0, -5}} {
		tx := curBX + off[0]
		tz := curBZ + off[1]
		if chunks == nil {
			return float64(tx) + 0.5, curY, float64(tz) + 0.5, true
		}
		if requireLoaded && !chunks.IsChunkLoaded(int32(tx>>4), int32(tz>>4)) {
			continue
		}
		if ny, valid := findWalkableColumnNearY(chunks, tx, curY, tz); valid {
			return float64(tx) + 0.5, ny, float64(tz) + 0.5, true
		}
	}
	return 0, 0, 0, false
}

func (s *Server) stepFollowParentGoal(
	dim string,
	mobType string,
	entityID int32,
	chunks *world.Cache,
	mem *mobMemory,
	peers []world.Entity,
	mobStates map[int32]*mobMemory,
	x float64,
	feetY int,
	z float64,
	yaw float32,
	baseSpeed float64,
) (nextX, nextY, nextZ float64, nextYaw float32, active bool) {
	if s == nil {
		return x, float64(feetY), z, yaw, false
	}
	if peers == nil && s.entities != nil {
		peers = s.entities.AppendAll(nil)
	}
	maxDistSq := FollowParentRange * FollowParentRange
	bestDistSq := maxDistSq + 1.0
	var parent *world.Entity
	for i := range peers {
		cand := &peers[i]
		if cand.ID == entityID || canonicalNameFast(cand.TypeName) != mobType {
			continue
		}
		if dim != "" && cand.EffectiveDimension() != dim {
			continue
		}
		if mobStates != nil {
			if cm := mobStates[cand.ID]; cm != nil && cm.ageTicks < 0 {
				continue
			}
		} else if s.IsMobBaby(cand.ID) {
			continue
		}
		dx := cand.X - x
		dy := cand.Y - float64(feetY)
		dz := cand.Z - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq && dSq < bestDistSq {
			bestDistSq = dSq
			parent = cand
		}
	}
	if parent == nil {
		return x, float64(feetY), z, yaw, false
	}
	horiz := math.Hypot(parent.X-x, parent.Z-z)
	if horiz <= FollowParentStopDist {
		return x, float64(feetY), z, yawToward(parent.X-x, parent.Z-z), true
	}
	parentFeetY := int(math.Floor(parent.Y + 0.01))
	nx, ny, nz, nyaw, _ := s.moveMobToward3D(
		dim, mobType, chunks, mem,
		x, feetY, z,
		parent.X, parentFeetY, parent.Z,
		baseSpeed*1.1, FollowParentStopDist,
	)
	return nx, ny, nz, nyaw, true
}

func findTemptingPlayer(targets []playerTarget, animalType string, x, y, z float64) (playerTarget, bool) {
	return findTemptingPlayerInDim(targets, "", animalType, x, y, z)
}

func findTemptingPlayerInDim(targets []playerTarget, dim, animalType string, x, y, z float64) (playerTarget, bool) {
	maxDistSq := AnimalTemptRange * AnimalTemptRange
	bestIdx := -1
	bestDistSq := maxDistSq
	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		if dim != "" && pt.dim != "" && pt.dim != dim {
			continue
		}
		tempted := false
		if pt.heldItemID != "" && IsMobTemptItem(animalType, pt.heldItemID) {
			tempted = true
		} else if pt.offhandItemID != "" && IsMobTemptItem(animalType, pt.offhandItemID) {
			tempted = true
		} else if pt.heldItemID == "" && pt.offhandItemID == "" {
			if held := pt.session.HeldItem(); !held.IsEmpty() && IsMobTemptItem(animalType, held.ResolvedID()) {
				tempted = true
			}
		}
		if !tempted {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq <= bestDistSq {
			bestIdx = i
			bestDistSq = distSq
		}
	}
	if bestIdx >= 0 {
		return targets[bestIdx], true
	}
	return playerTarget{}, false
}

// --- Companion Pet AI (Wolf, Cat, Parrot): A* Follow, Safe Teleport & Owner-Defense ---

// CanWolfDefendAgainst reports whether a tamed wolf owned by ownerUUID may
// attack targetEnt to defend its owner (vanilla 26.1.2: skips creepers, ghasts,
// and any tamed pet belonging to the same owner).
func (s *Server) CanWolfDefendAgainst(ownerUUID [16]byte, targetEnt *world.Entity) bool {
	if s == nil || targetEnt == nil || targetEnt.IsItem() || targetEnt.IsExperienceOrb() {
		return false
	}
	norm := canonicalNameFast(targetEnt.TypeName)
	if norm == MobTypeCreeper || norm == MobTypeGhast {
		return false
	}
	if petOwner, ok := s.MobOwnerUUID(targetEnt.ID); ok && petOwner == ownerUUID {
		return false
	}
	return true
}

// AlertTamedWolvesDefendOwner alerts all non-sitting tamed wolves belonging to
// owner within WolfOwnerDefendRange in the same dimension to defend against
// targetEntityID, skipping creepers, ghasts, and same-owner tamed pets.
func (s *Server) AlertTamedWolvesDefendOwner(owner *PlayerSession, targetEntityID int32) int {
	if s == nil || s.entities == nil || owner == nil || targetEntityID <= 0 {
		return 0
	}
	targetEnt := s.entities.Get(targetEntityID)
	if !s.CanWolfDefendAgainst(owner.Profile.UUID, targetEnt) {
		return 0
	}
	return s.NotifyOwnerAttackedTarget(owner, targetEntityID)
}

// SafeTeleportPetNearOwner teleports a non-sitting, unleashed tamed pet to a
// safe solid non-hazard block within 3 blocks of (ownerX, ownerY, ownerZ)
// strictly inside loaded chunks. Returns true if a safe spot was found and applied.
func (s *Server) SafeTeleportPetNearOwner(ent *world.Entity, cache *world.Cache, ownerX, ownerY, ownerZ float64) bool {
	if !s.safeTeleportPetNearOwnerCore(ent, cache, ownerX, ownerY, ownerZ, nil) {
		return false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	if m := tr.mobStates[ent.ID]; m != nil {
		m.fallDistance = 0
		m.cachedPath.Clear()
	}
	tr.mu.Unlock()
	return true
}

func (s *Server) safeTeleportPetNearOwnerCore(ent *world.Entity, cache *world.Cache, ownerX, ownerY, ownerZ float64, mem *mobMemory) bool {
	if s == nil || s.entities == nil || ent == nil || s.IsEntityLeashed(ent.ID) {
		return false
	}
	canFlyToLeaves := canonicalNameFast(ent.TypeName) == MobTypeParrot
	baseBX := int(math.Floor(ownerX))
	baseBY := int(math.Floor(ownerY))
	baseBZ := int(math.Floor(ownerZ))

	opts := DefaultMobPathOptions()
	opts.MobType = canonicalNameFast(ent.TypeName)
	opts.CanSwim = false // never teleport pets into water
	opts.FireImmune = false

	destX, destY, destZ := ownerX+1.0, ownerY, ownerZ
	found := false

	if cache == nil {
		found = true
	} else {
		// Search expanding rings within radius 3 around the owner, strictly on loaded chunks.
		for radius := 1; radius <= 3 && !found; radius++ {
			for dx := -radius; dx <= radius && !found; dx++ {
				for dz := -radius; dz <= radius && !found; dz++ {
					if absInt(dx) != radius && absInt(dz) != radius {
						continue
					}
					cx := baseBX + dx
					cz := baseBZ + dz
					if !cache.IsChunkLoaded(int32(cx>>4), int32(cz>>4)) {
						continue
					}
					for _, dy := range [3]int{0, 1, -1} {
						cy := baseBY + dy
						if cy <= world.MinY+1 || cy >= world.MinY+world.WorldHeight-2 {
							continue
						}
						floorSt := cache.GetBlock(cx, cy-1, cz)
						if !canFlyToLeaves && strings.HasSuffix(world.BlockName(floorSt), "_leaves") {
							continue
						}
						floorCls := classifyPathBlock(floorSt)
						if _, ok := floorSupportCost(floorCls, opts); !ok {
							continue
						}
						feetCls := classifyPathBlock(cache.GetBlock(cx, cy, cz))
						headCls := classifyPathBlock(cache.GetBlock(cx, cy+1, cz))
						if (feetCls == pbcOpen || feetCls == pbcDoorOpen) &&
							(headCls == pbcOpen || headCls == pbcDoorOpen) {
							destX = float64(cx) + 0.5
							destY = float64(cy)
							destZ = float64(cz) + 0.5
							found = true
							break
						}
					}
				}
			}
		}
	}

	if !found {
		return false
	}

	yaw := yawToward(ownerX-destX, ownerZ-destZ)
	if math.IsNaN(float64(yaw)) {
		yaw = ent.Yaw
	}
	s.entities.Update(ent.ID, func(e *world.Entity) {
		e.X = destX
		e.Y = destY
		e.Z = destZ
		e.Yaw = yaw
		e.HeadYaw = yaw
		e.VelocityX = 0
		e.VelocityY = 0
		e.VelocityZ = 0
		e.OnGround = true
	})
	if mem != nil {
		mem.fallDistance = 0
		mem.cachedPath.Clear()
	}
	return true
}

// stepCompanionPetAILocked enhances tamed non-sitting Wolf, Cat, and Parrot AI
// inside stepEntitiesLocked:
//   - Clears invalid wolf defense targets (creepers, ghasts, same-owner pets).
//   - Pathfinds around walls/obstacles via bounded 3D A* when defending owner or
//     following owner at 4..12 blocks.
//   - Safely teleports unleashed pets to a solid non-hazard block within 3 blocks
//     of owner when distance > 12 blocks.
//
// Returns (nextX, nextY, nextZ, nextYaw, handled).
func (s *Server) stepCompanionPetAILocked(
	snapshot *world.Entity,
	chunks *world.Cache,
	mem *mobMemory,
	targets []playerTarget,
	feetY int,
) (nextX, nextY, nextZ float64, nextYaw float32, handled bool) {
	nextX, nextY, nextZ, nextYaw = snapshot.X, float64(feetY), snapshot.Z, snapshot.Yaw
	if s == nil || snapshot == nil {
		return nextX, nextY, nextZ, nextYaw, false
	}
	st, ok := s.GetTamedMobState(snapshot.ID)
	if !ok || !st.Tamed || st.Sitting {
		return nextX, nextY, nextZ, nextYaw, false
	}
	mem.cachedPath.TickCooldown()
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	dim := snapshot.EffectiveDimension()
	normType := canonicalNameFast(snapshot.TypeName)

	// 1. Tamed wolf owner-defense target validation & A* chase around walls.
	if normType == MobTypeWolf && st.TargetEntityID > 0 {
		targetEnt := s.entities.Get(st.TargetEntityID)
		if targetEnt == nil || targetEnt.EffectiveDimension() != dim || !s.CanWolfDefendAgainst(st.OwnerUUID, targetEnt) {
			mgr := s.tamedManager()
			mgr.mu.Lock()
			if raw := mgr.mobs[snapshot.ID]; raw != nil {
				raw.TargetEntityID = 0
			}
			mgr.mu.Unlock()
		} else {
			opts := MobPathOptionsForMob(normType, s.Difficulty())
			if chunks != nil && !chunks.IsChunkLoaded(int32(int(math.Floor(snapshot.X))>>4), int32(int(math.Floor(snapshot.Z))>>4)) {
				opts.RequireLoadedChunks = false
			}
			// Use 3D A* pathfinding when obstructed so wolf routes around walls instead of getting stuck.
			if !hasDirectWalkableLine3D(chunks, snapshot.X, feetY, snapshot.Z, targetEnt.X, targetEnt.Z, opts) {
				targetFeetY := int(math.Floor(targetEnt.Y + 0.01))
				nx, ny, nz, nyaw, moved := s.moveMobToward3D(
					dim, normType, chunks, mem,
					snapshot.X, feetY, snapshot.Z,
					targetEnt.X, targetFeetY, targetEnt.Z,
					WolfChaseSpeed, 1.2,
				)
				if moved {
					mem.petPathOverride = true
					mem.petOverrideX, mem.petOverrideY, mem.petOverrideZ, mem.petOverrideYaw = nx, ny, nz, nyaw
					return nx, ny, nz, nyaw, true
				}
			}
			return nextX, nextY, nextZ, nextYaw, false
		}
	}

	// 2. Follow owner (4..12 blocks via A* when obstructed; safe teleport when > 12 blocks).
	if s.IsEntityLeashed(snapshot.ID) {
		return nextX, nextY, nextZ, nextYaw, false
	}
	var ownerTarget *playerTarget
	for i := range targets {
		if targets[i].uuid == st.OwnerUUID && (targets[i].dim == "" || targets[i].dim == dim) {
			ownerTarget = &targets[i]
			break
		}
	}
	if ownerTarget == nil {
		return nextX, nextY, nextZ, nextYaw, false
	}

	dx := ownerTarget.x - snapshot.X
	dy := ownerTarget.y - snapshot.Y
	dz := ownerTarget.z - snapshot.Z
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist > TamedTeleportDistance {
		if s.safeTeleportPetNearOwnerCore(snapshot, chunks, ownerTarget.x, ownerTarget.y, ownerTarget.z, mem) {
			if updated := s.entities.Get(snapshot.ID); updated != nil {
				return updated.X, updated.Y, updated.Z, updated.Yaw, true
			}
		}
		return nextX, nextY, nextZ, nextYaw, false
	}
	if dist > TamedFollowStartDistance {
		opts := MobPathOptionsForMob(normType, s.Difficulty())
		if chunks != nil && !chunks.IsChunkLoaded(int32(int(math.Floor(snapshot.X))>>4), int32(int(math.Floor(snapshot.Z))>>4)) {
			opts.RequireLoadedChunks = false
		}
		if !hasDirectWalkableLine3D(chunks, snapshot.X, feetY, snapshot.Z, ownerTarget.x, ownerTarget.z, opts) {
			ownerFeetY := int(math.Floor(ownerTarget.y + 0.01))
			nx, ny, nz, nyaw, moved := s.moveMobToward3D(
				dim, normType, chunks, mem,
				snapshot.X, feetY, snapshot.Z,
				ownerTarget.x, ownerFeetY, ownerTarget.z,
				TamedFollowSpeed, TamedFollowStopDistance,
			)
			if moved {
				mem.petPathOverride = true
				mem.petOverrideX, mem.petOverrideY, mem.petOverrideZ, mem.petOverrideYaw = nx, ny, nz, nyaw
				return nx, ny, nz, nyaw, true
			}
		}
	}
	return nextX, nextY, nextZ, nextYaw, false
}

// InteractWithAnimal handles right-clicking a passive farm animal (cow, sheep,
// pig, chicken):
//   - Cow + bucket -> fills milk_bucket
//   - Sheep + shears -> shears 1..3 white_wool
//   - Animal + breeding food -> enters love mode (600 ticks), and if another
//     same-species animal nearby is also in love, spawns an offspring!
func (s *Server) InteractWithAnimal(session *PlayerSession, entityID int32) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsPassiveAnimal(ent.TypeName) {
		return false, 0
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, 0
	}

	held := session.HeldItem()
	if held.IsEmpty() {
		return false, 0
	}
	heldID := canonicalResourceName(held.ResolvedID())
	mobType := canonicalResourceName(ent.TypeName)
	cp := ent.ChunkPos()

	// 1. Cow milking with an empty bucket.
	if mobType == MobTypeCow && heldID == "minecraft:bucket" {
		milk := world.NewNamedItemStack("minecraft:milk_bucket", 1)
		if !milk.IsEmpty() {
			slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
			if snap.GameMode != GameModeCreative {
				if held.Count <= 1 {
					session.SetInventorySlot(slotIdx, milk)
				} else {
					session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), held.Count-1))
					_, _ = session.AddItemToInventory(milk)
				}
			} else {
				_, _ = session.AddItemToInventory(milk)
			}
			s.BroadcastChunk(cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket("minecraft:entity.cow.milk", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			return true, 0
		}
	}

	// 2. Sheep shearing with shears or dyeing with a dye item.
	if mobType == MobTypeSheep && heldID == "minecraft:shears" {
		_, sheared := s.ShearSheepColored(session, entityID, nil)
		return sheared, 0
	}
	if mobType == MobTypeSheep {
		if _, isDye := DyeColorIndexByItemName(heldID); isDye {
			return s.DyeSheep(session, entityID, heldID), 0
		}
	}

	// 2b. Mooshroom interactions (bowl, bucket, shears, small flowers on brown mooshroom).
	if mobType == MobTypeMooshroom && heldID != "minecraft:wheat" {
		return s.InteractWithMooshroom(session, entityID, heldID), 0
	}

	// 2c. Pig saddle equipping and carrot_on_a_stick speed boost.
	if mobType == MobTypePig && heldID == "minecraft:saddle" {
		return s.EquipPigSaddle(session, entityID), 0
	}
	if mobType == MobTypePig && heldID == CarrotOnAStickItemID {
		_, ok := s.BoostPig(session, entityID, nil)
		return ok, 0
	}

	// 3. Breeding food -> feed baby to speed up growth by 10%, or enter love mode for adults.
	if !IsAnimalBreedingFood(mobType, heldID) {
		return false, 0
	}
	if s.IsMobBaby(entityID) {
		fed, _ := s.FeedBabyMob(session, entityID, heldID)
		return fed, 0
	}

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if mem.ageTicks < 0 || mem.breedCooldown > 0 || mem.inLoveTicks > 0 {
		tr.mu.Unlock()
		return false, 0
	}
	mem.inLoveTicks = AnimalLoveDurationTicks
	mem.loveCause = session

	// Search for a nearby adult mate of the same species that is also in love.
	var mateID int32
	var mateX, mateY, mateZ float64
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == entityID || canonicalResourceName(other.TypeName) != mobType {
			continue
		}
		odx := other.X - ent.X
		ody := other.Y - ent.Y
		odz := other.Z - ent.Z
		if odx*odx+ody*ody+odz*odz > AnimalBreedRange*AnimalBreedRange {
			continue
		}
		otherMem := tr.mobStates[other.ID]
		if otherMem != nil && otherMem.ageTicks >= 0 && otherMem.inLoveTicks > 0 && otherMem.breedCooldown <= 0 {
			mateID = other.ID
			mateX, mateY, mateZ = other.X, other.Y, other.Z
			otherMem.inLoveTicks = 0
			otherMem.breedCooldown = AnimalBreedCooldownTicks
			otherMem.loveCause = nil
			mem.inLoveTicks = 0
			mem.breedCooldown = AnimalBreedCooldownTicks
			mem.loveCause = nil
			break
		}
	}
	tr.mu.Unlock()

	if snap.GameMode != GameModeCreative {
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		rem := held.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(slotIdx, world.ItemStack{})
		} else {
			session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), rem))
		}
	}

	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent, EncodeEntityEventPacket(entityID, EntityEventLoveHearts))
	if mateID > 0 {
		midX := (ent.X + mateX) * 0.5
		midY := math.Max(ent.Y, mateY)
		midZ := (ent.Z + mateZ) * 0.5
		offspringID, _ = s.SpawnBabyMob(dim, midX, midY, midZ, mobType)
		if offspringID > 0 {
			switch mobType {
			case MobTypeSheep:
				babyColor := MixSheepBreedColor(s.SheepColor(entityID), s.SheepColor(mateID), nil)
				s.SetSheepColor(offspringID, babyColor)
			case MobTypeMooshroom:
				babyVariant := BreedMooshroomOffspringVariant(s.MooshroomVariant(entityID), s.MooshroomVariant(mateID), nil)
				s.SetMooshroomVariant(offspringID, babyVariant)
			}
		}
		s.GrantCriterion(session, "minecraft:husbandry/breed_an_animal", "bred")
	}
	return true, offspringID
}
