package world

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

// Player inventory container layout constants (container ID 0).
const (
	PlayerInventorySlots  = 46
	PlayerEnderChestSlots = 27
	HotbarSlotCount       = 9
	HotbarContainerOffset = 36

	DefaultPlayerHealth     float32 = 20.0
	DefaultPlayerFoodLevel  int32   = 20
	DefaultPlayerSaturation float32 = 5.0
)

// ItemStack represents one inventory slot's item and stack size.
type ItemStack struct {
	ItemID int32  // Network item ID (> 0 when resolved)
	ID     string // Canonical item resource identifier (e.g. "minecraft:stone")
	Count  int32  // Stack count (<= 0 means empty)
}

// NewItemStack constructs an ItemStack from a network item ID and count.
func NewItemStack(itemID int32, count int32) ItemStack {
	if itemID < 0 || count <= 0 {
		return ItemStack{}
	}
	return ItemStack{
		ItemID: itemID,
		ID:     ItemIDToName(itemID),
		Count:  count,
	}
}

// NewNamedItemStack constructs an ItemStack from an item identifier and count.
func NewNamedItemStack(id string, count int32) ItemStack {
	id = normalizeItemName(id)
	if count <= 0 || id == "" || id == "minecraft:air" {
		return ItemStack{}
	}
	itemID, ok := ItemNameToID(id)
	if !ok {
		itemID = -1
	}
	return ItemStack{
		ItemID: itemID,
		ID:     id,
		Count:  count,
	}
}

// IsEmpty reports whether the stack holds no items.
func (s ItemStack) IsEmpty() bool {
	if s.Count <= 0 {
		return true
	}
	if s.ItemID < 0 && (s.ID == "" || s.ID == "minecraft:air") {
		return true
	}
	if s.ItemID == 0 && (s.ID == "" || s.ID == "minecraft:air") {
		return true
	}
	return false
}

// ResolvedID returns the canonical resource name for this stack.
func (s ItemStack) ResolvedID() string {
	if s.IsEmpty() {
		return "minecraft:air"
	}
	if s.ID != "" && s.ID != "minecraft:air" {
		return normalizeItemName(s.ID)
	}
	return ItemIDToName(s.ItemID)
}

// ResolvedItemID returns the network item ID for this stack, or -1 if empty/unknown.
func (s ItemStack) ResolvedItemID() int32 {
	if s.IsEmpty() {
		return -1
	}
	if s.ItemID > 0 {
		return s.ItemID
	}
	if s.ID != "" {
		if id, ok := ItemNameToID(s.ID); ok {
			return id
		}
	}
	return s.ItemID
}

var (
	itemTableOnce sync.Once
	itemTableMu   sync.RWMutex
	itemIDToName  map[int32]string
	itemNameToID  map[string]int32
)

func buildItemTable() {
	stateByIDOnce.Do(buildStateTable)
	itemIDToName = make(map[int32]string, len(itemToBlock)+1)
	itemNameToID = make(map[string]int32, len(itemToBlock)+1)
	itemIDToName[0] = "minecraft:air"
	itemNameToID["minecraft:air"] = 0

	for itemID, blockState := range itemToBlock {
		st, ok := stateByID(blockState)
		if !ok || st.Name == "" {
			continue
		}
		itemIDToName[itemID] = st.Name
		if prev, exists := itemNameToID[st.Name]; !exists || itemID < prev {
			itemNameToID[st.Name] = itemID
		}
	}
}

// RegisterItems merges a map of canonical item names to network IDs into the
// item lookup table so non-block items (sticks, tools, ingots, food, etc.)
// resolve to their protocol item IDs.
func RegisterItems(items map[string]int32) {
	itemTableOnce.Do(buildItemTable)
	itemTableMu.Lock()
	defer itemTableMu.Unlock()
	for rawName, id := range items {
		name := normalizeItemName(rawName)
		if name == "" || id < 0 {
			continue
		}
		itemIDToName[id] = name
		itemNameToID[name] = id
	}
}

func normalizeItemName(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		return ""
	}
	if !strings.Contains(name, ":") {
		return "minecraft:" + name
	}
	return name
}

// ItemIDToName converts a network item ID into its resource location string.
func ItemIDToName(itemID int32) string {
	if itemID <= 0 {
		return "minecraft:air"
	}
	itemTableOnce.Do(buildItemTable)
	itemTableMu.RLock()
	name, ok := itemIDToName[itemID]
	itemTableMu.RUnlock()
	if ok {
		return name
	}
	return fmt.Sprintf("minecraft:item_%d", itemID)
}

// ItemNameByID is an alias for ItemIDToName.
func ItemNameByID(itemID int32) string {
	return ItemIDToName(itemID)
}

// ItemNameToID resolves an item resource location string to its network item ID.
func ItemNameToID(name string) (int32, bool) {
	name = normalizeItemName(name)
	if name == "" || name == "minecraft:air" {
		return 0, false
	}
	itemTableOnce.Do(buildItemTable)
	itemTableMu.RLock()
	id, ok := itemNameToID[name]
	itemTableMu.RUnlock()
	if ok {
		return id, true
	}
	if strings.HasPrefix(name, "minecraft:item_") {
		raw := strings.TrimPrefix(name, "minecraft:item_")
		if parsed, err := strconv.ParseInt(raw, 10, 32); err == nil && parsed > 0 {
			return int32(parsed), true
		}
	}
	return -1, false
}

// PlayerAbilities represents the vanilla player `abilities` NBT compound and
// protocol abilities flags/speeds.
type PlayerAbilities struct {
	Invulnerable bool
	Flying       bool
	MayFly       bool
	Instabuild   bool
	MayBuild     bool
	FlySpeed     float32
	WalkSpeed    float32
}

