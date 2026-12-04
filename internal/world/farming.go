// Core farming random-tick engine, per-cache farming state, light queries,
// and farmland hydration, drying, trampling, and hoe-tilling mechanics.

package world

import (
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/worldgen"
)

// DefaultRandomTickSpeed is vanilla Minecraft's default gamerule randomTickSpeed
// (3 random block picks per non-empty 16x16x16 chunk section per game tick).
const DefaultRandomTickSpeed = 3

type cacheFarmingState struct {
	mu              sync.Mutex
	randomTickSpeed int
	isNight         bool
	rng             *rand.Rand
}

var (
	cacheFarmingStates sync.Map // map[*Cache]*cacheFarmingState

	farmingFeatureSetOnce sync.Once
	farmingFeatureSet     *worldgen.FeatureSet
)

func init() {
	registerCacheCleanup(func(c *Cache) {
		cacheFarmingStates.Delete(c)
	})
}

func loadFarmingFeatureSet() *worldgen.FeatureSet {
	farmingFeatureSetOnce.Do(func() {
		farmingFeatureSet, _ = worldgen.LoadFeatureSet()
	})
	return farmingFeatureSet
}

func (c *Cache) farmingState() *cacheFarmingState {
	if s, ok := cacheFarmingStates.Load(c); ok {
		return s.(*cacheFarmingState)
	}
	created := &cacheFarmingState{
		randomTickSpeed: DefaultRandomTickSpeed,
		rng:             rand.New(rand.NewSource(0x5DEECE66D)),
	}
	actual, _ := cacheFarmingStates.LoadOrStore(c, created)
	return actual.(*cacheFarmingState)
}

// RandomTickSpeed returns the configured randomTickSpeed for this world cache
// (default 3). A value <= 0 disables random block ticking.
func (c *Cache) RandomTickSpeed() int {
	fs := c.farmingState()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.randomTickSpeed
}

// SetRandomTickSpeed sets the number of random block picks per non-empty
// 16x16x16 section per tick (gamerule randomTickSpeed). Negative values are
// clamped to 0.
func (c *Cache) SetRandomTickSpeed(speed int) {
	if speed < 0 {
		speed = 0
	}
	fs := c.farmingState()
	fs.mu.Lock()
	fs.randomTickSpeed = speed
	fs.mu.Unlock()
}

// SetRandomTickSeed resets the deterministic PRNG used by random ticks on this
// Cache (useful for deterministic unit tests).
func (c *Cache) SetRandomTickSeed(seed int64) {
	fs := c.farmingState()
	fs.mu.Lock()
	fs.rng = rand.New(rand.NewSource(seed))
	fs.mu.Unlock()
}

// DayTimeIsNight reports whether the Cache's configured day/night state is
// currently night (used for open_eyeblossom / closed_eyeblossom state changes).
func (c *Cache) DayTimeIsNight() bool {
	if c == nil {
		return false
	}
	fs := c.farmingState()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.isNight
}

// SetDayTimeIsNight configures whether the Cache's day/night state is currently
// night (used by open_eyeblossom / closed_eyeblossom random ticks and scheduled
// cascade ticks).
func (c *Cache) SetDayTimeIsNight(isNight bool) {
	if c == nil {
		return
	}
	fs := c.farmingState()
	fs.mu.Lock()
	fs.isNight = isNight
	fs.mu.Unlock()
}

