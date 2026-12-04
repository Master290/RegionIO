package server

import (
	"errors"
	"fmt"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Raid Wave Composition & Difficulty Scaling ---

// RaidWaveMember describes one raider to spawn in a raid wave.
type RaidWaveMember struct {
	TypeName  string
	IsCaptain bool
}

// RaidWaveCountForDifficulty returns the base number of raid waves for a world
// difficulty (matching vanilla Raid.getNumGroups):
//   - Peaceful: 0
//   - Easy:     3
//   - Normal:   5
//   - Hard:     7
func RaidWaveCountForDifficulty(diff Difficulty) int {
	switch diff {
	case DifficultyPeaceful:
		return 0
	case DifficultyEasy:
		return 3
	case DifficultyNormal:
		return 5
	case DifficultyHard:
		return 7
	default:
		return 5
	}
}

// TotalRaidWaveCount returns the total number of waves for a raid at diff and
// badOmenLevel (1..5), adding +1 bonus wave when badOmenLevel > 1.
func TotalRaidWaveCount(diff Difficulty, badOmenLevel int) int {
	base := RaidWaveCountForDifficulty(diff)
	if base <= 0 {
		return 0
	}
	if badOmenLevel > 1 {
		return base + 1
	}
	return base
}

// vanillaRaidWaveTable matches net.minecraft.world.entity.raid.Raid.RaiderType.spawnsPerWaveBeforeBonus
// for waves 1..7 (index 0..6) plus index 7 for the bonus wave.
type waveSpawnCounts struct {
	pillagers   int
	vindicators int
	evokers     int
	ravagers    int
	witches     int
}

var vanillaRaidWaveTable = [8]waveSpawnCounts{
	// Wave 1
	{pillagers: 4, vindicators: 0, evokers: 0, ravagers: 0, witches: 0},
	// Wave 2
	{pillagers: 3, vindicators: 2, evokers: 0, ravagers: 0, witches: 0},
	// Wave 3
	{pillagers: 3, vindicators: 0, evokers: 0, ravagers: 1, witches: 0},
	// Wave 4
	{pillagers: 4, vindicators: 1, evokers: 0, ravagers: 0, witches: 3},
	// Wave 5
	{pillagers: 4, vindicators: 4, evokers: 1, ravagers: 1, witches: 0},
	// Wave 6
	{pillagers: 4, vindicators: 2, evokers: 1, ravagers: 0, witches: 1},
	// Wave 7
	{pillagers: 2, vindicators: 5, evokers: 2, ravagers: 2, witches: 1},
	// Wave 8 (Bonus wave for Bad Omen II+)
	{pillagers: 4, vindicators: 5, evokers: 2, ravagers: 2, witches: 2},
}

// RollRaidWaveMembers returns the list of raiders to spawn for 1-indexed wave
// (1..8). Exactly one raider in the wave is marked as the wave's Raid Captain.
func RollRaidWaveMembers(wave int, diff Difficulty, bonusWave bool, rng *rand.Rand) []RaidWaveMember {
	if diff == DifficultyPeaceful || wave < 1 {
		return nil
	}
	idx := wave - 1
	if bonusWave && idx >= 7 {
		idx = 7
	} else if idx > 6 {
		idx = 6
	}
	counts := vanillaRaidWaveTable[idx]

	// Add vanilla random bonus (+0..1 pillager/vindicator, +1 witch on Normal/Hard after wave 3).
	if rng != nil {
		counts.pillagers += rng.Intn(2)
		if wave >= 2 && diff >= DifficultyNormal {
			counts.vindicators += rng.Intn(2)
		}
		if wave >= 3 && diff == DifficultyHard && counts.witches == 0 {
			counts.witches = 1
		}
	}

	var members []RaidWaveMember
	appendType := func(typeName string, n int) {
		for i := 0; i < n; i++ {
			members = append(members, RaidWaveMember{TypeName: typeName})
		}
	}
	appendType(MobTypePillager, counts.pillagers)
	appendType(MobTypeVindicator, counts.vindicators)
	appendType(MobTypeEvoker, counts.evokers)
	appendType(MobTypeRavager, counts.ravagers)
	appendType(MobTypeWitch, counts.witches)

	if len(members) > 0 {
		// Designate the first illager (pillager/vindicator/evoker) as wave captain.
		captainAssigned := false
		for i := range members {
			switch members[i].TypeName {
			case MobTypePillager, MobTypeVindicator, MobTypeEvoker:
				members[i].IsCaptain = true
				captainAssigned = true
			}
			if captainAssigned {
				break
			}
		}
		if !captainAssigned {
			members[0].IsCaptain = true
		}
	}
	return members
}

// --- Spawning Raiders & Raid Captains ---

// SpawnRaiderMob spawns a raider mob of typeName at (x, y, z), initializes its
// vanilla raider max health (e.g. 100 HP for ravager, 24 HP for illagers, 26 HP
// for witch), registers it in the raid/captain tracker, and broadcasts PlayAddEntity.
func (s *Server) SpawnRaiderMob(x, y, z float64, typeName string, isCaptain bool, raidID int32, wave int) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	norm := canonicalResourceName(typeName)
	if !IsRaiderMobType(norm) {
		return 0, fmt.Errorf("server: %q is not a raider mob type", norm)
	}

	// Try Agent A's SpawnMob first; if the entity type ID is not in mobs.go's
	// fallback table, add the entity directly using ResolveRaiderEntityTypeID.
	entityID, err := s.SpawnMob(x, y, z, norm)
	if err != nil || entityID <= 0 {
		typeID := ResolveRaiderEntityTypeID(norm)
		if typeID < 0 {
			return 0, fmt.Errorf("server: unknown raider entity type %q", norm)
		}
		entityID = s.entities.Add(&world.Entity{
			TypeID:   typeID,
			TypeName: norm,
			X:        x,
			Y:        y,
			Z:        z,
			OnGround: true,
		})
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastChunk(cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		}
	}

	maxHP := RaiderMaxHealth(norm)
	s.SetMobHealth(entityID, maxHP)
	s.ensureIllagerOrRaiderState(entityID, norm, isCaptain)

	rm := s.raidManager()
	rm.mu.Lock()
	rs := &RaiderState{
		EntityID:         entityID,
		TypeName:         norm,
		RaidID:           raidID,
		Wave:             wave,
		IsCaptain:        isCaptain,
		BadOmenAmplifier: 0,
		MaxHealth:        maxHP,
	}
	rm.raiderIndex[entityID] = rs
	if raidID > 0 {
		if r, ok := rm.raids[raidID]; ok && r != nil {
			r.Raiders[entityID] = rs
		}
	}
	rm.mu.Unlock()

	return entityID, nil
}

