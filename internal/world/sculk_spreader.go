package world

import (
	"math"
	"math/rand"
	"sort"
	"strings"

	"regionio/internal/nbt"
)

// --- Vanilla 26.1.2 SculkSpreader$ChargeCursor Codec ---

// SculkChargeCursor mirrors `SculkSpreader.ChargeCursor` in 26.1.2.jar.
type SculkChargeCursor struct {
	X, Y, Z     int
	Charge      int
	DecayDelay  int
	UpdateDelay int
	HasFacings  bool
	Facings     []string
}

// Clone returns a deep copy of c.
func (c SculkChargeCursor) Clone() SculkChargeCursor {
	out := c
	if c.Facings != nil {
		out.Facings = append([]string(nil), c.Facings...)
	}
	return out
}

// NewSculkChargeCursor constructs a new `ChargeCursor(pos, charge)` with
// `decay_delay = 1, update_delay = 0, facings = null`.
func NewSculkChargeCursor(x, y, z, charge int) SculkChargeCursor {
	if charge < 0 {
		charge = 0
	} else if charge > SculkSpreaderMaxCharge {
		charge = SculkSpreaderMaxCharge
	}
	return SculkChargeCursor{
		X:           x,
		Y:           y,
		Z:           z,
		Charge:      charge,
		DecayDelay:  1,
		UpdateDelay: 0,
		HasFacings:  false,
	}
}

// BuildSculkSpreaderCursors splits `totalCharge` into `<= 1000`-charge cursors
// capped at `existingCount + added <= 32` (`SculkSpreader.addCursors`).
func BuildSculkSpreaderCursors(existing []SculkChargeCursor, x, y, z, totalCharge int) []SculkChargeCursor {
	out := make([]SculkChargeCursor, len(existing))
	for i := range existing {
		out[i] = existing[i].Clone()
	}
	for totalCharge > 0 && len(out) < SculkSpreaderMaxCursors {
		c := totalCharge
		if c > SculkSpreaderMaxCharge {
			c = SculkSpreaderMaxCharge
		}
		out = append(out, NewSculkChargeCursor(x, y, z, c))
		totalCharge -= c
	}
	return out
}

// ToNBT serializes c using vanilla `SculkSpreader.ChargeCursor.CODEC`.
func (c SculkChargeCursor) ToNBT() *nbt.Compound {
	charge := c.Charge
	if charge < 0 {
		charge = 0
	} else if charge > SculkSpreaderMaxCharge {
		charge = SculkSpreaderMaxCharge
	}
	decay := c.DecayDelay
	if decay < 0 {
		decay = 0
	} else if decay > 1 {
		decay = 1
	}
	upd := c.UpdateDelay
	if upd < 0 {
		upd = 0
	}
	comp := nbt.NewCompound().
		Set("pos", nbt.IntArray{int32(c.X), int32(c.Y), int32(c.Z)}).
		Set("charge", nbt.Int(charge)).
		Set("decay_delay", nbt.Int(decay)).
		Set("update_delay", nbt.Int(upd))
	if c.HasFacings {
		elemID := byte(nbt.TagEnd)
		var elems []nbt.Tag
		if len(c.Facings) > 0 {
			elemID = nbt.TagString
			elems = make([]nbt.Tag, 0, len(c.Facings))
			for _, f := range c.Facings {
				elems = append(elems, nbt.String(f))
			}
		}
		comp.Set("facings", nbt.List{ElemID: elemID, Elems: elems})
	}
	return comp
}

// SculkChargeCursorFromNBT decodes a `ChargeCursor` compound written by `ChargeCursor.CODEC`.
func SculkChargeCursorFromNBT(comp *nbt.Compound) (SculkChargeCursor, bool) {
	if comp == nil {
		return SculkChargeCursor{}, false
	}
	posArr, ok := nbtGetIntArray(comp, "pos")
	if !ok || len(posArr) != 3 {
		return SculkChargeCursor{}, false
	}
	cur := SculkChargeCursor{
		X:           int(posArr[0]),
		Y:           int(posArr[1]),
		Z:           int(posArr[2]),
		DecayDelay:  1,
		UpdateDelay: 0,
	}
	if t, ok := comp.Get("charge"); ok {
		if v, ok := t.(nbt.Int); ok {
			cur.Charge = int(v)
		}
	}
	if cur.Charge < 0 {
		cur.Charge = 0
	} else if cur.Charge > SculkSpreaderMaxCharge {
		cur.Charge = SculkSpreaderMaxCharge
	}
	if t, ok := comp.Get("decay_delay"); ok {
		if v, ok := t.(nbt.Int); ok {
			cur.DecayDelay = int(v)
		}
	}
	if cur.DecayDelay < 0 {
		cur.DecayDelay = 0
	} else if cur.DecayDelay > 1 {
		cur.DecayDelay = 1
	}
	if t, ok := comp.Get("update_delay"); ok {
		if v, ok := t.(nbt.Int); ok && int(v) >= 0 {
			cur.UpdateDelay = int(v)
		}
	}
	if fTag, ok := comp.Get("facings"); ok {
		if list, ok := fTag.(nbt.List); ok {
			cur.HasFacings = true
			seen := make(map[string]bool, len(list.Elems))
			for _, el := range list.Elems {
				if s, ok := el.(nbt.String); ok {
					seen[strings.ToLower(string(s))] = true
				}
			}
			for _, d := range allMultifaceDirs {
				if seen[d.name] {
					cur.Facings = append(cur.Facings, d.name)
				}
			}
		}
	}
	return cur, true
}

