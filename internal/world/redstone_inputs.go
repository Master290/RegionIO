// Redstone input switches and detectors: levers, buttons, pressure plates,
// tripwire strings and hooks, and trapped chests with double-chest pairing.

package world

import (
	"strconv"
	"strings"
	"sync"
)

// SetPressurePlateEntityCounter registers an optional callback used when a
// pressure plate's scheduled release tick fires to check how many entities still
// occupy (x, y, z). When unset (or when the callback returns 0), the pressure
// plate releases to its unpowered state once its timer expires.
func (c *Cache) SetPressurePlateEntityCounter(fn func(x, y, z int) int) {
	if fn == nil {
		pressurePlateCounters.Delete(c)
		return
	}
	pressurePlateCounters.Store(c, fn)
}

func (c *Cache) countEntitiesOnPlate(x, y, z int) int {
	if v, ok := pressurePlateCounters.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) int); ok && fn != nil {
			return fn(x, y, z)
		}
	}
	return 0
}

// SetButtonProjectileCheck registers an optional callback used when a wooden /
// projectile-sensitive button's scheduled release tick fires to check whether an
// arrow or trident still intersects the button at (x, y, z). While true, the
// button stays powered and re-schedules its release check.
func (c *Cache) SetButtonProjectileCheck(fn func(x, y, z int) bool) {
	if fn == nil {
		buttonProjectileChecks.Delete(c)
		return
	}
	buttonProjectileChecks.Store(c, fn)
}

func (c *Cache) hasProjectileInButton(x, y, z int) bool {
	if v, ok := buttonProjectileChecks.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) bool); ok && fn != nil {
			return fn(x, y, z)
		}
	}
	return false
}

// ButtonTickDelay returns the pulse duration in game ticks for a button state
// (20 ticks for stone/polished_blackstone buttons, 30 ticks for wooden/nether/bamboo buttons).
func ButtonTickDelay(state uint16) int {
	info, ok := stateByID(state)
	if !ok {
		return StoneButtonTickDelay
	}
	switch info.Name {
	case "minecraft:stone_button", "minecraft:polished_blackstone_button":
		return StoneButtonTickDelay
	default:
		return WoodButtonTickDelay
	}
}

// IsProjectileSensitiveButton reports whether state is a wooden, bamboo, or
// nether button that can be activated and held down by arrows / tridents
// (stone and polished_blackstone buttons ignore projectiles).
func IsProjectileSensitiveButton(state uint16) bool {
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_button") {
		return false
	}
	switch info.Name {
	case "minecraft:stone_button", "minecraft:polished_blackstone_button":
		return false
	default:
		return true
	}
}

// IsMobOnlyPressurePlate reports whether state is a stone or polished_blackstone
// pressure plate, which in vanilla only activates for living entities / players /
// armor stands (ignoring dropped items and arrows), whereas wooden and weighted
// pressure plates count all entities including dropped items.
func IsMobOnlyPressurePlate(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:stone_pressure_plate", "minecraft:polished_blackstone_pressure_plate":
		return true
	default:
		return false
	}
}

// ToggleLever flips the "powered" state of a minecraft:lever at (x, y, z) and
// propagates redstone power to connected dust and mechanisms.
func (c *Cache) ToggleLever(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:lever" {
		return false, res
	}
	nextPowered := "true"
	if info.Properties["powered"] == "true" {
		nextPowered = "false"
	}
	nextState, ok := withStateProperty(state, "powered", nextPowered)
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
		return true, res
	}
	return false, res
}

// PressButton activates a stone or wooden button at (x, y, z), setting
// powered="true", propagating redstone power, and scheduling an automatic
// release after 20 ticks (stone/blackstone) or 30 ticks (wooden/bamboo/nether).
func (c *Cache) PressButton(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_button") {
		return false, res
	}
	delay := ButtonTickDelay(state)
	if info.Properties["powered"] == "true" {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, delay)
		return true, res
	}
	nextState, ok := withStateProperty(state, "powered", "true")
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, delay)
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
		return true, res
	}
	return false, res
}

// HitButtonWithProjectile activates a projectile-sensitive (wooden/bamboo/nether)
// button at (x, y, z) when struck by an arrow or trident. Stone and polished
// blackstone buttons ignore projectiles and return (false, empty).
func (c *Cache) HitButtonWithProjectile(x, y, z int) (bool, BlockUpdateResult) {
	if c == nil || !c.inYBounds(y) {
		return false, BlockUpdateResult{}
	}
	state := c.GetBlock(x, y, z)
	if !IsProjectileSensitiveButton(state) {
		return false, BlockUpdateResult{}
	}
	return c.PressButton(x, y, z)
}

