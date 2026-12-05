package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Llama Caravans & Llama Spit ---

// UnlinkLlamaCaravan detaches followerLlamaID from any caravan head and also
// detaches any follower directly behind followerLlamaID if breakBehind is true.
func (s *Server) UnlinkLlamaCaravan(followerLlamaID int32) bool {
	if s == nil || followerLlamaID <= 0 {
		return false
	}
	mgr := s.tamedManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.mobs[followerLlamaID]
	if st == nil || st.CaravanHeadID <= 0 {
		return false
	}
	st.CaravanHeadID = 0
	return true
}

// LlamaCaravanChain returns the ordered list of llama entity IDs in the caravan
// starting from the frontmost llama down to the tail (up to MaxLlamaCaravanLength = 10).
func (s *Server) LlamaCaravanChain(headLlamaID int32) []int32 {
	if s == nil || headLlamaID <= 0 {
		return nil
	}
	mgr := s.tamedManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()

	// Walk forward to the true caravan head first.
	head := headLlamaID
	visited := make(map[int32]bool, MaxLlamaCaravanLength)
	for !visited[head] {
		visited[head] = true
		st := mgr.mobs[head]
		if st == nil || st.CaravanHeadID <= 0 {
			break
		}
		head = st.CaravanHeadID
	}

	chain := []int32{head}
	seen := map[int32]bool{head: true}
	for len(chain) < MaxLlamaCaravanLength {
		last := chain[len(chain)-1]
		var nextID int32
		for id, st := range mgr.mobs {
			if st != nil && st.CaravanHeadID == last && !seen[id] {
				if nextID == 0 || id < nextID {
					nextID = id
				}
			}
		}
		if nextID == 0 {
			break
		}
		seen[nextID] = true
		chain = append(chain, nextID)
	}
	return chain
}

// AutoFormLlamaCaravan links nearby unlinked llamas/trader_llamas within 6.5
// blocks behind leadLlamaID (up to MaxLlamaCaravanLength = 10), returning the
// number of llamas newly linked into the caravan.
func (s *Server) AutoFormLlamaCaravan(leadLlamaID int32) int {
	if s == nil || s.entities == nil || leadLlamaID <= 0 {
		return 0
	}
	leadEnt := s.entities.Get(leadLlamaID)
	if leadEnt == nil {
		return 0
	}
	leadType := canonicalResourceName(leadEnt.TypeName)
	if leadType != MobTypeLlama && leadType != MobTypeTraderLlama {
		return 0
	}
	dim := leadEnt.EffectiveDimension()
	chain := s.LlamaCaravanChain(leadLlamaID)
	if len(chain) >= MaxLlamaCaravanLength {
		return 0
	}
	tailID := chain[len(chain)-1]
	tailEnt := s.entities.Get(tailID)
	if tailEnt == nil {
		tailEnt = leadEnt
	}

	allEnts := s.entities.AppendAll(nil)
	linked := 0
	for len(chain)+linked < MaxLlamaCaravanLength {
		bestIdx := -1
		bestDistSq := 6.5 * 6.5
		for i := range allEnts {
			cand := &allEnts[i]
			if cand.ID == leadLlamaID || cand.ID == tailID || cand.EffectiveDimension() != dim {
				continue
			}
			cType := canonicalResourceName(cand.TypeName)
			if cType != MobTypeLlama && cType != MobTypeTraderLlama {
				continue
			}
			if st, ok := s.GetTamedMobState(cand.ID); ok && st.CaravanHeadID > 0 {
				continue
			}
			dx := cand.X - tailEnt.X
			dy := cand.Y - tailEnt.Y
			dz := cand.Z - tailEnt.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= bestDistSq && (bestIdx < 0 || dSq < bestDistSq || (dSq == bestDistSq && cand.ID < allEnts[bestIdx].ID)) {
				bestIdx = i
				bestDistSq = dSq
			}
		}
		if bestIdx < 0 {
			break
		}
		cand := &allEnts[bestIdx]
		if !s.LinkLlamaCaravan(cand.ID, tailID) {
			break
		}
		tailID = cand.ID
		tailEnt = cand
		linked++
	}
	return linked
}

