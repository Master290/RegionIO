package worldgen

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
)

// carver.go ports net.minecraft.world.level.levelgen.carver: the cave and
// canyon carvers, and the driver that replays them.
//
// Carving is the step between the surface rules and decoration. The density
// router already opens cheese, spaghetti and noodle caves; carvers cut the
// other kind — the long winding tunnels with rooms and branches, and the
// ravines that slice down through the terrain. Everything the router makes is
// noise-shaped; everything here is walked, step by step, by a random source.
//
// The shape of the work is unusual and worth stating plainly: to carve one
// chunk, vanilla replays every carver seeded in the 17x17 chunks around it and
// keeps only what lands inside. The same tunnel is therefore walked up to 289
// times across a world. That redundancy is not an accident to be optimised
// away — it is what lets a chunk be carved without generating its neighbours,
// which is the only reason carving fits into a generator that produces one
// chunk at a time.

// carverRange is WorldCarver.getRange(); neither overworld carver overrides it.
const carverRange = 4

// carveDistance is the tunnel length budget, SectionPos.sectionToBlockCoord(getRange()*2-1).
const carveDistance = (carverRange*2 - 1) * 16

// carverNeighbourhood is applyCarvers' loop bound: dx and dz each run -8..8
// inclusive, so 289 source chunks feed every carved chunk. It is a fixed 8, not
// derived from getRange().
const carverNeighbourhood = 8

// ---- Legacy fast helpers -----------------------------------------------

func legacyNextFloat(r *Legacy) float32 {
	return float32(r.next(24)) * 0x1.0p-24
}

func legacyNextInt4(r *Legacy) int32 {
	return r.next(31) >> 29
}

func legacyNextInt16(r *Legacy) int32 {
	return r.next(31) >> 27
}

func legacyRandomBetween(r *Legacy, lo, hi float32) float32 {
	return legacyNextFloat(r)*(hi-lo) + lo
}

// ---- providers ---------------------------------------------------------

// floatSampler is FloatProvider compiled into a concrete tagged struct so
// sampling never pays interface dispatch. The number of draws each kind makes
// is part of the contract — a constant draws nothing, and that silence is
// load-bearing.
type floatSamplerKind uint8

const (
	floatKindConstant floatSamplerKind = iota
	floatKindUniform
	floatKindTrapezoid
)

type floatSampler struct {
	kind    floatSamplerKind
	a, b, c float32
}

func (f floatSampler) sampleLegacy(r *Legacy) float32 {
	switch f.kind {
	case floatKindUniform:
		return legacyNextFloat(r)*f.b + f.a
	case floatKindTrapezoid:
		return f.a + legacyNextFloat(r)*f.b + legacyNextFloat(r)*f.c
	default:
		return f.a
	}
}

