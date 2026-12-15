package blockstate

import (
	"maps"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

// Exported special-state bitflags matching stateSpecialTable.
const (
	SpecialAir           uint8 = specialAir
	SpecialLava          uint8 = specialLava
	SpecialNonSpawnFloor uint8 = specialNonSpawnFloor
)

// EnsureInitialized builds the embedded blocks.json lookup tables if not
// already built. Safe for concurrent use.
func EnsureInitialized() {
	stateByIDOnce.Do(buildStateTable)
}

// StateByIDTable returns the immutable per-state name/properties array.
// Calls EnsureInitialized automatically.
func StateByIDTable() *[TotalBlockStates]StateName {
	stateByIDOnce.Do(buildStateTable)
	return &stateByIDTable
}

// StateSpecialTable returns the immutable per-state special flags array
// (SpecialAir / SpecialLava / SpecialNonSpawnFloor).
func StateSpecialTable() *[TotalBlockStates]uint8 {
	stateByIDOnce.Do(buildStateTable)
	return &stateSpecialTable
}

// IDsByName returns the immutable map of canonical block name -> all state IDs.
func IDsByName() map[string][]uint16 {
	stateByIDOnce.Do(buildStateTable)
	return idsByName
}

// DefaultByName returns the immutable map of canonical block name -> default state ID.
func DefaultByName() map[string]uint16 {
	stateByIDOnce.Do(buildStateTable)
	return defaultByName
}

// BlockLookupByName returns the immutable property-axis lookup table per block name.
func BlockLookupByName() map[string]*BlockStateLookup {
	stateByIDOnce.Do(buildStateTable)
	return blockLookupByName
}

// BlocksReportJSON returns the raw embedded vanilla blocks.json bytes.
func BlocksReportJSON() []byte { return blocksReportJSON }

// StateLabel returns the block name of a state ID for diagnostics, or
// "unknown" for IDs outside the table.
func StateLabel(id uint16) string { return stateLabel(id) }

// StateByID looks up the canonical name and property map for a block-state ID.
func StateByID(id uint16) (StateName, bool) { return stateByID(id) }

// IsNonSpawnFloorName reports whether block name is unsuitable as an entity spawn floor.
func IsNonSpawnFloorName(name string) bool { return isNonSpawnFloorName(name) }

// SupportsEntitySpawn reports whether block state ID can support entity spawning.
func SupportsEntitySpawn(id uint16) bool { return supportsEntitySpawn(id) }

// BlockPaletteEntry builds a deterministic vanilla NBT palette compound for id.
func BlockPaletteEntry(id uint16) *nbt.Compound { return blockPaletteEntry(id) }

// NameToStateID resolves a canonical block name + optional property overrides
// into its numeric block-state ID.
func NameToStateID(name string, props map[string]string) (uint16, bool) {
	return nameToStateID(name, props)
}

// PropsMatchOverlay reports whether cand equals base overlaid with overrides.
func PropsMatchOverlay(cand, base, overrides map[string]string) bool {
	return propsMatchOverlay(cand, base, overrides)
}

// PropsMatch reports whether two property maps have identical key/value pairs.
func PropsMatch(a, b map[string]string) bool { return propsMatch(a, b) }

// BlockName returns the canonical block identifier for a block state ID,
// or "" if unknown.
func BlockName(state uint16) string {
	info, ok := stateByID(state)
	if !ok {
		return ""
	}
	return info.Name
}

// BlockProperties returns a defensive copy of the property map for state
// (or nil if state has no properties).
func BlockProperties(state uint16) map[string]string {
	info, ok := stateByID(state)
	if !ok || len(info.Properties) == 0 {
		return nil
	}
	return maps.Clone(info.Properties)
}

// WithBlockProperty returns the state ID for the same block as state with one
// property key overridden to val.
func WithBlockProperty(state uint16, key, val string) (uint16, bool) {
	stateByIDOnce.Do(buildStateTable)
	if int(state) >= totalBlockStates {
		return StateAir, false
	}
	info := stateByIDTable[state]
	if info.Name == "" {
		return StateAir, false
	}
	lookup := blockLookupByName[info.Name]
	if lookup == nil {
		if id, ok := defaultByName[info.Name]; ok {
			return id, true
		}
		return StateAir, false
	}
	return LookupSinglePropOverride(lookup, info.Properties, key, val)
}

// BlockStateByName resolves a block name and optional properties to its state ID.
func BlockStateByName(name string, props map[string]string) (uint16, bool) {
	return nameToStateID(name, props)
}

// IsAirState reports whether state is air, cave_air, or void_air.
func IsAirState(state uint16) bool {
	if state == StateAir {
		return true
	}
	stateByIDOnce.Do(buildStateTable)
	return int(state) < totalBlockStates && stateSpecialTable[state]&specialAir != 0
}

func isAirState(state uint16) bool { return IsAirState(state) }

// IsBlockNamed reports whether state belongs to canonical block name want.
func IsBlockNamed(state uint16, want string) bool {
	stateByIDOnce.Do(buildStateTable)
	return int(state) < totalBlockStates && stateByIDTable[state].Name == want
}

func isBlockNamed(state uint16, want string) bool { return IsBlockNamed(state, want) }

// NormalizeResourceID trims and lowercases a resource location, prepending
// "minecraft:" if no namespace is present.
func NormalizeResourceID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

func normalizeResourceID(id string) string { return NormalizeResourceID(id) }

// LookupSinglePropOverride resolves a single-property override on an existing
// BlockStateLookup table without allocating an intermediate property map.
func LookupSinglePropOverride(lookup *BlockStateLookup, props map[string]string, key, value string) (uint16, bool) {
	if lookup == nil {
		return StateAir, false
	}
	idx := 0
	for i := range lookup.Axes {
		ax := &lookup.Axes[i]
		valIdx := ax.DefaultIdx
		var override string
		var present bool
		if ax.Key == key {
			override = value
			present = true
		} else if props != nil {
			override, present = props[ax.Key]
		}
		if present {
			if ax.ValueMap != nil {
				vi, ok := ax.ValueMap[override]
				if !ok {
					return lookup.DefaultID, true
				}
				valIdx = vi
			} else {
				found := -1
				for j, v := range ax.Values {
					if v == override {
						found = j
						break
					}
				}
				if found < 0 {
					return lookup.DefaultID, true
				}
				valIdx = found
			}
		}
		idx += valIdx * ax.Stride
	}
	if idx < len(lookup.Table) {
		if encoded := lookup.Table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.DefaultID, true
}

// Block registry numeric ID <-> canonical name table (BuiltInRegistries.BLOCK).
var (
	blockRegOnce     sync.Once
	blockNameToRegID map[string]int32
	blockRegIDToName []string
)

func buildBlockRegistryTable() {
	stateByIDOnce.Do(buildStateTable)
	type entry struct {
		name  string
		minID uint16
	}
	entries := make([]entry, 0, len(idsByName))
	for name, states := range idsByName {
		if len(states) == 0 {
			continue
		}
		minID := states[0]
		for _, id := range states[1:] {
			if id < minID {
				minID = id
			}
		}
		entries = append(entries, entry{name: name, minID: minID})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].minID < entries[j].minID
	})
	blockNameToRegID = make(map[string]int32, len(entries))
	blockRegIDToName = make([]string, len(entries))
	for i, e := range entries {
		blockNameToRegID[e.name] = int32(i)
		blockRegIDToName[i] = e.name
	}
}

