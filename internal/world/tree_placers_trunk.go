package world

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"regionio/internal/worldgen"
)

// placeTrunk runs the trunk placer, then paints each canopy it reports.
func (t *treePlacer) placeTrunk(x, y, z int) error {
	var attachments []trunkAttachment
	switch t.config.TrunkPlacer.Type {
	case "minecraft:straight_trunk_placer":
		if err := t.placeBelowTrunk(x, y-1, z); err != nil {
			return err
		}
		for i := 0; i < t.trunkHeight; i++ {
			if err := t.placeLogAt(x, y+i, z); err != nil {
				return err
			}
		}
		// StraightTrunkPlacer returns one attachment at pos.above(height) with
		// radius offset 0 and doubleTrunk false, and consumes no draws.
		attachments = append(t.attachments[:0], trunkAttachment{x: x, y: y + t.trunkHeight, z: z})
		t.attachments = attachments
	case "minecraft:giant_trunk_placer":
		var err error
		attachments, err = t.placeGiantTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:fancy_trunk_placer":
		var err error
		attachments, err = t.placeFancyTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:dark_oak_trunk_placer":
		var err error
		attachments, err = t.placeDarkOakTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:forking_trunk_placer":
		var err error
		attachments, err = t.placeForkingTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:mega_jungle_trunk_placer":
		var err error
		attachments, err = t.placeMegaJungleTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:cherry_trunk_placer":
		var err error
		attachments, err = t.placeCherryTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:bending_trunk_placer":
		var err error
		attachments, err = t.placeBendingTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:upwards_branching_trunk_placer":
		var err error
		attachments, err = t.placeUpwardsBranchingTrunk(x, y, z)
		if err != nil {
			return err
		}
	default:
		return &unmodelledPart{kind: "trunk_placer", name: t.config.TrunkPlacer.Type}
	}

	for _, at := range attachments {
		// FoliagePlacer's public createFoliage samples the offset provider once per
		// attachment and passes it down as the row the canopy starts at.
		offset, err := t.foliagePlacerOffset()
		if err != nil {
			return err
		}
		if err := t.placeFoliage(at, offset); err != nil {
			return err
		}
	}
	return nil
}

