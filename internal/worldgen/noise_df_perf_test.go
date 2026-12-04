package worldgen

import (
	"math"
	"strconv"
	"sync"
	"testing"
)

// ============================================================================
// Verbatim unoptimized reference implementations for 100.000% IEEE-754
// math.Float64bits verification.
// ============================================================================

var refGradient = [16][3]float64{
	{1, 1, 0}, {-1, 1, 0}, {1, -1, 0}, {-1, -1, 0},
	{1, 0, 1}, {-1, 0, 1}, {1, 0, -1}, {-1, 0, -1},
	{0, 1, 1}, {0, -1, 1}, {0, 1, -1}, {0, -1, -1},
	{1, 1, 0}, {0, -1, 1}, {-1, 1, 0}, {0, -1, -1},
}

type refImprovedNoise struct {
	xo, yo, zo float64
	p          [256]int
}

func newRefImprovedNoise(r RandomSource) *refImprovedNoise {
	n := &refImprovedNoise{
		xo: r.NextDouble() * 256.0,
		yo: r.NextDouble() * 256.0,
		zo: r.NextDouble() * 256.0,
	}
	for i := 0; i < 256; i++ {
		n.p[i] = i
	}
	for i := 0; i < 256; i++ {
		j := int(r.NextIntN(int32(256 - i)))
		n.p[i], n.p[i+j] = n.p[i+j], n.p[i]
	}
	return n
}

func (n *refImprovedNoise) perm(i int) int { return n.p[i&255] & 255 }

func (n *refImprovedNoise) noise(x, y, z float64) float64 {
	return n.noiseY(x, y, z, 0, 0)
}

func (n *refImprovedNoise) noiseY(x, y, z, yScale, yFudge float64) float64 {
	d := x + n.xo
	e := y + n.yo
	f := z + n.zo
	i := int(math.Floor(d))
	j := int(math.Floor(e))
	k := int(math.Floor(f))
	xr := d - float64(i)
	yr := e - float64(j)
	zr := f - float64(k)

	var yrFudge float64
	if yScale != 0.0 {
		fudgeLimit := yr
		if yFudge >= 0.0 && yFudge < yr {
			fudgeLimit = yFudge
		}
		yrFudge = math.Floor(fudgeLimit/yScale+1.0e-7) * yScale
	}
	return n.sampleAndLerp(i, j, k, xr, yr-yrFudge, zr, yr)
}

func (n *refImprovedNoise) sampleAndLerp(gx, gy, gz int, dx, dyGrad, dz, dySmooth float64) float64 {
	dy := dyGrad
	a := n.perm(gx)
	b := n.perm(gx + 1)
	aa := n.perm(a + gy)
	ab := n.perm(a + gy + 1)
	ba := n.perm(b + gy)
	bb := n.perm(b + gy + 1)

	d000 := refGrad(n.perm(aa+gz), dx, dy, dz)
	d100 := refGrad(n.perm(ba+gz), dx-1, dy, dz)
	d010 := refGrad(n.perm(ab+gz), dx, dy-1, dz)
	d110 := refGrad(n.perm(bb+gz), dx-1, dy-1, dz)
	d001 := refGrad(n.perm(aa+gz+1), dx, dy, dz-1)
	d101 := refGrad(n.perm(ba+gz+1), dx-1, dy, dz-1)
	d011 := refGrad(n.perm(ab+gz+1), dx, dy-1, dz-1)
	d111 := refGrad(n.perm(bb+gz+1), dx-1, dy-1, dz-1)

	r := refSmoothstep(dx)
	s := refSmoothstep(dySmooth)
	t := refSmoothstep(dz)
	return refLerp3(r, s, t, d000, d100, d010, d110, d001, d101, d011, d111)
}

func refGrad(hash int, x, y, z float64) float64 {
	g := refGradient[hash&15]
	return g[0]*x + g[1]*y + g[2]*z
}

func refSmoothstep(t float64) float64 {
	return t * t * t * (t*(t*6-15) + 10)
}

