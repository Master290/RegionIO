package persistence

import (
	"errors"

	"regionio/internal/nbt"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// --- Bell Block Entity ---

// BellBlockEntityID is the canonical block entity ID for minecraft:bell.
const BellBlockEntityID = "minecraft:bell"

// BellBlockEntity tracks the runtime and persisted state of a `minecraft:bell`
// block entity (Minecraft 26.1.2 `BellBlockEntity`).
type BellBlockEntity struct {
	Dimension         string
	X, Y, Z           int
	LastRingTimestamp int64
	Ticks             int
	Shaking           bool
	ClickDirection    string
	Resonating        bool
	ResonationTicks   int
}

// Clone returns a copy of the BellBlockEntity.
func (be *BellBlockEntity) Clone() *BellBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	return &cp
}

// ToNBT serializes the BellBlockEntity into a chunk `block_entities` NBT compound.
func (be *BellBlockEntity) ToNBT() *nbt.Compound {
	if be == nil {
		return nil
	}
	c := nbt.NewCompound()
	c.Set("id", nbt.String(BellBlockEntityID))
	c.Set("x", nbt.Int(int32(be.X)))
	c.Set("y", nbt.Int(int32(be.Y)))
	c.Set("z", nbt.Int(int32(be.Z)))
	return c
}

// BellBlockEntityFromNBT decodes a `minecraft:bell` block entity from a chunk
// `block_entities` NBT compound.
func BellBlockEntityFromNBT(comp *nbt.Compound) (*BellBlockEntity, error) {
	if comp == nil {
		return nil, errors.New("server: nil bell block entity NBT")
	}
	idTag, ok := comp.Get("id")
	if !ok {
		return nil, errors.New("server: bell block entity missing id")
	}
	idStr, ok := idTag.(nbt.String)
	if !ok || CanonicalResourceName(string(idStr)) != BellBlockEntityID {
		return nil, errors.New("server: not a minecraft:bell block entity")
	}
	xTag, okX := comp.Get("x")
	yTag, okY := comp.Get("y")
	zTag, okZ := comp.Get("z")
	if !okX || !okY || !okZ {
		return nil, errors.New("server: bell block entity missing coordinates")
	}
	xi, okX := xTag.(nbt.Int)
	yi, okY := yTag.(nbt.Int)
	zi, okZ := zTag.(nbt.Int)
	if !okX || !okY || !okZ {
		return nil, errors.New("server: bell block entity invalid coordinate tags")
	}
	return &BellBlockEntity{
		Dimension: world.DimensionOverworld,
		X:         int(xi),
		Y:         int(yi),
		Z:         int(zi),
	}, nil
}

// --- Campfire Block Entity ---

const (
	CampfireSlotCount       = 4
	CampfireDefaultCookTime = recipes.DefaultCampfireCookTime // 600 game ticks (30 seconds)
)

// IsCampfireBlockID reports whether id is minecraft:campfire or minecraft:soul_campfire.
func IsCampfireBlockID(id string) bool {
	if id == "minecraft:campfire" || id == "minecraft:soul_campfire" {
		return true
	}
	switch CanonicalResourceName(id) {
	case "minecraft:campfire", "minecraft:soul_campfire":
		return true
	default:
		return false
	}
}

// CampfireBlockEntity represents the persistent and runtime state of a
// minecraft:campfire or minecraft:soul_campfire block entity.
type CampfireBlockEntity struct {
	ID              string // "minecraft:campfire" or "minecraft:soul_campfire"
	Dimension       string
	X, Y, Z         int
	Items           [CampfireSlotCount]world.ItemStack
	SlotComponents  [CampfireSlotCount]*nbt.Compound
	CookingProgress [CampfireSlotCount]int16 // NBT "CookingTimes" (4 ints)
	CookingTime     [CampfireSlotCount]int16 // NBT "CookingTotalTimes" (4 ints)
	ComponentsTag   *nbt.Compound
}

