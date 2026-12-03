package nbt

import (
	"encoding/binary"
	"errors"
	"math"
)

var (
	errTruncated   = errors.New("nbt: truncated input")
	errBadTag      = errors.New("nbt: unknown tag id")
	errNegativeLen = errors.New("nbt: negative length")
	errTooDeep     = errors.New("nbt: nesting exceeds limit")
)

const maxDecodeDepth = 512

// decoder walks a byte slice, tracking a cursor.
type decoder struct {
	b     []byte
	pos   int
	depth int
}

// Unmarshal decodes a network-format payload (unnamed root) into a Tag.
func Unmarshal(b []byte) (Tag, error) {
	t, _, err := UnmarshalPrefix(b)
	return t, err
}

// UnmarshalPrefix decodes a single network-format payload (unnamed root) from
// the start of b, returning the decoded Tag and the number of bytes consumed.
func UnmarshalPrefix(b []byte) (Tag, int, error) {
	d := decoder{b: b}
	id, err := d.u8()
	if err != nil {
		return nil, 0, err
	}
	if id == TagEnd {
		return nil, d.pos, nil
	}
	t, err := d.payload(id)
	if err != nil {
		return nil, d.pos, err
	}
	return t, d.pos, nil
}

// UnmarshalNamed decodes a classic named-format payload, returning the root
// name and tag.
func UnmarshalNamed(b []byte) (string, Tag, error) {
	d := decoder{b: b}
	id, err := d.u8()
	if err != nil {
		return "", nil, err
	}
	if id == TagEnd {
		return "", nil, nil
	}
	name, err := d.str()
	if err != nil {
		return "", nil, err
	}
	t, err := d.payload(id)
	return name, t, err
}

func (d *decoder) need(n int) error {
	if n < 0 {
		return errNegativeLen
	}
	if n > len(d.b)-d.pos {
		return errTruncated
	}
	return nil
}

func (d *decoder) u8() (byte, error) {
	if err := d.need(1); err != nil {
		return 0, err
	}
	v := d.b[d.pos]
	d.pos++
	return v, nil
}

func (d *decoder) u16() (uint16, error) {
	if err := d.need(2); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint16(d.b[d.pos:])
	d.pos += 2
	return v, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.need(4); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint32(d.b[d.pos:])
	d.pos += 4
	return v, nil
}

func (d *decoder) u64() (uint64, error) {
	if err := d.need(8); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint64(d.b[d.pos:])
	d.pos += 8
	return v, nil
}

func (d *decoder) str() (string, error) {
	n, err := d.u16()
	if err != nil {
		return "", err
	}
	ln := int(n)
	if ln > len(d.b)-d.pos {
		return "", errTruncated
	}
	s, err := decodeModifiedUTF8(d.b[d.pos : d.pos+ln])
	d.pos += ln
	return s, err
}

// payload decodes a tag payload of the given type id.
func (d *decoder) payload(id byte) (Tag, error) {
	switch id {
	case TagByte:
		v, err := d.u8()
		return Byte(int8(v)), err
	case TagShort:
		v, err := d.u16()
		return Short(int16(v)), err
	case TagInt:
		v, err := d.u32()
		return Int(int32(v)), err
	case TagLong:
		v, err := d.u64()
		return Long(int64(v)), err
	case TagFloat:
		v, err := d.u32()
		return Float(math.Float32frombits(v)), err
	case TagDouble:
		v, err := d.u64()
		return Double(math.Float64frombits(v)), err
	case TagByteArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		count, err := d.count(n, 1)
		if err != nil {
			return nil, err
		}
		out := make(ByteArray, count)
		copy(out, d.b[d.pos:d.pos+count])
		d.pos += count
		return out, nil
	case TagString:
		s, err := d.str()
		return String(s), err
	case TagIntArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		count, err := d.count(n, 4)
		if err != nil {
			return nil, err
		}
		out := make(IntArray, count)
		src := d.b[d.pos : d.pos+count*4]
		d.pos += count * 4
		for i := range out {
			out[i] = int32(binary.BigEndian.Uint32(src[i*4:]))
		}
		return out, nil
	case TagLongArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		count, err := d.count(n, 8)
		if err != nil {
			return nil, err
		}
		out := make(LongArray, count)
		src := d.b[d.pos : d.pos+count*8]
		d.pos += count * 8
		for i := range out {
			out[i] = int64(binary.BigEndian.Uint64(src[i*8:]))
		}
		return out, nil
	case TagList:
		if d.depth >= maxDecodeDepth {
			return nil, errTooDeep
		}
		d.depth++
		t, err := d.list()
		d.depth--
		return t, err
	case TagCompound:
		if d.depth >= maxDecodeDepth {
			return nil, errTooDeep
		}
		d.depth++
		t, err := d.compound()
		d.depth--
		return t, err
	default:
		return nil, errBadTag
	}
}

func (d *decoder) count(n uint32, width int) (int, error) {
	count := int64(int32(n))
	if count < 0 {
		return 0, errNegativeLen
	}
	if count*int64(width) > int64(len(d.b)-d.pos) {
		return 0, errTruncated
	}
	return int(count), nil
}

// tagMinWidth returns the minimum number of bytes a single payload of tag id
// consumes on the wire, or 0 if id is not a valid non-end payload tag.
func tagMinWidth(id byte) int {
	switch id {
	case TagByte, TagCompound:
		return 1
	case TagShort, TagString:
		return 2
	case TagInt, TagFloat, TagByteArray, TagIntArray, TagLongArray:
		return 4
	case TagList:
		return 5
	case TagLong, TagDouble:
		return 8
	default:
		return 0
	}
}

func (d *decoder) list() (Tag, error) {
	elemID, err := d.u8()
	if err != nil {
		return nil, err
	}
	n, err := d.u32()
	if err != nil {
		return nil, err
	}
	count := int64(int32(n))
	if count < 0 {
		return nil, errNegativeLen
	}
	if count == 0 {
		return List{ElemID: elemID, Elems: make([]Tag, 0)}, nil
	}
	minWidth := tagMinWidth(elemID)
	if minWidth == 0 {
		return nil, errBadTag
	}
	if count*int64(minWidth) > int64(len(d.b)-d.pos) {
		return nil, errTruncated
	}
	elems := make([]Tag, int(count))
	for i := range elems {
		t, err := d.payload(elemID)
		if err != nil {
			return nil, err
		}
		elems[i] = t
	}
	return List{ElemID: elemID, Elems: elems}, nil
}

func (d *decoder) compound() (Tag, error) {
	c := NewCompound()
	for {
		id, err := d.u8()
		if err != nil {
			return nil, err
		}
		if id == TagEnd {
			return c, nil
		}
		name, err := d.str()
		if err != nil {
			return nil, err
		}
		t, err := d.payload(id)
		if err != nil {
			return nil, err
		}
		c.Set(name, t)
	}
}
