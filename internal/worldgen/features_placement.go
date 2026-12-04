// Placed-feature placement plans, modifier compilation, and lazy placement
// stream execution (ForEachPlacementPosition and applyPlacementModifiers).
package worldgen

import (
	"encoding/json"
	"fmt"
	"math"
)

type PlacementModifier struct {
	Type   string
	Raw    json.RawMessage
	parsed *parsedPlacementModifier
}

func (m *PlacementModifier) UnmarshalJSON(raw []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return err
	}
	m.Type = head.Type
	m.Raw = append(m.Raw[:0], raw...)
	m.parsed = compilePlacementModifier(m.Type, m.Raw)
	return nil
}

type PlacementPlan struct {
	Count              CountProvider
	RarityChance       int
	HeightDistribution string
	HeightPlateau      int
	MinY               HeightProvider
	MaxY               HeightProvider
}

func (p PlacementPlan) SampleY(r RandomSource, minY, height int) int {
	lo, hi := p.MinY.Resolve(minY, height), p.MaxY.Resolve(minY, height)
	if hi < lo {
		return lo
	}
	span := hi - lo + 1
	if p.HeightDistribution == "minecraft:trapezoid" {
		rangeSize := span - 1
		if rangeSize <= 0 {
			return lo
		}
		plateau := p.HeightPlateau
		if plateau < 0 || plateau > rangeSize {
			return lo
		}
		left := (rangeSize - plateau) / 2
		right := rangeSize - left
		return lo + int(r.NextIntN(int32(right+1))) + int(r.NextIntN(int32(left+1)))
	}
	if p.HeightDistribution == "minecraft:very_biased_to_bottom" {
		const inner = 8
		if span-inner <= 0 {
			return lo
		}
		first := int(r.NextIntN(int32(span - inner)))
		return lo + int(r.NextIntN(int32(first+inner)))
	}
	return lo + int(r.NextIntN(int32(span)))
}

type FeaturePosition struct {
	X, Y, Z int
}

type PlacementContext struct {
	MinY, Height   int
	BiomeAllows    func(FeaturePosition) bool
	HeightAt       func(string, int, int) int
	FindOnGroundY  func(x, startY, z, targetLayer int) int
	BlockPredicate func(json.RawMessage, FeaturePosition) (bool, error)
}

func (s *FeatureSet) Placement(name string) (PlacementPlan, error) {
	if v, ok := s.getCachedConfig("placement", name); ok {
		return v.(PlacementPlan), nil
	}
	placed, ok := s.Placed[name]
	if !ok {
		return PlacementPlan{}, fmt.Errorf("worldgen: placed feature %s missing", name)
	}
	plan := PlacementPlan{Count: CountProvider{Min: 1, Max: 1}, MinY: HeightProvider{AboveBottom: intPtr(0)}, MaxY: HeightProvider{Absolute: intPtr(320)}}
	for _, modifier := range placed.Placement {
		switch modifier.Type {
		case "minecraft:rarity_filter":
			var value struct {
				Chance int `json:"chance"`
			}
			if err := json.Unmarshal(modifier.Raw, &value); err != nil || value.Chance < 1 {
				return PlacementPlan{}, fmt.Errorf("worldgen: %s invalid rarity filter", name)
			}
			plan.RarityChance = value.Chance
		case "minecraft:count":
			var value struct {
				Count json.RawMessage `json:"count"`
			}
			if err := json.Unmarshal(modifier.Raw, &value); err != nil {
				return PlacementPlan{}, err
			}
			count, err := parseIntProvider(value.Count)
			if err != nil {
				return PlacementPlan{}, fmt.Errorf("worldgen: %s count: %w", name, err)
			}
			plan.Count = count
		case "minecraft:height_range":
			var value struct {
				Height struct {
					Type    string          `json:"type"`
					Plateau int             `json:"plateau"`
					Min     json.RawMessage `json:"min_inclusive"`
					Max     json.RawMessage `json:"max_inclusive"`
				} `json:"height"`
			}
			if err := json.Unmarshal(modifier.Raw, &value); err != nil {
				return PlacementPlan{}, err
			}
			min, err := parseFeatureHeight(value.Height.Min)
			if err != nil {
				return PlacementPlan{}, err
			}
			max, err := parseFeatureHeight(value.Height.Max)
			if err != nil {
				return PlacementPlan{}, err
			}
			if value.Height.Type != "minecraft:uniform" && value.Height.Type != "minecraft:trapezoid" &&
				value.Height.Type != "minecraft:very_biased_to_bottom" {
				return PlacementPlan{}, fmt.Errorf("worldgen: %s unsupported height distribution %q", name, value.Height.Type)
			}
			plan.HeightDistribution, plan.HeightPlateau, plan.MinY, plan.MaxY = value.Height.Type, value.Height.Plateau, min, max
		case "minecraft:in_square", "minecraft:biome", "minecraft:surface_water_depth_filter",
			"minecraft:heightmap", "minecraft:block_predicate_filter", "minecraft:noise_threshold_count",
			"minecraft:noise_based_count", "minecraft:random_offset", "minecraft:environment_scan", "minecraft:surface_relative_threshold_filter":
			// Coordinate spreading and biome validation are applied by the world
			// executor. Keeping them in the parsed plan preserves their order.
		default:
			return PlacementPlan{}, fmt.Errorf("worldgen: %s unsupported placement modifier %q", name, modifier.Type)
		}
	}
	s.setCachedConfig("placement", name, plan)
	return plan, nil
}

