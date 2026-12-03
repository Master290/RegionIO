package world

import (
	_ "embed"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

// state_names.go bridges in-memory uint16 block-state IDs and the named palette
// form used by on-disk chunk NBT ({Name, Properties}). The wire/network format
// uses integer IDs; the disk format uses names, so serialization needs both
// directions. The table is built once from the embedded blocks.json report.

//go:embed blocks.json
var blocksReportJSON []byte

// stateName describes one block state for the on-disk palette.
type stateName struct {
	Name       string
	Properties map[string]string // nil when the block has no state properties
}

const (
	specialAir uint8 = 1 << iota
	specialLava
	specialNonSpawnFloor
)

type propAxis struct {
	key        string
	defaultIdx int
	stride     int
	values     []string
	valueMap   map[string]int // populated when len(values) > 8
}

type blockStateLookup struct {
	defaultID  uint16
	sortedKeys []string
	axes       []propAxis
	table      []uint16 // stores stateID + 1; 0 means absent
}

var (
	stateByIDOnce     sync.Once
	stateByIDTable    [totalBlockStates]stateName
	stateSpecialTable [totalBlockStates]uint8
	idsByName         map[string][]uint16
	defaultByName     map[string]uint16
	blockLookupByName map[string]*blockStateLookup
)

// stateLabel returns the block name of a state ID for diagnostics, or
// "unknown" for IDs outside the table.
func stateLabel(id uint16) string {
	if state, ok := stateByID(id); ok {
		return state.Name
	}
	return "unknown"
}

// stateByID returns the named form of a block-state ID, building the lookup
// table on first use. The default state of each block (or its lowest-id state)
// is recorded; this matches what our generator emits, where each StateXxx
// constant is the default-state ID. For multi-state blocks the full ID→state
// map is loaded so every state round-trips.
func stateByID(id uint16) (stateName, bool) {
	stateByIDOnce.Do(buildStateTable)
	if int(id) >= totalBlockStates {
		return stateName{}, false
	}
	s := stateByIDTable[id]
	return s, s.Name != ""
}

// isNonSpawnFloorName reports whether a zero-opacity block name is decorative
// and cannot support an entity spawn. Computed once per block in buildStateTable.
func isNonSpawnFloorName(name string) bool {
	for _, suffix := range [...]string{
		"_sapling", "_flower", "_tulip", "_mushroom", "_torch",
		"_rail", "_button", "_pressure_plate", "_carpet", "_banner",
		"_sign", "_hanging_sign", "_roots", "_fungus", "_vines", "_vines_plant",
	} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	switch name {
	case "minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern",
		"minecraft:large_fern", "minecraft:dead_bush", "minecraft:dandelion",
		"minecraft:poppy", "minecraft:allium", "minecraft:azure_bluet",
		"minecraft:oxeye_daisy", "minecraft:cornflower",
		"minecraft:lily_of_the_valley", "minecraft:sunflower",
		"minecraft:fire", "minecraft:soul_fire", "minecraft:nether_sprouts", "minecraft:lava":
		return true
	}
	return false
}

// supportsEntitySpawn distinguishes collision floors from decorative blocks.
// Light opacity is not sufficient here: stairs and slabs can have opacity zero
// while still supporting an entity.
func supportsEntitySpawn(id uint16) bool {
	if id == StateAir || id == StateWater || id == StateLava {
		return false
	}
	if lightOpacity(id) > 0 {
		return true
	}
	stateByIDOnce.Do(buildStateTable)
	if int(id) >= totalBlockStates || stateByIDTable[id].Name == "" {
		return false
	}
	return stateSpecialTable[id]&specialNonSpawnFloor == 0
}

func buildStateTable() {
	var blocks map[string]struct {
		States []struct {
			ID         int               `json:"id"`
			Default    bool              `json:"default"`
			Properties map[string]string `json:"properties"`
		} `json:"states"`
	}
	if err := json.Unmarshal(blocksReportJSON, &blocks); err != nil {
		panic("world: parsing embedded blocks.json: " + err.Error())
	}
	idsByName = make(map[string][]uint16, len(blocks))
	defaultByName = make(map[string]uint16, len(blocks))
	blockLookupByName = make(map[string]*blockStateLookup, len(blocks))
	for name, b := range blocks {
		var sp uint8
		switch name {
		case "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
			sp = specialAir
		case "minecraft:lava":
			sp = specialLava
		}
		if isNonSpawnFloorName(name) {
			sp |= specialNonSpawnFloor
		}
		ids := make([]uint16, 0, len(b.States))
		var defaultID uint16
		hasDefault := false
		for _, s := range b.States {
			if s.ID < 0 || s.ID >= totalBlockStates {
				continue
			}
			id := uint16(s.ID)
			stateByIDTable[id] = stateName{Name: name, Properties: s.Properties}
			stateSpecialTable[id] = sp
			ids = append(ids, id)
			if s.Default {
				defaultID = id
				hasDefault = true
				defaultByName[name] = id
			}
		}
		idsByName[name] = ids
		if hasDefault && len(stateByIDTable[defaultID].Properties) > 0 {
			blockLookupByName[name] = buildBlockStateLookup(defaultID, ids)
		}
	}
}

func buildBlockStateLookup(defaultID uint16, ids []uint16) *blockStateLookup {
	base := stateByIDTable[defaultID].Properties
	keys := make([]string, 0, len(base))
	for k := range base {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	axes := make([]propAxis, len(keys))
	valMaps := make([]map[string]int, len(keys))
	for i, k := range keys {
		axes[i].key = k
		valMaps[i] = make(map[string]int, 4)
	}
	for _, id := range ids {
		p := stateByIDTable[id].Properties
		if len(p) != len(base) {
			continue
		}
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				continue
			}
			if _, seen := valMaps[i][v]; !seen {
				valMaps[i][v] = len(axes[i].values)
				axes[i].values = append(axes[i].values, v)
			}
		}
	}

	totalSize := 1
	for i := len(axes) - 1; i >= 0; i-- {
		axes[i].stride = totalSize
		axes[i].defaultIdx = valMaps[i][base[axes[i].key]]
		if len(axes[i].values) > 8 {
			axes[i].valueMap = valMaps[i]
		}
		totalSize *= len(axes[i].values)
	}

	table := make([]uint16, totalSize)
	for _, id := range ids {
		p := stateByIDTable[id].Properties
		if len(p) != len(base) {
			continue
		}
		flat := 0
		valid := true
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				valid = false
				break
			}
			vi, ok := valMaps[i][v]
			if !ok {
				valid = false
				break
			}
			flat += vi * axes[i].stride
		}
		if valid && flat < len(table) && table[flat] == 0 {
			table[flat] = id + 1
		}
	}

	return &blockStateLookup{
		defaultID:  defaultID,
		sortedKeys: keys,
		axes:       axes,
		table:      table,
	}
}