func refLerp(t, a, b float64) float64 { return a + t*(b-a) }

func refLerp2(tx, ty, v00, v10, v01, v11 float64) float64 {
	return refLerp(ty, refLerp(tx, v00, v10), refLerp(tx, v01, v11))
}

func refLerp3(tx, ty, tz, v000, v100, v010, v110, v001, v101, v011, v111 float64) float64 {
	return refLerp(tz,
		refLerp2(tx, ty, v000, v100, v010, v110),
		refLerp2(tx, ty, v001, v101, v011, v111))
}

func refWrap(value float64) float64 {
	const period = 3.3554432e7
	return value - float64(int64(math.Floor(value/period+0.5)))*period
}

type refPerlinNoise struct {
	octaves               []*refImprovedNoise
	amplitudes            []float64
	firstOctave           int
	lowestFreqInputFactor float64
	lowestFreqValueFactor float64
	maxValue              float64
}

func newRefPerlinNoise(r RandomSource, firstOctave int, amplitudes []float64) *refPerlinNoise {
	count := len(amplitudes)
	p := &refPerlinNoise{
		octaves:     make([]*refImprovedNoise, count),
		amplitudes:  amplitudes,
		firstOctave: firstOctave,
	}
	factory := r.ForkPositional()
	for k := 0; k < count; k++ {
		if amplitudes[k] != 0 {
			octave := firstOctave + k
			p.octaves[k] = newRefImprovedNoise(factory.FromHashOf("octave_" + strconv.Itoa(octave)))
		}
	}
	p.lowestFreqInputFactor = math.Pow(2, float64(firstOctave))
	p.lowestFreqValueFactor = math.Pow(2, float64(count-1)) / (math.Pow(2, float64(count)) - 1)
	p.maxValue = p.edgeValue(2.0)
	return p
}

func newRefLegacyPerlinNoise(r RandomSource, firstOctave int, amplitudes []float64) *refPerlinNoise {
	octaves := len(amplitudes)
	zeroIdx := -firstOctave
	p := &refPerlinNoise{
		octaves:     make([]*refImprovedNoise, octaves),
		amplitudes:  amplitudes,
		firstOctave: firstOctave,
	}
	zeroOctave := newRefImprovedNoise(r)
	if zeroIdx >= 0 && zeroIdx < octaves && amplitudes[zeroIdx] != 0 {
		p.octaves[zeroIdx] = zeroOctave
	}
	for i := zeroIdx - 1; i >= 0; i-- {
		if i < octaves && amplitudes[i] != 0 {
			p.octaves[i] = newRefImprovedNoise(r)
		} else {
			r.ConsumeCount(262)
		}
	}
	p.lowestFreqInputFactor = math.Pow(2, float64(-zeroIdx))
	p.lowestFreqValueFactor = math.Pow(2, float64(octaves-1)) / (math.Pow(2, float64(octaves)) - 1)
	p.maxValue = p.edgeValue(2.0)
	return p
}

func (p *refPerlinNoise) getOctaveNoise(i int) *refImprovedNoise {
	return p.octaves[len(p.octaves)-1-i]
}

func (p *refPerlinNoise) edgeValue(x float64) float64 {
	e := 0.0
	valueFactor := p.lowestFreqValueFactor
	for i, oct := range p.octaves {
		if oct != nil {
			e += p.amplitudes[i] * x * valueFactor
		}
		valueFactor /= 2.0
	}
	return e
}

func (p *refPerlinNoise) getValueY(x, y, z, yScale, yFudge float64) float64 {
	d := 0.0
	inputFactor := p.lowestFreqInputFactor
	valueFactor := p.lowestFreqValueFactor
	for i, oct := range p.octaves {
		if oct != nil {
			g := oct.noiseY(refWrap(x*inputFactor), refWrap(y*inputFactor), refWrap(z*inputFactor),
				yScale*inputFactor, yFudge*inputFactor)
			d += p.amplitudes[i] * g * valueFactor
		}
		inputFactor *= 2.0
		valueFactor /= 2.0
	}
	return d
}

