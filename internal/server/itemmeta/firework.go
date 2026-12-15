package itemmeta

import (
	"fmt"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Firework Rocket & Firework Star item/component constants for Minecraft 26.1.2 (protocol 775).
const (
	// Canonical item identifiers.
	FireworkRocketItemID = "minecraft:firework_rocket"
	FireworkStarItemID   = "minecraft:firework_star"
	CrossbowItemID       = "minecraft:crossbow"

	// BuiltInRegistries.DATA_COMPONENT_TYPE indices in 26.1.2 (protocol 775).
	DataComponentChargedProjectiles int32 = 49 // "minecraft:charged_projectiles"
	DataComponentFireworkExplosion  int32 = 68 // "minecraft:firework_explosion"
	DataComponentFireworks          int32 = 69 // "minecraft:fireworks"

	// Limits and crafting defaults.
	MaxFireworkExplosions          int   = 256
	DefaultFireworkFlightDuration  int32 = 1
	MaxCraftFireworkFlightDuration int32 = 3
)

// FireworkShape represents net.minecraft.world.item.component.FireworkExplosion$Shape.
type FireworkShape int32

const (
	FireworkShapeSmallBall FireworkShape = 0 // "small_ball"
	FireworkShapeLargeBall FireworkShape = 1 // "large_ball"
	FireworkShapeStar      FireworkShape = 2 // "star"
	FireworkShapeCreeper   FireworkShape = 3 // "creeper"
	FireworkShapeBurst     FireworkShape = 4 // "burst"
)

// String returns the canonical vanilla serialized name of the firework shape.
func (sh FireworkShape) String() string {
	switch sh {
	case FireworkShapeSmallBall:
		return "small_ball"
	case FireworkShapeLargeBall:
		return "large_ball"
	case FireworkShapeStar:
		return "star"
	case FireworkShapeCreeper:
		return "creeper"
	case FireworkShapeBurst:
		return "burst"
	default:
		return "small_ball"
	}
}

// ParseFireworkShape parses a shape name ("small_ball", "large_ball", "star",
// "creeper", "burst") into a FireworkShape.
func ParseFireworkShape(name string) (FireworkShape, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "small_ball":
		return FireworkShapeSmallBall, true
	case "large_ball":
		return FireworkShapeLargeBall, true
	case "star":
		return FireworkShapeStar, true
	case "creeper":
		return FireworkShapeCreeper, true
	case "burst":
		return FireworkShapeBurst, true
	default:
		return FireworkShapeSmallBall, false
	}
}

// VanillaDyeFireworkColors maps canonical dye item IDs and color names to their
// exact vanilla 26.1.2 DyeColor.getFireworkColor() 24-bit RGB values.
var VanillaDyeFireworkColors = map[string]int32{
	"white":      0xF0F0F0, // 15790320
	"orange":     0xEB8844, // 15435844
	"magenta":    0xC354CD, // 12801229
	"light_blue": 0x6689D3, // 6719955
	"yellow":     0xDECF2A, // 14602026
	"lime":       0x41CD34, // 4312372
	"pink":       0xD88198, // 14188952
	"gray":       0x434343, // 4408131
	"light_gray": 0xABABAB, // 11250603
	"cyan":       0x287697, // 2651799
	"purple":     0x7B2FBE, // 8073150
	"blue":       0x253192, // 2437522
	"brown":      0x51301A, // 5320730
	"green":      0x3B511A, // 3887386
	"red":        0xB3312C, // 11743532
	"black":      0x1E1B1B, // 1973019
}

// FireworkColorFromDyeItem returns the vanilla 24-bit RGB firework color for a
// dye item (e.g. "minecraft:red_dye" or "red"), or false if not a dye.
func FireworkColorFromDyeItem(itemName string) (int32, bool) {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	short = strings.TrimSuffix(short, "_dye")
	rgb, ok := VanillaDyeFireworkColors[short]
	return rgb, ok
}

