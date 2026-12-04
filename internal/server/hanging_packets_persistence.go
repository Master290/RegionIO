package server

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EncodeDecorationAddEntityPacket encodes ClientboundAddEntityPacket (0x01) for
// an item_frame, glow_item_frame, painting, or armor_stand.
// For hanging entities (item frames and paintings), the trailing Data VarInt is
// the 3D Direction ordinal (0..5) and the coordinates are the block position,
// matching vanilla ItemFrame.getAddEntityPacket and Painting.getAddEntityPacket.
func (s *Server) EncodeDecorationAddEntityPacket(dst []byte, e *world.Entity) []byte {
	if e == nil {
		return dst
	}
	dataVal := int32(0)
	x, y, z := e.X, e.Y, e.Z
	if s != nil {
		dt := s.decorationTracker()
		dt.mu.RLock()
		switch canonicalResourceName(e.TypeName) {
		case EntityTypeItemFrame, EntityTypeGlowItemFrame:
			if st := dt.itemFrames[e.ID]; st != nil {
				dataVal = int32(st.Direction)
				x, y, z = float64(st.BlockX), float64(st.BlockY), float64(st.BlockZ)
			}
		case EntityTypePainting:
			if pt := dt.paintings[e.ID]; pt != nil {
				dataVal = int32(pt.Direction)
				x, y, z = float64(pt.BlockX), float64(pt.BlockY), float64(pt.BlockZ)
			}
		}
		dt.mu.RUnlock()
	}

	dst = protocol.AppendVarInt(dst, e.ID)
	dst = append(dst, e.UUID[:]...)
	dst = protocol.AppendVarInt(dst, int32(e.TypeID))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(x))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(z))
	dst = append(dst, 0) // zero velocity LPVec3
	dst = append(dst,
		encodeAngleByte(e.Pitch),
		encodeAngleByte(e.Yaw),
		encodeAngleByte(e.HeadYaw),
	)
	dst = protocol.AppendVarInt(dst, dataVal)
	return dst
}

// EncodeItemFrameEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an item_frame or glow_item_frame in protocol 775:
//   - index 8 (DIRECTION, serializer 12): VarInt(direction)
//   - index 9 (ITEM_STACK, serializer 7): OptionalItemStack
//   - index 10 (INT, serializer 1): VarInt(rotation)
func EncodeItemFrameEntityDataPacket(entityID int32, direction int, item world.ItemStack, rotation int) []byte {
	return EncodeItemFrameMapEntityDataPacket(entityID, direction, item, rotation, 0, false)
}

// EncodeItemFrameMapEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an item_frame or glow_item_frame, including DataComponentMapID (46) when
// hasMapID is true and the framed item is minecraft:filled_map.
func EncodeItemFrameMapEntityDataPacket(entityID int32, direction int, item world.ItemStack, rotation int, mapID int32, hasMapID bool) []byte {
	return EncodeItemFrameFullEntityDataPacket(entityID, direction, item, rotation, mapID, hasMapID, false)
}

// EncodeItemFrameFullEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an item_frame or glow_item_frame, including optional EntitySharedFlagInvisible
// at index 0 and DataComponentMapID (46) at index 9.
func EncodeItemFrameFullEntityDataPacket(entityID int32, direction int, item world.ItemStack, rotation int, mapID int32, hasMapID bool, invisible bool) []byte {
	w := protocol.NewWriter(40)
	w.VarInt(entityID)

	if invisible {
		// Index 0: DATA_SHARED_FLAGS_ID (invisible bit 0x20)
		w.Byte(EntityDataSharedFlagsID)
		w.VarInt(EntityDataSerializerByte)
		w.Byte(EntitySharedFlagInvisible)
	}

	// Index 8: DATA_DIRECTION
	w.Byte(EntityDataHangingDirectionID)
	w.VarInt(EntityDataSerializerDirection)
	w.VarInt(int32(direction))

	// Index 9: DATA_ITEM
	w.Byte(EntityDataItemFrameItemID)
	w.VarInt(EntityDataSerializerItemStack)
	EncodeSlotWithMapID(w, item, mapID, hasMapID)

	// Index 10: DATA_ROTATION
	w.Byte(EntityDataItemFrameRotID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(int32(rotation % ItemFrameRotationSteps))

	w.Byte(0xFF)
	return w.Bytes()
}

// EncodePaintingEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for a painting in protocol 775:
//   - index 8 (DIRECTION, serializer 12): VarInt(direction)
//   - index 9 (PAINTING_VARIANT, serializer 34): Holder<PaintingVariant> = VarInt(variantRegistryIndex + 1)
func EncodePaintingEntityDataPacket(entityID int32, direction int, variantRegistryIndex int) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)

	// Index 8: DATA_DIRECTION
	w.Byte(EntityDataHangingDirectionID)
	w.VarInt(EntityDataSerializerDirection)
	w.VarInt(int32(direction))

	// Index 9: DATA_PAINTING_VARIANT_ID (Holder.Reference encoded as registryIndex + 1)
	w.Byte(EntityDataPaintingVariantID)
	w.VarInt(EntityDataSerializerPaintingVariant)
	if variantRegistryIndex < 0 {
		variantRegistryIndex = 0
	}
	w.VarInt(int32(variantRegistryIndex + 1))

	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeArmorStandEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for an armor_stand in protocol 775:
//   - index 0 (BYTE, serializer 0): shared entity flags (onFire 0x01, invisible 0x20)
//   - index 5 (BOOLEAN, serializer 8): noGravity
//   - index 15 (BYTE, serializer 0): client flags (small, showArms, noBasePlate, marker)
//   - indices 16..21 (ROTATIONS, serializer 9): 6 x (3 x Float32) poses
func EncodeArmorStandEntityDataPacket(st ArmorStandState) []byte {
	w := protocol.NewWriter(104)
	w.VarInt(st.EntityID)

	// Index 0: DATA_SHARED_FLAGS_ID (invisible / on fire)
	w.Byte(EntityDataSharedFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(st.SharedEntityFlagsByte())

	// Index 5: DATA_NO_GRAVITY
	w.Byte(EntityDataNoGravityID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(st.NoGravity)

	// Index 15: DATA_CLIENT_FLAGS
	w.Byte(EntityDataArmorStandFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(st.Flags)

	poses := [6]struct {
		id  byte
		rot Rotations3f
	}{
		{EntityDataArmorStandHeadPoseID, st.HeadPose},
		{EntityDataArmorStandBodyPoseID, st.BodyPose},
		{EntityDataArmorStandLArmPoseID, st.LeftArmPose},
		{EntityDataArmorStandRArmPoseID, st.RightArmPose},
		{EntityDataArmorStandLLegPoseID, st.LeftLegPose},
		{EntityDataArmorStandRLegPoseID, st.RightLegPose},
	}
	for _, p := range poses {
		w.Byte(p.id)
		w.VarInt(EntityDataSerializerRotations)
		w.Float32(p.rot[0])
		w.Float32(p.rot[1])
		w.Float32(p.rot[2])
	}

	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeArmorStandEquipmentPacket encodes ClientboundSetEquipmentPacket (0x66)
// for all 6 equipment slots (MAINHAND=0 .. HEAD=5) of an armor stand.
func EncodeArmorStandEquipmentPacket(entityID int32, equipment [EquipmentSlotCount]world.ItemStack) []byte {
	w := protocol.NewWriter(64)
	w.VarInt(entityID)
	for slot := 0; slot < EquipmentSlotCount; slot++ {
		slotByte := byte(slot)
		if slot < EquipmentSlotCount-1 {
			slotByte |= 0x80 // CONTINUE_MASK (-128)
		}
		w.Byte(slotByte)
		stack := equipment[slot]
		itemID := stack.ResolvedItemID()
		if stack.IsEmpty() || itemID <= 0 {
			w.VarInt(0)
		} else {
			w.VarInt(stack.Count)
			w.VarInt(itemID)
			w.VarInt(0)
			w.VarInt(0)
		}
	}
	return w.Bytes()
}

// DecorationEntityDataPacket returns the encoded ClientboundSetEntityDataPacket (0x63)
// for an item frame, glow item frame, painting, or armor stand.
func (s *Server) DecorationEntityDataPacket(entityID int32) []byte {
	if s == nil {
		return nil
	}
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()

	if st := dt.itemFrames[entityID]; st != nil {
		return EncodeItemFrameFullEntityDataPacket(entityID, st.Direction, st.Item, st.Rotation, st.MapID, st.HasMapID, st.Invisible)
	}
	if pt := dt.paintings[entityID]; pt != nil {
		return EncodePaintingEntityDataPacket(entityID, pt.Direction, pt.Variant.RegistryIndex)
	}
	if as := dt.armorStands[entityID]; as != nil {
		return EncodeArmorStandEntityDataPacket(*as)
	}
	return nil
}

// ArmorStandEquipmentPacket returns the encoded ClientboundSetEquipmentPacket (0x66)
// for the armor stand with entityID, or nil if not found.
func (s *Server) ArmorStandEquipmentPacket(entityID int32) []byte {
	if s == nil {
		return nil
	}
	dt := s.decorationTracker()
	dt.mu.RLock()
	st := dt.armorStands[entityID]
	if st == nil {
		dt.mu.RUnlock()
		return nil
	}
	eq := st.Equipment
	dt.mu.RUnlock()
	return EncodeArmorStandEquipmentPacket(entityID, eq)
}

// SaveDecorationsToNBT serializes all active item frames, glow item frames,
// paintings, and armor stands on s into an NBT Compound tag.
func (s *Server) SaveDecorationsToNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if s == nil || s.entities == nil {
		root.Set("Decorations", nbt.List{ElemID: nbt.TagEnd})
		return root
	}

	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()

	var elems []nbt.Tag

	for id, st := range dt.itemFrames {
		if st == nil || s.entities.Get(id) == nil {
			continue
		}
		c := nbt.NewCompound()
		if st.Glow {
			c.Set("id", nbt.String(EntityTypeGlowItemFrame))
		} else {
			c.Set("id", nbt.String(EntityTypeItemFrame))
		}
		c.Set("Dimension", nbt.String(world.NormalizeDimension(st.Dimension)))
		c.Set("TileX", nbt.Int(int32(st.BlockX)))
		c.Set("TileY", nbt.Int(int32(st.BlockY)))
		c.Set("TileZ", nbt.Int(int32(st.BlockZ)))
		c.Set("Facing", nbt.Byte(int8(st.Direction)))
		c.Set("ItemRotation", nbt.Byte(int8(st.Rotation)))
		if st.Fixed {
			c.Set("Fixed", nbt.Byte(1))
		}
		if st.Invisible {
			c.Set("Invisible", nbt.Byte(1))
		}
		if !st.Item.IsEmpty() {
			itemTag := nbt.NewCompound()
			itemTag.Set("id", nbt.String(st.Item.ResolvedID()))
			itemTag.Set("count", nbt.Int(st.Item.Count))
			if st.HasMapID {
				itemTag.Set("map", nbt.Int(st.MapID))
				comps := nbt.NewCompound()
				comps.Set("minecraft:map_id", nbt.Int(st.MapID))
				itemTag.Set("components", comps)
			}
			c.Set("Item", itemTag)
		}
		elems = append(elems, c)
	}

	for id, pt := range dt.paintings {
		if pt == nil || s.entities.Get(id) == nil {
			continue
		}
		c := nbt.NewCompound()
		c.Set("id", nbt.String(EntityTypePainting))
		c.Set("Dimension", nbt.String(world.NormalizeDimension(pt.Dimension)))
		c.Set("TileX", nbt.Int(int32(pt.BlockX)))
		c.Set("TileY", nbt.Int(int32(pt.BlockY)))
		c.Set("TileZ", nbt.Int(int32(pt.BlockZ)))
		c.Set("facing", nbt.Byte(int8(pt.Direction)))
		c.Set("variant", nbt.String(pt.Variant.ID))
		elems = append(elems, c)
	}

	for id, as := range dt.armorStands {
		ent := s.entities.Get(id)
		if as == nil || ent == nil {
			continue
		}
		c := nbt.NewCompound()
		WriteArmorStandFieldsToNBT(c, as, ent)
		elems = append(elems, c)
	}

	if len(elems) == 0 {
		root.Set("Decorations", nbt.List{ElemID: nbt.TagEnd})
	} else {
		root.Set("Decorations", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	}
	return root
}

// LoadDecorationsFromNBT restores item frames, glow item frames, paintings, and
// armor stands from an NBT Compound produced by SaveDecorationsToNBT.
func (s *Server) LoadDecorationsFromNBT(root *nbt.Compound) (loaded int) {
	if s == nil || s.entities == nil || root == nil {
		return 0
	}
	listTag, ok := root.Get("Decorations")
	if !ok {
		return 0
	}
	list, ok := listTag.(nbt.List)
	if !ok {
		return 0
	}

	for _, elem := range list.Elems {
		c, ok := elem.(*nbt.Compound)
		if !ok || c == nil {
			continue
		}
		idType := nbtStringField(c, "id")
		dim := nbtStringField(c, "Dimension")
		if dim == "" {
			dim = world.DimensionOverworld
		}

		switch canonicalResourceName(idType) {
		case EntityTypeItemFrame, EntityTypeGlowItemFrame:
			glow := canonicalResourceName(idType) == EntityTypeGlowItemFrame
			bx := int(nbtIntField(c, "TileX"))
			by := int(nbtIntField(c, "TileY"))
			bz := int(nbtIntField(c, "TileZ"))
			dir := int(nbtByteField(c, "Facing"))
			rot := int(nbtByteField(c, "ItemRotation"))
			fixed := nbtByteField(c, "Fixed") != 0
			invisible := nbtByteField(c, "Invisible") != 0

			entID, err := s.SpawnItemFrame(dim, bx, by, bz, dir, glow)
			if err != nil || entID == 0 {
				continue
			}
			var itemStack world.ItemStack
			var mapID int32
			var hasMapID bool
			if itemRaw, hasItem := c.Get("Item"); hasItem {
				if itemComp, ok := itemRaw.(*nbt.Compound); ok && itemComp != nil {
					itemName := nbtStringField(itemComp, "id")
					count := nbtIntField(itemComp, "count")
					if count <= 0 {
						count = 1
					}
					itemStack = world.NewNamedItemStack(itemName, count)
					if _, hasMap := itemComp.Get("map"); hasMap {
						mapID = nbtIntField(itemComp, "map")
						hasMapID = true
					} else if compsRaw, hasComps := itemComp.Get("components"); hasComps {
						if comps, ok := compsRaw.(*nbt.Compound); ok && comps != nil {
							if _, hasMapComp := comps.Get("minecraft:map_id"); hasMapComp {
								mapID = nbtIntField(comps, "minecraft:map_id")
								hasMapID = true
							}
						}
					} else if canonicalResourceName(itemName) == FilledMapItemID {
						mapID = 0
						hasMapID = true
					}
				}
			}
			dt := s.decorationTracker()
			dt.mu.Lock()
			if st := dt.itemFrames[entID]; st != nil {
				st.Item = itemStack
				st.MapID = mapID
				st.HasMapID = hasMapID
				st.Rotation = rot % ItemFrameRotationSteps
				st.Fixed = fixed
				st.Invisible = invisible
			}
			dt.mu.Unlock()
			if hasMapID {
				s.AddItemFrameToMap(mapID, entID, bx, by, bz, dir)
			}
			loaded++

		case EntityTypePainting:
			bx := int(nbtIntField(c, "TileX"))
			by := int(nbtIntField(c, "TileY"))
			bz := int(nbtIntField(c, "TileZ"))
			dir := int(nbtByteField(c, "facing"))
			variant := nbtStringField(c, "variant")
			if variant == "" {
				variant = "minecraft:kebab"
			}
			entID, err := s.SpawnPainting(dim, bx, by, bz, dir, variant)
			if err != nil || entID == 0 {
				continue
			}
			loaded++

		case EntityTypeArmorStand:
			x := nbtDoubleField(c, "X")
			y := nbtDoubleField(c, "Y")
			z := nbtDoubleField(c, "Z")
			yaw := nbtFloatField(c, "Yaw")

			entID, err := s.SpawnArmorStand(dim, x, y, z, yaw)
			if err != nil || entID == 0 {
				continue
			}
			dt := s.decorationTracker()
			dt.mu.Lock()
			if st := dt.armorStands[entID]; st != nil {
				ReadArmorStandFieldsFromNBT(c, st)
			}
			dt.mu.Unlock()
			loaded++
		}
	}
	return loaded
}

// SaveDecorationsFile persists all decorative entities to <WorldDir>/decorations.nbt
// when WorldDir is configured.
func (s *Server) SaveDecorationsFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	comp := s.SaveDecorationsToNBT()
	data := nbt.MarshalNamed("", comp)
	if err := os.MkdirAll(s.cfg.WorldDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(s.cfg.WorldDir, "decorations.nbt")
	return writeFileAtomic(path, data, 0o644)
}

// LoadDecorationsFile loads saved decorative entities from <WorldDir>/decorations.nbt
// when present.
func (s *Server) LoadDecorationsFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	path := filepath.Join(s.cfg.WorldDir, "decorations.nbt")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, tag, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return err
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok || comp == nil {
		return nil
	}
	dt := s.decorationTracker()
	dt.mu.Lock()
	dt.loadedDisk = true
	dt.mu.Unlock()
	s.LoadDecorationsFromNBT(comp)
	return nil
}

func nbtStringField(c *nbt.Compound, key string) string {
	if t, ok := c.Get(key); ok {
		if s, ok := t.(nbt.String); ok {
			return string(s)
		}
	}
	return ""
}

func nbtIntField(c *nbt.Compound, key string) int32 {
	if t, ok := c.Get(key); ok {
		switch v := t.(type) {
		case nbt.Int:
			return int32(v)
		case nbt.Short:
			return int32(v)
		case nbt.Byte:
			return int32(v)
		}
	}
	return 0
}

func nbtByteField(c *nbt.Compound, key string) int8 {
	if t, ok := c.Get(key); ok {
		if v, ok := t.(nbt.Byte); ok {
			return int8(v)
		}
	}
	return 0
}

func nbtFloatField(c *nbt.Compound, key string) float32 {
	if t, ok := c.Get(key); ok {
		if v, ok := t.(nbt.Float); ok {
			return float32(v)
		}
	}
	return 0
}

func nbtDoubleField(c *nbt.Compound, key string) float64 {
	if t, ok := c.Get(key); ok {
		if v, ok := t.(nbt.Double); ok {
			return float64(v)
		}
	}
	return 0
}