// SpawnPatrolCaptain spawns a standalone raid captain (e.g. a pillager patrol
// leader) at (x, y, z) whose death drops an ominous_bottle with badOmenAmplifier
// (0..4) and grants the "Voluntary Exile" advancement.
func (s *Server) SpawnPatrolCaptain(x, y, z float64, typeName string, badOmenAmplifier int32) (int32, error) {
	if typeName == "" {
		typeName = MobTypePillager
	}
	id, err := s.SpawnRaiderMob(x, y, z, typeName, true, 0, 0)
	if err != nil {
		return 0, err
	}
	s.MarkRaidCaptain(id, badOmenAmplifier)
	return id, nil
}

// MarkRaidCaptain marks entityID as a raid captain carrying an Ominous Banner
// with the specified Bad Omen amplifier (0..4).
func (s *Server) MarkRaidCaptain(entityID int32, badOmenAmplifier int32) {
	if s == nil || entityID <= 0 {
		return
	}
	amp := clampBadOmenAmplifier(badOmenAmplifier)
	typeName := MobTypePillager
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			typeName = canonicalResourceName(ent.TypeName)
		}
	}
	s.ensureIllagerOrRaiderState(entityID, typeName, true)
	rm := s.raidManager()
	rm.mu.Lock()
	rs, ok := rm.raiderIndex[entityID]
	if !ok || rs == nil {
		rs = &RaiderState{
			EntityID:  entityID,
			TypeName:  typeName,
			MaxHealth: RaiderMaxHealth(typeName),
		}
		rm.raiderIndex[entityID] = rs
	}
	rs.IsCaptain = true
	rs.BadOmenAmplifier = amp
	rm.mu.Unlock()
}

