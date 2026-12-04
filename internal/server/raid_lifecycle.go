package server

import (
	"fmt"
	"math"
	"math/rand"
	"sort"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Bad Omen -> Raid Omen -> Raid Start & Merging ---

// CheckPlayerBadOmenInVillage checks whether session currently has
// minecraft:bad_omen while inside a village (within 48 blocks of a villager or
// bed). In Minecraft 26.1.2, entering a village with Bad Omen converts
// Bad Omen into Raid Omen (600 ticks = 30s) at the same amplifier.
func (s *Server) CheckPlayerBadOmenInVillage(session *PlayerSession) (converted bool, centerX, centerY, centerZ float64) {
	if s == nil || session == nil || session.IsDead() {
		return false, 0, 0, 0
	}
	if s.Difficulty() == DifficultyPeaceful || s.GameRuleBool("disableRaids") {
		return false, 0, 0, 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false, 0, 0, 0
	}
	badOmen, ok := session.PlayerEffect(EffectBadOmen)
	if !ok {
		return false, 0, 0, 0
	}
	cx, cy, cz, _, _, found := s.FindVillageCenterNear(snap.Dimension, snap.X, snap.Y, snap.Z, VillageDetectionRadius)
	if !found {
		return false, 0, 0, 0
	}

	amp := clampBadOmenAmplifier(badOmen.Amplifier)
	s.RemovePlayerEffect(session, EffectBadOmen)
	raidOmen := NewStatusEffectInstance(EffectRaidOmen, RaidOmenDurationTicks, amp)
	s.ApplyPlayerEffect(session, raidOmen)

	rm := s.raidManager()
	rm.mu.Lock()
	rm.omenCenters[session.Profile.UUID] = raidOmenPending{
		Dimension: world.NormalizeDimension(snap.Dimension),
		CenterX:   cx,
		CenterY:   cy,
		CenterZ:   cz,
		Amplifier: amp,
	}
	rm.mu.Unlock()

	chunkX := int32(int64(math.Floor(snap.X)) >> 4)
	chunkZ := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastChunk(chunkX, chunkZ, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:event.mob_effect.raid_omen", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	return true, cx, cy, cz
}

// TriggerRaidFromBadOmen starts or upgrades a village raid for session if
// session has Bad Omen or Raid Omen and is near a village. Both Bad Omen and
// Raid Omen are consumed when the raid starts/absorbs the omen.
func (s *Server) TriggerRaidFromBadOmen(session *PlayerSession) (*Raid, bool) {
	if s == nil || session == nil || session.IsDead() {
		return nil, false
	}
	if s.Difficulty() == DifficultyPeaceful || s.GameRuleBool("disableRaids") {
		return nil, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return nil, false
	}

	var amp int32
	hasOmen := false
	if inst, ok := session.PlayerEffect(EffectRaidOmen); ok {
		amp = inst.Amplifier
		hasOmen = true
	} else if inst, ok := session.PlayerEffect(EffectBadOmen); ok {
		amp = inst.Amplifier
		hasOmen = true
	}
	if !hasOmen {
		return nil, false
	}

	cx, cy, cz, _, _, found := s.FindVillageCenterNear(snap.Dimension, snap.X, snap.Y, snap.Z, VillageDetectionRadius)
	if !found {
		// Check if a pending raid omen center was already recorded for this player.
		rm := s.raidManager()
		rm.mu.Lock()
		pending, ok := rm.omenCenters[session.Profile.UUID]
		rm.mu.Unlock()
		if !ok || pending.Dimension != world.NormalizeDimension(snap.Dimension) {
			return nil, false
		}
		cx, cy, cz = pending.CenterX, pending.CenterY, pending.CenterZ
	}

	s.RemovePlayerEffect(session, EffectBadOmen)
	s.RemovePlayerEffect(session, EffectRaidOmen)

	rm := s.raidManager()
	rm.mu.Lock()
	delete(rm.omenCenters, session.Profile.UUID)
	rm.mu.Unlock()

	raid := s.StartOrAbsorbRaid(snap.Dimension, cx, cy, cz, int(clampBadOmenAmplifier(amp))+1, session)
	if raid == nil {
		return nil, false
	}
	return raid, true
}

// StartOrAbsorbRaid creates a new Raid at (centerX, centerY, centerZ) in dim or
// merges the incoming omenLevel (1..5) into an existing ongoing raid within
// DefaultRaidRadius (96 blocks), initializing and synchronizing the Raid Boss Bar.
func (s *Server) StartOrAbsorbRaid(dim string, centerX, centerY, centerZ float64, omenLevel int, starter *PlayerSession) *Raid {
	if s == nil || s.Difficulty() == DifficultyPeaceful || s.GameRuleBool("disableRaids") {
		return nil
	}
	if omenLevel < 1 {
		omenLevel = 1
	}
	if omenLevel > MaxBadOmenLevel {
		omenLevel = MaxBadOmenLevel
	}
	normDim := world.NormalizeDimension(dim)
	diff := s.Difficulty()

	rm := s.raidManager()
	rm.mu.Lock()

	// Check for an existing ongoing raid within DefaultRaidRadius.
	maxDistSq := DefaultRaidRadius * DefaultRaidRadius
	var target *Raid
	for _, r := range rm.raids {
		if r == nil || r.Status != RaidStatusOngoing || world.NormalizeDimension(r.Dimension) != normDim {
			continue
		}
		dx := r.CenterX - centerX
		dy := r.CenterY - centerY
		dz := r.CenterZ - centerZ
		if dx*dx+dy*dy+dz*dz <= maxDistSq {
			target = r
			break
		}
	}

	isNew := false
	if target == nil {
		rm.nextRaidID++
		raidID := rm.nextRaidID
		totalWaves := TotalRaidWaveCount(diff, omenLevel)
		target = &Raid{
			ID:            raidID,
			Dimension:     normDim,
			CenterX:       centerX,
			CenterY:       centerY,
			CenterZ:       centerZ,
			Status:        RaidStatusOngoing,
			BadOmenLevel:  omenLevel,
			GroupsSpawned: 0,
			TotalWaves:    totalWaves,
			TicksActive:   0,
			PreWaveTicks:  RaidPreWaveWarmupTicks,
			Raiders:       make(map[int32]*RaiderState),
			Heroes:        make(map[[16]byte]bool),
		}
		rm.raids[raidID] = target
		isNew = true
	} else {
		newLevel := target.BadOmenLevel + omenLevel
		if newLevel > MaxBadOmenLevel {
			newLevel = MaxBadOmenLevel
		}
		target.BadOmenLevel = newLevel
		target.TotalWaves = TotalRaidWaveCount(diff, target.BadOmenLevel)
	}

	if starter != nil {
		target.Heroes[starter.Profile.UUID] = true
	}

	needBossBar := !target.HasBossBar
	raidID := target.ID
	rm.mu.Unlock()

	if needBossBar {
		bar := s.CreateRuntimeBossBar(
			TextComponent("Raid"),
			BossBarColorRed,
			BossBarOverlayNotched10,
			false,
			false,
			false,
		)
		if bar != nil {
			s.UpdateRuntimeBossBarProgress(bar.UUID, 0.0)
			rm.mu.Lock()
			if live, ok := rm.raids[raidID]; ok && live != nil {
				live.BossBarUUID = bar.UUID
				live.HasBossBar = true
			}
			rm.mu.Unlock()
		}
	}

	if isNew {
		cx := int32(int64(math.Floor(centerX)) >> 4)
		cz := int32(int64(math.Floor(centerZ)) >> 4)
		s.BroadcastChunk(cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:event.raid.horn", SoundSourceHostile, centerX, centerY, centerZ, 16.0, 1.0, 0))
	}

	s.syncRaidBossBar(raidID)
	snapRaid, _ := s.RaidByID(raidID)
	return snapRaid
}

func raidBossBarTitle(status RaidStatus, aliveRaiders int, preWaveTicks int32) ChatComponent {
	switch status {
	case RaidStatusVictory:
		return TextComponent("Raid - Victory")
	case RaidStatusDefeat:
		return TextComponent("Raid - Defeat")
	default:
		if preWaveTicks <= 0 && aliveRaiders > 0 && aliveRaiders <= 2 {
			return TextComponent(fmt.Sprintf("Raid - Raiders remaining: %d", aliveRaiders))
		}
		return TextComponent("Raid")
	}
}

func (s *Server) syncRaidBossBar(raidID int32) {
	if s == nil {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil || !r.HasBossBar {
		rm.mu.Unlock()
		return
	}

	barUUID := r.BossBarUUID
	dim := r.Dimension
	cx, cy, cz := r.CenterX, r.CenterY, r.CenterZ
	status := r.Status
	preWave := r.PreWaveTicks
	totalWaveHP := r.TotalWaveHealth

	var aliveCount int
	var sumHP float32
	var staleIDs []int32
	for entityID, rs := range r.Raiders {
		if s.entities == nil || s.entities.Get(entityID) == nil {
			staleIDs = append(staleIDs, entityID)
			continue
		}
		hp := s.MobHealth(entityID)
		if hp <= 0 {
			staleIDs = append(staleIDs, entityID)
			continue
		}
		aliveCount++
		sumHP += hp
		_ = rs
	}
	for _, id := range staleIDs {
		delete(r.Raiders, id)
		delete(rm.raiderIndex, id)
	}
	rm.mu.Unlock()

	var progress float32
	switch status {
	case RaidStatusVictory:
		progress = 1.0
	case RaidStatusDefeat:
		progress = 0.0
	default:
		if preWave > 0 {
			progress = 1.0 - float32(preWave)/float32(RaidPreWaveWarmupTicks)
		} else if totalWaveHP > 0 {
			progress = sumHP / totalWaveHP
		} else {
			progress = 0.0
		}
	}
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}

	title := raidBossBarTitle(status, aliveCount, preWave)
	s.UpdateRuntimeBossBarName(barUUID, title)
	s.UpdateRuntimeBossBarProgress(barUUID, progress)
	s.SyncRuntimeBossBarPlayersInRange(barUUID, dim, cx, cy, cz, DefaultRaidRadius)
}

// --- Raider Death, Victory & Defeat Handling ---

// OnRaiderKilled handles the death of a raider or patrol captain with entityID,
// optionally killed by killer:
//   - If the entity was a Raid Captain, spawns ominous_bottle + white_banner drops
//     and grants "minecraft:adventure/voluntary_exile" to killer.
//   - If the entity belonged to an active Raid, records killer as a raid hero,
//     removes the raider from the wave, updates the Raid Boss Bar, and triggers
//     next wave warmup or Victory if the wave was cleared.
func (s *Server) OnRaiderKilled(entityID int32, killer *PlayerSession) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	var entPos [3]float64
	entDim := world.DimensionOverworld
	var entTypeName string
	hasPos := false
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			entPos = [3]float64{ent.X, ent.Y, ent.Z}
			entDim = ent.EffectiveDimension()
			entTypeName = canonicalResourceName(ent.TypeName)
			hasPos = true
			// Ensure entity is removed if not already removed by combat.go.
			cp := ent.ChunkPos()
			s.entities.Remove(entityID)
			s.BroadcastDimensionChunk(entDim, cp.X, cp.Z, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{entityID}))
		}
	} else if killer != nil {
		snap := killer.Snapshot()
		entPos = [3]float64{snap.X, snap.Y, snap.Z}
		entDim = world.NormalizeDimension(snap.Dimension)
		hasPos = true
	}

	illagerCap := s.IsIllagerCaptain(entityID)

	rm := s.raidManager()
	rm.mu.Lock()
	rs, tracked := rm.raiderIndex[entityID]
	if (!tracked || rs == nil) && !illagerCap && !IsRaiderMobType(entTypeName) {
		rm.mu.Unlock()
		return false
	}
	delete(rm.raiderIndex, entityID)

	var raidID int32
	isCaptain := illagerCap
	var omenAmp int32
	typeName := entTypeName
	if tracked && rs != nil {
		raidID = rs.RaidID
		if rs.IsCaptain {
			isCaptain = true
		}
		omenAmp = rs.BadOmenAmplifier
		if rs.TypeName != "" {
			typeName = rs.TypeName
		}
	}
	if typeName == "" {
		typeName = MobTypePillager
	}
	directGrant := rm.grantBadOmenOnCaptainKill

	if raidID > 0 {
		if r, ok := rm.raids[raidID]; ok && r != nil {
			delete(r.Raiders, entityID)
			if killer != nil {
				r.Heroes[killer.Profile.UUID] = true
			}
		}
	}
	var dropRng *rand.Rand
	if hasPos && rm.rng != nil {
		dropRng = rand.New(rand.NewSource(rm.rng.Int63()))
	}
	rm.mu.Unlock()

	if hasPos {
		drops := RaidLootDropsForRaider(typeName, isCaptain, omenAmp, dropRng)
		for _, drop := range drops {
			dropID, _ := s.SpawnItemEntityInDimension(entDim, entPos[0], entPos[1]+0.25, entPos[2], drop)
			if isCaptain && IsOminousBottleItem(drop) && dropID > 0 {
				s.AssociateDroppedOminousBottleAmplifier(dropID, omenAmp)
			}
		}
	}

	if killer != nil {
		s.TriggerEntityKilled(killer, typeName)
		if isCaptain {
			s.TriggerVoluntaryExile(killer)
			if directGrant {
				s.GrantBadOmenFromCaptainKill(killer, omenAmp)
			}
		}
	}

	if raidID > 0 {
		s.evaluateRaidStateAfterWaveChange(raidID)
	}
	return true
}