// SpawnLlamaSpit spawns a `minecraft:llama_spit` projectile (ID 79) from
// shooterID at (x, y, z) in dimension moving with velocity (vx, vy, vz), and
// broadcasts `entity.llama.spit` and `PlayAddEntity`.
func (s *Server) SpawnLlamaSpit(dimension string, shooterID int32, x, y, z, vx, vy, vz float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	yaw := float32(math.Atan2(-vx, vz) * (180.0 / math.Pi))
	pitch := float32(math.Atan2(-vy, math.Hypot(vx, vz)) * (180.0 / math.Pi))

	ent := &world.Entity{
		TypeID:    ResolveEntityTypeID(EntityTypeLlamaSpit),
		TypeName:  EntityTypeLlamaSpit,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yaw,
		Pitch:     pitch,
		HeadYaw:   yaw,
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
		OnGround:  false,
	}
	id := s.entities.Add(ent)
	mgr := s.equineManager()
	mgr.mu.Lock()
	mgr.spits[id] = &LlamaSpitState{
		EntityID:        id,
		ShooterEntityID: shooterID,
	}
	mgr.mu.Unlock()

	if saved := s.entities.Get(id); saved != nil {
		cp := saved.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundLlamaSpit, SoundSourceNeutral, x, y, z, 1.0, 1.0, 0))
	}
	return id, nil
}

// LlamaSpitAtTarget fires a `minecraft:llama_spit` projectile from llamaID
// toward target coordinates (targetX, targetY, targetZ).
func (s *Server) LlamaSpitAtTarget(llamaID int32, targetX, targetY, targetZ float64) (int32, bool) {
	if s == nil || s.entities == nil || llamaID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(llamaID)
	if ent == nil {
		return 0, false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeLlama && norm != MobTypeTraderLlama {
		return 0, false
	}
	startX := ent.X
	startY := ent.Y + 1.2
	startZ := ent.Z
	dx := targetX - startX
	dy := (targetY + 0.8) - startY
	dz := targetZ - startZ
	horiz := math.Hypot(dx, dz)
	dy += horiz * 0.2
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 1e-4 {
		dist = 1.0
		dz = 1.0
	}
	vx := (dx / dist) * LlamaSpitSpeed
	vy := (dy / dist) * LlamaSpitSpeed
	vz := (dz / dist) * LlamaSpitSpeed
	spitID, err := s.SpawnLlamaSpit(ent.EffectiveDimension(), llamaID, startX, startY, startZ, vx, vy, vz)
	return spitID, err == nil && spitID > 0
}

// OnLlamaDamaged triggers a defensive `minecraft:llama_spit` retaliation when a
// llama or trader_llama is attacked by a player or mob.
func (s *Server) OnLlamaDamaged(llamaID int32, attacker *PlayerSession, attackerMobID int32) int32 {
	if s == nil || s.entities == nil || llamaID <= 0 {
		return 0
	}
	ent := s.entities.Get(llamaID)
	if ent == nil {
		return 0
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeLlama && norm != MobTypeTraderLlama {
		return 0
	}
	if attacker != nil && !attacker.IsDead() {
		ps := attacker.Snapshot()
		if spitID, ok := s.LlamaSpitAtTarget(llamaID, ps.X, ps.Y, ps.Z); ok {
			return spitID
		}
	}
	if attackerMobID > 0 {
		if mEnt := s.entities.Get(attackerMobID); mEnt != nil {
			if spitID, ok := s.LlamaSpitAtTarget(llamaID, mEnt.X, mEnt.Y, mEnt.Z); ok {
				return spitID
			}
		}
	}
	return 0
}

// TickLlamaSpits advances all active `minecraft:llama_spit` projectiles by one
// tick, applying 1.0 HP projectile damage on hit (or shattering decorated pots).
func (s *Server) TickLlamaSpits() {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	if len(mgr.spits) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.spits))
	for id := range mgr.spits {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		s.tickSingleLlamaSpit(id)
	}
}

