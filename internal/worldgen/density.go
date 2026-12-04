package worldgen

import (
	"math"
	"reflect"
	"sync/atomic"
)

// FunctionContext is the sample point for a density function (block coords).
// During chunk generation, interp holds the precomputed cell-interpolated value
// for each Interpolated node (indexed by node); it is nil for plain evaluation.
type FunctionContext struct {
	X, Y, Z float64
	interp  []float64
}

// WithInterp returns a copy of c carrying the given per-node interpolated values.
func (c FunctionContext) WithInterp(v []float64) FunctionContext {
	c.interp = v
	return c
}

// Interpolated marks a sub-function that vanilla samples on the cell-corner grid
// and trilinearly interpolates (the heavy 3D terrain noise). During generation
// the value is looked up by Index; otherwise the inner function is evaluated.
type Interpolated struct {
	Inner DensityFunction
	Index int
}

func (n *Interpolated) Compute(c FunctionContext) float64 {
	if c.interp != nil {
		return c.interp[n.Index]
	}
	return n.Inner.Compute(c)
}

const (
	cache2DWidth = 64
	cache2DSize  = cache2DWidth * cache2DWidth // 4096 direct-mapped entries
)

type cache2DEntry struct {
	xb, zb uint64
	val    float64
}

// cache2D memoizes a pure 2D (X, Z) density function (flat_cache / cache_2d)
// in a lock-free direct-mapped table keyed on exact IEEE-754 (X, Z) bits.
// Using atomic.Pointer slots eliminates mutex contention under high concurrency
// (e.g., 128-goroutine stronghold ring search and parallel chunk workers) and
// performs zero allocations on cache hits; the slot hash maps any 64x64 block
// region (4x4 chunks) and any 16x16 chunk quart-aligned grid collision-free
// while preserving bit-exact results.
type cache2D struct {
	inner DensityFunction
	slots [cache2DSize]atomic.Pointer[cache2DEntry]
}

func newCache2D(inner DensityFunction) DensityFunction {
	switch inner.(type) {
	case *cache2D, *EndIslandDF, Constant:
		return inner
	}
	if !isPure2D(inner) {
		return inner
	}
	return &cache2D{inner: inner}
}

func (n *cache2D) computeXZ(x, z float64) float64 {
	xb := math.Float64bits(x)
	zb := math.Float64bits(z)
	ix := uint64(int64(x))
	iz := uint64(int64(z))
	hx := (ix ^ ((ix >> 6) & 3)) & (cache2DWidth - 1)
	hz := (iz ^ ((iz >> 6) & 3)) & (cache2DWidth - 1)
	slot := (hx << 6) | hz
	if ent := n.slots[slot].Load(); ent != nil && ent.xb == xb && ent.zb == zb {
		return ent.val
	}
	v := n.inner.Compute(FunctionContext{X: x, Y: 0, Z: z})
	n.slots[slot].Store(&cache2DEntry{xb: xb, zb: zb, val: v})
	return v
}

func (n *cache2D) Compute(c FunctionContext) float64 {
	return n.computeXZ(c.X, c.Z)
}

// isPure2D reports whether df depends solely on (c.X, c.Z) and never reads c.Y
// or c.interp, making (X, Z) memoization mathematically bit-exact.
func isPure2D(df DensityFunction) bool {
	switch n := df.(type) {
	case Constant, ShiftA, ShiftB, *cache2D, *EndIslandDF:
		return true
	case NoiseDF:
		return n.YScale == 0
	case ShiftedNoise:
		if n.YScale != 0 {
			return false
		}
		if cy, ok := n.ShiftY.(Constant); !ok || float64(cy) != 0 {
			return false
		}
		return isPure2D(n.ShiftX) && isPure2D(n.ShiftZ)
	case *dfNode:
		if n.op <= opBinMax {
			return isPure2D(n.a) && isPure2D(n.b)
		}
		return isPure2D(n.a)
	case RangeChoice:
		return isPure2D(n.Input) && isPure2D(n.WhenInRange) && isPure2D(n.WhenOutOfRange)
	case *CubicSpline:
		if !isPure2D(n.coordinate) {
			return false
		}
		for _, v := range n.values {
			if !isPure2D(v) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// DensityFunction is a node in the density-function tree. Compute returns the
// density at the given point; positive conventionally means "solid".
type DensityFunction interface {
	Compute(c FunctionContext) float64
}

// Constant is a fixed value.
type Constant float64

func (c Constant) Compute(FunctionContext) float64 { return float64(c) }

type dfOp uint8

const (
	opBinAdd dfOp = iota
	opBinMul
	opBinMin
	opBinMax
	opUnAbs
	opUnSquare
	opUnCube
	opUnHalfNeg
	opUnQuarterNeg
	opUnInvert
	opUnSqueeze
	opUnClamp
)

// dfNode is the concrete AST node for all binary and unary density ops.
// On first Compute it lazily compiles its entire reachable sub-DAG into a
// lock-free *compiledDF with zero interface dispatch, stack-allocated per-call
// DAG CSE, and specialized fast evaluators for cell-interpolated evaluation.
type dfNode struct {
	op       dfOp
	a, b     DensityFunction
	min, max float64
	compiled atomic.Pointer[compiledDF]
}

//go:noinline
func (n *dfNode) initCompiled() *compiledDF {
	cd := compileDF(n)
	n.compiled.Store(cd)
	return cd
}

func (n *dfNode) evalPtr(c *FunctionContext) float64 {
	cd := n.compiled.Load()
	if cd == nil {
		cd = n.initCompiled()
	}
	if c.interp != nil && cd.fastKind != interpFastNone {
		return cd.evalInterpFast(c.interp)
	}
	if !cd.hasCS {
		return cd.evalNoCSE(cd.root, c)
	}
	return cd.evalWithCSE(c)
}

//go:noinline
func (cd *compiledDF) evalSlow(c FunctionContext) float64 {
	if !cd.hasCS {
		return cd.evalNoCSE(cd.root, &c)
	}
	return cd.evalWithCSE(&c)
}

func (n *dfNode) Compute(c FunctionContext) float64 {
	cd := n.compiled.Load()
	if cd == nil {
		cd = n.initCompiled()
	}
	if c.interp != nil {
		switch cd.fastKind {
		case interpFastOverworldFinal:
			interp := c.interp
			_ = interp[cd.maxIdx]
			d := cd.c0 * interp[cd.i0]
			if d < -1 {
				d = -1
			} else if d > 1 {
				d = 1
			}
			v1 := d/2.0 - d*d*d/24.0

			rIn := interp[cd.i1]
			var v2 float64
			if rIn >= cd.rMin && rIn < cd.rMax {
				v2 = cd.cIn
			} else {
				a3 := math.Abs(interp[cd.i3])
				a4 := math.Abs(interp[cd.i4])
				m := a4
				if a3 > a4 {
					m = a3
				}
				v2 = interp[cd.i2] + cd.c1*m
			}
			if v1 < v2 {
				return v1
			}
			return v2
		case interpFastSqueezeMul:
			d := cd.c0 * c.interp[cd.i0]
			if d < -1 {
				d = -1
			} else if d > 1 {
				d = 1
			}
			return d/2.0 - d*d*d/24.0
		}
	}
	return cd.evalSlow(c)
}

// Add, Mul, Min, Max combine two density functions pointwise.
func Add(a, b DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		if cb, ok := b.(Constant); ok {
			return Constant(float64(ca) + float64(cb))
		}
	}
	return &dfNode{op: opBinAdd, a: a, b: b}
}

func Mul(a, b DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		if cb, ok := b.(Constant); ok {
			return Constant(float64(ca) * float64(cb))
		}
	}
	return &dfNode{op: opBinMul, a: a, b: b}
}

func Min(a, b DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		if cb, ok := b.(Constant); ok {
			if ca < cb {
				return ca
			}
			return cb
		}
	}
	return &dfNode{op: opBinMin, a: a, b: b}
}