// DefaultPlayerAbilities returns the default vanilla PlayerAbilities for gameMode
// (0=Survival, 1=Creative, 2=Adventure, 3=Spectator).
func DefaultPlayerAbilities(gameMode uint8) PlayerAbilities {
	switch gameMode {
	case 1: // Creative
		return PlayerAbilities{
			Invulnerable: true,
			Flying:       false,
			MayFly:       true,
			Instabuild:   true,
			MayBuild:     true,
			FlySpeed:     0.05,
			WalkSpeed:    0.1,
		}
	case 2: // Adventure
		return PlayerAbilities{
			Invulnerable: false,
			Flying:       false,
			MayFly:       false,
			Instabuild:   false,
			MayBuild:     false,
			FlySpeed:     0.05,
			WalkSpeed:    0.1,
		}
	case 3: // Spectator
		return PlayerAbilities{
			Invulnerable: true,
			Flying:       true,
			MayFly:       true,
			Instabuild:   false,
			MayBuild:     false,
			FlySpeed:     0.05,
			WalkSpeed:    0.1,
		}
	default: // Survival
		return PlayerAbilities{
			Invulnerable: false,
			Flying:       false,
			MayFly:       false,
			Instabuild:   false,
			MayBuild:     true,
			FlySpeed:     0.05,
			WalkSpeed:    0.1,
		}
	}
}

// PlayerData holds the persistent state of a player stored in playerdata/<uuid>.dat.
type PlayerData struct {
	Dimension             string
	Pos                   [3]float64
	Yaw                   float32
	Pitch                 float32
	OnGround              bool
	GameMode              uint8
	Health                float32
	FoodLevel             int32
	FoodSaturation        float32
	FoodExhaustion        float32
	FoodTickTimer         int32
	XpLevel               int32
	XpTotal               int32
	XpP                   float32
	XpSeed                int32
	SelectedSlot          int32
	Inventory             [PlayerInventorySlots]ItemStack
	EnderItems            [PlayerEnderChestSlots]ItemStack
	SpawnX                int32
	SpawnY                int32
	SpawnZ                int32
	SpawnYaw              float32
	SpawnPitch            float32
	SpawnForced           bool
	SpawnDimension        string
	HasSpawn              bool
	Advancements          *nbt.Compound
	RecipeBook            *nbt.Compound
	ActiveEffects         *nbt.List
	AbsorptionAmount      float32
	SlotPotions           *nbt.List
	SlotMaps              *nbt.List
	SlotArmorTrims        *nbt.List
	SlotFireworks         *nbt.List
	SlotFireworkStars     *nbt.List
	SlotLodestoneTrackers *nbt.List
	SlotItemMetas         *nbt.List
	Abilities             *PlayerAbilities
	WardenSpawnTracker    *nbt.Compound
	PortalCooldown        int32
	SeenCredits           bool
	Dead                  bool
	DeathTime             int16
	HasLastDeathLocation  bool
	LastDeathDimension    string
	LastDeathPos          [3]int32
	HasPrevGameMode       bool
	PrevGameMode          uint8
	HasEnteredNether      bool
	EnteredNetherPos      [3]float64
}

// DefaultPlayerData returns the initial persistent state for a newly spawned player.
func DefaultPlayerData(x, y, z float64) PlayerData {
	sx := int32(math.Floor(x))
	sy := int32(math.Floor(y))
	sz := int32(math.Floor(z))
	return PlayerData{
		Dimension:      DimensionOverworld,
		Pos:            [3]float64{x, y, z},
		Yaw:            0,
		Pitch:          0,
		OnGround:       true,
		GameMode:       1, // Creative default
		Health:         DefaultPlayerHealth,
		FoodLevel:      DefaultPlayerFoodLevel,
		FoodSaturation: DefaultPlayerSaturation,
		SelectedSlot:   0,
		SpawnX:         sx,
		SpawnY:         sy,
		SpawnZ:         sz,
		SpawnDimension: DimensionOverworld,
		HasSpawn:       true,
	}
}