// IsRaidCaptain reports whether entityID is a Raid Captain and returns its
// Bad Omen amplifier (0..4).
func (s *Server) IsRaidCaptain(entityID int32) (isCaptain bool, badOmenAmplifier int32) {
	if s == nil || entityID <= 0 {
		return false, 0
	}
	rm := s.raidManager()
	rm.mu.Lock()
	rs, ok := rm.raiderIndex[entityID]
	if ok && rs != nil && rs.IsCaptain {
		amp := rs.BadOmenAmplifier
		rm.mu.Unlock()
		return true, amp
	}
	rm.mu.Unlock()
	if s.IsIllagerCaptain(entityID) {
		return true, 0
	}
	return false, 0
}

// IsIllagerCaptain reports whether entityID is marked as a captain in the
// server's illager behavior tracker.
func (s *Server) IsIllagerCaptain(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st, ok := s.GetIllagerState(entityID)
	return ok && st.IsCaptain
}

// RaiderEntityDataPacket returns the SynchedEntityData packet payload for a
// raider/illager/witch/vex entity (celebrating flag, crossbow charge, spell
// casting, witch potion drinking, vex charging), or nil if not applicable.
func (s *Server) RaiderEntityDataPacket(entityID int32) []byte {
	if s == nil || s.entities == nil || entityID <= 0 {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return nil
	}
	norm := canonicalResourceName(ent.TypeName)
	switch norm {
	case MobTypePillager:
		mgr := s.illagerManager()
		mgr.mu.RLock()
		st := mgr.illagers[entityID]
		celebrating := false
		charging := false
		if st != nil {
			celebrating = st.Celebrating
			charging = st.ChargingCrossbow
		}
		mgr.mu.RUnlock()
		return EncodePillagerDataPacket(entityID, celebrating, charging)
	case MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner:
		mgr := s.illagerManager()
		mgr.mu.RLock()
		st := mgr.illagers[entityID]
		celebrating := false
		spell := byte(IllagerSpellNone)
		if st != nil {
			celebrating = st.Celebrating
			spell = st.ActiveSpell
		}
		mgr.mu.RUnlock()
		return EncodeSpellcasterDataPacket(entityID, celebrating, spell)
	case MobTypeWitch:
		mgr := s.illagerManager()
		mgr.mu.RLock()
		st := mgr.witches[entityID]
		drinking := false
		if st != nil {
			drinking = st.Drinking
		}
		mgr.mu.RUnlock()
		return EncodeWitchDataPacket(entityID, false, drinking)
	case MobTypeVex:
		mgr := s.illagerManager()
		mgr.mu.RLock()
		st := mgr.vexes[entityID]
		charging := false
		if st != nil {
			charging = st.Charging
		}
		mgr.mu.RUnlock()
		return EncodeVexDataPacket(entityID, charging)
	default:
		return nil
	}
}

// RaiderEquipmentPacket returns the PlaySetEquipment packet payload for an
// illager/raider/vex (mainhand crossbow/iron_axe/iron_sword and Ominous Banner
// on head when the entity is a Raid or Patrol Captain), or nil if none.
func (s *Server) RaiderEquipmentPacket(entityID int32) []byte {
	if s == nil || s.entities == nil || entityID <= 0 {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return nil
	}
	norm := canonicalResourceName(ent.TypeName)
	switch norm {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner:
		isCap, _ := s.IsRaidCaptain(entityID)
		return EncodeIllagerEquipmentPacket(entityID, DefaultIllagerMainHandWeapon(norm), isCap)
	case MobTypeVex:
		return EncodeIllagerEquipmentPacket(entityID, DefaultIllagerMainHandWeapon(MobTypeVex), false)
	default:
		return nil
	}
}

// SetRaiderCelebrating sets the Celebrating state on an illager or witch and
// broadcasts its updated SynchedEntityData packet to nearby viewers.
func (s *Server) SetRaiderCelebrating(entityID int32, celebrating bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	norm := canonicalResourceName(ent.TypeName)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	switch norm {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner:
		if st := mgr.illagers[entityID]; st != nil {
			st.Celebrating = celebrating
		}
	}
	mgr.mu.Unlock()
	if pkt := s.RaiderEntityDataPacket(entityID); len(pkt) > 0 {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB, pkt)
	}
}