func (s *Server) tickSingleLlamaSpit(spitID int32) {
	ent := s.entities.Get(spitID)
	mgr := s.equineManager()
	mgr.mu.Lock()
	st, ok := mgr.spits[spitID]
	if !ok || st == nil || ent == nil {
		delete(mgr.spits, spitID)
		mgr.mu.Unlock()
		return
	}
	st.AgeTicks++
	age := st.AgeTicks
	shooterID := st.ShooterEntityID
	mgr.mu.Unlock()

	if age > LlamaSpitMaxAgeTicks {
		s.removeLlamaSpit(spitID, ent)
		return
	}

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	vx := float64(ent.VelocityX) / 8000.0
	vy := float64(ent.VelocityY) / 8000.0
	vz := float64(ent.VelocityZ) / 8000.0

	nextX := ent.X + vx
	nextY := ent.Y + vy
	nextZ := ent.Z + vz

	// Check player hit.
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		ps := p.Snapshot()
		if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeSpectator || ps.GameMode == GameModeCreative {
			continue
		}
		dx := ps.X - nextX
		dy := (ps.Y + 0.9) - nextY
		dz := ps.Z - nextZ
		if dx*dx+dy*dy+dz*dz <= LlamaSpitHitboxRadius*LlamaSpitHitboxRadius*2.25 {
			s.DamagePlayerWithArmor(p, LlamaSpitDamage, "spit")
			s.removeLlamaSpit(spitID, ent)
			return
		}
	}

	// Check mob hit.
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == spitID || other.ID == shooterID || other.IsItem() || other.IsExperienceOrb() ||
			other.TypeName == EntityTypeLlamaSpit || other.EffectiveDimension() != dim || IsDecorationEntity(other.TypeName) {
			continue
		}
		dx := other.X - nextX
		dy := (other.Y + 0.7) - nextY
		dz := other.Z - nextZ
		if dx*dx+dy*dy+dz*dz <= LlamaSpitHitboxRadius*LlamaSpitHitboxRadius*2.25 {
			if canonicalResourceName(other.TypeName) == MobTypeEnderman && s.TryEndermanDodgeProjectile(other.ID, EntityTypeLlamaSpit, nil) {
				s.removeLlamaSpit(spitID, ent)
				return
			}
			killed := s.applyDamageToMob(other, LlamaSpitDamage, nil, 0.25, false, false)
			if !killed && canonicalResourceName(other.TypeName) == MobTypeWolf && shooterID > 0 {
				s.OnWolfHitByLlamaSpit(other.ID, shooterID)
			}
			s.removeLlamaSpit(spitID, ent)
			return
		}
	}

	// Check solid block collision (decorated pot shatter, target block hit, or solid wall).
	if cache != nil {
		bx, by, bz := int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
		if by >= world.MinY && by < world.MinY+world.WorldHeight {
			bState := cache.GetBlock(bx, by, bz)
			if IsDecoratedPotBlock(bState) || world.BlockName(bState) == "minecraft:target" {
				_, _ = s.OnProjectileBlockImpact(dim, bx, by, bz, ent.X, ent.Y, ent.Z, nextX, nextY, nextZ, spitID, EntityTypeLlamaSpit)
				s.removeLlamaSpit(spitID, ent)
				return
			}
			if !isPassableBlock(bState) && bState != world.StateWater {
				s.removeLlamaSpit(spitID, ent)
				return
			}
		}
	}

	vy -= LlamaSpitGravity
	vx *= LlamaSpitDrag
	vy *= LlamaSpitDrag
	vz *= LlamaSpitDrag
	s.entities.Update(spitID, func(e *world.Entity) {
		e.X = nextX
		e.Y = nextY
		e.Z = nextZ
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})
}

