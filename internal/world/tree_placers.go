package world

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"

	"regionio/internal/worldgen"
)

// Tree placement through the region. Every loop bound, draw and test below was read
// from javap -p -c output against versions/26.1.2/server-26.1.2.jar for TreeFeature,
// FoliagePlacer, TrunkPlacer, StraightTrunkPlacer, GiantTrunkPlacer,
// BlobFoliagePlacer, PineFoliagePlacer, SpruceFoliagePlacer, MegaPineFoliagePlacer
// and FancyFoliagePlacer; nothing here is reconstructed from what trees.go used to
// do. The header of a method in that dump is the only argument list that counts:
// createFoliage's trailing (foliageHeight, foliageRadius, offset) trio is easy to
// read backwards, and doing so shortens or lengthens a canopy by the difference
// between those two numbers.
//
// It replaces trees.go, which hand-wrote a trunk-and-blob approximation and got
// three things wrong in three different ways: it clipped canopies to x,z in [2,13)
// so a tree could never cross a chunk border (vanilla has no border test -
// TreeFeature.doPlace writes wherever it likes and WorldGenRegion only refuses
// beyond ChunkStep.blockStateWriteRadius, 1 chunk for FEATURES, which
// decorationRegion.setBlock already enforces); it wrote dirt under every trunk
// unconditionally (vanilla asks below_trunk_provider, which leaves the block alone
// when it is in cannot_replace_below_tree_trunk); and it drew positions from
// count+2*nextIntN(16) instead of the placed feature's modifier chain.
//
// Draw ordering is the reason this file must be exact rather than close. Both row
// loops use integer division on a value that can go negative, which Java truncates
// toward zero and Go also truncates toward zero - so that agrees - but a rejected
// cell must not consume a provider draw, and the clay chain showed repeatedly that
// one changed draw count moves every later position in the chunk.

// drawFreeCell marks a cell whose processing must not consume a draw, because
// vanilla refuses it before reaching any provider: a persistent leaf, or a position
// that fails the placer's own skip test.
//
// The rule that a rejected cell is free is what keeps a tree's later positions - and
// therefore every later feature in the chunk - stable. It is easy to break by
// sampling a provider to find out whether the result would fit, and every breakage
// shows up far away from where it was introduced.
type drawFreeCell int

const (
	cellIsPlaceable drawFreeCell = iota
	cellIsPersistentLeaf
	cellIsSkippedByPlacer
)

// treePlacement is one recorded cell of TreeDecorator.Context, tagged so a decorator
// that has to look at logs can ignore leaves without a second world query.
type treePlacement struct {
	x, y, z int
	isLog   bool
	isRoot  bool
	draw    drawFreeCell
}

// treePlacer holds one tree: the region, the RNG, the parsed config, and the two
// heights sampled before any block is written.
type treePlacer struct {
	r      *decorationRegion
	set    *worldgen.FeatureSet
	random worldgen.RandomSource
	config worldgen.TreeFeatureConfig
	tags   *treeFeatureCache

	// placements records what this tree wrote, in write order. TreeDecorator.Context
	// rebuilds its logs and leaves lists from exactly this, and both AlterGround-
	// Decorator and BeehiveDecorator read y values out of the lists.
	placements    []treePlacement
	decorations   []pos3
	attachments   []trunkAttachment
	fancyCoords   []fancyFoliageCoord
	leafPositions map[[3]int]bool
	isFallenTree  bool

	// Cached compiled state providers and per-tree placer parameters.
	trunkProv         *compiledStateProvider
	foliageProv       *compiledStateProvider
	belowTrunkProv    *compiledStateProvider
	growThroughTbl    *[totalBlockStates]bool
	growThroughLoaded bool
	cherryWideBottom  float32
	cherryCornerHole  float32
	cherryHolesLoaded bool

	// trunkHeight, foliageHeight and foliageRadius are sampled in that order by
	// TreeFeature.doPlace; the per-attachment offset comes after them, drawn once
	// per FoliageAttachment by FoliagePlacer's public createFoliage wrapper.
	//
	// doPlace passes them down as createFoliage(level, setter, random, config,
	// height, attachment, foliageHeight, foliageRadius, offset), so a placer body
	// reads the row count from foliageHeight and the width from foliageRadius - not
	// the other way round, which is how this file first had them.
	trunkHeight        int
	foliageHeight      int
	foliageRadius      int
	heightAboveFoliage int // doPlace's (trunkHeight - foliageHeight), the foliageRadius argument
}

