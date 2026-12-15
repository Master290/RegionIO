package world

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/world/anvil"
)

// CurrentDataVersion is the Minecraft Java 26.1.2 world (NBT) DataVersion
// ("world_version" from 26.1.2 server.jar version.json).
const CurrentDataVersion int32 = dataVersion26

// POIRecord represents a single Point of Interest entry in Vanilla Minecraft
// Java 26.1.2 `poi/r.<rx>.<rz>.mca` chunk storage.
type POIRecord struct {
	X           int32
	Y           int32
	Z           int32
	Type        string
	FreeTickets int32
}

// Dir returns the root directory backed by this Store.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// VanillaDimensionSubdir returns the classic Vanilla Anvil dimension folder
// relative to a world root directory:
//   - minecraft:overworld  -> ""       (entities/, poi/)
//   - minecraft:the_nether -> "DIM-1"  (DIM-1/entities/, DIM-1/poi/)
//   - minecraft:the_end    -> "DIM1"   (DIM1/entities/, DIM1/poi/)
//   - custom dimensions    -> "dimensions/<ns>/<path>"
func VanillaDimensionSubdir(dim string) string {
	norm := NormalizeDimension(dim)
	switch norm {
	case DimensionOverworld:
		return ""
	case DimensionNether:
		return "DIM-1"
	case DimensionEnd:
		return "DIM1"
	default:
		ns, path := "minecraft", norm
		if idx := strings.IndexByte(norm, ':'); idx >= 0 {
			ns = norm[:idx]
			path = norm[idx+1:]
		}
		return filepath.Join("dimensions", ns, path)
	}
}

// AnvilDimensionStore returns a Store rooted at the Vanilla Anvil dimension
// directory for dim under s.dir:
//   - Overworld: s itself (`<worldDir>/entities/`, `<worldDir>/poi/`)
//   - Nether: `<worldDir>/DIM-1` (`DIM-1/entities/`, `DIM-1/poi/`)
//   - End: `<worldDir>/DIM1` (`DIM1/entities/`, `DIM1/poi/`)
//
// When create is false and the dimension subdirectory has neither `entities/`
// nor `poi/`, (nil, nil) is returned without creating directories on disk.
// Sub-stores returned here are owned by s and closed by s.Close().
func (s *Store) AnvilDimensionStore(dim string, create bool) (*Store, error) {
	if s == nil {
		return nil, nil
	}
	norm := NormalizeDimension(dim)
	subRel := VanillaDimensionSubdir(norm)
	if subRel == "" {
		return s, nil
	}
	subDir := filepath.Join(s.dir, subRel)
	if filepath.Clean(subDir) == filepath.Clean(s.dir) {
		return s, nil
	}

	s.dimMu.Lock()
	defer s.dimMu.Unlock()
	if existing, ok := s.anvilDimStores[norm]; ok && existing != nil {
		return existing, nil
	}
	if !create {
		hasEnt := dirExists(filepath.Join(subDir, "entities"))
		hasPOI := dirExists(filepath.Join(subDir, "poi"))
		if !hasEnt && !hasPOI {
			return nil, nil
		}
	}
	sub := &Store{
		dir:           subDir,
		pool:          s.ensurePool(),
		regions:       make(map[[2]int]*RegionFile),
		entityRegions: make(map[[2]int]*RegionFile),
		poiRegions:    make(map[[2]int]*RegionFile),
	}
	if dt, ok := LookupDimensionType(norm); ok {
		sub.dimType = &dt
	}
	if s.anvilDimStores == nil {
		s.anvilDimStores = make(map[string]*Store)
	}
	s.anvilDimStores[norm] = sub
	return sub, nil
}

