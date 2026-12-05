package server

import (
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// RandomTickSpeed returns the configured randomTickSpeed gamerule on the
// server's primary world cache (default 3).
func (s *Server) RandomTickSpeed() int {
	if s == nil || s.chunks == nil {
		return world.DefaultRandomTickSpeed
	}
	return s.chunks.RandomTickSpeed()
}

// SetRandomTickSpeed sets the randomTickSpeed gamerule across all dimension
// world caches (Overworld, Nether, and End).
func (s *Server) SetRandomTickSpeed(speed int) {
	if s == nil {
		return
	}
	if s.chunks != nil {
		s.chunks.SetRandomTickSpeed(speed)
	}
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if c := s.DimensionChunks(dim); c != nil && c != s.chunks {
			c.SetRandomTickSpeed(speed)
		}
	}
}

// TickLoadedRandomBlocksInDimension runs one game tick of section-based random
// block ticks on the loaded chunks of dim, applies all resulting block/light/
// drop/push-up updates, spawns baby turtles for any hatched turtle eggs, and
// returns the resulting BlockUpdateResult.
func (s *Server) TickLoadedRandomBlocksInDimension(dim string) world.BlockUpdateResult {
	if s == nil {
		return world.BlockUpdateResult{}
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.chunksForDim(normDim)
	if cache == nil {
		return world.BlockUpdateResult{}
	}
	if s.chunks != nil && cache != s.chunks {
		if wantSpeed := s.chunks.RandomTickSpeed(); cache.RandomTickSpeed() != wantSpeed {
			cache.SetRandomTickSpeed(wantSpeed)
		}
	}
	if normDim == world.DimensionOverworld {
		_, dayTime := s.WorldTime()
		cache.SetDayTime(dayTime)
		cache.SetDayTimeIsNight(s.IsNight())
	}
	res := cache.RandomTickLoadedChunks()
	if len(res.Changes) > 0 || len(res.LightChanged) > 0 || len(res.Drops) > 0 || len(res.Landings) > 0 || len(res.EntityPushUps) > 0 {
		s.ApplyBlockUpdateResult(normDim, res)
	}
	if hatched := cache.DrainHatchedTurtleEggs(); len(hatched) > 0 {
		s.spawnHatchedTurtleEggs(normDim, hatched)
	}
	return res
}

func (s *Server) spawnHatchedTurtleEggs(dim string, hatched []world.HatchedTurtleEgg) {
	if s == nil || len(hatched) == 0 {
		return
	}
	normDim := world.NormalizeDimension(dim)
	for _, h := range hatched {
		if h.Babies <= 0 {
			continue
		}
		s.BroadcastDimensionChunk(normDim, int32(h.Pos.X>>4), int32(h.Pos.Z>>4), PlaySoundPacketID,
			EncodeSoundPacket("minecraft:block.turtle_egg.hatch", SoundSourceBlocks, float64(h.Pos.X)+0.5, float64(h.Pos.Y)+0.5, float64(h.Pos.Z)+0.5, 0.7, 1.0, 0))
		for i := 0; i < h.Babies; i++ {
			offset := 0.3 + float64(i)*0.15
			_, _ = s.SpawnBabyMob(normDim, float64(h.Pos.X)+offset, float64(h.Pos.Y), float64(h.Pos.Z)+0.5, "minecraft:turtle")
		}
	}
}

// TickRandomBlocks runs one game tick of section-based random block ticks on
// all active dimensions (Overworld, plus Nether and End whenever players are
// present or their caches are already loaded), applying block/drop/push-up
// updates and spawning hatched baby turtles.
func (s *Server) TickRandomBlocks() world.BlockUpdateResult {
	if s == nil {
		return world.BlockUpdateResult{}
	}
	var activeDims [3]bool // 0=Overworld, 1=Nether, 2=End
	if s.chunks != nil {
		activeDims[0] = true
	}
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil {
			continue
		}
		switch world.NormalizeDimension(p.Dimension()) {
		case world.DimensionOverworld:
			activeDims[0] = true
		case world.DimensionNether:
			activeDims[1] = true
		case world.DimensionEnd:
			activeDims[2] = true
		}
	}
	if ds := s.dimState(); ds != nil {
		ds.mu.Lock()
		if ds.caches[world.DimensionNether] != nil {
			activeDims[1] = true
		}
		if ds.caches[world.DimensionEnd] != nil {
			activeDims[2] = true
		}
		ds.mu.Unlock()
	}

	dimNames := [3]string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd}
	var combined world.BlockUpdateResult
	for i, active := range activeDims {
		if !active {
			continue
		}
		sub := s.TickLoadedRandomBlocksInDimension(dimNames[i])
		if len(sub.Changes) > 0 {
			combined.Changes = append(combined.Changes, sub.Changes...)
		}
		if len(sub.LightChanged) > 0 {
			combined.LightChanged = append(combined.LightChanged, sub.LightChanged...)
		}
		if len(sub.Landings) > 0 {
			combined.Landings = append(combined.Landings, sub.Landings...)
		}
		if len(sub.Drops) > 0 {
			combined.Drops = append(combined.Drops, sub.Drops...)
		}
		if len(sub.EntityPushUps) > 0 {
			combined.EntityPushUps = append(combined.EntityPushUps, sub.EntityPushUps...)
		}
	}
	return combined
}