// --- Authentic 26.1.2 `SculkSpreader.createLevelSpreader()` Cursor Simulation ---

// canPlaceSculkGrowthStrict mirrors vanilla `SculkBlock.canPlaceGrowth`:
//   - `(x, y+1, z)` is air or `minecraft:water` (`Fluids.WATER`).
//   - At most 2 `minecraft:sculk_sensor` or `minecraft:sculk_shrieker` blocks in
//     `betweenClosed(pos.offset(-4, 0, -4), pos.offset(4, 2, 4))`.
func (c *Cache) canPlaceSculkGrowthStrict(x, y, z int) bool {
	if c == nil || y < c.minY() || y+1 >= c.maxY() {
		return false
	}
	above := c.GetBlock(x, y+1, z)
	if !isAirState(above) && !(isBlockNamed(above, "minecraft:water") && hasWaterFluid(above)) {
		return false
	}
	count := 0
	for dz := -4; dz <= 4; dz++ {
		for dy := 0; dy <= 2; dy++ {
			ny := y + dy
			if ny < c.minY() || ny >= c.maxY() {
				continue
			}
			for dx := -4; dx <= 4; dx++ {
				s := c.GetBlock(x+dx, ny, z+dz)
				if isBlockNamed(s, "minecraft:sculk_sensor") || isBlockNamed(s, "minecraft:sculk_shrieker") {
					count++
					if count > 2 {
						return false
					}
				}
			}
		}
	}
	return true
}

// CanPlaceSculkActivatorGrowthAt reports whether a `sculk_sensor` or
// `sculk_shrieker` can grow at `(x, y+1, z)` above the `minecraft:sculk` block
// at `(x, y, z)`.
func (c *Cache) CanPlaceSculkActivatorGrowthAt(x, y, z int) bool {
	if c == nil || y < c.minY() || y+1 >= c.maxY() {
		return false
	}
	above := c.GetBlock(x, y+1, z)
	if !isAirState(above) && !isStandaloneWaterSourceOrBubble(above) && !IsSculkVeinBlock(above) {
		return false
	}
	count := 0
	for dz := -4; dz <= 4; dz++ {
		for dy := 0; dy <= 2; dy++ {
			ny := y + dy
			if ny < c.minY() || ny >= c.maxY() {
				continue
			}
			for dx := -4; dx <= 4; dx++ {
				s := c.GetBlock(x+dx, ny, z+dz)
				if IsSculkSensorBlock(s) || IsSculkShriekerBlock(s) {
					count++
					if count > 2 {
						return false
					}
				}
			}
		}
	}
	return true
}

func (c *Cache) sculkVeinStateForPlacement(currentState uint16, x, y, z int, dir multifaceDir) (uint16, bool) {
	if y < c.minY() || y >= c.maxY() {
		return 0, false
	}
	ny := y + dir.dy
	if ny < c.minY() || ny >= c.maxY() {
		return 0, false
	}
	if IsSculkVeinBlock(currentState) && multifaceHasFace(currentState, dir.name) {
		return 0, false
	}
	neighborState := c.GetBlock(x+dir.dx, ny, z+dir.dz)
	if !canMultifaceAttachTo(neighborState) {
		return 0, false
	}
	props := map[string]string{
		"down":        "false",
		"up":          "false",
		"north":       "false",
		"south":       "false",
		"west":        "false",
		"east":        "false",
		"waterlogged": "false",
	}
	if IsSculkVeinBlock(currentState) {
		if existing, ok := stateByID(currentState); ok {
			for k, v := range existing.Properties {
				props[k] = v
			}
		}
	} else if hasWaterFluid(currentState) {
		props["waterlogged"] = "true"
	}
	props[dir.name] = "true"
	return nameToStateID("minecraft:sculk_vein", props)
}

