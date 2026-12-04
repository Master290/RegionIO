package world

import (
	"regionio/internal/worldgen"
)

func (r *decorationRegion) placeNetherHugeFungusFast(set *worldgen.FeatureSet, cache *netherFeatureCache, nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	cfg := cf.hugeFungusCfg
	below := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if cf.fungusBaseHasOne {
		if below != cf.fungusBaseSingle {
			return false
		}
	} else if !blockNameEquals(below, cfg.ValidBaseBlock.Name) {
		return false
	}
	height := 4 + int(random.NextIntN(10))
	if random.NextIntN(12) == 0 {
		height *= 2
	}
	if !cfg.Planted && pos.Y+height+1 >= r.genHeight() {
		return false
	}
	huge := !cfg.Planted && random.NextFloat() < 0.06
	r.setBlock(pos.X, pos.Y, pos.Z, StateAir)

	if !cf.fungusOK {
		return false
	}
	stemState := cf.fungusStemState
	hatState := cf.fungusHatState
	decorState := cf.fungusDecorState
	isCrimson := cf.fungusIsCrimson
	hatHasOne := cf.fungusHatHasOne
	hatName := cfg.HatState.Name
	hasPlantPred := len(cfg.ReplaceableBlocks) > 0

	isReplaceable := func(x, y, z int, allowPlant bool) bool {
		st := r.getBlock(x, y, z)
		if isAirState(st) {
			return true
		}
		if cache != nil && int(st) < totalBlockStates && cache.tagBits[st]&netherTagReplaceable != 0 {
			return true
		}
		if cache == nil {
			if info, ok := stateByID(st); ok && flattenBlockTagContains(set, "minecraft:replaceable", info.Name) {
				return true
			}
		}
		if allowPlant && hasPlantPred {
			ok, err := r.testBlockPredicate(set, cfg.ReplaceableBlocks, worldgen.FeaturePosition{X: x, Y: y, Z: z})
			return err == nil && ok
		}
		return false
	}

	// placeStem
	rad := 0
	if huge {
		rad = 1
	}
	for dx := -rad; dx <= rad; dx++ {
		for dz := -rad; dz <= rad; dz++ {
			corner := huge && abs(dx) == rad && abs(dz) == rad
			for dy := 0; dy < height; dy++ {
				px, py, pz := pos.X+dx, pos.Y+dy, pos.Z+dz
				if isReplaceable(px, py, pz, true) {
					if corner {
						if random.NextFloat() < 0.1 {
							r.setBlock(px, py, pz, stemState)
						}
					} else {
						r.setBlock(px, py, pz, stemState)
					}
				}
			}
		}
	}

	// placeHat
	hatHeight := min(int(random.NextIntN(int32(1+height/3)))+5, height)
	startY := height - hatHeight
	for dy := startY; dy <= height; dy++ {
		radius := 1
		if dy < height-int(random.NextIntN(3)) {
			radius = 2
		}
		if hatHeight > 8 && dy < startY+4 {
			radius = 3
		}
		if huge {
			radius++
		}
		lower := dy < startY+3
		for dx := -radius; dx <= radius; dx++ {
			edgeX := dx == -radius || dx == radius
			for dz := -radius; dz <= radius; dz++ {
				edgeZ := dz == -radius || dz == radius
				inner := !edgeX && !edgeZ && dy != height
				corner := edgeX && edgeZ
				px, py, pz := pos.X+dx, pos.Y+dy, pos.Z+dz
				if !isReplaceable(px, py, pz, false) {
					continue
				}
				if lower {
					if !inner {
						r.placeNetherFungusHatDropBlockFast(nb, random, px, py, pz, hatState, hatHasOne, hatName, isCrimson)
					}
				} else if inner {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.1
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.1, 0.2, vineChance)
				} else if corner {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.083
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.01, 0.7, vineChance)
				} else {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.07
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.0005, 0.98, vineChance)
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) placeNetherHugeFungus(set *worldgen.FeatureSet, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.HugeFungusFeatureConfig) bool {
	stateByIDOnce.Do(buildStateTable)
	cf := netherCompiledFeature{
		hugeFungusCfg: cfg,
	}
	if ids := idsByName[cfg.ValidBaseBlock.Name]; len(ids) == 1 {
		cf.fungusBaseSingle = ids[0]
		cf.fungusBaseHasOne = true
	}
	stem, ok1 := nameToStateID(cfg.StemState.Name, cfg.StemState.Properties)
	hat, ok2 := nameToStateID(cfg.HatState.Name, cfg.HatState.Properties)
	decor, ok3 := nameToStateID(cfg.DecorState.Name, cfg.DecorState.Properties)
	if !ok3 {
		decor = StateShroomlight
	}
	if ok1 && ok2 {
		cf.fungusStemState = stem
		cf.fungusHatState = hat
		cf.fungusDecorState = decor
		cf.fungusIsCrimson = cfg.HatState.Name == "minecraft:nether_wart_block"
		if ids := idsByName[cfg.HatState.Name]; len(ids) == 1 {
			cf.fungusHatHasOne = true
		}
		cf.fungusOK = true
	}
	return r.placeNetherHugeFungusFast(set, getNetherFeatureCache(set), loadNetherBlocks(), random, pos, &cf)
}

func (r *decorationRegion) placeNetherFungusHatBlockFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int, hatState, decorState uint16, decorChance, hatChance, vineChance float32) {
	if random.NextFloat() < decorChance {
		r.setBlock(x, y, z, decorState)
	} else if random.NextFloat() < hatChance {
		r.setBlock(x, y, z, hatState)
		if random.NextFloat() < vineChance {
			r.tryPlaceNetherFungusWeepingVinesFast(nb, random, x, y, z)
		}
	}
}

