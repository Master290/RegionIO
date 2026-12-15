package itemmeta

import (
	"fmt"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// Protocol 775 (Minecraft 26.1.2) registry & data component constants for banners.
const (
	// BlockEntityTypeBanner is BuiltInRegistries.BLOCK_ENTITY_TYPE index 20 ("minecraft:banner").
	BlockEntityTypeBanner int32 = 20

	// MaxLoomBannerLayers is the maximum number of pattern layers a Loom allows on a banner (6).
	MaxLoomBannerLayers = 6
	// MaxBannerPatternLayers is the hard cap on decoded banner pattern layers (16).
	MaxBannerPatternLayers = 16
)

// VanillaBannerColors lists all 16 DyeColor names in exact vanilla ordinal order (0..15).
var VanillaBannerColors = [16]string{
	"white",      // 0
	"orange",     // 1
	"magenta",    // 2
	"light_blue", // 3
	"yellow",     // 4
	"lime",       // 5
	"pink",       // 6
	"gray",       // 7
	"light_gray", // 8
	"cyan",       // 9
	"purple",     // 10
	"blue",       // 11
	"brown",      // 12
	"green",      // 13
	"red",        // 14
	"black",      // 15
}

// NoItemRequiredBannerPatterns lists the vanilla 26.1.2 banner patterns in the
// `#minecraft:pattern_item/no_item_required` tag selectable in a Loom without a pattern item.
var NoItemRequiredBannerPatterns = []string{
	"minecraft:square_bottom_left",
	"minecraft:square_bottom_right",
	"minecraft:square_top_left",
	"minecraft:square_top_right",
	"minecraft:stripe_bottom",
	"minecraft:stripe_top",
	"minecraft:stripe_left",
	"minecraft:stripe_right",
	"minecraft:stripe_center",
	"minecraft:stripe_middle",
	"minecraft:stripe_downright",
	"minecraft:stripe_downleft",
	"minecraft:small_stripes",
	"minecraft:cross",
	"minecraft:straight_cross",
	"minecraft:triangle_bottom",
	"minecraft:triangle_top",
	"minecraft:triangles_bottom",
	"minecraft:triangles_top",
	"minecraft:diagonal_left",
	"minecraft:diagonal_up_right",
	"minecraft:diagonal_up_left",
	"minecraft:diagonal_right",
	"minecraft:circle",
	"minecraft:rhombus",
	"minecraft:half_vertical",
	"minecraft:half_horizontal",
	"minecraft:half_vertical_right",
	"minecraft:half_horizontal_bottom",
	"minecraft:border",
	"minecraft:curly_border",
	"minecraft:gradient",
	"minecraft:gradient_up",
	"minecraft:bricks",
}

var bannerPatternItemMap = map[string]string{
	"minecraft:flower_banner_pattern":           "minecraft:flower",
	"minecraft:creeper_banner_pattern":          "minecraft:creeper",
	"minecraft:skull_banner_pattern":            "minecraft:skull",
	"minecraft:mojang_banner_pattern":           "minecraft:mojang",
	"minecraft:globe_banner_pattern":            "minecraft:globe",
	"minecraft:piglin_banner_pattern":           "minecraft:piglin",
	"minecraft:flow_banner_pattern":             "minecraft:flow",
	"minecraft:guster_banner_pattern":           "minecraft:guster",
	"minecraft:field_masoned_banner_pattern":    "minecraft:bricks",
	"minecraft:bordure_indented_banner_pattern": "minecraft:curly_border",
}

// BannerDyeColorOrdinal returns the 0..15 DyeColor ordinal for a color name.
func BannerDyeColorOrdinal(color string) (int32, bool) {
	c := strings.ToLower(strings.TrimSpace(color))
	for i, name := range VanillaBannerColors {
		if name == c {
			return int32(i), true
		}
	}
	return 0, false
}

// BannerDyeColorFromOrdinal returns the color name for a 0..15 DyeColor ordinal.
func BannerDyeColorFromOrdinal(ordinal int32) (string, bool) {
	if ordinal < 0 || int(ordinal) >= len(VanillaBannerColors) {
		return "", false
	}
	return VanillaBannerColors[ordinal], true
}

// CanonicalBannerPatternID normalizes a banner pattern identifier and verifies
// it exists in the synchronized 26.1.2 `minecraft:banner_pattern` registry.
func CanonicalBannerPatternID(pattern string) (string, int32, bool) {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return "", -1, false
	}
	if !strings.Contains(p, ":") {
		p = "minecraft:" + p
	}
	idx := registry.Index("minecraft:banner_pattern", p)
	if idx < 0 {
		return "", -1, false
	}
	return p, int32(idx), true
}

