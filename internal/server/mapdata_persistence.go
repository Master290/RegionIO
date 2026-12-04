package server

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- ClientboundMapItemDataPacket (0x32) Encoding & Decoding ---

// EncodeMapItemDataPacket encodes a ClientboundMapItemDataPacket (0x32, protocol 775):
//   - VarInt(mapId)
//   - Byte(scale)
//   - Bool(locked)
//   - Bool(hasDecorations) + [VarInt(count) + MapDecoration...]
//   - ColorPatch: Byte(width=0) if nil, else Byte(width), Byte(height), Byte(startX), Byte(startY), VarInt(len), ByteArray
func EncodeMapItemDataPacket(mapID int32, scale byte, locked bool, decorations []MapDecoration, patch *MapColorPatch) []byte {
	capHint := 32 + len(decorations)*8
	if patch != nil {
		capHint += len(patch.Colors) + 16
	}
	w := protocol.NewWriter(capHint)
	w.VarInt(mapID)
	w.Byte(scale)
	w.Bool(locked)

	if decorations != nil {
		w.Bool(true)
		w.VarInt(int32(len(decorations)))
		for _, dec := range decorations {
			w.VarInt(dec.Type)
			w.Byte(byte(dec.X))
			w.Byte(byte(dec.Z))
			w.Byte(byte(dec.Rotation & 15))
			if dec.CustomName != "" {
				w.Bool(true)
				w.Raw(nbt.Marshal(nbt.String(dec.CustomName)))
			} else {
				w.Bool(false)
			}
		}
	} else {
		w.Bool(false)
	}

	if patch != nil && patch.Width > 0 && patch.Height > 0 && len(patch.Colors) == patch.Width*patch.Height {
		w.Byte(byte(patch.Width))
		w.Byte(byte(patch.Height))
		w.Byte(byte(patch.StartX))
		w.Byte(byte(patch.StartY))
		w.VarInt(int32(len(patch.Colors)))
		w.Raw(patch.Colors)
	} else {
		w.Byte(0)
	}
	return w.Bytes()
}

func readProtocolBytes(r *protocol.Reader, n int) ([]byte, error) {
	if n < 0 || r.Remaining() < n {
		return nil, protocol.ErrShortBuffer
	}
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// DecodeMapItemDataPacket decodes a ClientboundMapItemDataPacket (0x32, protocol 775) payload.
func DecodeMapItemDataPacket(r *protocol.Reader) (mapID int32, scale byte, locked bool, decorations []MapDecoration, patch *MapColorPatch, err error) {
	mapID, err = r.VarInt()
	if err != nil {
		return 0, 0, false, nil, nil, err
	}
	scale, err = r.ReadByte()
	if err != nil {
		return 0, 0, false, nil, nil, err
	}
	locked, err = r.Bool()
	if err != nil {
		return 0, 0, false, nil, nil, err
	}
	hasDec, err := r.Bool()
	if err != nil {
		return 0, 0, false, nil, nil, err
	}
	if hasDec {
		count, err := r.VarInt()
		if err != nil {
			return 0, 0, false, nil, nil, err
		}
		if count < 0 || count > 4096 {
			return 0, 0, false, nil, nil, errors.New("server: invalid map decoration count")
		}
		decorations = make([]MapDecoration, count)
		for i := int32(0); i < count; i++ {
			dt, err := r.VarInt()
			if err != nil {
				return 0, 0, false, nil, nil, err
			}
			dxB, err := r.ReadByte()
			if err != nil {
				return 0, 0, false, nil, nil, err
			}
			dzB, err := r.ReadByte()
			if err != nil {
				return 0, 0, false, nil, nil, err
			}
			rotB, err := r.ReadByte()
			if err != nil {
				return 0, 0, false, nil, nil, err
			}
			hasName, err := r.Bool()
			if err != nil {
				return 0, 0, false, nil, nil, err
			}
			var name string
			if hasName {
				tagType, err := r.ReadByte()
				if err != nil {
					return 0, 0, false, nil, nil, err
				}
				if tagType == nbt.TagString {
					strLen, err := r.Uint16()
					if err != nil {
						return 0, 0, false, nil, nil, err
					}
					raw, err := readProtocolBytes(r, int(strLen))
					if err != nil {
						return 0, 0, false, nil, nil, err
					}
					name = string(raw)
				}
			}
			decorations[i] = MapDecoration{
				Type:       dt,
				X:          int8(dxB),
				Z:          int8(dzB),
				Rotation:   int8(rotB) & 15,
				CustomName: name,
			}
		}
	}

	cols, err := r.ReadByte()
	if err != nil {
		return mapID, scale, locked, decorations, nil, err
	}
	if cols > 0 {
		rows, err := r.ReadByte()
		if err != nil {
			return mapID, scale, locked, decorations, nil, err
		}
		sx, err := r.ReadByte()
		if err != nil {
			return mapID, scale, locked, decorations, nil, err
		}
		sy, err := r.ReadByte()
		if err != nil {
			return mapID, scale, locked, decorations, nil, err
		}
		dataLen, err := r.VarInt()
		if err != nil {
			return mapID, scale, locked, decorations, nil, err
		}
		rawColors, err := readProtocolBytes(r, int(dataLen))
		if err != nil {
			return mapID, scale, locked, decorations, nil, err
		}
		patch = &MapColorPatch{
			StartX: int(sx),
			StartY: int(sy),
			Width:  int(cols),
			Height: int(rows),
			Colors: rawColors,
		}
	}
	return mapID, scale, locked, decorations, patch, nil
}

// EncodeSlotWithMapID writes a protocol 775 Slot carrying DataComponentMapID (46)
// when stack is a filled_map and hasMapID is true.
func EncodeSlotWithMapID(w *protocol.Writer, stack world.ItemStack, mapID int32, hasMapID bool) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	if hasMapID && stack.ResolvedID() == FilledMapItemID {
		w.VarInt(1)                  // 1 added component
		w.VarInt(0)                  // 0 removed components
		w.VarInt(DataComponentMapID) // minecraft:map_id (46)
		w.VarInt(mapID)              // MapId value
	} else {
		w.VarInt(0)
		w.VarInt(0)
	}
}

