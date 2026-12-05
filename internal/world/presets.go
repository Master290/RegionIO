package world

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/registry"
	"regionio/internal/worldgen"
)

// Canonical vanilla world preset identifiers matching Minecraft Java 26.1.2
// `server.properties` (`level-type`) and world_preset registry keys.
const (
	PresetNormal             = "minecraft:normal"
	PresetFlat               = "minecraft:flat"
	PresetLargeBiomes        = "minecraft:large_biomes"
	PresetAmplified          = "minecraft:amplified"
	PresetSingleBiomeSurface = "minecraft:single_biome_surface"
	PresetDebugAllStates     = "minecraft:debug_all_block_states"
)

// FlatLayer describes a single horizontal block layer in a superflat preset.
type FlatLayer struct {
	Block  string `json:"block"`
	Height int    `json:"height"`
}

// FlatPresetSettings describes the parsed configuration for a superflat world.
type FlatPresetSettings struct {
	Biome  string
	Layers []FlatLayer
}

// NormalizeWorldPreset canonicalizes a `level-type` string to one of the 6
// vanilla Minecraft 26.1.2 preset keys. Unknown or empty values default to
// PresetNormal ("minecraft:normal").
func NormalizeWorldPreset(levelType string) string {
	raw := strings.ToLower(strings.TrimSpace(levelType))
	if raw == "" {
		return PresetNormal
	}
	raw = strings.TrimPrefix(raw, "minecraft:")
	switch raw {
	case "", "normal", "default":
		return PresetNormal
	case "flat", "superflat":
		return PresetFlat
	case "large_biomes", "largebiomes":
		return PresetLargeBiomes
	case "amplified":
		return PresetAmplified
	case "single_biome_surface", "single_biome", "singlebiome":
		return PresetSingleBiomeSurface
	case "debug_all_block_states", "debug":
		return PresetDebugAllStates
	default:
		return PresetNormal
	}
}

// IsNormalOverworldPreset reports whether levelType resolves to the default
// vanilla Overworld preset ("minecraft:normal" / "default" / "").
func IsNormalOverworldPreset(levelType string) bool {
	return NormalizeWorldPreset(levelType) == PresetNormal
}

// NewOverworldGeneratorForPreset constructs an Overworld chunk Generator for
// the requested vanilla world preset (`level-type`) and `generator-settings`:
//   - minecraft:normal / default / "": exact vanilla Overworld generator (generatorVersion = 65).
//   - minecraft:flat: superflat generator supporting both Vanilla JSON and classic preset strings.
//   - minecraft:large_biomes: vanilla Overworld with 4x horizontal climate/biome scaling (/4).
//   - minecraft:amplified: vanilla Overworld with amplified vertical terrain relief within MinY..MaxY.
//   - minecraft:single_biome_surface: vanilla Overworld terrain with every biome cell forced to one biome.
//   - minecraft:debug_all_block_states: vanilla MC 26.1.2 debug world (all block states at Y=70 above barrier Y=60).
func NewOverworldGeneratorForPreset(seed int64, levelType, generatorSettings string) Generator {
	switch NormalizeWorldPreset(levelType) {
	case PresetFlat:
		return newFlatPresetGenerator(generatorSettings)
	case PresetLargeBiomes:
		return newLargeBiomesGenerator(seed)
	case PresetAmplified:
		return newAmplifiedGenerator(seed)
	case PresetSingleBiomeSurface:
		return newSingleBiomeSurfaceGenerator(seed, generatorSettings)
	case PresetDebugAllStates:
		return newDebugAllBlockStatesGenerator()
	default:
		return NewVanillaRegionGenerator(seed)
	}
}

// ============================================================================
// 1. Superflat (`minecraft:flat`)
// ============================================================================

