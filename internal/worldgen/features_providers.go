// Block-state, integer, float, count, and vertical height providers for
// configured and placed worldgen features.
package worldgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

type WeightedBlockState struct {
	State  BlockState
	Weight int
}

type WeightedBlockStateRaw struct {
	Data   BlockState `json:"data"`
	Weight int        `json:"weight"`
}

// StateProviderSpec is the parsed form of a block-state provider: simple,
// weighted, randomized-int-over-another-provider, rule-based, or one of the
// three noise-based providers (noise_provider, noise_threshold_provider,
// dual_noise_provider).
type StateProviderSpec struct {
	Type     string
	State    BlockState           // simple
	Entries  []WeightedBlockState // weighted
	Property string               // randomized_int
	Source   *StateProviderSpec   // randomized_int
	Values   CountProvider        // randomized_int
	// Rules and Fallback are rule_based_state_provider: the first rule whose
	// predicate passes supplies the state, and its `then` provider is kept raw
	// because evaluating a predicate needs the world, which this package does
	// not have. A missing fallback is significant, not an omission - see
	// RuleBasedStateProvider.getState, which returns the block already at the
	// position when no rule matched and there is no fallback.
	Rules    []StateProviderRule
	Fallback *StateProviderSpec

	// NoiseBasedStateProvider / NoiseProvider / NoiseThresholdProvider / DualNoiseProvider fields.
	Noise      *NormalNoise
	Scale      float32
	States     []BlockState
	Threshold  float32
	HighChance float32
	Default    BlockState
	LowStates  []BlockState
	HighStates []BlockState
	SlowNoise  *NormalNoise
	SlowScale  float32
	VarietyMin int
	VarietyMax int
}

// StateProviderRule is one {if_true, then} pair of a rule_based provider.
type StateProviderRule struct {
	Predicate json.RawMessage
	Then      json.RawMessage
}

// SampleState mirrors BlockStateProvider.getState(random) for position-independent
// providers.
func (p StateProviderSpec) SampleState(r RandomSource) (BlockState, bool) {
	return p.SampleStateAt(r, FeaturePosition{})
}

// SampleStateAt mirrors BlockStateProvider.getState(level, random, pos),
// evaluating noise-based providers at pos while consuming the exact RNG draws
// vanilla does.
func (p StateProviderSpec) SampleStateAt(r RandomSource, pos FeaturePosition) (BlockState, bool) {
	switch p.Type {
	case "simple":
		return p.State, true
	case "weighted":
		total := 0
		for _, e := range p.Entries {
			total += e.Weight
		}
		if total <= 0 {
			return BlockState{}, false
		}
		roll := int(r.NextIntN(int32(total)))
		for _, e := range p.Entries {
			if roll < e.Weight {
				return e.State, true
			}
			roll -= e.Weight
		}
		return BlockState{}, false
	case "randomized_int":
		if p.Source == nil {
			return BlockState{}, false
		}
		base, ok := p.Source.SampleStateAt(r, pos)
		if !ok {
			return BlockState{}, false
		}
		value := p.Values.Sample(r)
		out := base
		if out.Properties == nil {
			out.Properties = map[string]string{}
		} else {
			props := make(map[string]string, len(base.Properties)+1)
			for k, v := range base.Properties {
				props[k] = v
			}
			out.Properties = props
		}
		out.Properties[p.Property] = strconv.Itoa(value)
		return out, true
	case "noise":
		if p.Noise == nil || len(p.States) == 0 {
			return BlockState{}, false
		}
		return noiseProviderPickState(p.States, p.noiseValue(pos, float64(p.Scale))), true
	case "noise_threshold":
		if p.Noise == nil {
			return BlockState{}, false
		}
		v := p.noiseValue(pos, float64(p.Scale))
		if v < float64(p.Threshold) {
			if len(p.LowStates) == 0 {
				return BlockState{}, false
			}
			return p.LowStates[int(r.NextIntN(int32(len(p.LowStates))))], true
		}
		if r.NextFloat() < p.HighChance {
			if len(p.HighStates) == 0 {
				return BlockState{}, false
			}
			return p.HighStates[int(r.NextIntN(int32(len(p.HighStates))))], true
		}
		return p.Default, true
	case "dual_noise":
		if p.Noise == nil || p.SlowNoise == nil || len(p.States) == 0 {
			return BlockState{}, false
		}
		slowVal := p.slowNoiseValue(pos)
		localVariety := int(clampedMapDouble(slowVal, -1.0, 1.0, float64(p.VarietyMin), float64(p.VarietyMax+1)))
		if localVariety <= 0 {
			return BlockState{}, false
		}
		list := make([]BlockState, 0, localVariety)
		for i := 0; i < localVariety; i++ {
			offPos := FeaturePosition{
				X: pos.X + int(int32(i)*54545),
				Y: pos.Y,
				Z: pos.Z + int(int32(i)*34234),
			}
			list = append(list, noiseProviderPickState(p.States, p.slowNoiseValue(offPos)))
		}
		return noiseProviderPickState(list, p.noiseValue(pos, float64(p.Scale))), true
	}
	return BlockState{}, false
}