// TrySpawnNaturalIllagerPatrol attempts to spawn a natural Overworld pillager
// patrol (captain with Ominous Banner + 1..4 pillager followers) 24..48 blocks
// from an eligible Overworld player who is not inside a village, respecting
// Peaceful difficulty and the doPatrolSpawning game rule.
func (s *Server) TrySpawnNaturalIllagerPatrol(rng *rand.Rand) (patrolID int32, memberIDs []int32, ok bool) {
	if s == nil || s.entities == nil {
		return 0, nil, false
	}
	diff := s.Difficulty()
	if diff == DifficultyPeaceful || !s.GameRuleBool("doPatrolSpawning") {
		return 0, nil, false
	}
	if rng == nil {
		rm := s.raidManager()
		rm.mu.Lock()
		rng = rand.New(rand.NewSource(rm.rng.Int63()))
		rm.mu.Unlock()
	}

	var targetPlayer *PlayerSession
	for _, sess := range s.onlinePlayersSnapshot() {
		if sess == nil || sess.IsDead() {
			continue
		}
		snap := sess.Snapshot()
		if snap.GameMode == GameModeSpectator || world.NormalizeDimension(snap.Dimension) != world.DimensionOverworld {
			continue
		}
		if _, _, _, _, _, inVillage := s.FindVillageCenterNear(world.DimensionOverworld, snap.X, snap.Y, snap.Z, VillageDetectionRadius); inVillage {
			continue
		}
		targetPlayer = sess
		break
	}
	if targetPlayer == nil {
		return 0, nil, false
	}
	snap := targetPlayer.Snapshot()

	// Avoid spawning another patrol if one is already active near this player.
	mgr := s.illagerManager()
	mgr.mu.RLock()
	for _, pat := range mgr.patrols {
		if pat == nil || world.NormalizeDimension(pat.Dimension) != world.DimensionOverworld {
			continue
		}
		if lead := s.entities.Get(pat.LeaderID); lead != nil {
			dx := lead.X - snap.X
			dz := lead.Z - snap.Z
			if dx*dx+dz*dz <= 64.0*64.0 {
				mgr.mu.RUnlock()
				return 0, nil, false
			}
		}
	}
	mgr.mu.RUnlock()

	const (
		patrolSpawnMinRadius = 24.0
		patrolSpawnMaxRadius = 48.0
	)
	dist := patrolSpawnMinRadius
	if rng != nil {
		dist += rng.Float64() * (patrolSpawnMaxRadius - patrolSpawnMinRadius)
	}
	angle := 0.0
	if rng != nil {
		angle = rng.Float64() * 2.0 * math.Pi
	}
	sx := snap.X + math.Cos(angle)*dist
	sz := snap.Z + math.Sin(angle)*dist
	sy := s.findRaidSpawnY(int(math.Floor(sx)), int(math.Floor(snap.Y)), int(math.Floor(sz)))

	memberCount := 2
	switch diff {
	case DifficultyNormal:
		memberCount = 3
	case DifficultyHard:
		memberCount = 4
	}
	pid, _, ids, err := s.SpawnIllagerPatrol(world.DimensionOverworld, sx, sy, sz, memberCount, 0, rng)
	if err != nil || pid <= 0 || len(ids) == 0 {
		return 0, nil, false
	}
	s.MarkRaidCaptain(ids[0], 0)
	return pid, ids, true
}

