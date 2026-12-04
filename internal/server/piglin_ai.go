// Piglin repellents, hoglin hunting, baby mounting, damage/death
// hooks, Zombified Piglin death loot, and per-tick AI.
package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// IsPiglinRepellentBlock reports whether blockName repels standard Piglins in
// vanilla 26.1.2 (`#minecraft:piglin_repellents`: `soul_fire`, `soul_torch`,
// `soul_wall_torch`, `soul_lantern`, `soul_campfire`).
func IsPiglinRepellentBlock(blockName string) bool {
	switch canonicalResourceName(blockName) {
	case "minecraft:soul_fire", "minecraft:soul_torch", "minecraft:soul_wall_torch",
		"minecraft:soul_lantern", "minecraft:soul_campfire":
		return true
	default:
		return false
	}
}

// HasPiglinRepellentNear checks whether any valid `#minecraft:piglin_repellents`
// block (`BlockPos.findClosestMatch(..., radius, 4, isValidRepellent)`: `soul_fire`,
// `soul_torch`, `soul_wall_torch`, `soul_lantern`, or lit `soul_campfire[lit=true]`)
// or any `minecraft:zombified_piglin` / `minecraft:zoglin` entity is near (x, y, z).
func (s *Server) HasPiglinRepellentNear(dimension string, x, y, z float64, radius int) (rx, ry, rz float64, found bool) {
	if s == nil {
		return 0, 0, 0, false
	}
	if radius <= 0 {
		radius = PiglinRepellentRadius
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	bestDistSq := 1e18

	if cache != nil {
		cx, cy, cz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
		for dy := -PiglinRepellentRangeV2612; dy <= PiglinRepellentRangeV2612; dy++ {
			by := cy + dy
			if by < world.MinY || by >= world.MinY+world.WorldHeight {
				continue
			}
			for dx := -radius; dx <= radius; dx++ {
				bx := cx + dx
				for dz := -radius; dz <= radius; dz++ {
					bz := cz + dz
					if !IsValidPiglinRepellentState2612(cache.GetBlock(bx, by, bz)) {
						continue
					}
					fx, fy, fz := float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
					dSq := (fx-x)*(fx-x) + (fy-y)*(fy-y) + (fz-z)*(fz-z)
					if dSq < bestDistSq {
						bestDistSq = dSq
						rx, ry, rz = fx, fy, fz
						found = true
					}
				}
			}
		}
	}

	if s.entities != nil {
		allEnts := s.entities.AppendAll(nil)
		entRadius := float64(radius)
		if radius == PiglinRepellentRadius {
			entRadius = PiglinZombifiedAvoidDist2612 // `PiglinAi.isNearZombified`: 6.0 blocks
		}
		maxDistSq := entRadius * entRadius
		for i := range allEnts {
			ent := &allEnts[i]
			if ent.EffectiveDimension() != normDim {
				continue
			}
			tName := canonicalResourceName(ent.TypeName)
			if tName != MobTypeZombifiedPiglin && tName != MobTypeZoglin {
				continue
			}
			dSq := (ent.X-x)*(ent.X-x) + (ent.Y-y)*(ent.Y-y) + (ent.Z-z)*(ent.Z-z)
			if dSq <= maxDistSq && dSq < bestDistSq {
				bestDistSq = dSq
				rx, ry, rz = ent.X, ent.Y, ent.Z
				found = true
			}
		}
	}
	return rx, ry, rz, found
}

// OnZombifiedPiglinDamaged provokes the attacked `minecraft:zombified_piglin`
// and alerts all `minecraft:zombified_piglin` within 32 blocks in the same
// dimension to attack `attacker` for 400..800 ticks (`SoundZombifiedPiglinAngry`).
func (s *Server) OnZombifiedPiglinDamaged(entityID int32, attacker *PlayerSession, attackerMobID int32) int {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0
	}
	dim := ent.EffectiveDimension()
	const maxDistSq = ZombifiedPiglinAlertRange * ZombifiedPiglinAlertRange

	allEnts := s.entities.AppendAll(nil)
	nm := s.netherMobs()
	nm.mu.Lock()
	alerted := 0
	for i := range allEnts {
		other := &allEnts[i]
		if other.EffectiveDimension() != dim || canonicalResourceName(other.TypeName) != MobTypeZombifiedPiglin {
			continue
		}
		dx := other.X - ent.X
		dy := other.Y - ent.Y
		dz := other.Z - ent.Z
		if dx*dx+dy*dy+dz*dz > maxDistSq {
			continue
		}
		zp, ok := nm.zombifiedPiglins[other.ID]
		if !ok || zp == nil {
			zp = &ZombifiedPiglinState{
				EntityID:     other.ID,
				Dimension:    dim,
				MainHandItem: world.NewNamedItemStack("minecraft:golden_sword", 1),
			}
			nm.zombifiedPiglins[other.ID] = zp
		}
		zp.AngerTarget = attacker
		zp.AngerMobID = attackerMobID
		zp.AngerTicks = ZombifiedPiglinAngerMinTicks
		alerted++
	}
	nm.mu.Unlock()

	if alerted > 0 {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundZombifiedPiglinAngry, SoundSourceHostile, ent.X, ent.Y, ent.Z, 2.0, 1.0, 0))
	}
	return alerted
}