// blockPaletteEntry builds the NBT compound for a block-state ID: {Name,
// Properties} (Properties omitted when empty). Unknown IDs map to air.
//
// Property keys are sorted. nbt.Compound preserves insertion order so that
// encoding is deterministic, but ranging a Go map is not: the same chunk saved
// twice produced different region-file bytes for every block with more than one
// property, which makes a byte-level diff of two saves useless.
func blockPaletteEntry(id uint16) *nbt.Compound {
	s, ok := stateByID(id)
	if !ok {
		s = stateName{Name: "minecraft:air"}
	}
	c := nbt.NewCompound().Set("Name", nbt.String(s.Name))
	if len(s.Properties) > 0 {
		props := nbt.NewCompound()
		if lookup := blockLookupByName[s.Name]; lookup != nil && len(lookup.sortedKeys) == len(s.Properties) {
			for _, k := range lookup.sortedKeys {
				props.Set(k, nbt.String(s.Properties[k]))
			}
		} else {
			keys := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				props.Set(k, nbt.String(s.Properties[k]))
			}
		}
		c.Set("Properties", props)
	}
	return c
}

// paletteEntryKey is a stable hashable key for deduplicating palette entries by
// (name, properties) during reverse lookup.
type paletteEntryKey struct {
	name string
	sig  string
}

// nameToStateID resolves a block name plus any properties to a state ID,
// mirroring how vanilla reads a palette entry: start from the block's default
// state and apply the properties it recognises, keeping the default's value for
// anything it does not.
//
// It used to return the block's *first* state — blocks.json lists states in
// StateDefinition.getPossibleStates() order, the property cartesian product,
// which has nothing to do with the default. For 642 of 1168 blocks those
// differ, so every caller passing nil got a corner state: redstone ore came out
// permanently lit, a sunflower came out as its own top half, oak stairs came out
// upside down and waterlogged. blocks.json marks the default state and the
// parser was dropping the flag.
//
// ok is false only for a name that is not a block at all.
func nameToStateID(name string, props map[string]string) (uint16, bool) {
	stateByIDOnce.Do(buildStateTable)
	if len(props) == 0 {
		defaultID, ok := defaultByName[name]
		if !ok {
			return StateAir, false
		}
		return defaultID, true
	}
	lookup := blockLookupByName[name]
	if lookup == nil {
		defaultID, ok := defaultByName[name]
		if !ok {
			return StateAir, false
		}
		return defaultID, true
	}
	idx := 0
	for i := range lookup.axes {
		ax := &lookup.axes[i]
		valIdx := ax.defaultIdx
		if override, present := props[ax.key]; present {
			if ax.valueMap != nil {
				vi, ok := ax.valueMap[override]
				if !ok {
					return lookup.defaultID, true
				}
				valIdx = vi
			} else {
				found := -1
				for j, v := range ax.values {
					if v == override {
						found = j
						break
					}
				}
				if found < 0 {
					return lookup.defaultID, true
				}
				valIdx = found
			}
		}
		idx += valIdx * ax.stride
	}
	if idx < len(lookup.table) {
		if encoded := lookup.table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.defaultID, true
}

func propsMatchOverlay(cand, base, overrides map[string]string) bool {
	if len(cand) != len(base) {
		return false
	}
	for k, baseVal := range base {
		want := baseVal
		if override, present := overrides[k]; present {
			want = override
		}
		if cand[k] != want {
			return false
		}
	}
	return true
}

func propsMatch(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