// UpdatePressurePlateEntities updates the pressure plate at (x, y, z) for the
// given number of entities standing on it:
//   - stone and wooden pressure plates set powered="true" when entityCount > 0
//     and powered="false" when entityCount <= 0.
//   - light_weighted_pressure_plate sets power = min(15, entityCount).
//   - heavy_weighted_pressure_plate sets power = min(15, ceil(entityCount / 10)).
//
// When activated, a 20-tick release check is scheduled automatically.
func (c *Cache) UpdatePressurePlateEntities(x, y, z, entityCount int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_pressure_plate") {
		return false, res
	}
	if entityCount < 0 {
		entityCount = 0
	}

	var nextState uint16
	switch info.Name {
	case "minecraft:light_weighted_pressure_plate":
		p := clampPower(entityCount)
		nextState, ok = withStateProperty(state, "power", strconv.Itoa(p))
	case "minecraft:heavy_weighted_pressure_plate":
		p := 0
		if entityCount > 0 {
			p = clampPower((entityCount + 9) / 10)
		}
		nextState, ok = withStateProperty(state, "power", strconv.Itoa(p))
	default:
		want := "false"
		if entityCount > 0 {
			want = "true"
		}
		nextState, ok = withStateProperty(state, "powered", want)
	}
	if !ok {
		return false, res
	}
	if entityCount > 0 {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, PressurePlateTickDelay)
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
	}
	return true, res
}

// StepOnPressurePlate is a convenience wrapper around UpdatePressurePlateEntities.
func (c *Cache) StepOnPressurePlate(x, y, z, entityCount int) (bool, BlockUpdateResult) {
	return c.UpdatePressurePlateEntities(x, y, z, entityCount)
}

// TripwireEntityCheckFunc reports whether at least one non-spectator entity
// capable of triggering tripwire currently intersects the tripwire block at (x, y, z).
type TripwireEntityCheckFunc func(x, y, z int) bool

var (
	tripwireEntityMu    sync.RWMutex
	tripwireEntityCheck TripwireEntityCheckFunc
)

// SetTripwireEntityCheck registers an optional callback used when a tripwire's
// scheduled tick re-evaluates whether entities are still standing on it.
func (c *Cache) SetTripwireEntityCheck(fn TripwireEntityCheckFunc) {
	if c != nil {
		if fn == nil {
			tripwireEntityChecks.Delete(c)
		} else {
			tripwireEntityChecks.Store(c, fn)
		}
	}
	tripwireEntityMu.Lock()
	tripwireEntityCheck = fn
	tripwireEntityMu.Unlock()
}

func (c *Cache) hasEntityOnTripwire(x, y, z int) bool {
	if c != nil {
		if v, ok := tripwireEntityChecks.Load(c); ok && v != nil {
			if fn, ok := v.(TripwireEntityCheckFunc); ok && fn != nil {
				return fn(x, y, z)
			}
		}
	}
	tripwireEntityMu.RLock()
	fn := tripwireEntityCheck
	tripwireEntityMu.RUnlock()
	if fn != nil {
		return fn(x, y, z)
	}
	return false
}

func (c *Cache) updateTripwireHorizontalConnections(x, y, z int, res *BlockUpdateResult) {
	if !c.inYBounds(y) {
		return
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		return
	}
	cur := state
	for _, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		nState := c.GetBlock(nx, y, nz)
		nInfo, nOK := stateByID(nState)
		connected := false
		if nOK {
			if nInfo.Name == "minecraft:tripwire" {
				connected = true
			} else if nInfo.Name == "minecraft:tripwire_hook" && nInfo.Properties["facing"] == d.opposite {
				connected = true
			}
		}
		want := "false"
		if connected {
			want = "true"
		}
		if nextSt, ok := withStateProperty(cur, d.name, want); ok {
			cur = nextSt
		}
	}
	if cur != state {
		c.setBlockRecorded(x, y, z, cur, res)
	}
}

