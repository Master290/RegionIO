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

	// ErrQuotaExceeded is returned when decoding would exceed the byte budget
	// configured via UnmarshalWithQuota or UnmarshalPrefixWithQuota.
	ErrQuotaExceeded = errors.New("nbt: decoded size exceeds quota")
)

const (
	// NetworkMaxBytes is the vanilla 2 MiB NBT allocation budget enforced on
	// untrusted network payloads (equivalent to Minecraft's NbtAccounter).
	NetworkMaxBytes int64 = 2 * 1024 * 1024

	maxDecodeDepth = 512

	// Slab sizes used during Unmarshal of non-trivial inputs to amortize
	// Compound, key-slice, and Tag-slice allocations across a decoded tree.
	// Every handed-out slice is 3-index capped ([:n:n]) so later mutations on
	// any Compound or List cannot alias neighboring entries.
	decoderSlabMinInput = 256
	compSlabSize        = 32
	keySlabSize         = 64
	tagSlabSize         = 64

	cachedIntMin   = -64
	cachedIntMax   = 255
	cachedShortMin = -16
	cachedShortMax = 255
	cachedLongMax  = 255
)

// Pre-boxed constant Tag values eliminate heap interface-boxing allocations
// for common primitives and empty containers. Empty slices have cap == 0 so
// any caller append allocates a fresh backing array.
var (
	byteTags          [256]Tag
	shortTags         [cachedShortMax - cachedShortMin + 1]Tag
	intTags           [cachedIntMax - cachedIntMin + 1]Tag
	longTags          [cachedLongMax + 1]Tag
	floatZeroTag      Tag = Float(0)
	floatOneTag       Tag = Float(1)
	floatFiveTag      Tag = Float(5)
	floatTwentyTag    Tag = Float(20)
	floatFlySpeedTag  Tag = Float(0.05)
	floatWalkSpeedTag Tag = Float(0.1)
	doubleZeroTag     Tag = Double(0)
	emptyStringTag    Tag = String("")
	emptyTagSlice         = make([]Tag, 0)
	emptyListTags     [TagLongArray + 1]Tag
	emptyByteArrayTag Tag = make(ByteArray, 0)
	emptyIntArrayTag  Tag = make(IntArray, 0)
	emptyLongArrayTag Tag = make(LongArray, 0)
)

const (
	floatBitsZero      uint32 = 0x00000000
	floatBitsOne       uint32 = 0x3f800000
	floatBitsFive      uint32 = 0x40a00000
	floatBitsTwenty    uint32 = 0x41a00000
	floatBitsFlySpeed  uint32 = 0x3d4ccccd // float32(0.05)
	floatBitsWalkSpeed uint32 = 0x3dcccccd // float32(0.1)
)

// internedKeys maps hot ASCII NBT compound keys to compile-time constant
// strings. Go's compiler optimizes m[string(byteSlice)] to perform the lookup
// without allocating a string copy, and the returned constant is completely
// independent of the input byte slice.
var internedKeys map[string]string

// internedStringTags maps hot ASCII NBT string values to pre-boxed Tag(String)
// values, avoiding both the string copy and interface boxing allocation.
var internedStringTags map[string]Tag

