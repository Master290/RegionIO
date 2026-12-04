package worldgen

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
)

//go:embed structure_data.zip
var structureDataZip []byte

type structureZipIndex struct {
	reader *zip.Reader
	files  map[string]*zip.File
}

var (
	structureZipOnce sync.Once
	structureZipIdx  *structureZipIndex
	structureZipErr  error
	jigsawRegistryMu sync.Once
	jigsawRegistry   *JigsawDataRegistry
	jigsawRegErr     error
)

func newStructureZipIndex(data []byte) (*structureZipIndex, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}
	return &structureZipIndex{
		reader: zr,
		files:  files,
	}, nil
}

func ensureStructureZipIndex() (*structureZipIndex, error) {
	structureZipOnce.Do(func() {
		structureZipIdx, structureZipErr = newStructureZipIndex(structureDataZip)
	})
	return structureZipIdx, structureZipErr
}

// readZipFileBytes decompresses a single zip entry on demand. (*zip.File).Open
// creates a fresh reader over the immutable underlying bytes.Reader, so
// concurrent calls on the same or different entries are race-free.
func readZipFileBytes(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	var buf bytes.Buffer
	if f.UncompressedSize64 > 0 && f.UncompressedSize64 < 64<<20 {
		buf.Grow(int(f.UncompressedSize64) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(rc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// readStructureZipEntry looks up and decompresses a single entry from
// structure_data.zip on demand without inflating unrelated archive members.
func readStructureZipEntry(name string) ([]byte, bool) {
	idx, err := ensureStructureZipIndex()
	if err != nil || idx == nil {
		return nil, false
	}
	f, ok := idx.files[name]
	if !ok {
		return nil, false
	}
	b, err := readZipFileBytes(f)
	if err != nil {
		return nil, false
	}
	return b, true
}

// EmbeddedStructureTemplateZip reads raw NBT bytes for a structure template
// (e.g. "village/plains/houses/plains_small_house_1") from structure_data.zip.
func EmbeddedStructureTemplateZip(name string) ([]byte, bool) {
	clean := strings.TrimPrefix(name, "minecraft:")
	return readStructureZipEntry("data/minecraft/structure/" + clean + ".nbt")
}

// RulePredicateDef is an input_predicate or location_predicate in a RuleProcessor.
type RulePredicateDef struct {
	PredicateType string     `json:"predicate_type"`
	Block         string     `json:"block"`
	BlockState    BlockState `json:"block_state"`
	Tag           string     `json:"tag"`
	Probability   float32    `json:"probability"`
}

// PosPredicateDef is a position_predicate in a RuleProcessor.
type PosPredicateDef struct {
	PredicateType string  `json:"predicate_type"`
	MinChance     float32 `json:"min_chance"`
	MaxChance     float32 `json:"max_chance"`
	MinDist       int     `json:"min_dist"`
	MaxDist       int     `json:"max_dist"`
	Axis          string  `json:"axis"`
}

// RuleBlockEntityModifierDef is a block_entity_modifier in a ProcessorRule (e.g. minecraft:append_loot, minecraft:append_static, minecraft:clear).
type RuleBlockEntityModifierDef struct {
	Type      string         `json:"type"`
	LootTable string         `json:"loot_table"`
	Data      map[string]any `json:"data"`
}

// ProcessorRuleDef is one rule inside a RuleProcessor.
type ProcessorRuleDef struct {
	InputPredicate      RulePredicateDef           `json:"input_predicate"`
	LocationPredicate   RulePredicateDef           `json:"location_predicate"`
	PositionPredicate   PosPredicateDef            `json:"position_predicate"`
	OutputState         BlockState                 `json:"output_state"`
	BlockEntityModifier RuleBlockEntityModifierDef `json:"block_entity_modifier"`
}

// ProcessorDef is one entry of a StructureProcessorList.
type ProcessorDef struct {
	ProcessorType  string             `json:"processor_type"`
	Rules          []ProcessorRuleDef `json:"rules"`
	Delegate       *ProcessorDef      `json:"delegate"`
	Limit          int                `json:"-"`
	Integrity      float32            `json:"integrity"`
	RottableBlocks []string           `json:"-"`
	ProtectedTag   string             `json:"value"`
	Blocks         []BlockState       `json:"blocks"`
}

func (p *ProcessorDef) UnmarshalJSON(data []byte) error {
	type rawProc struct {
		ProcessorType  string             `json:"processor_type"`
		Rules          []ProcessorRuleDef `json:"rules"`
		Delegate       *ProcessorDef      `json:"delegate"`
		Limit          json.RawMessage    `json:"limit"`
		Integrity      float32            `json:"integrity"`
		RottableBlocks json.RawMessage    `json:"rottable_blocks"`
		Value          string             `json:"value"`
		Blocks         []BlockState       `json:"blocks"`
	}
	var r rawProc
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	p.ProcessorType = r.ProcessorType
	p.Rules = r.Rules
	p.Delegate = r.Delegate
	p.Integrity = r.Integrity
	p.ProtectedTag = r.Value
	p.Blocks = r.Blocks
	if len(r.Limit) > 0 {
		var n int
		if err := json.Unmarshal(r.Limit, &n); err == nil {
			p.Limit = n
		} else {
			var obj struct {
				Value int `json:"value"`
			}
			if err := json.Unmarshal(r.Limit, &obj); err == nil {
				p.Limit = obj.Value
			}
		}
	}
	if len(r.RottableBlocks) > 0 {
		var s string
		if err := json.Unmarshal(r.RottableBlocks, &s); err == nil {
			p.RottableBlocks = []string{s}
		} else {
			var arr []string
			if err := json.Unmarshal(r.RottableBlocks, &arr); err == nil {
				p.RottableBlocks = arr
			}
		}
	}
	return nil
}

// PoolElementDef describes one StructurePoolElement inside a StructureTemplatePool.
type PoolElementDef struct {
	ElementType            string           // "minecraft:single_pool_element", "minecraft:legacy_single_pool_element", "minecraft:list_pool_element", "minecraft:feature_pool_element", "minecraft:empty_pool_element"
	Location               string           // template location for single/legacy_single
	ProcessorsRef          string           // named processor list reference (if any)
	InlineProcessors       []ProcessorDef   // inline processor list (if any)
	Projection             string           // "rigid" or "terrain_matching"
	OverrideLiquidSettings string           // "" | "apply_waterlogging" | "ignore_waterlogging"
	Elements               []PoolElementDef // sub-elements for list_pool_element
	Feature                string           // placed feature name for feature_pool_element
}

func (e *PoolElementDef) SetProjectionRecursive(proj string) {
	e.Projection = proj
	for i := range e.Elements {
		e.Elements[i].SetProjectionRecursive(proj)
	}
}

func (e *PoolElementDef) UnmarshalJSON(data []byte) error {
	var raw struct {
		ElementType            string           `json:"element_type"`
		Location               string           `json:"location"`
		Processors             json.RawMessage  `json:"processors"`
		Projection             string           `json:"projection"`
		OverrideLiquidSettings string           `json:"override_liquid_settings"`
		Elements               []PoolElementDef `json:"elements"`
		Feature                string           `json:"feature"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.ElementType = raw.ElementType
	e.Location = raw.Location
	e.Projection = raw.Projection
	e.OverrideLiquidSettings = raw.OverrideLiquidSettings
	e.Elements = raw.Elements
	e.Feature = raw.Feature
	if e.Projection != "" && len(e.Elements) > 0 {
		for i := range e.Elements {
			e.Elements[i].SetProjectionRecursive(e.Projection)
		}
	}
	if len(raw.Processors) > 0 {
		var ref string
		if err := json.Unmarshal(raw.Processors, &ref); err == nil {
			e.ProcessorsRef = ref
		} else {
			var obj struct {
				Processors []ProcessorDef `json:"processors"`
			}
			if err := json.Unmarshal(raw.Processors, &obj); err == nil && obj.Processors != nil {
				e.InlineProcessors = obj.Processors
			} else {
				var arr []ProcessorDef
				if err := json.Unmarshal(raw.Processors, &arr); err == nil {
					e.InlineProcessors = arr
				}
			}
		}
	}
	return nil
}

// WeightedPoolElement is one entry in a template_pool JSON's "elements" array.
type WeightedPoolElement struct {
	Element PoolElementDef `json:"element"`
	Weight  int            `json:"weight"`
}

// TemplatePoolDef is one StructureTemplatePool loaded from data/minecraft/worldgen/template_pool.
type TemplatePoolDef struct {
	Name         string                `json:"-"`
	Fallback     string                `json:"fallback"`
	FallbackPool *TemplatePoolDef      `json:"-"`
	Elements     []WeightedPoolElement `json:"elements"`
	Expanded     []PoolElementDef      `json:"-"`
}

// JigsawDataRegistry holds all vanilla template_pool and processor_list definitions.
type JigsawDataRegistry struct {
	Pools          map[string]*TemplatePoolDef
	ProcessorLists map[string][]ProcessorDef
}

// LoadJigsawDataRegistry parses and caches all template_pool and processor_list
// JSON files from structure_data.zip.
func LoadJigsawDataRegistry() (*JigsawDataRegistry, error) {
	jigsawRegistryMu.Do(func() {
		idx, err := ensureStructureZipIndex()
		if err != nil {
			jigsawRegErr = fmt.Errorf("structure_data.zip: %w", err)
			return
		}
		reg := &JigsawDataRegistry{
			Pools:          make(map[string]*TemplatePoolDef, 200),
			ProcessorLists: make(map[string][]ProcessorDef, 48),
		}
		reg.Pools["minecraft:empty"] = &TemplatePoolDef{
			Name:     "minecraft:empty",
			Fallback: "minecraft:empty",
		}
		reg.ProcessorLists["minecraft:empty"] = nil

		const poolPrefix = "data/minecraft/worldgen/template_pool/"
		const procPrefix = "data/minecraft/worldgen/processor_list/"

		for _, f := range idx.reader.File {
			name := f.Name
			switch {
			case strings.HasPrefix(name, poolPrefix) && strings.HasSuffix(name, ".json"):
				rel := strings.TrimSuffix(strings.TrimPrefix(name, poolPrefix), ".json")
				key := "minecraft:" + rel
				raw, err := readZipFileBytes(f)
				if err != nil {
					jigsawRegErr = fmt.Errorf("template_pool %s: %w", key, err)
					return
				}
				var pool TemplatePoolDef
				if err := json.Unmarshal(raw, &pool); err != nil {
					jigsawRegErr = fmt.Errorf("template_pool %s: %w", key, err)
					return
				}
				pool.Name = key
				if pool.Fallback != "" && !strings.HasPrefix(pool.Fallback, "minecraft:") {
					pool.Fallback = "minecraft:" + pool.Fallback
				}
				for _, we := range pool.Elements {
					for i := 0; i < we.Weight; i++ {
						pool.Expanded = append(pool.Expanded, we.Element)
					}
				}
				reg.Pools[key] = &pool

			case strings.HasPrefix(name, procPrefix) && strings.HasSuffix(name, ".json"):
				rel := strings.TrimSuffix(strings.TrimPrefix(name, procPrefix), ".json")
				key := "minecraft:" + rel
				raw, err := readZipFileBytes(f)
				if err != nil {
					jigsawRegErr = fmt.Errorf("processor_list %s: %w", key, err)
					return
				}
				var wrapper struct {
					Processors []ProcessorDef `json:"processors"`
				}
				if err := json.Unmarshal(raw, &wrapper); err != nil {
					jigsawRegErr = fmt.Errorf("processor_list %s: %w", key, err)
					return
				}
				reg.ProcessorLists[key] = wrapper.Processors
			}
		}
		for _, pool := range reg.Pools {
			if pool.Fallback != "" {
				pool.FallbackPool = reg.GetPool(pool.Fallback)
			}
		}
		jigsawRegistry = reg
	})
	return jigsawRegistry, jigsawRegErr
}

// ResolveProcessors returns the processor slice for a PoolElementDef.
func (r *JigsawDataRegistry) ResolveProcessors(elem PoolElementDef) []ProcessorDef {
	if len(elem.InlineProcessors) > 0 {
		return elem.InlineProcessors
	}
	if elem.ProcessorsRef == "" || elem.ProcessorsRef == "minecraft:empty" {
		return nil
	}
	key := elem.ProcessorsRef
	if !strings.HasPrefix(key, "minecraft:") {
		key = "minecraft:" + key
	}
	return r.ProcessorLists[key]
}

// GetPool looks up a template pool by resource location.
func (r *JigsawDataRegistry) GetPool(name string) *TemplatePoolDef {
	if name == "" {
		return nil
	}
	if !strings.HasPrefix(name, "minecraft:") {
		name = "minecraft:" + name
	}
	return r.Pools[name]
}

// Beardifier kernel and fast inverse square root (net.minecraft.world.level.levelgen.Beardifier).
var beardKernel [24 * 24 * 24]float32

func init() {
	for zi := 0; zi < 24; zi++ {
		for xi := 0; xi < 24; xi++ {
			for yi := 0; yi < 24; yi++ {
				dx := float64(xi - 12)
				dy := float64(yi-12) + 0.5
				dz := float64(zi - 12)
				dSq := dx*dx + dy*dy + dz*dz
				beardKernel[zi*24*24+xi*24+yi] = float32(math.Pow(math.E, -dSq/16.0))
			}
		}
	}
}

// MthFastInvSqrt ports net.minecraft.util.Mth.fastInvSqrt(double).
func MthFastInvSqrt(x float64) float64 {
	xhalf := 0.5 * x
	bits := math.Float64bits(x)
	bits = 0x5fe6eb50c7b537aa - (bits >> 1)
	y := math.Float64frombits(bits)
	y = y * (1.5 - xhalf*y*y)
	return y
}

// BeardContribution ports Beardifier.getBeardContribution(dx, dy, dz, dyFromGround).
func BeardContribution(dx, dy, dz, dyFromGround int) float64 {
	kx := dx + 12
	ky := dy + 12
	kz := dz + 12
	if uint(kx) >= 24 || uint(ky) >= 24 || uint(kz) >= 24 {
		return 0.0
	}
	yOffset := float64(dyFromGround) + 0.5
	distSq := float64(dx*dx) + yOffset*yOffset + float64(dz*dz)
	factor := -yOffset * MthFastInvSqrt(distSq/2.0) / 2.0
	return factor * float64(beardKernel[kz*24*24+kx*24+ky])
}

// BuryContribution ports Beardifier.getBuryContribution(dx, dy, dz).
func BuryContribution(dx, dy, dz float64) float64 {
	dSq := dx*dx + dy*dy + dz*dz
	if dSq <= 0.0 {
		return 1.0
	}
	if dSq >= 36.0 {
		return 0.0
	}
	dist := math.Sqrt(dSq)
	if dist >= 6.0 {
		return 0.0
	}
	return 1.0 - dist/6.0
}