type refNormalNoise struct {
	first, second *refPerlinNoise
	valueFactor   float64
}

func newRefNormalNoise(r RandomSource, firstOctave int, amplitudes []float64) *refNormalNoise {
	n := &refNormalNoise{
		first:  newRefPerlinNoise(r, firstOctave, amplitudes),
		second: newRefPerlinNoise(r, firstOctave, amplitudes),
	}
	minI, maxI := len(amplitudes), 0
	for i, a := range amplitudes {
		if a != 0 {
			if i < minI {
				minI = i
			}
			if i > maxI {
				maxI = i
			}
		}
	}
	expectedDeviation := 0.1 * (1.0 + 1.0/float64(maxI-minI+1))
	n.valueFactor = (1.0 / 6.0) / expectedDeviation
	return n
}

func (n *refNormalNoise) getValue(x, y, z float64) float64 {
	return (n.first.getValueY(x, y, z, 0, 0) +
		n.second.getValueY(x*normalInputFactor, y*normalInputFactor, z*normalInputFactor, 0, 0)) * n.valueFactor
}

type refBlendedNoise struct {
	minLimit, maxLimit, main           *refPerlinNoise
	xzScale, yScale, xzFactor, yFactor float64
	smearScaleMultiplier               float64
	xzMultiplier, yMultiplier          float64
}

func newRefBlendedNoise(r RandomSource, xzScale, yScale, xzFactor, yFactor, smearScaleMultiplier float64) *refBlendedNoise {
	makeOnes := func(n int) []float64 {
		a := make([]float64, n)
		for i := range a {
			a[i] = 1.0
		}
		return a
	}
	b := &refBlendedNoise{
		minLimit:             newRefLegacyPerlinNoise(r, -15, makeOnes(16)),
		maxLimit:             newRefLegacyPerlinNoise(r, -15, makeOnes(16)),
		main:                 newRefLegacyPerlinNoise(r, -7, makeOnes(8)),
		xzScale:              xzScale,
		yScale:               yScale,
		xzFactor:             xzFactor,
		yFactor:              yFactor,
		smearScaleMultiplier: smearScaleMultiplier,
	}
	b.xzMultiplier = 684.412 * xzScale
	b.yMultiplier = 684.412 * yScale
	return b
}

func (b *refBlendedNoise) compute(c FunctionContext) float64 {
	limitX := c.X * b.xzMultiplier
	limitY := c.Y * b.yMultiplier
	limitZ := c.Z * b.xzMultiplier
	mainX := limitX / b.xzFactor
	mainY := limitY / b.yFactor
	mainZ := limitZ / b.xzFactor
	limitSmear := b.yMultiplier * b.smearScaleMultiplier
	mainSmear := limitSmear / b.yFactor

	mainNoiseValue := 0.0
	pow := 1.0
	for i := 0; i < 8; i++ {
		if oct := b.main.getOctaveNoise(i); oct != nil {
			mainNoiseValue += oct.noiseY(refWrap(mainX*pow), refWrap(mainY*pow), refWrap(mainZ*pow), mainSmear*pow, mainY*pow) / pow
		}
		pow /= 2.0
	}

	factor := (mainNoiseValue/10.0 + 1.0) / 2.0
	isMax := factor >= 1.0
	isMin := factor <= 0.0

	blendMin, blendMax := 0.0, 0.0
	pow = 1.0
	for i := 0; i < 16; i++ {
		wx := refWrap(limitX * pow)
		wy := refWrap(limitY * pow)
		wz := refWrap(limitZ * pow)
		yScalePow := limitSmear * pow
		if !isMax {
			if oct := b.minLimit.getOctaveNoise(i); oct != nil {
				blendMin += oct.noiseY(wx, wy, wz, yScalePow, limitY*pow) / pow
			}
		}
		if !isMin {
			if oct := b.maxLimit.getOctaveNoise(i); oct != nil {
				blendMax += oct.noiseY(wx, wy, wz, yScalePow, limitY*pow) / pow
			}
		}
		pow /= 2.0
	}

	return refClampedLerp(factor, blendMin/512.0, blendMax/512.0) / 128.0
}