func Max(a, b DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		if cb, ok := b.(Constant); ok {
			if ca > cb {
				return ca
			}
			return cb
		}
	}
	return &dfNode{op: opBinMax, a: a, b: b}
}

// YClampedGradient is the y_clamped_gradient node: a linear map of Y from
// [fromY, toY] onto [fromV, toV], clamped outside that range.
type YClampedGradient struct {
	FromY, ToY, FromV, ToV float64
}

func (g YClampedGradient) Compute(c FunctionContext) float64 {
	return clampedMap(c.Y, g.FromY, g.ToY, g.FromV, g.ToV)
}

// NoiseDF samples a NormalNoise, scaling the input coordinates (the "noise" /
// "shifted_noise" family, without the shift inputs).
type NoiseDF struct {
	Noise           *NormalNoise
	XZScale, YScale float64
}

func (n NoiseDF) Compute(c FunctionContext) float64 {
	return n.Noise.GetValue(c.X*n.XZScale, c.Y*n.YScale, c.Z*n.XZScale)
}

// Abs, Square, Cube, HalfNegative, QuarterNegative, Squeeze are the unary
// transforms used by the vanilla density tree.
func Abs(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		return Constant(math.Abs(float64(ca)))
	}
	return &dfNode{op: opUnAbs, a: a}
}

func Square(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		x := float64(ca)
		return Constant(x * x)
	}
	return &dfNode{op: opUnSquare, a: a}
}

func Cube(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		x := float64(ca)
		return Constant(x * x * x)
	}
	return &dfNode{op: opUnCube, a: a}
}

func HalfNegative(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		x := float64(ca)
		if x > 0 {
			return ca
		}
		return Constant(x * 0.5)
	}
	return &dfNode{op: opUnHalfNeg, a: a}
}

func QuarterNegative(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		x := float64(ca)
		if x > 0 {
			return ca
		}
		return Constant(x * 0.25)
	}
	return &dfNode{op: opUnQuarterNeg, a: a}
}

// Invert is the reciprocal transform (DensityFunctions.Mapped.Type.INVERT):
// 1/x, not negation. The overworld's preliminary_surface_level upper bound is
// the only place it appears.
func Invert(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		return Constant(1.0 / float64(ca))
	}
	return &dfNode{op: opUnInvert, a: a}
}

func Squeeze(a DensityFunction) DensityFunction {
	if ca, ok := a.(Constant); ok {
		d := clamp(float64(ca), -1, 1)
		return Constant(d/2.0 - d*d*d/24.0)
	}
	return &dfNode{op: opUnSqueeze, a: a}
}

// Clamp constrains a density function to [min, max].
func Clamp(a DensityFunction, min, max float64) DensityFunction {
	if ca, ok := a.(Constant); ok {
		return Constant(clamp(float64(ca), min, max))
	}
	return &dfNode{op: opUnClamp, a: a, min: min, max: max}
}

// RangeChoice picks whenInRange if input is within [min, max), else whenOut.
type RangeChoice struct {
	Input          DensityFunction
	Min, Max       float64
	WhenInRange    DensityFunction
	WhenOutOfRange DensityFunction
}

