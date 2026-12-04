package server

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- 4. Snow Golem (`minecraft:snow_golem`) 26.1.2 Polish ---

// EncodeSnowGolemDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// setting `SnowGolem.DATA_PUMPKIN_ID` (index 16, BYTE serializer 0: `0x10` = has pumpkin).
func EncodeSnowGolemDataPacket(entityID int32, hasPumpkin bool) []byte {
	var flags byte
	if hasPumpkin {
		flags |= SnowGolemPumpkinFlag
	}
	w := protocol.NewWriter(8)
	w.VarInt(entityID)
	w.Byte(EntityDataSnowGolemPumpkinID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeSnowGolemDataPacket decodes a ClientboundSetEntityDataPacket payload
// produced by EncodeSnowGolemDataPacket.
func DecodeSnowGolemDataPacket(r *protocol.Reader) (entityID int32, hasPumpkin bool, err error) {
	if r == nil {
		return 0, false, errors.New("nil reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	if idx != EntityDataSnowGolemPumpkinID {
		return 0, false, errors.New("unexpected snow golem data accessor index")
	}
	ser, err := r.VarInt()
	if err != nil {
		return 0, false, err
	}
	if ser != EntityDataSerializerByte {
		return 0, false, errors.New("unexpected snow golem data serializer")
	}
	flags, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	if term != 0xFF {
		return 0, false, errors.New("missing 0xFF entity data terminator")
	}
	return entityID, (flags & SnowGolemPumpkinFlag) != 0, nil
}

func (s *Server) ensureSnowGolemState(entityID int32, dim string) *SnowGolemRuntimeState {
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	defer bt.mu.Unlock()
	st := bt.snowGolems[entityID]
	if st == nil {
		st = &SnowGolemRuntimeState{
			EntityID:   entityID,
			Dimension:  world.NormalizeDimension(dim),
			HasPumpkin: true,
		}
		bt.snowGolems[entityID] = st
	}
	return st
}

// HasSnowGolemPumpkin reports whether the `minecraft:snow_golem` with entityID
// still wears its carved pumpkin head (`DEFAULT_PUMPKIN = true`).
func (s *Server) HasSnowGolemPumpkin(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSnowGolem {
		return false
	}
	st := s.ensureSnowGolemState(entityID, ent.EffectiveDimension())
	bt := s.batNautilusTracker()
	bt.mu.RLock()
	defer bt.mu.RUnlock()
	return st.HasPumpkin
}

// SetSnowGolemPumpkin sets whether the Snow Golem wears its carved pumpkin and
// broadcasts `EncodeSnowGolemDataPacket`.
func (s *Server) SetSnowGolemPumpkin(entityID int32, hasPumpkin bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSnowGolem {
		return false
	}
	st := s.ensureSnowGolemState(entityID, ent.EffectiveDimension())
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	st.HasPumpkin = hasPumpkin
	bt.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSnowGolemDataPacket(entityID, hasPumpkin))
	return true
}

// InteractWithSnowGolem handles shearing a `minecraft:snow_golem` with `minecraft:shears`
// (`SnowGolem.mobInteract` & `SnowGolem.shear` in 26.1.2.jar):
//   - Requires `HasSnowGolemPumpkin(entityID) == true` and held `minecraft:shears`
//   - Removes pumpkin (`SetSnowGolemPumpkin(entityID, false)`)
//   - Plays `minecraft:entity.snow_golem.shear`
//   - Drops 1 `minecraft:carved_pumpkin` item entity (`loot_table/shearing/snow_golem.json`)
//   - Damages held shears by 1 in survival.
func (s *Server) InteractWithSnowGolem(session *PlayerSession, entityID int32) (sheared bool, dropped world.ItemStack) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, world.ItemStack{}
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, world.ItemStack{}
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSnowGolem {
		return false, world.ItemStack{}
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, world.ItemStack{}
	}
	held := session.HeldItem()
	if held.IsEmpty() || canonicalResourceName(held.ResolvedID()) != "minecraft:shears" {
		return false, world.ItemStack{}
	}
	if !s.HasSnowGolemPumpkin(entityID) {
		return false, world.ItemStack{}
	}
	s.SetSnowGolemPumpkin(entityID, false)
	dropped = world.NewNamedItemStack("minecraft:carved_pumpkin", 1)
	if !dropped.IsEmpty() {
		s.SpawnItemEntityInDimension(ent.EffectiveDimension(), ent.X, ent.Y+1.2, ent.Z, dropped)
	}
	s.DamageHeldItem(session, 1)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundSnowGolemShear, SoundSourcePlayers, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true, dropped
}

// ShouldSnowGolemMeltAt reports whether a Snow Golem at (dimension, biomeTemp, inWaterOrRain)
// takes melting heat damage (`EnvironmentAttributes.SNOW_GOLEM_MELTS`: Nether or `biomeTemp > 1.0`)
// or water-sensitivity damage (`isSensitiveToWater() == true`).
func ShouldSnowGolemMeltAt(dimension string, biomeTemp float32, inWaterOrRain bool) (meltFromHeat bool, hurtFromWater bool) {
	normDim := world.NormalizeDimension(dimension)
	if normDim == world.DimensionNether || biomeTemp > 1.0 {
		meltFromHeat = true
	}
	if inWaterOrRain {
		hurtFromWater = true
	}
	return meltFromHeat, hurtFromWater
}

// SnowballDamageAgainstMob returns the vanilla 26.1.2 damage dealt by a thrown
// snowball to targetMobType (`3.0` to `minecraft:blaze`, `0.0` to all other mobs).
func SnowballDamageAgainstMob(targetMobType string) float32 {
	if canonicalResourceName(targetMobType) == MobTypeBlaze {
		return SnowballBlazeDamage
	}
	return 0.0
}

// RollSnowGolemDeathLoot2612 rolls the vanilla 26.1.2 death loot for `minecraft:snow_golem`
// (`data/minecraft/loot_table/entities/snow_golem.json`: `0..15` `minecraft:snowball`).
func RollSnowGolemDeathLoot2612(rng *rand.Rand) []world.ItemStack {
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	count := int32(rng.Intn(16)) // 0..15
	if count <= 0 {
		return nil
	}
	if stack := world.NewNamedItemStack("minecraft:snowball", count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}

// TickSnowGolems steps all `minecraft:snow_golem` entities:
//   - Applies 1.0 damage when in water/rain or in a warm dimension/biome (`Nether`).
//   - Places `minecraft:snow` layers at the golem's 4 footprint corners on solid ground.
//   - Fires snowballs every 20 ticks at the nearest targetable hostile mob within 10 blocks
//     (dealing 3.0 damage to `minecraft:blaze` and 0.0 damage to other mobs).
func (s *Server) TickSnowGolems(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	all := s.entities.AppendAll(nil)
	var snowGolems []world.Entity
	var hostiles []world.Entity
	for i := range all {
		tName := canonicalResourceName(all[i].TypeName)
		if tName == MobTypeSnowGolem {
			snowGolems = append(snowGolems, all[i])
		} else if IsIronGolemTargetableHostile(tName) || tName == MobTypeCreeper {
			hostiles = append(hostiles, all[i])
		}
	}
	if len(snowGolems) == 0 {
		return
	}

	snowLayerState, hasSnowLayer := world.BlockStateIDByProperties("minecraft:snow", map[string]string{"layers": "1"})
	if !hasSnowLayer {
		snowLayerState, hasSnowLayer = world.BlockStateIDByProperties("minecraft:snow", nil)
	}

	bt := s.batNautilusTracker()
	for i := range snowGolems {
		golem := &snowGolems[i]
		dim := golem.EffectiveDimension()
		cache := s.DimensionChunks(dim)
		bx, by, bz := int(math.Floor(golem.X)), int(math.Floor(golem.Y)), int(math.Floor(golem.Z))

		inWater := false
		if cache != nil && by >= world.MinY && by < world.MinY+world.WorldHeight {
			if cache.FluidHeightAt(bx, by, bz) > 0 || cache.GetBlock(bx, by, bz) == world.StateWater {
				inWater = true
			}
		}
		meltHeat, hurtWater := ShouldSnowGolemMeltAt(dim, 0.5, inWater)
		if meltHeat || hurtWater {
			if s.applyDamageToMob(golem, SnowGolemMeltDamage, nil, 0, false, false) {
				continue
			}
		}

		// Place snow trail at the 4 footprint corners (`SnowGolem.aiStep` lines 85..221).
		if !meltHeat && hasSnowLayer && cache != nil && s.CreeperBlockGriefing() {
			for corner := 0; corner < 4; corner++ {
				cx := int(math.Floor(golem.X + float64((corner%2)*2-1)*0.25))
				cy := int(math.Floor(golem.Y))
				cz := int(math.Floor(golem.Z + float64(((corner/2)%2)*2-1)*0.25))
				if cy <= world.MinY || cy >= world.MinY+world.WorldHeight {
					continue
				}
				if cache.GetBlock(cx, cy, cz) == world.StateAir {
					below := cache.GetBlock(cx, cy-1, cz)
					if !isPassableBlock(below) && below != world.StateWater {
						cache.SetBlock(cx, cy, cz, snowLayerState)
					}
				}
			}
		}

		st := s.ensureSnowGolemState(golem.ID, dim)
		bt.mu.Lock()
		if st.ShootCooldown > 0 {
			st.ShootCooldown--
		}
		cd := st.ShootCooldown
		bt.mu.Unlock()

		if cd > 0 {
			continue
		}

		// Find nearest Enemy within 10 blocks (`RangedAttackGoal(this, 1.25, 20, 10.0F)`).
		bestDistSq := SnowGolemShootRange * SnowGolemShootRange
		var target *world.Entity
		for j := range hostiles {
			h := &hostiles[j]
			if h.EffectiveDimension() != dim {
				continue
			}
			dx := h.X - golem.X
			dy := h.Y - golem.Y
			dz := h.Z - golem.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= bestDistSq {
				bestDistSq = dSq
				target = h
			}
		}
		if target != nil {
			bt.mu.Lock()
			st.ShootCooldown = SnowGolemShootCooldownTicks
			bt.mu.Unlock()

			cp := golem.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundSnowGolemShoot, SoundSourceNeutral, golem.X, golem.Y, golem.Z, 1.0, 1.0, 0))
			dmg := SnowballDamageAgainstMob(target.TypeName)
			if dmg > 0 {
				s.applyDamageToMob(target, dmg, nil, 0.2, false, false)
			}
		}
	}
}

