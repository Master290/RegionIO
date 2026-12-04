package worldgen

import (
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"sync"
)

// surface.go implements the vanilla SurfaceRules interpreter: a rule tree that
// decides the block placed at each surface position based on biome, depth,
// steepness, noise bands, water proximity, and Y anchors. The tree is parsed
// from the embedded overworld.json "surface_rule" and applied per block during
// column fill, replacing the old biome-blind heuristics.
//
// It reproduces net.minecraft.world.level.levelgen.SurfaceRules: a rule is
// either a terminal block, a sequence (first match wins), a guarded condition,
// or the special bandlands badlands-clay rule. Condition tests are the 11 types
// present in the overworld rule tree.
//
// At load time the parsed rule tree is lowered into a flat bytecode slice of
// 16-byte surfaceOps so Apply executes iteratively with zero interface dispatch
// or recursion, and noise_threshold / bandlands offsets are sampled lazily once
// per column (matching vanilla's LazyXZCondition).

// NoWaterAbove is the "dry column" sentinel for SurfaceContext.WaterHeight,
// matching the Integer.MIN_VALUE vanilla uses. A caller building a context by
// hand must set it explicitly; the zero value would read as water at y=0.
const NoWaterAbove = math.MinInt

// BiomeGetter resolves the zoomed biome at a block position without allocating
// a method-value closure.
type BiomeGetter interface {
	BiomeAt(x, y, z int) string
}

// SurfaceContext carries the per-block data a surface rule needs to decide.
type SurfaceContext struct {
	// X, Y, Z are the block's world coordinates.
	X, Y, Z int
	// StoneDepthAbove counts solid blocks from the top of the current stone run
	// down to and including Y — 1 for the block directly under air or fluid.
	// StoneDepthBelow counts the other way, 1 for the block directly above the
	// cave roof under it. Together they are the vanilla "stone_depth" the
	// stone_depth condition compares against, floor and ceiling respectively.
	StoneDepthAbove int
	StoneDepthBelow int
	// WaterHeight is one above the lowest fluid block of the run of fluid
	// directly above Y, or NoWaterAbove when no fluid sits above Y with no air
	// in between. It is what the water condition measures against.
	WaterHeight int
	// SeaLevel is the world sea level (63 for the overworld).
	SeaLevel int
	// BiomeName is the resolved surface biome (e.g. "minecraft:desert"). It is
	// used only when BiomeFunc and BiomeGetter are nil.
	BiomeName string
	// BiomeGetter, when set, resolves the biome at (X, Y, Z) without allocating
	// a method-value closure.
	BiomeGetter BiomeGetter
	// BiomeFunc, when set, resolves the biome at (X, Y, Z). Vanilla's
	// SurfaceRules$Context.updateY memoizes biomeGetter.apply(pos) per block, and
	// the getter is BiomeManager::getBiome, so the biome a rule tests can change
	// with Y and near a border differs from any one per-column answer. It is
	// called lazily, at most once per position, and only when a biome or
	// temperature condition is actually reached - as vanilla's Supplier is.
	BiomeFunc func(x, y, z int) string
	biomeKey  [3]int
	biomeSet  bool
	biomeName string
	// MinY is the world bottom for relative-anchor resolution.
	MinY int
	// Steep is true when the column's neighbours in the chunk differ in height
	// by four or more blocks (SurfaceRules.SteepMaterialCondition).
	Steep bool
	// SurfaceDepth is how thick the biome's surface layers are at this column
	// (SurfaceSystem.getSurfaceDepth): usually 3, sometimes 0 or less, which is
	// what "hole" tests for. It widens the stone_depth bands.
	SurfaceDepth int
	// SurfaceSecondary is the "minecraft:surface_secondary" noise at this
	// column, which widens a stone_depth band further when the rule sets
	// secondary_depth_range.
	SurfaceSecondary float64
	// MinSurfaceLevel is the lowest Y the biome surface subtree may reach:
	// the interpolated preliminary surface level plus SurfaceDepth less 8.
	// above_preliminary_surface tests Y against it.
	MinSurfaceLevel int
	// noiseValues holds one lazily-sampled value per noise the rule tree's
	// noise_threshold conditions reference, invalidated per column by
	// BeginColumn (matching vanilla's LazyXZCondition).
	noiseValues []float64
	noiseBuf    [16]float64
	noiseValid  uint64
	noiseX      int
	noiseZ      int
	// Per-column memoized clay_bands_offset shift for badlands columns.
	bandPtr   *clayBands
	bandX     int
	bandZ     int
	bandShift int
}