var treePlacerPool = sync.Pool{
	New: func() any {
		return &treePlacer{
			placements:  make([]treePlacement, 0, 256),
			decorations: make([]pos3, 0, 32),
			attachments: make([]trunkAttachment, 0, 16),
			fancyCoords: make([]fancyFoliageCoord, 0, 16),
		}
	},
}

func acquireTreePlacer(r *decorationRegion, set *worldgen.FeatureSet, random worldgen.RandomSource, config worldgen.TreeFeatureConfig) *treePlacer {
	p := treePlacerPool.Get().(*treePlacer)
	p.r = r
	p.set = set
	p.random = random
	p.config = config
	p.tags = getTreeFeatureCache(set)
	p.placements = p.placements[:0]
	p.decorations = p.decorations[:0]
	p.attachments = p.attachments[:0]
	p.fancyCoords = p.fancyCoords[:0]
	if p.leafPositions != nil {
		clear(p.leafPositions)
	}
	p.isFallenTree = false
	p.trunkProv = nil
	p.foliageProv = nil
	p.belowTrunkProv = nil
	p.growThroughTbl = nil
	p.growThroughLoaded = false
	p.cherryWideBottom = 0
	p.cherryCornerHole = 0
	p.cherryHolesLoaded = false
	p.trunkHeight = 0
	p.foliageHeight = 0
	p.foliageRadius = 0
	p.heightAboveFoliage = 0
	return p
}

func releaseTreePlacer(p *treePlacer) {
	if cap(p.placements) > 4096 {
		p.placements = make([]treePlacement, 0, 256)
	} else {
		p.placements = p.placements[:0]
	}
	if cap(p.decorations) > 1024 {
		p.decorations = make([]pos3, 0, 32)
	} else {
		p.decorations = p.decorations[:0]
	}
	if cap(p.attachments) > 256 {
		p.attachments = make([]trunkAttachment, 0, 16)
	} else {
		p.attachments = p.attachments[:0]
	}
	if cap(p.fancyCoords) > 256 {
		p.fancyCoords = make([]fancyFoliageCoord, 0, 16)
	} else {
		p.fancyCoords = p.fancyCoords[:0]
	}
	if len(p.leafPositions) > 1024 {
		p.leafPositions = nil
	} else if p.leafPositions != nil {
		clear(p.leafPositions)
	}
	p.r = nil
	p.set = nil
	p.random = nil
	p.config = worldgen.TreeFeatureConfig{}
	p.tags = nil
	p.trunkProv = nil
	p.foliageProv = nil
	p.belowTrunkProv = nil
	p.growThroughTbl = nil
	treePlacerPool.Put(p)
}

func (t *treePlacer) ensureTags() *treeFeatureCache {
	if t.tags == nil {
		t.tags = getTreeFeatureCache(t.set)
	}
	return t.tags
}