// --- 5. Copper Golem (`minecraft:copper_golem`) 26.1.2 SynchedEntityData, Waxing, Scraping & Lightning ---

// EncodeCopperGolemEntityDataPacket2612 encodes a ClientboundSetEntityDataPacket (0x63)
// for `minecraft:copper_golem`:
//   - index 16 (`DATA_WEATHER_STATE`, serializer 38 `WEATHERING_COPPER_STATE`: `0..3`)
//   - index 17 (`COPPER_GOLEM_STATE`, serializer 37 `COPPER_GOLEM_STATE`: `0..4`)
func EncodeCopperGolemEntityDataPacket2612(entityID int32, weatherState world.CopperOxidationStage, golemState int32) []byte {
	if weatherState < world.CopperStageUnaffected || weatherState > world.CopperStageOxidized {
		weatherState = world.CopperStageUnaffected
	}
	if golemState < CopperGolemBehaviorStateIdle || golemState > CopperGolemBehaviorStateDroppingNoItem {
		golemState = CopperGolemBehaviorStateIdle
	}
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataCopperGolemWeatherStateID)
	w.VarInt(EntityDataSerializerWeatheringCopperState)
	w.VarInt(int32(weatherState))

	w.Byte(EntityDataCopperGolemStateID)
	w.VarInt(EntityDataSerializerCopperGolemState)
	w.VarInt(golemState)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeCopperGolemEntityDataPacket2612 decodes a ClientboundSetEntityDataPacket payload
