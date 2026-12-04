package world

import (
	"regionio/internal/worldgen"
)

func (r *decorationRegion) placeKelp(random worldgen.RandomSource, position worldgen.FeaturePosition, set *worldgen.FeatureSet) bool {
	position.Y = r.heightAt("OCEAN_FLOOR", position.X, position.Z)
	if r.getBlock(position.X, position.Y, position.Z) != StateWater {
		return false
	}
	tags := getTreeFeatureCache(set)
	if !treeStateKelpPlantOK {
		return false
	}
	plant := treeStateKelpPlant
	height := 1 + int(random.NextIntN(10))
	placed := false
	for i := 0; i <= height; i++ {
		y := position.Y + i
		if r.getBlock(position.X, y, position.Z) == StateWater && r.getBlock(position.X, y+1, position.Z) == StateWater &&
			r.canKelpSurviveFast(position.X, y, position.Z, tags) {
			if i == height {
				age := 20 + int(random.NextIntN(4))
				head := treeStateKelpHead[age]
				if head == 0 || !r.setBlock(position.X, y, position.Z, head) {
					break
				}
			} else if !r.setBlock(position.X, y, position.Z, plant) {
				break
			}
			placed = true
			continue
		}
		if i > 0 {
			belowY := y - 1
			belowBelow := r.getBlock(position.X, belowY-1, position.Z)
			isBelowBelowKelp := int(belowBelow) < totalBlockStates && treeStaticFlags[belowBelow]&treeFlagKelp != 0
			if r.canKelpSurviveFast(position.X, belowY, position.Z, tags) && !isBelowBelowKelp {
				age := 20 + int(random.NextIntN(4))
				head := treeStateKelpHead[age]
				if head != 0 {
					placed = r.setBlock(position.X, belowY, position.Z, head) || placed
				}
			}
		}
		break
	}
	return placed
}

func (r *decorationRegion) canKelpSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	return r.canKelpSurviveFast(x, y, z, getTreeFeatureCache(set))
}

func (r *decorationRegion) canKelpSurviveFast(x, y, z int, tags *treeFeatureCache) bool {
	below := r.getBlock(x, y-1, z)
	if int(below) >= totalBlockStates || stateByIDTable[below].Name == "" || tags.tagFlags[below]&tfCannotSupportKelp != 0 {
		return false
	}
	return treeStaticFlags[below]&(treeFlagKelp|treeFlagKelpPlant) != 0 || fullSolidState(below)
}

func (r *decorationRegion) placeSeagrass(random worldgen.RandomSource, position worldgen.FeaturePosition, probability float32, set *worldgen.FeatureSet) bool {
	position.X += int(random.NextIntN(8)) - int(random.NextIntN(8))
	position.Z += int(random.NextIntN(8)) - int(random.NextIntN(8))
	position.Y = r.heightAt("OCEAN_FLOOR", position.X, position.Z)
	if r.getBlock(position.X, position.Y, position.Z) != StateWater {
		return false
	}
	tags := getTreeFeatureCache(set)
	tall := random.NextDouble() < float64(probability)
	if tall {
		if !treeStateTallSeagrassOK || r.getBlock(position.X, position.Y+1, position.Z) != StateWater || !r.canSeagrassSurviveFast(position.X, position.Y, position.Z, tags) {
			return false
		}
		return r.setBlock(position.X, position.Y, position.Z, treeStateTallSeagrassLo) && r.setBlock(position.X, position.Y+1, position.Z, treeStateTallSeagrassHi)
	}
	if !treeStateSeagrassOK || !r.canSeagrassSurviveFast(position.X, position.Y, position.Z, tags) {
		return false
	}
	return r.setBlock(position.X, position.Y, position.Z, treeStateSeagrass)
}

func (r *decorationRegion) canSeagrassSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	return r.canSeagrassSurviveFast(x, y, z, getTreeFeatureCache(set))
}

func (r *decorationRegion) canSeagrassSurviveFast(x, y, z int, tags *treeFeatureCache) bool {
	below := r.getBlock(x, y-1, z)
	return int(below) < totalBlockStates && stateByIDTable[below].Name != "" && fullSolidState(below) && tags.tagFlags[below]&tfCannotSupportSeagrass == 0
}