// BlockRegistryID returns the 0-based BuiltInRegistries.BLOCK numeric ID for a
// canonical block identifier (e.g. "minecraft:stone" -> 1).
func BlockRegistryID(name string) (int32, bool) {
	blockRegOnce.Do(buildBlockRegistryTable)
	id, ok := blockNameToRegID[NormalizeItemName(name)]
	return id, ok
}

// BlockRegistryName returns the canonical block identifier for a 0-based
// BuiltInRegistries.BLOCK numeric ID.
func BlockRegistryName(id int32) (string, bool) {
	blockRegOnce.Do(buildBlockRegistryTable)
	if id < 0 || int(id) >= len(blockRegIDToName) {
		return "", false
	}
	return blockRegIDToName[id], true
}

// IsWoodenBlockName reports whether a canonical block name is a wooden block
// for tool/sound classification.
func IsWoodenBlockName(name string) bool { return isWoodenBlockName(name) }

// IsPickaxeMineableBlockName reports whether a canonical block name is mineable
// with a pickaxe.
func IsPickaxeMineableBlockName(name string) bool { return isPickaxeMineableBlockName(name) }

// HasEmptyCollisionShape reports whether a block state has no collision box.
func HasEmptyCollisionShape(state uint16, name string, props map[string]string) bool {
	return hasEmptyCollisionShape(state, name, props)
}

// ExpandBlockTagNames recursively expands tag references (e.g. "#minecraft:logs")
// with cycle protection.
func ExpandBlockTagNames(rawByTag map[string][]string, tag string, visiting map[string]bool) []string {
	return expandBlockTagNames(rawByTag, tag, visiting)
}

// EnsureBlockTagsLoaded initializes the vanilla block-tag lookup tables once.
func EnsureBlockTagsLoaded() { ensureBlockTagsLoaded() }

// ItemToBlockTable returns the immutable item network ID -> default block state map.
func ItemToBlockTable() map[int32]uint16 { return itemToBlock }

// ParseBlocksJSONInto parses a blocks.json report into the provided tables.
func ParseBlocksJSONInto(
	data []byte,
	byID *[TotalBlockStates]StateName,
	special *[TotalBlockStates]uint8,
) (map[string][]uint16, map[string]uint16, map[string]*BlockStateLookup, error) {
	return parseBlocksJSONInto(data, byID, special)
}

// JSONScanner is a zero-reflection streaming JSON scanner used by embedded
// vanilla asset loaders (blocks.json, biome_parameters.json).
type JSONScanner struct {
	inner jsonScanner
}

// NewJSONScanner constructs a JSONScanner positioned at offset 0 of data.
func NewJSONScanner(data []byte) JSONScanner {
	return JSONScanner{inner: jsonScanner{data: data}}
}

func (s *JSONScanner) Pos() int                             { return s.inner.pos }
func (s *JSONScanner) Advance()                             { s.inner.pos++ }
func (s *JSONScanner) SkipWS()                              { s.inner.skipWS() }
func (s *JSONScanner) Peek() (byte, bool)                   { return s.inner.peek() }
func (s *JSONScanner) Expect(want byte) error               { return s.inner.expect(want) }
func (s *JSONScanner) ExpectEOF() error                     { return s.inner.expectEOF() }
func (s *JSONScanner) ReadNull() bool                       { return s.inner.readNull() }
func (s *JSONScanner) ReadStringRaw() ([]byte, bool, error) { return s.inner.readStringRaw() }
func (s *JSONScanner) ReadBool() (bool, error)              { return s.inner.readBool() }
func (s *JSONScanner) ReadInt() (int, error)                { return s.inner.readInt() }
func (s *JSONScanner) ReadFloat64() (float64, error)        { return s.inner.readFloat64() }
func (s *JSONScanner) SkipValue() error                     { return s.inner.skipValue() }
