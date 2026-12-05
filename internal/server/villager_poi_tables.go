package server

import (
	"math"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

const (
	villagerPOIProfMask uint8 = 0x0F // 1..14 = VillagerProfessionID for workstation blocks
	villagerPOIBell     uint8 = 0x10 // minecraft:bell
	villagerPOIBed      uint8 = 0x20 // *_bed
	villagerPOIFarmland uint8 = 0x40 // minecraft:farmland
	villagerPOIScanMask uint8 = villagerPOIProfMask | villagerPOIBell | villagerPOIBed
)

var (
	villagerPOITableOnce sync.Once
	villagerPOIByState   [65536]uint8
)

func initVillagerPOITable() {
	for st := 1; st < len(villagerPOIByState); st++ {
		name := world.BlockName(uint16(st))
		if name == "" {
			continue
		}
		var flags uint8
		if prof, ok := workstationBlockToProfession[name]; ok {
			flags |= uint8(VillagerProfessionID(prof)) & villagerPOIProfMask
		} else if name == "minecraft:bell" {
			flags |= villagerPOIBell
		} else if name == "minecraft:farmland" {
			flags |= villagerPOIFarmland
		}
		if IsBedBlock(uint16(st)) {
			flags |= villagerPOIBed
		}
		villagerPOIByState[st] = flags
	}
}

func villagerPOIFlags(state uint16) uint8 {
	villagerPOITableOnce.Do(initVillagerPOITable)
	return villagerPOIByState[state]
}

func isVillagerPOIScanState(state uint16) bool {
	return (villagerPOIByState[state] & villagerPOIScanMask) != 0
}

type villagerPOIChunkKey struct {
	dim string
	cx  int32
	cz  int32
}

type villagerPOIBlock struct {
	x, y, z int
	flags   uint8
}

func (s *Server) villagerChunksForDimension(dim string) *world.Cache {
	if s == nil {
		return nil
	}
	if (dim == "" || dim == world.DimensionOverworld) && s.chunks != nil {
		return s.chunks
	}
	norm := world.NormalizeDimension(dim)
	if norm == world.DimensionOverworld && s.chunks != nil {
		return s.chunks
	}
	return s.DimensionChunks(norm)
}

// collectLoadedPOIChunks ensures every chunk in the horizontal radius around
// (bx0, bz0) is loaded and populated into sc.poiChunks. Returns false if any
// chunk in that range is not yet loaded so callers can fall back to the exact
// block-loading scan.
func collectLoadedPOIChunks(cache *world.Cache, dim string, bx0, bz0, rad int, sc *villagerTickScratch) (minCX, maxCX, minCZ, maxCZ int32, allLoaded bool) {
	villagerPOITableOnce.Do(initVillagerPOITable)
	minCX = int32((bx0 - rad) >> 4)
	maxCX = int32((bx0 + rad) >> 4)
	minCZ = int32((bz0 - rad) >> 4)
	maxCZ = int32((bz0 + rad) >> 4)
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			key := villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}
			if _, ok := sc.poiChunks[key]; ok {
				continue
			}
			if !cache.IsChunkLoaded(cx, cz) {
				return 0, 0, 0, 0, false
			}
			matches := cache.LoadedChunkMatchingBlocks(cx, cz, isVillagerPOIScanState)
			var entries []villagerPOIBlock
			if len(matches) > 0 {
				start := len(sc.poiArena)
				for _, m := range matches {
					sc.poiArena = append(sc.poiArena, villagerPOIBlock{
						x:     m[0],
						y:     m[1],
						z:     m[2],
						flags: villagerPOIByState[uint16(m[3])],
					})
				}
				entries = sc.poiArena[start:len(sc.poiArena)]
			}
			sc.poiChunks[key] = entries
		}
	}
	return minCX, maxCX, minCZ, maxCZ, true
}