// IsRandomTickableBlock reports whether state participates in vanilla random
// ticks (crops, stems, farmland, saplings, sugar cane, cactus, bamboo, kelp,
// nether wart, cocoa, sweet berry bush, grass block, mycelium, non-persistent
// leaves).
func IsRandomTickableBlock(state uint16) bool {
	if state == StateAir || state == StateStone || state == StateBedrock ||
		state == StateDirt || state == StateSand || state == StateGravel ||
		state == StateWater {
		return false
	}
	if state == StateGrass || state == StateMycelium {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	switch name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:torchflower_crop",
		"minecraft:melon_stem", "minecraft:pumpkin_stem",
		"minecraft:nether_wart", "minecraft:cocoa", "minecraft:sweet_berry_bush",
		"minecraft:farmland",
		"minecraft:sugar_cane", "minecraft:cactus",
		"minecraft:bamboo_sapling", "minecraft:bamboo",
		"minecraft:kelp",
		"minecraft:brown_mushroom", "minecraft:red_mushroom",
		"minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:potted_open_eyeblossom", "minecraft:potted_closed_eyeblossom",
		"minecraft:grass_block", "minecraft:mycelium",
		"minecraft:crimson_nylium", "minecraft:warped_nylium",
		"minecraft:vine", "minecraft:cave_vines", "minecraft:weeping_vines", "minecraft:twisting_vines",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:mangrove_propagule",
		"minecraft:budding_amethyst",
		"minecraft:turtle_egg",
		"minecraft:snow", "minecraft:ice", "minecraft:frosted_ice":
		return true
	case "minecraft:pitcher_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 4 && info.Properties["half"] == "lower"
	case "minecraft:chorus_flower":
		age, ok := ChorusFlowerAge(state)
		return ok && age < ChorusFlowerMaxAge
	case "minecraft:pointed_dripstone":
		return true
	}
	if strings.HasSuffix(name, "_sapling") {
		return true
	}
	if strings.HasSuffix(name, "_leaves") {
		return info.Properties["persistent"] == "false" && info.Properties["distance"] == "7"
	}
	if fam, stage, waxed, ok := ClassifyCopperBlock(state); ok {
		if waxed || stage >= CopperStageOxidized {
			return false
		}
		if fam.Kind == "copper_door" && info.Properties["half"] == "upper" {
			return false
		}
		if fam.Kind == "copper_chest" && info.Properties["type"] == "right" {
			return false
		}
		return true
	}
	return false
}

// RawBrightnessAt returns the effective light level (max of sky light and block
// light, 0..15) at world coordinates (x, y, z). If the chunk's light nibbles
// have already been computed, it reads them directly; otherwise it computes sky
// visibility and nearby block emission on the fly.
func (c *Cache) RawBrightnessAt(x, y, z int) int {
	if y < c.minY() {
		return 0
	}
	if y >= c.maxY() {
		return 15
	}
	cx, cz := int32(x>>4), int32(z>>4)
	ch := c.chunkAt(cx, cz)
	if ch == nil {
		return 15
	}
	lx, lz := x&15, z&15
	sky, block, ready := ch.LightAt(lx, y, lz)
	if ready {
		if sky > block {
			return int(sky)
		}
		return int(block)
	}

	// Fallback when chunk lighting has not been materialized yet: check sky
	// column exposure and nearby light-emitting blocks.
	best := int(lightEmission(ch.GetBlock(lx, y, lz)))
	if !ch.noSkylight {
		skyOpen := true
		for sy := y; sy < c.maxY(); sy++ {
			st := ch.GetBlock(lx, sy, lz)
			if st != StateAir && lightOpacity(st) > 0 {
				skyOpen = false
				break
			}
		}
		if skyOpen {
			return 15
		}
	}
	for dy := -8; dy <= 8; dy++ {
		ny := y + dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		for dx := -8; dx <= 8; dx++ {
			for dz := -8; dz <= 8; dz++ {
				dist := absInt(dx) + absInt(dy) + absInt(dz)
				if dist == 0 || dist >= 15 {
					continue
				}
				em := int(lightEmission(c.GetBlock(x+dx, ny, z+dz)))
				if em-dist > best {
					best = em - dist
				}
			}
		}
	}
	return best
}

// RandomTickLoadedChunks runs one game tick of random block updates across all
// currently loaded chunks in the Cache using the Cache's configured
// randomTickSpeed.
func (c *Cache) RandomTickLoadedChunks() BlockUpdateResult {
	speed := c.RandomTickSpeed()
	if speed <= 0 {
		return BlockUpdateResult{}
	}
	c.mu.Lock()
	keys := make([][2]int32, 0, len(c.chunks))
	for k := range c.chunks {
		keys = append(keys, k)
	}
	c.mu.Unlock()

	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})

	var total BlockUpdateResult
	for _, k := range keys {
		res := c.RandomTickChunk(k[0], k[1], speed)
		total.merge(res)
	}
	return total
}