func encodeContainerSetSlotWithMapID(containerID, stateID int32, slot int, stack world.ItemStack, mapID int32, hasMapID bool) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(slot))
	EncodeSlotWithMapID(w, stack, mapID, hasMapID)
	return w.Bytes()
}

// EncodeSlotWithMapIDAndPostProcessing writes a protocol 775 Slot carrying DataComponentMapID (46)
// and optional DataComponentMapPostProcessing (48: Lock=0, Scale=1) when stack is a filled_map.
func EncodeSlotWithMapIDAndPostProcessing(w *protocol.Writer, stack world.ItemStack, mapID int32, hasMapID bool, postProc int32, hasPostProc bool) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	if stack.ResolvedID() != FilledMapItemID || (!hasMapID && !hasPostProc) {
		w.VarInt(0)
		w.VarInt(0)
		return
	}
	added := int32(0)
	if hasMapID {
		added++
	}
	if hasPostProc {
		added++
	}
	w.VarInt(added)
	w.VarInt(0)
	if hasMapID {
		w.VarInt(DataComponentMapID)
		w.VarInt(mapID)
	}
	if hasPostProc {
		w.VarInt(DataComponentMapPostProcessing)
		w.VarInt(postProc)
	}
}

func encodeContainerSetSlotWithMapIDAndPostProcessing(containerID, stateID int32, slot int, stack world.ItemStack, mapID int32, hasMapID bool, postProc int32, hasPostProc bool) []byte {
	w := protocol.NewWriter(28)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(slot))
	EncodeSlotWithMapIDAndPostProcessing(w, stack, mapID, hasMapID, postProc, hasPostProc)
	return w.Bytes()
}

// --- NBT & Disk Persistence (data/map_<id>.dat and data/idcounts.dat) ---

const mapDataVersion26_1_2 int32 = 4790

// ToNBT serializes MapItemSavedData into the vanilla <WorldDir>/data/map_<id>.dat root compound.
func (d *MapItemSavedData) ToNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if d == nil {
		return root
	}
	d.mu.RLock()
	defer d.mu.RUnlock()

	root.Set("DataVersion", nbt.Int(mapDataVersion26_1_2))
	data := nbt.NewCompound()
	data.Set("xCenter", nbt.Int(d.CenterX))
	data.Set("zCenter", nbt.Int(d.CenterZ))
	data.Set("scale", nbt.Byte(int8(d.Scale)))
	data.Set("dimension", nbt.String(world.NormalizeDimension(d.Dimension)))
	data.Set("trackingPosition", boolToNBTByte(d.TrackingPosition))
	data.Set("unlimitedTracking", boolToNBTByte(d.UnlimitedTracking))
	data.Set("locked", boolToNBTByte(d.Locked))

	colors := make([]byte, MapPixelCount)
	copy(colors, d.Colors[:])
	data.Set("colors", nbt.ByteArray(colors))

	bannerElems := make([]nbt.Tag, 0, len(d.Banners))
	for _, b := range d.Banners {
		bc := nbt.NewCompound()
		bc.Set("pos", nbt.IntArray([]int32{int32(b.X), int32(b.Y), int32(b.Z)}))
		bc.Set("color", nbt.String(b.Color))
		if b.CustomName != "" {
			bc.Set("name", nbt.String(b.CustomName))
		}
		bannerElems = append(bannerElems, bc)
	}
	bannerElemID := byte(nbt.TagCompound)
	if len(bannerElems) == 0 {
		bannerElemID = nbt.TagEnd
	}
	data.Set("banners", nbt.List{ElemID: bannerElemID, Elems: bannerElems})

	frameElems := make([]nbt.Tag, 0, len(d.Frames))
	for _, f := range d.Frames {
		fc := nbt.NewCompound()
		fc.Set("pos", nbt.IntArray([]int32{int32(f.X), int32(f.Y), int32(f.Z)}))
		fc.Set("rotation", nbt.Int(int32(f.Rotation)))
		fc.Set("entity_id", nbt.Int(f.EntityID))
		frameElems = append(frameElems, fc)
	}
	frameElemID := byte(nbt.TagCompound)
	if len(frameElems) == 0 {
		frameElemID = nbt.TagEnd
	}
	data.Set("frames", nbt.List{ElemID: frameElemID, Elems: frameElems})

	if len(d.Targets) > 0 {
		targetElems := make([]nbt.Tag, 0, len(d.Targets))
		for _, t := range d.Targets {
			tc := nbt.NewCompound()
			tc.Set("key", nbt.String(t.Key))
			tc.Set("type", nbt.Int(t.Type))
			tc.Set("x", nbt.Double(t.X))
			tc.Set("z", nbt.Double(t.Z))
			tc.Set("rot", nbt.Double(t.Rotation))
			targetElems = append(targetElems, tc)
		}
		data.Set("targets", nbt.List{ElemID: nbt.TagCompound, Elems: targetElems})
	}

	root.Set("data", data)
	return root
}

