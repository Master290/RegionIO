package world

import (
	"regionio/internal/world/biome"
	"regionio/internal/worldgen"
)

// biome_facade.go preserves 100% backwards-compatible exported and internal
// biome lookup / Voronoi zoom symbols in package world after extracting them
// into the leaf package internal/world/biome.

const (
	biomeZoomSpan  = biome.BiomeZoomSpan
	biomeQuartsY   = biome.BiomeQuartsY
	biomeMinQuartY = biome.BiomeMinQuartY
)

type (
	columnBiomeIndex    = biome.ColumnBiomeIndex
	columnBiomeSolution = biome.ColumnBiomeSolution
	zoomedBiomes        = biome.ZoomedBiomes
)

var biomeParametersJSON = biome.BiomeParametersJSON()

func loadBiomeTable() *worldgen.ParameterTable { return biome.LoadBiomeTable() }
func possibleBiomeOrder() []string             { return biome.PossibleBiomeOrder() }
func parseBiomeParametersJSON(data []byte) ([]worldgen.BiomeParameter, []string, error) {
	return biome.ParseBiomeParametersJSON(data)
}

// BiomeAt evaluates the overworld biome registry ID at surface block (wx, wz).
func BiomeAt(od *worldgen.OverworldDensity, wx, wz int) uint16 {
	return biome.BiomeAt(od, wx, wz)
}

// BiomeNameAt evaluates the overworld biome canonical name at surface block (wx, wz).
func BiomeNameAt(od *worldgen.OverworldDensity, wx, wz int) string {
	return biome.BiomeNameAt(od, wx, wz)
}

// BiomeAt3D evaluates the overworld biome registry ID at 3D block (wx, wy, wz).
func BiomeAt3D(od *worldgen.OverworldDensity, s2D worldgen.Sample2D, wx, wy, wz int) uint16 {
	return biome.BiomeAt3D(od, s2D, wx, wy, wz)
}

func biomeID(name string) uint16          { return biome.BiomeID(name) }
func obfuscateBiomeSeed(seed int64) int64 { return biome.ObfuscateBiomeSeed(seed) }
func lcgNext(a, b int64) int64            { return biome.LCGNext(a, b) }
func sq(v float64) float64                { return v * v }
func zoomQuart(zoomSeed int64, x, y, z int) (int, int, int) {
	return biome.ZoomQuart(zoomSeed, x, y, z)
}
func loadColumnBiomeIndex() *columnBiomeIndex { return biome.LoadColumnBiomeIndex() }
func solveColumnBiomes(s2D worldgen.Sample2D) columnBiomeSolution {
	return biome.SolveColumnBiomes(s2D)
}
func newZoomedBiomes(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *zoomedBiomes {
	return biome.NewZoomedBiomes(od, seed, cx, cz)
}
func releaseZoomedBiomes(z *zoomedBiomes) { biome.ReleaseZoomedBiomes(z) }
