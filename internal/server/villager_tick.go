package server

import (
	"math"
	"slices"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// AddVillagerXP adds xp to the villager with entityID, advancing its badge
// level (1..5) and unlocking new trade tiers from the 26.1.2 datapack when
// XP thresholds are crossed.
func (s *Server) AddVillagerXP(entityID int32, xp int32) (newLevel int, leveledUp bool) {
	if s == nil || xp <= 0 {
		return 0, false
	}
	vs := s.ensureVillagerState(entityID)
	if vs == nil {
		return 0, false
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vs.XP += xp
	for CanVillagerLevelUp(vs.Level, vs.XP) {
		vs.Level++
		leveledUp = true
		vs.Offers = append(vs.Offers, DefaultTradeBook().RollOffers(vs.Profession, vs.Level, vtr.rng)...)
	}
	newLevel = vs.Level
	vType := vs.VillagerType
	vProf := vs.Profession
	vXP := vs.XP
	offers := make([]MerchantOffer, len(vs.Offers))
	copy(offers, vs.Offers)
	vtr.mu.Unlock()

	if leveledUp {
		s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectRegeneration, VillagerLevelUpRegenTicks, 0), 1.0)
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vType), VillagerProfessionID(vProf), int32(newLevel)))
			s.BroadcastChunk(cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventVillagerHappy))
		}
	}
	s.syncMerchantOffersToViewers(entityID, offers, int32(newLevel), vXP)
	return newLevel, leveledUp
}

// RestockVillager resets Uses to 0 on all offers of the villager with entityID
// (updating demand using vanilla's restock formula), records the restock time,
// and pushes updated ClientboundMerchantOffersPacket to any open trading UI.
func (s *Server) RestockVillager(entityID int32) bool {
	if s == nil {
		return false
	}
	vs := s.ensureVillagerState(entityID)
	if vs == nil {
		return false
	}
	gameTime, dayTime := s.WorldTime()
	curDay := dayTime / TicksPerDay

	vtr := s.villagerTracker()
	vtr.mu.Lock()
	restockedAny := false
	for i := range vs.Offers {
		vs.Offers[i].UpdateDemand()
		if vs.Offers[i].Uses > 0 {
			vs.Offers[i].ResetUses()
			restockedAny = true
		}
	}
	if vs.LastRestockDay != curDay {
		vs.LastRestockDay = curDay
		vs.RestocksToday = 0
	}
	if restockedAny {
		vs.RestocksToday++
		vs.LastRestockGameTime = gameTime
	}
	offers := make([]MerchantOffer, len(vs.Offers))
	copy(offers, vs.Offers)
	vLevel := int32(vs.Level)
	vXP := vs.XP
	vProf := vs.Profession
	vtr.mu.Unlock()

	if restockedAny {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(VillagerProfessionWorkSound(vProf), SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
		s.syncMerchantOffersToViewers(entityID, offers, vLevel, vXP)
	}
	return restockedAny
}

func (s *Server) syncMerchantOffersToViewers(entityID int32, offers []MerchantOffer, level, xp int32) {
	if s == nil {
		return
	}
	s.playersMu.RLock()
	if len(s.players) == 0 {
		s.playersMu.RUnlock()
		return
	}
	var sessions []*PlayerSession
	for _, sess := range s.players {
		if sess != nil {
			open := sess.OpenContainer()
			if open != nil && open.MenuType == MenuTypeMerchant && int32(open.BlockX) == entityID {
				sessions = append(sessions, sess)
			}
		}
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open == nil || open.MenuType != MenuTypeMerchant || int32(open.BlockX) != entityID {
			continue
		}
		s.UpdateVillagerSpecialPricesForPlayer(sess, entityID)
		effOffers := s.EffectiveOffersForPlayer(sess, entityID, offers)
		if sess.send != nil {
			_ = sess.send(PlayMerchantOffersCB, EncodeMerchantOffersPacket(open.ContainerID, effOffers, level, xp, true, true))
		}
	}
}

func (s *Server) stepVillagerPendingLevelUp(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	vtr := s.villagerTracker()
	vtr.mu.Lock()
	vs := vtr.villagers[entityID]
	if vs == nil || vs.UpdateMerchantTimer <= 0 {
		vtr.mu.Unlock()
		return
	}
	vtr.mu.Unlock()

	if s.IsVillagerTrading(entityID) {
		return
	}

	vtr.mu.Lock()
	vs = vtr.villagers[entityID]
	if vs == nil || vs.UpdateMerchantTimer <= 0 {
		vtr.mu.Unlock()
		return
	}
	vs.UpdateMerchantTimer--
	if vs.UpdateMerchantTimer > 0 {
		vtr.mu.Unlock()
		return
	}
	leveledUp := false
	if vs.IncreaseProfessionLevelOnUpdate {
		vs.IncreaseProfessionLevelOnUpdate = false
		for CanVillagerLevelUp(vs.Level, vs.XP) {
			vs.Level++
			leveledUp = true
			vs.Offers = append(vs.Offers, DefaultTradeBook().RollOffers(vs.Profession, vs.Level, vtr.rng)...)
		}
	}
	newLevel := vs.Level
	vType := vs.VillagerType
	vProf := vs.Profession
	vXP := vs.XP
	var offers []MerchantOffer
	if leveledUp {
		offers = make([]MerchantOffer, len(vs.Offers))
		copy(offers, vs.Offers)
	}
	vtr.mu.Unlock()

	if leveledUp {
		s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectRegeneration, VillagerLevelUpRegenTicks, 0), 1.0)
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastChunk(cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeVillagerEntityDataPacket(entityID, VillagerTypeID(vType), VillagerProfessionID(vProf), int32(newLevel)))
			s.BroadcastChunk(cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventVillagerHappy))
		}
		s.syncMerchantOffersToViewers(entityID, offers, int32(newLevel), vXP)
	}
}