func (s *Server) removeLlamaSpit(spitID int32, ent *world.Entity) {
	mgr := s.equineManager()
	mgr.mu.Lock()
	delete(mgr.spits, spitID)
	mgr.mu.Unlock()
	if s.entities != nil {
		s.entities.Remove(spitID)
	}
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{spitID}))
	}
}

// --- Wandering Trader & Trader Llamas ---

var wanderingTraderOrdinaryTrades = [][3]any{
	{"minecraft:emerald", int32(1), "minecraft:fern"},
	{"minecraft:emerald", int32(1), "minecraft:sugar_cane"},
	{"minecraft:emerald", int32(1), "minecraft:pumpkin"},
	{"minecraft:emerald", int32(1), "minecraft:dandelion"},
	{"minecraft:emerald", int32(1), "minecraft:poppy"},
	{"minecraft:emerald", int32(1), "minecraft:wheat_seeds"},
	{"minecraft:emerald", int32(1), "minecraft:brown_mushroom"},
	{"minecraft:emerald", int32(1), "minecraft:red_mushroom"},
	{"minecraft:emerald", int32(1), "minecraft:vine"},
	{"minecraft:emerald", int32(2), "minecraft:glowstone"},
	{"minecraft:emerald", int32(3), "minecraft:kelp"},
	{"minecraft:emerald", int32(3), "minecraft:cactus"},
	{"minecraft:emerald", int32(3), "minecraft:slime_ball"},
	{"minecraft:emerald", int32(5), "minecraft:oak_sapling"},
	{"minecraft:emerald", int32(5), "minecraft:nautilus_shell"},
	{"minecraft:emerald", int32(5), "minecraft:pale_oak_sapling"},
	{"minecraft:emerald", int32(1), "minecraft:open_eyeblossom"},
	{"minecraft:emerald", int32(1), "minecraft:pale_moss_block"},
	{"minecraft:emerald", int32(1), "minecraft:pale_hanging_moss"},
	{"minecraft:emerald", int32(1), "minecraft:wildflowers"},
	{"minecraft:emerald", int32(1), "minecraft:bush"},
	{"minecraft:emerald", int32(3), "minecraft:firefly_bush"},
	{"minecraft:emerald", int32(1), "minecraft:cactus_flower"},
	{"minecraft:emerald", int32(5), "minecraft:cherry_sapling"},
}

var wanderingTraderSpecialTrades = [][3]any{
	{"minecraft:emerald", int32(1), "minecraft:gunpowder"},
	{"minecraft:emerald", int32(3), "minecraft:packed_ice"},
	{"minecraft:emerald", int32(3), "minecraft:podzol"},
	{"minecraft:emerald", int32(5), "minecraft:tropical_fish_bucket"},
	{"minecraft:emerald", int32(5), "minecraft:pufferfish_bucket"},
	{"minecraft:emerald", int32(6), "minecraft:blue_ice"},
}