func defaultFlatPresetSettings() FlatPresetSettings {
	return FlatPresetSettings{
		Biome: "minecraft:plains",
		Layers: []FlatLayer{
			{Block: "minecraft:bedrock", Height: 1},
			{Block: "minecraft:dirt", Height: 2},
			{Block: "minecraft:grass_block", Height: 1},
		},
	}
}

func normalizePresetResourceID(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}

func resolvePresetBiome(name string) (string, uint16) {
	norm := normalizePresetResourceID(name)
	if norm == "" {
		return "minecraft:plains", BiomePlains
	}
	if id := registry.Index("minecraft:worldgen/biome", norm); id >= 0 {
		return norm, uint16(id)
	}
	return "minecraft:plains", BiomePlains
}

func resolvePresetBlockState(name string) uint16 {
	norm := normalizePresetResourceID(name)
	if norm == "" || norm == "minecraft:air" || norm == "minecraft:cave_air" || norm == "minecraft:void_air" {
		return StateAir
	}
	if id, ok := DefaultBlockStateID(norm); ok {
		return id
	}
	return StateAir
}

// ParseFlatGeneratorSettings parses Vanilla superflat `generator-settings` in
// either JSON format (`{"biome":"minecraft:plains","layers":[{"block":"...","height":1}]}`)
// or classic string format (`minecraft:bedrock,2*minecraft:dirt,minecraft:grass_block;minecraft:plains`).
// Empty or invalid inputs fall back to classic plains superflat (1x bedrock, 2x dirt, 1x grass_block).
func ParseFlatGeneratorSettings(raw string) FlatPresetSettings {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultFlatPresetSettings()
	}

	// 1. Vanilla JSON format.
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			Biome  string       `json:"biome"`
			Layers *[]FlatLayer `json:"layers"`
		}
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			out := defaultFlatPresetSettings()
			if parsed.Biome != "" {
				out.Biome, _ = resolvePresetBiome(parsed.Biome)
			}
			if parsed.Layers != nil {
				layers := make([]FlatLayer, 0, len(*parsed.Layers))
				for _, l := range *parsed.Layers {
					if l.Height <= 0 {
						continue
					}
					blk := normalizePresetResourceID(l.Block)
					if blk == "" {
						continue
					}
					layers = append(layers, FlatLayer{Block: blk, Height: l.Height})
				}
				out.Layers = layers
			}
			return out
		}
	}

	// 2. Classic superflat preset string:
	//    [version;]layer1,layer2,...[;biome[;options]]
	parts := strings.Split(trimmed, ";")
	layerPart := ""
	biomePart := ""
	if len(parts) > 0 {
		first := strings.TrimSpace(parts[0])
		// Legacy numeric version prefix (e.g. "3;minecraft:bedrock,...;minecraft:plains").
		if _, err := strconv.Atoi(first); err == nil && len(parts) >= 2 {
			layerPart = strings.TrimSpace(parts[1])
			if len(parts) >= 3 {
				biomePart = strings.TrimSpace(parts[2])
			}
		} else {
			layerPart = first
			if len(parts) >= 2 {
				biomePart = strings.TrimSpace(parts[1])
			}
		}
	}

	var layers []FlatLayer
	if layerPart != "" {
		for _, token := range strings.Split(layerPart, ",") {
			token = strings.TrimSpace(token)
			if token == "" {
				continue
			}
			count := 1
			blockName := token
			if idx := strings.IndexByte(token, '*'); idx >= 0 {
				nStr := strings.TrimSpace(token[:idx])
				bStr := strings.TrimSpace(token[idx+1:])
				if n, err := strconv.Atoi(nStr); err == nil {
					count = n
					blockName = bStr
				}
			}
			if count <= 0 {
				continue
			}
			blk := normalizePresetResourceID(blockName)
			if blk == "" {
				continue
			}
			layers = append(layers, FlatLayer{Block: blk, Height: count})
		}
	}

	out := defaultFlatPresetSettings()
	if len(layers) > 0 {
		out.Layers = layers
	}
	if biomePart != "" {
		// Ignore legacy numeric biome IDs that don't resolve; named biomes resolve cleanly.
		if _, err := strconv.Atoi(biomePart); err != nil {
			out.Biome, _ = resolvePresetBiome(biomePart)
		}
	}
	return out
}