// produced by EncodeCopperGolemEntityDataPacket2612.
func DecodeCopperGolemEntityDataPacket2612(r *protocol.Reader) (entityID int32, weatherState world.CopperOxidationStage, golemState int32, err error) {
	if r == nil {
		return 0, 0, 0, errors.New("nil reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, err
		}
		if idx == 0xFF {
			return entityID, weatherState, golemState, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, 0, err
		}
		switch idx {
		case EntityDataCopperGolemWeatherStateID:
			if ser != EntityDataSerializerWeatheringCopperState {
				return 0, 0, 0, errors.New("unexpected copper golem weather state serializer")
			}
			v, err := r.VarInt()
			if err != nil {
				return 0, 0, 0, err
			}
			weatherState = world.CopperOxidationStage(v)
		case EntityDataCopperGolemStateID:
			if ser != EntityDataSerializerCopperGolemState {
				return 0, 0, 0, errors.New("unexpected copper golem state serializer")
			}
			golemState, err = r.VarInt()
			if err != nil {
				return 0, 0, 0, err
			}
		default:
			return 0, 0, 0, errors.New("unexpected entity data index in copper golem packet")
		}
	}
}

func (s *Server) ensureCopperGolemExtra(entityID int32) *CopperGolemExtraState {
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	defer bt.mu.Unlock()
	ex := bt.copperExtra[entityID]
	if ex == nil {
		ex = &CopperGolemExtraState{BehaviorState: CopperGolemBehaviorStateIdle}
		bt.copperExtra[entityID] = ex
	}
	return ex
}

