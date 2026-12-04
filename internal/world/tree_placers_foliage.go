package world

import (
	"fmt"

	"regionio/internal/worldgen"
)

func (t *treePlacer) foliagePlacerBaseRadius() (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider("radius")
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("world: %q has no radius field", t.config.FoliagePlacer.Type)
	}
	return provider.Sample(t.random), nil
}

func (t *treePlacer) foliageProviderSample(name string) (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider(name)
	if err != nil {
		return 0, fmt.Errorf("world: %s: %s is unreadable: %w", t.config.FoliagePlacer.Type, name, err)
	}
	if !ok {
		return 0, fmt.Errorf("world: %s has no %s", t.config.FoliagePlacer.Type, name)
	}
	return provider.Sample(t.random), nil
}

// placeLeaf is FoliagePlacer.tryPlaceLeaf.
//
// The order is the whole point: the position tests run BEFORE
// foliageProvider.getState, so a rejected cell never draws. Sampling first would
// shift every later draw in the feature. A cell the placer's own skip test refused
// never even reaches tryPlaceLeaf, which is why it arrives as a tag rather than as a
// world query.
func (t *treePlacer) placeLeaf(x, y, z int, skip drawFreeCell) (bool, error) {
	if skip != cellIsPlaceable {
		return false, nil
	}
	tags := t.ensureTags()
	existing := t.stateAt(x, y, z)
	if int(existing) < totalBlockStates {
		if treeStaticFlags[existing]&treeFlagPersistentLeaf != 0 {
			return false, nil
		}
		if !isAirState(existing) && tags.tagFlags[existing]&(tfLeaf|tfReplaceableByTrees) == 0 {
			return false, nil
		}
	} else if !isAirState(existing) {
		return false, nil
	}
	prov := t.foliageProv
	if prov == nil {
		var err error
		prov, err = tags.getCompiledStateProvider(t.config.FoliageProvider.Raw)
		if err != nil {
			return false, err
		}
		t.foliageProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	if int(state) >= totalBlockStates || stateByIDTable[state].Name == "" {
		return false, fmt.Errorf("world: foliage provider returned unknown state %d", state)
	}
	if treeStaticFlags[state]&treeFlagHasWaterlogged != 0 {
		// isFluidAtPosition(FluidState::isSourceOfType(WATER)): source water only,
		// so flowing water beside a canopy does not wet it.
		wet := int(existing) < totalBlockStates && treeStaticFlags[existing]&treeFlagWaterSource != 0
		if wi := treeWaterlogIdx[state]; wi != 0 {
			if wet {
				state = treeWaterlogVariants[wi-1][1]
			} else {
				state = treeWaterlogVariants[wi-1][0]
			}
		}
	}
	t.r.setBlock(x, y, z, state)
	if t.config.FoliagePlacer.Type == "minecraft:cherry_foliage_placer" {
		if t.leafPositions == nil {
			t.leafPositions = make(map[[3]int]bool, 128)
		}
		t.leafPositions[[3]int{x, y, z}] = true
	}
	// TreeFeature$1.set records every leaf it writes, whether or not the world
	// accepted it, and BeehiveDecorator reads the first of them.
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z})
	return true, nil
}

// placeLeavesRow is FoliagePlacer.placeLeavesRow: the square from -radius to
// radius+extra, extra being 1 only for a double trunk, offset from the attachment
// position by (dx, y, dz).
func (t *treePlacer) placeLeavesRow(at trunkAttachment, radius, y int) error {
	extra := 0
	if at.doubleTrunk {
		extra = 1
	}
	for dx := -radius; dx <= radius+extra; dx++ {
		for dz := -radius; dz <= radius+extra; dz++ {
			skip := cellIsPlaceable
			if t.shouldSkipLocationSigned(dx, y, dz, radius, at.doubleTrunk) {
				skip = cellIsSkippedByPlacer
			}
			if _, err := t.placeLeaf(at.x+dx, at.y+y, at.z+dz, skip); err != nil {
				return err
			}
		}
	}
	return nil
}