func (s *Server) evaluateRaidStateAfterWaveChange(raidID int32) {
	if s == nil {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil || r.Status != RaidStatusOngoing {
		rm.mu.Unlock()
		return
	}

	// Prune any raiders whose entities have died or been removed via AttackEntity.
	for eid := range r.Raiders {
		if s.entities == nil || s.entities.Get(eid) == nil || s.MobHealth(eid) <= 0 {
			delete(r.Raiders, eid)
			delete(rm.raiderIndex, eid)
		}
	}

	alive := len(r.Raiders)
	var becameVictory bool
	var heroes map[[16]byte]bool
	var omenLevel int
	var dim string
	var cx, cy, cz float64

	if alive == 0 && r.PreWaveTicks <= 0 && r.GroupsSpawned > 0 {
		if r.GroupsSpawned < r.TotalWaves {
			r.PreWaveTicks = RaidPreWaveWarmupTicks
		} else {
			r.Status = RaidStatusVictory
			r.PostEndTicks = 0
			becameVictory = true
			omenLevel = r.BadOmenLevel
			dim = r.Dimension
			cx, cy, cz = r.CenterX, r.CenterY, r.CenterZ
			heroes = make(map[[16]byte]bool, len(r.Heroes))
			for u, v := range r.Heroes {
				heroes[u] = v
			}
		}
	}
	rm.mu.Unlock()

	s.syncRaidBossBar(raidID)

	if becameVictory {
		s.grantRaidVictoryRewards(dim, cx, cy, cz, omenLevel, heroes)
	}
}

func (s *Server) celebrateRaidDefeatRaiders(raidID int32) {
	if s == nil || s.entities == nil {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil {
		rm.mu.Unlock()
		return
	}
	ids := make([]int32, 0, len(r.Raiders))
	for eid := range r.Raiders {
		ids = append(ids, eid)
	}
	rm.mu.Unlock()

	for _, eid := range ids {
		s.SetRaiderCelebrating(eid, true)
		if ent := s.entities.Get(eid); ent != nil {
			snd := SoundPillagerCelebrate
			switch canonicalResourceName(ent.TypeName) {
			case MobTypeVindicator:
				snd = SoundVindicatorCelebrate
			case MobTypeEvoker:
				snd = SoundEvokerCelebrate
			case MobTypeWitch:
				snd = SoundWitchCelebrate
			case MobTypeRavager:
				snd = SoundRavagerCelebrate
			}
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(snd, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
	}
}

// StopRaid stops and removes the raid with raidID, removing its runtime boss bar.
func (s *Server) StopRaid(raidID int32) bool {
	if s == nil {
		return false
	}
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil {
		rm.mu.Unlock()
		return false
	}
	r.Status = RaidStatusStopped
	hasBar := r.HasBossBar
	barUUID := r.BossBarUUID
	for eid := range r.Raiders {
		delete(rm.raiderIndex, eid)
	}
	delete(rm.raids, raidID)
	rm.mu.Unlock()

	if hasBar {
		s.RemoveRuntimeBossBar(barUUID)
	}
	return true
}

// --- Server Raid Tick (Omen Conversion, Waves, Raider AI, Boss Bar, Victory/Defeat) ---

// TickRaids advances the server's raid system by one game tick:
//  1. Checks online players for Bad Omen inside villages (converting to Raid Omen)
//     and triggers/absorbs a raid when Raid Omen finishes its countdown.
//  2. Steps active Pillager Patrols and Hero of the Village gift throwing.
//  3. Updates all active raids: checks Peaceful/disableRaids stop, village loss
//     (Defeat), pre-wave warmup -> wave spawn, raider health/death reconciliation,
//     raider movement & combat AI, wave completion -> next wave or Victory, and
//     post-raid cleanup.
func (s *Server) TickRaids() {
	if s == nil {
		return
	}

	if s.Difficulty() == DifficultyPeaceful || s.GameRuleBool("disableRaids") {
		for _, r := range s.ActiveRaids() {
			s.StopRaid(r.ID)
		}
		return
	}

	s.StepIllagerPatrols()
	s.stepHeroOfTheVillageGifts()

	// 1. Check online players for Bad Omen -> Raid Omen and expiring Raid Omen -> Raid start.
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		if p.HasPlayerEffect(EffectBadOmen) {
			s.CheckPlayerBadOmenInVillage(p)
		}
		if inst, ok := p.PlayerEffect(EffectRaidOmen); ok && !inst.IsInfinite() && inst.Duration <= 2 {
			s.TriggerRaidFromBadOmen(p)
		}
	}

	// 2. Snapshot raid IDs to tick.
	rm := s.raidManager()
	rm.mu.Lock()
	if len(rm.raids) == 0 {
		rm.mu.Unlock()
		return
	}
	raidIDs := make([]int32, 0, len(rm.raids))
	for id := range rm.raids {
		raidIDs = append(raidIDs, id)
	}
	rm.mu.Unlock()
	sort.Slice(raidIDs, func(i, j int) bool { return raidIDs[i] < raidIDs[j] })

	for _, id := range raidIDs {
		s.tickSingleRaid(id)
	}
}

func (s *Server) tickSingleRaid(raidID int32) {
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil {
		rm.mu.Unlock()
		return
	}

	r.TicksActive++
	if r.TicksActive >= RaidMaxActiveTicks && r.Status == RaidStatusOngoing {
		rm.mu.Unlock()
		s.StopRaid(raidID)
		return
	}

	if r.Status == RaidStatusVictory || r.Status == RaidStatusDefeat {
		r.PostEndTicks++
		done := r.PostEndTicks >= RaidPostEndCelebrationTicks
		rm.mu.Unlock()
		if done {
			s.StopRaid(raidID)
		} else {
			s.syncRaidBossBar(raidID)
		}
		return
	}

	if r.Status != RaidStatusOngoing {
		rm.mu.Unlock()
		s.StopRaid(raidID)
		return
	}

	dim := r.Dimension
	cx, cy, cz := r.CenterX, r.CenterY, r.CenterZ
	preWave := r.PreWaveTicks
	groupsSpawned := r.GroupsSpawned
	rm.mu.Unlock()

	// Check if the village still has at least one living villager or bed.
	if groupsSpawned > 0 && !s.HasVillagePresenceAt(dim, cx, cy, cz, DefaultRaidRadius) {
		becameDefeat := false
		rm.mu.Lock()
		if live, exists := rm.raids[raidID]; exists && live != nil && live.Status == RaidStatusOngoing {
			live.Status = RaidStatusDefeat
			live.PostEndTicks = 0
			becameDefeat = true
		}
		rm.mu.Unlock()
		if becameDefeat {
			s.celebrateRaidDefeatRaiders(raidID)
		}
		s.syncRaidBossBar(raidID)
		return
	}

	// Advance pre-wave warmup timer and spawn wave when it reaches 0.
	if preWave > 0 {
		shouldSpawn := false
		rm.mu.Lock()
		if live, exists := rm.raids[raidID]; exists && live != nil && live.Status == RaidStatusOngoing {
			live.PreWaveTicks--
			if live.PreWaveTicks <= 0 {
				live.PreWaveTicks = 0
				shouldSpawn = true
			}
		}
		rm.mu.Unlock()

		if shouldSpawn {
			_, _ = s.SpawnNextRaidWave(raidID)
		} else {
			s.syncRaidBossBar(raidID)
		}
		return
	}

	// Step active raiders and reconcile any killed raiders.
	s.stepRaidRaidersAI(raidID, dim, cx, cy, cz)
	s.evaluateRaidStateAfterWaveChange(raidID)
}

func (s *Server) stepRaidRaidersAI(raidID int32, dim string, centerX, centerY, centerZ float64) {
	if s == nil || s.entities == nil {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil || len(r.Raiders) == 0 {
		rm.mu.Unlock()
		return
	}
	hasAliveCaptain := false
	raiderList := make([]*RaiderState, 0, len(r.Raiders))
	for _, rs := range r.Raiders {
		if rs != nil {
			if rs.IsCaptain {
				hasAliveCaptain = true
			}
			cp := *rs
			raiderList = append(raiderList, &cp)
		}
	}
	rm.mu.Unlock()

	targets := s.appendPlayerTargets(nil)
	tr := s.entityTracker()

	for _, rs := range raiderList {
		ent := s.entities.Get(rs.EntityID)
		if ent == nil {
			continue
		}
		hp := s.MobHealth(rs.EntityID)
		if hp <= 0 {
			continue
		}

		// If the raid wave's captain died and dropped an Ominous Banner, allow a
		// surviving illager to pick up the banner and become the new wave captain.
		if !hasAliveCaptain && !rs.IsCaptain && s.TryPromoteRaiderFromDroppedBanner(rs.EntityID) {
			s.MarkRaidCaptain(rs.EntityID, 0)
			hasAliveCaptain = true
		}

		// Determine goal: nearest survival player within RaiderAggroRange, or village center.
		goalX, goalY, goalZ := centerX, centerY, centerZ
		var attackPlayer *PlayerSession
		if pt, found := selectTargetWithinRange(targets, ent.X, ent.Y, ent.Z, RaiderAggroRange); found {
			goalX, goalY, goalZ = pt.x, pt.y, pt.z
			attackPlayer = pt.session
		}

		if rs.TypeName == MobTypeRavager && s.IsRavagerEntityImmobile2612(rs.EntityID) {
			continue
		}

		feetY := int(math.Floor(ent.Y + 0.01))
		stopDist := 1.4
		if rs.TypeName == MobTypePillager || rs.TypeName == MobTypeEvoker || rs.TypeName == MobTypeWitch {
			stopDist = 6.0
		}

		tr.mu.Lock()
		mem := tr.mobStateFor(rs.EntityID, tr.aiTickID)
		if mem.attackCooldown > 0 {
			mem.attackCooldown--
		}
		nx, ny, nz, nyaw := stepHostileChaseToward(
			s.chunks, mem, ent.X, feetY, ent.Z, ent.Yaw,
			goalX, goalY, goalZ, RaiderChaseSpeed, stopDist,
		)
		canAttack := mem.attackCooldown <= 0
		if canAttack && attackPlayer != nil {
			dist := math.Sqrt((goalX-nx)*(goalX-nx) + (goalY-ny)*(goalY-ny) + (goalZ-nz)*(goalZ-nz))
			reach := RaiderMeleeReach
			if rs.TypeName == MobTypePillager || rs.TypeName == MobTypeEvoker || rs.TypeName == MobTypeWitch {
				reach = RaiderRangedReach
			}
			if dist <= reach {
				mem.attackCooldown = RaiderAttackCooldownTicks
			} else {
				canAttack = false
			}
		} else {
			canAttack = false
		}
		tr.mu.Unlock()

		if nx != ent.X || ny != ent.Y || nz != ent.Z || nyaw != ent.Yaw {
			s.entities.Update(rs.EntityID, func(e *world.Entity) {
				e.X = nx
				e.Y = ny
				e.Z = nz
				e.Yaw = nyaw
			})
		}

		if canAttack && attackPlayer != nil {
			if rs.TypeName == MobTypeRavager {
				s.ensureIllagerOrRaiderState(rs.EntityID, MobTypeRavager, false)
				im := s.illagerManager()
				im.mu.Lock()
				if rst := im.ravagers[rs.EntityID]; rst != nil {
					rst.AttackTicks = RavagerAttackTickDuration2612
				}
				im.mu.Unlock()
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
					EncodeEntityEventPacket(rs.EntityID, EntityEventRavagerAttack))
				s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundRavagerAttack, SoundSourceHostile, nx, ny, nz, 1.0, 1.0, 0))
			}
			s.AttackPlayerFromMob(rs.EntityID, rs.TypeName, nx, nz, attackPlayer, RaiderBaseAttackDamage(rs.TypeName))
		}
	}
}