// PlacementPositions executes a placed feature's modifiers in declared order.
// The recursive walk mirrors Stream.flatMap: every repeated position completes
// the remaining chain before the next repeated position consumes random draws.
func (s *FeatureSet) PlacementPositions(name string, r RandomSource, origin FeaturePosition, context PlacementContext) ([]FeaturePosition, error) {
	var result []FeaturePosition
	err := s.ForEachPlacementPosition(name, r, origin, context, func(position FeaturePosition) error {
		result = append(result, position)
		return nil
	})
	return result, err
}

// ForEachPlacementPosition preserves vanilla's lazy placement stream: the
// configured feature consumes random draws for one position before modifiers
// produce the next repeated position.
func (s *FeatureSet) ForEachPlacementPosition(name string, r RandomSource, origin FeaturePosition, context PlacementContext, visit func(FeaturePosition) error) error {
	placed, ok := s.Placed[name]
	if !ok {
		return fmt.Errorf("worldgen: placed feature %s missing", name)
	}
	return s.ForEachPlacementModifiers(name, placed.Placement, r, origin, context, visit)
}

type parsedPlacementModifier struct {
	valid      bool
	err        error
	errLabel   string
	noiseLevel float64
	belowNoise int
	aboveNoise int

	noiseRatio  int
	noiseFactor float64
	noiseOffset float64

	count        CountProvider
	rarityChance int
	heightPlan   PlacementPlan

	heightmap     string
	minOffset     int
	maxOffset     int
	maxWaterDepth int

	xzSpread placementIntProvider
	ySpread  placementIntProvider

	predicate     json.RawMessage
	scanDirection string
	scanTarget    json.RawMessage
	scanAllowed   json.RawMessage
	scanMaxSteps  int
}

