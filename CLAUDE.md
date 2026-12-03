# RegionIO — working notes

A Minecraft Java Edition server core in Go, targeting **26.1.2 / protocol 775**.
The goal is vanilla fidelity, not a lookalike: where vanilla behaviour is known, match it exactly.

README.md describes what the server does. This file is about how to work on it.

## Commands

```
go build ./... && go vet ./...
make test          # go test -short ./...
make test-full     # go test ./... (includes heavy multi-chunk parity fixtures)
make test-race     # sharded go test -race -short (matches CI matrix, including ./internal/e2e)
make verify        # build, vet, test (-short), sharded test-race, and gated diagnostics
make parity        # requires the committed vanilla ocean and land block fixtures
go test -v -timeout 2m -count=1 ./internal/e2e  # headless protocol-775 E2E suite

go run ./cmd/regionio -seed 12345            # serves on 0.0.0.0:25565 (reads server.properties if present)
go run ./cmd/regionio -seed 12345 -world ""  # in-memory world, nothing read from or written to disk
go run ./cmd/gendump                         # client-free generator diagnostics
go run ./cmd/genfeatures -server server.jar  # extracts internal/worldgen/feature_data.zip from server.jar
go run ./cmd/genassets -server server.jar -items generated/reports/registries.json  # regenerates structure_data.zip, recipe_data.zip, and internal/worldgen/data/
go run ./cmd/vanillacapture                  # regenerate vanilla block parity fixture (Java 25)
```

## Hard rules

**No third-party dependencies.** `go.mod` has none. NBT, zlib framing, MD5 seeding, noise, the
density-function interpreter — all in-tree. Keep it that way.

**Bump `generatorVersion` whenever the generator's output changes.** It lives in
`internal/world/store.go` and is stamped into every saved chunk; a mismatch makes the chunk
regenerate. Without a bump, the chunks already on disk keep their old terrain and your change looks
like it did nothing in exactly the area you are standing in — `chunkAt` prefers the store over the
generator. `TestGeneratorVersionStampRejectsStaleChunks` covers the mechanism. For quick iteration,
`-world ""` sidesteps persistence entirely. (The seed is guarded separately, by the world metadata
file, and a seed mismatch is a hard error rather than a regeneration.)

**Verify vanilla behaviour against the jar; don't recall it.** See below.

## Vanilla ground truth

None of these are redistributable, so all are gitignored. Obtain `server.jar` from Mojang.

| Source | What it gives you |
|---|---|
| `.refjava/` | Decompiled classes for the parts we port: `Climate`, `SurfaceRules`, `SurfaceSystem`, `Aquifer`, `DensityFunctions`, `NoiseRouterData`, `NoiseBasedChunkGenerator`, `TerrainProvider`, `PalettedContainer`, `LevelChunkSection`, `ClientboundLevelChunkPacketData` |
| `versions/26.1.2/server-26.1.2.jar` | The real (deobfuscated) server. The outer `server.jar` is only a bundler |
| `generated/reports/` | Datagen output: `blocks.json`, `registries.json`, `packets.json`, `biome_parameters/` |

The inner jar also carries the **complete worldgen datapack**, which is the source for everything we
still approximate: 259 `placed_feature`, 222 `configured_feature`, 66 `biome` (with per-stage
`features` and `carvers`), 5 `configured_carver`, 35 `structure`, 1359 structure NBTs — 648 KB for
the feature/biome/carver set.

Three ways in, cheapest first:

```
unzip -p versions/26.1.2/server-26.1.2.jar data/minecraft/worldgen/biome/plains.json
javap -p -c -classpath versions/26.1.2/server-26.1.2.jar net.minecraft.world.level.chunk.Strategy
```

`javap` settles questions the decompiled subset does not cover. It is how the biome palette
threshold was pinned down: `Strategy$2` switches `{0..3}` and everything above falls through to the
global palette, which `.refjava/` alone could not show.