// ApplyEntityPushUps mirrors vanilla `Block.pushEntitiesUp(oldState, newState, level, pos)`
// when a partial-height block (`farmland` 15/16 or `mud` 14/16) turns into a
// full-cube block (`dirt` or `clay` 16/16), lifting any entity or player whose
// bounding box intersects the newly added top slab up to `pos.Y + NewTopY`.
func (s *Server) ApplyEntityPushUps(dim string, pushUps []world.EntityPushUp) {
	if s == nil || len(pushUps) == 0 {
		return
	}
	normDim := world.NormalizeDimension(dim)
	for _, p := range pushUps {
		minX, maxX := float64(p.Pos.X), float64(p.Pos.X+1)
		minZ, maxZ := float64(p.Pos.Z), float64(p.Pos.Z+1)
		oldTop := float64(p.Pos.Y) + p.OldTopY
		newTop := float64(p.Pos.Y) + p.NewTopY

		if s.entities != nil {
			nearby := s.entities.AppendInChunkRange(nil, int32(p.Pos.X>>4), int32(p.Pos.Z>>4), 1)
			for i := range nearby {
				ent := &nearby[i]
				if ent.EffectiveDimension() != normDim {
					continue
				}
				halfW := 0.3
				if ent.IsItem() || ent.IsExperienceOrb() {
					halfW = 0.125
				}
				if ent.X+halfW > minX && ent.X-halfW < maxX &&
					ent.Z+halfW > minZ && ent.Z-halfW < maxZ &&
					ent.Y >= oldTop-0.125 && ent.Y < newTop {
					s.entities.Update(ent.ID, func(e *world.Entity) {
						if e.Y < newTop {
							e.Y = newTop
						}
					})
				}
			}
		}

		s.playersMu.RLock()
		sessions := make([]*PlayerSession, 0, len(s.players))
		for _, ps := range s.players {
			sessions = append(sessions, ps)
		}
		s.playersMu.RUnlock()

		for _, sess := range sessions {
			if sess == nil || sess.IsDead() {
				continue
			}
			snap := sess.Snapshot()
			if world.NormalizeDimension(snap.Dimension) != normDim || snap.GameMode == GameModeSpectator {
				continue
			}
			if snap.X+0.3 > minX && snap.X-0.3 < maxX &&
				snap.Z+0.3 > minZ && snap.Z-0.3 < maxZ &&
				snap.Y >= oldTop-0.125 && snap.Y < newTop {
				s.SetPlayerTransform(sess, snap.X, newTop, snap.Z, snap.Yaw, snap.Pitch, snap.OnGround)
			}
		}
	}
}