// Clone returns a copy of be.
func (be CampfireBlockEntity) Clone() CampfireBlockEntity {
	cp := be
	for i := 0; i < CampfireSlotCount; i++ {
		cp.SlotComponents[i] = world.CloneNBTCompound(be.SlotComponents[i])
	}
	cp.ComponentsTag = world.CloneNBTCompound(be.ComponentsTag)
	return cp
}

// EncodeCampfireBlockEntityNBT serializes a CampfireBlockEntity into its
// vanilla 26.1.2 block entity NBT compound (`Items`, `CookingTimes`, `CookingTotalTimes`).
func EncodeCampfireBlockEntityNBT(be CampfireBlockEntity) *nbt.Compound {
	id := CanonicalResourceName(be.ID)
	if !IsCampfireBlockID(id) {
		id = "minecraft:campfire"
	}
	c := nbt.NewCompound().
		Set("id", nbt.String(id)).
		Set("x", nbt.Int(int32(be.X))).
		Set("y", nbt.Int(int32(be.Y))).
		Set("z", nbt.Int(int32(be.Z))).
		Set("keepPacked", nbt.Byte(0))

	if be.ComponentsTag != nil && be.ComponentsTag.Len() > 0 {
		c.Set("components", world.CloneNBTCompound(be.ComponentsTag))
	}

	items := nbt.List{ElemID: nbt.TagCompound}
	for slot := 0; slot < CampfireSlotCount; slot++ {
		st := be.Items[slot]
		if st.IsEmpty() {
			continue
		}
		itemName := st.ResolvedID()
		if itemName == "" || itemName == "minecraft:air" {
			continue
		}
		entry := nbt.NewCompound().
			Set("Slot", nbt.Byte(int8(slot))).
			Set("id", nbt.String(itemName)).
			Set("count", nbt.Int(st.Count))
		if be.SlotComponents[slot] != nil && be.SlotComponents[slot].Len() > 0 {
			entry.Set("components", world.CloneNBTCompound(be.SlotComponents[slot]))
		}
		items.Elems = append(items.Elems, entry)
	}
	c.Set("Items", items)

	cookingTimes := make(nbt.IntArray, CampfireSlotCount)
	cookingTotalTimes := make(nbt.IntArray, CampfireSlotCount)
	for i := 0; i < CampfireSlotCount; i++ {
		cookingTimes[i] = int32(be.CookingProgress[i])
		cookingTotalTimes[i] = int32(be.CookingTime[i])
	}
	c.Set("CookingTimes", cookingTimes)
	c.Set("CookingTotalTimes", cookingTotalTimes)
	return c
}