func (r *decorationRegion) placeNetherFungusHatDropBlockFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int, hatState uint16, hatHasOne bool, hatName string, isCrimson bool) {
	below := r.getBlock(x, y-1, z)
	isHat := false
	if hatHasOne {
		isHat = below == hatState
	} else {
		isHat = blockNameEquals(below, hatName)
	}
	if isHat {
		r.setBlock(x, y, z, hatState)
	} else if float64(random.NextFloat()) < 0.15 {
		r.setBlock(x, y, z, hatState)
		if isCrimson && random.NextIntN(11) == 0 {
			r.tryPlaceNetherFungusWeepingVinesFast(nb, random, x, y, z)
		}
	}
}

func (r *decorationRegion) tryPlaceNetherFungusWeepingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int) {
	if !isAirState(r.getBlock(x, y-1, z)) {
		return
	}
	length := springMthNextInt(random, 1, 5)
	if random.NextIntN(7) == 0 {
		length *= 2
	}
	r.placeNetherWeepingVinesColumnFast(nb, random, x, y-1, z, length, 23, 25)
}

func (r *decorationRegion) placeNetherWeepingVinesColumnFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z, length, minAge, maxAge int) {
	cy := y
	for i := 0; i <= length; i++ {
		if isAirState(r.getBlock(x, cy, z)) {
			if i == length || !isAirState(r.getBlock(x, cy-1, z)) {
				age := min(max(springMthNextInt(random, minAge, maxAge), 0), 25)
				r.setBlock(x, cy, z, nb.weepingVines[age])
				break
			}
			r.setBlock(x, cy, z, nb.weepingVinesPlant)
		}
		cy--
	}
}