// AlternateDimensionAnvilStore returns a read-only Store pointing at the 26.1.2
// `dimensions/<ns>/<path>` directory for dim when it differs from
// AnvilDimensionStore and already contains an `entities/` or `poi/` directory.
// Returns (nil, nil) if not present. Owned by s and closed by s.Close().
func (s *Store) AlternateDimensionAnvilStore(dim string) (*Store, error) {
	if s == nil {
		return nil, nil
	}
	norm := NormalizeDimension(dim)
	altDir := DimensionStorageDir(s.dir, norm)
	primaryRel := VanillaDimensionSubdir(norm)
	primaryDir := s.dir
	if primaryRel != "" {
		primaryDir = filepath.Join(s.dir, primaryRel)
	}
	if altDir == "" || filepath.Clean(altDir) == filepath.Clean(primaryDir) {
		return nil, nil
	}
	if !dirExists(filepath.Join(altDir, "entities")) && !dirExists(filepath.Join(altDir, "poi")) {
		return nil, nil
	}
	key := "alt:" + norm
	s.dimMu.Lock()
	defer s.dimMu.Unlock()
	if existing, ok := s.anvilDimStores[key]; ok && existing != nil {
		return existing, nil
	}
	sub := &Store{
		dir:           altDir,
		pool:          s.ensurePool(),
		regions:       make(map[[2]int]*RegionFile),
		entityRegions: make(map[[2]int]*RegionFile),
		poiRegions:    make(map[[2]int]*RegionFile),
	}
	if dt, ok := LookupDimensionType(norm); ok {
		sub.dimType = &dt
	}
	if s.anvilDimStores == nil {
		s.anvilDimStores = make(map[string]*Store)
	}
	s.anvilDimStores[key] = sub
	return sub, nil
}