// DecodeCampfireBlockEntityNBT decodes a vanilla 26.1.2 campfire block entity
// NBT compound (`minecraft:campfire` or `minecraft:soul_campfire`).
func DecodeCampfireBlockEntityNBT(c *nbt.Compound) (CampfireBlockEntity, bool) {
	if c == nil {
		return CampfireBlockEntity{}, false
	}
	idTag, ok := c.Get("id")
	if !ok {
		return CampfireBlockEntity{}, false
	}
	idStr, ok := idTag.(nbt.String)
	if !ok || !IsCampfireBlockID(string(idStr)) {
		return CampfireBlockEntity{}, false
	}
	dim := world.DimensionOverworld
	if ds, ok := StringTag(c, "Dimension"); ok && ds != "" {
		dim = NormalizeDimension(ds)
	} else if ds, ok := StringTag(c, "dimension"); ok && ds != "" {
		dim = NormalizeDimension(ds)
	}
	x, _ := IntTag(c, "x")
	y, _ := IntTag(c, "y")
	z, _ := IntTag(c, "z")
	be := CampfireBlockEntity{
		ID:        CanonicalResourceName(string(idStr)),
		Dimension: dim,
		X:         int(x),
		Y:         int(y),
		Z:         int(z),
	}
	if compTag, ok := CompoundTag(c, "components"); ok && compTag != nil {
		be.ComponentsTag = world.CloneNBTCompound(compTag)
	}

	if list, ok := ListTag(c, "Items"); ok && list.ElemID == nbt.TagCompound {
		for _, elem := range list.Elems {
			ic, ok := elem.(*nbt.Compound)
			if !ok {
				continue
			}
			var slot int
			if sbTag, ok := ic.Get("Slot"); ok {
				if sb, ok := sbTag.(nbt.Byte); ok {
					slot = int(uint8(sb))
				} else {
					si, _ := IntTag(ic, "Slot")
					slot = int(si)
				}
			} else {
				continue
			}
			if slot < 0 || slot >= CampfireSlotCount {
				continue
			}
			itemIDStr, _ := StringTag(ic, "id")
			count, _ := IntTag(ic, "count")
			if count <= 0 {
				count, _ = IntTag(ic, "Count")
			}
			if count <= 0 || itemIDStr == "" || itemIDStr == "minecraft:air" {
				continue
			}
			be.Items[slot] = world.NewNamedItemStack(itemIDStr, count)
			if slotComp, ok := CompoundTag(ic, "components"); ok && slotComp != nil {
				be.SlotComponents[slot] = world.CloneNBTCompound(slotComp)
			}
		}
	}

	if ctTag, ok := c.Get("CookingTimes"); ok {
		if arr, ok := ctTag.(nbt.IntArray); ok {
			for i := 0; i < len(arr) && i < CampfireSlotCount; i++ {
				be.CookingProgress[i] = int16(arr[i])
			}
		}
	}
	if cttTag, ok := c.Get("CookingTotalTimes"); ok {
		if arr, ok := cttTag.(nbt.IntArray); ok {
			for i := 0; i < len(arr) && i < CampfireSlotCount; i++ {
				be.CookingTime[i] = int16(arr[i])
			}
		}
	}
	for i := 0; i < CampfireSlotCount; i++ {
		if !be.Items[i].IsEmpty() && be.CookingTime[i] <= 0 {
			be.CookingTime[i] = CampfireDefaultCookTime
		}
	}
	return be, true
}

// --- Conduit Block Entity ---

const (
	ConduitMinActivationBlocks = 16
	ConduitFullFrameBlocks     = 42
)

// ConduitEffectRadius returns the Conduit Power application radius in blocks
// for a given prismarine/sea_lantern frame count (16..42 -> 32..96 blocks).
func ConduitEffectRadius(frameCount int) float64 {
	if frameCount < ConduitMinActivationBlocks {
		return 0
	}
	steps := frameCount / 7
	if steps > 6 {
		steps = 6
	}
	return float64(steps * 16)
}

// ConduitBlockEntity represents the server-side state of a minecraft:conduit block entity.
type ConduitBlockEntity struct {
	ID             string // "minecraft:conduit"
	Dimension      string // e.g. "minecraft:overworld"
	X, Y, Z        int
	Active         bool     // True when surrounded by 3x3x3 water and FrameCount >= 16
	Hunting        bool     // True when Active and FrameCount >= 42
	FrameCount     int      // Number of valid prismarine/sea_lantern blocks in the 3 rings (0..42)
	TargetEntityID int32    // Runtime entity ID of the currently hunted hostile mob (0 if none)
	TargetUUID     [16]byte // Persisted target UUID (matching vanilla "Target" tag)
	HasTarget      bool
	TickCounter    int
}

// Clone returns a copy of c.
func (c ConduitBlockEntity) Clone() ConduitBlockEntity {
	cp := c
	if cp.Dimension == "" {
		cp.Dimension = world.DimensionOverworld
	}
	if cp.ID == "" {
		cp.ID = "minecraft:conduit"
	}
	return cp
}

// IsActive reports whether the conduit is active (water-surrounded and FrameCount >= 16).
func (c ConduitBlockEntity) IsActive() bool {
	return c.Active && c.FrameCount >= ConduitMinActivationBlocks
}

// IsHunting reports whether the conduit has a complete 42-block frame and can
// attack nearby hostile mobs in water or rain.
func (c ConduitBlockEntity) IsHunting() bool {
	return c.IsActive() && (c.Hunting || c.FrameCount >= ConduitFullFrameBlocks)
}

// EffectRadius returns the Conduit Power application radius in blocks, or 0 when inactive.
func (c ConduitBlockEntity) EffectRadius() float64 {
	if !c.IsActive() {
		return 0
	}
	return ConduitEffectRadius(c.FrameCount)
}