// BannerPatternByRegistryIndex looks up the canonical `minecraft:banner_pattern`
// identifier at 0-based index idx in the synchronized registry.
func BannerPatternByRegistryIndex(idx int32) (string, bool) {
	if idx < 0 {
		return "", false
	}
	for _, reg := range registry.Synced() {
		if reg.Name == "minecraft:banner_pattern" {
			if int(idx) < len(reg.Entries) {
				return reg.Entries[idx], true
			}
			return "", false
		}
	}
	return "", false
}

// IsBannerPatternItem reports whether itemName is a `*_banner_pattern` item
// and returns the canonical `minecraft:banner_pattern` ID it unlocks.
func IsBannerPatternItem(itemName string) (string, bool) {
	canon := persistence.CanonicalResourceName(itemName)
	pat, ok := bannerPatternItemMap[canon]
	return pat, ok
}

// IsBannerItem reports whether itemName is one of the 16 `minecraft:<color>_banner` items.
func IsBannerItem(itemName string) bool {
	_, ok := BannerColorFromItem(itemName)
	return ok
}

// BannerColorFromItem extracts the dye color ("white".."black") from a banner item ID.
func BannerColorFromItem(itemName string) (string, bool) {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	if !strings.HasSuffix(short, "_banner") || strings.HasSuffix(short, "_wall_banner") {
		return "", false
	}
	col := strings.TrimSuffix(short, "_banner")
	if _, ok := BannerDyeColorOrdinal(col); ok {
		return col, true
	}
	return "", false
}

// BannerItemFromColor returns the canonical `minecraft:<color>_banner` item ID.
func BannerItemFromColor(color string) string {
	col := strings.ToLower(strings.TrimSpace(color))
	if _, ok := BannerDyeColorOrdinal(col); !ok {
		col = "white"
	}
	return "minecraft:" + col + "_banner"
}

// IsStandingBannerBlock reports whether state is a standing `minecraft:<color>_banner` block.
func IsStandingBannerBlock(state uint16) bool {
	name := strings.TrimPrefix(world.BlockName(state), "minecraft:")
	if !strings.HasSuffix(name, "_banner") || strings.HasSuffix(name, "_wall_banner") {
		return false
	}
	_, ok := BannerDyeColorOrdinal(strings.TrimSuffix(name, "_banner"))
	return ok
}

// IsWallBannerBlock reports whether state is a `minecraft:<color>_wall_banner` block.
func IsWallBannerBlock(state uint16) bool {
	name := strings.TrimPrefix(world.BlockName(state), "minecraft:")
	if !strings.HasSuffix(name, "_wall_banner") {
		return false
	}
	_, ok := BannerDyeColorOrdinal(strings.TrimSuffix(name, "_wall_banner"))
	return ok
}

// IsBannerBlock reports whether state is a standing or wall banner block.
func IsBannerBlock(state uint16) bool {
	return IsStandingBannerBlock(state) || IsWallBannerBlock(state)
}

// BannerColorFromBlockState extracts the dye color ("white".."black") from a
// standing or wall banner block state.
func BannerColorFromBlockState(state uint16) (string, bool) {
	name := strings.TrimPrefix(world.BlockName(state), "minecraft:")
	switch {
	case strings.HasSuffix(name, "_wall_banner"):
		col := strings.TrimSuffix(name, "_wall_banner")
		if _, ok := BannerDyeColorOrdinal(col); ok {
			return col, true
		}
	case strings.HasSuffix(name, "_banner"):
		col := strings.TrimSuffix(name, "_banner")
		if _, ok := BannerDyeColorOrdinal(col); ok {
			return col, true
		}
	}
	return "", false
}