// SetCopperGolemBehaviorState sets the 26.1.2 `CopperGolemState` (`0=IDLE`, `1=GETTING_ITEM`,
// `2=GETTING_NO_ITEM`, `3=DROPPING_ITEM`, `4=DROPPING_NO_ITEM`) and broadcasts `PlaySetEntityDataCB`.
func (s *Server) SetCopperGolemBehaviorState(entityID int32, behaviorState int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCopperGolem {
		return false
	}
	st, ok := s.GetCopperGolemState(entityID)
	if !ok {
		return false
	}
	ex := s.ensureCopperGolemExtra(entityID)
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	ex.BehaviorState = behaviorState
	bt.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeCopperGolemEntityDataPacket2612(entityID, st.OxidationStage, behaviorState))
	return true
}

// SetCopperGolemAntennaItem sets or clears the shearable antenna item (`EQUIPMENT_SLOT_ANTENNA`,
// e.g. `minecraft:poppy` placed by an Iron Golem) on a Copper Golem.
func (s *Server) SetCopperGolemAntennaItem(entityID int32, stack world.ItemStack) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCopperGolem {
		return false
	}
	ex := s.ensureCopperGolemExtra(entityID)
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	ex.AntennaItem = stack
	bt.mu.Unlock()
	return true
}

// SetCopperGolemMainHandItem sets or clears the item carried in the Copper Golem's main hand.
func (s *Server) SetCopperGolemMainHandItem(entityID int32, stack world.ItemStack) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCopperGolem {
		return false
	}
	ex := s.ensureCopperGolemExtra(entityID)
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	ex.MainHandItem = stack
	bt.mu.Unlock()
	return true
}

func isAxeItemID(itemName string) bool {
	switch canonicalResourceName(itemName) {
	case "minecraft:wooden_axe",
		"minecraft:stone_axe",
		"minecraft:copper_axe",
		"minecraft:iron_axe",
		"minecraft:golden_axe",
		"minecraft:diamond_axe",
		"minecraft:netherite_axe":
		return true
	default:
		return strings.HasSuffix(canonicalResourceName(itemName), "_axe")
	}
}