func (c *Cache) recalculateTripwireLineFromHook(hx, hy, hz int, forcePulse bool, res *BlockUpdateResult) {
	if !c.inYBounds(hy) {
		return
	}
	hookState := c.GetBlock(hx, hy, hz)
	hookInfo, ok := stateByID(hookState)
	if !ok || hookInfo.Name != "minecraft:tripwire_hook" {
		return
	}
	facing := hookInfo.Properties["facing"]
	dx, dz := 0, 0
	for _, d := range cardinalDirs {
		if d.name == facing {
			dx, dz = d.dx, d.dz
			break
		}
	}
	if dx == 0 && dz == 0 {
		return
	}
	oppFacing := oppositeDirection(facing)

	var wirePositions []BlockPos
	var partnerPos *BlockPos
	var partnerState uint16
	linePowered := forcePulse

	for dist := 1; dist <= MaxTripwireDistance; dist++ {
		wx, wz := hx+dx*dist, hz+dz*dist
		st := c.GetBlock(wx, hy, wz)
		info, ok := stateByID(st)
		if !ok {
			break
		}
		if info.Name == "minecraft:tripwire_hook" {
			if info.Properties["facing"] == oppFacing && dist >= 2 {
				pos := BlockPos{X: wx, Y: hy, Z: wz}
				partnerPos = &pos
				partnerState = st
			}
			break
		}
		if info.Name == "minecraft:tripwire" {
			wirePositions = append(wirePositions, BlockPos{X: wx, Y: hy, Z: wz})
			if info.Properties["disarmed"] != "true" && info.Properties["powered"] == "true" {
				linePowered = true
			}
			continue
		}
		break
	}

	nextAttached := partnerPos != nil
	nextPowered := (nextAttached && linePowered) || (forcePulse && hookInfo.Properties["attached"] == "true")
	if forcePulse {
		nextAttached = false
	}

	attachedStr := "false"
	if nextAttached {
		attachedStr = "true"
	}
	poweredStr := "false"
	if nextPowered {
		poweredStr = "true"
	}

	applyHookState := func(x, y, z int, origState uint16) {
		cur := origState
		if s1, ok := withStateProperty(cur, "attached", attachedStr); ok {
			cur = s1
		}
		if s2, ok := withStateProperty(cur, "powered", poweredStr); ok {
			cur = s2
		}
		if cur != origState {
			if c.setBlockRecorded(x, y, z, cur, res) {
				c.propagateRedstoneAround(x, y, z, origState, cur, res)
			}
		}
		if nextPowered {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
		}
	}

	applyHookState(hx, hy, hz, hookState)
	if partnerPos != nil {
		applyHookState(partnerPos.X, partnerPos.Y, partnerPos.Z, partnerState)
	}

	for _, wp := range wirePositions {
		wSt := c.GetBlock(wp.X, wp.Y, wp.Z)
		if !isBlockNamed(wSt, "minecraft:tripwire") {
			continue
		}
		if nextW, ok := withStateProperty(wSt, "attached", attachedStr); ok && nextW != wSt {
			c.setBlockRecorded(wp.X, wp.Y, wp.Z, nextW, res)
		}
		c.updateTripwireHorizontalConnections(wp.X, wp.Y, wp.Z, res)
	}
}