func compilePlacementModifier(typ string, raw json.RawMessage) *parsedPlacementModifier {
	p := &parsedPlacementModifier{}
	switch typ {
	case "minecraft:noise_threshold_count":
		var value struct {
			NoiseLevel float64 `json:"noise_level"`
			BelowNoise int     `json:"below_noise"`
			AboveNoise int     `json:"above_noise"`
		}
		if err := json.Unmarshal(raw, &value); err == nil {
			p.valid = true
			p.noiseLevel = value.NoiseLevel
			p.belowNoise = value.BelowNoise
			p.aboveNoise = value.AboveNoise
		}
	case "minecraft:noise_based_count":
		var value struct {
			Ratio  int     `json:"noise_to_count_ratio"`
			Factor float64 `json:"noise_factor"`
			Offset float64 `json:"noise_offset"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.Ratio >= 0 && value.Factor != 0 {
			p.valid = true
			p.noiseRatio = value.Ratio
			p.noiseFactor = value.Factor
			p.noiseOffset = value.Offset
		}
	case "minecraft:count", "minecraft:count_on_every_layer":
		var value struct {
			Count json.RawMessage `json:"count"`
		}
		if err := json.Unmarshal(raw, &value); err != nil {
			p.err = err
			return p
		}
		count, err := parseIntProvider(value.Count)
		if err != nil {
			p.err = err
			return p
		}
		p.valid = true
		p.count = count
	case "minecraft:rarity_filter":
		var value struct {
			Chance int `json:"chance"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.Chance >= 1 {
			p.valid = true
			p.rarityChance = value.Chance
		}
	case "minecraft:in_square", "minecraft:biome":
		p.valid = true
	case "minecraft:height_range":
		plan, err := placementHeightPlan(raw)
		if err != nil {
			p.err = err
			return p
		}
		p.valid = true
		p.heightPlan = plan
	case "minecraft:heightmap":
		var value struct {
			Heightmap string `json:"heightmap"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.Heightmap != "" {
			p.valid = true
			p.heightmap = value.Heightmap
		}
	case "minecraft:surface_water_depth_filter":
		var value struct {
			MaxWaterDepth int `json:"max_water_depth"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.MaxWaterDepth >= 0 {
			p.valid = true
			p.maxWaterDepth = value.MaxWaterDepth
		}
	case "minecraft:surface_relative_threshold_filter":
		var value struct {
			Heightmap string `json:"heightmap"`
			Min       *int   `json:"min_inclusive"`
			Max       *int   `json:"max_inclusive"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.Heightmap != "" {
			p.valid = true
			p.heightmap = value.Heightmap
			p.minOffset, p.maxOffset = -int(^uint(0)>>1)-1, int(^uint(0)>>1)
			if value.Min != nil {
				p.minOffset = *value.Min
			}
			if value.Max != nil {
				p.maxOffset = *value.Max
			}
		}
	case "minecraft:random_offset":
		var value struct {
			XZSpread json.RawMessage `json:"xz_spread"`
			YSpread  json.RawMessage `json:"y_spread"`
		}
		if err := json.Unmarshal(raw, &value); err != nil {
			p.err = err
			return p
		}
		xz, err := parsePlacementIntProvider(value.XZSpread)
		if err != nil {
			p.err = err
			p.errLabel = "xz spread"
			return p
		}
		y, err := parsePlacementIntProvider(value.YSpread)
		if err != nil {
			p.err = err
			p.errLabel = "y spread"
			return p
		}
		p.valid = true
		p.xzSpread = xz
		p.ySpread = y
	case "minecraft:block_predicate_filter":
		var value struct {
			Predicate json.RawMessage `json:"predicate"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && len(value.Predicate) > 0 {
			p.valid = true
			p.predicate = value.Predicate
		}
	case "minecraft:environment_scan":
		var value struct {
			Direction string          `json:"direction_of_search"`
			Target    json.RawMessage `json:"target_condition"`
			Allowed   json.RawMessage `json:"allowed_search_condition"`
			MaxSteps  int             `json:"max_steps"`
		}
		if err := json.Unmarshal(raw, &value); err == nil && value.MaxSteps >= 1 &&
			(value.Direction == "up" || value.Direction == "down") {
			p.valid = true
			p.scanDirection = value.Direction
			p.scanTarget = value.Target
			p.scanAllowed = value.Allowed
			p.scanMaxSteps = value.MaxSteps
		}
	}
	return p
}

// ForEachPlacementModifiers executes an arbitrary slice of placement modifiers
// (either a placed feature's modifier chain or an inline FeatureRef's placement
// array) in declared order.
func (s *FeatureSet) ForEachPlacementModifiers(name string, modifiers []PlacementModifier, r RandomSource, origin FeaturePosition, context PlacementContext, visit func(FeaturePosition) error) error {
	return applyPlacementModifiers(name, modifiers, 0, origin, r, context, visit)
}

func applyPlacementModifiers(name string, modifiers []PlacementModifier, index int, position FeaturePosition, r RandomSource, context PlacementContext, visit func(FeaturePosition) error) error {
	if index == len(modifiers) {
		return visit(position)
	}
	modifier := modifiers[index]
	p := modifier.parsed
	if p == nil {
		p = compilePlacementModifier(modifier.Type, modifier.Raw)
	}
	switch modifier.Type {
	case "minecraft:noise_threshold_count":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid noise threshold count", name)
		}
		noise := BiomeInfoNoise(float64(position.X)/200.0, float64(position.Z)/200.0)
		count := p.aboveNoise
		if noise < p.noiseLevel {
			count = p.belowNoise
		}
		for ; count > 0; count-- {
			if err := applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit); err != nil {
				return err
			}
		}
		return nil
	case "minecraft:noise_based_count":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid noise based count", name)
		}
		noise := BiomeInfoNoise(float64(position.X)/p.noiseFactor, float64(position.Z)/p.noiseFactor)
		for count := int(math.Ceil((noise + p.noiseOffset) * float64(p.noiseRatio))); count > 0; count-- {
			if err := applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit); err != nil {
				return err
			}
		}
		return nil
	case "minecraft:count":
		if !p.valid {
			return p.err
		}
		for n := p.count.Sample(r); n > 0; n-- {
			if err := applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit); err != nil {
				return err
			}
		}
		return nil
	case "minecraft:count_on_every_layer":
		if !p.valid {
			return p.err
		}
		if context.HeightAt == nil {
			return fmt.Errorf("worldgen: %s count_on_every_layer requires HeightAt", name)
		}
		if context.FindOnGroundY == nil {
			return fmt.Errorf("worldgen: %s count_on_every_layer requires FindOnGroundY", name)
		}
		// CountOnEveryLayerPlacement collects all ground layers into a Stream before
		// running downstream modifiers (BiomeFilter) and the configured feature.
		var positions []FeaturePosition
		for targetLayer := 0; ; targetLayer++ {
			foundOnLayer := false
			for i := 0; i < p.count.Sample(r); i++ {
				x := position.X + int(r.NextIntN(16))
				z := position.Z + int(r.NextIntN(16))
				topY := context.HeightAt("MOTION_BLOCKING", x, z)
				y := context.FindOnGroundY(x, topY, z, targetLayer)
				if y != math.MaxInt32 {
					positions = append(positions, FeaturePosition{X: x, Y: y, Z: z})
					foundOnLayer = true
				}
			}
			if !foundOnLayer {
				break
			}
		}
		for _, pos := range positions {
			if err := applyPlacementModifiers(name, modifiers, index+1, pos, r, context, visit); err != nil {
				return err
			}
		}
		return nil
	case "minecraft:rarity_filter":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid rarity filter", name)
		}
		if r.NextFloat() < 1/float32(p.rarityChance) {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:in_square":
		position.X += int(r.NextIntN(16))
		position.Z += int(r.NextIntN(16))
		return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
	case "minecraft:height_range":
		if !p.valid {
			return p.err
		}
		position.Y = p.heightPlan.SampleY(r, context.MinY, context.Height)
		return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
	case "minecraft:heightmap":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid heightmap placement", name)
		}
		if context.HeightAt == nil {
			return fmt.Errorf("worldgen: %s heightmap placement requires HeightAt", name)
		}
		position.Y = context.HeightAt(p.heightmap, position.X, position.Z)
		if position.Y > context.MinY {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:surface_water_depth_filter":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid surface water depth filter", name)
		}
		if context.HeightAt == nil {
			return fmt.Errorf("worldgen: %s surface water depth filter requires HeightAt", name)
		}
		oceanFloor := context.HeightAt("OCEAN_FLOOR", position.X, position.Z)
		worldSurface := context.HeightAt("WORLD_SURFACE", position.X, position.Z)
		if worldSurface-oceanFloor <= p.maxWaterDepth {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:surface_relative_threshold_filter":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid surface relative threshold", name)
		}
		if context.HeightAt == nil {
			return fmt.Errorf("worldgen: %s surface relative threshold requires HeightAt", name)
		}
		surface := context.HeightAt(p.heightmap, position.X, position.Z)
		positionY, surfaceY := int64(position.Y), int64(surface)
		if positionY >= surfaceY+int64(p.minOffset) && positionY <= surfaceY+int64(p.maxOffset) {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:random_offset":
		if !p.valid {
			if p.errLabel != "" {
				return fmt.Errorf("worldgen: %s %s: %w", name, p.errLabel, p.err)
			}
			return p.err
		}
		position.X += p.xzSpread.Sample(r)
		position.Y += p.ySpread.Sample(r)
		position.Z += p.xzSpread.Sample(r)
		return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
	case "minecraft:block_predicate_filter":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid block predicate filter", name)
		}
		if context.BlockPredicate == nil {
			return fmt.Errorf("worldgen: %s block predicate filter requires BlockPredicate", name)
		}
		ok, err := context.BlockPredicate(p.predicate, position)
		if err != nil {
			return err
		}
		if ok {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:environment_scan":
		if !p.valid {
			return fmt.Errorf("worldgen: %s invalid environment scan", name)
		}
		if context.BlockPredicate == nil {
			return fmt.Errorf("worldgen: %s environment scan requires BlockPredicate", name)
		}
		// An absent allowed_search_condition means every block is a
		// valid search step (vanilla's Optional<BlockPredicate>).
		if len(p.scanAllowed) > 0 {
			allowed, err := context.BlockPredicate(p.scanAllowed, position)
			if err != nil || !allowed {
				return err
			}
		}
		dy := 1
		if p.scanDirection == "down" {
			dy = -1
		}
		for step := 0; step < p.scanMaxSteps; step++ {
			matched, err := context.BlockPredicate(p.scanTarget, position)
			if err != nil {
				return err
			}
			if matched {
				return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
			}
			position.Y += dy
			if position.Y < context.MinY || position.Y >= context.MinY+context.Height {
				return nil
			}
			if len(p.scanAllowed) > 0 {
				allowed, err := context.BlockPredicate(p.scanAllowed, position)
				if err != nil {
					return err
				}
				if !allowed {
					break
				}
			}
		}
		matched, err := context.BlockPredicate(p.scanTarget, position)
		if err != nil {
			return err
		}
		if matched {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	case "minecraft:biome":
		if context.BiomeAllows == nil || context.BiomeAllows(position) {
			return applyPlacementModifiers(name, modifiers, index+1, position, r, context, visit)
		}
		return nil
	default:
		return fmt.Errorf("worldgen: %s unsupported executable placement modifier %q", name, modifier.Type)
	}
}