// PlayerDataToCompound converts PlayerData into a vanilla playerdata NBT root compound.
func PlayerDataToCompound(d PlayerData) *nbt.Compound {
	root := nbt.NewCompound()
	root.Set("DataVersion", nbt.Int(dataVersion26))
	root.Set("Dimension", nbt.String(NormalizeDimension(d.Dimension)))
	root.Set("Pos", nbt.List{
		ElemID: nbt.TagDouble,
		Elems: []nbt.Tag{
			nbt.Double(d.Pos[0]),
			nbt.Double(d.Pos[1]),
			nbt.Double(d.Pos[2]),
		},
	})
	root.Set("Rotation", nbt.List{
		ElemID: nbt.TagFloat,
		Elems: []nbt.Tag{
			nbt.Float(d.Yaw),
			nbt.Float(d.Pitch),
		},
	})
	if d.OnGround {
		root.Set("OnGround", nbt.Byte(1))
	} else {
		root.Set("OnGround", nbt.Byte(0))
	}
	root.Set("playerGameType", nbt.Int(int32(d.GameMode)))
	if d.HasPrevGameMode && d.PrevGameMode <= 3 {
		root.Set("previousPlayerGameType", nbt.Int(int32(d.PrevGameMode)))
	}

	health := d.Health
	if d.Dead {
		if health < 0 {
			health = 0
		}
		root.Set("Health", nbt.Float(health))
		root.Set("DeathTime", nbt.Short(d.DeathTime))
	} else {
		if health <= 0 {
			health = DefaultPlayerHealth
		}
		root.Set("Health", nbt.Float(health))
	}
	root.Set("foodLevel", nbt.Int(d.FoodLevel))
	root.Set("foodSaturationLevel", nbt.Float(d.FoodSaturation))
	root.Set("foodExhaustionLevel", nbt.Float(d.FoodExhaustion))
	root.Set("foodTickTimer", nbt.Int(d.FoodTickTimer))
	root.Set("XpLevel", nbt.Int(d.XpLevel))
	root.Set("XpTotal", nbt.Int(d.XpTotal))
	root.Set("XpP", nbt.Float(d.XpP))
	root.Set("XpSeed", nbt.Int(d.XpSeed))

	selected := d.SelectedSlot
	if selected < 0 || selected >= HotbarSlotCount {
		selected = 0
	}
	root.Set("SelectedItemSlot", nbt.Int(selected))

	var trimBySlot map[int]*nbt.Compound
	if d.SlotArmorTrims != nil && len(d.SlotArmorTrims.Elems) > 0 {
		trimBySlot = make(map[int]*nbt.Compound, len(d.SlotArmorTrims.Elems))
		for _, el := range d.SlotArmorTrims.Elems {
			ec, ok := el.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			sb, okS := nbtGetByte(ec, "Slot")
			tc, okT := nbtGetCompound(ec, "Trim")
			if okS && okT && tc != nil {
				trimBySlot[int(uint8(sb))] = tc
			}
		}
	}
	var fwBySlot map[int]*nbt.Compound
	if d.SlotFireworks != nil && len(d.SlotFireworks.Elems) > 0 {
		fwBySlot = make(map[int]*nbt.Compound, len(d.SlotFireworks.Elems))
		for _, el := range d.SlotFireworks.Elems {
			ec, ok := el.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			sb, okS := nbtGetByte(ec, "Slot")
			fc, okF := nbtGetCompound(ec, "Fireworks")
			if okS && okF && fc != nil {
				fwBySlot[int(uint8(sb))] = fc
			}
		}
	}
	var starBySlot map[int]*nbt.Compound
	if d.SlotFireworkStars != nil && len(d.SlotFireworkStars.Elems) > 0 {
		starBySlot = make(map[int]*nbt.Compound, len(d.SlotFireworkStars.Elems))
		for _, el := range d.SlotFireworkStars.Elems {
			ec, ok := el.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			sb, okS := nbtGetByte(ec, "Slot")
			sc, okE := nbtGetCompound(ec, "Explosion")
			if okS && okE && sc != nil {
				starBySlot[int(uint8(sb))] = sc
			}
		}
	}
	var lodestoneBySlot map[int]*nbt.Compound
	if d.SlotLodestoneTrackers != nil && len(d.SlotLodestoneTrackers.Elems) > 0 {
		lodestoneBySlot = make(map[int]*nbt.Compound, len(d.SlotLodestoneTrackers.Elems))
		for _, el := range d.SlotLodestoneTrackers.Elems {
			ec, ok := el.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			sb, okS := nbtGetByte(ec, "Slot")
			lc, okL := nbtGetCompound(ec, "LodestoneTracker")
			if okS && okL && lc != nil {
				lodestoneBySlot[int(uint8(sb))] = lc
			}
		}
	}
	var metaBySlot map[int]*nbt.Compound
	if d.SlotItemMetas != nil && len(d.SlotItemMetas.Elems) > 0 {
		metaBySlot = make(map[int]*nbt.Compound, len(d.SlotItemMetas.Elems))
		for _, el := range d.SlotItemMetas.Elems {
			ec, ok := el.(*nbt.Compound)
			if !ok || ec == nil {
				continue
			}
			sb, okS := nbtGetByte(ec, "Slot")
			if okS {
				metaBySlot[int(uint8(sb))] = ec
			}
		}
	}

	invElems := make([]nbt.Tag, 0)
	for slot, stack := range d.Inventory {
		if stack.IsEmpty() {
			continue
		}
		itemComp := nbt.NewCompound()
		itemComp.Set("Slot", nbt.Byte(int8(slot)))
		itemComp.Set("id", nbt.String(stack.ResolvedID()))
		itemComp.Set("count", nbt.Int(stack.Count))
		itemComp.Set("Count", nbt.Byte(int8(stack.Count)))
		if itemID := stack.ResolvedItemID(); itemID > 0 {
			itemComp.Set("item_id", nbt.Int(itemID))
		}
		var comps *nbt.Compound
		if tc := trimBySlot[slot]; tc != nil {
			if comps == nil {
				comps = nbt.NewCompound()
			}
			comps.Set("minecraft:trim", tc)
		}
		if fc := fwBySlot[slot]; fc != nil {
			if comps == nil {
				comps = nbt.NewCompound()
			}
			comps.Set("minecraft:fireworks", fc)
		}
		if sc := starBySlot[slot]; sc != nil {
			if comps == nil {
				comps = nbt.NewCompound()
			}
			comps.Set("minecraft:firework_explosion", sc)
		}
		if lc := lodestoneBySlot[slot]; lc != nil {
			if comps == nil {
				comps = nbt.NewCompound()
			}
			comps.Set("minecraft:lodestone_tracker", lc)
		}
		if mc := metaBySlot[slot]; mc != nil {
			if dmg, ok := nbtGetInt(mc, "Damage"); ok && dmg > 0 {
				if comps == nil {
					comps = nbt.NewCompound()
				}
				comps.Set("minecraft:damage", nbt.Int(dmg))
			}
			if rc, ok := nbtGetInt(mc, "RepairCost"); ok && rc > 0 {
				if comps == nil {
					comps = nbt.NewCompound()
				}
				comps.Set("minecraft:repair_cost", nbt.Int(rc))
			}
			if cn, ok := nbtGetString(mc, "CustomName"); ok && cn != "" {
				if comps == nil {
					comps = nbt.NewCompound()
				}
				comps.Set("minecraft:custom_name", nbt.String(cn))
			}
			if ec, ok := nbtGetCompound(mc, "Enchantments"); ok && ec != nil && len(ec.Keys()) > 0 {
				if comps == nil {
					comps = nbt.NewCompound()
				}
				if stack.ResolvedID() == "minecraft:enchanted_book" {
					comps.Set("minecraft:stored_enchantments", ec)
				} else {
					comps.Set("minecraft:enchantments", ec)
				}
			}
		}
		if comps != nil {
			itemComp.Set("components", comps)
		}
		invElems = append(invElems, itemComp)
	}
	elemID := byte(nbt.TagCompound)
	if len(invElems) == 0 {
		elemID = nbt.TagEnd
	}
	root.Set("Inventory", nbt.List{
		ElemID: elemID,
		Elems:  invElems,
	})

	enderElems := make([]nbt.Tag, 0)
	for slot, stack := range d.EnderItems {
		if stack.IsEmpty() {
			continue
		}
		itemComp := nbt.NewCompound()
		itemComp.Set("Slot", nbt.Byte(int8(slot)))
		itemComp.Set("id", nbt.String(stack.ResolvedID()))
		itemComp.Set("count", nbt.Int(stack.Count))
		itemComp.Set("Count", nbt.Byte(int8(stack.Count)))
		if itemID := stack.ResolvedItemID(); itemID > 0 {
			itemComp.Set("item_id", nbt.Int(itemID))
		}
		enderElems = append(enderElems, itemComp)
	}
	enderElemID := byte(nbt.TagCompound)
	if len(enderElems) == 0 {
		enderElemID = nbt.TagEnd
	}
	root.Set("EnderItems", nbt.List{
		ElemID: enderElemID,
		Elems:  enderElems,
	})

	if d.HasSpawn || d.SpawnX != 0 || d.SpawnY != 0 || d.SpawnZ != 0 || d.SpawnForced {
		dim := NormalizeDimension(d.SpawnDimension)
		var forcedByte int8
		if d.SpawnForced {
			forcedByte = 1
		}
		root.Set("SpawnX", nbt.Int(d.SpawnX))
		root.Set("SpawnY", nbt.Int(d.SpawnY))
		root.Set("SpawnZ", nbt.Int(d.SpawnZ))
		root.Set("SpawnAngle", nbt.Float(d.SpawnYaw))
		root.Set("SpawnForced", nbt.Byte(forcedByte))
		root.Set("SpawnDimension", nbt.String(dim))

		respawn := nbt.NewCompound()
		respawn.Set("pos", nbt.IntArray([]int32{d.SpawnX, d.SpawnY, d.SpawnZ}))
		respawn.Set("dimension", nbt.String(dim))
		respawn.Set("yaw", nbt.Float(d.SpawnYaw))
		respawn.Set("pitch", nbt.Float(d.SpawnPitch))
		respawn.Set("forced", nbt.Byte(forcedByte))
		root.Set("respawn", respawn)
	}

	if d.Advancements != nil {
		root.Set("Advancements", d.Advancements)
	}
	if d.RecipeBook != nil {
		root.Set("recipeBook", d.RecipeBook)
	}
	if d.ActiveEffects != nil && len(d.ActiveEffects.Elems) > 0 {
		root.Set("active_effects", *d.ActiveEffects)
	}
	if d.AbsorptionAmount > 0 {
		root.Set("AbsorptionAmount", nbt.Float(d.AbsorptionAmount))
	}
	if d.SlotPotions != nil && len(d.SlotPotions.Elems) > 0 {
		root.Set("SlotPotions", *d.SlotPotions)
	}
	if d.SlotMaps != nil && len(d.SlotMaps.Elems) > 0 {
		root.Set("SlotMaps", *d.SlotMaps)
	}
	if d.SlotArmorTrims != nil && len(d.SlotArmorTrims.Elems) > 0 {
		root.Set("SlotArmorTrims", *d.SlotArmorTrims)
	}
	if d.SlotFireworks != nil && len(d.SlotFireworks.Elems) > 0 {
		root.Set("SlotFireworks", *d.SlotFireworks)
	}
	if d.SlotFireworkStars != nil && len(d.SlotFireworkStars.Elems) > 0 {
		root.Set("SlotFireworkStars", *d.SlotFireworkStars)
	}
	if d.SlotLodestoneTrackers != nil && len(d.SlotLodestoneTrackers.Elems) > 0 {
		root.Set("SlotLodestoneTrackers", *d.SlotLodestoneTrackers)
	}
	if d.SlotItemMetas != nil && len(d.SlotItemMetas.Elems) > 0 {
		root.Set("SlotItemMetas", *d.SlotItemMetas)
	}
	ab := DefaultPlayerAbilities(d.GameMode)
	if d.Abilities != nil {
		ab = *d.Abilities
		if ab.FlySpeed <= 0 {
			ab.FlySpeed = 0.05
		}
		if ab.WalkSpeed <= 0 {
			ab.WalkSpeed = 0.1
		}
	}
	abComp := nbt.NewCompound()
	if ab.Invulnerable {
		abComp.Set("invulnerable", nbt.Byte(1))
	} else {
		abComp.Set("invulnerable", nbt.Byte(0))
	}
	if ab.Flying {
		abComp.Set("flying", nbt.Byte(1))
	} else {
		abComp.Set("flying", nbt.Byte(0))
	}
	if ab.MayFly {
		abComp.Set("mayfly", nbt.Byte(1))
	} else {
		abComp.Set("mayfly", nbt.Byte(0))
	}
	if ab.Instabuild {
		abComp.Set("instabuild", nbt.Byte(1))
	} else {
		abComp.Set("instabuild", nbt.Byte(0))
	}
	if ab.MayBuild {
		abComp.Set("mayBuild", nbt.Byte(1))
	} else {
		abComp.Set("mayBuild", nbt.Byte(0))
	}
	abComp.Set("flySpeed", nbt.Float(ab.FlySpeed))
	abComp.Set("walkSpeed", nbt.Float(ab.WalkSpeed))
	root.Set("abilities", abComp)

	if d.WardenSpawnTracker != nil {
		root.Set("warden_spawn_tracker", d.WardenSpawnTracker)
	}
	if d.PortalCooldown > 0 {
		root.Set("PortalCooldown", nbt.Int(d.PortalCooldown))
	}
	if d.SeenCredits {
		root.Set("seenCredits", nbt.Byte(1))
	}
	if d.HasEnteredNether {
		root.Set("entered_nether_pos", nbt.List{
			ElemID: nbt.TagDouble,
			Elems: []nbt.Tag{
				nbt.Double(d.EnteredNetherPos[0]),
				nbt.Double(d.EnteredNetherPos[1]),
				nbt.Double(d.EnteredNetherPos[2]),
			},
		})
	}
	if d.HasLastDeathLocation {
		ldl := nbt.NewCompound()
		ldl.Set("dimension", nbt.String(NormalizeDimension(d.LastDeathDimension)))
		ldl.Set("pos", nbt.IntArray([]int32{d.LastDeathPos[0], d.LastDeathPos[1], d.LastDeathPos[2]}))
		root.Set("LastDeathLocation", ldl)
	}

	return root
}