func (p StateProviderSpec) noiseValue(pos FeaturePosition, scale float64) float64 {
	return p.Noise.GetValue(float64(pos.X)*scale, float64(pos.Y)*scale, float64(pos.Z)*scale)
}

func (p StateProviderSpec) slowNoiseValue(pos FeaturePosition) float64 {
	return p.SlowNoise.GetValue(
		float64(float32(pos.X)*p.SlowScale),
		float64(float32(pos.Y)*p.SlowScale),
		float64(float32(pos.Z)*p.SlowScale),
	)
}

func noiseProviderPickState(states []BlockState, noiseValue float64) BlockState {
	clamped := (1.0 + noiseValue) / 2.0
	if clamped < 0.0 {
		clamped = 0.0
	} else if clamped > 0.9999 {
		clamped = 0.9999
	}
	return states[int(clamped*float64(len(states)))]
}

func clampedMapDouble(val, inMin, inMax, outMin, outMax float64) float64 {
	t := (val - inMin) / (inMax - inMin)
	if t <= 0.0 {
		return outMin
	}
	if t >= 1.0 {
		return outMax
	}
	return outMin + t*(outMax-outMin)
}

// parseStateProviderSpec accepts simple, weighted, and randomized-int state
// providers.
// StateProvider parses a block-state provider held in a raw JSON member, so a
// caller that kept a provider as json.RawMessage (tree configs do) can resolve it
// without this package having to know where it came from.
func (s *FeatureSet) StateProvider(raw json.RawMessage) (StateProviderSpec, error) {
	key := string(raw)
	if v, ok := s.getCachedConfig("state_provider", key); ok {
		return v.(StateProviderSpec), nil
	}
	spec, err := parseStateProviderSpec(raw)
	if err != nil {
		return StateProviderSpec{}, err
	}
	s.setCachedConfig("state_provider", key, spec)
	return spec, nil
}