func refClampedLerp(factor, minV, maxV float64) float64 {
	if factor < 0 {
		return minV
	}
	if factor > 1 {
		return maxV
	}
	return minV + factor*(maxV-minV)
}

func refSplineCompute(s *CubicSpline, c FunctionContext) float64 {
	t := float32(s.coordinate.Compute(c))
	n := len(s.locations)
	if t < s.locations[0] {
		return float64(float32(s.values[0].Compute(c)) + s.derivatives[0]*(t-s.locations[0]))
	}
	if t >= s.locations[n-1] {
		return float64(float32(s.values[n-1].Compute(c)) + s.derivatives[n-1]*(t-s.locations[n-1]))
	}
	i := 0
	for i < n-1 && s.locations[i+1] <= t {
		i++
	}
	loc0, loc1 := s.locations[i], s.locations[i+1]
	d0, d1 := s.derivatives[i], s.derivatives[i+1]
	p0 := float32(s.values[i].Compute(c))
	p1 := float32(s.values[i+1].Compute(c))
	k := (t - loc0) / (loc1 - loc0)
	l := d0*(loc1-loc0) - (p1 - p0)
	m := -d1*(loc1-loc0) + (p1 - p0)
	lerp32Ref := func(tt, a, b float32) float32 { return a + tt*(b-a) }
	return float64(lerp32Ref(k, p0, p1) + k*(1-k)*lerp32Ref(k, l, m))
}

// ============================================================================
// Bit-exact verification tests
// ============================================================================