func (r *decorationRegion) placeNetherForestVegetationFast(set *worldgen.FeatureSet, cache *netherFeatureCache, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.NetherForestVegetationConfig) bool {
	belowID := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if cache != nil {
		if int(belowID) >= totalBlockStates || cache.tagBits[belowID]&netherTagNylium == 0 {
			return false
		}
	} else {
		below, ok := stateByID(belowID)
		if !ok || !flattenBlockTagContains(set, "minecraft:nylium", below.Name) {
			return false
		}
	}
	minY := r.minY()
	maxY := minY + r.worldHeight() - 1
	if pos.Y < minY+1 || pos.Y+1 > maxY {
		return false
	}
	placed := 0
	sw := int32(cfg.SpreadWidth)
	sh := int32(cfg.SpreadHeight)
	total := cfg.SpreadWidth * cfg.SpreadWidth
	for i := 0; i < total; i++ {
		px := pos.X + int(random.NextIntN(sw)) - int(random.NextIntN(sw))
		py := pos.Y + int(random.NextIntN(sh)) - int(random.NextIntN(sh))
		pz := pos.Z + int(random.NextIntN(sw)) - int(random.NextIntN(sw))
		targetPos := worldgen.FeaturePosition{X: px, Y: py, Z: pz}
		chosen, ok := cfg.StateProvider.SampleStateAt(random, targetPos)
		if !ok || !isAirState(r.getBlock(px, py, pz)) || py <= minY {
			continue
		}
		if cache != nil {
			below := r.getBlock(px, py-1, pz)
			var needBit uint8
			switch chosen.Name {
			case "minecraft:crimson_roots":
				needBit = netherTagSupportsCrimsonRoots
			case "minecraft:warped_roots":
				needBit = netherTagSupportsWarpedRoots
			case "minecraft:nether_sprouts":
				needBit = netherTagSupportsNetherSprouts
			case "minecraft:crimson_fungus":
				needBit = netherTagSupportsCrimsonFungus
			case "minecraft:warped_fungus":
				needBit = netherTagSupportsWarpedFungus
			}
			if needBit != 0 {
				if int(below) >= totalBlockStates || cache.tagBits[below]&needBit == 0 {
					continue
				}
			} else if !r.simpleBlockCanSurvive(targetPos, chosen.Name, set) {
				continue
			}
		} else if !r.simpleBlockCanSurvive(targetPos, chosen.Name, set) {
			continue
		}
		if len(chosen.Properties) == 0 {
			if stID, ok := defaultByName[chosen.Name]; ok {
				r.setBlock(px, py, pz, stID)
				placed++
				continue
			}
		}
		if stID, ok := nameToStateID(chosen.Name, chosen.Properties); ok {
			r.setBlock(px, py, pz, stID)
			placed++
		}
	}
	return placed > 0
}

func (r *decorationRegion) placeNetherForestVegetation(set *worldgen.FeatureSet, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.NetherForestVegetationConfig) bool {
	return r.placeNetherForestVegetationFast(set, getNetherFeatureCache(set), random, pos, cfg)
}

func (r *decorationRegion) placeNetherWeepingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) {
		return false
	}
	above := r.getBlock(pos.X, pos.Y+1, pos.Z)
	if above != StateNetherrack && above != StateNetherWartBlock {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, StateNetherWartBlock)
	exclusive := r.exclusive && r.boundsReady
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	for i := 0; i < 200; i++ {
		px := pos.X + int(random.NextIntN(6)) - int(random.NextIntN(6))
		py := pos.Y + int(random.NextIntN(2)) - int(random.NextIntN(5))
		pz := pos.Z + int(random.NextIntN(6)) - int(random.NextIntN(6))
		if exclusive && py > minY && py+1 < maxYExcl {
			lx, lz := px&15, pz&15
			if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
				c := r.chunkAt(int32(px>>4), int32(pz>>4))
				if c == nil || !isAirState(c.getBlock(lx, py, lz)) {
					continue
				}
				neighbors := 0
				if nb0 := c.getBlock(lx, py-1, lz); nb0 == StateNetherrack || nb0 == StateNetherWartBlock {
					neighbors++
				}
				if nb1 := c.getBlock(lx, py+1, lz); nb1 == StateNetherrack || nb1 == StateNetherWartBlock {
					neighbors++
				}
				if neighbors <= 1 {
					if nb2 := c.getBlock(lx, py, lz-1); nb2 == StateNetherrack || nb2 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb3 := c.getBlock(lx, py, lz+1); nb3 == StateNetherrack || nb3 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb4 := c.getBlock(lx-1, py, lz); nb4 == StateNetherrack || nb4 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb5 := c.getBlock(lx+1, py, lz); nb5 == StateNetherrack || nb5 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors == 1 {
					r.setBlock(px, py, pz, StateNetherWartBlock)
				}
				continue
			}
		}
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		if nb0 := r.getBlock(px, py-1, pz); nb0 == StateNetherrack || nb0 == StateNetherWartBlock {
			neighbors++
		}
		if nb1 := r.getBlock(px, py+1, pz); nb1 == StateNetherrack || nb1 == StateNetherWartBlock {
			neighbors++
		}
		if neighbors <= 1 {
			if nb2 := r.getBlock(px, py, pz-1); nb2 == StateNetherrack || nb2 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb3 := r.getBlock(px, py, pz+1); nb3 == StateNetherrack || nb3 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb4 := r.getBlock(px-1, py, pz); nb4 == StateNetherrack || nb4 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb5 := r.getBlock(px+1, py, pz); nb5 == StateNetherrack || nb5 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors == 1 {
			r.setBlock(px, py, pz, StateNetherWartBlock)
		}
	}
	for i := 0; i < 100; i++ {
		px := pos.X + int(random.NextIntN(8)) - int(random.NextIntN(8))
		py := pos.Y + int(random.NextIntN(2)) - int(random.NextIntN(7))
		pz := pos.Z + int(random.NextIntN(8)) - int(random.NextIntN(8))
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		ab := r.getBlock(px, py+1, pz)
		if ab != StateNetherrack && ab != StateNetherWartBlock {
			continue
		}
		length := springMthNextInt(random, 1, 8)
		if random.NextIntN(6) == 0 {
			length *= 2
		}
		if random.NextIntN(5) == 0 {
			length = 1
		}
		r.placeNetherWeepingVinesColumnFast(nb, random, px, py, pz, length, 17, 25)
	}
	return true
}

