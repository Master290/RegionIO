package world

import (
	"encoding/json"
	"strings"

	"regionio/internal/worldgen"
)

type msBox32 struct {
	minX, minY, minZ, maxX, maxY, maxZ int32
}

// jigsawFreeSpace models VoxelShape collision space (container minus placed piece boxes).
type jigsawFreeSpace struct {
	container  msBox
	subUnion   msBox32
	hasSub     bool
	subtracted []msBox32
}

func (f *jigsawFreeSpace) collides(cand msBox) bool {
	if cand.minX < f.container.minX || cand.maxX > f.container.maxX ||
		cand.minY < f.container.minY || cand.maxY > f.container.maxY ||
		cand.minZ < f.container.minZ || cand.maxZ > f.container.maxZ {
		return true
	}
	if !f.hasSub {
		return false
	}
	cMinX, cMaxX := int32(cand.minX), int32(cand.maxX)
	cMinY, cMaxY := int32(cand.minY), int32(cand.maxY)
	cMinZ, cMaxZ := int32(cand.minZ), int32(cand.maxZ)
	if cMinX > f.subUnion.maxX || cMaxX < f.subUnion.minX ||
		cMinZ > f.subUnion.maxZ || cMaxZ < f.subUnion.minZ ||
		cMinY > f.subUnion.maxY || cMaxY < f.subUnion.minY {
		return false
	}
	subs := f.subtracted
	for i := range subs {
		s := subs[i]
		if cMinX <= s.maxX && cMaxX >= s.minX &&
			cMinZ <= s.maxZ && cMaxZ >= s.minZ &&
			cMinY <= s.maxY && cMaxY >= s.minY {
			return true
		}
	}
	return false
}

func (f *jigsawFreeSpace) subtract(cand msBox) {
	b := msBox32{
		minX: int32(cand.minX),
		minY: int32(cand.minY),
		minZ: int32(cand.minZ),
		maxX: int32(cand.maxX),
		maxY: int32(cand.maxY),
		maxZ: int32(cand.maxZ),
	}
	if !f.hasSub {
		f.subUnion = b
		f.hasSub = true
	} else {
		if b.minX < f.subUnion.minX {
			f.subUnion.minX = b.minX
		}
		if b.minY < f.subUnion.minY {
			f.subUnion.minY = b.minY
		}
		if b.minZ < f.subUnion.minZ {
			f.subUnion.minZ = b.minZ
		}
		if b.maxX > f.subUnion.maxX {
			f.subUnion.maxX = b.maxX
		}
		if b.maxY > f.subUnion.maxY {
			f.subUnion.maxY = b.maxY
		}
		if b.maxZ > f.subUnion.maxZ {
			f.subUnion.maxZ = b.maxZ
		}
	}
	f.subtracted = append(f.subtracted, b)
}

type jigsawPieceState struct {
	piece *JigsawPiece
	free  *jigsawFreeSpace
	depth int
}

type prioBucket struct {
	prio  int
	head  int
	items []jigsawPieceState
}

type sequencedPriorityQueue struct {
	buckets []prioBucket // kept sorted by prio descending
	total   int
}

func newSequencedPriorityQueue() *sequencedPriorityQueue {
	return &sequencedPriorityQueue{}
}

func (q *sequencedPriorityQueue) add(state jigsawPieceState, prio int) {
	q.total++
	// Fast path: match first bucket (common when all priorities are 0).
	if len(q.buckets) > 0 && q.buckets[0].prio == prio {
		q.buckets[0].items = append(q.buckets[0].items, state)
		return
	}
	idx := len(q.buckets)
	for i := range q.buckets {
		if q.buckets[i].prio == prio {
			q.buckets[i].items = append(q.buckets[i].items, state)
			return
		}
		if q.buckets[i].prio < prio {
			idx = i
			break
		}
	}
	q.buckets = append(q.buckets, prioBucket{})
	copy(q.buckets[idx+1:], q.buckets[idx:])
	q.buckets[idx] = prioBucket{
		prio:  prio,
		items: []jigsawPieceState{state},
	}
}

