package server

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path/filepath"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Charge Jump, Riding & Fall Damage ---

// ComputeEquineJumpScale converts a player's horse jump bar charge (0..100) into
// the vanilla PlayerRideableJumping jump scale in [0.0, 1.0]:
//   - jumpPower >= 90 -> 1.0
//   - jumpPower < 90  -> 0.4 + 0.4 * jumpPower / 90.0
func ComputeEquineJumpScale(jumpPower int32) float64 {
	if jumpPower <= 0 {
		return 0
	}
	if jumpPower >= 90 {
		return 1.0
	}
	return 0.4 + 0.4*float64(jumpPower)/90.0
}

// ComputeEquineJumpImpulse computes the vertical (vy) and forward (vx, vz)
// velocity impulse when a saddled equine executes a charged jump with
// jumpPower (0..100).
func ComputeEquineJumpImpulse(jumpStrength, movementSpeed float64, yaw float32, jumpPower int32, sprinting bool) (vx, vy, vz float64) {
	scale := ComputeEquineJumpScale(jumpPower)
	if scale <= 0 {
		return 0, 0, 0
	}
	vy = jumpStrength * scale
	rad := float64(yaw) * (math.Pi / 180.0)
	forward := movementSpeed * scale
	if sprinting {
		forward += 0.2 * scale
	}
	vx = -math.Sin(rad) * forward
	vz = math.Cos(rad) * forward
	return vx, vy, vz
}

// ComputeEquineFallDamage computes the fall damage for an equine/llama with
// jumpStrength falling fallDistance blocks:
//
//	ceil((fallDistance * 0.5 - 3.0) * (1.0 - (jumpStrength - 0.4) * 0.5))
//
// In vanilla AbstractHorse.calculateFallDamage, horses take half normal fall
// damage and high-jump horses have a higher safe fall threshold.
func ComputeEquineFallDamage(fallDistance, jumpStrength float64) float32 {
	safeBonus := 0.0
	if jumpStrength > 0.4 {
		safeBonus = (jumpStrength - 0.4) * 2.5
	}
	raw := math.Ceil(fallDistance*0.5 - 3.0 - safeBonus)
	if raw <= 0 {
		return 0
	}
	return float32(raw)
}

// ExecuteEquineJump performs a charged jump on a tamed, saddled horse/donkey/
// mule/skeleton_horse/zombie_horse with jumpPower in 1..100, setting the
// rearing/standing flag briefly, applying vertical + forward velocity, and
// playing `entity.horse.jump`.
func (s *Server) ExecuteEquineJump(entityID, jumpPower int32) (vx, vy, vz float64, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 || jumpPower <= 0 {
		return 0, 0, 0, false
	}
	if jumpPower > 100 {
		jumpPower = 100
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0, 0, 0, false
	}
	norm := canonicalResourceName(ent.TypeName)
	switch norm {
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse:
	default:
		return 0, 0, 0, false
	}
	tst, hasTamed := s.GetTamedMobState(entityID)
	if !hasTamed || !tst.Tamed || (!tst.Saddled && norm != MobTypeSkeletonHorse && norm != MobTypeZombieHorse) {
		return 0, 0, 0, false
	}
	est := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	est.JumpPower = jumpPower
	est.RearingTicks = 10
	jumpStr := est.JumpStrength
	moveSpd := est.MovementSpeed
	mgr.mu.Unlock()

	vx, vy, vz = ComputeEquineJumpImpulse(jumpStr, moveSpd, ent.Yaw, jumpPower, jumpPower >= 90)
	s.entities.Update(entityID, func(e *world.Entity) {
		e.OnGround = false
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
		EncodeSetEntityMotionPacket(entityID, vx, vy, vz))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundHorseJump, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 0.4, 1.0, 0))
	s.broadcastTamedMobMetadata(ent, tst)
	return vx, vy, vz, true
}

// MountEquine mounts riderEntityID onto an adult horse/donkey/mule/llama/
// skeleton_horse/zombie_horse and broadcasts ClientboundSetPassengersPacket.
func (s *Server) MountEquine(riderEntityID, equineEntityID int32) bool {
	if s == nil || s.entities == nil || riderEntityID <= 0 || equineEntityID <= 0 || s.IsMobBaby(equineEntityID) {
		return false
	}
	ent := s.entities.Get(equineEntityID)
	if ent == nil || !IsHorseLikeMob(ent.TypeName) {
		return false
	}
	est := s.ensureEquineState(equineEntityID, ent.TypeName, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	est.RiderEntityID = riderEntityID
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetPassengersCB,
		EncodeSetPassengersPacket(equineEntityID, []int32{riderEntityID}))
	return true
}