// SurfaceRule decides the block at a context. Apply returns ok=false when the
// rule does not match (for sequence fallthrough) or cannot decide.
type SurfaceRule interface {
	Apply(ctx *SurfaceContext) (state uint16, ok bool)
}

// ---- Rule nodes --------------------------------------------------------

// blockRule places a fixed block state.
type blockRule struct{ state uint16 }

func (r blockRule) Apply(_ *SurfaceContext) (uint16, bool) { return r.state, true }

// sequenceRule applies the first child that matches (short-circuit, like &&).
type sequenceRule struct{ rules []SurfaceRule }

func (r sequenceRule) Apply(ctx *SurfaceContext) (uint16, bool) {
	for _, rule := range r.rules {
		if s, ok := rule.Apply(ctx); ok {
			return s, true
		}
	}
	return 0, false
}

// conditionRule applies its inner rule only when the test passes.
type conditionRule struct {
	test ConditionTest
	then SurfaceRule
}

func (r conditionRule) Apply(ctx *SurfaceContext) (uint16, bool) {
	if !r.test.Test(ctx) {
		return 0, false
	}
	return r.then.Apply(ctx)
}

// bandlandsRule reads the world's clay band table at the block's height,
// shifted horizontally by the clay_bands_offset noise. It is what stripes the
// badlands.
type bandlandsRule struct{ bands *clayBands }

func (r bandlandsRule) Apply(ctx *SurfaceContext) (uint16, bool) {
	return r.bands.bandAt(ctx.X, ctx.Y, ctx.Z), true
}

// ---- Condition tests ---------------------------------------------------

// ConditionTest is a boolean predicate over a SurfaceContext.
type ConditionTest interface {
	Test(ctx *SurfaceContext) bool
}

// Biome returns the biome the rules see at the context's current position: the
// lazily resolved, per-position BiomeGetter/BiomeFunc answer when set, otherwise
// BiomeName.
func (ctx *SurfaceContext) Biome() string {
	if ctx.BiomeGetter == nil && ctx.BiomeFunc == nil {
		return ctx.BiomeName
	}
	key := [3]int{ctx.X, ctx.Y, ctx.Z}
	if !ctx.biomeSet || ctx.biomeKey != key {
		if ctx.BiomeGetter != nil {
			ctx.biomeName = ctx.BiomeGetter.BiomeAt(ctx.X, ctx.Y, ctx.Z)
		} else {
			ctx.biomeName = ctx.BiomeFunc(ctx.X, ctx.Y, ctx.Z)
		}
		ctx.biomeKey = key
		ctx.biomeSet = true
	}
	return ctx.biomeName
}

// biomeTest passes when the column's biome is in the allowlist.
type biomeTest struct{ allowed []string }

func (t biomeTest) Test(ctx *SurfaceContext) bool {
	biome := ctx.Biome()
	for _, b := range t.allowed {
		if b == biome {
			return true
		}
	}
	return false
}

// steepTest passes on steep terrain (vanilla SurfaceRules.STEEP, slope > ~1.0).
type steepTest struct{}

func (steepTest) Test(ctx *SurfaceContext) bool { return ctx.Steep }

// holeTest passes where the surface depth noise came out at or below zero — a
// bare patch with no surface layer at all, which is how coarse dirt and gravel
// scars appear in the middle of grass.
type holeTest struct{}

func (holeTest) Test(ctx *SurfaceContext) bool { return ctx.SurfaceDepth <= 0 }

// waterTest passes when the block is clear of the water above it — either there
// is none, or it sits far enough below the water's underside
// (SurfaceRules.WaterConditionSource).
type waterTest struct {
	offset          int
	surfaceDepthMul int
	addStoneDepth   bool
}

func (t waterTest) Test(ctx *SurfaceContext) bool {
	if ctx.WaterHeight == NoWaterAbove {
		return true
	}
	y := ctx.Y
	if t.addStoneDepth {
		y += ctx.StoneDepthAbove
	}
	return y >= ctx.WaterHeight+t.offset+ctx.SurfaceDepth*t.surfaceDepthMul
}

// temperatureTest passes where the biome is cold enough for snow and ice
// rather than rain (SurfaceRules.TemperatureConditionSource).
type temperatureTest struct{}

func (temperatureTest) Test(ctx *SurfaceContext) bool {
	seaLevel := ctx.SeaLevel
	if seaLevel == 0 {
		seaLevel = 63
	}
	return ColdEnoughToSnowAt(ctx.Biome(), ctx.X, ctx.Y, ctx.Z, seaLevel)
}

// yAboveTest passes when Y clears an anchor, with optional surface-depth and
// stone-depth offsets. The anchor is resolved against the world's height bounds
// at parse time.
type yAboveTest struct {
	anchorY         int
	addStoneDepth   bool
	surfaceDepthMul int
}