// placeLeavesRowWithHangingLeavesBelow is FoliagePlacer.placeLeavesRowWithHangingLeavesBelow,
// used by CherryFoliagePlacer on its bottom two rows.
func (t *treePlacer) placeLeavesRowWithHangingLeavesBelow(at trunkAttachment, radius, y int, hangingLeavesChance, hangingLeavesExtensionChance float32) error {
	if err := t.placeLeavesRow(at, radius, y); err != nil {
		return err
	}
	extra := 0
	if at.doubleTrunk {
		extra = 1
	}
	logPos := [3]int{at.x, at.y - 1, at.z}
	for dirIdx, alongEdge := range darkOakDirections {
		toEdge := darkOakDirections[(dirIdx+1)&3]
		offsetToEdge := radius
		if toEdge[0] > 0 || toEdge[1] > 0 {
			offsetToEdge = radius + extra
		}
		px := at.x + toEdge[0]*offsetToEdge - alongEdge[0]*radius
		py := at.y + y - 1
		pz := at.z + toEdge[1]*offsetToEdge - alongEdge[1]*radius
		for offsetAlongEdge := -radius; offsetAlongEdge < radius+extra; offsetAlongEdge++ {
			if t.leafPositions[[3]int{px, py + 1, pz}] {
				placed, err := t.tryPlaceExtension(hangingLeavesChance, logPos, px, py, pz)
				if err != nil {
					return err
				}
				if placed {
					if _, err := t.tryPlaceExtension(hangingLeavesExtensionChance, logPos, px, py-1, pz); err != nil {
						return err
					}
				}
			}
			px += alongEdge[0]
			pz += alongEdge[1]
		}
	}
	return nil
}

func (t *treePlacer) tryPlaceExtension(chance float32, logPos [3]int, x, y, z int) (bool, error) {
	if abs(x-logPos[0])+abs(y-logPos[1])+abs(z-logPos[2]) >= 7 {
		return false, nil
	}
	if t.random.NextFloat() > chance {
		return false, nil
	}
	return t.placeLeaf(x, y, z, cellIsPlaceable)
}

// shouldSkipLocationSigned measures distance to the nearer of two trunk columns
// when a giant tree's canopy covers both.
func (t *treePlacer) shouldSkipLocationSigned(dx, y, dz, radius int, doubleTrunk bool) bool {
	// DarkOakFoliagePlacer overrides this method, and its rule reads the SIGNED
	// coordinates against the row's own radius - the fold below happens in super,
	// which it then still calls. It applies only to the middle row of a double
	// trunk, and only in both axes at once.
	if t.config.FoliagePlacer.Type == "minecraft:dark_oak_foliage_placer" && y == 0 && doubleTrunk &&
		(dx == -radius || dx >= radius) && (dz == -radius || dz >= radius) {
		return true
	}
	ax, az := abs(dx), abs(dz)
	if doubleTrunk {
		ax = min(ax, abs(dx-1))
		az = min(az, abs(dz-1))
	}
	return t.shouldSkipLocation(ax, y, az, radius, doubleTrunk)
}

// shouldSkipLocation is per placer type, and each implemented case is read from
// bytecode. The y argument is the row offset, which blob uses and the cone
// placers do not.
func (t *treePlacer) shouldSkipLocation(ax, y, az, radius int, doubleTrunk bool) bool {
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer":
		// Only exact corners are candidates, and only then does it draw. The corner
		// is dropped when the draw says so, but kept on every non-bottom row:
		// nextInt(2) == 0 || y == 0.
		if ax != radius || az != radius {
			return false
		}
		return t.random.NextIntN(2) == 0 || y == 0
	case "minecraft:bush_foliage_placer":
		return ax == radius && az == radius && t.random.NextIntN(2) == 0
	case "minecraft:acacia_foliage_placer":
		if y == 0 {
			return (ax > 1 || az > 1) && ax != 0 && az != 0
		}
		return ax == radius && az == radius && radius > 0
	case "minecraft:fancy_foliage_placer":
		// A round canopy: skip outside the circle of the row radius, measured from
		// the cell centre rather than the corner.
		return square(float32(ax)+0.5)+square(float32(az)+0.5) > float32(radius*radius)
	case "minecraft:pine_foliage_placer", "minecraft:spruce_foliage_placer":
		// Pure geometry, no draw at all, and identical in both classes.
		return ax == radius && az == radius && radius > 0
	case "minecraft:mega_pine_foliage_placer", "minecraft:jungle_foliage_placer":
		// Two tests: the far corner of the double-trunk square, then the circle.
		return ax+az >= 7 || ax*ax+az*az > radius*radius
	case "minecraft:cherry_foliage_placer":
		if !t.cherryHolesLoaded {
			wideBottom, _ := t.config.FoliagePlacer.Float("wide_bottom_layer_hole_chance")
			cornerHole, _ := t.config.FoliagePlacer.Float("corner_hole_chance")
			t.cherryWideBottom = float32(wideBottom)
			t.cherryCornerHole = float32(cornerHole)
			t.cherryHolesLoaded = true
		}
		if y == -1 && (ax == radius || az == radius) && t.random.NextFloat() < t.cherryWideBottom {
			return true
		}
		corner := ax == radius && az == radius
		if radius > 2 {
			return corner || (ax+az > radius*2-2 && t.random.NextFloat() < t.cherryCornerHole)
		}
		return corner && t.random.NextFloat() < t.cherryCornerHole
	case "minecraft:dark_oak_foliage_placer":
		// Two row rules and nothing else, both on folded coordinates against the
		// row's own radius. The bottom row of a SINGLE trunk loses exactly its far
		// corner; and the row one above the middle loses a diagonal band, whether or
		// not the trunk is double - which is why doubleTrunk is tested only in the
		// first arm.
		if y == -1 {
			return !doubleTrunk && ax == radius && az == radius
		}
		if y == 1 {
			return ax+az > 2*radius-2
		}
		return false
	}
	return false
}