// BannerPatternLayer represents a single pattern + dye color layer on a banner or shield.
type BannerPatternLayer struct {
	Pattern string // Canonical pattern ID, e.g. "minecraft:creeper", "minecraft:stripe_bottom"
	Color   string // Canonical DyeColor name, e.g. "red", "white", "black"
}

// BannerPatternsComponent represents the `minecraft:banner_patterns` data component (ID 80).
type BannerPatternsComponent struct {
	Layers []BannerPatternLayer
}

// Clone returns a deep copy of c.
func (c BannerPatternsComponent) Clone() BannerPatternsComponent {
	if len(c.Layers) == 0 {
		return BannerPatternsComponent{}
	}
	out := make([]BannerPatternLayer, len(c.Layers))
	copy(out, c.Layers)
	return BannerPatternsComponent{Layers: out}
}

// IsEmpty reports whether c has no pattern layers.
func (c BannerPatternsComponent) IsEmpty() bool {
	return len(c.Layers) == 0
}

// WithAddedLayer returns a copy of c with (pattern, color) appended.
func (c BannerPatternsComponent) WithAddedLayer(pattern, color string) BannerPatternsComponent {
	cp := c.Clone()
	canonPat, _, ok := CanonicalBannerPatternID(pattern)
	if !ok {
		canonPat = persistence.CanonicalResourceName(pattern)
	}
	col := strings.ToLower(strings.TrimSpace(color))
	if _, ok := BannerDyeColorOrdinal(col); !ok {
		col = "white"
	}
	cp.Layers = append(cp.Layers, BannerPatternLayer{
		Pattern: canonPat,
		Color:   col,
	})
	return cp
}

// WithoutTopLayer returns a copy of c with its last (topmost) layer removed,
// as performed when washing a banner in a water cauldron.
func (c BannerPatternsComponent) WithoutTopLayer() (BannerPatternsComponent, bool) {
	if len(c.Layers) == 0 {
		return BannerPatternsComponent{}, false
	}
	if len(c.Layers) == 1 {
		return BannerPatternsComponent{}, true
	}
	out := make([]BannerPatternLayer, len(c.Layers)-1)
	copy(out, c.Layers[:len(c.Layers)-1])
	return BannerPatternsComponent{Layers: out}, true
}

// EncodeBannerPatternsComponent writes the protocol 775 `BannerPatternLayers.STREAM_CODEC`
// payload for `DataComponentBannerPatterns` (80).
func EncodeBannerPatternsComponent(w *protocol.Writer, c BannerPatternsComponent) {
	layers := c.Layers
	if len(layers) > MaxBannerPatternLayers {
		layers = layers[:MaxBannerPatternLayers]
	}
	w.VarInt(int32(len(layers)))
	for _, l := range layers {
		_, regIdx, ok := CanonicalBannerPatternID(l.Pattern)
		if !ok {
			regIdx = 0
		}
		w.VarInt(regIdx + 1) // Holder reference ID = registryIndex + 1
		colOrd, ok := BannerDyeColorOrdinal(l.Color)
		if !ok {
			colOrd = 0
		}
		w.VarInt(colOrd)
	}
}