// TryPiglinStartHoglinHunt checks whether the adult `minecraft:piglin` with
// `piglinID` can initiate a hunt against a nearby adult `minecraft:hoglin`
// within 16 blocks:
//   - If adult Hoglins outnumber adult Piglins within 16 blocks, the Piglin
//     retreats (`Retreating = true`, `SoundPiglinRetreat`).
//   - Otherwise (`adultPiglins >= adultHoglins`), all nearby adult Piglins
//     within 16 blocks join the hunt against the nearest adult Hoglin!
func (s *Server) TryPiglinStartHoglinHunt(piglinID int32) (targetHoglinID int32, started bool) {
	if s == nil || s.entities == nil || piglinID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(piglinID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return 0, false
	}
	ps, ok := s.GetPiglinState(piglinID)
	if !ok || ps.Baby || ps.CannotHunt || ps.HuntCooldownTicks > 0 || ps.Bartering || ps.AdmireTicks > 0 {
		return 0, false
	}

	dim := ent.EffectiveDimension()
	const maxDistSq = PiglinAggroRange * PiglinAggroRange

	var (
		adultPiglins []int32
		adultHoglins []int32
		bestHoglinID int32
		bestDistSq   = maxDistSq + 1.0
	)
	nm := s.netherMobs()
	nm.mu.RLock()
	for id, p := range nm.piglins {
		if p == nil || p.Baby || s.IsMobBaby(id) || p.TypeName != MobTypePiglin {
			continue
		}
		oEnt := s.entities.Get(id)
		if oEnt == nil || oEnt.EffectiveDimension() != dim {
			continue
		}
		dx := oEnt.X - ent.X
		dy := oEnt.Y - ent.Y
		dz := oEnt.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= maxDistSq {
			adultPiglins = append(adultPiglins, id)
		}
	}
	for id, h := range nm.hoglins {
		if h == nil || h.Baby || s.IsMobBaby(id) || h.CannotBeHunted || h.TypeName != MobTypeHoglin {
			continue
		}
		hEnt := s.entities.Get(id)
		if hEnt == nil || hEnt.EffectiveDimension() != dim {
			continue
		}
		dx := hEnt.X - ent.X
		dy := hEnt.Y - ent.Y
		dz := hEnt.Z - ent.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq {
			adultHoglins = append(adultHoglins, id)
			if dSq < bestDistSq {
				bestDistSq = dSq
				bestHoglinID = id
			}
		}
	}
	nm.mu.RUnlock()

	if bestHoglinID == 0 {
		return 0, false
	}
	cp := ent.ChunkPos()
	if len(adultHoglins) > len(adultPiglins) {
		nm.mu.Lock()
		if cur, ok := nm.piglins[piglinID]; ok && cur != nil {
			cur.Retreating = true
			cur.HuntCooldownTicks = 200
		}
		nm.mu.Unlock()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundPiglinRetreat, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return 0, false
	}

	nm.mu.Lock()
	for _, pid := range adultPiglins {
		if cur, ok := nm.piglins[pid]; ok && cur != nil && !cur.CannotHunt {
			cur.AngerMobID = bestHoglinID
			cur.AngerTicks = PiglinAngerDurationTicks
			cur.HuntCooldownTicks = PiglinHuntCooldownTicks
			cur.Retreating = false
		}
	}
	nm.mu.Unlock()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundPiglinAngry, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return bestHoglinID, true
}