func (t yAboveTest) Test(ctx *SurfaceContext) bool {
	y := ctx.Y
	if t.addStoneDepth {
		y += ctx.StoneDepthAbove
	}
	return y >= t.anchorY+ctx.SurfaceDepth*t.surfaceDepthMul
}

// stoneDepthTest passes when the block is within `offset` of the surface it
// names: "floor" measures down from the top of the stone run (the ground you
// walk on), "ceiling" measures up from its bottom (the roof of whatever cave or
// ocean sits underneath).
type stoneDepthTest struct {
	surfaceType     string // "floor" or "ceiling"
	offset          int
	addSurfaceDepth bool
	secondaryRange  int
}

func (t stoneDepthTest) Test(ctx *SurfaceContext) bool {
	depth := ctx.StoneDepthAbove
	if t.surfaceType == "ceiling" {
		depth = ctx.StoneDepthBelow
	}
	surfaceDepth := 0
	if t.addSurfaceDepth {
		surfaceDepth = ctx.SurfaceDepth
	}
	secondary := 0
	if t.secondaryRange != 0 {
		secondary = int(mapRange(ctx.SurfaceSecondary, -1.0, 1.0, 0.0, float64(t.secondaryRange)))
	}
	return depth <= 1+t.offset+surfaceDepth+secondary
}

// noiseThresholdTest passes when its noise, sampled once per column at y=0, is
// within [min,max]. slot indexes SurfaceContext.noiseValues.
type noiseThresholdTest struct {
	min, max float64
	slot     int
}

func (t noiseThresholdTest) Test(ctx *SurfaceContext) bool {
	v := ctx.noiseValues[t.slot]
	return v >= t.min && v <= t.max
}

// notTest inverts its inner test.
type notTest struct{ inner ConditionTest }

func (t notTest) Test(ctx *SurfaceContext) bool { return !t.inner.Test(ctx) }

// verticalGradientTest is the scattered transition between two layers: true
// below one anchor, false above another, and in between a per-position coin
// flip whose bias falls linearly with height.
type verticalGradientTest struct {
	trueAtAndBelow  int
	falseAtAndAbove int
	random          PositionalRandomFactory
}

func (t verticalGradientTest) Test(ctx *SurfaceContext) bool {
	if ctx.Y <= t.trueAtAndBelow {
		return true
	}
	if ctx.Y >= t.falseAtAndAbove {
		return false
	}
	probability := mapRange(float64(ctx.Y), float64(t.trueAtAndBelow), float64(t.falseAtAndAbove), 1.0, 0.0)
	return float64(nextFloatAt(t.random, ctx.X, ctx.Y, ctx.Z)) < probability
}

// abovePreliminarySurfaceTest gates the whole biome surface subtree: below the
// column's minimum surface level nothing is dressed and the stone stays stone.
type abovePreliminarySurfaceTest struct{}

func (abovePreliminarySurfaceTest) Test(ctx *SurfaceContext) bool {
	return ctx.Y >= ctx.MinSurfaceLevel
}

// ---- Compiled flat bytecode VM -----------------------------------------

type surfaceOpKind uint8

const (
	opBlock surfaceOpKind = iota
	opBandlands
	opAbovePrelim
	opSteep
	opHole
	opTemperature
	opBiome1
	opBiomeN
	opWater
	opYAbove
	opStoneDepthFloor1
	opStoneDepthFloorSD
	opStoneDepthCeiling1
	opStoneDepth
	opNoiseThreshold
	opVerticalGradient
)

// surfaceOp is a 16-byte instruction in the flattened rule program.
type surfaceOp struct {
	kind   surfaceOpKind
	negate bool
	flag   uint8
	_      uint8
	skip   int32
	a      int32
	b      int32
}

type compiledGradient struct {
	probs      []float64
	random     PositionalRandomFactory
	xoroLo     uint64
	xoroHi     uint64
	legacySeed uint64
	isXoro     bool
	isLegacy   bool
}

func (g *compiledGradient) evalBand(x, y, z, trueAtAndBelow, falseAtAndAbove int) bool {
	var nf float32
	if g.isXoro {
		lo := uint64(positionSeed(x, y, z)) ^ g.xoroLo
		hi := g.xoroHi
		if lo == 0 && hi == 0 {
			lo, hi = goldenRatio64, silverRatio64
		}
		nf = float32((bits.RotateLeft64(lo+hi, 17)+lo)>>40) * 0x1.0p-24
	} else if g.isLegacy {
		seed := (uint64(positionSeed(x, y, z)^int64(g.legacySeed)) ^ lcgMultiplier) & lcgMask
		seed = (seed*lcgMultiplier + lcgAddend) & lcgMask
		nf = float32(int32(seed>>24)) * 0x1.0p-24
	} else {
		nf = nextFloatAt(g.random, x, y, z)
	}
	var prob float64
	if len(g.probs) > 0 {
		prob = g.probs[y-trueAtAndBelow]
	} else {
		prob = mapRange(float64(y), float64(trueAtAndBelow), float64(falseAtAndAbove), 1.0, 0.0)
	}
	return float64(nf) < prob
}