func (r RangeChoice) Compute(c FunctionContext) float64 {
	var d float64
	switch in := r.Input.(type) {
	case YClampedGradient:
		d = clampedMap(c.Y, in.FromY, in.ToY, in.FromV, in.ToV)
	case *Interpolated:
		if c.interp != nil {
			d = c.interp[in.Index]
		} else {
			d = in.Inner.Compute(c)
		}
	case *dfNode:
		d = in.evalPtr(&c)
	default:
		d = r.Input.Compute(c)
	}
	if d >= r.Min && d < r.Max {
		switch w := r.WhenInRange.(type) {
		case NoiseDF:
			return w.Noise.GetValue(c.X*w.XZScale, c.Y*w.YScale, c.Z*w.XZScale)
		case Constant:
			return float64(w)
		case *dfNode:
			return w.evalPtr(&c)
		default:
			return r.WhenInRange.Compute(c)
		}
	}
	switch w := r.WhenOutOfRange.(type) {
	case Constant:
		return float64(w)
	case *dfNode:
		return w.evalPtr(&c)
	default:
		return r.WhenOutOfRange.Compute(c)
	}
}

// ShiftedNoise samples a NormalNoise at coordinates scaled and offset by shift
// density functions (the workhorse of climate/terrain inputs).
type ShiftedNoise struct {
	ShiftX, ShiftY, ShiftZ DensityFunction
	XZScale, YScale        float64
	Noise                  *NormalNoise
}

func (s ShiftedNoise) Compute(c FunctionContext) float64 {
	var sx, sy, sz float64
	switch t := s.ShiftX.(type) {
	case *cache2D:
		sx = t.computeXZ(c.X, c.Z)
	case Constant:
		sx = float64(t)
	default:
		sx = s.ShiftX.Compute(c)
	}
	switch t := s.ShiftY.(type) {
	case Constant:
		sy = float64(t)
	default:
		sy = s.ShiftY.Compute(c)
	}
	switch t := s.ShiftZ.(type) {
	case *cache2D:
		sz = t.computeXZ(c.X, c.Z)
	case Constant:
		sz = float64(t)
	default:
		sz = s.ShiftZ.Compute(c)
	}
	return s.Noise.GetValue(c.X*s.XZScale+sx, c.Y*s.YScale+sy, c.Z*s.XZScale+sz)
}

// shiftNoise samples the offset noise at quarter scale, times four.
func shiftNoise(noise *NormalNoise, x, y, z float64) float64 {
	return noise.GetValue(x*0.25, y*0.25, z*0.25) * 4.0
}

// ShiftA shifts along X/Z (used by shift_x): noise(x, 0, z).
type ShiftA struct{ Noise *NormalNoise }

func (s ShiftA) Compute(c FunctionContext) float64 { return shiftNoise(s.Noise, c.X, 0, c.Z) }

// ShiftB shifts with swapped axes (used by shift_z): noise(z, x, 0).
type ShiftB struct{ Noise *NormalNoise }

func (s ShiftB) Compute(c FunctionContext) float64 { return shiftNoise(s.Noise, c.Z, c.X, 0) }

// WeirdScaledSampler scales a noise sample by a rarity derived from an input
// density function (used by the spaghetti caves).
type WeirdScaledSampler struct {
	Input  DensityFunction
	Noise  *NormalNoise
	Rarity func(float64) float64
}