// TryBabyPiglinMountBabyHoglin mounts a baby `minecraft:piglin` onto a nearby
// baby `minecraft:hoglin` within 8 blocks (up to 3 stacked baby piglin riders).
func (s *Server) TryBabyPiglinMountBabyHoglin(babyPiglinID int32) (hoglinID int32, mounted bool) {
	if s == nil || s.entities == nil || babyPiglinID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(babyPiglinID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return 0, false
	}
	ps, ok := s.GetPiglinState(babyPiglinID)
	if !ok || (!ps.Baby && !s.IsMobBaby(babyPiglinID)) || ps.MountEntityID > 0 || s.EntityMountedVehicle(babyPiglinID) > 0 {
		return 0, false
	}
	dim := ent.EffectiveDimension()
	nm := s.netherMobs()
	nm.mu.RLock()
	var candidateHoglinID int32
	bestDistSq := 64.0
	for id, hs := range nm.hoglins {
		if hs == nil || (!hs.Baby && !s.IsMobBaby(id)) || hs.TypeName != MobTypeHoglin {
			continue
		}
		hEnt := s.entities.Get(id)
		if hEnt == nil || hEnt.EffectiveDimension() != dim {
			continue
		}
		dx := hEnt.X - ent.X
		dy := hEnt.Y - ent.Y
		dz := hEnt.Z - ent.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= bestDistSq && len(hs.RiderEntityIDs) < 3 {
			bestDistSq = dSq
			candidateHoglinID = id
		}
	}
	nm.mu.RUnlock()

	if candidateHoglinID <= 0 {
		return 0, false
	}
	hEnt := s.entities.Get(candidateHoglinID)
	if hEnt == nil {
		return 0, false
	}

	nm.mu.Lock()
	hs := nm.hoglins[candidateHoglinID]
	curPS := nm.piglins[babyPiglinID]
	if hs == nil || curPS == nil || len(hs.RiderEntityIDs) >= 3 || curPS.MountEntityID > 0 {
		nm.mu.Unlock()
		return 0, false
	}
	hs.RiderEntityIDs = append(hs.RiderEntityIDs, babyPiglinID)
	curPS.MountEntityID = candidateHoglinID
	ridersCopy := make([]int32, len(hs.RiderEntityIDs))
	copy(ridersCopy, hs.RiderEntityIDs)
	nm.mu.Unlock()

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.byPassengerEntity[babyPiglinID] = candidateHoglinID
	mgr.mu.Unlock()

	s.entities.Update(babyPiglinID, func(e *world.Entity) {
		e.X = hEnt.X
		e.Y = hEnt.Y + 0.75
		e.Z = hEnt.Z
	})
	cp := hEnt.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetPassengersCB,
		EncodeSetPassengersPacket(candidateHoglinID, ridersCopy))
	return candidateHoglinID, true
}