type placementIntProvider struct {
	typeName          string
	min, max, plateau int
	mean, deviation   float32
	source            *placementIntProvider
}

func (p placementIntProvider) Sample(r RandomSource) int {
	switch p.typeName {
	case "minecraft:uniform":
		return p.min + int(r.NextIntN(int32(p.max-p.min+1)))
	case "minecraft:trapezoid":
		if p.plateau == 0 && p.max == -p.min {
			return int(r.NextIntN(int32(p.max+1))) - int(r.NextIntN(int32(p.max+1)))
		}
		rangeSize := p.max - p.min
		if p.plateau == rangeSize {
			return p.min + int(r.NextIntN(int32(rangeSize+1)))
		}
		left := (rangeSize - p.plateau) / 2
		right := rangeSize - left
		return p.min + int(r.NextIntN(int32(right+1))) + int(r.NextIntN(int32(left+1)))
	case "minecraft:clamped_normal":
		value := float32(r.NextGaussian())*p.deviation + p.mean
		if value < float32(p.min) {
			value = float32(p.min)
		} else if value > float32(p.max) {
			value = float32(p.max)
		}
		return int(value)
	case "minecraft:clamped":
		// ClampedInt: clamp(source.sample(r), min, max); the source draws.
		if p.source == nil {
			return p.min
		}
		value := p.source.Sample(r)
		if value < p.min {
			return p.min
		}
		if value > p.max {
			return p.max
		}
		return value
	default:
		return p.min
	}
}