func (c *Cache) recalculateTripwireAround(x, y, z int, oldState, newState uint16, res *BlockUpdateResult) {
	if c == nil || !c.inYBounds(y) {
		return
	}
	oldInfo, oldOK := stateByID(oldState)
	newInfo, newOK := stateByID(newState)
	wasTripwire := oldOK && (oldInfo.Name == "minecraft:tripwire" || oldInfo.Name == "minecraft:tripwire_hook")
	isTripwire := newOK && (newInfo.Name == "minecraft:tripwire" || newInfo.Name == "minecraft:tripwire_hook")
	if !wasTripwire && !isTripwire {
		return
	}

	if newOK && newInfo.Name == "minecraft:tripwire" {
		c.updateTripwireHorizontalConnections(x, y, z, res)
	}
	for _, d := range cardinalDirs {
		c.updateTripwireHorizontalConnections(x+d.dx, y, z+d.dz, res)
	}

	// Check if an attached, non-disarmed tripwire was broken without shears.
	forcePulse := oldOK && oldInfo.Name == "minecraft:tripwire" &&
		(!newOK || newInfo.Name != "minecraft:tripwire") &&
		oldInfo.Properties["attached"] == "true" &&
		oldInfo.Properties["disarmed"] != "true"

	if newOK && newInfo.Name == "minecraft:tripwire_hook" {
		c.recalculateTripwireLineFromHook(x, y, z, false, res)
	}
	if oldOK && oldInfo.Name == "minecraft:tripwire_hook" && (!newOK || newInfo.Name != "minecraft:tripwire_hook") {
		facing := oldInfo.Properties["facing"]
		for _, d := range cardinalDirs {
			if d.name == facing {
				for dist := 1; dist <= MaxTripwireDistance; dist++ {
					wx, wz := x+d.dx*dist, z+d.dz*dist
					st := c.GetBlock(wx, y, wz)
					info, ok := stateByID(st)
					if !ok {
						break
					}
					if info.Name == "minecraft:tripwire" {
						if nextW, ok := withStateProperty(st, "attached", "false"); ok && nextW != st {
							c.setBlockRecorded(wx, y, wz, nextW, res)
						}
						c.updateTripwireHorizontalConnections(wx, y, wz, res)
						continue
					}
					if info.Name == "minecraft:tripwire_hook" && info.Properties["facing"] == d.opposite {
						c.recalculateTripwireLineFromHook(wx, y, wz, false, res)
					}
					break
				}
			}
		}
	}

	// Scan in all 4 cardinal directions up to MaxTripwireDistance for hooks facing toward (x, y, z).
	for _, d := range cardinalDirs {
		for dist := 1; dist <= MaxTripwireDistance; dist++ {
			hx, hz := x+d.dx*dist, z+d.dz*dist
			st := c.GetBlock(hx, y, hz)
			info, ok := stateByID(st)
			if !ok {
				break
			}
			if info.Name == "minecraft:tripwire_hook" {
				if info.Properties["facing"] == d.opposite {
					c.recalculateTripwireLineFromHook(hx, y, hz, forcePulse, res)
				}
				break
			}
			if info.Name != "minecraft:tripwire" {
				break
			}
		}
	}
}

// StepOnTripwire activates the `minecraft:tripwire` at (x, y, z) when an entity
// steps into its bounding box, powering any attached `minecraft:tripwire_hook`
// pair and scheduling a 10-tick re-evaluation.
func (c *Cache) StepOnTripwire(x, y, z int) (bool, BlockUpdateResult) {
	return c.UpdateTripwireEntities(x, y, z, true)
}

// UpdateTripwireEntities updates a `minecraft:tripwire` at (x, y, z) based on
// whether entities currently intersect it (`hasEntities`), propagating power to
// any attached `minecraft:tripwire_hook` pair.
func (c *Cache) UpdateTripwireEntities(x, y, z int, hasEntities bool) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || !c.inYBounds(y) {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		return false, res
	}
	wantPowered := "false"
	if hasEntities {
		wantPowered = "true"
	}
	changed := false
	curState := state
	if info.Properties["powered"] != wantPowered {
		if nextState, ok := withStateProperty(state, "powered", wantPowered); ok {
			if c.setBlockRecorded(x, y, z, nextState, &res) {
				curState = nextState
				changed = true
				c.propagateRedstoneAround(x, y, z, state, nextState, &res)
			}
		}
	}
	if hasEntities {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
	}
	c.recalculateTripwireAround(x, y, z, state, curState, &res)
	return changed, res
}

// BreakTripwireAt breaks a `minecraft:tripwire` at (x, y, z). When `withShears`
// is true, the tripwire is disarmed (`disarmed="true"`) prior to removal so that
// attached tripwire hooks detach silently without emitting a 10-tick redstone
// pulse. When `withShears` is false, attached hooks emit a 10-tick pulse.
func (c *Cache) BreakTripwireAt(x, y, z int, withShears bool) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || !c.inYBounds(y) {
		return res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		_, res = c.BreakBlockWithUpdates(x, y, z)
		return res
	}
	if withShears {
		if disarmedState, ok := withStateProperty(state, "disarmed", "true"); ok {
			c.SetBlock(x, y, z, disarmedState)
		}
	}
	_, res = c.BreakBlockWithUpdates(x, y, z)
	return res
}

func (c *Cache) stepTripwireUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if info.Properties["powered"] != "true" {
		return
	}
	if c.hasEntityOnTripwire(x, y, z) {
		c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
		return
	}
	if nextState, ok := withStateProperty(state, "powered", "false"); ok {
		if c.setBlockRecorded(x, y, z, nextState, res) {
			c.propagateRedstoneAround(x, y, z, state, nextState, res)
			c.recalculateTripwireAround(x, y, z, state, nextState, res)
		}
	}
}