type surfaceCompiler struct {
	ops         []surfaceOp
	biomes      []string
	noiseRanges [][2]float64
	gradients   []compiledGradient
	bands       []*clayBands
}

func (c *surfaceCompiler) compile(rule SurfaceRule) {
	switch r := rule.(type) {
	case blockRule:
		c.ops = append(c.ops, surfaceOp{kind: opBlock, a: int32(r.state)})
	case bandlandsRule:
		idx := len(c.bands)
		c.bands = append(c.bands, r.bands)
		c.ops = append(c.ops, surfaceOp{kind: opBandlands, a: int32(idx)})
	case sequenceRule:
		for _, child := range r.rules {
			c.compile(child)
		}
	case conditionRule:
		neg := false
		test := r.test
		for {
			nt, ok := test.(notTest)
			if !ok {
				break
			}
			neg = !neg
			test = nt.inner
		}
		op := surfaceOp{negate: neg}
		switch t := test.(type) {
		case abovePreliminarySurfaceTest:
			op.kind = opAbovePrelim
		case steepTest:
			op.kind = opSteep
		case holeTest:
			op.kind = opHole
		case temperatureTest:
			op.kind = opTemperature
		case biomeTest:
			if len(t.allowed) == 1 {
				op.kind = opBiome1
				op.a = int32(len(c.biomes))
				c.biomes = append(c.biomes, t.allowed[0])
			} else {
				op.kind = opBiomeN
				op.a = int32(len(c.biomes))
				c.biomes = append(c.biomes, t.allowed...)
				op.b = int32(len(c.biomes))
			}
		case waterTest:
			op.kind = opWater
			op.a = int32(t.offset)
			op.b = int32(t.surfaceDepthMul)
			if t.addStoneDepth {
				op.flag = 1
			}
		case yAboveTest:
			op.kind = opYAbove
			op.a = int32(t.anchorY)
			op.b = int32(t.surfaceDepthMul)
			if t.addStoneDepth {
				op.flag = 1
			}
		case stoneDepthTest:
			isCeiling := t.surfaceType == "ceiling"
			if t.offset == 0 && t.secondaryRange == 0 {
				if !isCeiling && !t.addSurfaceDepth {
					op.kind = opStoneDepthFloor1
				} else if !isCeiling && t.addSurfaceDepth {
					op.kind = opStoneDepthFloorSD
				} else if isCeiling && !t.addSurfaceDepth {
					op.kind = opStoneDepthCeiling1
				} else {
					op.kind = opStoneDepth
					op.flag = 3
				}
			} else {
				op.kind = opStoneDepth
				op.a = int32(t.offset)
				op.b = int32(t.secondaryRange)
				if isCeiling {
					op.flag |= 1
				}
				if t.addSurfaceDepth {
					op.flag |= 2
				}
			}
		case noiseThresholdTest:
			op.kind = opNoiseThreshold
			op.a = int32(t.slot)
			op.b = int32(len(c.noiseRanges))
			c.noiseRanges = append(c.noiseRanges, [2]float64{t.min, t.max})
		case verticalGradientTest:
			op.kind = opVerticalGradient
			op.a = int32(t.trueAtAndBelow)
			op.b = int32(t.falseAtAndAbove)
			g := compiledGradient{random: t.random}
			if xp, ok := t.random.(*xoroshiroPositional); ok {
				g.isXoro = true
				g.xoroLo = xp.seedLo
				g.xoroHi = xp.seedHi
			} else if lp, ok := t.random.(*legacyPositional); ok {
				g.isLegacy = true
				g.legacySeed = lp.seed
			}
			span := t.falseAtAndAbove - t.trueAtAndBelow
			if span > 0 && span <= 256 {
				g.probs = make([]float64, span)
				for dy := 1; dy < span; dy++ {
					g.probs[dy] = mapRange(float64(t.trueAtAndBelow+dy), float64(t.trueAtAndBelow), float64(t.falseAtAndAbove), 1.0, 0.0)
				}
			}
			op.flag = uint8(len(c.gradients))
			c.gradients = append(c.gradients, g)
		}
		pc := len(c.ops)
		c.ops = append(c.ops, op)
		c.compile(r.then)
		c.ops[pc].skip = int32(len(c.ops))
	}
}

