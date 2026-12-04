package worldgen

// gradient is SimplexNoise.GRADIENT: the 16 (with repeats) 3D gradient vectors
// used by Perlin/Simplex gradient hashing.
var gradient = [16][3]float64{
	{1, 1, 0}, {-1, 1, 0}, {1, -1, 0}, {-1, -1, 0},
	{1, 0, 1}, {-1, 0, 1}, {1, 0, -1}, {-1, 0, -1},
	{0, 1, 1}, {0, -1, 1}, {0, 1, -1}, {0, -1, -1},
	{1, 1, 0}, {0, -1, 1}, {-1, 1, 0}, {0, -1, -1},
}

// gradX, gradY, gradZ split SimplexNoise.GRADIENT into flat 16-entry tables so
// gradient dot products load single float64 scalars directly without copying a
// [3]float64 struct onto the stack or multiplying the index by 3.
var (
	gradX = [16]float64{1, -1, 1, -1, 1, -1, 1, -1, 0, 0, 0, 0, 1, 0, -1, 0}
	gradY = [16]float64{1, 1, -1, -1, 0, 0, 0, 0, 1, -1, 1, -1, 1, -1, 1, -1}
	gradZ = [16]float64{0, 0, 0, 0, 1, 1, -1, -1, 1, 1, -1, -1, 0, 1, 0, -1}
)

// ImprovedNoise is a single Perlin noise octave (ImprovedNoise), with random
// offsets and a 256-entry permutation table.
type ImprovedNoise struct {
	Xo, Yo, Zo float64
	p          [256]uint8
}

// NewImprovedNoise constructs an ImprovedNoise, consuming three doubles for the
// offsets and 256 bounded ints for the Fisher–Yates permutation shuffle.
func NewImprovedNoise(r RandomSource) *ImprovedNoise {
	n := &ImprovedNoise{
		Xo: r.NextDouble() * 256.0,
		Yo: r.NextDouble() * 256.0,
		Zo: r.NextDouble() * 256.0,
	}
	for i := 0; i < 256; i++ {
		n.p[i] = uint8(i)
	}
	for i := 0; i < 256; i++ {
		j := int(r.NextIntN(int32(256 - i)))
		n.p[i], n.p[i+j] = n.p[i+j], n.p[i]
	}
	return n
}

// Noise samples 3D Perlin noise at (x, y, z).
// Kept as a self-contained leaf function with zero calls and uint8 permutation
// wraparound indexing so all temporaries stay in XMM/GP registers.
func (n *ImprovedNoise) Noise(x, y, z float64) float64 {
	d := x + n.Xo
	e := y + n.Yo
	f := z + n.Zo

	i := int(d)
	fi := float64(i)
	if fi > d {
		i--
		fi -= 1.0
	}
	j := int(e)
	fj := float64(j)
	if fj > e {
		j--
		fj -= 1.0
	}
	k := int(f)
	fk := float64(k)
	if fk > f {
		k--
		fk -= 1.0
	}

	dx := d - fi
	dy := e - fj
	dz := f - fk

	gx := uint8(i)
	gy := uint8(j)
	gz := uint8(k)

	p := &n.p
	a := p[gx]
	b := p[gx+1]
	aa := p[a+gy]
	ab := p[a+gy+1]
	ba := p[b+gy]
	bb := p[b+gy+1]

	dx1 := dx - 1
	dy1 := dy - 1
	dz1 := dz - 1

	h000 := p[aa+gz] & 15
	h100 := p[ba+gz] & 15
	h010 := p[ab+gz] & 15
	h110 := p[bb+gz] & 15
	h001 := p[aa+gz+1] & 15
	h101 := p[ba+gz+1] & 15
	h011 := p[ab+gz+1] & 15
	h111 := p[bb+gz+1] & 15

	d000 := gradX[h000]*dx + gradY[h000]*dy + gradZ[h000]*dz
	d100 := gradX[h100]*dx1 + gradY[h100]*dy + gradZ[h100]*dz
	d010 := gradX[h010]*dx + gradY[h010]*dy1 + gradZ[h010]*dz
	d110 := gradX[h110]*dx1 + gradY[h110]*dy1 + gradZ[h110]*dz
	d001 := gradX[h001]*dx + gradY[h001]*dy + gradZ[h001]*dz1
	d101 := gradX[h101]*dx1 + gradY[h101]*dy + gradZ[h101]*dz1
	d011 := gradX[h011]*dx + gradY[h011]*dy1 + gradZ[h011]*dz1
	d111 := gradX[h111]*dx1 + gradY[h111]*dy1 + gradZ[h111]*dz1

	r := dx * dx * dx * (dx*(dx*6-15) + 10)
	s := dy * dy * dy * (dy*(dy*6-15) + 10)
	t := dz * dz * dz * (dz*(dz*6-15) + 10)

	l00 := d000 + r*(d100-d000)
	l10 := d010 + r*(d110-d010)
	l01 := d001 + r*(d101-d001)
	l11 := d011 + r*(d111-d011)
	l0 := l00 + s*(l10-l00)
	l1 := l01 + s*(l11-l01)
	return l0 + t*(l1-l0)
}