func poiLexBetter(distSq, bestDistSq float64, dy, dx, dz, bestDy, bestDx, bestDz int, found bool) bool {
	if !found || distSq < bestDistSq {
		return true
	}
	if distSq > bestDistSq {
		return false
	}
	if dy != bestDy {
		return dy < bestDy
	}
	if dx != bestDx {
		return dx < bestDx
	}
	return dz < bestDz
}

func (s *Server) validateVillagerWorkstationFast(entityID int32, sm *serverVillagerSocialManager) bool {
	sm.mu.Lock()
	site, ok := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return true
	}
	st := cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)
	profID := villagerPOIFlags(st) & villagerPOIProfMask
	if profID != 0 && VillagerProfessionByID(int32(profID)) == site.Profession {
		return true
	}
	s.ReleaseVillagerWorkstation(entityID)
	return false
}

func (s *Server) validateVillagerMeetingPointFast(entityID int32, sm *serverVillagerSocialManager) bool {
	sm.mu.Lock()
	site, ok := sm.meetingByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return true
	}
	if (villagerPOIFlags(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)) & villagerPOIBell) != 0 {
		return true
	}
	s.ReleaseVillagerMeetingPoint(entityID)
	return false
}

func (s *Server) validateVillagerBedFast(entityID int32, sm *serverVillagerSocialManager) (VillagerPOISite, bool) {
	sm.mu.Lock()
	site, ok := sm.bedByEntity[entityID]
	sm.mu.Unlock()
	if !ok {
		return VillagerPOISite{}, false
	}
	cache := s.villagerChunksForDimension(site.Dimension)
	if cache == nil {
		return site, true
	}
	if (villagerPOIFlags(cache.GetBlock(site.Pos.X, site.Pos.Y, site.Pos.Z)) & villagerPOIBed) != 0 {
		return site, true
	}
	s.ReleaseVillagerBed(entityID)
	return VillagerPOISite{}, false
}

