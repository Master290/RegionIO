package world

import (
	_ "embed"
	"fmt"
	"sync"

	"regionio/internal/registry"
	"regionio/internal/world/blockstate"
	"regionio/internal/worldgen"
)

//go:embed biome_parameters.json
var biomeParametersJSON []byte

// biomeTable is the full biome parameter table (surface + underground twins +
// cave biomes), built once at init.
var (
	biomeTable     *worldgen.ParameterTable
	biomeTableOnce sync.Once
	biomeOrder     []string
)

// loadBiomeTable parses the embedded biome parameters once and returns the full
// ParameterTable. Panics on a parse error (a corrupt embedded table is a
// build-time bug, not a runtime condition).
func loadBiomeTable() *worldgen.ParameterTable {
	biomeTableOnce.Do(func() {
		params, order, err := parseBiomeParametersJSON(biomeParametersJSON)
		if err != nil {
			panic(fmt.Sprintf("world: parsing embedded biome_parameters.json: %v", err))
		}
		biomeOrder = order
		biomeTable = worldgen.NewParameterTable(params)
	})
	return biomeTable
}

func possibleBiomeOrder() []string {
	loadBiomeTable()
	return biomeOrder
}

// parseBiomeParametersJSON scans biome_parameters.json directly into quantized
// BiomeParameters and the first-seen biome order without reflection or
// intermediate maps/structs.

type biomeJSONScanner struct {
	blockstate.JSONScanner
}

func (s *biomeJSONScanner) skipWS()                              { s.SkipWS() }
func (s *biomeJSONScanner) peek() (byte, bool)                   { return s.Peek() }
func (s *biomeJSONScanner) expect(want byte) error               { return s.Expect(want) }
func (s *biomeJSONScanner) expectEOF() error                     { return s.ExpectEOF() }
func (s *biomeJSONScanner) readNull() bool                       { return s.ReadNull() }
func (s *biomeJSONScanner) readStringRaw() ([]byte, bool, error) { return s.ReadStringRaw() }
func (s *biomeJSONScanner) readFloat64() (float64, error)        { return s.ReadFloat64() }
func (s *biomeJSONScanner) skipValue() error                     { return s.SkipValue() }