// DismountEquine dismounts any current rider from equineEntityID and broadcasts
// an empty ClientboundSetPassengersPacket.
func (s *Server) DismountEquine(equineEntityID int32) bool {
	if s == nil || s.entities == nil || equineEntityID <= 0 {
		return false
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	est := mgr.equines[equineEntityID]
	if est == nil || est.RiderEntityID == 0 {
		mgr.mu.Unlock()
		return false
	}
	est.RiderEntityID = 0
	mgr.mu.Unlock()

	if ent := s.entities.Get(equineEntityID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetPassengersCB,
			EncodeSetPassengersPacket(equineEntityID, nil))
	}
	return true
}

// EquineRider returns the entity ID currently riding equineEntityID, or 0 if unridden.
func (s *Server) EquineRider(equineEntityID int32) int32 {
	st, ok := s.GetEquineState(equineEntityID)
	if !ok {
		return 0
	}
	return st.RiderEntityID
}

// --- Zombie Horse, Skeleton Horse & Skeleton Trap ---

// SpawnSkeletonHorse spawns a `minecraft:skeleton_horse` (ID 116) at (x, y, z)
// in dimension with 15.0 HP and speed 0.2.
func (s *Server) SpawnSkeletonHorse(dimension string, x, y, z float64, tamed bool) (int32, error) {
	id, err := s.SpawnMobInDimension(dimension, x, y, z, MobTypeSkeletonHorse)
	if err != nil {
		return 0, err
	}
	if tamed {
		st := s.ensureTamedMobState(id, MobTypeSkeletonHorse)
		mgr := s.tamedManager()
		mgr.mu.Lock()
		st.Tamed = true
		st.Saddled = true
		snap := *st
		mgr.mu.Unlock()
		if ent := s.entities.Get(id); ent != nil {
			s.broadcastTamedMobMetadata(ent, snap)
		}
	}
	return id, nil
}

// SpawnZombieHorse spawns a `minecraft:zombie_horse` (ID 151) at (x, y, z) in
// dimension with 15.0 HP and speed 0.2.
func (s *Server) SpawnZombieHorse(dimension string, x, y, z float64, tamed bool) (int32, error) {
	id, err := s.SpawnMobInDimension(dimension, x, y, z, MobTypeZombieHorse)
	if err != nil {
		return 0, err
	}
	if tamed {
		st := s.ensureTamedMobState(id, MobTypeZombieHorse)
		mgr := s.tamedManager()
		mgr.mu.Lock()
		st.Tamed = true
		st.Saddled = true
		snap := *st
		mgr.mu.Unlock()
		if ent := s.entities.Get(id); ent != nil {
			s.broadcastTamedMobMetadata(ent, snap)
		}
	}
	return id, nil
}