// StepIllagerPatrols advances active pillager patrols: promotes surviving
// followers or banner pickers when a patrol leader dies, and marches the patrol
// leader toward its patrol waypoint when not engaged in combat.
func (s *Server) StepIllagerPatrols() {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.patrols) == 0 {
		mgr.mu.RUnlock()
		return
	}
	patrolIDs := make([]int32, 0, len(mgr.patrols))
	for id := range mgr.patrols {
		patrolIDs = append(patrolIDs, id)
	}
	mgr.mu.RUnlock()

	for _, pid := range patrolIDs {
		mgr.mu.Lock()
		pat, exists := mgr.patrols[pid]
		if !exists || pat == nil {
			mgr.mu.Unlock()
			continue
		}
		alive := make([]int32, 0, len(pat.MemberIDs))
		for _, mid := range pat.MemberIDs {
			if ent := s.entities.Get(mid); ent != nil && s.MobHealth(mid) > 0 {
				alive = append(alive, mid)
			}
		}
		if len(alive) == 0 {
			delete(mgr.patrols, pid)
			mgr.mu.Unlock()
			continue
		}
		pat.MemberIDs = alive
		leaderID := pat.LeaderID
		leaderAlive := false
		for _, mid := range alive {
			if mid == leaderID {
				leaderAlive = true
				break
			}
		}
		targetX, targetZ := pat.TargetX, pat.TargetZ
		dim := pat.Dimension
		mgr.mu.Unlock()

		if !leaderAlive {
			promoted := int32(0)
			for _, mid := range alive {
				if s.TryPromoteRaiderFromDroppedBanner(mid) {
					promoted = mid
					break
				}
			}
			if promoted == 0 {
				promoted = alive[0]
				s.PromoteRaiderToCaptain(promoted, 0)
			}
			s.MarkRaidCaptain(promoted, 0)
			mgr.mu.Lock()
			if live := mgr.patrols[pid]; live != nil {
				live.LeaderID = promoted
			}
			mgr.mu.Unlock()
			leaderID = promoted
		}

		leaderEnt := s.entities.Get(leaderID)
		if leaderEnt == nil {
			continue
		}
		// Only march along the waypoint if no survival player is within aggro range.
		targets := s.appendPlayerTargets(nil)
		if _, engaged := selectTargetWithinRange(targets, leaderEnt.X, leaderEnt.Y, leaderEnt.Z, RaiderAggroRange); engaged {
			continue
		}
		dx := targetX - leaderEnt.X
		dz := targetZ - leaderEnt.Z
		if dx*dx+dz*dz <= 6.25 {
			mgr.mu.Lock()
			if live := mgr.patrols[pid]; live != nil {
				live.TargetX = leaderEnt.X + 24.0
				live.TargetZ = leaderEnt.Z + 24.0
				targetX, targetZ = live.TargetX, live.TargetZ
			}
			mgr.mu.Unlock()
		}
		cache := s.DimensionChunks(dim)
		feetY := int(math.Floor(leaderEnt.Y + 0.01))
		s.stepEntityTowardPoint(leaderEnt, cache, feetY, targetX, leaderEnt.Y, targetZ, RaiderChaseSpeed*0.75, 1.5)
	}
}

// RaidLootDropsForRaider returns the vanilla item drops for a killed raider of
// typeName, including 1x ominous_bottle and 1x white_banner (Ominous Banner)
// when isCaptain is true.
func RaidLootDropsForRaider(typeName string, isCaptain bool, badOmenAmp int32, rng *rand.Rand) []world.ItemStack {
	var drops []world.ItemStack
	switch canonicalResourceName(typeName) {
	case MobTypePillager:
		arrows := int32(1)
		if rng != nil {
			arrows = int32(rng.Intn(3))
		}
		if arrows > 0 {
			if st := world.NewNamedItemStack("minecraft:arrow", arrows); !st.IsEmpty() {
				drops = append(drops, st)
			}
		}
	case MobTypeVindicator:
		if st := world.NewNamedItemStack("minecraft:emerald", 1); !st.IsEmpty() {
			drops = append(drops, st)
		}
	case MobTypeEvoker:
		if st := world.NewNamedItemStack("minecraft:totem_of_undying", 1); !st.IsEmpty() {
			drops = append(drops, st)
		}
		if st := world.NewNamedItemStack("minecraft:emerald", 1); !st.IsEmpty() {
			drops = append(drops, st)
		}
	case MobTypeRavager:
		if st := world.NewNamedItemStack("minecraft:saddle", 1); !st.IsEmpty() {
			drops = append(drops, st)
		}
	case MobTypeWitch:
		for _, itemID := range []string{"minecraft:redstone", "minecraft:glowstone_dust", "minecraft:gunpowder", "minecraft:glass_bottle"} {
			if st := world.NewNamedItemStack(itemID, 1); !st.IsEmpty() {
				drops = append(drops, st)
				break
			}
		}
	}

	if isCaptain {
		if bottle := world.NewNamedItemStack(ItemOminousBottle, 1); !bottle.IsEmpty() {
			drops = append(drops, bottle)
		}
		if banner := world.NewNamedItemStack(ItemWhiteBanner, 1); !banner.IsEmpty() {
			drops = append(drops, banner)
		}
	}
	return drops
}

// --- Raid Wave Spawning & Boss Bar Synchronization ---