var paleMossHorizDirs = [4]struct {
	name   string
	dx, dz int
}{
	{"north", 0, -1},
	{"east", 1, 0},
	{"south", 0, 1},
	{"west", -1, 0},
}

func (r *decorationRegion) paleMossCarpetUpdatedStateFast(x, y, z int, bottom bool, curSides [4]uint8, createSides bool) (uint16, [4]uint8, bool) {
	initTreeStaticTables()
	if !treePaleMossTableReady {
		return 0, [4]uint8{}, false
	}
	create := createSides || bottom
	var aboveFetched, belowFetched bool
	var aboveProps, belowProps uint16
	var sides [4]uint8
	for i, dir := range paleMossHorizDirs {
		side := uint8(0) // none
		if canMultifaceAttachTo(r.getBlock(x+dir.dx, y, z+dir.dz)) {
			if create {
				side = 1 // low
			} else {
				side = curSides[i]
			}
		}
		if side == 1 {
			if !aboveFetched {
				aid := r.getBlock(x, y+1, z)
				if int(aid) < totalBlockStates {
					aboveProps = treePaleMossProps[aid]
				}
				aboveFetched = true
			}
			// above is pale_moss_carpet && bottom=="false" && dir!="none"
			if aboveProps&1 != 0 && aboveProps&2 == 0 && (aboveProps>>(2+uint(i)*2))&3 != 0 {
				side = 2 // tall
			}
			if !bottom {
				if !belowFetched {
					bid := r.getBlock(x, y-1, z)
					if int(bid) < totalBlockStates {
						belowProps = treePaleMossProps[bid]
					}
					belowFetched = true
				}
				if belowProps&1 != 0 && (belowProps>>(2+uint(i)*2))&3 == 0 {
					side = 0 // none
				}
			}
		}
		sides[i] = side
	}
	bIdx := 0
	if bottom {
		bIdx = 1
	}
	return treePaleMossTable[bIdx][sides[0]][sides[1]][sides[2]][sides[3]], sides, true
}

// paleMossCarpetUpdatedState ports MossyCarpetBlock.getUpdatedState: computes
// wall-side connections (none/low/tall) against adjacent blocks matching
// canMultifaceAttachTo and upper/lower pale_moss_carpet neighbors in exact
// Direction.Plane.HORIZONTAL (north, east, south, west) order.
func (r *decorationRegion) paleMossCarpetUpdatedState(x, y, z int, bottom bool, curSides [4]string, createSides bool) (uint16, [4]string, bool) {
	in := [4]uint8{
		paleMossSideCode(curSides[0]),
		paleMossSideCode(curSides[1]),
		paleMossSideCode(curSides[2]),
		paleMossSideCode(curSides[3]),
	}
	id, out, ok := r.paleMossCarpetUpdatedStateFast(x, y, z, bottom, in, createSides)
	names := [3]string{"none", "low", "tall"}
	return id, [4]string{names[out[0]], names[out[1]], names[out[2]], names[out[3]]}, ok
}

// createPaleMossTopperWithSideChance ports MossyCarpetBlock.createTopperWithSideChance:
// consumes nextBoolean from regionRandom (WorldGenRegion.getRandom) for each
// wall-supported horizontal direction above pos, without drawing if pos.above()
// is non-replaceable or already holds a bottom=true pale_moss_carpet.
func (r *decorationRegion) createPaleMossTopperWithSideChance(pos worldgen.FeaturePosition, set *worldgen.FeatureSet) uint16 {
	tags := getTreeFeatureCache(set)
	existingAbove := r.getBlock(pos.X, pos.Y+1, pos.Z)
	var aboveProps uint16
	if int(existingAbove) < totalBlockStates {
		aboveProps = treePaleMossProps[existingAbove]
	}
	isCarpet := aboveProps&1 != 0
	isCarpetBottom := aboveProps&3 == 3
	canReplace := isAirState(existingAbove) || (int(existingAbove) < totalBlockStates && tags.tagFlags[existingAbove]&tfReplaceable != 0)
	if isCarpetBottom || (!isCarpet && !canReplace) {
		return StateAir
	}
	_, topperSides, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y+1, pos.Z, false, [4]uint8{}, true)
	if !ok {
		return StateAir
	}
	rng := r.regionRandom()
	for i := 0; i < 4; i++ {
		if topperSides[i] != 0 && !rng.NextBoolean() {
			topperSides[i] = 0
		}
	}
	if topperSides[0] == 0 && topperSides[1] == 0 && topperSides[2] == 0 && topperSides[3] == 0 {
		return StateAir
	}
	topperID := treePaleMossTable[0][topperSides[0]][topperSides[1]][topperSides[2]][topperSides[3]]
	if topperID == existingAbove {
		return StateAir
	}
	return topperID
}