Block-state and tag counts come from the tables, never from reading a property name or
remembering a block's shape: `idsByName`, `stateByID` and `flattenBlockTag` already hold every
answer and a two-line test prints it. Claims in that shape kept being wrong — "cave_vines has 25
states" (52: `age` 0..25 times `berries`); "powder_snow and gravel are the multi-state spring
blocks" (one state each, and the reachable one is deepslate, with three); "`chest` has seven
facings" (four, and 24 states once `type` and `waterlogged` are counted);
"`lava_pool_stone_cannot_replace` is stone and deepslate" (62 members, eleven species of log and
leaf, three single-state blocks). Guesses fail quietly in both directions. A wrong count makes the
test that relies on it SKIP, which reads as passing. And a probe that resolves nothing reads as a
refutation of a correct note: asking for `moss_replaceable` instead of `minecraft:moss_replaceable`
returns the empty set, so "0 states" looked like the notes being wrong when they were right. Quote
whole-tag and capture-restricted counts separately — `moss_replaceable` differs from a
default-state reading on 59 states in principle and 8 in this fixture, and only the second is a
number a fixture can fail on — so `TestTagStateIDsAreBlockScoped` pins both.

The prose rule has a test behind it now: `TestDocumentationNamesExist` fails if a document cites a
test name that no `_test.go` defines (the placeholder in this very sentence was caught by it on the
first run), or if a mojibake signature appears, and it asserts how many files and citations it read
so that a glob which stops matching fails loudly instead of guarding nothing.

When a constant has to come from vanilla's *runtime* rather than its source or reports, dump it with
a Java program run against the jar. `tools/VanillaBlockStateDump.java` is the one that exists — it
walks the block-state registry and emits, per state, light opacity and emission, voxel face-occlusion
masks, and the `blocksMotion` / fluid / leaves flags the heightmaps need, into
`internal/world/block_properties.bin`. Rebuild it with:

```
CP="versions/26.1.2/server-26.1.2.jar;$(find libraries -name '*.jar' | tr '\n' ';')"
javac -nowarn -cp "$CP" -d <out> tools/VanillaBlockStateDump.java
java -cp "<out>;$CP" VanillaBlockStateDump > internal/world/block_properties.bin
```

The 39 jars under `libraries/` are required; the server jar alone will not boot the registry. Bump
the format version in both the Java and `internal/world/block_properties.go` whenever the layout or
a flag's meaning changes.

Six heightmaps, two lifetimes: which ones a write touches is chosen by the chunk's *status*, not by
the writer. `ChunkStatus` gives every step a `heightmapsAfter` set — `WORLDGEN_HEIGHTMAPS` =
{`OCEAN_FLOOR_WG`, `WORLD_SURFACE_WG`} for everything up to `SURFACE`, `FINAL_HEIGHTMAPS` =
{`OCEAN_FLOOR`, `WORLD_SURFACE`, `MOTION_BLOCKING`, `MOTION_BLOCKING_NO_LEAVES`} for `CARVERS` and
`FEATURES` — and `ProtoChunk.setBlockState` updates exactly that set. So during decoration the two
`*_WG` columns are frozen at the end of the carver step and no feature can raise them, which matters
because `OreFeature.place` gates every vein on `OCEAN_FLOOR_WG` per column over the vein's own box.
`decorationRegion` snapshots both maps when it is built and answers those two names from the
snapshot; a reader that scans the live region for a `*_WG` name re-introduces the bug that cost 49
cells of phantom dirt and, on land, most of what looked like an ordering preference.

The same trick verifies output, not just constants. `tools/VanillaChunkFormatCheck.java` opens a
region file we wrote with vanilla's own `RegionFile`, `NbtIo`, `Strategy` and `SimpleBitStorage` and
fails if the root is not flat, a section `Y` is not a byte, or a palette array is not the width
vanilla derives from its palette size. Note the server jar is *signed*, so a helper cannot be
declared inside a `net.minecraft.*` package — reach protected members by reflection instead.

Substring-matching block names is how the light table was wrong before (`grass_block` matched
"grass", `bedrock` matched "bed"); don't reintroduce that shape of guess anywhere.