func isSculkVeinReplaceableTarget(state uint16) bool {
	if isAirState(state) || IsSculkVeinBlock(state) || isBlockNamed(state, "minecraft:water") {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern", "minecraft:large_fern",
		"minecraft:dead_bush", "minecraft:vine", "minecraft:glow_lichen", "minecraft:resin_clump",
		"minecraft:seagrass", "minecraft:tall_seagrass", "minecraft:Snow", "minecraft:snow",
		"minecraft:crimson_roots", "minecraft:warped_roots", "minecraft:nether_sprouts",
		"minecraft:hanging_roots", "minecraft:leaf_litter", "minecraft:short_dry_grass", "minecraft:tall_dry_grass",
		"minecraft:bush", "minecraft:firefly_bush":
		if info.Name == "minecraft:snow" {
			return info.Properties["layers"] == "1"
		}
		return true
	}
	return false
}

func (c *Cache) sculkVeinStateCanBeReplaced(srcX, srcY, srcZ, dstX, dstY, dstZ int, face multifaceDir, targetState uint16) bool {
	if dstY < c.minY() || dstY >= c.maxY() {
		return false
	}
	supY := dstY + face.dy
	if supY < c.minY() || supY >= c.maxY() {
		return false
	}
	supportState := c.GetBlock(dstX+face.dx, supY, dstZ+face.dz)
	if IsSculkBlock(supportState) || IsSculkCatalystBlock(supportState) || IsMovingPistonBlock(supportState) {
		return false
	}
	if absInt(dstX-srcX)+absInt(dstY-srcY)+absInt(dstZ-srcZ) == 2 {
		opp := allMultifaceDirs[face.opposite]
		oy := srcY + opp.dy
		if oy >= c.minY() && oy < c.maxY() && isFaceSturdy(c.GetBlock(srcX+opp.dx, oy, srcZ+opp.dz)) {
			return false
		}
	}
	if _, _, isFluid := classifyFluidState(targetState); isFluid && !hasWaterFluid(targetState) {
		return false
	}
	if isBlockNamed(targetState, "minecraft:fire") || isBlockNamed(targetState, "minecraft:soul_fire") {
		return false
	}
	return isSculkVeinReplaceableTarget(targetState)
}

func (c *Cache) setSculkSpreadBlock(x, y, z int, newState uint16, res *BlockUpdateResult) bool {
	if y < c.minY() || y >= c.maxY() {
		return false
	}
	oldState := c.GetBlock(x, y, z)
	if oldState == newState {
		return false
	}
	if BlockStateAffectsLight(oldState, newState) {
		return c.setBlockRecorded(x, y, z, newState, res)
	}
	c.SetBlock(x, y, z, newState)
	res.appendChange(BlockPos{X: x, Y: y, Z: z}, oldState, newState, nil)
	c.notifyObserversOfChangeAt(x, y, z, oldState, newState)
	return true
}

func (c *Cache) sculkMultifaceSpreadFromFaceTowardDir(state uint16, x, y, z int, fromFace, spreadDir multifaceDir, sameSpaceOnly bool, res *BlockUpdateResult) bool {
	if spreadDir.axis == fromFace.axis {
		return false
	}
	isVein := IsSculkVeinBlock(state)
	if isVein && (!multifaceHasFace(state, fromFace.name) || multifaceHasFace(state, spreadDir.name)) {
		return false
	}
	candidates := [3]struct {
		x, y, z int
		face    multifaceDir
	}{
		{x, y, z, spreadDir},
		{x + spreadDir.dx, y + spreadDir.dy, z + spreadDir.dz, fromFace},
		{x + spreadDir.dx + fromFace.dx, y + spreadDir.dy + fromFace.dy, z + spreadDir.dz + fromFace.dz, allMultifaceDirs[spreadDir.opposite]},
	}
	limit := 3
	if sameSpaceOnly {
		limit = 1
	}
	for i := 0; i < limit; i++ {
		cand := candidates[i]
		if cand.y < c.minY() || cand.y >= c.maxY() {
			continue
		}
		targetState := c.GetBlock(cand.x, cand.y, cand.z)
		if !c.sculkVeinStateCanBeReplaced(x, y, z, cand.x, cand.y, cand.z, cand.face, targetState) {
			continue
		}
		placedState, ok := c.sculkVeinStateForPlacement(targetState, cand.x, cand.y, cand.z, cand.face)
		if !ok {
			continue
		}
		if c.setSculkSpreadBlock(cand.x, cand.y, cand.z, placedState, res) {
			return true
		}
	}
	return false
}