// FireworkShapeModifierFromItem returns the FireworkShape modifier granted by
// a crafting ingredient in FireworkStarRecipe:
//   - fire_charge -> LARGE_BALL
//   - gold_nugget -> STAR
//   - feather     -> BURST
//   - *_head / *_skull -> CREEPER
func FireworkShapeModifierFromItem(itemName string) (FireworkShape, bool) {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	switch short {
	case "fire_charge":
		return FireworkShapeLargeBall, true
	case "gold_nugget":
		return FireworkShapeStar, true
	case "feather":
		return FireworkShapeBurst, true
	case "skeleton_skull", "wither_skeleton_skull", "player_head",
		"zombie_head", "creeper_head", "dragon_head", "piglin_head":
		return FireworkShapeCreeper, true
	default:
		return FireworkShapeSmallBall, false
	}
}

// FireworkExplosion represents the `minecraft:firework_explosion` data component
// stored on a `minecraft:firework_star` and inside `minecraft:fireworks`.
type FireworkExplosion struct {
	Shape      FireworkShape
	Colors     []int32
	FadeColors []int32
	HasTrail   bool
	HasTwinkle bool
}

// Clone returns a deep copy of e.
func (e FireworkExplosion) Clone() FireworkExplosion {
	out := FireworkExplosion{
		Shape:      e.Shape,
		HasTrail:   e.HasTrail,
		HasTwinkle: e.HasTwinkle,
	}
	if len(e.Colors) > 0 {
		out.Colors = make([]int32, len(e.Colors))
		copy(out.Colors, e.Colors)
	}
	if len(e.FadeColors) > 0 {
		out.FadeColors = make([]int32, len(e.FadeColors))
		copy(out.FadeColors, e.FadeColors)
	}
	return out
}

// FireworksComponent represents the `minecraft:fireworks` data component stored
// on a `minecraft:firework_rocket`.
type FireworksComponent struct {
	FlightDuration int32
	Explosions     []FireworkExplosion
}

// Clone returns a deep copy of f.
func (f FireworksComponent) Clone() FireworksComponent {
	dur := f.FlightDuration
	if dur <= 0 {
		dur = DefaultFireworkFlightDuration
	}
	out := FireworksComponent{
		FlightDuration: dur,
	}
	if len(f.Explosions) > 0 {
		out.Explosions = make([]FireworkExplosion, len(f.Explosions))
		for i, exp := range f.Explosions {
			out.Explosions[i] = exp.Clone()
		}
	}
	return out
}

// ChargedProjectile represents an ammo stack loaded into a `minecraft:crossbow`
// (`minecraft:charged_projectiles` component).
type ChargedProjectile struct {
	Stack      world.ItemStack
	Fireworks  *FireworksComponent
	PotionType string
}

// Clone returns a deep copy of cp.
func (cp ChargedProjectile) Clone() ChargedProjectile {
	out := ChargedProjectile{
		Stack:      cp.Stack,
		PotionType: cp.PotionType,
	}
	if cp.Fireworks != nil {
		fw := cp.Fireworks.Clone()
		out.Fireworks = &fw
	}
	return out
}

// EncodeFireworkExplosionComponent writes the protocol 775 payload of
// DataComponentFireworkExplosion (68):
//   - Shape: VarInt (0..4)
//   - Colors: VarInt(len) + Int32[len]
//   - FadeColors: VarInt(len) + Int32[len]
//   - HasTrail: Bool
//   - HasTwinkle: Bool
func EncodeFireworkExplosionComponent(w *protocol.Writer, exp FireworkExplosion) {
	sh := exp.Shape
	if sh < FireworkShapeSmallBall || sh > FireworkShapeBurst {
		sh = FireworkShapeSmallBall
	}
	w.VarInt(int32(sh))
	w.VarInt(int32(len(exp.Colors)))
	for _, c := range exp.Colors {
		w.Int32(c)
	}
	w.VarInt(int32(len(exp.FadeColors)))
	for _, c := range exp.FadeColors {
		w.Int32(c)
	}
	w.Bool(exp.HasTrail)
	w.Bool(exp.HasTwinkle)
}

