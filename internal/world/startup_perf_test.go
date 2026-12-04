package world

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"regionio/internal/worldgen"
)

type parsedStateTables struct {
	stateByIDTable    [totalBlockStates]stateName
	stateSpecialTable [totalBlockStates]uint8
	idsByName         map[string][]uint16
	defaultByName     map[string]uint16
	blockLookupByName map[string]*blockStateLookup
}

func parseBlocksJSONReference(data []byte) (*parsedStateTables, error) {
	var blocks map[string]struct {
		States []struct {
			ID         int               `json:"id"`
			Default    bool              `json:"default"`
			Properties map[string]string `json:"properties"`
		} `json:"states"`
	}
	if err := json.Unmarshal(data, &blocks); err != nil {
		return nil, err
	}
	out := &parsedStateTables{
		idsByName:         make(map[string][]uint16, len(blocks)),
		defaultByName:     make(map[string]uint16, len(blocks)),
		blockLookupByName: make(map[string]*blockStateLookup, len(blocks)),
	}
	for name, b := range blocks {
		var sp uint8
		switch name {
		case "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
			sp = specialAir
		case "minecraft:lava":
			sp = specialLava
		}
		if isNonSpawnFloorName(name) {
			sp |= specialNonSpawnFloor
		}
		ids := make([]uint16, 0, len(b.States))
		var defaultID uint16
		hasDefault := false
		for _, s := range b.States {
			if s.ID < 0 || s.ID >= totalBlockStates {
				continue
			}
			id := uint16(s.ID)
			out.stateByIDTable[id] = stateName{Name: name, Properties: s.Properties}
			out.stateSpecialTable[id] = sp
			ids = append(ids, id)
			if s.Default {
				defaultID = id
				hasDefault = true
				out.defaultByName[name] = id
			}
		}
		out.idsByName[name] = ids
		if hasDefault && len(out.stateByIDTable[defaultID].Properties) > 0 {
			out.blockLookupByName[name] = buildBlockStateLookupReference(&out.stateByIDTable, defaultID, ids)
		}
	}
	return out, nil
}

func buildBlockStateLookupReference(table *[totalBlockStates]stateName, defaultID uint16, ids []uint16) *blockStateLookup {
	base := table[defaultID].Properties
	keys := make([]string, 0, len(base))
	for k := range base {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	axes := make([]propAxis, len(keys))
	valMaps := make([]map[string]int, len(keys))
	for i, k := range keys {
		axes[i].key = k
		valMaps[i] = make(map[string]int, 4)
	}
	for _, id := range ids {
		p := table[id].Properties
		if len(p) != len(base) {
			continue
		}
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				continue
			}
			if _, seen := valMaps[i][v]; !seen {
				valMaps[i][v] = len(axes[i].values)
				axes[i].values = append(axes[i].values, v)
			}
		}
	}

	totalSize := 1
	for i := len(axes) - 1; i >= 0; i-- {
		axes[i].stride = totalSize
		axes[i].defaultIdx = valMaps[i][base[axes[i].key]]
		if len(axes[i].values) > 8 {
			axes[i].valueMap = valMaps[i]
		}
		totalSize *= len(axes[i].values)
	}

	flatTable := make([]uint16, totalSize)
	for _, id := range ids {
		p := table[id].Properties
		if len(p) != len(base) {
			continue
		}
		flat := 0
		valid := true
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				valid = false
				break
			}
			vi, ok := valMaps[i][v]
			if !ok {
				valid = false
				break
			}
			flat += vi * axes[i].stride
		}
		if valid && flat < len(flatTable) && flatTable[flat] == 0 {
			flatTable[flat] = id + 1
		}
	}

	return &blockStateLookup{
		defaultID:  defaultID,
		sortedKeys: keys,
		axes:       axes,
		table:      flatTable,
	}
}

