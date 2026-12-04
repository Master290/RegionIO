package nbt

import (
	"errors"
	"unicode/utf16"
	"unicode/utf8"
)

// errBadMUTF8 is returned when a modified-UTF-8 byte sequence is malformed.
var errBadMUTF8 = errors.New("nbt: invalid modified UTF-8")

// isPureMUTF8ASCII reports whether every byte of s is in 0x01..0x7F.
// NUL (0x00) is excluded because Java modified UTF-8 encodes U+0000 as 0xC0 0x80.
func isPureMUTF8ASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if byte(s[i]-1) >= 0x7F {
			return false
		}
	}
	return true
}

// asciiPrefixLen returns the index of the first byte in b that is not in
// 0x01..0x7F, or len(b) if every byte is pure modified-UTF-8 ASCII.
func asciiPrefixLen(b []byte) int {
	for i, c := range b {
		if byte(c-1) >= 0x7F {
			return i
		}
	}
	return len(b)
}

// encodeModifiedUTF8 encodes s as Java modified UTF-8: ASCII (0x01..0x7F) stays
// one byte, NUL and code points up to U+07FF take two bytes, U+0800..U+FFFF
// take three, and supplementary code points are split into a surrogate pair
// (six bytes).
func encodeModifiedUTF8(dst []byte, s string) []byte {
	i := 0
	for i < len(s) {
		c := s[i]
		if c == 0 || c >= 0x80 {
			break
		}
		i++
	}
	if i == len(s) {
		return append(dst, s...)
	}
	if i > 0 {
		dst = append(dst, s[:i]...)
	}
	for _, r := range s[i:] {
		switch {
		case r >= 0x0001 && r <= 0x007F:
			dst = append(dst, byte(r))
		case r == 0 || r <= 0x07FF:
			dst = append(dst,
				0xC0|byte(r>>6),
				0x80|byte(r&0x3F))
		case r <= 0xFFFF:
			dst = append(dst,
				0xE0|byte(r>>12),
				0x80|byte((r>>6)&0x3F),
				0x80|byte(r&0x3F))
		default:
			r1, r2 := utf16.EncodeRune(r)
			dst = append(dst,
				0xE0|byte(r1>>12),
				0x80|byte((r1>>6)&0x3F),
				0x80|byte(r1&0x3F),
				0xE0|byte(r2>>12),
				0x80|byte((r2>>6)&0x3F),
				0x80|byte(r2&0x3F))
		}
	}
	return dst
}

func nextMUTF8Unit(b []byte, i int) (uint16, int, bool) {
	c := b[i]
	switch {
	case c&0x80 == 0: // 0xxxxxxx
		return uint16(c), i + 1, true
	case c&0xE0 == 0xC0: // 110xxxxx 10xxxxxx
		if i+1 >= len(b) || b[i+1]&0xC0 != 0x80 {
			return 0, i, false
		}
		return uint16(c&0x1F)<<6 | uint16(b[i+1]&0x3F), i + 2, true
	case c&0xF0 == 0xE0: // 1110xxxx 10xxxxxx 10xxxxxx
		if i+2 >= len(b) || b[i+1]&0xC0 != 0x80 || b[i+2]&0xC0 != 0x80 {
			return 0, i, false
		}
		return uint16(c&0x0F)<<12 | uint16(b[i+1]&0x3F)<<6 | uint16(b[i+2]&0x3F), i + 3, true
	default:
		return 0, i, false
	}
}

// decodeModifiedUTF8 decodes b (length-delimited modified UTF-8) into a string.
func decodeModifiedUTF8(b []byte) (string, error) {
	if len(b) == 0 {
		return "", nil
	}
	i := asciiPrefixLen(b)
	if i == len(b) {
		return string(b), nil
	}
	return decodeModifiedUTF8Slow(b, i)
}

// decodeModifiedUTF8Slow decodes b starting from the first non-ASCII byte at
// index i (b[:i] is already verified to be pure 0x01..0x7F ASCII).
func decodeModifiedUTF8Slow(b []byte, i int) (string, error) {

	var stackBuf [128]byte
	var out []byte
	if len(b) <= len(stackBuf) {
		out = stackBuf[:0]
	} else {
		out = make([]byte, 0, len(b))
	}
	if i > 0 {
		out = append(out, b[:i]...)
	}

	for i < len(b) {
		u, next, ok := nextMUTF8Unit(b, i)
		if !ok {
			return "", errBadMUTF8
		}
		i = next
		switch {
		case u < 0xD800 || u > 0xDFFF:
			out = utf8.AppendRune(out, rune(u))
		case u <= 0xDBFF: // high surrogate
			if i < len(b) {
				u2, next2, ok2 := nextMUTF8Unit(b, i)
				if !ok2 {
					return "", errBadMUTF8
				}
				if u2 >= 0xDC00 && u2 <= 0xDFFF {
					out = utf8.AppendRune(out, utf16.DecodeRune(rune(u), rune(u2)))
					i = next2
					continue
				}
			}
			out = utf8.AppendRune(out, utf8.RuneError)
		default: // lone low surrogate
			out = utf8.AppendRune(out, utf8.RuneError)
		}
	}
	return string(out), nil
}
