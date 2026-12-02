package nbt

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

var (
	// ErrStringTooLong is returned when a modified-UTF-8 string exceeds the
	// 65535-byte NBT unsigned-short length limit.
	ErrStringTooLong = errors.New("nbt: encoded string exceeds 65535 bytes")
	// ErrUnsupportedTag is returned when encoding an unknown Tag implementation.
	ErrUnsupportedTag = errors.New("nbt: unsupported tag type")
	// ErrNilTag is returned when encoding a nil Tag, *Compound, or *List.
	ErrNilTag = errors.New("nbt: nil tag")
	// ErrListElemType is returned when a List element's ID does not match ElemID.
	ErrListElemType = errors.New("nbt: list element type mismatch")
)

// Marshal encodes root in the network format: the root tag's type byte followed
// by its payload, with no root name (Minecraft 1.20.2+).
// Panics if root cannot be encoded; callers encoding untrusted or arbitrary
// data should use MarshalErr.
func Marshal(root Tag) []byte {
	out, err := MarshalErr(root)
	if err != nil {
		panic(err)
	}
	return out
}

// MarshalErr encodes root in the network format (unnamed root, Minecraft 1.20.2+),
// returning an error instead of silently truncating oversized strings or
// panicking on unsupported/nil tags.
func MarshalErr(root Tag) ([]byte, error) {
	id, err := tagID(root)
	if err != nil {
		return nil, err
	}
	dst := []byte{id}
	return appendPayload(dst, root)
}

// MarshalNamed encodes root in the classic named format: type byte, root name,
// then payload. Used for files and legacy framing.
// Panics if name or root cannot be encoded; callers encoding untrusted or
// arbitrary data should use MarshalNamedErr.
func MarshalNamed(name string, root Tag) []byte {
	out, err := MarshalNamedErr(name, root)
	if err != nil {
		panic(err)
	}
	return out
}

// MarshalNamedErr encodes root in the classic named format, returning an error
// instead of silently truncating oversized strings or panicking on invalid tags.
func MarshalNamedErr(name string, root Tag) ([]byte, error) {
	id, err := tagID(root)
	if err != nil {
		return nil, err
	}
	dst := []byte{id}
	dst, err = appendString(dst, name)
	if err != nil {
		return nil, err
	}
	return appendPayload(dst, root)
}

func tagID(t Tag) (byte, error) {
	if t == nil {
		return 0, ErrNilTag
	}
	switch v := t.(type) {
	case Byte:
		return TagByte, nil
	case Short:
		return TagShort, nil
	case Int:
		return TagInt, nil
	case Long:
		return TagLong, nil
	case Float:
		return TagFloat, nil
	case Double:
		return TagDouble, nil
	case ByteArray:
		return TagByteArray, nil
	case String:
		return TagString, nil
	case IntArray:
		return TagIntArray, nil
	case LongArray:
		return TagLongArray, nil
	case List:
		return TagList, nil
	case *List:
		if v == nil {
			return 0, ErrNilTag
		}
		return TagList, nil
	case *Compound:
		if v == nil {
			return 0, ErrNilTag
		}
		return TagCompound, nil
	default:
		return 0, fmt.Errorf("%w: %T", ErrUnsupportedTag, t)
	}
}

// appendString writes a modified-UTF-8 string with an unsigned-short length.
func appendString(dst []byte, s string) ([]byte, error) {
	start := len(dst)
	dst = append(dst, 0, 0) // length placeholder
	dst = encodeModifiedUTF8(dst, s)
	n := len(dst) - start - 2
	if n > math.MaxUint16 {
		return nil, fmt.Errorf("%w: %d bytes", ErrStringTooLong, n)
	}
	binary.BigEndian.PutUint16(dst[start:], uint16(n))
	return dst, nil
}

// appendPayload writes a tag's payload (no type byte, no name).
func appendPayload(dst []byte, t Tag) ([]byte, error) {
	if t == nil {
		return nil, ErrNilTag
	}
	switch v := t.(type) {
	case Byte:
		return append(dst, byte(v)), nil
	case Short:
		return binary.BigEndian.AppendUint16(dst, uint16(v)), nil
	case Int:
		return binary.BigEndian.AppendUint32(dst, uint32(v)), nil
	case Long:
		return binary.BigEndian.AppendUint64(dst, uint64(v)), nil
	case Float:
		return binary.BigEndian.AppendUint32(dst, math.Float32bits(float32(v))), nil
	case Double:
		return binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(v))), nil
	case ByteArray:
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(v)))
		return append(dst, v...), nil
	case String:
		return appendString(dst, string(v))
	case IntArray:
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(v)))
		for _, n := range v {
			dst = binary.BigEndian.AppendUint32(dst, uint32(n))
		}
		return dst, nil
	case LongArray:
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(v)))
		for _, n := range v {
			dst = binary.BigEndian.AppendUint64(dst, uint64(n))
		}
		return dst, nil
	case List:
		return appendList(dst, v)
	case *List:
		if v == nil {
			return nil, ErrNilTag
		}
		return appendList(dst, *v)
	case *Compound:
		return appendCompound(dst, v)
	default:
		return nil, fmt.Errorf("%w: %T", ErrUnsupportedTag, t)
	}
}

func appendList(dst []byte, l List) ([]byte, error) {
	elemID := l.ElemID
	if len(l.Elems) == 0 {
		elemID = TagEnd // Java writes TagEnd for empty lists.
	}
	dst = append(dst, elemID)
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(l.Elems)))
	for _, e := range l.Elems {
		id, err := tagID(e)
		if err != nil {
			return nil, err
		}
		if id != elemID {
			return nil, fmt.Errorf("%w: list ElemID=%d, got element ID=%d", ErrListElemType, elemID, id)
		}
		dst, err = appendPayload(dst, e)
		if err != nil {
			return nil, err
		}
	}
	return dst, nil
}

func appendCompound(dst []byte, c *Compound) ([]byte, error) {
	if c == nil {
		return nil, ErrNilTag
	}
	for _, k := range c.keys {
		t := c.m[k]
		id, err := tagID(t)
		if err != nil {
			return nil, err
		}
		dst = append(dst, id)
		dst, err = appendString(dst, k)
		if err != nil {
			return nil, err
		}
		dst, err = appendPayload(dst, t)
		if err != nil {
			return nil, err
		}
	}
	return append(dst, TagEnd), nil
}