// ToUpdateTagNBT returns the vanilla 26.1.2 ConduitBlockEntity.getUpdateTag payload
// (saveCustomOnly: Target IntArray[4] when present, empty otherwise).
func (c ConduitBlockEntity) ToUpdateTagNBT() *nbt.Compound {
	comp := nbt.NewCompound()
	if c.HasTarget {
		comp.Set("Target", UUIDToNBTIntArray(c.TargetUUID))
	}
	return comp
}

// EncodeConduitBlockEntityNBT serializes c into an exact vanilla 26.1.2
// block_entities NBT compound (`id: "minecraft:conduit"`, `x`, `y`, `z`,
// `keepPacked`, plus optional `Target`).
func EncodeConduitBlockEntityNBT(c ConduitBlockEntity) *nbt.Compound {
	comp := nbt.NewCompound().
		Set("id", nbt.String("minecraft:conduit")).
		Set("x", nbt.Int(int32(c.X))).
		Set("y", nbt.Int(int32(c.Y))).
		Set("z", nbt.Int(int32(c.Z))).
		Set("keepPacked", nbt.Byte(0))
	if c.HasTarget {
		comp.Set("Target", UUIDToNBTIntArray(c.TargetUUID))
	}
	return comp
}

// ToNBT is a convenience method returning EncodeConduitBlockEntityNBT(c).
func (c ConduitBlockEntity) ToNBT() *nbt.Compound {
	return EncodeConduitBlockEntityNBT(c)
}

// DecodeConduitBlockEntityNBT parses a ConduitBlockEntity from an NBT compound.
func DecodeConduitBlockEntityNBT(comp *nbt.Compound) (ConduitBlockEntity, bool) {
	if comp == nil {
		return ConduitBlockEntity{}, false
	}
	c := ConduitBlockEntity{
		ID:        "minecraft:conduit",
		Dimension: world.DimensionOverworld,
	}
	if s, ok := StringTag(comp, "id"); ok && s != "" {
		if CanonicalResourceName(s) != "minecraft:conduit" {
			return ConduitBlockEntity{}, false
		}
		c.ID = "minecraft:conduit"
	}
	if s, ok := StringTag(comp, "Dimension"); ok && s != "" {
		c.Dimension = world.NormalizeDimension(s)
	}
	if v, ok := comp.Get("x"); ok {
		if iv, ok := v.(nbt.Int); ok {
			c.X = int(iv)
		}
	}
	if v, ok := comp.Get("y"); ok {
		if iv, ok := v.(nbt.Int); ok {
			c.Y = int(iv)
		}
	}
	if v, ok := comp.Get("z"); ok {
		if iv, ok := v.(nbt.Int); ok {
			c.Z = int(iv)
		}
	}
	if bv, ok := ByteTag(comp, "Active"); ok {
		c.Active = bv != 0
	}
	if bv, ok := ByteTag(comp, "Hunting"); ok {
		c.Hunting = bv != 0
	}
	if v, ok := comp.Get("FrameCount"); ok {
		if iv, ok := v.(nbt.Int); ok {
			fc := int(iv)
			if fc < 0 {
				fc = 0
			} else if fc > ConduitFullFrameBlocks {
				fc = ConduitFullFrameBlocks
			}
			c.FrameCount = fc
		}
	}
	if v, ok := comp.Get("Target"); ok {
		if arr, ok := v.(nbt.IntArray); ok {
			if u, valid := UUIDFromNBTIntArray(arr); valid {
				c.TargetUUID = u
				c.HasTarget = true
			}
		}
	}
	if v, ok := comp.Get("TargetEntityID"); ok {
		if iv, ok := v.(nbt.Int); ok && iv > 0 {
			c.TargetEntityID = int32(iv)
			c.HasTarget = true
		}
	}
	if v, ok := comp.Get("TickCounter"); ok {
		if iv, ok := v.(nbt.Int); ok && iv >= 0 {
			c.TickCounter = int(iv)
		}
	}
	return c, true
}