func nbtGetList(c *nbt.Compound, key string) (*nbt.List, bool) {
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	switch v := t.(type) {
	case *nbt.List:
		return v, true
	case nbt.List:
		return &v, true
	default:
		return nil, false
	}
}

func nbtGetCompound(c *nbt.Compound, key string) (*nbt.Compound, bool) {
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	v, ok := t.(*nbt.Compound)
	return v, ok
}

func nbtGetByte(c *nbt.Compound, key string) (int8, bool) {
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	v, ok := t.(nbt.Byte)
	return int8(v), ok
}

func nbtGetShort(c *nbt.Compound, key string) (int16, bool) {
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	v, ok := t.(nbt.Short)
	return int16(v), ok
}

func nbtGetInt(c *nbt.Compound, key string) (int32, bool) {
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	v, ok := t.(nbt.Int)
	return int32(v), ok
}

func nbtGetFloat(c *nbt.Compound, key string) (float32, bool) {
	t, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	v, ok := t.(nbt.Float)
	return float32(v), ok
}

func nbtGetString(c *nbt.Compound, key string) (string, bool) {
	t, ok := c.Get(key)
	if !ok {
		return "", false
	}
	v, ok := t.(nbt.String)
	return string(v), ok
}

func nbtGetIntArray(c *nbt.Compound, key string) ([]int32, bool) {
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	v, ok := t.(nbt.IntArray)
	return []int32(v), ok
}