// sampleHeights performs doPlace's sampling preamble, in doPlace's order, before a
// single block is written.
func (t *treePlacer) sampleHeights() error {
	height, err := t.trunkHeightFromPlacer()
	if err != nil {
		return err
	}
	t.trunkHeight = height

	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer", "minecraft:fancy_foliage_placer",
		"minecraft:bush_foliage_placer", "minecraft:jungle_foliage_placer":
		// BlobFoliagePlacer.foliageHeight returns its int field without drawing, and
		// FancyFoliagePlacer, BushFoliagePlacer, and MegaJungleFoliagePlacer follow suit.
		h, ok := t.config.FoliagePlacer.Scalar("height")
		if !ok {
			return fmt.Errorf("world: %s has no scalar height", t.config.FoliagePlacer.Type)
		}
		t.foliageHeight = h
	case "minecraft:pine_foliage_placer", "minecraft:cherry_foliage_placer":
		// PineFoliagePlacer and CherryFoliagePlacer sample their height provider.
		h, err := t.foliageProviderSample("height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:random_spread_foliage_placer":
		h, err := t.foliageProviderSample("foliage_height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:spruce_foliage_placer":
		// Math.max(4, trunkHeight - trunk_height.sample(random)): one draw, and the
		// 4 floors the value, not the draw.
		h, err := t.foliageProviderSample("trunk_height")
		if err != nil {
			return err
		}
		t.foliageHeight = max(4, t.trunkHeight-h)
	case "minecraft:mega_pine_foliage_placer":
		h, err := t.foliageProviderSample("crown_height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:acacia_foliage_placer":
		t.foliageHeight = 0
	case "minecraft:dark_oak_foliage_placer":
		// DarkOakFoliagePlacer.foliageHeight is `iconst_4; ireturn`: the RandomSource
		// argument is never read, so this is a constant, not a sample. Its
		// createFoliage then ignores the value too - the rows are fixed - but
		// doPlace's own bookkeeping still uses it.
		t.foliageHeight = 4
	default:
		// What this reports is the first un-modelled part in sampling order, not the set
		// of parts that would fail: trunkHeightFromPlacer implements the generic
		// TrunkPlacer.getTreeHeight and so succeeds even for a trunk this build cannot
		// place, which is why a dark_oak tree is counted here as foliage_placer and never
		// reaches the trunk refusal in placeTrunk. Measured in the pack, the 5 configs
		// carrying dark_oak_foliage_placer are exactly the 5 carrying
		// dark_oak_trunk_placer - so a tally line names one class and the work needs two.
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	t.heightAboveFoliage = t.trunkHeight - t.foliageHeight

	base, err := t.foliagePlacerBaseRadius()
	if err != nil {
		return err
	}
	t.foliageRadius = base
	if t.config.FoliagePlacer.Type == "minecraft:pine_foliage_placer" {
		// PineFoliagePlacer.foliageRadius = super.foliageRadius(random, i) +
		// random.nextInt(max(1, i + 1)), and the i doPlace hands it is
		// trunkHeight - foliageHeight rather than the trunk height: an extra draw
		// the blob has not, on a bound that differs from the trunk height almost
		// always.
		span := t.heightAboveFoliage + 1
		if span < 1 {
			span = 1
		}
		t.foliageRadius += int(t.random.NextIntN(int32(span)))
	}
	return nil
}

// trunkHeightFromPlacer is TrunkPlacer.getTreeHeight:
// base_height + nextInt(height_rand_a + 1) + nextInt(height_rand_b + 1), where a
// zero bound still draws nextInt(1) - the draw happens because the bound is added
// before the test, so both ranges are always consumed.
func (t *treePlacer) trunkHeightFromPlacer() (int, error) {
	base, ok := t.config.TrunkPlacer.Scalar("base_height")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar base_height", t.config.TrunkPlacer.Type)
	}
	// getTreeHeight adds both nextInt(rand+1) terms unconditionally, so a zero
	// bound still consumes a draw; skipping it here would desynchronise every
	// later position in the feature.
	height := base
	boundA, ok := t.config.TrunkPlacer.Scalar("height_rand_a")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar height_rand_a", t.config.TrunkPlacer.Type)
	}
	height += int(t.random.NextIntN(int32(boundA + 1)))
	boundB, ok := t.config.TrunkPlacer.Scalar("height_rand_b")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar height_rand_b", t.config.TrunkPlacer.Type)
	}
	height += int(t.random.NextIntN(int32(boundB + 1)))
	return height, nil
}

func (t *treePlacer) stateAt(x, y, z int) uint16 { return t.r.getBlock(x, y, z) }

// validTreePos is TreeFeature.validTreePos: air, or in LEAVES, or in
// REPLACEABLE_BY_TREES. Membership is resolved per block, so a waterlogged, snowy
// or aged variant counts - the mistake that silently disabled the moss patches.
func (t *treePlacer) validTreePos(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	return int(id) < totalBlockStates && tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0
}

// isPersistentLeaf is the guard tryPlaceLeaf tests first. getValueOrElse on a block
// without the property yields false, so ordinary terrain is never "persistent" and
// only persistent leaves are protected.
func (t *treePlacer) isPersistentLeaf(x, y, z int) bool {
	initTreeStaticTables()
	id := t.stateAt(x, y, z)
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagPersistentLeaf != 0
}

// unmodelledPart says a configured tree named a placer or decorator this build has not
// read from the jar. It is a distinct error rather than a fmt.Errorf because the
// region decorator walks a 5x5 block of sources, so a tree chain belonging to a
// neighbouring biome must not abort the chunk being generated: the arm turns this into
// a counted gap and carries on, while every other error still propagates.
type unmodelledPart struct {
	kind string
	name string
}

func (u *unmodelledPart) Error() string {
	return fmt.Sprintf("world: %s %q is not modelled", u.kind, u.name)
}

func (u *unmodelledPart) Is(target error) bool { return target == errUnmodelled }

// errUnmodelled is the sentinel unmodelledPart matches.
var errUnmodelled = errors.New("unmodelled")

