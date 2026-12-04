// Tree, trunk/foliage placer, minimum-size, decorator, huge mushroom, and
// fallen-tree configured-feature types, datapack specs, and parsers.
package worldgen

import (
	"encoding/json"
	"fmt"
)

// TreeFeatureConfig mirrors TreeConfiguration, whose fields `javap -p` lists as
// exactly: trunk_provider, trunk_placer, foliage_provider, foliage_placer,
// decorators, minimum_size, ignore_vines, below_trunk_provider, root_placer.
//
// The shape of this struct was a bug before it was an omission. trunk_placer and
// foliage_placer used to hold plain ints, but the taiga placers carry int
// providers - pine's `height`, spruce's `offset`, mega_pine's `crown_height` are
// all `uniform` objects - so `minecraft:pine` and `minecraft:spruce` failed to
// decode outright, while mega_pine and mega_spruce decoded "successfully" with
// radius 0 and height 0 silently filled in from absent fields. One failure was
// loud and one was invisible, and only the loud one looked like a bug.
type TreeFeatureConfig struct {
	TrunkProvider      TreeBlockProvider `json:"trunk_provider"`
	FoliageProvider    TreeBlockProvider `json:"foliage_provider"`
	BelowTrunkProvider json.RawMessage   `json:"below_trunk_provider"`
	TrunkPlacer        TreeTrunkPlacer   `json:"trunk_placer"`
	FoliagePlacer      TreeFoliagePlacer `json:"foliage_placer"`
	MinimumSize        TreeMinimumSize   `json:"minimum_size"`
	IgnoreVines        bool              `json:"ignore_vines"`
	Decorators         []TreeDecorator   `json:"decorators"`
	RootPlacer         json.RawMessage   `json:"root_placer"`
}

// TreeBlockProvider is one of the three state-supplier shapes the tree configs
// actually use, measured across the 39 configured trees: trunk_provider is always
// simple_state_provider, foliage_provider is simple except azalea_tree which is a
// weighted_state_provider, and below_trunk_provider is rule_based_state_provider
// except once. Only the simple form carries `state`, so the field may be empty for
// the others and is not treated as a defect - but the type itself must be known.
type TreeBlockProvider struct {
	Type  string          `json:"type"`
	State BlockState      `json:"state"`
	Raw   json.RawMessage `json:"-"`
}

// knownStateProviders is again measured rather than remembered.
var knownStateProviders = map[string]bool{
	"minecraft:simple_state_provider":         true,
	"minecraft:weighted_state_provider":       true,
	"minecraft:rule_based_state_provider":     true,
	"minecraft:randomized_int_state_provider": true,
	"minecraft:rotated_block_provider":        true,
	"minecraft:noise_provider":                true,
	"minecraft:dual_noise_provider":           true,
	"minecraft:noise_threshold_provider":      true,
}

type parsedPlacerFields struct {
	scalars   map[string]int
	floats    map[string]float64
	providers map[string]NestedIntProvider
}

type TreeTrunkPlacer struct {
	Type   string
	Fields map[string]json.RawMessage
	parsed *parsedPlacerFields
}

type TreeFoliagePlacer struct {
	Type   string
	Fields map[string]json.RawMessage
	parsed *parsedPlacerFields
}

// UnmarshalJSON peels "type" off and keeps every other member verbatim, so no
// field can be lost by not being declared.
func (p *TreeTrunkPlacer) UnmarshalJSON(raw []byte) error {
	return unmarshalPlacer(raw, &p.Type, &p.Fields, &p.parsed)
}

func (p *TreeFoliagePlacer) UnmarshalJSON(raw []byte) error {
	return unmarshalPlacer(raw, &p.Type, &p.Fields, &p.parsed)
}

func unmarshalPlacer(raw []byte, typ *string, fields *map[string]json.RawMessage, parsed **parsedPlacerFields) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	name, ok := all["type"]
	if !ok {
		return fmt.Errorf("placer has no type field")
	}
	if err := json.Unmarshal(name, typ); err != nil {
		return err
	}
	delete(all, "type")
	*fields = all
	pf := &parsedPlacerFields{
		scalars:   make(map[string]int, len(all)),
		floats:    make(map[string]float64, len(all)),
		providers: make(map[string]NestedIntProvider, len(all)),
	}
	for k, v := range all {
		var n int
		if err := json.Unmarshal(v, &n); err == nil {
			pf.scalars[k] = n
		}
		var f float64
		if err := json.Unmarshal(v, &f); err == nil {
			pf.floats[k] = f
		}
		if prov, err := parseNestedIntProvider(v); err == nil {
			pf.providers[k] = prov
		}
	}
	*parsed = pf
	return nil
}