func newFlatPresetGenerator(generatorSettings string) Generator {
	cfg := ParseFlatGeneratorSettings(generatorSettings)
	_, bID := resolvePresetBiome(cfg.Biome)

	var col [WorldHeight]uint16
	yIdx := 0
	topNonAir := -1
	for _, layer := range cfg.Layers {
		if yIdx >= WorldHeight {
			break
		}
		state := resolvePresetBlockState(layer.Block)
		for h := 0; h < layer.Height && yIdx < WorldHeight; h++ {
			col[yIdx] = state
			if state != StateAir {
				topNonAir = yIdx
			}
			yIdx++
		}
	}

	return func(cx, cz int32) *Chunk {
		c := NewChunk(cx, cz, bID)
		if topNonAir < 0 {
			return c
		}
		maxSec := topNonAir >> 4
		if maxSec >= SectionCount {
			maxSec = SectionCount - 1
		}
		for si := 0; si <= maxSec; si++ {
			yBase := si << 4
			hasSolid := false
			for ly := 0; ly < 16; ly++ {
				if col[yBase+ly] != StateAir {
					hasSolid = true
					break
				}
			}
			if !hasSolid {
				continue
			}
			sec := new([sectionVol]uint16)
			for ly := 0; ly < 16; ly++ {
				s := col[yBase+ly]
				if s == StateAir {
					continue
				}
				base := ly << 8
				for xz := 0; xz < 256; xz++ {
					sec[base|xz] = s
				}
			}
			c.sections[si] = sec
		}
		return c
	}
}

// ============================================================================
// 2. Large Biomes (`minecraft:large_biomes`)
// ============================================================================

// scaledXZDensity scales horizontal (X, Z) coordinates before delegating to
// inner, matching vanilla's 4x horizontal biome/climate scaling (scale = 0.25).
type scaledXZDensity struct {
	inner worldgen.DensityFunction
	scale float64
}

func (s *scaledXZDensity) Compute(c worldgen.FunctionContext) float64 {
	if s.inner == nil {
		return 0
	}
	c.X *= s.scale
	c.Z *= s.scale
	return s.inner.Compute(c)
}

func newLargeBiomesGenerator(seed int64) Generator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	const scale = 0.25 // exact vanilla /4 horizontal coordinate scaling

	odLarge := *od
	odLarge.Temperature = &scaledXZDensity{inner: od.Temperature, scale: scale}
	odLarge.Humidity = &scaledXZDensity{inner: od.Humidity, scale: scale}
	odLarge.Continentalness = &scaledXZDensity{inner: od.Continentalness, scale: scale}
	odLarge.Erosion = &scaledXZDensity{inner: od.Erosion, scale: scale}
	odLarge.Weirdness = &scaledXZDensity{inner: od.Weirdness, scale: scale}
	odLarge.Depth = &scaledXZDensity{inner: od.Depth, scale: scale}
	if od.PreliminarySurfaceLevel != nil {
		odLarge.PreliminarySurfaceLevel = &scaledXZDensity{inner: od.PreliminarySurfaceLevel, scale: scale}
	}
	if len(od.Interpolated) > 0 {
		interp := make([]*worldgen.Interpolated, len(od.Interpolated))
		copy(interp, od.Interpolated)
		// Interpolated[0] is the main overworld terrain density branch; scale it
		// horizontally by 1/4 so continents, oceans, and mountains stay aligned
		// with the 4x biomes while caves and ore veins remain at normal scale.
		interp[0] = &worldgen.Interpolated{
			Index: od.Interpolated[0].Index,
			Inner: &scaledXZDensity{inner: od.Interpolated[0].Inner, scale: scale},
		}
		odLarge.Interpolated = interp
	}

	return func(cx, cz int32) *Chunk {
		return generateVanilla(&odLarge, fluidPicker, veins, carver, seed, cx, cz)
	}
}