type refRawBiomeParameter struct {
	Biome string `json:"biome"`
	Param struct {
		Temperature     [2]float64 `json:"temperature"`
		Humidity        [2]float64 `json:"humidity"`
		Continentalness [2]float64 `json:"continentalness"`
		Erosion         [2]float64 `json:"erosion"`
		Weirdness       [2]float64 `json:"weirdness"`
		Depth           any        `json:"depth"`
		Offset          float64    `json:"offset"`
	} `json:"parameters"`
}

func refDepthRange(v any) (worldgen.ClimateRange, bool) {
	switch d := v.(type) {
	case float64:
		q := worldgen.Quantize(d)
		return worldgen.ClimateRange{Min: q, Max: q}, true
	case []any:
		switch len(d) {
		case 1:
			if f, ok := d[0].(float64); ok {
				q := worldgen.Quantize(f)
				return worldgen.ClimateRange{Min: q, Max: q}, true
			}
		case 2:
			lo, ok1 := d[0].(float64)
			hi, ok2 := d[1].(float64)
			if ok1 && ok2 {
				return worldgen.ClimateRange{Min: worldgen.Quantize(lo), Max: worldgen.Quantize(hi)}, true
			}
		}
	}
	return worldgen.ClimateRange{}, false
}

func parseBiomeParametersJSONReference(data []byte) ([]worldgen.BiomeParameter, []string, error) {
	var raw struct {
		Biomes []refRawBiomeParameter `json:"biomes"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, err
	}
	params := make([]worldgen.BiomeParameter, 0, len(raw.Biomes))
	seen := make(map[string]bool)
	var order []string
	qr := func(a [2]float64) worldgen.ClimateRange {
		return worldgen.ClimateRange{Min: worldgen.Quantize(a[0]), Max: worldgen.Quantize(a[1])}
	}
	for _, e := range raw.Biomes {
		dp, ok := refDepthRange(e.Param.Depth)
		if !ok {
			continue
		}
		params = append(params, worldgen.BiomeParameter{
			Name: e.Biome,
			Ranges: [worldgen.AxisCount]worldgen.ClimateRange{
				qr(e.Param.Temperature),
				qr(e.Param.Humidity),
				qr(e.Param.Continentalness),
				qr(e.Param.Erosion),
				dp,
				qr(e.Param.Weirdness),
			},
			Offset: worldgen.Quantize(e.Param.Offset),
		})
		if !seen[e.Biome] {
			seen[e.Biome] = true
			order = append(order, e.Biome)
		}
	}
	return params, order, nil
}

func parseBlocksJSONFast(data []byte) (*parsedStateTables, error) {
	out := &parsedStateTables{}
	var err error
	out.idsByName, out.defaultByName, out.blockLookupByName, err = parseBlocksJSONInto(
		data,
		&out.stateByIDTable,
		&out.stateSpecialTable,
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func assertStateTablesEqual(t *testing.T, got, want *parsedStateTables) {
	t.Helper()
	for id := 0; id < totalBlockStates; id++ {
		gs := got.stateByIDTable[id]
		ws := want.stateByIDTable[id]
		if gs.Name != ws.Name {
			t.Fatalf("state %d Name = %q, want %q", id, gs.Name, ws.Name)
		}
		if !propsMatch(gs.Properties, ws.Properties) {
			t.Fatalf("state %d (%s) Properties = %v, want %v", id, gs.Name, gs.Properties, ws.Properties)
		}
		if (gs.Properties == nil) != (ws.Properties == nil) {
			t.Fatalf("state %d (%s) Properties nil=%v, want nil=%v", id, gs.Name, gs.Properties == nil, ws.Properties == nil)
		}
		if got.stateSpecialTable[id] != want.stateSpecialTable[id] {
			t.Fatalf("state %d (%s) special = %d, want %d", id, gs.Name, got.stateSpecialTable[id], want.stateSpecialTable[id])
		}
	}

	if len(got.defaultByName) != len(want.defaultByName) {
		t.Fatalf("len(defaultByName) = %d, want %d", len(got.defaultByName), len(want.defaultByName))
	}
	for name, wantDef := range want.defaultByName {
		gotDef, ok := got.defaultByName[name]
		if !ok || gotDef != wantDef {
			t.Fatalf("defaultByName[%q] = (%d, %v), want (%d, true)", name, gotDef, ok, wantDef)
		}
	}

	if len(got.idsByName) != len(want.idsByName) {
		t.Fatalf("len(idsByName) = %d, want %d", len(got.idsByName), len(want.idsByName))
	}
	for name, wantIDs := range want.idsByName {
		gotIDs, ok := got.idsByName[name]
		if !ok || len(gotIDs) != len(wantIDs) {
			t.Fatalf("idsByName[%q] len = (%d, %v), want %d", name, len(gotIDs), ok, len(wantIDs))
		}
		for i := range wantIDs {
			if gotIDs[i] != wantIDs[i] {
				t.Fatalf("idsByName[%q][%d] = %d, want %d", name, i, gotIDs[i], wantIDs[i])
			}
		}
	}

	if len(got.blockLookupByName) != len(want.blockLookupByName) {
		t.Fatalf("len(blockLookupByName) = %d, want %d", len(got.blockLookupByName), len(want.blockLookupByName))
	}
	for name, wl := range want.blockLookupByName {
		gl, ok := got.blockLookupByName[name]
		if !ok || gl == nil {
			t.Fatalf("blockLookupByName[%q] missing", name)
		}
		if gl.defaultID != wl.defaultID {
			t.Fatalf("lookup[%q].defaultID = %d, want %d", name, gl.defaultID, wl.defaultID)
		}
		if len(gl.sortedKeys) != len(wl.sortedKeys) {
			t.Fatalf("lookup[%q].sortedKeys = %v, want %v", name, gl.sortedKeys, wl.sortedKeys)
		}
		for i := range wl.sortedKeys {
			if gl.sortedKeys[i] != wl.sortedKeys[i] {
				t.Fatalf("lookup[%q].sortedKeys[%d] = %q, want %q", name, i, gl.sortedKeys[i], wl.sortedKeys[i])
			}
		}
		if len(gl.axes) != len(wl.axes) {
			t.Fatalf("lookup[%q].axes len = %d, want %d", name, len(gl.axes), len(wl.axes))
		}
		for i := range wl.axes {
			ga, wa := gl.axes[i], wl.axes[i]
			if ga.key != wa.key || ga.defaultIdx != wa.defaultIdx || ga.stride != wa.stride {
				t.Fatalf("lookup[%q].axes[%d] = (%q,%d,%d), want (%q,%d,%d)",
					name, i, ga.key, ga.defaultIdx, ga.stride, wa.key, wa.defaultIdx, wa.stride)
			}
			if len(ga.values) != len(wa.values) {
				t.Fatalf("lookup[%q].axes[%d].values = %v, want %v", name, i, ga.values, wa.values)
			}
			for j := range wa.values {
				if ga.values[j] != wa.values[j] {
					t.Fatalf("lookup[%q].axes[%d].values[%d] = %q, want %q", name, i, j, ga.values[j], wa.values[j])
				}
			}
			if (ga.valueMap == nil) != (wa.valueMap == nil) || len(ga.valueMap) != len(wa.valueMap) {
				t.Fatalf("lookup[%q].axes[%d].valueMap = %v, want %v", name, i, ga.valueMap, wa.valueMap)
			}
			for k, v := range wa.valueMap {
				if gv, ok := ga.valueMap[k]; !ok || gv != v {
					t.Fatalf("lookup[%q].axes[%d].valueMap[%q] = (%d,%v), want %d", name, i, k, gv, ok, v)
				}
			}
		}
		if len(gl.table) != len(wl.table) {
			t.Fatalf("lookup[%q].table len = %d, want %d", name, len(gl.table), len(wl.table))
		}
		for i := range wl.table {
			if gl.table[i] != wl.table[i] {
				t.Fatalf("lookup[%q].table[%d] = %d, want %d", name, i, gl.table[i], wl.table[i])
			}
		}
	}
}

func TestStartupBlocksJSONEquivalence(t *testing.T) {
	ref, err := parseBlocksJSONReference(blocksReportJSON)
	if err != nil {
		t.Fatalf("reference parse failed: %v", err)
	}
	fast, err := parseBlocksJSONFast(blocksReportJSON)
	if err != nil {
		t.Fatalf("fast parse failed: %v", err)
	}

	assertStateTablesEqual(t, fast, ref)

	// Verify the live global tables built by buildStateTable() and every single
	// nameToStateID lookup across all 29,873 states and 1,168 block defaults.
	stateByIDOnce.Do(buildStateTable)
	for id := 0; id < totalBlockStates; id++ {
		st, ok := stateByID(uint16(id))
		if !ok {
			t.Fatalf("stateByID(%d) returned ok=false", id)
		}
		if st.Name != ref.stateByIDTable[id].Name || !propsMatch(st.Properties, ref.stateByIDTable[id].Properties) {
			t.Fatalf("live stateByID(%d) mismatch: got (%q, %v), want (%q, %v)",
				id, st.Name, st.Properties, ref.stateByIDTable[id].Name, ref.stateByIDTable[id].Properties)
		}
		gotID, ok := nameToStateID(st.Name, st.Properties)
		if !ok || gotID != uint16(id) {
			t.Fatalf("nameToStateID(%q, %v) = (%d, %v), want (%d, true)", st.Name, st.Properties, gotID, ok, id)
		}
	}
	for name, wantDef := range ref.defaultByName {
		gotDef, ok := nameToStateID(name, nil)
		if !ok || gotDef != wantDef {
			t.Fatalf("nameToStateID(%q, nil) = (%d, %v), want (%d, true)", name, gotDef, ok, wantDef)
		}
	}
}

func TestStartupBiomeParametersJSONEquivalence(t *testing.T) {
	refParams, refOrder, err := parseBiomeParametersJSONReference(biomeParametersJSON)
	if err != nil {
		t.Fatalf("reference parse failed: %v", err)
	}
	fastParams, fastOrder, err := parseBiomeParametersJSON(biomeParametersJSON)
	if err != nil {
		t.Fatalf("fast parse failed: %v", err)
	}

	if len(fastParams) != len(refParams) {
		t.Fatalf("len(params) = %d, want %d", len(fastParams), len(refParams))
	}
	for i := range refParams {
		if fastParams[i] != refParams[i] {
			t.Fatalf("params[%d] = %+v, want %+v", i, fastParams[i], refParams[i])
		}
	}
	if len(fastOrder) != len(refOrder) {
		t.Fatalf("len(order) = %d, want %d", len(fastOrder), len(refOrder))
	}
	for i := range refOrder {
		if fastOrder[i] != refOrder[i] {
			t.Fatalf("order[%d] = %q, want %q", i, fastOrder[i], refOrder[i])
		}
	}

	// Verify BVH lookup equivalence across a dense 6D grid of climate points.
	refTree := worldgen.NewParameterTable(refParams)
	fastTree := worldgen.NewParameterTable(fastParams)
	liveTree := loadBiomeTable()

	temps := []float64{-1.2, -0.5, -0.1, 0.25, 0.7, 1.1}
	humids := []float64{-1.0, -0.35, 0.1, 0.5, 1.0}
	conts := []float64{-1.15, -0.6, -0.2, 0.0, 0.25, 0.65}
	eros := []float64{-0.9, -0.25, 0.1, 0.6, 0.95}
	depths := []float64{0.0, 0.5, 1.0, 1.2}
	weirds := []float64{-0.9, -0.3, 0.0, 0.45, 0.95}

	for _, te := range temps {
		for _, hu := range humids {
			for _, co := range conts {
				for _, er := range eros {
					for _, dp := range depths {
						for _, we := range weirds {
							pt := worldgen.NewTargetPoint(te, hu, co, er, we, dp)
							want := refTree.FindBiome(pt)
							if got := fastTree.FindBiome(pt); got != want {
								t.Fatalf("fastTree.FindBiome(%+v) = %q, want %q", pt, got, want)
							}
							if got := liveTree.FindBiome(pt); got != want {
								t.Fatalf("liveTree.FindBiome(%+v) = %q, want %q", pt, got, want)
							}
						}
					}
				}
			}
		}
	}
}

func TestStartupJSONEdgeCasesEquivalence(t *testing.T) {
	blockCases := []struct {
		name string
		json string
	}{
		{
			name: "null_root",
			json: "null",
		},
		{
			name: "empty_root",
			json: "{}",
		},
		{
			name: "escapes_surrogates_dupes_unknowns_and_many_props",
			json: `{
				"minecraft:test_escaped_\u0061_\uD83D\uDE00_\uD800": {
					"definition": {"nested": [1, -2.5e-3, true, false, null, "x\"y\\z\/b\b\f\n\r\t"]},
					"states": [
						{"id": -5, "default": false},
						{"id": 999999, "default": false},
						{
							"default": true,
							"id": 10,
							"extra": {"a": [1,2,3]},
							"properties": {
								"k1": "v1",
								"k1": "v1_override",
								"k2": "a\"b\\c\n",
								"k3": "v3",
								"k4": "v4",
								"k5": "v5",
								"k6": "v6",
								"k7": "v7",
								"k8": "v8",
								"k9": "v9"
							}
						},
						{
							"id": 11,
							"properties": {}
						},
						{
							"id": 12,
							"properties": null
						},
						{
							"id": 13
						}
					]
				},
				"minecraft:null_block": null,
				"minecraft:null_states": {"states": null}
			}`,
		},
	}

	for _, tc := range blockCases {
		t.Run("blocks/"+tc.name, func(t *testing.T) {
			ref, err := parseBlocksJSONReference([]byte(tc.json))
			if err != nil {
				t.Fatalf("reference error: %v", err)
			}
			fast, err := parseBlocksJSONFast([]byte(tc.json))
			if err != nil {
				t.Fatalf("fast error: %v", err)
			}
			assertStateTablesEqual(t, fast, ref)
		})
	}

	biomeCases := []struct {
		name string
		json string
	}{
		{
			name: "null_root",
			json: "null",
		},
		{
			name: "empty_root",
			json: "{}",
		},
		{
			name: "depth_variants_and_scientific_floats",
			json: `{
				"ignored": {"nested": [true, false, null, "str"]},
				"biomes": [
					null,
					{
						"biome": "minecraft:scalar_depth",
						"extra": 123,
						"parameters": {
							"temperature": [-1.2e-1, 1.5E+0],
							"humidity": [-0.0, 0.1234567890123456789],
							"continentalness": [0.5],
							"erosion": [-0.2, 0.3, 0.9],
							"weirdness": null,
							"depth": 0.0,
							"offset": 0.0375,
							"unknown": [1, 2]
						}
					},
					{
						"biome": "minecraft:single_elem_depth",
						"parameters": {
							"temperature": [0.0, 1.0],
							"humidity": [0.0, 1.0],
							"continentalness": [0.0, 1.0],
							"erosion": [0.0, 1.0],
							"weirdness": [0.0, 1.0],
							"depth": [0.5],
							"offset": 0.0
						}
					},
					{
						"biome": "minecraft:range_depth",
						"parameters": {
							"temperature": [0.0, 1.0],
							"humidity": [0.0, 1.0],
							"continentalness": [0.0, 1.0],
							"erosion": [0.0, 1.0],
							"weirdness": [0.0, 1.0],
							"depth": [0.2, 0.9],
							"offset": 0.0
						}
					},
					{
						"biome": "minecraft:skip_empty_depth",
						"parameters": {"depth": []}
					},
					{
						"biome": "minecraft:skip_three_depth",
						"parameters": {"depth": [0.1, 0.2, 0.3]}
					},
					{
						"biome": "minecraft:skip_str_depth",
						"parameters": {"depth": ["bad"]}
					},
					{
						"biome": "minecraft:skip_null_depth",
						"parameters": {"depth": null}
					},
					{
						"biome": "minecraft:skip_missing_depth",
						"parameters": {"offset": 0.1}
					}
				]
			}`,
		},
	}

	for _, tc := range biomeCases {
		t.Run("biomes/"+tc.name, func(t *testing.T) {
			refParams, refOrder, err := parseBiomeParametersJSONReference([]byte(tc.json))
			if err != nil {
				t.Fatalf("reference error: %v", err)
			}
			fastParams, fastOrder, err := parseBiomeParametersJSON([]byte(tc.json))
			if err != nil {
				t.Fatalf("fast error: %v", err)
			}
			if len(fastParams) != len(refParams) {
				t.Fatalf("len(params) = %d, want %d", len(fastParams), len(refParams))
			}
			for i := range refParams {
				if fastParams[i] != refParams[i] {
					t.Fatalf("params[%d] = %+v, want %+v", i, fastParams[i], refParams[i])
				}
			}
			if len(fastOrder) != len(refOrder) {
				t.Fatalf("len(order) = %d, want %d", len(fastOrder), len(refOrder))
			}
			for i := range refOrder {
				if fastOrder[i] != refOrder[i] {
					t.Fatalf("order[%d] = %q, want %q", i, fastOrder[i], refOrder[i])
				}
			}
		})
	}
}

func TestStartupJSONMalformedInputs(t *testing.T) {
	malformedBlocks := []string{
		"",
		"   \n\t ",
		"[]",
		"{",
		"{}{}",
		`{"a":{},}`,
		`{"a": {"states": [}}`,
		`{"a": {"states": [{"id": "bad"}]}}`,
		`{"a": {"states": [{"id": 1.5}]}}`,
		`{"a": {"states": [{"id": 01}]}}`,
		`{"a": {"states": [{"id": -}]}}`,
		`{"a": {"states": [{"id": 99999999999999999999999999999}]}}`,
		`{"a": {"states": [{"id": 1, "default": "true"}]}}`,
		`{"a": {"states": [{"id": 1, "default": tru}]}}`,
		`{"a": {"states": [{"id": 1, "properties": []}]}}`,
		`{"a": {"states": [{"id": 1, "properties": {"k": 123}}]}}`,
		`{"a": {"states": [{"id": 1, "properties": {"k": "v",}}]}}`,
		`{"a": {"states": [{"id": 1, "properties": {"k": "unterminated}}]}}`,
		"{\"a\": {\"states\": [{\"id\": 1, \"properties\": {\"k\": \"bad\nctrl\"}}]}}",
		`{"a": {"states": [{"id": 1, "properties": {"k": "\x"}}]}}`,
		`{"a": {"states": [{"id": 1, "properties": {"k": "\u123"}}]}}`,
		`{"a": {"states": [{"id": 1, "properties": {"k": "\uZZZZ"}}]}}`,
		`{"a": {"definition": ` + strings.Repeat("[", 600) + strings.Repeat("]", 600) + `}}`,
		`{"a": {"definition": 1.}}`,
		`{"a": {"definition": 1e}}`,
		`{"a": {"definition": 01}}`,
		`{"a": {"definition": "\q"}}`,
		`{"a": {"definition": "\u12"}}`,
		`{"a": {"definition": {"k": 1,}}}`,
		`{"a": {"definition": [1,]}}`,
		`{"a": {"definition": nul}}`,
	}
	for i, input := range malformedBlocks {
		if _, err := parseBlocksJSONFast([]byte(input)); err == nil {
			t.Errorf("malformedBlocks[%d] (%q): expected error, got nil", i, input)
		}
	}

	malformedBiomes := []string{
		"",
		"   ",
		"[]",
		"{",
		`{"biomes": []} trailing`,
		`{"biomes": {}}`,
		`{"biomes": [}`,
		`{"biomes": [{"biome": 123}]}`,
		`{"biomes": [{"biome": "a", "parameters": []}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"temperature": "bad"}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"temperature": [01, 1.0]}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"temperature": [1., 2.0]}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"temperature": [1e+, 2.0]}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"temperature": [1.0, 2.0,]}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"offset": "0.0"}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"depth": [0.2,]}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"depth": -}}]}`,
		`{"biomes": [{"biome": "a", "parameters": {"depth": [0.2, 0.9}}]}`,
		`{"extra": ` + strings.Repeat("{", 600) + strings.Repeat("}", 600) + `}`,
	}
	for i, input := range malformedBiomes {
		if _, _, err := parseBiomeParametersJSON([]byte(input)); err == nil {
			t.Errorf("malformedBiomes[%d] (%q): expected error, got nil", i, input)
		}
	}

	// Prefix truncation fuzz: every proper prefix of a valid sample MUST return an error and never panic.
	validBlockSample := `{"minecraft:stone":{"definition":{"type":"minecraft:block","n":12},"states":[{"id":1,"default":true,"properties":{"axis":"y","lit":"false"}}]}}`
	for cut := 0; cut < len(validBlockSample); cut++ {
		if _, err := parseBlocksJSONFast([]byte(validBlockSample[:cut])); err == nil {
			t.Fatalf("blocks prefix cut=%d (%q): expected error, got nil", cut, validBlockSample[:cut])
		}
	}

	validBiomeSample := `{"biomes":[{"biome":"minecraft:lush_caves","parameters":{"temperature":[-1.0,1.0],"humidity":[0.7,1.0],"continentalness":[-1.2,1.0],"erosion":[-1.0,1.0],"depth":[0.2,0.9],"weirdness":[-1.0,1.0],"offset":0.0}}]}`
	for cut := 0; cut < len(validBiomeSample); cut++ {
		if _, _, err := parseBiomeParametersJSON([]byte(validBiomeSample[:cut])); err == nil {
			t.Fatalf("biomes prefix cut=%d (%q): expected error, got nil", cut, validBiomeSample[:cut])
		}
	}
}

func BenchmarkParseBlocksJSON(b *testing.B) {
	b.Run("Fast", func(b *testing.B) {
		b.ReportAllocs()
		var byID [totalBlockStates]stateName
		var special [totalBlockStates]uint8
		for i := 0; i < b.N; i++ {
			ids, def, lookup, err := parseBlocksJSONInto(blocksReportJSON, &byID, &special)
			if err != nil {
				b.Fatal(err)
			}
			if len(ids) == 0 || len(def) == 0 || len(lookup) == 0 {
				b.Fatal("empty table")
			}
		}
	})
	b.Run("Reference", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			tbl, err := parseBlocksJSONReference(blocksReportJSON)
			if err != nil {
				b.Fatal(err)
			}
			if len(tbl.defaultByName) == 0 {
				b.Fatal("empty table")
			}
		}
	})
}

func BenchmarkParseBiomeParametersJSON(b *testing.B) {
	b.Run("FastParseOnly", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			params, order, err := parseBiomeParametersJSON(biomeParametersJSON)
			if err != nil {
				b.Fatal(err)
			}
			if len(params) == 0 || len(order) == 0 {
				b.Fatal("empty params")
			}
		}
	})
	b.Run("ReferenceParseOnly", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			params, order, err := parseBiomeParametersJSONReference(biomeParametersJSON)
			if err != nil {
				b.Fatal(err)
			}
			if len(params) == 0 || len(order) == 0 {
				b.Fatal("empty params")
			}
		}
	})
	b.Run("FastParseAndBuildTree", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			params, order, err := parseBiomeParametersJSON(biomeParametersJSON)
			if err != nil {
				b.Fatal(err)
			}
			tbl := worldgen.NewParameterTable(params)
			if tbl == nil || len(order) == 0 {
				b.Fatal("empty table")
			}
		}
	})
	b.Run("ReferenceParseAndBuildTree", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			params, order, err := parseBiomeParametersJSONReference(biomeParametersJSON)
			if err != nil {
				b.Fatal(err)
			}
			tbl := worldgen.NewParameterTable(params)
			if tbl == nil || len(order) == 0 {
				b.Fatal("empty table")
			}
		}
	})
}