// ConduitFromNBT parses a *ConduitBlockEntity from an NBT compound.
func ConduitFromNBT(comp *nbt.Compound) (*ConduitBlockEntity, bool) {
	c, ok := DecodeConduitBlockEntityNBT(comp)
	if !ok {
		return nil, false
	}
	return &c, true
}

// --- Copper Golem Statue Block Entity ---

// CopperGolemStatueBlockEntity stores persistent block-entity metadata for a
// `minecraft:*copper_golem_statue` block (pose, oxidation stage, waxed flag,
// optional CustomName, and original golem EntityUUID).
type CopperGolemStatueBlockEntity struct {
	Dimension  string
	X, Y, Z    int
	Pose       string
	Stage      world.CopperOxidationStage
	Waxed      bool
	CustomName string
	EntityUUID [16]byte
	HasUUID    bool
}

// Clone returns a copy of b.
func (b *CopperGolemStatueBlockEntity) Clone() *CopperGolemStatueBlockEntity {
	if b == nil {
		return nil
	}
	cp := *b
	if cp.Dimension == "" {
		cp.Dimension = world.DimensionOverworld
	}
	if cp.Pose == "" {
		cp.Pose = "standing"
	}
	return &cp
}

// EncodeCopperGolemStatueBlockEntityNBT serializes a CopperGolemStatueBlockEntity to NBT.
func EncodeCopperGolemStatueBlockEntityNBT(b *CopperGolemStatueBlockEntity) *nbt.Compound {
	if b == nil {
		return nbt.NewCompound()
	}
	dim := b.Dimension
	if dim == "" {
		dim = world.DimensionOverworld
	}
	pose := b.Pose
	if pose == "" {
		pose = "standing"
	}
	comp := nbt.NewCompound().
		Set("id", nbt.String("minecraft:copper_golem_statue")).
		Set("Dimension", nbt.String(world.NormalizeDimension(dim))).
		Set("x", nbt.Int(int32(b.X))).
		Set("y", nbt.Int(int32(b.Y))).
		Set("z", nbt.Int(int32(b.Z))).
		Set("Pose", nbt.String(pose)).
		Set("Stage", nbt.Int(int32(b.Stage))).
		Set("Waxed", BoolByte(b.Waxed))
	if b.CustomName != "" {
		comp.Set("CustomName", nbt.String(b.CustomName))
	}
	if b.HasUUID {
		comp.Set("EntityUUID", UUIDToNBTIntArray(b.EntityUUID))
	}
	return comp
}

// DecodeCopperGolemStatueBlockEntityNBT parses a CopperGolemStatueBlockEntity from NBT.
func DecodeCopperGolemStatueBlockEntityNBT(comp *nbt.Compound) (*CopperGolemStatueBlockEntity, bool) {
	if comp == nil {
		return nil, false
	}
	if idStr, ok := StringTag(comp, "id"); ok && idStr != "" {
		if CanonicalResourceName(idStr) != "minecraft:copper_golem_statue" {
			return nil, false
		}
	}
	dim, _ := StringTag(comp, "Dimension")
	if dim == "" {
		dim, _ = StringTag(comp, "dimension")
	}
	if dim == "" {
		dim = world.DimensionOverworld
	}
	x, _ := IntTag(comp, "x")
	y, _ := IntTag(comp, "y")
	z, _ := IntTag(comp, "z")
	pose, _ := StringTag(comp, "Pose")
	if pose == "" {
		pose = "standing"
	}
	stageInt, _ := IntTag(comp, "Stage")
	waxedByte, _ := ByteTag(comp, "Waxed")
	customName, _ := StringTag(comp, "CustomName")
	b := &CopperGolemStatueBlockEntity{
		Dimension:  world.NormalizeDimension(dim),
		X:          int(x),
		Y:          int(y),
		Z:          int(z),
		Pose:       pose,
		Stage:      world.CopperOxidationStage(stageInt),
		Waxed:      waxedByte != 0,
		CustomName: customName,
	}
	if rawUUID, ok := comp.Get("EntityUUID"); ok {
		if arr, ok := rawUUID.(nbt.IntArray); ok {
			if u, valid := UUIDFromNBTIntArray(arr); valid {
				b.EntityUUID = u
				b.HasUUID = true
			}
		}
	}
	return b, true
}