func (c *Cache) sculkMultifaceSpreadAll(state uint16, x, y, z int, sameSpaceOnly bool, res *BlockUpdateResult) int {
	spreadCount := 0
	isVein := IsSculkVeinBlock(state)
	for _, fromFace := range allMultifaceDirs {
		if isVein && !multifaceHasFace(state, fromFace.name) {
			continue
		}
		for _, spreadDir := range allMultifaceDirs {
			// Re-read state at (x,y,z) when SAME_POSITION mutates the vein in-place.
			cur := state
			if isVein || sameSpaceOnly {
				if latest := c.GetBlock(x, y, z); IsSculkVeinBlock(latest) {
					cur = latest
					isVein = true
				}
			}
			if c.sculkMultifaceSpreadFromFaceTowardDir(cur, x, y, z, fromFace, spreadDir, sameSpaceOnly, res) {
				spreadCount++
			}
		}
	}
	return spreadCount
}

func (c *Cache) sculkVeinRegrowAt(x, y, z int, state uint16, facings []string, res *BlockUpdateResult) bool {
	if y < c.minY() || y >= c.maxY() {
		return false
	}
	props := map[string]string{
		"down":        "false",
		"up":          "false",
		"north":       "false",
		"south":       "false",
		"west":        "false",
		"east":        "false",
		"waterlogged": boolToProp(hasWaterFluid(state)),
	}
	want := make(map[string]bool, len(facings))
	for _, f := range facings {
		want[f] = true
	}
	hasAny := false
	for _, dir := range allMultifaceDirs {
		if !want[dir.name] {
			continue
		}
		ny := y + dir.dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		if canMultifaceAttachTo(c.GetBlock(x+dir.dx, ny, z+dir.dz)) {
			props[dir.name] = "true"
			hasAny = true
		}
	}
	if !hasAny {
		return false
	}
	newState, ok := nameToStateID("minecraft:sculk_vein", props)
	if !ok {
		return false
	}
	return c.setSculkSpreadBlock(x, y, z, newState, res)
}

func (c *Cache) sculkVeinOnDischargedAt(x, y, z int, state uint16, res *BlockUpdateResult) {
	if !IsSculkVeinBlock(state) {
		return
	}
	existing, ok := stateByID(state)
	if !ok {
		return
	}
	props := make(map[string]string, len(existing.Properties))
	for k, v := range existing.Properties {
		props[k] = v
	}
	sculkState := SculkBlockState()
	anyFace := false
	for _, dir := range allMultifaceDirs {
		if props[dir.name] == "true" {
			ny := y + dir.dy
			if ny >= c.minY() && ny < c.maxY() && c.GetBlock(x+dir.dx, ny, z+dir.dz) == sculkState {
				props[dir.name] = "false"
			} else {
				anyFace = true
			}
		}
	}
	var nextState uint16
	if !anyFace {
		if props["waterlogged"] == "true" {
			nextState = StateWater
		} else {
			nextState = StateAir
		}
	} else if st, ok := nameToStateID("minecraft:sculk_vein", props); ok {
		nextState = st
	} else {
		return
	}
	if nextState != state {
		c.setSculkSpreadBlock(x, y, z, nextState, res)
	}
}

func (c *Cache) sculkVeinAttemptPlaceSculkAt(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) bool {
	state := c.GetBlock(x, y, z)
	sculkState := SculkBlockState()
	if sculkState == StateAir {
		return false
	}
	dirs := allMultifaceDirs
	for size := len(dirs); size > 1; size-- {
		pick := rng.Intn(size)
		dirs[size-1], dirs[pick] = dirs[pick], dirs[size-1]
	}
	for _, dir := range dirs {
		if !multifaceHasFace(state, dir.name) {
			continue
		}
		tx, ty, tz := x+dir.dx, y+dir.dy, z+dir.dz
		if ty < c.minY() || ty >= c.maxY() {
			continue
		}
		if !IsSculkReplaceableBlock(c.GetBlock(tx, ty, tz)) {
			continue
		}
		c.setSculkSpreadBlock(tx, ty, tz, sculkState, res)
		c.sculkMultifaceSpreadAll(sculkState, tx, ty, tz, false, res)
		opp := allMultifaceDirs[dir.opposite]
		for _, d := range allMultifaceDirs {
			if d.name == opp.name {
				continue
			}
			nx, ny, nz := tx+d.dx, ty+d.dy, tz+d.dz
			if ny < c.minY() || ny >= c.maxY() {
				continue
			}
			nState := c.GetBlock(nx, ny, nz)
			if IsSculkVeinBlock(nState) {
				c.sculkVeinOnDischargedAt(nx, ny, nz, nState, res)
			}
		}
		return true
	}
	return false
}