// ---- Parser ------------------------------------------------------------

// SurfaceRuleSet is a compiled surface rule tree together with the seeded
// noises and random factories its conditions reference.
type SurfaceRuleSet struct {
	root        SurfaceRule
	noises      []*NormalNoise
	ops         []surfaceOp
	biomes      []string
	noiseRanges [][2]float64
	gradients   []compiledGradient
	bands       []*clayBands

	// Structural fast path detected automatically at compile time when the
	// program has the standard Overworld shape:
	//   [0] if vertical_gradient -> [1] block
	//   [2] if above_preliminary_surface -> ...
	//   [N-2] if vertical_gradient -> [N-1] block
	// When y < MinSurfaceLevel, ~90% of Overworld blocks resolve in 3-4 integer
	// comparisons without entering the VM loop.
	hasUndergroundFast bool
	fastLeadLo         int
	fastLeadHi         int
	fastLeadGradIdx    uint8
	fastLeadState      uint16
	fastTrailLo        int
	fastTrailHi        int
	fastTrailGradIdx   uint8
	fastTrailState     uint16
}

var surfaceContextPool = sync.Pool{
	New: func() any {
		return &SurfaceContext{}
	},
}

// NewContext returns a SurfaceContext sized for this rule set's per-column
// noise cache. Reuse one per goroutine; BeginColumn refreshes it.
func (s *SurfaceRuleSet) NewContext() *SurfaceContext {
	ctx := &SurfaceContext{}
	if len(s.noises) <= len(ctx.noiseBuf) {
		ctx.noiseValues = ctx.noiseBuf[:len(s.noises)]
	} else {
		ctx.noiseValues = make([]float64, len(s.noises))
	}
	return ctx
}

// AcquireContext returns a pooled SurfaceContext sized for this rule set.
func (s *SurfaceRuleSet) AcquireContext() *SurfaceContext {
	ctx := surfaceContextPool.Get().(*SurfaceContext)
	*ctx = SurfaceContext{}
	if len(s.noises) <= len(ctx.noiseBuf) {
		ctx.noiseValues = ctx.noiseBuf[:len(s.noises)]
	} else {
		ctx.noiseValues = make([]float64, len(s.noises))
	}
	return ctx
}

// ReleaseSurfaceContext returns a pooled SurfaceContext to the pool.
func ReleaseSurfaceContext(ctx *SurfaceContext) {
	if ctx == nil {
		return
	}
	ctx.BiomeGetter = nil
	ctx.BiomeFunc = nil
	ctx.bandPtr = nil
	surfaceContextPool.Put(ctx)
}

// BeginColumn records the column coordinates and invalidates the lazy
// per-column noise and clay-band caches. Individual noises are sampled on
// demand when a noise_threshold condition for that slot is actually reached
// (matching vanilla's LazyXZCondition).
func (s *SurfaceRuleSet) BeginColumn(ctx *SurfaceContext, x, z int) {
	ctx.X, ctx.Z = x, z
	ctx.noiseValid = 0
	ctx.noiseX, ctx.noiseZ = x, z
	ctx.bandPtr = nil
}