// --- Beehive Block Entity ---

const (
	BeeMobType                            = "minecraft:bee"
	DefaultBeeMaxHealth           float32 = 10.0
	BeeMaxHiveOccupants                   = 3
	BeeMinOccupationTicksNectar           = 2400
	BeeMinOccupationTicksNoNectar         = 600
)

// BeehiveOccupant represents a single bee stored inside a `minecraft:beehive` or `minecraft:bee_nest`.
type BeehiveOccupant struct {
	TypeName           string        `json:"id"`
	TicksInHive        int           `json:"ticks_in_hive"`
	MinOccupationTicks int           `json:"min_occupation_ticks"`
	HasNectar          bool          `json:"has_nectar"`
	Health             float32       `json:"health,omitempty"`
	IsBaby             bool          `json:"is_baby,omitempty"`
	AgeTicks           int           `json:"age_ticks,omitempty"`
	CustomName         string        `json:"custom_name,omitempty"`
	EntityData         *nbt.Compound `json:"-"`
}

// BeehiveBlockEntity stores the server-side block entity state for a `minecraft:beehive` or `minecraft:bee_nest`.
type BeehiveBlockEntity struct {
	Dimension     string
	X, Y, Z       int
	BlockName     string
	Occupants     []BeehiveOccupant
	FlowerPos     *[3]int
	ComponentsTag *nbt.Compound
}

// IsBeehiveBlockEntityID reports whether id is `minecraft:beehive`.
func IsBeehiveBlockEntityID(id string) bool {
	return CanonicalResourceName(id) == "minecraft:beehive"
}

// vanillaIgnoredBeeEntityTags mirrors BeehiveBlockEntity.IGNORED_BEE_TAGS in
// Minecraft 26.1.2 (26 transient entity tags stripped when storing a bee inside
// a beehive's `entity_data` TypedEntityData).
var vanillaIgnoredBeeEntityTags = map[string]bool{
	"Air":                        true,
	"drop_chances":               true,
	"equipment":                  true,
	"Brain":                      true,
	"CanPickUpLoot":              true,
	"DeathTime":                  true,
	"fall_distance":              true,
	"FallFlying":                 true,
	"Fire":                       true,
	"HurtByTimestamp":            true,
	"HurtTime":                   true,
	"LeftHanded":                 true,
	"Motion":                     true,
	"NoGravity":                  true,
	"OnGround":                   true,
	"PortalCooldown":             true,
	"Pos":                        true,
	"Rotation":                   true,
	"sleeping_pos":               true,
	"CannotEnterHiveTicks":       true,
	"TicksSincePollination":      true,
	"CropsGrownSincePollination": true,
	"hive_pos":                   true,
	"Passengers":                 true,
	"leash":                      true,
	"UUID":                       true,
}

// CloneBeeEntityDataFiltered clones src while stripping the 26 transient vanilla
// BeehiveBlockEntity.IGNORED_BEE_TAGS keys.
func CloneBeeEntityDataFiltered(src *nbt.Compound) *nbt.Compound {
	dst := nbt.NewCompound()
	if src == nil {
		return dst
	}
	for _, k := range src.Keys() {
		if vanillaIgnoredBeeEntityTags[k] {
			continue
		}
		if v, ok := src.Get(k); ok && v != nil {
			dst.Set(k, world.CloneNBTTag(v))
		}
	}
	return dst
}