## Layout

```
cmd/regionio/     entry point (flags, server.properties, listener, console stdin, graceful shutdown)
cmd/gendump/      client-free generator diagnostics — biome spread, surface blocks,
                  subsurface banding, deep-layer composition, bedrock band, fluid census,
                  cross-section
cmd/genblocks/    generates internal/worldgen/generated_blocks.go from the block report (sorted, deterministic)
cmd/genfeatures/  extracts the embedded placed/configured feature + biome + tag archive from server.jar
cmd/genassets/    extracts structure_data.zip, recipe_data.zip (plus optional -items), and internal/worldgen/data/ from server.jar (deterministic, -only filter)
cmd/vanillacapture/ captures vanilla block/biome/heightmap fixtures from the official server (Java 25)
tools/            Java dumpers run against the jar, plus their Go-side fixtures
internal/protocol/  VarInt, framing, pooled zlib compression, packet IDs
internal/nbt/       NBT codec (modified UTF-8)
internal/registry/  28 embedded synced registries + tags (`synced_tags.bin`), verbatim from vanilla
internal/world/     chunk model, wire encoder, cache + tickets (`Cache.Close()` cleanup), crash-safe Anvil `.mca`
                    store with sector reuse, playerdata, lighting, Overworld/Nether/End generators & structures,
                    decoration, redstone/sculk/fluid/block updates, `block_properties.bin`
internal/worldgen/  the library: noise, density-function interpreter, surface rules, aquifer, climate/biome finder,
                    embedded `feature_data.zip` and `structure_data.zip` datapacks
internal/network/   per-connection state machine (login/crypto, configuration, play, chunk-batch flow control,
                    rate-limited Brigadier commands, hardened RCON/Query)
internal/server/    shared core: config, server.properties, ops/whitelist, sessions, status, dimensions,
                    embedded `recipe_data.zip`, containers, workstations, combat, mobs/bosses, villagers/raids
internal/e2e/       headless protocol-775 client harness and full-lifecycle integration tests
```

Note the split: `internal/worldgen` is a *library* over the datapack; the chunk generator that drives
it is `internal/world/vanilla.go`.

## Fidelity status

Bit-exact and parity-tested — treat as settled, change only with a vanilla reference in hand:
`random.go` (Xoroshiro128++, `upgradeSeedTo128bit`, MD5 seeding), `improved_noise.go`,
`perlin_noise.go`, `normal_noise.go`, `blended.go`, `spline.go`, `density.go`, the 4×8×4 cell grid
with trilinear interpolation, the climate/biome finder (`Climate.quantizeCoord` truncating toward
zero), and the chunk wire encoder (`TestGoldenAgainstVanilla` compares bytes against a real vanilla
chunk).

Ported from the decompiled source and checked by behaviour rather than by bytes — faithful as far as
we can tell, and confirmed bit-exact on both featureless base-terrain captures (393,216/393,216 ocean
and 786,432/786,432 land): the aquifer (`worldgen/aquifer.go`, the whole of
`Aquifer.NoiseBasedAquifer` bar `shouldScheduleFluidUpdate`), the surface-rule interpreter
(`worldgen/surface.go`, every condition the overworld tree uses), the badlands clay bands
(`worldgen/bandlands.go`), and the column pass in `world/vanilla.go` that mirrors `SurfaceSystem`.

The whole `noise_router` is parsed. `preliminary_surface_level` is reachable through
`od.PreliminarySurfaceLevelAt`, which quart-aligns and memoises across chunks the way `NoiseChunk`
does. The `vein_*` keys drive `OreVeinifier` during the material pass.

The rule tree is **seed-bound**: `od.SurfaceRule()` returns a `*SurfaceRuleSet` compiled against the
world's `RandomState`, because `noise_threshold` and `vertical_gradient` cannot work without it. Get
a context from `NewContext`, call `BeginColumn` per column, then `Apply` per block.