func square(v float32) float32 { return v * v }

func (t *treePlacer) foliagePlacerOffset() (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider("offset")
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("world: %q has no offset field", t.config.FoliagePlacer.Type)
	}
	return provider.Sample(t.random), nil
}

// placeFoliage paints one canopy. Each loop is transcribed from its placer's
// createFoliage body, whose arguments arrive as (maxFreeHeight, attachment,
// foliageHeight, foliageRadius, offset) - so the row count comes from
// foliageHeight and the width from foliageRadius.
//
// MegaPineFoliagePlacer is the exception: it iterates absolute y values and calls
// placeLeavesRow with y = 0, which is why it builds a fresh attachment per row
// rather than passing an offset.
func (t *treePlacer) placeFoliage(at trunkAttachment, offset int) error {
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer":
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			// Math.max(0, radius + radiusOffset - 1 - rowY/2), with rowY/2
			// truncating toward zero exactly as Java's integer division does.
			radius := max(0, t.foliageRadius+at.radiusExtra-1-rowY/2)
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:fancy_foliage_placer":
		// A sphere: the full radius on every row but the first and last.
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			radius := t.foliageRadius
			if rowY != offset && rowY != offset-t.foliageHeight {
				radius++
			}
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:spruce_foliage_placer":
		// The width breathes: it grows until it reaches a limit that itself grows,
		// then collapses to a recorded value. Which row it collapses on is not the
		// bottom row, so this cannot be written as a cone.
		current, limit, nextLimit := int(t.random.NextIntN(2)), 1, 0
		for rowY := offset; rowY >= -t.foliageHeight; rowY-- {
			if err := t.placeLeavesRow(at, current, rowY); err != nil {
				return err
			}
			if current < limit {
				current++
				continue
			}
			current = nextLimit
			nextLimit = 1
			limit = min(limit+1, t.foliageRadius+at.radiusExtra)
		}
	case "minecraft:mega_pine_foliage_placer":
		if t.foliageHeight == 0 {
			// The crown slope divides by it. No config in the pack can reach this -
			// crown_height is at least 3 - so it is an error rather than a
			// reproduction of Java's saturating division.
			return fmt.Errorf("world: %s at (%d,%d,%d) has foliageHeight 0, which divides the crown slope by zero", t.config.FoliagePlacer.Type, at.x, at.y, at.z)
		}
		lastRadius := 0
		for rowY := at.y - t.foliageHeight + offset; rowY <= at.y+offset; rowY++ {
			distance := at.y - rowY
			radius := t.foliageRadius + at.radiusExtra + floorFloat32(float32(distance)/float32(t.foliageHeight)*3.5)
			if distance > 0 && radius == lastRadius && rowY&1 == 0 {
				radius++
			}
			row := trunkAttachment{x: at.x, y: rowY, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
			if err := t.placeLeavesRow(row, radius, 0); err != nil {
				return err
			}
			lastRadius = radius
		}
	case "minecraft:pine_foliage_placer":
		layerRadius := 0
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			if err := t.placeLeavesRow(at, layerRadius, rowY); err != nil {
				return err
			}
			if layerRadius >= 1 && rowY == offset-t.foliageHeight+1 {
				// One row before the bottom the cone closes again.
				layerRadius--
			} else if layerRadius < t.foliageRadius+at.radiusExtra {
				layerRadius++
			}
		}
	case "minecraft:dark_oak_foliage_placer":
		// DarkOakFoliagePlacer.createFoliage reads neither foliageHeight nor the
		// maxFreeHeight argument nor the attachment's radiusOffset: the rows are a
		// fixed shape around the attachment and only the offset provider shifts
		// them. A double trunk paints three rows and then spends ONE nextBoolean
		// that gates a fourth - drawn even when it declines it - and a single trunk
		// paints two, with no draw at all. The order is the stream's order.
		//
		// The offset goes into the attachment's own y, exactly as vanilla folds it
		// into `attachment.pos().above(offset)` before the row loop, because this
		// placer's skip rules read the row offset itself (-1, 0, +1, +2). Folding it
		// into the row argument instead - which is what the other cases here do,
		// harmlessly for them because their rules ignore y - would silently move
		// those rules if a pack ever gave dark oak a non-zero offset. All five of
		// 26.1.2's configs use 0, so this choice is measured as output-neutral here
		// and load-bearing only for a pack that is not this one.
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		if at.doubleTrunk {
			if err := t.placeLeavesRow(base, t.foliageRadius+2, -1); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+3, 0); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+2, 1); err != nil {
				return err
			}
			if t.random.NextBoolean() {
				// The cap row keeps the base radius: no +2, no +3.
				if err := t.placeLeavesRow(base, t.foliageRadius, 2); err != nil {
					return err
				}
			}
		} else {
			if err := t.placeLeavesRow(base, t.foliageRadius+2, -1); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+1, 0); err != nil {
				return err
			}
		}
	case "minecraft:acacia_foliage_placer":
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		if err := t.placeLeavesRow(base, t.foliageRadius+at.radiusExtra, -1-t.foliageHeight); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, t.foliageRadius-1, -t.foliageHeight); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, t.foliageRadius+at.radiusExtra-1, 0); err != nil {
			return err
		}
	case "minecraft:bush_foliage_placer":
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			radius := t.foliageRadius + at.radiusExtra - 1 - rowY
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:jungle_foliage_placer":
		var leafHeight int
		if at.doubleTrunk {
			leafHeight = t.foliageHeight
		} else {
			leafHeight = 1 + int(t.random.NextIntN(2))
		}
		for rowY := offset; rowY >= offset-leafHeight; rowY-- {
			radius := t.foliageRadius + at.radiusExtra + 1 - rowY
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:cherry_foliage_placer":
		if _, ok := t.config.FoliagePlacer.Float("corner_hole_chance"); !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no corner_hole_chance")
		}
		if _, ok := t.config.FoliagePlacer.Float("wide_bottom_layer_hole_chance"); !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no wide_bottom_layer_hole_chance")
		}
		hangingChance, ok := t.config.FoliagePlacer.Float("hanging_leaves_chance")
		if !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no hanging_leaves_chance")
		}
		hangingExtChance, ok := t.config.FoliagePlacer.Float("hanging_leaves_extension_chance")
		if !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no hanging_leaves_extension_chance")
		}
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		currentRadius := t.foliageRadius + at.radiusExtra - 1
		if err := t.placeLeavesRow(base, currentRadius-2, t.foliageHeight-3); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, currentRadius-1, t.foliageHeight-4); err != nil {
			return err
		}
		for rowY := t.foliageHeight - 5; rowY >= 0; rowY-- {
			if err := t.placeLeavesRow(base, currentRadius, rowY); err != nil {
				return err
			}
		}
		if err := t.placeLeavesRowWithHangingLeavesBelow(base, currentRadius, -1, float32(hangingChance), float32(hangingExtChance)); err != nil {
			return err
		}
		if err := t.placeLeavesRowWithHangingLeavesBelow(base, currentRadius-1, -2, float32(hangingChance), float32(hangingExtChance)); err != nil {
			return err
		}
	case "minecraft:random_spread_foliage_placer":
		attempts, ok := t.config.FoliagePlacer.Scalar("leaf_placement_attempts")
		if !ok {
			return fmt.Errorf("world: random_spread_foliage_placer has no leaf_placement_attempts")
		}
		for i := 0; i < attempts; i++ {
			dx := int(t.random.NextIntN(int32(t.foliageRadius))) - int(t.random.NextIntN(int32(t.foliageRadius)))
			dy := int(t.random.NextIntN(int32(t.foliageHeight))) - int(t.random.NextIntN(int32(t.foliageHeight)))
			dz := int(t.random.NextIntN(int32(t.foliageRadius))) - int(t.random.NextIntN(int32(t.foliageRadius)))
			if _, err := t.placeLeaf(at.x+dx, at.y+dy, at.z+dz, cellIsPlaceable); err != nil {
				return err
			}
		}
	default:
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	return nil
}
