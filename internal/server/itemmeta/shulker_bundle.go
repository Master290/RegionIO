package itemmeta

import (
	"fmt"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// Standard container slot count and stack size constants (vanilla 26.1.2).
const (
	ChestSlotCount   = 27
	MaxItemStackSize = 64
)

// Bundle and Lodestone data component constants (Minecraft 26.1.2, protocol 775).
const (
	// DataComponentBundleContents is BuiltInRegistries.DATA_COMPONENT_TYPE index 50 ("minecraft:bundle_contents").
	DataComponentBundleContents int32 = 50
	// MaxBundleWeight is the maximum total weight a bundle can hold (64 weight units).
	MaxBundleWeight int32 = 64
	// BundleNestingBaseWeight is the base weight overhead of an empty nested bundle inside another bundle (4 units).
	BundleNestingBaseWeight int32 = 4
	// BundleItemID is the canonical item ID for the uncolored bundle.
	BundleItemID = "minecraft:bundle"

	// CompassItemID is the canonical item identifier for minecraft:compass.
	CompassItemID = "minecraft:compass"
	// DataComponentLodestoneTracker is BuiltInRegistries.DATA_COMPONENT_TYPE index 67 ("minecraft:lodestone_tracker").
	DataComponentLodestoneTracker int32 = 67
)

// ShulkerBoxItemData holds the vanilla 26.1.2 item data components carried by a
// `shulker_box` (or `<color>_shulker_box`) item stack:
//   - `minecraft:container` (non-empty slots with `slot` and `item`)
//   - `minecraft:container_loot` (`loot_table` and optional non-zero `seed`)
//   - `minecraft:custom_name`
//   - `minecraft:lock`
type ShulkerBoxItemData struct {
	Slots          [ChestSlotCount]world.ItemStack
	SlotMeta       [ChestSlotCount]ItemMeta
	SlotPotions    [ChestSlotCount]string
	SlotShulker    [ChestSlotCount]*[ChestSlotCount]world.ItemStack
	SlotComponents [ChestSlotCount]*nbt.Compound
	LootTable      string
	LootTableSeed  int64
	CustomName     string
	CustomNameTag  nbt.Tag
	Lock           string
	LockTag        nbt.Tag
}

// Clone returns a deep copy of d.
func (d *ShulkerBoxItemData) Clone() *ShulkerBoxItemData {
	if d == nil {
		return nil
	}
	cp := *d
	cp.CustomNameTag = world.CloneNBTTag(d.CustomNameTag)
	cp.LockTag = world.CloneNBTTag(d.LockTag)
	for i := 0; i < ChestSlotCount; i++ {
		cp.SlotMeta[i] = d.SlotMeta[i].Clone()
		cp.SlotComponents[i] = world.CloneNBTCompound(d.SlotComponents[i])
		if d.SlotShulker[i] != nil {
			arr := *d.SlotShulker[i]
			cp.SlotShulker[i] = &arr
		}
	}
	return &cp
}

// HasAnyItems reports whether any of the 27 slots in d are non-empty.
func (d *ShulkerBoxItemData) HasAnyItems() bool {
	if d == nil {
		return false
	}
	for i := 0; i < ChestSlotCount; i++ {
		if !d.Slots[i].IsEmpty() && d.Slots[i].Count > 0 {
			return true
		}
	}
	return false
}

// IsEmpty reports whether d carries no items, loot table, custom name, or lock.
func (d *ShulkerBoxItemData) IsEmpty() bool {
	if d == nil {
		return true
	}
	return !d.HasAnyItems() &&
		d.LootTable == "" &&
		d.CustomName == "" &&
		d.CustomNameTag == nil &&
		d.Lock == "" &&
		d.LockTag == nil
}

// IsShulkerBoxItemOrBlock reports whether name is `minecraft:shulker_box` or any
// of the 16 dyed `minecraft:<color>_shulker_box` variants.
func IsShulkerBoxItemOrBlock(name string) bool {
	norm := persistence.CanonicalResourceName(name)
	if norm == "minecraft:shulker_box" {
		return true
	}
	return strings.HasPrefix(norm, "minecraft:") && strings.HasSuffix(norm, "_shulker_box")
}

// StorageBlockEntityIDForBlockName returns the canonical vanilla 26.1.2
// BlockEntityType registry ID for a chest, trapped_chest, copper_chest, barrel,
// or shulker_box (undyed or any of the 16 dyed variants).
func StorageBlockEntityIDForBlockName(blockName string) (string, bool) {
	norm := persistence.CanonicalResourceName(blockName)
	switch norm {
	case "minecraft:chest":
		return "minecraft:chest", true
	case "minecraft:trapped_chest":
		return "minecraft:trapped_chest", true
	case "minecraft:barrel":
		return "minecraft:barrel", true
	default:
		if IsShulkerBoxItemOrBlock(norm) {
			return "minecraft:shulker_box", true
		}
		if norm == "minecraft:copper_chest" || strings.HasSuffix(norm, "_copper_chest") {
			return "minecraft:chest", true
		}
		return "", false
	}
}

// IsStorageBlockEntityID reports whether id is one of the four 27-slot vanilla
// storage block entity IDs (`minecraft:chest`, `minecraft:trapped_chest`,
// `minecraft:barrel`, `minecraft:shulker_box`).
func IsStorageBlockEntityID(id string) bool {
	switch persistence.CanonicalResourceName(id) {
	case "minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel", "minecraft:shulker_box":
		return true
	default:
		return false
	}
}

// MaxItemDurability returns the maximum durability of a vanilla 26.1.2 tool,
// weapon, or armor item, or 0 if the item does not have durability.
func MaxItemDurability(itemName string) int32 {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	if name == "" {
		return 0
	}

	// Tools & melee weapons by material tier.
	toolTiers := map[string]int32{
		"wooden_":    59,
		"stone_":     131,
		"copper_":    190,
		"iron_":      250,
		"golden_":    32,
		"diamond_":   1561,
		"netherite_": 2031,
	}
	for prefix, dur := range toolTiers {
		if strings.HasPrefix(name, prefix) {
			rest := strings.TrimPrefix(name, prefix)
			switch rest {
			case "sword", "pickaxe", "axe", "shovel", "hoe", "spear":
				return dur
			}
		}
	}

	// Armor pieces by material multiplier * base slot factor [11, 16, 15, 13].
	armorMultipliers := map[string]int32{
		"leather_":   5,
		"golden_":    7,
		"copper_":    11,
		"chainmail_": 15,
		"iron_":      15,
		"diamond_":   33,
		"netherite_": 37,
	}
	for prefix, mult := range armorMultipliers {
		if strings.HasPrefix(name, prefix) {
			switch strings.TrimPrefix(name, prefix) {
			case "helmet":
				return 11 * mult
			case "chestplate":
				return 16 * mult
			case "leggings":
				return 15 * mult
			case "boots":
				return 13 * mult
			}
		}
	}

	switch name {
	case "turtle_helmet":
		return 275
	case "bow":
		return 384
	case "crossbow":
		return 465
	case "trident":
		return 250
	case "mace":
		return 500
	case "shield":
		return 336
	case "elytra":
		return 432
	case "shears":
		return 238
	case "flint_and_steel", "fishing_rod", "brush", "wolf_armor":
		return 64
	case "carrot_on_a_stick":
		return 25
	case "warped_fungus_on_a_stick":
		return 100
	default:
		return 0
	}
}

// IsArmorItem reports whether itemName is a wearable armor piece.
func IsArmorItem(itemName string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	return name == "turtle_helmet" ||
		strings.HasSuffix(name, "_helmet") ||
		strings.HasSuffix(name, "_chestplate") ||
		strings.HasSuffix(name, "_leggings") ||
		strings.HasSuffix(name, "_boots")
}

// IsDamageableItem reports whether itemName has finite durability.
func IsDamageableItem(itemName string) bool {
	return MaxItemDurability(itemName) > 0
}

// IsBundleItem reports whether itemID is `minecraft:bundle` or one of the 16 colored `minecraft:*_bundle` items.
func IsBundleItem(itemID string) bool {
	norm := persistence.CanonicalResourceName(itemID)
	switch norm {
	case "minecraft:bundle",
		"minecraft:white_bundle",
		"minecraft:orange_bundle",
		"minecraft:magenta_bundle",
		"minecraft:light_blue_bundle",
		"minecraft:yellow_bundle",
		"minecraft:lime_bundle",
		"minecraft:pink_bundle",
		"minecraft:gray_bundle",
		"minecraft:light_gray_bundle",
		"minecraft:cyan_bundle",
		"minecraft:purple_bundle",
		"minecraft:blue_bundle",
		"minecraft:brown_bundle",
		"minecraft:green_bundle",
		"minecraft:red_bundle",
		"minecraft:black_bundle":
		return true
	default:
		return false
	}
}

// CanInsertIntoBundle reports whether an item of type itemID can be placed inside a bundle.
// In vanilla 26.1.2, shulker boxes cannot be placed inside bundles, whereas nested bundles are allowed.
func CanInsertIntoBundle(itemID string) bool {
	norm := persistence.CanonicalResourceName(itemID)
	if norm == "" || norm == "minecraft:air" {
		return false
	}
	if norm == "minecraft:shulker_box" || strings.HasSuffix(norm, "_shulker_box") {
		return false
	}
	return true
}

// MaxStackSizeForBundleWeight returns the vanilla maximum stack size (1, 16, or 64)
// of itemID for bundle weight calculation (`64 / maxStackSize`).
func MaxStackSizeForBundleWeight(itemID string) int32 {
	norm := persistence.CanonicalResourceName(itemID)
	if norm == "" {
		return 64
	}
	if IsBundleItem(norm) || IsShulkerBoxItemOrBlock(norm) || MaxItemDurability(norm) > 0 {
		return 1
	}
	switch norm {
	case "minecraft:enchanted_book",
		"minecraft:writable_book",
		"minecraft:knowledge_book",
		"minecraft:potion",
		"minecraft:splash_potion",
		"minecraft:lingering_potion",
		"minecraft:milk_bucket",
		"minecraft:water_bucket",
		"minecraft:lava_bucket",
		"minecraft:powder_snow_bucket",
		"minecraft:axolotl_bucket",
		"minecraft:cod_bucket",
		"minecraft:salmon_bucket",
		"minecraft:tropical_fish_bucket",
		"minecraft:pufferfish_bucket",
		"minecraft:tadpole_bucket",
		"minecraft:totem_of_undying",
		"minecraft:spyglass",
		"minecraft:goat_horn",
		"minecraft:brush",
		"minecraft:saddle",
		"minecraft:mushroom_stew",
		"minecraft:rabbit_stew",
		"minecraft:beetroot_soup",
		"minecraft:suspicious_stew",
		"minecraft:cake",
		"minecraft:Minecart",
		"minecraft:minecart",
		"minecraft:chest_minecart",
		"minecraft:furnace_minecart",
		"minecraft:tnt_minecart",
		"minecraft:hopper_minecart":
		return 1
	case "minecraft:ender_pearl",
		"minecraft:egg",
		"minecraft:snowball",
		"minecraft:honey_bottle",
		"minecraft:bucket",
		"minecraft:armor_stand",
		"minecraft:written_book":
		return 16
	}
	if strings.HasPrefix(norm, "minecraft:music_disc_") ||
		strings.HasSuffix(norm, "_boat") ||
		strings.HasSuffix(norm, "_raft") ||
		strings.HasSuffix(norm, "_bed") ||
		strings.HasSuffix(norm, "_horse_armor") ||
		strings.HasSuffix(norm, "_banner_pattern") {
		return 1
	}
	if strings.HasSuffix(norm, "_banner") || strings.HasSuffix(norm, "_sign") {
		return 16
	}
	return 64
}

// BundleSingleItemWeight returns the weight (1..64) of a single item of type itemID.
// For a nested bundle, weight is `4 + BundleTotalWeight(nestedContents)`.
func BundleSingleItemWeight(itemID string, nestedContents []world.ItemStack) int32 {
	if IsBundleItem(itemID) {
		w := BundleNestingBaseWeight + BundleTotalWeight(nestedContents)
		if w > MaxBundleWeight {
			w = MaxBundleWeight
		}
		return w
	}
	maxStack := MaxStackSizeForBundleWeight(itemID)
	if maxStack <= 1 {
		return MaxBundleWeight
	}
	return MaxBundleWeight / maxStack
}

// BundleTotalWeight computes the total weight of all stacks stored inside a bundle.
func BundleTotalWeight(items []world.ItemStack) int32 {
	var total int32
	for _, st := range items {
		if st.IsEmpty() || st.Count <= 0 {
			continue
		}
		unit := BundleSingleItemWeight(st.ResolvedID(), nil)
		total += unit * st.Count
	}
	return total
}

// CloneBundleItems returns a normalized shallow copy of non-empty bundle stacks.
func CloneBundleItems(items []world.ItemStack) []world.ItemStack {
	if len(items) == 0 {
		return nil
	}
	out := make([]world.ItemStack, 0, len(items))
	for _, st := range items {
		if !st.IsEmpty() && st.Count > 0 {
			out = append(out, world.NewItemStack(st.ResolvedItemID(), st.Count))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// WriteSimpleItemStack writes a protocol 775 ItemStack with zero component patches.
func WriteSimpleItemStack(w *protocol.Writer, stack world.ItemStack) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(0) // added components
	w.VarInt(0) // removed components
}

// ReadSimpleItemStack reads a protocol 775 ItemStack with zero component patches.
func ReadSimpleItemStack(r *protocol.Reader) (world.ItemStack, error) {
	count, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, err
	}
	if count <= 0 {
		return world.ItemStack{}, nil
	}
	itemID, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, err
	}
	added, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, err
	}
	removed, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, err
	}
	if added != 0 || removed != 0 {
		return world.ItemStack{}, fmt.Errorf("unsupported item component patch (%d, %d)", added, removed)
	}
	return world.NewItemStack(itemID, count), nil
}

