package persistence

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// CanonicalResourceName normalizes a Minecraft resource ID to lowercase
// "namespace:path" form, defaulting to "minecraft:".
func CanonicalResourceName(s string) string {
	return recipes.CanonicalResourceName(s)
}

// NormalizeDimension normalizes a dimension name fast for common vanilla IDs.
func NormalizeDimension(dim string) string {
	switch dim {
	case world.DimensionOverworld, world.DimensionNether, world.DimensionEnd:
		return dim
	case "":
		return world.DimensionOverworld
	}
	return world.NormalizeDimension(dim)
}

// BoolByte converts a boolean to vanilla NBT Byte (1 or 0).
func BoolByte(v bool) nbt.Byte {
	if v {
		return 1
	}
	return 0
}

// HasKey reports whether key exists in c.
func HasKey(c *nbt.Compound, key string) bool {
	if c == nil {
		return false
	}
	_, ok := c.Get(key)
	return ok
}

// CompoundTag returns the nested *nbt.Compound stored at key, if present.
func CompoundTag(c *nbt.Compound, key string) (*nbt.Compound, bool) {
	if c == nil {
		return nil, false
	}
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	sub, ok := t.(*nbt.Compound)
	return sub, ok
}

// ListTag returns the nbt.List stored at key, if present.
func ListTag(c *nbt.Compound, key string) (nbt.List, bool) {
	if c == nil {
		return nbt.List{}, false
	}
	t, ok := c.Get(key)
	if !ok {
		return nbt.List{}, false
	}
	l, ok := t.(nbt.List)
	return l, ok
}

// ListElems extracts the element slice from an nbt.List or *nbt.List tag.
func ListElems(tag nbt.Tag) []nbt.Tag {
	switch l := tag.(type) {
	case nbt.List:
		return l.Elems
	case *nbt.List:
		if l != nil {
			return l.Elems
		}
	}
	return nil
}

// GetListElems looks up key in c and returns its nbt.List elements, if present.
func GetListElems(c *nbt.Compound, key string) ([]nbt.Tag, bool) {
	if c == nil {
		return nil, false
	}
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	switch l := t.(type) {
	case nbt.List:
		return l.Elems, true
	case *nbt.List:
		if l != nil {
			return l.Elems, true
		}
	}
	return nil, false
}

// StringTag returns the string stored at key if it is an nbt.String.
func StringTag(c *nbt.Compound, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	t, ok := c.Get(key)
	if !ok {
		return "", false
	}
	s, ok := t.(nbt.String)
	return string(s), ok
}

// IntTag returns the int32 stored at key (accepting Int, Short, or Byte).
func IntTag(c *nbt.Compound, key string) (int32, bool) {
	if c == nil {
		return 0, false
	}
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	switch v := t.(type) {
	case nbt.Int:
		return int32(v), true
	case nbt.Short:
		return int32(v), true
	case nbt.Byte:
		return int32(v), true
	}
	return 0, false
}

// ByteTag returns the int8 stored at key if it is an nbt.Byte.
func ByteTag(c *nbt.Compound, key string) (int8, bool) {
	if c == nil {
		return 0, false
	}
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	if v, ok := t.(nbt.Byte); ok {
		return int8(v), true
	}
	return 0, false
}

// DoubleTag returns the float64 stored at key (accepting Double or Float).
func DoubleTag(c *nbt.Compound, key string) (float64, bool) {
	if c == nil {
		return 0, false
	}
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	switch v := t.(type) {
	case nbt.Double:
		return float64(v), true
	case nbt.Float:
		return float64(v), true
	}
	return 0, false
}

// Float64 searches keys in order and returns the first numeric value as float64.
func Float64(c *nbt.Compound, keys ...string) (float64, bool) {
	if c == nil {
		return 0, false
	}
	for _, k := range keys {
		t, ok := c.Get(k)
		if !ok {
			continue
		}
		switch v := t.(type) {
		case nbt.Double:
			return float64(v), true
		case nbt.Float:
			return float64(v), true
		case nbt.Int:
			return float64(v), true
		case nbt.Long:
			return float64(v), true
		}
	}
	return 0, false
}

