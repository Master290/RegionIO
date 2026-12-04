package world

import (
	"sync"

	"regionio/internal/worldgen"
)

type jigsawCacheKey struct {
	setID string
	seed  int64
	sx    int32
	sz    int32
}

var (
	jigsawStartMu    sync.RWMutex
	jigsawStartCache = map[jigsawCacheKey]*JigsawStart{}
	jigsawInflight   = map[jigsawCacheKey]chan struct{}{}
)

func getCachedJigsawStart(seed int64, setID string, sx, sz int32) (*JigsawStart, bool) {
	jigsawStartMu.RLock()
	cached, ok := jigsawStartCache[jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}]
	jigsawStartMu.RUnlock()
	return cached, ok
}

func putCachedJigsawStart(seed int64, setID string, sx, sz int32, start *JigsawStart) {
	jigsawStartMu.Lock()
	if len(jigsawStartCache) >= maxJigsawStartCacheEntries {
		clear(jigsawStartCache)
	}
	jigsawStartCache[jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}] = start
	jigsawStartMu.Unlock()
}

// JigsawSetGenerationPoint checks if (sx, sz) is a valid start chunk for the
// given Jigsaw structure set (e.g. "minecraft:villages", "minecraft:pillager_outposts",
// "minecraft:ancient_cities", "minecraft:trail_ruins", "minecraft:trial_chambers")
// and returns its assembled JigsawStart.
func JigsawSetGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, setID string, seed int64, sx, sz int32) (*JigsawStart, error) {
	if sets == nil {
		return nil, nil
	}
	setID = normalizeResourceID(setID)
	set := sets.Sets[setID]
	if set == nil || !set.IsStartChunk(seed, sx, sz) {
		return nil, nil
	}
	if od != nil {
		key := jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}
		for {
			jigsawStartMu.RLock()
			cached, ok := jigsawStartCache[key]
			wait := jigsawInflight[key]
			jigsawStartMu.RUnlock()
			if ok {
				return cached, nil
			}
			if wait != nil {
				<-wait
				continue
			}
			jigsawStartMu.Lock()
			if cached, ok := jigsawStartCache[key]; ok {
				jigsawStartMu.Unlock()
				return cached, nil
			}
			if wait := jigsawInflight[key]; wait != nil {
				jigsawStartMu.Unlock()
				<-wait
				continue
			}
			inflight := make(chan struct{})
			jigsawInflight[key] = inflight
			jigsawStartMu.Unlock()
			defer func() {
				jigsawStartMu.Lock()
				delete(jigsawInflight, key)
				close(inflight)
				jigsawStartMu.Unlock()
			}()
			break
		}
	}
	stub, ok := FindStructureSetStart(od, sets, setID, seed, sx, sz)
	if !ok || stub == nil {
		if od != nil {
			putCachedJigsawStart(seed, setID, sx, sz, nil)
		}
		return nil, nil
	}
	def := sets.Structures[stub.StructureName]
	if def == nil {
		return nil, nil
	}
	start, err := BuildJigsawStart(od, sets, def, seed, sx, sz, nil)
	if err == nil && od != nil {
		putCachedJigsawStart(seed, setID, sx, sz, start)
	}
	return start, err
}

// VillageGenerationPoint checks if (sx, sz) is a valid Village start chunk and
// returns its assembled JigsawStart.
func VillageGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, sx, sz int32) (*JigsawStart, error) {
	return JigsawSetGenerationPoint(od, sets, "minecraft:villages", seed, sx, sz)
}