func (q *sequencedPriorityQueue) hasNext() bool {
	return q.total > 0
}

func (q *sequencedPriorityQueue) next() jigsawPieceState {
	for i := range q.buckets {
		b := &q.buckets[i]
		if b.head < len(b.items) {
			item := b.items[b.head]
			b.items[b.head] = jigsawPieceState{}
			b.head++
			if b.head == len(b.items) {
				b.head = 0
				b.items = b.items[:0]
			}
			q.total--
			return item
		}
	}
	return jigsawPieceState{}
}

func jigsawCanAttachPre(parent, child *preRotatedJigsaw) bool {
	if parent.front != jDirOther && child.front != jDirOther {
		if parent.front != jDirOpposite[child.front] {
			return false
		}
		if !parent.jointRollable && parent.top != child.top {
			return false
		}
		return parent.target == child.name
	}
	if parent.frontStr != jigsawOppositeDir(child.frontStr) {
		return false
	}
	if !parent.jointRollable && parent.topStr != child.topStr {
		return false
	}
	return parent.target == child.name
}

func jigsawCanAttach(parent, child rotatedJigsawInfo) bool {
	if parent.Front != jigsawOppositeDir(child.Front) {
		return false
	}
	if parent.Joint != "rollable" && parent.Top != child.Top {
		return false
	}
	return parent.Target == child.Name
}

type rawPoolAliasBinding struct {
	Type    string `json:"type"`
	Alias   string `json:"alias"`
	Target  string `json:"target"`
	Targets []struct {
		Data   string `json:"data"`
		Weight int    `json:"weight"`
	} `json:"targets"`
	Groups []struct {
		Data   []rawPoolAliasBinding `json:"data"`
		Weight int                   `json:"weight"`
	} `json:"groups"`
}

func applyPoolAliasBinding(b rawPoolAliasBinding, rng worldgen.RandomSource, out map[string]string) {
	switch normalizeResourceID(b.Type) {
	case "minecraft:direct":
		if b.Alias != "" && b.Target != "" {
			out[normalizeResourceID(b.Alias)] = normalizeResourceID(b.Target)
		}
	case "minecraft:random":
		if b.Alias == "" || len(b.Targets) == 0 {
			return
		}
		total := 0
		for _, t := range b.Targets {
			if t.Weight > 0 {
				total += t.Weight
			}
		}
		if total <= 0 {
			return
		}
		pick := int(rng.NextIntN(int32(total)))
		for _, t := range b.Targets {
			if t.Weight <= 0 {
				continue
			}
			if pick < t.Weight {
				out[normalizeResourceID(b.Alias)] = normalizeResourceID(t.Data)
				return
			}
			pick -= t.Weight
		}
	case "minecraft:random_group":
		if len(b.Groups) == 0 {
			return
		}
		total := 0
		for _, g := range b.Groups {
			if g.Weight > 0 {
				total += g.Weight
			}
		}
		if total <= 0 {
			return
		}
		pick := int(rng.NextIntN(int32(total)))
		for _, g := range b.Groups {
			if g.Weight <= 0 {
				continue
			}
			if pick < g.Weight {
				for _, sub := range g.Data {
					applyPoolAliasBinding(sub, rng, out)
				}
				return
			}
			pick -= g.Weight
		}
	}
}

// resolvePoolAliases ports PoolAliasLookup.create(List<PoolAliasBinding>, BlockPos, long).
func resolvePoolAliases(raw json.RawMessage, startPos [3]int, seed int64) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var bindings []rawPoolAliasBinding
	if err := json.Unmarshal(raw, &bindings); err != nil || len(bindings) == 0 {
		return nil
	}
	var fRng worldgen.Legacy
	fRng.SetSeed(seed)
	factorySeed := fRng.NextLong()
	var aliasRng worldgen.Legacy
	aliasRng.SetSeed(worldgen.MthGetSeed(startPos[0], startPos[1], startPos[2]) ^ factorySeed)
	out := make(map[string]string, len(bindings)*2)
	for _, b := range bindings {
		applyPoolAliasBinding(b, &aliasRng, out)
	}
	return out
}

