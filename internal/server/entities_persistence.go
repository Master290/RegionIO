package server

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

const worldEntitiesFileName = "world_entities.dat"

func (s *Server) worldEntitiesFilePath() string {
	if s == nil {
		return ""
	}
	dir := strings.TrimSpace(s.cfg.WorldDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, worldEntitiesFileName)
}

// openAnvilRootStore returns s.store when available, or opens a temporary Store
// rooted at s.cfg.WorldDir (returning a closeFunc to release it). When create
// is false and WorldDir does not exist, (nil, noop, nil) is returned.
func (s *Server) openAnvilRootStore(create bool) (*world.Store, func(), error) {
	noop := func() {}
	if s == nil {
		return nil, noop, nil
	}
	if s.store != nil {
		return s.store, noop, nil
	}
	dir := strings.TrimSpace(s.cfg.WorldDir)
	if dir == "" {
		return nil, noop, nil
	}
	if !create {
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, noop, nil
			}
			return nil, noop, err
		}
		if !info.IsDir() {
			return nil, noop, nil
		}
	}
	st, err := world.NewStore(dir)
	if err != nil {
		return nil, noop, err
	}
	return st, func() { _ = st.Close() }, nil
}

// isPersistableWorldEntityType reports whether normType (canonical resource ID)
// belongs to the general living-mob persistence set (excluding entities with
// specialized RegionIO persistence files and transient entities).
func isPersistableWorldEntityType(normType string) bool {
	if normType == "" || normType == "minecraft:player" {
		return false
	}
	if normType == world.ItemEntityTypeName || normType == world.ExperienceOrbEntityTypeName {
		return false
	}
	if IsVehicleEntity(normType) || IsDecorationEntity(normType) || IsStandardProjectileEntityType(normType) {
		return false
	}
	if IsEquineOrLlamaMob(normType) {
		return false
	}
	switch normType {
	case MobTypeWarden,
		MobTypeVillager,
		MobTypeBee,
		MobTypeWanderingTrader,
		MobTypeEnderDragon:
		return false
	case "minecraft:tnt",
		"minecraft:falling_block",
		"minecraft:lightning_bolt",
		"minecraft:area_effect_cloud",
		"minecraft:evoker_fangs",
		"minecraft:eye_of_ender",
		"minecraft:firework_rocket",
		"minecraft:fishing_bobber",
		"minecraft:shulker_bullet",
		"minecraft:llama_spit",
		"minecraft:dragon_fireball",
		"minecraft:wither_skull",
		"minecraft:small_fireball",
		"minecraft:fireball",
		"minecraft:wind_charge",
		"minecraft:breeze_wind_charge",
		"minecraft:end_crystal",
		"minecraft:marker",
		"minecraft:interaction",
		"minecraft:block_display",
		"minecraft:item_display",
		"minecraft:text_display",
		"minecraft:ominous_item_spawner",
		"minecraft:leash_knot",
		"minecraft:glow_item_frame",
		"minecraft:item_frame",
		"minecraft:painting",
		"minecraft:armor_stand":
		return false
	}
	return true
}

// isAnvilPersistableEntityType reports whether normType should be serialized
// into / hydrated from standard Vanilla 26.1.2 Anvil `entities/r.*.mca` files.
// Unlike isPersistableWorldEntityType, this includes villagers, vehicles,
// hanging decorations, bees, wardens, and equines/llamas so RegionIO worlds
// are 100% interchangeable with Vanilla Minecraft Java 26.1.2.
func isAnvilPersistableEntityType(normType string) bool {
	if normType == "" || normType == "minecraft:player" {
		return false
	}
	if normType == world.ItemEntityTypeName || normType == world.ExperienceOrbEntityTypeName {
		return false
	}
	if IsStandardProjectileEntityType(normType) {
		return false
	}
	switch normType {
	case "minecraft:tnt",
		"minecraft:falling_block",
		"minecraft:lightning_bolt",
		"minecraft:area_effect_cloud",
		"minecraft:evoker_fangs",
		"minecraft:eye_of_ender",
		"minecraft:firework_rocket",
		"minecraft:fishing_bobber",
		"minecraft:shulker_bullet",
		"minecraft:llama_spit",
		"minecraft:dragon_fireball",
		"minecraft:wither_skull",
		"minecraft:small_fireball",
		"minecraft:fireball",
		"minecraft:wind_charge",
		"minecraft:breeze_wind_charge",
		"minecraft:end_crystal",
		"minecraft:marker",
		"minecraft:interaction",
		"minecraft:block_display",
		"minecraft:item_display",
		"minecraft:text_display",
		"minecraft:ominous_item_spawner",
		"minecraft:leash_knot",
		MobTypeEnderDragon:
		return false
	}
	return true
}

// SetMobCustomNameVisible2612 sets whether entityID's CustomName nameplate is
// always rendered visible above the mob.
func (s *Server) SetMobCustomNameVisible2612(entityID int32, visible bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	if s.entities.Get(entityID) == nil {
		return false
	}
	mgr := s.mobSystemsMgr()
	mgr.mu.Lock()
	st := mgr.getOrCreate(entityID)
	st.CustomNameVisible = visible
	mgr.mu.Unlock()
	return true
}

// GetMobCustomNameVisible2612 reports whether entityID's CustomName nameplate
// is explicitly marked always visible.
func (s *Server) GetMobCustomNameVisible2612(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	mgr := s.mobSystemsMgr()
	mgr.mu.RLock()
	st := mgr.meta[entityID]
	visible := st != nil && st.CustomNameVisible
	mgr.mu.RUnlock()
	return visible
}

func worldEntityEncodeItemCompound(st world.ItemStack) *nbt.Compound {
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

func worldEntityDecodeItemCompound(c *nbt.Compound) world.ItemStack {
	if c == nil {
		return world.ItemStack{}
	}
	id := canonicalResourceName(nbtStringField(c, "id"))
	count := nbtIntField(c, "count")
	if count <= 0 {
		if b := nbtByteField(c, "Count"); b > 0 {
			count = int32(b)
		} else if i := nbtIntField(c, "Count"); i > 0 {
			count = i
		}
	}
	if id == "" || id == "minecraft:air" || count <= 0 {
		return world.ItemStack{}
	}
	return world.NewNamedItemStack(id, count)
}

func nbtHasKey(c *nbt.Compound, key string) bool {
	if c == nil {
		return false
	}
	_, ok := c.Get(key)
	return ok
}

func nbtByteArray16(c *nbt.Compound, key string) ([16]byte, bool) {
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

// nbtUUIDField parses a UUID stored in Vanilla IntArray[4], legacy ByteArray[16],
// or hyphenated/hex String format.
func nbtUUIDField(c *nbt.Compound, keys ...string) ([16]byte, bool) {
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
			if u, uok := intArrayNBTToUUID(v); uok && u != zero {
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
			if u, ok := parseUUIDString(string(v)); ok && u != zero {
				return u, true
			}
		}
	}
	return zero, false
}

func parseUUIDString(s string) ([16]byte, bool) {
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

func nbtNumberInt32(c *nbt.Compound, key string) (int32, bool) {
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
	case nbt.Byte:
		return int32(v), true
	case nbt.Short:
		return int32(v), true
	case nbt.Long:
		return int32(v), true
	default:
		return 0, false
	}
}

func nbtNumberInt64(c *nbt.Compound, key string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	t, ok := c.Get(key)
	if !ok {
		return 0, false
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
	default:
		return 0, false
	}
}

func nbtTagFloat64(t nbt.Tag) (float64, bool) {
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

func nbtTagFloat32(t nbt.Tag) (float32, bool) {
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

func worldEntityBoolByte(v bool) nbt.Byte {
	if v {
		return 1
	}
	return 0
}

// decodeVanillaCustomName parses Vanilla CustomName NBT in any of its formats:
// plain string ("Rex"), JSON text component (`{"text":"Rex"}` or `"Rex"`), or
// 26.1.2 NBT compound (`{text: "Rex"}`).
func decodeVanillaCustomName(c *nbt.Compound) string {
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
			return nbtStringField(v, "text")
		}
	}
	return ""
}

func parsePandaGeneString(name string) (PandaGene, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "normal":
		return PandaGeneNormal, true
	case "lazy":
		return PandaGeneLazy, true
	case "worried":
		return PandaGeneWorried, true
	case "playful":
		return PandaGenePlayful, true
	case "brown":
		return PandaGeneBrown, true
	case "weak":
		return PandaGeneWeak, true
	case "aggressive":
		return PandaGeneAggressive, true
	default:
		return PandaGeneNormal, false
	}
}

func parseFrogVariantTag(c *nbt.Compound) (int32, bool) {
	for _, key := range []string{"variant", "FrogVariant"} {
		t, ok := c.Get(key)
		if !ok {
			continue
		}
		switch v := t.(type) {
		case nbt.String:
			switch canonicalResourceName(string(v)) {
			case "minecraft:cold":
				return FrogVariantCold, true
			case "minecraft:temperate":
				return FrogVariantTemperate, true
			case "minecraft:warm":
				return FrogVariantWarm, true
			}
		case nbt.Int:
			return int32(v), true
		case nbt.Byte:
			return int32(v), true
		}
	}
	return -1, false
}

func parseCopperOxidationTag(c *nbt.Compound) (world.CopperOxidationStage, bool) {
	if t, ok := c.Get("weather_state"); ok {
		if sv, ok := t.(nbt.String); ok {
			switch strings.ToLower(strings.TrimSpace(string(sv))) {
			case "unaffected":
				return world.CopperStageUnaffected, true
			case "exposed":
				return world.CopperStageExposed, true
			case "weathered":
				return world.CopperStageWeathered, true
			case "oxidized":
				return world.CopperStageOxidized, true
			}
		}
	}
	if v, ok := nbtNumberInt32(c, "CopperGolemOxidation"); ok {
		return world.CopperOxidationStage(byte(v)), true
	}
	if v, ok := nbtNumberInt32(c, "OxidationStage"); ok {
		return world.CopperOxidationStage(byte(v)), true
	}
	return world.CopperStageUnaffected, false
}

func isZombieBabyStyleMob(norm string) bool {
	switch norm {
	case "minecraft:zombie",
		"minecraft:zombie_villager",
		"minecraft:husk",
		"minecraft:drowned",
		"minecraft:zombified_piglin",
		"minecraft:piglin":
		return true
	default:
		return false
	}
}