// PlayerDataFromCompound decodes PlayerData from a vanilla playerdata NBT root compound.
func PlayerDataFromCompound(root *nbt.Compound) (PlayerData, error) {
	if root == nil {
		return PlayerData{}, errors.New("world: nil playerdata NBT compound")
	}
	d := PlayerData{
		Dimension:      DimensionOverworld,
		OnGround:       true,
		GameMode:       1,
		Health:         DefaultPlayerHealth,
		FoodLevel:      DefaultPlayerFoodLevel,
		FoodSaturation: DefaultPlayerSaturation,
		SelectedSlot:   0,
		SpawnDimension: DimensionOverworld,
	}

	if dimStr, ok := nbtGetString(root, "Dimension"); ok && dimStr != "" {
		d.Dimension = NormalizeDimension(dimStr)
	} else if dimInt, ok := nbtGetInt(root, "Dimension"); ok {
		switch dimInt {
		case -1:
			d.Dimension = DimensionNether
		case 1:
			d.Dimension = DimensionEnd
		default:
			d.Dimension = DimensionOverworld
		}
	}

	if posList, ok := nbtGetList(root, "Pos"); ok && len(posList.Elems) == 3 {
		p0, ok0 := posList.Elems[0].(nbt.Double)
		p1, ok1 := posList.Elems[1].(nbt.Double)
		p2, ok2 := posList.Elems[2].(nbt.Double)
		if !ok0 || !ok1 || !ok2 {
			return PlayerData{}, errors.New("world: invalid Pos tag in playerdata")
		}
		d.Pos = [3]float64{float64(p0), float64(p1), float64(p2)}
	}

	if rotList, ok := nbtGetList(root, "Rotation"); ok && len(rotList.Elems) == 2 {
		yaw, ok0 := rotList.Elems[0].(nbt.Float)
		pitch, ok1 := rotList.Elems[1].(nbt.Float)
		if !ok0 || !ok1 {
			return PlayerData{}, errors.New("world: invalid Rotation tag in playerdata")
		}
		d.Yaw = float32(yaw)
		d.Pitch = float32(pitch)
	}

	if og, ok := nbtGetByte(root, "OnGround"); ok {
		d.OnGround = og != 0
	}

	if gm, ok := nbtGetInt(root, "playerGameType"); ok && gm >= 0 && gm <= 3 {
		d.GameMode = uint8(gm)
	} else if gmByte, ok := nbtGetByte(root, "playerGameType"); ok && gmByte >= 0 && gmByte <= 3 {
		d.GameMode = uint8(gmByte)
	}
	if pgm, ok := nbtGetInt(root, "previousPlayerGameType"); ok && pgm >= 0 && pgm <= 3 {
		d.HasPrevGameMode = true
		d.PrevGameMode = uint8(pgm)
	} else if pgmByte, ok := nbtGetByte(root, "previousPlayerGameType"); ok && pgmByte >= 0 && pgmByte <= 3 {
		d.HasPrevGameMode = true
		d.PrevGameMode = uint8(pgmByte)
	}

	if h, ok := nbtGetFloat(root, "Health"); ok {
		d.Health = h
		if h <= 0 {
			d.Dead = true
		}
	}
	if dt, ok := nbtGetShort(root, "DeathTime"); ok && dt > 0 {
		d.DeathTime = dt
	}
	if food, ok := nbtGetInt(root, "foodLevel"); ok {
		d.FoodLevel = food
	} else if foodShort, ok := nbtGetShort(root, "foodLevel"); ok {
		d.FoodLevel = int32(foodShort)
	}
	if sat, ok := nbtGetFloat(root, "foodSaturationLevel"); ok {
		d.FoodSaturation = sat
	}
	if ex, ok := nbtGetFloat(root, "foodExhaustionLevel"); ok && ex >= 0 {
		d.FoodExhaustion = ex
	}
	if tt, ok := nbtGetInt(root, "foodTickTimer"); ok && tt >= 0 {
		d.FoodTickTimer = tt
	} else if ttShort, ok := nbtGetShort(root, "foodTickTimer"); ok && ttShort >= 0 {
		d.FoodTickTimer = int32(ttShort)
	}
	if xpLvl, ok := nbtGetInt(root, "XpLevel"); ok && xpLvl >= 0 {
		d.XpLevel = xpLvl
	}
	if xpTot, ok := nbtGetInt(root, "XpTotal"); ok && xpTot >= 0 {
		d.XpTotal = xpTot
	}
	if xpP, ok := nbtGetFloat(root, "XpP"); ok && xpP >= 0 {
		if xpP > 1 {
			xpP = 1
		}
		d.XpP = xpP
	}
	if xpSeed, ok := nbtGetInt(root, "XpSeed"); ok {
		d.XpSeed = xpSeed
	}

	if sel, ok := nbtGetInt(root, "SelectedItemSlot"); ok && sel >= 0 && sel < HotbarSlotCount {
		d.SelectedSlot = sel
	}

	var invTrimElems []nbt.Tag
	var invFwElems []nbt.Tag
	var invStarElems []nbt.Tag
	var invLodestoneElems []nbt.Tag
	var invMetaElems []nbt.Tag
	if invList, ok := nbtGetList(root, "Inventory"); ok {
		for _, elem := range invList.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok {
				continue
			}
			slotIdx := -1
			if sb, ok := nbtGetByte(comp, "Slot"); ok {
				slotIdx = mapNBTSlotToContainer(int(sb))
			} else if si, ok := nbtGetInt(comp, "Slot"); ok {
				slotIdx = mapNBTSlotToContainer(int(si))
			}
			if slotIdx < 0 || slotIdx >= PlayerInventorySlots {
				continue
			}

			var count int32
			if c, ok := nbtGetInt(comp, "count"); ok {
				count = c
			} else if cb, ok := nbtGetByte(comp, "count"); ok {
				count = int32(uint8(cb))
			} else if cb, ok := nbtGetByte(comp, "Count"); ok {
				count = int32(uint8(cb))
			} else if ci, ok := nbtGetInt(comp, "Count"); ok {
				count = ci
			}
			if count <= 0 {
				continue
			}

			idStr, _ := nbtGetString(comp, "id")
			idStr = normalizeItemName(idStr)
			var itemID int32 = -1
			if rawID, ok := nbtGetInt(comp, "item_id"); ok && rawID > 0 {
				itemID = rawID
			} else if idStr != "" {
				if resolved, ok := ItemNameToID(idStr); ok {
					itemID = resolved
				}
			}
			if idStr == "" && itemID > 0 {
				idStr = ItemIDToName(itemID)
			}
			if idStr == "minecraft:air" || (idStr == "" && itemID <= 0) {
				continue
			}
			d.Inventory[slotIdx] = ItemStack{
				ItemID: itemID,
				ID:     idStr,
				Count:  count,
			}
			if comps, ok := nbtGetCompound(comp, "components"); ok && comps != nil {
				if tc, ok := nbtGetCompound(comps, "minecraft:trim"); ok && tc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slotIdx))).
						Set("Trim", tc)
					invTrimElems = append(invTrimElems, entry)
				}
				if fc, ok := nbtGetCompound(comps, "minecraft:fireworks"); ok && fc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slotIdx))).
						Set("Fireworks", fc)
					invFwElems = append(invFwElems, entry)
				}
				if sc, ok := nbtGetCompound(comps, "minecraft:firework_explosion"); ok && sc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slotIdx))).
						Set("Explosion", sc)
					invStarElems = append(invStarElems, entry)
				}
				if lc, ok := nbtGetCompound(comps, "minecraft:lodestone_tracker"); ok && lc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slotIdx))).
						Set("LodestoneTracker", lc)
					invLodestoneElems = append(invLodestoneElems, entry)
				}
				var metaEntry *nbt.Compound
				ensureMetaEntry := func() *nbt.Compound {
					if metaEntry == nil {
						metaEntry = nbt.NewCompound().Set("Slot", nbt.Byte(int8(slotIdx)))
					}
					return metaEntry
				}
				if dmg, ok := nbtGetInt(comps, "minecraft:damage"); ok && dmg > 0 {
					ensureMetaEntry().Set("Damage", nbt.Int(dmg))
				}
				if rc, ok := nbtGetInt(comps, "minecraft:repair_cost"); ok && rc > 0 {
					ensureMetaEntry().Set("RepairCost", nbt.Int(rc))
				}
				if cn, ok := nbtGetString(comps, "minecraft:custom_name"); ok && cn != "" {
					ensureMetaEntry().Set("CustomName", nbt.String(cn))
				} else if cnComp, ok := nbtGetCompound(comps, "minecraft:custom_name"); ok && cnComp != nil {
					if txt, ok := nbtGetString(cnComp, "text"); ok && txt != "" {
						ensureMetaEntry().Set("CustomName", nbt.String(txt))
					}
				}
				for _, enchKey := range []string{"minecraft:enchantments", "minecraft:stored_enchantments"} {
					if ec, ok := nbtGetCompound(comps, enchKey); ok && ec != nil {
						src := ec
						if levels, ok := nbtGetCompound(ec, "levels"); ok && levels != nil {
							src = levels
						}
						enchOut := nbt.NewCompound()
						for _, k := range src.Keys() {
							if lv, ok := nbtGetInt(src, k); ok && lv > 0 {
								enchOut.Set(k, nbt.Int(lv))
							}
						}
						if len(enchOut.Keys()) > 0 {
							ensureMetaEntry().Set("Enchantments", enchOut)
						}
					}
				}
				if metaEntry != nil {
					invMetaElems = append(invMetaElems, metaEntry)
				}
			}
		}
	}

	if enderList, ok := nbtGetList(root, "EnderItems"); ok {
		for _, elem := range enderList.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok {
				continue
			}
			slotIdx := -1
			if sb, ok := nbtGetByte(comp, "Slot"); ok {
				slotIdx = int(uint8(sb))
			} else if si, ok := nbtGetInt(comp, "Slot"); ok {
				slotIdx = int(si)
			}
			if slotIdx < 0 || slotIdx >= PlayerEnderChestSlots {
				continue
			}
			var count int32
			if c, ok := nbtGetInt(comp, "count"); ok {
				count = c
			} else if cb, ok := nbtGetByte(comp, "count"); ok {
				count = int32(uint8(cb))
			} else if cb, ok := nbtGetByte(comp, "Count"); ok {
				count = int32(uint8(cb))
			} else if ci, ok := nbtGetInt(comp, "Count"); ok {
				count = ci
			}
			if count <= 0 {
				continue
			}
			idStr, _ := nbtGetString(comp, "id")
			idStr = normalizeItemName(idStr)
			var itemID int32 = -1
			if rawID, ok := nbtGetInt(comp, "item_id"); ok && rawID > 0 {
				itemID = rawID
			} else if idStr != "" {
				if resolved, ok := ItemNameToID(idStr); ok {
					itemID = resolved
				}
			}
			if idStr == "" && itemID > 0 {
				idStr = ItemIDToName(itemID)
			}
			if idStr == "minecraft:air" || (idStr == "" && itemID <= 0) {
				continue
			}
			d.EnderItems[slotIdx] = ItemStack{
				ItemID: itemID,
				ID:     idStr,
				Count:  count,
			}
		}
	}

	if respawn, ok := nbtGetCompound(root, "respawn"); ok {
		if pos, ok := nbtGetIntArray(respawn, "pos"); ok && len(pos) == 3 {
			d.SpawnX = pos[0]
			d.SpawnY = pos[1]
			d.SpawnZ = pos[2]
			d.HasSpawn = true
		}
		if dim, ok := nbtGetString(respawn, "dimension"); ok && dim != "" {
			d.SpawnDimension = dim
		}
		if yaw, ok := nbtGetFloat(respawn, "yaw"); ok {
			d.SpawnYaw = yaw
		}
		if pitch, ok := nbtGetFloat(respawn, "pitch"); ok {
			d.SpawnPitch = pitch
		}
		if forced, ok := nbtGetByte(respawn, "forced"); ok {
			d.SpawnForced = forced != 0
		}
	}

	sx, okX := nbtGetInt(root, "SpawnX")
	sy, okY := nbtGetInt(root, "SpawnY")
	sz, okZ := nbtGetInt(root, "SpawnZ")
	if okX && okY && okZ {
		d.SpawnX = sx
		d.SpawnY = sy
		d.SpawnZ = sz
		d.HasSpawn = true
		if angle, ok := nbtGetFloat(root, "SpawnAngle"); ok {
			d.SpawnYaw = angle
		}
		if forced, ok := nbtGetByte(root, "SpawnForced"); ok {
			d.SpawnForced = forced != 0
		}
		if dim, ok := nbtGetString(root, "SpawnDimension"); ok && dim != "" {
			d.SpawnDimension = dim
		}
	}

	if adv, ok := nbtGetCompound(root, "Advancements"); ok && adv != nil {
		d.Advancements = adv
	}
	if rb, ok := nbtGetCompound(root, "recipeBook"); ok && rb != nil {
		d.RecipeBook = rb
	}
	if eff, ok := nbtGetList(root, "active_effects"); ok && eff != nil {
		cp := *eff
		d.ActiveEffects = &cp
	}
	if abs, ok := nbtGetFloat(root, "AbsorptionAmount"); ok && abs > 0 {
		d.AbsorptionAmount = abs
	}
	if sp, ok := nbtGetList(root, "SlotPotions"); ok && sp != nil {
		cp := *sp
		d.SlotPotions = &cp
	}
	if sm, ok := nbtGetList(root, "SlotMaps"); ok && sm != nil {
		cp := *sm
		d.SlotMaps = &cp
	}
	if st, ok := nbtGetList(root, "SlotArmorTrims"); ok && st != nil {
		cp := *st
		d.SlotArmorTrims = &cp
	} else if len(invTrimElems) > 0 {
		d.SlotArmorTrims = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  invTrimElems,
		}
	}
	if sf, ok := nbtGetList(root, "SlotFireworks"); ok && sf != nil {
		cp := *sf
		d.SlotFireworks = &cp
	} else if len(invFwElems) > 0 {
		d.SlotFireworks = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  invFwElems,
		}
	}
	if sfs, ok := nbtGetList(root, "SlotFireworkStars"); ok && sfs != nil {
		cp := *sfs
		d.SlotFireworkStars = &cp
	} else if len(invStarElems) > 0 {
		d.SlotFireworkStars = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  invStarElems,
		}
	}
	if slt, ok := nbtGetList(root, "SlotLodestoneTrackers"); ok && slt != nil {
		cp := *slt
		d.SlotLodestoneTrackers = &cp
	} else if len(invLodestoneElems) > 0 {
		d.SlotLodestoneTrackers = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  invLodestoneElems,
		}
	}
	if sim, ok := nbtGetList(root, "SlotItemMetas"); ok && sim != nil {
		cp := *sim
		d.SlotItemMetas = &cp
	} else if len(invMetaElems) > 0 {
		d.SlotItemMetas = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  invMetaElems,
		}
	}
	if abComp, ok := nbtGetCompound(root, "abilities"); ok && abComp != nil {
		ab := DefaultPlayerAbilities(d.GameMode)
		if b, ok := nbtGetByte(abComp, "invulnerable"); ok {
			ab.Invulnerable = b != 0
		}
		if b, ok := nbtGetByte(abComp, "flying"); ok {
			ab.Flying = b != 0
		}
		if b, ok := nbtGetByte(abComp, "mayfly"); ok {
			ab.MayFly = b != 0
		}
		if b, ok := nbtGetByte(abComp, "instabuild"); ok {
			ab.Instabuild = b != 0
		}
		if b, ok := nbtGetByte(abComp, "mayBuild"); ok {
			ab.MayBuild = b != 0
		}
		if fs, ok := nbtGetFloat(abComp, "flySpeed"); ok && fs > 0 {
			ab.FlySpeed = fs
		}
		if ws, ok := nbtGetFloat(abComp, "walkSpeed"); ok && ws > 0 {
			ab.WalkSpeed = ws
		}
		if d.GameMode == 3 {
			ab.Flying = true
			ab.MayFly = true
		} else if !ab.MayFly {
			ab.Flying = false
		}
		d.Abilities = &ab
	}
	if wst, ok := nbtGetCompound(root, "warden_spawn_tracker"); ok && wst != nil {
		d.WardenSpawnTracker = wst
	}
	if pc, ok := nbtGetInt(root, "PortalCooldown"); ok && pc > 0 {
		d.PortalCooldown = pc
	}
	if sc, ok := nbtGetByte(root, "seenCredits"); ok && sc != 0 {
		d.SeenCredits = true
	}
	if enList, ok := nbtGetList(root, "entered_nether_pos"); ok && len(enList.Elems) == 3 {
		x0, ok0 := enList.Elems[0].(nbt.Double)
		y0, ok1 := enList.Elems[1].(nbt.Double)
		z0, ok2 := enList.Elems[2].(nbt.Double)
		if ok0 && ok1 && ok2 {
			d.HasEnteredNether = true
			d.EnteredNetherPos = [3]float64{float64(x0), float64(y0), float64(z0)}
		}
	}
	if ldl, ok := nbtGetCompound(root, "LastDeathLocation"); ok && ldl != nil {
		dimStr, okDim := nbtGetString(ldl, "dimension")
		posArr, okPos := nbtGetIntArray(ldl, "pos")
		if okDim && okPos && len(posArr) == 3 {
			d.HasLastDeathLocation = true
			d.LastDeathDimension = NormalizeDimension(dimStr)
			d.LastDeathPos = [3]int32{posArr[0], posArr[1], posArr[2]}
		}
	}

	return d, nil
}