// MapSavedDataFromNBT decodes a MapItemSavedData from a vanilla map_<id>.dat NBT compound.
func MapSavedDataFromNBT(mapID int32, root *nbt.Compound) (*MapItemSavedData, error) {
	if root == nil {
		return nil, errors.New("server: nil map NBT root")
	}
	data := root
	if inner, ok := nbtCompoundTag(root, "data"); ok && inner != nil {
		data = inner
	}

	cx, _ := nbtIntTag(data, "xCenter")
	cz, _ := nbtIntTag(data, "zCenter")
	scaleI8, _ := nbtByteTag(data, "scale")
	scale := byte(scaleI8)
	if scale > MapMaxScale {
		scale = MapMaxScale
	}
	dim, _ := nbtStringTag(data, "dimension")
	if dim == "" {
		dim = world.DimensionOverworld
	}
	tracking := true
	if tb, ok := nbtByteTag(data, "trackingPosition"); ok {
		tracking = tb != 0
	}
	unlimited, _ := nbtByteTag(data, "unlimitedTracking")
	locked, _ := nbtByteTag(data, "locked")

	out := &MapItemSavedData{
		MapID:             mapID,
		CenterX:           cx,
		CenterZ:           cz,
		Dimension:         world.NormalizeDimension(dim),
		TrackingPosition:  tracking,
		UnlimitedTracking: unlimited != 0,
		Scale:             scale,
		Locked:            locked != 0,
		Banners:           make(map[string]MapBannerMarker),
		Frames:            make(map[string]MapFrameMarker),
		Targets:           make(map[string]MapTargetDecoration),
		Decorations:       make(map[string]MapDecoration),
	}

	if rawColors, ok := data.Get("colors"); ok {
		if ba, ok := rawColors.(nbt.ByteArray); ok {
			for i := 0; i < len(ba) && i < MapPixelCount; i++ {
				out.Colors[i] = ba[i]
			}
		}
	}

	if bannersList, ok := nbtListTag(data, "banners"); ok {
		for _, elem := range bannersList.Elems {
			bc, ok := elem.(*nbt.Compound)
			if !ok || bc == nil {
				continue
			}
			posTag, ok := bc.Get("pos")
			if !ok {
				continue
			}
			posArr, ok := posTag.(nbt.IntArray)
			if !ok || len(posArr) < 3 {
				continue
			}
			color, _ := nbtStringTag(bc, "color")
			name, _ := nbtStringTag(bc, "name")
			m := MapBannerMarker{
				X:          int(posArr[0]),
				Y:          int(posArr[1]),
				Z:          int(posArr[2]),
				Color:      color,
				CustomName: name,
			}
			out.Banners[m.Key()] = m
			out.addDecorationLocked(m.DecorationType(), m.Key(), float64(m.X)+0.5, float64(m.Z)+0.5, 180.0, m.CustomName, 0)
		}
	}

	if framesList, ok := nbtListTag(data, "frames"); ok {
		for _, elem := range framesList.Elems {
			fc, ok := elem.(*nbt.Compound)
			if !ok || fc == nil {
				continue
			}
			posTag, ok := fc.Get("pos")
			if !ok {
				continue
			}
			posArr, ok := posTag.(nbt.IntArray)
			if !ok || len(posArr) < 3 {
				continue
			}
			rot, _ := nbtIntTag(fc, "rotation")
			entID, _ := nbtIntTag(fc, "entity_id")
			fm := MapFrameMarker{
				X:        int(posArr[0]),
				Y:        int(posArr[1]),
				Z:        int(posArr[2]),
				Rotation: int(rot),
				EntityID: entID,
			}
			out.Frames[fm.Key()] = fm
			out.addDecorationLocked(MapDecorationFrame, fm.DecorationKey(), float64(fm.X), float64(fm.Z), float64(fm.Rotation), "", 0)
		}
	}

	if targetsList, ok := nbtListTag(data, "targets"); ok {
		for _, elem := range targetsList.Elems {
			tc, ok := elem.(*nbt.Compound)
			if !ok || tc == nil {
				continue
			}
			key, _ := nbtStringTag(tc, "key")
			dt, _ := nbtIntTag(tc, "type")
			tx, _ := nbtDoubleTag(tc, "x")
			tz, _ := nbtDoubleTag(tc, "z")
			rot, _ := nbtDoubleTag(tc, "rot")
			out.AddTargetDecoration(key, dt, tx, tz, rot)
		}
	}

	return out, nil
}