// OnPiglinOrBruteDamaged implements `PiglinAi.wasHurtBy` / `PiglinBruteAi.wasHurtBy`:
//   - Cancels admiring/dancing on the hurt Piglin (`stopHoldingOffHandItem(false)`),
//     sets `ADMIRING_DISABLED = 400` ticks when hurt by a player, and makes baby
//     Piglins flee for `100` ticks;
//   - Alerts nearby adult Piglins and Piglin Brutes within 16 blocks (`600` ticks anger).
func (s *Server) OnPiglinOrBruteDamaged(entityID int32, attacker *PlayerSession, attackerMobID int32) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	dim := ent.EffectiveDimension()
	const maxDistSq = PiglinAggroRange * PiglinAggroRange
	_ = s.ensurePiglinState(entityID)

	var clearOffhandMain world.ItemStack
	broadcastClearOffhand := false

	nm := s.netherMobs()
	nm.mu.Lock()
	if selfPS, ok := nm.piglins[entityID]; ok && selfPS != nil && selfPS.TypeName == MobTypePiglin {
		if !selfPS.OffHandItem.IsEmpty() {
			offID := canonicalResourceName(selfPS.OffHandItem.ResolvedID())
			if !selfPS.Baby && offID != "minecraft:gold_ingot" && len(selfPS.Inventory) < PiglinInventorySlots {
				selfPS.Inventory = append(selfPS.Inventory, selfPS.OffHandItem)
			}
			selfPS.OffHandItem = world.ItemStack{}
			clearOffhandMain = selfPS.MainHandItem
			broadcastClearOffhand = true
		}
		selfPS.AdmireTicks = 0
		selfPS.Bartering = false
		selfPS.BarterPlayer = nil
		selfPS.Dancing = false
		selfPS.DanceTicks = 0
		if attacker != nil {
			selfPS.AdmiringDisabledTicks = PiglinAdmiringDisabledTicks2612
		}
		if selfPS.Baby {
			selfPS.BabyAvoidTicks = PiglinBabyFleeHurtTicks2612
			selfPS.BabyAvoidPlayer = attacker
		}
	}
	for id, ps := range nm.piglins {
		if ps == nil || ps.Baby {
			continue
		}
		other := s.entities.Get(id)
		if other == nil || other.EffectiveDimension() != dim {
			continue
		}
		dx := other.X - ent.X
		dy := other.Y - ent.Y
		dz := other.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= maxDistSq {
			ps.AngerTarget = attacker
			ps.AngerMobID = attackerMobID
			ps.AngerTicks = PiglinAngerDurationTicks
		}
	}
	nm.mu.Unlock()

	if broadcastClearOffhand {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodePiglinEquipmentPacket(entityID, clearOffhandMain, world.ItemStack{}))
	}
}

