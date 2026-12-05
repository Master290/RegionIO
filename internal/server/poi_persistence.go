package server

import (
	"sort"
	"strings"
	"sync"

	"regionio/internal/world"
)

// Standard Vanilla Minecraft Java 26.1.2 POI type resource IDs.
const (
	POITypeNetherPortal  = "minecraft:nether_portal"
	POITypeHome          = "minecraft:home"
	POITypeMeeting       = "minecraft:meeting"
	POITypeArmorer       = "minecraft:armorer"
	POITypeButcher       = "minecraft:butcher"
	POITypeCartographer  = "minecraft:cartographer"
	POITypeCleric        = "minecraft:cleric"
	POITypeFarmer        = "minecraft:farmer"
	POITypeFisherman     = "minecraft:fisherman"
	POITypeFletcher      = "minecraft:fletcher"
	POITypeLeatherworker = "minecraft:leatherworker"
	POITypeLibrarian     = "minecraft:librarian"
	POITypeMason         = "minecraft:mason"
	POITypeShepherd      = "minecraft:shepherd"
	POITypeToolsmith     = "minecraft:toolsmith"
	POITypeWeaponsmith   = "minecraft:weaponsmith"
	POITypeBeehive       = "minecraft:beehive"
	POITypeBeeNest       = "minecraft:bee_nest"
	POITypeLodestone     = "minecraft:lodestone"
	POITypeLightningRod  = "minecraft:lightning_rod"
)

type poiBlockSpec struct {
	poiType    string
	maxTickets int32
}

// poiKindTable maps compact uint8 kind IDs (1..len-1) to Vanilla POI type & max tickets.
var poiKindTable = [...]poiBlockSpec{
	0:  {},
	1:  {POITypeNetherPortal, 0},
	2:  {POITypeHome, 1},
	3:  {POITypeMeeting, 32},
	4:  {POITypeArmorer, 1},
	5:  {POITypeButcher, 1},
	6:  {POITypeCartographer, 1},
	7:  {POITypeCleric, 1},
	8:  {POITypeFarmer, 1},
	9:  {POITypeFisherman, 1},
	10: {POITypeFletcher, 1},
	11: {POITypeLeatherworker, 1},
	12: {POITypeLibrarian, 1},
	13: {POITypeMason, 1},
	14: {POITypeShepherd, 1},
	15: {POITypeToolsmith, 1},
	16: {POITypeWeaponsmith, 1},
	17: {POITypeBeehive, 0},
	18: {POITypeBeeNest, 0},
	19: {POITypeLodestone, 0},
	20: {POITypeLightningRod, 0},
}

var (
	poiBlockStateOnce sync.Once
	poiKindByState    [65536]uint8
)

func initPOIBlockStateTable() {
	for st := 1; st < len(poiKindByState); st++ {
		state := uint16(st)
		name := world.BlockName(state)
		if name == "" {
			continue
		}
		var kind uint8
		switch name {
		case "minecraft:nether_portal":
			kind = 1
		case "minecraft:bell":
			kind = 3
		case "minecraft:blast_furnace":
			kind = 4
		case "minecraft:smoker":
			kind = 5
		case "minecraft:cartography_table":
			kind = 6
		case "minecraft:brewing_stand":
			kind = 7
		case "minecraft:composter":
			kind = 8
		case "minecraft:barrel":
			kind = 9
		case "minecraft:fletching_table":
			kind = 10
		case "minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron":
			kind = 11
		case "minecraft:lectern":
			kind = 12
		case "minecraft:stonecutter":
			kind = 13
		case "minecraft:loom":
			kind = 14
		case "minecraft:smithing_table":
			kind = 15
		case "minecraft:grindstone":
			kind = 16
		case "minecraft:beehive":
			kind = 17
		case "minecraft:bee_nest":
			kind = 18
		case "minecraft:lodestone":
			kind = 19
		default:
			if strings.HasSuffix(name, "lightning_rod") {
				kind = 20
			} else if IsBedBlock(state) {
				// Vanilla PoiTypes.HOME registers only the head block of every bed.
				if _, props, ok := world.BlockStateProperties(state); ok {
					if props["part"] == "head" || props["part"] == "" {
						kind = 2
					}
				} else {
					kind = 2
				}
			}
		}
		poiKindByState[st] = kind
	}
}

func isPOIBlockState(state uint16) bool {
	return poiKindByState[state] != 0
}