// ============================================================================
// 3. Amplified (`minecraft:amplified`)
// ============================================================================

// amplifiedTerrainDensity transforms the main overworld terrain density above
// sea level to produce vanilla Amplified relief: dramatically raised mountain
// offsets, halved vertical compression (steeper soaring peaks), stronger ridge
// jaggedness, and a smooth top slide strictly within [MinY, MinY+WorldHeight).
type amplifiedTerrainDensity struct {
	inner   worldgen.DensityFunction
	cont    worldgen.DensityFunction
	erosion worldgen.DensityFunction
	weird   worldgen.DensityFunction
}

func (a *amplifiedTerrainDensity) Compute(c worldgen.FunctionContext) float64 {
	if a.inner == nil {
		return 0
	}
	// Preserve oceans, beaches, caves, bedrock, and deepslate below sea level.
	if c.Y <= float64(SeaLevel) {
		return a.inner.Compute(c)
	}
	// Strictly clamp air at the top of the world so terrain never exceeds MaxY.
	const (
		topSlideStart = 288.0
		topSlideEnd   = 314.0
		seaY          = float64(SeaLevel)
	)
	if c.Y >= topSlideEnd {
		return -1.0
	}

	colCtx := worldgen.FunctionContext{X: c.X, Y: seaY, Z: c.Z}
	cont := 0.0
	if a.cont != nil {
		cont = a.cont.Compute(colCtx)
	}
	erosion := 0.0
	if a.erosion != nil {
		erosion = a.erosion.Compute(colCtx)
	}
	weird := 0.0
	if a.weird != nil {
		weird = a.weird.Compute(colCtx)
	}

	// Inland terrain gets dramatically stretched vertically (factor 2.1..3.0),
	// matching vanilla Amplified's doubled offset + halved vertical factor.
	landWeight := clamp01((cont + 0.18) / 0.35)
	mountainWeight := clamp01((0.6 - erosion) / 1.4)
	ridge := 1.0 - math.Abs(3.0*math.Abs(weird)-2.0)
	if ridge < 0 {
		ridge = 0
	}
	ampScale := 1.0 + landWeight*(1.35+0.95*mountainWeight+0.55*ridge)

	sampleY := seaY + (c.Y-seaY)/ampScale
	sampled := a.inner.Compute(worldgen.FunctionContext{X: c.X, Y: sampleY, Z: c.Z})

	// Add vanilla-style amplified offset & jagged cliff boost on positive land.
	if landWeight > 0 && c.Y < topSlideStart {
		heightT := 1.0 - clamp01((c.Y-seaY)/(topSlideStart-seaY))
		boost := landWeight * (0.28 + 0.42*mountainWeight + 0.30*ridge) * heightT
		sampled += boost
	}

	// Smooth top slide between topSlideStart (288) and topSlideEnd (314) so peaks
	// taper cleanly without flat-chopping at the build height ceiling (319).
	if c.Y > topSlideStart {
		t := (c.Y - topSlideStart) / (topSlideEnd - topSlideStart)
		sampled = sampled*(1.0-t) - 0.75*t
	}
	return sampled
}

type amplifiedPrelimSurface struct {
	inner worldgen.DensityFunction
}