func TestNoiseBitExactAgainstReference(t *testing.T) {
	coords := [][3]float64{
		{0, 0, 0},
		{math.Copysign(0, -1), math.Copysign(0, -1), math.Copysign(0, -1)},
		{0.5, 0.5, 0.5},
		{-0.5, -0.5, -0.5},
		{1.5, 2.5, 3.5},
		{-12.3, 5.0, 7.7},
		{100.1, 64.0, -200.7},
		{-1024.25, -63.75, 2048.125},
		{16777216.5, 64.0, -16777216.5},
		{33554432.25, 128.0, -33554432.75},
		{1e8 + 123.456, -42.5, -1e8 - 789.012},
	}
	for i := 0; i < 128; i++ {
		coords = append(coords, [3]float64{
			float64(i*37-2000) * 0.137,
			float64((i%48)*8 - 64),
			float64(i*53-3000) * 0.191,
		})
	}

	// 1. ImprovedNoise (3-arg and 5-arg)
	imp := NewImprovedNoise(NewXoroshiro(42))
	refImp := newRefImprovedNoise(NewXoroshiro(42))
	smears := [][2]float64{
		{0, 0},
		{0.1, 0.2},
		{0.5, 1.3},
		{85.5515, 64.0},
		{0.125, -1.0},
		{0.25, 0.0},
		{1.0, 0.99999995},
	}
	for _, pt := range coords {
		got := imp.Noise(pt[0], pt[1], pt[2])
		want := refImp.noise(pt[0], pt[1], pt[2])
		if math.Float64bits(got) != math.Float64bits(want) {
			t.Fatalf("ImprovedNoise.Noise%v = 0x%016x (%.17g), want 0x%016x (%.17g)",
				pt, math.Float64bits(got), got, math.Float64bits(want), want)
		}
		for _, sm := range smears {
			gotY := imp.NoiseY(pt[0], pt[1], pt[2], sm[0], sm[1])
			wantY := refImp.noiseY(pt[0], pt[1], pt[2], sm[0], sm[1])
			if math.Float64bits(gotY) != math.Float64bits(wantY) {
				t.Fatalf("ImprovedNoise.NoiseY(%v, %v) = 0x%016x (%.17g), want 0x%016x (%.17g)",
					pt, sm, math.Float64bits(gotY), gotY, math.Float64bits(wantY), wantY)
			}
		}
	}

	// 2. PerlinNoise (sparse amplitudes with zeros, dense amplitudes, legacy)
	perlinSpecs := []struct {
		name        string
		firstOctave int
		amps        []float64
		legacy      bool
	}{
		{"dense3", -3, []float64{1, 1, 1}, false},
		{"continentalness", -9, []float64{1, 1, 2, 2, 2, 1, 1, 1, 1}, false},
		{"sparse_zeros", -7, []float64{1, 0, 2.5, 0, 0, 1.5, 0, 1}, false},
		{"single_octave", -4, []float64{1}, false},
		{"legacy16", -15, []float64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, true},
		{"legacy_sparse", -5, []float64{1, 0, 1, 0, 1, 1}, true},
	}
	for _, sp := range perlinSpecs {
		var p *PerlinNoise
		var rp *refPerlinNoise
		if sp.legacy {
			p = NewLegacyPerlinNoise(NewLegacy(12345), sp.firstOctave, sp.amps)
			rp = newRefLegacyPerlinNoise(NewLegacy(12345), sp.firstOctave, sp.amps)
		} else {
			p = NewPerlinNoise(NewXoroshiro(12345), sp.firstOctave, sp.amps)
			rp = newRefPerlinNoise(NewXoroshiro(12345), sp.firstOctave, sp.amps)
		}
		if math.Float64bits(p.MaxValue()) != math.Float64bits(rp.maxValue) {
			t.Fatalf("PerlinNoise(%s).MaxValue() = 0x%016x, want 0x%016x",
				sp.name, math.Float64bits(p.MaxValue()), math.Float64bits(rp.maxValue))
		}
		for _, pt := range coords {
			got := p.GetValue(pt[0], pt[1], pt[2])
			want := rp.getValueY(pt[0], pt[1], pt[2], 0, 0)
			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("PerlinNoise(%s).GetValue%v = 0x%016x, want 0x%016x",
					sp.name, pt, math.Float64bits(got), math.Float64bits(want))
			}
			gotY := p.GetValueY(pt[0], pt[1], pt[2], 0.3, 1.1)
			wantY := rp.getValueY(pt[0], pt[1], pt[2], 0.3, 1.1)
			if math.Float64bits(gotY) != math.Float64bits(wantY) {
				t.Fatalf("PerlinNoise(%s).GetValueY%v = 0x%016x, want 0x%016x",
					sp.name, pt, math.Float64bits(gotY), math.Float64bits(wantY))
			}
		}
	}

	// 3. NormalNoise
	for _, sp := range perlinSpecs[:4] {
		nn := NewNormalNoise(NewXoroshiro(999), sp.firstOctave, sp.amps)
		rn := newRefNormalNoise(NewXoroshiro(999), sp.firstOctave, sp.amps)
		for _, pt := range coords {
			got := nn.GetValue(pt[0], pt[1], pt[2])
			want := rn.getValue(pt[0], pt[1], pt[2])
			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("NormalNoise(%s).GetValue%v = 0x%016x, want 0x%016x",
					sp.name, pt, math.Float64bits(got), math.Float64bits(want))
			}
		}
	}

	// 4. BlendedNoise (Overworld, Nether, End parameters)
	blendedSpecs := []struct {
		name                    string
		xzS, yS, xzF, yF, smear float64
		legacy                  bool
	}{
		{"overworld", 0.25, 0.125, 80.0, 160.0, 8.0, false},
		{"nether", 0.25, 0.375, 80.0, 60.0, 8.0, true},
		{"end", 0.25, 0.25, 80.0, 160.0, 4.0, true},
	}
	for _, bs := range blendedSpecs {
		var r1, r2 RandomSource
		if bs.legacy {
			r1, r2 = NewLegacy(12345), NewLegacy(12345)
		} else {
			r1, r2 = NewXoroshiro(12345), NewXoroshiro(12345)
		}
		bn := NewBlendedNoise(r1, bs.xzS, bs.yS, bs.xzF, bs.yF, bs.smear)
		rb := newRefBlendedNoise(r2, bs.xzS, bs.yS, bs.xzF, bs.yF, bs.smear)
		for _, pt := range coords {
			ctx := FunctionContext{X: pt[0], Y: pt[1], Z: pt[2]}
			got := bn.Compute(ctx)
			want := rb.compute(ctx)
			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("BlendedNoise(%s).Compute%v = 0x%016x, want 0x%016x",
					bs.name, pt, math.Float64bits(got), math.Float64bits(want))
			}
		}
	}

	// 5. CubicSpline (nested realistic spline from overworld offset)
	spline := buildTestSpline()
	for i := -200; i <= 200; i++ {
		for j := -10; j <= 10; j += 3 {
			ctx := FunctionContext{X: float64(i) * 0.011, Y: float64(j) * 0.17, Z: float64(i-j*7) * 0.013}
			got := spline.Compute(ctx)
			want := refSplineCompute(spline, ctx)
			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("CubicSpline.Compute(%v) = 0x%016x, want 0x%016x",
					ctx, math.Float64bits(got), math.Float64bits(want))
			}
		}
	}
}