Two things a surface rule cannot do silently: name a block that is not in `worldgen/blockids.go`
(that is a parse error now — it used to resolve to 0 and get dropped, which is how deepslate went
missing from the whole world), and be added without the world's height bounds (anchors resolve at
parse time).

Current coverage & architecture highlights:

- **Dimensions, embedded datapacks & full gameplay**: RegionIO covers all three vanilla dimensions
  (Overworld, Nether with 5×5 `FeatureSorter` biome decoration parity, and End with islands/structures)
  alongside embedded `internal/worldgen/feature_data.zip`, `internal/worldgen/structure_data.zip`,
  `internal/world/block_properties.bin`, `internal/registry/synced_tags.bin`, and
  `internal/server/recipe_data.zip`. On the server side, gameplay covers containers (`HashedStack` /
  `stateId` sync), workstations & recipe placement, combat/potions/enchanting/elytra, redstone/pistons/observers/sculk,
  passive/neutral/hostile/aquatic/Nether/End mobs, bosses (Ender Dragon, Wither, Warden), villagers
  (POI/gossip/trading), patrols, raids, RCON/Query, and headless protocol-775 E2E tests
  (`TestHeadlessClientFullLifecycle` in `internal/e2e`).
- **Storage & shutdown safety**: `internal/world/regionfile.go` implements crash-safe Anvil `.mca`
  sector reuse, Overworld storage avoids duplicate writes, and `Cache.Close()` cleanly drains/closes
  chunk cache resources on shutdown (`cmd/regionio/main.go`).
- **Datapack feature & structure replay**: `worldgen/features.go` parses
  the placed/configured feature graph (placement modifiers, anchors, `VeryBiasedToBottomHeight` and
  other height providers, biome filters, inline `FeatureRef` placement chains) and the
  production region replay runs it for stage-1 lava lakes (`world/lakes.go`), stage-2 geodes,
  boulders, and large dripstone columns (`world/geodes.go`, `world/block_blob.go`,
  `world/large_dripstone.go`), stage-3 monster rooms (`world/monster_rooms.go`),
  the whole stage-6 schedule (ores with real deepslate targets, underwater magma between copper and the
  disks, disk features), stage-7 underground decoration (`world/underground_decoration.go`: `ore_infested`,
  `sculk_vein`, `sculk_patch_deep_dark`, `dripstone_cluster`, `pointed_dripstone`), stage-8 springs
  (`world/springs.go`, including 5-direction flowing water/lava tick spread),
  and stage-9 vegetation — lush-cave patches, `multiface_growth` (`glow_lichen`) and `vines`, plus trees, flowers, grass
  and mushrooms (`world/vegetation_patches.go`, `world/multiface.go`, `world/tree_features.go`) — see `world/feature_scheduler.go` and `world/region_ores.go`. Structures replay from `structure_data.zip` and their datapack
  configurations, including ruined portals (`world/ruined_portal.go`), ocean ruins (`world/ocean_ruin.go`,
  with post-placement falling-gravel/bubble-column/water-refill physics), mineshafts (`world/mineshafts.go`),
  strongholds, monuments, mansions, shipwrecks, scattered structures, jigsaw structures (including ancient cities),
  Nether structures, and End structures. 26.1.2 has no water-lake configured feature left, so `LakeFeature`'s freeze pass
  never fires. What is still hand-written is the ore scatter of the
  **legacy per-chunk generator** (`placeVanillaOres` in `world/placed_features.go`, reached from
  `decorateGeneratedNonOre` at `world/region_generator.go`); that generator is retained only as a comparison fallback
  (`REGIONIO_PARITY_GENERATOR=legacy`) and not as a second production implementation.