// Scalar reads a field the data holds as a plain number; Provider reads one as an
// int provider, which also accepts a bare int as a draw-free constant.
func (p TreeTrunkPlacer) Scalar(name string) (int, bool) {
	if p.parsed != nil {
		v, ok := p.parsed.scalars[name]
		return v, ok
	}
	return scalarField(p.Fields, name)
}

func (p TreeFoliagePlacer) Scalar(name string) (int, bool) {
	if p.parsed != nil {
		v, ok := p.parsed.scalars[name]
		return v, ok
	}
	return scalarField(p.Fields, name)
}

func (p TreeTrunkPlacer) Float(name string) (float64, bool) {
	if p.parsed != nil {
		v, ok := p.parsed.floats[name]
		return v, ok
	}
	raw, ok := p.Fields[name]
	if !ok {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	return f, true
}

func (p TreeFoliagePlacer) Float(name string) (float64, bool) {
	if p.parsed != nil {
		v, ok := p.parsed.floats[name]
		return v, ok
	}
	raw, ok := p.Fields[name]
	if !ok {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	return f, true
}

func (p TreeTrunkPlacer) Provider(name string) (NestedIntProvider, bool, error) {
	if p.parsed != nil {
		if prov, ok := p.parsed.providers[name]; ok {
			return prov, true, nil
		}
		if _, exists := p.Fields[name]; !exists {
			return NestedIntProvider{}, false, nil
		}
	}
	return providerField(p.Fields, name)
}

func (p TreeFoliagePlacer) Provider(name string) (NestedIntProvider, bool, error) {
	if p.parsed != nil {
		if prov, ok := p.parsed.providers[name]; ok {
			return prov, true, nil
		}
		if _, exists := p.Fields[name]; !exists {
			return NestedIntProvider{}, false, nil
		}
	}
	return providerField(p.Fields, name)
}

func scalarField(fields map[string]json.RawMessage, name string) (int, bool) {
	raw, ok := fields[name]
	if !ok {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	return n, true
}

func providerField(fields map[string]json.RawMessage, name string) (NestedIntProvider, bool, error) {
	raw, ok := fields[name]
	if !ok {
		return NestedIntProvider{}, false, nil
	}
	parsed, err := parseNestedIntProvider(raw)
	if err != nil {
		return NestedIntProvider{}, true, err
	}
	return parsed, true, nil
}

// TreeMinimumSize is two_layers or three_layers - 34 and 5 uses respectively in
// this pack - and keeps its fields raw for the same reason the placers do.
type TreeMinimumSize struct {
	Type   string
	Fields map[string]json.RawMessage

	parsed              bool
	limit               int
	hasLimit            bool
	lowerSize           int
	upperSize           int
	upperLimit          int
	middleSize          int
	minClippedHeight    int
	hasMinClippedHeight bool
}

func (m *TreeMinimumSize) UnmarshalJSON(raw []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	name, ok := all["type"]
	if !ok {
		return fmt.Errorf("minimum_size has no type field")
	}
	if err := json.Unmarshal(name, &m.Type); err != nil {
		return err
	}
	delete(all, "type")
	m.Fields = all
	m.parsed = true
	if v, ok := scalarField(all, "limit"); ok {
		m.limit, m.hasLimit = v, true
	} else if v, ok := scalarField(all, "min_limit"); ok {
		m.limit, m.hasLimit = v, true
	} else if m.Type == "minecraft:two_layers_feature_size" || m.Type == "minecraft:three_layers_feature_size" {
		m.limit, m.hasLimit = 1, true
	}
	m.lowerSize, _ = scalarField(all, "lower_size")
	if v, ok := scalarField(all, "upper_size"); ok {
		m.upperSize = v
	} else {
		m.upperSize = 1
	}
	if v, ok := scalarField(all, "upper_limit"); ok {
		m.upperLimit = v
	} else {
		m.upperLimit = 1
	}
	if v, ok := scalarField(all, "middle_size"); ok {
		m.middleSize = v
	} else {
		m.middleSize = 1
	}
	if _, exists := all["min_clipped_height"]; exists {
		m.minClippedHeight, m.hasMinClippedHeight = scalarField(all, "min_clipped_height")
	}
	return nil
}

// SizeAtHeight is FeatureSize.getSizeAtHeight(height, selfHeight). Two facts are
// worth stating because both contradict the parameter names. The callers in
// TreeFeature.getMaxFreeTreeHeight pass (selfHeight, height) - the arguments are in
// the other order from the declaration - and each implementation reads only its
// SECOND parameter, so the value that matters is the y offset from the origin and
// the configured trunk height is ignored by two_layers entirely.
func (m TreeMinimumSize) SizeAtHeight(height, selfHeight int) int {
	if m.parsed {
		limit := m.limit
		if !m.hasLimit {
			limit = 1
		}
		if selfHeight < limit {
			return m.lowerSize
		}
		switch m.Type {
		case "minecraft:two_layers_feature_size":
			return m.upperSize
		case "minecraft:three_layers_feature_size":
			if selfHeight >= height-m.upperLimit {
				return m.upperSize
			}
			return m.middleSize
		}
		return 0
	}
	limit, ok := m.Limit()
	if !ok {
		limit = 1
	}
	lower, _ := scalarField(m.Fields, "lower_size")
	upper, ok := scalarField(m.Fields, "upper_size")
	if !ok {
		upper = 1
	}
	if selfHeight < limit {
		return lower
	}
	switch m.Type {
	case "minecraft:two_layers_feature_size":
		return upper
	case "minecraft:three_layers_feature_size":
		upperLimit, ok := scalarField(m.Fields, "upper_limit")
		if !ok {
			upperLimit = 1
		}
		if selfHeight >= height-upperLimit {
			return upper
		}
		middle, ok := scalarField(m.Fields, "middle_size")
		if !ok {
			middle = 1
		}
		return middle
	}
	return 0
}

// MinClippedHeight is FeatureSize.minClippedHeight: the optional min_clipped_height
// member, present on exactly one kind of tree in the pack. It is what lets a trunk be
// cut short and still place, instead of being refused.
func (m TreeMinimumSize) MinClippedHeight() (int, bool) {
	if m.parsed {
		return m.minClippedHeight, m.hasMinClippedHeight
	}
	if _, ok := m.Fields["min_clipped_height"]; !ok {
		return 0, false
	}
	value, ok := scalarField(m.Fields, "min_clipped_height")
	return value, ok
}

// Limit answers the one thing the size check needs from either variant; the two
// types spell the field differently, which is why it is looked up by name.
func (m TreeMinimumSize) Limit() (int, bool) {
	if m.parsed {
		return m.limit, m.hasLimit
	}
	if v, ok := scalarField(m.Fields, "limit"); ok {
		return v, true
	}
	if v, ok := scalarField(m.Fields, "min_limit"); ok {
		return v, true
	}
	if m.Type == "minecraft:two_layers_feature_size" || m.Type == "minecraft:three_layers_feature_size" {
		return 1, true
	}
	return 0, false
}

// TreeDecorator is one entry of a tree's decorators list. The type is what the
// replay dispatches on; every other member is kept raw because each decorator reads
// a different one - beehive a probability, alter_ground a block state provider - and
// a shared typed struct would have to know all of them.
type TreeDecorator struct {
	Type       string
	Fields     map[string]json.RawMessage
	scalars    map[string]int
	floats     map[string]float64
	directions map[string][]string
}

func (d *TreeDecorator) UnmarshalJSON(data []byte) error {
	var slots map[string]json.RawMessage
	if err := json.Unmarshal(data, &slots); err != nil {
		return err
	}
	out := TreeDecorator{
		Fields:     make(map[string]json.RawMessage, len(slots)),
		scalars:    make(map[string]int, len(slots)),
		floats:     make(map[string]float64, len(slots)),
		directions: make(map[string][]string, len(slots)),
	}
	for name, raw := range slots {
		if name == "type" {
			if err := json.Unmarshal(raw, &out.Type); err != nil {
				return err
			}
			continue
		}
		out.Fields[name] = raw
		var n int
		if err := json.Unmarshal(raw, &n); err == nil {
			out.scalars[name] = n
		}
		var f float64
		if err := json.Unmarshal(raw, &f); err == nil {
			out.floats[name] = f
		}
		var dirs []string
		if err := json.Unmarshal(raw, &dirs); err == nil && len(dirs) > 0 {
			out.directions[name] = dirs
		}
	}
	*d = out
	return nil
}

// Float reads a scalar member of a decorator, which is how beehive's probability
// arrives.
func (d TreeDecorator) Float(name string) (float64, bool) {
	if d.floats != nil {
		v, ok := d.floats[name]
		return v, ok
	}
	raw, ok := d.Fields[name]
	if !ok {
		return 0, false
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	return value, true
}

// Scalar reads an integer member of a decorator, such as place_on_ground's tries,
// radius, and height.
func (d TreeDecorator) Scalar(name string) (int, bool) {
	if d.scalars != nil {
		v, ok := d.scalars[name]
		return v, ok
	}
	return scalarField(d.Fields, name)
}

// Provider returns a decorator's raw member for the caller to resolve; evaluating a
// block state provider needs a world, which this package does not have.
func (d TreeDecorator) Provider(name string) (json.RawMessage, bool) {
	raw, ok := d.Fields[name]
	return raw, ok && len(raw) > 0
}

// Directions reads a non-empty string list member of a decorator, which is how
// attached_to_logs's directions arrives.
func (d TreeDecorator) Directions(name string) ([]string, bool) {
	if d.directions != nil {
		v, ok := d.directions[name]
		return v, ok
	}
	raw, ok := d.Fields[name]
	if !ok {
		return nil, false
	}
	var dirs []string
	if err := json.Unmarshal(raw, &dirs); err != nil || len(dirs) == 0 {
		return nil, false
	}
	return dirs, true
}

// HugeMushroomFeatureConfig mirrors HugeMushroomFeatureConfiguration, shared by
// huge_red_mushroom and huge_brown_mushroom.
type HugeMushroomFeatureConfig struct {
	CapProvider   json.RawMessage `json:"cap_provider"`
	StemProvider  json.RawMessage `json:"stem_provider"`
	FoliageRadius int             `json:"foliage_radius"`
	CanPlaceOn    json.RawMessage `json:"can_place_on"`
}

// FallenTreeFeatureConfig mirrors FallenTreeConfiguration.
type FallenTreeFeatureConfig struct {
	TrunkProvider   json.RawMessage
	LogLength       NestedIntProvider
	StumpDecorators []TreeDecorator
	LogDecorators   []TreeDecorator
}

// trunkPlacerSpec and foliagePlacerSpec are the field sets of every placer type,
// measured by enumerating the 39 minecraft:tree configured features in the embedded
// pack - 9 trunk types, 11 foliage types, and for each the exact set of members it
// carries (no type in this pack omits a field its siblings have, so every entry is
// required rather than split into required/optional).
//
// These lists were first written from recollection and were wrong twice: they
// invented large_oak_foliage_placer, which does not exist; omitted acacia, bush,
// jungle and mega_jungle; and gave spruce a `height` it has never had while hiding
// its real `trunk_height`. TestTreePlacerSpecMatchesThePack therefore re-derives
// them from the data on every run instead of trusting the comment above them.
var trunkPlacerSpec = map[string][]string{
	"minecraft:straight_trunk_placer":          {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:dark_oak_trunk_placer":          {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:fancy_trunk_placer":             {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:forking_trunk_placer":           {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:giant_trunk_placer":             {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:mega_jungle_trunk_placer":       {"base_height", "height_rand_a", "height_rand_b"},
	"minecraft:bending_trunk_placer":           {"base_height", "bend_length", "height_rand_a", "height_rand_b", "min_height_for_leaves"},
	"minecraft:cherry_trunk_placer":            {"base_height", "branch_count", "branch_end_offset_from_top", "branch_horizontal_length", "branch_start_offset_from_top", "height_rand_a", "height_rand_b"},
	"minecraft:upwards_branching_trunk_placer": {"base_height", "can_grow_through", "extra_branch_length", "extra_branch_steps", "height_rand_a", "height_rand_b", "place_branch_per_log_probability"},
}

var foliagePlacerSpec = map[string][]string{
	"minecraft:acacia_foliage_placer":        {"offset", "radius"},
	"minecraft:blob_foliage_placer":          {"height", "offset", "radius"},
	"minecraft:bush_foliage_placer":          {"height", "offset", "radius"},
	"minecraft:cherry_foliage_placer":        {"corner_hole_chance", "hanging_leaves_chance", "hanging_leaves_extension_chance", "height", "offset", "radius", "wide_bottom_layer_hole_chance"},
	"minecraft:dark_oak_foliage_placer":      {"offset", "radius"},
	"minecraft:fancy_foliage_placer":         {"height", "offset", "radius"},
	"minecraft:jungle_foliage_placer":        {"height", "offset", "radius"},
	"minecraft:mega_pine_foliage_placer":     {"crown_height", "offset", "radius"},
	"minecraft:pine_foliage_placer":          {"height", "offset", "radius"},
	"minecraft:random_spread_foliage_placer": {"foliage_height", "leaf_placement_attempts", "offset", "radius"},
	"minecraft:spruce_foliage_placer":        {"offset", "radius", "trunk_height"},
}

// validateBlockProvider requires a recognised supplier type, and requires an
// actual state only for the simple form - the weighted and rule-based shapes carry
// their states inside entries/rules, which is why demanding State.Name here would
// have rejected azalea_tree.
func validateBlockProvider(feature, slot string, p TreeBlockProvider) error {
	if !knownStateProviders[p.Type] {
		return fmt.Errorf("worldgen: %s: %s has unmodelled provider type %q", feature, slot, p.Type)
	}
	if p.Type == "minecraft:simple_state_provider" && p.State.Name == "" {
		return fmt.Errorf("worldgen: %s: %s is simple_state_provider without a state", feature, slot)
	}
	return nil
}

// validatePlacer checks a placer against its spec: a type the pack does not have is
// an error, a field the type does not carry is an error, a missing one is an error,
// and any object-shaped field must parse as an int provider. Without the last
// check, an unreadable provider would arrive as the zero value - which is exactly
// how mega_pine used to report a radius of 0.
func validatePlacer(feature, kind string, typ string, fields map[string]json.RawMessage, spec map[string][]string) error {
	want, ok := spec[typ]
	if !ok {
		return fmt.Errorf("worldgen: %s has an unmodelled %s type %q", feature, kind, typ)
	}
	for _, name := range want {
		if _, present := fields[name]; !present {
			return fmt.Errorf("worldgen: %s: %s is missing %s", feature, typ, name)
		}
	}
	for name, raw := range fields {
		found := false
		for _, w := range want {
			if w == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("worldgen: %s: %s carries %q, which is not a field this build models for it", feature, typ, name)
		}
		if len(raw) > 0 && raw[0] == '{' {
			if _, err := parseNestedIntProvider(raw); err != nil {
				return fmt.Errorf("worldgen: %s: %s.%s is not a readable int provider: %w", feature, typ, name, err)
			}
		}
	}
	return nil
}

var defaultBelowTrunkProvider = json.RawMessage(`{"type":"minecraft:rule_based_state_provider","rules":[{"if_true":{"type":"minecraft:not","predicate":{"type":"minecraft:matching_block_tag","tag":"minecraft:cannot_replace_below_tree_trunk"}},"then":{"type":"minecraft:simple_state_provider","state":{"Name":"minecraft:dirt"}}}]}`)

func (s *FeatureSet) Tree(name string) (TreeFeatureConfig, error) {
	if v, ok := s.getCachedConfig("tree", name); ok {
		return v.(TreeFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:tree" {
		return TreeFeatureConfig{}, fmt.Errorf("worldgen: %s is not a tree feature", name)
	}
	var config TreeFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return TreeFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if len(config.BelowTrunkProvider) == 0 {
		config.BelowTrunkProvider = defaultBelowTrunkProvider
	}
	var rawSlots struct {
		TrunkProvider   json.RawMessage `json:"trunk_provider"`
		FoliageProvider json.RawMessage `json:"foliage_provider"`
	}
	if err := json.Unmarshal(configured.Config, &rawSlots); err == nil {
		config.TrunkProvider.Raw = rawSlots.TrunkProvider
		config.FoliageProvider.Raw = rawSlots.FoliageProvider
	}
	if err := validateBlockProvider(name, "trunk_provider", config.TrunkProvider); err != nil {
		return TreeFeatureConfig{}, err
	}
	if err := validateBlockProvider(name, "foliage_provider", config.FoliageProvider); err != nil {
		return TreeFeatureConfig{}, err
	}
	if err := validatePlacer(name, "trunk_placer", config.TrunkPlacer.Type, config.TrunkPlacer.Fields, trunkPlacerSpec); err != nil {
		return TreeFeatureConfig{}, err
	}
	if err := validatePlacer(name, "foliage_placer", config.FoliagePlacer.Type, config.FoliagePlacer.Fields, foliagePlacerSpec); err != nil {
		return TreeFeatureConfig{}, err
	}
	switch config.MinimumSize.Type {
	case "":
	case "minecraft:two_layers_feature_size", "minecraft:three_layers_feature_size":
	default:
		return TreeFeatureConfig{}, fmt.Errorf("worldgen: %s has unsupported minimum_size %q", name, config.MinimumSize.Type)
	}
	for _, d := range config.Decorators {
		if d.Type == "" {
			return TreeFeatureConfig{}, fmt.Errorf("worldgen: %s has a decorator without a type", name)
		}
	}
	s.setCachedConfig("tree", name, config)
	return config, nil
}

func (s *FeatureSet) HugeMushroom(name string) (HugeMushroomFeatureConfig, error) {
	if v, ok := s.getCachedConfig("huge_mushroom", name); ok {
		return v.(HugeMushroomFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || (configured.Type != "minecraft:huge_red_mushroom" && configured.Type != "minecraft:huge_brown_mushroom") {
		return HugeMushroomFeatureConfig{}, fmt.Errorf("worldgen: %s is not a huge mushroom feature", name)
	}
	config := HugeMushroomFeatureConfig{FoliageRadius: 2}
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return HugeMushroomFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if len(config.CapProvider) == 0 || len(config.StemProvider) == 0 || len(config.CanPlaceOn) == 0 {
		return HugeMushroomFeatureConfig{}, fmt.Errorf("worldgen: invalid huge mushroom %s", name)
	}
	s.setCachedConfig("huge_mushroom", name, config)
	return config, nil
}

func (s *FeatureSet) FallenTree(name string) (FallenTreeFeatureConfig, error) {
	if v, ok := s.getCachedConfig("fallen_tree", name); ok {
		return v.(FallenTreeFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:fallen_tree" {
		return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: %s is not a fallen tree feature", name)
	}
	var raw struct {
		TrunkProvider   json.RawMessage `json:"trunk_provider"`
		LogLength       json.RawMessage `json:"log_length"`
		StumpDecorators []TreeDecorator `json:"stump_decorators"`
		LogDecorators   []TreeDecorator `json:"log_decorators"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if len(raw.TrunkProvider) == 0 || len(raw.LogLength) == 0 {
		return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: invalid fallen tree %s", name)
	}
	length, err := parseNestedIntProvider(raw.LogLength)
	if err != nil {
		return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: %s log_length: %w", name, err)
	}
	for _, d := range raw.StumpDecorators {
		if d.Type == "" {
			return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: %s has a stump decorator without a type", name)
		}
	}
	for _, d := range raw.LogDecorators {
		if d.Type == "" {
			return FallenTreeFeatureConfig{}, fmt.Errorf("worldgen: %s has a log decorator without a type", name)
		}
	}
	config := FallenTreeFeatureConfig{
		TrunkProvider:   raw.TrunkProvider,
		LogLength:       length,
		StumpDecorators: raw.StumpDecorators,
		LogDecorators:   raw.LogDecorators,
	}
	s.setCachedConfig("fallen_tree", name, config)
	return config, nil
}

// fieldIn reports whether name appears in a measured field set.
func fieldIn(fields []string, name string) bool {
	for _, f := range fields {
		if f == name {
			return true
		}
	}
	return false
}