// RollWanderingTraderOffers generates 6 trade offers for a `minecraft:wandering_trader`
// (5 ordinary trades + 1 special trade) matching vanilla 26.1.2.
func RollWanderingTraderOffers(rng *rand.Rand) []MerchantOffer {
	indices := make([]int, len(wanderingTraderOrdinaryTrades))
	for i := range indices {
		indices[i] = i
	}
	if rng != nil && len(indices) > 1 {
		rng.Shuffle(len(indices), func(i, j int) {
			indices[i], indices[j] = indices[j], indices[i]
		})
	}
	offers := make([]MerchantOffer, 0, 6)
	for _, idx := range indices {
		if len(offers) >= 5 {
			break
		}
		row := wanderingTraderOrdinaryTrades[idx]
		cost := world.NewNamedItemStack(row[0].(string), row[1].(int32))
		res := world.NewNamedItemStack(row[2].(string), 1)
		if !cost.IsEmpty() && !res.IsEmpty() {
			offers = append(offers, MerchantOffer{
				BaseCostA:       cost,
				Result:          res,
				MaxUses:         12,
				XP:              0,
				PriceMultiplier: 0.05,
			})
		}
	}
	specIdx := 0
	if rng != nil && len(wanderingTraderSpecialTrades) > 0 {
		specIdx = rng.Intn(len(wanderingTraderSpecialTrades))
	}
	sRow := wanderingTraderSpecialTrades[specIdx]
	cost := world.NewNamedItemStack(sRow[0].(string), sRow[1].(int32))
	res := world.NewNamedItemStack(sRow[2].(string), 1)
	if !cost.IsEmpty() && !res.IsEmpty() {
		offers = append(offers, MerchantOffer{
			BaseCostA:       cost,
			Result:          res,
			MaxUses:         6,
			XP:              0,
			PriceMultiplier: 0.05,
		})
	}
	return offers
}

// SpawnWanderingTrader spawns a `minecraft:wandering_trader` (ID 141) at
// (x, y, z) in dimension with a 48000-tick (40-minute) despawn timer, 6 trade
// offers, and (when withLlamas is true) 2 bodyguard `minecraft:trader_llama`
// entities linked to the trader.
func (s *Server) SpawnWanderingTrader(dimension string, x, y, z float64, withLlamas bool, rng *rand.Rand) (traderID int32, llamaIDs []int32, err error) {
	if s == nil || s.entities == nil {
		return 0, nil, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeWanderingTrader)
	traderID = s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeWanderingTrader,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
		Health:    WanderingTraderMaxHP,
		MaxHealth: WanderingTraderMaxHP,
	})
	s.SetMobHealth(traderID, WanderingTraderMaxHP)

	offers := RollWanderingTraderOffers(rng)
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vtr.villagers[traderID] = &VillagerState{
		EntityID:       traderID,
		VillagerType:   VillagerTypePlains,
		Profession:     MobTypeWanderingTrader,
		Level:          1,
		XP:             0,
		Offers:         offers,
		LastRestockDay: -1,
	}
	vtr.mu.Unlock()

	if ent := s.entities.Get(traderID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}

	if withLlamas {
		offsets := [2][2]float64{{-1.5, 0}, {1.5, 0}}
		for _, off := range offsets {
			lid, lErr := s.SpawnMobInDimension(normDim, x+off[0], y, z+off[1], MobTypeTraderLlama)
			if lErr != nil {
				continue
			}
			est := s.ensureEquineState(lid, MobTypeTraderLlama, rng)
			mgr := s.equineManager()
			mgr.mu.Lock()
			est.TraderOwnerID = traderID
			mgr.mu.Unlock()
			s.LeashMobToEntity(lid, traderID)
			llamaIDs = append(llamaIDs, lid)
		}
	}

	mgr := s.equineManager()
	mgr.mu.Lock()
	mgr.traders[traderID] = &WanderingTraderState{
		EntityID:     traderID,
		DespawnDelay: WanderingTraderDefaultDespawnTicks,
		LlamaIDs:     llamaIDs,
	}
	mgr.mu.Unlock()
	return traderID, llamaIDs, nil
}

