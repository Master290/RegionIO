// Configured-feature JSON config types and FeatureSet decoders for ores,
// disks, geodes, dripstone, sculk, vegetation, block columns, selectors,
// springs, fossils, spikes, root systems, and Nether features.
package worldgen

import (
	"encoding/json"
	"fmt"
)

type OreFeatureConfig struct {
	Size               int
	DiscardAirExposure float64 `json:"discard_chance_on_air_exposure"`
	Targets            []OreTarget
}

type OreTarget struct {
	State struct {
		Name string `json:"Name"`
	} `json:"state"`
	Target struct {
		PredicateType string `json:"predicate_type"`
		Tag           string `json:"tag"`
		Block         string `json:"block"`
	} `json:"target"`
}

func (s *FeatureSet) Ore(name string) (OreFeatureConfig, error) {
	if v, ok := s.getCachedConfig("ore", name); ok {
		return v.(OreFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:ore" {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: %s is not an ore feature", name)
	}
	var config OreFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.Size < 1 || len(config.Targets) == 0 {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: invalid ore config %s", name)
	}
	s.setCachedConfig("ore", name, config)
	return config, nil
}

// ScatteredOre parses a minecraft:scattered_ore configured feature.
func (s *FeatureSet) ScatteredOre(name string) (OreFeatureConfig, error) {
	if v, ok := s.getCachedConfig("scattered_ore", name); ok {
		return v.(OreFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:scattered_ore" {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: %s is not a scattered ore feature", name)
	}
	var config OreFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.Size < 1 || len(config.Targets) == 0 {
		return OreFeatureConfig{}, fmt.Errorf("worldgen: invalid scattered ore config %s", name)
	}
	s.setCachedConfig("scattered_ore", name, config)
	return config, nil
}

// DiskFeatureConfig is the subset of DiskFeature used by overworld disks.
// Radius is an inclusive uniform integer provider in the vanilla datapack.
type DiskFeatureConfig struct {
	HalfHeight           int
	RadiusMin, RadiusMax int
	State                BlockState
	Fallback             BlockState
	Rules                []DiskStateRule
	Targets              []string
}

type DiskStateRule struct {
	IfTrue json.RawMessage
	Then   BlockState
}