// placeDarkOakTrunk is DarkOakTrunkPlacer.placeTrunk: a 2x2 column that leans by at
// most two cells near the top, a canopy on the drifted crown, and one branch per cell
// of a ring that actually rolled the die.
//
// Three details are what make this match rather than merely look like a fat oak:
//   - the four below-trunk writes happen at the UNDRIFTED corners and before any
//     draw, so the dirt patch under a leaning tree stays where the tree started;
//   - a cell that fails the die spends one nextInt(3) and no length draw, and the
//     ring is walked dx-major over -1..2 in both axes, skipping only the 2x2
//     footprint - so the attachment order, and therefore the canopy order, is fixed;
//   - the branches hang from the ORIGINAL x/z, not the drifted column, while the
//     crown attachment sits at the drifted one and at topY = y + height - 1, i.e. on
//     the topmost trunk cell rather than above it.
func (t *treePlacer) placeDarkOakTrunk(x, y, z int) ([]trunkAttachment, error) {
	for _, c := range tree2x2Corners {
		if err := t.placeBelowTrunk(x+c[0], y-1, z+c[1]); err != nil {
			return nil, err
		}
	}
	direction := darkOakDirections[int(t.random.NextIntN(4))]
	// The lean starts at this row and costs the budget one cell at a time.
	threshold := t.trunkHeight - int(t.random.NextIntN(4))
	budget := 2 - int(t.random.NextIntN(3))
	topY := y + t.trunkHeight - 1

	curX, curZ := x, z
	for row := 0; row < t.trunkHeight; row++ {
		if row >= threshold && budget > 0 {
			curX += direction[0]
			curZ += direction[1]
			budget--
		}
		if !t.isAirOrLeaves(curX, y+row, curZ) {
			// The whole 2x2 row is skipped, but the drift already happened, so a
			// blocked row still moves the column - the lean survives its gaps.
			continue
		}
		for _, c := range tree2x2Corners {
			if err := t.placeLogAt(curX+c[0], y+row, curZ+c[1]); err != nil {
				return nil, err
			}
		}
	}

	attachments := append(t.attachments[:0], trunkAttachment{x: curX, y: topY, z: curZ, doubleTrunk: true})
	for dx := -1; dx <= 2; dx++ {
		for dz := -1; dz <= 2; dz++ {
			if dx >= 0 && dx <= 1 && dz >= 0 && dz <= 1 {
				continue
			}
			if t.random.NextIntN(3) > 0 {
				continue
			}
			length := 2 + int(t.random.NextIntN(3))
			for k := 0; k < length; k++ {
				if err := t.placeLogAt(x+dx, topY-k-1, z+dz); err != nil {
					return nil, err
				}
			}
			attachments = append(attachments, trunkAttachment{x: x + dx, y: topY, z: z + dz})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

// fancyFoliageCoord is FancyTrunkPlacer.FoliageCoords: an attachment plus the y of
// the trunk cell that branch started from. The pair travels together because
// makeBranches draws the branch again after the canopy list has been filtered.
type fancyFoliageCoord struct {
	at         trunkAttachment
	branchBase int
}

// placeFancyTrunk is FancyTrunkPlacer.placeTrunk - the curved oak that a third of
// plains trees are, and the reason this file cannot stay blob-only.
//
// It works in doubles and in that order: two nextFloat draws per candidate branch,
// one per (m) iteration, and the draws are consumed before makeLimb decides whether
// the limb fits. treeShape's 0.3 cut then skips the lowest rows without drawing.
func (t *treePlacer) placeFancyTrunk(x, y, z int) ([]trunkAttachment, error) {
	const (
		trunkHeightScale  = 0.618
		clusterDensity    = 13.0
		branchSlope       = 0.381
		branchLengthMagic = 0.328
	)
	cluster := t.trunkHeight + 2
	top := floorFloat64(float64(cluster) * trunkHeightScale)
	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	limbs := min(1, floorFloat64(1.382+math.Pow(float64(cluster)/clusterDensity, 2.0)))
	limit := y + top

	coords := append(t.fancyCoords[:0], fancyFoliageCoord{at: trunkAttachment{x: x, y: y + cluster - 5, z: z}, branchBase: limit})
	for row := cluster - 5; row >= 0; row-- {
		shape := fancyTreeShape(cluster, row)
		if shape < 0 {
			continue
		}
		for limb := 0; limb < limbs; limb++ {
			radius := float64(shape) * (float64(t.random.NextFloat()) + branchLengthMagic)
			angle := float64(t.random.NextFloat()*2.0) * math.Pi
			bx := x + floorFloat64(radius*math.Sin(angle)+0.5)
			by := y + row - 1
			bz := z + floorFloat64(radius*math.Cos(angle)+0.5)
			ok, err := t.makeLimb(bx, by, bz, bx, by+5, bz, false)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			dx, dz := x-bx, z-bz
			reach := float64(by) - math.Sqrt(float64(dx*dx+dz*dz))*branchSlope
			base := int(reach)
			if reach > float64(limit) {
				base = limit
			}
			ok, err = t.makeLimb(x, base, z, bx, by, bz, false)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			coords = append(coords, fancyFoliageCoord{at: trunkAttachment{x: bx, y: by, z: bz}, branchBase: base})
		}
	}

	// The trunk itself, drawn last of the unbranching limbs and with its result
	// discarded: makeLimb's return value only matters to the branch tests.
	if _, err := t.makeLimb(x, y, z, x, y+top, z, true); err != nil {
		return nil, err
	}
	for _, c := range coords {
		if c.at.x == x && c.at.y == c.branchBase && c.at.z == z {
			continue
		}
		if !t.trimFancyBranches(cluster, c.branchBase-y) {
			continue
		}
		if _, err := t.makeLimb(x, c.branchBase, z, c.at.x, c.at.y, c.at.z, true); err != nil {
			return nil, err
		}
	}
	t.fancyCoords = coords
	out := t.attachments[:0]
	for _, c := range coords {
		if t.trimFancyBranches(cluster, c.branchBase-y) {
			out = append(out, c.at)
		}
	}
	t.attachments = out
	return out, nil
}

// makeLimb is FancyTrunkPlacer.makeLimb: a line rasterised in unit steps. With
// adjustRadius it paints each step through placeLog and so can never fail; without
// it, it is a pure probe that stops at the first cell the tree cannot occupy.
func (t *treePlacer) makeLimb(fromX, fromY, fromZ, toX, toY, toZ int, adjustRadius bool) (bool, error) {
	if !adjustRadius && fromX == toX && fromY == toY && fromZ == toZ {
		return true, nil
	}
	dx, dy, dz := toX-fromX, toY-fromY, toZ-fromZ
	steps := max(abs(dx), max(abs(dy), abs(dz)))
	// steps can be 0 only when the endpoints coincide, which the guard above has
	// already handled for the probe case. For a painting limb it has not: Java
	// divides by zero there, and Mth.floor turns NaN into 0, so the single step
	// lands on the origin.
	var fx, fy, fz float32
	if steps > 0 {
		fx, fy, fz = float32(dx)/float32(steps), float32(dy)/float32(steps), float32(dz)/float32(steps)
	}
	for i := 0; i <= steps; i++ {
		px := fromX + floorFloat32(0.5+float32(i)*fx)
		py := fromY + floorFloat32(0.5+float32(i)*fy)
		pz := fromZ + floorFloat32(0.5+float32(i)*fz)
		if !adjustRadius {
			if !t.isFree(px, py, pz) {
				return false, nil
			}
			continue
		}
		if err := t.placeLogWithAxis(px, py, pz, fancyLogAxis(fromX, fromZ, px, pz)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// fancyLogAxis is getLogAxis: whichever horizontal axis moved further, or Y when the
// limb is vertical.
func fancyLogAxis(fromX, fromZ, toX, toZ int) string {
	dx, dz := abs(toX-fromX), abs(toZ-fromZ)
	if max(dx, dz) == 0 {
		return "y"
	}
	if dx == max(dx, dz) {
		return "x"
	}
	return "z"
}

// trimFancyBranches is trimBranches: a branch whose base sits below 20% of the
// cluster height is dropped, both from the redraw and from the canopy list.
func (t *treePlacer) trimFancyBranches(cluster, offset int) bool {
	return float64(offset) >= float64(cluster)*0.2
}

// fancyTreeShape is treeShape: the trunk is a circle segment, and rows below the
// 0.3 cut are refused with -1 rather than 0, which is what distinguishes "do not
// even draw" from "draw nothing".
func fancyTreeShape(cluster, row int) float32 {
	if float32(row) < float32(cluster)*0.3 {
		return -1
	}
	f := float32(cluster) / 2.0
	g := f - float32(row)
	h := float32(math.Sqrt(float64(f*f - g*g)))
	switch {
	case g == 0:
		h = f
	case absF32(g) >= f:
		return 0
	}
	return h * 0.5
}

// placeForkingTrunk is ForkingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeForkingTrunk(x, y, z int) ([]trunkAttachment, error) {
	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	leanDirIdx := int(t.random.NextIntN(4))
	leanDir := darkOakDirections[leanDirIdx]
	leanHeight := t.trunkHeight - int(t.random.NextIntN(4)) - 1
	leanSteps := 3 - int(t.random.NextIntN(3))

	attachments := t.attachments[:0]
	tx, tz := x, z
	eySet := false
	ey := 0
	for yo := 0; yo < t.trunkHeight; yo++ {
		yy := y + yo
		if yo >= leanHeight && leanSteps > 0 {
			tx += leanDir[0]
			tz += leanDir[1]
			leanSteps--
		}
		placed, err := t.placeLogBoolAt(tx, yy, tz)
		if err != nil {
			return nil, err
		}
		if placed {
			ey = yy + 1
			eySet = true
		}
	}
	if eySet {
		attachments = append(attachments, trunkAttachment{x: tx, y: ey, z: tz, radiusExtra: 1})
	}

	tx, tz = x, z
	branchDirIdx := int(t.random.NextIntN(4))
	if branchDirIdx != leanDirIdx {
		branchDir := darkOakDirections[branchDirIdx]
		branchPos := leanHeight - int(t.random.NextIntN(2)) - 1
		branchSteps := 1 + int(t.random.NextIntN(3))
		eySet = false
		for yo := branchPos; yo < t.trunkHeight && branchSteps > 0; yo, branchSteps = yo+1, branchSteps-1 {
			if yo >= 1 {
				yy := y + yo
				tx += branchDir[0]
				tz += branchDir[1]
				placed, err := t.placeLogBoolAt(tx, yy, tz)
				if err != nil {
					return nil, err
				}
				if placed {
					ey = yy + 1
					eySet = true
				}
			}
		}
		if eySet {
			attachments = append(attachments, trunkAttachment{x: tx, y: ey, z: tz})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

// placeGiantTrunk is GiantTrunkPlacer.placeTrunk: below-trunk blocks in
// (0,0), (1,0), (0,1), (1,1) order, then for each row i < trunkHeight, (0,i,0)
// always and (1,i,0), (1,i,1), (0,i,1) only when i < trunkHeight - 1.
func (t *treePlacer) placeGiantTrunk(x, y, z int) ([]trunkAttachment, error) {
	for _, c := range tree2x2Corners {
		if err := t.placeBelowTrunk(x+c[0], y-1, z+c[1]); err != nil {
			return nil, err
		}
	}
	for i := 0; i < t.trunkHeight; i++ {
		if err := t.placeLogIfFreeAt(x, y+i, z); err != nil {
			return nil, err
		}
		if i < t.trunkHeight-1 {
			for _, c := range giantTrunkExtraCorners {
				if err := t.placeLogIfFreeAt(x+c[0], y+i, z+c[1]); err != nil {
					return nil, err
				}
			}
		}
	}
	// new FoliageAttachment(pos.above(height), 0, true): the offset is 0, not 1.
	// A double trunk widens its rows through placeLeavesRow's extra column, and
	// nothing else, so adding a radius here would square the canopy twice.
	attachments := append(t.attachments[:0], trunkAttachment{x: x, y: y + t.trunkHeight, z: z, doubleTrunk: true})
	t.attachments = attachments
	return attachments, nil
}

// placeMegaJungleTrunk is MegaJungleTrunkPlacer.placeTrunk.
func (t *treePlacer) placeMegaJungleTrunk(x, y, z int) ([]trunkAttachment, error) {
	attachments, err := t.placeGiantTrunk(x, y, z)
	if err != nil {
		return nil, err
	}
	for branchHeight := t.trunkHeight - 2 - int(t.random.NextIntN(4)); branchHeight > t.trunkHeight/2; branchHeight -= 2 + int(t.random.NextIntN(4)) {
		angle := t.random.NextFloat() * (float32(math.Pi) * 2.0)
		bx, bz := 0, 0
		for b := 0; b < 5; b++ {
			bx = int(1.5 + worldgen.MthCos(float64(angle))*float32(b))
			bz = int(1.5 + worldgen.MthSin(float64(angle))*float32(b))
			if err := t.placeLogAt(x+bx, y+branchHeight-3+b/2, z+bz); err != nil {
				return nil, err
			}
		}
		attachments = append(attachments, trunkAttachment{x: x + bx, y: y + branchHeight, z: z + bz, radiusExtra: -2})
	}
	t.attachments = attachments
	return attachments, nil
}

// placeCherryTrunk is CherryTrunkPlacer.placeTrunk.
func (t *treePlacer) placeCherryTrunk(x, y, z int) ([]trunkAttachment, error) {
	branchCountProv, ok, err := t.config.TrunkPlacer.Provider("branch_count")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_count")
	}
	branchHorizProv, ok, err := t.config.TrunkPlacer.Provider("branch_horizontal_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_horizontal_length")
	}
	branchStartProv, ok, err := t.config.TrunkPlacer.Provider("branch_start_offset_from_top")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_start_offset_from_top")
	}
	branchEndProv, ok, err := t.config.TrunkPlacer.Provider("branch_end_offset_from_top")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_end_offset_from_top")
	}

	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	firstBranchOffset := max(0, t.trunkHeight-1+branchStartProv.Sample(t.random))
	secondBranchStartProv := worldgen.NestedIntProvider{
		Type: "uniform",
		Min:  branchStartProv.Min,
		Max:  branchStartProv.Max - 1,
	}
	secondBranchOffset := max(0, t.trunkHeight-1+secondBranchStartProv.Sample(t.random))
	if secondBranchOffset >= firstBranchOffset {
		secondBranchOffset++
	}
	branchCount := branchCountProv.Sample(t.random)
	hasMiddle := branchCount == 3
	hasBoth := branchCount >= 2

	var actualTrunkHeight int
	if hasMiddle {
		actualTrunkHeight = t.trunkHeight
	} else if hasBoth {
		actualTrunkHeight = max(firstBranchOffset, secondBranchOffset) + 1
	} else {
		actualTrunkHeight = firstBranchOffset + 1
	}
	for i := 0; i < actualTrunkHeight; i++ {
		if err := t.placeLogAt(x, y+i, z); err != nil {
			return nil, err
		}
	}
	attachments := t.attachments[:0]
	if hasMiddle {
		attachments = append(attachments, trunkAttachment{x: x, y: y + actualTrunkHeight, z: z})
	}
	treeDirIdx := int(t.random.NextIntN(4))
	treeDir := darkOakDirections[treeDirIdx]
	sidewaysAxis := "z"
	if treeDir[0] != 0 {
		sidewaysAxis = "x"
	}
	firstAt, err := t.generateCherryBranch(x, y, z, sidewaysAxis, treeDir, firstBranchOffset, firstBranchOffset < actualTrunkHeight-1, branchHorizProv, branchEndProv)
	if err != nil {
		return nil, err
	}
	attachments = append(attachments, firstAt)
	if hasBoth {
		oppDir := [2]int{-treeDir[0], -treeDir[1]}
		secondAt, err := t.generateCherryBranch(x, y, z, sidewaysAxis, oppDir, secondBranchOffset, secondBranchOffset < actualTrunkHeight-1, branchHorizProv, branchEndProv)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, secondAt)
	}
	t.attachments = attachments
	return attachments, nil
}

func (t *treePlacer) generateCherryBranch(
	originX, originY, originZ int,
	sidewaysAxis string,
	branchDir [2]int,
	offsetFromOrigin int,
	middleContinuesUpwards bool,
	branchHorizProv, branchEndProv worldgen.NestedIntProvider,
) (trunkAttachment, error) {
	logX, logY, logZ := originX, originY+offsetFromOrigin, originZ
	branchEndPosOffsetFromOrigin := t.trunkHeight - 1 + branchEndProv.Sample(t.random)
	extendBranchAwayFromTrunk := middleContinuesUpwards || branchEndPosOffsetFromOrigin < offsetFromOrigin
	distanceToTrunk := branchHorizProv.Sample(t.random)
	if extendBranchAwayFromTrunk {
		distanceToTrunk++
	}
	endX := originX + branchDir[0]*distanceToTrunk
	endY := originY + branchEndPosOffsetFromOrigin
	endZ := originZ + branchDir[1]*distanceToTrunk

	stepsHorizontally := 1
	if extendBranchAwayFromTrunk {
		stepsHorizontally = 2
	}
	for i := 0; i < stepsHorizontally; i++ {
		logX += branchDir[0]
		logZ += branchDir[1]
		if err := t.placeLogWithAxis(logX, logY, logZ, sidewaysAxis); err != nil {
			return trunkAttachment{}, err
		}
	}
	vertStep := -1
	if endY > logY {
		vertStep = 1
	}
	for {
		distance := abs(endX-logX) + abs(endY-logY) + abs(endZ-logZ)
		if distance == 0 {
			break
		}
		chanceToGrowVertically := float32(abs(endY-logY)) / float32(distance)
		growVertically := t.random.NextFloat() < chanceToGrowVertically
		if growVertically {
			logY += vertStep
			if err := t.placeLogAt(logX, logY, logZ); err != nil {
				return trunkAttachment{}, err
			}
		} else {
			logX += branchDir[0]
			logZ += branchDir[1]
			if err := t.placeLogWithAxis(logX, logY, logZ, sidewaysAxis); err != nil {
				return trunkAttachment{}, err
			}
		}
	}
	return trunkAttachment{x: endX, y: endY + 1, z: endZ}, nil
}

// placeBendingTrunk is BendingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeBendingTrunk(x, y, z int) ([]trunkAttachment, error) {
	minHeightForLeaves, ok := t.config.TrunkPlacer.Scalar("min_height_for_leaves")
	if !ok {
		return nil, fmt.Errorf("world: bending_trunk_placer missing min_height_for_leaves")
	}
	bendLengthProv, ok, err := t.config.TrunkPlacer.Provider("bend_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: bending_trunk_placer missing bend_length")
	}
	dir := darkOakDirections[int(t.random.NextIntN(4))]
	logHeight := t.trunkHeight - 1
	px, py, pz := x, y, z
	if err := t.placeBelowTrunk(px, py-1, pz); err != nil {
		return nil, err
	}
	attachments := t.attachments[:0]
	for i := 0; i <= logHeight; i++ {
		if i+1 >= logHeight+int(t.random.NextIntN(2)) {
			px += dir[0]
			pz += dir[1]
		}
		if t.validTreePos(px, py, pz) {
			if err := t.placeLogAt(px, py, pz); err != nil {
				return nil, err
			}
		}
		if i >= minHeightForLeaves {
			attachments = append(attachments, trunkAttachment{x: px, y: py, z: pz})
		}
		py++
	}
	dirLength := bendLengthProv.Sample(t.random)
	for i := 0; i <= dirLength; i++ {
		if t.validTreePos(px, py, pz) {
			if err := t.placeLogAt(px, py, pz); err != nil {
				return nil, err
			}
		}
		attachments = append(attachments, trunkAttachment{x: px, y: py, z: pz})
		px += dir[0]
		pz += dir[1]
	}
	t.attachments = attachments
	return attachments, nil
}

// placeUpwardsBranchingTrunk is UpwardsBranchingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeUpwardsBranchingTrunk(x, y, z int) ([]trunkAttachment, error) {
	extraBranchSteps, ok, err := t.config.TrunkPlacer.Provider("extra_branch_steps")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing extra_branch_steps")
	}
	extraBranchLength, ok, err := t.config.TrunkPlacer.Provider("extra_branch_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing extra_branch_length")
	}
	branchProb, ok := t.config.TrunkPlacer.Float("place_branch_per_log_probability")
	if !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing place_branch_per_log_probability")
	}
	rawGrowThrough, ok := t.config.TrunkPlacer.Fields["can_grow_through"]
	if !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing can_grow_through")
	}
	growThroughTbl, err := t.ensureTags().getBlockListOrTagTable(rawGrowThrough)
	if err != nil {
		return nil, err
	}

	attachments := t.attachments[:0]
	for heightPos := 0; heightPos < t.trunkHeight; heightPos++ {
		cy := y + heightPos
		placed, err := t.placeLogUpwardsBranchingTbl(x, cy, z, growThroughTbl)
		if err != nil {
			return nil, err
		}
		if placed && heightPos < t.trunkHeight-1 && t.random.NextFloat() < float32(branchProb) {
			branchDir := darkOakDirections[int(t.random.NextIntN(4))]
			branchLen := extraBranchLength.Sample(t.random)
			branchPos := max(0, branchLen-extraBranchLength.Sample(t.random)-1)
			branchSteps := extraBranchSteps.Sample(t.random)
			if err := t.placeUpwardsBranchTbl(x, cy, z, branchDir, branchPos, branchSteps, growThroughTbl, &attachments); err != nil {
				return nil, err
			}
		}
		if heightPos == t.trunkHeight-1 {
			attachments = append(attachments, trunkAttachment{x: x, y: cy + 1, z: z})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

func (t *treePlacer) placeUpwardsBranch(
	x, cy, z int,
	dir [2]int,
	branchPos, branchSteps int,
	growThroughList []string,
	attachments *[]trunkAttachment,
) error {
	tags := t.ensureTags()
	var tbl *[totalBlockStates]bool
	if len(growThroughList) > 0 {
		stateByIDOnce.Do(buildStateTable)
		t2 := new([totalBlockStates]bool)
		for _, entry := range growThroughList {
			if strings.HasPrefix(entry, "#") {
				if tagTbl := getBlockTagStateTable(tags.set, entry); tagTbl != nil {
					for id := 0; id < totalBlockStates; id++ {
						if tagTbl[id] {
							t2[id] = true
						}
					}
				}
			} else {
				for _, id := range idsByName[entry] {
					if int(id) < totalBlockStates {
						t2[id] = true
					}
				}
			}
		}
		tbl = t2
	}
	return t.placeUpwardsBranchTbl(x, cy, z, dir, branchPos, branchSteps, tbl, attachments)
}

func (t *treePlacer) placeUpwardsBranchTbl(
	x, cy, z int,
	dir [2]int,
	branchPos, branchSteps int,
	growThroughTbl *[totalBlockStates]bool,
	attachments *[]trunkAttachment,
) error {
	yPos := cy + branchPos
	xPos := x
	zPos := z
	for j := branchPos; j < t.trunkHeight && branchSteps > 0; j, branchSteps = j+1, branchSteps-1 {
		if j >= 1 {
			placementY := cy + j
			xPos += dir[0]
			zPos += dir[1]
			yPos = placementY
			placed, err := t.placeLogUpwardsBranchingTbl(xPos, placementY, zPos, growThroughTbl)
			if err != nil {
				return err
			}
			if placed {
				yPos = placementY + 1
			}
			*attachments = append(*attachments, trunkAttachment{
				x: xPos,
				y: placementY,
				z: zPos,
			})
		}
	}
	if yPos-cy > 1 {
		*attachments = append(*attachments,
			trunkAttachment{x: xPos, y: yPos, z: zPos},
			trunkAttachment{x: xPos, y: yPos - 2, z: zPos},
		)
	}
	return nil
}

func (t *treePlacer) placeLogUpwardsBranchingTbl(x, y, z int, growThroughTbl *[totalBlockStates]bool) (bool, error) {
	id := t.stateAt(x, y, z)
	tags := t.ensureTags()
	if !isAirState(id) && !(int(id) < totalBlockStates && (tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0 || (growThroughTbl != nil && growThroughTbl[id]))) {
		return false, nil
	}
	prov := t.trunkProv
	if prov == nil {
		var err error
		prov, err = tags.getCompiledStateProvider(t.config.TrunkProvider.Raw)
		if err != nil {
			return false, err
		}
		t.trunkProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	t.r.setBlock(x, y, z, state)
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return true, nil
}

type mangroveRootPlacerConfig struct {
	Type               string          `json:"type"`
	TrunkOffsetY       json.RawMessage `json:"trunk_offset_y"`
	RootProvider       json.RawMessage `json:"root_provider"`
	AboveRootPlacement *struct {
		AboveRootProvider        json.RawMessage `json:"above_root_provider"`
		AboveRootPlacementChance float32         `json:"above_root_placement_chance"`
	} `json:"above_root_placement"`
	MangroveRootPlacement struct {
		MaxRootWidth       int             `json:"max_root_width"`
		MaxRootLength      int             `json:"max_root_length"`
		MuddyRootsIn       json.RawMessage `json:"muddy_roots_in"`
		MuddyRootsProvider json.RawMessage `json:"muddy_roots_provider"`
		CanGrowThrough     json.RawMessage `json:"can_grow_through"`
		RandomSkewChance   float32         `json:"random_skew_chance"`
	} `json:"mangrove_root_placement"`
}

func (t *treePlacer) sampleTrunkOriginY(originY int) (int, error) {
	m, err := t.ensureTags().getMangroveRootPlacer(t.config.RootPlacer)
	if err != nil {
		return 0, err
	}
	if !m.hasTrunkOffset {
		return 0, fmt.Errorf("world: mangrove_root_placer missing trunk_offset_y")
	}
	return originY + m.trunkOffsetY.Sample(t.random), nil
}

func (t *treePlacer) placeMangroveRoots(origin worldgen.FeaturePosition, trunkOriginY int) (bool, error) {
	tags := t.ensureTags()
	m, err := tags.getMangroveRootPlacer(t.config.RootPlacer)
	if err != nil {
		return false, err
	}
	if m.fullCompileErr != nil {
		return false, m.fullCompileErr
	}
	canGrowThrough := m.canGrowThrough
	muddyRootsIn := m.muddyRootsIn
	rootProv := m.rootProv
	muddyProv := m.muddyProv
	hasAbove := m.hasAbove
	aboveProv := m.aboveProv

	canPlaceRoot := func(x, y, z int) bool {
		id := t.stateAt(x, y, z)
		if isAirState(id) {
			return true
		}
		return int(id) < totalBlockStates && (tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0 || (canGrowThrough != nil && canGrowThrough[id]))
	}

	for cy := origin.Y; cy < trunkOriginY; cy++ {
		if !canPlaceRoot(origin.X, cy, origin.Z) {
			return false, nil
		}
	}

	rootPositions := make([][3]int, 1, 32)
	rootPositions[0] = [3]int{origin.X, trunkOriginY - 1, origin.Z}
	trunkOrigin := [3]int{origin.X, trunkOriginY, origin.Z}
	maxLen := m.maxRootLength
	maxWidth := m.maxRootWidth
	skewChance := m.randomSkewChance

	var simulateRoots func(pos [3]int, dir [2]int, positions *[][3]int, layer int) bool
	simulateRoots = func(pos [3]int, dir [2]int, positions *[][3]int, layer int) bool {
		if layer == maxLen || len(*positions) > maxLen {
			return false
		}
		var potBuf [2][3]int
		nPot := t.potentialMangroveRootPositionsInto(pos, dir, trunkOrigin, maxWidth, skewChance, &potBuf)
		for i := 0; i < nPot; i++ {
			p := potBuf[i]
			if canPlaceRoot(p[0], p[1], p[2]) {
				*positions = append(*positions, p)
				if !simulateRoots(p, dir, positions, layer+1) {
					return false
				}
			}
		}
		return true
	}

	var positionsInDirBuf [32][3]int
	for _, dir := range darkOakDirections {
		startPos := [3]int{trunkOrigin[0] + dir[0], trunkOrigin[1], trunkOrigin[2] + dir[1]}
		positionsInDir := positionsInDirBuf[:0]
		if !simulateRoots(startPos, dir, &positionsInDir, 0) {
			return false, nil
		}
		rootPositions = append(rootPositions, positionsInDir...)
		rootPositions = append(rootPositions, startPos)
	}

	for _, pos := range rootPositions {
		px, py, pz := pos[0], pos[1], pos[2]
		existing := t.stateAt(px, py, pz)
		if muddyRootsIn != nil && int(existing) < totalBlockStates && muddyRootsIn[existing] {
			state, err := t.r.sampleCompiledStateProvider(t.set, muddyProv, t.random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
			if err != nil {
				return false, err
			}
			state = waterlogRootStateFromExisting(existing, state)
			t.r.setBlock(px, py, pz, state)
			t.placements = append(t.placements, treePlacement{x: px, y: py, z: pz, isRoot: true})
			continue
		}
		if !isAirState(existing) && !(int(existing) < totalBlockStates && (tags.tagFlags[existing]&(tfLeaf|tfReplaceableByTrees) != 0 || (canGrowThrough != nil && canGrowThrough[existing]))) {
			continue
		}
		state, err := t.r.sampleCompiledStateProvider(t.set, rootProv, t.random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
		if err != nil {
			return false, err
		}
		state = waterlogRootStateFromExisting(existing, state)
		t.r.setBlock(px, py, pz, state)
		t.placements = append(t.placements, treePlacement{x: px, y: py, z: pz, isRoot: true})
		if hasAbove {
			ax, ay, az := px, py+1, pz
			if t.random.NextFloat() < m.aboveChance {
				aboveExisting := t.stateAt(ax, ay, az)
				if isAirState(aboveExisting) {
					aboveState, err := t.r.sampleCompiledStateProvider(t.set, aboveProv, t.random, worldgen.FeaturePosition{X: ax, Y: ay, Z: az})
					if err != nil {
						return false, err
					}
					aboveState = waterlogRootStateFromExisting(aboveExisting, aboveState)
					t.r.setBlock(ax, ay, az, aboveState)
					t.placements = append(t.placements, treePlacement{x: ax, y: ay, z: az, isRoot: true})
				}
			}
		}
	}
	return true, nil
}

func (t *treePlacer) potentialMangroveRootPositionsInto(pos [3]int, prevDir [2]int, rootOrigin [3]int, maxRootWidth int, randomSkewChance float32, dst *[2][3]int) int {
	below := [3]int{pos[0], pos[1] - 1, pos[2]}
	nextTo := [3]int{pos[0] + prevDir[0], pos[1], pos[2] + prevDir[1]}
	width := abs(pos[0]-rootOrigin[0]) + abs(pos[1]-rootOrigin[1]) + abs(pos[2]-rootOrigin[2])
	if width > maxRootWidth-3 && width <= maxRootWidth {
		if t.random.NextFloat() < randomSkewChance {
			dst[0] = below
			dst[1] = [3]int{nextTo[0], nextTo[1] - 1, nextTo[2]}
			return 2
		}
		dst[0] = below
		return 1
	}
	if width > maxRootWidth {
		dst[0] = below
		return 1
	}
	if t.random.NextFloat() < randomSkewChance {
		dst[0] = below
		return 1
	}
	if t.random.NextBoolean() {
		dst[0] = nextTo
		return 1
	}
	dst[0] = below
	return 1
}

func waterlogRootStateFromExisting(existing, state uint16) uint16 {
	initTreeStaticTables()
	if int(state) < totalBlockStates && treeStaticFlags[state]&treeFlagHasWaterlogged != 0 {
		if wi := treeWaterlogIdx[state]; wi != 0 {
			if int(existing) < totalBlockStates && treeStaticFlags[existing]&treeFlagWaterFluid != 0 {
				return treeWaterlogVariants[wi-1][1]
			}
			return treeWaterlogVariants[wi-1][0]
		}
	}
	return state
}

func (t *treePlacer) waterlogRootState(x, y, z int, state uint16) uint16 {
	return waterlogRootStateFromExisting(t.stateAt(x, y, z), state)
}