func parsePlacementIntProvider(raw json.RawMessage) (placementIntProvider, error) {
	var fixed int
	if err := json.Unmarshal(raw, &fixed); err == nil {
		return placementIntProvider{min: fixed, max: fixed}, nil
	}
	var value struct {
		Type            string `json:"type"`
		Min             int    `json:"min"`
		Max             int    `json:"max"`
		MinInclusive    int    `json:"min_inclusive"`
		MaxInclusive    int    `json:"max_inclusive"`
		Plateau         int    `json:"plateau"`
		Mean, Deviation float32
		Source          json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return placementIntProvider{}, err
	}
	provider := placementIntProvider{typeName: value.Type, plateau: value.Plateau, mean: value.Mean, deviation: value.Deviation}
	switch value.Type {
	case "minecraft:trapezoid":
		provider.min, provider.max = value.Min, value.Max
		if provider.max < provider.min || provider.plateau < 0 || provider.plateau > provider.max-provider.min {
			return placementIntProvider{}, fmt.Errorf("invalid trapezoid provider %s", raw)
		}
	case "minecraft:uniform", "minecraft:clamped_normal":
		provider.min, provider.max = value.MinInclusive, value.MaxInclusive
		if provider.max < provider.min || value.Type == "minecraft:clamped_normal" && provider.deviation <= 0 {
			return placementIntProvider{}, fmt.Errorf("invalid %s provider %s", value.Type, raw)
		}
	case "minecraft:clamped":
		provider.min, provider.max = value.MinInclusive, value.MaxInclusive
		if provider.max < provider.min || len(value.Source) == 0 {
			return placementIntProvider{}, fmt.Errorf("invalid clamped provider %s", raw)
		}
		source, err := parsePlacementIntProvider(value.Source)
		if err != nil {
			return placementIntProvider{}, err
		}
		provider.source = &source
	default:
		return placementIntProvider{}, fmt.Errorf("unsupported int provider %s", raw)
	}
	return provider, nil
}

func placementHeightPlan(raw json.RawMessage) (PlacementPlan, error) {
	var value struct {
		Height struct {
			Type    string          `json:"type"`
			Plateau int             `json:"plateau"`
			Min     json.RawMessage `json:"min_inclusive"`
			Max     json.RawMessage `json:"max_inclusive"`
		} `json:"height"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return PlacementPlan{}, err
	}
	min, err := parseFeatureHeight(value.Height.Min)
	if err != nil {
		return PlacementPlan{}, err
	}
	max, err := parseFeatureHeight(value.Height.Max)
	if err != nil {
		return PlacementPlan{}, err
	}
	if value.Height.Type != "minecraft:uniform" && value.Height.Type != "minecraft:trapezoid" &&
		value.Height.Type != "minecraft:very_biased_to_bottom" {
		return PlacementPlan{}, fmt.Errorf("worldgen: unsupported height distribution %q", value.Height.Type)
	}
	return PlacementPlan{HeightDistribution: value.Height.Type, HeightPlateau: value.Height.Plateau, MinY: min, MaxY: max}, nil
}