// RandomTickChunk performs vanilla section-based random ticking on chunk
// (cx, cz): for each non-empty 16x16x16 section, it picks randomTickSpeed
// random block coordinates and ticks any randomly tickable block it hits.
func (c *Cache) RandomTickChunk(cx, cz int32, randomTickSpeed int) BlockUpdateResult {
	var res BlockUpdateResult
	if randomTickSpeed <= 0 {
		return res
	}
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	if ch == nil {
		ch = c.chunkAt(cx, cz)
		if ch == nil {
			return res
		}
	}

	fs := c.farmingState()
	fs.mu.Lock()
	rng := rand.New(rand.NewSource(fs.rng.Int63()))
	fs.mu.Unlock()

	startSec, endSec := ch.sectionBounds()
	type pick struct {
		x, y, z int
		state   uint16
	}
	var picks []pick

	ch.mu.RLock()
	for si := startSec; si < endSec; si++ {
		sec := ch.sections[si]
		if sec == nil {
			continue
		}
		baseY := MinY + si*16
		for i := 0; i < randomTickSpeed; i++ {
			packed := rng.Intn(sectionVol)
			lx := packed & 15
			lz := (packed >> 4) & 15
			ly := (packed >> 8) & 15
			st := sec[packed]
			if IsRandomTickableBlock(st) {
				picks = append(picks, pick{
					x:     int(cx)*16 + lx,
					y:     baseY + ly,
					z:     int(cz)*16 + lz,
					state: st,
				})
			}
		}
	}
	ch.mu.RUnlock()

	for _, p := range picks {
		// Re-read current state in case an earlier pick in the same section modified it.
		cur := c.GetBlock(p.x, p.y, p.z)
		if cur != p.state {
			continue
		}
		c.randomTickBlock(p.x, p.y, p.z, cur, rng, &res)
	}
	return res
}

// RandomTickBlockAt executes a single random tick on the block at (x, y, z)
// using the Cache's random tick PRNG.
func (c *Cache) RandomTickBlockAt(x, y, z int) BlockUpdateResult {
	fs := c.farmingState()
	fs.mu.Lock()
	rng := rand.New(rand.NewSource(fs.rng.Int63()))
	fs.mu.Unlock()
	return c.RandomTickBlockWithRNG(x, y, z, rng)
}

// RandomTickBlockWithRNG executes a single random tick on the block at
// (x, y, z) using the supplied PRNG.
func (c *Cache) RandomTickBlockWithRNG(x, y, z int, rng *rand.Rand) BlockUpdateResult {
	var res BlockUpdateResult
	if y < c.minY() || y >= c.maxY() {
		return res
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	state := c.GetBlock(x, y, z)
	c.randomTickBlock(x, y, z, state, rng, &res)
	return res
}

func (c *Cache) randomTickBlock(x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	info, ok := stateByID(state)
	if !ok {
		return
	}
	name := info.Name
	switch name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes":
		c.randomTickStandardCrop(x, y, z, state, info, rng, res)
	case "minecraft:beetroots":
		c.randomTickBeetroot(x, y, z, state, info, rng, res)
	case "minecraft:torchflower_crop":
		c.randomTickTorchflowerCrop(x, y, z, state, info, rng, res)
	case "minecraft:pitcher_crop":
		c.randomTickPitcherCrop(x, y, z, state, info, rng, res)
	case "minecraft:melon_stem", "minecraft:pumpkin_stem":
		c.randomTickStem(x, y, z, state, info, rng, res)
	case "minecraft:nether_wart":
		c.randomTickNetherWart(x, y, z, state, info, rng, res)
	case "minecraft:cocoa":
		c.randomTickCocoa(x, y, z, state, info, rng, res)
	case "minecraft:sweet_berry_bush":
		c.randomTickSweetBerryBush(x, y, z, state, info, rng, res)
	case "minecraft:farmland":
		c.randomTickFarmland(x, y, z, state, info, res)
	case "minecraft:sugar_cane":
		c.randomTickSugarCane(x, y, z, state, info, res)
	case "minecraft:cactus":
		c.randomTickCactus(x, y, z, state, info, rng, res)
	case "minecraft:bamboo_sapling", "minecraft:bamboo":
		c.randomTickBamboo(x, y, z, state, info, rng, res)
	case "minecraft:kelp":
		c.randomTickKelp(x, y, z, state, info, rng, res)
	case "minecraft:brown_mushroom", "minecraft:red_mushroom":
		c.randomTickMushroom(x, y, z, state, rng, res)
	case "minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:potted_open_eyeblossom", "minecraft:potted_closed_eyeblossom":
		c.randomTickEyeblossom(x, y, z, state, info, c.DayTimeIsNight(), rng, res)
	case "minecraft:grass_block", "minecraft:mycelium":
		c.randomTickSpreadingTurf(x, y, z, state, info, rng, res)
	case "minecraft:crimson_nylium", "minecraft:warped_nylium":
		c.RandomTickNyliumAt(x, y, z, res)
	case "minecraft:vine", "minecraft:cave_vines", "minecraft:weeping_vines", "minecraft:twisting_vines":
		_, upd := c.RandomTickVinesAndFloraAt(x, y, z, rng)
		res.merge(upd)
	case "minecraft:azalea", "minecraft:flowering_azalea", "minecraft:mangrove_propagule":
		c.randomTickSapling(x, y, z, state, info, rng, res)
	case "minecraft:pointed_dripstone":
		c.randomTickPointedDripstone(x, y, z, state, rng, res)
	case "minecraft:budding_amethyst":
		c.randomTickBuddingAmethyst(x, y, z, rng, res)
	case "minecraft:chorus_flower":
		c.randomTickChorusFlower(x, y, z, state, rng, res)
	case "minecraft:turtle_egg":
		_, _, _, upd := c.RandomTickTurtleEggAt(x, y, z, 21700, rng)
		res.merge(upd)
	case "minecraft:snow":
		_, upd := c.RandomTickSnowLayerAt(x, y, z)
		res.merge(upd)
	case "minecraft:ice":
		_, upd := c.RandomTickIceAt(c.FireDimension(), x, y, z)
		res.merge(upd)
	case "minecraft:frosted_ice":
		_, upd := c.StepFrostedIceAt(c.FireDimension(), x, y, z, rng)
		res.merge(upd)
	default:
		if strings.HasSuffix(name, "_sapling") {
			c.randomTickSapling(x, y, z, state, info, rng, res)
		} else if strings.HasSuffix(name, "_leaves") {
			c.randomTickLeaves(x, y, z, state, info, res)
		} else if CanCopperBlockOxidize(state) {
			_, upd, _ := c.TryOxidizeCopperOnRandomTick(x, y, z, rng)
			res.merge(upd)
		}
	}
}