func (s *Server) tryAcquireVillagerWorkstationFast(ent *world.Entity, curProf string, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	sm.mu.Lock()
	site, hasSite := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if hasSite {
		if s.validateVillagerWorkstationFast(entityID, sm) {
			return site, true
		}
	}
	if curProf == VillagerProfessionNitwit {
		return VillagerPOISite{}, false
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerWorkstationScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerWorkstation(entityID)
	}

	wantProfID := uint8(0)
	if curProf != VillagerProfessionNone {
		wantProfID = uint8(VillagerProfessionID(curProf))
		if wantProfID == 0 {
			return VillagerPOISite{}, false
		}
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				profID := e.flags & villagerPOIProfMask
				if profID == 0 {
					continue
				}
				if wantProfID != 0 && profID != wantProfID {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerWorkstationScanVertical || dy > VillagerWorkstationScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerWorkstationScanRadius || dx > VillagerWorkstationScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerWorkstationScanRadius || dz > VillagerWorkstationScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				if owner, claimed := s.WorkstationOwnerAt(dim, e.x, e.y, e.z); claimed && owner != entityID {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if _, ok := s.ClaimVillagerWorkstation(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z); !ok {
		return VillagerPOISite{}, false
	}
	return s.VillagerJobSite(entityID)
}

func (s *Server) tryAcquireVillagerMeetingPointFast(ent *world.Entity, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	sm.mu.Lock()
	site, hasSite := sm.meetingByEntity[entityID]
	sm.mu.Unlock()
	if hasSite {
		if s.validateVillagerMeetingPointFast(entityID, sm) {
			return site, true
		}
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerWorkstationScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerMeetingPoint(entityID)
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				if (e.flags & villagerPOIBell) == 0 {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerWorkstationScanVertical || dy > VillagerWorkstationScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerWorkstationScanRadius || dx > VillagerWorkstationScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerWorkstationScanRadius || dz > VillagerWorkstationScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if !s.ClaimVillagerMeetingPoint(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z) {
		return VillagerPOISite{}, false
	}
	return s.VillagerMeetingPoint(entityID)
}

func (s *Server) tryAcquireVillagerBedFast(ent *world.Entity, sm *serverVillagerSocialManager, sc *villagerTickScratch) (VillagerPOISite, bool) {
	entityID := ent.ID
	if site, ok := s.validateVillagerBedFast(entityID, sm); ok {
		return site, true
	}
	dim := ent.EffectiveDimension()
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return VillagerPOISite{}, false
	}
	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	minCX, maxCX, minCZ, maxCZ, allLoaded := collectLoadedPOIChunks(cache, dim, bx0, bz0, VillagerBedScanRadius, sc)
	if !allLoaded {
		return s.TryAcquireVillagerBed(entityID)
	}

	bestDistSq := math.MaxFloat64
	var bestPos world.BlockPos
	var bestDy, bestDx, bestDz int
	found := false

	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			entries := sc.poiChunks[villagerPOIChunkKey{dim: dim, cx: cx, cz: cz}]
			for _, e := range entries {
				if (e.flags & villagerPOIBed) == 0 {
					continue
				}
				dy := e.y - by0
				if dy < -VillagerBedScanVertical || dy > VillagerBedScanVertical {
					continue
				}
				dx := e.x - bx0
				if dx < -VillagerBedScanRadius || dx > VillagerBedScanRadius {
					continue
				}
				dz := e.z - bz0
				if dz < -VillagerBedScanRadius || dz > VillagerBedScanRadius {
					continue
				}
				distSq := float64(dx*dx + dy*dy + dz*dz)
				if !poiLexBetter(distSq, bestDistSq, dy, dx, dz, bestDy, bestDx, bestDz, found) {
					continue
				}
				if owner, claimed := s.BedOwnerAt(dim, e.x, e.y, e.z); claimed && owner != entityID {
					continue
				}
				bestDistSq = distSq
				bestPos = world.BlockPos{X: e.x, Y: e.y, Z: e.z}
				bestDy, bestDx, bestDz = dy, dx, dz
				found = true
			}
		}
	}
	if !found {
		return VillagerPOISite{}, false
	}
	if !s.ClaimVillagerBed(entityID, dim, bestPos.X, bestPos.Y, bestPos.Z) {
		return VillagerPOISite{}, false
	}
	return s.VillagerBedSite(entityID)
}

func (s *Server) stepVillagerItemPickupAndFarmingFast(ent *world.Entity, prof string, isBaby, isSleeping bool, tod int64, vtr *serverVillagerTracker, sm *serverVillagerSocialManager, sc *villagerTickScratch) {
	if isSleeping {
		return
	}
	entityID := ent.ID
	dim := ent.EffectiveDimension()

	// 1. `Mob.aiStep` item pickup (`getPickUpBoundingBox` = `inflate(1.0, 0.0, 1.0)`).
	for _, idx := range sc.itemIndices {
		itemEnt := &sc.allEnts[idx]
		if itemEnt.Item.IsEmpty() || itemEnt.EffectiveDimension() != dim {
			continue
		}
		if math.Abs(itemEnt.X-ent.X) > 1.35 || math.Abs(itemEnt.Z-ent.Z) > 1.35 || itemEnt.Y < ent.Y-0.5 || itemEnt.Y > ent.Y+2.2 {
			continue
		}
		if !WantsVillagerToPickUp2612(prof, itemEnt.Item.ResolvedID()) {
			continue
		}
		added, rem := s.AddItemToVillagerInventory(entityID, itemEnt.Item)
		if added <= 0 {
			continue
		}
		cp := itemEnt.ChunkPos()
		if rem.IsEmpty() {
			itemEnt.Item = world.ItemStack{}
			s.entities.Remove(itemEnt.ID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{itemEnt.ID}))
		} else {
			itemEnt.Item = rem
			s.entities.Update(itemEnt.ID, func(e *world.Entity) {
				e.Item = rem
			})
		}
	}

	// 2. Farmer autonomous `HarvestFarmland`, `UseBonemeal`, and `WorkAtComposter` during WORK (`2000..8999`).
	if isBaby || prof != VillagerProfessionFarmer || tod < VillagerWorkStartTick || tod >= VillagerWorkEndTick {
		return
	}
	cache := s.villagerChunksForDimension(dim)
	if cache == nil {
		return
	}
	vtr.mu.Lock()
	rng := vtr.rng
	vtr.mu.Unlock()

	bx0 := int(math.Floor(ent.X))
	by0 := int(math.Floor(ent.Y))
	bz0 := int(math.Floor(ent.Z))

	inv := s.VillagerInventory(entityID)
	seedSlot := -1
	boneMealSlot := -1
	for i := 0; i < VillagerInventorySlots; i++ {
		if inv[i].IsEmpty() {
			continue
		}
		id := inv[i].ResolvedID()
		if seedSlot < 0 && IsVillagerPlantableSeed2612(id) {
			seedSlot = i
		}
		if boneMealSlot < 0 && id == "minecraft:bone_meal" {
			boneMealSlot = i
		}
	}

	villagerPOITableOnce.Do(initVillagerPOITable)
	actedOnCrop := false
	for dy := -1; dy <= 1 && !actedOnCrop; dy++ {
		cy := by0 + dy
		if cy <= world.MinY+1 || cy >= world.MinY+world.WorldHeight {
			continue
		}
		for dx := -2; dx <= 2 && !actedOnCrop; dx++ {
			for dz := -2; dz <= 2 && !actedOnCrop; dz++ {
				cx := bx0 + dx
				cz := bz0 + dz
				if (villagerPOIByState[cache.GetBlock(cx, cy-1, cz)] & villagerPOIFarmland) == 0 {
					continue
				}
				curSt := cache.GetBlock(cx, cy, cz)
				if world.IsMatureFarmerCropState(curSt) || (curSt == world.StateAir && seedSlot >= 0) {
					var seedStack world.ItemStack
					if seedSlot >= 0 {
						seedStack = inv[seedSlot]
					}
					drops, nextSeed, changed, _ := s.FarmerVillagerHarvestOrPlantAt(dim, cx, cy, cz, seedStack, rng)
					if changed {
						if seedSlot >= 0 {
							s.SetVillagerInventorySlot(entityID, seedSlot, nextSeed)
						}
						for _, dr := range drops {
							if dr.IsEmpty() {
								continue
							}
							_, leftover := s.AddItemToVillagerInventory(entityID, dr)
							if !leftover.IsEmpty() && s.DoTileDrops() {
								s.SpawnItemEntityInDimension(dim, float64(cx)+0.5, float64(cy)+0.25, float64(cz)+0.5, leftover)
							}
						}
						actedOnCrop = true
					}
				} else if boneMealSlot >= 0 && curSt != world.StateAir && !world.IsMatureFarmerCropState(curSt) {
					if consumed, _ := s.FarmerVillagerApplyBoneMealAt(dim, cx, cy, cz, rng); consumed {
						bm := inv[boneMealSlot]
						if bm.Count > 1 {
							bm.Count--
							s.SetVillagerInventorySlot(entityID, boneMealSlot, bm)
						} else {
							s.SetVillagerInventorySlot(entityID, boneMealSlot, world.ItemStack{})
						}
						actedOnCrop = true
					}
				}
			}
		}
	}

	// `WorkAtComposter.makeBread`: when standing near claimed composter, craft `3x wheat -> 1x bread` (up to 36 bread).
	sm.mu.Lock()
	jobSite, hasJob := sm.jobSiteByEntity[entityID]
	sm.mu.Unlock()
	if hasJob && jobSite.Dimension == dim {
		jdx := float64(jobSite.Pos.X) + 0.5 - ent.X
		jdy := float64(jobSite.Pos.Y) + 0.5 - ent.Y
		jdz := float64(jobSite.Pos.Z) + 0.5 - ent.Z
		if jdx*jdx+jdy*jdy+jdz*jdz <= 6.25 {
			s.farmerCraftBreadAtComposter(entityID)
		}
	}
}