func (c *Cache) sculkBlockAttemptUseChargeAt(cursor *SculkChargeCursor, catX, catY, catZ int, rng *rand.Rand, res *BlockUpdateResult) int {
	charge := cursor.Charge
	if charge == 0 || rng.Intn(SculkSpreaderChargeDecayRate) != 0 {
		return charge
	}
	dx := cursor.X - catX
	dy := cursor.Y - catY
	dz := cursor.Z - catZ
	distSqr := dx*dx + dy*dy + dz*dz
	closer := distSqr < SculkSpreaderNoGrowthRadius*SculkSpreaderNoGrowthRadius
	if closer || !c.canPlaceSculkGrowthStrict(cursor.X, cursor.Y, cursor.Z) {
		if rng.Intn(SculkSpreaderAdditionalDecayRate) != 0 {
			return charge
		}
		if closer {
			return charge - 1
		}
		d := float32(math.Sqrt(float64(distSqr))) - float32(SculkSpreaderNoGrowthRadius)
		f5 := d * d
		denom := float32((SculkSpreaderMaxGrowthRateRadius - SculkSpreaderNoGrowthRadius) * (SculkSpreaderMaxGrowthRateRadius - SculkSpreaderNoGrowthRadius))
		f7 := f5 / denom
		if f7 > 1.0 {
			f7 = 1.0
		}
		penalty := int(float32(charge) * f7 * 0.5)
		if penalty < 1 {
			penalty = 1
		}
		return charge - penalty
	}
	if rng.Intn(SculkSpreaderGrowthSpawnCost) < charge {
		ax, ay, az := cursor.X, cursor.Y+1, cursor.Z
		wl := hasWaterFluid(c.GetBlock(ax, ay, az))
		var growthState uint16
		if rng.Intn(SculkSpreaderShriekerPlacementRate) == 0 {
			// Catalyst level spreader has isWorldGeneration=false -> can_summon=false!
			growthState = SculkShriekerBlockState(false, false, wl)
			if growthState != StateAir && c.setBlockRecorded(ax, ay, az, growthState, res) {
				c.SetWorldSculkShriekerState(WorldSculkShriekerState{
					X: ax, Y: ay, Z: az, Listener: NewVibrationSystemData(),
				})
			}
		} else {
			growthState = SculkSensorBlockState(SculkSensorPhaseInactive, 0, wl)
			if growthState != StateAir && c.setBlockRecorded(ax, ay, az, growthState, res) {
				c.SetWorldSculkSensorState(WorldSculkSensorState{
					X: ax, Y: ay, Z: az, Calibrated: false, Listener: NewVibrationSystemData(),
				})
			}
		}
	}
	if charge <= SculkSpreaderGrowthSpawnCost {
		return 0
	}
	return charge - SculkSpreaderGrowthSpawnCost
}

func (c *Cache) sculkMovementUnobstructedAt(x, y, z, tx, ty, tz int) bool {
	dx, dy, dz := tx-x, ty-y, tz-z
	if absInt(dx)+absInt(dy)+absInt(dz) == 1 {
		return true
	}
	var steps [2][3]int
	idx := 0
	if dx != 0 {
		steps[idx] = [3]int{dx, 0, 0}
		idx++
	}
	if dy != 0 {
		steps[idx] = [3]int{0, dy, 0}
		idx++
	}
	if dz != 0 && idx < 2 {
		steps[idx] = [3]int{0, 0, dz}
		idx++
	}
	isUnobstructedStep := func(s [3]int) bool {
		ny := y + s[1]
		if ny < c.minY() || ny >= c.maxY() {
			return false
		}
		return !isFaceSturdy(c.GetBlock(x+s[0], ny, z+s[2]))
	}
	return isUnobstructedStep(steps[0]) || isUnobstructedStep(steps[1])
}

func (c *Cache) sculkVeinHasSubstrateAccessAt(x, y, z int, state uint16) bool {
	if !IsSculkVeinBlock(state) {
		return false
	}
	for _, dir := range allMultifaceDirs {
		if !multifaceHasFace(state, dir.name) {
			continue
		}
		ny := y + dir.dy
		if ny >= c.minY() && ny < c.maxY() && IsSculkReplaceableBlock(c.GetBlock(x+dir.dx, ny, z+dir.dz)) {
			return true
		}
	}
	return false
}

func (c *Cache) sculkValidMovementPosAt(x, y, z int, rng *rand.Rand) (int, int, int, bool) {
	neighbours := sculkNonCornerNeighbours
	for size := len(neighbours); size > 1; size-- {
		pick := rng.Intn(size)
		neighbours[size-1], neighbours[pick] = neighbours[pick], neighbours[size-1]
	}
	var fx, fy, fz int
	found := false
	for _, off := range neighbours {
		cx, cy, cz := x+off[0], y+off[1], z+off[2]
		if cy < c.minY() || cy >= c.maxY() {
			continue
		}
		candState := c.GetBlock(cx, cy, cz)
		if isSculkBehaviourBlock(candState) && c.sculkMovementUnobstructedAt(x, y, z, cx, cy, cz) {
			fx, fy, fz = cx, cy, cz
			found = true
			if c.sculkVeinHasSubstrateAccessAt(cx, cy, cz, candState) {
				break
			}
		}
	}
	return fx, fy, fz, found
}