- **Trees are vanilla's own algorithm**: four trunk placers (straight, giant, fancy, dark oak), six
  foliage placers (blob, pine, spruce, mega pine, fancy, dark oak), five tree decorators
  (beehive, alter-ground, place-on-ground, trunk-vine, attached-to-logs), plus the huge red/brown
  mushrooms and fallen trees reached from stage-9 selectors, each transcribed from `javap -p -c`
  output and pinned by unit tests and silhouette goldens in `tree_placers_test.go`,
  `tree_decorators_test.go`, and `tree_features_test.go`. An un-modelled placer or decorator is
  counted by name and skipped
  rather than aborting a region, because the replay walks 5×5 sources and one border forest
  must not lose a taiga chunk; `TestVanillaLandBlockParity` prints the tally (now zero across
  all replayed stages on the land fixture). Canopies do cross
  chunk borders — vanilla has no border test, only `ChunkStep.blockStateWriteRadius`, which is
  1 chunk for FEATURES and is what `decorationRegion.setBlock` enforces.
- **`doPlace`'s three height guards were inverted, and are measured fixes.** A truncated trunk is
  refused unless `minimum_size` names a `min_clipped_height` (an absent `OptionalInt` means refuse,
  and 33 of the 39 configs name none); a vine stops a trunk whose `ignore_vines` is false (it has to,
  because `replaceable_by_trees` lists vine, so the old `isFree` short-circuit made the clause
  unreachable); and the free-height probe runs to `height + 1`, which is how a blocked crown space
  shortens the trunk rather than only the canopy. Fixing them cost 106 tree cells (577 to 471 before
  dark oaks restored them) and removed 198 surface-band mismatches — the honest direction, since
  the deleted cells are trees vanilla never plants.
- **`PerlinSimplexNoise` and `Biome.coldEnoughToSnow` / `Biome.shouldSnow` are ported.**
  `worldgen/simplex_noise.go` ports 2D and 3D `SimplexNoise` and `PerlinSimplexNoise` (`TemperatureNoise`,
  `FrozenTemperatureNoise`, and `BiomeInfoNoise`), and `worldgen/biome_temperature.go` ports
  `TemperatureAt`, `ColdEnoughToSnowAt`, `WarmEnoughToRainAt`, `BiomeHasPrecipitation`, `ShouldSnowAt`, and
  `ShouldMeltFrozenOceanIcebergSlightly` (height cooling above `seaLevel + 17` and the `frozen` temperature
  modifier that warms patches of `frozen_ocean` and `deep_frozen_ocean`).
- **`ErodedBadlandsExtension` and `FrozenOceanExtension` are ported.** `SurfaceSystem` runs both
  outside the rule tree in `worldgen/surface_system.go` and `world/vanilla.go`, for eroded badlands
  spires and frozen-ocean icebergs.

Parity baseline (fixture seed 12345, current `generatorVersion` **65** in `internal/world/store.go`): biomes and heightmaps exact
everywhere; blocks 95.960% through the legacy single-chunk path (`REGIONIO_PARITY_GENERATOR=legacy`)
and **100.000% through the production region replay** (393,216/393,216 on both ocean and land fixtures).
Featureless vanilla captures
(`cmd/vanillacapture -featureless -blocks-only`, biomes stripped to their carvers) prove the
undecorated pipeline bit-exact on both sets — 393,216/393,216 ocean and 786,432/786,432 land
(`testdata/vanilla_land_base_12345.bin`, the four land chunks plus four decoration sources):
density, surface rules, carvers, aquifers, and noise-router veins match every cell, and
`runBaseTerrainParity` fails on a single mismatch.
`TestVanillaBlockParity` enforces `minBlockPercent = 100.0` (`minBlockExact = 393216`) on the ocean
fixture (`testdata/vanilla_overworld_12345.bin`), and `TestVanillaLandBlockParity` enforces
`landCellRatchet = 393216`, `landSurfaceRatchet = 0`, and `landWaterlineRatchet = 0` on the four-chunk
land fixture (`testdata/vanilla_land_12345.bin`, **0** residual cells across `deep`, `underground`,
`waterline`, and `surface`, **789/789** tree cells above sea level, and **1,024/1,024** on all three
heightmaps).

**Every vanilla `getBiome(BlockPos)` is the zoomed lookup, `BiomeManager.getBiome`.** It is the
fiddled Voronoi zoom over the noise biomes, seeded by `obfuscateSeed` — not the 4×4×4 cell holding
the block and not a per-column climate lookup. `world/biome_zoom.go` ports it and
`TestBiomeZoomMatchesVanilla` pins it against vectors from `tools/VanillaBiomeZoomVectors.java`.
Its readers, each confirmed in the jar:

- the surface rules (`SurfaceRules$Context.updateY` memoizes `biomeGetter.apply(pos)` per block;
  `SurfaceSystem.buildSurface` passes `BiomeManager::getBiome`) and the carvers' `topMaterial`
  (`applyCarvers` passes the same) — `SurfaceContext.BiomeFunc`, set in `generateBaseTerrain`;
- `BiomeFilter.shouldPlace`, i.e. every `minecraft:biome` placement modifier, and
  `MineShaftPiece.isInInvalidLocation` — both call `level.getBiome`, which is
  `LevelReader.getBiome` -> `WorldGenRegion`'s `BiomeManager` — `decorationRegion.getBiome`, which
  zooms over the region's stored chunk biomes and needs `bindSeed` first (it panics otherwise).

The per-column surface biome survived until the land base capture showed 29 podzol-for-grass cells
on an old_growth_pine_taiga edge (generatorVersion 42). The cell-based placement filter was worth
far more (generatorVersion 43): it admitted or refused candidates near every biome border
differently from vanilla, which is what source (15,-31)'s "conserved but displaced" ore_clay
looked like — land 390,899 -> 391,676, ocean 330 -> 295 residual. Anything new that asks for a
biome at a block during worldgen should go through one of these two, not `Chunk.GetBiome`.

The underground stages are each pinned by their own capture, which is why they can be trusted while
the surface ones cannot: monster rooms (`world/monster_rooms.go`) replay between geodes and the ores
with vanilla's draw order; ocean ruins (`world/ocean_ruin.go`) replay cell-for-cell against a
dedicated `-no-features` capture of their start — integrity rolls, the capped suspicious-gravel
conversion, chest/drowned markers, and the post-placement physics (falling gravel, bubble columns,
source-water refill); mineshafts (`world/mineshafts.go`) replay piece-for-piece against the saved
vanilla start NBT and cell-for-cell against a structures-only capture, which is what closed the
fixture's (-1,-1) pocket — a monster room whose wall opening a mineshaft corridor carved.

The lush-cave clay differential (`TestVanillaLushClayDiff`) and the remaining ocean moss/vine/kelp
cells that previously formed the 179-cell ocean residual are now closed at **0** mismatches
(`maxMissing = 0`, `maxAnchors = 0`, `maxExtra = 0` in `world/lush_clay_diff_test.go`, and
393,216/393,216 in `TestVanillaBlockParity`). Run `TestVanillaBlockParity` or `TestVanillaLandBlockParity`
under `REGIONIO_PARITY_DIAGNOSTIC=1` to print per-state nets and y-band splits whenever investigating
a future regression. Two structural facts from that investigation remain worth keeping, because they
rule whole hypothesis classes out cheaply:

- `SetFeatureSeed` (`worldgen/random.go:367`) fully reseeds from `decorationSeed + featureIndex +
  10000*stage`, so an earlier feature consuming a different number of draws **cannot** shift a later
  feature's stream. Cross-feature draw drift is impossible in this architecture; only a wrong index,
  a wrong seed, or a changed world state can move a feature.
- `FeatureSchedule`'s `Index` is a position in the global topological step list over the union of the
  3×3 neighbourhood's biomes, not an offset in the decorating biome's own list — `lush_caves_clay` is
  5th in `lush_caves` and reseeds as 29. `feature_schedule_golden_test.go` pins both numbers, so a
  reordering of the biome parameter table now fails loudly instead of silently moving every feature.

`decorationSources` (`world/feature_scheduler.go:44-84`) remains a hybrid of target-specific and
column-major orders: `(0,0)` and `(1,0)` get Z-major/X-minor order, `(-1,-1)` gets target-first
then column-major, `(-40,20)` runs its south two rows column-major (`z=20..21`) before the north row
(`z=19`), and every other target — including the remaining three land chunks `(16,-40)`, `(16,-31)`,
and `(-40,21)` — runs in column-major (X-major/Z-minor) order, which eliminated all 306 boundary
stone-ore overwrites across the land targets (`TestLandTargetChunksOreBoundaryOrder`).