func (r *decorationRegion) placeNetherWeepingVines(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	return r.placeNetherWeepingVinesFast(loadNetherBlocks(), random, pos)
}

func (r *decorationRegion) twistingVinesInvalid(x, y, z int) bool {
	if !isAirState(r.getBlock(x, y, z)) {
		return true
	}
	below := r.getBlock(x, y-1, z)
	return below != StateNetherrack &&
		below != StateWarpedNylium &&
		below != StateWarpedWartBlock
}

func (r *decorationRegion) placeNetherTwistingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.TwistingVinesFeatureConfig) bool {
	if r.twistingVinesInvalid(pos.X, pos.Y, pos.Z) {
		return false
	}
	if !r.boundsReady {
		r.initBounds()
	}
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	exclusive := r.exclusive
	total := cfg.SpreadWidth * cfg.SpreadWidth

	for i := 0; i < total; i++ {
		px := pos.X + springMthNextInt(random, -cfg.SpreadWidth, cfg.SpreadWidth)
		py := pos.Y + springMthNextInt(random, -cfg.SpreadHeight, cfg.SpreadHeight)
		pz := pos.Z + springMthNextInt(random, -cfg.SpreadWidth, cfg.SpreadWidth)

		c := r.chunkAt(int32(px>>4), int32(pz>>4))
		lx, lz := px&15, pz&15
		// findFirstAirAboveGround(px, py, pz)
		airY := 0
		foundAir := false
		y := py
		for {
			y--
			if y < minY || y >= maxYExcl {
				break
			}
			var st uint16
			if c != nil {
				if exclusive {
					st = c.getBlock(lx, y, lz)
				} else {
					st = c.GetBlock(lx, y, lz)
				}
			}
			if !isAirState(st) {
				airY = y + 1
				foundAir = true
				break
			}
		}
		if !foundAir {
			continue
		}
		// Inline twistingVinesInvalid(px, airY, pz)
		var atAir, belowAir uint16
		if c != nil {
			if airY >= minY && airY < maxYExcl {
				if exclusive {
					atAir = c.getBlock(lx, airY, lz)
				} else {
					atAir = c.GetBlock(lx, airY, lz)
				}
			}
			if airY-1 >= minY && airY-1 < maxYExcl {
				if exclusive {
					belowAir = c.getBlock(lx, airY-1, lz)
				} else {
					belowAir = c.GetBlock(lx, airY-1, lz)
				}
			}
		}
		if !isAirState(atAir) || (belowAir != StateNetherrack && belowAir != StateWarpedNylium && belowAir != StateWarpedWartBlock) {
			continue
		}
		length := springMthNextInt(random, 1, cfg.MaxHeight)
		if random.NextIntN(6) == 0 {
			length *= 2
		}
		if random.NextIntN(5) == 0 {
			length = 1
		}
		cy := airY
		for step := 1; step <= length; step++ {
			if isAirState(r.getBlock(px, cy, pz)) {
				if step == length || !isAirState(r.getBlock(px, cy+1, pz)) {
					age := min(max(springMthNextInt(random, 17, 25), 0), 25)
					r.setBlock(px, cy, pz, nb.twistingVines[age])
					break
				}
				r.setBlock(px, cy, pz, nb.twistingVinesPlant)
			}
			cy++
		}
	}
	return true
}

func (r *decorationRegion) placeNetherTwistingVines(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.TwistingVinesFeatureConfig) bool {
	return r.placeNetherTwistingVinesFast(loadNetherBlocks(), random, pos, cfg)
}