func (s *Server) worldCacheForSession(session *PlayerSession) *world.Cache {
	if s == nil {
		return nil
	}
	if session != nil {
		if dim := session.Dimension(); dim != "" {
			if dc := s.DimensionChunks(dim); dc != nil {
				return dc
			}
		}
	}
	return s.chunks
}

// UseBoneMeal applies bone meal from session's inventory slot (or directly when
// slot < 0) to the block at (x, y, z). In Survival/Adventure mode, one
// minecraft:bone_meal item is consumed when the target block accepts bonemeal.
func (s *Server) UseBoneMeal(session *PlayerSession, x, y, z int, slot int, rng *rand.Rand) (consumed bool, res world.BlockUpdateResult) {
	cache := s.worldCacheForSession(session)
	if cache == nil {
		return false, res
	}
	if session != nil && slot >= 0 && slot < world.PlayerInventorySlots {
		held := session.InventorySlot(slot)
		if held.IsEmpty() || held.ResolvedID() != "minecraft:bone_meal" {
			return false, res
		}
	}
	beforeState := cache.GetBlock(x, y, z)
	consumed, res = cache.ApplyBoneMeal(x, y, z, rng)
	if !consumed {
		return false, res
	}
	if drops := world.BoneMealDropsForBlock(beforeState); len(drops) > 0 && s.DoTileDrops() {
		dim := world.DimensionOverworld
		if session != nil && session.Dimension() != "" {
			dim = world.NormalizeDimension(session.Dimension())
		}
		for _, drop := range drops {
			if !drop.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, drop)
			}
		}
	}
	if session != nil && slot >= 0 && slot < world.PlayerInventorySlots && session.Snapshot().GameMode != GameModeCreative {
		held := session.InventorySlot(slot)
		if held.Count > 1 {
			held.Count--
			session.SetInventorySlot(slot, held)
		} else {
			session.SetInventorySlot(slot, world.ItemStack{})
		}
		s.syncPlayerInventorySlot(session, slot)
	}
	return true, res
}

// IsHoeItem reports whether itemID represents a hoe tool.
func IsHoeItem(itemName string) bool {
	id := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	return strings.HasSuffix(id, "_hoe")
}

// TillBlockWithHoe tills soil at (x, y, z) (converting grass_block, dirt, or
// dirt_path into farmland[moisture=0], or coarse_dirt / rooted_dirt into dirt)
// and applies 1 durability damage to the hoe in Survival/Adventure mode.
func (s *Server) TillBlockWithHoe(session *PlayerSession, x, y, z int, slot int, rng *rand.Rand) (tilled bool, res world.BlockUpdateResult) {
	cache := s.worldCacheForSession(session)
	if cache == nil {
		return false, res
	}
	if session != nil && slot >= 0 && slot < world.PlayerInventorySlots {
		held := session.InventorySlot(slot)
		if held.IsEmpty() || !IsHoeItem(held.ResolvedID()) {
			return false, res
		}
	}
	var drops []world.ItemStack
	tilled, drops, res = cache.TillSoilWithDropsAt(x, y, z)
	if !tilled {
		return false, res
	}
	if len(drops) > 0 && s.DoTileDrops() {
		dim := world.DimensionOverworld
		if session != nil && session.Dimension() != "" {
			dim = world.NormalizeDimension(session.Dimension())
		}
		for _, drop := range drops {
			if !drop.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, drop)
			}
		}
	}
	if session != nil && slot >= 0 && slot < world.PlayerInventorySlots && session.Snapshot().GameMode != GameModeCreative {
		s.DamagePlayerItemWithRand(session, slot, 1, rng)
	}
	return true, res
}