The opt-in H4 path (`NewVanillaRegionH4Generator` / `NewVanillaRegionH4BatchGenerator`) is the
first implementation of the alternative: one canonical 3×3 tile, one shared 7×7 region, and
25 source origins replayed once instead of nine independent per-target histories. It is measured
but not production: `server.New` uses the hybrid, and no ratchet was loosened. The canonical cache
entry point and ring-closure test are kept so a later switch is a wiring decision, not a new
architecture hidden in a parity edit. The hand-written `worldgen.PlaceStructures` village pass
is no longer called by the production region replay; only the explicitly legacy per-chunk
fallback retains it. `generatorVersion` in `internal/world/store.go` is now **65** (see the version
log in `internal/world/store.go` for the full progression from 41 through 65: biome zoom, tree
placers/decorators, stage-2/7/8/9 features, leaf distance propagation, far coordinates and edge/string
seeds, mangrove/cherry/jungle/pale garden/savanna/badlands/cold/mountain/ocean/swamp/cave/flower
forest/old-growth biome parity, and Nether 5×5 `FeatureSorter` biome decoration parity for
`crimson_forest`, `warped_forest`, `basalt_deltas`, and `soul_sand_valley`). Any saved chunk stamped
with an older `generatorVersion` regenerates automatically rather than keeping stale terrain.

The canonical cache treats a stored chunk as read-only, never as a replay input. A request for a
tile probes the store for its own target first and reconciles the remaining members afterwards, so
a persisted neighbour keeps its saved blocks instead of being overwritten by a regenerated one.
The stamp is what makes this safe across generator changes: `LoadChunk` rejects anything whose
`generatorVersion` differs, so "read-only" applies only to chunks the current generator could have
written. Both directions are asserted —
`TestCanonicalBatchGeneratorPrefersPersistedNeighbors` and
`TestCanonicalBatchGeneratorRegeneratesStalePersistedChunks`.

## Testing worldgen

`make verify` is the gate, but most generator defects are invisible to it — they show up as terrain
that looks wrong. `cmd/gendump` exists for that: biome distribution, top surface blocks, subsurface
banding, deep-layer composition, the bedrock band, the underground fluid census, the badlands clay
bands, and an ASCII cross-section, with no client involved. Add an assertion to it whenever you fix
a class of defect; the bedrock-band check is the model — it prints per-layer counts and fails loudly
on any air or water in the floor. The fluid census is the same shape: it prints water as a share of
the open volume under inland chunks (3.8% now, 100% before the aquifer) and fails if caves flood
again.

Anything gendump can assert on, prefer to also assert in a test. `internal/world` carries four that
started as gendump checks and run under `make verify`: `TestCavesAreDry`, `TestNoFluidUnderBedrock`,
`TestGrassColumnsHaveDirt`, `TestDeepslateLayer`.

`go test -race` needs cgo and a C toolchain; on a Windows box without gcc, `make test-race` cannot
run at all.

`cmd/vanillacapture` runs the official bundler jar in an isolated temporary world, force-loads fixed
chunks, reads their region files, and writes `internal/world/testdata/vanilla_overworld_12345.bin`.
Pass `-server` the *bundler* jar — the one whose `manifest.json` points at a sibling `libraries/`
tree. The extracted `versions/26.1.2/server-26.1.2.jar` that every `javap` command in these notes
uses is not it: booting that alone dies at `NoClassDefFoundError: joptsimple/ValueConverter` before
the server starts and writes nothing. Check a capture by its output file, not its exit status —
piping through `tail` reports the pipeline's status, and twice here a failed capture read as a
success because of it.
The fixture contains every block state, 4x4x4 biome cell, and three heightmaps. Java 25 is required. `make parity`
requires the fixture and fails when it is absent; ordinary `go test ./...` skips that one test so a
fresh checkout remains buildable without Mojang's non-redistributable jar. Once the fixture is
committed, ordinary CI guards the measured baseline while `make parity` requires exact equality.
The older optional
`/tmp/vanilla_ground.json` height report remains diagnostic only.