// placePaleMossCarpet ports MossyCarpetBlock.placeAt invoked by SimpleBlockFeature.
func (r *decorationRegion) placePaleMossCarpet(pos worldgen.FeaturePosition, set *worldgen.FeatureSet) bool {
	baseID, baseSides, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y, pos.Z, true, [4]uint8{}, true)
	if !ok {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, baseID)
	topperID := r.createPaleMossTopperWithSideChance(pos, set)
	if topperID != StateAir {
		r.setBlock(pos.X, pos.Y+1, pos.Z, topperID)
		if reUpdatedID, _, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y, pos.Z, true, baseSides, true); ok {
			r.setBlock(pos.X, pos.Y, pos.Z, reUpdatedID)
		}
	}
	return true
}

// paleMossCarpetUpdateShape ports MossyCarpetBlock.updateShape (zero RNG draws).
func (r *decorationRegion) paleMossCarpetUpdateShape(x, y, z int, curID uint16, st stateName) uint16 {
	initTreeStaticTables()
	var props uint16
	if int(curID) < totalBlockStates {
		props = treePaleMossProps[curID]
	}
	bottom := props&2 != 0
	var canSurvive bool
	if y <= MinY {
		canSurvive = false
	} else if bottom {
		canSurvive = !isAirState(r.getBlock(x, y-1, z))
	} else {
		belowID := r.getBlock(x, y-1, z)
		canSurvive = int(belowID) < totalBlockStates && treePaleMossProps[belowID]&3 == 3
	}
	if !canSurvive {
		return StateAir
	}
	curSides := [4]uint8{
		uint8((props >> 2) & 3),
		uint8((props >> 4) & 3),
		uint8((props >> 6) & 3),
		uint8((props >> 8) & 3),
	}
	updatedID, newSides, ok := r.paleMossCarpetUpdatedStateFast(x, y, z, bottom, curSides, false)
	if !ok {
		return curID
	}
	if !bottom && newSides[0] == 0 && newSides[1] == 0 && newSides[2] == 0 && newSides[3] == 0 {
		return StateAir
	}
	return updatedID
}

// placeBamboo ports BambooFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeBamboo(random worldgen.RandomSource, origin worldgen.FeaturePosition, probability float32, set *worldgen.FeatureSet) bool {
	if !isAirState(r.getBlock(origin.X, origin.Y, origin.Z)) {
		return false
	}
	tags := getTreeFeatureCache(set)
	if origin.Y <= MinY {
		return false
	}
	below := r.getBlock(origin.X, origin.Y-1, origin.Z)
	if int(below) >= totalBlockStates || tags.tagFlags[below]&tfSupportsBamboo == 0 {
		return false
	}
	height := int(random.NextIntN(12)) + 5
	if random.NextFloat() < probability {
		rad := int(random.NextIntN(4)) + 1
		podzol, podzolOK := treeStatePodzol, treeStatePodzolOK
		for xx := origin.X - rad; xx <= origin.X+rad; xx++ {
			dx := xx - origin.X
			dx2 := dx * dx
			for zz := origin.Z - rad; zz <= origin.Z+rad; zz++ {
				dz := zz - origin.Z
				if dx2+dz*dz <= rad*rad {
					py := r.heightAt("WORLD_SURFACE", xx, zz) - 1
					cur := r.getBlock(xx, py, zz)
					if podzolOK && int(cur) < totalBlockStates && tags.tagFlags[cur]&tfBeneathBambooPodzol != 0 {
						r.setBlock(xx, py, zz, podzol)
					}
				}
			}
		}
	}
	by := origin.Y
	for i := 0; i < height && isAirState(r.getBlock(origin.X, by, origin.Z)); i++ {
		r.setBlock(origin.X, by, origin.Z, treeStateBambooStalk)
		by++
	}
	if by-origin.Y >= 3 {
		r.setBlock(origin.X, by, origin.Z, treeStateBambooTopLarge)
		by--
		r.setBlock(origin.X, by, origin.Z, treeStateBambooMidLarge)
		by--
		r.setBlock(origin.X, by, origin.Z, treeStateBambooSmall)
	}
	return true
}