func (c *Cache) stepTripwireHookUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if info.Properties["attached"] != "true" {
		if info.Properties["powered"] == "true" {
			if nextState, ok := withStateProperty(state, "powered", "false"); ok {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}
		return
	}
	c.recalculateTripwireLineFromHook(x, y, z, false, res)
}

type trappedChestOpenKey struct {
	c       *Cache
	x, y, z int
}

var trappedChestOpenCounts sync.Map // map[trappedChestOpenKey]int

// IsTrappedChestBlock reports whether state is a minecraft:trapped_chest.
func IsTrappedChestBlock(state uint16) bool {
	return BlockName(state) == "minecraft:trapped_chest"
}

// IsBarrelBlock reports whether state is a minecraft:barrel.
func IsBarrelBlock(state uint16) bool {
	return BlockName(state) == "minecraft:barrel"
}

// IsEnderChestBlock reports whether state is a minecraft:ender_chest.
func IsEnderChestBlock(state uint16) bool {
	return BlockName(state) == "minecraft:ender_chest"
}

// IsPairableChestBlock reports whether state is a chest block that can form a
// double chest (minecraft:chest, minecraft:trapped_chest, or a copper_chest).
func IsPairableChestBlock(state uint16) bool {
	switch BlockName(state) {
	case "minecraft:chest", "minecraft:trapped_chest":
		return true
	default:
		return IsCopperChestBlock(state)
	}
}

func sameChestFamily(a, b uint16) bool {
	nameA := BlockName(a)
	nameB := BlockName(b)
	if nameA == "" || nameB == "" {
		return false
	}
	if nameA == nameB {
		return (nameA == "minecraft:chest" || nameA == "minecraft:trapped_chest") || IsCopperChestBlock(a)
	}
	return IsCopperChestBlock(a) && IsCopperChestBlock(b)
}

// IsChestBlockedAbove reports whether a chest or ender_chest at (x, y, z) is
// blocked from opening by a redstone-conductive solid block at (x, y+1, z),
// matching vanilla ChestBlock.isBlockedChestByBlock.
func (c *Cache) IsChestBlockedAbove(x, y, z int) bool {
	if c == nil || !c.inYBounds(y+1) {
		return false
	}
	return isConductiveSolidBlock(c.GetBlock(x, y+1, z))
}

// DoubleChestConnectedOffset returns the (dx, dz) offset toward the partner half
// of a chest with the given facing and chestType ("left" or "right"), and
// whether this half is the first half (slots 0..26, which in vanilla
// ChestBlock.getBlockType is ChestType.RIGHT).
func DoubleChestConnectedOffset(facing, chestType string) (dx, dz int, thisFirst bool, ok bool) {
	if chestType != "left" && chestType != "right" {
		return 0, 0, false, false
	}
	thisFirst = chestType == "right"
	switch facing {
	case "north":
		if chestType == "left" {
			return 1, 0, thisFirst, true
		}
		return -1, 0, thisFirst, true
	case "south":
		if chestType == "left" {
			return -1, 0, thisFirst, true
		}
		return 1, 0, thisFirst, true
	case "west":
		if chestType == "left" {
			return 0, -1, thisFirst, true
		}
		return 0, 1, thisFirst, true
	case "east":
		if chestType == "left" {
			return 0, 1, thisFirst, true
		}
		return 0, -1, thisFirst, true
	default:
		return 0, 0, false, false
	}
}

// DoubleChestPartnerAt returns the partner chest coordinates (px, py, pz) if
// the chest at (x, y, z) is paired as a double chest ("left" or "right") with
// a matching partner half. thisFirst is true when (x, y, z) is the first 27
// slots (type="right" in vanilla ChestBlock.getBlockType).
func (c *Cache) DoubleChestPartnerAt(x, y, z int) (px, py, pz int, thisFirst bool, ok bool) {
	if c == nil || !c.inYBounds(y) {
		return 0, 0, 0, false, false
	}
	state := c.GetBlock(x, y, z)
	if !IsPairableChestBlock(state) {
		return 0, 0, 0, false, false
	}
	info, ok := stateByID(state)
	if !ok {
		return 0, 0, 0, false, false
	}
	chestType := info.Properties["type"]
	facing := info.Properties["facing"]
	dx, dz, first, ok := DoubleChestConnectedOffset(facing, chestType)
	if !ok {
		return 0, 0, 0, false, false
	}
	px, py, pz = x+dx, y, z+dz
	pState := c.GetBlock(px, py, pz)
	if !sameChestFamily(state, pState) {
		return 0, 0, 0, false, false
	}
	pInfo, ok := stateByID(pState)
	if !ok || pInfo.Properties["facing"] != facing {
		return 0, 0, 0, false, false
	}
	wantPartnerType := "right"
	if chestType == "right" {
		wantPartnerType = "left"
	}
	if pInfo.Properties["type"] != wantPartnerType {
		return 0, 0, 0, false, false
	}
	return px, py, pz, first, true
}