// PlantSeedOrCrop plants a seed, crop, cocoa bean, sweet berry, sapling, sugar
// cane, bamboo, or kelp from session's inventory slot onto the clicked block at
// (x, y, z) on face (0..5), consumes 1 item in non-Creative mode, and fires the
// "A Seedy Place" (minecraft:husbandry/plant_seed) advancement trigger.
func (s *Server) PlantSeedOrCrop(session *PlayerSession, x, y, z int, face int, slot int) (planted bool, plantedBlock string, res world.BlockUpdateResult) {
	cache := s.worldCacheForSession(session)
	if cache == nil || session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return false, "", res
	}
	held := session.InventorySlot(slot)
	if held.IsEmpty() {
		return false, "", res
	}
	itemName := held.ResolvedID()
	planted, plantedBlock, res = cache.PlantCropItemAt(x, y, z, face, itemName)
	if !planted {
		return false, "", res
	}
	if session.Snapshot().GameMode != GameModeCreative {
		if held.Count > 1 {
			held.Count--
			session.SetInventorySlot(slot, held)
		} else {
			session.SetInventorySlot(slot, world.ItemStack{})
		}
		s.syncPlayerInventorySlot(session, slot)
	}
	s.TriggerPlantedSeed(session, itemName)
	return true, plantedBlock, res
}

// HarvestSweetBerries harvests a mature or semi-mature sweet_berry_bush at
// (x, y, z) on right-click, resetting its age to 1 and adding the harvested
// sweet_berries to session's inventory.
func (s *Server) HarvestSweetBerries(session *PlayerSession, x, y, z int, rng *rand.Rand) (berries int, res world.BlockUpdateResult) {
	cache := s.worldCacheForSession(session)
	if cache == nil {
		return 0, res
	}
	berries, res = cache.HarvestSweetBerryBush(x, y, z, rng)
	if berries <= 0 {
		return 0, res
	}
	if session != nil {
		stack := world.NewNamedItemStack("minecraft:sweet_berries", int32(berries))
		added, changedSlots := session.AddItemToInventory(stack)
		for _, sl := range changedSlots {
			s.syncPlayerInventorySlot(session, sl)
		}
		if rem := stack.Count - added; rem > 0 {
			snap := session.Snapshot()
			s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, world.NewNamedItemStack("minecraft:sweet_berries", rem))
		}
		s.TriggerItemAcquired(session, stack)
	}
	return berries, res
}

// CheckPlayerFarmlandTrample checks whether a player landing after falling
// fallDistance blocks tramples farmland at their feet into dirt (vanilla
// FarmBlock.fallOn: fallDistance > 0.5 && rng.Float64() < fallDistance - 0.5).
func (s *Server) CheckPlayerFarmlandTrample(session *PlayerSession, fallDistance float64, rng *rand.Rand) (trampled bool, res world.BlockUpdateResult) {
	if s == nil || session == nil || fallDistance <= 0.5 {
		return false, res
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false, res
	}
	if !world.CanEntityTrampleFarmland(true, true, 0.6, 1.8, fallDistance, rng) {
		return false, res
	}
	cache := s.worldCacheForSession(session)
	if cache == nil {
		return false, res
	}
	bx := int(math.Floor(snap.X))
	by := int(math.Floor(snap.Y - 0.2))
	bz := int(math.Floor(snap.Z))
	trampled, res = cache.TrampleFarmland(bx, by, bz)
	if trampled && len(res.EntityPushUps) > 0 {
		s.ApplyEntityPushUps(snap.Dimension, res.EntityPushUps)
	}
	return trampled, res
}

// CheckEntityFarmlandTrample checks whether a non-player mob/entity landing
// after falling fallDistance blocks tramples farmland at its feet into dirt
// (vanilla FarmBlock.fallOn: requires mobGriefing, bounding box volume
// width*width*height > 0.512, and fallDistance > 0.5 && rng.Float64() < fallDistance - 0.5).
func (s *Server) CheckEntityFarmlandTrample(entityID int32, width, height, fallDistance float64, rng *rand.Rand) (trampled bool, res world.BlockUpdateResult) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, res
	}
	if !world.CanEntityTrampleFarmland(false, s.MobGriefing(), width, height, fallDistance, rng) {
		return false, res
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.IsItem() {
		return false, res
	}
	dim := world.NormalizeDimension(ent.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return false, res
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y - 0.2))
	bz := int(math.Floor(ent.Z))
	trampled, res = cache.TrampleFarmland(bx, by, bz)
	if trampled {
		s.ApplyEntityPushUps(dim, res.EntityPushUps)
		s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
	}
	return trampled, res
}