func clampVelToInt16(v float64) int16 {
	scaled := math.Round(v * 8000.0)
	if scaled > math.MaxInt16 {
		return math.MaxInt16
	}
	if scaled < math.MinInt16 {
		return math.MinInt16
	}
	return int16(scaled)
}

func equipmentSlotToVanillaName(slot int) string {
	switch slot {
	case EquipmentSlotMainHand:
		return "mainhand"
	case EquipmentSlotOffHand:
		return "offhand"
	case EquipmentSlotFeet:
		return "feet"
	case EquipmentSlotLegs:
		return "legs"
	case EquipmentSlotChest:
		return "chest"
	case EquipmentSlotHead:
		return "head"
	default:
		return ""
	}
}

// encodeVanillaEntityNBT serializes a live world entity into a standard Vanilla
// Minecraft Java 26.1.2 entity NBT compound suitable for `entities/r.*.mca`.
func (s *Server) encodeVanillaEntityNBT(e *world.Entity) (*nbt.Compound, bool) {
	if s == nil || e == nil {
		return nil, false
	}
	norm := canonicalResourceName(e.TypeName)
	if !isAnvilPersistableEntityType(norm) {
		return nil, false
	}

	// Vehicles (chest_minecart, hopper_minecart, boats, chest boats, etc.).
	if IsVehicleEntity(norm) {
		rawComp, ok := s.WriteVehicleToNBT(e.ID)
		if !ok || rawComp == nil {
			return nil, false
		}
		out := nbt.NewCompound()
		for _, k := range rawComp.Keys() {
			if k == "Dimension" {
				continue
			}
			if val, has := rawComp.Get(k); has {
				out.Set(k, val)
			}
		}
		if e.UUID != ([16]byte{}) {
			out.Set("UUID", uuidToIntArrayNBT(e.UUID))
		}
		out.Set("OnGround", worldEntityBoolByte(e.OnGround))
		return out, true
	}

	// Hanging & Decoration entities (item_frame, glow_item_frame, painting, armor_stand).
	switch norm {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		st, ok := s.ItemFrameState(e.ID)
		if !ok {
			return nil, false
		}
		c := nbt.NewCompound().
			Set("id", nbt.String(norm)).
			Set("UUID", uuidToIntArrayNBT(e.UUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(e.X), nbt.Double(e.Y), nbt.Double(e.Z)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(e.Yaw), nbt.Float(e.Pitch)}}).
			Set("OnGround", worldEntityBoolByte(e.OnGround)).
			Set("TileX", nbt.Int(int32(st.BlockX))).
			Set("TileY", nbt.Int(int32(st.BlockY))).
			Set("TileZ", nbt.Int(int32(st.BlockZ))).
			Set("block_pos", nbt.IntArray{int32(st.BlockX), int32(st.BlockY), int32(st.BlockZ)}).
			Set("Facing", nbt.Byte(int8(st.Direction))).
			Set("ItemRotation", nbt.Byte(int8(st.Rotation)))
		if st.Fixed {
			c.Set("Fixed", nbt.Byte(1))
		}
		if st.Invisible {
			c.Set("Invisible", nbt.Byte(1))
		}
		if !st.Item.IsEmpty() {
			itemTag := nbt.NewCompound().
				Set("id", nbt.String(st.Item.ResolvedID())).
				Set("count", nbt.Int(st.Item.Count))
			if st.HasMapID {
				itemTag.Set("components", nbt.NewCompound().Set("minecraft:map_id", nbt.Int(st.MapID)))
			}
			c.Set("Item", itemTag)
		}
		return c, true

	case EntityTypePainting:
		pt, ok := s.PaintingState(e.ID)
		if !ok {
			return nil, false
		}
		c := nbt.NewCompound().
			Set("id", nbt.String(EntityTypePainting)).
			Set("UUID", uuidToIntArrayNBT(e.UUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(e.X), nbt.Double(e.Y), nbt.Double(e.Z)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(e.Yaw), nbt.Float(e.Pitch)}}).
			Set("OnGround", worldEntityBoolByte(e.OnGround)).
			Set("TileX", nbt.Int(int32(pt.BlockX))).
			Set("TileY", nbt.Int(int32(pt.BlockY))).
			Set("TileZ", nbt.Int(int32(pt.BlockZ))).
			Set("block_pos", nbt.IntArray{int32(pt.BlockX), int32(pt.BlockY), int32(pt.BlockZ)}).
			Set("facing", nbt.Byte(int8(pt.Direction))).
			Set("variant", nbt.String(pt.Variant.ID))
		return c, true

	case EntityTypeArmorStand:
		as, ok := s.ArmorStandState(e.ID)
		if !ok {
			return nil, false
		}
		c := nbt.NewCompound()
		WriteArmorStandFieldsToNBT(c, &as, e)
		// Ensure standard Vanilla Anvil tags are present.
		c.Set("id", nbt.String(EntityTypeArmorStand))
		c.Set("UUID", uuidToIntArrayNBT(e.UUID))
		c.Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(e.X), nbt.Double(e.Y), nbt.Double(e.Z)}})
		c.Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{
			nbt.Double(float64(e.VelocityX) / 8000.0),
			nbt.Double(float64(e.VelocityY) / 8000.0),
			nbt.Double(float64(e.VelocityZ) / 8000.0),
		}})
		c.Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(e.Yaw), nbt.Float(e.Pitch)}})
		c.Set("OnGround", worldEntityBoolByte(e.OnGround))
		eqComp := nbt.NewCompound()
		hasEq := false
		for slot := 0; slot < EquipmentSlotCount; slot++ {
			if ic := worldEntityEncodeItemCompound(as.Equipment[slot]); ic != nil {
				if name := equipmentSlotToVanillaName(slot); name != "" {
					eqComp.Set(name, ic)
					hasEq = true
				}
			}
		}
		if hasEq {
			c.Set("equipment", eqComp)
		}
		return c, true
	}

	// Living entities / mobs: skip dead mobs.
	hp := s.MobHealth(e.ID)
	if hp <= 0 {
		return nil, false
	}

	c := nbt.NewCompound().
		Set("id", nbt.String(norm)).
		Set("UUID", uuidToIntArrayNBT(e.UUID)).
		Set("Pos", nbt.List{
			ElemID: nbt.TagDouble,
			Elems:  []nbt.Tag{nbt.Double(e.X), nbt.Double(e.Y), nbt.Double(e.Z)},
		}).
		Set("Motion", nbt.List{
			ElemID: nbt.TagDouble,
			Elems: []nbt.Tag{
				nbt.Double(float64(e.VelocityX) / 8000.0),
				nbt.Double(float64(e.VelocityY) / 8000.0),
				nbt.Double(float64(e.VelocityZ) / 8000.0),
			},
		}).
		Set("Rotation", nbt.List{
			ElemID: nbt.TagFloat,
			Elems:  []nbt.Tag{nbt.Float(e.Yaw), nbt.Float(e.Pitch)},
		}).
		Set("OnGround", worldEntityBoolByte(e.OnGround)).
		Set("Health", nbt.Float(hp))

	// CustomName / CustomNameVisible / PersistenceRequired.
	customName := s.GetMobCustomName2612(e.ID)
	if customName == "" && norm == MobTypeBee {
		customName = s.BeeCustomName(e.ID)
	}
	if customName != "" {
		c.Set("CustomName", nbt.String(customName))
	}
	if s.GetMobCustomNameVisible2612(e.ID) {
		c.Set("CustomNameVisible", nbt.Byte(1))
	}
	if s.IsMobPersistenceRequired2612(e.ID) {
		c.Set("PersistenceRequired", nbt.Byte(1))
	}

	// Baby / Age state.
	if s.IsMobBaby(e.ID) {
		age := s.MobAge(e.ID)
		if age >= 0 {
			age = -24000
		}
		c.Set("Age", nbt.Int(int32(age)))
		if isZombieBabyStyleMob(norm) {
			c.Set("IsBaby", nbt.Byte(1))
		}
	}

	// Tamed / Owner / Sitting / CollarColor (wolf, cat, parrot).
	if tst, ok := s.GetTamedMobState(e.ID); ok {
		if tst.OwnerUUID != ([16]byte{}) {
			c.Set("Owner", uuidToIntArrayNBT(tst.OwnerUUID))
		}
		if tst.Sitting {
			c.Set("Sitting", nbt.Byte(1))
		}
		if tst.Tamed || tst.CollarColor != 0 {
			c.Set("CollarColor", nbt.Byte(int8(tst.CollarColor)))
		}
	}

	// Equipment (MC 26.1.2 `equipment` compound).
	equipComp := nbt.NewCompound()
	hasEquip := false
	for slot := 0; slot < EquipmentSlotCount; slot++ {
		st := s.MobEquipment(e.ID, slot)
		if ic := worldEntityEncodeItemCompound(st); ic != nil {
			if name := equipmentSlotToVanillaName(slot); name != "" {
				equipComp.Set(name, ic)
				hasEquip = true
			}
		}
	}

	// Species-specific Vanilla 26.1.2 tags.
	switch norm {
	case MobTypeVillager:
		if vs, ok := s.VillagerState(e.ID); ok {
			vd := nbt.NewCompound().
				Set("profession", nbt.String(canonicalResourceName(vs.Profession))).
				Set("type", nbt.String(canonicalResourceName(vs.VillagerType))).
				Set("level", nbt.Int(int32(vs.Level)))
			c.Set("VillagerData", vd)
			c.Set("Xp", nbt.Int(vs.XP))
			c.Set("LastRestock", nbt.Long(vs.LastRestockGameTime))
			c.Set("RestocksToday", nbt.Int(int32(vs.RestocksToday)))

			if len(vs.Offers) > 0 {
				recipes := make([]nbt.Tag, 0, len(vs.Offers))
				for _, off := range vs.Offers {
					rc := nbt.NewCompound().
						Set("uses", nbt.Int(off.Uses)).
						Set("maxUses", nbt.Int(off.MaxUses)).
						Set("xp", nbt.Int(off.XP)).
						Set("specialPrice", nbt.Int(off.SpecialPriceDiff)).
						Set("priceMultiplier", nbt.Float(off.PriceMultiplier)).
						Set("demand", nbt.Int(off.Demand))
					if buy := worldEntityEncodeItemCompound(off.BaseCostA); buy != nil {
						rc.Set("buy", buy)
					}
					if buyB := worldEntityEncodeItemCompound(off.CostB); buyB != nil {
						rc.Set("buyB", buyB)
					}
					if sell := worldEntityEncodeItemCompound(off.Result); sell != nil {
						rc.Set("sell", sell)
					}
					recipes = append(recipes, rc)
				}
				c.Set("Offers", nbt.NewCompound().Set("Recipes", nbt.List{
					ElemID: nbt.TagCompound,
					Elems:  recipes,
				}))
			}

			// Include FoodLevel, Inventory, and Gossips from SaveVillagerNBT2612 if available.
			if rawV, vok := s.SaveVillagerNBT2612(e.ID); vok {
				if _, vtag, err := nbt.UnmarshalNamed(rawV); err == nil {
					if vc, ok := vtag.(*nbt.Compound); ok && vc != nil {
						for _, k := range []string{"FoodLevel", "LastGossipDecay", "Gossips", "Inventory", "Brain"} {
							if val, has := vc.Get(k); has {
								c.Set(k, val)
							}
						}
					}
				}
			}
		}

	case MobTypeBee:
		if bst, ok := s.BeeStateFor(e.ID); ok {
			c.Set("HasNectar", worldEntityBoolByte(bst.HasNectar))
			c.Set("HasStung", worldEntityBoolByte(bst.HasStung))
			if bst.HasHivePos {
				c.Set("hive_pos", nbt.IntArray{int32(bst.HiveX), int32(bst.HiveY), int32(bst.HiveZ)})
			}
			if bst.HasFlowerPos {
				c.Set("flower_pos", nbt.IntArray{int32(bst.FlowerX), int32(bst.FlowerY), int32(bst.FlowerZ)})
			}
		}

	case MobTypeWolf:
		if v := s.WolfVariant(e.ID); v != "" {
			c.Set("variant", nbt.String(v))
		}
		if sv := s.WolfSoundVariant(e.ID); sv != "" {
			c.Set("sound_variant", nbt.String(sv))
		}
		if armor := s.WolfArmor(e.ID); !armor.IsEmpty() {
			if ac := worldEntityEncodeItemCompound(armor); ac != nil {
				equipComp.Set("body", ac)
				hasEquip = true
			}
		}

	case MobTypeCat:
		if v := s.CatVariant(e.ID); v != "" {
			c.Set("variant", nbt.String(v))
		}
		if sv := s.CatSoundVariant(e.ID); sv != "" {
			c.Set("sound_variant", nbt.String(sv))
		}

	case MobTypeParrot:
		c.Set("Variant", nbt.Int(s.ParrotVariant(e.ID)))

	case MobTypeFox:
		if fst, ok := s.GetFoxState(e.ID); ok {
			foxType := "red"
			if fst.Variant == FoxVariantSnow {
				foxType = "snow"
			}
			c.Set("Type", nbt.String(foxType))
			if (fst.Flags & FoxFlagSitting) != 0 {
				c.Set("Sitting", nbt.Byte(1))
			}
			if (fst.Flags & FoxFlagSleeping) != 0 {
				c.Set("Sleeping", nbt.Byte(1))
			}
			if (fst.Flags & FoxFlagCrouching) != 0 {
				c.Set("Crouching", nbt.Byte(1))
			}
			if len(fst.TrustedUUIDs) > 0 {
				trustedElems := make([]nbt.Tag, 0, len(fst.TrustedUUIDs))
				for _, u := range fst.TrustedUUIDs {
					if u != ([16]byte{}) {
						trustedElems = append(trustedElems, uuidToIntArrayNBT(u))
					}
				}
				if len(trustedElems) > 0 {
					c.Set("Trusted", nbt.List{
						ElemID: nbt.TagIntArray,
						Elems:  trustedElems,
					})
				}
			}
			if hc := worldEntityEncodeItemCompound(fst.HeldItem); hc != nil {
				equipComp.Set("mainhand", hc)
				hasEquip = true
			}
		}

	case MobTypeAllay:
		if ast, ok := s.GetAllayState(e.ID); ok {
			if ast.HasLikedPlayer && ast.LikedPlayerUUID != ([16]byte{}) {
				memories := nbt.NewCompound().Set(
					"minecraft:liked_player",
					nbt.NewCompound().Set("value", uuidToIntArrayNBT(ast.LikedPlayerUUID)),
				)
				c.Set("Brain", nbt.NewCompound().Set("memories", memories))
			}
			if hc := worldEntityEncodeItemCompound(ast.HeldItem); hc != nil {
				equipComp.Set("mainhand", hc)
				hasEquip = true
			}
			c.Set("CanDuplicate", worldEntityBoolByte(ast.CanDuplicate))
			if ast.DuplicationCooldownTicks > 0 {
				c.Set("DuplicationCooldown", nbt.Long(int64(ast.DuplicationCooldownTicks)))
			}
		}

	case MobTypeOcelot:
		if ost, ok := s.GetOcelotState(e.ID); ok && ost.Trusting {
			c.Set("Trusting", nbt.Byte(1))
			if ost.TrustedUUID != ([16]byte{}) {
				c.Set("Owner", uuidToIntArrayNBT(ost.TrustedUUID))
			}
		}

	case MobTypeSheep:
		c.Set("Color", nbt.Byte(int8(s.SheepColor(e.ID))))
		c.Set("Sheared", worldEntityBoolByte(s.IsSheepSheared(e.ID)))

	case MobTypeSlime, MobTypeMagmaCube:
		if sz := s.SlimeSize(e.ID); sz > 0 {
			// Vanilla Slime/MagmaCube NBT `Size` is 0-based (0=tiny/1, 1=medium/2, 3=large/4).
			c.Set("Size", nbt.Int(int32(sz-1)))
		}

	case MobTypePhantom:
		if pst, ok := s.GetPhantomState(e.ID); ok {
			c.Set("size", nbt.Int(pst.Size))
			c.Set("Size", nbt.Int(pst.Size))
		}

	case MobTypeShulker:
		if sst, ok := s.GetShulkerState(e.ID); ok {
			c.Set("Color", nbt.Byte(int8(sst.Color)))
			c.Set("AttachFace", nbt.Byte(int8(sst.AttachFace)))
			c.Set("Peek", nbt.Byte(int8(sst.Peek)))
		}

	case MobTypeFrog:
		if fst, ok := s.GetFrogState(e.ID); ok {
			c.Set("variant", nbt.String(FrogVariantName(fst.Variant)))
		}

	case MobTypeAxolotl:
		if ast, ok := s.GetAxolotlState(e.ID); ok {
			c.Set("Variant", nbt.Int(ast.Variant))
			if ast.FromBucket {
				c.Set("FromBucket", nbt.Byte(1))
			}
		}

	case MobTypeRabbit:
		if rst, ok := s.GetRabbitState(e.ID); ok {
			c.Set("RabbitType", nbt.Int(rst.Variant))
		}

	case MobTypePanda:
		if pst, ok := s.GetPandaState(e.ID); ok {
			c.Set("MainGene", nbt.String(pst.MainGene.String()))
			c.Set("HiddenGene", nbt.String(pst.HiddenGene.String()))
		}

	case MobTypeMooshroom:
		mType := "red"
		if s.MooshroomVariant(e.ID) == MooshroomVariantBrown {
			mType = "brown"
		}
		c.Set("Type", nbt.String(mType))

	case MobTypeGoat:
		if gst, ok := s.GetGoatState(e.ID); ok {
			c.Set("IsScreamingGoat", worldEntityBoolByte(gst.IsScreaming))
			c.Set("HasLeftHorn", worldEntityBoolByte(gst.HasLeftHorn))
			c.Set("HasRightHorn", worldEntityBoolByte(gst.HasRightHorn))
		}

	case MobTypeCreeper:
		if s.IsCreeperCharged(e.ID) {
			c.Set("powered", nbt.Byte(1))
		}

	case MobTypeIronGolem:
		if s.IsIronGolemPlayerCreated(e.ID) {
			c.Set("PlayerCreated", nbt.Byte(1))
		}

	case MobTypeCopperGolem:
		if cgst, ok := s.GetCopperGolemState(e.ID); ok {
			c.Set("weather_state", nbt.String(cgst.OxidationStage.String()))
			if cgst.Waxed {
				c.Set("waxed", nbt.Byte(1))
			}
			if cgst.Pose != "" {
				c.Set("pose", nbt.String(cgst.Pose))
			}
		}
	}

	if hasEquip {
		c.Set("equipment", equipComp)
	}

	return c, true
}