func (r *decorationRegion) canBambooSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	if y <= MinY {
		return false
	}
	tags := getTreeFeatureCache(set)
	below := r.getBlock(x, y-1, z)
	return int(below) < totalBlockStates && tags.tagFlags[below]&tfSupportsBamboo != 0
}

// placeRootSystem ports RootSystemFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeRootSystem(random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.RootSystemFeatureConfig, set *worldgen.FeatureSet) bool {
	if !isAirState(r.getBlock(origin.X, origin.Y, origin.Z)) {
		return false
	}
	workingPos := origin
	treePlaced := false
	for y := 0; y < config.RootColumnMaxHeight; y++ {
		workingPos.Y++
		allowed, err := r.testBlockPredicate(set, config.AllowedTreePosition, workingPos)
		if err != nil || !allowed {
			continue
		}
		if !r.spaceForRootSystemTree(config, workingPos) {
			continue
		}
		belowState := r.getBlock(workingPos.X, workingPos.Y-1, workingPos.Z)
		if isLavaState(belowState) || !isSolidState(belowState) {
			break
		}
		if r.placeFeatureRef(random, workingPos, config.Feature, set) {
			targetHeight := origin.Y + y
			replaceable := getBlockTagStateTable(set, config.RootReplaceable)
			for py := origin.Y; py < targetHeight; py++ {
				for i := 0; i < config.RootPlacementAttempts; i++ {
					wx := origin.X + int(random.NextIntN(int32(config.RootRadius))) - int(random.NextIntN(int32(config.RootRadius)))
					wz := origin.Z + int(random.NextIntN(int32(config.RootRadius))) - int(random.NextIntN(int32(config.RootRadius)))
					cur := r.getBlock(wx, py, wz)
					if replaceable != nil && int(cur) < totalBlockStates && replaceable[cur] {
						if chosen, ok := config.RootStateProvider.SampleStateAt(random, worldgen.FeaturePosition{X: wx, Y: py, Z: wz}); ok {
							if st, stOK := nameToStateID(chosen.Name, chosen.Properties); stOK {
								r.setBlock(wx, py, wz, st)
							}
						}
					}
				}
			}
			treePlaced = true
			break
		}
	}
	if !treePlaced {
		return false
	}
	for i := 0; i < config.HangingRootPlacementAttempts; i++ {
		wx := origin.X + int(random.NextIntN(int32(config.HangingRootRadius))) - int(random.NextIntN(int32(config.HangingRootRadius)))
		wy := origin.Y + int(random.NextIntN(int32(config.HangingRootsVerticalSpan))) - int(random.NextIntN(int32(config.HangingRootsVerticalSpan)))
		wz := origin.Z + int(random.NextIntN(int32(config.HangingRootRadius))) - int(random.NextIntN(int32(config.HangingRootRadius)))
		if isAirState(r.getBlock(wx, wy, wz)) {
			chosen, ok := config.HangingRootStateProvider.SampleStateAt(random, worldgen.FeaturePosition{X: wx, Y: wy, Z: wz})
			if ok && wy+1 < MinY+WorldHeight && isFaceSturdy(r.getBlock(wx, wy+1, wz)) {
				if st, stOK := nameToStateID(chosen.Name, chosen.Properties); stOK {
					r.setBlock(wx, wy, wz, st)
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) spaceForRootSystemTree(config worldgen.RootSystemFeatureConfig, pos worldgen.FeaturePosition) bool {
	for i := 1; i <= config.RequiredVerticalSpaceForTree; i++ {
		st := r.getBlock(pos.X, pos.Y+i, pos.Z)
		if !isAirState(st) && (i+1 > config.AllowedVerticalWaterForTree || !isWaterState(st)) {
			return false
		}
	}
	return true
}

// placeSeaPickle ports SeaPickleFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeSeaPickle(random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.CountFeatureConfig, set *worldgen.FeatureSet) bool {
	initTreeStaticTables()
	placed := 0
	count := config.Count.Sample(random)
	for i := 0; i < count; i++ {
		dx := int(random.NextIntN(8)) - int(random.NextIntN(8))
		dz := int(random.NextIntN(8)) - int(random.NextIntN(8))
		px, pz := origin.X+dx, origin.Z+dz
		py := r.heightAt("OCEAN_FLOOR", px, pz)
		pickles := int(random.NextIntN(4)) + 1
		if r.getBlock(px, py, pz) == StateWater && py > MinY && isFaceSturdy(r.getBlock(px, py-1, pz)) {
			if st := treeStateSeaPickle[pickles]; st != 0 {
				if r.setBlock(px, py, pz, st) {
					placed++
				}
			}
		}
	}
	return placed > 0
}

// placeCoralFeature ports CoralFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeCoralFeature(random worldgen.RandomSource, origin worldgen.FeaturePosition, kind string, set *worldgen.FeatureSet) bool {
	tags := getTreeFeatureCache(set)
	tags.initCorals()
	if len(tags.coralBlockIDs) == 0 {
		return false
	}
	coralBlockState := tags.coralBlockIDs[int(random.NextIntN(int32(len(tags.coralBlockIDs))))]
	if coralBlockState == 0 {
		return false
	}
	switch kind {
	case "minecraft:coral_tree":
		return r.placeCoralTree(random, origin, coralBlockState, set)
	case "minecraft:coral_claw":
		return r.placeCoralClaw(random, origin, coralBlockState, set)
	case "minecraft:coral_mushroom":
		return r.placeCoralMushroom(random, origin, coralBlockState, set)
	}
	return false
}

func (r *decorationRegion) placeCoralTree(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	x, y, z := origin.X, origin.Y, origin.Z
	trunkHeight := int(random.NextIntN(3)) + 1
	for i := 0; i < trunkHeight; i++ {
		if !r.placeCoralBlock(random, x, y, z, coralBlockState, set) {
			return true
		}
		y++
	}
	topX, topY, topZ := x, y, z
	numBranches := int(random.NextIntN(3)) + 2
	dirs := [][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}
	for i := len(dirs); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		dirs[i-1], dirs[j] = dirs[j], dirs[i-1]
	}
	for _, d := range dirs[:numBranches] {
		bx, by, bz := topX+d[0], topY, topZ+d[1]
		branchLen := int(random.NextIntN(5)) + 2
		segLen := 0
		for j := 0; j < branchLen && r.placeCoralBlock(random, bx, by, bz, coralBlockState, set); j++ {
			segLen++
			by++
			if j == 0 || (segLen >= 2 && random.NextFloat() < 0.25) {
				bx += d[0]
				bz += d[1]
				segLen = 0
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralClaw(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	if !r.placeCoralBlock(random, origin.X, origin.Y, origin.Z, coralBlockState, set) {
		return false
	}
	type horizDir struct {
		dx, dz   int
		cwX, cwZ int
		ccwX     int
		ccwZ     int
	}
	horiz := [4]horizDir{
		{0, -1, 1, 0, -1, 0},
		{1, 0, 0, 1, 0, -1},
		{0, 1, -1, 0, 1, 0},
		{-1, 0, 0, -1, 0, 1},
	}
	clawDir := horiz[int(random.NextIntN(4))]
	numBranches := int(random.NextIntN(2)) + 2
	dirs := [][2]int{{clawDir.dx, clawDir.dz}, {clawDir.cwX, clawDir.cwZ}, {clawDir.ccwX, clawDir.ccwZ}}
	for i := len(dirs); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		dirs[i-1], dirs[j] = dirs[j], dirs[i-1]
	}
	for _, branchDir := range dirs[:numBranches] {
		bx, by, bz := origin.X+branchDir[0], origin.Y, origin.Z+branchDir[1]
		sidewayLen := int(random.NextIntN(2)) + 1
		var inwayX, inwayY, inwayZ, upLen int
		if branchDir[0] == clawDir.dx && branchDir[1] == clawDir.dz {
			inwayX, inwayY, inwayZ = clawDir.dx, 0, clawDir.dz
			upLen = int(random.NextIntN(3)) + 2
		} else {
			by++
			if random.NextIntN(2) == 0 {
				inwayX, inwayY, inwayZ = branchDir[0], 0, branchDir[1]
			} else {
				inwayX, inwayY, inwayZ = 0, 1, 0
			}
			upLen = int(random.NextIntN(3)) + 3
		}
		for i := 0; i < sidewayLen; i++ {
			if !r.placeCoralBlock(random, bx, by, bz, coralBlockState, set) {
				break
			}
			bx += inwayX
			by += inwayY
			bz += inwayZ
		}
		bx -= inwayX
		by -= inwayY
		bz -= inwayZ
		by++
		for i := 0; i < upLen; i++ {
			bx += clawDir.dx
			bz += clawDir.dz
			if !r.placeCoralBlock(random, bx, by, bz, coralBlockState, set) {
				break
			}
			if random.NextFloat() < 0.25 {
				by++
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralMushroom(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	height := int(random.NextIntN(3)) + 3
	width := int(random.NextIntN(3)) + 3
	length := int(random.NextIntN(3)) + 3
	sink := int(random.NextIntN(3)) + 1
	for x := 0; x <= width; x++ {
		for y := 0; y <= height; y++ {
			for z := 0; z <= length; z++ {
				if ((x == 0 || x == width) && (y == 0 || y == height)) ||
					((z == 0 || z == length) && (y == 0 || y == height)) ||
					((x == 0 || x == width) && (z == 0 || z == length)) ||
					(x != 0 && x != width && y != 0 && y != height && z != 0 && z != length) ||
					random.NextFloat() < 0.1 {
					continue
				}
				r.placeCoralBlock(random, origin.X+x, origin.Y+y-sink, origin.Z+z, coralBlockState, set)
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralBlock(random worldgen.RandomSource, x, y, z int, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	aboveY := y + 1
	cur := r.getBlock(x, y, z)
	tags := getTreeFeatureCache(set)
	if (cur == StateWater || (int(cur) < totalBlockStates && tags.tagFlags[cur]&tfCorals != 0)) && r.getBlock(x, aboveY, z) == StateWater {
		tags.initCorals()
		r.setBlock(x, y, z, coralBlockState)
		if random.NextFloat() < 0.25 {
			if len(tags.coralIDs) > 0 {
				if cState := tags.coralIDs[int(random.NextIntN(int32(len(tags.coralIDs))))]; cState != 0 {
					r.setBlock(x, aboveY, z, cState)
				}
			}
		} else if random.NextFloat() < 0.05 {
			pickles := int(random.NextIntN(4)) + 1
			if pState := treeStateSeaPickle[pickles]; pState != 0 {
				r.setBlock(x, aboveY, z, pState)
			}
		}
		horizDirs := [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}
		for di, d := range horizDirs {
			wallIDs := tags.wallCoralIDs[di]
			if random.NextFloat() < 0.2 && r.getBlock(x+d[0], y, z+d[1]) == StateWater && len(wallIDs) > 0 {
				if wState := wallIDs[int(random.NextIntN(int32(len(wallIDs))))]; wState != 0 {
					r.setBlock(x+d[0], y, z+d[1], wState)
				}
			}
		}
		return true
	}
	return false
}
