package worldgen

import "math"

// normalInputFactor is NormalNoise.INPUT_FACTOR, the frequency offset applied
// to the second Perlin field so the two octave stacks don't align.
const normalInputFactor = 1.0181268882175227

// NormalNoise combines two PerlinNoise fields, scaled so the result has a
// normalized deviation. This is the noise type referenced by density functions.
type NormalNoise struct {
	first          *PerlinNoise
	second         *PerlinNoise
	firstActive    []perlinOctave
	secondActive   []perlinOctave
	maxInputFactor float64
	valueFactor    float64
	maxValue       float64
}

func finishNormalNoise(first, second *PerlinNoise, amplitudes []float64) *NormalNoise {
	n := &NormalNoise{
		first:        first,
		second:       second,
		firstActive:  first.active,
		secondActive: second.active,
	}
	maxIn := first.maxInputFactor
	if second.maxInputFactor > maxIn {
		maxIn = second.maxInputFactor
	}
	// Scale by normalInputFactor so a single abs-check guards both stacks.
	n.maxInputFactor = maxIn * normalInputFactor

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
	n.maxValue = (n.first.MaxValue() + n.second.MaxValue()) * n.valueFactor
	return n
}

// NewNormalNoise builds a NormalNoise from the same parameters vanilla uses:
// two PerlinNoise stacks drawn sequentially from r, plus a value factor derived
// from the span of non-zero amplitudes.
func NewNormalNoise(r RandomSource, firstOctave int, amplitudes []float64) *NormalNoise {
	first := NewPerlinNoise(r, firstOctave, amplitudes)
	second := NewPerlinNoise(r, firstOctave, amplitudes)
	return finishNormalNoise(first, second, amplitudes)
}

// NewLegacyNormalNoise builds a NormalNoise using LegacyPerlinNoise for both
// octave stacks, matching vanilla NormalNoise.createLegacyNetherBiome.
func NewLegacyNormalNoise(r RandomSource, firstOctave int, amplitudes []float64) *NormalNoise {
	first := NewLegacyPerlinNoise(r, firstOctave, amplitudes)
	second := NewLegacyPerlinNoise(r, firstOctave, amplitudes)
	return finishNormalNoise(first, second, amplitudes)
}

// GetValue samples the combined noise at (x, y, z).
func (n *NormalNoise) GetValue(x, y, z float64) float64 {
	x2 := x * normalInputFactor
	y2 := y * normalInputFactor
	z2 := z * normalInputFactor

	maxIn := n.maxInputFactor
	if math.Abs(x)*maxIn <= wrapSafeLimit && math.Abs(y)*maxIn <= wrapSafeLimit && math.Abs(z)*maxIn <= wrapSafeLimit {
		d1 := 0.0
		a1 := n.firstActive
		for i := range a1 {
			oct := &a1[i]
			f := oct.inputFactor
			d1 += oct.amplitude * oct.noise.Noise(x*f, y*f, z*f) * oct.valueFactor
		}
		d2 := 0.0
		a2 := n.secondActive
		for i := range a2 {
			oct := &a2[i]
			f := oct.inputFactor
			d2 += oct.amplitude * oct.noise.Noise(x2*f, y2*f, z2*f) * oct.valueFactor
		}
		return (d1 + d2) * n.valueFactor
	}
	return (n.first.GetValue(x, y, z) + n.second.GetValue(x2, y2, z2)) * n.valueFactor
}

// MaxValue returns the theoretical maximum magnitude.
func (n *NormalNoise) MaxValue() float64 { return n.maxValue }