// POITypeForBlockState returns the Vanilla 26.1.2 POI type resource ID and
// default free_tickets count for block state, or ("", 0, false) if the block is
// not a Vanilla POI block.
func POITypeForBlockState(state uint16) (poiType string, defaultFreeTickets int32, ok bool) {
	poiBlockStateOnce.Do(initPOIBlockStateTable)
	kind := poiKindByState[state]
	if kind == 0 {
		return "", 0, false
	}
	spec := poiKindTable[kind]
	return spec.poiType, spec.maxTickets, true
}

// serverPOIState is embedded directly on Server (zero package-level maps) to
// store hydrated and live Vanilla POI records across dimensions.
type serverPOIState struct {
	mu    sync.RWMutex
	byDim map[string]map[world.BlockPos]world.POIRecord
}

// SetPOI records or updates a POI entry in s's in-memory POI index for dim.
func (s *Server) SetPOI(dim string, rec world.POIRecord) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	normType := canonicalResourceName(rec.Type)
	if normType == "" {
		return
	}
	rec.Type = normType
	pos := world.BlockPos{X: int(rec.X), Y: int(rec.Y), Z: int(rec.Z)}
	s.pois.mu.Lock()
	if s.pois.byDim == nil {
		s.pois.byDim = make(map[string]map[world.BlockPos]world.POIRecord)
	}
	if s.pois.byDim[normDim] == nil {
		s.pois.byDim[normDim] = make(map[world.BlockPos]world.POIRecord)
	}
	s.pois.byDim[normDim][pos] = rec
	s.pois.mu.Unlock()
}

// RemovePOI deletes the POI entry at (x, y, z) in dim from s's in-memory index.
func (s *Server) RemovePOI(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	pos := world.BlockPos{X: x, Y: y, Z: z}
	s.pois.mu.Lock()
	if m := s.pois.byDim[normDim]; m != nil {
		delete(m, pos)
	}
	s.pois.mu.Unlock()
}

// POIAt looks up a hydrated POI record at (x, y, z) in dim.
func (s *Server) POIAt(dim string, x, y, z int) (world.POIRecord, bool) {
	if s == nil {
		return world.POIRecord{}, false
	}
	normDim := world.NormalizeDimension(dim)
	pos := world.BlockPos{X: x, Y: y, Z: z}
	s.pois.mu.RLock()
	var (
		rec world.POIRecord
		ok  bool
	)
	if m := s.pois.byDim[normDim]; m != nil {
		rec, ok = m[pos]
	}
	s.pois.mu.RUnlock()
	return rec, ok
}

// POIsInDimension returns all hydrated POI records in dim sorted by (Y, X, Z, Type).
func (s *Server) POIsInDimension(dim string) []world.POIRecord {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	s.pois.mu.RLock()
	m := s.pois.byDim[normDim]
	out := make([]world.POIRecord, 0, len(m))
	for _, rec := range m {
		out = append(out, rec)
	}
	s.pois.mu.RUnlock()
	sortPOIRecords(out)
	return out
}

// POIsInChunk returns all hydrated POI records in chunk (cx, cz) of dim.
func (s *Server) POIsInChunk(dim string, cx, cz int32) []world.POIRecord {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	s.pois.mu.RLock()
	m := s.pois.byDim[normDim]
	var out []world.POIRecord
	for pos, rec := range m {
		if int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			out = append(out, rec)
		}
	}
	s.pois.mu.RUnlock()
	sortPOIRecords(out)
	return out
}

// FindNearestPOI searches s's hydrated POI index in dim for the closest POI of
// poiType (empty matches any type) within horizontal Chebyshev radius.
func (s *Server) FindNearestPOI(dim, poiType string, x, y, z, radius int) (world.POIRecord, bool) {
	if s == nil {
		return world.POIRecord{}, false
	}
	normDim := world.NormalizeDimension(dim)
	normType := ""
	if poiType != "" {
		normType = canonicalResourceName(poiType)
	}
	s.pois.mu.RLock()
	m := s.pois.byDim[normDim]
	var (
		best     world.POIRecord
		bestDist int64
		found    bool
	)
	for pos, rec := range m {
		if normType != "" && rec.Type != normType {
			continue
		}
		dx := pos.X - x
		dz := pos.Z - z
		if radius > 0 && (dx < -radius || dx > radius || dz < -radius || dz > radius) {
			continue
		}
		dy := pos.Y - y
		distSq := int64(dx*dx + dy*dy + dz*dz)
		if !found || distSq < bestDist {
			best = rec
			bestDist = distSq
			found = true
		}
	}
	s.pois.mu.RUnlock()
	return best, found
}