// EncodeBundleContentsComponent writes the payload of `DataComponentBundleContents` (50):
// VarInt(len(items)), followed by each ItemStack.
func EncodeBundleContentsComponent(w *protocol.Writer, items []world.ItemStack) {
	w.VarInt(int32(len(items)))
	for _, it := range items {
		WriteSimpleItemStack(w, it)
	}
}

// DecodeBundleContentsComponent reads the payload of `DataComponentBundleContents` (50).
func DecodeBundleContentsComponent(r *protocol.Reader) ([]world.ItemStack, error) {
	count, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	if count < 0 || count > 64 {
		return nil, fmt.Errorf("itemmeta: invalid bundle contents count %d", count)
	}
	if count == 0 {
		return nil, nil
	}
	out := make([]world.ItemStack, 0, count)
	for i := int32(0); i < count; i++ {
		st, err := ReadSimpleItemStack(r)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// EncodeSlotWithBundleContents writes a protocol 775 ItemStack carrying a
// `minecraft:bundle_contents` (50) component.
func EncodeSlotWithBundleContents(w *protocol.Writer, stack world.ItemStack, items []world.ItemStack) {
	if stack.IsEmpty() {
		w.VarInt(0)
		return
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(1) // 1 added component
	w.VarInt(0) // 0 removed components
	w.VarInt(DataComponentBundleContents)
	EncodeBundleContentsComponent(w, items)
}

// InsertStackIntoBundleList inserts incoming into bundleItems respecting vanilla 26.1.2
// bundle weight limits and LIFO prepending semantics.
func InsertStackIntoBundleList(bundleItems []world.ItemStack, incoming world.ItemStack, incomingNested []world.ItemStack) (updated []world.ItemStack, inserted int32) {
	if incoming.IsEmpty() || incoming.Count <= 0 || !CanInsertIntoBundle(incoming.ResolvedID()) {
		return bundleItems, 0
	}
	curWeight := BundleTotalWeight(bundleItems)
	unitWeight := BundleSingleItemWeight(incoming.ResolvedID(), incomingNested)
	if unitWeight <= 0 || curWeight+unitWeight > MaxBundleWeight {
		return bundleItems, 0
	}
	maxInsert := (MaxBundleWeight - curWeight) / unitWeight
	if maxInsert <= 0 {
		return bundleItems, 0
	}
	toInsert := incoming.Count
	if toInsert > maxInsert {
		toInsert = maxInsert
	}
	itemID := incoming.ResolvedItemID()
	maxStack := MaxStackSizeForBundleWeight(incoming.ResolvedID())

	out := CloneBundleItems(bundleItems)
	rem := toInsert
	if maxStack > 1 {
		for i := range out {
			if out[i].ResolvedItemID() == itemID && out[i].Count < maxStack {
				space := maxStack - out[i].Count
				add := rem
				if add > space {
					add = space
				}
				out[i] = world.NewItemStack(itemID, out[i].Count+add)
				rem -= add
				if rem <= 0 {
					break
				}
			}
		}
	}
	for rem > 0 {
		add := rem
		if add > maxStack {
			add = maxStack
		}
		// Prepend newly inserted stack at index 0 (most-recently-added item is extracted first in vanilla).
		out = append([]world.ItemStack{world.NewItemStack(itemID, add)}, out...)
		rem -= add
	}
	return out, toInsert
}

// IsCompassItem reports whether stack is a `minecraft:compass` item.
func IsCompassItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && persistence.CanonicalResourceName(stack.ResolvedID()) == CompassItemID
}

// EncodeLodestoneTrackerComponent writes the wire payload of
// `DataComponentLodestoneTracker` (67) matching `LodestoneTracker.STREAM_CODEC`:
//   - Bool(HasTarget)
//   - if HasTarget: ResourceKey/Identifier(Dimension) + BlockPos(X, Y, Z)
//   - Bool(Tracked)
func EncodeLodestoneTrackerComponent(w *protocol.Writer, lt world.LodestoneTracker) {
	if w == nil {
		return
	}
	w.Bool(lt.HasTarget)
	if lt.HasTarget {
		w.String(world.NormalizeDimension(lt.Dimension))
		w.Position(int(lt.X), int(lt.Y), int(lt.Z))
	}
	w.Bool(lt.Tracked)
}

// DecodeLodestoneTrackerComponent reads the wire payload of
// `DataComponentLodestoneTracker` (67) matching `LodestoneTracker.STREAM_CODEC`.
func DecodeLodestoneTrackerComponent(r *protocol.Reader) (world.LodestoneTracker, error) {
	hasTarget, err := r.Bool()
	if err != nil {
		return world.LodestoneTracker{}, err
	}
	var lt world.LodestoneTracker
	lt.HasTarget = hasTarget
	if hasTarget {
		dim, err := r.String()
		if err != nil {
			return world.LodestoneTracker{}, err
		}
		x, y, z, err := r.Position()
		if err != nil {
			return world.LodestoneTracker{}, err
		}
		lt.Dimension = world.NormalizeDimension(dim)
		lt.X = int32(x)
		lt.Y = int32(y)
		lt.Z = int32(z)
	}
	tracked, err := r.Bool()
	if err != nil {
		return world.LodestoneTracker{}, err
	}
	lt.Tracked = tracked
	return lt, nil
}

// EncodeSlotWithLodestoneTracker writes a protocol 775 Slot carrying
// `DataComponentLodestoneTracker` (67) when `lt != nil`.
func EncodeSlotWithLodestoneTracker(w *protocol.Writer, stack world.ItemStack, lt *world.LodestoneTracker) {
	if w == nil {
		return
	}
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	if lt == nil {
		w.VarInt(0)
		w.VarInt(0)
		return
	}
	w.VarInt(1) // 1 added component
	w.VarInt(0) // 0 removed components
	w.VarInt(DataComponentLodestoneTracker)
	EncodeLodestoneTrackerComponent(w, *lt)
}

// DecodeSlotWithLodestoneTracker decodes a protocol 775 Slot and extracts an
// optional `DataComponentLodestoneTracker` (67) component if present.
func DecodeSlotWithLodestoneTracker(r *protocol.Reader) (world.ItemStack, *world.LodestoneTracker, error) {
	count, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, nil, err
	}
	if count <= 0 {
		return world.ItemStack{}, nil, nil
	}
	itemID, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, nil, err
	}
	addedCount, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, nil, err
	}
	removedCount, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, nil, err
	}
	if addedCount < 0 || addedCount > 64 || removedCount < 0 || removedCount > 64 {
		return world.ItemStack{}, nil, fmt.Errorf("itemmeta: invalid lodestone slot component counts (%d, %d)", addedCount, removedCount)
	}
	var tracker *world.LodestoneTracker
	for i := int32(0); i < addedCount; i++ {
		compType, err := r.VarInt()
		if err != nil {
			return world.ItemStack{}, nil, err
		}
		if compType == DataComponentLodestoneTracker {
			lt, err := DecodeLodestoneTrackerComponent(r)
			if err != nil {
				return world.ItemStack{}, nil, err
			}
			tracker = &lt
		}
	}
	for i := int32(0); i < removedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return world.ItemStack{}, nil, err
		}
	}
	return world.NewItemStack(itemID, count), tracker, nil
}