func sculkAvailableFaceNames(state uint16) []string {
	if !IsSculkVeinBlock(state) {
		return nil
	}
	var out []string
	for _, dir := range allMultifaceDirs {
		if multifaceHasFace(state, dir.name) {
			out = append(out, dir.name)
		}
	}
	return out
}

func (c *Cache) updateSingleSculkCursorAt(cursor *SculkChargeCursor, catX, catY, catZ int, rng *rand.Rand, res *BlockUpdateResult) {
	if cursor.Charge <= 0 {
		return
	}
	if cursor.UpdateDelay > 0 {
		cursor.UpdateDelay--
		return
	}
	if cursor.Y < c.minY() || cursor.Y >= c.maxY() {
		cursor.Charge = 0
		return
	}

	state := c.GetBlock(cursor.X, cursor.Y, cursor.Z)
	blockName := blockNameOfState(state)

	// 1. SculkBehaviour.attemptSpreadVein (spreadVeins=true in SculkCatalystBlockEntity.serverTick).
	var spreadOK bool
	if isSculkBehaviourName(blockName) {
		spreadOK = c.sculkMultifaceSpreadAll(state, cursor.X, cursor.Y, cursor.Z, false, res) > 0
	} else if !cursor.HasFacings {
		curState := c.GetBlock(cursor.X, cursor.Y, cursor.Z)
		spreadOK = c.sculkMultifaceSpreadAll(curState, cursor.X, cursor.Y, cursor.Z, true, res) > 0
	} else if len(cursor.Facings) > 0 {
		if isAirState(state) || hasWaterFluid(state) {
			spreadOK = c.sculkVeinRegrowAt(cursor.X, cursor.Y, cursor.Z, state, cursor.Facings, res)
		}
	} else {
		spreadOK = c.sculkMultifaceSpreadAll(state, cursor.X, cursor.Y, cursor.Z, false, res) > 0
	}
	if spreadOK && blockName != "minecraft:sculk" {
		state = c.GetBlock(cursor.X, cursor.Y, cursor.Z)
		blockName = blockNameOfState(state)
	}

	// 2. SculkBehaviour.attemptUseCharge.
	switch blockName {
	case "minecraft:sculk":
		cursor.Charge = c.sculkBlockAttemptUseChargeAt(cursor, catX, catY, catZ, rng, res)
	case "minecraft:sculk_vein":
		if c.sculkVeinAttemptPlaceSculkAt(cursor.X, cursor.Y, cursor.Z, rng, res) {
			cursor.Charge--
		} else if rng.Intn(SculkSpreaderChargeDecayRate) == 0 {
			cursor.Charge = int(math.Floor(float64(float32(cursor.Charge) * 0.5)))
		}
	default:
		if cursor.DecayDelay <= 0 {
			cursor.Charge = 0
		}
	}

	if cursor.Charge <= 0 {
		if blockName == "minecraft:sculk_vein" {
			c.sculkVeinOnDischargedAt(cursor.X, cursor.Y, cursor.Z, c.GetBlock(cursor.X, cursor.Y, cursor.Z), res)
		}
		return
	}

	// 3. Move cursor to an adjacent SculkBehaviour block (preferring sculk_vein with substrate access).
	if nx, ny, nz, ok := c.sculkValidMovementPosAt(cursor.X, cursor.Y, cursor.Z, rng); ok {
		if blockName == "minecraft:sculk_vein" {
			c.sculkVeinOnDischargedAt(cursor.X, cursor.Y, cursor.Z, c.GetBlock(cursor.X, cursor.Y, cursor.Z), res)
		}
		cursor.X, cursor.Y, cursor.Z = nx, ny, nz
		state = c.GetBlock(nx, ny, nz)
	}

	if isSculkBehaviourBlock(state) {
		cursor.HasFacings = true
		cursor.Facings = sculkAvailableFaceNames(state)
	}
	// Note: in ChargeCursor.update bytecode (offsets 292-315), `behaviour` (slot 7) is the
	// behaviour prior to movement, so updateDecayDelay uses `blockName`!
	if isSculkBehaviourName(blockName) {
		cursor.DecayDelay = 1
	} else if cursor.DecayDelay > 0 {
		cursor.DecayDelay--
	} else {
		cursor.DecayDelay = 0
	}
	cursor.UpdateDelay = 1
}

