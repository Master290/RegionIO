package server

import (
	"errors"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// HorseArmorDefense returns the vanilla 26.1.2 armor defense points for a horse
// armor item (leather=3, copper=4, iron=5, golden=7, diamond=11), or (0, false)
// if itemName is not valid horse armor.
func HorseArmorDefense(itemName string) (defense float32, ok bool) {
	switch canonicalResourceName(itemName) {
	case "minecraft:leather_horse_armor":
		return 3.0, true
	case "minecraft:copper_horse_armor":
		return 4.0, true
	case "minecraft:iron_horse_armor":
		return 5.0, true
	case "minecraft:golden_horse_armor":
		return 7.0, true
	case "minecraft:diamond_horse_armor":
		return 11.0, true
	default:
		return 0, false
	}
}

// IsHorseArmorItem reports whether itemName is a horse armor item.
func IsHorseArmorItem(itemName string) bool {
	_, ok := HorseArmorDefense(itemName)
	return ok
}

// CarpetColorByItemName maps a `minecraft:<color>_carpet` item to its 0..15
// DyeColor index, or (-1, false) if itemName is not a wool carpet.
func CarpetColorByItemName(itemName string) (int32, bool) {
	norm := strings.TrimPrefix(canonicalResourceName(itemName), "minecraft:")
	if !strings.HasSuffix(norm, "_carpet") || norm == "moss_carpet" || norm == "pale_moss_carpet" {
		return -1, false
	}
	colorName := strings.TrimSuffix(norm, "_carpet")
	return DyeColorIndexByItemName("minecraft:" + colorName + "_dye")
}

// CarpetItemNameByColor returns the canonical `minecraft:<color>_carpet` item
// identifier for a 0..15 DyeColor index.
func CarpetItemNameByColor(color int32) string {
	colors := [16]string{
		"white", "orange", "magenta", "light_blue",
		"yellow", "lime", "pink", "gray",
		"light_gray", "cyan", "purple", "blue",
		"brown", "green", "red", "black",
	}
	if color < 0 || int(color) >= len(colors) {
		return ""
	}
	return "minecraft:" + colors[color] + "_carpet"
}

// EncodeBodyEquipmentPacket encodes a ClientboundSetEquipmentPacket (0x66) for
// EquipmentSlot.BODY (slot 6), used to render horse armor and llama carpets.
func EncodeBodyEquipmentPacket(entityID int32, stack world.ItemStack) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)
	w.Byte(EquipmentSlotBody)
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
	} else {
		w.VarInt(stack.Count)
		w.VarInt(itemID)
		w.VarInt(0)
		w.VarInt(0)
	}
	return w.Bytes()
}

// EncodeHorseVariantDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// for a `minecraft:horse` entity carrying AbstractHorse flags (index 17) and
// packed coat/marking variant (index 18, INT).
func EncodeHorseVariantDataPacket(entityID int32, tamed, saddled, standing bool, variant, markings int32) []byte {
	var flags byte
	if tamed {
		flags |= AbstractHorseFlagTamed
	}
	if saddled {
		flags |= AbstractHorseFlagSaddled
	}
	if standing {
		flags |= AbstractHorseFlagStanding
	}
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataAbstractHorseFlags)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(EntityDataHorseTypeVariantID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(PackHorseTypeVariant(variant, markings))
	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeChestedHorseDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// for a donkey or mule carrying AbstractHorse flags (index 17) and DATA_ID_CHEST
// (index 18, BOOLEAN).
func EncodeChestedHorseDataPacket(entityID int32, tamed, saddled, standing, hasChest bool) []byte {
	var flags byte
	if tamed {
		flags |= AbstractHorseFlagTamed
	}
	if saddled {
		flags |= AbstractHorseFlagSaddled
	}
	if standing {
		flags |= AbstractHorseFlagStanding
	}
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataAbstractHorseFlags)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(EntityDataChestedHorseID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(hasChest)
	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeLlamaDataPacket encodes a ClientboundSetEntityDataPacket (0x63) for a
// `minecraft:llama` or `minecraft:trader_llama` carrying AbstractHorse flags
// (17), DATA_ID_CHEST (18), DATA_STRENGTH_ID (19), and DATA_VARIANT_ID (20).
func EncodeLlamaDataPacket(entityID int32, tamed, hasChest bool, strength, variant int32) []byte {
	var flags byte
	if tamed {
		flags |= AbstractHorseFlagTamed
	}
	if strength < MinLlamaStrength {
		strength = MinLlamaStrength
	}
	if strength > MaxLlamaStrength {
		strength = MaxLlamaStrength
	}
	w := protocol.NewWriter(28)
	w.VarInt(entityID)
	w.Byte(EntityDataAbstractHorseFlags)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(EntityDataChestedHorseID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(hasChest)
	w.Byte(EntityDataLlamaStrengthID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(strength)
	w.Byte(EntityDataLlamaVariantID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(variant)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeEquineOrLlamaDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeHorseVariantDataPacket, EncodeChestedHorseDataPacket, or
// EncodeLlamaDataPacket.
func DecodeEquineOrLlamaDataPacket(r *protocol.Reader) (entityID int32, flags byte, hasChest bool, variantOrPacked, strength, llamaVariant int32, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return
	}
	for {
		idx, rErr := r.ReadByte()
		if rErr != nil {
			err = rErr
			return
		}
		if idx == 0xFF {
			break
		}
		ser, sErr := r.VarInt()
		if sErr != nil {
			err = sErr
			return
		}
		switch idx {
		case EntityDataAbstractHorseFlags:
			if ser != EntityDataSerializerByte {
				err = errors.New("equine: unexpected flags serializer")
				return
			}
			flags, err = r.ReadByte()
		case EntityDataHorseTypeVariantID: // also EntityDataChestedHorseID (index 18)
			if ser == EntityDataSerializerInt {
				variantOrPacked, err = r.VarInt()
			} else if ser == EntityDataSerializerBool {
				hasChest, err = r.Bool()
			} else {
				err = errors.New("equine: unexpected index 18 serializer")
				return
			}
		case EntityDataLlamaStrengthID:
			if ser != EntityDataSerializerInt {
				err = errors.New("equine: unexpected strength serializer")
				return
			}
			strength, err = r.VarInt()
		case EntityDataLlamaVariantID:
			if ser != EntityDataSerializerInt {
				err = errors.New("equine: unexpected llama variant serializer")
				return
			}
			llamaVariant, err = r.VarInt()
		default:
			err = errors.New("equine: unexpected metadata index")
			return
		}
		if err != nil {
			return
		}
	}
	return
}

// SetHorseVariantAndMarkings sets the coat variant (0..6) and markings (0..4)
// on a `minecraft:horse` entity and broadcasts updated SynchedEntityData.
func (s *Server) SetHorseVariantAndMarkings(entityID, variant, markings int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeHorse {
		return false
	}
	if variant < 0 || variant >= HorseVariantCount {
		variant = 0
	}
	if markings < 0 || markings >= HorseMarkingCount {
		markings = 0
	}
	st := s.ensureEquineState(entityID, MobTypeHorse, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	st.HorseVariant = variant
	st.HorseMarkings = markings
	mgr.mu.Unlock()
	if tst, ok := s.GetTamedMobState(entityID); ok {
		s.broadcastTamedMobMetadata(ent, tst)
	}
	return true
}

// SetLlamaStrengthAndVariant sets the strength (1..5) and variant (0..3) on a
// `minecraft:llama` or `minecraft:trader_llama` and broadcasts updated metadata.
func (s *Server) SetLlamaStrengthAndVariant(entityID, strength, variant int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeLlama && norm != MobTypeTraderLlama {
		return false
	}
	if strength < MinLlamaStrength {
		strength = MinLlamaStrength
	}
	if strength > MaxLlamaStrength {
		strength = MaxLlamaStrength
	}
	if variant < 0 || variant >= LlamaVariantCount {
		variant = 0
	}
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	st.LlamaStrength = strength
	st.LlamaVariant = variant
	mgr.mu.Unlock()
	if tst, ok := s.GetTamedMobState(entityID); ok {
		s.broadcastTamedMobMetadata(ent, tst)
	}
	return true
}

// EquipHorseArmor equips an armorStack (`leather_horse_armor`, `copper_horse_armor`,
// `iron_horse_armor`, `golden_horse_armor`, or `diamond_horse_armor`) onto a
// tamed adult `minecraft:horse`, playing `entity.horse.armor` and broadcasting
// `ClientboundSetEquipmentPacket` for `EquipmentSlot.BODY` (slot 6).
func (s *Server) EquipHorseArmor(entityID int32, armorStack world.ItemStack) bool {
	if s == nil || s.entities == nil || entityID <= 0 || armorStack.IsEmpty() {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || s.IsMobBaby(entityID) {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeHorse && norm != MobTypeZombieHorse {
		return false
	}
	itemID := canonicalResourceName(armorStack.ResolvedID())
	if !IsHorseArmorItem(itemID) {
		return false
	}
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	if !st.ArmorItem.IsEmpty() {
		mgr.mu.Unlock()
		return false
	}
	equipped := world.NewNamedItemStack(itemID, 1)
	st.ArmorItem = equipped
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeBodyEquipmentPacket(entityID, equipped))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundHorseArmor, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 0.5, 1.0, 0))
	return true
}

// RemoveHorseArmor unequips and returns any worn horse armor from entityID.
func (s *Server) RemoveHorseArmor(entityID int32) (world.ItemStack, bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return world.ItemStack{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return world.ItemStack{}, false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeHorse && norm != MobTypeZombieHorse {
		return world.ItemStack{}, false
	}
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	if st.ArmorItem.IsEmpty() {
		mgr.mu.Unlock()
		return world.ItemStack{}, false
	}
	removed := st.ArmorItem
	st.ArmorItem = world.ItemStack{}
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeBodyEquipmentPacket(entityID, world.ItemStack{}))
	return removed, true
}

// EquipLlamaCarpet equips a wool carpet of carpetColor (0..15) onto a tamed
// adult llama or trader_llama, playing `entity.llama.swag` and broadcasting
// `ClientboundSetEquipmentPacket` for `EquipmentSlot.BODY` (slot 6).
func (s *Server) EquipLlamaCarpet(entityID int32, carpetColor int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 || carpetColor < 0 || carpetColor > 15 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || s.IsMobBaby(entityID) {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeLlama && norm != MobTypeTraderLlama {
		return false
	}
	carpetName := CarpetItemNameByColor(carpetColor)
	if carpetName == "" {
		return false
	}
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	if st.CarpetColor == carpetColor {
		mgr.mu.Unlock()
		return false
	}
	st.CarpetColor = carpetColor
	mgr.mu.Unlock()

	carpetStack := world.NewNamedItemStack(carpetName, 1)
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeBodyEquipmentPacket(entityID, carpetStack))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundLlamaSwag, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// ShearLlamaCarpet removes an equipped carpet from a llama/trader_llama (when
// sheared with `minecraft:shears`), dropping the carpet item and clearing
// `EquipmentSlot.BODY`.
func (s *Server) ShearLlamaCarpet(entityID int32) (world.ItemStack, bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return world.ItemStack{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return world.ItemStack{}, false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeLlama && norm != MobTypeTraderLlama {
		return world.ItemStack{}, false
	}
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	if st.CarpetColor < 0 {
		mgr.mu.Unlock()
		return world.ItemStack{}, false
	}
	color := st.CarpetColor
	st.CarpetColor = -1
	mgr.mu.Unlock()

	carpetName := CarpetItemNameByColor(color)
	dropped := world.NewNamedItemStack(carpetName, 1)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	if !dropped.IsEmpty() {
		s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, dropped)
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeBodyEquipmentPacket(entityID, world.ItemStack{}))
	return dropped, true
}

// EquipEquineChest attaches a `minecraft:chest` onto a tamed adult donkey,
// mule, llama, or trader_llama, unlocking its inventory (15 slots for
// donkey/mule, 3*Strength slots for llama/trader_llama).
func (s *Server) EquipEquineChest(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsChestedEquineMob(ent.TypeName) {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	st := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.Lock()
	if st.HasChest {
		mgr.mu.Unlock()
		return false
	}
	st.HasChest = true
	mgr.mu.Unlock()

	snd := SoundDonkeyChest
	if norm == MobTypeMule {
		snd = SoundMuleChest
	} else if norm == MobTypeLlama || norm == MobTypeTraderLlama {
		snd = SoundLlamaChest
	}
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(snd, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	if tst, ok := s.GetTamedMobState(entityID); ok {
		s.broadcastTamedMobMetadata(ent, tst)
	}
	return true
}

// EquineChestSlotCountFor returns the active chest slot capacity of entityID:
//   - 0 if the mob does not have a chest attached
//   - 15 for a chested Donkey or Mule
//   - 3 * Strength (3..15) for a chested Llama or Trader Llama
func (s *Server) EquineChestSlotCountFor(entityID int32) int {
	st, ok := s.GetEquineState(entityID)
	if !ok || !st.HasChest {
		return 0
	}
	if st.TypeName == MobTypeLlama || st.TypeName == MobTypeTraderLlama {
		str := int(st.LlamaStrength)
		if str < MinLlamaStrength {
			str = MinLlamaStrength
		}
		if str > MaxLlamaStrength {
			str = MaxLlamaStrength
		}
		return 3 * str
	}
	return EquineChestSlotCount
}

// EquineInventorySlot returns the item in chest slot (0..capacity-1) of entityID.
func (s *Server) EquineInventorySlot(entityID int32, slot int) world.ItemStack {
	capSlots := s.EquineChestSlotCountFor(entityID)
	if slot < 0 || slot >= capSlots {
		return world.ItemStack{}
	}
	st, ok := s.GetEquineState(entityID)
	if !ok {
		return world.ItemStack{}
	}
	return st.ChestItems[slot]
}

// SetEquineInventorySlot sets the item in chest slot (0..capacity-1) of entityID.
func (s *Server) SetEquineInventorySlot(entityID int32, slot int, stack world.ItemStack) bool {
	capSlots := s.EquineChestSlotCountFor(entityID)
	if slot < 0 || slot >= capSlots {
		return false
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.equines[entityID]
	if st == nil || !st.HasChest {
		return false
	}
	st.ChestItems[slot] = stack
	return true
}

// AddItemToEquineChest merges stack into a chested donkey/mule/llama's chest
// inventory and returns the number of items added.
func (s *Server) AddItemToEquineChest(entityID int32, stack world.ItemStack) int32 {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return 0
	}
	capSlots := s.EquineChestSlotCountFor(entityID)
	if capSlots <= 0 {
		return 0
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		return 0
	}
	maxStack := MaxItemStackSize
	if IsDamageableItem(stack.ResolvedID()) {
		maxStack = 1
	}
	mgr := s.equineManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.equines[entityID]
	if st == nil || !st.HasChest {
		return 0
	}
	rem := stack.Count
	var added int32
	for i := 0; i < capSlots && rem > 0; i++ {
		cur := st.ChestItems[i]
		if !cur.IsEmpty() && cur.ResolvedItemID() == itemID && cur.Count < maxStack {
			take := maxStack - cur.Count
			if take > rem {
				take = rem
			}
			st.ChestItems[i].Count += take
			rem -= take
			added += take
		}
	}
	for i := 0; i < capSlots && rem > 0; i++ {
		if st.ChestItems[i].IsEmpty() {
			take := rem
			if take > maxStack {
				take = maxStack
			}
			st.ChestItems[i] = world.NewItemStack(itemID, take)
			rem -= take
			added += take
		}
	}
	return added
}

// EquineBodyEquipmentPacket returns a ClientboundSetEquipmentPacket (0x66) if
// entityID has horse armor or a llama carpet equipped in EquipmentSlot.BODY.
func (s *Server) EquineBodyEquipmentPacket(entityID int32) []byte {
	st, ok := s.GetEquineState(entityID)
	if !ok {
		return nil
	}
	if !st.ArmorItem.IsEmpty() {
		return EncodeBodyEquipmentPacket(entityID, st.ArmorItem)
	}
	if st.CarpetColor >= 0 {
		if name := CarpetItemNameByColor(st.CarpetColor); name != "" {
			return EncodeBodyEquipmentPacket(entityID, world.NewNamedItemStack(name, 1))
		}
	}
	return nil
}

// ReduceHorseDamageByArmor reduces incoming physical damage to a horse by its
// equipped horse armor defense points using CombatRules.getDamageAfterAbsorb.
func (s *Server) ReduceHorseDamageByArmor(entityID int32, rawDamage float32) float32 {
	if rawDamage <= 0 {
		return 0
	}
	st, ok := s.GetEquineState(entityID)
	if !ok || st.ArmorItem.IsEmpty() {
		return rawDamage
	}
	def, valid := HorseArmorDefense(st.ArmorItem.ResolvedID())
	if !valid || def <= 0 {
		return rawDamage
	}
	return DamageAfterArmor(rawDamage, def, 0)
}

// EquineOrLlamaEntityDataPacket returns the full SynchedEntityData packet (0x63)
// for a horse, donkey, mule, skeleton_horse, zombie_horse, llama, or trader_llama.
func (s *Server) EquineOrLlamaEntityDataPacket(entityID int32, typeName string) []byte {
	if s == nil || entityID <= 0 {
		return nil
	}
	tst, ok := s.GetTamedMobState(entityID)
	norm := canonicalResourceName(typeName)
	est := s.ensureEquineState(entityID, norm, nil)
	mgr := s.equineManager()
	mgr.mu.RLock()
	eSnap := *est
	mgr.mu.RUnlock()

	standing := eSnap.RearingTicks > 0
	tamed := ok && tst.Tamed
	saddled := ok && tst.Saddled
	switch norm {
	case MobTypeHorse:
		return EncodeHorseVariantDataPacket(entityID, tamed, saddled, standing, eSnap.HorseVariant, eSnap.HorseMarkings)
	case MobTypeDonkey, MobTypeMule:
		return EncodeChestedHorseDataPacket(entityID, tamed, saddled, standing, eSnap.HasChest)
	case MobTypeLlama, MobTypeTraderLlama:
		return EncodeLlamaDataPacket(entityID, tamed, eSnap.HasChest, eSnap.LlamaStrength, eSnap.LlamaVariant)
	case MobTypeSkeletonHorse, MobTypeZombieHorse:
		return EncodeAbstractHorseDataPacket(entityID, tamed, saddled, standing)
	default:
		return nil
	}
}

// EquipEquineSaddle sets the saddled state on a tamed horse/donkey/mule/skeleton_horse/zombie_horse,
// plays entity.horse.saddle, and broadcasts updated metadata.
func (s *Server) EquipEquineSaddle(entityID int32, saddled bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	switch norm {
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse:
	default:
		return false
	}
	st := s.ensureTamedMobState(entityID, norm)
	mgr := s.tamedManager()
	mgr.mu.Lock()
	st.Saddled = saddled
	snap := *st
	mgr.mu.Unlock()
	if saddled {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundHorseSaddle, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 0.5, 1.0, 0))
	}
	s.broadcastTamedMobMetadata(ent, snap)
	return true
}

// IsEquineSaddled reports whether entityID currently has a saddle equipped.
func (s *Server) IsEquineSaddled(entityID int32) bool {
	st, ok := s.GetTamedMobState(entityID)
	return ok && st.Saddled
}

// HorseArmorItem returns the canonical item ID of any worn horse armor on entityID.
func (s *Server) HorseArmorItem(entityID int32) string {
	st, ok := s.GetEquineState(entityID)
	if !ok || st.ArmorItem.IsEmpty() {
		return ""
	}
	return canonicalResourceName(st.ArmorItem.ResolvedID())
}

// LlamaCarpetColor returns the DyeColor index (0..15) of any equipped carpet on
// entityID, or -1 if none.
func (s *Server) LlamaCarpetColor(entityID int32) int32 {
	st, ok := s.GetEquineState(entityID)
	if !ok {
		return -1
	}
	return st.CarpetColor
}

// LlamaCarpetItem returns the canonical carpet item ID equipped on entityID, or "".
func (s *Server) LlamaCarpetItem(entityID int32) string {
	color := s.LlamaCarpetColor(entityID)
	if color < 0 {
		return ""
	}
	return CarpetItemNameByColor(color)
}

// HasEquineChest reports whether entityID has an attached chest.
func (s *Server) HasEquineChest(entityID int32) bool {
	st, ok := s.GetEquineState(entityID)
	return ok && st.HasChest
}

// ShearEquineOrLlamaEquipment removes worn horse armor, llama carpet, or saddle
// when a player uses shears on an unmounted tamed equine/llama.
func (s *Server) ShearEquineOrLlamaEquipment(session *PlayerSession, entityID int32) (world.ItemStack, bool) {
	if s == nil || s.entities == nil || entityID <= 0 || s.EquineRider(entityID) > 0 {
		return world.ItemStack{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return world.ItemStack{}, false
	}
	dim := ent.EffectiveDimension()
	norm := canonicalResourceName(ent.TypeName)
	if norm == MobTypeLlama || norm == MobTypeTraderLlama {
		return s.ShearLlamaCarpet(entityID)
	}
	if norm == MobTypeHorse || norm == MobTypeZombieHorse {
		if dropped, ok := s.RemoveHorseArmor(entityID); ok {
			if !dropped.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, dropped)
			}
			return dropped, true
		}
	}
	if s.IsEquineSaddled(entityID) {
		s.EquipEquineSaddle(entityID, false)
		saddle := world.NewNamedItemStack("minecraft:saddle", 1)
		if !saddle.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, saddle)
		}
		return saddle, true
	}
	return world.ItemStack{}, false
}