func (p *amplifiedPrelimSurface) Compute(c worldgen.FunctionContext) float64 {
	if p.inner == nil {
		return float64(SeaLevel)
	}
	v := p.inner.Compute(c)
	if v <= float64(SeaLevel) {
		return v
	}
	boosted := float64(SeaLevel) + (v-float64(SeaLevel))*2.2
	if boosted > 304 {
		boosted = 304
	}
	return boosted
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func newAmplifiedGenerator(seed int64) Generator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)

	odAmp := *od
	if len(od.Interpolated) > 0 {
		interp := make([]*worldgen.Interpolated, len(od.Interpolated))
		copy(interp, od.Interpolated)
		interp[0] = &worldgen.Interpolated{
			Index: od.Interpolated[0].Index,
			Inner: &amplifiedTerrainDensity{
				inner:   od.Interpolated[0].Inner,
				cont:    od.Continentalness,
				erosion: od.Erosion,
				weird:   od.Weirdness,
			},
		}
		odAmp.Interpolated = interp
	}
	if od.PreliminarySurfaceLevel != nil {
		odAmp.PreliminarySurfaceLevel = &amplifiedPrelimSurface{inner: od.PreliminarySurfaceLevel}
	}

	return func(cx, cz int32) *Chunk {
		return generateVanilla(&odAmp, fluidPicker, veins, carver, seed, cx, cz)
	}
}

// ============================================================================
// 4. Single Biome (`minecraft:single_biome_surface`)
// ============================================================================

// ParseSingleBiomeGeneratorSettings extracts the configured biome ID from
// `generator-settings` (accepting plain biome name like "minecraft:desert" or
// "desert", or JSON like `{"biome":"minecraft:badlands"}`). Defaults to
// "minecraft:plains".
func ParseSingleBiomeGeneratorSettings(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "minecraft:plains"
	}
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			Biome       string `json:"biome"`
			BiomeSource struct {
				Biome string `json:"biome"`
			} `json:"biome_source"`
		}
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			if parsed.Biome != "" {
				name, _ := resolvePresetBiome(parsed.Biome)
				return name
			}
			if parsed.BiomeSource.Biome != "" {
				name, _ := resolvePresetBiome(parsed.BiomeSource.Biome)
				return name
			}
		}
		return "minecraft:plains"
	}
	// Accept either a bare biome name or a semicolon-delimited string.
	if idx := strings.IndexByte(trimmed, ';'); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	name, _ := resolvePresetBiome(trimmed)
	return name
}

type fixedBiomeGetter struct {
	name string
}

func (f fixedBiomeGetter) BiomeAt(_, _, _ int) string {
	return f.name
}

func newSingleBiomeSurfaceGenerator(seed int64, generatorSettings string) Generator {
	biomeName := ParseSingleBiomeGeneratorSettings(generatorSettings)
	_, bID := resolvePresetBiome(biomeName)
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)

	return func(cx, cz int32) *Chunk {
		return generateSingleBiomeVanilla(od, fluidPicker, veins, carver, seed, cx, cz, biomeName, bID)
	}
}