// Apply runs the compiled surface rule program at the context's current position.
func (s *SurfaceRuleSet) Apply(ctx *SurfaceContext) (uint16, bool) {
	y := ctx.Y
	pc := 0
	if s.hasUndergroundFast {
		if y < s.fastLeadHi {
			if y <= s.fastLeadLo || s.gradients[s.fastLeadGradIdx].evalBand(ctx.X, y, ctx.Z, s.fastLeadLo, s.fastLeadHi) {
				return s.fastLeadState, true
			}
		}
		if y < ctx.MinSurfaceLevel {
			if y < s.fastTrailHi {
				if y <= s.fastTrailLo || s.gradients[s.fastTrailGradIdx].evalBand(ctx.X, y, ctx.Z, s.fastTrailLo, s.fastTrailHi) {
					return s.fastTrailState, true
				}
			}
			return 0, false
		}
		pc = 3
	}

	ops := s.ops
	var biome string
	biomeLoaded := false

	for pc < len(ops) {
		op := ops[pc]
		var cond bool
		switch op.kind {
		case opBlock:
			return uint16(op.a), true

		case opBandlands:
			b := s.bands[op.a]
			if ctx.bandPtr != b || ctx.bandX != ctx.X || ctx.bandZ != ctx.Z {
				ctx.bandShift = int(math.Floor(b.offset.GetValue(float64(ctx.X), 0, float64(ctx.Z))*4.0 + 0.5))
				ctx.bandPtr = b
				ctx.bandX, ctx.bandZ = ctx.X, ctx.Z
			}
			return b.bands[((y+ctx.bandShift)%clayBandCount+clayBandCount)%clayBandCount], true

		case opAbovePrelim:
			cond = y >= ctx.MinSurfaceLevel

		case opStoneDepthFloor1:
			cond = ctx.StoneDepthAbove <= 1

		case opStoneDepthFloorSD:
			cond = ctx.StoneDepthAbove <= 1+ctx.SurfaceDepth

		case opStoneDepthCeiling1:
			cond = ctx.StoneDepthBelow <= 1

		case opStoneDepth:
			depth := ctx.StoneDepthAbove
			if op.flag&1 != 0 {
				depth = ctx.StoneDepthBelow
			}
			limit := 1 + int(op.a)
			if op.flag&2 != 0 {
				limit += ctx.SurfaceDepth
			}
			if op.b != 0 {
				limit += int(mapRange(ctx.SurfaceSecondary, -1.0, 1.0, 0.0, float64(op.b)))
			}
			cond = depth <= limit

		case opBiome1:
			if !biomeLoaded {
				biome = ctx.Biome()
				biomeLoaded = true
			}
			cond = biome == s.biomes[op.a]

		case opBiomeN:
			if !biomeLoaded {
				biome = ctx.Biome()
				biomeLoaded = true
			}
			for _, b := range s.biomes[op.a:op.b] {
				if b == biome {
					cond = true
					break
				}
			}

		case opWater:
			if ctx.WaterHeight == NoWaterAbove {
				cond = true
			} else {
				wy := y
				if op.flag != 0 {
					wy += ctx.StoneDepthAbove
				}
				cond = wy >= ctx.WaterHeight+int(op.a)+ctx.SurfaceDepth*int(op.b)
			}

		case opYAbove:
			yy := y
			if op.flag != 0 {
				yy += ctx.StoneDepthAbove
			}
			cond = yy >= int(op.a)+ctx.SurfaceDepth*int(op.b)

		case opNoiseThreshold:
			slot := int(op.a)
			var v float64
			if slot < 64 {
				if ctx.noiseX != ctx.X || ctx.noiseZ != ctx.Z {
					ctx.noiseValid = 0
					ctx.noiseX, ctx.noiseZ = ctx.X, ctx.Z
				}
				bit := uint64(1) << uint(slot)
				if ctx.noiseValid&bit == 0 {
					v = s.noises[slot].GetValue(float64(ctx.X), 0, float64(ctx.Z))
					if slot < len(ctx.noiseBuf) {
						ctx.noiseBuf[slot] = v
					} else if slot < len(ctx.noiseValues) {
						ctx.noiseValues[slot] = v
					}
					ctx.noiseValid |= bit
				} else if slot < len(ctx.noiseBuf) {
					v = ctx.noiseBuf[slot]
				} else {
					v = ctx.noiseValues[slot]
				}
			} else {
				v = s.noises[slot].GetValue(float64(ctx.X), 0, float64(ctx.Z))
			}
			rng := s.noiseRanges[op.b]
			cond = v >= rng[0] && v <= rng[1]

		case opVerticalGradient:
			if y <= int(op.a) {
				cond = true
			} else if y >= int(op.b) {
				cond = false
			} else {
				cond = s.gradients[op.flag].evalBand(ctx.X, y, ctx.Z, int(op.a), int(op.b))
			}

		case opSteep:
			cond = ctx.Steep

		case opHole:
			cond = ctx.SurfaceDepth <= 0

		case opTemperature:
			if !biomeLoaded {
				biome = ctx.Biome()
				biomeLoaded = true
			}
			seaLevel := ctx.SeaLevel
			if seaLevel == 0 {
				seaLevel = 63
			}
			cond = ColdEnoughToSnowAt(biome, ctx.X, y, ctx.Z, seaLevel)
		}

		if cond == op.negate {
			pc = int(op.skip)
		} else {
			pc++
		}
	}
	return 0, false
}

// surfaceParser carries the seed-dependent state a rule tree needs while it is
// being built: where to get noises and random factories, and the world's height
// bounds for resolving vertical anchors.
type surfaceParser struct {
	loader       *Loader
	minY, height int
	noises       []*NormalNoise
	noiseSlots   map[string]int
}

// noiseSlot returns the per-column cache index for a named noise, loading and
// seeding it on first use.
func (p *surfaceParser) noiseSlot(name string) (int, error) {
	if slot, ok := p.noiseSlots[name]; ok {
		return slot, nil
	}
	n, err := p.loader.noiseField(name)
	if err != nil {
		return 0, err
	}
	slot := len(p.noises)
	p.noises = append(p.noises, n)
	p.noiseSlots[name] = slot
	return slot, nil
}