// DecodeFireworkExplosionComponent reads the protocol 775 payload of
// DataComponentFireworkExplosion (68).
func DecodeFireworkExplosionComponent(r *protocol.Reader) (FireworkExplosion, error) {
	shRaw, err := r.VarInt()
	if err != nil {
		return FireworkExplosion{}, err
	}
	if shRaw < 0 || shRaw > int32(FireworkShapeBurst) {
		return FireworkExplosion{}, fmt.Errorf("itemmeta: invalid firework shape %d", shRaw)
	}
	cLen, err := r.VarInt()
	if err != nil {
		return FireworkExplosion{}, err
	}
	if cLen < 0 || cLen > 256 {
		return FireworkExplosion{}, fmt.Errorf("itemmeta: invalid firework color count %d", cLen)
	}
	colors := make([]int32, cLen)
	for i := int32(0); i < cLen; i++ {
		v, err := r.Int32()
		if err != nil {
			return FireworkExplosion{}, err
		}
		colors[i] = v
	}
	fLen, err := r.VarInt()
	if err != nil {
		return FireworkExplosion{}, err
	}
	if fLen < 0 || fLen > 256 {
		return FireworkExplosion{}, fmt.Errorf("itemmeta: invalid firework fade color count %d", fLen)
	}
	fades := make([]int32, fLen)
	for i := int32(0); i < fLen; i++ {
		v, err := r.Int32()
		if err != nil {
			return FireworkExplosion{}, err
		}
		fades[i] = v
	}
	trail, err := r.Bool()
	if err != nil {
		return FireworkExplosion{}, err
	}
	twinkle, err := r.Bool()
	if err != nil {
		return FireworkExplosion{}, err
	}
	return FireworkExplosion{
		Shape:      FireworkShape(shRaw),
		Colors:     colors,
		FadeColors: fades,
		HasTrail:   trail,
		HasTwinkle: twinkle,
	}, nil
}

// EncodeFireworksComponent writes the protocol 775 payload of
// DataComponentFireworks (69):
//   - FlightDuration: VarInt
//   - Explosions: VarInt(len <= 256) + FireworkExplosion[len]
func EncodeFireworksComponent(w *protocol.Writer, fw FireworksComponent) {
	dur := fw.FlightDuration
	if dur < 0 {
		dur = 0
	}
	w.VarInt(dur)
	exps := fw.Explosions
	if len(exps) > MaxFireworkExplosions {
		exps = exps[:MaxFireworkExplosions]
	}
	w.VarInt(int32(len(exps)))
	for _, exp := range exps {
		EncodeFireworkExplosionComponent(w, exp)
	}
}

// DecodeFireworksComponent reads the protocol 775 payload of
// DataComponentFireworks (69).
func DecodeFireworksComponent(r *protocol.Reader) (FireworksComponent, error) {
	dur, err := r.VarInt()
	if err != nil {
		return FireworksComponent{}, err
	}
	if dur < 0 || dur > 255 {
		return FireworksComponent{}, fmt.Errorf("itemmeta: invalid firework flight duration %d", dur)
	}
	count, err := r.VarInt()
	if err != nil {
		return FireworksComponent{}, err
	}
	if count < 0 || int(count) > MaxFireworkExplosions {
		return FireworksComponent{}, fmt.Errorf("itemmeta: invalid firework explosion count %d", count)
	}
	exps := make([]FireworkExplosion, count)
	for i := int32(0); i < count; i++ {
		exp, err := DecodeFireworkExplosionComponent(r)
		if err != nil {
			return FireworksComponent{}, err
		}
		exps[i] = exp
	}
	return FireworksComponent{
		FlightDuration: dur,
		Explosions:     exps,
	}, nil
}

// EncodeSlotWithFireworkStar writes a protocol 775 ItemStack carrying a
// `minecraft:firework_explosion` (68) component.
func EncodeSlotWithFireworkStar(w *protocol.Writer, stack world.ItemStack, exp FireworkExplosion) {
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
	w.VarInt(DataComponentFireworkExplosion)
	EncodeFireworkExplosionComponent(w, exp)
}