func mapNBTSlotToContainer(slot int) int {
	if slot >= 0 && slot < PlayerInventorySlots {
		return slot
	}
	if slot == -106 || uint8(slot) == 150 {
		return 45 // offhand
	}
	if slot >= 100 && slot <= 103 {
		return 8 - (slot - 100) // feet..head -> 8..5
	}
	return -1
}

// MarshalPlayerDataNBT serializes PlayerData as gzip-compressed named NBT
// matching vanilla's playerdata/<uuid>.dat file format.
func MarshalPlayerDataNBT(d PlayerData) ([]byte, error) {
	rawNBT := nbt.MarshalNamed("", PlayerDataToCompound(d))
	buf := acquireCodecBuf()
	defer releaseCodecBuf(buf)
	buf.Grow(len(rawNBT)/2 + 64)

	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(buf)
	if _, err := gz.Write(rawNBT); err != nil {
		// An errored writer is dropped, never pooled.
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	// Detach from buf so the pool does not keep it alive.
	gz.Reset(io.Discard)
	gzipWriterPool.Put(gz)
	return bytes.Clone(buf.Bytes()), nil
}

var (
	// gzipWriterPool holds *gzip.Writer values attached to io.Discard. Like a
	// zlib.Writer, one carries several hundred KiB of compressor state.
	gzipWriterPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
	// gzipReaderPool holds *pooledGzipReader values ready for Reset.
	gzipReaderPool sync.Pool
)

// pooledGzipReader pairs a reusable gzip reader with its bytes.Reader source.
type pooledGzipReader struct {
	gr *gzip.Reader
	br bytes.Reader
}

// gunzipPlayerData inflates a gzip stream into buf (which must be empty) using
// a pooled reader. A reader that hit an error is not returned to the pool.
func gunzipPlayerData(raw []byte, buf *bytes.Buffer) error {
	p, _ := gzipReaderPool.Get().(*pooledGzipReader)
	if p == nil {
		p = &pooledGzipReader{}
		p.br.Reset(raw)
		gr, err := gzip.NewReader(&p.br)
		if err != nil {
			return fmt.Errorf("world: gunzip playerdata: %w", err)
		}
		p.gr = gr
	} else {
		p.br.Reset(raw)
		if err := p.gr.Reset(&p.br); err != nil {
			return fmt.Errorf("world: gunzip playerdata: %w", err)
		}
	}
	buf.Grow(min(len(raw)*4, maxPooledCodecBufCap))
	if _, err := buf.ReadFrom(p.gr); err != nil {
		_ = p.gr.Close()
		return fmt.Errorf("world: read gunzipped playerdata: %w", err)
	}
	_ = p.gr.Close()
	p.br.Reset(nil)
	gzipReaderPool.Put(p)
	return nil
}

// UnmarshalPlayerDataNBT parses PlayerData from gzip-compressed or uncompressed
// named NBT bytes.
func UnmarshalPlayerDataNBT(raw []byte) (PlayerData, error) {
	if len(raw) == 0 {
		return PlayerData{}, errors.New("world: empty playerdata bytes")
	}
	nbtBytes := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		// The decoded tree copies every string and array out of its input,
		// so the scratch buffer can go back to the pool once it is parsed.
		buf := acquireCodecBuf()
		defer releaseCodecBuf(buf)
		if err := gunzipPlayerData(raw, buf); err != nil {
			return PlayerData{}, err
		}
		nbtBytes = buf.Bytes()
	}
	_, root, err := nbt.UnmarshalNamed(nbtBytes)
	if err != nil {
		return PlayerData{}, fmt.Errorf("world: decode playerdata NBT: %w", err)
	}
	rootComp, ok := root.(*nbt.Compound)
	if !ok {
		return PlayerData{}, errors.New("world: playerdata root tag is not a compound")
	}
	return PlayerDataFromCompound(rootComp)
}