// EncodeBeeOccupantEntityData builds the filtered `entity_data` compound for a beehive occupant.
func EncodeBeeOccupantEntityData(occ BeehiveOccupant) *nbt.Compound {
	var ed *nbt.Compound
	if occ.EntityData != nil {
		ed = CloneBeeEntityDataFiltered(occ.EntityData)
	} else {
		ed = nbt.NewCompound()
	}
	typeName := occ.TypeName
	if typeName == "" {
		typeName = BeeMobType
	}
	ed.Set("id", nbt.String(CanonicalResourceName(typeName)))

	if occ.EntityData == nil {
		if occ.HasNectar {
			ed.Set("HasNectar", nbt.Byte(1))
		}
		if occ.Health > 0 && occ.Health != DefaultBeeMaxHealth {
			ed.Set("Health", nbt.Float(occ.Health))
		}
		if occ.IsBaby || occ.AgeTicks != 0 {
			age := occ.AgeTicks
			if occ.IsBaby && age >= 0 {
				age = -24000
			}
			ed.Set("Age", nbt.Int(int32(age)))
		}
		if occ.CustomName != "" {
			ed.Set("CustomName", nbt.String(occ.CustomName))
		}
	} else {
		if occ.HasNectar {
			ed.Set("HasNectar", nbt.Byte(1))
		} else if _, hasKey := ed.Get("HasNectar"); hasKey {
			ed.Set("HasNectar", nbt.Byte(0))
		}
		if occ.CustomName != "" {
			if _, hasCN := ed.Get("CustomName"); !hasCN {
				ed.Set("CustomName", nbt.String(occ.CustomName))
			}
		}
	}
	return ed
}

// EncodeBeehiveBlockEntityNBT encodes a `BeehiveBlockEntity` into an exact
// vanilla 26.1.2 `minecraft:beehive` block entity NBT compound.
func EncodeBeehiveBlockEntityNBT(be *BeehiveBlockEntity) *nbt.Compound {
	if be == nil {
		return nil
	}
	c := nbt.NewCompound()
	c.Set("id", nbt.String("minecraft:beehive"))
	c.Set("x", nbt.Int(int32(be.X)))
	c.Set("y", nbt.Int(int32(be.Y)))
	c.Set("z", nbt.Int(int32(be.Z)))
	c.Set("keepPacked", nbt.Byte(0))
	if be.FlowerPos != nil {
		c.Set("flower_pos", nbt.IntArray{int32(be.FlowerPos[0]), int32(be.FlowerPos[1]), int32(be.FlowerPos[2])})
	}
	beeTags := make([]nbt.Tag, 0, len(be.Occupants))
	for _, occ := range be.Occupants {
		bc := nbt.NewCompound()
		bc.Set("entity_data", EncodeBeeOccupantEntityData(occ))
		bc.Set("ticks_in_hive", nbt.Int(int32(occ.TicksInHive)))
		minTicks := occ.MinOccupationTicks
		if minTicks <= 0 {
			if occ.HasNectar {
				minTicks = BeeMinOccupationTicksNectar
			} else {
				minTicks = BeeMinOccupationTicksNoNectar
			}
		}
		bc.Set("min_ticks_in_hive", nbt.Int(int32(minTicks)))
		beeTags = append(beeTags, bc)
	}
	elemID := byte(nbt.TagEnd)
	if len(beeTags) > 0 {
		elemID = nbt.TagCompound
	}
	c.Set("bees", nbt.List{ElemID: elemID, Elems: beeTags})
	if be.ComponentsTag != nil && be.ComponentsTag.Len() > 0 {
		c.Set("components", world.CloneNBTCompound(be.ComponentsTag))
	}
	return c
}