type villagerTickScratch struct {
	ids                  []int32
	allEnts              []world.Entity
	entIdxByID           map[int32]int
	golemIndices         []int
	itemIndices          []int
	adultVillagerIndices []int
	toRestock            []int32
	removed              []int32
	poiArena             []villagerPOIBlock
	poiChunks            map[villagerPOIChunkKey][]villagerPOIBlock
}

var villagerTickScratchPool = sync.Pool{
	New: func() any {
		return &villagerTickScratch{
			entIdxByID: make(map[int32]int, 64),
			poiChunks:  make(map[villagerPOIChunkKey][]villagerPOIBlock, 16),
		}
	},
}

func acquireVillagerTickScratch() *villagerTickScratch {
	sc := villagerTickScratchPool.Get().(*villagerTickScratch)
	sc.ids = sc.ids[:0]
	sc.allEnts = sc.allEnts[:0]
	sc.golemIndices = sc.golemIndices[:0]
	sc.itemIndices = sc.itemIndices[:0]
	sc.adultVillagerIndices = sc.adultVillagerIndices[:0]
	sc.toRestock = sc.toRestock[:0]
	sc.removed = sc.removed[:0]
	sc.poiArena = sc.poiArena[:0]
	clear(sc.entIdxByID)
	clear(sc.poiChunks)
	return sc
}

func releaseVillagerTickScratch(sc *villagerTickScratch) {
	if sc == nil {
		return
	}
	clear(sc.allEnts)
	sc.allEnts = sc.allEnts[:0]
	sc.poiArena = sc.poiArena[:0]
	clear(sc.entIdxByID)
	clear(sc.poiChunks)
	villagerTickScratchPool.Put(sc)
}