func parseStateProviderSpec(raw json.RawMessage) (StateProviderSpec, error) {
	var probe struct {
		Type     string     `json:"type"`
		State    BlockState `json:"state"`
		Entries  []WeightedBlockStateRaw
		Property string          `json:"property"`
		Source   json.RawMessage `json:"source"`
		Values   json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return StateProviderSpec{}, err
	}
	switch probe.Type {
	case "minecraft:simple_state_provider":
		if probe.State.Name == "" {
			return StateProviderSpec{}, fmt.Errorf("simple provider missing state")
		}
		return StateProviderSpec{Type: "simple", State: probe.State}, nil
	case "minecraft:weighted_state_provider":
		var doc struct {
			Entries []WeightedBlockStateRaw `json:"entries"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Entries) == 0 {
			return StateProviderSpec{}, fmt.Errorf("invalid weighted provider %s", raw)
		}
		spec := StateProviderSpec{Type: "weighted", Entries: make([]WeightedBlockState, len(doc.Entries))}
		for i, e := range doc.Entries {
			spec.Entries[i] = WeightedBlockState{State: e.Data, Weight: e.Weight}
		}
		return spec, nil
	case "minecraft:rule_based_state_provider":
		var doc struct {
			Rules []struct {
				IfTrue json.RawMessage `json:"if_true"`
				Then   json.RawMessage `json:"then"`
			} `json:"rules"`
			Default json.RawMessage `json:"default_provider"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return StateProviderSpec{}, fmt.Errorf("invalid rule based provider %s: %w", raw, err)
		}
		if len(doc.Rules) == 0 {
			return StateProviderSpec{}, fmt.Errorf("rule based provider with no rules %s", raw)
		}
		spec := StateProviderSpec{Type: "rule_based", Rules: make([]StateProviderRule, len(doc.Rules))}
		for i, rule := range doc.Rules {
			if len(rule.IfTrue) == 0 || len(rule.Then) == 0 {
				return StateProviderSpec{}, fmt.Errorf("rule based provider rule %d lacks if_true or then", i)
			}
			spec.Rules[i] = StateProviderRule{Predicate: rule.IfTrue, Then: rule.Then}
		}
		if len(doc.Default) > 0 {
			fallback, err := parseStateProviderSpec(doc.Default)
			if err != nil {
				return StateProviderSpec{}, err
			}
			spec.Fallback = &fallback
		}
		return spec, nil
	case "minecraft:randomized_int_state_provider":
		if probe.Property == "" || len(probe.Source) == 0 || len(probe.Values) == 0 {
			return StateProviderSpec{}, fmt.Errorf("invalid randomized int provider %s", raw)
		}
		source, err := parseStateProviderSpec(probe.Source)
		if err != nil {
			return StateProviderSpec{}, err
		}
		var fixed int
		values := CountProvider{}
		if err := json.Unmarshal(probe.Values, &fixed); err == nil {
			values = CountProvider{Min: fixed, Max: fixed}
		} else {
			var uniform struct {
				Min int `json:"min_inclusive"`
				Max int `json:"max_inclusive"`
			}
			if err := json.Unmarshal(probe.Values, &uniform); err != nil || uniform.Max < uniform.Min {
				return StateProviderSpec{}, fmt.Errorf("invalid randomized int values %s", probe.Values)
			}
			values = CountProvider{Min: uniform.Min, Max: uniform.Max}
		}
		return StateProviderSpec{Type: "randomized_int", Property: probe.Property, Source: &source, Values: values}, nil
	case "minecraft:noise_provider":
		var doc struct {
			Seed  int64 `json:"seed"`
			Noise struct {
				FirstOctave int       `json:"firstOctave"`
				Amplitudes  []float64 `json:"amplitudes"`
			} `json:"noise"`
			Scale  float32      `json:"scale"`
			States []BlockState `json:"states"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.States) == 0 || len(doc.Noise.Amplitudes) == 0 {
			return StateProviderSpec{}, fmt.Errorf("invalid noise provider %s", raw)
		}
		noise := NewNormalNoise(NewLegacy(doc.Seed), doc.Noise.FirstOctave, doc.Noise.Amplitudes)
		return StateProviderSpec{
			Type:   "noise",
			States: doc.States,
			Scale:  doc.Scale,
			Noise:  noise,
		}, nil
	case "minecraft:noise_threshold_provider":
		var doc struct {
			Seed  int64 `json:"seed"`
			Noise struct {
				FirstOctave int       `json:"firstOctave"`
				Amplitudes  []float64 `json:"amplitudes"`
			} `json:"noise"`
			Scale        float32      `json:"scale"`
			Threshold    float32      `json:"threshold"`
			HighChance   float32      `json:"high_chance"`
			DefaultState BlockState   `json:"default_state"`
			LowStates    []BlockState `json:"low_states"`
			HighStates   []BlockState `json:"high_states"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.DefaultState.Name == "" || len(doc.Noise.Amplitudes) == 0 {
			return StateProviderSpec{}, fmt.Errorf("invalid noise threshold provider %s", raw)
		}
		noise := NewNormalNoise(NewLegacy(doc.Seed), doc.Noise.FirstOctave, doc.Noise.Amplitudes)
		return StateProviderSpec{
			Type:       "noise_threshold",
			Scale:      doc.Scale,
			Noise:      noise,
			Threshold:  doc.Threshold,
			HighChance: doc.HighChance,
			Default:    doc.DefaultState,
			LowStates:  doc.LowStates,
			HighStates: doc.HighStates,
		}, nil
	case "minecraft:dual_noise_provider":
		var doc struct {
			Seed  int64 `json:"seed"`
			Noise struct {
				FirstOctave int       `json:"firstOctave"`
				Amplitudes  []float64 `json:"amplitudes"`
			} `json:"noise"`
			Scale     float32 `json:"scale"`
			SlowNoise struct {
				FirstOctave int       `json:"firstOctave"`
				Amplitudes  []float64 `json:"amplitudes"`
			} `json:"slow_noise"`
			SlowScale float32         `json:"slow_scale"`
			Variety   json.RawMessage `json:"variety"`
			States    []BlockState    `json:"states"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.States) == 0 || len(doc.Noise.Amplitudes) == 0 || len(doc.SlowNoise.Amplitudes) == 0 {
			return StateProviderSpec{}, fmt.Errorf("invalid dual noise provider %s", raw)
		}
		var varietyMin, varietyMax int
		var arr [2]int
		if err := json.Unmarshal(doc.Variety, &arr); err == nil {
			varietyMin, varietyMax = arr[0], arr[1]
		} else {
			var obj struct {
				Min int `json:"min_inclusive"`
				Max int `json:"max_inclusive"`
			}
			if err := json.Unmarshal(doc.Variety, &obj); err != nil {
				return StateProviderSpec{}, fmt.Errorf("invalid dual noise variety %s", doc.Variety)
			}
			varietyMin, varietyMax = obj.Min, obj.Max
		}
		if varietyMin < 1 || varietyMax < varietyMin {
			return StateProviderSpec{}, fmt.Errorf("invalid dual noise variety range [%d,%d]", varietyMin, varietyMax)
		}
		noise := NewNormalNoise(NewLegacy(doc.Seed), doc.Noise.FirstOctave, doc.Noise.Amplitudes)
		slowNoise := NewNormalNoise(NewLegacy(doc.Seed), doc.SlowNoise.FirstOctave, doc.SlowNoise.Amplitudes)
		return StateProviderSpec{
			Type:       "dual_noise",
			States:     doc.States,
			Scale:      doc.Scale,
			Noise:      noise,
			SlowScale:  doc.SlowScale,
			SlowNoise:  slowNoise,
			VarietyMin: varietyMin,
			VarietyMax: varietyMax,
		}, nil
	}
	return StateProviderSpec{}, fmt.Errorf("unsupported state provider %s", raw)
}

// NestedIntProvider is an int provider whose weighted-list entries may
// themselves be providers (weighted data = uniform{...}); constant data
// (raw int) draws nothing.
type NestedIntProvider struct {
	Type     string
	Min, Max int
	Weighted []WeightedNestedInt
}

type WeightedNestedInt struct {
	Weight int
	Value  NestedIntProvider
}

// ConstantValue reports the value of a provider that draws nothing - a bare int or
// a uniform whose span is one - and false for anything that samples. It exists so
// call sites that have not implemented provider semantics can say so explicitly
// instead of reading p.Min and quietly treating a draw as a constant.
func (p NestedIntProvider) ConstantValue() (int, bool) {
	switch p.Type {
	case "constant":
		return p.Min, true
	case "uniform":
		if p.Max-p.Min+1 <= 1 {
			return p.Min, true
		}
	}
	return 0, false
}

// Sample mirrors IntProvider.sample: uniform draws once, weighted draws the
// entry pick then recurses into the entry, biased_to_bottom draws twice
// (nextInt(span) then nextInt(that+1)).
func (p NestedIntProvider) Sample(r RandomSource) int {
	switch p.Type {
	case "constant":
		return p.Min
	case "uniform":
		span := p.Max - p.Min + 1
		if span <= 1 {
			return p.Min
		}
		return p.Min + int(r.NextIntN(int32(span)))
	case "biased_to_bottom":
		span := p.Max - p.Min + 1
		if span <= 1 {
			return p.Min
		}
		first := int(r.NextIntN(int32(span)))
		return p.Min + int(r.NextIntN(int32(first+1)))
	case "weighted":
		total := 0
		for _, e := range p.Weighted {
			total += e.Weight
		}
		if total <= 0 {
			return 0
		}
		roll := int(r.NextIntN(int32(total)))
		for _, e := range p.Weighted {
			if roll < e.Weight {
				return e.Value.Sample(r)
			}
			roll -= e.Weight
		}
		return 0
	}
	return 0
}

// parseNestedIntProvider accepts a raw int (constant, draw-free), a uniform
// object, or a weighted_list whose data values are themselves providers.
func parseNestedIntProvider(raw json.RawMessage) (NestedIntProvider, error) {
	var fixed int
	if err := json.Unmarshal(raw, &fixed); err == nil {
		return NestedIntProvider{Type: "constant", Min: fixed, Max: fixed}, nil
	}
	var value struct {
		Type         string `json:"type"`
		Min          int    `json:"min_inclusive"`
		Max          int    `json:"max_inclusive"`
		Distribution []struct {
			Data   json.RawMessage `json:"data"`
			Weight int             `json:"weight"`
		} `json:"distribution"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return NestedIntProvider{}, err
	}
	switch value.Type {
	case "":
		// An int provider may be written without a discriminator at all:
		// cherry_trunk_placer's branch_start_offset_from_top is exactly
		// {"min_inclusive": -4, "max_inclusive": -3}. It dispatches as a uniform.
		// The key check matters - without it, any object that is not a provider at
		// all would parse as the constant 0 and be believed.
		if !bytes.Contains(raw, []byte("min_inclusive")) && !bytes.Contains(raw, []byte("max_inclusive")) {
			return NestedIntProvider{}, fmt.Errorf("int provider without a type: %s", raw)
		}
		if value.Max < value.Min {
			return NestedIntProvider{}, fmt.Errorf("invalid implicit uniform %s", raw)
		}
		return NestedIntProvider{Type: "uniform", Min: value.Min, Max: value.Max}, nil
	case "minecraft:uniform":
		if value.Max < value.Min {
			return NestedIntProvider{}, fmt.Errorf("invalid uniform %s", raw)
		}
		return NestedIntProvider{Type: "uniform", Min: value.Min, Max: value.Max}, nil
	case "minecraft:biased_to_bottom":
		if value.Max < value.Min {
			return NestedIntProvider{}, fmt.Errorf("invalid biased_to_bottom %s", raw)
		}
		return NestedIntProvider{Type: "biased_to_bottom", Min: value.Min, Max: value.Max}, nil
	case "minecraft:weighted_list":
		provider := NestedIntProvider{Type: "weighted"}
		for _, entry := range value.Distribution {
			if entry.Weight <= 0 {
				continue
			}
			inner, err := parseNestedIntProvider(entry.Data)
			if err != nil {
				return NestedIntProvider{}, err
			}
			provider.Weighted = append(provider.Weighted, WeightedNestedInt{Weight: entry.Weight, Value: inner})
		}
		if len(provider.Weighted) == 0 {
			return NestedIntProvider{}, fmt.Errorf("empty weighted list %s", raw)
		}
		return provider, nil
	}
	return NestedIntProvider{}, fmt.Errorf("unsupported int provider %s", raw)
}

// UniformFloatProvider mirrors net.minecraft.util.valueproviders.UniformFloat
// and ClampedNormalFloat.
type UniformFloatProvider struct {
	Type            string
	Min             float32
	Max             float32
	Mean, Deviation float32
}

// Sample draws one float via Mth.randomBetween or ClampedNormalFloat.sample.
func (p UniformFloatProvider) Sample(random RandomSource) float32 {
	if p.Type == "minecraft:clamped_normal" {
		return SampleClampedNormalFloat(random, p.Mean, p.Deviation, p.Min, p.Max)
	}
	return randomBetween(random, p.Min, p.Max)
}

// SampleClampedNormalFloat mirrors ClampedNormalFloat.sample:
// Mth.clamp(Mth.normal(random, mean, deviation), min, max).
func SampleClampedNormalFloat(random RandomSource, mean, deviation, minVal, maxVal float32) float32 {
	v := mean + float32(random.NextGaussian())*deviation
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func parseUniformFloatProvider(raw json.RawMessage) (UniformFloatProvider, error) {
	var fixed float32
	if err := json.Unmarshal(raw, &fixed); err == nil {
		return UniformFloatProvider{Min: fixed, Max: fixed}, nil
	}
	var value struct {
		Type         string  `json:"type"`
		MinInclusive float32 `json:"min_inclusive"`
		MaxExclusive float32 `json:"max_exclusive"`
		Min          float32 `json:"min"`
		Max          float32 `json:"max"`
		Mean         float32 `json:"mean"`
		Deviation    float32 `json:"deviation"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return UniformFloatProvider{}, err
	}
	switch value.Type {
	case "minecraft:uniform":
		if value.MaxExclusive <= value.MinInclusive {
			return UniformFloatProvider{}, fmt.Errorf("invalid uniform float provider %s", raw)
		}
		return UniformFloatProvider{Type: value.Type, Min: value.MinInclusive, Max: value.MaxExclusive}, nil
	case "minecraft:clamped_normal":
		if value.Max < value.Min || value.Deviation <= 0 {
			return UniformFloatProvider{}, fmt.Errorf("invalid clamped_normal float provider %s", raw)
		}
		return UniformFloatProvider{
			Type:      value.Type,
			Min:       value.Min,
			Max:       value.Max,
			Mean:      value.Mean,
			Deviation: value.Deviation,
		}, nil
	default:
		return UniformFloatProvider{}, fmt.Errorf("invalid float provider %s", raw)
	}
}

type CountProvider struct {
	Min, Max       int
	Weighted       []WeightedInt
	BiasedToBottom bool
	// ClampedTo names the clamped provider's inner source (a plain
	// provider), clamped to [Min, Max] after its draw.
	ClampedTo *CountProvider
}

type WeightedInt struct {
	Value, Weight int
}

func (p CountProvider) Sample(r RandomSource) int {
	if p.ClampedTo != nil {
		// ClampedInt: clamp(source.sample(r), min, max).
		value := p.ClampedTo.Sample(r)
		if value < p.Min {
			return p.Min
		}
		if value > p.Max {
			return p.Max
		}
		return value
	}
	if len(p.Weighted) > 0 {
		total := 0
		for _, entry := range p.Weighted {
			total += entry.Weight
		}
		if total <= 0 {
			return 0
		}
		roll := int(r.NextIntN(int32(total)))
		for _, entry := range p.Weighted {
			if roll < entry.Weight {
				return entry.Value
			}
			roll -= entry.Weight
		}
	}
	if p.BiasedToBottom {
		if p.Max < p.Min {
			return p.Min
		}
		first := int(r.NextIntN(int32(p.Max - p.Min + 1)))
		return p.Min + int(r.NextIntN(int32(first+1)))
	}
	if p.Max <= p.Min {
		return p.Min
	}
	return p.Min + int(r.NextIntN(int32(p.Max-p.Min+1)))
}

func parseIntProvider(raw json.RawMessage) (CountProvider, error) {
	var fixed int
	if err := json.Unmarshal(raw, &fixed); err == nil {
		return CountProvider{Min: fixed, Max: fixed}, nil
	}
	var clamped struct {
		Type         string          `json:"type"`
		MinInclusive int             `json:"min_inclusive"`
		MaxInclusive int             `json:"max_inclusive"`
		Source       json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(raw, &clamped); err == nil && clamped.Type == "minecraft:clamped" {
		if clamped.MaxInclusive < clamped.MinInclusive || len(clamped.Source) == 0 {
			return CountProvider{}, fmt.Errorf("invalid clamped provider %s", raw)
		}
		source, err := parseIntProvider(clamped.Source)
		if err != nil {
			return CountProvider{}, err
		}
		return CountProvider{Min: clamped.MinInclusive, Max: clamped.MaxInclusive, ClampedTo: &source}, nil
	}
	var uniform struct {
		Type string `json:"type"`
		Min  int    `json:"min_inclusive"`
		Max  int    `json:"max_inclusive"`
	}
	if err := json.Unmarshal(raw, &uniform); err == nil && (uniform.Type == "minecraft:uniform" || uniform.Type == "minecraft:biased_to_bottom") {
		if uniform.Max < uniform.Min {
			return CountProvider{}, fmt.Errorf("invalid %s provider %s", uniform.Type, raw)
		}
		return CountProvider{
			Min:            uniform.Min,
			Max:            uniform.Max,
			BiasedToBottom: uniform.Type == "minecraft:biased_to_bottom",
		}, nil
	}
	var weighted struct {
		Type         string `json:"type"`
		Distribution []struct {
			Data   int `json:"data"`
			Weight int `json:"weight"`
		} `json:"distribution"`
	}
	if err := json.Unmarshal(raw, &weighted); err == nil && weighted.Type == "minecraft:weighted_list" {
		provider := CountProvider{Weighted: make([]WeightedInt, 0, len(weighted.Distribution))}
		for _, entry := range weighted.Distribution {
			if entry.Weight > 0 {
				provider.Weighted = append(provider.Weighted, WeightedInt{Value: entry.Data, Weight: entry.Weight})
			}
		}
		return provider, nil
	}
	return CountProvider{}, fmt.Errorf("unsupported count provider %s", raw)
}

type HeightProvider struct {
	Absolute    *int
	AboveBottom *int
	BelowTop    *int
}

func (p HeightProvider) Resolve(minY, height int) int {
	if p.Absolute != nil {
		return *p.Absolute
	}
	if p.AboveBottom != nil {
		return minY + *p.AboveBottom
	}
	if p.BelowTop != nil {
		return minY + height - 1 - *p.BelowTop
	}
	return minY
}

func parseFeatureHeight(raw json.RawMessage) (HeightProvider, error) {
	var value struct {
		Absolute    *int `json:"absolute"`
		AboveBottom *int `json:"above_bottom"`
		BelowTop    *int `json:"below_top"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return HeightProvider{}, err
	}
	if value.Absolute == nil && value.AboveBottom == nil && value.BelowTop == nil {
		return HeightProvider{}, fmt.Errorf("unsupported height provider %s", raw)
	}
	return HeightProvider{Absolute: value.Absolute, AboveBottom: value.AboveBottom, BelowTop: value.BelowTop}, nil
}

func intPtr(value int) *int { return &value }