// GetWanderingTraderState returns a snapshot of the WanderingTraderState for entityID.
func (s *Server) GetWanderingTraderState(entityID int32) (WanderingTraderState, bool) {
	if s == nil || entityID <= 0 {
		return WanderingTraderState{}, false
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	st, ok := mgr.traders[entityID]
	var out WanderingTraderState
	if ok && st != nil {
		out = *st
		if len(st.LlamaIDs) > 0 {
			out.LlamaIDs = make([]int32, len(st.LlamaIDs))
			copy(out.LlamaIDs, st.LlamaIDs)
		}
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// InteractWithWanderingTrader opens the merchant trading screen for a
// `minecraft:wandering_trader` when right-clicked by session.
func (s *Server) InteractWithWanderingTrader(session *PlayerSession, entityID int32) (opened bool, containerID int32, err error) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0, nil
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, 0, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWanderingTrader {
		return false, 0, nil
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, 0, nil
	}
	if s.IsMobBaby(entityID) {
		return false, 0, nil
	}
	cid, err := s.OpenMerchant(session, entityID)
	if err != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundWanderingTraderNo, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		return false, 0, err
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundWanderingTraderTrade, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true, cid, nil
}

// OnWanderingTraderDamaged alerts any bodyguard `minecraft:trader_llama` owned
// by traderID to immediately spit at the attacker (player or mob).
func (s *Server) OnWanderingTraderDamaged(traderID int32, attacker *PlayerSession, attackerMobID int32) int {
	if s == nil || s.entities == nil || traderID <= 0 {
		return 0
	}
	wt, ok := s.GetWanderingTraderState(traderID)
	if !ok {
		return 0
	}
	spitCount := 0
	for _, lid := range wt.LlamaIDs {
		if s.OnLlamaDamaged(lid, attacker, attackerMobID) > 0 {
			spitCount++
		}
	}
	return spitCount
}

// TickWanderingTraders steps all active `minecraft:wandering_trader` entities:
//   - Decrements DespawnDelay (despawning at 0 along with its Trader Llamas)
//   - Drinks an Invisibility potion at dusk/night (`12500..23500` time of day)
//     and milk at dawn (`0..12500` time of day) to clear invisibility.
func (s *Server) TickWanderingTraders(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	if len(mgr.traders) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.traders))
	for id := range mgr.traders {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	tod := s.TimeOfDay()
	isNight := tod >= 12500 && tod <= 23500

	for _, id := range ids {
		ent := s.entities.Get(id)
		mgr.mu.Lock()
		wt, ok := mgr.traders[id]
		if !ok || wt == nil || ent == nil {
			delete(mgr.traders, id)
			mgr.mu.Unlock()
			continue
		}
		if wt.DespawnDelay > 0 {
			wt.DespawnDelay--
			if wt.DespawnDelay == 0 {
				llamas := make([]int32, len(wt.LlamaIDs))
				copy(llamas, wt.LlamaIDs)
				delete(mgr.traders, id)
				mgr.mu.Unlock()
				s.despawnWanderingTraderAndLlamas(id, ent, llamas)
				continue
			}
		}
		wasInvis := wt.InvisibleNight
		if isNight != wasInvis {
			wt.InvisibleNight = isNight
		}
		mgr.mu.Unlock()

		if isNight != wasInvis {
			dim := ent.EffectiveDimension()
			cp := ent.ChunkPos()
			if isNight {
				s.ApplyEntityEffectScaled(id, NewStatusEffectInstance(EffectInvisibility, 12000, 0), 1.0)
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundWanderingTraderDrinkPotion, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			} else {
				s.ClearEntityEffects(id)
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundWanderingTraderDrinkMilk, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			}
		}
	}
}

func (s *Server) despawnWanderingTraderAndLlamas(traderID int32, ent *world.Entity, llamaIDs []int32) {
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.closeMerchantScreensForVillager(traderID)
	s.entities.Remove(traderID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{traderID}))
	for _, lid := range llamaIDs {
		if st, ok := s.GetTamedMobState(lid); ok && st.Tamed {
			continue
		}
		if lEnt := s.entities.Get(lid); lEnt != nil {
			lcp := lEnt.ChunkPos()
			s.entities.Remove(lid)
			s.BroadcastDimensionChunk(lEnt.EffectiveDimension(), lcp.X, lcp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{lid}))
		}
	}
}

// ClearEntityEffects removes all active status effects on entityID.
func (s *Server) ClearEntityEffects(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	es := s.entityEffectState()
	es.mu.Lock()
	delete(es.effects, entityID)
	es.mu.Unlock()
}