// SpawnSkeletonTrapHorse spawns a `minecraft:skeleton_horse` with
// `SkeletonTrap = true` (as spawned by a lightning strike during a thunderstorm).
func (s *Server) SpawnSkeletonTrapHorse(dimension string, x, y, z float64) (int32, error) {
	id, err := s.SpawnSkeletonHorse(dimension, x, y, z, false)
	if err != nil {
		return 0, err
	}
	est := s.ensureEquineState(id, MobTypeSkeletonHorse, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	est.SkeletonTrap = true
	est.SkeletonTrapTime = 0
	mgr.mu.Unlock()
	return id, nil
}

// TrySpawnSkeletonTrapOnLightning rolls for spawning a Skeleton Trap horse when
// lightning strikes at (x, y, z) in dimension during a thunderstorm (matching
// vanilla ServerLevel.tickChunk: 0.75%..6.75% chance on Easy..Hard, or 100% if
// forceSpawn is true). If a `minecraft:lightning_rod` is within 128 blocks,
// the lightning bolt is redirected to the rod (`RedirectLightningToRod`) and no
// natural skeleton trap spawns.
func (s *Server) TrySpawnSkeletonTrapOnLightning(dimension string, x, y, z float64, forceSpawn bool, rng *rand.Rand) (int32, bool) {
	if s == nil || s.Difficulty() == DifficultyPeaceful {
		return 0, false
	}
	bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	if _, _, _, redirected := s.RedirectLightningToCopperRod(dimension, bx, by, bz, 128); redirected && !forceSpawn {
		return 0, false
	}
	if _, _, _, redirected := s.RedirectLightningToRod(dimension, bx, by, bz); redirected && !forceSpawn {
		return 0, false
	}
	if !forceSpawn {
		chance := 0.03
		switch s.Difficulty() {
		case DifficultyEasy:
			chance = 0.015
		case DifficultyHard:
			chance = 0.0675
		}
		if rng != nil && rng.Float64() >= chance {
			return 0, false
		}
	}
	id, err := s.SpawnSkeletonTrapHorse(dimension, x, y, z)
	return id, err == nil && id > 0
}

// SpawnLightningBolt spawns a `minecraft:lightning_bolt` (ID 77) in dimension,
// first checking `RedirectLightningToCopperRod` (and `RedirectLightningToRod`)
// within 128 blocks of (x, y, z), and then invoking `OnLightningStrikeCopper`
// at the final strike block.
func (s *Server) SpawnLightningBolt(dimension string, x, y, z float64, rng *rand.Rand) (entityID int32, strikeX, strikeY, strikeZ float64, redirected bool) {
	if s == nil || s.entities == nil {
		return 0, x, y, z, false
	}
	normDim := world.NormalizeDimension(dimension)
	strikeX, strikeY, strikeZ = x, y, z
	bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	if rx, ry, rz, redir := s.RedirectLightningToCopperRod(normDim, bx, by, bz, 128); redir {
		redirected = true
		strikeX = float64(rx) + 0.5
		strikeY = float64(ry)
		strikeZ = float64(rz) + 0.5
	} else if rx, ry, rz, redir := s.RedirectLightningToRod(normDim, bx, by, bz); redir {
		redirected = true
		strikeX = float64(rx) + 0.5
		strikeY = float64(ry)
		strikeZ = float64(rz) + 0.5
	}
	targetBX := int(math.Floor(strikeX))
	targetBY := int(math.Floor(strikeY))
	targetBZ := int(math.Floor(strikeZ))
	_, _ = s.OnLightningStrikeCopper(normDim, targetBX, targetBY, targetBZ)

	typeID := ResolveEntityTypeID(EntityTypeLightning)
	if typeID < 0 {
		typeID = EntityTypeLightningBoltID
	}
	entityID = s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeLightning,
		Dimension: normDim,
		X:         strikeX,
		Y:         strikeY,
		Z:         strikeZ,
		OnGround:  true,
	})
	if ent := s.entities.Get(entityID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.lightning_bolt.thunder", SoundSourceWeather, strikeX, strikeY, strikeZ, 10000.0, 0.8, 0))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.lightning_bolt.impact", SoundSourceWeather, strikeX, strikeY, strikeZ, 2.0, 0.5, 0))
	}
	if !redirected {
		_, _ = s.TrySpawnSkeletonTrapOnLightning(normDim, strikeX, strikeY, strikeZ, false, rng)
	}
	_ = s.ChargeCreepersNearLightning(normDim, strikeX, strikeY, strikeZ)
	return entityID, strikeX, strikeY, strikeZ, redirected
}