func init() {
	for i := 0; i < 256; i++ {
		byteTags[i] = Byte(int8(i))
	}
	for i := cachedShortMin; i <= cachedShortMax; i++ {
		shortTags[i-cachedShortMin] = Short(int16(i))
	}
	for i := cachedIntMin; i <= cachedIntMax; i++ {
		intTags[i-cachedIntMin] = Int(int32(i))
	}
	for i := 0; i <= cachedLongMax; i++ {
		longTags[i] = Long(int64(i))
	}
	for id := 0; id <= TagLongArray; id++ {
		emptyListTags[id] = List{ElemID: byte(id), Elems: emptyTagSlice}
	}

	keys := []string{
		// Anvil chunk root & sections
		"DataVersion", "RegionIOGeneratorVersion", "Level",
		"xPos", "yPos", "zPos", "Status", "LastUpdate", "InhabitedTime", "isLightOn",
		"sections", "Heightmaps", "block_entities", "entities", "Entities", "Position",
		"structures", "starts", "References", "block_ticks", "fluid_ticks",
		"CarvingMasks", "AIR", "LIQUID", "PostProcessing", "blending_data", "below_zero_retrogen",
		// Heightmaps
		"MOTION_BLOCKING", "MOTION_BLOCKING_NO_LEAVES",
		"OCEAN_FLOOR", "OCEAN_FLOOR_WG",
		"WORLD_SURFACE", "WORLD_SURFACE_WG",
		// Sections & palettes
		"Y", "block_states", "biomes", "palette", "data", "BlockLight", "SkyLight",
		"Name", "Properties",
		// Block-state properties
		"facing", "waterlogged", "half", "type", "axis", "lit", "powered", "open",
		"distance", "persistent", "snowy", "level", "age", "stage", "shape", "hinge",
		"part", "occupied", "east", "west", "north", "south", "up", "down",
		"in_wall", "attached", "disarmed", "triggered", "conditional", "extended",
		"short", "enabled", "locked", "delay", "mode", "inverted", "power", "moisture",
		"layers", "bites", "eggs", "hatch", "pickles", "honey_level", "charges",
		"candles", "berries", "tilt", "thickness", "vertical_direction",
		"sculk_sensor_phase", "can_summon", "shrieking", "signal_fire", "hanging",
		"leaves", "drag", "unstable", "bottom", "eye", "has_book", "has_record",
		"has_bottle_0", "has_bottle_1", "has_bottle_2",
		"slot_0_occupied", "slot_1_occupied", "slot_2_occupied",
		"slot_3_occupied", "slot_4_occupied", "slot_5_occupied",
		"cracked", "crafting", "ominous", "trial_spawner_state", "vault_state",
		"bloom", "natural", "segment_amount", "flower_amount", "rotation",
		"instrument", "note", "face", "attachment",
		// Entities, block entities, scheduled ticks, items, playerdata
		"id", "x", "y", "z", "i", "p", "t", "keepPacked",
		"count", "Count", "Slot", "item_id", "components", "tag", "Items",
		"Pos", "Motion", "Rotation", "FallDistance", "Fire", "Air", "OnGround",
		"UUID", "CustomName", "Tags", "Dimension", "Health", "AbsorptionAmount",
		"DeathTime", "HurtTime", "PortalCooldown",
		"Inventory", "EnderItems", "SelectedItemSlot",
		"playerGameType", "previousPlayerGameType",
		"foodLevel", "foodSaturationLevel", "foodExhaustionLevel", "foodTickTimer",
		"XpLevel", "XpTotal", "XpP", "XpSeed",
		"SpawnX", "SpawnY", "SpawnZ", "SpawnAngle", "SpawnForced", "SpawnDimension",
		"respawn", "pos", "dimension", "yaw", "pitch", "forced",
		"abilities", "invulnerable", "flying", "mayfly", "instabuild", "mayBuild",
		"flySpeed", "walkSpeed", "seenCredits", "LastDeathLocation",
		"Advancements", "recipeBook", "active_effects", "entered_nether_pos",
		"warden_spawn_tracker",
		"SlotPotions", "SlotMaps", "SlotArmorTrims", "SlotFireworks",
		"SlotFireworkStars", "SlotLodestoneTrackers", "SlotItemMetas",
		"minecraft:damage", "minecraft:repair_cost", "minecraft:custom_name",
		"minecraft:enchantments", "minecraft:stored_enchantments",
		"minecraft:trim", "minecraft:fireworks", "minecraft:firework_explosion",
		"minecraft:lodestone_tracker",
		"children", "Children", "references", "BB", "ChunkX", "ChunkZ", "GD", "O", "Valid",
		"LootTable", "LootTableSeed", "SpawnData", "entity",
	}
	internedKeys = make(map[string]string, len(keys))
	for _, k := range keys {
		internedKeys[k] = k
	}

	vals := []string{
		// Property values & numbers
		"true", "false",
		"north", "south", "east", "west", "up", "down",
		"x", "y", "z",
		"top", "bottom", "upper", "lower", "single", "left", "right", "double",
		"straight", "inner_left", "inner_right", "outer_left", "outer_right",
		"none", "side", "low", "tall", "normal", "sticky",
		"floor", "wall", "ceiling", "head", "foot",
		"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15",
		"tip", "tip_merge", "frustum", "middle", "base",
		"inactive", "active", "cooldown",
		// Chunk status & dimensions
		"minecraft:full", "minecraft:empty",
		"minecraft:overworld", "minecraft:the_nether", "minecraft:the_end",
		// Common Overworld / Nether / End blocks
		"minecraft:air", "minecraft:cave_air", "minecraft:void_air",
		"minecraft:stone", "minecraft:deepslate", "minecraft:bedrock",
		"minecraft:dirt", "minecraft:coarse_dirt", "minecraft:rooted_dirt",
		"minecraft:grass_block", "minecraft:podzol", "minecraft:mycelium",
		"minecraft:sand", "minecraft:red_sand", "minecraft:sandstone",
		"minecraft:gravel", "minecraft:clay", "minecraft:mud",
		"minecraft:water", "minecraft:lava",
		"minecraft:ice", "minecraft:packed_ice", "minecraft:blue_ice",
		"minecraft:snow", "minecraft:snow_block", "minecraft:powder_snow",
		"minecraft:granite", "minecraft:diorite", "minecraft:andesite",
		"minecraft:tuff", "minecraft:calcite", "minecraft:dripstone_block", "minecraft:pointed_dripstone",
		"minecraft:obsidian", "minecraft:cobblestone", "minecraft:mossy_cobblestone", "minecraft:cobbled_deepslate",
		"minecraft:coal_ore", "minecraft:deepslate_coal_ore",
		"minecraft:iron_ore", "minecraft:deepslate_iron_ore",
		"minecraft:copper_ore", "minecraft:deepslate_copper_ore",
		"minecraft:gold_ore", "minecraft:deepslate_gold_ore",
		"minecraft:redstone_ore", "minecraft:deepslate_redstone_ore",
		"minecraft:lapis_ore", "minecraft:deepslate_lapis_ore",
		"minecraft:diamond_ore", "minecraft:deepslate_diamond_ore",
		"minecraft:emerald_ore", "minecraft:deepslate_emerald_ore",
		"minecraft:raw_iron_block", "minecraft:raw_copper_block",
		"minecraft:oak_log", "minecraft:spruce_log", "minecraft:birch_log",
		"minecraft:jungle_log", "minecraft:acacia_log", "minecraft:dark_oak_log",
		"minecraft:mangrove_log", "minecraft:cherry_log", "minecraft:pale_oak_log",
		"minecraft:oak_leaves", "minecraft:spruce_leaves", "minecraft:birch_leaves",
		"minecraft:jungle_leaves", "minecraft:acacia_leaves", "minecraft:dark_oak_leaves",
		"minecraft:mangrove_leaves", "minecraft:cherry_leaves",
		"minecraft:azalea_leaves", "minecraft:flowering_azalea_leaves",
		"minecraft:oak_planks", "minecraft:spruce_planks",
		"minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern", "minecraft:large_fern",
		"minecraft:seagrass", "minecraft:tall_seagrass", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:vine", "minecraft:glow_lichen", "minecraft:moss_block", "minecraft:moss_carpet",
		"minecraft:sugar_cane", "minecraft:dandelion", "minecraft:poppy",
		"minecraft:brown_mushroom", "minecraft:red_mushroom", "minecraft:magma_block",
		"minecraft:netherrack", "minecraft:soul_sand", "minecraft:soul_soil",
		"minecraft:basalt", "minecraft:blackstone", "minecraft:glowstone",
		"minecraft:nether_quartz_ore", "minecraft:nether_gold_ore",
		"minecraft:crimson_nylium", "minecraft:warped_nylium", "minecraft:end_stone",
		"minecraft:terracotta", "minecraft:orange_terracotta", "minecraft:yellow_terracotta",
		"minecraft:white_terracotta", "minecraft:red_terracotta", "minecraft:brown_terracotta",
		"minecraft:light_gray_terracotta",
		"minecraft:sculk", "minecraft:sculk_vein",
		"minecraft:amethyst_block", "minecraft:budding_amethyst", "minecraft:smooth_basalt",
		"minecraft:torch", "minecraft:chest", "minecraft:rail", "minecraft:cobweb", "minecraft:oak_fence",
		// Common biomes
		"minecraft:plains", "minecraft:sunflower_plains",
		"minecraft:forest", "minecraft:flower_forest", "minecraft:birch_forest",
		"minecraft:old_growth_birch_forest", "minecraft:dark_forest",
		"minecraft:taiga", "minecraft:snowy_taiga",
		"minecraft:old_growth_pine_taiga", "minecraft:old_growth_spruce_taiga",
		"minecraft:swamp", "minecraft:mangrove_swamp",
		"minecraft:jungle", "minecraft:sparse_jungle", "minecraft:bamboo_jungle",
		"minecraft:desert", "minecraft:savanna", "minecraft:savanna_plateau", "minecraft:windswept_savanna",
		"minecraft:badlands", "minecraft:eroded_badlands", "minecraft:wooded_badlands",
		"minecraft:ocean", "minecraft:deep_ocean",
		"minecraft:cold_ocean", "minecraft:deep_cold_ocean",
		"minecraft:lukewarm_ocean", "minecraft:deep_lukewarm_ocean",
		"minecraft:warm_ocean", "minecraft:frozen_ocean", "minecraft:deep_frozen_ocean",
		"minecraft:river", "minecraft:frozen_river",
		"minecraft:beach", "minecraft:snowy_beach", "minecraft:stony_shore",
		"minecraft:meadow", "minecraft:cherry_grove", "minecraft:grove",
		"minecraft:snowy_slopes", "minecraft:frozen_peaks", "minecraft:jagged_peaks", "minecraft:stony_peaks",
		"minecraft:windswept_hills", "minecraft:windswept_gravelly_hills", "minecraft:windswept_forest",
		"minecraft:snowy_plains", "minecraft:ice_spikes",
		"minecraft:dripstone_caves", "minecraft:lush_caves", "minecraft:deep_dark",
		"minecraft:nether_wastes", "minecraft:soul_sand_valley",
		"minecraft:crimson_forest", "minecraft:warped_forest", "minecraft:basalt_deltas",
		"minecraft:the_end", "minecraft:end_highlands", "minecraft:end_midlands",
		"minecraft:small_end_islands", "minecraft:end_barrens",
		"minecraft:pale_garden", "minecraft:mushroom_fields",
		// Common items
		"minecraft:iron_ingot", "minecraft:gold_ingot", "minecraft:diamond", "minecraft:emerald",
		"minecraft:coal", "minecraft:stick", "minecraft:bread", "minecraft:cooked_beef",
		"minecraft:arrow", "minecraft:bone", "minecraft:rotten_flesh", "minecraft:string",
		"minecraft:gunpowder", "minecraft:ender_pearl",
		"minecraft:bucket", "minecraft:water_bucket", "minecraft:lava_bucket",
		"minecraft:iron_pickaxe", "minecraft:diamond_pickaxe",
		"minecraft:iron_sword", "minecraft:diamond_sword", "minecraft:bow", "minecraft:shield",
	}
	internedStringTags = make(map[string]Tag, len(vals))
	for _, v := range vals {
		internedStringTags[v] = String(v)
	}
}