// NoiseY is the 5-argument variant used by BlendedNoise: yScale/yFudge "smear"
// the Y gradient sampling while the smoothstep still uses the true Y fraction.
// Pure leaf function (zero CALLs): for |q| >= 2^52 every IEEE-754 float64 is
// already an integer (including ±Inf and NaN), so math.Floor(q) == q.
func (n *ImprovedNoise) NoiseY(x, y, z, yScale, yFudge float64) float64 {
	d := x + n.Xo
	e := y + n.Yo
	f := z + n.Zo

	i := int(d)
	fi := float64(i)
	if fi > d {
		i--
		fi -= 1.0
	}
	j := int(e)
	fj := float64(j)
	if fj > e {
		j--
		fj -= 1.0
	}
	k := int(f)
	fk := float64(k)
	if fk > f {
		k--
		fk -= 1.0
	}

	dx := d - fi
	yr := e - fj
	dz := f - fk

	dy := yr
	if yScale != 0.0 {
		fudgeLimit := yr
		if yFudge >= 0.0 && yFudge < yr {
			fudgeLimit = yFudge
		}
		q := fudgeLimit/yScale + 1.0e-7
		qf := q
		if q >= -4503599627370496.0 && q < 4503599627370496.0 {
			qf = float64(int64(q))
			if qf > q {
				qf -= 1.0
			}
		}
		dy = yr - qf*yScale
	}

	gx := uint8(i)
	gy := uint8(j)
	gz := uint8(k)

	p := &n.p
	a := p[gx]
	b := p[gx+1]
	aa := p[a+gy]
	ab := p[a+gy+1]
	ba := p[b+gy]
	bb := p[b+gy+1]

	dx1 := dx - 1
	dy1 := dy - 1
	dz1 := dz - 1

	h000 := p[aa+gz] & 15
	h100 := p[ba+gz] & 15
	h010 := p[ab+gz] & 15
	h110 := p[bb+gz] & 15
	h001 := p[aa+gz+1] & 15
	h101 := p[ba+gz+1] & 15
	h011 := p[ab+gz+1] & 15
	h111 := p[bb+gz+1] & 15

	d000 := gradX[h000]*dx + gradY[h000]*dy + gradZ[h000]*dz
	d100 := gradX[h100]*dx1 + gradY[h100]*dy + gradZ[h100]*dz
	d010 := gradX[h010]*dx + gradY[h010]*dy1 + gradZ[h010]*dz
	d110 := gradX[h110]*dx1 + gradY[h110]*dy1 + gradZ[h110]*dz
	d001 := gradX[h001]*dx + gradY[h001]*dy + gradZ[h001]*dz1
	d101 := gradX[h101]*dx1 + gradY[h101]*dy + gradZ[h101]*dz1
	d011 := gradX[h011]*dx + gradY[h011]*dy1 + gradZ[h011]*dz1
	d111 := gradX[h111]*dx1 + gradY[h111]*dy1 + gradZ[h111]*dz1

	r := dx * dx * dx * (dx*(dx*6-15) + 10)
	s := yr * yr * yr * (yr*(yr*6-15) + 10)
	t := dz * dz * dz * (dz*(dz*6-15) + 10)

	l00 := d000 + r*(d100-d000)
	l10 := d010 + r*(d110-d010)
	l01 := d001 + r*(d101-d001)
	l11 := d011 + r*(d111-d011)
	l0 := l00 + s*(l10-l00)
	l1 := l01 + s*(l11-l01)
	return l0 + t*(l1-l0)
}

// smoothstep is Mth.smoothstep: 6t^5 - 15t^4 + 10t^3.
func smoothstep(t float64) float64 {
	return t * t * t * (t*(t*6-15) + 10)
}

func lerp(t, a, b float64) float64 { return a + t*(b-a) }

func lerp2(tx, ty, v00, v10, v01, v11 float64) float64 {
	return lerp(ty, lerp(tx, v00, v10), lerp(tx, v01, v11))
}

func lerp3(tx, ty, tz, v000, v100, v010, v110, v001, v101, v011, v111 float64) float64 {
	return lerp(tz,
		lerp2(tx, ty, v000, v100, v010, v110),
		lerp2(tx, ty, v001, v101, v011, v111))
}