// resolveAnchor is VerticalAnchor.resolveY.
func (p *surfaceParser) resolveAnchor(a anchorJSON) int {
	return resolveAnchorY(a, p.minY, p.height)
}

// resolveAnchorY is VerticalAnchor.resolveY against explicit world bounds. The
// carver configs use the same anchor shape as the surface rules.
func resolveAnchorY(a anchorJSON, minY, height int) int {
	switch a.kind {
	case anchorAboveBottom:
		return minY + a.value
	case anchorBelowTop:
		return minY + height - 1 - a.value
	default:
		return a.value
	}
}

func (p *surfaceParser) parseRule(raw json.RawMessage) (SurfaceRule, error) {
	var obj struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	switch obj.Type {
	case "minecraft:block":
		var b struct {
			Result struct {
				Name       string            `json:"Name"`
				Properties map[string]string `json:"Properties"`
			} `json:"result_state"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, err
		}
		state, ok := surfaceBlockID(b.Result.Name, b.Result.Properties)
		if !ok {
			return nil, fmt.Errorf("surface: no block-state ID for %q %v", b.Result.Name, b.Result.Properties)
		}
		return blockRule{state: state}, nil

	case "minecraft:sequence":
		var s struct {
			Sequence []json.RawMessage `json:"sequence"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		rules := make([]SurfaceRule, 0, len(s.Sequence))
		for _, child := range s.Sequence {
			r, err := p.parseRule(child)
			if err != nil {
				return nil, err
			}
			rules = append(rules, r)
		}
		return sequenceRule{rules: rules}, nil

	case "minecraft:condition":
		var c struct {
			IfTrue json.RawMessage `json:"if_true"`
			Then   json.RawMessage `json:"then_run"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		test, err := p.parseCondition(c.IfTrue)
		if err != nil {
			return nil, err
		}
		then, err := p.parseRule(c.Then)
		if err != nil {
			return nil, err
		}
		return conditionRule{test: test, then: then}, nil

	case "minecraft:bandlands":
		bands, err := p.loader.clayBands()
		if err != nil {
			return nil, err
		}
		return bandlandsRule{bands: bands}, nil
	}
	return nil, fmt.Errorf("surface: unknown rule type %q", obj.Type)
}

// parseCondition parses an if_true condition node into a ConditionTest.
func (p *surfaceParser) parseCondition(raw json.RawMessage) (ConditionTest, error) {
	var obj struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	switch obj.Type {
	case "minecraft:biome":
		var b struct {
			Is []string `json:"biome_is"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, err
		}
		return biomeTest{allowed: b.Is}, nil

	case "minecraft:steep":
		return steepTest{}, nil

	case "minecraft:hole":
		return holeTest{}, nil

	case "minecraft:water":
		var w struct {
			Offset          int  `json:"offset"`
			SurfaceDepthMul int  `json:"surface_depth_multiplier"`
			AddStoneDepth   bool `json:"add_stone_depth"`
		}
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, err
		}
		return waterTest{offset: w.Offset, surfaceDepthMul: w.SurfaceDepthMul, addStoneDepth: w.AddStoneDepth}, nil

	case "minecraft:temperature":
		return temperatureTest{}, nil

	case "minecraft:stone_depth":
		var s struct {
			SurfaceType     string `json:"surface_type"`
			Offset          int    `json:"offset"`
			AddSurfaceDepth bool   `json:"add_surface_depth"`
			SecondaryRange  int    `json:"secondary_depth_range"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return stoneDepthTest{surfaceType: s.SurfaceType, offset: s.Offset, addSurfaceDepth: s.AddSurfaceDepth, secondaryRange: s.SecondaryRange}, nil

	case "minecraft:noise_threshold":
		var n struct {
			Min   float64 `json:"min_threshold"`
			Max   float64 `json:"max_threshold"`
			Noise string  `json:"noise"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		slot, err := p.noiseSlot(n.Noise)
		if err != nil {
			return nil, fmt.Errorf("noise_threshold %q: %w", n.Noise, err)
		}
		return noiseThresholdTest{min: n.Min, max: n.Max, slot: slot}, nil

	case "minecraft:y_above":
		var y struct {
			AddStoneDepth   bool       `json:"add_stone_depth"`
			SurfaceDepthMul int        `json:"surface_depth_multiplier"`
			Anchor          anchorJSON `json:"anchor"`
		}
		if err := json.Unmarshal(raw, &y); err != nil {
			return nil, err
		}
		return yAboveTest{
			anchorY:         p.resolveAnchor(y.Anchor),
			addStoneDepth:   y.AddStoneDepth,
			surfaceDepthMul: y.SurfaceDepthMul,
		}, nil

	case "minecraft:not":
		var n struct {
			Invert json.RawMessage `json:"invert"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		inner, err := p.parseCondition(n.Invert)
		if err != nil {
			return nil, err
		}
		return notTest{inner: inner}, nil

	case "minecraft:vertical_gradient":
		var v struct {
			RandomName      string     `json:"random_name"`
			TrueAtAndBelow  anchorJSON `json:"true_at_and_below"`
			FalseAtAndAbove anchorJSON `json:"false_at_and_above"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		if v.RandomName == "" {
			return nil, fmt.Errorf("vertical_gradient: missing random_name")
		}
		return verticalGradientTest{
			trueAtAndBelow:  p.resolveAnchor(v.TrueAtAndBelow),
			falseAtAndAbove: p.resolveAnchor(v.FalseAtAndAbove),
			random:          p.loader.rs.Positional().FromHashOf(v.RandomName).ForkPositional(),
		}, nil

	case "minecraft:above_preliminary_surface":
		return abovePreliminarySurfaceTest{}, nil
	}
	return nil, fmt.Errorf("surface: unknown condition type %q", obj.Type)
}

// anchorJSON decodes a VerticalAnchor: exactly one of absolute, above_bottom or
// below_top.
type anchorJSON struct {
	kind  anchorKind
	value int
}

type anchorKind int

const (
	anchorAbsolute anchorKind = iota
	anchorAboveBottom
	anchorBelowTop
)

func (a *anchorJSON) UnmarshalJSON(data []byte) error {
	var m map[string]int
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	for key, kind := range map[string]anchorKind{
		"absolute":     anchorAbsolute,
		"above_bottom": anchorAboveBottom,
		"below_top":    anchorBelowTop,
	} {
		if v, ok := m[key]; ok {
			a.kind, a.value = kind, v
			return nil
		}
	}
	return fmt.Errorf("surface: anchor has none of absolute/above_bottom/below_top")
}

// ---- Loader ------------------------------------------------------------

// loadSurfaceRuleSet parses the overworld surface_rule tree, binding its
// conditions to this loader's seeded RandomState.
func (l *Loader) loadSurfaceRuleSet(minY, height int) (*SurfaceRuleSet, error) {
	return l.loadSurfaceRuleSetFrom("data/overworld.json", minY, height)
}

func (l *Loader) loadSurfaceRuleSetFrom(file string, minY, height int) (*SurfaceRuleSet, error) {
	var doc struct {
		SurfaceRule json.RawMessage `json:"surface_rule"`
	}
	if err := l.readJSON(file, &doc); err != nil {
		return nil, err
	}
	return l.parseSurfaceRuleSet(doc.SurfaceRule, minY, height)
}

func (l *Loader) parseSurfaceRuleSet(raw json.RawMessage, minY, height int) (*SurfaceRuleSet, error) {
	p := &surfaceParser{loader: l, minY: minY, height: height, noiseSlots: map[string]int{}}
	root, err := p.parseRule(raw)
	if err != nil {
		return nil, err
	}
	var comp surfaceCompiler
	comp.compile(root)
	rs := &SurfaceRuleSet{
		root:        root,
		noises:      p.noises,
		ops:         comp.ops,
		biomes:      comp.biomes,
		noiseRanges: comp.noiseRanges,
		gradients:   comp.gradients,
		bands:       comp.bands,
	}
	n := len(comp.ops)
	if n >= 5 &&
		comp.ops[0].kind == opVerticalGradient && !comp.ops[0].negate && comp.ops[0].skip == 2 && comp.ops[0].a < comp.ops[0].b &&
		comp.ops[1].kind == opBlock &&
		comp.ops[2].kind == opAbovePrelim && !comp.ops[2].negate && int(comp.ops[2].skip) == n-2 &&
		comp.ops[n-2].kind == opVerticalGradient && !comp.ops[n-2].negate && int(comp.ops[n-2].skip) == n && comp.ops[n-2].a < comp.ops[n-2].b &&
		comp.ops[n-1].kind == opBlock {
		rs.hasUndergroundFast = true
		rs.fastLeadLo = int(comp.ops[0].a)
		rs.fastLeadHi = int(comp.ops[0].b)
		rs.fastLeadGradIdx = comp.ops[0].flag
		rs.fastLeadState = uint16(comp.ops[1].a)
		rs.fastTrailLo = int(comp.ops[n-2].a)
		rs.fastTrailHi = int(comp.ops[n-2].b)
		rs.fastTrailGradIdx = comp.ops[n-2].flag
		rs.fastTrailState = uint16(comp.ops[n-1].a)
	}
	return rs, nil
}