// Int32 searches keys in order and returns the first integer value as int32.
func Int32(c *nbt.Compound, keys ...string) (int32, bool) {
	if c == nil {
		return 0, false
	}
	for _, k := range keys {
		t, ok := c.Get(k)
		if !ok {
			continue
		}
		switch v := t.(type) {
		case nbt.Int:
			return int32(v), true
		case nbt.Short:
			return int32(v), true
		case nbt.Byte:
			return int32(v), true
		case nbt.Long:
			return int32(v), true
		}
	}
	return 0, false
}

// Int64 searches keys in order and returns the first integer value as int64.
func Int64(c *nbt.Compound, keys ...string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	for _, k := range keys {
		t, ok := c.Get(k)
		if !ok {
			continue
		}
		switch v := t.(type) {
		case nbt.Long:
			return int64(v), true
		case nbt.Int:
			return int64(v), true
		case nbt.Short:
			return int64(v), true
		case nbt.Byte:
			return int64(v), true
		}
	}
	return 0, false
}

// BoolVal reads a boolean from nbt.Byte, nbt.Int, or nbt.String ("true"/"false").
func BoolVal(c *nbt.Compound, key string) (bool, bool) {
	if c == nil {
		return false, false
	}
	t, ok := c.Get(key)
	if !ok {
		return false, false
	}
	switch v := t.(type) {
	case nbt.Byte:
		return v != 0, true
	case nbt.Int:
		return v != 0, true
	case nbt.String:
		b, err := strconv.ParseBool(strings.TrimSpace(string(v)))
		return b, err == nil
	}
	return false, false
}

// StringSlice extracts all nbt.String entries from the nbt.List at key.
func StringSlice(c *nbt.Compound, key string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	l, ok := t.(nbt.List)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l.Elems))
	for _, e := range l.Elems {
		if s, ok := e.(nbt.String); ok {
			out = append(out, string(s))
		}
	}
	return out, true
}

// StringsToNBTList converts a string slice into an nbt.List of nbt.String.
func StringsToNBTList(items []string) nbt.List {
	elems := make([]nbt.Tag, len(items))
	for i, s := range items {
		elems[i] = nbt.String(s)
	}
	return nbt.List{ElemID: nbt.TagString, Elems: elems}
}

// TagFloat64 extracts a float64 from any numeric NBT scalar tag.
func TagFloat64(t nbt.Tag) (float64, bool) {
	switch v := t.(type) {
	case nbt.Double:
		return float64(v), true
	case nbt.Float:
		return float64(v), true
	case nbt.Int:
		return float64(v), true
	case nbt.Long:
		return float64(v), true
	default:
		return 0, false
	}
}

// TagFloat32 extracts a float32 from any numeric NBT scalar tag.
func TagFloat32(t nbt.Tag) (float32, bool) {
	switch v := t.(type) {
	case nbt.Float:
		return float32(v), true
	case nbt.Double:
		return float32(v), true
	case nbt.Int:
		return float32(v), true
	default:
		return 0, false
	}
}

// UUIDToNBTIntArray encodes a 16-byte UUID as vanilla's 4-int IntArray.
func UUIDToNBTIntArray(u [16]byte) nbt.IntArray {
	return nbt.IntArray{
		int32(binary.BigEndian.Uint32(u[0:4])),
		int32(binary.BigEndian.Uint32(u[4:8])),
		int32(binary.BigEndian.Uint32(u[8:12])),
		int32(binary.BigEndian.Uint32(u[12:16])),
	}
}

// UUIDFromNBTIntArray decodes vanilla's 4-int IntArray into a 16-byte UUID.
func UUIDFromNBTIntArray(arr nbt.IntArray) ([16]byte, bool) {
	var u [16]byte
	if len(arr) != 4 {
		return u, false
	}
	binary.BigEndian.PutUint32(u[0:4], uint32(arr[0]))
	binary.BigEndian.PutUint32(u[4:8], uint32(arr[1]))
	binary.BigEndian.PutUint32(u[8:12], uint32(arr[2]))
	binary.BigEndian.PutUint32(u[12:16], uint32(arr[3]))
	return u, true
}