// BeardifierForJigsawStarts computes the Beardifier density contribution at
// (x, y, z) from all provided JigsawStarts overlapping chunk (chunkX, chunkZ),
// matching net.minecraft.world.level.levelgen.Beardifier.compute.
func BeardifierForJigsawStarts(starts []*JigsawStart, chunkX, chunkZ int32, x, y, z int) float64 {
	if len(starts) == 0 {
		return 0.0
	}
	chunkMinX := int(chunkX) * 16
	chunkMinZ := int(chunkZ) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	total := 0.0
	for _, st := range starts {
		adapt := st.TerrainAdaptation
		if adapt == "" || adapt == "none" {
			continue
		}
		for _, p := range st.Pieces {
			if !msBoxesIntersect(p.Box, closeBox) {
				continue
			}
			if p.Element.Projection == "rigid" {
				box := p.Box
				dx := max(0, max(box.minX-x, x-box.maxX))
				dz := max(0, max(box.minZ-z, z-box.maxZ))
				if dx < 12 && dz < 12 {
					groundY := box.minY + p.GroundLevelDelta
					dyFromGround := y - groundY
					switch adapt {
					case "bury":
						if dx < 6 && dz < 6 && dyFromGround > -12 && dyFromGround < 12 {
							total += worldgen.BuryContribution(float64(dx), float64(dyFromGround)/2.0, float64(dz))
						}
					case "beard_thin":
						if uint(dyFromGround+12) < 24 {
							total += worldgen.BeardContribution(dx, dyFromGround, dz, dyFromGround) * 0.8
						}
					case "beard_box":
						dy := max(0, max(groundY-y, y-box.maxY))
						if dy < 12 {
							total += worldgen.BeardContribution(dx, dy, dz, dyFromGround) * 0.8
						}
					case "encapsulate":
						dy := max(0, max(box.minY-y, y-box.maxY))
						if dy < 12 {
							total += worldgen.BuryContribution(float64(dx)/2.0, float64(dy)/2.0, float64(dz)/2.0) * 0.8
						}
					}
				}
			}
			for _, j := range p.Junctions {
				if j.SourceX > chunkMinX-12 && j.SourceZ > chunkMinZ-12 &&
					j.SourceX < chunkMinX+15+12 && j.SourceZ < chunkMinZ+15+12 {
					jdx := x - j.SourceX
					jdy := y - j.SourceGroundY
					jdz := z - j.SourceZ
					if uint(jdx+12) < 24 && uint(jdy+12) < 24 && uint(jdz+12) < 24 {
						total += worldgen.BeardContribution(jdx, jdy, jdz, jdy) * 0.4
					}
				}
			}
		}
	}
	return total
}

type beardifierRigid struct {
	box              msBox
	groundLevelDelta int
	adaptation       string
}

type chunkBeardifier struct {
	affectedBox msBox
	rigids      []beardifierRigid
	junctions   []JigsawJunction
}