// SaveWorldEntitiesToAnvil persists all living non-player world entities into
// standard Vanilla MC Java 26.1.2 Anvil `entities/r.<rx>.<rz>.mca` files across
// Overworld (`entities/`), Nether (`DIM-1/entities/`), and End (`DIM1/entities/`),
// grouped by entity chunk `(cx, cz)` while preserving any `falling_block`
// entities saved by Store.SaveChunk.
func (s *Server) SaveWorldEntitiesToAnvil() error {
	if s == nil || s.entities == nil {
		return nil
	}
	rootStore, closeStore, err := s.openAnvilRootStore(true)
	if err != nil || rootStore == nil {
		return err
	}
	defer closeStore()

	all := s.entities.AppendAll(nil)
	sort.Slice(all, func(i, j int) bool {
		di, dj := all[i].EffectiveDimension(), all[j].EffectiveDimension()
		if di != dj {
			return di < dj
		}
		if all[i].TypeName != all[j].TypeName {
			return all[i].TypeName < all[j].TypeName
		}
		if all[i].X != all[j].X {
			return all[i].X < all[j].X
		}
		if all[i].Y != all[j].Y {
			return all[i].Y < all[j].Y
		}
		if all[i].Z != all[j].Z {
			return all[i].Z < all[j].Z
		}
		return all[i].ID < all[j].ID
	})

	byDimChunk := make(map[string]map[[2]int32][]nbt.Compound)
	for i := range all {
		e := &all[i]
		comp, ok := s.encodeVanillaEntityNBT(e)
		if !ok || comp == nil {
			continue
		}
		dim := world.NormalizeDimension(e.EffectiveDimension())
		cx := int32(int64(math.Floor(e.X)) >> 4)
		cz := int32(int64(math.Floor(e.Z)) >> 4)
		if byDimChunk[dim] == nil {
			byDimChunk[dim] = make(map[[2]int32][]nbt.Compound)
		}
		byDimChunk[dim][[2]int32{cx, cz}] = append(byDimChunk[dim][[2]int32{cx, cz}], *comp)
	}

	dimSet := map[string]struct{}{
		world.DimensionOverworld: {},
		world.DimensionNether:    {},
		world.DimensionEnd:       {},
	}
	for dim := range byDimChunk {
		dimSet[dim] = struct{}{}
	}
	dims := make([]string, 0, len(dimSet))
	for dim := range dimSet {
		dims = append(dims, dim)
	}
	sort.Strings(dims)

	var firstErr error
	for _, dim := range dims {
		chunksMap := byDimChunk[dim]
		dimStore, err := rootStore.AnvilDimensionStore(dim, len(chunksMap) > 0)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if dimStore == nil {
			continue
		}

		// Collect all chunks to write: every chunk with current entities plus
		// any previously saved entity chunk (so removed/dead entities clear cleanly).
		chunkKeys := make(map[[2]int32]struct{}, len(chunksMap))
		for k := range chunksMap {
			chunkKeys[k] = struct{}{}
		}
		existingChunks, listErr := dimStore.ListEntityChunks()
		if listErr != nil && firstErr == nil {
			firstErr = listErr
		}
		for _, k := range existingChunks {
			chunkKeys[k] = struct{}{}
		}
		if len(chunkKeys) == 0 {
			continue
		}

		sortedChunks := make([][2]int32, 0, len(chunkKeys))
		for k := range chunkKeys {
			sortedChunks = append(sortedChunks, k)
		}
		sort.Slice(sortedChunks, func(i, j int) bool {
			if sortedChunks[i][0] != sortedChunks[j][0] {
				return sortedChunks[i][0] < sortedChunks[j][0]
			}
			return sortedChunks[i][1] < sortedChunks[j][1]
		})

		for _, ck := range sortedChunks {
			ents := chunksMap[ck]
			// Preserve any minecraft:falling_block entities owned by Store.SaveChunk.
			var preservedFalling []nbt.Compound
			if prev, found, loadErr := dimStore.LoadChunkEntitiesNBT(ck[0], ck[1]); loadErr == nil && found {
				for i := range prev {
					if _, isFB := world.DecodeFallingBlockEntityNBT(&prev[i]); isFB {
						preservedFalling = append(preservedFalling, prev[i])
					}
				}
			}
			combined := make([]nbt.Compound, 0, len(preservedFalling)+len(ents))
			combined = append(combined, preservedFalling...)
			combined = append(combined, ents...)
			if err := dimStore.SaveChunkEntitiesNBT(ck[0], ck[1], combined); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type specializedEntityEntry struct {
	dim      string
	normType string
	x, y, z  float64
	bx, by   int
	bz       int
	hasTile  bool
}

func (s *Server) snapshotExistingEntitiesForDedup() (map[[16]byte]struct{}, []specializedEntityEntry) {
	existingUUIDs := make(map[[16]byte]struct{})
	var specialized []specializedEntityEntry
	for _, existing := range s.entities.AppendAll(nil) {
		if existing.UUID != ([16]byte{}) {
			existingUUIDs[existing.UUID] = struct{}{}
		}
		norm := canonicalResourceName(existing.TypeName)
		if !isPersistableWorldEntityType(norm) && isAnvilPersistableEntityType(norm) {
			entry := specializedEntityEntry{
				dim:      world.NormalizeDimension(existing.EffectiveDimension()),
				normType: norm,
				x:        existing.X,
				y:        existing.Y,
				z:        existing.Z,
			}
			switch norm {
			case EntityTypeItemFrame, EntityTypeGlowItemFrame:
				if st, ok := s.ItemFrameState(existing.ID); ok {
					entry.bx, entry.by, entry.bz = st.BlockX, st.BlockY, st.BlockZ
					entry.hasTile = true
				}
			case EntityTypePainting:
				if pt, ok := s.PaintingState(existing.ID); ok {
					entry.bx, entry.by, entry.bz = pt.BlockX, pt.BlockY, pt.BlockZ
					entry.hasTile = true
				}
			}
			specialized = append(specialized, entry)
		}
	}
	return existingUUIDs, specialized
}

func hasMatchingSpecializedEntity(list []specializedEntityEntry, dim, norm string, x, y, z float64, bx, by, bz int, hasTile bool) bool {
	for _, e := range list {
		if e.dim != dim || e.normType != norm {
			continue
		}
		if hasTile && e.hasTile && e.bx == bx && e.by == by && e.bz == bz {
			return true
		}
		dx := e.x - x
		dy := e.y - y
		dz := e.z - z
		if dx*dx+dy*dy+dz*dz <= 0.25*0.25 {
			return true
		}
	}
	return false
}

// LoadWorldEntitiesFromAnvil restores entities from standard Vanilla 26.1.2
// Anvil `entities/r.<rx>.<rz>.mca` files across Overworld, Nether, and End
// stores, deduplicating against already-loaded entities by UUID (and by
// position/type for specialized loaders that do not persist UUIDs).
// Returns (chunksRead, error).
func (s *Server) LoadWorldEntitiesFromAnvil() (int, error) {
	if s == nil || s.entities == nil {
		return 0, nil
	}
	rootStore, closeStore, err := s.openAnvilRootStore(false)
	if err != nil || rootStore == nil {
		return 0, err
	}
	defer closeStore()

	existingUUIDs, existingSpec := s.snapshotExistingEntitiesForDedup()
	dims := []string{
		world.DimensionOverworld,
		world.DimensionNether,
		world.DimensionEnd,
	}

	var (
		chunksRead int
		firstErr   error
	)
	for _, dim := range dims {
		var stores []*world.Store
		if primary, err := rootStore.AnvilDimensionStore(dim, false); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else if primary != nil {
			stores = append(stores, primary)
		}
		if alt, err := rootStore.AlternateDimensionAnvilStore(dim); err == nil && alt != nil {
			stores = append(stores, alt)
		}

		for _, ds := range stores {
			chunks, listErr := ds.ListEntityChunks()
			if listErr != nil {
				if firstErr == nil {
					firstErr = listErr
				}
				continue
			}
			for _, ck := range chunks {
				ents, found, loadErr := ds.LoadChunkEntitiesNBT(ck[0], ck[1])
				if loadErr != nil {
					if firstErr == nil {
						firstErr = loadErr
					}
					continue
				}
				if !found {
					continue
				}
				chunksRead++
				for i := range ents {
					s.spawnVanillaEntityFromNBT(dim, &ents[i], existingUUIDs, &existingSpec)
				}
			}
		}
	}
	return chunksRead, firstErr
}

func extractVanillaPos(comp *nbt.Compound) (x, y, z float64, ok bool) {
	if pt, has := comp.Get("Pos"); has {
		if pl, isList := pt.(nbt.List); isList && len(pl.Elems) >= 3 {
			x, ok0 := nbtTagFloat64(pl.Elems[0])
			y, ok1 := nbtTagFloat64(pl.Elems[1])
			z, ok2 := nbtTagFloat64(pl.Elems[2])
			if ok0 && ok1 && ok2 {
				return x, y, z, true
			}
		}
	}
	if nbtHasKey(comp, "X") || nbtHasKey(comp, "Y") || nbtHasKey(comp, "Z") {
		return nbtDoubleField(comp, "X"), nbtDoubleField(comp, "Y"), nbtDoubleField(comp, "Z"), true
	}
	return 0, 0, 0, false
}

func extractVanillaMotion(comp *nbt.Compound) (vx, vy, vz int16) {
	if mt, has := comp.Get("Motion"); has {
		if ml, isList := mt.(nbt.List); isList && len(ml.Elems) >= 3 {
			mx, _ := nbtTagFloat64(ml.Elems[0])
			my, _ := nbtTagFloat64(ml.Elems[1])
			mz, _ := nbtTagFloat64(ml.Elems[2])
			return clampVelToInt16(mx), clampVelToInt16(my), clampVelToInt16(mz)
		}
	}
	return 0, 0, 0
}

func extractVanillaRotation(comp *nbt.Compound) (yaw, pitch float32) {
	if rt, has := comp.Get("Rotation"); has {
		if rl, isList := rt.(nbt.List); isList && len(rl.Elems) >= 2 {
			y, _ := nbtTagFloat32(rl.Elems[0])
			p, _ := nbtTagFloat32(rl.Elems[1])
			return y, p
		}
	}
	return nbtFloatField(comp, "Yaw"), nbtFloatField(comp, "Pitch")
}

func extractVanillaBlockPos(comp *nbt.Compound) (bx, by, bz int, ok bool) {
	if bp, has := comp.Get("block_pos"); has {
		if arr, isArr := bp.(nbt.IntArray); isArr && len(arr) >= 3 {
			return int(arr[0]), int(arr[1]), int(arr[2]), true
		}
	}
	if nbtHasKey(comp, "TileX") && nbtHasKey(comp, "TileY") && nbtHasKey(comp, "TileZ") {
		return int(nbtIntField(comp, "TileX")), int(nbtIntField(comp, "TileY")), int(nbtIntField(comp, "TileZ")), true
	}
	return 0, 0, 0, false
}

// applyVanillaEquipmentToMob restores equipment from MC 26.1.2 `equipment`
// compound, classic `HandItems`/`ArmorItems`/`body_armor_item`, or legacy
// `Equipment` list.
func (s *Server) applyVanillaEquipmentToMob(id int32, norm string, comp *nbt.Compound) {
	// 1. Classic ArmorItems [feet, legs, chest, head].
	if ar, ok := nbtListTag(comp, "ArmorItems"); ok {
		slots := [4]int{EquipmentSlotFeet, EquipmentSlotLegs, EquipmentSlotChest, EquipmentSlotHead}
		for i := 0; i < len(ar.Elems) && i < 4; i++ {
			if sc, ok := ar.Elems[i].(*nbt.Compound); ok && sc != nil {
				if st := worldEntityDecodeItemCompound(sc); !st.IsEmpty() {
					s.SetMobEquipment(id, slots[i], st)
				}
			}
		}
	}
	// 2. Classic HandItems [mainhand, offhand].
	if hr, ok := nbtListTag(comp, "HandItems"); ok {
		slots := [2]int{EquipmentSlotMainHand, EquipmentSlotOffHand}
		for i := 0; i < len(hr.Elems) && i < 2; i++ {
			if sc, ok := hr.Elems[i].(*nbt.Compound); ok && sc != nil {
				if st := worldEntityDecodeItemCompound(sc); !st.IsEmpty() {
					s.SetMobEquipment(id, slots[i], st)
					if i == 0 {
						s.applyHeldItemToCompanion(id, norm, st)
					}
				}
			}
		}
	}
	// 3. Legacy body_armor_item / WolfArmor.
	for _, bodyKey := range []string{"body_armor_item", "WolfArmor"} {
		if raw, ok := comp.Get(bodyKey); ok {
			if bc, ok := raw.(*nbt.Compound); ok && bc != nil {
				if st := worldEntityDecodeItemCompound(bc); !st.IsEmpty() && norm == MobTypeWolf {
					s.SetWolfArmor(id, st)
				}
			}
		}
	}
	// 4. MC 26.1.2 `equipment` compound (preferred, overwrites legacy if both present).
	if rawEq, ok := comp.Get("equipment"); ok {
		if eqComp, ok := rawEq.(*nbt.Compound); ok && eqComp != nil {
			slotMap := map[string]int{
				"mainhand": EquipmentSlotMainHand,
				"offhand":  EquipmentSlotOffHand,
				"feet":     EquipmentSlotFeet,
				"legs":     EquipmentSlotLegs,
				"chest":    EquipmentSlotChest,
				"head":     EquipmentSlotHead,
			}
			for name, sIdx := range slotMap {
				if rawSlot, has := eqComp.Get(name); has {
					if sc, ok := rawSlot.(*nbt.Compound); ok && sc != nil {
						if st := worldEntityDecodeItemCompound(sc); !st.IsEmpty() {
							s.SetMobEquipment(id, sIdx, st)
							if name == "mainhand" {
								s.applyHeldItemToCompanion(id, norm, st)
							}
						}
					}
				}
			}
			if rawBody, hasBody := eqComp.Get("body"); hasBody {
				if bc, ok := rawBody.(*nbt.Compound); ok && bc != nil {
					if st := worldEntityDecodeItemCompound(bc); !st.IsEmpty() && norm == MobTypeWolf {
						s.SetWolfArmor(id, st)
					}
				}
			}
		}
	}
	// 5. Legacy RegionIO `Equipment` list.
	if equipList, ok := nbtListTag(comp, "Equipment"); ok {
		for _, ee := range equipList.Elems {
			ec, ok := ee.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			slot := int(nbtByteField(ec, "Slot"))
			if slot < 0 || slot >= EquipmentSlotCount {
				continue
			}
			if st := worldEntityDecodeItemCompound(ec); !st.IsEmpty() {
				s.SetMobEquipment(id, slot, st)
			}
		}
	}
}

func (s *Server) applyHeldItemToCompanion(id int32, norm string, st world.ItemStack) {
	switch norm {
	case MobTypeFox:
		s.SetFoxHeldItem(id, st)
	case MobTypeAllay:
		ast := s.ensureAllayState(id)
		if ast != nil {
			am := s.allayManager()
			am.mu.Lock()
			ast.HeldItem = st
			am.mu.Unlock()
		}
	}
}

func (s *Server) spawnVanillaEntityFromNBT(dim string, comp *nbt.Compound, existingUUIDs map[[16]byte]struct{}, existingSpec *[]specializedEntityEntry) bool {
	if s == nil || s.entities == nil || comp == nil {
		return false
	}
	norm := canonicalResourceName(nbtStringField(comp, "id"))
	if norm == "" {
		norm = canonicalResourceName(nbtStringField(comp, "Type"))
	}
	if !isAnvilPersistableEntityType(norm) {
		return false
	}

	savedUUID, hasUUID := nbtUUIDField(comp, "UUID")
	if hasUUID {
		if _, dup := existingUUIDs[savedUUID]; dup {
			return false
		}
	}

	x, y, z, hasPos := extractVanillaPos(comp)
	bx, by, bz, hasTile := extractVanillaBlockPos(comp)
	if !hasPos && hasTile {
		x, y, z = float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
		hasPos = true
	}
	if !hasTile && hasPos {
		bx, by, bz = int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	}
	if !hasPos {
		return false
	}

	normDim := world.NormalizeDimension(dim)
	if !isPersistableWorldEntityType(norm) {
		if hasMatchingSpecializedEntity(*existingSpec, normDim, norm, x, y, z, bx, by, bz, hasTile) {
			return false
		}
	}

	vx, vy, vz := extractVanillaMotion(comp)
	yaw, pitch := extractVanillaRotation(comp)
	onGround := !nbtHasKey(comp, "OnGround") || nbtByteField(comp, "OnGround") != 0

	// 1. Vehicles (`chest_minecart`, `minecart`, `hopper_minecart`, `*_boat`, etc.).
	if IsVehicleEntity(norm) {
		clone := world.CloneNBTCompound(comp)
		if clone == nil {
			return false
		}
		clone.Set("Dimension", nbt.String(normDim))
		id, ok := s.SpawnVehicleFromNBT(clone)
		if !ok || id <= 0 {
			return false
		}
		s.entities.Update(id, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.OnGround = onGround
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}
		*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		return true
	}

	// 2. Hanging / Decoration entities (`item_frame`, `glow_item_frame`, `painting`, `armor_stand`).
	switch norm {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		glow := norm == EntityTypeGlowItemFrame
		dir := int(nbtByteField(comp, "Facing"))
		if !nbtHasKey(comp, "Facing") && nbtHasKey(comp, "facing") {
			dir = int(nbtByteField(comp, "facing"))
		}
		rot := int(nbtByteField(comp, "ItemRotation"))
		fixed := nbtByteField(comp, "Fixed") != 0
		invisible := nbtByteField(comp, "Invisible") != 0

		entID, err := s.SpawnItemFrame(normDim, bx, by, bz, dir, glow)
		if err != nil || entID <= 0 {
			return false
		}
		var itemStack world.ItemStack
		var mapID int32
		var hasMapID bool
		if itemRaw, hasItem := comp.Get("Item"); hasItem {
			if itemComp, ok := itemRaw.(*nbt.Compound); ok && itemComp != nil {
				itemStack = worldEntityDecodeItemCompound(itemComp)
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
				} else if !itemStack.IsEmpty() && itemStack.ResolvedID() == FilledMapItemID {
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
		s.entities.Update(entID, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.OnGround = onGround
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}
		*existingSpec = append(*existingSpec, specializedEntityEntry{
			dim: normDim, normType: norm, x: x, y: y, z: z, bx: bx, by: by, bz: bz, hasTile: true,
		})
		return true

	case EntityTypePainting:
		dir := int(nbtByteField(comp, "facing"))
		if !nbtHasKey(comp, "facing") && nbtHasKey(comp, "Facing") {
			dir = int(nbtByteField(comp, "Facing"))
		}
		variant := nbtStringField(comp, "variant")
		if variant == "" {
			variant = "minecraft:kebab"
		}
		entID, err := s.SpawnPainting(normDim, bx, by, bz, dir, variant)
		if err != nil || entID <= 0 {
			return false
		}
		s.entities.Update(entID, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.OnGround = onGround
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}
		*existingSpec = append(*existingSpec, specializedEntityEntry{
			dim: normDim, normType: norm, x: x, y: y, z: z, bx: bx, by: by, bz: bz, hasTile: true,
		})
		return true

	case EntityTypeArmorStand:
		entID, err := s.SpawnArmorStand(normDim, x, y, z, yaw)
		if err != nil || entID <= 0 {
			return false
		}
		dt := s.decorationTracker()
		dt.mu.Lock()
		if st := dt.armorStands[entID]; st != nil {
			ReadArmorStandFieldsFromNBT(comp, st)
			if rawEq, hasEq := comp.Get("equipment"); hasEq {
				if eqComp, ok := rawEq.(*nbt.Compound); ok && eqComp != nil {
					slotMap := map[string]int{
						"mainhand": EquipmentSlotMainHand,
						"offhand":  EquipmentSlotOffHand,
						"feet":     EquipmentSlotFeet,
						"legs":     EquipmentSlotLegs,
						"chest":    EquipmentSlotChest,
						"head":     EquipmentSlotHead,
					}
					for name, sIdx := range slotMap {
						if rawSlot, has := eqComp.Get(name); has {
							if sc, ok := rawSlot.(*nbt.Compound); ok && sc != nil {
								if stack := worldEntityDecodeItemCompound(sc); !stack.IsEmpty() {
									st.Equipment[sIdx] = stack
								}
							}
						}
					}
				}
			}
		}
		dt.mu.Unlock()
		s.entities.Update(entID, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.Pitch = pitch
			e.VelocityX, e.VelocityY, e.VelocityZ = vx, vy, vz
			e.OnGround = onGround
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}
		*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		return true
	}

	// 3. Living entities (Villager, Bee, Warden, general mobs, equines).
	health := nbtFloatField(comp, "Health")
	ageTicks := int(nbtIntField(comp, "Age"))
	isBaby := ageTicks < 0 || nbtByteField(comp, "IsBaby") != 0

	var (
		id  int32
		err error
	)
	switch norm {
	case MobTypeVillager:
		vType := VillagerTypePlains
		prof := VillagerProfessionNone
		level := MinVillagerLevel
		if vdTag, ok := comp.Get("VillagerData"); ok {
			if vd, ok := vdTag.(*nbt.Compound); ok && vd != nil {
				if vt := canonicalResourceName(nbtStringField(vd, "type")); vt != "" {
					vType = vt
				}
				if p := canonicalResourceName(nbtStringField(vd, "profession")); p != "" {
					prof = p
				}
				if lv := int(nbtIntField(vd, "level")); lv >= MinVillagerLevel && lv <= MaxVillagerLevel {
					level = lv
				}
			}
		}
		id, err = s.SpawnVillagerInDimension(normDim, x, y, z, vType, prof, level)
		if err == nil && id > 0 {
			_ = s.LoadVillagerNBT2612(id, nbt.MarshalNamed("", comp))
			if offersTag, ok := comp.Get("Offers"); ok {
				if offersComp, ok := offersTag.(*nbt.Compound); ok && offersComp != nil {
					if recList, ok := nbtListTag(offersComp, "Recipes"); ok && len(recList.Elems) > 0 {
						offers := make([]MerchantOffer, 0, len(recList.Elems))
						for _, re := range recList.Elems {
							rc, ok := re.(*nbt.Compound)
							if !ok || rc == nil {
								continue
							}
							var buyA, buyB, sell world.ItemStack
							if bt, has := rc.Get("buy"); has {
								if bc, ok := bt.(*nbt.Compound); ok {
									buyA = worldEntityDecodeItemCompound(bc)
								}
							}
							if bt, has := rc.Get("buyB"); has {
								if bc, ok := bt.(*nbt.Compound); ok {
									buyB = worldEntityDecodeItemCompound(bc)
								}
							}
							if st, has := rc.Get("sell"); has {
								if sc, ok := st.(*nbt.Compound); ok {
									sell = worldEntityDecodeItemCompound(sc)
								}
							}
							if buyA.IsEmpty() || sell.IsEmpty() {
								continue
							}
							maxUses := nbtIntField(rc, "maxUses")
							if maxUses <= 0 {
								maxUses = 12
							}
							offers = append(offers, MerchantOffer{
								BaseCostA:        buyA,
								CostB:            buyB,
								Result:           sell,
								Uses:             nbtIntField(rc, "uses"),
								MaxUses:          maxUses,
								XP:               nbtIntField(rc, "xp"),
								SpecialPriceDiff: nbtIntField(rc, "specialPrice"),
								PriceMultiplier:  nbtFloatField(rc, "priceMultiplier"),
								Demand:           nbtIntField(rc, "demand"),
							})
						}
						if len(offers) > 0 {
							if vs, ok := s.VillagerState(id); ok {
								vs.Offers = offers
								s.SetVillagerState(id, vs)
							}
						}
					}
				}
			}
			*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		}

	case MobTypeBee:
		id, err = s.SpawnBee(normDim, x, y, z, isBaby)
		if err == nil && id > 0 {
			bst := s.ensureBeeState(id)
			if bst != nil {
				bm := s.BeeStates()
				bm.mu.Lock()
				if nbtHasKey(comp, "HasNectar") {
					bst.HasNectar = nbtByteField(comp, "HasNectar") != 0
				}
				if nbtHasKey(comp, "HasStung") {
					bst.HasStung = nbtByteField(comp, "HasStung") != 0
				}
				for _, hk := range []string{"hive_pos", "HivePos"} {
					if ht, has := comp.Get(hk); has {
						if arr, ok := ht.(nbt.IntArray); ok && len(arr) >= 3 {
							bst.HasHivePos = true
							bst.HiveDimension = normDim
							bst.HiveX, bst.HiveY, bst.HiveZ = int(arr[0]), int(arr[1]), int(arr[2])
							break
						}
					}
				}
				for _, fk := range []string{"flower_pos", "FlowerPos"} {
					if ft, has := comp.Get(fk); has {
						if arr, ok := ft.(nbt.IntArray); ok && len(arr) >= 3 {
							bst.HasFlowerPos = true
							bst.FlowerX, bst.FlowerY, bst.FlowerZ = int(arr[0]), int(arr[1]), int(arr[2])
							break
						}
					}
				}
				bm.mu.Unlock()
			}
			if cn := decodeVanillaCustomName(comp); cn != "" {
				s.SetBeeCustomName(id, cn)
			}
			*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		}

	case MobTypeWarden:
		id, err = s.SpawnWarden(normDim, x, y, z, false)
		if err == nil && id > 0 {
			*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		}

	case MobTypeSlime:
		sz := MagmaCubeSizeSmall
		if v, ok := nbtNumberInt32(comp, "Size"); ok {
			sz = int(v) + 1
		}
		if sz <= 0 {
			sz = MagmaCubeSizeSmall
		}
		id, err = s.SpawnSlime(normDim, x, y, z, sz)

	case MobTypeMagmaCube:
		sz := MagmaCubeSizeSmall
		if v, ok := nbtNumberInt32(comp, "Size"); ok {
			sz = int(v) + 1
		}
		if sz <= 0 {
			sz = MagmaCubeSizeSmall
		}
		id, err = s.SpawnMagmaCube(normDim, x, y, z, sz)

	case MobTypeShulker:
		if nbtHasKey(comp, "Color") || nbtHasKey(comp, "AttachFace") {
			face := byte(nbtByteField(comp, "AttachFace"))
			color := byte(nbtByteField(comp, "Color"))
			id, err = s.SpawnShulkerWithFaceAndColor(normDim, x, y, z, face, color)
		} else {
			id, err = s.SpawnShulker(normDim, x, y, z)
		}

	case MobTypeFrog:
		variant := int32(-1)
		if v, ok := parseFrogVariantTag(comp); ok {
			variant = v
		}
		id, err = s.SpawnFrog(normDim, x, y, z, variant)

	case MobTypeAxolotl:
		variant := int32(-1)
		if v, ok := nbtNumberInt32(comp, "Variant"); ok {
			variant = v
		} else if v, ok := nbtNumberInt32(comp, "variant"); ok {
			variant = v
		}
		id, err = s.SpawnAxolotl(normDim, x, y, z, variant, isBaby)

	case MobTypeRabbit:
		variant := int32(-1)
		if v, ok := nbtNumberInt32(comp, "RabbitType"); ok {
			variant = v
		} else if v, ok := nbtNumberInt32(comp, "variant"); ok {
			variant = v
		}
		id, err = s.SpawnRabbit(normDim, x, y, z, isBaby, variant, nil)

	case MobTypePanda:
		mainGene := PandaGeneNormal
		hiddenGene := PandaGeneNormal
		if mg, ok := parsePandaGeneString(nbtStringField(comp, "MainGene")); ok {
			mainGene = mg
		} else if v, ok := nbtNumberInt32(comp, "MainGene"); ok {
			mainGene = PandaGene(byte(v))
		}
		if hg, ok := parsePandaGeneString(nbtStringField(comp, "HiddenGene")); ok {
			hiddenGene = hg
		} else if v, ok := nbtNumberInt32(comp, "HiddenGene"); ok {
			hiddenGene = PandaGene(byte(v))
		}
		id, err = s.SpawnPanda(normDim, x, y, z, isBaby, mainGene, hiddenGene, nil)

	case MobTypeMooshroom:
		variant := MooshroomVariantRed
		if strings.EqualFold(nbtStringField(comp, "Type"), "brown") {
			variant = MooshroomVariantBrown
		} else if v, ok := nbtNumberInt32(comp, "variant"); ok && v == MooshroomVariantBrown {
			variant = MooshroomVariantBrown
		}
		id, err = s.SpawnMooshroom(normDim, x, y, z, variant, isBaby)

	case MobTypeGoat:
		screaming := nbtByteField(comp, "IsScreamingGoat") != 0
		id, err = s.SpawnGoat(normDim, x, y, z, screaming, isBaby)

	case MobTypeIronGolem:
		playerCreated := nbtByteField(comp, "PlayerCreated") != 0
		id, err = s.SpawnIronGolem(normDim, x, y, z, playerCreated)

	default:
		id, err = s.SpawnMobInDimension(normDim, x, y, z, norm)
		if err == nil && id > 0 && !isPersistableWorldEntityType(norm) {
			*existingSpec = append(*existingSpec, specializedEntityEntry{dim: normDim, normType: norm, x: x, y: y, z: z})
		}
	}

	if err != nil || id <= 0 {
		return false
	}

	// Restore exact UUID, coordinates, motion, orientation, and OnGround.
	s.entities.Update(id, func(e *world.Entity) {
		if hasUUID {
			e.UUID = savedUUID
		}
		e.Dimension = normDim
		e.X, e.Y, e.Z = x, y, z
		e.VelocityX, e.VelocityY, e.VelocityZ = vx, vy, vz
		e.Yaw, e.Pitch = yaw, pitch
		e.HeadYaw = yaw
		e.OnGround = onGround
		if health > 0 {
			if health > e.MaxHealth {
				e.MaxHealth = health
			}
			e.Health = health
		}
	})
	if hasUUID {
		existingUUIDs[savedUUID] = struct{}{}
	}

	// Restore baby/age state.
	if isBaby {
		s.SetMobBaby(id, true)
		if ageTicks < 0 {
			s.SetMobAge(id, ageTicks)
		}
	}

	// Restore CustomName, CustomNameVisible, PersistenceRequired.
	if customName := decodeVanillaCustomName(comp); customName != "" {
		s.SetMobCustomName2612(id, customName)
	}
	if nbtByteField(comp, "CustomNameVisible") != 0 {
		s.SetMobCustomNameVisible2612(id, true)
	}
	if nbtByteField(comp, "PersistenceRequired") != 0 {
		s.SetMobPersistenceRequired2612(id, true)
	}

	// Restore Tamed / Owner / Sitting / CollarColor for tameable pets.
	ownerUUID, hasOwner := nbtUUIDField(comp, "Owner", "OwnerUUID")
	sitting := nbtByteField(comp, "Sitting") != 0
	collarVal, hasCollar := nbtNumberInt32(comp, "CollarColor")
	tamed := hasOwner || nbtByteField(comp, "Tamed") != 0
	if IsTameableMob(norm) && (tamed || sitting || hasOwner || hasCollar) {
		mgr := s.tamedManager()
		st := s.ensureTamedMobState(id, norm)
		if st != nil {
			mgr.mu.Lock()
			st.Tamed = tamed
			st.Sitting = sitting
			if hasOwner {
				st.OwnerUUID = ownerUUID
			}
			if hasCollar {
				st.CollarColor = collarVal
			}
			mgr.mu.Unlock()
		}
		if norm == MobTypeWolf && tamed {
			s.entities.Update(id, func(e *world.Entity) {
				if e.MaxHealth < 40.0 {
					e.MaxHealth = 40.0
				}
			})
		}
	}

	// Restore species-specific state.
	switch norm {
	case MobTypeWolf:
		if v := nbtStringField(comp, "variant"); v != "" {
			s.SetWolfVariant(id, canonicalResourceName(v))
		}
		if sv := nbtStringField(comp, "sound_variant"); sv != "" {
			s.SetWolfSoundVariant(id, canonicalResourceName(sv))
		}

	case MobTypeCat:
		if v := nbtStringField(comp, "variant"); v != "" {
			s.SetCatVariant(id, canonicalResourceName(v))
		}
		if sv := nbtStringField(comp, "sound_variant"); sv != "" {
			s.SetCatSoundVariant(id, canonicalResourceName(sv))
		}

	case MobTypeParrot:
		if v, ok := nbtNumberInt32(comp, "Variant"); ok {
			s.SetParrotVariant(id, v)
		} else if v, ok := nbtNumberInt32(comp, "variant"); ok {
			s.SetParrotVariant(id, v)
		}

	case MobTypeFox:
		if strings.EqualFold(nbtStringField(comp, "Type"), "snow") {
			s.SetFoxVariant(id, FoxVariantSnow)
		} else if strings.EqualFold(nbtStringField(comp, "Type"), "red") {
			s.SetFoxVariant(id, FoxVariantRed)
		}
		fst := s.ensureFoxState(id)
		if fst != nil {
			wm := s.wildPetMgr()
			wm.mu.Lock()
			if sitting {
				fst.Flags |= FoxFlagSitting
			}
			if nbtByteField(comp, "Sleeping") != 0 {
				fst.Flags |= FoxFlagSleeping
			}
			if nbtByteField(comp, "Crouching") != 0 {
				fst.Flags |= FoxFlagCrouching
			}
			wm.mu.Unlock()
		}
		if trustedList, ok := nbtListTag(comp, "Trusted"); ok {
			for _, te := range trustedList.Elems {
				switch tv := te.(type) {
				case nbt.IntArray:
					if u, uok := intArrayNBTToUUID(tv); uok && u != ([16]byte{}) {
						s.AddFoxTrustedPlayer(id, u)
					}
				case nbt.ByteArray:
					if len(tv) == 16 {
						var u [16]byte
						copy(u[:], tv)
						if u != ([16]byte{}) {
							s.AddFoxTrustedPlayer(id, u)
						}
					}
				}
			}
		}

	case MobTypeAllay:
		ast := s.ensureAllayState(id)
		if ast != nil {
			am := s.allayManager()
			am.mu.Lock()
			if brainTag, hasBrain := comp.Get("Brain"); hasBrain {
				if brainComp, ok := brainTag.(*nbt.Compound); ok && brainComp != nil {
					if memTag, hasMem := brainComp.Get("memories"); hasMem {
						if memComp, ok := memTag.(*nbt.Compound); ok && memComp != nil {
							if lpTag, hasLP := memComp.Get("minecraft:liked_player"); hasLP {
								if lpComp, ok := lpTag.(*nbt.Compound); ok && lpComp != nil {
									if u, uok := nbtUUIDField(lpComp, "value"); uok {
										ast.HasLikedPlayer = true
										ast.LikedPlayerUUID = u
									}
								}
							}
						}
					}
				}
			}
			if nbtHasKey(comp, "CanDuplicate") {
				ast.CanDuplicate = nbtByteField(comp, "CanDuplicate") != 0
			}
			if cd, ok := nbtNumberInt64(comp, "DuplicationCooldown"); ok && cd > 0 {
				ast.DuplicationCooldownTicks = int(cd)
			}
			am.mu.Unlock()
		}

	case MobTypeOcelot:
		if nbtByteField(comp, "Trusting") != 0 {
			ost := s.ensureOcelotState(id)
			if ost != nil {
				wm := s.wildPetMgr()
				wm.mu.Lock()
				ost.Trusting = true
				if hasOwner {
					ost.TrustedUUID = ownerUUID
				}
				wm.mu.Unlock()
			}
		}

	case MobTypeSheep:
		if v, ok := nbtNumberInt32(comp, "Color"); ok {
			s.SetSheepColor(id, byte(v))
		}
		if nbtByteField(comp, "Sheared") != 0 {
			s.SetSheepSheared(id, true)
		}

	case MobTypePhantom:
		if v, ok := nbtNumberInt32(comp, "size"); ok {
			s.SetPhantomSize(id, v)
		} else if v, ok := nbtNumberInt32(comp, "Size"); ok {
			s.SetPhantomSize(id, v)
		}

	case MobTypeShulker:
		if v, ok := nbtNumberInt32(comp, "Color"); ok {
			s.SetShulkerColor(id, byte(v))
		}
		if v, ok := nbtNumberInt32(comp, "AttachFace"); ok {
			s.SetShulkerAttachFace(id, byte(v))
		}
		if v, ok := nbtNumberInt32(comp, "Peek"); ok {
			s.SetShulkerPeek(id, byte(v))
		}

	case MobTypeAxolotl:
		if nbtHasKey(comp, "FromBucket") {
			fromBucket := nbtByteField(comp, "FromBucket") != 0
			am := s.axolotlManager()
			am.mu.Lock()
			if st := am.axolotls[id]; st != nil {
				st.FromBucket = fromBucket
			}
			am.mu.Unlock()
		}

	case MobTypeGoat:
		if nbtHasKey(comp, "HasLeftHorn") || nbtHasKey(comp, "HasRightHorn") {
			gm := s.goatManager()
			gm.mu.Lock()
			if gst := gm.goats[id]; gst != nil {
				if nbtHasKey(comp, "HasLeftHorn") {
					gst.HasLeftHorn = nbtByteField(comp, "HasLeftHorn") != 0
				}
				if nbtHasKey(comp, "HasRightHorn") {
					gst.HasRightHorn = nbtByteField(comp, "HasRightHorn") != 0
				}
			}
			gm.mu.Unlock()
		}

	case MobTypeCreeper:
		if nbtByteField(comp, "powered") != 0 {
			s.SetCreeperCharged(id, true)
		}

	case MobTypeCopperGolem:
		if ox, hasOx := parseCopperOxidationTag(comp); hasOx || nbtHasKey(comp, "waxed") || nbtHasKey(comp, "pose") {
			waxed := nbtByteField(comp, "waxed") != 0
			pose := nbtStringField(comp, "pose")
			s.SetCopperGolemState(id, ox, waxed, pose)
		}
	}

	// Restore equipment (26.1.2 `equipment`, `HandItems`/`ArmorItems`, `body_armor_item`, `Equipment`).
	s.applyVanillaEquipmentToMob(id, norm, comp)

	// Restore Health LAST so species initialization cannot overwrite damaged/custom HP.
	if health > 0 {
		s.SetMobHealth(id, health)
		s.entities.Update(id, func(e *world.Entity) {
			e.Health = health
			if health > e.MaxHealth {
				e.MaxHealth = health
			}
		})
	}
	return true
}

// SaveWorldEntitiesFile persists all living world entities into standard
// Vanilla MC Java 26.1.2 Anvil `entities/r.<rx>.<rz>.mca` files per dimension.
func (s *Server) SaveWorldEntitiesFile() error {
	return s.SaveWorldEntitiesToAnvil()
}

// LoadWorldEntitiesFile restores world entities from standard Vanilla 26.1.2
// Anvil `entities/r.<rx>.<rz>.mca` files across Overworld, Nether, and End.
// If no Anvil entity chunks exist yet and a legacy `<WorldDir>/world_entities.dat`
// file is present, it seamlessly migrates entities from the legacy file.
func (s *Server) LoadWorldEntitiesFile() error {
	if s == nil || s.entities == nil {
		return nil
	}
	chunksRead, err := s.LoadWorldEntitiesFromAnvil()
	if err != nil {
		return err
	}
	if chunksRead == 0 {
		return s.loadLegacyWorldEntitiesFile()
	}
	return nil
}

// loadLegacyWorldEntitiesFile restores general world mob entities from the
// legacy `<WorldDir>/world_entities.dat` format for seamless migration to
// standard Vanilla Anvil `entities/r.*.mca`.
func (s *Server) loadLegacyWorldEntitiesFile() error {
	if s == nil || s.entities == nil {
		return nil
	}
	path := s.worldEntitiesFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	_, parsedTag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	root, ok := parsedTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	list, ok := nbtListTag(root, "Entities")
	if !ok || len(list.Elems) == 0 {
		return nil
	}

	existingUUIDs := make(map[[16]byte]struct{})
	for _, existing := range s.entities.AppendAll(nil) {
		if existing.UUID != ([16]byte{}) {
			existingUUIDs[existing.UUID] = struct{}{}
		}
	}

	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		norm := canonicalResourceName(nbtStringField(comp, "Type"))
		if !isPersistableWorldEntityType(norm) {
			continue
		}
		savedUUID, hasUUID := nbtByteArray16(comp, "UUID")
		if hasUUID {
			if _, dup := existingUUIDs[savedUUID]; dup {
				continue
			}
		}

		dim := world.NormalizeDimension(nbtStringField(comp, "Dimension"))
		x := nbtDoubleField(comp, "X")
		y := nbtDoubleField(comp, "Y")
		z := nbtDoubleField(comp, "Z")
		yaw := nbtFloatField(comp, "Yaw")
		pitch := nbtFloatField(comp, "Pitch")
		headYaw := nbtFloatField(comp, "HeadYaw")
		if !nbtHasKey(comp, "HeadYaw") {
			headYaw = yaw
		}
		onGround := !nbtHasKey(comp, "OnGround") || nbtByteField(comp, "OnGround") != 0
		health := nbtFloatField(comp, "Health")
		maxHealth := nbtFloatField(comp, "MaxHealth")
		isBaby := nbtByteField(comp, "IsBaby") != 0
		ageTicks := int(nbtIntField(comp, "AgeTicks"))

		var (
			id  int32
			err error
		)
		switch norm {
		case MobTypeSlime:
			sz := int(nbtIntField(comp, "SlimeSize"))
			if sz <= 0 {
				sz = MagmaCubeSizeSmall
			}
			id, err = s.SpawnSlime(dim, x, y, z, sz)
		case MobTypeMagmaCube:
			sz := int(nbtIntField(comp, "SlimeSize"))
			if sz <= 0 {
				sz = MagmaCubeSizeSmall
			}
			id, err = s.SpawnMagmaCube(dim, x, y, z, sz)
		case MobTypeShulker:
			if nbtHasKey(comp, "ShulkerColor") || nbtHasKey(comp, "ShulkerAttachFace") {
				face := byte(nbtByteField(comp, "ShulkerAttachFace"))
				color := byte(nbtByteField(comp, "ShulkerColor"))
				id, err = s.SpawnShulkerWithFaceAndColor(dim, x, y, z, face, color)
			} else {
				id, err = s.SpawnShulker(dim, x, y, z)
			}
		case MobTypeFrog:
			variant := int32(-1)
			if nbtHasKey(comp, "FrogVariant") {
				variant = nbtIntField(comp, "FrogVariant")
			}
			id, err = s.SpawnFrog(dim, x, y, z, variant)
		case MobTypeAxolotl:
			variant := int32(-1)
			if nbtHasKey(comp, "AxolotlVariant") {
				variant = nbtIntField(comp, "AxolotlVariant")
			}
			id, err = s.SpawnAxolotl(dim, x, y, z, variant, isBaby)
		case MobTypeRabbit:
			variant := int32(-1)
			if nbtHasKey(comp, "RabbitVariant") {
				variant = nbtIntField(comp, "RabbitVariant")
			}
			id, err = s.SpawnRabbit(dim, x, y, z, isBaby, variant, nil)
		case MobTypePanda:
			mainGene := PandaGene(byte(nbtByteField(comp, "PandaMainGene")))
			hiddenGene := PandaGene(byte(nbtByteField(comp, "PandaHiddenGene")))
			id, err = s.SpawnPanda(dim, x, y, z, isBaby, mainGene, hiddenGene, nil)
		case MobTypeMooshroom:
			variant := nbtIntField(comp, "MooshroomVariant")
			id, err = s.SpawnMooshroom(dim, x, y, z, variant, isBaby)
		case MobTypeGoat:
			screaming := nbtByteField(comp, "GoatScreaming") != 0
			id, err = s.SpawnGoat(dim, x, y, z, screaming, isBaby)
		case MobTypeIronGolem:
			playerCreated := nbtByteField(comp, "IronGolemPlayerCreated") != 0
			id, err = s.SpawnIronGolem(dim, x, y, z, playerCreated)
		default:
			id, err = s.SpawnMobInDimension(dim, x, y, z, norm)
		}
		if err != nil || id <= 0 {
			continue
		}

		s.entities.Update(id, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.Dimension = dim
			e.X, e.Y, e.Z = x, y, z
			e.Yaw, e.Pitch, e.HeadYaw = yaw, pitch, headYaw
			e.OnGround = onGround
			if maxHealth > 0 {
				e.MaxHealth = maxHealth
			}
			if health > 0 {
				e.Health = health
			}
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}

		if isBaby {
			s.SetMobBaby(id, true)
			if ageTicks < 0 {
				s.SetMobAge(id, ageTicks)
			}
		}
		if customName := nbtStringField(comp, "CustomName"); customName != "" {
			s.SetMobCustomName2612(id, customName)
		}
		if nbtByteField(comp, "CustomNameVisible") != 0 {
			s.SetMobCustomNameVisible2612(id, true)
		}
		if nbtByteField(comp, "Persistent") != 0 {
			s.SetMobPersistenceRequired2612(id, true)
		}

		tamed := nbtByteField(comp, "Tamed") != 0
		sitting := nbtByteField(comp, "Sitting") != 0
		ownerUUID, hasOwner := nbtByteArray16(comp, "OwnerUUID")
		if IsTameableMob(norm) && (tamed || sitting || hasOwner || nbtHasKey(comp, "CollarColor")) {
			mgr := s.tamedManager()
			st := s.ensureTamedMobState(id, norm)
			if st != nil {
				mgr.mu.Lock()
				st.Tamed = tamed
				st.Sitting = sitting
				if hasOwner {
					st.OwnerUUID = ownerUUID
				}
				if nbtHasKey(comp, "CollarColor") {
					st.CollarColor = nbtIntField(comp, "CollarColor")
				}
				mgr.mu.Unlock()
			}
		}

		switch norm {
		case MobTypeWolf:
			if v := nbtStringField(comp, "WolfVariant"); v != "" {
				s.SetWolfVariant(id, v)
			}
			if sv := nbtStringField(comp, "WolfSoundVariant"); sv != "" {
				s.SetWolfSoundVariant(id, sv)
			}
			if acTag, ok := comp.Get("WolfArmor"); ok {
				if ac, ok := acTag.(*nbt.Compound); ok {
					if stack := worldEntityDecodeItemCompound(ac); !stack.IsEmpty() {
						s.SetWolfArmor(id, stack)
					}
				}
			}
		case MobTypeCat:
			if v := nbtStringField(comp, "CatVariant"); v != "" {
				s.SetCatVariant(id, v)
			}
			if sv := nbtStringField(comp, "CatSoundVariant"); sv != "" {
				s.SetCatSoundVariant(id, sv)
			}
		case MobTypeParrot:
			if nbtHasKey(comp, "ParrotVariant") {
				s.SetParrotVariant(id, nbtIntField(comp, "ParrotVariant"))
			}
		case MobTypeFox:
			if nbtHasKey(comp, "FoxVariant") {
				s.SetFoxVariant(id, nbtIntField(comp, "FoxVariant"))
			}
			fst := s.ensureFoxState(id)
			if fst != nil {
				wm := s.wildPetMgr()
				wm.mu.Lock()
				if nbtHasKey(comp, "FoxFlags") {
					fst.Flags = byte(nbtByteField(comp, "FoxFlags"))
				}
				if sitting {
					fst.Flags |= FoxFlagSitting
				}
				wm.mu.Unlock()
			}
			if trustedList, ok := nbtListTag(comp, "FoxTrustedUUIDs"); ok {
				for _, te := range trustedList.Elems {
					if ba, ok := te.(nbt.ByteArray); ok && len(ba) == 16 {
						var u [16]byte
						copy(u[:], ba)
						if u != ([16]byte{}) {
							s.AddFoxTrustedPlayer(id, u)
						}
					}
				}
			}
			if hcTag, ok := comp.Get("FoxHeldItem"); ok {
				if hc, ok := hcTag.(*nbt.Compound); ok {
					if stack := worldEntityDecodeItemCompound(hc); !stack.IsEmpty() {
						s.SetFoxHeldItem(id, stack)
					}
				}
			}
		case MobTypeAllay:
			ast := s.ensureAllayState(id)
			if ast != nil {
				am := s.allayManager()
				am.mu.Lock()
				if nbtByteField(comp, "AllayHasLikedPlayer") != 0 && hasOwner {
					ast.HasLikedPlayer = true
					ast.LikedPlayerUUID = ownerUUID
				}
				if hcTag, ok := comp.Get("AllayHeldItem"); ok {
					if hc, ok := hcTag.(*nbt.Compound); ok {
						if stack := worldEntityDecodeItemCompound(hc); !stack.IsEmpty() {
							ast.HeldItem = stack
						}
					}
				}
				if nbtHasKey(comp, "AllayCanDuplicate") {
					ast.CanDuplicate = nbtByteField(comp, "AllayCanDuplicate") != 0
				}
				if cd := int(nbtIntField(comp, "AllayDuplicationCooldown")); cd > 0 {
					ast.DuplicationCooldownTicks = cd
				}
				am.mu.Unlock()
			}
		case MobTypeOcelot:
			if nbtByteField(comp, "OcelotTrusting") != 0 {
				ost := s.ensureOcelotState(id)
				if ost != nil {
					wm := s.wildPetMgr()
					wm.mu.Lock()
					ost.Trusting = true
					if hasOwner {
						ost.TrustedUUID = ownerUUID
					}
					wm.mu.Unlock()
				}
			}
		case MobTypeSheep:
			if nbtHasKey(comp, "SheepColor") {
				s.SetSheepColor(id, byte(nbtByteField(comp, "SheepColor")))
			}
			if nbtByteField(comp, "SheepSheared") != 0 {
				s.SetSheepSheared(id, true)
			}
		case MobTypeSlime, MobTypeMagmaCube:
			if sz := int(nbtIntField(comp, "SlimeSize")); sz > 0 {
				s.SetSlimeSize(id, sz)
			}
		case MobTypePhantom:
			if nbtHasKey(comp, "PhantomSize") {
				s.SetPhantomSize(id, nbtIntField(comp, "PhantomSize"))
			}
		case MobTypeShulker:
			if nbtHasKey(comp, "ShulkerColor") {
				s.SetShulkerColor(id, byte(nbtByteField(comp, "ShulkerColor")))
			}
			if nbtHasKey(comp, "ShulkerAttachFace") {
				s.SetShulkerAttachFace(id, byte(nbtByteField(comp, "ShulkerAttachFace")))
			}
			if nbtHasKey(comp, "ShulkerPeek") {
				s.SetShulkerPeek(id, byte(nbtByteField(comp, "ShulkerPeek")))
			}
		case MobTypeFrog:
			if nbtHasKey(comp, "FrogVariant") {
				s.SetFrogVariant(id, nbtIntField(comp, "FrogVariant"))
			}
		case MobTypeAxolotl:
			if nbtHasKey(comp, "AxolotlFromBucket") {
				fromBucket := nbtByteField(comp, "AxolotlFromBucket") != 0
				am := s.axolotlManager()
				am.mu.Lock()
				if st := am.axolotls[id]; st != nil {
					st.FromBucket = fromBucket
				}
				am.mu.Unlock()
			}
		case MobTypeRabbit:
			if nbtHasKey(comp, "RabbitVariant") {
				s.SetRabbitVariant(id, nbtIntField(comp, "RabbitVariant"))
			}
		case MobTypePanda:
			if nbtHasKey(comp, "PandaMainGene") || nbtHasKey(comp, "PandaHiddenGene") {
				s.SetPandaGenes(id, PandaGene(byte(nbtByteField(comp, "PandaMainGene"))), PandaGene(byte(nbtByteField(comp, "PandaHiddenGene"))))
			}
		case MobTypeMooshroom:
			if nbtHasKey(comp, "MooshroomVariant") {
				s.SetMooshroomVariant(id, nbtIntField(comp, "MooshroomVariant"))
			}
		case MobTypeGoat:
			if nbtHasKey(comp, "GoatLeftHorn") || nbtHasKey(comp, "GoatRightHorn") {
				gm := s.goatManager()
				gm.mu.Lock()
				if gst := gm.goats[id]; gst != nil {
					if nbtHasKey(comp, "GoatLeftHorn") {
						gst.HasLeftHorn = nbtByteField(comp, "GoatLeftHorn") != 0
					}
					if nbtHasKey(comp, "GoatRightHorn") {
						gst.HasRightHorn = nbtByteField(comp, "GoatRightHorn") != 0
					}
				}
				gm.mu.Unlock()
			}
		case MobTypeCreeper:
			if nbtByteField(comp, "CreeperCharged") != 0 {
				s.SetCreeperCharged(id, true)
			}
		case MobTypeCopperGolem:
			if nbtHasKey(comp, "CopperGolemOxidation") || nbtHasKey(comp, "CopperGolemWaxed") || nbtHasKey(comp, "CopperGolemPose") {
				ox := world.CopperOxidationStage(byte(nbtByteField(comp, "CopperGolemOxidation")))
				waxed := nbtByteField(comp, "CopperGolemWaxed") != 0
				pose := nbtStringField(comp, "CopperGolemPose")
				s.SetCopperGolemState(id, ox, waxed, pose)
			}
		}

		if equipList, ok := nbtListTag(comp, "Equipment"); ok {
			for _, ee := range equipList.Elems {
				ec, ok := ee.(*nbt.Compound)
				if !ok || ec == nil {
					continue
				}
				slot := int(nbtByteField(ec, "Slot"))
				if slot < 0 || slot >= EquipmentSlotCount {
					continue
				}
				if stack := worldEntityDecodeItemCompound(ec); !stack.IsEmpty() {
					s.SetMobEquipment(id, slot, stack)
				}
			}
		}

		if health > 0 {
			s.SetMobHealth(id, health)
			s.entities.Update(id, func(e *world.Entity) {
				e.Health = health
				if maxHealth > 0 {
					e.MaxHealth = maxHealth
				}
			})
		}
	}
	return nil
}