// TriggerSkeletonTrap activates a skeleton trap horse (`SkeletonTrap == true`),
// striking lightning, taming the trap horse, mounting an armed `minecraft:skeleton`
// rider onto it, and spawning 3 additional tamed `minecraft:skeleton_horse` +
// `minecraft:skeleton` horsemen (4 skeleton horsemen total).
func (s *Server) TriggerSkeletonTrap(trapHorseID int32) (horseIDs, skeletonIDs []int32, ok bool) {
	if s == nil || s.entities == nil || trapHorseID <= 0 {
		return nil, nil, false
	}
	ent := s.entities.Get(trapHorseID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSkeletonHorse {
		return nil, nil, false
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	est := mgr.equines[trapHorseID]
	if est == nil || !est.SkeletonTrap {
		mgr.mu.Unlock()
		return nil, nil, false
	}
	est.SkeletonTrap = false
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()

	// Broadcast thunder sound for the trap lightning strike.
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.lightning_bolt.thunder", SoundSourceWeather, ent.X, ent.Y, ent.Z, 10000.0, 0.8, 0))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.lightning_bolt.impact", SoundSourceWeather, ent.X, ent.Y, ent.Z, 2.0, 0.5, 0))

	// Tame the original trap horse and mount a skeleton rider.
	tst := s.ensureTamedMobState(trapHorseID, MobTypeSkeletonHorse)
	tmgr := s.tamedManager()
	tmgr.mu.Lock()
	tst.Tamed = true
	tst.Saddled = true
	tSnap := *tst
	tmgr.mu.Unlock()
	s.broadcastTamedMobMetadata(ent, tSnap)

	horseIDs = append(horseIDs, trapHorseID)
	if skelID, err := s.SpawnMobInDimension(dim, ent.X, ent.Y, ent.Z, MobTypeSkeleton); err == nil {
		s.MountEquine(skelID, trapHorseID)
		skeletonIDs = append(skeletonIDs, skelID)
	}

	// Spawn 3 additional skeleton horsemen (4 horsemen total).
	offsets := [3][2]float64{{1.5, 0}, {-1.5, 0}, {0, 1.5}}
	for i := 0; i < SkeletonTrapExtraHorsemen; i++ {
		hx := ent.X + offsets[i][0]
		hz := ent.Z + offsets[i][1]
		extraHorseID, err := s.SpawnSkeletonHorse(dim, hx, ent.Y, hz, true)
		if err != nil {
			continue
		}
		horseIDs = append(horseIDs, extraHorseID)
		if skelID, sErr := s.SpawnMobInDimension(dim, hx, ent.Y, hz, MobTypeSkeleton); sErr == nil {
			s.MountEquine(skelID, extraHorseID)
			skeletonIDs = append(skeletonIDs, skelID)
		}
	}
	return horseIDs, skeletonIDs, true
}

// --- Per-Tick Equine, Llama, Skeleton Trap & Wandering Trader Loop ---

// TickEquinesAndLlamas steps all active horses, donkeys, mules, llamas,
// trader_llamas, skeleton trap horses, llama spit projectiles, and wandering
// traders by one server tick.
func (s *Server) TickEquinesAndLlamas(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	s.TickLlamaSpits()
	s.TickWanderingTraders(rng)
	s.TickLeashedMobs()
	s.TickLlamaCaravans()

	mgr := s.equineManager()
	mgr.mu.RLock()
	if len(mgr.equines) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.equines))
	for id := range mgr.equines {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		s.tickSingleEquineOrLlama(id, rng)
	}
}

func (s *Server) tickSingleEquineOrLlama(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.equineManager()
	mgr.mu.Lock()
	st, ok := mgr.equines[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.equines, entityID)
		mgr.mu.Unlock()
		return
	}
	rearingDone := false
	if st.RearingTicks > 0 {
		st.RearingTicks--
		if st.RearingTicks == 0 {
			rearingDone = true
		}
	}
	if st.SpitCooldown > 0 {
		st.SpitCooldown--
	}
	isTrap := st.SkeletonTrap
	if isTrap {
		st.SkeletonTrapTime++
	}
	trapTime := st.SkeletonTrapTime
	riderID := st.RiderEntityID
	traderOwner := st.TraderOwnerID
	mgr.mu.Unlock()

	if rearingDone {
		if tst, ok := s.GetTamedMobState(entityID); ok {
			s.broadcastTamedMobMetadata(ent, tst)
		}
	}

	// Keep mounted rider entity synced with its mount.
	if riderID > 0 {
		if rEnt := s.entities.Get(riderID); rEnt != nil {
			s.entities.Update(riderID, func(e *world.Entity) {
				e.X = ent.X
				e.Y = ent.Y + 0.85
				e.Z = ent.Z
			})
		} else if sess := s.playerByEntityID(riderID); sess == nil {
			s.DismountEquine(entityID)
		}
	}

	// Trader Llama follows its Wandering Trader if within 32 blocks.
	if traderOwner > 0 && st.TypeName == MobTypeTraderLlama {
		if tEnt := s.entities.Get(traderOwner); tEnt != nil && tEnt.EffectiveDimension() == ent.EffectiveDimension() {
			dx := tEnt.X - ent.X
			dz := tEnt.Z - ent.Z
			if math.Hypot(dx, dz) > 2.5 {
				cache := s.DimensionChunks(ent.EffectiveDimension())
				feetY := int(math.Floor(ent.Y + 0.01))
				s.stepEntityTowardPoint(ent, cache, feetY, tEnt.X, tEnt.Y, tEnt.Z, LlamaMovementSpeed, 2.0)
			}
		}
	}

	// Skeleton Trap check: despawn at 18000 ticks (15m) or trigger when a player is within 10 blocks.
	if isTrap && canonicalResourceName(ent.TypeName) == MobTypeSkeletonHorse {
		if trapTime >= SkeletonTrapMaxAgeTicks {
			mgr.mu.Lock()
			delete(mgr.equines, entityID)
			mgr.mu.Unlock()
			cp := ent.ChunkPos()
			s.entities.Remove(entityID)
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{entityID}))
			return
		}
		dim := ent.EffectiveDimension()
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeSpectator {
				continue
			}
			dx := ps.X - ent.X
			dy := ps.Y - ent.Y
			dz := ps.Z - ent.Z
			if dx*dx+dy*dy+dz*dz <= SkeletonTrapTriggerDistance*SkeletonTrapTriggerDistance {
				s.TriggerSkeletonTrap(entityID)
				return
			}
		}
	}
}