func parseFloatProvider(raw json.RawMessage) (floatSampler, error) {
	var number float32
	if err := json.Unmarshal(raw, &number); err == nil {
		return floatSampler{kind: floatKindConstant, a: number}, nil
	}
	var obj struct {
		Type         string  `json:"type"`
		Value        float32 `json:"value"`
		MinInclusive float32 `json:"min_inclusive"`
		MaxExclusive float32 `json:"max_exclusive"`
		Min          float32 `json:"min"`
		Max          float32 `json:"max"`
		Plateau      float32 `json:"plateau"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return floatSampler{}, err
	}
	switch obj.Type {
	case "minecraft:constant":
		return floatSampler{kind: floatKindConstant, a: obj.Value}, nil
	case "minecraft:uniform":
		return floatSampler{kind: floatKindUniform, a: obj.MinInclusive, b: obj.MaxExclusive - obj.MinInclusive}, nil
	case "minecraft:trapezoid":
		span := obj.Max - obj.Min
		slope := (span - obj.Plateau) / 2.0
		flat := span - slope
		return floatSampler{kind: floatKindTrapezoid, a: obj.Min, b: flat, c: slope}, nil
	}
	return floatSampler{}, fmt.Errorf("carver: unsupported float provider %q", obj.Type)
}

// heightSampler is HeightProvider compiled into a concrete tagged struct.
type heightSamplerKind uint8

const (
	heightKindConstant heightSamplerKind = iota
	heightKindUniform
	heightKindBiasedToBottom
	heightKindVeryBiasedToBottom
	heightKindTrapezoid
)

type heightSampler struct {
	kind     heightSamplerKind
	loAnchor anchorJSON
	hiAnchor anchorJSON
	inner    int
	plateau  int
}

func (h heightSampler) sample(r RandomSource, minY, height int) int {
	lo := resolveAnchorY(h.loAnchor, minY, height)
	if h.kind == heightKindConstant {
		return lo
	}
	hi := resolveAnchorY(h.hiAnchor, minY, height)
	switch h.kind {
	case heightKindUniform:
		if lo > hi {
			// Vanilla logs and returns the low bound without drawing.
			return lo
		}
		return randomBetweenInclusive(r, lo, hi)
	case heightKindBiasedToBottom, heightKindVeryBiasedToBottom:
		inner := max(h.inner, 1)
		if hi-lo-inner+1 <= 0 {
			return lo
		}
		first := int(r.NextIntN(int32(hi - lo - inner + 1)))
		if h.kind == heightKindVeryBiasedToBottom {
			return lo + int(r.NextIntN(int32(first+inner)))
		}
		return lo + int(r.NextIntN(int32(first+1))) + inner - 1
	case heightKindTrapezoid:
		if lo > hi {
			return lo
		}
		span := hi - lo
		if h.plateau >= span {
			return randomBetweenInclusive(r, lo, hi)
		}
		slope := (span - h.plateau) / 2
		flat := span - slope
		return lo + randomBetweenInclusive(r, 0, flat) + randomBetweenInclusive(r, 0, slope)
	}
	return lo
}

// resolvedHeightSampler caches anchor resolution for a fixed (minY, height).
type resolvedHeightSampler struct {
	kind    heightSamplerKind
	lo, hi  int
	inner   int
	plateau int
}

func resolveHeightSampler(h heightSampler, minY, height int) resolvedHeightSampler {
	lo := resolveAnchorY(h.loAnchor, minY, height)
	hi := lo
	if h.kind != heightKindConstant {
		hi = resolveAnchorY(h.hiAnchor, minY, height)
	}
	return resolvedHeightSampler{
		kind:    h.kind,
		lo:      lo,
		hi:      hi,
		inner:   max(h.inner, 1),
		plateau: h.plateau,
	}
}

func (h resolvedHeightSampler) sampleLegacy(r *Legacy) int {
	switch h.kind {
	case heightKindUniform:
		if h.lo > h.hi {
			return h.lo
		}
		return int(r.NextIntN(int32(h.hi-h.lo+1))) + h.lo
	case heightKindBiasedToBottom:
		if h.hi-h.lo-h.inner+1 <= 0 {
			return h.lo
		}
		first := int(r.NextIntN(int32(h.hi - h.lo - h.inner + 1)))
		return h.lo + int(r.NextIntN(int32(first+1))) + h.inner - 1
	case heightKindVeryBiasedToBottom:
		if h.hi-h.lo-h.inner+1 <= 0 {
			return h.lo
		}
		first := int(r.NextIntN(int32(h.hi - h.lo - h.inner + 1)))
		return h.lo + int(r.NextIntN(int32(first+h.inner)))
	case heightKindTrapezoid:
		if h.lo > h.hi {
			return h.lo
		}
		span := h.hi - h.lo
		if h.plateau >= span {
			return int(r.NextIntN(int32(span+1))) + h.lo
		}
		slope := (span - h.plateau) / 2
		flat := span - slope
		return h.lo + int(r.NextIntN(int32(flat+1))) + int(r.NextIntN(int32(slope+1)))
	default:
		return h.lo
	}
}

func parseHeightProvider(raw json.RawMessage) (heightSampler, error) {
	var obj struct {
		Type         string     `json:"type"`
		Value        anchorJSON `json:"value"`
		MinInclusive anchorJSON `json:"min_inclusive"`
		MaxInclusive anchorJSON `json:"max_inclusive"`
		Inner        int        `json:"inner"`
		Plateau      int        `json:"plateau"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Type != "" {
		switch obj.Type {
		case "minecraft:constant":
			return heightSampler{kind: heightKindConstant, loAnchor: obj.Value}, nil
		case "minecraft:uniform":
			return heightSampler{kind: heightKindUniform, loAnchor: obj.MinInclusive, hiAnchor: obj.MaxInclusive}, nil
		case "minecraft:biased_to_bottom":
			return heightSampler{kind: heightKindBiasedToBottom, loAnchor: obj.MinInclusive, hiAnchor: obj.MaxInclusive, inner: obj.Inner}, nil
		case "minecraft:very_biased_to_bottom":
			return heightSampler{kind: heightKindVeryBiasedToBottom, loAnchor: obj.MinInclusive, hiAnchor: obj.MaxInclusive, inner: obj.Inner}, nil
		case "minecraft:trapezoid":
			return heightSampler{kind: heightKindTrapezoid, loAnchor: obj.MinInclusive, hiAnchor: obj.MaxInclusive, plateau: obj.Plateau}, nil
		default:
			return heightSampler{}, fmt.Errorf("carver: unsupported height provider %q", obj.Type)
		}
	}
	var anchor anchorJSON
	if err := json.Unmarshal(raw, &anchor); err != nil {
		return heightSampler{}, fmt.Errorf("carver: unsupported height provider: %w", err)
	}
	return heightSampler{kind: heightKindConstant, loAnchor: anchor}, nil
}

// ---- configuration -----------------------------------------------------

type carverKind int

const (
	carverCave carverKind = iota
	carverCanyon
	carverNetherCave
)

type canyonShape struct {
	distanceFactor              floatSampler
	thickness                   floatSampler
	horizontalRadiusFactor      floatSampler
	verticalRadiusDefaultFactor float32
	verticalRadiusCenterFactor  float32
	widthSmoothness             int
}

type carverConfig struct {
	kind        carverKind
	name        string
	probability float32
	y           heightSampler
	lavaLevel   anchorJSON
	yScale      floatSampler

	// cave
	horizontalRadiusMultiplier floatSampler
	verticalRadiusMultiplier   floatSampler
	floorLevel                 floatSampler

	// canyon
	verticalRotation floatSampler
	shape            canyonShape
}

func loadCarverConfig(name string) (*carverConfig, error) {
	raw, err := dataFS.ReadFile("data/carver/" + name + ".json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Type   string `json:"type"`
		Config struct {
			Probability                float32         `json:"probability"`
			Y                          json.RawMessage `json:"y"`
			LavaLevel                  anchorJSON      `json:"lava_level"`
			YScale                     json.RawMessage `json:"yScale"`
			HorizontalRadiusMultiplier json.RawMessage `json:"horizontal_radius_multiplier"`
			VerticalRadiusMultiplier   json.RawMessage `json:"vertical_radius_multiplier"`
			FloorLevel                 json.RawMessage `json:"floor_level"`
			VerticalRotation           json.RawMessage `json:"vertical_rotation"`
			Shape                      struct {
				DistanceFactor              json.RawMessage `json:"distance_factor"`
				Thickness                   json.RawMessage `json:"thickness"`
				HorizontalRadiusFactor      json.RawMessage `json:"horizontal_radius_factor"`
				VerticalRadiusDefaultFactor float32         `json:"vertical_radius_default_factor"`
				VerticalRadiusCenterFactor  float32         `json:"vertical_radius_center_factor"`
				WidthSmoothness             int             `json:"width_smoothness"`
			} `json:"shape"`
		} `json:"config"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("carver %s: %w", name, err)
	}
	c := &carverConfig{name: name, probability: doc.Config.Probability, lavaLevel: doc.Config.LavaLevel}
	if c.y, err = parseHeightProvider(doc.Config.Y); err != nil {
		return nil, fmt.Errorf("carver %s y: %w", name, err)
	}
	if c.yScale, err = parseFloatProvider(doc.Config.YScale); err != nil {
		return nil, fmt.Errorf("carver %s yScale: %w", name, err)
	}
	switch doc.Type {
	case "minecraft:cave", "minecraft:nether_cave":
		c.kind = carverCave
		if doc.Type == "minecraft:nether_cave" {
			c.kind = carverNetherCave
		}
		for _, f := range []struct {
			raw json.RawMessage
			dst *floatSampler
			key string
		}{
			{doc.Config.HorizontalRadiusMultiplier, &c.horizontalRadiusMultiplier, "horizontal_radius_multiplier"},
			{doc.Config.VerticalRadiusMultiplier, &c.verticalRadiusMultiplier, "vertical_radius_multiplier"},
			{doc.Config.FloorLevel, &c.floorLevel, "floor_level"},
		} {
			if *f.dst, err = parseFloatProvider(f.raw); err != nil {
				return nil, fmt.Errorf("carver %s %s: %w", name, f.key, err)
			}
		}
	case "minecraft:canyon":
		c.kind = carverCanyon
		if c.verticalRotation, err = parseFloatProvider(doc.Config.VerticalRotation); err != nil {
			return nil, fmt.Errorf("carver %s vertical_rotation: %w", name, err)
		}
		s := doc.Config.Shape
		c.shape.verticalRadiusDefaultFactor = s.VerticalRadiusDefaultFactor
		c.shape.verticalRadiusCenterFactor = s.VerticalRadiusCenterFactor
		c.shape.widthSmoothness = s.WidthSmoothness
		for _, f := range []struct {
			raw json.RawMessage
			dst *floatSampler
			key string
		}{
			{s.DistanceFactor, &c.shape.distanceFactor, "distance_factor"},
			{s.Thickness, &c.shape.thickness, "thickness"},
			{s.HorizontalRadiusFactor, &c.shape.horizontalRadiusFactor, "horizontal_radius_factor"},
		} {
			if *f.dst, err = parseFloatProvider(f.raw); err != nil {
				return nil, fmt.Errorf("carver %s shape.%s: %w", name, f.key, err)
			}
		}
	default:
		return nil, fmt.Errorf("carver %s: unsupported type %q", name, doc.Type)
	}
	return c, nil
}

// overworldCarvers is the carver list every one of the 54 overworld biomes
// carries, in the order the biome files list them. The index is part of the
// per-chunk seed, so the order matters as much as the contents.
var overworldCarvers = []string{"cave", "cave_extra_underground", "canyon"}

// ---- the carving mask --------------------------------------------------

// carvingMask is CarvingMask: one bit per block of the target chunk, so a
// position already opened by an earlier carver is not reconsidered. Laid out
// column-major (wordsPerCol contiguous uint64s per (lx, lz) column) so the
// inner vertical carving loop stays within a single L1 cache line.
type carvingMask struct {
	bits        []uint64
	wordsPerCol int
	minY        int
}

func (m *carvingMask) reset(minY, height int) {
	wpc := (height + 63) >> 6
	total := 256 * wpc
	if cap(m.bits) < total {
		m.bits = make([]uint64, total)
	} else {
		m.bits = m.bits[:total]
		clear(m.bits)
	}
	m.wordsPerCol = wpc
	m.minY = minY
}

// ---- the target --------------------------------------------------------

// CarveTarget is the chunk being carved. Coordinates are chunk-local in x and
// z and absolute in y; a carver never addresses a block outside the chunk it
// was handed, however far its tunnel wandered to get there.
type CarveTarget interface {
	Block(lx, y, lz int) uint16
	SetBlock(lx, y, lz int, state uint16)
	// Replaceable reports whether a state is in
	// #minecraft:overworld_carver_replaceables. It is a block-level test, so
	// every state of a listed block qualifies.
	Replaceable(state uint16) bool
	// TopMaterial re-runs the surface rule at one position, to retexture the
	// dirt left exposed under a carved-away grass block. ok=false leaves it.
	TopMaterial(lx, y, lz int, underFluid bool) (uint16, bool)
}

// ---- the carver --------------------------------------------------------

// Carver replays the overworld's configured carvers over a chunk. Build one per
// generator; it holds no per-chunk state.
type Carver struct {
	configs []*carverConfig
	seed    int64
	minY    int
	height  int
	// replaceableNames lists block names in #minecraft:*_carver_replaceables.
	replaceableNames []string
}

// NewCarver loads the overworld carver configs. A parse failure is returned
// rather than swallowed: silently generating an uncarved world would look like
// the carvers simply do not work.
func NewCarver(od *OverworldDensity, seed int64) (*Carver, error) {
	c := &Carver{seed: seed, minY: od.MinY, height: od.Height}
	for _, name := range overworldCarvers {
		cfg, err := loadCarverConfig(name)
		if err != nil {
			return nil, err
		}
		c.configs = append(c.configs, cfg)
	}
	names, err := loadCarverReplaceables()
	if err != nil {
		return nil, err
	}
	c.replaceableNames = names
	return c, nil
}

// NewNetherCarver loads the Nether cave carver config (nether_cave) and its
// replaceable block list (#minecraft:nether_carver_replaceables).
func NewNetherCarver(od *OverworldDensity, seed int64) (*Carver, error) {
	c := &Carver{seed: seed, minY: od.MinY, height: od.Height}
	cfg, err := loadCarverConfig("nether_cave")
	if err != nil {
		return nil, err
	}
	c.configs = append(c.configs, cfg)
	names, err := loadNetherCarverReplaceables()
	if err != nil {
		return nil, err
	}
	c.replaceableNames = names
	return c, nil
}

// ReplaceableBlocks returns the block names a carver may cut through, so the
// caller can resolve them to every state of each block.
func (c *Carver) ReplaceableBlocks() []string { return c.replaceableNames }

func loadCarverReplaceables() ([]string, error) {
	raw, err := dataFS.ReadFile("data/carver/replaceable.json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Values []string `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Values, nil
}

func loadNetherCarverReplaceables() ([]string, error) {
	raw, err := dataFS.ReadFile("data/carver/nether_replaceable.json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Values []string `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Values, nil
}

// preparedConfig caches per-CarveChunk invariants derived from (c.seed+index, minY, height)
// so SetLargeFeatureSeed's two NextLong draws and anchor resolutions run once
// per config instead of 289 times per chunk.
type preparedConfig struct {
	cfg   *carverConfig
	seed  int64
	mulA  int64
	mulB  int64
	lavaY int
	y     resolvedHeightSampler
}

// carveState is the per-chunk scratch a carve pass needs.
type carveState struct {
	c      *Carver
	target CarveTarget
	aq     *Aquifer
	mask   carvingMask
	// chunkX and chunkZ are the chunk being written, which is not the chunk a
	// tunnel was seeded in.
	chunkX, chunkZ int
	minBlockX      int
	minBlockZ      int
	middleX        float64
	middleZ        float64
	maxCarveY      int
	lavaY          int
	canyonFactors  []float32
	mainRand       Legacy
	tunnelRand     [2]Legacy
}

var carveStatePool = sync.Pool{
	New: func() any {
		return &carveState{}
	},
}

// CarveChunk replays every carver seeded in the 17x17 chunks around (chunkX,
// chunkZ) and applies whatever reaches this chunk.
//
// The order is fixed and cannot be parallelised inside a chunk: a later carve
// reads blocks an earlier one wrote, and they share the mask.
func (c *Carver) CarveChunk(target CarveTarget, aq *Aquifer, chunkX, chunkZ int) {
	st := carveStatePool.Get().(*carveState)
	st.c = c
	st.target = target
	st.aq = aq
	st.chunkX = chunkX
	st.chunkZ = chunkZ
	st.minBlockX = chunkX << 4
	st.minBlockZ = chunkZ << 4
	st.middleX = float64(st.minBlockX + 8)
	st.middleZ = float64(st.minBlockZ + 8)
	st.maxCarveY = c.minY + c.height - 1 - 7
	st.mask.reset(c.minY, c.height)
	defer func() {
		st.c = nil
		st.target = nil
		st.aq = nil
		carveStatePool.Put(st)
	}()

	var prepBuf [4]preparedConfig
	var prepared []preparedConfig
	if len(c.configs) <= len(prepBuf) {
		prepared = prepBuf[:len(c.configs)]
	} else {
		prepared = make([]preparedConfig, len(c.configs))
	}
	random := &st.mainRand
	for index, cfg := range c.configs {
		s := c.seed + int64(index)
		random.SetSeed(s)
		mulA := random.NextLong()
		mulB := random.NextLong()
		prepared[index] = preparedConfig{
			cfg:   cfg,
			seed:  s,
			mulA:  mulA,
			mulB:  mulB,
			lavaY: resolveAnchorY(cfg.lavaLevel, c.minY, c.height),
			y:     resolveHeightSampler(cfg.y, c.minY, c.height),
		}
	}

	for dx := -carverNeighbourhood; dx <= carverNeighbourhood; dx++ {
		sourceX := chunkX + dx
		sx32 := int64(int32(sourceX))
		for dz := -carverNeighbourhood; dz <= carverNeighbourhood; dz++ {
			sourceZ := chunkZ + dz
			sz32 := int64(int32(sourceZ))
			for i := range prepared {
				pc := &prepared[i]
				cfg := pc.cfg
				// Identical to random.SetLargeFeatureSeed(pc.seed, sourceX, sourceZ).
				random.SetSeed(sx32*pc.mulA ^ sz32*pc.mulB ^ pc.seed)
				if legacyNextFloat(random) > cfg.probability {
					continue
				}
				st.lavaY = pc.lavaY
				switch cfg.kind {
				case carverCave:
					st.carveCave(cfg, pc.y, random, sourceX, sourceZ)
				case carverNetherCave:
					st.carveNetherCave(cfg, pc.y, random, sourceX, sourceZ)
				case carverCanyon:
					st.carveCanyon(cfg, pc.y, random, sourceX, sourceZ)
				}
			}
		}
	}
}

// ---- cave --------------------------------------------------------------

func (s *carveState) carveCave(cfg *carverConfig, ySampler resolvedHeightSampler, random *Legacy, sourceX, sourceZ int) {
	const caveBound = 15
	tunnelSystems := int(random.NextIntN(random.NextIntN(random.NextIntN(caveBound)+1) + 1))
	for k := 0; k < tunnelSystems; k++ {
		x := float64(sourceX<<4 + int(legacyNextInt16(random)))
		y := float64(ySampler.sampleLegacy(random))
		z := float64(sourceZ<<4 + int(legacyNextInt16(random)))
		horizontalMul := float64(cfg.horizontalRadiusMultiplier.sampleLegacy(random))
		verticalMul := float64(cfg.verticalRadiusMultiplier.sampleLegacy(random))
		floorLevel := float64(cfg.floorLevel.sampleLegacy(random))

		tunnels := 1
		if legacyNextInt4(random) == 0 {
			// A room. It is the only place the cave carver reads yScale, it
			// ignores both radius multipliers, and it sits one block east of
			// where the tunnels start.
			roomYScale := float64(cfg.yScale.sampleLegacy(random))
			radius := 1.0 + legacyNextFloat(random)*6.0
			horizontal := 1.5 + float64(MthSin(math.Pi/2)*radius)
			s.carveEllipsoidCave(x+1.0, y, z, horizontal, horizontal*roomYScale, floorLevel)
			tunnels += int(legacyNextInt4(random))
		}
		for i := 0; i < tunnels; i++ {
			yaw := legacyNextFloat(random) * 6.2831855
			pitch := (legacyNextFloat(random) - 0.5) / 4.0
			thickness := caveThickness(random)
			branchCount := carveDistance - int(random.NextIntN(carveDistance/4))
			s.caveTunnel(false, random.NextLong(), x, y, z, horizontalMul, verticalMul,
				thickness, yaw, pitch, 0, branchCount, 1.0, floorLevel, 0)
		}
	}
}

func (s *carveState) carveNetherCave(cfg *carverConfig, ySampler resolvedHeightSampler, random *Legacy, sourceX, sourceZ int) {
	const caveBound = 10
	tunnelSystems := int(random.NextIntN(random.NextIntN(random.NextIntN(caveBound)+1) + 1))
	for k := 0; k < tunnelSystems; k++ {
		x := float64(sourceX<<4 + int(legacyNextInt16(random)))
		y := float64(ySampler.sampleLegacy(random))
		z := float64(sourceZ<<4 + int(legacyNextInt16(random)))
		horizontalMul := float64(cfg.horizontalRadiusMultiplier.sampleLegacy(random))
		verticalMul := float64(cfg.verticalRadiusMultiplier.sampleLegacy(random))
		floorLevel := float64(cfg.floorLevel.sampleLegacy(random))

		tunnels := 1
		if legacyNextInt4(random) == 0 {
			roomYScale := float64(cfg.yScale.sampleLegacy(random))
			radius := 1.0 + legacyNextFloat(random)*6.0
			horizontal := 1.5 + float64(MthSin(math.Pi/2)*radius)
			s.carveEllipsoidNether(x+1.0, y, z, horizontal, horizontal*roomYScale, floorLevel)
			tunnels += int(legacyNextInt4(random))
		}
		for i := 0; i < tunnels; i++ {
			yaw := legacyNextFloat(random) * 6.2831855
			pitch := (legacyNextFloat(random) - 0.5) / 4.0
			thickness := (legacyNextFloat(random)*2.0 + legacyNextFloat(random)) * 2.0
			branchCount := carveDistance - int(random.NextIntN(carveDistance/4))
			s.caveTunnel(true, random.NextLong(), x, y, z, horizontalMul, verticalMul,
				thickness, yaw, pitch, 0, branchCount, 5.0, floorLevel, 0)
		}
	}
}

func caveThickness(r *Legacy) float32 {
	f := legacyNextFloat(r)*2.0 + legacyNextFloat(r)
	if r.NextIntN(10) == 0 {
		f *= legacyNextFloat(r)*legacyNextFloat(r)*3.0 + 1.0
	}
	return f
}

func (s *carveState) caveTunnel(isNether bool, seed int64, x, y, z, horizontalMul, verticalMul float64,
	thickness, yaw, pitch float32, branchIndex, branchCount int, yScale, floorLevel float64, depth int) {
	var r *Legacy
	if depth < len(s.tunnelRand) {
		r = &s.tunnelRand[depth]
		r.SetSeed(seed)
	} else {
		r = NewLegacy(seed)
	}
	branchAt := int(r.NextIntN(int32(branchCount/2))) + branchCount/4
	gentle := r.NextIntN(6) == 0
	var yawDelta, pitchDelta float32

	middleX := s.middleX
	middleZ := s.middleZ
	reach := float64(thickness + 2.0 + 16.0)
	reachSq := reach * reach
	maxBound := 16.0 + (1.5+float64(thickness))*horizontalMul*2.0 + 1.0
	branchCountF32 := float32(branchCount)

	for j := branchIndex; j < branchCount; j++ {
		cosPitch := MthCos(float64(pitch))
		x += float64(MthCos(float64(yaw)) * cosPitch)
		y += float64(MthSin(float64(pitch)))
		z += float64(MthSin(float64(yaw)) * cosPitch)
		if gentle {
			pitch *= 0.92
		} else {
			pitch *= 0.7
		}
		pitch += pitchDelta * 0.1
		yaw += yawDelta * 0.1
		pitchDelta *= 0.9
		yawDelta *= 0.75
		pitchDelta += (legacyNextFloat(r) - legacyNextFloat(r)) * legacyNextFloat(r) * 2.0
		yawDelta += (legacyNextFloat(r) - legacyNextFloat(r)) * legacyNextFloat(r) * 4.0

		if j == branchAt && thickness > 1.0 {
			// Two branches at right angles, and the parent stops. Branch
			// thickness is always below 1, so this never recurses further.
			s.caveTunnel(isNether, r.NextLong(), x, y, z, horizontalMul, verticalMul,
				legacyNextFloat(r)*0.5+0.5, yaw-1.5707964, pitch/3.0, j, branchCount, 1.0, floorLevel, depth+1)
			s.caveTunnel(isNether, r.NextLong(), x, y, z, horizontalMul, verticalMul,
				legacyNextFloat(r)*0.5+0.5, yaw+1.5707964, pitch/3.0, j, branchCount, 1.0, floorLevel, depth+1)
			return
		}
		if legacyNextInt4(r) == 0 {
			continue // the walk advanced but carves nothing
		}
		dx := x - middleX
		dz := z - middleZ
		remaining := float64(branchCount - j)
		if dx*dx+dz*dz-remaining*remaining > reachSq {
			return
		}
		if math.Abs(dx) > maxBound || math.Abs(dz) > maxBound {
			continue
		}
		horizontal := 1.5 + float64(MthSin(float64(math.Pi*float32(j)/branchCountF32))*thickness)
		vertical := horizontal * yScale
		if isNether {
			s.carveEllipsoidNether(x, y, z, horizontal*horizontalMul, vertical*verticalMul, floorLevel)
		} else {
			s.carveEllipsoidCave(x, y, z, horizontal*horizontalMul, vertical*verticalMul, floorLevel)
		}
	}
}

// ---- canyon ------------------------------------------------------------

func (s *carveState) carveCanyon(cfg *carverConfig, ySampler resolvedHeightSampler, random *Legacy, sourceX, sourceZ int) {
	x := float64(sourceX<<4 + int(legacyNextInt16(random)))
	y := float64(ySampler.sampleLegacy(random))
	z := float64(sourceZ<<4 + int(legacyNextInt16(random)))
	yaw := legacyNextFloat(random) * 6.2831855
	pitch := cfg.verticalRotation.sampleLegacy(random)
	yScale := float64(cfg.yScale.sampleLegacy(random))
	thickness := cfg.shape.thickness.sampleLegacy(random)
	branchCount := int(float32(carveDistance) * cfg.shape.distanceFactor.sampleLegacy(random))
	s.canyonWalk(cfg, random.NextLong(), x, y, z, thickness, yaw, pitch, 0, branchCount, yScale)
}

func (s *carveState) canyonWalk(cfg *carverConfig, seed int64, x, y, z float64,
	thickness, yaw, pitch float32, branchIndex, branchCount int, yScale float64) {
	r := &s.tunnelRand[0]
	r.SetSeed(seed)
	widthFactors := s.canyonWidthFactors(cfg, r)
	var yawDelta, pitchDelta float32

	middleX := s.middleX
	middleZ := s.middleZ
	reach := float64(thickness + 2.0 + 16.0)
	reachSq := reach * reach
	branchCountF32 := float32(branchCount)

	for i := branchIndex; i < branchCount; i++ {
		horizontal := 1.5 + float64(MthSin(float64(float32(i)*3.1415927/branchCountF32))*thickness)
		vertical := horizontal * yScale
		horizontal *= float64(cfg.shape.horizontalRadiusFactor.sampleLegacy(r))
		vertical = s.canyonVerticalRadius(cfg, r, vertical, branchCountF32, float32(i))
		cosPitch := MthCos(float64(pitch))
		sinPitch := MthSin(float64(pitch))
		x += float64(MthCos(float64(yaw)) * cosPitch)
		y += float64(sinPitch)
		z += float64(MthSin(float64(yaw)) * cosPitch)
		pitch *= 0.7
		pitch += pitchDelta * 0.05
		yaw += yawDelta * 0.05
		pitchDelta *= 0.8
		yawDelta *= 0.5
		pitchDelta += (legacyNextFloat(r) - legacyNextFloat(r)) * legacyNextFloat(r) * 2.0
		yawDelta += (legacyNextFloat(r) - legacyNextFloat(r)) * legacyNextFloat(r) * 4.0
		if legacyNextInt4(r) == 0 {
			continue
		}
		dx := x - middleX
		dz := z - middleZ
		remaining := float64(branchCount - i)
		if dx*dx+dz*dz-remaining*remaining > reachSq {
			return
		}
		s.carveEllipsoidCanyon(x, y, z, horizontal, vertical, widthFactors)
	}
}

// canyonWidthFactors is initWidthFactors: a per-Y width multiplier that only
// changes every few levels, which is what gives a ravine its ledges. It runs
// once per ravine and consumes the front of the inner random stream.
func (s *carveState) canyonWidthFactors(cfg *carverConfig, r *Legacy) []float32 {
	if cap(s.canyonFactors) < s.c.height {
		s.canyonFactors = make([]float32, s.c.height)
	} else {
		s.canyonFactors = s.canyonFactors[:s.c.height]
	}
	factors := s.canyonFactors
	smoothness := int32(cfg.shape.widthSmoothness)
	value := float32(1.0)
	for i := range factors {
		if i == 0 || r.NextIntN(smoothness) == 0 {
			value = 1.0 + legacyNextFloat(r)*legacyNextFloat(r)
		}
		factors[i] = value * value
	}
	return factors
}

// canyonVerticalRadius is updateVerticalRadius. With the shipped canyon config
// the factor works out to exactly 1, but the draw still happens and removing it
// would shift every subsequent value.
func (s *carveState) canyonVerticalRadius(cfg *carverConfig, r *Legacy, vertical float64, branchCount, index float32) float64 {
	taper := 1.0 - float32(math.Abs(float64(0.5-index/branchCount)))*2.0
	factor := cfg.shape.verticalRadiusDefaultFactor + cfg.shape.verticalRadiusCenterFactor*taper
	return float64(factor) * vertical * float64(legacyRandomBetween(r, 0.75, 1.0))
}

// ---- shared carving ----------------------------------------------------

// carveEllipsoidCave cuts one overworld cave blob out of the target chunk.
func (s *carveState) carveEllipsoidCave(x, y, z, horizontal, vertical, floorLevel float64) {
	bound := 16.0 + horizontal*2.0
	if math.Abs(x-s.middleX) > bound || math.Abs(z-s.middleZ) > bound {
		return
	}
	minBlockX := s.minBlockX
	minBlockZ := s.minBlockZ
	x0 := max(mthFloor(x-horizontal)-minBlockX-1, 0)
	x1 := min(mthFloor(x+horizontal)-minBlockX, 15)
	if x0 > x1 {
		return
	}
	z0 := max(mthFloor(z-horizontal)-minBlockZ-1, 0)
	z1 := min(mthFloor(z+horizontal)-minBlockZ, 15)
	if z0 > z1 {
		return
	}
	minY := s.c.minY
	yLo := max(mthFloor(y-vertical)-1, minY+1)
	yHi := min(mthFloor(y+vertical)+1, s.maxCarveY)
	if yHi <= yLo {
		return
	}

	maskBits := s.mask.bits
	wpc := s.mask.wordsPerCol
	floorCut := yLo
	if vertical > 0 {
		fc := mthFloor(y+0.5+floorLevel*vertical) - 1
		if fc > floorCut {
			floorCut = fc
		}
	}

	for lx := x0; lx <= x1; lx++ {
		blockX := minBlockX + lx
		relX := (float64(blockX) + 0.5 - x) / horizontal
		relX2 := relX * relX
		if relX2 >= 1.0 {
			continue
		}
		colBase := (lx << 4) * wpc
		for lz := z0; lz <= z1; lz++ {
			blockZ := minBlockZ + lz
			relZ := (float64(blockZ) + 0.5 - z) / horizontal
			relZ2 := relZ * relZ
			relXZ2 := relX2 + relZ2
			if relXZ2 >= 1.0 {
				continue
			}

			colYHi, colYLo := yHi, floorCut
			innerHi, innerLo := 0, 1 // empty interior by default
			if vertical > 0 {
				s := math.Sqrt(1.0 - relXZ2)
				halfSpan := vertical * (s + 1e-6)
				if hi := mthFloor(y+0.5+halfSpan) + 1; hi < colYHi {
					colYHi = hi
				}
				if lo := mthFloor(y+0.5-halfSpan) - 1; lo > colYLo {
					colYLo = lo
				}
				if colYHi <= colYLo {
					continue
				}
				if s > 1e-6 {
					inHalf := vertical * (s - 1e-6)
					innerHi = min(colYHi, mthFloor(y+0.5+inHalf)-1)
					innerLo = max(colYLo+1, mthFloor(y+0.5-inHalf)+2)
					if fl := mthFloor(y+0.5+(floorLevel+1e-6)*vertical) + 2; fl > innerLo {
						innerLo = fl
					}
				}
			}

			colOff := colBase + lz*wpc
			colMask := maskBits[colOff : colOff+wpc]
			reachedSurface := false
			if innerHi >= innerLo {
				for by := colYHi; by > innerHi; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						break
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					s.carveOverworldBlock(lx, by, lz, blockX, blockZ, &reachedSurface)
				}
				for by := innerHi; by >= innerLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					colMask[wIdx] |= bit
					s.carveOverworldBlock(lx, by, lz, blockX, blockZ, &reachedSurface)
				}
				for by := innerLo - 1; by > colYLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						break
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					s.carveOverworldBlock(lx, by, lz, blockX, blockZ, &reachedSurface)
				}
			} else {
				for by := colYHi; by > colYLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						if vertical > 0 {
							break
						}
						continue
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					s.carveOverworldBlock(lx, by, lz, blockX, blockZ, &reachedSurface)
				}
			}
		}
	}
}