`-disable-placed <feature>` captures one feature's exact ground truth. It rewrites that placed
feature's `placement` array to prepend `{"type":"minecraft:count","count":0}` inside a throwaway
datapack, which zeroes it while leaving every biome's feature list intact — so no other feature's
`FeatureSorter` index or decoration stream shifts, which is precisely what `-featureless` and
`-no-features` do. Subtracting that capture from the plain one isolates the chosen chain;
`testdata/vanilla_no_lush_clay_12345.bin` differs from the plain fixture in 3,670 bytes, all of them
block state, with zero biome and zero heightmap drift — the check that the override was clean.
`TestVanillaLushClayDiff` is built on that pair and runs always, with a ratchet on the
measured counts. Subtract only against
cells the plain capture reports as the feature's own output: the differential is the whole chain's
effect, including what downstream stages did differently because those cells had changed.

`make diagnostics` compiles every test binary and then runs the gated probes with their variables set.
The compile half matters more than it looks: `go build ./...` never touches `_test.go` files, and
debug instrumentation left in `internal/world` has twice broken the package's build in a way the
plain build could not see. GitHub Actions mirrors the target in `.github/workflows/verify.yml`
(self-hosted Windows runner: `verify`, sharded `race`, `parity`, and `diagnostics`) alongside
`.github/workflows/verify-linux.yml` (`ubuntu-latest`: `verify`, E2E, and sharded `race`) — so a
probe added to `Makefile` needs adding to `.github/workflows/verify.yml` as well.

Every gate the source reads is set by some runner, or excused in writing in
`excusedGates` inside `TestEveryDiagnosticGateIsReachable`, which compares the names
in the Go source against the names the Makefile and the workflow assign values to and
fails in both directions — a gate nothing sets, and a variable nothing reads. It was
written after an audit found two ways that had already happened: the consolidated
trace flag is `REGIONIO_LUSH_CLAY_TRACE` while both runners set only
`REGIONIO_CLAY_TRACE`, which gates the test layer instead, so the in-generator traces
ran in no CI job; and six ore diagnostics plus the trapezoid one had no runner at all.
`REGIONIO_LUSH_CLAY_PROBE_INDEX` is set by `make clay-index-sweep` rather than by CI —
the sweep replays the schedule 41 times for about a minute — and its two decisive
points are asserted on every run by `TestLushClayPositionsAreRecorded` instead. The
rule worth keeping: a diagnostic whose finding matters should end up asserted, not
merely printed - a `t.Logf` no one diffs silently survives the thing it was written
to detect.

One more convention, because a machine-local path did get committed once. A diagnostic must not
name one: write to `t.TempDir()`, or to a repo path that `.gitignore` already carries
(`internal/world/testdata/cave_box.txt` is the existing example, listed at `.gitignore:41`), or
best of all log instead of writing. The failure mode is not litter but silence - a dump guarded by
`if err == nil` to a personal scratch directory simply stops doing anything on another machine,
and reads as if it ran.

Beyond the always-on tests, `internal/world` carries env-gated diagnostics for hunting the residual
parity gap (all skip unless the variable is set): `REGIONIO_REGION_ORE_DIAGNOSTIC=1` compares the
legacy / center-only / region-replay ore paths per state, and
`REGIONIO_BASE_TERRAIN_DIAGNOSTIC=1` classifies fixture mismatches by what could have written each
side. `TestVanillaBaseTerrainParity` compares against `testdata/vanilla_base_12345.bin`, a capture
of vanilla running with features and structure sets stripped out; regenerate it after any change to
the derived-datapack logic:

```
go run ./cmd/vanillacapture -server server.jar -featureless -blocks-only \
    -port 25585 -output internal/world/testdata/vanilla_base_12345.bin
```