// placeBelowTrunk is TrunkPlacer.placeBelowTrunkBlock, which asks
// below_trunk_provider's getOptionalState: when no rule matched and the provider
// declares no fallback it writes nothing at all, rather than writing back the
// block that is already there.
func (t *treePlacer) placeBelowTrunk(x, y, z int) error {
	if len(t.config.BelowTrunkProvider) == 0 {
		return nil
	}
	prov := t.belowTrunkProv
	if prov == nil {
		var err error
		prov, err = t.ensureTags().getCompiledStateProvider(t.config.BelowTrunkProvider)
		if err != nil {
			return err
		}
		t.belowTrunkProv = prov
	}
	position := worldgen.FeaturePosition{X: x, Y: y, Z: z}
	state, ok, err := t.r.sampleOptionalCompiledStateProvider(t.set, prov, t.random, position)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	t.r.setBlock(x, y, z, state)
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return nil
}

// placeLogAt is TrunkPlacer.placeLog: validTreePos is tested before the trunk
// provider is sampled, so a cell the trunk cannot grow through costs no draw.
func (t *treePlacer) placeLogAt(x, y, z int) error {
	_, err := t.placeLogBoolWithAxis(x, y, z, "")
	return err
}

func (t *treePlacer) placeLogBoolAt(x, y, z int) (bool, error) {
	return t.placeLogBoolWithAxis(x, y, z, "")
}

// placeLogWithAxis is placeLog with the Function<BlockState,BlockState> argument,
// which FancyTrunkPlacer uses to re-orient each log along its limb. A block without
// an axis property is left alone, because the bytecode calls trySetValue.
func (t *treePlacer) placeLogWithAxis(x, y, z int, axis string) error {
	_, err := t.placeLogBoolWithAxis(x, y, z, axis)
	return err
}

func (t *treePlacer) placeLogBoolWithAxis(x, y, z int, axis string) (bool, error) {
	if !t.validTreePos(x, y, z) {
		return false, nil
	}
	prov := t.trunkProv
	if prov == nil {
		var err error
		prov, err = t.ensureTags().getCompiledStateProvider(t.config.TrunkProvider.Raw)
		if err != nil {
			return false, err
		}
		t.trunkProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	if axis != "" {
		if int(state) >= totalBlockStates || stateByIDTable[state].Name == "" {
			return false, fmt.Errorf("world: trunk provider returned unknown state %d", state)
		}
		state = stateWithAxisFast(state, axis)
	}
	t.r.setBlock(x, y, z, state)
	// The trunk placer's setter is the BiConsumer that fills Context's logs list, so
	// every log - and the block under it - is part of what a decorator sees.
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return true, nil
}

// supportsAllParts answers, before a single block is written, whether every placer and
// decorator this config names has been modelled.
//
// Without it an un-modelled canopy left a finished trunk behind: placeTrunk paints the
// logs and only then does the foliage switch fail, so a dark oak in a border forest put
// 57 log cells into the land chunks and no leaves anywhere, which is worse than not
// placing the tree - it is a trunk with nothing on it, plus a stream that has already
// spent its draws. The check is pure, so the tree either places as a whole or not at all.
func (t *treePlacer) supportsAllParts() error {
	// Type lookups only. Asking the placer for its height would sample the two
	// nextInt calls getTreeHeight makes, and a check that runs before the decision has
	// to leave the stream exactly where it found it - the same rule that makes a
	// rejected cell free everywhere else in this file.
	switch t.config.TrunkPlacer.Type {
	case "minecraft:straight_trunk_placer", "minecraft:giant_trunk_placer",
		"minecraft:fancy_trunk_placer", "minecraft:dark_oak_trunk_placer",
		"minecraft:forking_trunk_placer", "minecraft:mega_jungle_trunk_placer",
		"minecraft:cherry_trunk_placer", "minecraft:bending_trunk_placer",
		"minecraft:upwards_branching_trunk_placer":
	default:
		return &unmodelledPart{kind: "trunk_placer", name: t.config.TrunkPlacer.Type}
	}
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer", "minecraft:fancy_foliage_placer", "minecraft:pine_foliage_placer",
		"minecraft:spruce_foliage_placer", "minecraft:mega_pine_foliage_placer",
		"minecraft:dark_oak_foliage_placer", "minecraft:acacia_foliage_placer",
		"minecraft:bush_foliage_placer", "minecraft:jungle_foliage_placer",
		"minecraft:cherry_foliage_placer", "minecraft:random_spread_foliage_placer":
	default:
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	if len(t.config.RootPlacer) > 0 {
		m, err := t.ensureTags().getMangroveRootPlacer(t.config.RootPlacer)
		if err != nil {
			return err
		}
		if m.typ != "minecraft:mangrove_root_placer" {
			return &unmodelledPart{kind: "root_placer", name: m.typ}
		}
	}
	return nil
}

// isFree is TrunkPlacer.isFree: a trunk may also grow through an existing log,
// which validTreePos alone would refuse. Giant trunks test this, straight ones test
// validTreePos, and the difference is visible on the second column of a mega tree
// that overlaps a previous tree's leaves-turned-logs.
func (t *treePlacer) isFree(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	if int(id) < totalBlockStates && tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees|tfLog) != 0 {
		return true
	}
	if t.config.TrunkPlacer.Type == "minecraft:upwards_branching_trunk_placer" {
		if !t.growThroughLoaded {
			t.growThroughLoaded = true
			if raw, ok := t.config.TrunkPlacer.Fields["can_grow_through"]; ok {
				if tbl, err := tags.getBlockListOrTagTable(raw); err == nil {
					t.growThroughTbl = tbl
				}
			}
		}
		if t.growThroughTbl != nil && int(id) < totalBlockStates && t.growThroughTbl[id] {
			return true
		}
	}
	return false
}