func (w WeirdScaledSampler) Compute(c FunctionContext) float64 {
	rarity := w.Rarity(w.Input.Compute(c))
	return rarity * math.Abs(w.Noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
}

// SpaghettiRarity2D is the type_2 rarity mapping.
func SpaghettiRarity2D(v float64) float64 {
	switch {
	case v < -0.75:
		return 0.5
	case v < -0.5:
		return 0.75
	case v < 0.5:
		return 1.0
	case v < 0.75:
		return 2.0
	default:
		return 3.0
	}
}

// SpaghettiRarity3D is the type_1 rarity mapping.
func SpaghettiRarity3D(v float64) float64 {
	switch {
	case v < -0.5:
		return 0.75
	case v < 0.0:
		return 1.0
	case v < 0.5:
		return 1.5
	default:
		return 2.0
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// clampedMap linearly maps v from [inMin,inMax] to [outMin,outMax], clamped.
func clampedMap(v, inMin, inMax, outMin, outMax float64) float64 {
	if v <= inMin {
		return outMin
	}
	if v >= inMax {
		return outMax
	}
	t := (v - inMin) / (inMax - inMin)
	return outMin + t*(outMax-outMin)
}

// ============================================================================
// Compiled flat DAG evaluator with stack-allocated per-call CSE and
// specialized cell-interpolated fast paths.
// ============================================================================

var (
	spaghettiRarity2DPtr = reflect.ValueOf(SpaghettiRarity2D).Pointer()
	spaghettiRarity3DPtr = reflect.ValueOf(SpaghettiRarity3D).Pointer()
)

type irOp uint8

const (
	irConst irOp = iota
	irAdd
	irAddConst // eval(a) + f0
	irMul
	irMulConst // eval(a) * f0
	irAffine   // f0 + f1*eval(a) (bit-exact with Add(f0, Mul(f1, a)))
	irYSlide   // f0 + clampedMap(Y, f2..f5)*(f1 + eval(a))
	irMin
	irMax
	irAbs
	irSquare
	irCube
	irHalfNeg
	irQuarterNeg
	irInvert
	irSqueeze
	irClamp
	irYGrad
	irNoise
	irNoise2D
	irShiftedNoise
	irShiftA
	irShiftB
	irBlended
	irWeird2D
	irWeird3D
	irWeirdFn
	irRangeChoice
	irSpline
	irCache2D
	irInterp
	irEndIsland
	irExternal
)

type irNode struct {
	op       irOp
	cseSlot  int8 // -1 when not shared; 0..31 for stack-memoized CSE slot
	a, b, c3 int32
	interpIx int32
	f0, f1   float64
	f2, f3   float64
	f4, f5   float64
	f6, f7   float64
	noise    *NormalNoise
	blended  *BlendedNoise
	spline   *compiledSpline
	cache    *cache2D
	endIsl   *EndIslandDF
	rarityFn func(float64) float64
	extDF    DensityFunction
}

type interpFastKind uint8

const (
	interpFastNone interpFastKind = iota
	interpFastSqueezeMul
	interpFastOverworldFinal
)

type compiledDF struct {
	nodes []irNode
	root  int32
	hasCS bool // true if any node uses a CSE slot

	// Specialized fast path when c.interp != nil (used 98,304 times per chunk
	// in fillVanillaColumn and on every block of Nether/End columns).
	fastKind    interpFastKind
	i0, i1, i2  int
	i3, i4      int
	maxIdx      int
	c0, c1, cIn float64
	rMin, rMax  float64
}

func matchSqueezeMulInterp(df DensityFunction) (c0 float64, idx int, ok bool) {
	sq, ok := df.(*dfNode)
	if !ok || sq.op != opUnSqueeze {
		return 0, 0, false
	}
	mul, ok := sq.a.(*dfNode)
	if !ok || mul.op != opBinMul {
		return 0, 0, false
	}
	if ca, ok := mul.a.(Constant); ok {
		if in, ok := mul.b.(*Interpolated); ok {
			return float64(ca), in.Index, true
		}
	}
	if cb, ok := mul.b.(Constant); ok {
		if in, ok := mul.a.(*Interpolated); ok {
			return float64(cb), in.Index, true
		}
	}
	return 0, 0, false
}

func matchAbsInterp(df DensityFunction) (int, bool) {
	n, ok := df.(*dfNode)
	if !ok || n.op != opUnAbs {
		return 0, false
	}
	in, ok := n.a.(*Interpolated)
	if !ok {
		return 0, false
	}
	return in.Index, true
}

func matchOverworldFinal(root *dfNode, cd *compiledDF) bool {
	if root.op != opBinMin {
		return false
	}
	c0, i0, ok := matchSqueezeMulInterp(root.a)
	if !ok {
		return false
	}
	rc, ok := root.b.(RangeChoice)
	if !ok {
		return false
	}
	in1, ok := rc.Input.(*Interpolated)
	if !ok {
		return false
	}
	cIn, ok := rc.WhenInRange.(Constant)
	if !ok {
		return false
	}
	addN, ok := rc.WhenOutOfRange.(*dfNode)
	if !ok || addN.op != opBinAdd {
		return false
	}
	in2, ok := addN.a.(*Interpolated)
	if !ok {
		return false
	}
	mulN, ok := addN.b.(*dfNode)
	if !ok || mulN.op != opBinMul {
		return false
	}
	c1, ok := mulN.a.(Constant)
	if !ok {
		return false
	}
	maxN, ok := mulN.b.(*dfNode)
	if !ok || maxN.op != opBinMax {
		return false
	}
	i3, ok := matchAbsInterp(maxN.a)
	if !ok {
		return false
	}
	i4, ok := matchAbsInterp(maxN.b)
	if !ok {
		return false
	}
	maxIdx := i0
	for _, v := range [4]int{in1.Index, in2.Index, i3, i4} {
		if v > maxIdx {
			maxIdx = v
		}
	}
	cd.fastKind = interpFastOverworldFinal
	cd.c0 = c0
	cd.i0 = i0
	cd.i1 = in1.Index
	cd.rMin = rc.Min
	cd.rMax = rc.Max
	cd.cIn = float64(cIn)
	cd.i2 = in2.Index
	cd.c1 = float64(c1)
	cd.i3 = i3
	cd.i4 = i4
	cd.maxIdx = maxIdx
	return true
}

func isPureKnownTree(df DensityFunction) bool {
	switch n := df.(type) {
	case Constant, YClampedGradient, NoiseDF, ShiftA, ShiftB, *BlendedNoise, *cache2D, *EndIslandDF:
		return true
	case *dfNode:
		if n.op <= opBinMax {
			return isPureKnownTree(n.a) && isPureKnownTree(n.b)
		}
		return isPureKnownTree(n.a)
	case RangeChoice:
		return isPureKnownTree(n.Input) && isPureKnownTree(n.WhenInRange) && isPureKnownTree(n.WhenOutOfRange)
	case ShiftedNoise:
		return isPureKnownTree(n.ShiftX) && isPureKnownTree(n.ShiftY) && isPureKnownTree(n.ShiftZ)
	case WeirdScaledSampler:
		return isPureKnownTree(n.Input)
	case *CubicSpline:
		if !isPureKnownTree(n.coordinate) {
			return false
		}
		for _, v := range n.values {
			if !isPureKnownTree(v) {
				return false
			}
		}
		return true
	case *Interpolated:
		return isPureKnownTree(n.Inner)
	default:
		return false
	}
}

type dfCompiler struct {
	rootIs2D bool
	counts   map[any]int
	emitted  map[any]int32
	noise2D  map[NoiseDF]*cache2D
	nodes    []irNode
	nextCSE  int8
}

// cseKeyFor returns a comparable map key if df is a non-trivial pure node
// eligible for per-call DAG CSE, or nil otherwise.
func cseKeyFor(df DensityFunction) any {
	switch n := df.(type) {
	case *dfNode:
		if isPureKnownTree(n) {
			return n
		}
	case NoiseDF:
		return n
	case ShiftA:
		return n
	case ShiftB:
		return n
	case *BlendedNoise:
		return n
	case *CubicSpline:
		if isPureKnownTree(n) {
			return n
		}
	case *cache2D:
		return n
	case *EndIslandDF:
		return n
	}
	return nil
}

func (c *dfCompiler) isShared(df DensityFunction) bool {
	key := cseKeyFor(df)
	return key != nil && c.counts[key] >= 2
}

func (c *dfCompiler) countRefs(df DensityFunction) {
	if key := cseKeyFor(df); key != nil {
		c.counts[key]++
		if c.counts[key] > 1 {
			return
		}
	}
	switch n := df.(type) {
	case *dfNode:
		c.countRefs(n.a)
		if n.op <= opBinMax {
			c.countRefs(n.b)
		}
	case RangeChoice:
		c.countRefs(n.Input)
		c.countRefs(n.WhenInRange)
		c.countRefs(n.WhenOutOfRange)
	case ShiftedNoise:
		c.countRefs(n.ShiftX)
		c.countRefs(n.ShiftY)
		c.countRefs(n.ShiftZ)
	case WeirdScaledSampler:
		c.countRefs(n.Input)
	case *Interpolated:
		c.countRefs(n.Inner)
	}
}

// tryMatchAddConstMul checks whether rhs (which must not be CSE-shared) is:
//   - Mul(Constant(k2), x) -> irAffine: k1 + k2*x
//   - Mul(YClampedGradient, Add(Constant(k2), x)) -> irYSlide: k1 + yGrad*(k2+x)
func (c *dfCompiler) tryEmitAddFused(k1 float64, rhs DensityFunction, node *irNode) bool {
	mul, ok := rhs.(*dfNode)
	if !ok || mul.op != opBinMul || c.isShared(mul) {
		return false
	}
	// Pattern 1: k1 + k2*x
	if k2, ok := mul.a.(Constant); ok {
		node.op = irAffine
		node.f0 = k1
		node.f1 = float64(k2)
		node.a = c.emit(mul.b)
		return true
	}
	if k2, ok := mul.b.(Constant); ok {
		node.op = irAffine
		node.f0 = k1
		node.f1 = float64(k2)
		node.a = c.emit(mul.a)
		return true
	}
	// Pattern 2: k1 + yGrad*(k2 + x) (Overworld/Nether/End top/bottom slide)
	var yg YClampedGradient
	var other DensityFunction
	if g, ok := mul.a.(YClampedGradient); ok {
		yg, other = g, mul.b
	} else if g, ok := mul.b.(YClampedGradient); ok {
		yg, other = g, mul.a
	} else {
		return false
	}
	add2, ok := other.(*dfNode)
	if !ok || add2.op != opBinAdd || c.isShared(add2) {
		return false
	}
	var k2 float64
	var inner DensityFunction
	if ck, ok := add2.a.(Constant); ok {
		k2, inner = float64(ck), add2.b
	} else if ck, ok := add2.b.(Constant); ok {
		k2, inner = float64(ck), add2.a
	} else {
		return false
	}
	node.op = irYSlide
	node.f0 = k1
	node.f1 = k2
	node.f2 = yg.FromY
	node.f3 = yg.ToY
	node.f4 = yg.FromV
	node.f5 = yg.ToV
	node.f6 = yg.ToY - yg.FromY
	node.f7 = yg.ToV - yg.FromV
	node.a = c.emit(inner)
	return true
}

func (c *dfCompiler) emit(df DensityFunction) int32 {
	key := cseKeyFor(df)
	shared := key != nil && c.counts[key] >= 2
	if shared {
		if idx, ok := c.emitted[key]; ok {
			return idx
		}
	}

	var node irNode
	node.cseSlot = -1

	switch n := df.(type) {
	case Constant:
		node.op = irConst
		node.f0 = float64(n)
	case YClampedGradient:
		node.op = irYGrad
		node.f0 = n.FromY
		node.f1 = n.ToY
		node.f2 = n.FromV
		node.f3 = n.ToV
		node.f4 = n.ToY - n.FromY
		node.f5 = n.ToV - n.FromV
	case NoiseDF:
		if n.YScale == 0.0 && !c.rootIs2D {
			cache := c.noise2D[n]
			if cache == nil {
				cache = &cache2D{inner: n}
				c.noise2D[n] = cache
			}
			node.op = irNoise2D
			node.cache = cache
			node.noise = n.Noise
			node.f0 = n.XZScale
		} else {
			node.op = irNoise
			node.noise = n.Noise
			node.f0 = n.XZScale
			node.f1 = n.YScale
		}
	case ShiftedNoise:
		node.op = irShiftedNoise
		node.a = c.emit(n.ShiftX)
		node.b = c.emit(n.ShiftY)
		node.c3 = c.emit(n.ShiftZ)
		node.f0 = n.XZScale
		node.f1 = n.YScale
		node.noise = n.Noise
	case ShiftA:
		node.op = irShiftA
		node.noise = n.Noise
	case ShiftB:
		node.op = irShiftB
		node.noise = n.Noise
	case *BlendedNoise:
		node.op = irBlended
		node.blended = n
	case WeirdScaledSampler:
		node.a = c.emit(n.Input)
		node.noise = n.Noise
		ptr := reflect.ValueOf(n.Rarity).Pointer()
		switch ptr {
		case spaghettiRarity2DPtr:
			node.op = irWeird2D
		case spaghettiRarity3DPtr:
			node.op = irWeird3D
		default:
			node.op = irWeirdFn
			node.rarityFn = n.Rarity
		}
	case RangeChoice:
		node.op = irRangeChoice
		node.a = c.emit(n.Input)
		node.b = c.emit(n.WhenInRange)
		node.c3 = c.emit(n.WhenOutOfRange)
		node.f0 = n.Min
		node.f1 = n.Max
	case *CubicSpline:
		node.op = irSpline
		node.spline = n.getCompiled()
	case *cache2D:
		node.op = irCache2D
		node.cache = n
	case *Interpolated:
		node.op = irInterp
		node.interpIx = int32(n.Index)
		node.a = c.emit(n.Inner)
	case *EndIslandDF:
		node.op = irEndIsland
		node.endIsl = n
	case *dfNode:
		switch n.op {
		case opBinAdd:
			if ca, ok := n.a.(Constant); ok {
				if !c.tryEmitAddFused(float64(ca), n.b, &node) {
					node.op = irAddConst
					node.a = c.emit(n.b)
					node.f0 = float64(ca)
				}
			} else if cb, ok := n.b.(Constant); ok {
				if !c.tryEmitAddFused(float64(cb), n.a, &node) {
					node.op = irAddConst
					node.a = c.emit(n.a)
					node.f0 = float64(cb)
				}
			} else {
				node.op = irAdd
				node.a = c.emit(n.a)
				node.b = c.emit(n.b)
			}
		case opBinMul:
			if ca, ok := n.a.(Constant); ok {
				node.op = irMulConst
				node.a = c.emit(n.b)
				node.f0 = float64(ca)
			} else if cb, ok := n.b.(Constant); ok {
				node.op = irMulConst
				node.a = c.emit(n.a)
				node.f0 = float64(cb)
			} else {
				node.op = irMul
				node.a = c.emit(n.a)
				node.b = c.emit(n.b)
			}
		case opBinMin:
			node.op = irMin
			node.a = c.emit(n.a)
			node.b = c.emit(n.b)
		case opBinMax:
			node.op = irMax
			node.a = c.emit(n.a)
			node.b = c.emit(n.b)
		case opUnAbs:
			node.op = irAbs
			node.a = c.emit(n.a)
		case opUnSquare:
			node.op = irSquare
			node.a = c.emit(n.a)
		case opUnCube:
			node.op = irCube
			node.a = c.emit(n.a)
		case opUnHalfNeg:
			node.op = irHalfNeg
			node.a = c.emit(n.a)
		case opUnQuarterNeg:
			node.op = irQuarterNeg
			node.a = c.emit(n.a)
		case opUnInvert:
			node.op = irInvert
			node.a = c.emit(n.a)
		case opUnSqueeze:
			node.op = irSqueeze
			node.a = c.emit(n.a)
		case opUnClamp:
			node.op = irClamp
			node.a = c.emit(n.a)
			node.f0 = n.min
			node.f1 = n.max
		}
	default:
		node.op = irExternal
		node.extDF = df
	}

	if shared && c.nextCSE < 32 {
		if node.op != irCache2D && node.op != irNoise2D {
			node.cseSlot = c.nextCSE
			c.nextCSE++
		}
	}

	idx := int32(len(c.nodes))
	c.nodes = append(c.nodes, node)
	if shared {
		c.emitted[key] = idx
	}
	return idx
}

func compileDF(root *dfNode) *compiledDF {
	cd := &compiledDF{}
	if c0, i0, ok := matchSqueezeMulInterp(root); ok {
		cd.fastKind = interpFastSqueezeMul
		cd.c0 = c0
		cd.i0 = i0
	} else {
		matchOverworldFinal(root, cd)
	}

	comp := dfCompiler{
		rootIs2D: isPure2D(root),
		counts:   make(map[any]int, 32),
		emitted:  make(map[any]int32, 16),
		noise2D:  make(map[NoiseDF]*cache2D, 4),
		nodes:    make([]irNode, 0, 32),
	}
	comp.countRefs(root)
	cd.root = comp.emit(root)
	cd.nodes = comp.nodes
	cd.hasCS = comp.nextCSE > 0
	return cd
}

func (cd *compiledDF) evalInterpFast(interp []float64) float64 {
	if cd.fastKind == interpFastOverworldFinal {
		_ = interp[cd.maxIdx]
		d := cd.c0 * interp[cd.i0]
		if d < -1 {
			d = -1
		} else if d > 1 {
			d = 1
		}
		v1 := d/2.0 - d*d*d/24.0

		rIn := interp[cd.i1]
		var v2 float64
		if rIn >= cd.rMin && rIn < cd.rMax {
			v2 = cd.cIn
		} else {
			a3 := math.Abs(interp[cd.i3])
			a4 := math.Abs(interp[cd.i4])
			m := a4
			if a3 > a4 {
				m = a3
			}
			v2 = interp[cd.i2] + cd.c1*m
		}
		if v1 < v2 {
			return v1
		}
		return v2
	}
	d := cd.c0 * interp[cd.i0]
	if d < -1 {
		d = -1
	} else if d > 1 {
		d = 1
	}
	return d/2.0 - d*d*d/24.0
}

func (cd *compiledDF) evalWithCSE(c *FunctionContext) float64 {
	var cseVals [32]float64
	var cseValid uint32
	return cd.evalCSE(cd.root, c, &cseVals, &cseValid)
}

func (cd *compiledDF) evalNoCSE(idx int32, c *FunctionContext) float64 {
	n := &cd.nodes[idx]
	switch n.op {
	case irConst:
		return n.f0
	case irAdd:
		return cd.evalNoCSE(n.a, c) + cd.evalNoCSE(n.b, c)
	case irAddConst:
		return cd.evalNoCSE(n.a, c) + n.f0
	case irMul:
		return cd.evalNoCSE(n.a, c) * cd.evalNoCSE(n.b, c)
	case irMulConst:
		return cd.evalNoCSE(n.a, c) * n.f0
	case irAffine:
		return n.f0 + n.f1*cd.evalNoCSE(n.a, c)
	case irYSlide:
		y := c.Y
		var g float64
		if y <= n.f2 {
			g = n.f4
		} else if y >= n.f3 {
			g = n.f5
		} else {
			t := (y - n.f2) / n.f6
			g = n.f4 + t*n.f7
		}
		return n.f0 + g*(n.f1+cd.evalNoCSE(n.a, c))
	case irMin:
		x := cd.evalNoCSE(n.a, c)
		y := cd.evalNoCSE(n.b, c)
		if x < y {
			return x
		}
		return y
	case irMax:
		x := cd.evalNoCSE(n.a, c)
		y := cd.evalNoCSE(n.b, c)
		if x > y {
			return x
		}
		return y
	case irAbs:
		return math.Abs(cd.evalNoCSE(n.a, c))
	case irSquare:
		x := cd.evalNoCSE(n.a, c)
		return x * x
	case irCube:
		x := cd.evalNoCSE(n.a, c)
		return x * x * x
	case irHalfNeg:
		x := cd.evalNoCSE(n.a, c)
		if x > 0 {
			return x
		}
		return x * 0.5
	case irQuarterNeg:
		x := cd.evalNoCSE(n.a, c)
		if x > 0 {
			return x
		}
		return x * 0.25
	case irInvert:
		return 1.0 / cd.evalNoCSE(n.a, c)
	case irSqueeze:
		d := cd.evalNoCSE(n.a, c)
		if d < -1 {
			d = -1
		} else if d > 1 {
			d = 1
		}
		return d/2.0 - d*d*d/24.0
	case irClamp:
		v := cd.evalNoCSE(n.a, c)
		if v < n.f0 {
			return n.f0
		}
		if v > n.f1 {
			return n.f1
		}
		return v
	case irYGrad:
		y := c.Y
		if y <= n.f0 {
			return n.f2
		}
		if y >= n.f1 {
			return n.f3
		}
		t := (y - n.f0) / n.f4
		return n.f2 + t*n.f5
	case irNoise:
		return n.noise.GetValue(c.X*n.f0, c.Y*n.f1, c.Z*n.f0)
	case irNoise2D:
		if c.Y*0 == 0 {
			return n.cache.computeXZ(c.X, c.Z)
		}
		return n.noise.GetValue(c.X*n.f0, c.Y*0.0, c.Z*n.f0)
	case irShiftedNoise:
		sx := cd.evalNoCSE(n.a, c)
		sy := cd.evalNoCSE(n.b, c)
		sz := cd.evalNoCSE(n.c3, c)
		return n.noise.GetValue(c.X*n.f0+sx, c.Y*n.f1+sy, c.Z*n.f0+sz)
	case irShiftA:
		return n.noise.GetValue(c.X*0.25, 0, c.Z*0.25) * 4.0
	case irShiftB:
		return n.noise.GetValue(c.Z*0.25, c.X*0.25, 0) * 4.0
	case irBlended:
		return n.blended.computeXYZ(c.X, c.Y, c.Z)
	case irWeird2D:
		rarity := SpaghettiRarity2D(cd.evalNoCSE(n.a, c))
		return rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irWeird3D:
		rarity := SpaghettiRarity3D(cd.evalNoCSE(n.a, c))
		return rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irWeirdFn:
		rarity := n.rarityFn(cd.evalNoCSE(n.a, c))
		return rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irRangeChoice:
		d := cd.evalNoCSE(n.a, c)
		if d >= n.f0 && d < n.f1 {
			return cd.evalNoCSE(n.b, c)
		}
		return cd.evalNoCSE(n.c3, c)
	case irSpline:
		return float64(n.spline.eval32(c))
	case irCache2D:
		return n.cache.computeXZ(c.X, c.Z)
	case irInterp:
		if c.interp != nil {
			return c.interp[n.interpIx]
		}
		return cd.evalNoCSE(n.a, c)
	case irEndIsland:
		return n.endIsl.Compute(*c)
	default:
		return n.extDF.Compute(*c)
	}
}

func (cd *compiledDF) evalCSE(idx int32, c *FunctionContext, cseVals *[32]float64, cseValid *uint32) float64 {
	n := &cd.nodes[idx]
	slot := n.cseSlot
	if slot >= 0 {
		bit := uint32(1) << uint(slot)
		if *cseValid&bit != 0 {
			return cseVals[slot]
		}
	}

	var v float64
	switch n.op {
	case irConst:
		v = n.f0
	case irAdd:
		v = cd.evalCSE(n.a, c, cseVals, cseValid) + cd.evalCSE(n.b, c, cseVals, cseValid)
	case irAddConst:
		v = cd.evalCSE(n.a, c, cseVals, cseValid) + n.f0
	case irMul:
		v = cd.evalCSE(n.a, c, cseVals, cseValid) * cd.evalCSE(n.b, c, cseVals, cseValid)
	case irMulConst:
		v = cd.evalCSE(n.a, c, cseVals, cseValid) * n.f0
	case irAffine:
		v = n.f0 + n.f1*cd.evalCSE(n.a, c, cseVals, cseValid)
	case irYSlide:
		y := c.Y
		var g float64
		if y <= n.f2 {
			g = n.f4
		} else if y >= n.f3 {
			g = n.f5
		} else {
			t := (y - n.f2) / n.f6
			g = n.f4 + t*n.f7
		}
		v = n.f0 + g*(n.f1+cd.evalCSE(n.a, c, cseVals, cseValid))
	case irMin:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		y := cd.evalCSE(n.b, c, cseVals, cseValid)
		if x < y {
			v = x
		} else {
			v = y
		}
	case irMax:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		y := cd.evalCSE(n.b, c, cseVals, cseValid)
		if x > y {
			v = x
		} else {
			v = y
		}
	case irAbs:
		v = math.Abs(cd.evalCSE(n.a, c, cseVals, cseValid))
	case irSquare:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		v = x * x
	case irCube:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		v = x * x * x
	case irHalfNeg:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		if x > 0 {
			v = x
		} else {
			v = x * 0.5
		}
	case irQuarterNeg:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		if x > 0 {
			v = x
		} else {
			v = x * 0.25
		}
	case irInvert:
		v = 1.0 / cd.evalCSE(n.a, c, cseVals, cseValid)
	case irSqueeze:
		d := cd.evalCSE(n.a, c, cseVals, cseValid)
		if d < -1 {
			d = -1
		} else if d > 1 {
			d = 1
		}
		v = d/2.0 - d*d*d/24.0
	case irClamp:
		x := cd.evalCSE(n.a, c, cseVals, cseValid)
		if x < n.f0 {
			v = n.f0
		} else if x > n.f1 {
			v = n.f1
		} else {
			v = x
		}
	case irYGrad:
		y := c.Y
		if y <= n.f0 {
			v = n.f2
		} else if y >= n.f1 {
			v = n.f3
		} else {
			t := (y - n.f0) / n.f4
			v = n.f2 + t*n.f5
		}
	case irNoise:
		v = n.noise.GetValue(c.X*n.f0, c.Y*n.f1, c.Z*n.f0)
	case irNoise2D:
		if c.Y*0 == 0 {
			v = n.cache.computeXZ(c.X, c.Z)
		} else {
			v = n.noise.GetValue(c.X*n.f0, c.Y*0.0, c.Z*n.f0)
		}
	case irShiftedNoise:
		sx := cd.evalCSE(n.a, c, cseVals, cseValid)
		sy := cd.evalCSE(n.b, c, cseVals, cseValid)
		sz := cd.evalCSE(n.c3, c, cseVals, cseValid)
		v = n.noise.GetValue(c.X*n.f0+sx, c.Y*n.f1+sy, c.Z*n.f0+sz)
	case irShiftA:
		v = n.noise.GetValue(c.X*0.25, 0, c.Z*0.25) * 4.0
	case irShiftB:
		v = n.noise.GetValue(c.Z*0.25, c.X*0.25, 0) * 4.0
	case irBlended:
		v = n.blended.computeXYZ(c.X, c.Y, c.Z)
	case irWeird2D:
		rarity := SpaghettiRarity2D(cd.evalCSE(n.a, c, cseVals, cseValid))
		v = rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irWeird3D:
		rarity := SpaghettiRarity3D(cd.evalCSE(n.a, c, cseVals, cseValid))
		v = rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irWeirdFn:
		rarity := n.rarityFn(cd.evalCSE(n.a, c, cseVals, cseValid))
		v = rarity * math.Abs(n.noise.GetValue(c.X/rarity, c.Y/rarity, c.Z/rarity))
	case irRangeChoice:
		d := cd.evalCSE(n.a, c, cseVals, cseValid)
		if d >= n.f0 && d < n.f1 {
			v = cd.evalCSE(n.b, c, cseVals, cseValid)
		} else {
			v = cd.evalCSE(n.c3, c, cseVals, cseValid)
		}
	case irSpline:
		v = float64(n.spline.eval32(c))
	case irCache2D:
		v = n.cache.computeXZ(c.X, c.Z)
	case irInterp:
		if c.interp != nil {
			v = c.interp[n.interpIx]
		} else {
			v = cd.evalCSE(n.a, c, cseVals, cseValid)
		}
	case irEndIsland:
		v = n.endIsl.Compute(*c)
	default:
		v = n.extDF.Compute(*c)
	}

	if slot >= 0 {
		cseVals[slot] = v
		*cseValid |= uint32(1) << uint(slot)
	}
	return v
}

const endIslandCacheSize = 4096

type endIslandCacheEntry struct {
	ix, iz int32
	val    float32
}

// EndIslandDF ports DensityFunctions$EndIslandDensityFunction.
// Its lock-free direct-mapped cache avoids global mutex contention across
// concurrent chunk workers while preserving identical float32 results.
type EndIslandDF struct {
	islandNoise *SimplexNoise
	cache       [endIslandCacheSize]atomic.Pointer[endIslandCacheEntry]
}

// NewEndIslandDF constructs the EndIslandDensityFunction for the given world seed.
func NewEndIslandDF(seed int64) *EndIslandDF {
	r := NewLegacy(seed)
	r.ConsumeCount(17292)
	return &EndIslandDF{islandNoise: NewSimplexNoise(r)}
}

func endIslandHeightValue(noise *SimplexNoise, x, z int) float32 {
	sectionX := x / 2
	sectionZ := z / 2
	subSectionX := x % 2
	subSectionZ := z % 2
	f := float32(100.0) - float32(math.Sqrt(float64(float32(int32(x)*int32(x)+int32(z)*int32(z)))))*float32(8.0)
	f = clamp32(f, -100.0, 80.0)
	for ox := -12; ox <= 12; ox++ {
		for oz := -12; oz <= 12; oz++ {
			cx := int64(sectionX + ox)
			cz := int64(sectionZ + oz)
			if cx*cx+cz*cz > 4096 && noise.GetValue2D(float64(cx), float64(cz)) < float64(float32(-0.9)) {
				absX := float32(cx)
				if absX < 0 {
					absX = -absX
				}
				absZ := float32(cz)
				if absZ < 0 {
					absZ = -absZ
				}
				g := float32(math.Mod(float64(absX*float32(3439.0)+absZ*float32(147.0)), 13.0)) + float32(9.0)
				dx := float32(subSectionX - ox*2)
				dz := float32(subSectionZ - oz*2)
				nf := float32(100.0) - float32(math.Sqrt(float64(dx*dx+dz*dz)))*g
				nf = clamp32(nf, -100.0, 80.0)
				if nf > f {
					f = nf
				}
			}
		}
	}
	return f
}

func clamp32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (e *EndIslandDF) Compute(c FunctionContext) float64 {
	ix := int(math.Floor(c.X)) / 8
	iz := int(math.Floor(c.Z)) / 8
	slot := uint32(int32(ix)*73428767^int32(iz)*912931) & (endIslandCacheSize - 1)
	if ent := e.cache[slot].Load(); ent != nil && ent.ix == int32(ix) && ent.iz == int32(iz) {
		return (float64(ent.val) - 8.0) / 128.0
	}
	h := endIslandHeightValue(e.islandNoise, ix, iz)
	e.cache[slot].Store(&endIslandCacheEntry{ix: int32(ix), iz: int32(iz), val: h})
	return (float64(h) - 8.0) / 128.0
}