func sortPOIRecords(recs []world.POIRecord) {
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Y != recs[j].Y {
			return recs[i].Y < recs[j].Y
		}
		if recs[i].X != recs[j].X {
			return recs[i].X < recs[j].X
		}
		if recs[i].Z != recs[j].Z {
			return recs[i].Z < recs[j].Z
		}
		return recs[i].Type < recs[j].Type
	})
}

// existingDimensionCache returns the already-initialized world.Cache for dim
// without lazily constructing a new Nether/End generator when unused.
func (s *Server) existingDimensionCache(dim string) *world.Cache {
	if s == nil {
		return nil
	}
	norm := world.NormalizeDimension(dim)
	if norm == world.DimensionOverworld && s.chunks != nil {
		return s.chunks
	}
	ds := s.dimState()
	if ds == nil {
		return nil
	}
	ds.mu.Lock()
	cache := ds.caches[norm]
	ds.mu.Unlock()
	return cache
}

// SaveAllPOIsToAnvil collects all Vanilla 26.1.2 POIs across Overworld, Nether,
// and End (from loaded chunks, portal POI indexes, villager beds/workstations/
// bells, beehives/bee nests, lodestones, lightning rods, and unloaded-chunk
// cached POIs) and writes them atomically into each dimension's
// `poi/r.<rx>.<rz>.mca` files.
func (s *Server) SaveAllPOIsToAnvil() error {
	if s == nil {
		return nil
	}
	rootStore, closeStore, err := s.openAnvilRootStore(true)
	if err != nil || rootStore == nil {
		return err
	}
	defer closeStore()

	poiBlockStateOnce.Do(initPOIBlockStateTable)

	// Snapshot villager claims so free_tickets reflects live occupancy accurately.
	claimedBeds := make(map[dimBlockKey]bool)
	claimedWorkstations := make(map[dimBlockKey]string)
	meetingClaimCount := make(map[dimBlockKey]int32)
	if sm := s.villagerSocial(); sm != nil {
		sm.mu.Lock()
		for k := range sm.entityByBed {
			claimedBeds[k] = true
		}
		for k, eid := range sm.entityByJobSite {
			if site, ok := sm.jobSiteByEntity[eid]; ok {
				claimedWorkstations[k] = canonicalResourceName(site.Profession)
			} else {
				claimedWorkstations[k] = ""
			}
		}
		for k, ents := range sm.entitiesByMeeting {
			meetingClaimCount[k] = int32(len(ents))
		}
		sm.mu.Unlock()
	}

	// Snapshot active beehive/bee_nest block entities.
	type hiveEntry struct {
		dim       string
		pos       world.BlockPos
		blockName string
	}
	var hives []hiveEntry
	if bm := s.BeeStates(); bm != nil {
		bm.mu.RLock()
		for k, h := range bm.hives {
			if h == nil {
				continue
			}
			bn := canonicalResourceName(h.BlockName)
			if bn != POITypeBeeNest {
				bn = POITypeBeehive
			}
			hives = append(hives, hiveEntry{
				dim:       world.NormalizeDimension(k.Dimension),
				pos:       world.BlockPos{X: k.X, Y: k.Y, Z: k.Z},
				blockName: bn,
			})
		}
		bm.mu.RUnlock()
	}

	dims := []string{
		world.DimensionOverworld,
		world.DimensionNether,
		world.DimensionEnd,
	}

	var firstErr error
	for _, dim := range dims {
		cache := s.existingDimensionCache(dim)
		loadedChunks := make(map[[2]int32]struct{})
		if cache != nil {
			for _, ck := range cache.LoadedChunkCoords() {
				loadedChunks[ck] = struct{}{}
			}
		}

		// Start with hydrated POIs from chunks that are NOT currently loaded
		// so unloaded chunks' POIs are never lost across saves.
		dimPOIs := make(map[world.BlockPos]world.POIRecord)
		s.pois.mu.RLock()
		for pos, rec := range s.pois.byDim[dim] {
			ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
			if _, isLoaded := loadedChunks[ck]; !isLoaded {
				dimPOIs[pos] = rec
			}
		}
		s.pois.mu.RUnlock()

		// Scan every currently loaded chunk for Vanilla POI blocks.
		if cache != nil {
			for ck := range loadedChunks {
				matches := cache.LoadedChunkMatchingBlocks(ck[0], ck[1], isPOIBlockState)
				for _, m := range matches {
					bx, by, bz := m[0], m[1], m[2]
					state := uint16(m[3])
					poiType, freeTickets, ok := POITypeForBlockState(state)
					if !ok {
						continue
					}
					key := dimBlockKey{dim: dim, pos: world.BlockPos{X: bx, Y: by, Z: bz}}
					switch poiType {
					case POITypeHome:
						if claimedBeds[key] {
							freeTickets = 0
						}
					case POITypeMeeting:
						if used := meetingClaimCount[key]; used > 0 {
							freeTickets -= used
							if freeTickets < 0 {
								freeTickets = 0
							}
						}
					default:
						if _, claimed := claimedWorkstations[key]; claimed && freeTickets > 0 {
							freeTickets = 0
						}
					}
					dimPOIs[key.pos] = world.POIRecord{
						X:           int32(bx),
						Y:           int32(by),
						Z:           int32(bz),
						Type:        poiType,
						FreeTickets: freeTickets,
					}
				}
			}

			// Include any explicitly registered Nether portal POIs in cache.
			for _, p := range cache.PortalPOIs() {
				dimPOIs[p.Pos] = world.POIRecord{
					X:           int32(p.Pos.X),
					Y:           int32(p.Pos.Y),
					Z:           int32(p.Pos.Z),
					Type:        POITypeNetherPortal,
					FreeTickets: 0,
				}
			}
		}

		// Ensure claimed villager beds & workstations are always represented
		// (even if a bed was claimed on a default foot state or chunk unloaded).
		for key := range claimedBeds {
			if key.dim != dim {
				continue
			}
			dimPOIs[key.pos] = world.POIRecord{
				X:           int32(key.pos.X),
				Y:           int32(key.pos.Y),
				Z:           int32(key.pos.Z),
				Type:        POITypeHome,
				FreeTickets: 0,
			}
		}
		for key, prof := range claimedWorkstations {
			if key.dim != dim {
				continue
			}
			if _, exists := dimPOIs[key.pos]; exists {
				rec := dimPOIs[key.pos]
				rec.FreeTickets = 0
				dimPOIs[key.pos] = rec
			} else if prof != "" && prof != VillagerProfessionNone && prof != VillagerProfessionNitwit {
				dimPOIs[key.pos] = world.POIRecord{
					X:           int32(key.pos.X),
					Y:           int32(key.pos.Y),
					Z:           int32(key.pos.Z),
					Type:        prof,
					FreeTickets: 0,
				}
			}
		}

		// Ensure active beehive/bee_nest block entities are represented if the
		// chunk isn't loaded or already matches.
		for _, h := range hives {
			if h.dim != dim {
				continue
			}
			ck := [2]int32{int32(h.pos.X >> 4), int32(h.pos.Z >> 4)}
			if _, isLoaded := loadedChunks[ck]; isLoaded {
				// Only add if block still exists or already matched above.
				if _, exists := dimPOIs[h.pos]; !exists && cache != nil {
					if poiType, _, ok := POITypeForBlockState(cache.GetBlock(h.pos.X, h.pos.Y, h.pos.Z)); ok {
						dimPOIs[h.pos] = world.POIRecord{
							X: int32(h.pos.X), Y: int32(h.pos.Y), Z: int32(h.pos.Z),
							Type: poiType, FreeTickets: 0,
						}
					}
				}
			} else {
				dimPOIs[h.pos] = world.POIRecord{
					X: int32(h.pos.X), Y: int32(h.pos.Y), Z: int32(h.pos.Z),
					Type: h.blockName, FreeTickets: 0,
				}
			}
		}

		// Refresh in-memory index for this dimension.
		s.pois.mu.Lock()
		if s.pois.byDim == nil {
			s.pois.byDim = make(map[string]map[world.BlockPos]world.POIRecord)
		}
		if len(dimPOIs) > 0 {
			copied := make(map[world.BlockPos]world.POIRecord, len(dimPOIs))
			for pos, rec := range dimPOIs {
				copied[pos] = rec
			}
			s.pois.byDim[dim] = copied
		} else {
			delete(s.pois.byDim, dim)
		}
		s.pois.mu.Unlock()

		// Group POIs by chunk (cx, cz).
		byChunk := make(map[[2]int32][]world.POIRecord)
		for pos, rec := range dimPOIs {
			ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
			byChunk[ck] = append(byChunk[ck], rec)
		}

		dimStore, err := rootStore.AnvilDimensionStore(dim, len(byChunk) > 0)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if dimStore == nil {
			continue
		}

		chunksToWrite := make(map[[2]int32]struct{}, len(byChunk))
		for ck := range byChunk {
			chunksToWrite[ck] = struct{}{}
		}
		// Any previously persisted POI chunk that is currently loaded must also
		// be rewritten (possibly empty) so broken POI blocks clear cleanly.
		existingChunks, listErr := dimStore.ListPOIChunks()
		if listErr != nil && firstErr == nil {
			firstErr = listErr
		}
		for _, ck := range existingChunks {
			if _, isLoaded := loadedChunks[ck]; isLoaded {
				chunksToWrite[ck] = struct{}{}
			}
		}
		if len(chunksToWrite) == 0 {
			continue
		}

		sortedChunks := make([][2]int32, 0, len(chunksToWrite))
		for ck := range chunksToWrite {
			sortedChunks = append(sortedChunks, ck)
		}
		sort.Slice(sortedChunks, func(i, j int) bool {
			if sortedChunks[i][0] != sortedChunks[j][0] {
				return sortedChunks[i][0] < sortedChunks[j][0]
			}
			return sortedChunks[i][1] < sortedChunks[j][1]
		})

		for _, ck := range sortedChunks {
			if err := dimStore.SaveChunkPOIs(ck[0], ck[1], byChunk[ck]); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// LoadAllPOIsFromAnvil reads all Vanilla 26.1.2 POI records from
// `poi/r.<rx>.<rz>.mca` across Overworld (`poi/`), Nether (`DIM-1/poi/`), and
// End (`DIM1/poi/`), populates s's in-memory POI index, and hydrates live
// Nether portal POIs into each dimension's chunk cache.
func (s *Server) LoadAllPOIsFromAnvil() error {
	if s == nil {
		return nil
	}
	rootStore, closeStore, err := s.openAnvilRootStore(false)
	if err != nil || rootStore == nil {
		return err
	}
	defer closeStore()

	dims := []string{
		world.DimensionOverworld,
		world.DimensionNether,
		world.DimensionEnd,
	}

	var firstErr error
	for _, dim := range dims {
		var stores []*world.Store
		if primary, err := rootStore.AnvilDimensionStore(dim, false); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else if primary != nil {
			stores = append(stores, primary)
		}
		if alt, err := rootStore.AlternateDimensionAnvilStore(dim); err == nil && alt != nil {
			stores = append(stores, alt)
		}

		var portalEntries []world.PortalPOIEntry
		for _, ds := range stores {
			chunks, listErr := ds.ListPOIChunks()
			if listErr != nil {
				if firstErr == nil {
					firstErr = listErr
				}
				continue
			}
			for _, ck := range chunks {
				recs, found, loadErr := ds.LoadChunkPOIs(ck[0], ck[1])
				if loadErr != nil {
					if firstErr == nil {
						firstErr = loadErr
					}
					continue
				}
				if !found || len(recs) == 0 {
					continue
				}
				for _, rec := range recs {
					s.SetPOI(dim, rec)
					if rec.Type == POITypeNetherPortal {
						portalEntries = append(portalEntries, world.PortalPOIEntry{
							Pos:  world.BlockPos{X: int(rec.X), Y: int(rec.Y), Z: int(rec.Z)},
							Axis: world.PortalAxisX,
						})
					}
				}
			}
		}

		if len(portalEntries) > 0 {
			if cache := s.DimensionChunks(dim); cache != nil {
				for _, pe := range portalEntries {
					axis := pe.Axis
					if cache.IsChunkLoaded(int32(pe.Pos.X>>4), int32(pe.Pos.Z>>4)) {
						if _, props, ok := world.BlockStateProperties(cache.GetBlock(pe.Pos.X, pe.Pos.Y, pe.Pos.Z)); ok {
							if a := props["axis"]; a == world.PortalAxisX || a == world.PortalAxisZ {
								axis = a
							}
						}
					}
					cache.RegisterPortalPOI(pe.Pos, axis)
				}
			}
		}
	}
	return firstErr
}