// DecodeBannerPatternsComponent reads a `BannerPatternLayers.STREAM_CODEC` payload.
func DecodeBannerPatternsComponent(r *protocol.Reader) (BannerPatternsComponent, error) {
	count, err := r.VarInt()
	if err != nil {
		return BannerPatternsComponent{}, err
	}
	if count < 0 || count > MaxBannerPatternLayers {
		return BannerPatternsComponent{}, fmt.Errorf("itemmeta: banner pattern layer count %d out of range [0..%d]", count, MaxBannerPatternLayers)
	}
	layers := make([]BannerPatternLayer, count)
	for i := int32(0); i < count; i++ {
		holderID, err := r.VarInt()
		if err != nil {
			return BannerPatternsComponent{}, err
		}
		var patID string
		if holderID == 0 {
			assetID, err := r.String()
			if err != nil {
				return BannerPatternsComponent{}, err
			}
			if _, err := r.String(); err != nil {
				return BannerPatternsComponent{}, err
			}
			patID = persistence.CanonicalResourceName(assetID)
		} else {
			var ok bool
			patID, ok = BannerPatternByRegistryIndex(holderID - 1)
			if !ok {
				return BannerPatternsComponent{}, fmt.Errorf("itemmeta: unknown banner pattern holder %d", holderID)
			}
		}
		colOrd, err := r.VarInt()
		if err != nil {
			return BannerPatternsComponent{}, err
		}
		colName, ok := BannerDyeColorFromOrdinal(colOrd)
		if !ok {
			return BannerPatternsComponent{}, fmt.Errorf("itemmeta: invalid banner dye color ordinal %d", colOrd)
		}
		layers[i] = BannerPatternLayer{Pattern: patID, Color: colName}
	}
	return BannerPatternsComponent{Layers: layers}, nil
}

// EncodeSlotWithBannerPatterns writes a protocol 775 ItemStack slot with optional
// `minecraft:banner_patterns` (80) and `minecraft:base_color` (81) data components.
func EncodeSlotWithBannerPatterns(w *protocol.Writer, stack world.ItemStack, patterns BannerPatternsComponent, baseColor string) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)

	hasPatterns := !patterns.IsEmpty()
	colOrd, hasBaseColor := BannerDyeColorOrdinal(baseColor)
	addedCount := int32(0)
	if hasPatterns {
		addedCount++
	}
	if hasBaseColor {
		addedCount++
	}
	w.VarInt(addedCount)
	w.VarInt(0) // 0 removed components
	if hasPatterns {
		w.VarInt(DataComponentBannerPatterns)
		EncodeBannerPatternsComponent(w, patterns)
	}
	if hasBaseColor {
		w.VarInt(DataComponentBaseColor)
		w.VarInt(colOrd)
	}
}

// ToNBT serializes BannerPatternsComponent into the vanilla 26.1.2 `patterns` NBT list.
func (c BannerPatternsComponent) ToNBT() nbt.List {
	if len(c.Layers) == 0 {
		return nbt.List{ElemID: nbt.TagEnd}
	}
	elems := make([]nbt.Tag, 0, len(c.Layers))
	for _, l := range c.Layers {
		patID, _, ok := CanonicalBannerPatternID(l.Pattern)
		if !ok {
			patID = persistence.CanonicalResourceName(l.Pattern)
		}
		col := strings.ToLower(strings.TrimSpace(l.Color))
		if _, ok := BannerDyeColorOrdinal(col); !ok {
			col = "white"
		}
		lc := nbt.NewCompound()
		lc.Set("pattern", nbt.String(patID))
		lc.Set("color", nbt.String(col))
		elems = append(elems, lc)
	}
	return nbt.List{ElemID: nbt.TagCompound, Elems: elems}
}

// BannerPatternsFromNBT decodes a BannerPatternsComponent from a `patterns` NBT list.
func BannerPatternsFromNBT(list nbt.List) BannerPatternsComponent {
	if len(list.Elems) == 0 {
		return BannerPatternsComponent{}
	}
	var layers []BannerPatternLayer
	for _, elem := range list.Elems {
		lc, ok := elem.(*nbt.Compound)
		if !ok || lc == nil {
			continue
		}
		pat, okPat := persistence.StringTag(lc, "pattern")
		col, okCol := persistence.StringTag(lc, "color")
		if !okPat || !okCol {
			continue
		}
		canonPat, _, validPat := CanonicalBannerPatternID(pat)
		if !validPat {
			canonPat = persistence.CanonicalResourceName(pat)
		}
		colLower := strings.ToLower(strings.TrimSpace(col))
		if _, validCol := BannerDyeColorOrdinal(colLower); !validCol {
			continue
		}
		layers = append(layers, BannerPatternLayer{Pattern: canonPat, Color: colLower})
		if len(layers) >= MaxBannerPatternLayers {
			break
		}
	}
	return BannerPatternsComponent{Layers: layers}
}