func buildChunkBeardifier(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *chunkBeardifier {
	if od == nil {
		return nil
	}
	sets, err := worldgen.LoadStructureSets()
	if err != nil || sets == nil {
		return nil
	}
	chunkMinX := int(cx) * 16
	chunkMinZ := int(cz) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	var rigids []beardifierRigid
	var junctions []JigsawJunction
	var affected msBox
	hasAffected := false
	includeBox := func(b msBox) {
		if !hasAffected {
			affected = b
			hasAffected = true
		} else {
			affected = msEncapsulate(affected, b)
		}
	}

	addJigsawChunk := func(setID string, sx, sz int32) {
		st, err := JigsawSetGenerationPoint(od, sets, setID, seed, sx, sz)
		if err != nil || st == nil {
			return
		}
		adapt := st.TerrainAdaptation
		if adapt == "" || adapt == "none" {
			return
		}
		if !msBoxesIntersect(st.Box, closeBox) {
			return
		}
		for _, p := range st.Pieces {
			if !msBoxesIntersect(p.Box, closeBox) {
				continue
			}
			if p.Element.Projection == "rigid" {
				rigids = append(rigids, beardifierRigid{
					box:              p.Box,
					groundLevelDelta: p.GroundLevelDelta,
					adaptation:       adapt,
				})
				includeBox(p.Box)
			}
			for _, j := range p.Junctions {
				if j.SourceX > chunkMinX-12 && j.SourceZ > chunkMinZ-12 &&
					j.SourceX < chunkMinX+15+12 && j.SourceZ < chunkMinZ+15+12 {
					junctions = append(junctions, j)
					includeBox(msBox{
						minX: j.SourceX, minY: j.SourceGroundY, minZ: j.SourceZ,
						maxX: j.SourceX, maxY: j.SourceGroundY, maxZ: j.SourceZ,
					})
				}
			}
		}
	}

	for _, jSet := range []struct {
		setID  string
		radius int32
	}{
		{"minecraft:ancient_cities", 8},
		{"minecraft:trail_ruins", 6},
		{"minecraft:trial_chambers", 8},
		{"minecraft:pillager_outposts", 6},
		{"minecraft:villages", 6},
	} {
		set := sets.Sets[jSet.setID]
		if set == nil {
			continue
		}
		if set.Placement != nil && set.Placement.RandomSpread != nil && set.Placement.RandomSpread.Spacing > 0 && set.Placement.ExclusionZone == nil {
			rs := set.Placement.RandomSpread
			spacing := int32(rs.Spacing)
			minGX := floorDiv32(cx-jSet.radius, spacing)
			maxGX := floorDiv32(cx+jSet.radius, spacing)
			minGZ := floorDiv32(cz-jSet.radius, spacing)
			maxGZ := floorDiv32(cz+jSet.radius, spacing)
			for gx := minGX; gx <= maxGX; gx++ {
				for gz := minGZ; gz <= maxGZ; gz++ {
					cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
					sx, sz := cand[0], cand[1]
					if sx < cx-jSet.radius || sx > cx+jSet.radius || sz < cz-jSet.radius || sz > cz+jSet.radius {
						continue
					}
					if !set.IsStartChunk(seed, sx, sz) {
						continue
					}
					addJigsawChunk(jSet.setID, sx, sz)
				}
			}
		} else {
			for sx := cx - jSet.radius; sx <= cx+jSet.radius; sx++ {
				for sz := cz - jSet.radius; sz <= cz+jSet.radius; sz++ {
					if !set.IsStartChunk(seed, sx, sz) {
						continue
					}
					addJigsawChunk(jSet.setID, sx, sz)
				}
			}
		}
	}

	if int64(cx)*int64(cx)+int64(cz)*int64(cz) >= 60*60 {
		for sx := cx - 8; sx <= cx+8; sx++ {
			for sz := cz - 8; sz <= cz+8; sz++ {
				st, err := StrongholdGenerationPoint(od, sets, seed, sx, sz)
				if err != nil || st == nil {
					continue
				}
				if st.Box != (msBox{}) && !msBoxesIntersect(st.Box, closeBox) {
					continue
				}
				for _, p := range st.Pieces {
					if !msBoxesIntersect(p.box, closeBox) {
						continue
					}
					rigids = append(rigids, beardifierRigid{
						box:              p.box,
						groundLevelDelta: 0,
						adaptation:       "bury",
					})
					includeBox(p.box)
				}
			}
		}
	}

	if !hasAffected {
		return nil
	}
	affected.minX -= 24
	affected.minY -= 24
	affected.minZ -= 24
	affected.maxX += 24
	affected.maxY += 24
	affected.maxZ += 24
	return &chunkBeardifier{
		affectedBox: affected,
		rigids:      rigids,
		junctions:   junctions,
	}
}

func (b *chunkBeardifier) compute(x, y, z int) float64 {
	if b == nil {
		return 0.0
	}
	if x < b.affectedBox.minX || x > b.affectedBox.maxX ||
		y < b.affectedBox.minY || y > b.affectedBox.maxY ||
		z < b.affectedBox.minZ || z > b.affectedBox.maxZ {
		return 0.0
	}
	total := 0.0
	rigids := b.rigids
	for i := range rigids {
		r := &rigids[i]
		box := r.box
		dx := 0
		if x < box.minX {
			dx = box.minX - x
		} else if x > box.maxX {
			dx = x - box.maxX
		}
		if dx >= 12 {
			continue
		}
		dz := 0
		if z < box.minZ {
			dz = box.minZ - z
		} else if z > box.maxZ {
			dz = z - box.maxZ
		}
		if dz >= 12 {
			continue
		}
		groundY := box.minY + r.groundLevelDelta
		dyFromGround := y - groundY
		switch r.adaptation {
		case "bury":
			if dx < 6 && dz < 6 && dyFromGround > -12 && dyFromGround < 12 {
				total += worldgen.BuryContribution(float64(dx), float64(dyFromGround)/2.0, float64(dz))
			}
		case "beard_thin":
			if uint(dyFromGround+12) < 24 {
				total += worldgen.BeardContribution(dx, dyFromGround, dz, dyFromGround) * 0.8
			}
		case "beard_box":
			dy := 0
			if y < groundY {
				dy = groundY - y
			} else if y > box.maxY {
				dy = y - box.maxY
			}
			if dy < 12 {
				total += worldgen.BeardContribution(dx, dy, dz, dyFromGround) * 0.8
			}
		case "encapsulate":
			dy := 0
			if y < box.minY {
				dy = box.minY - y
			} else if y > box.maxY {
				dy = y - box.maxY
			}
			if dy < 12 {
				total += worldgen.BuryContribution(float64(dx)/2.0, float64(dy)/2.0, float64(dz)/2.0) * 0.8
			}
		}
	}
	junctions := b.junctions
	for i := range junctions {
		j := &junctions[i]
		jdx := x - j.SourceX
		if uint(jdx+12) >= 24 {
			continue
		}
		jdz := z - j.SourceZ
		if uint(jdz+12) >= 24 {
			continue
		}
		jdy := y - j.SourceGroundY
		if uint(jdy+12) >= 24 {
			continue
		}
		total += worldgen.BeardContribution(jdx, jdy, jdz, jdy) * 0.4
	}
	return total
}