func lookupPoolAlias(aliases map[string]string, pool string) string {
	norm := normalizeResourceID(pool)
	if len(aliases) > 0 {
		if target, ok := aliases[norm]; ok {
			return target
		}
	}
	return norm
}

func getPoolFallback(reg *worldgen.JigsawDataRegistry, pool *worldgen.TemplatePoolDef) *worldgen.TemplatePoolDef {
	if pool == nil {
		return nil
	}
	if pool.FallbackPool != nil {
		return pool.FallbackPool
	}
	return reg.GetPool(pool.Fallback)
}

// jigsawGenerationStubPos ports the start-element placement and biome check of
// JigsawStructure.findGenerationPoint + JigsawPlacement.addPieces.
func jigsawGenerationStubPos(
	od *worldgen.OverworldDensity,
	sets *worldgen.StructureSets,
	def *worldgen.StructureDef,
	seed int64,
	chunkX, chunkZ int32,
	random worldgen.RandomSource,
) ([3]int, bool) {
	if def == nil {
		return [3]int{}, false
	}
	reg, err := worldgen.LoadJigsawDataRegistry()
	if err != nil {
		return [3]int{}, false
	}
	if random == nil {
		r := worldgen.NewLegacy(0)
		r.SetLargeFeatureSeed(seed, int(chunkX), int(chunkZ))
		random = r
	}

	startY := def.SampleStartHeight(random)
	startPos := [3]int{int(chunkX) * 16, startY, int(chunkZ) * 16}
	poolAliases := resolvePoolAliases(def.PoolAliases, startPos, seed)

	rotation := int(random.NextIntN(4))
	startPool := reg.GetPool(lookupPoolAlias(poolAliases, def.StartPool))
	if startPool == nil || len(startPool.Expanded) == 0 {
		return [3]int{}, false
	}
	startElem := startPool.Expanded[int(random.NextIntN(int32(len(startPool.Expanded))))]
	if startElem.ElementType == "minecraft:empty_pool_element" {
		return [3]int{}, false
	}

	anchorPos := startPos
	if def.StartJigsawName != "" {
		wantName := normalizeResourceID(def.StartJigsawName)
		jigsaws, _ := appendShuffledPreJigsaws(nil, startElem, startPos, rotation, random, nil)
		found := false
		for _, j := range jigsaws {
			if j.name == wantName {
				anchorPos = [3]int{startPos[0] + j.relPos[0], startPos[1] + j.relPos[1], startPos[2] + j.relPos[2]}
				found = true
				break
			}
		}
		if !found {
			return [3]int{}, false
		}
	}

	offsetToAnchor := [3]int{anchorPos[0] - startPos[0], anchorPos[1] - startPos[1], anchorPos[2] - startPos[2]}
	piecePos := [3]int{startPos[0] - offsetToAnchor[0], startPos[1] - offsetToAnchor[1], startPos[2] - offsetToAnchor[2]}
	bb := getElementBoundingBox(startElem, piecePos, rotation)

	centerX := (bb.maxX + bb.minX) / 2
	centerZ := (bb.maxZ + bb.minZ) / 2
	targetY := piecePos[1]
	if def.ProjectStartToHeightmap != "" {
		oceanFloor := strings.Contains(def.ProjectStartToHeightmap, "OCEAN_FLOOR")
		targetY = startPos[1] + preCarveFirstOccupiedHeight(od, seed, centerX, centerZ, oceanFloor) + 1
	}
	oldGroundY := bb.minY + 1
	dy := targetY - oldGroundY
	bb.minY += dy
	bb.maxY += dy

	dimMinY := MinY
	dimHeight := WorldHeight
	if od != nil && od.Height > 0 {
		dimMinY = od.MinY
		dimHeight = od.Height
	}
	if def.DimensionPadding > 0 {
		if bb.minY < dimMinY+def.DimensionPadding || bb.maxY > dimMinY+dimHeight-1-def.DimensionPadding {
			return [3]int{}, false
		}
	}

	stubY := targetY + offsetToAnchor[1]
	stubPos := [3]int{centerX, stubY, centerZ}
	if !isStructureBiomeAllowed(od, sets, def, stubPos[0], stubPos[1], stubPos[2]) {
		return [3]int{}, false
	}
	return stubPos, true
}