// carveEllipsoidNether cuts one Nether cave blob out of the target chunk.
func (s *carveState) carveEllipsoidNether(x, y, z, horizontal, vertical, floorLevel float64) {
	bound := 16.0 + horizontal*2.0
	if math.Abs(x-s.middleX) > bound || math.Abs(z-s.middleZ) > bound {
		return
	}
	minBlockX := s.minBlockX
	minBlockZ := s.minBlockZ
	x0 := max(mthFloor(x-horizontal)-minBlockX-1, 0)
	x1 := min(mthFloor(x+horizontal)-minBlockX, 15)
	if x0 > x1 {
		return
	}
	z0 := max(mthFloor(z-horizontal)-minBlockZ-1, 0)
	z1 := min(mthFloor(z+horizontal)-minBlockZ, 15)
	if z0 > z1 {
		return
	}
	minY := s.c.minY
	yLo := max(mthFloor(y-vertical)-1, minY+1)
	yHi := min(mthFloor(y+vertical)+1, s.maxCarveY)
	if yHi <= yLo {
		return
	}

	maskBits := s.mask.bits
	wpc := s.mask.wordsPerCol
	target := s.target
	netherLavaY := minY + 31
	floorCut := yLo
	if vertical > 0 {
		fc := mthFloor(y+0.5+floorLevel*vertical) - 1
		if fc > floorCut {
			floorCut = fc
		}
	}

	for lx := x0; lx <= x1; lx++ {
		blockX := minBlockX + lx
		relX := (float64(blockX) + 0.5 - x) / horizontal
		relX2 := relX * relX
		if relX2 >= 1.0 {
			continue
		}
		colBase := (lx << 4) * wpc
		for lz := z0; lz <= z1; lz++ {
			blockZ := minBlockZ + lz
			relZ := (float64(blockZ) + 0.5 - z) / horizontal
			relZ2 := relZ * relZ
			relXZ2 := relX2 + relZ2
			if relXZ2 >= 1.0 {
				continue
			}

			colYHi, colYLo := yHi, floorCut
			innerHi, innerLo := 0, 1
			if vertical > 0 {
				s := math.Sqrt(1.0 - relXZ2)
				halfSpan := vertical * (s + 1e-6)
				if hi := mthFloor(y+0.5+halfSpan) + 1; hi < colYHi {
					colYHi = hi
				}
				if lo := mthFloor(y+0.5-halfSpan) - 1; lo > colYLo {
					colYLo = lo
				}
				if colYHi <= colYLo {
					continue
				}
				if s > 1e-6 {
					inHalf := vertical * (s - 1e-6)
					innerHi = min(colYHi, mthFloor(y+0.5+inHalf)-1)
					innerLo = max(colYLo+1, mthFloor(y+0.5-inHalf)+2)
					if fl := mthFloor(y+0.5+(floorLevel+1e-6)*vertical) + 2; fl > innerLo {
						innerLo = fl
					}
				}
			}

			colOff := colBase + lz*wpc
			colMask := maskBits[colOff : colOff+wpc]
			if innerHi >= innerLo {
				for by := colYHi; by > innerHi; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						break
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					old := target.Block(lx, by, lz)
					if !target.Replaceable(old) {
						continue
					}
					carved := blockCaveAir
					if by <= netherLavaY {
						carved = blockLava
					}
					target.SetBlock(lx, by, lz, carved)
				}
				for by := innerHi; by >= innerLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					colMask[wIdx] |= bit
					old := target.Block(lx, by, lz)
					if !target.Replaceable(old) {
						continue
					}
					carved := blockCaveAir
					if by <= netherLavaY {
						carved = blockLava
					}
					target.SetBlock(lx, by, lz, carved)
				}
				for by := innerLo - 1; by > colYLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						break
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					old := target.Block(lx, by, lz)
					if !target.Replaceable(old) {
						continue
					}
					carved := blockCaveAir
					if by <= netherLavaY {
						carved = blockLava
					}
					target.SetBlock(lx, by, lz, carved)
				}
			} else {
				for by := colYHi; by > colYLo; by-- {
					yi := by - minY
					wIdx := yi >> 6
					bit := uint64(1) << uint(yi&63)
					if colMask[wIdx]&bit != 0 {
						continue
					}
					relY := (float64(by) - 0.5 - y) / vertical
					if relY <= floorLevel {
						if vertical > 0 {
							break
						}
						continue
					}
					if (relX2+relY*relY)+relZ2 >= 1.0 {
						continue
					}
					colMask[wIdx] |= bit
					old := target.Block(lx, by, lz)
					if !target.Replaceable(old) {
						continue
					}
					carved := blockCaveAir
					if by <= netherLavaY {
						carved = blockLava
					}
					target.SetBlock(lx, by, lz, carved)
				}
			}
		}
	}
}