func generateSingleBiomeVanilla(
	od *worldgen.OverworldDensity,
	fluidPicker worldgen.FluidPicker,
	veins *worldgen.OreVeinifier,
	carver *worldgen.Carver,
	seed int64,
	cx, cz int32,
	singleBiomeName string,
	singleBiomeID uint16,
) *Chunk {
	scratch := acquireVanillaScratch(len(od.Interpolated))
	defer releaseVanillaScratch(scratch)

	c := NewChunk(cx, cz, singleBiomeID)
	baseX, baseZ := int(cx)*16, int(cz)*16
	grids := scratch.grids
	nInterp := len(od.Interpolated)

	for ix := 0; ix <= cellsXZ; ix++ {
		wx := float64(baseX + ix*cellWidth)
		for iz := 0; iz <= cellsXZ; iz++ {
			wz := float64(baseZ + iz*cellWidth)
			for iy := 0; iy <= cellsY; iy++ {
				ctx := worldgen.FunctionContext{X: wx, Y: float64(MinY + iy*cellHeight), Z: wz}
				for n, node := range od.Interpolated {
					grids[n][ix][iz][iy] = node.Inner.Compute(ctx)
				}
			}
		}
	}

	surfaceRule, ruleErr := od.SurfaceRule()
	var aq *worldgen.Aquifer
	if od.AquifersEnabled {
		aq = worldgen.NewAquifer(od, int(cx), int(cz), fluidPicker)
		defer worldgen.ReleaseAquifer(aq)
	}

	columns := &scratch.columns
	surfTop := &scratch.surfTop
	worldSurface := &scratch.worldSurface
	interp := scratch.workerInterp(0, nInterp)

	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			surfTop[lx][lz], worldSurface[lx][lz] =
				fillVanillaColumn(od, aq, fluidPicker, veins, nil, grids, interp, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
		}
	}

	bg := fixedBiomeGetter{name: singleBiomeName}
	if ruleErr == nil {
		sctx := surfaceRule.AcquireContext()
		sctx.BiomeGetter = bg
		defer worldgen.ReleaseSurfaceContext(sctx)
		isExt := singleBiomeName == "minecraft:eroded_badlands" ||
			singleBiomeName == "minecraft:frozen_ocean" ||
			singleBiomeName == "minecraft:deep_frozen_ocean"
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				top := worldSurface[lx][lz] - MinY
				if applySurfaceRuleColumnFast(od, surfaceRule, sctx, &columns[lx][lz],
					baseX+lx, baseZ+lz, lx, lz, worldSurface, "", top, singleBiomeName, isExt) {
					surfTop[lx][lz], worldSurface[lx][lz] = refreshColumnSurfaceHeight(&columns[lx][lz])
				}
			}
		}
	} else {
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				fillLegacySurface(&columns[lx][lz], surfTop[lx][lz], newColumnRand(baseX+lx, baseZ+lz, int(seed)))
			}
		}
	}

	if carver != nil && ruleErr == nil {
		carveCtx := surfaceRule.AcquireContext()
		carveCtx.BiomeGetter = bg
		scratch.carveView = carveView{
			cols: columns, od: od, rules: surfaceRule,
			sctx: carveCtx, biomes: &scratch.biomeName,
			worldSurface: worldSurface, baseX: baseX, baseZ: baseZ,
		}
		carver.CarveChunk(&scratch.carveView, aq, int(cx), int(cz))
		worldgen.ReleaseSurfaceContext(carveCtx)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				surfTop[lx][lz], _ = classifyColumn(&columns[lx][lz])
			}
		}
	}

	// Copy filled columns into chunk sections.
	maxTopY := MinY - 1
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			if y := worldSurface[lx][lz]; y > maxTopY {
				maxTopY = y
			}
		}
	}
	if maxTopY >= MinY {
		maxSec := (maxTopY - MinY) >> 4
		if maxSec >= SectionCount {
			maxSec = SectionCount - 1
		}
		for si := 0; si <= maxSec; si++ {
			yBase := si << 4
			var sec *[sectionVol]uint16
			for lz := 0; lz < 16; lz++ {
				zOff := lz << 4
				for lx := 0; lx < 16; lx++ {
					seg := columns[lx][lz][yBase : yBase+16 : yBase+16]
					for ly, s := range seg {
						if s != StateAir {
							if sec == nil {
								sec = new([sectionVol]uint16)
								c.sections[si] = sec
							}
							sec[(ly<<8)|zOff|lx] = s
						}
					}
				}
			}
		}
	}

	// Every biome cell stays singleBiomeID (chunk default biome); populate the
	// 2D biome array with singleBiomeName for decoration.
	biomeNames := &scratch.biomeName
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			biomeNames[lx][lz] = singleBiomeName
		}
	}
	decorate(c, od, cx, cz, seed, surfTop, biomeNames)
	return c
}

// ============================================================================
// 5. Debug World (`minecraft:debug_all_block_states`)
// ============================================================================

const (
	// DebugBarrierY is the Y level of the minecraft:barrier floor in Vanilla's
	// DebugLevelSource (Y = 60).
	DebugBarrierY = 60
	// DebugBlockStatesY is the Y level at which every registered block state is
	// placed in Vanilla's DebugLevelSource (Y = 70).
	DebugBlockStatesY = 70
)