// decoder walks a byte slice, tracking a cursor and optional small slab pools
// scoped to a single Unmarshal call.
type decoder struct {
	b        []byte
	pos      int
	depth    int
	quota    int64 // >0 enables per-tag memory accounting (NbtAccounter)
	used     int64
	useSlabs bool
	compSlab []Compound
	keySlab  []string
	tagSlab  []Tag
}

func (d *decoder) account(n int64) error {
	if d.quota <= 0 {
		return nil
	}
	if n < 0 || n > d.quota-d.used {
		return ErrQuotaExceeded
	}
	d.used += n
	return nil
}

// Unmarshal decodes a network-format payload (unnamed root) into a Tag.
func Unmarshal(b []byte) (Tag, error) {
	t, _, err := UnmarshalPrefix(b)
	return t, err
}

// UnmarshalWithQuota decodes a network-format payload (unnamed root) into a Tag
// while enforcing a maximum decoded byte quota (e.g. NetworkMaxBytes for
// untrusted network packets).
func UnmarshalWithQuota(b []byte, maxBytes int64) (Tag, error) {
	t, _, err := UnmarshalPrefixWithQuota(b, maxBytes)
	return t, err
}

// UnmarshalPrefix decodes a single network-format payload (unnamed root) from
// the start of b, returning the decoded Tag and the number of bytes consumed.
func UnmarshalPrefix(b []byte) (Tag, int, error) {
	return unmarshalPrefix(b, 0)
}