// carveEllipsoidCanyon cuts one ravine slice out of the target chunk.
func (s *carveState) carveEllipsoidCanyon(x, y, z, horizontal, vertical float64, widthFactors []float32) {
	bound := 16.0 + horizontal*2.0
	if math.Abs(x-s.middleX) > bound || math.Abs(z-s.middleZ) > bound {
		return
	}
	minBlockX := s.minBlockX
	minBlockZ := s.minBlockZ
	x0 := max(mthFloor(x-horizontal)-minBlockX-1, 0)
	x1 := min(mthFloor(x+horizontal)-minBlockX, 15)
	if x0 > x1 {
		return
	}
	z0 := max(mthFloor(z-horizontal)-minBlockZ-1, 0)
	z1 := min(mthFloor(z+horizontal)-minBlockZ, 15)
	if z0 > z1 {
		return
	}
	minY := s.c.minY
	yLo := max(mthFloor(y-vertical)-1, minY+1)
	yHi := min(mthFloor(y+vertical)+1, min(s.maxCarveY, minY+len(widthFactors)))
	if yHi <= yLo {
		return
	}

	maskBits := s.mask.bits
	wpc := s.mask.wordsPerCol

	for lx := x0; lx <= x1; lx++ {
		blockX := minBlockX + lx
		relX := (float64(blockX) + 0.5 - x) / horizontal
		relX2 := relX * relX
		if relX2 >= 1.0 {
			continue
		}
		colBase := (lx << 4) * wpc
		for lz := z0; lz <= z1; lz++ {
			blockZ := minBlockZ + lz
			relZ := (float64(blockZ) + 0.5 - z) / horizontal
			relXZ2 := relX2 + relZ*relZ
			if relXZ2 >= 1.0 {
				continue
			}

			colYHi, colYLo := yHi, yLo
			if vertical > 0 {
				// widthFactors[i] >= 1.0 always, so (relY*relY)/6.0 < 1.0 - relXZ2.
				halfSpan := vertical * (math.Sqrt(6.0*(1.0-relXZ2)) + 1e-6)
				if hi := mthFloor(y+0.5+halfSpan) + 1; hi < colYHi {
					colYHi = hi
				}
				if lo := mthFloor(y+0.5-halfSpan) - 1; lo > colYLo {
					colYLo = lo
				}
				if colYHi <= colYLo {
					continue
				}
			}

			colOff := colBase + lz*wpc
			colMask := maskBits[colOff : colOff+wpc]
			reachedSurface := false
			for by := colYHi; by > colYLo; by-- {
				yi := by - minY
				wIdx := yi >> 6
				bit := uint64(1) << uint(yi&63)
				if colMask[wIdx]&bit != 0 {
					continue
				}
				wfTerm := relXZ2 * float64(widthFactors[yi-1])
				if wfTerm >= 1.0 {
					continue
				}
				relY := (float64(by) - 0.5 - y) / vertical
				if wfTerm+(relY*relY)/6.0 >= 1.0 {
					continue
				}
				colMask[wIdx] |= bit
				s.carveOverworldBlock(lx, by, lz, blockX, blockZ, &reachedSurface)
			}
		}
	}
}

