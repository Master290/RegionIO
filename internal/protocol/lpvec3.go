package protocol

import (
	"encoding/binary"
	"math"
)

const (
	lpVec3DataMask = uint64(1<<15 - 1)
	lpVec3MaxValue = 17179869183.0
	lpVec3MinValue = 1.0 / 32766.0
)

// LPVec3 reads Minecraft's variable-length low-precision vector encoding.
func (r *Reader) LPVec3() (x, y, z float64, err error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, err
	}
	if first == 0 {
		return 0, 0, 0, nil
	}
	rest, err := r.readN(5)
	if err != nil {
		return 0, 0, 0, err
	}

	packed := uint64(binary.BigEndian.Uint32(rest[1:5]))<<16 | uint64(rest[0])<<8 | uint64(first)
	scale := uint64(first & 3)
	if first&4 != 0 {
		continuation, err := r.VarInt()
		if err != nil {
			return 0, 0, 0, err
		}
		scale |= uint64(uint32(continuation)) << 2
	}

	fScale := float64(scale)
	return unpackLPVec3Axis((packed>>3)&lpVec3DataMask, fScale),
		unpackLPVec3Axis((packed>>18)&lpVec3DataMask, fScale),
		unpackLPVec3Axis((packed>>33)&lpVec3DataMask, fScale), nil
}

func unpackLPVec3Axis(raw uint64, fScale float64) float64 {
	if raw > 32766 {
		raw = 32766
	}
	return (float64(raw)*2.0/32766.0 - 1.0) * fScale
}

// LPVec3 appends Minecraft's variable-length low-precision vector encoding.
func (w *Writer) LPVec3(x, y, z float64) *Writer {
	x = sanitizeLPVec3(x)
	y = sanitizeLPVec3(y)
	z = sanitizeLPVec3(z)
	maxAbs := math.Abs(x)
	if ay := math.Abs(y); ay > maxAbs {
		maxAbs = ay
	}
	if az := math.Abs(z); az > maxAbs {
		maxAbs = az
	}
	if maxAbs < lpVec3MinValue {
		w.buf = append(w.buf, 0)
		return w
	}

	scale := uint64(math.Ceil(maxAbs))
	header := scale
	continuation := scale > 3
	if continuation {
		header = scale&3 | 4
	}
	fScale := float64(scale)
	packed := header | packLPVec3Axis(x, fScale)<<3 | packLPVec3Axis(y, fScale)<<18 | packLPVec3Axis(z, fScale)<<33

	w.buf = append(w.buf,
		byte(packed),
		byte(packed>>8),
		byte(packed>>40),
		byte(packed>>32),
		byte(packed>>24),
		byte(packed>>16),
	)
	if continuation {
		w.buf = AppendVarInt(w.buf, int32(scale>>2))
	}
	return w
}

func packLPVec3Axis(value, fScale float64) uint64 {
	normalized := value / fScale
	return uint64(math.Floor((normalized*0.5+0.5)*32766.0 + 0.5))
}

func sanitizeLPVec3(value float64) float64 {
	if math.IsNaN(value) {
		return 0
	}
	if value < -lpVec3MaxValue {
		return -lpVec3MaxValue
	}
	if value > lpVec3MaxValue {
		return lpVec3MaxValue
	}
	return value
}