// CanFarmerVillagerWorkAt reports whether a Farmer villager can harvest a mature
// crop or plant a seed at crop position (x, y, z) above farmland in dim,
// respecting the mobGriefing gamerule.
func (s *Server) CanFarmerVillagerWorkAt(dim string, x, y, z int, hasPlantableSeeds bool) (harvestable bool, plantable bool) {
	if s == nil || !s.MobGriefing() {
		return false, false
	}
	targetDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(targetDim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return false, false
	}
	return cache.CanFarmerWorkAt(x, y, z, hasPlantableSeeds)
}

// FarmerVillagerHarvestOrPlantAt executes a Farmer villager's `HarvestFarmland`
// action at crop position (x, y, z) above `minecraft:farmland` in dim:
//   - Requires `s.MobGriefing()` to be true.
//   - Harvests mature `wheat`, `carrots`, `potatoes`, or `beetroots` and/or
//     plants `seedStack` (`#minecraft:villager_plantable_seeds`).
//   - Broadcasts resulting block changes to players in dim.
func (s *Server) FarmerVillagerHarvestOrPlantAt(dim string, x, y, z int, seedStack world.ItemStack, rng *rand.Rand) (drops []world.ItemStack, updatedSeedStack world.ItemStack, changed bool, res world.BlockUpdateResult) {
	updatedSeedStack = seedStack
	if s == nil || !s.MobGriefing() {
		return nil, updatedSeedStack, false, res
	}
	targetDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(targetDim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return nil, updatedSeedStack, false, res
	}
	var seedID string
	if !seedStack.IsEmpty() {
		seedID = seedStack.ResolvedID()
	}
	var consumedSeed bool
	drops, consumedSeed, res, changed = cache.FarmerHarvestAndReplantAt(x, y, z, seedID, rng)
	if !changed {
		return nil, updatedSeedStack, false, res
	}
	if consumedSeed && !updatedSeedStack.IsEmpty() {
		if updatedSeedStack.Count > 1 {
			updatedSeedStack.Count--
		} else {
			updatedSeedStack = world.ItemStack{}
		}
	}
	s.broadcastDimensionBlockChanges(targetDim, cache, res.Changes, res.LightChanged)
	return drops, updatedSeedStack, true, res
}

// FarmerVillagerApplyBoneMealAt applies a Farmer villager's `UseBonemeal` action
// to the crop at (x, y, z) in dim and broadcasts resulting block changes.
func (s *Server) FarmerVillagerApplyBoneMealAt(dim string, x, y, z int, rng *rand.Rand) (consumed bool, res world.BlockUpdateResult) {
	if s == nil {
		return false, res
	}
	targetDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(targetDim)
	if cache == nil {
		cache = s.chunks
	}
	if cache == nil {
		return false, res
	}
	beforeState := cache.GetBlock(x, y, z)
	consumed, res = cache.ApplyBoneMeal(x, y, z, rng)
	if !consumed {
		return false, res
	}
	if drops := world.BoneMealDropsForBlock(beforeState); len(drops) > 0 && s.DoTileDrops() {
		for _, drop := range drops {
			if !drop.IsEmpty() {
				s.SpawnItemEntityInDimension(targetDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, drop)
			}
		}
	}
	s.broadcastDimensionBlockChanges(targetDim, cache, res.Changes, res.LightChanged)
	return true, res
}