// ByteArray16 reads a non-zero 16-byte nbt.ByteArray at key.
func ByteArray16(c *nbt.Compound, key string) ([16]byte, bool) {
	var out [16]byte
	if c == nil {
		return out, false
	}
	t, ok := c.Get(key)
	if !ok {
		return out, false
	}
	ba, ok := t.(nbt.ByteArray)
	if !ok || len(ba) != 16 {
		return out, false
	}
	copy(out[:], ba)
	return out, out != ([16]byte{})
}

// ParseUUIDString parses a 32-hex-digit UUID string (with or without hyphens).
func ParseUUIDString(s string) ([16]byte, bool) {
	var out [16]byte
	cleaned := strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(cleaned) != 32 {
		return out, false
	}
	raw, err := hex.DecodeString(cleaned)
	if err != nil || len(raw) != 16 {
		return out, false
	}
	copy(out[:], raw)
	return out, true
}

// UUIDField parses a non-zero UUID stored in Vanilla IntArray[4], legacy
// ByteArray[16], or hyphenated/hex String format across the candidate keys.
func UUIDField(c *nbt.Compound, keys ...string) ([16]byte, bool) {
	var zero [16]byte
	if c == nil {
		return zero, false
	}
	for _, key := range keys {
		t, ok := c.Get(key)
		if !ok {
			continue
		}
		switch v := t.(type) {
		case nbt.IntArray:
			if u, uok := UUIDFromNBTIntArray(v); uok && u != zero {
				return u, true
			}
		case nbt.ByteArray:
			if len(v) == 16 {
				var u [16]byte
				copy(u[:], v)
				if u != zero {
					return u, true
				}
			}
		case nbt.String:
			if u, ok := ParseUUIDString(string(v)); ok && u != zero {
				return u, true
			}
		}
	}
	return zero, false
}

// EncodeItemCompound serializes a non-empty ItemStack as `{id, count}`.
func EncodeItemCompound(st world.ItemStack) *nbt.Compound {
	if st.IsEmpty() || st.Count <= 0 {
		return nil
	}
	id := st.ResolvedID()
	if id == "" || id == "minecraft:air" {
		return nil
	}
	return nbt.NewCompound().
		Set("id", nbt.String(id)).
		Set("count", nbt.Int(st.Count))
}

// DecodeItemCompound decodes an item stack compound supporting both 26.1.2
// `count` (Int) and legacy `Count` (Byte/Int).
func DecodeItemCompound(c *nbt.Compound) world.ItemStack {
	if c == nil {
		return world.ItemStack{}
	}
	idRaw, _ := StringTag(c, "id")
	id := CanonicalResourceName(idRaw)
	count, _ := IntTag(c, "count")
	if count <= 0 {
		if b, ok := ByteTag(c, "Count"); ok && b > 0 {
			count = int32(b)
		} else if i, ok := IntTag(c, "Count"); ok && i > 0 {
			count = i
		}
	}
	if id == "" || id == "minecraft:air" || count <= 0 {
		return world.ItemStack{}
	}
	return world.NewNamedItemStack(id, count)
}

// DecodeVanillaCustomName parses Vanilla CustomName NBT in plain string, JSON
// text component, or 26.1.2 NBT compound (`{text: "..."}`) form.
func DecodeVanillaCustomName(c *nbt.Compound) string {
	if c == nil {
		return ""
	}
	t, ok := c.Get("CustomName")
	if !ok {
		return ""
	}
	switch v := t.(type) {
	case nbt.String:
		raw := strings.TrimSpace(string(v))
		if raw == "" {
			return ""
		}
		if strings.HasPrefix(raw, "{") {
			var obj struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(raw), &obj); err == nil && obj.Text != "" {
				return obj.Text
			}
		}
		if strings.HasPrefix(raw, "\"") && strings.HasSuffix(raw, "\"") {
			var unquoted string
			if err := json.Unmarshal([]byte(raw), &unquoted); err == nil {
				return unquoted
			}
		}
		return string(v)
	case *nbt.Compound:
		if v != nil {
			s, _ := StringTag(v, "text")
			return s
		}
	}
	return ""
}