// UpdateSculkCatalystCursorsAt advances `cursors` by 1 server tick at catalyst
// position `(catX, catY, catZ)` on c, matching `SculkSpreader.updateCursors` in
// `26.1.2.jar` (`isWorldGeneration = false`, including co-located cursor merging
// up to `MAX_CHARGE = 1000`).
func (c *Cache) UpdateSculkCatalystCursorsAt(catX, catY, catZ int, cursors []SculkChargeCursor, rng *rand.Rand) ([]SculkChargeCursor, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || len(cursors) == 0 {
		return nil, res
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(int64(catX)*341873128712 + int64(catZ)*132897987541 + int64(catY)))
	}
	survivors := make([]SculkChargeCursor, 0, len(cursors))
	idxByPos := make(map[BlockPos]int, len(cursors))

	for i := range cursors {
		cur := cursors[i].Clone()
		chessboard := maxInt(absInt(cur.X-catX), maxInt(absInt(cur.Y-catY), absInt(cur.Z-catZ)))
		if chessboard > SculkSpreaderMaxCursorDistance {
			continue
		}
		c.updateSingleSculkCursorAt(&cur, catX, catY, catZ, rng, &res)
		if cur.Charge <= 0 {
			continue
		}
		pos := BlockPos{X: cur.X, Y: cur.Y, Z: cur.Z}
		if existingIdx, exists := idxByPos[pos]; !exists {
			idxByPos[pos] = len(survivors)
			survivors = append(survivors, cur)
		} else if cur.Charge+survivors[existingIdx].Charge <= SculkSpreaderMaxCharge {
			// ChargeCursor.mergeWith: merge charge and min(updateDelay).
			survivors[existingIdx].Charge += cur.Charge
			if cur.UpdateDelay < survivors[existingIdx].UpdateDelay {
				survivors[existingIdx].UpdateDelay = cur.UpdateDelay
			}
		} else {
			if cur.Charge < survivors[existingIdx].Charge {
				idxByPos[pos] = len(survivors)
			}
			survivors = append(survivors, cur)
		}
	}
	return survivors, res
}

// DischargeSculkVeinFacesAround removes any `minecraft:sculk_vein` face attached
// to `minecraft:sculk` around (x, y, z), matching `SculkVeinBlock.onDischarged`.
func (c *Cache) DischargeSculkVeinFacesAround(x, y, z int, res *BlockUpdateResult) {
	if c == nil {
		return
	}
	sculkState := SculkBlockState()
	faceChecks := [6]struct {
		dx, dy, dz int
		faceToThis string
	}{
		{0, 1, 0, "down"},
		{0, -1, 0, "up"},
		{0, 0, 1, "north"},
		{0, 0, -1, "south"},
		{-1, 0, 0, "east"},
		{1, 0, 0, "west"},
	}
	for _, fc := range faceChecks {
		vx, vy, vz := x+fc.dx, y+fc.dy, z+fc.dz
		if vy < c.minY() || vy >= c.maxY() {
			continue
		}
		vState := c.GetBlock(vx, vy, vz)
		if !IsSculkVeinBlock(vState) {
			continue
		}
		info, ok := stateByID(vState)
		if !ok {
			continue
		}
		props := info.Properties
		if props[fc.faceToThis] != "true" {
			continue
		}
		down := props["down"] == "true" && (vy <= c.minY() || c.GetBlock(vx, vy-1, vz) != sculkState)
		up := props["up"] == "true" && (vy+1 >= c.maxY() || c.GetBlock(vx, vy+1, vz) != sculkState)
		north := props["north"] == "true" && c.GetBlock(vx, vy, vz-1) != sculkState
		south := props["south"] == "true" && c.GetBlock(vx, vy, vz+1) != sculkState
		east := props["east"] == "true" && c.GetBlock(vx+1, vy, vz) != sculkState
		west := props["west"] == "true" && c.GetBlock(vx-1, vy, vz) != sculkState
		wl := props["waterlogged"] == "true"

		nextVein := SculkVeinBlockState(down, up, north, south, east, west, wl)
		if nextVein != vState {
			c.setBlockRecorded(vx, vy, vz, nextVein, res)
		}
	}
}

func (c *Cache) isExposedToAirWaterOrVein(x, y, z int) bool {
	for _, off := range sixNeighborOffsets {
		ny := y + off[1]
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		st := c.GetBlock(x+off[0], ny, z+off[2])
		if isAirState(st) || hasWaterFluid(st) || IsSculkVeinBlock(st) {
			return true
		}
	}
	return false
}

