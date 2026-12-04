// Embedded feature datapack loader, FeatureSet graph, biome generation/spawner
// metadata, FeatureSorter topological step ordering, and inline FeatureRef
// registration.
package worldgen

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed feature_data.zip
var featureData []byte

// FeatureSet is the validated vanilla datapack graph used by decoration.
// Configured also accumulates inline configured features (datapack feature
// references written as objects instead of names), registered lazily under
// deterministic "inline:" keys by parseFeatureRef.
type FeatureSet struct {
	Configured map[string]ConfiguredFeature
	Placed     map[string]PlacedFeature
	Biomes     map[string]BiomeGeneration
	BlockTags  map[string][]string

	inlineMu         sync.RWMutex
	inlineConfigured map[string]ConfiguredFeature
	cacheMu          sync.RWMutex
	lastStepsOrder   []string
	lastSteps        [][]string
	stepsCache       map[string][][]string
	cfgCache         map[[2]string]any
}

// LookupConfigured looks up a configured feature by name, checking both the
// immutable datapack Configured table and any inline configured features
// registered by parseFeatureRef.
func (s *FeatureSet) LookupConfigured(name string) (ConfiguredFeature, bool) {
	if cf, ok := s.Configured[name]; ok {
		return cf, true
	}
	s.inlineMu.RLock()
	cf, ok := s.inlineConfigured[name]
	s.inlineMu.RUnlock()
	return cf, ok
}

const (
	maxFeatureSetCfgCacheEntries   = 4096
	maxFeatureSetStepsCacheEntries = 64
)

func (s *FeatureSet) getCachedConfig(kind, name string) (any, bool) {
	s.cacheMu.RLock()
	v, ok := s.cfgCache[[2]string{kind, name}]
	s.cacheMu.RUnlock()
	return v, ok
}

func (s *FeatureSet) setCachedConfig(kind, name string, val any) {
	s.cacheMu.Lock()
	if s.cfgCache == nil {
		s.cfgCache = make(map[[2]string]any)
	} else if len(s.cfgCache) >= maxFeatureSetCfgCacheEntries {
		clear(s.cfgCache)
	}
	s.cfgCache[[2]string{kind, name}] = val
	s.cacheMu.Unlock()
}

type IndexedFeature struct {
	Name  string
	Index int
}

// ScheduledFeature is one feature selected for a decoration stage. Index is
// the stable FeatureSorter index within that stage and must be used when
// deriving the feature random seed; it is not the index in any one biome.
type ScheduledFeature struct {
	Name  string
	Index int
}

type ConfiguredFeature struct {
	Type   string
	Config json.RawMessage
}

type PlacedFeature struct {
	Feature   string
	Placement []PlacementModifier
}

type FeatureRef struct {
	Name      string
	Placement []PlacementModifier
}

type BlockState struct {
	Name       string            `json:"Name"`
	Properties map[string]string `json:"Properties"`
}

func DecorationRandom(seed int64, chunkX, chunkZ int) (*WorldgenRandom, int64) {
	random := NewWorldgenRandom(0)
	decorationSeed := random.SetDecorationSeed(seed, chunkX<<4, chunkZ<<4)
	return random, decorationSeed
}

type BiomeSpawnerData struct {
	Type     string `json:"type"`
	Weight   int    `json:"weight"`
	MinCount int    `json:"minCount"`
	MaxCount int    `json:"maxCount"`
}

type BiomeMobSpawnCost struct {
	EnergyBudget float64 `json:"energy_budget"`
	Charge       float64 `json:"charge"`
}

// DefaultCreatureSpawnProbability matches MobSpawnSettings.DEFAULT_CREATURE_SPAWN_PROBABILITY (0.1f)
// in vanilla 26.1.2 when creature_spawn_probability is omitted from a biome JSON.
const DefaultCreatureSpawnProbability = 0.1

type BiomeGeneration struct {
	Carvers                  json.RawMessage               `json:"carvers"`
	Features                 [][]string                    `json:"features"`
	CreatureSpawnProbability *float64                      `json:"creature_spawn_probability"`
	Spawners                 map[string][]BiomeSpawnerData `json:"spawners"`
	SpawnCosts               map[string]BiomeMobSpawnCost  `json:"spawn_costs"`
	Temperature              float64                       `json:"temperature"`
	Downfall                 float64                       `json:"downfall"`
	HasPrecipitation         bool                          `json:"has_precipitation"`
}

// CreatureProbability returns the biome's creature_spawn_probability or
// DefaultCreatureSpawnProbability (0.1) if unset.
func (b BiomeGeneration) CreatureProbability() float64 {
	if b.CreatureSpawnProbability != nil {
		return *b.CreatureSpawnProbability
	}
	return DefaultCreatureSpawnProbability
}

