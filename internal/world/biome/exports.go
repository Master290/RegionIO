package biome

import "regionio/internal/worldgen"

// Overworld coordinate and registry constants needed by biome lookup and zoom.
const (
	// BiomePlains is the network ID (registry index) of minecraft:plains.
	BiomePlains uint16 = 40

	// MinY is the overworld minimum block Y coordinate (-64).
	MinY = -64

	// WorldHeight is the overworld total vertical height in blocks (384).
	WorldHeight = 384

	// SeaLevel is the overworld sea level (63).
	SeaLevel = 63

	// biomeCellSize is the side length in blocks of one biome quart cell (4).
	biomeCellSize = 4

	// BiomeZoomSpan is the quart column span a chunk's zoomed biome lookups reach (6).
	BiomeZoomSpan = biomeZoomSpan

	// BiomeQuartsY is the number of vertical biome quart cells across WorldHeight (96).
	BiomeQuartsY = biomeQuartsY

	// BiomeMinQuartY is the minimum vertical biome quart coordinate (-16).
	BiomeMinQuartY = biomeMinQuartY
)

// ColumnBiomeIndex is the pre-built 5D biome search index used for fast
// per-column depth-axis biome resolution.
type ColumnBiomeIndex = columnBiomeIndex

// ColumnBiomeSolution holds the exact per-depth-group winning biomes for a
// single (wx, wz) column.
type ColumnBiomeSolution = columnBiomeSolution

// ZoomedBiomes caches BiomeManager.getBiome Voronoi quart lookups for one chunk.
type ZoomedBiomes = zoomedBiomes

// BiomeParametersJSON returns the raw embedded vanilla biome_parameters.json bytes.
func BiomeParametersJSON() []byte { return biomeParametersJSON }

// LoadBiomeTable parses the embedded vanilla biome_parameters.json once and
// returns the full ParameterTable (surface + underground twins + cave biomes).
func LoadBiomeTable() *worldgen.ParameterTable { return loadBiomeTable() }

// PossibleBiomeOrder returns the first-seen biome order from biome_parameters.json.
func PossibleBiomeOrder() []string { return possibleBiomeOrder() }

// ParseBiomeParametersJSON scans biome_parameters.json bytes into quantized
// BiomeParameters and first-seen biome order without reflection.
func ParseBiomeParametersJSON(data []byte) ([]worldgen.BiomeParameter, []string, error) {
	return parseBiomeParametersJSON(data)
}

// BiomeID resolves a canonical biome name (e.g. "minecraft:plains") to its
// synced registry numeric ID, falling back to BiomePlains.
func BiomeID(name string) uint16 { return biomeID(name) }

// ObfuscateBiomeSeed implements vanilla BiomeManager.obfuscateSeed (first 8
// bytes of SHA-256 of the little-endian seed).
func ObfuscateBiomeSeed(seed int64) int64 { return obfuscateBiomeSeed(seed) }

// LCGNext advances vanilla's 64-bit LinearCongruentialGenerator used by biome
// Voronoi zooming.
func LCGNext(a, b int64) int64 { return lcgNext(a, b) }

// ZoomQuart implements vanilla BiomeManager.getBiome quart resolution for a
// world block coordinate (x, y, z).
func ZoomQuart(zoomSeed int64, x, y, z int) (qx, qy, qz int) {
	return zoomQuart(zoomSeed, x, y, z)
}

// LoadColumnBiomeIndex builds and caches the 5D column biome search index once.
func LoadColumnBiomeIndex() *ColumnBiomeIndex { return loadColumnBiomeIndex() }

// SolveColumnBiomes solves all depth groups for a 2D climate sample.
func SolveColumnBiomes(s2D worldgen.Sample2D) ColumnBiomeSolution {
	return solveColumnBiomes(s2D)
}

// Solve solves all depth groups for a 2D climate sample using idx.
func (idx *columnBiomeIndex) Solve(s2D worldgen.Sample2D) ColumnBiomeSolution {
	return idx.solve(s2D)
}

// AtQuantizedDepth resolves the winning biome name and registry ID for a
// quantized depth value.
func (s *columnBiomeSolution) AtQuantizedDepth(qDepth int64) (string, uint16) {
	return s.atQuantizedDepth(qDepth)
}

// BiomeNameAtDepth resolves the winning biome name at (wx, wy, wz).
func (s *columnBiomeSolution) BiomeNameAtDepth(od *worldgen.OverworldDensity, wx, wy, wz int) string {
	return s.biomeNameAtDepth(od, wx, wy, wz)
}

// BiomeIDAtDepth resolves the winning biome registry ID at (wx, wy, wz).
func (s *columnBiomeSolution) BiomeIDAtDepth(od *worldgen.OverworldDensity, wx, wy, wz int) uint16 {
	return s.biomeIDAtDepth(od, wx, wy, wz)
}

// NewZoomedBiomes acquires a pooled ZoomedBiomes configured for chunk (cx, cz).
func NewZoomedBiomes(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *ZoomedBiomes {
	return newZoomedBiomes(od, seed, cx, cz)
}

// ReleaseZoomedBiomes resets and returns z to the pool.
func ReleaseZoomedBiomes(z *ZoomedBiomes) { releaseZoomedBiomes(z) }

// QX0 returns the minimum cached quart X coordinate (cx*4 - 1).
func (z *zoomedBiomes) QX0() int { return z.qx0 }

// QZ0 returns the minimum cached quart Z coordinate (cz*4 - 1).
func (z *zoomedBiomes) QZ0() int { return z.qz0 }

// ColumnSolution returns the cached 5D column solution for grid indices (i, k)
// at quart coordinates (qx, qz).
func (z *zoomedBiomes) ColumnSolution(i, k, qx, qz int) *ColumnBiomeSolution {
	return z.columnSolution(i, k, qx, qz)
}