func (c *Cache) placeSculkVeinsAroundConverted(sx, sy, sz int, res *BlockUpdateResult) {
	sculkState := SculkBlockState()
	horiz := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	for _, off := range horiz {
		nx, nz := sx+off[0], sz+off[1]
		base := c.GetBlock(nx, sy, nz)
		if base == StateAir || base == sculkState || !IsSculkReplaceableBlock(base) {
			continue
		}
		vy := sy + 1
		if vy >= c.maxY() {
			continue
		}
		above := c.GetBlock(nx, vy, nz)
		var wl bool
		if isAirState(above) {
			wl = false
		} else if isStandaloneWaterSourceOrBubble(above) {
			wl = true
		} else if IsSculkVeinBlock(above) {
			wl = IsWaterlogged(above)
		} else {
			continue
		}
		down := true
		up := vy+1 < c.maxY() && IsSculkReplaceableBlock(c.GetBlock(nx, vy+1, nz))
		north := IsSculkReplaceableBlock(c.GetBlock(nx, vy, nz-1))
		south := IsSculkReplaceableBlock(c.GetBlock(nx, vy, nz+1))
		east := IsSculkReplaceableBlock(c.GetBlock(nx+1, vy, nz))
		west := IsSculkReplaceableBlock(c.GetBlock(nx-1, vy, nz))

		veinState := SculkVeinBlockState(down, up, north, south, east, west, wl)
		if IsSculkVeinBlock(above) {
			if merged, ok := MergeMultifaceStates(above, veinState); ok {
				veinState = merged
			}
		}
		if veinState != StateAir && veinState != above {
			c.setBlockRecorded(nx, vy, nz, veinState, res)
		}
	}
}

// SpreadSculkCatalystCharge synchronously spreads `minecraft:sculk`, `minecraft:sculk_vein`,
// and (when `charge >= 10`) `sculk_sensor` / `sculk_shrieker[can_summon=false]` around
// `(originX, originY, originZ)` on c (standalone world helper).
func (c *Cache) SpreadSculkCatalystCharge(originX, originY, originZ, charge int, rng *rand.Rand) (convertedCount int, res BlockUpdateResult) {
	if c == nil || charge <= 0 {
		return 0, res
	}
	sculkState := SculkBlockState()
	if sculkState == StateAir {
		return 0, res
	}

	type candidate struct {
		x, y, z int
		dist2   int
	}
	maxRadius := 4
	if charge >= 20 {
		maxRadius = 6
	}
	var candidates []candidate
	for dy := -3; dy <= 2; dy++ {
		y := originY + dy
		if y <= c.minY() || y+1 >= c.maxY() {
			continue
		}
		for dz := -maxRadius; dz <= maxRadius; dz++ {
			for dx := -maxRadius; dx <= maxRadius; dx++ {
				x, z := originX+dx, originZ+dz
				cur := c.GetBlock(x, y, z)
				if !IsSculkReplaceableBlock(cur) {
					continue
				}
				if !c.isExposedToAirWaterOrVein(x, y, z) {
					continue
				}
				d2 := dx*dx + dy*dy + dz*dz
				candidates = append(candidates, candidate{x: x, y: y, z: z, dist2: d2})
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].dist2 != candidates[j].dist2 {
			return candidates[i].dist2 < candidates[j].dist2
		}
		if candidates[i].y != candidates[j].y {
			return candidates[i].y > candidates[j].y
		}
		if candidates[i].z != candidates[j].z {
			return candidates[i].z < candidates[j].z
		}
		return candidates[i].x < candidates[j].x
	})

	maxBlocks := charge
	if maxBlocks > len(candidates) {
		maxBlocks = len(candidates)
	}
	converted := make([][3]int, 0, maxBlocks)
	for i := 0; i < maxBlocks; i++ {
		cand := candidates[i]
		c.setBlockRecorded(cand.x, cand.y, cand.z, sculkState, &res)
		c.DischargeSculkVeinFacesAround(cand.x, cand.y, cand.z, &res)
		converted = append(converted, [3]int{cand.x, cand.y, cand.z})
	}

	for _, pos := range converted {
		c.placeSculkVeinsAroundConverted(pos[0], pos[1], pos[2], &res)
	}

	if charge >= SculkActivatorChargeThreshold && len(converted) > 0 {
		shouldGrow := rng == nil || rng.Float32() < 0.25
		if shouldGrow {
			for i := len(converted) - 1; i >= 0; i-- {
				base := converted[i]
				if !c.CanPlaceSculkActivatorGrowthAt(base[0], base[1], base[2]) {
					continue
				}
				tx, ty, tz := base[0], base[1]+1, base[2]
				above := c.GetBlock(tx, ty, tz)
				wl := isStandaloneWaterSourceOrBubble(above) || IsWaterlogged(above)

				growShrieker := false
				if rng != nil {
					growShrieker = rng.Intn(SculkSpreaderShriekerPlacementRate) == 0
				} else if charge >= 50 {
					growShrieker = true
				}
				var activatorState uint16
				if growShrieker {
					activatorState = SculkShriekerBlockState(false, false, wl)
				} else {
					activatorState = SculkSensorBlockState(SculkSensorPhaseInactive, 0, wl)
				}
				if activatorState != StateAir {
					c.setBlockRecorded(tx, ty, tz, activatorState, &res)
				}
				break
			}
		}
	}

	return len(converted), res
}