// SpawnNextRaidWave immediately spawns the next wave of raiders for raidID,
// updating GroupsSpawned, TotalWaveHealth, and the Raid Boss Bar.
func (s *Server) SpawnNextRaidWave(raidID int32) (spawnedIDs []int32, err error) {
	if s == nil {
		return nil, errors.New("server: nil server")
	}
	diff := s.Difficulty()
	if diff == DifficultyPeaceful {
		return nil, errors.New("server: cannot spawn raid wave in peaceful difficulty")
	}

	rm := s.raidManager()
	rm.mu.Lock()
	r, ok := rm.raids[raidID]
	if !ok || r == nil {
		rm.mu.Unlock()
		return nil, errors.New("server: raid not found")
	}
	if r.Status != RaidStatusOngoing {
		rm.mu.Unlock()
		return nil, errors.New("server: raid is not ongoing")
	}
	nextWave := r.GroupsSpawned + 1
	baseWaves := RaidWaveCountForDifficulty(diff)
	isBonus := nextWave > baseWaves
	members := RollRaidWaveMembers(nextWave, diff, isBonus, rm.rng)
	centerX, centerY, centerZ := r.CenterX, r.CenterY, r.CenterZ
	baseAngle := 0.0
	if rm.rng != nil {
		baseAngle = rm.rng.Float64() * 2.0 * math.Pi
	}
	rm.mu.Unlock()

	if len(members) == 0 {
		return nil, errors.New("server: empty wave member list")
	}

	// Pick a wave spawn origin on the perimeter around the village center.
	spawnRadius := RaidWaveSpawnMinRadius
	originX := centerX + math.Cos(baseAngle)*spawnRadius
	originZ := centerZ + math.Sin(baseAngle)*spawnRadius
	originY := s.findRaidSpawnY(int(math.Floor(originX)), int(math.Floor(centerY)), int(math.Floor(originZ)))

	var totalHP float32
	ravagerOrdinal := 0
	normalGroups := RaidWaveCountForDifficulty(DifficultyNormal)
	hardGroups := RaidWaveCountForDifficulty(DifficultyHard)
	for i, m := range members {
		offsetX := float64((i%3)-1) * 1.5
		offsetZ := float64((i/3)-1) * 1.5
		sx := originX + offsetX
		sz := originZ + offsetZ
		sy := s.findRaidSpawnY(int(math.Floor(sx)), int(math.Floor(originY)), int(math.Floor(sz)))

		id, spawnErr := s.SpawnRaiderMob(sx, sy, sz, m.TypeName, m.IsCaptain, raidID, nextWave)
		if spawnErr != nil {
			continue
		}
		spawnedIDs = append(spawnedIDs, id)
		totalHP += RaiderMaxHealth(m.TypeName)

		// Vanilla `Raid.spawnGroup` (`26.1.2.jar`):
		//   - Wave == Normal groups (Wave 5): Ravager spawns with a Pillager rider.
		//   - Wave >= Hard groups (Wave 7+): 1st Ravager has an Evoker rider; subsequent Ravagers have Vindicator riders.
		if canonicalResourceName(m.TypeName) == MobTypeRavager {
			s.ensureIllagerOrRaiderState(id, MobTypeRavager, false)
			var riderType string
			if nextWave == normalGroups {
				riderType = MobTypePillager
			} else if nextWave >= hardGroups {
				if ravagerOrdinal == 0 {
					riderType = MobTypeEvoker
				} else {
					riderType = MobTypeVindicator
				}
			}
			ravagerOrdinal++
			if riderType != "" {
				if riderID, rErr := s.SpawnRaiderMob(sx, sy+RavagerPassengerOffsetY2612, sz, riderType, false, raidID, nextWave); rErr == nil && riderID > 0 {
					s.ensureIllagerOrRaiderState(riderID, riderType, false)
					s.MountIllagerOnRavager(id, riderID)
					spawnedIDs = append(spawnedIDs, riderID)
					totalHP += RaiderMaxHealth(riderType)
				}
			}
		}
	}

	rm.mu.Lock()
	if live, exists := rm.raids[raidID]; exists && live != nil {
		live.GroupsSpawned = nextWave
		live.PreWaveTicks = 0
		live.TotalWaveHealth = totalHP
	}
	rm.mu.Unlock()

	cx := int32(int64(math.Floor(originX)) >> 4)
	cz := int32(int64(math.Floor(originZ)) >> 4)
	s.BroadcastChunk(cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:event.raid.horn", SoundSourceHostile, originX, originY, originZ, 16.0, 1.0, 0))

	s.syncRaidBossBar(raidID)
	return spawnedIDs, nil
}

func (s *Server) findRaidSpawnY(bx, refY, bz int) float64 {
	if s == nil || s.chunks == nil {
		return float64(refY)
	}
	if ny, ok := findWalkableColumnNearY(s.chunks, bx, refY, bz); ok {
		return float64(ny)
	}
	return float64(refY)
}