type coordXDF struct{}

func (coordXDF) Compute(c FunctionContext) float64 { return c.X }

type coordYDF struct{}

func (coordYDF) Compute(c FunctionContext) float64 { return c.Y }

type coordZDF struct{}

func (coordZDF) Compute(c FunctionContext) float64 { return c.Z }

func buildTestSpline() *CubicSpline {
	leafA := &CubicSpline{
		coordinate:  coordZDF{},
		locations:   []float32{-1.0, -0.5, -0.1, 0.25, 0.6, 1.0},
		values:      []DensityFunction{Constant(-0.3), Constant(0.1), Constant(0.4), Constant(0.25), Constant(0.8), Constant(1.2)},
		derivatives: []float32{0.1, 0.5, -0.2, 0.3, 0.7, 0.0},
	}
	leafB := &CubicSpline{
		coordinate:  coordZDF{},
		locations:   []float32{-0.8, -0.2, 0.0, 0.4, 0.9},
		values:      []DensityFunction{Constant(0.05), Constant(0.22), Constant(-0.15), Constant(0.55), Constant(0.95)},
		derivatives: []float32{0.0, 0.4, 0.1, -0.3, 0.2},
	}
	mid := &CubicSpline{
		coordinate:  coordYDF{},
		locations:   []float32{-1.0, -0.6, -0.2, 0.15, 0.55, 0.85, 1.1},
		values:      []DensityFunction{Constant(-0.5), leafA, leafB, leafA, Constant(0.6), leafB, Constant(1.1)},
		derivatives: []float32{0.0, 0.2, -0.1, 0.3, 0.0, 0.25, -0.15},
	}
	return &CubicSpline{
		coordinate: coordXDF{},
		locations:  []float32{-1.2, -1.02, -0.51, -0.44, -0.18, -0.11, 0.03, 0.3, 0.65, 1.0},
		values: []DensityFunction{
			Constant(0.044), Constant(-0.2222), Constant(-0.2222), Constant(-0.12),
			mid, leafA, mid, leafB, mid, Constant(0.75),
		},
		derivatives: []float32{0.0, 0.0, 0.0, 0.0, 0.15, 0.3, -0.05, 0.2, 0.1, 0.0},
	}
}

func fnvMix64(h, v uint64) uint64 {
	h ^= v
	h *= 1099511628211
	return h
}

