package worldgen

import "math"

// BlendedNoise is the old_blended_noise density function: the legacy 3D
// terrain noise built from min/max limit noises and a main noise. Transcribed
// from the official BlendedNoise; the building-block noises are validated
// bit-for-bit against captured reference values.
type BlendedNoise struct {
	minLimit, maxLimit, main           *PerlinNoise
	xzScale, yScale, xzFactor, yFactor float64
	smearScaleMultiplier               float64
	xzMultiplier, yMultiplier          float64
	limitSmear, mainSmear              float64
	maxValue                           float64

	// Contiguous reverse-ordered octave arrays (octave 0 = highest frequency)
	// eliminate pointer chasing, slice bounds checks, and nil checks in Compute.
	mainOcts      [8]ImprovedNoise
	minOcts       [16]ImprovedNoise
	maxOcts       [16]ImprovedNoise
	mainSmearPow  [8]float64
	limitSmearPow [16]float64
}

// NewBlendedNoise builds a BlendedNoise from r (legacy seeding: three Perlin
// stacks drawn sequentially) and the scale parameters.
func NewBlendedNoise(r RandomSource, xzScale, yScale, xzFactor, yFactor, smearScaleMultiplier float64) *BlendedNoise {
	b := &BlendedNoise{
		minLimit:             legacyOctaves(r, -15, 0),
		maxLimit:             legacyOctaves(r, -15, 0),
		main:                 legacyOctaves(r, -7, 0),
		xzScale:              xzScale,
		yScale:               yScale,
		xzFactor:             xzFactor,
		yFactor:              yFactor,
		smearScaleMultiplier: smearScaleMultiplier,
	}
	b.xzMultiplier = 684.412 * xzScale
	b.yMultiplier = 684.412 * yScale
	b.limitSmear = b.yMultiplier * b.smearScaleMultiplier
	b.mainSmear = b.limitSmear / b.yFactor
	b.maxValue = b.minLimit.MaxBrokenValue(b.yMultiplier)

	pow := 1.0
	for i := 0; i < 8; i++ {
		b.mainOcts[i] = *b.main.GetOctaveNoise(i)
		b.mainSmearPow[i] = b.mainSmear * pow
		pow *= 0.5
	}
	pow = 1.0
	for i := 0; i < 16; i++ {
		b.minOcts[i] = *b.minLimit.GetOctaveNoise(i)
		b.maxOcts[i] = *b.maxLimit.GetOctaveNoise(i)
		b.limitSmearPow[i] = b.limitSmear * pow
		pow *= 0.5
	}
	return b
}

// legacyOctaves creates a legacy PerlinNoise over the inclusive octave range
// [firstOctave, lastOctave], all amplitudes 1 (PerlinNoise.makeAmplitudes).
func legacyOctaves(r RandomSource, firstOctave, lastOctave int) *PerlinNoise {
	count := lastOctave - firstOctave + 1
	amps := make([]float64, count)
	for i := range amps {
		amps[i] = 1.0
	}
	return NewLegacyPerlinNoise(r, firstOctave, amps)
}

// Compute samples the blended noise at (x, y, z).
func (b *BlendedNoise) Compute(c FunctionContext) float64 {
	return b.computeXYZ(c.X, c.Y, c.Z)
}

// computeXYZ evaluates BlendedNoise directly from scalar coordinates.
// Dividing by exact power-of-2 pow (1, 1/2, ..., 2^-15) is bit-identical in
// IEEE-754 to multiplying by invPow (1, 2, ..., 2^15), avoiding hardware DIVSD.
func (b *BlendedNoise) computeXYZ(x, y, z float64) float64 {
	limitX := x * b.xzMultiplier
	limitY := y * b.yMultiplier
	limitZ := z * b.xzMultiplier
	mainX := limitX / b.xzFactor
	mainY := limitY / b.yFactor
	mainZ := limitZ / b.xzFactor

	mainNoiseValue := 0.0
	pow := 1.0
	invPow := 1.0
	if math.Abs(mainX) <= wrapSafeLimit && math.Abs(mainY) <= wrapSafeLimit && math.Abs(mainZ) <= wrapSafeLimit {
		for i := 0; i < 8; i++ {
			my := mainY * pow
			mainNoiseValue += b.mainOcts[i].NoiseY(mainX*pow, my, mainZ*pow, b.mainSmearPow[i], my) * invPow
			pow *= 0.5
			invPow *= 2.0
		}
	} else {
		for i := 0; i < 8; i++ {
			my := mainY * pow
			mainNoiseValue += b.mainOcts[i].NoiseY(wrap(mainX*pow), wrap(my), wrap(mainZ*pow), b.mainSmearPow[i], my) * invPow
			pow *= 0.5
			invPow *= 2.0
		}
	}

	factor := (mainNoiseValue/10.0 + 1.0) * 0.5
	isMax := factor >= 1.0
	isMin := factor <= 0.0

	blendMin, blendMax := 0.0, 0.0
	pow = 1.0
	invPow = 1.0
	noWrap := math.Abs(limitX) <= wrapSafeLimit && math.Abs(limitY) <= wrapSafeLimit && math.Abs(limitZ) <= wrapSafeLimit
	if noWrap {
		if isMax {
			for i := 0; i < 16; i++ {
				ly := limitY * pow
				blendMax += b.maxOcts[i].NoiseY(limitX*pow, ly, limitZ*pow, b.limitSmearPow[i], ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		} else if isMin {
			for i := 0; i < 16; i++ {
				ly := limitY * pow
				blendMin += b.minOcts[i].NoiseY(limitX*pow, ly, limitZ*pow, b.limitSmearPow[i], ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		} else {
			for i := 0; i < 16; i++ {
				lx := limitX * pow
				ly := limitY * pow
				lz := limitZ * pow
				yScalePow := b.limitSmearPow[i]
				blendMin += b.minOcts[i].NoiseY(lx, ly, lz, yScalePow, ly) * invPow
				blendMax += b.maxOcts[i].NoiseY(lx, ly, lz, yScalePow, ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		}
	} else {
		if isMax {
			for i := 0; i < 16; i++ {
				ly := limitY * pow
				blendMax += b.maxOcts[i].NoiseY(wrap(limitX*pow), wrap(ly), wrap(limitZ*pow), b.limitSmearPow[i], ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		} else if isMin {
			for i := 0; i < 16; i++ {
				ly := limitY * pow
				blendMin += b.minOcts[i].NoiseY(wrap(limitX*pow), wrap(ly), wrap(limitZ*pow), b.limitSmearPow[i], ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		} else {
			for i := 0; i < 16; i++ {
				wx := wrap(limitX * pow)
				ly := limitY * pow
				wy := wrap(ly)
				wz := wrap(limitZ * pow)
				yScalePow := b.limitSmearPow[i]
				blendMin += b.minOcts[i].NoiseY(wx, wy, wz, yScalePow, ly) * invPow
				blendMax += b.maxOcts[i].NoiseY(wx, wy, wz, yScalePow, ly) * invPow
				pow *= 0.5
				invPow *= 2.0
			}
		}
	}

	return clampedLerp(factor, blendMin*(1.0/512.0), blendMax*(1.0/512.0)) * (1.0 / 128.0)
}

// clampedLerp is Mth.clampedLerp(factor, min, max): min if factor<0, max if
// factor>1, otherwise linear interpolation.
func clampedLerp(factor, min, max float64) float64 {
	if factor < 0 {
		return min
	}
	if factor > 1 {
		return max
	}
	return min + factor*(max-min)
}