// placeLogIfFreeAt is TrunkPlacer.placeLogIfFree, the gate GiantTrunkPlacer uses.
func (t *treePlacer) placeLogIfFreeAt(x, y, z int) error {
	if !t.isFree(x, y, z) {
		return nil
	}
	return t.placeLogAt(x, y, z)
}

// trunkAttachment is one FoliagePlacer.FoliageAttachment.
type trunkAttachment struct {
	x, y, z     int
	radiusExtra int
	doubleTrunk bool
}

// darkOakDirections is Direction.Plane.HORIZONTAL in iteration order - NORTH, EAST,
// SOUTH, WEST - the order Util.getRandom indexes with nextInt(4). Each entry is the
// (stepX, stepZ) the trunk drifts by.
var darkOakDirections = [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}

var tree2x2Corners = [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}}

var giantTrunkExtraCorners = [3][2]int{{1, 0}, {1, 1}, {0, 1}}

// isAirOrLeaves is TreeFeature.isAirOrLeaves - air or the LEAVES tag, and unlike
// validTreePos NOT the replaceable_by_trees tag. DarkOakTrunkPlacer guards a whole
// trunk row with it, testing only the drifted corner and then skipping all four cells.
func (t *treePlacer) isAirOrLeaves(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	return int(id) < totalBlockStates && tags.tagFlags[id]&tfLeaf != 0
}

func absF32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// floorFloat64 is Mth.floor(double), same truncating-and-saturating cast as the
// float case.
func floorFloat64(v float64) int {
	switch {
	case math.IsNaN(v):
		return 0
	case math.IsInf(v, 1), v >= math.MaxInt32:
		return math.MaxInt32
	case math.IsInf(v, -1), v <= math.MinInt32:
		return math.MinInt32
	}
	i := int(v)
	if v < 0 {
		i--
	}
	return i
}

func (t *treePlacer) validTreePosOrGrowThrough(x, y, z int, growThroughList []string) bool {
	if t.validTreePos(x, y, z) {
		return true
	}
	return t.matchesBlockListOrTag(x, y, z, growThroughList)
}

func (t *treePlacer) matchesBlockListOrTag(x, y, z int, entries []string) bool {
	name, ok := stateByID(t.stateAt(x, y, z))
	if !ok {
		return false
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry, "#") {
			if flattenBlockTagContains(t.set, strings.TrimPrefix(entry, "#"), name.Name) {
				return true
			}
		} else if name.Name == entry {
			return true
		}
	}
	return false
}

// floorFloat32 is Mth.floor(float): Java's narrowing cast truncates toward zero and
// saturates - NaN to 0, +Infinity to Integer.MAX_VALUE - and the -1 for negatives
// turns that into a true floor.
func floorFloat32(v float32) int {
	f := float64(v)
	switch {
	case math.IsNaN(f):
		// Java's narrowing cast gives 0 for NaN.
		return 0
	case math.IsInf(f, 1):
		return math.MaxInt32
	case math.IsInf(f, -1):
		return math.MinInt32
	case f >= math.MaxInt32:
		return math.MaxInt32
	case f <= math.MinInt32:
		return math.MinInt32
	}
	i := int(v)
	if v < 0 {
		i--
	}
	return i
}