// TickVillagers checks villager workstation POI validation/acquisition, per-villager
// 24000-tick gossip decay, delayed level-up timer, autonomous farmer tasks,
// work-hour restocking (2000..8999 time of day, up to 2 restocks per day with
// catchUpDemand on new day), zombie villager conversions, and cleans up state
// for removed villager entities.
func (s *Server) TickVillagers() {
	if s == nil || s.entities == nil {
		return
	}
	if _, hasSocial := serverVillagerSocial.Load(s); hasSocial {
		s.TickZombieVillagers(nil)
	}

	vRaw, hasVillagers := serverVillagers.Load(s)
	if !hasVillagers {
		return
	}
	vtr := vRaw.(*serverVillagerTracker)
	vtr.mu.Lock()
	if len(vtr.villagers) == 0 {
		vtr.mu.Unlock()
		return
	}
	sc := acquireVillagerTickScratch()
	defer releaseVillagerTickScratch(sc)

	for entityID := range vtr.villagers {
		sc.ids = append(sc.ids, entityID)
	}
	vtr.mu.Unlock()

	slices.Sort(sc.ids)

	gameTime, dayTime := s.WorldTime()
	tod := s.TimeOfDay()
	curDay := dayTime / TicksPerDay
	inWorkHours := tod >= VillagerWorkStartTicks && tod < VillagerWorkEndTicks
	mobGriefingChecked := false
	mobGriefing := false

	// Snapshot all entities once per tick (eliminates 2*N full-world AppendAll copies
	// and per-villager EntityManager.Get heap allocations).
	sc.allEnts = s.entities.AppendAll(sc.allEnts[:0])
	for i := range sc.allEnts {
		e := &sc.allEnts[i]
		sc.entIdxByID[e.ID] = i
		if e.IsItem() && !e.Item.IsEmpty() {
			sc.itemIndices = append(sc.itemIndices, i)
		} else if e.TypeName == MobTypeIronGolem || (e.TypeName != MobTypeVillager && canonicalResourceName(e.TypeName) == MobTypeIronGolem) {
			sc.golemIndices = append(sc.golemIndices, i)
		} else if e.TypeName == MobTypeVillager && !s.IsMobBaby(e.ID) {
			sc.adultVillagerIndices = append(sc.adultVillagerIndices, i)
		}
	}
	hasItems := len(sc.itemIndices) > 0

	vp := s.villagerPolish()
	sm := s.villagerSocial()

	for _, entityID := range sc.ids {
		entIdx, exists := sc.entIdxByID[entityID]
		if !exists {
			sc.removed = append(sc.removed, entityID)
			continue
		}
		ent := &sc.allEnts[entIdx]
		if ent.TypeName != MobTypeVillager {
			if canonicalResourceName(ent.TypeName) == MobTypeWanderingTrader {
				continue
			}
			sc.removed = append(sc.removed, entityID)
			continue
		}

		// 1. Pending delayed level-up check & initial profession read without cloning Offers.
		vtr.mu.Lock()
		vs := vtr.villagers[entityID]
		if vs == nil {
			vtr.mu.Unlock()
			continue
		}
		hasPendingLevelUp := vs.UpdateMerchantTimer > 0
		prof := fastCanonicalVillagerProfession(vs.Profession)
		vtr.mu.Unlock()

		if hasPendingLevelUp {
			s.stepVillagerPendingLevelUp(entityID)
			vtr.mu.Lock()
			if vs = vtr.villagers[entityID]; vs != nil {
				prof = fastCanonicalVillagerProfession(vs.Profession)
			}
			vtr.mu.Unlock()
		}

		dim := ent.EffectiveDimension()
		isBaby := s.IsMobBaby(entityID)

		// 2. `GolemSensor`: scan only Iron Golems found in this tick's entity snapshot.
		sawGolem := false
		for _, gi := range sc.golemIndices {
			ge := &sc.allEnts[gi]
			if ge.EffectiveDimension() == dim {
				if math.Abs(ge.X-ent.X) <= VillagerGolemSensorBoxHalfSize+1.0 &&
					math.Abs(ge.Y-ent.Y) <= VillagerGolemSensorBoxHalfSize+2.7 &&
					math.Abs(ge.Z-ent.Z) <= VillagerGolemSensorBoxHalfSize+1.0 {
					sawGolem = true
					break
				}
			}
		}

		// 3. Combined polish + gossip-decay + bell-scan state update under a single vp.mu lock.
		sm.mu.Lock()
		_, hadBell := sm.meetingByEntity[entityID]
		sm.mu.Unlock()

		needDecayGossip := false
		shouldScanBell := false

		vp.mu.Lock()
		ve := vp.ensureVillagerLocked(entityID)
		if !ve.HasLastGossipDecay {
			ve.HasLastGossipDecay = true
			ve.LastGossipDecayTick = gameTime
		} else if gameTime >= ve.LastGossipDecayTick+VillagerGossipDecayIntervalTicks {
			ve.LastGossipDecayTick = gameTime
			needDecayGossip = true
		}
		if sawGolem {
			s.markVillagerDetectedGolemLocked(vp, entityID, gameTime)
		}
		if ve.BreedCooldown > 0 {
			ve.BreedCooldown--
		}
		if ve.GiftCooldown > 0 {
			ve.GiftCooldown--
		}
		if ve.PanicTicks > 0 {
			ve.PanicTicks--
		}
		wasSleeping := ve.Sleeping
		inWakeCooldown := ve.HasLastWoken && gameTime >= ve.LastWokenTick && gameTime-ve.LastWokenTick < VillagerWakeReSleepCooldownTicks
		if !isBaby && tod >= 10 && tod < VillagerRestStartTick && !hadBell {
			if !ve.HasBellScanTick || gameTime < ve.LastBellScanTick || gameTime-ve.LastBellScanTick >= 20 || (tod >= VillagerMeetStartTick && tod < VillagerMeetEndTick) {
				ve.HasBellScanTick = true
				ve.LastBellScanTick = gameTime
				shouldScanBell = true
			}
		}
		vp.mu.Unlock()

		if needDecayGossip {
			s.DecayVillagerGossips(entityID)
		}

		// 4. `MEETING_POINT` (`minecraft:bell`) validation / acquisition.
		hasBell := hadBell
		if !isBaby && tod >= 10 && tod < VillagerRestStartTick {
			if hadBell {
				hasBell = s.validateVillagerMeetingPointFast(entityID, sm)
			} else if shouldScanBell {
				_, hasBell = s.tryAcquireVillagerMeetingPointFast(ent, sm, sc)
			}
		}

		// 5. Daily schedule activity (`VillagerScheduleActivity`).
		act := VillagerScheduleActivity(prof, isBaby, tod)
		if act == VillagerActivityMeet && !hasBell {
			act = VillagerActivityIdle
		}

		isSleeping := wasSleeping
		triedWorkstationScan := false

		switch act {
		case VillagerActivityWork:
			if wasSleeping {
				s.WakeSleepingVillager(entityID)
				isSleeping = false
			}
			if !isBaby && prof != VillagerProfessionNitwit {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				triedWorkstationScan = true
			}
		case VillagerActivityIdle, VillagerActivityPlay, VillagerActivityMeet:
			if wasSleeping {
				s.WakeSleepingVillager(entityID)
				isSleeping = false
			}
			if !isBaby && prof == VillagerProfessionNone && tod >= VillagerWorkStartTick && tod < VillagerRestStartTick {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				triedWorkstationScan = true
			}
			if !isBaby {
				inMeetWindow := act == VillagerActivityMeet || (tod >= VillagerMeetStartTick && tod < VillagerMeetEndTick)
				for _, oi := range sc.adultVillagerIndices {
					other := &sc.allEnts[oi]
					if other.ID <= entityID || other.EffectiveDimension() != dim {
						continue
					}
					dx := other.X - ent.X
					dy := other.Y - ent.Y
					dz := other.Z - ent.Z
					if dx*dx+dy*dy+dz*dz > 16.0 {
						continue
					}
					s.stepVillagerTradeExcessFood(entityID, other.ID)
					s.stepVillagerTradeExcessFood(other.ID, entityID)

					if inMeetWindow {
						vp.mu.Lock()
						e1 := vp.ensureVillagerLocked(entityID)
						e2 := vp.ensureVillagerLocked(other.ID)
						ready1 := !e1.HasLastGossiped || gameTime < e1.LastGossipedTick || gameTime-e1.LastGossipedTick >= VillagerGossipTransferCooldownTicks
						ready2 := !e2.HasLastGossiped || gameTime < e2.LastGossipedTick || gameTime-e2.LastGossipedTick >= VillagerGossipTransferCooldownTicks
						vp.mu.Unlock()

						if ready1 {
							s.ShareVillagerGossip(entityID, other.ID)
							s.RecordVillagerGossiped(entityID, gameTime)
						}
						if ready2 {
							s.ShareVillagerGossip(other.ID, entityID)
							s.RecordVillagerGossiped(other.ID, gameTime)
						}
					}
				}
			}
		case VillagerActivityRest:
			if !inWakeCooldown || wasSleeping {
				if site, hasBed := s.tryAcquireVillagerBedFast(ent, sm, sc); hasBed {
					cache := s.villagerChunksForDimension(site.Dimension)
					blocked := false
					if cache != nil && !wasSleeping {
						_, props, propOK := world.BlockStateProperties(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z))
						if propOK && props != nil && props["occupied"] == "true" {
							if owner, ok := s.BedOwnerAt(site.Dimension, site.Pos.X, site.Pos.Y, site.Pos.Z); !ok || owner != entityID {
								blocked = true
							}
						}
					}
					if !blocked {
						vp.mu.Lock()
						vp.ensureVillagerLocked(entityID).Sleeping = true
						vp.mu.Unlock()
						isSleeping = true
						s.setVillagerBedOccupied(site.Dimension, site.Pos.X, site.Pos.Y, site.Pos.Z, true)
						s.RecordVillagerSlept(entityID, gameTime)
					}
				}
			}
		}

		// Re-read profession if a workstation might have just been acquired.
		if triedWorkstationScan {
			vtr.mu.Lock()
			if vs = vtr.villagers[entityID]; vs != nil {
				prof = fastCanonicalVillagerProfession(vs.Profession)
			}
			vtr.mu.Unlock()
		}

		// 6. Item pickup and autonomous farmer tasks.
		needItemOrFarm := hasItems || (!isBaby && prof == VillagerProfessionFarmer && inWorkHours)
		if needItemOrFarm && !isSleeping {
			if !mobGriefingChecked {
				mobGriefing = s.MobGriefing()
				mobGriefingChecked = true
			}
			if mobGriefing {
				s.stepVillagerItemPickupAndFarmingFast(ent, prof, isBaby, isSleeping, tod, vtr, sm, sc)
			}
		}

		// 7. Job-site POI validation & re-acquisition.
		sm.mu.Lock()
		_, hadSite := sm.jobSiteByEntity[entityID]
		sm.mu.Unlock()
		jobSiteInvalidated := false
		if hadSite {
			if !s.validateVillagerWorkstationFast(entityID, sm) {
				jobSiteInvalidated = true
			}
		}

		var syncOffers []MerchantOffer
		var syncLevel, syncXP int32
		didCatchUp := false

		if jobSiteInvalidated {
			vtr.mu.Lock()
			vs = vtr.villagers[entityID]
			if vs == nil {
				vtr.mu.Unlock()
				continue
			}
			prof = fastCanonicalVillagerProfession(vs.Profession)
			vtr.mu.Unlock()
		}

		sm.mu.Lock()
		jobSiteLost := sm.jobSiteLost[entityID]
		sm.mu.Unlock()

		if (prof == VillagerProfessionNone || jobSiteLost) && (!triedWorkstationScan || jobSiteInvalidated) {
			if !isBaby {
				_, _ = s.tryAcquireVillagerWorkstationFast(ent, prof, sm, sc)
				sm.mu.Lock()
				jobSiteLost = sm.jobSiteLost[entityID]
				sm.mu.Unlock()
				vtr.mu.Lock()
				if vs = vtr.villagers[entityID]; vs != nil {
					prof = fastCanonicalVillagerProfession(vs.Profession)
				}
				vtr.mu.Unlock()
			}
		}
		if jobSiteLost || !inWorkHours || !CanProfessionTrade(prof) {
			continue
		}

		// `WorkAtPoi -> Villager.shouldRestock`: only runs during work hours when `JOB_SITE` is valid.
		vtr.mu.Lock()
		vs = vtr.villagers[entityID]
		if vs != nil && vs.LastRestockDay != curDay {
			if vs.LastRestockDay >= 0 && curDay > vs.LastRestockDay {
				missing := MaxVillagerRestocksPerDay - vs.RestocksToday
				if missing > 0 {
					for i := range vs.Offers {
						vs.Offers[i].ResetUses()
					}
					for m := 0; m < missing; m++ {
						for i := range vs.Offers {
							vs.Offers[i].UpdateDemand()
						}
					}
					syncOffers = make([]MerchantOffer, len(vs.Offers))
					copy(syncOffers, vs.Offers)
					syncLevel = int32(vs.Level)
					syncXP = vs.XP
					didCatchUp = true
				}
			}
			vs.LastRestockDay = curDay
			vs.RestocksToday = 0
		}
		allowedToRestock := vs != nil &&
			(vs.RestocksToday == 0 ||
				(vs.RestocksToday < MaxVillagerRestocksPerDay && gameTime > vs.LastRestockGameTime+MinRestockIntervalTicks))
		if allowedToRestock {
			for i := range vs.Offers {
				if vs.Offers[i].Uses > 0 {
					sc.toRestock = append(sc.toRestock, entityID)
					break
				}
			}
		}
		vtr.mu.Unlock()

		if didCatchUp {
			s.syncMerchantOffersToViewers(entityID, syncOffers, syncLevel, syncXP)
		}
	}

	for _, id := range sc.toRestock {
		s.RestockVillager(id)
	}
	for _, id := range sc.removed {
		s.ReleaseAllVillagerPOIs(id)
	}
}

func passiveMobWanderSpeed(typeName string) float64 {
	if canonicalResourceName(typeName) == MobTypeVillager {
		return VillagerWanderSpeed
	}
	return PigWanderSpeed
}