// MobsForCategory returns the weighted spawner entries for the given MobCategory
// (e.g. "monster", "creature", "ambient", "axolotls", "underground_water_creature",
// "water_creature", "water_ambient", "misc").
func (b BiomeGeneration) MobsForCategory(category string) []BiomeSpawnerData {
	if b.Spawners == nil {
		return nil
	}
	return b.Spawners[category]
}

// SelectSpawner picks a weighted spawner entry for category using rng.
func (b BiomeGeneration) SelectSpawner(category string, rng RandomSource) (BiomeSpawnerData, bool) {
	entries := b.MobsForCategory(category)
	totalWeight := 0
	for _, e := range entries {
		if e.Weight > 0 {
			totalWeight += e.Weight
		}
	}
	if totalWeight <= 0 {
		return BiomeSpawnerData{}, false
	}
	roll := int(rng.NextIntN(int32(totalWeight)))
	for _, e := range entries {
		if e.Weight <= 0 {
			continue
		}
		roll -= e.Weight
		if roll < 0 {
			return e, true
		}
	}
	return entries[len(entries)-1], true
}

// MobSpawnCost returns the MobSpawnCost (energy_budget, charge) for entityType if present.
func (b BiomeGeneration) MobSpawnCost(entityType string) (BiomeMobSpawnCost, bool) {
	if b.SpawnCosts == nil {
		return BiomeMobSpawnCost{}, false
	}
	if !strings.Contains(entityType, ":") {
		entityType = "minecraft:" + entityType
	}
	cost, ok := b.SpawnCosts[entityType]
	return cost, ok
}

var (
	featureSetOnce sync.Once
	featureSet     *FeatureSet
	featureSetErr  error
)