var (
	debugStatesOnce sync.Once
	debugAllStates  []uint16
	debugGridWidth  int
	debugGridHeight int
	debugBarrierID  uint16
)

func initDebugAllBlockStates() {
	debugStatesOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		states := make([]uint16, 0, totalBlockStates)
		for id := 0; id < totalBlockStates; id++ {
			if stateByIDTable[id].Name != "" {
				states = append(states, uint16(id))
			}
		}
		debugAllStates = states
		if len(states) > 0 {
			debugGridWidth = int(math.Ceil(math.Sqrt(float64(len(states)))))
			debugGridHeight = int(math.Ceil(float64(len(states)) / float64(debugGridWidth)))
		}
		if b, ok := DefaultBlockStateID("minecraft:barrier"); ok {
			debugBarrierID = b
		} else {
			debugBarrierID = StateBedrock
		}
	})
}

// DebugAllBlockStatesCount returns the total number of registered block states
// laid out by the `minecraft:debug_all_block_states` world preset.
func DebugAllBlockStatesCount() int {
	initDebugAllBlockStates()
	return len(debugAllStates)
}

// DebugBlockStateAt returns the block state placed at world (wx, DebugBlockStatesY, wz)
// in the `minecraft:debug_all_block_states` preset (matching Vanilla's
// DebugLevelSource.getBlockStateFor 2x2-spaced odd positive grid).
func DebugBlockStateAt(wx, wz int) (uint16, bool) {
	initDebugAllBlockStates()
	if wx <= 0 || wz <= 0 || wx%2 == 0 || wz%2 == 0 {
		return StateAir, false
	}
	gx := wx / 2
	gz := wz / 2
	if gx < 0 || gx >= debugGridWidth || gz < 0 || gz >= debugGridHeight {
		return StateAir, false
	}
	idx := gz*debugGridWidth + gx
	if idx < 0 || idx >= len(debugAllStates) {
		return StateAir, false
	}
	return debugAllStates[idx], true
}

func newDebugAllBlockStatesGenerator() Generator {
	initDebugAllBlockStates()
	barrier := debugBarrierID
	barrierSecIdx := (DebugBarrierY - MinY) >> 4
	barrierLY := (DebugBarrierY - MinY) & 15
	statesSecIdx := (DebugBlockStatesY - MinY) >> 4
	statesLY := (DebugBlockStatesY - MinY) & 15

	return func(cx, cz int32) *Chunk {
		c := NewChunk(cx, cz, BiomePlains)

		// Solid minecraft:barrier floor at Y = 60 across the entire chunk.
		bSec := c.sections[barrierSecIdx]
		if bSec == nil {
			bSec = new([sectionVol]uint16)
			c.sections[barrierSecIdx] = bSec
		}
		bBase := barrierLY << 8
		for xz := 0; xz < 256; xz++ {
			bSec[bBase|xz] = barrier
		}

		// Deterministic 2x2-spaced grid of EVERY registered block state at Y = 70.
		baseX := int(cx) * 16
		baseZ := int(cz) * 16
		if baseX+15 <= 0 || baseZ+15 <= 0 {
			return c
		}
		var sSec *[sectionVol]uint16
		sBase := statesLY << 8
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			if wx <= 0 || wx%2 == 0 {
				continue
			}
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				if wz <= 0 || wz%2 == 0 {
					continue
				}
				if st, ok := DebugBlockStateAt(wx, wz); ok && st != StateAir {
					if sSec == nil {
						sSec = c.sections[statesSecIdx]
						if sSec == nil {
							sSec = new([sectionVol]uint16)
							c.sections[statesSecIdx] = sSec
						}
					}
					sSec[sBase|(lz<<4)|lx] = st
				}
			}
		}
		return c
	}
}