func parseBiomeParametersJSON(data []byte) ([]worldgen.BiomeParameter, []string, error) {
	sc := biomeJSONScanner{blockstate.NewJSONScanner(data)}
	sc.skipWS()
	if sc.readNull() {
		if err := sc.expectEOF(); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if err := sc.expect('{'); err != nil {
		return nil, nil, err
	}

	capHint := len(data) / 450
	if capHint < 8 {
		capHint = 8
	}
	var params []worldgen.BiomeParameter
	var order []string

	sc.skipWS()
	if b, ok := sc.peek(); ok && b == '}' {
		sc.Advance()
		if err := sc.expectEOF(); err != nil {
			return nil, nil, err
		}
		return params, order, nil
	}

	biomeIntern := make(map[string]string, 64)
	seen := make(map[string]bool, 64)

	for {
		keyRaw, _, err := sc.readStringRaw()
		if err != nil {
			return nil, nil, fmt.Errorf("reading top-level key: %w", err)
		}
		sc.skipWS()
		if err := sc.expect(':'); err != nil {
			return nil, nil, err
		}
		if string(keyRaw) == "biomes" {
			sc.skipWS()
			if sc.readNull() {
				params = nil
				order = nil
				clear(seen)
			} else {
				if err := sc.expect('['); err != nil {
					return nil, nil, fmt.Errorf("biomes array: %w", err)
				}
				if params == nil {
					params = make([]worldgen.BiomeParameter, 0, capHint)
					order = make([]string, 0, 64)
				} else {
					params = params[:0]
					order = order[:0]
					clear(seen)
				}
				sc.skipWS()
				if b, ok := sc.peek(); ok && b == ']' {
					sc.Advance()
				} else {
					for {
						sc.skipWS()
						if sc.readNull() {
							// Null entry has missing depth; skipped defensively.
						} else {
							p, ok, err := sc.readBiomeEntry(biomeIntern)
							if err != nil {
								return nil, nil, err
							}
							if ok {
								params = append(params, p)
								if !seen[p.Name] {
									seen[p.Name] = true
									order = append(order, p.Name)
								}
							}
						}
						sc.skipWS()
						b, ok := sc.peek()
						if !ok {
							return nil, nil, fmt.Errorf("unexpected EOF in biomes array")
						}
						if b == ',' {
							sc.Advance()
							continue
						}
						if b == ']' {
							sc.Advance()
							break
						}
						return nil, nil, fmt.Errorf("expected ',' or ']' in biomes array at offset %d", sc.Pos())
					}
				}
			}
		} else {
			if err := sc.skipValue(); err != nil {
				return nil, nil, fmt.Errorf("skipping top-level key %q: %w", string(keyRaw), err)
			}
		}

		sc.skipWS()
		b, ok := sc.peek()
		if !ok {
			return nil, nil, fmt.Errorf("unexpected EOF in root object")
		}
		if b == ',' {
			sc.Advance()
			continue
		}
		if b == '}' {
			sc.Advance()
			break
		}
		return nil, nil, fmt.Errorf("expected ',' or '}' in root object at offset %d", sc.Pos())
	}

	if err := sc.expectEOF(); err != nil {
		return nil, nil, err
	}
	return params, order, nil
}

func (s *biomeJSONScanner) readBiomeEntry(biomeIntern map[string]string) (worldgen.BiomeParameter, bool, error) {
	if err := s.expect('{'); err != nil {
		return worldgen.BiomeParameter{}, false, err
	}
	var out worldgen.BiomeParameter
	depthOK := false

	s.skipWS()
	if b, ok := s.peek(); ok && b == '}' {
		s.Advance()
		return out, false, nil
	}

	for {
		keyRaw, _, err := s.readStringRaw()
		if err != nil {
			return worldgen.BiomeParameter{}, false, fmt.Errorf("biome entry key: %w", err)
		}
		s.skipWS()
		if err := s.expect(':'); err != nil {
			return worldgen.BiomeParameter{}, false, err
		}
		switch string(keyRaw) {
		case "biome":
			s.skipWS()
			if !s.readNull() {
				rawName, _, err := s.readStringRaw()
				if err != nil {
					return worldgen.BiomeParameter{}, false, fmt.Errorf("biome name: %w", err)
				}
				name, ok := biomeIntern[string(rawName)]
				if !ok {
					name = string(rawName)
					biomeIntern[name] = name
				}
				out.Name = name
			}
		case "parameters":
			s.skipWS()
			if !s.readNull() {
				var err error
				depthOK, err = s.readBiomeParameters(&out)
				if err != nil {
					return worldgen.BiomeParameter{}, false, err
				}
			}
		default:
			if err := s.skipValue(); err != nil {
				return worldgen.BiomeParameter{}, false, err
			}
		}

		s.skipWS()
		b, ok := s.peek()
		if !ok {
			return worldgen.BiomeParameter{}, false, fmt.Errorf("unexpected EOF in biome entry")
		}
		if b == ',' {
			s.Advance()
			continue
		}
		if b == '}' {
			s.Advance()
			break
		}
		return worldgen.BiomeParameter{}, false, fmt.Errorf("expected ',' or '}' in biome entry at offset %d", s.Pos())
	}
	return out, depthOK, nil
}

func (s *biomeJSONScanner) readBiomeParameters(out *worldgen.BiomeParameter) (bool, error) {
	if err := s.expect('{'); err != nil {
		return false, err
	}
	depthOK := false
	s.skipWS()
	if b, ok := s.peek(); ok && b == '}' {
		s.Advance()
		return false, nil
	}
	for {
		keyRaw, _, err := s.readStringRaw()
		if err != nil {
			return false, fmt.Errorf("parameters key: %w", err)
		}
		s.skipWS()
		if err := s.expect(':'); err != nil {
			return false, err
		}
		switch string(keyRaw) {
		case "temperature":
			r, err := s.readClimateRange()
			if err != nil {
				return false, fmt.Errorf("temperature: %w", err)
			}
			out.Ranges[0] = r
		case "humidity":
			r, err := s.readClimateRange()
			if err != nil {
				return false, fmt.Errorf("humidity: %w", err)
			}
			out.Ranges[1] = r
		case "continentalness":
			r, err := s.readClimateRange()
			if err != nil {
				return false, fmt.Errorf("continentalness: %w", err)
			}
			out.Ranges[2] = r
		case "erosion":
			r, err := s.readClimateRange()
			if err != nil {
				return false, fmt.Errorf("erosion: %w", err)
			}
			out.Ranges[3] = r
		case "depth":
			r, ok, err := s.readDepthRange()
			if err != nil {
				return false, fmt.Errorf("depth: %w", err)
			}
			out.Ranges[4] = r
			depthOK = ok
		case "weirdness":
			r, err := s.readClimateRange()
			if err != nil {
				return false, fmt.Errorf("weirdness: %w", err)
			}
			out.Ranges[5] = r
		case "offset":
			s.skipWS()
			if !s.readNull() {
				v, err := s.readFloat64()
				if err != nil {
					return false, fmt.Errorf("offset: %w", err)
				}
				out.Offset = worldgen.Quantize(v)
			}
		default:
			if err := s.skipValue(); err != nil {
				return false, err
			}
		}

		s.skipWS()
		b, ok := s.peek()
		if !ok {
			return false, fmt.Errorf("unexpected EOF in parameters object")
		}
		if b == ',' {
			s.Advance()
			continue
		}
		if b == '}' {
			s.Advance()
			break
		}
		return false, fmt.Errorf("expected ',' or '}' in parameters object at offset %d", s.Pos())
	}
	return depthOK, nil
}

func (s *biomeJSONScanner) readClimateRange() (worldgen.ClimateRange, error) {
	s.skipWS()
	if s.readNull() {
		return worldgen.ClimateRange{}, nil
	}
	if err := s.expect('['); err != nil {
		return worldgen.ClimateRange{}, err
	}
	var vals [2]float64
	s.skipWS()
	if b, ok := s.peek(); ok && b == ']' {
		s.Advance()
		return worldgen.ClimateRange{}, nil
	}
	idx := 0
	for {
		if idx < 2 {
			s.skipWS()
			if !s.readNull() {
				v, err := s.readFloat64()
				if err != nil {
					return worldgen.ClimateRange{}, err
				}
				vals[idx] = v
			}
		} else {
			if err := s.skipValue(); err != nil {
				return worldgen.ClimateRange{}, err
			}
		}
		idx++
		s.skipWS()
		b, ok := s.peek()
		if !ok {
			return worldgen.ClimateRange{}, fmt.Errorf("unexpected EOF in range array")
		}
		if b == ',' {
			s.Advance()
			continue
		}
		if b == ']' {
			s.Advance()
			break
		}
		return worldgen.ClimateRange{}, fmt.Errorf("expected ',' or ']' in range array at offset %d", s.Pos())
	}
	return worldgen.ClimateRange{
		Min: worldgen.Quantize(vals[0]),
		Max: worldgen.Quantize(vals[1]),
	}, nil
}

// readDepthRange extracts a depth band from JSON. It accepts a JSON number
// (mapped to the exact inclusive range [v, v]), a single-element [v] array, or
// a two-element [min, max] range (used by cave biomes like lush/dripstone_caves
// whose depth is [0.2, 0.9]). Returns ok=false for valid JSON shapes that do
// not represent a depth band (matching the defensive skip of encoding/json).
func (s *biomeJSONScanner) readDepthRange() (worldgen.ClimateRange, bool, error) {
	s.skipWS()
	b, ok := s.peek()
	if !ok {
		return worldgen.ClimateRange{}, false, fmt.Errorf("unexpected EOF reading depth")
	}
	if b == '-' || (b >= '0' && b <= '9') {
		v, err := s.readFloat64()
		if err != nil {
			return worldgen.ClimateRange{}, false, err
		}
		q := worldgen.Quantize(v)
		return worldgen.ClimateRange{Min: q, Max: q}, true, nil
	}
	if b == '[' {
		s.Advance()
		s.skipWS()
		if nb, ok := s.peek(); ok && nb == ']' {
			s.Advance()
			return worldgen.ClimateRange{}, false, nil
		}
		var vals [2]float64
		count := 0
		allNums := true
		for {
			s.skipWS()
			eb, ok := s.peek()
			if !ok {
				return worldgen.ClimateRange{}, false, fmt.Errorf("unexpected EOF in depth array")
			}
			if count < 2 && (eb == '-' || (eb >= '0' && eb <= '9')) {
				v, err := s.readFloat64()
				if err != nil {
					return worldgen.ClimateRange{}, false, err
				}
				vals[count] = v
			} else {
				allNums = false
				if err := s.skipValue(); err != nil {
					return worldgen.ClimateRange{}, false, err
				}
			}
			count++
			s.skipWS()
			nb, ok := s.peek()
			if !ok {
				return worldgen.ClimateRange{}, false, fmt.Errorf("unexpected EOF in depth array")
			}
			if nb == ',' {
				s.Advance()
				continue
			}
			if nb == ']' {
				s.Advance()
				break
			}
			return worldgen.ClimateRange{}, false, fmt.Errorf("expected ',' or ']' in depth array at offset %d", s.Pos())
		}
		if allNums && count == 1 {
			q := worldgen.Quantize(vals[0])
			return worldgen.ClimateRange{Min: q, Max: q}, true, nil
		}
		if allNums && count == 2 {
			return worldgen.ClimateRange{Min: worldgen.Quantize(vals[0]), Max: worldgen.Quantize(vals[1])}, true, nil
		}
		return worldgen.ClimateRange{}, false, nil
	}
	if err := s.skipValue(); err != nil {
		return worldgen.ClimateRange{}, false, err
	}
	return worldgen.ClimateRange{}, false, nil
}

// BiomeAt returns the network biome ID for the surface biome at block (wx, wz)
// given the loaded overworld density. It samples the climate axes at sea level
// with depth fixed to 0 (surface layer), finds the matching biome in the full
// parameter table, and resolves its name to a numeric ID via the synchronized
// biome registry. Unknown biomes fall back to plains so chunk encoding always
// gets a valid ID.
//
// Kept for surface-only (per-chunk) lookups; 3D per-cell code uses BiomeAt3D.
func BiomeAt(od *worldgen.OverworldDensity, wx, wz int) uint16 {
	point := worldgen.SampleColumn(od, SeaLevel, wx, wz)
	return biomeID(loadBiomeTable().FindBiome(point))
}

// BiomeNameAt returns the resolved surface biome NAME at block (wx, wz), for
// surface-rule biome tests which match on name. It mirrors BiomeAt but skips
// the name→ID→name round-trip the ID path would require.
func BiomeNameAt(od *worldgen.OverworldDensity, wx, wz int) string {
	point := worldgen.SampleColumn(od, SeaLevel, wx, wz)
	return loadBiomeTable().FindBiome(point)
}

// BiomeAt3D returns the network biome ID for the biome cell containing block
// (wx, wy, wz). s2D carries the five precomputed 2D climate axes for the column
// (sampled once via SampleColumn2D); the 3D depth axis is evaluated at wy inside
// this function. Surface, underground-twin, and cave biomes are all selectable
// because the full parameter table is searched with depth as a true range.
func BiomeAt3D(od *worldgen.OverworldDensity, s2D worldgen.Sample2D, wx, wy, wz int) uint16 {
	point := worldgen.SampleCell(od, s2D, wx, wy, wz)
	return biomeID(loadBiomeTable().FindBiome(point))
}

// biomeID resolves a biome name to its network ID, falling back to plains.
func biomeID(name string) uint16 {
	if id := registry.Index("minecraft:worldgen/biome", name); id >= 0 {
		return uint16(id)
	}
	return BiomePlains
}