// LoadFeatureSet parses and validates the committed vanilla 26.1.2 feature
// datapack archive. The result is immutable and shared by all worlds.
func LoadFeatureSet() (*FeatureSet, error) {
	featureSetOnce.Do(func() { featureSet, featureSetErr = loadFeatureSet(featureData) })
	return featureSet, featureSetErr
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// FeatureSteps mirrors FeatureSorter.buildFeaturesPerStep. biomeOrder must be
// BiomeSource.possibleBiomes encounter order because it assigns the stable
// identity used to break otherwise unconstrained graph ties.
func (s *FeatureSet) FeatureSteps(biomeOrder []string) ([][]string, error) {
	s.cacheMu.RLock()
	if s.lastSteps != nil && stringSliceEqual(biomeOrder, s.lastStepsOrder) {
		steps := s.lastSteps
		s.cacheMu.RUnlock()
		return steps, nil
	}
	s.cacheMu.RUnlock()

	cacheKey := strings.Join(biomeOrder, "\x00")
	s.cacheMu.RLock()
	if steps, ok := s.stepsCache[cacheKey]; ok {
		s.cacheMu.RUnlock()
		return steps, nil
	}
	s.cacheMu.RUnlock()

	type node struct {
		stage, identity int
		name            string
	}
	identities := make(map[string]int)
	nodes := make(map[[2]int]node)
	edges := make(map[[2]int]map[[2]int]bool)
	maxStages := 0
	for _, biomeName := range biomeOrder {
		biome, ok := s.Biomes[biomeName]
		if !ok {
			continue
		}
		if len(biome.Features) > maxStages {
			maxStages = len(biome.Features)
		}
		var previous [2]int
		hasPrevious := false
		for stage, names := range biome.Features {
			for _, name := range names {
				identity, ok := identities[name]
				if !ok {
					identity = len(identities)
					identities[name] = identity
				}
				key := [2]int{stage, identity}
				nodes[key] = node{stage: stage, identity: identity, name: name}
				if hasPrevious {
					if edges[previous] == nil {
						edges[previous] = make(map[[2]int]bool)
					}
					edges[previous][key] = true
				}
				previous, hasPrevious = key, true
			}
		}
	}
	less := func(a, b [2]int) bool {
		return a[0] < b[0] || a[0] == b[0] && a[1] < b[1]
	}
	keys := make([][2]int, 0, len(nodes))
	for key := range nodes {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	visited := make(map[[2]int]bool)
	visiting := make(map[[2]int]bool)
	ordered := make([][2]int, 0, len(keys))
	var visit func([2]int) error
	visit = func(key [2]int) error {
		if visited[key] {
			return nil
		}
		if visiting[key] {
			return fmt.Errorf("worldgen: feature order cycle")
		}
		visiting[key] = true
		children := make([][2]int, 0, len(edges[key]))
		for child := range edges[key] {
			children = append(children, child)
		}
		sort.Slice(children, func(i, j int) bool { return less(children[i], children[j]) })
		for _, child := range children {
			if err := visit(child); err != nil {
				return err
			}
		}
		delete(visiting, key)
		visited[key] = true
		ordered = append(ordered, key)
		return nil
	}
	for _, key := range keys {
		if err := visit(key); err != nil {
			return nil, err
		}
	}
	steps := make([][]string, maxStages)
	for i := len(ordered) - 1; i >= 0; i-- {
		n := nodes[ordered[i]]
		steps[n.stage] = append(steps[n.stage], n.name)
	}
	s.cacheMu.Lock()
	if s.stepsCache == nil {
		s.stepsCache = make(map[string][][]string)
	} else if len(s.stepsCache) >= maxFeatureSetStepsCacheEntries {
		clear(s.stepsCache)
	}
	s.stepsCache[cacheKey] = steps
	s.lastStepsOrder = append([]string(nil), biomeOrder...)
	s.lastSteps = steps
	s.cacheMu.Unlock()
	return steps, nil
}

func IndexedFeatures(step []string, wanted map[string]bool) []IndexedFeature {
	result := make([]IndexedFeature, 0, len(wanted))
	for index, name := range step {
		if wanted[name] {
			result = append(result, IndexedFeature{Name: name, Index: index})
		}
	}
	return result
}

// FeatureSchedule returns the features present in the union of sourceBiomes
// for one decoration stage. allBiomeOrder is the complete BiomeSource encounter
// order used to build FeatureSorter, not the order of the local source region.
// The result is stable and contains each placed feature at most once.
func (s *FeatureSet) FeatureSchedule(allBiomeOrder, sourceBiomes []string, stage int) ([]ScheduledFeature, error) {
	steps, err := s.FeatureSteps(allBiomeOrder)
	if err != nil {
		return nil, err
	}
	if stage < 0 || stage >= len(steps) {
		return nil, fmt.Errorf("worldgen: feature stage %d out of range", stage)
	}
	wanted := make(map[string]bool)
	for _, biomeName := range sourceBiomes {
		biome, ok := s.Biomes[biomeName]
		if !ok || stage >= len(biome.Features) {
			continue
		}
		for _, name := range biome.Features[stage] {
			wanted[name] = true
		}
	}
	result := make([]ScheduledFeature, 0, len(wanted))
	for index, name := range steps[stage] {
		if wanted[name] {
			result = append(result, ScheduledFeature{Name: name, Index: index})
		}
	}
	return result, nil
}

// parseFeatureRef accepts the three datapack reference forms: a bare name
// string, {"feature": "name", "placement": [...]}, and
// {"feature": {inline configured feature}, "placement": [...]}. Inline
// configured features are registered under a deterministic key derived from
// their raw bytes so repeated parses of the same reference resolve to the
// same entry (idempotent under the set mutex; the load itself happens once
// but placement-time parses run on generation goroutines).
func (s *FeatureSet) parseFeatureRef(raw json.RawMessage) (FeatureRef, error) {
	var name string
	if err := json.Unmarshal(raw, &name); err == nil {
		return FeatureRef{Name: name}, nil
	}
	var inline struct {
		Feature   json.RawMessage   `json:"feature"`
		Placement []json.RawMessage `json:"placement"`
	}
	if err := json.Unmarshal(raw, &inline); err != nil || len(inline.Feature) == 0 {
		return FeatureRef{}, fmt.Errorf("worldgen: invalid feature reference %s", raw)
	}
	ref := FeatureRef{Placement: make([]PlacementModifier, len(inline.Placement))}
	for i, modifier := range inline.Placement {
		if err := json.Unmarshal(modifier, &ref.Placement[i]); err != nil {
			return FeatureRef{}, err
		}
		ref.Placement[i].Raw = modifier
	}
	// The nested feature is either a plain name or an inline configured
	// feature object.
	if err := json.Unmarshal(inline.Feature, &name); err == nil {
		ref.Name = name
		return ref, nil
	}
	var doc struct {
		Type   string          `json:"type"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(inline.Feature, &doc); err != nil || doc.Type == "" {
		return FeatureRef{}, fmt.Errorf("worldgen: invalid inline feature %s", inline.Feature)
	}
	key := "inline:" + hashRawFeature(inline.Feature)
	s.inlineMu.Lock()
	if s.inlineConfigured == nil {
		s.inlineConfigured = make(map[string]ConfiguredFeature)
	}
	if _, exists := s.inlineConfigured[key]; !exists {
		s.inlineConfigured[key] = ConfiguredFeature{Type: doc.Type, Config: doc.Config}
	}
	s.inlineMu.Unlock()
	ref.Name = key
	return ref, nil
}

// hashRawFeature derives the deterministic synthetic name for an inline
// configured feature from its exact bytes.
func hashRawFeature(raw []byte) string {
	h := fnv.New64a()
	h.Write(raw)
	return strconv.FormatUint(h.Sum64(), 16)
}

func loadFeatureSet(data []byte) (*FeatureSet, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("worldgen: feature archive: %w", err)
	}
	set := &FeatureSet{
		Configured: make(map[string]ConfiguredFeature),
		Placed:     make(map[string]PlacedFeature),
		Biomes:     make(map[string]BiomeGeneration),
		BlockTags:  make(map[string][]string),
	}
	for _, file := range zr.File {
		r, err := file.Open()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := json.NewDecoder(r).Decode(&raw); err != nil {
			r.Close()
			return nil, fmt.Errorf("worldgen: decode %s: %w", file.Name, err)
		}
		r.Close()
		name := resourceName(file.Name)
		switch {
		case strings.Contains(file.Name, "/configured_feature/"):
			var value ConfiguredFeature
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, fmt.Errorf("worldgen: configured feature %s: %w", name, err)
			}
			set.Configured[name] = value
		case strings.Contains(file.Name, "/placed_feature/"):
			var value struct {
				Feature   string            `json:"feature"`
				Placement []json.RawMessage `json:"placement"`
			}
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, fmt.Errorf("worldgen: placed feature %s: %w", name, err)
			}
			placed := PlacedFeature{Feature: value.Feature, Placement: make([]PlacementModifier, len(value.Placement))}
			for i, modifierRaw := range value.Placement {
				if err := json.Unmarshal(modifierRaw, &placed.Placement[i]); err != nil {
					return nil, fmt.Errorf("worldgen: placed feature %s modifier %d: %w", name, i, err)
				}
				placed.Placement[i].Raw = modifierRaw
			}
			set.Placed[name] = placed
		case strings.Contains(file.Name, "/biome/"):
			var biome BiomeGeneration
			if err := json.Unmarshal(raw, &biome); err != nil {
				return nil, fmt.Errorf("worldgen: biome %s: %w", name, err)
			}
			set.Biomes[name] = biome
		case strings.Contains(file.Name, "/tags/block/"):
			var tag struct {
				Values []string `json:"values"`
			}
			if err := json.Unmarshal(raw, &tag); err != nil {
				return nil, fmt.Errorf("worldgen: block tag %s: %w", name, err)
			}
			set.BlockTags[blockTagResourceName(file.Name)] = tag.Values
		}
	}
	if len(set.Configured) < 200 || len(set.Placed) < 250 || len(set.Biomes) < 60 {
		return nil, fmt.Errorf("worldgen: incomplete feature archive: %d configured, %d placed, %d biomes",
			len(set.Configured), len(set.Placed), len(set.Biomes))
	}
	for name, placed := range set.Placed {
		if strings.HasPrefix(placed.Feature, "minecraft:") {
			if _, ok := set.Configured[placed.Feature]; !ok {
				return nil, fmt.Errorf("worldgen: placed feature %s references missing %s", name, placed.Feature)
			}
		}
	}
	for biomeName, biome := range set.Biomes {
		for stage, names := range biome.Features {
			for _, name := range names {
				if _, ok := set.Placed[name]; !ok {
					return nil, fmt.Errorf("worldgen: biome %s stage %d references missing %s", biomeName, stage, name)
				}
			}
		}
	}
	set.prewarmInlineFeatures()
	return set, nil
}

// prewarmInlineFeatures resolves all inline feature references at load time so
// inlineConfigured is pre-populated before concurrent chunk generation starts.
func (s *FeatureSet) prewarmInlineFeatures() {
	visited := make(map[string]bool, len(s.Configured))
	for {
		var pending []string
		for name := range s.Configured {
			if !visited[name] {
				pending = append(pending, name)
			}
		}
		for name := range s.inlineConfigured {
			if !visited[name] {
				pending = append(pending, name)
			}
		}
		if len(pending) == 0 {
			return
		}
		for _, name := range pending {
			visited[name] = true
			cf, ok := s.LookupConfigured(name)
			if !ok {
				continue
			}
			switch cf.Type {
			case "minecraft:vegetation_patch", "minecraft:waterlogged_vegetation_patch":
				_, _ = s.VegetationPatch(name)
			case "minecraft:root_system":
				_, _ = s.RootSystem(name)
			case "minecraft:random_selector":
				_, _ = s.RandomSelector(name)
			case "minecraft:simple_random_selector":
				_, _ = s.SimpleRandomSelector(name)
			case "minecraft:random_boolean_selector":
				_, _ = s.RandomBooleanSelector(name)
			}
		}
	}
}

func resourceName(file string) string {
	base := strings.TrimSuffix(path.Base(file), ".json")
	return "minecraft:" + base
}

func blockTagResourceName(file string) string {
	if prefix, rel, ok := strings.Cut(file, "/tags/block/"); ok {
		ns := path.Base(prefix)
		if ns == "" || ns == "." || ns == "/" {
			ns = "minecraft"
		}
		return ns + ":" + strings.TrimSuffix(rel, ".json")
	}
	return resourceName(file)
}