func computeRouterDigest(od *OverworldDensity, pts [][3]float64) uint64 {
	var h uint64 = 14695981039346656037
	dfs := []DensityFunction{
		od.Final,
		od.Temperature, od.Humidity, od.Continentalness, od.Erosion, od.Weirdness, od.Depth,
		od.Barrier, od.FluidLevelFloodedness, od.FluidLevelSpread, od.Lava,
		od.VeinToggle, od.VeinRidged, od.VeinGap, od.PreliminarySurfaceLevel,
	}
	for _, node := range od.Interpolated {
		dfs = append(dfs, node.Inner)
	}
	interp := make([]float64, len(od.Interpolated))
	for _, pt := range pts {
		ctx := FunctionContext{X: pt[0], Y: pt[1], Z: pt[2]}
		for _, df := range dfs {
			if df == nil {
				continue
			}
			v := df.Compute(ctx)
			h = fnvMix64(h, math.Float64bits(v))
		}
		for i, node := range od.Interpolated {
			interp[i] = node.Inner.Compute(ctx)
		}
		h = fnvMix64(h, math.Float64bits(od.Final.Compute(ctx.WithInterp(interp))))
	}
	return h
}

func goldenTestPoints() [][3]float64 {
	pts := [][3]float64{
		{0, -64, 0},
		{0, 0, 0},
		{0, 64, 0},
		{0, 128, 0},
		{0, 256, 0},
		{0, 319, 0},
		{-16, -40, 32},
		{256, 62, -640},
		{-640, 24, 320},
		{1024, 56, 128},
		{-128, -56, -256},
		{48, 88, -96},
	}
	for i := 0; i < 40; i++ {
		pts = append(pts, [3]float64{
			float64((i*29 - 500) * 4),
			float64(-60 + (i%20)*16),
			float64((i*41 - 700) * 4),
		})
	}
	return pts
}

func TestDensityRoutersBitExactGolden(t *testing.T) {
	pts := goldenTestPoints()

	ov, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	ne, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	en, err := LoadEndFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadEndFinalDensity: %v", err)
	}

	gotOv := computeRouterDigest(ov, pts)
	gotNe := computeRouterDigest(ne, pts)
	gotEn := computeRouterDigest(en, pts)

	const (
		wantOv uint64 = 0xf0c7a8a01f8c3faf
		wantNe uint64 = 0xc72bac2cefb6f8a3
		wantEn uint64 = 0xb42c9d9485b67cb7
	)
	if gotOv != wantOv {
		t.Fatalf("Overworld router digest = 0x%016x, want 0x%016x", gotOv, wantOv)
	}
	if gotNe != wantNe {
		t.Fatalf("Nether router digest = 0x%016x, want 0x%016x", gotNe, wantNe)
	}
	if gotEn != wantEn {
		t.Fatalf("End router digest = 0x%016x, want 0x%016x", gotEn, wantEn)
	}
}

func TestNoiseAndDensityConcurrentDeterminism(t *testing.T) {
	ov, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatal(err)
	}
	ne, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatal(err)
	}
	en, err := LoadEndFinalDensity(12345)
	if err != nil {
		t.Fatal(err)
	}
	pts := goldenTestPoints()[:20]
	wantOv := computeRouterDigest(ov, pts)
	wantNe := computeRouterDigest(ne, pts)
	wantEn := computeRouterDigest(en, pts)

	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := computeRouterDigest(ov, pts); got != wantOv {
				errs <- "overworld concurrent digest mismatch"
			}
			if got := computeRouterDigest(ne, pts); got != wantNe {
				errs <- "nether concurrent digest mismatch"
			}
			if got := computeRouterDigest(en, pts); got != wantEn {
				errs <- "end concurrent digest mismatch"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

// ============================================================================
// Core benchmarks (BEFORE and AFTER)
// ============================================================================

var benchSink float64

func BenchmarkImprovedNoise(b *testing.B) {
	n := NewImprovedNoise(NewXoroshiro(42))
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		x := float64(i&255)*0.137 - 17.3
		y := float64((i>>8)&63)*0.271 - 8.1
		z := float64((i>>14)&255)*0.193 + 5.7
		acc += n.Noise(x, y, z)
	}
	benchSink = acc
}