// FormatPlayerUUID formats a 16-byte UUID in canonical hyphenated lowercase form.
func FormatPlayerUUID(uuid [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		uuid[0:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:16])
}

// PlayerDataPath returns the path to <world>/playerdata/<uuid>.dat.
func (s *Store) PlayerDataPath(uuid [16]byte) string {
	if s == nil || s.dir == "" {
		return ""
	}
	return filepath.Join(s.dir, "playerdata", FormatPlayerUUID(uuid)+".dat")
}

// SavePlayerData writes a player's state atomically to <world>/playerdata/<uuid>.dat.
// It is a no-op when the store is nil.
func (s *Store) SavePlayerData(uuid [16]byte, data PlayerData) error {
	if s == nil || s.dir == "" {
		return nil
	}
	playerDir := filepath.Join(s.dir, "playerdata")
	if err := mkdirAll(playerDir); err != nil {
		return err
	}
	encoded, err := MarshalPlayerDataNBT(data)
	if err != nil {
		return err
	}
	target := filepath.Join(playerDir, FormatPlayerUUID(uuid)+".dat")
	tmp, err := os.CreateTemp(playerDir, ".playerdata-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}

// LoadPlayerData reads a player's state from <world>/playerdata/<uuid>.dat.
// If the file does not exist yet, it returns (PlayerData{}, false, nil).
func (s *Store) LoadPlayerData(uuid [16]byte) (PlayerData, bool, error) {
	if s == nil || s.dir == "" {
		return PlayerData{}, false, nil
	}
	target := s.PlayerDataPath(uuid)
	raw, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return PlayerData{}, false, nil
		}
		return PlayerData{}, false, err
	}
	data, err := UnmarshalPlayerDataNBT(raw)
	if err != nil {
		return PlayerData{}, false, err
	}
	return data, true, nil
}