// ClampVelToInt16 converts a blocks/tick velocity component to Minecraft's
// fixed-point int16 representation (scaled by 8000).
func ClampVelToInt16(v float64) int16 {
	scaled := math.Round(v * 8000.0)
	if scaled > math.MaxInt16 {
		return math.MaxInt16
	}
	if scaled < math.MinInt16 {
		return math.MinInt16
	}
	return int16(scaled)
}

// ExtractVanillaPos reads entity position from vanilla `Pos` [3]Double or legacy `X`/`Y`/`Z`.
func ExtractVanillaPos(comp *nbt.Compound) (x, y, z float64, ok bool) {
	if comp == nil {
		return 0, 0, 0, false
	}
	if pt, has := comp.Get("Pos"); has {
		if pl, isList := pt.(nbt.List); isList && len(pl.Elems) >= 3 {
			x, ok0 := TagFloat64(pl.Elems[0])
			y, ok1 := TagFloat64(pl.Elems[1])
			z, ok2 := TagFloat64(pl.Elems[2])
			if ok0 && ok1 && ok2 {
				return x, y, z, true
			}
		}
	}
	if HasKey(comp, "X") || HasKey(comp, "Y") || HasKey(comp, "Z") {
		dx, _ := DoubleTag(comp, "X")
		dy, _ := DoubleTag(comp, "Y")
		dz, _ := DoubleTag(comp, "Z")
		return dx, dy, dz, true
	}
	return 0, 0, 0, false
}

// ExtractVanillaMotion reads entity velocity from vanilla `Motion` [3]Double into int16 fixed-point.
func ExtractVanillaMotion(comp *nbt.Compound) (vx, vy, vz int16) {
	if comp == nil {
		return 0, 0, 0
	}
	if mt, has := comp.Get("Motion"); has {
		if ml, isList := mt.(nbt.List); isList && len(ml.Elems) >= 3 {
			mx, _ := TagFloat64(ml.Elems[0])
			my, _ := TagFloat64(ml.Elems[1])
			mz, _ := TagFloat64(ml.Elems[2])
			return ClampVelToInt16(mx), ClampVelToInt16(my), ClampVelToInt16(mz)
		}
	}
	return 0, 0, 0
}

// ExtractVanillaRotation reads entity rotation from vanilla `Rotation` [2]Float or legacy `Yaw`/`Pitch`.
func ExtractVanillaRotation(comp *nbt.Compound) (yaw, pitch float32) {
	if comp == nil {
		return 0, 0
	}
	if rt, has := comp.Get("Rotation"); has {
		if rl, isList := rt.(nbt.List); isList && len(rl.Elems) >= 2 {
			y, _ := TagFloat32(rl.Elems[0])
			p, _ := TagFloat32(rl.Elems[1])
			return y, p
		}
	}
	yf, _ := Float64(comp, "Yaw")
	pf, _ := Float64(comp, "Pitch")
	return float32(yf), float32(pf)
}

// ExtractVanillaBlockPos reads hanging/block position from 26.1.2 `block_pos` IntArray[3]
// or legacy `TileX`/`TileY`/`TileZ`.
func ExtractVanillaBlockPos(comp *nbt.Compound) (bx, by, bz int, ok bool) {
	if comp == nil {
		return 0, 0, 0, false
	}
	if bp, has := comp.Get("block_pos"); has {
		if arr, isArr := bp.(nbt.IntArray); isArr && len(arr) >= 3 {
			return int(arr[0]), int(arr[1]), int(arr[2]), true
		}
	}
	if HasKey(comp, "TileX") && HasKey(comp, "TileY") && HasKey(comp, "TileZ") {
		tx, _ := IntTag(comp, "TileX")
		ty, _ := IntTag(comp, "TileY")
		tz, _ := IntTag(comp, "TileZ")
		return int(tx), int(ty), int(tz), true
	}
	return 0, 0, 0, false
}