func BenchmarkImprovedNoiseY(b *testing.B) {
	n := NewImprovedNoise(NewXoroshiro(42))
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		x := float64(i&255)*0.137 - 17.3
		y := float64((i>>8)&63)*0.271 - 8.1
		z := float64((i>>14)&255)*0.193 + 5.7
		acc += n.NoiseY(x, y, z, 0.25, y)
	}
	benchSink = acc
}

func BenchmarkPerlinNoise(b *testing.B) {
	p := NewPerlinNoise(NewXoroshiro(12345), -9, []float64{1, 1, 2, 2, 2, 1, 1, 1, 1})
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		x := float64(i&255) * 4.0
		y := float64(((i >> 8) & 31) * 8)
		z := float64(((i >> 13) & 255) * 4)
		acc += p.GetValue(x, y, z)
	}
	benchSink = acc
}

func BenchmarkNormalNoise(b *testing.B) {
	n := NewNormalNoise(NewXoroshiro(12345), -9, []float64{1, 1, 2, 2, 2, 1, 1, 1, 1})
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		x := float64(i&255) * 4.0
		y := float64(((i >> 8) & 31) * 8)
		z := float64(((i >> 13) & 255) * 4)
		acc += n.GetValue(x, y, z)
	}
	benchSink = acc
}

func BenchmarkBlendedNoise(b *testing.B) {
	bn := NewBlendedNoise(NewXoroshiro(12345), 0.25, 0.125, 80.0, 160.0, 8.0)
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		ctx := FunctionContext{
			X: float64((i & 63) * 4),
			Y: float64(-64 + ((i>>6)&31)*8),
			Z: float64(((i >> 11) & 63) * 4),
		}
		acc += bn.Compute(ctx)
	}
	benchSink = acc
}

func BenchmarkFinalDensityOverworld(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		ctx := FunctionContext{
			X: float64((i & 63) * 4),
			Y: float64(-64 + ((i>>6)&47)*8),
			Z: float64(((i >> 12) & 63) * 4),
		}
		acc += od.Final.Compute(ctx)
	}
	benchSink = acc
}

func BenchmarkFinalDensityOverworldWithInterp(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	interp := make([]float64, len(od.Interpolated))
	for i := range interp {
		interp[i] = 0.25
	}
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		interp[0] = float64(i&7)*0.1 - 0.3
		if len(interp) > 1 {
			interp[1] = float64((i>>3)&3)*0.2 - 0.2
		}
		ctx := FunctionContext{
			X: float64(i & 255),
			Y: float64(-64 + (i % 384)),
			Z: float64((i >> 8) & 255),
		}.WithInterp(interp)
		acc += od.Final.Compute(ctx)
	}
	benchSink = acc
}

func BenchmarkOverworldInterpolatedInner(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		ctx := FunctionContext{
			X: float64((i & 63) * 4),
			Y: float64(-64 + ((i>>6)&47)*8),
			Z: float64(((i >> 12) & 63) * 4),
		}
		for _, node := range od.Interpolated {
			acc += node.Inner.Compute(ctx)
		}
	}
	benchSink = acc
}

func BenchmarkFinalDensityNether(b *testing.B) {
	od, err := LoadNetherFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		ctx := FunctionContext{
			X: float64((i & 63) * 4),
			Y: float64(((i >> 6) & 15) * 8),
			Z: float64(((i >> 10) & 63) * 4),
		}
		acc += od.Final.Compute(ctx)
	}
	benchSink = acc
}

func BenchmarkSplineEval(b *testing.B) {
	s := buildTestSpline()
	b.ReportAllocs()
	b.ResetTimer()
	var acc float64
	for i := 0; i < b.N; i++ {
		ctx := FunctionContext{
			X: float64(i&255)*(2.4/256.0) - 1.2,
			Y: float64((i>>8)&255)*(2.2/256.0) - 1.1,
			Z: float64((i>>16)&255)*(2.0/256.0) - 1.0,
		}
		acc += s.Compute(ctx)
	}
	benchSink = acc
}