// ResolveChestPlacementStateAt resolves the placed state for a chest,
// trapped_chest, or copper_chest at (x, y, z) given the player's horizontal
// look direction and sneaking flag, and returns the updated partner state if
// the placed chest pairs with an adjacent single chest of the same family.
func (c *Cache) ResolveChestPlacementStateAt(
	x, y, z int,
	baseState uint16,
	playerHorizLookDir string,
	sneaking bool,
) (placedState uint16, partnerPos BlockPos, partnerState uint16, hasPartner bool) {
	placedState = baseState
	if !IsPairableChestBlock(baseState) {
		return placedState, BlockPos{}, 0, false
	}
	chestFacing := oppositeDirection(playerHorizLookDir)
	if chestFacing == "" {
		chestFacing = "north"
	}
	if st, ok := WithBlockProperty(placedState, "facing", chestFacing); ok {
		placedState = st
	}
	if st, ok := WithBlockProperty(placedState, "type", "single"); ok {
		placedState = st
	}
	if c == nil || sneaking || !c.inYBounds(y) {
		return placedState, BlockPos{}, 0, false
	}
	for _, candidateType := range []string{"left", "right"} {
		dx, dz, _, ok := DoubleChestConnectedOffset(chestFacing, candidateType)
		if !ok {
			continue
		}
		nx, nz := x+dx, z+dz
		nState := c.GetBlock(nx, y, nz)
		if !sameChestFamily(placedState, nState) {
			continue
		}
		nInfo, ok := stateByID(nState)
		if !ok || nInfo.Properties["facing"] != chestFacing || nInfo.Properties["type"] != "single" {
			continue
		}
		partnerType := "right"
		if candidateType == "right" {
			partnerType = "left"
		}
		thisPaired, ok1 := WithBlockProperty(placedState, "type", candidateType)
		partnerPaired, ok2 := WithBlockProperty(nState, "type", partnerType)
		if ok1 && ok2 {
			return thisPaired, BlockPos{X: nx, Y: y, Z: nz}, partnerPaired, true
		}
	}
	return placedState, BlockPos{}, 0, false
}

// TrappedChestOpenCountAt returns the current viewer count for a trapped_chest
// at (x, y, z) (or 0 if none / not a trapped_chest).
func (c *Cache) TrappedChestOpenCountAt(x, y, z int) int {
	if c == nil || !c.inYBounds(y) {
		return 0
	}
	if !IsTrappedChestBlock(c.GetBlock(x, y, z)) {
		return 0
	}
	if v, ok := trappedChestOpenCounts.Load(trappedChestOpenKey{c: c, x: x, y: y, z: z}); ok {
		if n, ok := v.(int); ok && n > 0 {
			return n
		}
	}
	return 0
}

// SetTrappedChestOpenCount sets the active viewer count on a trapped_chest at
// (x, y, z) (and its paired double-chest partner, if any) and propagates
// redstone updates at (x, y, z) and (x, y-1, z), matching
// TrappedChestBlockEntity.signalOpenCount in vanilla 26.1.2.
func (c *Cache) SetTrappedChestOpenCount(x, y, z, count int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || !c.inYBounds(y) {
		return res
	}
	if count < 0 {
		count = 0
	}
	updateOne := func(tx, ty, tz int) {
		key := trappedChestOpenKey{c: c, x: tx, y: ty, z: tz}
		if count == 0 {
			trappedChestOpenCounts.Delete(key)
		} else {
			trappedChestOpenCounts.Store(key, count)
		}
		st := c.GetBlock(tx, ty, tz)
		c.propagateRedstoneAround(tx, ty, tz, st, st, &res)
		if ty-1 >= c.minY() {
			belowSt := c.GetBlock(tx, ty-1, tz)
			c.propagateRedstoneAround(tx, ty-1, tz, belowSt, belowSt, &res)
		}
	}
	px, py, pz, _, hasPartner := c.DoubleChestPartnerAt(x, y, z)
	updateOne(x, y, z)
	if hasPartner {
		updateOne(px, py, pz)
	}
	return res
}