// ---------------------------------------------------------------------------
// Farmland Hydration, Drying, Trampling & Hoe Tilling
// ---------------------------------------------------------------------------

// IsFarmlandHydrated reports whether farmland at (x, y, z) is within 4 blocks
// horizontally (dx in -4..4, dz in -4..4) and 0..1 blocks vertically (dy in 0..1)
// of water or a waterlogged block (FarmBlock.isNearWater).
func (c *Cache) IsFarmlandHydrated(x, y, z int) bool {
	for dy := 0; dy <= 1; dy++ {
		ny := y + dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		for dx := -4; dx <= 4; dx++ {
			for dz := -4; dz <= 4; dz++ {
				if hasWaterFluid(c.GetBlock(x+dx, ny, z+dz)) {
					return true
				}
			}
		}
	}
	return false
}

// IsMaintainsFarmlandBlock reports whether state belongs to the vanilla 26.1.2
// `#minecraft:maintains_farmland` block tag (`pumpkin_stem`, `attached_pumpkin_stem`,
// `melon_stem`, `attached_melon_stem`, `beetroots`, `carrots`, `potatoes`,
// `torchflower_crop`, `torchflower`, `pitcher_crop`, `wheat`, `moving_piston`,
// and `#minecraft:fence_gates`).
func IsMaintainsFarmlandBlock(state uint16) bool {
	if IsFenceGateBlock(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:beetroots", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:torchflower_crop", "minecraft:torchflower",
		"minecraft:pitcher_crop", "minecraft:wheat",
		"minecraft:moving_piston":
		return true
	}
	return false
}

// CanFarmlandSurviveAt mirrors vanilla 26.1.2 `FarmlandBlock.canSurvive`:
// returns `!aboveState.isSolid() || aboveState.is(BlockTags.MAINTAINS_FARMLAND)`.
func (c *Cache) CanFarmlandSurviveAt(x, y, z int) bool {
	if c == nil || y+1 >= c.maxY() {
		return true
	}
	above := c.GetBlock(x, y+1, z)
	return !isSolidState(above) || IsMaintainsFarmlandBlock(above)
}

// isUnderCrops reports whether the block at (x, y+1, z) belongs to
// `#minecraft:maintains_farmland`, preventing dry farmland (moisture == 0)
// from decaying back to dirt on randomTick.
func (c *Cache) isUnderCrops(x, y, z int) bool {
	if y+1 >= c.maxY() {
		return false
	}
	return IsMaintainsFarmlandBlock(c.GetBlock(x, y+1, z))
}