func (s *carveState) carveOverworldBlock(lx, by, lz, blockX, blockZ int, reachedSurface *bool) {
	target := s.target
	old := target.Block(lx, by, lz)
	if isSurfaceTop(old) {
		*reachedSurface = true
	}
	if !target.Replaceable(old) {
		return
	}
	var carved uint16
	var ok bool
	if by <= s.lavaY {
		carved, ok = blockLava, true
	} else if s.aq == nil {
		carved, ok = blockAir, true
	} else {
		carved, ok = s.aq.ComputeSubstance(blockX, by, blockZ, 0.0)
	}
	if !ok {
		return
	}
	target.SetBlock(lx, by, lz, carved)
	if !*reachedSurface {
		return
	}
	// Cutting a grass block away leaves plain dirt showing. Vanilla re-runs the
	// surface rule on it so a cave mouth in a podzol forest is not a dirt scar.
	if target.Block(lx, by-1, lz) != blockDirt {
		return
	}
	if top, ok := target.TopMaterial(lx, by-1, lz, isCarvedFluid(carved)); ok {
		target.SetBlock(lx, by-1, lz, top)
	}
}

// isSurfaceTop reports whether state is a grass or mycelium surface top block.
// Grass and mycelium are block-level tests in vanilla, so both snowy states count.
func isSurfaceTop(state uint16) bool {
	switch state {
	case blockGrass, blockGrassSnowy, blockMycelium, blockMyceliumSnowy:
		return true
	}
	return false
}

func isCarvedFluid(state uint16) bool { return state == blockWater || state == blockLava }