// OnEquineOrLlamaKilled returns all extra equipment and chest inventory items
// (saddle, horse armor, llama carpet, attached chest, and stored chest items)
// that should drop when an equine or llama dies, and cleans up its state.
func (s *Server) OnEquineOrLlamaKilled(entityID int32) []world.ItemStack {
	if s == nil || entityID <= 0 {
		return nil
	}
	var drops []world.ItemStack
	if tst, ok := s.GetTamedMobState(entityID); ok && tst.Saddled {
		if saddle := world.NewNamedItemStack("minecraft:saddle", 1); !saddle.IsEmpty() {
			drops = append(drops, saddle)
		}
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	est := mgr.equines[entityID]
	delete(mgr.equines, entityID)
	delete(mgr.traders, entityID)
	mgr.mu.Unlock()
	if est == nil {
		return drops
	}
	if !est.ArmorItem.IsEmpty() {
		drops = append(drops, est.ArmorItem)
	}
	if est.CarpetColor >= 0 {
		if carpetName := CarpetItemNameByColor(est.CarpetColor); carpetName != "" {
			if st := world.NewNamedItemStack(carpetName, 1); !st.IsEmpty() {
				drops = append(drops, st)
			}
		}
	}
	if est.HasChest {
		if chest := world.NewNamedItemStack("minecraft:chest", 1); !chest.IsEmpty() {
			drops = append(drops, chest)
		}
		for i := range est.ChestItems {
			if !est.ChestItems[i].IsEmpty() && est.ChestItems[i].Count > 0 {
				drops = append(drops, est.ChestItems[i])
			}
		}
	}
	return drops
}

// --- Persistence (SaveEquinesAndLlamasFile / LoadEquinesAndLlamasFile) ---

type persistedEquinesFile struct {
	Equines []EquineAndLlamaState  `json:"equines"`
	Traders []WanderingTraderState `json:"traders"`
}

// SaveEquinesAndLlamasFile persists all active equine/llama states and wandering
// traders to `<WorldDir>/equines_and_llamas.json`.
func (s *Server) SaveEquinesAndLlamasFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	out := persistedEquinesFile{
		Equines: make([]EquineAndLlamaState, 0, len(mgr.equines)),
		Traders: make([]WanderingTraderState, 0, len(mgr.traders)),
	}
	for _, st := range mgr.equines {
		if st != nil {
			out.Equines = append(out.Equines, *st)
		}
	}
	for _, wt := range mgr.traders {
		if wt != nil {
			out.Traders = append(out.Traders, *wt)
		}
	}
	mgr.mu.RUnlock()

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.cfg.WorldDir, "equines_and_llamas.json"), data, 0o644)
}

// LoadEquinesAndLlamasFile loads persisted equine/llama and wandering trader
// states from `<WorldDir>/equines_and_llamas.json`.
func (s *Server) LoadEquinesAndLlamasFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.WorldDir, "equines_and_llamas.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var parsed persistedEquinesFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	for i := range parsed.Equines {
		cp := parsed.Equines[i]
		mgr.equines[cp.EntityID] = &cp
	}
	for i := range parsed.Traders {
		cp := parsed.Traders[i]
		mgr.traders[cp.EntityID] = &cp
	}
	mgr.mu.Unlock()
	return nil
}

// IsSkeletonTrapHorse reports whether entityID is currently an untriggered skeleton trap horse.
func (s *Server) IsSkeletonTrapHorse(entityID int32) bool {
	st, ok := s.GetEquineState(entityID)
	return ok && st.SkeletonTrap
}