func (c *Cache) randomTickFarmland(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	moisture, _ := strconv.Atoi(info.Properties["moisture"])
	if c.IsFarmlandHydrated(x, y, z) || c.IsRainingAt(x, y+1, z) {
		if moisture < 7 {
			if nextState, ok := withStateProperty(state, "moisture", "7"); ok {
				c.setBlockRecorded(x, y, z, nextState, res)
			}
		}
		return
	}
	if moisture > 0 {
		if nextState, ok := withStateProperty(state, "moisture", strconv.Itoa(moisture-1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
		return
	}
	if !c.isUnderCrops(x, y, z) {
		c.turnFarmlandToDirt(x, y, z, res)
	}
}

func (c *Cache) stepFarmlandUpdate(x, y, z int, res *BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return
	}
	if !isBlockNamed(c.GetBlock(x, y, z), "minecraft:farmland") {
		return
	}
	if !c.CanFarmlandSurviveAt(x, y, z) {
		c.turnFarmlandToDirt(x, y, z, res)
	}
}

func (c *Cache) turnFarmlandToDirt(x, y, z int, res *BlockUpdateResult) bool {
	if !c.setBlockRecorded(x, y, z, StateDirt, res) {
		return false
	}
	res.EntityPushUps = append(res.EntityPushUps, EntityPushUp{
		Pos:     BlockPos{X: x, Y: y, Z: z},
		OldTopY: 15.0 / 16.0,
		NewTopY: 1.0,
	})
	c.runNeighborSupportPass(x, y, z, res)
	c.scheduleAround(x, y, z)
	return true
}

// TrampleFarmland turns minecraft:farmland at (x, y, z) into minecraft:dirt,
// records an entity push-up from 15/16 to 16/16, and breaks any crop planted
// on top of it (vanilla FarmlandBlock.fallOn / turnToDirt).
func (c *Cache) TrampleFarmland(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !isBlockNamed(c.GetBlock(x, y, z), "minecraft:farmland") {
		return false, res
	}
	ok := c.turnFarmlandToDirt(x, y, z, &res)
	return ok, res
}

// FarmlandMinTrampleVolume is the minimum entity bounding-box volume
// (`width * width * height > 0.512f`) required to trample farmland in vanilla
// `FarmlandBlock.fallOn`.
const FarmlandMinTrampleVolume = 0.512

// CanEntityTrampleFarmland reports whether a landing living entity (player or mob)
// tramples farmland on impact, matching vanilla 26.1.2 `FarmlandBlock.fallOn`:
//   - Requires `double(rng.Float32()) < fallDistance - 0.5`.
//   - Non-player entities require `mobGriefing == true`.
//   - Entity bounding-box volume (`float32(width) * float32(width) * float32(height)`) must exceed `0.512f`.
func CanEntityTrampleFarmland(isPlayer, mobGriefing bool, width, height, fallDistance float64, rng *rand.Rand) bool {
	if fallDistance <= 0.5 {
		return false
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if float64(rng.Float32()) >= fallDistance-0.5 {
		return false
	}
	if !isPlayer && !mobGriefing {
		return false
	}
	w := float32(width)
	h := float32(height)
	return w*w*h > float32(FarmlandMinTrampleVolume)
}

// TillSoilAt converts grass_block, dirt, or dirt_path (when air is above) into
// minecraft:farmland[moisture=0], or coarse_dirt / rooted_dirt into
// minecraft:dirt (vanilla HoeItem behavior).
func (c *Cache) TillSoilAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < c.minY() || y >= c.maxY() {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return false, res
	}
	if info.Name == "minecraft:rooted_dirt" {
		ok, res = c.ApplyBlockWithUpdates(x, y, z, StateDirt)
		return ok, res
	}
	if y+1 < c.maxY() && !isAirState(c.GetBlock(x, y+1, z)) {
		return false, res
	}
	switch info.Name {
	case "minecraft:grass_block", "minecraft:dirt", "minecraft:dirt_path":
		farmland, ok := nameToStateID("minecraft:farmland", map[string]string{"moisture": "0"})
		if !ok {
			return false, res
		}
		ok, res = c.ApplyBlockWithUpdates(x, y, z, farmland)
		return ok, res
	case "minecraft:coarse_dirt":
		ok, res = c.ApplyBlockWithUpdates(x, y, z, StateDirt)
		return ok, res
	}
	return false, res
}