// SaveMapFile writes <WorldDir>/data/map_<mapID>.dat as gzipped NBT.
func (s *Server) SaveMapFile(mapID int32) error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	data, ok := s.GetMapData(mapID)
	if !ok || data == nil {
		return nil
	}
	dir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("map_%d.dat", mapID))
	raw := nbt.MarshalNamed("", data.ToNBT())
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return writeFileAtomic(path, buf.Bytes(), 0o644)
}

// SaveAllMaps writes all registered MapItemSavedData files (<WorldDir>/data/map_<id>.dat)
// and <WorldDir>/data/idcounts.dat.
func (s *Server) SaveAllMaps() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	st := s.mapStore()
	st.mu.RLock()
	ids := make([]int32, 0, len(st.maps))
	for id := range st.maps {
		ids = append(ids, id)
	}
	lastMapID := st.nextMapID - 1
	st.mu.RUnlock()

	for _, id := range ids {
		if err := s.SaveMapFile(id); err != nil {
			return err
		}
	}

	dir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	idRoot := nbt.NewCompound()
	idRoot.Set("DataVersion", nbt.Int(mapDataVersion26_1_2))
	idData := nbt.NewCompound()
	idData.Set("map", nbt.Int(lastMapID))
	idRoot.Set("data", idData)

	raw := nbt.MarshalNamed("", idRoot)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "idcounts.dat"), buf.Bytes(), 0o644)
}

// LoadMapFile loads <WorldDir>/data/map_<mapID>.dat into the server's map store.
func (s *Server) LoadMapFile(mapID int32) (*MapItemSavedData, error) {
	if s == nil || s.cfg.WorldDir == "" {
		return nil, os.ErrNotExist
	}
	path := filepath.Join(s.cfg.WorldDir, "data", fmt.Sprintf("map_%d.dat", mapID))
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	decomp, err := io.ReadAll(gz)
	if err != nil {
		return nil, err
	}
	_, tag, err := nbt.UnmarshalNamed(decomp)
	if err != nil {
		return nil, err
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		return nil, errors.New("server: map file root is not Compound")
	}
	data, err := MapSavedDataFromNBT(mapID, root)
	if err != nil {
		return nil, err
	}
	s.SetMapData(mapID, data)
	return data, nil
}

// LoadAllMaps loads <WorldDir>/data/idcounts.dat and all <WorldDir>/data/map_<id>.dat files.
func (s *Server) LoadAllMaps() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	dir := filepath.Join(s.cfg.WorldDir, "data")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, "map_") && strings.HasSuffix(name, ".dat") {
			numStr := strings.TrimSuffix(strings.TrimPrefix(name, "map_"), ".dat")
			if id64, err := strconv.ParseInt(numStr, 10, 32); err == nil && id64 >= 0 {
				_, _ = s.LoadMapFile(int32(id64))
			}
		}
	}
	return nil
}

func boolToNBTByte(v bool) nbt.Byte {
	if v {
		return 1
	}
	return 0
}

func nbtCompoundTag(c *nbt.Compound, key string) (*nbt.Compound, bool) {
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

func nbtListTag(c *nbt.Compound, key string) (nbt.List, bool) {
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

func nbtIntTag(c *nbt.Compound, key string) (int32, bool) {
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

func nbtByteTag(c *nbt.Compound, key string) (int8, bool) {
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

func nbtStringTag(c *nbt.Compound, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	t, ok := c.Get(key)
	if !ok {
		return "", false
	}
	if v, ok := t.(nbt.String); ok {
		return string(v), true
	}
	return "", false
}

func nbtDoubleTag(c *nbt.Compound, key string) (float64, bool) {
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