// InteractWithCopperGolem2612 implements `CopperGolem.mobInteract` from 26.1.2.jar:
//  1. Empty hand when Copper Golem is holding an item -> throws held item to player (`"drop_held_item"`).
//  2. `minecraft:shears` when Copper Golem has an antenna item (`#minecraft:shearable_from_copper_golem`)
//     -> shears antenna item, plays `entity.copper_golem.shear`, damages shears by 1 (`"shear_antenna"`).
//  3. `minecraft:honeycomb` when not waxed -> sets `Waxed = true` (`nextWeatheringTick = -2L`),
//     consumes 1 honeycomb in survival, plays `item.honeycomb.wax_on` (`"wax_on"`).
//  4. Axe (`#minecraft:axes`) when waxed -> sets `Waxed = false` (`nextWeatheringTick = -1L`),
//     plays `item.axe.wax_off`, damages axe by 1 (`"wax_off"`).
//  5. Axe (`#minecraft:axes`) when not waxed and `OxidationStage > CopperStageUnaffected` ->
//     decrements `OxidationStage` by 1 stage, resets `OxidationTicks = 0`, broadcasts
//     `EncodeCopperGolemEntityDataPacket2612`, plays `item.axe.scrape`, damages axe by 1 (`"scrape"`).
func (s *Server) InteractWithCopperGolem2612(session *PlayerSession, entityID int32) (action string, handled bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return "", false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return "", false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCopperGolem {
		return "", false
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return "", false
	}

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	held := session.HeldItem()
	ex := s.ensureCopperGolemExtra(entityID)
	bt := s.batNautilusTracker()

	// 1. Empty hand -> drop Copper Golem's held item if non-empty.
	if held.IsEmpty() {
		bt.mu.Lock()
		carried := ex.MainHandItem
		if !carried.IsEmpty() {
			ex.MainHandItem = world.ItemStack{}
		}
		bt.mu.Unlock()
		if !carried.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, carried)
			return "drop_held_item", true
		}
		return "", false
	}

	heldID := canonicalResourceName(held.ResolvedID())

	// 2. Shears -> shear antenna item (`EQUIPMENT_SLOT_ANTENNA`).
	if heldID == "minecraft:shears" {
		bt.mu.Lock()
		ant := ex.AntennaItem
		if !ant.IsEmpty() {
			ex.AntennaItem = world.ItemStack{}
		}
		bt.mu.Unlock()
		if !ant.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+1.5, ent.Z, ant)
			s.DamageHeldItem(session, 1)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundCopperGolemShear, SoundSourcePlayers, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			return "shear_antenna", true
		}
	}

	mgr := s.copperGolemMgr()
	mgr.mu.Lock()
	st := mgr.golems[entityID]
	if st == nil {
		st = &CopperGolemState{
			EntityID:       entityID,
			Dimension:      dim,
			OxidationStage: world.CopperStageUnaffected,
			Pose:           "standing",
			Facing:         "north",
		}
		mgr.golems[entityID] = st
	}

	// 3. Honeycomb -> wax an unwaxed Copper Golem (`nextWeatheringTick = -2L`).
	if heldID == "minecraft:honeycomb" && !st.Waxed {
		st.Waxed = true
		mgr.mu.Unlock()
		consumeOneHeldItemInSurvival(session)
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundHoneycombWaxOn, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return "wax_on", true
	}

	// 4. Axe -> remove wax if waxed (`levelEvent 3004`).
	if isAxeItemID(heldID) && st.Waxed {
		st.Waxed = false
		st.OxidationTicks = 0
		mgr.mu.Unlock()
		s.DamageHeldItem(session, 1)
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundAxeWaxOff, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return "wax_off", true
	}

	// 5. Axe -> scrape 1 oxidation stage if unwaxed and oxidized (`levelEvent 3005`).
	if isAxeItemID(heldID) && !st.Waxed && st.OxidationStage > world.CopperStageUnaffected {
		st.OxidationStage--
		st.OxidationTicks = 0
		newStage := st.OxidationStage
		mgr.mu.Unlock()

		bt.mu.RLock()
		beh := ex.BehaviorState
		bt.mu.RUnlock()

		s.DamageHeldItem(session, 1)
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeCopperGolemEntityDataPacket2612(entityID, newStage, beh))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundAxeScrape, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return "scrape", true
	}
	mgr.mu.Unlock()
	return "", false
}

// OnCopperGolemStruckByLightning implements `CopperGolem.thunderHit` from 26.1.2.jar:
// when a Copper Golem is struck by a lightning bolt, if its `OxidationStage` is greater
// than `CopperStageUnaffected`, it steps back one oxidation stage (`weatherState.previous()`)
// and resets its weathering timer.
func (s *Server) OnCopperGolemStruckByLightning(entityID int32) (newStage world.CopperOxidationStage, deoxidized bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return world.CopperStageUnaffected, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCopperGolem {
		return world.CopperStageUnaffected, false
	}
	mgr := s.copperGolemMgr()
	mgr.mu.Lock()
	st := mgr.golems[entityID]
	if st == nil || st.OxidationStage <= world.CopperStageUnaffected {
		var cur world.CopperOxidationStage
		if st != nil {
			cur = st.OxidationStage
		}
		mgr.mu.Unlock()
		return cur, false
	}
	st.OxidationStage--
	st.OxidationTicks = 0
	newStage = st.OxidationStage
	mgr.mu.Unlock()

	ex := s.ensureCopperGolemExtra(entityID)
	bt := s.batNautilusTracker()
	bt.mu.RLock()
	beh := ex.BehaviorState
	bt.mu.RUnlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeCopperGolemEntityDataPacket2612(entityID, newStage, beh))
	return newStage, true
}