// OnPiglinOrBruteKilled cleans up state when a Piglin or Piglin Brute dies and
// returns any items held in its offhand (e.g. a gold ingot being admired) or
// collected in its pocket inventory so they drop on death.
func (s *Server) OnPiglinOrBruteKilled(entityID int32) []world.ItemStack {
	if s == nil || entityID <= 0 {
		return nil
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	ps, ok := nm.piglins[entityID]
	delete(nm.piglins, entityID)
	var drops []world.ItemStack
	if ok && ps != nil {
		if !ps.OffHandItem.IsEmpty() {
			drops = append(drops, ps.OffHandItem)
		}
		for _, item := range ps.Inventory {
			if !item.IsEmpty() {
				drops = append(drops, item)
			}
		}
	}
	nm.mu.Unlock()
	return drops
}

// RollZombifiedPiglinDeathLoot rolls vanilla 26.1.2 `minecraft:zombified_piglin`
// death loot (`0..1` `minecraft:rotten_flesh` + `0..1` `minecraft:gold_nugget`).
func RollZombifiedPiglinDeathLoot(rng *rand.Rand, lootingLevel int) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	flesh := int32(1)
	nuggets := int32(1)
	if rng != nil {
		flesh = int32(rng.Intn(2 + lootingLevel))
		nuggets = int32(rng.Intn(2 + lootingLevel))
	}
	var out []world.ItemStack
	if flesh > 0 {
		if s1 := world.NewNamedItemStack("minecraft:rotten_flesh", flesh); !s1.IsEmpty() {
			out = append(out, s1)
		}
	}
	if nuggets > 0 {
		if s2 := world.NewNamedItemStack("minecraft:gold_nugget", nuggets); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}

func (s *Server) tickSinglePiglinOrBrute(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	ps, ok := nm.piglins[entityID]
	if !ok || ps == nil || ent == nil {
		delete(nm.piglins, entityID)
		nm.mu.Unlock()
		return
	}
	if ps.AttackCooldown > 0 {
		ps.AttackCooldown--
	}
	if ps.HuntCooldownTicks > 0 {
		ps.HuntCooldownTicks--
	}
	if ps.AdmiringDisabledTicks > 0 {
		ps.AdmiringDisabledTicks--
	}
	if ps.BabyAvoidTicks > 0 {
		ps.BabyAvoidTicks--
		if ps.BabyAvoidTicks == 0 {
			ps.BabyAvoidPlayer = nil
		}
	}
	if ps.AngerTicks > 0 {
		ps.AngerTicks--
		if ps.AngerTicks == 0 {
			ps.AngerTarget = nil
			ps.AngerMobID = 0
		}
	}
	danceEnded := false
	if ps.DanceTicks > 0 {
		ps.DanceTicks--
		if ps.DanceTicks == 0 {
			ps.Dancing = false
			danceEnded = true
		}
	}

	dim := ent.EffectiveDimension()
	ps.Dimension = dim

	// 1. Zombification outside `piglinSafe` dimensions (Overworld / End) after 300 ticks (15s).
	if !IsDimensionPiglinSafe2612(dim) && !ps.ImmuneToZombification {
		ps.Shaking = true
		ps.TimeInOverworld++
		if ps.TimeInOverworld >= PiglinZombificationTicks {
			nm.mu.Unlock()
			s.ZombifyPiglin(entityID)
			return
		}
	} else {
		ps.Shaking = false
		ps.TimeInOverworld = 0
	}

	// 2. Admiring / Bartering timer (`ADMIRING_ITEM = 120` ticks -> `PiglinAi.stopHoldingOffHandItem`).
	if ps.AdmireTicks > 0 {
		ps.AdmireTicks--
		if ps.AdmireTicks == 0 {
			isBaby := ps.Baby || s.IsMobBaby(entityID)
			wasBarter := !isBaby && (ps.Bartering || canonicalResourceName(ps.OffHandItem.ResolvedID()) == "minecraft:gold_ingot")
			if wasBarter {
				nm.mu.Unlock()
				_, _, _, _ = s.CompletePiglinBarter(entityID, rng)
				return
			}
			offItem := ps.OffHandItem
			ps.OffHandItem = world.ItemStack{}
			ps.Bartering = false
			ps.BarterPlayer = nil

			if isBaby {
				// Baby Piglin keeps the admired item (`stopHoldingOffHandItem` baby branch, `piglin_2612.txt:1914-1943`):
				// if not armor, moves previous loved MainHandItem to pocket inventory and holds `offItem` in MainHand!
				if !offItem.IsEmpty() {
					if !ps.MainHandItem.IsEmpty() && IsPiglinLovedGoldItem(ps.MainHandItem.ResolvedID()) && len(ps.Inventory) < PiglinInventorySlots {
						ps.Inventory = append(ps.Inventory, ps.MainHandItem)
					}
					ps.MainHandItem = offItem
				}
				mainH := ps.MainHandItem
				nm.mu.Unlock()
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
					EncodePiglinEquipmentPacket(entityID, mainH, world.ItemStack{}))
				return
			}

			// Adult non-ingot loved item: pocket into Piglin's 8-slot inventory (or toss if full).
			overflowThrow := false
			if !offItem.IsEmpty() {
				if len(ps.Inventory) < PiglinInventorySlots {
					ps.Inventory = append(ps.Inventory, offItem)
				} else {
					overflowThrow = true
				}
			}
			mainH := ps.MainHandItem
			nm.mu.Unlock()
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodePiglinEquipmentPacket(entityID, mainH, world.ItemStack{}))
			if overflowThrow {
				sx, sy, sz, vx, vy, vz := ComputePiglinThrowVelocity2612(ent.X, ent.Y, ent.Z, PiglinEyeHeightAdult2612, false, 0, 0, 0, rng)
				if dropID, _ := s.SpawnItemEntityInDimension(dim, sx, sy, sz, offItem); dropID > 0 {
					s.entities.Update(dropID, func(e *world.Entity) {
						e.PickupDelay = PiglinDefaultPickupDelayTicks2612
						e.VelocityX = clampVelocityShort(vx)
						e.VelocityY = clampVelocityShort(vy)
						e.VelocityZ = clampVelocityShort(vz)
					})
				}
			}
			return
		}
		nm.mu.Unlock()
		return
	}
	snap := *ps
	nm.mu.Unlock()

	if danceEnded {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePiglinEntityDataPacket(entityID, snap.ImmuneToZombification, snap.Baby, snap.ChargingCrossbow, false))
	}
	if snap.Dancing {
		return
	}

	cache := s.DimensionChunks(dim)
	feetY := int(math.Floor(ent.Y + 0.01))

	// 3. Standard piglins retreat from valid `#piglin_repellents` (incl. lit `soul_campfire`) and zombified piglins/zoglins.
	if snap.TypeName == MobTypePiglin && s.EntityMountedVehicle(entityID) == 0 {
		if rx, _, rz, repelled := s.HasPiglinRepellentNear(dim, ent.X, ent.Y, ent.Z, PiglinRepellentRadius); repelled {
			nm.mu.Lock()
			if cur, ok := nm.piglins[entityID]; ok && cur != nil {
				cur.Retreating = true
			}
			nm.mu.Unlock()
			awayX := ent.X - rx
			awayZ := ent.Z - rz
			dist := math.Hypot(awayX, awayZ)
			if dist < 1e-4 {
				awayX = 1.0
				dist = 1.0
			}
			goalX := ent.X + (awayX/dist)*4.0
			goalZ := ent.Z + (awayZ/dist)*4.0
			s.stepEntityTowardPoint(ent, cache, feetY, goalX, ent.Y, goalZ, PiglinChaseSpeed, 0.2)
			return
		}
		nm.mu.Lock()
		if cur, ok := nm.piglins[entityID]; ok && cur != nil {
			cur.Retreating = false
		}
		nm.mu.Unlock()
	}

	// 4. Standard piglins seek and pick up dropped `#piglin_loved` items and `gold_nugget` within 16 blocks.
	if snap.TypeName == MobTypePiglin && !(snap.AdmiringDisabledTicks > 0 && (snap.AngerTarget != nil || snap.AngerMobID != 0)) {
		allEnts := s.entities.AppendAll(nil)
		for i := range allEnts {
			it := &allEnts[i]
			if !it.IsItem() || it.EffectiveDimension() != dim || it.PickupDelay > 0 {
				continue
			}
			resID := canonicalResourceName(it.Item.ResolvedID())
			isNugget := resID == "minecraft:gold_nugget"
			if !isNugget && !IsPiglinLovedGoldItem(resID) {
				continue
			}
			dx := it.X - ent.X
			dy := it.Y - ent.Y
			dz := it.Z - ent.Z
			distSq := dx*dx + dy*dy + dz*dz
			if distSq <= 2.25 {
				if s.TryPiglinPickUpGoldItem(entityID, it.Item, nil) {
					if isNugget || it.Item.Count <= 1 {
						s.entities.Remove(it.ID)
						cp := it.ChunkPos()
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
							encodeRemoveEntitiesPacket(nil, []int32{it.ID}))
					} else {
						s.entities.Update(it.ID, func(e *world.Entity) {
							e.Item.Count--
						})
					}
					return
				}
			} else if distSq <= PiglinGoldSearchRange*PiglinGoldSearchRange {
				s.stepEntityTowardPoint(ent, cache, feetY, it.X, it.Y, it.Z, PiglinChaseSpeed, 1.0)
				return
			}
		}
	}

	if snap.Baby {
		if snap.BabyAvoidTicks > 0 && snap.BabyAvoidPlayer != nil && !snap.BabyAvoidPlayer.IsDead() {
			pSnap := snap.BabyAvoidPlayer.Snapshot()
			awayX := ent.X - pSnap.X
			awayZ := ent.Z - pSnap.Z
			dist := math.Hypot(awayX, awayZ)
			if dist < 1e-4 {
				awayX, dist = 1.0, 1.0
			}
			s.stepEntityTowardPoint(ent, cache, feetY, ent.X+(awayX/dist)*4.0, ent.Y, ent.Z+(awayZ/dist)*4.0, PiglinChaseSpeed, 0.2)
			return
		}
		_, _ = s.TryBabyPiglinMountBabyHoglin(entityID)
		return
	}

	// 5. Mob target acquisition (Hunted Hoglins, Wither Skeletons, Withers):
	targetMobID := snap.AngerMobID
	if targetMobID > 0 {
		if mEnt := s.entities.Get(targetMobID); mEnt == nil || mEnt.EffectiveDimension() != dim {
			targetMobID = 0
			nm.mu.Lock()
			if cur, ok := nm.piglins[entityID]; ok && cur != nil {
				cur.AngerMobID = 0
			}
			nm.mu.Unlock()
		}
	}
	if targetMobID == 0 {
		allEnts := s.entities.AppendAll(nil)
		bestDistSq := PiglinAggroRange*PiglinAggroRange + 1.0
		for i := range allEnts {
			other := &allEnts[i]
			if other.ID == entityID || other.EffectiveDimension() != dim {
				continue
			}
			oNorm := canonicalResourceName(other.TypeName)
			if oNorm != MobTypeWitherSkeleton && oNorm != MobTypeWither {
				continue
			}
			dx := other.X - ent.X
			dy := other.Y - ent.Y
			dz := other.Z - ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= PiglinAggroRange*PiglinAggroRange && dSq < bestDistSq {
				bestDistSq = dSq
				targetMobID = other.ID
			}
		}
	}
	if targetMobID == 0 && snap.TypeName == MobTypePiglin && !snap.CannotHunt && snap.HuntCooldownTicks <= 0 {
		if huntedID, ok := s.TryPiglinStartHoglinHunt(entityID); ok {
			targetMobID = huntedID
		}
	}

	if targetMobID > 0 {
		if targetMob := s.entities.Get(targetMobID); targetMob != nil {
			speed := PiglinChaseSpeed
			dmg := PiglinAttackDamage
			if snap.TypeName == MobTypePiglinBrute {
				speed = PiglinBruteSpeed
				dmg = PiglinBruteAttackDmg
			}
			s.stepEntityTowardPoint(ent, cache, feetY, targetMob.X, targetMob.Y, targetMob.Z, speed, 1.3)
			dx := targetMob.X - ent.X
			dy := targetMob.Y - ent.Y
			dz := targetMob.Z - ent.Z
			if dx*dx+dy*dy+dz*dz <= 4.5 && snap.AttackCooldown <= 0 {
				nm.mu.Lock()
				if cur, ok := nm.piglins[entityID]; ok && cur != nil {
					cur.AttackCooldown = 20
				}
				nm.mu.Unlock()
				s.applyDamageToMob(targetMob, dmg, nil, 0.4, false, false)
			}
			return
		}
	}

	// 6. Player target acquisition (`PiglinAi.findNearestValidAttackTarget` / `PiglinBruteAi.findNearestValidAttackTarget`):
	//    - `ANGRY_AT` (`snap.AngerTarget`) ignores line-of-sight and golden armor;
	//    - Unprovoked `PiglinBrute` attacks visible players within 16 blocks regardless of golden armor (WITHOUT alerting Piglins unless hurt!);
	//    - Unprovoked `Piglin` attacks visible players within 16 blocks who are NOT wearing `#piglin_safe_armor`.
	targetPlayer := snap.AngerTarget
	if targetPlayer == nil || targetPlayer.IsDead() {
		bestDistSq := PiglinAggroRange*PiglinAggroRange + 1.0
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			pSnap := p.Snapshot()
			if pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator || world.NormalizeDimension(pSnap.Dimension) != dim {
				continue
			}
			if snap.TypeName == MobTypePiglin && IsPlayerWearingGoldArmor(p) {
				continue
			}
			dx := pSnap.X - ent.X
			dy := pSnap.Y - ent.Y
			dz := pSnap.Z - ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= PiglinAggroRange*PiglinAggroRange && dSq < bestDistSq &&
				hasColliderLineOfSight2612(cache, ent.X, ent.Y+PiglinEyeHeightAdult2612, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z) {
				bestDistSq = dSq
				targetPlayer = p
			}
		}
	}

	if targetPlayer != nil && !targetPlayer.IsDead() {
		pSnap := targetPlayer.Snapshot()
		hasCrossbow := canonicalResourceName(snap.MainHandItem.ResolvedID()) == "minecraft:crossbow"
		dx := pSnap.X - ent.X
		dy := pSnap.Y - ent.Y
		dz := pSnap.Z - ent.Z
		distSq := dx*dx + dy*dy + dz*dz

		if hasCrossbow && snap.TypeName == MobTypePiglin {
			if distSq < PiglinCrossbowBackupDistSq2612 {
				dist := math.Hypot(dx, dz)
				if dist > 1e-4 {
					s.stepEntityTowardPoint(ent, cache, feetY, ent.X-(dx/dist)*2.0, ent.Y, ent.Z-(dz/dist)*2.0, PiglinChaseSpeed*0.75, 0.2)
				}
			} else if distSq > 64.0 {
				s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, PiglinChaseSpeed, 6.0)
			}

			if !snap.ChargingCrossbow && snap.CrossbowHoldTicks <= 0 && snap.AttackCooldown <= 0 {
				s.SetPiglinChargingCrossbow(entityID, true)
			} else if snap.ChargingCrossbow {
				nm.mu.Lock()
				chargeTicks := 0
				if cur, ok := nm.piglins[entityID]; ok && cur != nil {
					cur.CrossbowChargeTicks++
					chargeTicks = cur.CrossbowChargeTicks
				}
				nm.mu.Unlock()
				if chargeTicks >= PiglinCrossbowChargeTicks {
					s.SetPiglinChargingCrossbow(entityID, false)
					holdDelay := PiglinCrossbowHoldMinTicks2612
					if rng != nil {
						holdDelay += rng.Intn(PiglinCrossbowHoldRandTicks2612)
					}
					nm.mu.Lock()
					if cur, ok := nm.piglins[entityID]; ok && cur != nil {
						cur.CrossbowHoldTicks = holdDelay
					}
					nm.mu.Unlock()
				}
			} else if snap.CrossbowHoldTicks > 0 {
				nm.mu.Lock()
				remHold := 0
				if cur, ok := nm.piglins[entityID]; ok && cur != nil {
					cur.CrossbowHoldTicks--
					remHold = cur.CrossbowHoldTicks
				}
				nm.mu.Unlock()
				if remHold <= 0 && hasColliderLineOfSight2612(cache, ent.X, ent.Y+PiglinEyeHeightAdult2612, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z) {
					s.AttackPlayerFromMob(entityID, MobTypePiglin, ent.X, ent.Z, targetPlayer, 5.0)
				}
			}
			return
		}

		speed := PiglinChaseSpeed
		dmg := PiglinAttackDamage
		if snap.TypeName == MobTypePiglinBrute {
			speed = PiglinBruteSpeed
			dmg = PiglinBruteAttackDmg
		}
		s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, speed, 1.2)
		if distSq <= 4.0 && snap.AttackCooldown <= 0 {
			nm.mu.Lock()
			if cur, ok := nm.piglins[entityID]; ok && cur != nil {
				cur.AttackCooldown = 20
			}
			nm.mu.Unlock()
			s.AttackPlayerFromMob(entityID, snap.TypeName, ent.X, ent.Z, targetPlayer, dmg)
		}
		return
	}

	// 7. Idle Piglin Brute returns toward its Bastion/Fortress home position if displaced.
	if snap.HasHome {
		hdx := snap.HomeX - ent.X
		hdz := snap.HomeZ - ent.Z
		if hdx*hdx+hdz*hdz > 36.0 {
			s.stepEntityTowardPoint(ent, cache, feetY, snap.HomeX, snap.HomeY, snap.HomeZ, PiglinWanderSpeed, 1.5)
		}
	}
}