func (s *Store) closeAnvilDimensionStores() error {
	if s == nil {
		return nil
	}
	s.dimMu.Lock()
	stores := s.anvilDimStores
	s.anvilDimStores = nil
	s.dimMu.Unlock()
	var firstErr error
	for _, sub := range stores {
		if sub != nil && sub != s {
			if err := sub.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// acquirePOIRegion returns a refcounted Anvil POI RegionFile (`poi/r.<rx>.<rz>.mca`)
// for chunk (cx, cz). When create is false and the region file does not exist on
// disk, (nil, noop, nil) is returned without creating an empty `poi/` directory.
func (s *Store) acquirePOIRegion(cx, cz int32, create bool) (*RegionFile, func(), error) {
	rx, rz, _, _ := regionIndex(cx, cz)
	p := s.ensurePool()
	pk := anvil.RegionPoolKey{Owner: s, Kind: regionKindPOI, RX: rx, RZ: rz}
	if rf, rel := p.GetPinned(pk); rf != nil {
		return rf, rel, nil
	}
	key := [2]int{rx, rz}
	if !create {
		s.mu.RLock()
		_, missing := s.missingPOIRegions[key]
		s.mu.RUnlock()
		if missing {
			return nil, func() {}, nil
		}
	}
	poiDir := filepath.Join(s.dir, "poi")
	if !create {
		poiPath := filepath.Join(poiDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, err := os.Stat(poiPath); err != nil {
			if os.IsNotExist(err) {
				s.mu.Lock()
				if s.missingPOIRegions == nil || len(s.missingPOIRegions) >= maxMissingRegionCache {
					s.missingPOIRegions = make(map[[2]int]struct{})
				}
				s.missingPOIRegions[key] = struct{}{}
				s.mu.Unlock()
				return nil, func() {}, nil
			}
			return nil, nil, err
		}
	}
	rf, err := OpenRegion(poiDir, rx, rz)
	if err != nil {
		return nil, nil, err
	}
	rf.SetSyncWrites(p.SyncWrites())
	rf, rel := p.InsertOrGetPinned(pk, rf)
	return rf, rel, nil
}

func (s *Store) poiRegionFor(cx, cz int32, create bool) (*RegionFile, error) {
	rf, rel, err := s.acquirePOIRegion(cx, cz, create)
	if err != nil || rf == nil {
		return rf, err
	}
	rel()
	return rf, nil
}

// SaveChunkEntitiesNBT writes entities into the Vanilla Minecraft Java 26.1.2
// Anvil entity region file (`entities/r.<rx>.<rz>.mca`) for chunk (cx, cz).
//
// Root NBT format:
//   - DataVersion (Int = CurrentDataVersion)
//   - Position (IntArray [cx, cz])
//   - Entities (List<Compound>)
func (s *Store) SaveChunkEntitiesNBT(cx, cz int32, entities []nbt.Compound) error {
	if s == nil {
		return nil
	}
	entRF, releaseEnt, err := s.acquireEntityRegion(cx, cz, true)
	if err != nil {
		return err
	}
	defer releaseEnt()
	_, _, lx, lz := regionIndex(cx, cz)

	elems := make([]nbt.Tag, 0, len(entities))
	for i := range entities {
		cloned := CloneNBTCompound(&entities[i])
		if cloned != nil {
			elems = append(elems, cloned)
		}
	}
	elemID := byte(nbt.TagEnd)
	if len(elems) > 0 {
		elemID = nbt.TagCompound
	}
	root := nbt.NewCompound().
		Set("DataVersion", nbt.Int(CurrentDataVersion)).
		Set("Position", nbt.IntArray{cx, cz}).
		Set("Entities", nbt.List{
			ElemID: elemID,
			Elems:  elems,
		})
	return entRF.WriteChunk(lx, lz, nbt.MarshalNamed("", root))
}

// LoadChunkEntitiesNBT reads the Vanilla Minecraft Java 26.1.2 entity list for
// chunk (cx, cz) from `entities/r.<rx>.<rz>.mca`. Returns (nil, false, nil) if
// the region file or chunk entry is absent.
func (s *Store) LoadChunkEntitiesNBT(cx, cz int32) ([]nbt.Compound, bool, error) {
	if s == nil {
		return nil, false, nil
	}
	rx, rz, lx, lz := regionIndex(cx, cz)
	entRF, releaseEnt, err := s.acquireEntityRegion(cx, cz, false)
	if err != nil {
		return nil, false, err
	}
	rawBuf := acquireCodecBuf()
	defer releaseCodecBuf(rawBuf)

	if entRF != nil {
		err = entRF.ReadChunkInto(lx, lz, rawBuf)
		releaseEnt()
	} else {
		err = ErrChunkNotFound
	}
	if errors.Is(err, ErrChunkNotFound) && s.fallbackDir != "" {
		fbDir := filepath.Join(s.fallbackDir, "entities")
		fbPath := filepath.Join(fbDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, statErr := os.Stat(fbPath); statErr == nil {
			if fbRF, fbErr := OpenRegion(fbDir, rx, rz); fbErr == nil {
				rawBuf.Reset()
				err = fbRF.ReadChunkInto(lx, lz, rawBuf)
				_ = fbRF.Close()
			}
		}
	}
	if errors.Is(err, ErrChunkNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	_, tag, err := nbt.UnmarshalNamed(rawBuf.Bytes())
	if err != nil {
		return nil, false, fmt.Errorf("world: decode entity chunk (%d,%d) NBT: %w", cx, cz, err)
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		return nil, false, fmt.Errorf("world: entity chunk (%d,%d) root is not a compound", cx, cz)
	}

	var out []nbt.Compound
	if listTag, hasList := root.Get("Entities"); hasList {
		if list, ok := listTag.(nbt.List); ok && len(list.Elems) > 0 {
			out = make([]nbt.Compound, 0, len(list.Elems))
			for _, elem := range list.Elems {
				comp, ok := elem.(*nbt.Compound)
				if !ok || comp == nil {
					continue
				}
				if cloned := CloneNBTCompound(comp); cloned != nil {
					out = append(out, *cloned)
				}
			}
		}
	}
	return out, true, nil
}

// ListEntityChunks returns the sorted list of chunk coordinates (cx, cz)
// present across all `entities/r.<rx>.<rz>.mca` files in this Store.
func (s *Store) ListEntityChunks() ([][2]int32, error) {
	if s == nil {
		return nil, nil
	}
	return s.listRegionChunks("entities", false)
}

// SaveChunkPOIs writes POI records for chunk (cx, cz) into the Vanilla
// Minecraft Java 26.1.2 Anvil POI region file (`poi/r.<rx>.<rz>.mca`).
//
// Root NBT format:
//   - DataVersion (Int = CurrentDataVersion)
//   - Sections (Compound keyed by section Y string e.g. "4" ->
//     {Valid: Byte(1), Records: [{pos: IntArray[x,y,z], type: String, free_tickets: Int}]})
func (s *Store) SaveChunkPOIs(cx, cz int32, records []POIRecord) error {
	if s == nil {
		return nil
	}
	poiRF, releasePOI, err := s.acquirePOIRegion(cx, cz, true)
	if err != nil {
		return err
	}
	defer releasePOI()
	_, _, lx, lz := regionIndex(cx, cz)

	bySection := make(map[int32][]POIRecord)
	for _, rec := range records {
		typ := normalizePOIResourceName(rec.Type)
		if typ == "" {
			continue
		}
		rec.Type = typ
		secY := rec.Y >> 4
		bySection[secY] = append(bySection[secY], rec)
	}

	sectionYs := make([]int32, 0, len(bySection))
	for sy := range bySection {
		sectionYs = append(sectionYs, sy)
	}
	sort.Slice(sectionYs, func(i, j int) bool { return sectionYs[i] < sectionYs[j] })

	sections := nbt.NewCompound()
	for _, sy := range sectionYs {
		recs := bySection[sy]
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
		recElems := make([]nbt.Tag, 0, len(recs))
		for _, r := range recs {
			recComp := nbt.NewCompound().
				Set("pos", nbt.IntArray{r.X, r.Y, r.Z}).
				Set("type", nbt.String(r.Type)).
				Set("free_tickets", nbt.Int(r.FreeTickets))
			recElems = append(recElems, recComp)
		}
		elemID := byte(nbt.TagEnd)
		if len(recElems) > 0 {
			elemID = nbt.TagCompound
		}
		secComp := nbt.NewCompound().
			Set("Valid", nbt.Byte(1)).
			Set("Records", nbt.List{
				ElemID: elemID,
				Elems:  recElems,
			})
		sections.Set(strconv.FormatInt(int64(sy), 10), secComp)
	}

	root := nbt.NewCompound().
		Set("DataVersion", nbt.Int(CurrentDataVersion)).
		Set("Sections", sections)
	return poiRF.WriteChunk(lx, lz, nbt.MarshalNamed("", root))
}

// LoadChunkPOIs reads the Vanilla Minecraft Java 26.1.2 POI records for chunk
// (cx, cz) from `poi/r.<rx>.<rz>.mca`. Returns (nil, false, nil) if the region
// file or chunk entry is absent.
func (s *Store) LoadChunkPOIs(cx, cz int32) ([]POIRecord, bool, error) {
	if s == nil {
		return nil, false, nil
	}
	rx, rz, lx, lz := regionIndex(cx, cz)
	poiRF, releasePOI, err := s.acquirePOIRegion(cx, cz, false)
	if err != nil {
		return nil, false, err
	}
	rawBuf := acquireCodecBuf()
	defer releaseCodecBuf(rawBuf)

	if poiRF != nil {
		err = poiRF.ReadChunkInto(lx, lz, rawBuf)
		releasePOI()
	} else {
		err = ErrChunkNotFound
	}
	if errors.Is(err, ErrChunkNotFound) && s.fallbackDir != "" {
		fbDir := filepath.Join(s.fallbackDir, "poi")
		fbPath := filepath.Join(fbDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, statErr := os.Stat(fbPath); statErr == nil {
			if fbRF, fbErr := OpenRegion(fbDir, rx, rz); fbErr == nil {
				rawBuf.Reset()
				err = fbRF.ReadChunkInto(lx, lz, rawBuf)
				_ = fbRF.Close()
			}
		}
	}
	if errors.Is(err, ErrChunkNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	_, tag, err := nbt.UnmarshalNamed(rawBuf.Bytes())
	if err != nil {
		return nil, false, fmt.Errorf("world: decode poi chunk (%d,%d) NBT: %w", cx, cz, err)
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		return nil, false, fmt.Errorf("world: poi chunk (%d,%d) root is not a compound", cx, cz)
	}

	var out []POIRecord
	if secTag, hasSec := root.Get("Sections"); hasSec {
		if sections, ok := secTag.(*nbt.Compound); ok && sections != nil {
			for _, secKey := range sections.Keys() {
				val, ok := sections.Get(secKey)
				if !ok {
					continue
				}
				secComp, ok := val.(*nbt.Compound)
				if !ok || secComp == nil {
					continue
				}
				recTag, hasRecs := secComp.Get("Records")
				if !hasRecs {
					continue
				}
				recList, ok := recTag.(nbt.List)
				if !ok || len(recList.Elems) == 0 {
					continue
				}
				for _, elem := range recList.Elems {
					rc, ok := elem.(*nbt.Compound)
					if !ok || rc == nil {
						continue
					}
					posTag, hasPos := rc.Get("pos")
					if !hasPos {
						continue
					}
					posArr, ok := posTag.(nbt.IntArray)
					if !ok || len(posArr) < 3 {
						continue
					}
					typeTag, hasType := rc.Get("type")
					if !hasType {
						continue
					}
					typeStr, ok := typeTag.(nbt.String)
					if !ok {
						continue
					}
					normType := normalizePOIResourceName(string(typeStr))
					if normType == "" {
						continue
					}
					freeTickets := int32(nbtAsInt(rc, "free_tickets"))
					out = append(out, POIRecord{
						X:           posArr[0],
						Y:           posArr[1],
						Z:           posArr[2],
						Type:        normType,
						FreeTickets: freeTickets,
					})
				}
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Y != out[j].Y {
			return out[i].Y < out[j].Y
		}
		if out[i].X != out[j].X {
			return out[i].X < out[j].X
		}
		if out[i].Z != out[j].Z {
			return out[i].Z < out[j].Z
		}
		return out[i].Type < out[j].Type
	})
	return out, true, nil
}

// ListPOIChunks returns the sorted list of chunk coordinates (cx, cz) present
// across all `poi/r.<rx>.<rz>.mca` files in this Store.
func (s *Store) ListPOIChunks() ([][2]int32, error) {
	if s == nil {
		return nil, nil
	}
	return s.listRegionChunks("poi", true)
}

func (s *Store) listRegionChunks(subdir string, isPOI bool) ([][2]int32, error) {
	dir := filepath.Join(s.dir, subdir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	seen := make(map[[2]int32]struct{})
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		rx, rz, ok := parseRegionFileName(entry.Name())
		if !ok {
			continue
		}
		offsets, err := s.readRegionOffsetTable(filepath.Join(dir, entry.Name()), rx, rz, isPOI)
		if err != nil {
			return nil, err
		}
		for idx, loc := range offsets {
			if loc == 0 {
				continue
			}
			lx := idx & 31
			lz := idx >> 5
			cx := int32(rx*32 + lx)
			cz := int32(rz*32 + lz)
			seen[[2]int32{cx, cz}] = struct{}{}
		}
	}

	if len(seen) == 0 {
		return nil, nil
	}
	out := make([][2]int32, 0, len(seen))
	for pos := range seen {
		out = append(out, pos)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out, nil
}

func (s *Store) readRegionOffsetTable(path string, rx, rz int, isPOI bool) ([chunksPerRegion]uint32, error) {
	var offsets [chunksPerRegion]uint32
	kind := regionKindEntity
	if isPOI {
		kind = regionKindPOI
	}
	if rf, release := s.ensurePool().GetPinned(anvil.RegionPoolKey{Owner: s, Kind: kind, RX: rx, RZ: rz}); rf != nil {
		offsets = rf.OffsetsSnapshot()
		release()
		return offsets, nil
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return offsets, nil
		}
		return offsets, err
	}
	defer f.Close()

	var hdr [sectorSize]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			if n < 4 {
				return offsets, nil
			}
			for i := 0; i < n/4 && i < chunksPerRegion; i++ {
				offsets[i] = binary.BigEndian.Uint32(hdr[i*4:])
			}
			return offsets, nil
		}
		return offsets, err
	}
	for i := 0; i < chunksPerRegion; i++ {
		offsets[i] = binary.BigEndian.Uint32(hdr[i*4:])
	}
	return offsets, nil
}

func normalizePOIResourceName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}