// BuildJigsawStart ports JigsawStructure.findGenerationPoint and JigsawPlacement.addPieces.
// Returns (nil, nil) if the start pool is empty, dimension padding fails, or biome check fails.
func BuildJigsawStart(
	od *worldgen.OverworldDensity,
	sets *worldgen.StructureSets,
	def *worldgen.StructureDef,
	seed int64,
	chunkX, chunkZ int32,
	surfaceFirstFreeAt func(x, z int, oceanFloor bool) int,
) (*JigsawStart, error) {
	if def == nil {
		return nil, nil
	}
	reg, err := worldgen.LoadJigsawDataRegistry()
	if err != nil {
		return nil, err
	}
	if surfaceFirstFreeAt == nil {
		surfaceFirstFreeAt = func(x, z int, oceanFloor bool) int {
			return preCarveFirstOccupiedHeight(od, seed, x, z, oceanFloor) + 1
		}
	}

	var randomStorage worldgen.Legacy
	randomStorage.SetLargeFeatureSeed(seed, int(chunkX), int(chunkZ))
	random := &randomStorage

	startY := def.SampleStartHeight(random)
	startPos := [3]int{int(chunkX) * 16, startY, int(chunkZ) * 16}
	poolAliases := resolvePoolAliases(def.PoolAliases, startPos, seed)

	// RNG draw 1: Rotation.getRandom(random)
	rotation := int(random.NextIntN(4))

	startPool := reg.GetPool(lookupPoolAlias(poolAliases, def.StartPool))
	if startPool == nil || len(startPool.Expanded) == 0 {
		return nil, nil
	}

	// RNG draw 2: startPool.getRandomTemplate(random)
	startElem := startPool.Expanded[int(random.NextIntN(int32(len(startPool.Expanded))))]
	if startElem.ElementType == "minecraft:empty_pool_element" {
		return nil, nil
	}

	tmplCache := make(map[string]*cachedJigsawTemplate, 32)

	anchorPos := startPos
	if def.StartJigsawName != "" {
		wantName := normalizeResourceID(def.StartJigsawName)
		jigsaws, _ := appendShuffledPreJigsaws(nil, startElem, startPos, rotation, random, tmplCache)
		found := false
		for _, j := range jigsaws {
			if j.name == wantName {
				anchorPos = [3]int{startPos[0] + j.relPos[0], startPos[1] + j.relPos[1], startPos[2] + j.relPos[2]}
				found = true
				break
			}
		}
		if !found {
			return nil, nil
		}
	}

	offsetToAnchor := [3]int{anchorPos[0] - startPos[0], anchorPos[1] - startPos[1], anchorPos[2] - startPos[2]}
	piecePos := [3]int{startPos[0] - offsetToAnchor[0], startPos[1] - offsetToAnchor[1], startPos[2] - offsetToAnchor[2]}
	bb := getElementBoundingBoxCached(startElem, piecePos, rotation, tmplCache)

	centerX := (bb.maxX + bb.minX) / 2
	centerZ := (bb.maxZ + bb.minZ) / 2
	targetY := piecePos[1]
	if def.ProjectStartToHeightmap != "" {
		oceanFloor := strings.Contains(def.ProjectStartToHeightmap, "OCEAN_FLOOR")
		targetY = startPos[1] + surfaceFirstFreeAt(centerX, centerZ, oceanFloor)
	}
	oldGroundY := bb.minY + 1
	dy := targetY - oldGroundY
	bb.minY += dy
	bb.maxY += dy
	piecePos[1] += dy

	dimMinY := MinY
	dimHeight := WorldHeight
	if od != nil && od.Height > 0 {
		dimMinY = od.MinY
		dimHeight = od.Height
	}

	if def.DimensionPadding > 0 {
		if bb.minY < dimMinY+def.DimensionPadding || bb.maxY > dimMinY+dimHeight-1-def.DimensionPadding {
			return nil, nil
		}
	}

	stubY := targetY + offsetToAnchor[1]
	stubPos := [3]int{centerX, stubY, centerZ}

	// Structure.findValidGenerationPoint filters the stub through isValidBiome
	// before invoking the pieces builder callback.
	if od != nil && sets != nil && !isStructureBiomeAllowed(od, sets, def, stubPos[0], stubPos[1], stubPos[2]) {
		return nil, nil
	}

	defLiq := def.LiquidSettings
	if defLiq == "" {
		defLiq = "apply_waterlogging"
	}
	liquidSettings := defLiq
	if startElem.OverrideLiquidSettings != "" {
		liquidSettings = startElem.OverrideLiquidSettings
	}

	startPiece := &JigsawPiece{
		Element:          startElem,
		Pos:              piecePos,
		GroundLevelDelta: 1,
		Rotation:         rotation,
		Box:              bb,
		LiquidSettings:   liquidSettings,
	}
	pieces := make([]*JigsawPiece, 1, 32)
	pieces[0] = startPiece

	maxDepth := def.Size
	if maxDepth > 0 {
		maxDist := def.MaxDistanceFromCenter
		if maxDist <= 0 {
			maxDist = 80
		}
		minOuterY := stubY - maxDist
		if minOuterY < dimMinY+def.DimensionPadding {
			minOuterY = dimMinY + def.DimensionPadding
		}
		maxOuterY := stubY + maxDist
		if maxOuterY > dimMinY+dimHeight-1-def.DimensionPadding {
			maxOuterY = dimMinY + dimHeight - 1 - def.DimensionPadding
		}
		outerBox := msBox{
			minX: centerX - maxDist,
			minY: minOuterY,
			minZ: centerZ - maxDist,
			maxX: centerX + maxDist,
			maxY: maxOuterY,
			maxZ: centerZ + maxDist,
		}
		free := &jigsawFreeSpace{
			container:  outerBox,
			subtracted: make([]msBox32, 0, 32),
		}
		free.subtract(bb)

		placing := newSequencedPriorityQueue()
		var parentJigsawsBuf []*preRotatedJigsaw
		var childJigsawsBuf []*preRotatedJigsaw
		var prioScratchBuf []*preRotatedJigsaw
		var candidatesBuf []*worldgen.PoolElementDef
		var expandYCache map[string]int
		var poolMaxSizeLocal map[*worldgen.TemplatePoolDef]int
		if def.UseExpansionHack {
			expandYCache = make(map[string]int, 32)
			poolMaxSizeLocal = make(map[*worldgen.TemplatePoolDef]int, 32)
		}

		computeExpandY := func(candidate worldgen.PoolElementDef, childJigsaws []*preRotatedJigsaw, zeroBB msBox) int {
			if zeroBB.ySpan() > 16 {
				return 0
			}
			isSingle := candidate.ElementType == "minecraft:single_pool_element" || candidate.ElementType == "minecraft:legacy_single_pool_element"
			if isSingle {
				if cached, ok := expandYCache[candidate.Location]; ok {
					return cached
				}
			}
			expandY := 0
			for _, cj := range childJigsaws {
				cStep := jDirSteps[cj.front]
				nx := cj.relPos[0] + cStep[0]
				ny := cj.relPos[1] + cStep[1]
				nz := cj.relPos[2] + cStep[2]
				if nx < zeroBB.minX || nx > zeroBB.maxX ||
					ny < zeroBB.minY || ny > zeroBB.maxY ||
					nz < zeroBB.minZ || nz > zeroBB.maxZ {
					continue
				}
				poolName := cj.pool
				if len(poolAliases) > 0 {
					if target, ok := poolAliases[poolName]; ok {
						poolName = target
					}
				}
				cp := reg.GetPool(poolName)
				cfb := getPoolFallback(reg, cp)
				m1 := poolMaxSizeCached(cp, poolMaxSizeLocal)
				m2 := poolMaxSizeCached(cfb, poolMaxSizeLocal)
				if m2 > m1 {
					m1 = m2
				}
				if m1 > expandY {
					expandY = m1
				}
			}
			if isSingle {
				expandYCache[candidate.Location] = expandY
			}
			return expandY
		}

		tryPlacingChildren := func(piece *JigsawPiece, freeSpace *jigsawFreeSpace, depth int) {
			parentElem := piece.Element
			parentPos := piece.Pos
			parentRot := piece.Rotation
			parentRigid := parentElem.Projection == "rigid"
			var pieceFreeSpace *jigsawFreeSpace
			parentBB := piece.Box
			parentMinY := parentBB.minY

			parentJigsawsBuf, _ = appendShuffledPreJigsaws(parentJigsawsBuf, parentElem, parentPos, parentRot, random, tmplCache)
			parentJigsaws := parentJigsawsBuf
			for _, parentJigsaw := range parentJigsaws {
				step := jDirSteps[parentJigsaw.front]
				jigsawPos := [3]int{
					parentPos[0] + parentJigsaw.relPos[0],
					parentPos[1] + parentJigsaw.relPos[1],
					parentPos[2] + parentJigsaw.relPos[2],
				}
				targetPos := [3]int{jigsawPos[0] + step[0], jigsawPos[1] + step[1], jigsawPos[2] + step[2]}
				jigsawLocalY := jigsawPos[1] - parentMinY
				cachedSurfaceY := -1 << 30

				poolName := parentJigsaw.pool
				if len(poolAliases) > 0 {
					if target, ok := poolAliases[poolName]; ok {
						poolName = target
					}
				}
				pool := reg.GetPool(poolName)
				if pool == nil || (len(pool.Expanded) == 0 && pool.Name != "minecraft:empty") {
					continue
				}
				fallback := getPoolFallback(reg, pool)
				if fallback == nil || (len(fallback.Expanded) == 0 && fallback.Name != "minecraft:empty") {
					continue
				}

				insideParent := targetPos[0] >= parentBB.minX && targetPos[0] <= parentBB.maxX &&
					targetPos[1] >= parentBB.minY && targetPos[1] <= parentBB.maxY &&
					targetPos[2] >= parentBB.minZ && targetPos[2] <= parentBB.maxZ
				var collisionShape *jigsawFreeSpace
				if insideParent {
					if pieceFreeSpace == nil {
						pieceFreeSpace = &jigsawFreeSpace{container: parentBB}
					}
					collisionShape = pieceFreeSpace
				} else {
					collisionShape = freeSpace
				}

				candidates := candidatesBuf[:0]
				if depth != maxDepth && len(pool.Expanded) > 0 {
					startIdx := len(candidates)
					for i := range pool.Expanded {
						candidates = append(candidates, &pool.Expanded[i])
					}
					jigsawShuffleSlice(candidates[startIdx:], random)
				}
				if len(fallback.Expanded) > 0 {
					fbStart := len(candidates)
					for i := range fallback.Expanded {
						candidates = append(candidates, &fallback.Expanded[i])
					}
					jigsawShuffleSlice(candidates[fbStart:], random)
				}
				candidatesBuf = candidates

				placementPrio := parentJigsaw.placementPriority
				pFront := parentJigsaw.front
				wantFront := jDirOpposite[pFront]
				wantFrontBit := uint8(1) << wantFront
				needTop := !parentJigsaw.jointRollable
				wantTop := parentJigsaw.top
				wantTarget := parentJigsaw.target
				wantTargetBit := jigsawNameBit(wantTarget)

			candidateLoop:
				for _, candPtr := range candidates {
					candidate := *candPtr
					if candidate.ElementType == "minecraft:empty_pool_element" {
						break
					}
					isSingle := candidate.ElementType == "minecraft:single_pool_element" || candidate.ElementType == "minecraft:legacy_single_pool_element"
					var candTmpl *cachedJigsawTemplate
					var candPal *cachedJigsawPalette
					if isSingle {
						candTmpl = getTemplateLocal(candidate.Location, tmplCache)
						if candTmpl != nil {
							candPal = selectJigsawPalette(candTmpl, [3]int{0, 0, 0})
						}
						// Fast-skip all 4 rotations when no jigsaw in the template has
						// a matching target name, while preserving exact RNG draw count.
						if candPal == nil || len(candPal.jigsaws) == 0 || (candPal.jigsawNameMask&wantTargetBit) == 0 {
							_ = random.NextIntN(4)
							_ = random.NextIntN(3)
							_ = random.NextIntN(2)
							if candPal != nil {
								n := len(candPal.jigsaws)
								if n > 1 {
									for r := 0; r < 4; r++ {
										for i := n; i > 1; i-- {
											_ = random.NextIntN(int32(i))
										}
									}
								}
							}
							continue
						}
					}

					rotsArr := [4]int{0, 1, 2, 3}
					rots := rotsArr[:]
					jigsawShuffleSlice(rots, random)
					for _, candidateRot := range rots {
						var childJigsaws []*preRotatedJigsaw
						if isSingle {
							// Fast-skip rotation when no jigsaw faces wantFront, preserving exact RNG draws.
							if pFront != jDirOther && (candPal.rotFrontMask[candidateRot]&wantFrontBit) == 0 {
								for i := len(candPal.jigsaws); i > 1; i-- {
									_ = random.NextIntN(int32(i))
								}
								continue
							}
							childJigsawsBuf = appendShuffledPreJigsawsFromPal(childJigsawsBuf, candPal, candidateRot, random, &prioScratchBuf)
							childJigsaws = childJigsawsBuf
						} else {
							childJigsawsBuf, candTmpl = appendShuffledPreJigsaws(childJigsawsBuf, candidate, [3]int{0, 0, 0}, candidateRot, random, tmplCache)
							childJigsaws = childJigsawsBuf
						}

						var zeroBB msBox
						zeroBBReady := false
						expandY := -1

						for _, childJigsaw := range childJigsaws {
							if pFront != jDirOther && childJigsaw.front != jDirOther {
								if childJigsaw.front != wantFront {
									continue
								}
								if needTop && wantTop != childJigsaw.top {
									continue
								}
								if wantTarget != childJigsaw.name {
									continue
								}
							} else if !jigsawCanAttachPre(parentJigsaw, childJigsaw) {
								continue
							}
							if !zeroBBReady {
								if candTmpl != nil {
									zeroBB = templateBoundingBox(candTmpl.size, [3]int{0, 0, 0}, candidateRot)
								} else {
									zeroBB = getElementBoundingBoxCached(candidate, [3]int{0, 0, 0}, candidateRot, tmplCache)
								}
								zeroBBReady = true
							}
							if def.UseExpansionHack && expandY < 0 {
								expandY = computeExpandY(candidate, childJigsaws, zeroBB)
							}

							childOffset := childJigsaw.relPos
							rawPos := [3]int{
								targetPos[0] - childOffset[0],
								targetPos[1] - childOffset[1],
								targetPos[2] - childOffset[2],
							}
							rawBB := msBox{
								minX: zeroBB.minX + rawPos[0],
								minY: zeroBB.minY + rawPos[1],
								minZ: zeroBB.minZ + rawPos[2],
								maxX: zeroBB.maxX + rawPos[0],
								maxY: zeroBB.maxY + rawPos[1],
								maxZ: zeroBB.maxZ + rawPos[2],
							}
							rawMinY := rawBB.minY
							childRigid := candidate.Projection == "rigid"
							childJigsawY := childOffset[1]
							deltaY := jigsawLocalY - childJigsawY + step[1]

							var placedMinY int
							if parentRigid && childRigid {
								placedMinY = parentMinY + deltaY
							} else {
								if cachedSurfaceY == -1<<30 {
									cachedSurfaceY = surfaceFirstFreeAt(jigsawPos[0], jigsawPos[2], false)
								}
								placedMinY = cachedSurfaceY - childJigsawY
							}
							moveY := placedMinY - rawMinY
							movedBB := rawBB
							movedBB.minY += moveY
							movedBB.maxY += moveY
							movedPos := [3]int{rawPos[0], rawPos[1] + moveY, rawPos[2]}

							if expandY > 0 {
								span := expandY + 1
								if cur := movedBB.maxY - movedBB.minY; cur > span {
									span = cur
								}
								movedBB.maxY = movedBB.minY + span
							}

							if collisionShape.collides(movedBB) {
								continue
							}
							collisionShape.subtract(movedBB)

							parentGroundDelta := piece.GroundLevelDelta
							childGroundDelta := 1
							if childRigid {
								childGroundDelta = parentGroundDelta - deltaY
							}

							childLiq := defLiq
							if candidate.OverrideLiquidSettings != "" {
								childLiq = candidate.OverrideLiquidSettings
							}

							childPiece := &JigsawPiece{
								Element:          candidate,
								Pos:              movedPos,
								GroundLevelDelta: childGroundDelta,
								Rotation:         candidateRot,
								Box:              movedBB,
								LiquidSettings:   childLiq,
							}

							var junctionY int
							if parentRigid {
								junctionY = parentMinY + jigsawLocalY
							} else if childRigid {
								junctionY = placedMinY + childJigsawY
							} else {
								if cachedSurfaceY == -1<<30 {
									cachedSurfaceY = surfaceFirstFreeAt(jigsawPos[0], jigsawPos[2], false)
								}
								junctionY = cachedSurfaceY + deltaY/2
							}

							piece.Junctions = append(piece.Junctions, JigsawJunction{
								SourceX:       targetPos[0],
								SourceGroundY: junctionY - jigsawLocalY + parentGroundDelta,
								SourceZ:       targetPos[2],
								DeltaY:        deltaY,
								DestProj:      candidate.Projection,
							})
							childPiece.Junctions = append(childPiece.Junctions, JigsawJunction{
								SourceX:       jigsawPos[0],
								SourceGroundY: junctionY - childJigsawY + childGroundDelta,
								SourceZ:       jigsawPos[2],
								DeltaY:        -deltaY,
								DestProj:      parentElem.Projection,
							})

							pieces = append(pieces, childPiece)
							if depth+1 <= maxDepth {
								placing.add(jigsawPieceState{
									piece: childPiece,
									free:  collisionShape,
									depth: depth + 1,
								}, placementPrio)
							}
							break candidateLoop
						}
					}
				}
			}
		}

		tryPlacingChildren(startPiece, free, 0)
		for placing.hasNext() {
			st := placing.next()
			tryPlacingChildren(st.piece, st.free, st.depth)
		}
	}

	totalBox := pieces[0].Box
	for _, p := range pieces[1:] {
		totalBox = msEncapsulate(totalBox, p.Box)
	}

	return &JigsawStart{
		StructureName:     def.Name,
		Step:              def.Step,
		TerrainAdaptation: def.TerrainAdaptation,
		ChunkX:            chunkX,
		ChunkZ:            chunkZ,
		StubPos:           stubPos,
		Box:               totalBox,
		Pieces:            pieces,
	}, nil
}