func (s *Server) tickSingleZombifiedPiglin(entityID int32) {
	ent := s.entities.Get(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	zp, ok := nm.zombifiedPiglins[entityID]
	if !ok || zp == nil || ent == nil {
		delete(nm.zombifiedPiglins, entityID)
		nm.mu.Unlock()
		return
	}
	if zp.AttackCooldown > 0 {
		zp.AttackCooldown--
	}
	if zp.AngerTicks > 0 {
		zp.AngerTicks--
		if zp.AngerTicks == 0 {
			zp.AngerTarget = nil
			zp.AngerMobID = 0
		}
	}
	snap := *zp
	nm.mu.Unlock()

	if snap.AngerTarget == nil || snap.AngerTarget.IsDead() || snap.AngerTicks <= 0 {
		return
	}
	dim := ent.EffectiveDimension()
	pSnap := snap.AngerTarget.Snapshot()
	if pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator || world.NormalizeDimension(pSnap.Dimension) != dim {
		return
	}
	cache := s.DimensionChunks(dim)
	feetY := int(math.Floor(ent.Y + 0.01))
	s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, ZombifiedPiglinChaseSpeed, 1.2)
	dx := pSnap.X - ent.X
	dy := pSnap.Y - ent.Y
	dz := pSnap.Z - ent.Z
	if dx*dx+dy*dy+dz*dz <= 4.0 && snap.AttackCooldown <= 0 {
		nm.mu.Lock()
		if cur, ok := nm.zombifiedPiglins[entityID]; ok && cur != nil {
			cur.AttackCooldown = 20
		}
		nm.mu.Unlock()
		s.AttackPlayerFromMob(entityID, MobTypeZombifiedPiglin, ent.X, ent.Z, snap.AngerTarget, ZombifiedPiglinAttackDamage)
	}
}