// DecodeBeehiveBlockEntityNBT decodes a `BeehiveBlockEntity` from a vanilla
// 26.1.2 `minecraft:beehive` NBT compound.
func DecodeBeehiveBlockEntityNBT(dimension string, comp *nbt.Compound) (*BeehiveBlockEntity, bool) {
	if comp == nil {
		return nil, false
	}
	idStr, ok := StringTag(comp, "id")
	if !ok || CanonicalResourceName(idStr) != "minecraft:beehive" {
		return nil, false
	}
	xTag, okX := comp.Get("x")
	yTag, okY := comp.Get("y")
	zTag, okZ := comp.Get("z")
	xi, okX := xTag.(nbt.Int)
	yi, okY := yTag.(nbt.Int)
	zi, okZ := zTag.(nbt.Int)
	if !okX || !okY || !okZ {
		return nil, false
	}
	be := &BeehiveBlockEntity{
		Dimension: world.NormalizeDimension(dimension),
		X:         int(xi),
		Y:         int(yi),
		Z:         int(zi),
		BlockName: "minecraft:beehive",
	}
	if bnStr, ok := StringTag(comp, "block_name"); ok && bnStr != "" {
		be.BlockName = CanonicalResourceName(bnStr)
	}
	if fpTag, ok := comp.Get("flower_pos"); ok {
		if arr, ok := fpTag.(nbt.IntArray); ok && len(arr) == 3 {
			fp := [3]int{int(arr[0]), int(arr[1]), int(arr[2])}
			be.FlowerPos = &fp
		}
	}
	if cc, isComp := CompoundTag(comp, "components"); isComp && cc != nil && cc.Len() > 0 {
		be.ComponentsTag = world.CloneNBTCompound(cc)
	}
	if list, ok := ListTag(comp, "bees"); ok {
		for _, elem := range list.Elems {
			bc, ok := elem.(*nbt.Compound)
			if !ok || bc == nil || len(be.Occupants) >= BeeMaxHiveOccupants {
				continue
			}
			occ := BeehiveOccupant{
				TypeName:           BeeMobType,
				MinOccupationTicks: BeeMinOccupationTicksNoNectar,
				Health:             DefaultBeeMaxHealth,
			}
			if tTag, ok := bc.Get("ticks_in_hive"); ok {
				if ti, ok := tTag.(nbt.Int); ok {
					occ.TicksInHive = int(ti)
				}
			}
			if mTag, ok := bc.Get("min_ticks_in_hive"); ok {
				if mi, ok := mTag.(nbt.Int); ok && mi > 0 {
					occ.MinOccupationTicks = int(mi)
				}
			} else if mLegacy, ok := bc.Get("min_occupation_ticks"); ok {
				if mi, ok := mLegacy.(nbt.Int); ok && mi > 0 {
					occ.MinOccupationTicks = int(mi)
				}
			}
			if edComp, isComp := CompoundTag(bc, "entity_data"); isComp && edComp != nil {
				occ.EntityData = CloneBeeEntityDataFiltered(edComp)
				if idVal, ok := StringTag(edComp, "id"); ok && idVal != "" {
					occ.TypeName = CanonicalResourceName(idVal)
				}
				if nb, ok := ByteTag(edComp, "HasNectar"); ok && nb != 0 {
					occ.HasNectar = true
				}
				if hTag, ok := edComp.Get("Health"); ok {
					switch hv := hTag.(type) {
					case nbt.Float:
						if hv > 0 {
							occ.Health = float32(hv)
						}
					case nbt.Double:
						if hv > 0 {
							occ.Health = float32(hv)
						}
					}
				}
				if aTag, ok := edComp.Get("Age"); ok {
					if ai, ok := aTag.(nbt.Int); ok {
						occ.AgeTicks = int(ai)
						if ai < 0 {
							occ.IsBaby = true
						}
					}
				}
				if cnTag, ok := edComp.Get("CustomName"); ok && cnTag != nil {
					occ.CustomName = world.ExtractCustomNameFromNBTTag(cnTag)
				}
			} else {
				if idVal, ok := StringTag(bc, "id"); ok && idVal != "" {
					occ.TypeName = CanonicalResourceName(idVal)
				}
				if nb, ok := ByteTag(bc, "has_nectar"); ok && nb != 0 {
					occ.HasNectar = true
				}
				if bb, ok := ByteTag(bc, "is_baby"); ok && bb != 0 {
					occ.IsBaby = true
				}
				if aTag, ok := bc.Get("age_ticks"); ok {
					if ai, ok := aTag.(nbt.Int); ok {
						occ.AgeTicks = int(ai)
					}
				}
				if hTag, ok := bc.Get("health"); ok {
					if hf, ok := hTag.(nbt.Float); ok && hf > 0 {
						occ.Health = float32(hf)
					}
				}
				if cnTag, ok := bc.Get("CustomName"); ok && cnTag != nil {
					occ.CustomName = world.ExtractCustomNameFromNBTTag(cnTag)
				}
			}
			be.Occupants = append(be.Occupants, occ)
		}
	}
	return be, true
}
