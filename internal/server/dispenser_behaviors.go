// Main dispenser/dropper activation dispatch and world/projectile dispense
// behaviors: projectiles (including tridents), buckets, shulker box placement,
// flint and steel, primed TNT, glass bottles, and honeycomb waxing.

package server

import (
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Main Entry Point: FireDispenserOrDropperAt & DispenseFromDispenser ---

// FireDispenserOrDropperAt activates the `minecraft:dispenser` or
// `minecraft:dropper` at (dim, x, y, z), dispatching to DispenseFromDropper for
// droppers and DispenseFromDispenser for dispensers.
func (s *Server) FireDispenserOrDropperAt(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	switch world.BlockName(state) {
	case "minecraft:dropper":
		return s.DispenseFromDropper(normDim, x, y, z)
	case "minecraft:dispenser":
		return s.DispenseFromDispenser(normDim, x, y, z)
	default:
		return false
	}
}

// DispenseFromDispenser executes a single activation of the `minecraft:dispenser`
// at (dim, x, y, z), selecting a random non-empty slot and running its vanilla
// 26.1.2 DispenseItemBehavior.
func (s *Server) DispenseFromDispenser(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	if world.BlockName(state) != "minecraft:dispenser" {
		return false
	}
	facing := s.DispenserFacingAt(normDim, x, y, z)

	ds := s.dispenserState()
	ds.mu.Lock()
	be := s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
	unpacked := s.unpackDispenserLootTableLocked(be)
	slot := ChooseRandomDispenserSlot(be.Slots, ds.rng)
	if slot < 0 {
		ds.mu.Unlock()
		if unpacked {
			_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
		}
		s.broadcastDispenserEffects(normDim, x, y, z, facing, LevelEventSoundFailDispense, false)
		s.EmitGameEvent(normDim, GameEventBlockActivate, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{})
		return false
	}
	item := be.Slots[slot]
	meta := be.SlotMeta[slot].Clone()
	potionType := be.SlotPotions[slot]
	fireworkData := be.SlotFireworks[slot].Clone()
	shulkerData := s.dispenserSlotShulkerDataLocked(be, slot)
	rng := rand.New(rand.NewSource(ds.rng.Int63()))
	ds.mu.Unlock()

	itemID := canonicalResourceName(item.ResolvedID())
	dx, dy, dz := DispenserFacingVector(facing)
	fx, fy, fz := x+dx, y+dy, z+dz

	var (
		succeeded      = true
		soundEvent     = LevelEventSoundDispense
		emitSmoke      = true
		consumeOne     = false
		replaceWith    *world.ItemStack
		replacePot     string
		damageTool     int32
		damageToolWear int32 = 1
	)

	switch {
	// 1. Projectiles: Arrows, Tipped Arrows, Spectral Arrows, Snowballs, Eggs
	//    (including blue_egg & brown_egg), Splash/Lingering Potions, Experience
	//    Bottles, Firework Rockets, Fire Charges, Wind Charges.
	//    Note: `minecraft:trident` is NOT in DispenserBlock.DISPENSER_REGISTRY in
	//    vanilla 26.1.2.jar, so it falls through to DefaultDispenseItemBehavior.
	case itemID == "minecraft:arrow" || itemID == "minecraft:tipped_arrow" || itemID == "minecraft:spectral_arrow":
		s.dispenseArrowProjectile(normDim, x, y, z, facing, itemID, potionType, rng)
		soundEvent = LevelEventSoundLaunchProjectile
		consumeOne = true

	case itemID == "minecraft:snowball" || itemID == "minecraft:egg" ||
		itemID == "minecraft:blue_egg" || itemID == "minecraft:brown_egg" ||
		itemID == "minecraft:wind_charge":
		s.dispenseThrownProjectile(normDim, x, y, z, facing, itemID, rng)
		soundEvent = LevelEventSoundLaunchProjectile
		consumeOne = true

	case itemID == "minecraft:splash_potion" || itemID == "minecraft:lingering_potion":
		s.dispensePotionProjectile(normDim, x, y, z, facing, itemID, potionType, rng)
		soundEvent = LevelEventSoundLaunchProjectile
		consumeOne = true

	case itemID == "minecraft:experience_bottle":
		s.dispenseExperienceBottleProjectile(normDim, x, y, z, facing, rng)
		soundEvent = LevelEventSoundLaunchProjectile
		consumeOne = true

	case itemID == "minecraft:firework_rocket":
		s.dispenseFireworkRocket(normDim, x, y, z, facing, fireworkData, rng)
		soundEvent = LevelEventSoundFireworkShoot
		consumeOne = true

	case itemID == "minecraft:fire_charge":
		s.dispenseFireCharge(normDim, x, y, z, facing, fx, fy, fz, rng)
		soundEvent = LevelEventSoundFireChargeShoot
		consumeOne = true

	// 2. Buckets: Water, Lava, Powder Snow, Fish/Axolotl/Tadpole Buckets, and Empty Bucket.
	case isFilledDispenserBucket(itemID):
		if s.dispenseFilledBucket(normDim, cache, fx, fy, fz, itemID) {
			emptyBucket := world.NewNamedItemStack("minecraft:bucket", 1)
			replaceWith = &emptyBucket
		} else {
			// Vanilla fallback: eject the filled bucket item.
			single := world.NewNamedItemStack(itemID, 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	case itemID == "minecraft:bucket":
		if filledBucket, ok := s.dispenseEmptyBucketScoop(normDim, cache, fx, fy, fz); ok {
			replaceWith = &filledBucket
		} else {
			single := world.NewNamedItemStack("minecraft:bucket", 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 3. Bone Meal.
	case itemID == "minecraft:bone_meal":
		applied, res := cache.ApplyBoneMeal(fx, fy, fz, rng)
		if applied {
			if len(res.Changes) > 0 {
				s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
			}
			s.BroadcastDimensionChunk(normDim, int32(fx>>4), int32(fz>>4), PlayLevelEventCB,
				EncodeLevelEventPacket(LevelEventParticlesBoneMeal, fx, fy, fz, 15, false))
			consumeOne = true
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 4. Shulker Box placement.
	case IsShulkerBoxItemOrBlock(itemID):
		if s.dispensePlaceShulkerBox(normDim, cache, fx, fy, fz, facing, itemID, shulkerData, meta.CustomName) {
			consumeOne = true
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 5. Armor, Elytra, Shield, Heads/Skulls, and Carved Pumpkin.
	case isDispenserEquippableOrSkullOrPumpkin(itemID):
		equippedOrPlaced, isOptionalFail := s.dispenseEquipOrPlaceHeadPumpkin(normDim, cache, x, y, z, fx, fy, fz, facing, itemID, meta, rng)
		if equippedOrPlaced {
			consumeOne = true
		} else if isOptionalFail {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		} else {
			// Normal armor / elytra / shield / non-wither skulls fall back to DefaultDispenseItemBehavior.
			single := world.NewNamedItemStack(itemID, 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 6. Saddles, Horse Armor, Wolf Armor, Nautilus Armor, Harnesses, Llama Carpets, and Equine Chests.
	case isDispenserAnimalEquipment(itemID):
		if s.dispenseAnimalEquipment(normDim, fx, fy, fz, itemID, meta) {
			consumeOne = true
		} else {
			// Vanilla EquipmentDispenseItemBehavior & DispenseItemBehavior$2 (chest):
			// when no valid entity in front can equip the item, fall back to DefaultDispenseItemBehavior!
			single := world.NewNamedItemStack(itemID, 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 7. Minecarts & Boats / Rafts.
	case isMinecartItem(itemID):
		if s.dispenseMinecart(normDim, cache, x, y, z, fx, fy, fz, facing, itemID) {
			consumeOne = true
		} else {
			single := world.NewNamedItemStack(itemID, 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	case isBoatOrRaftItem(itemID):
		if s.dispenseBoat(normDim, cache, x, y, z, fx, fy, fz, facing, itemID) {
			consumeOne = true
		} else {
			single := world.NewNamedItemStack(itemID, 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 8. Flint and Steel.
	case itemID == "minecraft:flint_and_steel":
		if s.dispenseFlintAndSteel(normDim, cache, fx, fy, fz) {
			damageTool = FlintAndSteelMaxDurability
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 9. Primed TNT.
	case itemID == "minecraft:tnt":
		if fy >= world.MinY && fy < world.MinY+world.WorldHeight && s.TNTExplodes() {
			s.SpawnPrimedTNT(normDim, float64(fx)+0.5, float64(fy), float64(fz)+0.5, DefaultPrimedTNTFuseTicks)
			consumeOne = true
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 10. Shears (Beehive/Bee Nest, Sheep, Mooshroom, Snow Golem, Bogged, Copper Golem, Wolf/Nautilus/HappyGhast equipment).
	case itemID == "minecraft:shears":
		if s.dispenseShears(normDim, cache, fx, fy, fz, facing, rng) {
			damageTool = ShearsMaxDurability
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 10b. Brush (Armadillo -> armadillo_scute, 16 durability wear).
	case itemID == BrushItemID:
		if s.dispenseBrush(normDim, fx, fy, fz, rng) {
			damageTool = BrushMaxDurability
			damageToolWear = ArmadilloBrushWearCost
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 11. Glass Bottle (Water fluid / Beehive honey_level>=5 -> filled bottle; else eject glass_bottle with fail sound).
	case itemID == "minecraft:glass_bottle":
		if filledBottle, filledPot, ok := s.dispenseGlassBottle(normDim, cache, fx, fy, fz); ok {
			replaceWith = &filledBottle
			replacePot = filledPot
		} else {
			single := world.NewNamedItemStack("minecraft:glass_bottle", 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			soundEvent = LevelEventSoundFailDispense
			consumeOne = true
		}

	// 11b. Water Potion Bottle (`dirt` / `coarse_dirt` / `rooted_dirt` -> `mud`, returning `glass_bottle`).
	case itemID == "minecraft:potion" && (potionType == "" || canonicalResourceName(potionType) == PotionWater):
		if s.ConvertDirtToMudWithWaterBottle(nil, normDim, fx, fy, fz) {
			emptyBottle := world.NewNamedItemStack("minecraft:glass_bottle", 1)
			replaceWith = &emptyBottle
		} else {
			single := world.NewNamedItemStack("minecraft:potion", 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 12. Honeycomb (Waxing Copper / Lightning Rod / WAXABLES Blocks; else eject honeycomb).
	case itemID == "minecraft:honeycomb":
		if s.dispenseHoneycombWax(normDim, cache, fx, fy, fz) {
			consumeOne = true
		} else {
			single := world.NewNamedItemStack("minecraft:honeycomb", 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 12b. Glowstone (Charging Respawn Anchor; if non-anchor block in front, eject glowstone).
	case itemID == "minecraft:glowstone":
		frontState := cache.GetBlock(fx, fy, fz)
		if IsRespawnAnchorBlock(frontState) {
			if RespawnAnchorCharges(frontState) < MaxRespawnAnchorCharges {
				if _, ok := s.ChargeRespawnAnchor(nil, normDim, fx, fy, fz); ok {
					consumeOne = true
				} else {
					succeeded = false
					soundEvent = LevelEventSoundFailDispense
					emitSmoke = false
				}
			} else {
				succeeded = false
				soundEvent = LevelEventSoundFailDispense
				emitSmoke = false
			}
		} else {
			single := world.NewNamedItemStack("minecraft:glowstone", 1)
			s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, nil, rng)
			consumeOne = true
		}

	// 12c. Spawn Eggs (`*_spawn_egg`).
	case isDispenserSpawnEgg(itemID):
		if s.dispenseSpawnEgg(normDim, fx, fy, fz, facing, itemID) > 0 {
			consumeOne = true
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 12d. Armor Stand (`minecraft:armor_stand`).
	case itemID == "minecraft:armor_stand":
		if s.dispenseArmorStand(normDim, cache, fx, fy, fz, facing) > 0 {
			consumeOne = true
		} else {
			succeeded = false
			soundEvent = LevelEventSoundFailDispense
			emitSmoke = false
		}

	// 13. Default behavior: eject 1 item into the world.
	default:
		single := world.NewItemStack(item.ResolvedItemID(), 1)
		if single.IsEmpty() {
			single = world.NewNamedItemStack(itemID, 1)
		}
		s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, single, meta, potionType, shulkerData, rng)
		consumeOne = true
	}

	// Apply slot mutations under lock.
	var overflow world.ItemStack
	if consumeOne || replaceWith != nil || damageTool > 0 || unpacked {
		ds.mu.Lock()
		be = s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
		if replaceWith != nil {
			overflow = consumeWithRemainderLocked(be, slot, *replaceWith, replacePot)
		} else if damageTool > 0 {
			damageDispenserToolSlotByAmountLocked(be, slot, damageToolWear, damageTool, ds.rng)
		} else if consumeOne {
			decrementDispenserSlotLocked(be, slot)
		}
		ds.mu.Unlock()
		_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	}
	if !overflow.IsEmpty() {
		s.spawnDispensedItemEntityFull(normDim, x, y, z, facing, overflow, ItemMeta{}, replacePot, nil, rng)
	}

	s.broadcastDispenserEffects(normDim, x, y, z, facing, soundEvent, emitSmoke)
	s.EmitGameEvent(normDim, GameEventBlockActivate, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{})
	s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
	_ = s.SyncDispenserViewers(nil, x, y, z)
	return succeeded
}

// --- Projectile Behaviors ---

func (s *Server) dispenseArrowProjectile(dim string, x, y, z int, facing, itemID, potionType string, rng *rand.Rand) int32 {
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, DispenserDefaultProjectilePower, DispenserDefaultProjectileUncertainty, rng)
	entTypeName := MobTypeArrow
	if itemID == "minecraft:spectral_arrow" {
		entTypeName = EntityTypeSpectralArrow
	}
	entID := s.spawnDispenserProjectileEntity(dim, entTypeName, px, py, pz, vx, vy, vz)
	proj := &DispenserProjectile{
		EntityID:   entID,
		TypeName:   entTypeName,
		Dimension:  dim,
		X:          px,
		Y:          py,
		Z:          pz,
		VX:         vx,
		VY:         vy,
		VZ:         vz,
		PotionType: potionType,
		Spectral:   itemID == "minecraft:spectral_arrow",
		BaseDamage: 2.0,
		MaxTicks:   200,
	}
	if itemID == "minecraft:tipped_arrow" && proj.PotionType == "" {
		proj.PotionType = PotionWater
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.projectiles[entID] = proj
	ds.mu.Unlock()

	// Resolve immediate short-range entity impact in front block (fx, fy, fz) so
	// adjacent entities hit on the dispense tick receive damage & tipped/spectral effects.
	dx, dy, dz := DispenserFacingVector(facing)
	s.resolveImmediateDispenserArrowHit(proj, x+dx, y+dy, z+dz)
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) resolveImmediateDispenserArrowHit(proj *DispenserProjectile, fx, fy, fz int) {
	if s == nil || proj == nil || proj.Impacted {
		return
	}
	// Check players in the front cell.
	for _, sess := range s.playersInBlockBox(proj.Dimension, fx, fy, fz) {
		proj.Impacted = true
		s.DamagePlayerWithArmor(sess, 4.0, "arrow")
		if proj.Spectral {
			s.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectGlowing, 200, 0))
		}
		if proj.PotionType != "" {
			for _, ef := range PotionEffects(proj.PotionType) {
				if def, ok := MobEffectByID(ef.ID); ok && def.Instantaneous {
					s.ApplyPlayerEffectScaled(sess, ef, 1.0)
				} else {
					scaled := ef.Clone()
					scaled.Duration = ef.Duration / 8
					if scaled.Duration < 1 {
						scaled.Duration = 1
					}
					s.ApplyPlayerEffect(sess, scaled)
				}
			}
		}
		return
	}
	// Check mobs in the front cell.
	for _, ent := range s.mobsInBlockBox(proj.Dimension, fx, fy, fz) {
		if ent.ID == proj.EntityID {
			continue
		}
		proj.Impacted = true
		curHP := s.MobHealth(ent.ID)
		if curHP > 0 {
			nextHP := curHP - 4.0
			if nextHP < 0 {
				nextHP = 0
			}
			s.SetMobHealth(ent.ID, nextHP)
		}
		if proj.Spectral {
			s.ApplyEntityEffectScaled(ent.ID, NewStatusEffectInstance(EffectGlowing, 200, 0), 1.0)
		}
		if proj.PotionType != "" {
			for _, ef := range PotionEffects(proj.PotionType) {
				if def, ok := MobEffectByID(ef.ID); ok && def.Instantaneous {
					s.ApplyEntityEffectScaled(ent.ID, ef, 1.0)
				} else {
					s.ApplyEntityEffectScaled(ent.ID, ef, 0.125)
				}
			}
		}
		return
	}
	// Check if the front cell is a decorated pot — arrows shatter it on impact.
	if shattered, _ := s.HitDecoratedPotWithProjectile(proj.Dimension, fx, fy, fz, proj.EntityID); shattered {
		proj.Impacted = true
		return
	}
}

func (s *Server) dispenseThrownProjectile(dim string, x, y, z int, facing, itemID string, rng *rand.Rand) int32 {
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, DispenserDefaultProjectilePower, DispenserDefaultProjectileUncertainty, rng)
	var entID int32
	projTypeName := itemID
	isEggItem := itemID == "minecraft:egg" || itemID == "minecraft:blue_egg" || itemID == "minecraft:brown_egg"
	if isEggItem {
		projTypeName = "minecraft:egg"
	}
	if itemID == WindChargeItemID {
		dx, dy, dz := DispenserFacingVector(facing)
		dirX, dirY, dirZ := float64(dx)*WindChargeFlightSpeed, float64(dy)*WindChargeFlightSpeed, float64(dz)*WindChargeFlightSpeed
		if rng != nil {
			const spreadScale = 0.0172275 * 1.5
			dirX += rng.NormFloat64() * spreadScale
			dirY += rng.NormFloat64() * spreadScale
			dirZ += rng.NormFloat64() * spreadScale
		}
		vx, vy, vz = dirX, dirY, dirZ
		entID, _ = s.SpawnWindCharge(dim, px, py, pz, vx, vy, vz, 0, false)
		s.BroadcastDimensionChunk(dim, int32(x>>4), int32(z>>4), PlaySoundPacketID,
			EncodeSoundPacket(SoundWindChargeThrow, SoundSourceBlocks, px, py, pz, 0.5, 0.5, 0))
	} else {
		entID = s.spawnDispenserProjectileEntity(dim, projTypeName, px, py, pz, vx, vy, vz)
	}
	proj := &DispenserProjectile{
		EntityID:  entID,
		TypeName:  projTypeName,
		Dimension: dim,
		X:         px,
		Y:         py,
		Z:         pz,
		VX:        vx,
		VY:        vy,
		VZ:        vz,
		MaxTicks:  100,
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.projectiles[entID] = proj
	ds.mu.Unlock()

	dx, dy, dz := DispenserFacingVector(facing)
	fx, fy, fz := x+dx, y+dy, z+dz
	if shattered, _ := s.HitDecoratedPotWithProjectile(dim, fx, fy, fz, entID); shattered {
		proj.Impacted = true
	}
	switch {
	case itemID == "minecraft:snowball":
		for _, ent := range s.mobsInBlockBox(dim, fx, fy, fz) {
			if canonicalResourceName(ent.TypeName) == "minecraft:blaze" {
				curHP := s.MobHealth(ent.ID)
				if curHP > 0 {
					s.SetMobHealth(ent.ID, maxFloat32(0, curHP-3.0))
				}
			}
		}
	case isEggItem:
		// Vanilla ThrownEgg.onHit: 1/8 chance to hatch a baby chicken (1/256 for 4).
		if rng != nil && rng.Intn(8) == 0 {
			chicks := 1
			if rng.Intn(32) == 0 {
				chicks = 4
			}
			for i := 0; i < chicks; i++ {
				_, _ = s.SpawnBabyMob(dim, float64(fx)+0.5, float64(fy), float64(fz)+0.5, MobTypeChicken)
			}
		}
	}
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) dispensePotionProjectile(dim string, x, y, z int, facing, itemID, potionType string, rng *rand.Rand) int32 {
	if potionType == "" {
		potionType = PotionWater
	}
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, DispenserPotionProjectilePower, DispenserPotionProjectileUncertainty, rng)
	entID := s.spawnDispenserProjectileEntity(dim, itemID, px, py, pz, vx, vy, vz)

	dx, dy, dz := DispenserFacingVector(facing)
	hitX, hitY, hitZ := float64(x+dx)+0.5, float64(y+dy)+0.5, float64(z+dz)+0.5
	var directHitID int32
	if ents := s.mobsInBlockBox(dim, x+dx, y+dy, z+dz); len(ents) > 0 {
		directHitID = ents[0].ID
	}
	s.broadcastPotionBreakEffect(dim, hitX, hitY, hitZ, potionType)
	if itemID == "minecraft:lingering_potion" {
		s.SpawnLingeringPotionCloud(dim, hitX, float64(y+dy), hitZ, potionType)
	} else {
		s.ApplySplashPotionAt(dim, hitX, hitY, hitZ, potionType, directHitID)
	}
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) dispenseExperienceBottleProjectile(dim string, x, y, z int, facing string, rng *rand.Rand) int32 {
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, DispenserPotionProjectilePower, DispenserPotionProjectileUncertainty, rng)
	entID := s.spawnDispenserProjectileEntity(dim, EntityTypeExperienceBottle, px, py, pz, vx, vy, vz)

	dx, dy, dz := DispenserFacingVector(facing)
	fx, fy, fz := x+dx, y+dy, z+dz
	xp := int32(3)
	if rng != nil {
		xp += int32(rng.Intn(5) + rng.Intn(5))
	} else {
		xp = 7
	}
	s.BroadcastDimensionChunk(dim, int32(fx>>4), int32(fz>>4), PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventParticlesPotionSplash, fx, fy, fz, 0x385DC6, false))
	s.SpawnExperienceOrbsInDimension(dim, float64(fx)+0.5, float64(fy)+0.5, float64(fz)+0.5, xp)
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) dispenseFireworkRocket(dim string, x, y, z int, facing string, fw FireworksComponent, rng *rand.Rand) int32 {
	dx, dy, dz := DispenserFacingVector(facing)
	px := float64(x) + 0.5 + float64(dx)*0.6
	py := float64(y) + 0.5 + float64(dy)*0.6
	pz := float64(z) + 0.5 + float64(dz)*0.6
	vx, vy, vz := DispenserProjectileVelocity(facing, 0.5, 1.0, rng)
	if fw.FlightDuration <= 0 {
		fw.FlightDuration = DefaultFireworkFlightDuration
	}
	entID, _ := s.SpawnFireworkRocket(dim, px, py, pz, vx, vy, vz, fw, nil, nil, true)
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) dispenseFireCharge(dim string, x, y, z int, facing string, fx, fy, fz int, rng *rand.Rand) int32 {
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, 1.0, 2.0, rng)
	entID := s.spawnDispenserProjectileEntity(dim, EntityTypeSmallFireball, px, py, pz, vx, vy, vz)
	proj := &DispenserProjectile{
		EntityID:   entID,
		TypeName:   EntityTypeSmallFireball,
		Dimension:  dim,
		X:          px,
		Y:          py,
		Z:          pz,
		VX:         vx,
		VY:         vy,
		VZ:         vz,
		BaseDamage: 5.0,
		MaxTicks:   200,
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.projectiles[entID] = proj
	ds.mu.Unlock()

	// Vanilla 26.1.2 FireChargeItem implements ProjectileItem: ProjectileDispenseBehavior
	// shoots a SmallFireball (dealing 5.0 fire damage on direct entity impact or shattering
	// a decorated pot, without running flint_and_steel on the front block).
	if players := s.playersInBlockBox(dim, fx, fy, fz); len(players) > 0 {
		proj.Impacted = true
		s.DamagePlayerWithArmor(players[0], 5.0, "fireball")
	} else if mobs := s.mobsInBlockBox(dim, fx, fy, fz); len(mobs) > 0 {
		proj.Impacted = true
		curHP := s.MobHealth(mobs[0].ID)
		if curHP > 0 {
			s.SetMobHealth(mobs[0].ID, maxFloat32(0, curHP-5.0))
		}
	} else if shattered, _ := s.HitDecoratedPotWithProjectile(dim, fx, fy, fz, entID); shattered {
		proj.Impacted = true
	}
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

func (s *Server) spawnDispenserProjectileEntity(dim, typeName string, x, y, z, vx, vy, vz float64) int32 {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	typeID := ResolveEntityTypeID(typeName)
	if typeID < 0 {
		typeID = EntityTypeArrowID
	}
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  canonicalResourceName(typeName),
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		VelocityX: int16(clampDispenserFloat(vx*8000, -32767, 32767)),
		VelocityY: int16(clampDispenserFloat(vy*8000, -32767, 32767)),
		VelocityZ: int16(clampDispenserFloat(vz*8000, -32767, 32767)),
	}
	id := s.entities.Add(ent)
	if spawned := s.entities.Get(id); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, spawned))
	}
	return id
}

// DispenserProjectileByID returns the tracked DispenserProjectile state for entityID.
func (s *Server) DispenserProjectileByID(entityID int32) (DispenserProjectile, bool) {
	if s == nil {
		return DispenserProjectile{}, false
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	p, ok := ds.projectiles[entityID]
	if !ok || p == nil {
		return DispenserProjectile{}, false
	}
	return *p, true
}

func (s *Server) dispenseTridentProjectile(dim string, x, y, z int, facing string, rng *rand.Rand) int32 {
	px, py, pz := DispenserDispensePosition(x, y, z, facing, true)
	vx, vy, vz := DispenserProjectileVelocity(facing, DispenserDefaultProjectilePower, DispenserDefaultProjectileUncertainty, rng)
	entID := s.spawnDispenserProjectileEntity(dim, EntityTypeTrident, px, py, pz, vx, vy, vz)
	proj := &DispenserProjectile{
		EntityID:   entID,
		TypeName:   EntityTypeTrident,
		Dimension:  dim,
		X:          px,
		Y:          py,
		Z:          pz,
		VX:         vx,
		VY:         vy,
		VZ:         vz,
		BaseDamage: 8.0,
		MaxTicks:   200,
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.projectiles[entID] = proj
	ds.mu.Unlock()
	s.EmitGameEvent(dim, GameEventProjectileShoot, px, py, pz, VibrationSource{EntityID: entID})
	return entID
}

// --- Bucket Behaviors (Water, Lava, Powder Snow, Fish Buckets, Empty Bucket) ---

func isFilledDispenserBucket(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case "minecraft:water_bucket", "minecraft:lava_bucket", "minecraft:powder_snow_bucket",
		"minecraft:cod_bucket", "minecraft:salmon_bucket", "minecraft:tropical_fish_bucket",
		"minecraft:pufferfish_bucket", "minecraft:axolotl_bucket", "minecraft:tadpole_bucket":
		return true
	default:
		return false
	}
}

func fishMobForBucket(itemID string) string {
	switch canonicalResourceName(itemID) {
	case "minecraft:cod_bucket":
		return "minecraft:cod"
	case "minecraft:salmon_bucket":
		return "minecraft:salmon"
	case "minecraft:tropical_fish_bucket":
		return "minecraft:tropical_fish"
	case "minecraft:pufferfish_bucket":
		return "minecraft:pufferfish"
	case "minecraft:axolotl_bucket":
		return "minecraft:axolotl"
	case "minecraft:tadpole_bucket":
		return "minecraft:tadpole"
	default:
		return ""
	}
}

func (s *Server) dispenseFilledBucket(dim string, cache *world.Cache, fx, fy, fz int, itemID string) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	targetState := cache.GetBlock(fx, fy, fz)

	switch itemID {
	case "minecraft:lava_bucket":
		if !isDispenserFluidReplaceable(targetState) {
			return false
		}
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateLava)
		return true

	case "minecraft:powder_snow_bucket":
		if !isDispenserFluidReplaceable(targetState) {
			return false
		}
		if st, ok := world.BlockStateByName("minecraft:powder_snow", nil); ok {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, st)
			return true
		}
		return false

	default: // water_bucket and fish/axolotl/tadpole buckets
		placedWater := false
		if world.CanBlockBeWaterlogged(targetState) && !world.IsWaterlogged(targetState) {
			if dim == world.DimensionNether || cache.IsWaterEvaporatingDimension() {
				placedWater = true
			} else if nextSt, ok := world.SetWaterlogged(targetState, true); ok {
				s.setDispenserWorldBlock(dim, cache, fx, fy, fz, nextSt)
				placedWater = true
			}
		} else if isDispenserFluidReplaceable(targetState) {
			if dim == world.DimensionNether || cache.IsWaterEvaporatingDimension() {
				placedWater = true
			} else {
				s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateWater)
				placedWater = true
			}
		}
		if !placedWater {
			return false
		}
		if mobType := fishMobForBucket(itemID); mobType != "" {
			s.spawnBucketAquaticMob(dim, float64(fx)+0.5, float64(fy), float64(fz)+0.5, mobType)
		}
		return true
	}
}

func (s *Server) spawnBucketAquaticMob(dim string, x, y, z float64, mobType string) int32 {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	norm := canonicalResourceName(mobType)
	if id, err := s.SpawnMobInDimension(normDim, x, y, z, norm); err == nil && id > 0 {
		return id
	}
	typeID := ResolveEntityTypeID(norm)
	if typeID < 0 {
		switch norm {
		case "minecraft:axolotl":
			typeID = 8
		case "minecraft:cod":
			typeID = 27
		case "minecraft:pufferfish":
			typeID = 105
		case "minecraft:salmon":
			typeID = 109
		case "minecraft:tadpole":
			typeID = 130
		case "minecraft:tropical_fish":
			typeID = 137
		default:
			typeID = 27
		}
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
	s.SetMobHealth(id, 3.0)
	if spawned := s.entities.Get(id); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, spawned))
	}
	return id
}

func (s *Server) dispenseEmptyBucketScoop(dim string, cache *world.Cache, fx, fy, fz int) (world.ItemStack, bool) {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return world.ItemStack{}, false
	}
	targetState := cache.GetBlock(fx, fy, fz)
	targetName := world.BlockName(targetState)
	props := world.BlockProperties(targetState)

	// Vanilla 26.1.2 DispenseItemBehavior$4: checks `block instanceof BucketPickup`
	// (`LiquidBlock`, `BubbleColumnBlock`, `PowderSnowBlock`, `SimpleWaterloggedBlock`).
	// `AbstractCauldronBlock` does NOT implement `BucketPickup`!
	switch targetName {
	case "minecraft:water":
		if props["level"] == "" || props["level"] == "0" {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
			return world.NewNamedItemStack("minecraft:water_bucket", 1), true
		}
	case "minecraft:bubble_column":
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
		return world.NewNamedItemStack("minecraft:water_bucket", 1), true
	case "minecraft:lava":
		if props["level"] == "" || props["level"] == "0" {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
			return world.NewNamedItemStack("minecraft:lava_bucket", 1), true
		}
	case "minecraft:powder_snow":
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
		return world.NewNamedItemStack("minecraft:powder_snow_bucket", 1), true
	default:
		if props["waterlogged"] == "true" {
			if nextSt, ok := world.WithBlockProperty(targetState, "waterlogged", "false"); ok {
				s.setDispenserWorldBlock(dim, cache, fx, fy, fz, nextSt)
				return world.NewNamedItemStack("minecraft:water_bucket", 1), true
			}
		}
	}
	return world.ItemStack{}, false
}

func isDispenserFluidReplaceable(state uint16) bool {
	if state == world.StateAir {
		return true
	}
	name := world.BlockName(state)
	switch name {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air",
		"minecraft:water", "minecraft:lava",
		"minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern", "minecraft:large_fern",
		"minecraft:dead_bush", "minecraft:fire", "minecraft:soul_fire", "minecraft:snow",
		"minecraft:vine", "minecraft:glow_lichen":
		return true
	default:
		return false
	}
}

func isDispenserAirBlock(state uint16) bool {
	if state == world.StateAir {
		return true
	}
	switch world.BlockName(state) {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
		return true
	default:
		return false
	}
}

func (s *Server) setDispenserWorldBlock(dim string, cache *world.Cache, x, y, z int, nextState uint16) {
	if cache == nil {
		return
	}
	_, res := cache.ApplyBlockWithUpdates(x, y, z, nextState)
	if len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
	}
	s.updateDispenserComparatorsAndBroadcast(dim, x, y, z)
}

// --- Shulker Box Placement ---

func (s *Server) dispensePlaceShulkerBox(
	dim string,
	cache *world.Cache,
	fx, fy, fz int,
	dispenserFacing string,
	itemID string,
	shulkerData *ShulkerBoxItemData,
	fallbackCustomName string,
) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	cur := cache.GetBlock(fx, fy, fz)
	if !isDispenserPlaceReplaceable(cur) {
		return false
	}
	// Vanilla 26.1.2 ShulkerBoxDispenseBehavior:
	//   Direction dir2 = level.isEmptyBlock(frontPos.below()) ? facing : Direction.UP;
	//   new DirectionalPlaceContext(level, frontPos, facing, stack, dir2)
	// ShulkerBoxBlock.getStateForPlacement uses ctx.getClickedFace() == dir2!
	belowEmpty := fy-1 < world.MinY || isDispenserAirBlock(cache.GetBlock(fx, fy-1, fz))
	placeFacing := "up"
	if belowEmpty && dispenserFacing != "" {
		placeFacing = dispenserFacing
	}
	st, ok := world.BlockStateByName(itemID, map[string]string{"facing": placeFacing})
	if !ok {
		st, ok = world.BlockStateByName(itemID, nil)
		if !ok {
			return false
		}
	}
	s.setDispenserWorldBlock(dim, cache, fx, fy, fz, st)
	s.ApplyShulkerBoxItemDataAt(dim, fx, fy, fz, shulkerData, fallbackCustomName)
	return true
}

func isDispenserPlaceReplaceable(state uint16) bool {
	if state == world.StateAir {
		return true
	}
	switch world.BlockName(state) {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air",
		"minecraft:water", "minecraft:lava",
		"minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern", "minecraft:large_fern",
		"minecraft:dead_bush", "minecraft:snow", "minecraft:fire", "minecraft:soul_fire":
		return true
	default:
		return false
	}
}

// --- Flint and Steel & Primed TNT ---

func (s *Server) dispenseFlintAndSteel(dim string, cache *world.Cache, fx, fy, fz int) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	targetState := cache.GetBlock(fx, fy, fz)
	targetName := world.BlockName(targetState)
	props := world.BlockProperties(targetState)

	// 1. Light unlit campfire, soul_campfire, candle, or candle_cake.
	if (targetName == "minecraft:campfire" || targetName == "minecraft:soul_campfire" ||
		strings.HasSuffix(targetName, "_candle") || targetName == "minecraft:candle" ||
		strings.HasSuffix(targetName, "candle_cake")) && props["lit"] == "false" && props["waterlogged"] != "true" {
		if nextSt, ok := world.WithBlockProperty(targetState, "lit", "true"); ok {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, nextSt)
			return true
		}
	}

	// 2. Prime a TNT block.
	if targetName == "minecraft:tnt" {
		if !s.TNTExplodes() {
			return false
		}
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
		s.SpawnPrimedTNT(dim, float64(fx)+0.5, float64(fy), float64(fz)+0.5, DefaultPrimedTNTFuseTicks)
		return true
	}

	// 3. Place fire (or light a Nether portal) ONLY if BaseFireBlock.canBePlacedAt succeeds!
	if isDispenserAirBlock(targetState) {
		if _, lit := s.LightPortalAt(dim, fx, fy, fz); lit {
			return true
		}
		if fireSt, ok := cache.ResolveFireStateForPlacement(fx, fy, fz, 0); ok && fireSt != world.StateAir {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, fireSt)
			return true
		}
	}
	return false
}

// SpawnPrimedTNT spawns a primed `minecraft:tnt` entity at (x, y, z) in dim
// with the given fuse duration in ticks (default 80).
func (s *Server) SpawnPrimedTNT(dim string, x, y, z float64, fuseTicks int) int32 {
	return s.SpawnPrimedTNTWithFuse(dim, x, y, z, fuseTicks, nil)
}

// PrimedTNTByID returns a snapshot of the PrimedTNTState for entityID.
func (s *Server) PrimedTNTByID(entityID int32) (PrimedTNTState, bool) {
	if s == nil {
		return PrimedTNTState{}, false
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	st, ok := ds.primedTNTs[entityID]
	if !ok || st == nil {
		return PrimedTNTState{}, false
	}
	return *st, true
}

// TickPrimedTNT advances all active primed TNT entities by 1 tick and triggers
// their explosion when FuseTicks reaches 0.
func (s *Server) TickPrimedTNT() int {
	if s == nil {
		return 0
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	var exploding []PrimedTNTState
	for id, st := range ds.primedTNTs {
		s.stepPrimedTNTPhysics(st)
		st.FuseTicks--
		if st.FuseTicks <= 0 {
			exploding = append(exploding, *st)
			delete(ds.primedTNTs, id)
		}
	}
	ds.mu.Unlock()

	for _, tnt := range exploding {
		if s.entities != nil {
			s.entities.Remove(tnt.EntityID)
		}
		cx, cz := int32(math.Floor(tnt.X))>>4, int32(math.Floor(tnt.Z))>>4
		s.BroadcastDimensionChunk(tnt.Dimension, cx, cz, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{tnt.EntityID}))
		s.detonatePrimedTNT(tnt)
	}
	return len(exploding)
}

func (s *Server) dispenseGlassBottle(dim string, cache *world.Cache, fx, fy, fz int) (filled world.ItemStack, potionType string, ok bool) {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return world.ItemStack{}, "", false
	}
	targetState := cache.GetBlock(fx, fy, fz)
	targetName := world.BlockName(targetState)
	props := world.BlockProperties(targetState)

	// 1. Beehive / Bee Nest at honey_level == 5 -> honey_bottle + reset honey_level to 0.
	if (targetName == "minecraft:beehive" || targetName == "minecraft:bee_nest") && props["honey_level"] == "5" {
		if nextSt, valid := world.WithBlockProperty(targetState, "honey_level", "0"); valid {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, nextSt)
			return world.NewNamedItemStack("minecraft:honey_bottle", 1), "", true
		}
	}

	// 2. FluidState.is(FluidTags.WATER) (water, bubble_column, underwater plants, waterlogged blocks) -> water potion.
	// Note: `minecraft:water_cauldron` does NOT have a water FluidState in vanilla 26.1.2!
	if hasDispenserWaterFluid(targetState) {
		return world.NewNamedItemStack("minecraft:potion", 1), PotionWater, true
	}

	return world.ItemStack{}, "", false
}

func (s *Server) dispenseHoneycombWax(dim string, cache *world.Cache, fx, fy, fz int) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	targetState := cache.GetBlock(fx, fy, fz)
	if waxedState, ok := WaxedCopperBlockState(targetState); ok {
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, waxedState)
		s.BroadcastDimensionChunk(dim, int32(fx>>4), int32(fz>>4), PlayLevelEventCB,
			EncodeLevelEventPacket(LevelEventParticlesWaxOn, fx, fy, fz, 0, false))
		return true
	}
	return false
}

// WaxedCopperBlockState returns the waxed counterpart block state for an
// unwaxed block in `HoneycombItem.WAXABLES` (all copper variants plus
// `lightning_rod` variants), preserving all block properties.
func WaxedCopperBlockState(state uint16) (uint16, bool) {
	if state == world.StateAir {
		return 0, false
	}
	name := world.BlockName(state)
	if !strings.HasPrefix(name, "minecraft:") {
		return 0, false
	}
	short := strings.TrimPrefix(name, "minecraft:")
	if strings.HasPrefix(short, "waxed_") {
		return 0, false
	}
	waxedName := "minecraft:waxed_" + short
	props := world.BlockProperties(state)
	waxedState, ok := world.BlockStateByName(waxedName, props)
	if !ok || waxedState == world.StateAir {
		return 0, false
	}
	return waxedState, true
}