func (s *FeatureSet) Disk(name string) (DiskFeatureConfig, error) {
	if v, ok := s.getCachedConfig("disk", name); ok {
		return v.(DiskFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:disk" {
		return DiskFeatureConfig{}, fmt.Errorf("worldgen: %s is not a disk feature", name)
	}
	var raw struct {
		HalfHeight int `json:"half_height"`
		Radius     struct {
			Min int `json:"min_inclusive"`
			Max int `json:"max_inclusive"`
		} `json:"radius"`
		StateProvider json.RawMessage `json:"state_provider"`
		Target        struct {
			Blocks json.RawMessage `json:"blocks"`
		} `json:"target"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return DiskFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	var provider struct {
		State    BlockState `json:"state"`
		Fallback struct {
			State BlockState `json:"state"`
		} `json:"fallback"`
		Rules []struct {
			Then struct {
				State BlockState `json:"state"`
			} `json:"then"`
			IfTrue json.RawMessage `json:"if_true"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw.StateProvider, &provider); err != nil {
		return DiskFeatureConfig{}, fmt.Errorf("worldgen: decode %s state provider: %w", name, err)
	}
	config := DiskFeatureConfig{
		HalfHeight: raw.HalfHeight, RadiusMin: raw.Radius.Min, RadiusMax: raw.Radius.Max,
		State: provider.State, Fallback: provider.Fallback.State,
	}
	for _, rule := range provider.Rules {
		if len(rule.IfTrue) != 0 && rule.Then.State.Name != "" {
			config.Rules = append(config.Rules, DiskStateRule{IfTrue: rule.IfTrue, Then: rule.Then.State})
		}
	}
	if config.State.Name == "" {
		config.State = config.Fallback
	}
	if config.Fallback.Name == "" {
		config.Fallback = config.State
	}
	if len(raw.Target.Blocks) == 0 {
		return DiskFeatureConfig{}, fmt.Errorf("worldgen: invalid disk target %s", name)
	}
	if raw.Target.Blocks[0] == '"' {
		var block string
		if err := json.Unmarshal(raw.Target.Blocks, &block); err != nil {
			return DiskFeatureConfig{}, err
		}
		config.Targets = []string{block}
	} else if err := json.Unmarshal(raw.Target.Blocks, &config.Targets); err != nil {
		return DiskFeatureConfig{}, err
	}
	if config.RadiusMin < 0 || config.RadiusMax < config.RadiusMin || config.State.Name == "" || len(config.Targets) == 0 {
		return DiskFeatureConfig{}, fmt.Errorf("worldgen: invalid disk config %s", name)
	}
	s.setCachedConfig("disk", name, config)
	return config, nil
}

type GeodeFeatureConfig struct {
	Outer, Middle, Inner, Filling      BlockState
	AlternateInner                     BlockState
	InnerPlacements                    []BlockState
	DistributionMin, DistributionMax   int
	OuterWallMin, OuterWallMax         int
	PointOffsetMin, PointOffsetMax     int
	MaxGenOffset, MinGenOffset         int
	FillingLayer, InnerLayer           float64
	MiddleLayer, OuterLayer            float64
	NoiseMultiplier                    float64
	InvalidBlocksThreshold             int
	CannotReplaceTag, InvalidBlocksTag string
	CrackChance, BaseCrackSize         float64
	CrackPointOffset                   int
	UseAlternateLayerChance            float64
	PlacementsRequireAlternate         bool
	UsePotentialPlacementsChance       float64
}

func (s *FeatureSet) Geode(name string) (GeodeFeatureConfig, error) {
	if v, ok := s.getCachedConfig("geode", name); ok {
		return v.(GeodeFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:geode" {
		return GeodeFeatureConfig{}, fmt.Errorf("worldgen: %s is not a geode feature", name)
	}
	var raw struct {
		Distribution struct {
			Min int `json:"min_inclusive"`
			Max int `json:"max_inclusive"`
		} `json:"distribution_points"`
		OuterWall struct {
			Min int `json:"min_inclusive"`
			Max int `json:"max_inclusive"`
		} `json:"outer_wall_distance"`
		PointOffset struct {
			Min int `json:"min_inclusive"`
			Max int `json:"max_inclusive"`
		} `json:"point_offset"`
		MinGenOffset int `json:"min_gen_offset"`
		MaxGenOffset int `json:"max_gen_offset"`
		Crack        struct {
			BaseSize    float64 `json:"base_crack_size"`
			PointOffset int     `json:"crack_point_offset"`
			Chance      float64 `json:"generate_crack_chance"`
		} `json:"crack"`
		Layers struct {
			Filling float64 `json:"filling"`
			Inner   float64 `json:"inner_layer"`
			Middle  float64 `json:"middle_layer"`
			Outer   float64 `json:"outer_layer"`
		} `json:"layers"`
		NoiseMultiplier              float64 `json:"noise_multiplier"`
		InvalidBlocksThreshold       int     `json:"invalid_blocks_threshold"`
		CannotReplace                string  `json:"cannot_replace"`
		InvalidBlocks                string  `json:"invalid_blocks"`
		UseAlternateLayerChance      float64 `json:"use_alternate_layer0_chance"`
		PlacementsRequireAlternate   bool    `json:"placements_require_layer0_alternate"`
		UsePotentialPlacementsChance float64 `json:"use_potential_placements_chance"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return GeodeFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	var wrapper struct {
		Blocks map[string]json.RawMessage `json:"blocks"`
	}
	if err := json.Unmarshal(configured.Config, &wrapper); err != nil {
		return GeodeFeatureConfig{}, err
	}
	blocks := wrapper.Blocks
	stateProvider := func(key string) BlockState {
		var provider struct {
			State BlockState `json:"state"`
		}
		_ = json.Unmarshal(blocks[key], &provider)
		return provider.State
	}
	stringValue := func(key string) string {
		var value string
		_ = json.Unmarshal(blocks[key], &value)
		return value
	}
	var innerPlacements []BlockState
	_ = json.Unmarshal(blocks["inner_placements"], &innerPlacements)
	config := GeodeFeatureConfig{
		Outer:           stateProvider("outer_layer_provider"),
		Middle:          stateProvider("middle_layer_provider"),
		Inner:           stateProvider("inner_layer_provider"),
		Filling:         stateProvider("filling_provider"),
		AlternateInner:  stateProvider("alternate_inner_layer_provider"),
		InnerPlacements: innerPlacements,
		DistributionMin: raw.Distribution.Min, DistributionMax: raw.Distribution.Max,
		OuterWallMin: raw.OuterWall.Min, OuterWallMax: raw.OuterWall.Max,
		PointOffsetMin: raw.PointOffset.Min, PointOffsetMax: raw.PointOffset.Max,
		MinGenOffset: raw.MinGenOffset, MaxGenOffset: raw.MaxGenOffset,
		FillingLayer: raw.Layers.Filling, InnerLayer: raw.Layers.Inner,
		MiddleLayer: raw.Layers.Middle, OuterLayer: raw.Layers.Outer,
		NoiseMultiplier: raw.NoiseMultiplier, InvalidBlocksThreshold: raw.InvalidBlocksThreshold,
		CannotReplaceTag: stringValue("cannot_replace"), InvalidBlocksTag: stringValue("invalid_blocks"),
		CrackChance: raw.Crack.Chance, BaseCrackSize: raw.Crack.BaseSize,
		CrackPointOffset:             raw.Crack.PointOffset,
		UseAlternateLayerChance:      raw.UseAlternateLayerChance,
		PlacementsRequireAlternate:   raw.PlacementsRequireAlternate,
		UsePotentialPlacementsChance: raw.UsePotentialPlacementsChance,
	}
	if config.Outer.Name == "" || config.Middle.Name == "" || config.Inner.Name == "" || config.Filling.Name == "" ||
		config.DistributionMin < 1 || config.DistributionMax < config.DistributionMin ||
		config.OuterWallMin < 1 || config.OuterWallMax < config.OuterWallMin ||
		config.PointOffsetMin < 0 || config.PointOffsetMax < config.PointOffsetMin ||
		config.MaxGenOffset < config.MinGenOffset || config.FillingLayer <= 0 || config.InnerLayer <= 0 ||
		config.MiddleLayer <= 0 || config.OuterLayer <= 0 || config.NoiseMultiplier < 0 ||
		config.InvalidBlocksThreshold < 0 || config.CannotReplaceTag == "" || config.InvalidBlocksTag == "" {
		return GeodeFeatureConfig{}, fmt.Errorf("worldgen: invalid geode config %s", name)
	}
	s.setCachedConfig("geode", name, config)
	return config, nil
}

type VegetationPatchFeatureConfig struct {
	Surface                  string
	DepthMin, DepthMax       int
	XZRadiusMin, XZRadiusMax int
	VerticalRange            int
	ExtraBottomBlockChance   float32
	ExtraEdgeColumnChance    float32
	VegetationChance         float32
	Ground                   BlockState
	ReplaceableTag           string
	Vegetation               FeatureRef
}

func (s *FeatureSet) VegetationPatch(name string) (VegetationPatchFeatureConfig, error) {
	if v, ok := s.getCachedConfig("vegetation_patch", name); ok {
		return v.(VegetationPatchFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:vegetation_patch" && configured.Type != "minecraft:waterlogged_vegetation_patch" {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: %s is not a vegetation patch", name)
	}
	var raw struct {
		Surface                string          `json:"surface"`
		Depth                  json.RawMessage `json:"depth"`
		XZRadius               json.RawMessage `json:"xz_radius"`
		VerticalRange          int             `json:"vertical_range"`
		ExtraBottomBlockChance float32         `json:"extra_bottom_block_chance"`
		ExtraEdgeColumnChance  float32         `json:"extra_edge_column_chance"`
		VegetationChance       float32         `json:"vegetation_chance"`
		Replaceable            string          `json:"replaceable"`
		GroundState            struct {
			State BlockState `json:"state"`
		} `json:"ground_state"`
		VegetationFeature json.RawMessage `json:"vegetation_feature"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	depth, err := parseIntProvider(raw.Depth)
	if err != nil || len(depth.Weighted) != 0 {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: %s depth: %w", name, err)
	}
	radius, err := parseIntProvider(raw.XZRadius)
	if err != nil || len(radius.Weighted) != 0 {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: %s radius: %w", name, err)
	}
	vegetation, err := s.parseFeatureRef(raw.VegetationFeature)
	if err != nil {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: %s vegetation: %w", name, err)
	}
	config := VegetationPatchFeatureConfig{
		Surface: raw.Surface, DepthMin: depth.Min, DepthMax: depth.Max,
		XZRadiusMin: radius.Min, XZRadiusMax: radius.Max, VerticalRange: raw.VerticalRange,
		ExtraBottomBlockChance: raw.ExtraBottomBlockChance, ExtraEdgeColumnChance: raw.ExtraEdgeColumnChance,
		VegetationChance: raw.VegetationChance, Ground: raw.GroundState.State,
		ReplaceableTag: raw.Replaceable, Vegetation: vegetation,
	}
	if config.Surface != "floor" && config.Surface != "ceiling" || config.DepthMin < 1 ||
		config.DepthMax < config.DepthMin || config.XZRadiusMin < 1 || config.XZRadiusMax < config.XZRadiusMin ||
		config.VerticalRange < 1 || config.Ground.Name == "" || config.ReplaceableTag == "" {
		return VegetationPatchFeatureConfig{}, fmt.Errorf("worldgen: invalid vegetation patch %s", name)
	}
	s.setCachedConfig("vegetation_patch", name, config)
	return config, nil
}

// BlockBlobFeatureConfig is the block_blob configuration: the one state to paint and
// the predicate that says the blob has found ground it may sit on. There is no radius,
// size or provider list, which is why the feature is small enough to port exactly.
type BlockBlobFeatureConfig struct {
	State      BlockState      `json:"state"`
	CanPlaceOn json.RawMessage `json:"can_place_on"`
}

// BlockBlob decodes a block_blob configured feature - forest_rock, the mossy
// cobblestone boulder of old-growth taiga and a few other biomes.
func (s *FeatureSet) BlockBlob(name string) (BlockBlobFeatureConfig, error) {
	if v, ok := s.getCachedConfig("block_blob", name); ok {
		return v.(BlockBlobFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:block_blob" {
		return BlockBlobFeatureConfig{}, fmt.Errorf("worldgen: %s is not a block blob feature", name)
	}
	var config BlockBlobFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return BlockBlobFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.State.Name == "" {
		return BlockBlobFeatureConfig{}, fmt.Errorf("worldgen: %s has a block blob without a state", name)
	}
	if len(config.CanPlaceOn) == 0 {
		return BlockBlobFeatureConfig{}, fmt.Errorf("worldgen: %s has a block blob without can_place_on", name)
	}
	s.setCachedConfig("block_blob", name, config)
	return config, nil
}

// SimpleBlockFeatureConfig is the datapack form used by simple_block. The
// provider entries retain their vanilla weights and named block properties so
// the feature can choose a state with the feature RNG at placement time, while
// Provider also supports noise_provider, noise_threshold_provider, and
// dual_noise_provider.
type SimpleBlockFeatureConfig struct {
	States   []WeightedBlockState
	Provider StateProviderSpec
}

func (s *FeatureSet) SimpleBlock(name string) (SimpleBlockFeatureConfig, error) {
	if v, ok := s.getCachedConfig("simple_block", name); ok {
		return v.(SimpleBlockFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:simple_block" {
		return SimpleBlockFeatureConfig{}, fmt.Errorf("worldgen: %s is not a simple block feature", name)
	}
	var raw struct {
		ToPlace json.RawMessage `json:"to_place"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return SimpleBlockFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	provider, err := parseStateProviderSpec(raw.ToPlace)
	if err != nil {
		return SimpleBlockFeatureConfig{}, fmt.Errorf("worldgen: decode %s provider: %w", name, err)
	}
	config := SimpleBlockFeatureConfig{Provider: provider}
	switch provider.Type {
	case "simple":
		config.States = []WeightedBlockState{{State: provider.State, Weight: 1}}
	case "weighted":
		for _, entry := range provider.Entries {
			if entry.Weight > 0 && entry.State.Name != "" {
				config.States = append(config.States, entry)
			}
		}
		if len(config.States) == 0 {
			return SimpleBlockFeatureConfig{}, fmt.Errorf("worldgen: invalid simple block feature %s", name)
		}
	case "noise", "noise_threshold", "dual_noise", "randomized_int":
		// Sampled via Provider.SampleStateAt at placement time.
	default:
		return SimpleBlockFeatureConfig{}, fmt.Errorf("worldgen: unsupported simple block provider %q", provider.Type)
	}
	s.setCachedConfig("simple_block", name, config)
	return config, nil
}

// BlockColumnLayer is one layer of a block_column: a height provider and the
// state provider for its blocks.
type BlockColumnLayer struct {
	Height   NestedIntProvider
	Provider StateProviderSpec
}

// BlockColumnFeatureConfig mirrors BlockColumnConfiguration.
type BlockColumnFeatureConfig struct {
	Direction     string // "up" | "down"
	Layers        []BlockColumnLayer
	Allowed       json.RawMessage
	PrioritizeTip bool
}

// BlockColumn parses the block_column configured feature: direction, layers
// (nested height provider + state provider), the allowed-placement predicate,
// and the tip priority.
func (s *FeatureSet) BlockColumn(name string) (BlockColumnFeatureConfig, error) {
	if v, ok := s.getCachedConfig("block_column", name); ok {
		return v.(BlockColumnFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:block_column" {
		return BlockColumnFeatureConfig{}, fmt.Errorf("worldgen: %s is not a block column", name)
	}
	var raw struct {
		Allowed   json.RawMessage `json:"allowed_placement"`
		Direction string          `json:"direction"`
		Layers    []struct {
			Height   json.RawMessage `json:"height"`
			Provider json.RawMessage `json:"provider"`
		} `json:"layers"`
		PrioritizeTip bool `json:"prioritize_tip"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return BlockColumnFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if raw.Direction != "up" && raw.Direction != "down" || len(raw.Layers) == 0 {
		return BlockColumnFeatureConfig{}, fmt.Errorf("worldgen: invalid block column %s", name)
	}
	config := BlockColumnFeatureConfig{
		Direction:     raw.Direction,
		Allowed:       raw.Allowed,
		PrioritizeTip: raw.PrioritizeTip,
		Layers:        make([]BlockColumnLayer, len(raw.Layers)),
	}
	for i, layer := range raw.Layers {
		height, err := parseNestedIntProvider(layer.Height)
		if err != nil {
			return BlockColumnFeatureConfig{}, fmt.Errorf("worldgen: %s layer %d height: %w", name, i, err)
		}
		provider, err := parseStateProviderSpec(layer.Provider)
		if err != nil {
			return BlockColumnFeatureConfig{}, fmt.Errorf("worldgen: %s layer %d provider: %w", name, i, err)
		}
		config.Layers[i] = BlockColumnLayer{Height: height, Provider: provider}
	}
	s.setCachedConfig("block_column", name, config)
	return config, nil
}

type UnderwaterMagmaFeatureConfig struct {
	FloorSearchRange           int     `json:"floor_search_range"`
	PlacementProbability       float32 `json:"placement_probability_per_valid_position"`
	PlacementRadiusAroundFloor int     `json:"placement_radius_around_floor"`
}

func (s *FeatureSet) UnderwaterMagma(name string) (UnderwaterMagmaFeatureConfig, error) {
	if v, ok := s.getCachedConfig("underwater_magma", name); ok {
		return v.(UnderwaterMagmaFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:underwater_magma" {
		return UnderwaterMagmaFeatureConfig{}, fmt.Errorf("worldgen: %s is not underwater magma", name)
	}
	var config UnderwaterMagmaFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return UnderwaterMagmaFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.FloorSearchRange < 1 || config.PlacementRadiusAroundFloor < 0 ||
		config.PlacementProbability <= 0 || config.PlacementProbability > 1 {
		return UnderwaterMagmaFeatureConfig{}, fmt.Errorf("worldgen: invalid underwater magma config %s", name)
	}
	s.setCachedConfig("underwater_magma", name, config)
	return config, nil
}

type ProbabilityFeatureConfig struct {
	Probability float32
}

func (s *FeatureSet) Probability(name string) (ProbabilityFeatureConfig, error) {
	if v, ok := s.getCachedConfig("probability", name); ok {
		return v.(ProbabilityFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || (configured.Type != "minecraft:seagrass" && configured.Type != "minecraft:bamboo") {
		return ProbabilityFeatureConfig{}, fmt.Errorf("worldgen: %s is not a probability feature", name)
	}
	var config ProbabilityFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return ProbabilityFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.Probability < 0 || config.Probability > 1 {
		return ProbabilityFeatureConfig{}, fmt.Errorf("worldgen: invalid probability %s", name)
	}
	s.setCachedConfig("probability", name, config)
	return config, nil
}

type BlockStateFeatureConfig struct {
	State BlockState `json:"state"`
}

func (s *FeatureSet) BlockStateConfig(name string) (BlockStateFeatureConfig, error) {
	if v, ok := s.getCachedConfig("block_state", name); ok {
		return v.(BlockStateFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:iceberg" {
		return BlockStateFeatureConfig{}, fmt.Errorf("worldgen: %s is not an iceberg feature", name)
	}
	var config BlockStateFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return BlockStateFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.State.Name == "" {
		return BlockStateFeatureConfig{}, fmt.Errorf("worldgen: invalid block_state config %s", name)
	}
	s.setCachedConfig("block_state", name, config)
	return config, nil
}

type FossilFeatureConfig struct {
	FossilStructures       []string `json:"fossil_structures"`
	OverlayStructures      []string `json:"overlay_structures"`
	FossilProcessors       string   `json:"fossil_processors"`
	OverlayProcessors      string   `json:"overlay_processors"`
	MaxEmptyCornersAllowed int      `json:"max_empty_corners_allowed"`
}

func (s *FeatureSet) Fossil(name string) (FossilFeatureConfig, error) {
	if v, ok := s.getCachedConfig("fossil", name); ok {
		return v.(FossilFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:fossil" {
		return FossilFeatureConfig{}, fmt.Errorf("worldgen: %s is not a fossil feature", name)
	}
	var config FossilFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return FossilFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if len(config.FossilStructures) == 0 || len(config.FossilStructures) != len(config.OverlayStructures) {
		return FossilFeatureConfig{}, fmt.Errorf("worldgen: invalid fossil config %s", name)
	}
	s.setCachedConfig("fossil", name, config)
	return config, nil
}

type SpikeFeatureConfig struct {
	State      BlockState      `json:"state"`
	CanPlaceOn json.RawMessage `json:"can_place_on"`
	CanReplace json.RawMessage `json:"can_replace"`
}

func (s *FeatureSet) Spike(name string) (SpikeFeatureConfig, error) {
	if v, ok := s.getCachedConfig("spike", name); ok {
		return v.(SpikeFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:spike" {
		return SpikeFeatureConfig{}, fmt.Errorf("worldgen: %s is not a spike feature", name)
	}
	var config SpikeFeatureConfig
	if err := json.Unmarshal(configured.Config, &config); err != nil {
		return SpikeFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if config.State.Name == "" || len(config.CanPlaceOn) == 0 || len(config.CanReplace) == 0 {
		return SpikeFeatureConfig{}, fmt.Errorf("worldgen: invalid spike config %s", name)
	}
	s.setCachedConfig("spike", name, config)
	return config, nil
}

type RootSystemFeatureConfig struct {
	AllowedTreePosition          json.RawMessage
	AllowedVerticalWaterForTree  int
	Feature                      FeatureRef
	HangingRootPlacementAttempts int
	HangingRootRadius            int
	HangingRootStateProvider     StateProviderSpec
	HangingRootsVerticalSpan     int
	RequiredVerticalSpaceForTree int
	RootColumnMaxHeight          int
	RootPlacementAttempts        int
	RootRadius                   int
	RootReplaceable              string
	RootStateProvider            StateProviderSpec
}

func (s *FeatureSet) RootSystem(name string) (RootSystemFeatureConfig, error) {
	if v, ok := s.getCachedConfig("root_system", name); ok {
		return v.(RootSystemFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:root_system" {
		return RootSystemFeatureConfig{}, fmt.Errorf("worldgen: %s is not a root_system feature", name)
	}
	var raw struct {
		AllowedTreePosition          json.RawMessage `json:"allowed_tree_position"`
		AllowedVerticalWaterForTree  int             `json:"allowed_vertical_water_for_tree"`
		Feature                      json.RawMessage `json:"feature"`
		HangingRootPlacementAttempts int             `json:"hanging_root_placement_attempts"`
		HangingRootRadius            int             `json:"hanging_root_radius"`
		HangingRootStateProvider     json.RawMessage `json:"hanging_root_state_provider"`
		HangingRootsVerticalSpan     int             `json:"hanging_roots_vertical_span"`
		RequiredVerticalSpaceForTree int             `json:"required_vertical_space_for_tree"`
		RootColumnMaxHeight          int             `json:"root_column_max_height"`
		RootPlacementAttempts        int             `json:"root_placement_attempts"`
		RootRadius                   int             `json:"root_radius"`
		RootReplaceable              string          `json:"root_replaceable"`
		RootStateProvider            json.RawMessage `json:"root_state_provider"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return RootSystemFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	featRef, err := s.parseFeatureRef(raw.Feature)
	if err != nil {
		return RootSystemFeatureConfig{}, fmt.Errorf("worldgen: %s feature: %w", name, err)
	}
	hangingProv, err := parseStateProviderSpec(raw.HangingRootStateProvider)
	if err != nil {
		return RootSystemFeatureConfig{}, fmt.Errorf("worldgen: %s hanging_root_state_provider: %w", name, err)
	}
	rootProv, err := parseStateProviderSpec(raw.RootStateProvider)
	if err != nil {
		return RootSystemFeatureConfig{}, fmt.Errorf("worldgen: %s root_state_provider: %w", name, err)
	}
	config := RootSystemFeatureConfig{
		AllowedTreePosition:          raw.AllowedTreePosition,
		AllowedVerticalWaterForTree:  raw.AllowedVerticalWaterForTree,
		Feature:                      featRef,
		HangingRootPlacementAttempts: raw.HangingRootPlacementAttempts,
		HangingRootRadius:            raw.HangingRootRadius,
		HangingRootStateProvider:     hangingProv,
		HangingRootsVerticalSpan:     raw.HangingRootsVerticalSpan,
		RequiredVerticalSpaceForTree: raw.RequiredVerticalSpaceForTree,
		RootColumnMaxHeight:          raw.RootColumnMaxHeight,
		RootPlacementAttempts:        raw.RootPlacementAttempts,
		RootRadius:                   raw.RootRadius,
		RootReplaceable:              raw.RootReplaceable,
		RootStateProvider:            rootProv,
	}
	s.setCachedConfig("root_system", name, config)
	return config, nil
}

type CountFeatureConfig struct {
	Count NestedIntProvider
}

func (s *FeatureSet) Count(name string) (CountFeatureConfig, error) {
	if v, ok := s.getCachedConfig("count", name); ok {
		return v.(CountFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:sea_pickle" {
		return CountFeatureConfig{}, fmt.Errorf("worldgen: %s is not a sea_pickle feature", name)
	}
	var raw struct {
		Count json.RawMessage `json:"count"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return CountFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	cnt, err := parseNestedIntProvider(raw.Count)
	if err != nil {
		return CountFeatureConfig{}, fmt.Errorf("worldgen: %s count: %w", name, err)
	}
	config := CountFeatureConfig{Count: cnt}
	s.setCachedConfig("count", name, config)
	return config, nil
}

type SpringFeatureConfig struct {
	HoleCount          int        `json:"hole_count"`
	RequiresBlockBelow bool       `json:"requires_block_below"`
	RockCount          int        `json:"rock_count"`
	State              BlockState `json:"state"`
	ValidBlocks        []string   `json:"valid_blocks"`
}

func (s *FeatureSet) Spring(name string) (SpringFeatureConfig, error) {
	if v, ok := s.getCachedConfig("spring", name); ok {
		return v.(SpringFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:spring_feature" {
		return SpringFeatureConfig{}, fmt.Errorf("worldgen: %s is not a spring feature", name)
	}
	var raw struct {
		HoleCount          int             `json:"hole_count"`
		RequiresBlockBelow bool            `json:"requires_block_below"`
		RockCount          int             `json:"rock_count"`
		State              BlockState      `json:"state"`
		ValidBlocks        json.RawMessage `json:"valid_blocks"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return SpringFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	var validBlocks []string
	if err := json.Unmarshal(raw.ValidBlocks, &validBlocks); err != nil {
		var single string
		if err2 := json.Unmarshal(raw.ValidBlocks, &single); err2 != nil {
			return SpringFeatureConfig{}, fmt.Errorf("worldgen: decode %s valid_blocks: %w", name, err)
		}
		validBlocks = []string{single}
	}
	config := SpringFeatureConfig{
		HoleCount:          raw.HoleCount,
		RequiresBlockBelow: raw.RequiresBlockBelow,
		RockCount:          raw.RockCount,
		State:              raw.State,
		ValidBlocks:        validBlocks,
	}
	if config.State.Name == "" || len(config.ValidBlocks) == 0 || config.HoleCount < 0 || config.RockCount < 0 {
		return SpringFeatureConfig{}, fmt.Errorf("worldgen: invalid spring config %s", name)
	}
	s.setCachedConfig("spring", name, config)
	return config, nil
}

type ReplaceBlobsFeatureConfig struct {
	Target BlockState
	State  BlockState
	Radius CountProvider
}

// ReplaceBlobs parses a minecraft:netherrack_replace_blobs configured feature.
func (s *FeatureSet) ReplaceBlobs(name string) (ReplaceBlobsFeatureConfig, error) {
	if v, ok := s.getCachedConfig("replace_blobs", name); ok {
		return v.(ReplaceBlobsFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:netherrack_replace_blobs" {
		return ReplaceBlobsFeatureConfig{}, fmt.Errorf("worldgen: %s is not a replace blobs feature", name)
	}
	var raw struct {
		Target BlockState      `json:"target"`
		State  BlockState      `json:"state"`
		Radius json.RawMessage `json:"radius"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return ReplaceBlobsFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	radius, err := parseIntProvider(raw.Radius)
	if err != nil {
		return ReplaceBlobsFeatureConfig{}, fmt.Errorf("worldgen: %s radius: %w", name, err)
	}
	cfg := ReplaceBlobsFeatureConfig{
		Target: raw.Target,
		State:  raw.State,
		Radius: radius,
	}
	s.setCachedConfig("replace_blobs", name, cfg)
	return cfg, nil
}

type DeltaFeatureConfig struct {
	Contents BlockState
	Rim      BlockState
	Size     CountProvider
	RimSize  CountProvider
}

// Delta parses a minecraft:delta_feature configured feature.
func (s *FeatureSet) Delta(name string) (DeltaFeatureConfig, error) {
	if v, ok := s.getCachedConfig("delta", name); ok {
		return v.(DeltaFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:delta_feature" {
		return DeltaFeatureConfig{}, fmt.Errorf("worldgen: %s is not a delta feature", name)
	}
	var raw struct {
		Contents BlockState      `json:"contents"`
		Rim      BlockState      `json:"rim"`
		Size     json.RawMessage `json:"size"`
		RimSize  json.RawMessage `json:"rim_size"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return DeltaFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	size, err := parseIntProvider(raw.Size)
	if err != nil {
		return DeltaFeatureConfig{}, fmt.Errorf("worldgen: %s size: %w", name, err)
	}
	rimSize, err := parseIntProvider(raw.RimSize)
	if err != nil {
		return DeltaFeatureConfig{}, fmt.Errorf("worldgen: %s rim_size: %w", name, err)
	}
	cfg := DeltaFeatureConfig{
		Contents: raw.Contents,
		Rim:      raw.Rim,
		Size:     size,
		RimSize:  rimSize,
	}
	s.setCachedConfig("delta", name, cfg)
	return cfg, nil
}

type BasaltColumnsFeatureConfig struct {
	Reach  CountProvider
	Height CountProvider
}

// BasaltColumns parses a minecraft:basalt_columns configured feature.
func (s *FeatureSet) BasaltColumns(name string) (BasaltColumnsFeatureConfig, error) {
	if v, ok := s.getCachedConfig("basalt_columns", name); ok {
		return v.(BasaltColumnsFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:basalt_columns" {
		return BasaltColumnsFeatureConfig{}, fmt.Errorf("worldgen: %s is not a basalt columns feature", name)
	}
	var raw struct {
		Reach  json.RawMessage `json:"reach"`
		Height json.RawMessage `json:"height"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return BasaltColumnsFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	reach, err := parseIntProvider(raw.Reach)
	if err != nil {
		return BasaltColumnsFeatureConfig{}, fmt.Errorf("worldgen: %s reach: %w", name, err)
	}
	height, err := parseIntProvider(raw.Height)
	if err != nil {
		return BasaltColumnsFeatureConfig{}, fmt.Errorf("worldgen: %s height: %w", name, err)
	}
	cfg := BasaltColumnsFeatureConfig{
		Reach:  reach,
		Height: height,
	}
	s.setCachedConfig("basalt_columns", name, cfg)
	return cfg, nil
}

type HugeFungusFeatureConfig struct {
	ValidBaseBlock    BlockState
	StemState         BlockState
	HatState          BlockState
	DecorState        BlockState
	ReplaceableBlocks json.RawMessage
	Planted           bool
}

// HugeFungus parses a minecraft:huge_fungus configured feature.
func (s *FeatureSet) HugeFungus(name string) (HugeFungusFeatureConfig, error) {
	if v, ok := s.getCachedConfig("huge_fungus", name); ok {
		return v.(HugeFungusFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:huge_fungus" {
		return HugeFungusFeatureConfig{}, fmt.Errorf("worldgen: %s is not a huge fungus feature", name)
	}
	var raw struct {
		ValidBaseBlock    BlockState      `json:"valid_base_block"`
		StemState         BlockState      `json:"stem_state"`
		HatState          BlockState      `json:"hat_state"`
		DecorState        BlockState      `json:"decor_state"`
		ReplaceableBlocks json.RawMessage `json:"replaceable_blocks"`
		Planted           bool            `json:"planted"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return HugeFungusFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	cfg := HugeFungusFeatureConfig{
		ValidBaseBlock:    raw.ValidBaseBlock,
		StemState:         raw.StemState,
		HatState:          raw.HatState,
		DecorState:        raw.DecorState,
		ReplaceableBlocks: raw.ReplaceableBlocks,
		Planted:           raw.Planted,
	}
	s.setCachedConfig("huge_fungus", name, cfg)
	return cfg, nil
}

type NetherForestVegetationConfig struct {
	StateProvider StateProviderSpec
	SpreadWidth   int
	SpreadHeight  int
}

// NetherForestVegetation parses a minecraft:nether_forest_vegetation configured feature.
func (s *FeatureSet) NetherForestVegetation(name string) (NetherForestVegetationConfig, error) {
	if v, ok := s.getCachedConfig("nether_forest_vegetation", name); ok {
		return v.(NetherForestVegetationConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:nether_forest_vegetation" {
		return NetherForestVegetationConfig{}, fmt.Errorf("worldgen: %s is not a nether forest vegetation feature", name)
	}
	var raw struct {
		StateProvider json.RawMessage `json:"state_provider"`
		SpreadWidth   int             `json:"spread_width"`
		SpreadHeight  int             `json:"spread_height"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return NetherForestVegetationConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	sp, err := s.StateProvider(raw.StateProvider)
	if err != nil {
		return NetherForestVegetationConfig{}, fmt.Errorf("worldgen: %s state_provider: %w", name, err)
	}
	cfg := NetherForestVegetationConfig{
		StateProvider: sp,
		SpreadWidth:   raw.SpreadWidth,
		SpreadHeight:  raw.SpreadHeight,
	}
	s.setCachedConfig("nether_forest_vegetation", name, cfg)
	return cfg, nil
}

type TwistingVinesFeatureConfig struct {
	SpreadWidth  int `json:"spread_width"`
	SpreadHeight int `json:"spread_height"`
	MaxHeight    int `json:"max_height"`
}

// TwistingVines parses a minecraft:twisting_vines configured feature.
func (s *FeatureSet) TwistingVines(name string) (TwistingVinesFeatureConfig, error) {
	if v, ok := s.getCachedConfig("twisting_vines", name); ok {
		return v.(TwistingVinesFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:twisting_vines" {
		return TwistingVinesFeatureConfig{}, fmt.Errorf("worldgen: %s is not a twisting vines feature", name)
	}
	var cfg TwistingVinesFeatureConfig
	if err := json.Unmarshal(configured.Config, &cfg); err != nil {
		return TwistingVinesFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	if cfg.SpreadWidth < 1 || cfg.SpreadHeight < 1 || cfg.MaxHeight < 1 {
		return TwistingVinesFeatureConfig{}, fmt.Errorf("worldgen: invalid twisting vines config %s", name)
	}
	s.setCachedConfig("twisting_vines", name, cfg)
	return cfg, nil
}

// LargeDripstoneFeatureConfig mirrors LargeDripstoneConfiguration.
type LargeDripstoneFeatureConfig struct {
	FloorToCeilingSearchRange        int
	ColumnRadiusMin, ColumnRadiusMax int
	HeightScale                      UniformFloatProvider
	MaxColumnRadiusToCaveHeightRatio float32
	StalactiteBluntness              UniformFloatProvider
	StalagmiteBluntness              UniformFloatProvider
	WindSpeed                        UniformFloatProvider
	MinRadiusForWind                 int
	MinBluntnessForWind              float32
}

// LargeDripstone parses a minecraft:large_dripstone configured feature.
func (s *FeatureSet) LargeDripstone(name string) (LargeDripstoneFeatureConfig, error) {
	if v, ok := s.getCachedConfig("large_dripstone", name); ok {
		return v.(LargeDripstoneFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:large_dripstone" {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s is not a large dripstone feature", name)
	}
	var raw struct {
		FloorToCeilingSearchRange        *int            `json:"floor_to_ceiling_search_range"`
		ColumnRadius                     json.RawMessage `json:"column_radius"`
		HeightScale                      json.RawMessage `json:"height_scale"`
		MaxColumnRadiusToCaveHeightRatio float32         `json:"max_column_radius_to_cave_height_ratio"`
		StalactiteBluntness              json.RawMessage `json:"stalactite_bluntness"`
		StalagmiteBluntness              json.RawMessage `json:"stalagmite_bluntness"`
		WindSpeed                        json.RawMessage `json:"wind_speed"`
		MinRadiusForWind                 int             `json:"min_radius_for_wind"`
		MinBluntnessForWind              float32         `json:"min_bluntness_for_wind"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	searchRange := 30
	if raw.FloorToCeilingSearchRange != nil {
		searchRange = *raw.FloorToCeilingSearchRange
	}
	colRadius, err := parseNestedIntProvider(raw.ColumnRadius)
	if err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s column_radius: %w", name, err)
	}
	heightScale, err := parseUniformFloatProvider(raw.HeightScale)
	if err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s height_scale: %w", name, err)
	}
	stalactiteBluntness, err := parseUniformFloatProvider(raw.StalactiteBluntness)
	if err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s stalactite_bluntness: %w", name, err)
	}
	stalagmiteBluntness, err := parseUniformFloatProvider(raw.StalagmiteBluntness)
	if err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s stalagmite_bluntness: %w", name, err)
	}
	windSpeed, err := parseUniformFloatProvider(raw.WindSpeed)
	if err != nil {
		return LargeDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s wind_speed: %w", name, err)
	}
	config := LargeDripstoneFeatureConfig{
		FloorToCeilingSearchRange:        searchRange,
		ColumnRadiusMin:                  colRadius.Min,
		ColumnRadiusMax:                  colRadius.Max,
		HeightScale:                      heightScale,
		MaxColumnRadiusToCaveHeightRatio: raw.MaxColumnRadiusToCaveHeightRatio,
		StalactiteBluntness:              stalactiteBluntness,
		StalagmiteBluntness:              stalagmiteBluntness,
		WindSpeed:                        windSpeed,
		MinRadiusForWind:                 raw.MinRadiusForWind,
		MinBluntnessForWind:              raw.MinBluntnessForWind,
	}
	s.setCachedConfig("large_dripstone", name, config)
	return config, nil
}

// MultifaceGrowthFeatureConfig mirrors MultifaceGrowthConfiguration.
type MultifaceGrowthFeatureConfig struct {
	Block             string
	SearchRange       int
	CanPlaceOnFloor   bool
	CanPlaceOnCeiling bool
	CanPlaceOnWall    bool
	ChanceOfSpreading float32
	CanBePlacedOn     []string
}

// MultifaceGrowth parses a minecraft:multiface_growth configured feature.
func (s *FeatureSet) MultifaceGrowth(name string) (MultifaceGrowthFeatureConfig, error) {
	if v, ok := s.getCachedConfig("multiface_growth", name); ok {
		return v.(MultifaceGrowthFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:multiface_growth" {
		return MultifaceGrowthFeatureConfig{}, fmt.Errorf("worldgen: %s is not a multiface growth feature", name)
	}
	var raw struct {
		Block             string          `json:"block"`
		SearchRange       *int            `json:"search_range"`
		CanPlaceOnFloor   bool            `json:"can_place_on_floor"`
		CanPlaceOnCeiling bool            `json:"can_place_on_ceiling"`
		CanPlaceOnWall    bool            `json:"can_place_on_wall"`
		ChanceOfSpreading *float32        `json:"chance_of_spreading"`
		CanBePlacedOn     json.RawMessage `json:"can_be_placed_on"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return MultifaceGrowthFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	block := raw.Block
	if block == "" {
		block = "minecraft:glow_lichen"
	}
	searchRange := 10
	if raw.SearchRange != nil {
		searchRange = *raw.SearchRange
	}
	chance := float32(0.5)
	if raw.ChanceOfSpreading != nil {
		chance = *raw.ChanceOfSpreading
	}
	var canBePlacedOn []string
	if len(raw.CanBePlacedOn) > 0 {
		if raw.CanBePlacedOn[0] == '"' {
			var single string
			if err := json.Unmarshal(raw.CanBePlacedOn, &single); err != nil {
				return MultifaceGrowthFeatureConfig{}, err
			}
			canBePlacedOn = []string{single}
		} else if err := json.Unmarshal(raw.CanBePlacedOn, &canBePlacedOn); err != nil {
			return MultifaceGrowthFeatureConfig{}, err
		}
	}
	if searchRange < 1 || len(canBePlacedOn) == 0 {
		return MultifaceGrowthFeatureConfig{}, fmt.Errorf("worldgen: invalid multiface growth %s", name)
	}
	config := MultifaceGrowthFeatureConfig{
		Block:             block,
		SearchRange:       searchRange,
		CanPlaceOnFloor:   raw.CanPlaceOnFloor,
		CanPlaceOnCeiling: raw.CanPlaceOnCeiling,
		CanPlaceOnWall:    raw.CanPlaceOnWall,
		ChanceOfSpreading: chance,
		CanBePlacedOn:     canBePlacedOn,
	}
	s.setCachedConfig("multiface_growth", name, config)
	return config, nil
}

// SculkPatchFeatureConfig mirrors SculkPatchConfiguration.
type SculkPatchFeatureConfig struct {
	ChargeCount      int
	AmountPerCharge  int
	SpreadAttempts   int
	GrowthRounds     int
	SpreadRounds     int
	ExtraRareGrowths NestedIntProvider
	CatalystChance   float32
}

// SculkPatch parses a minecraft:sculk_patch configured feature.
func (s *FeatureSet) SculkPatch(name string) (SculkPatchFeatureConfig, error) {
	if v, ok := s.getCachedConfig("sculk_patch", name); ok {
		return v.(SculkPatchFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:sculk_patch" {
		return SculkPatchFeatureConfig{}, fmt.Errorf("worldgen: %s is not a sculk patch feature", name)
	}
	var raw struct {
		ChargeCount      int             `json:"charge_count"`
		AmountPerCharge  int             `json:"amount_per_charge"`
		SpreadAttempts   int             `json:"spread_attempts"`
		GrowthRounds     int             `json:"growth_rounds"`
		SpreadRounds     int             `json:"spread_rounds"`
		ExtraRareGrowths json.RawMessage `json:"extra_rare_growths"`
		CatalystChance   float32         `json:"catalyst_chance"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return SculkPatchFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	extra, err := parseNestedIntProvider(raw.ExtraRareGrowths)
	if err != nil {
		return SculkPatchFeatureConfig{}, fmt.Errorf("worldgen: %s extra_rare_growths: %w", name, err)
	}
	if raw.ChargeCount < 1 || raw.AmountPerCharge < 1 || raw.SpreadAttempts < 1 {
		return SculkPatchFeatureConfig{}, fmt.Errorf("worldgen: invalid sculk patch %s", name)
	}
	config := SculkPatchFeatureConfig{
		ChargeCount:      raw.ChargeCount,
		AmountPerCharge:  raw.AmountPerCharge,
		SpreadAttempts:   raw.SpreadAttempts,
		GrowthRounds:     raw.GrowthRounds,
		SpreadRounds:     raw.SpreadRounds,
		ExtraRareGrowths: extra,
		CatalystChance:   raw.CatalystChance,
	}
	s.setCachedConfig("sculk_patch", name, config)
	return config, nil
}

// DripstoneClusterFeatureConfig mirrors DripstoneClusterConfiguration.
type DripstoneClusterFeatureConfig struct {
	FloorToCeilingSearchRange                           int
	Height                                              NestedIntProvider
	Radius                                              NestedIntProvider
	MaxStalagmiteStalactiteHeightDiff                   int
	HeightDeviation                                     int
	DripstoneBlockLayerThickness                        NestedIntProvider
	Density                                             UniformFloatProvider
	Wetness                                             UniformFloatProvider
	ChanceOfDripstoneColumnAtMaxDistanceFromCenter      float32
	MaxDistanceFromEdgeAffectingChanceOfDripstoneColumn int
	MaxDistanceFromCenterAffectingHeightBias            int
}

// DripstoneCluster parses a minecraft:dripstone_cluster configured feature.
func (s *FeatureSet) DripstoneCluster(name string) (DripstoneClusterFeatureConfig, error) {
	if v, ok := s.getCachedConfig("dripstone_cluster", name); ok {
		return v.(DripstoneClusterFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:dripstone_cluster" {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s is not a dripstone cluster feature", name)
	}
	var raw struct {
		FloorToCeilingSearchRange                           int             `json:"floor_to_ceiling_search_range"`
		Height                                              json.RawMessage `json:"height"`
		Radius                                              json.RawMessage `json:"radius"`
		MaxStalagmiteStalactiteHeightDiff                   int             `json:"max_stalagmite_stalactite_height_diff"`
		HeightDeviation                                     int             `json:"height_deviation"`
		DripstoneBlockLayerThickness                        json.RawMessage `json:"dripstone_block_layer_thickness"`
		Density                                             json.RawMessage `json:"density"`
		Wetness                                             json.RawMessage `json:"wetness"`
		ChanceOfDripstoneColumnAtMaxDistanceFromCenter      float32         `json:"chance_of_dripstone_column_at_max_distance_from_center"`
		MaxDistanceFromEdgeAffectingChanceOfDripstoneColumn int             `json:"max_distance_from_edge_affecting_chance_of_dripstone_column"`
		MaxDistanceFromCenterAffectingHeightBias            int             `json:"max_distance_from_center_affecting_height_bias"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	height, err := parseNestedIntProvider(raw.Height)
	if err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s height: %w", name, err)
	}
	radius, err := parseNestedIntProvider(raw.Radius)
	if err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s radius: %w", name, err)
	}
	thickness, err := parseNestedIntProvider(raw.DripstoneBlockLayerThickness)
	if err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s dripstone_block_layer_thickness: %w", name, err)
	}
	density, err := parseUniformFloatProvider(raw.Density)
	if err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s density: %w", name, err)
	}
	wetness, err := parseUniformFloatProvider(raw.Wetness)
	if err != nil {
		return DripstoneClusterFeatureConfig{}, fmt.Errorf("worldgen: %s wetness: %w", name, err)
	}
	config := DripstoneClusterFeatureConfig{
		FloorToCeilingSearchRange:         raw.FloorToCeilingSearchRange,
		Height:                            height,
		Radius:                            radius,
		MaxStalagmiteStalactiteHeightDiff: raw.MaxStalagmiteStalactiteHeightDiff,
		HeightDeviation:                   raw.HeightDeviation,
		DripstoneBlockLayerThickness:      thickness,
		Density:                           density,
		Wetness:                           wetness,
		ChanceOfDripstoneColumnAtMaxDistanceFromCenter:      raw.ChanceOfDripstoneColumnAtMaxDistanceFromCenter,
		MaxDistanceFromEdgeAffectingChanceOfDripstoneColumn: raw.MaxDistanceFromEdgeAffectingChanceOfDripstoneColumn,
		MaxDistanceFromCenterAffectingHeightBias:            raw.MaxDistanceFromCenterAffectingHeightBias,
	}
	s.setCachedConfig("dripstone_cluster", name, config)
	return config, nil
}

// PointedDripstoneFeatureConfig mirrors PointedDripstoneConfiguration.
type PointedDripstoneFeatureConfig struct {
	ChanceOfTallerDripstone   float32
	ChanceOfDirectionalSpread float32
	ChanceOfSpreadRadius2     float32
	ChanceOfSpreadRadius3     float32
}

// PointedDripstone parses a minecraft:pointed_dripstone configured feature.
func (s *FeatureSet) PointedDripstone(name string) (PointedDripstoneFeatureConfig, error) {
	if v, ok := s.getCachedConfig("pointed_dripstone", name); ok {
		return v.(PointedDripstoneFeatureConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:pointed_dripstone" {
		return PointedDripstoneFeatureConfig{}, fmt.Errorf("worldgen: %s is not a pointed dripstone feature", name)
	}
	var raw struct {
		ChanceOfTallerDripstone   *float32 `json:"chance_of_taller_dripstone"`
		ChanceOfDirectionalSpread *float32 `json:"chance_of_directional_spread"`
		ChanceOfSpreadRadius2     *float32 `json:"chance_of_spread_radius_2"`
		ChanceOfSpreadRadius3     *float32 `json:"chance_of_spread_radius_3"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return PointedDripstoneFeatureConfig{}, fmt.Errorf("worldgen: decode %s: %w", name, err)
	}
	cfg := PointedDripstoneFeatureConfig{
		ChanceOfTallerDripstone:   0.2,
		ChanceOfDirectionalSpread: 0.7,
		ChanceOfSpreadRadius2:     0.5,
		ChanceOfSpreadRadius3:     0.5,
	}
	if raw.ChanceOfTallerDripstone != nil {
		cfg.ChanceOfTallerDripstone = *raw.ChanceOfTallerDripstone
	}
	if raw.ChanceOfDirectionalSpread != nil {
		cfg.ChanceOfDirectionalSpread = *raw.ChanceOfDirectionalSpread
	}
	if raw.ChanceOfSpreadRadius2 != nil {
		cfg.ChanceOfSpreadRadius2 = *raw.ChanceOfSpreadRadius2
	}
	if raw.ChanceOfSpreadRadius3 != nil {
		cfg.ChanceOfSpreadRadius3 = *raw.ChanceOfSpreadRadius3
	}
	s.setCachedConfig("pointed_dripstone", name, cfg)
	return cfg, nil
}

// SimpleRandomSelectorConfig mirrors SimpleRandomFeatureConfiguration: one
// nextInt(size) draw picks a feature to place at the same position.
type SimpleRandomSelectorConfig struct {
	Features []FeatureRef
}

// SimpleRandomSelector parses the simple_random_selector configured feature.
func (s *FeatureSet) SimpleRandomSelector(name string) (SimpleRandomSelectorConfig, error) {
	if v, ok := s.getCachedConfig("simple_random_selector", name); ok {
		return v.(SimpleRandomSelectorConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:simple_random_selector" {
		return SimpleRandomSelectorConfig{}, fmt.Errorf("worldgen: %s is not a simple random selector", name)
	}
	var raw struct {
		Features []json.RawMessage `json:"features"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil || len(raw.Features) == 0 {
		return SimpleRandomSelectorConfig{}, fmt.Errorf("worldgen: invalid simple random selector %s", name)
	}
	config := SimpleRandomSelectorConfig{Features: make([]FeatureRef, len(raw.Features))}
	for i, f := range raw.Features {
		ref, err := s.parseFeatureRef(f)
		if err != nil {
			return SimpleRandomSelectorConfig{}, err
		}
		config.Features[i] = ref
	}
	s.setCachedConfig("simple_random_selector", name, config)
	return config, nil
}

type RandomSelectorConfig struct {
	Default  FeatureRef
	Features []RandomSelectorEntry
}

type RandomSelectorEntry struct {
	Chance  float32
	Feature FeatureRef
}

func (s *FeatureSet) RandomSelector(name string) (RandomSelectorConfig, error) {
	if v, ok := s.getCachedConfig("random_selector", name); ok {
		return v.(RandomSelectorConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:random_selector" {
		return RandomSelectorConfig{}, fmt.Errorf("worldgen: %s is not a random selector", name)
	}
	var raw struct {
		Default  json.RawMessage `json:"default"`
		Features []struct {
			Chance  float32         `json:"chance"`
			Feature json.RawMessage `json:"feature"`
		} `json:"features"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return RandomSelectorConfig{}, err
	}
	selector := RandomSelectorConfig{Features: make([]RandomSelectorEntry, len(raw.Features))}
	var err error
	selector.Default, err = s.parseFeatureRef(raw.Default)
	if err != nil {
		return RandomSelectorConfig{}, err
	}
	for i, entry := range raw.Features {
		selector.Features[i].Chance = entry.Chance
		selector.Features[i].Feature, err = s.parseFeatureRef(entry.Feature)
		if err != nil {
			return RandomSelectorConfig{}, err
		}
	}
	s.setCachedConfig("random_selector", name, selector)
	return selector, nil
}

// RandomBooleanSelectorConfig is the random_boolean_selector feature: one
// nextBoolean draw picks feature_true or feature_false, placed at the same
// position with the same random.
type RandomBooleanSelectorConfig struct {
	FeatureTrue  FeatureRef
	FeatureFalse FeatureRef
}

func (s *FeatureSet) RandomBooleanSelector(name string) (RandomBooleanSelectorConfig, error) {
	if v, ok := s.getCachedConfig("random_boolean_selector", name); ok {
		return v.(RandomBooleanSelectorConfig), nil
	}
	configured, ok := s.LookupConfigured(name)
	if !ok || configured.Type != "minecraft:random_boolean_selector" {
		return RandomBooleanSelectorConfig{}, fmt.Errorf("worldgen: %s is not a random boolean selector", name)
	}
	var raw struct {
		FeatureTrue  json.RawMessage `json:"feature_true"`
		FeatureFalse json.RawMessage `json:"feature_false"`
	}
	if err := json.Unmarshal(configured.Config, &raw); err != nil {
		return RandomBooleanSelectorConfig{}, err
	}
	selector := RandomBooleanSelectorConfig{}
	var err error
	if selector.FeatureTrue, err = s.parseFeatureRef(raw.FeatureTrue); err != nil {
		return RandomBooleanSelectorConfig{}, err
	}
	if selector.FeatureFalse, err = s.parseFeatureRef(raw.FeatureFalse); err != nil {
		return RandomBooleanSelectorConfig{}, err
	}
	s.setCachedConfig("random_boolean_selector", name, selector)
	return selector, nil
}