// HarvestCropDrops returns the vanilla item stacks dropped when a crop, stem,
// melon, cocoa pod, nether wart, or sweet berry bush block state is broken.
func HarvestCropDrops(state uint16, fortuneLevel int, rng *rand.Rand) []world.ItemStack {
	return world.CropDropsForBlock(state, fortuneLevel, rng)
}

// HarvestLeafDecayDrops returns the vanilla item stacks (sapling, sticks, apple)
// dropped when a leaf block decays or is broken without silk touch or shears.
func HarvestLeafDecayDrops(state uint16, fortuneLevel int, rng *rand.Rand) []world.ItemStack {
	return world.LeafDecayDrops(state, fortuneLevel, rng)
}

func (s *Server) syncPlayerInventorySlot(session *PlayerSession, slot int) {
	if session == nil || session.send == nil {
		return
	}
	st := session.InventorySlot(slot)
	stateID := session.NextContainerStateID()
	pkt := EncodeContainerSlot(0, stateID, slot, st)
	_ = session.send(protocol.PlayContainerSetSlot, pkt)
}

// BindItemFrameComparatorSignals registers the unified comparator signal
// provider (item frames, lecterns, and jukeboxes), jukebox redstone power
// provider, and note block play listener on the world cache for dimension dim.
func (s *Server) BindItemFrameComparatorSignals(dim string) *world.Cache {
	return s.BindNoteBlockAndJukeboxRedstone(dim)
}

// UpdateItemFrameComparatorsAt binds comparator signal providers for dim and
// updates any redstone comparators reading the block or item frame at (x, y, z).
func (s *Server) UpdateItemFrameComparatorsAt(dim string, x, y, z int) world.BlockUpdateResult {
	cache := s.BindItemFrameComparatorSignals(dim)
	if cache == nil {
		return world.BlockUpdateResult{}
	}
	return cache.UpdateComparatorsAround(x, y, z)
}

// UpdateComparatorsAt binds comparator signal providers for dim and updates
// any redstone comparators reading the block at (x, y, z) (e.g. lectern,
// jukebox, item frame, composter, beehive, cauldron).
func (s *Server) UpdateComparatorsAt(dim string, x, y, z int) world.BlockUpdateResult {
	return s.UpdateItemFrameComparatorsAt(dim, x, y, z)
}

// CarvePumpkinWithShears carves a `minecraft:pumpkin` at (x, y, z) into
// `minecraft:carved_pumpkin` when a player uses `minecraft:shears` on face
// (0=down, 1=up, 2=north, 3=south, 4=west, 5=east), drops `4x minecraft:pumpkin_seeds`,
// damages the shears in non-Creative mode, and emits `GameEventShear`
// (`PumpkinBlock.useItemOn`).
func (s *Server) CarvePumpkinWithShears(session *PlayerSession, x, y, z int, face int, hand int32) bool {
	if s == nil || session == nil {
		return false
	}
	invSlot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || held.ResolvedID() != "minecraft:shears" {
		return false
	}
	snap := session.Snapshot()
	dim := session.Dimension()
	cache := s.worldCacheForSession(session)
	if cache == nil {
		return false
	}
	var clickedFace string
	switch face {
	case 2:
		clickedFace = "north"
	case 3:
		clickedFace = "south"
	case 4:
		clickedFace = "west"
	case 5:
		clickedFace = "east"
	case 0:
		clickedFace = "down"
	default:
		clickedFace = "up"
	}
	playerFacing := HorizontalFacingFromYaw(snap.Yaw)
	_, seeds, ok, upd := cache.CarvePumpkinAt(x, y, z, clickedFace, playerFacing)
	if !ok {
		return false
	}
	s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
	if !seeds.IsEmpty() {
		s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, seeds)
	}
	s.RecordItemUsed(session, "minecraft:shears", 1)
	if snap.GameMode != GameModeCreative {
		s.DamagePlayerItem(session, invSlot, 1)
	}
	s.EmitPlayerBlockVibration(session, GameEventShear, dim, x, y, z, "minecraft:carved_pumpkin")
	return true
}