// EncodeSlotWithFireworks writes a protocol 775 ItemStack carrying a
// `minecraft:fireworks` (69) component.
func EncodeSlotWithFireworks(w *protocol.Writer, stack world.ItemStack, fw FireworksComponent) {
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
	w.VarInt(DataComponentFireworks)
	EncodeFireworksComponent(w, fw)
}

// WriteFireworkExplosionNBT serializes a FireworkExplosion into an NBT Compound.
func WriteFireworkExplosionNBT(exp FireworkExplosion) *nbt.Compound {
	c := nbt.NewCompound()
	c.Set("shape", nbt.String(exp.Shape.String()))
	if len(exp.Colors) > 0 {
		cols := make([]int32, len(exp.Colors))
		copy(cols, exp.Colors)
		c.Set("colors", nbt.IntArray(cols))
	}
	if len(exp.FadeColors) > 0 {
		fades := make([]int32, len(exp.FadeColors))
		copy(fades, exp.FadeColors)
		c.Set("fade_colors", nbt.IntArray(fades))
	}
	if exp.HasTrail {
		c.Set("has_trail", nbt.Byte(1))
	}
	if exp.HasTwinkle {
		c.Set("has_twinkle", nbt.Byte(1))
	}
	return c
}

// ReadFireworkExplosionNBT deserializes a FireworkExplosion from an NBT Compound.
func ReadFireworkExplosionNBT(c *nbt.Compound) (FireworkExplosion, bool) {
	if c == nil {
		return FireworkExplosion{}, false
	}
	var exp FireworkExplosion
	if st, ok := c.Get("shape"); ok {
		if s, ok := st.(nbt.String); ok {
			if parsed, valid := ParseFireworkShape(string(s)); valid {
				exp.Shape = parsed
			}
		}
	}
	if ct, ok := c.Get("colors"); ok {
		if arr, ok := ct.(nbt.IntArray); ok {
			exp.Colors = append(exp.Colors, []int32(arr)...)
		}
	}
	if ft, ok := c.Get("fade_colors"); ok {
		if arr, ok := ft.(nbt.IntArray); ok {
			exp.FadeColors = append(exp.FadeColors, []int32(arr)...)
		}
	}
	if tr, ok := c.Get("has_trail"); ok {
		if b, ok := tr.(nbt.Byte); ok && b != 0 {
			exp.HasTrail = true
		}
	}
	if tw, ok := c.Get("has_twinkle"); ok {
		if b, ok := tw.(nbt.Byte); ok && b != 0 {
			exp.HasTwinkle = true
		}
	}
	return exp, true
}

// WriteFireworksNBT serializes a FireworksComponent into an NBT Compound.
func WriteFireworksNBT(fw FireworksComponent) *nbt.Compound {
	c := nbt.NewCompound()
	dur := fw.FlightDuration
	if dur <= 0 {
		dur = DefaultFireworkFlightDuration
	}
	c.Set("flight_duration", nbt.Byte(byte(dur)))
	elems := make([]nbt.Tag, 0, len(fw.Explosions))
	for _, exp := range fw.Explosions {
		elems = append(elems, WriteFireworkExplosionNBT(exp))
	}
	c.Set("explosions", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	return c
}

// ReadFireworksNBT deserializes a FireworksComponent from an NBT Compound.
func ReadFireworksNBT(c *nbt.Compound) (FireworksComponent, bool) {
	if c == nil {
		return FireworksComponent{}, false
	}
	fw := FireworksComponent{FlightDuration: DefaultFireworkFlightDuration}
	if dt, ok := c.Get("flight_duration"); ok {
		switch v := dt.(type) {
		case nbt.Byte:
			fw.FlightDuration = int32(v)
		case nbt.Int:
			fw.FlightDuration = int32(v)
		}
	}
	if et, ok := c.Get("explosions"); ok {
		if list, ok := et.(nbt.List); ok {
			for _, elem := range list.Elems {
				if len(fw.Explosions) >= MaxFireworkExplosions {
					break
				}
				if ec, ok := elem.(*nbt.Compound); ok {
					if exp, valid := ReadFireworkExplosionNBT(ec); valid {
						fw.Explosions = append(fw.Explosions, exp)
					}
				}
			}
		}
	}
	return fw, true
}