// UnmarshalPrefixWithQuota decodes a single network-format payload (unnamed
// root) from the start of b while bounding decoded memory allocation to
// maxBytes (such as NetworkMaxBytes = 2 MiB). It returns ErrQuotaExceeded if
// the decoded structure would exceed the budget.
func UnmarshalPrefixWithQuota(b []byte, maxBytes int64) (Tag, int, error) {
	if maxBytes <= 0 {
		return nil, 0, ErrQuotaExceeded
	}
	return unmarshalPrefix(b, maxBytes)
}

func unmarshalPrefix(b []byte, quota int64) (Tag, int, error) {
	d := decoder{b: b, quota: quota, useSlabs: len(b) >= decoderSlabMinInput}
	id, err := d.u8()
	if err != nil {
		return nil, 0, err
	}
	if id == TagEnd {
		if err := d.account(8); err != nil {
			return nil, d.pos, err
		}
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
	d := decoder{b: b, useSlabs: len(b) >= decoderSlabMinInput}
	id, err := d.u8()
	if err != nil {
		return "", nil, err
	}
	if id == TagEnd {
		return "", nil, nil
	}
	name, err := d.keyStr()
	if err != nil {
		return "", nil, err
	}
	t, err := d.payload(id)
	return name, t, err
}

func (d *decoder) allocCompound() *Compound {
	if !d.useSlabs {
		return &Compound{}
	}
	if len(d.compSlab) == 0 {
		d.compSlab = make([]Compound, compSlabSize)
	}
	c := &d.compSlab[0]
	d.compSlab = d.compSlab[1:]
	return c
}

func (d *decoder) allocEntries(n int) ([]string, []Tag) {
	if !d.useSlabs || n > keySlabSize || n > tagSlabSize {
		return make([]string, n), make([]Tag, n)
	}
	if len(d.keySlab) < n {
		d.keySlab = make([]string, keySlabSize)
	}
	if len(d.tagSlab) < n {
		d.tagSlab = make([]Tag, tagSlabSize)
	}
	ks := d.keySlab[:n:n]
	vs := d.tagSlab[:n:n]
	d.keySlab = d.keySlab[n:]
	d.tagSlab = d.tagSlab[n:]
	return ks, vs
}

func (d *decoder) allocTags(n int) []Tag {
	if !d.useSlabs || n > tagSlabSize {
		return make([]Tag, n)
	}
	if len(d.tagSlab) < n {
		d.tagSlab = make([]Tag, tagSlabSize)
	}
	ts := d.tagSlab[:n:n]
	d.tagSlab = d.tagSlab[n:]
	return ts
}

func (d *decoder) u8() (byte, error) {
	if d.pos >= len(d.b) {
		return 0, errTruncated
	}
	v := d.b[d.pos]
	d.pos++
	return v, nil
}

func (d *decoder) u16() (uint16, error) {
	if len(d.b)-d.pos < 2 {
		return 0, errTruncated
	}
	v := binary.BigEndian.Uint16(d.b[d.pos:])
	d.pos += 2
	return v, nil
}

func (d *decoder) u32() (uint32, error) {
	if len(d.b)-d.pos < 4 {
		return 0, errTruncated
	}
	v := binary.BigEndian.Uint32(d.b[d.pos:])
	d.pos += 4
	return v, nil
}

func (d *decoder) u64() (uint64, error) {
	if len(d.b)-d.pos < 8 {
		return 0, errTruncated
	}
	v := binary.BigEndian.Uint64(d.b[d.pos:])
	d.pos += 8
	return v, nil
}

func (d *decoder) keyStr() (string, error) {
	if len(d.b)-d.pos < 2 {
		return "", errTruncated
	}
	ln := int(binary.BigEndian.Uint16(d.b[d.pos:]))
	d.pos += 2
	if ln > len(d.b)-d.pos {
		return "", errTruncated
	}
	if err := d.account(28 + int64(ln)*2); err != nil {
		return "", err
	}
	if ln == 0 {
		return "", nil
	}
	raw := d.b[d.pos : d.pos+ln]
	d.pos += ln
	i := asciiPrefixLen(raw)
	if i == ln {
		if s, ok := internedKeys[string(raw)]; ok {
			return s, nil
		}
		return string(raw), nil
	}
	return decodeModifiedUTF8Slow(raw, i)
}

func (d *decoder) stringTag() (Tag, error) {
	if len(d.b)-d.pos < 2 {
		return nil, errTruncated
	}
	ln := int(binary.BigEndian.Uint16(d.b[d.pos:]))
	d.pos += 2
	if ln > len(d.b)-d.pos {
		return nil, errTruncated
	}
	if err := d.account(36 + int64(ln)*2); err != nil {
		return nil, err
	}
	if ln == 0 {
		return emptyStringTag, nil
	}
	raw := d.b[d.pos : d.pos+ln]
	d.pos += ln
	i := asciiPrefixLen(raw)
	if i == ln {
		if tag, ok := internedStringTags[string(raw)]; ok {
			return tag, nil
		}
		return String(raw), nil
	}
	s, err := decodeModifiedUTF8Slow(raw, i)
	if err != nil {
		return nil, err
	}
	return String(s), nil
}

// payload decodes a tag payload of the given type id.
func (d *decoder) payload(id byte) (Tag, error) {
	switch id {
	case TagByte:
		v, err := d.u8()
		if err != nil {
			return nil, err
		}
		if err := d.account(9); err != nil {
			return nil, err
		}
		return byteTags[v], nil
	case TagShort:
		v, err := d.u16()
		if err != nil {
			return nil, err
		}
		if err := d.account(10); err != nil {
			return nil, err
		}
		sv := int16(v)
		if sv >= cachedShortMin && sv <= cachedShortMax {
			return shortTags[sv-cachedShortMin], nil
		}
		return Short(sv), nil
	case TagInt:
		v, err := d.u32()
		if err != nil {
			return nil, err
		}
		if err := d.account(12); err != nil {
			return nil, err
		}
		iv := int32(v)
		if iv >= cachedIntMin && iv <= cachedIntMax {
			return intTags[iv-cachedIntMin], nil
		}
		return Int(iv), nil
	case TagLong:
		v, err := d.u64()
		if err != nil {
			return nil, err
		}
		if err := d.account(16); err != nil {
			return nil, err
		}
		lv := int64(v)
		if lv >= 0 && lv <= cachedLongMax {
			return longTags[lv], nil
		}
		return Long(lv), nil
	case TagFloat:
		v, err := d.u32()
		if err != nil {
			return nil, err
		}
		if err := d.account(12); err != nil {
			return nil, err
		}
		switch v {
		case floatBitsZero:
			return floatZeroTag, nil
		case floatBitsOne:
			return floatOneTag, nil
		case floatBitsFive:
			return floatFiveTag, nil
		case floatBitsTwenty:
			return floatTwentyTag, nil
		case floatBitsFlySpeed:
			return floatFlySpeedTag, nil
		case floatBitsWalkSpeed:
			return floatWalkSpeedTag, nil
		}
		return Float(math.Float32frombits(v)), nil
	case TagDouble:
		v, err := d.u64()
		if err != nil {
			return nil, err
		}
		if err := d.account(16); err != nil {
			return nil, err
		}
		if v == 0 {
			return doubleZeroTag, nil
		}
		return Double(math.Float64frombits(v)), nil
	case TagByteArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		count, err := d.count(n, 1)
		if err != nil {
			return nil, err
		}
		if err := d.account(24 + int64(count)); err != nil {
			return nil, err
		}
		if count == 0 {
			return emptyByteArrayTag, nil
		}
		out := make(ByteArray, count)
		copy(out, d.b[d.pos:d.pos+count])
		d.pos += count
		return out, nil
	case TagString:
		return d.stringTag()
	case TagIntArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		count, err := d.count(n, 4)
		if err != nil {
			return nil, err
		}
		if err := d.account(24 + int64(count)*4); err != nil {
			return nil, err
		}
		if count == 0 {
			return emptyIntArrayTag, nil
		}
		out := make(IntArray, count)
		src := d.b[d.pos : d.pos+count*4]
		d.pos += count * 4
		for i := 0; i < len(out) && len(src) >= 4; i++ {
			out[i] = int32(binary.BigEndian.Uint32(src))
			src = src[4:]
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
		if err := d.account(24 + int64(count)*8); err != nil {
			return nil, err
		}
		if count == 0 {
			return emptyLongArrayTag, nil
		}
		out := make(LongArray, count)
		src := d.b[d.pos : d.pos+count*8]
		d.pos += count * 8
		for i := 0; i < len(out) && len(src) >= 8; i++ {
			out[i] = int64(binary.BigEndian.Uint64(src))
			src = src[8:]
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
		if err := d.account(37); err != nil {
			return nil, err
		}
		if int(elemID) < len(emptyListTags) {
			return emptyListTags[elemID], nil
		}
		return List{ElemID: elemID, Elems: emptyTagSlice}, nil
	}
	minWidth := tagMinWidth(elemID)
	if minWidth == 0 {
		return nil, errBadTag
	}
	if count*int64(minWidth) > int64(len(d.b)-d.pos) {
		return nil, errTruncated
	}
	if err := d.account(37 + count*16); err != nil {
		return nil, err
	}
	elems := d.allocTags(int(count))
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
	if err := d.account(48); err != nil {
		return nil, err
	}
	// Accumulate small compounds (<= compoundIndexThreshold) on the stack so
	// we know the exact entry count before carving slices from the decoder slab.
	// stackKeys/stackVals never escape because we copy out of them on exit.
	var stackKeys [compoundIndexThreshold]string
	var stackVals [compoundIndexThreshold]Tag
	n := 0
	var heapKeys []string
	var heapVals []Tag
	var idx map[string]int

	for {
		id, err := d.u8()
		if err != nil {
			return nil, err
		}
		if id == TagEnd {
			c := d.allocCompound()
			if heapKeys != nil {
				c.keys = heapKeys
				c.vals = heapVals
				c.idx = idx
				return c, nil
			}
			if n == 0 {
				return c, nil
			}
			ck, cv := d.allocEntries(n)
			copy(ck, stackKeys[:n])
			copy(cv, stackVals[:n])
			c.keys = ck
			c.vals = cv
			return c, nil
		}
		if err := d.account(32); err != nil {
			return nil, err
		}
		name, err := d.keyStr()
		if err != nil {
			return nil, err
		}
		t, err := d.payload(id)
		if err != nil {
			return nil, err
		}

		if heapKeys != nil {
			if i, ok := idx[name]; ok {
				heapVals[i] = t
			} else {
				idx[name] = len(heapKeys)
				heapKeys = append(heapKeys, name)
				heapVals = append(heapVals, t)
			}
			continue
		}

		found := false
		for i := 0; i < n; i++ {
			if stackKeys[i] == name {
				stackVals[i] = t
				found = true
				break
			}
		}
		if found {
			continue
		}
		if n < compoundIndexThreshold {
			stackKeys[n] = name
			stackVals[n] = t
			n++
			continue
		}
		// Exceeded threshold: spill to heap slices + index map.
		heapKeys = make([]string, n+1, compoundIndexThreshold*2)
		heapVals = make([]Tag, n+1, compoundIndexThreshold*2)
		copy(heapKeys, stackKeys[:n])
		copy(heapVals, stackVals[:n])
		heapKeys[n] = name
		heapVals[n] = t
		idx = make(map[string]int, compoundIndexThreshold*2)
		for i, k := range heapKeys {
			idx[k] = i
		}
	}
}
