package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Minecraft 26.1.2 (protocol 775) base Entity SynchedEntityData indices and
// serializers used for initial visibility packets.
const (
	EntityDataCustomNameID        byte  = 2 // Entity.DATA_CUSTOM_NAME (OPTIONAL_COMPONENT = 6)
	EntityDataCustomNameVisibleID byte  = 3 // Entity.DATA_CUSTOM_NAME_VISIBLE (BOOLEAN = 8)
	EntityDataSerializerOptComp   int32 = 6 // EntityDataSerializers.OPTIONAL_COMPONENT
)

type hydratedChunkKey struct {
	dim string
	cx  int32
	cz  int32
}

type serverChunkHydrationState struct {
	mu       sync.Mutex
	hydrated map[hydratedChunkKey]bool
}

type chunkHydrationRegistry struct {
	mu       sync.Mutex
	byServer map[*Server]*serverChunkHydrationState
}

var hydratedChunkRegistry chunkHydrationRegistry

func init() {
	registerServerCleanup(cleanupHydratedChunks)
}

func cleanupHydratedChunks(s *Server) {
	if s == nil {
		return
	}
	hydratedChunkRegistry.mu.Lock()
	if hydratedChunkRegistry.byServer != nil {
		delete(hydratedChunkRegistry.byServer, s)
	}
	hydratedChunkRegistry.mu.Unlock()
}

func (s *Server) chunkHydrationState() *serverChunkHydrationState {
	if s == nil {
		return nil
	}
	hydratedChunkRegistry.mu.Lock()
	defer hydratedChunkRegistry.mu.Unlock()
	if hydratedChunkRegistry.byServer == nil {
		hydratedChunkRegistry.byServer = make(map[*Server]*serverChunkHydrationState)
	}
	st := hydratedChunkRegistry.byServer[s]
	if st == nil {
		st = &serverChunkHydrationState{
			hydrated: make(map[hydratedChunkKey]bool),
		}
		hydratedChunkRegistry.byServer[s] = st
	}
	return st
}

// IsChunkHydrated reports whether chunk (dim, cx, cz) has already been hydrated
// on this Server instance.
func (s *Server) IsChunkHydrated(dim string, cx, cz int32) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	hydratedChunkRegistry.mu.Lock()
	st := hydratedChunkRegistry.byServer[s]
	hydratedChunkRegistry.mu.Unlock()
	if st == nil {
		return false
	}
	st.mu.Lock()
	done := st.hydrated[hydratedChunkKey{dim: normDim, cx: cx, cz: cz}]
	st.mu.Unlock()
	return done
}

// ClearChunkHydrated clears the hydration flag for chunk (dim, cx, cz) so that
// reloading the chunk from disk after LRU eviction re-runs HydrateLoadedChunk
// (including RehydrateEvictedChunkEntities).
func (s *Server) ClearChunkHydrated(dim string, cx, cz int32) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	hydratedChunkRegistry.mu.Lock()
	st := hydratedChunkRegistry.byServer[s]
	hydratedChunkRegistry.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	delete(st.hydrated, hydratedChunkKey{dim: normDim, cx: cx, cz: cz})
	st.mu.Unlock()
}

// HydrateLoadedChunk performs idempotent first-load hydration for chunk (cx, cz)
// in dim:
//  1. Recovers persisted chunk block ticks and persisted block entities via OnChunkLoaded.
//  2. Hydrates worldgen StructureBlockEntities via all 10 HydrateChunk* subsystem methods.
//  3. Registers any worldgen minecraft:mob_spawner block entities in the spawner store.
//  4. Materializes worldgen chunk.StructureEntities() once per chunk (skipping
//     minecraft:end_crystal which is managed by dragon_crystals.go, and skipping any
//     entity already present at that position).
//
// Returns true if this call performed hydration, or false if the chunk was
// already hydrated or not yet loaded.
func (s *Server) HydrateLoadedChunk(dim string, cx, cz int32, chunk *world.Chunk) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if s.store != nil && cache != nil && !cache.HasOnChunkEvict() {
		s.BindChunkEntityEvictionHook(normDim, cache)
	}
	if chunk == nil && cache != nil {
		chunk = cache.LoadedChunk(cx, cz)
	}
	if chunk == nil && (cache == nil || !cache.IsChunkLoaded(cx, cz)) {
		return false
	}

	st := s.chunkHydrationState()
	key := hydratedChunkKey{dim: normDim, cx: cx, cz: cz}
	st.mu.Lock()
	if st.hydrated[key] {
		st.mu.Unlock()
		return false
	}
	st.hydrated[key] = true
	st.mu.Unlock()

	// 1. Recover persisted active block ticks and persisted block entities.
	s.OnChunkLoaded(normDim, cx, cz)

	// 2. Inspect chunk StructureBlockEntities once and hydrate only subsystems
	//    with matching worldgen entries (avoids scanning empty chunks, especially
	//    HydrateChunkNaturalBeehives's 16x16x91 block scan when no beehive SBE exists).
	var sbes []world.StructureBlockEntity
	if chunk != nil {
		sbes = chunk.StructureBlockEntities()
	} else if cache != nil {
		sbes = cache.LoadedChunkStructureBlockEntities(cx, cz)
	}
	if len(sbes) > 0 {
		var (
			hasBeacon, hasConduit, hasCrafter, hasCampfire        bool
			hasJukebox, hasDecoratedPot, hasBookshelf, hasLectern bool
			hasBeehive, hasTrialOrVault, hasMobSpawner            bool
		)
		for i := range sbes {
			switch canonicalResourceName(sbes[i].ID) {
			case "minecraft:beacon":
				hasBeacon = true
			case "minecraft:conduit":
				hasConduit = true
			case "minecraft:crafter":
				hasCrafter = true
			case "minecraft:campfire", "minecraft:soul_campfire":
				hasCampfire = true
			case "minecraft:jukebox":
				hasJukebox = true
			case "minecraft:decorated_pot":
				hasDecoratedPot = true
			case "minecraft:chiseled_bookshelf":
				hasBookshelf = true
			case "minecraft:lectern":
				hasLectern = true
			case "minecraft:beehive", "minecraft:bee_nest":
				hasBeehive = true
			case "minecraft:trial_spawner", "minecraft:vault":
				hasTrialOrVault = true
			case "minecraft:mob_spawner", "minecraft:spawner":
				hasMobSpawner = true
			}
		}
		if hasBeacon {
			s.HydrateChunkBeacons(normDim, cx, cz)
		}
		if hasConduit {
			s.HydrateChunkConduits(normDim, cx, cz)
		}
		if hasCrafter {
			s.HydrateChunkCrafters(normDim, cx, cz)
		}
		if hasCampfire {
			s.HydrateChunkCampfires(normDim, cx, cz)
		}
		if hasJukebox {
			s.HydrateChunkJukeboxes(normDim, cx, cz)
		}
		if hasDecoratedPot {
			s.HydrateChunkDecoratedPots(normDim, cx, cz)
		}
		if hasBookshelf {
			s.HydrateChunkChiseledBookshelves(normDim, cx, cz)
		}
		if hasLectern {
			s.HydrateChunkLecterns(normDim, cx, cz)
		}
		if hasBeehive {
			s.HydrateChunkNaturalBeehives(normDim, cx, cz, nil)
		}
		if hasTrialOrVault {
			s.HydrateChunkTrialSpawnersAndVaults(normDim, cx, cz)
		}
		if hasMobSpawner {
			s.hydrateChunkMobSpawners(normDim, sbes)
		}
	}

	// 3. Rehydrate persisted chunk entities from Anvil (e.g. after LRU eviction
	//    and reload). Runs before structure entity spawning so persisted entities
	//    keep their exact UUID/state without duplicating structure mobs.
	s.RehydrateEvictedChunkEntities(normDim, cx, cz)

	// 4. Spawn chunk StructureEntities() once per chunk.
	var structEnts []world.StructureEntity
	if chunk != nil {
		structEnts = chunk.StructureEntities()
	} else if cache != nil {
		structEnts = cache.LoadedChunkStructureEntities(cx, cz)
	}
	s.spawnChunkStructureEntities(normDim, cache, structEnts)

	return true
}

func (s *Server) hydrateChunkMobSpawners(normDim string, sbes []world.StructureBlockEntity) int {
	if s == nil || len(sbes) == 0 {
		return 0
	}
	count := 0
	st := s.mobSpawnerStore()
	for _, sbe := range sbes {
		beID := canonicalResourceName(sbe.ID)
		if beID != "minecraft:mob_spawner" && beID != "minecraft:spawner" {
			continue
		}
		key := hopperBlockKey{dim: normDim, x: sbe.X, y: sbe.Y, z: sbe.Z}
		st.mu.Lock()
		_, alreadyTracked := st.spawners[key]
		st.mu.Unlock()
		if alreadyTracked {
			continue
		}
		if be, ok := s.EnsureMobSpawnerAt(normDim, sbe.X, sbe.Y, sbe.Z); ok && be != nil {
			if sbe.SpawnerEntityID != "" {
				wantEnt := canonicalResourceName(sbe.SpawnerEntityID)
				if canonicalResourceName(be.EntityID) != wantEnt {
					be.EntityID = wantEnt
					be.SpawnPotentials = []world.MobSpawnerPotential{{Weight: 1, EntityID: wantEnt}}
					s.SetMobSpawnerAt(normDim, sbe.X, sbe.Y, sbe.Z, *be)
				}
			}
			count++
		}
	}
	return count
}

func (s *Server) spawnChunkStructureEntities(normDim string, cache *world.Cache, ents []world.StructureEntity) int {
	if s == nil || s.entities == nil || len(ents) == 0 {
		return 0
	}
	spawned := 0
	for _, se := range ents {
		entType := canonicalResourceName(se.ID)
		if entType == "" || entType == EntityTypeEndCrystal {
			// End spike crystals are managed by dragon_crystals.go.
			continue
		}
		if s.hasNearbyEntityOfType(normDim, entType, se.X, se.Y, se.Z, 1.5) {
			continue
		}

		switch {
		case entType == EntityTypeItemFrame || entType == EntityTypeGlowItemFrame:
			if id := s.spawnStructureItemFrame(normDim, cache, se, entType == EntityTypeGlowItemFrame); id > 0 {
				spawned++
			}
		case isStructureVehicleType(entType):
			if id := s.spawnStructureVehicle(normDim, entType, se); id > 0 {
				spawned++
			}
		case entType == MobTypeElderGuardian || entType == MobTypeShulker:
			if id, err := s.SpawnStructureEntity(normDim, se); err == nil && id > 0 {
				if se.PersistenceRequired {
					s.SetMobPersistenceRequired2612(id, true)
				}
				spawned++
			}
		case entType == MobTypeVillager:
			if id, err := s.SpawnVillagerInDimension(normDim, se.X, se.Y, se.Z, "", VillagerProfessionNone, MinVillagerLevel); err == nil && id > 0 {
				if se.PersistenceRequired {
					s.SetMobPersistenceRequired2612(id, true)
				}
				spawned++
			}
		case entType == MobTypeZombieVillager:
			if id, err := s.SpawnZombieVillagerInDimension(normDim, se.X, se.Y, se.Z, VillagerProfessionNone, MinVillagerLevel); err == nil && id > 0 {
				if se.PersistenceRequired {
					s.SetMobPersistenceRequired2612(id, true)
				}
				spawned++
			}
		default:
			if id, err := s.SpawnMobInDimension(normDim, se.X, se.Y, se.Z, entType); err == nil && id > 0 {
				if se.PersistenceRequired {
					s.SetMobPersistenceRequired2612(id, true)
				}
				spawned++
			}
		}
	}
	return spawned
}

func (s *Server) hasNearbyEntityOfType(normDim, entType string, x, y, z, radius float64) bool {
	if s == nil || s.entities == nil {
		return false
	}
	r2 := radius * radius
	for _, e := range s.entities.All() {
		if e.EffectiveDimension() != normDim {
			continue
		}
		if canonicalResourceName(e.TypeName) != entType {
			continue
		}
		dx := e.X - x
		dy := e.Y - y
		dz := e.Z - z
		if dx*dx+dy*dy+dz*dz <= r2 {
			return true
		}
	}
	return false
}

func isStructureVehicleType(entType string) bool {
	return entType == "minecraft:minecart" ||
		strings.HasSuffix(entType, "_minecart") ||
		strings.HasSuffix(entType, "_boat") ||
		strings.HasSuffix(entType, "_raft")
}

func (s *Server) spawnStructureItemFrame(normDim string, cache *world.Cache, se world.StructureEntity, glow bool) int32 {
	bx, by, bz := se.BlockX, se.BlockY, se.BlockZ
	if bx == 0 && by == 0 && bz == 0 && (se.X != 0 || se.Y != 0 || se.Z != 0) {
		bx = int(math.Floor(se.X))
		by = int(math.Floor(se.Y))
		bz = int(math.Floor(se.Z))
	}
	dir := resolveStructureItemFrameDirection(cache, bx, by, bz, se.Rotation)
	id, err := s.SpawnItemFrame(normDim, bx, by, bz, dir, glow)
	if err != nil || id <= 0 {
		return 0
	}
	if se.Item != "" {
		itemStack := world.NewNamedItemStack(canonicalResourceName(se.Item), 1)
		if !itemStack.IsEmpty() {
			dt := s.decorationTracker()
			dt.mu.Lock()
			if st := dt.itemFrames[id]; st != nil {
				st.Item = itemStack
			}
			dt.mu.Unlock()
			if ent := s.entities.Get(id); ent != nil {
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
					s.DecorationEntityDataPacket(id))
			}
		}
	}
	return id
}

func resolveStructureItemFrameDirection(cache *world.Cache, bx, by, bz, rotation int) int {
	// Default horizontal facing derived from structure piece rotation (0..3).
	var preferred int
	switch ((rotation % 4) + 4) % 4 {
	case 0:
		preferred = DirectionSouth
	case 1:
		preferred = DirectionWest
	case 2:
		preferred = DirectionNorth
	default:
		preferred = DirectionEast
	}
	if cache == nil {
		return preferred
	}
	// Prefer a direction whose backing block is solid so the frame hangs cleanly on its wall.
	candidates := [6]int{preferred, DirectionSouth, DirectionNorth, DirectionEast, DirectionWest, DirectionUp}
	for _, dir := range candidates {
		dx, dy, dz := DirectionOffset(dir)
		supY := by - dy
		if supY < world.MinY || supY >= world.MinY+world.WorldHeight {
			continue
		}
		supState := cache.GetBlock(bx-dx, supY, bz-dz)
		if supState != world.StateAir && len(world.BlockCollisionBoxesAt(bx-dx, supY, bz-dz, supState)) > 0 {
			return dir
		}
	}
	return preferred
}

func (s *Server) spawnStructureVehicle(normDim, entType string, se world.StructureEntity) int32 {
	yaw := float32(((se.Rotation%4)+4)%4) * 90.0
	id, _ := s.SpawnVehicle(normDim, entType, se.X, se.Y, se.Z, yaw)
	if id <= 0 {
		return 0
	}
	slotCount := s.VehicleContainerSlotCount(id)
	if slotCount > 0 && len(se.Items) > 0 {
		used := make([]bool, slotCount)
		for _, it := range se.Items {
			if it.ItemID == "" || it.Count <= 0 {
				continue
			}
			slot := it.Slot
			if slot < 0 || slot >= slotCount || used[slot] {
				slot = -1
				for i := 0; i < slotCount; i++ {
					if !used[i] {
						slot = i
						break
					}
				}
			}
			if slot < 0 {
				break
			}
			stack := world.NewNamedItemStack(canonicalResourceName(it.ItemID), int32(it.Count))
			if !stack.IsEmpty() {
				s.SetVehicleContainerSlot(id, slot, stack)
				used[slot] = true
			}
		}
	}
	return id
}

// ============================================================================
// Entity Spawn Visibility Helpers (AddEntity Data, Metadata, and Equipment)
// ============================================================================

// EntityAddData returns the protocol 775 ClientboundAddEntityPacket `data`
// VarInt field for entity e:
//   - Decoration entities (item_frame, glow_item_frame, painting): facing direction (0..5)
//   - Fishing bobber: owner player entity ID
//   - Falling block: numeric block state ID
//   - Projectiles (arrows, tridents, fireworks, wind charges, fireballs, wither skulls,
//     dragon fireballs, shulker bullets, llama spit): shooter/owner entity ID
//   - Warden: 1 when emerging, 0 otherwise
func (s *Server) EntityAddData(e *world.Entity) int32 {
	if s == nil || e == nil {
		return 0
	}
	norm := canonicalResourceName(e.TypeName)
	switch norm {
	case EntityTypeItemFrame, EntityTypeGlowItemFrame:
		if st, ok := s.ItemFrameState(e.ID); ok {
			return int32(st.Direction)
		}
	case EntityTypePainting:
		dt := s.decorationTracker()
		dt.mu.RLock()
		st := dt.paintings[e.ID]
		var dir int32
		if st != nil {
			dir = int32(st.Direction)
		}
		dt.mu.RUnlock()
		return dir
	case EntityTypeFishingBobber:
		ft := s.fishingTracker()
		ft.mu.Lock()
		st := ft.byEntity[e.ID]
		var owner int32
		if st != nil {
			owner = st.OwnerEntityID
		}
		ft.mu.Unlock()
		return owner
	case world.FallingEntityTypeName:
		if cache := s.DimensionChunks(e.EffectiveDimension()); cache != nil {
			cp := e.ChunkPos()
			bestDistSq := 4.0
			var bestState int32
			for _, fb := range cache.ExportChunkFallingBlocks(cp.X, cp.Z) {
				dx := fb.X - e.X
				dy := fb.Y - e.Y
				dz := fb.Z - e.Z
				d2 := dx*dx + dy*dy + dz*dz
				if d2 <= bestDistSq {
					bestDistSq = d2
					bestState = int32(fb.BlockState)
				}
			}
			if bestState != 0 {
				return bestState
			}
		}
		// Fallback: allow tests or callers that store the block state in Age/Item if set.
		if e.Age > 0 {
			return int32(e.Age)
		}
	case "minecraft:arrow", "minecraft:spectral_arrow":
		mgr := s.rangedManager()
		mgr.mu.Lock()
		st := mgr.arrows[e.ID]
		var owner int32
		if st != nil {
			owner = st.OwnerID
		}
		mgr.mu.Unlock()
		return owner
	case "minecraft:trident":
		mgr := s.rangedManager()
		mgr.mu.Lock()
		st := mgr.tridents[e.ID]
		var owner int32
		if st != nil && st.Owner != nil {
			owner = st.Owner.EntityID
		}
		mgr.mu.Unlock()
		return owner
	case EntityTypeFireworkRocket:
		if mgr := s.peekFireworkManager(); mgr != nil {
			mgr.mu.Lock()
			st := mgr.rockets[e.ID]
			var shooter int32
			if st != nil {
				shooter = st.ShooterEntityID
			}
			mgr.mu.Unlock()
			return shooter
		}
	case "minecraft:wind_charge", "minecraft:breeze_wind_charge":
		if st, ok := s.GetWindChargeState(e.ID); ok {
			return st.ShooterEntityID
		}
	case EntityTypeFireball, EntityTypeSmallFireball:
		if st, ok := s.GetFireballProjectileState(e.ID); ok {
			return st.ShooterID
		}
	case "minecraft:wither_skull":
		mgr := s.witherManager()
		mgr.mu.RLock()
		st := mgr.skulls[e.ID]
		var owner int32
		if st != nil {
			owner = st.OwnerEntityID
		}
		mgr.mu.RUnlock()
		return owner
	case "minecraft:dragon_fireball":
		mgr := s.dragonManager()
		mgr.mu.RLock()
		st := mgr.fireballs[e.ID]
		var owner int32
		if st != nil {
			owner = st.OwnerEntityID
		}
		mgr.mu.RUnlock()
		return owner
	case "minecraft:shulker_bullet":
		sm := s.shulkerMgr()
		sm.mu.RLock()
		st := sm.bullets[e.ID]
		var shooter int32
		if st != nil {
			shooter = st.ShooterID
		}
		sm.mu.RUnlock()
		return shooter
	case "minecraft:llama_spit":
		mgr := s.equineManager()
		mgr.mu.RLock()
		st := mgr.spits[e.ID]
		var shooter int32
		if st != nil {
			shooter = st.ShooterEntityID
		}
		mgr.mu.RUnlock()
		return shooter
	case MobTypeWarden:
		if st, ok := s.GetWardenState(e.ID); ok && st.Pose == PoseEmerging {
			return 1
		}
	}
	return 0
}

// EncodeEntityBaseMetadataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// containing base Entity shared flags (index 0: on-fire, invisible, glowing)
// and/or CustomName (index 2: OptionalComponent) + CustomNameVisible (index 3: bool).
// Returns nil if flags == 0 and customName == "".
func EncodeEntityBaseMetadataPacket(entityID int32, flags byte, customName string, customNameVisible bool) []byte {
	if flags == 0 && customName == "" {
		return nil
	}
	w := protocol.NewWriter(32 + len(customName))
	w.VarInt(entityID)
	if flags != 0 {
		w.Byte(EntityDataSharedFlagsID)
		w.VarInt(EntityDataSerializerByte)
		w.Byte(flags)
	}
	if customName != "" {
		w.Byte(EntityDataCustomNameID)
		w.VarInt(EntityDataSerializerOptComp)
		w.Bool(true)
		w.Raw(TextComponent(customName).MarshalNBT())

		w.Byte(EntityDataCustomNameVisibleID)
		w.VarInt(EntityDataSerializerBool)
		w.Bool(customNameVisible)
	}
	w.Byte(0xFF)
	return w.Bytes()
}

// EncodeLivingHealthDataPacket encodes LivingEntity.DATA_HEALTH_ID (index 9, FLOAT)
// in a ClientboundSetEntityDataPacket (0x63), used e.g. for Iron Golem crackiness.
func EncodeLivingHealthDataPacket(entityID int32, health float32) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataLivingHealthID)
	w.VarInt(EntityDataSerializerFloat)
	w.Float32(health)
	w.Byte(0xFF)
	return w.Bytes()
}

// EntityBaseMetadataPacket builds the initial base Entity metadata packet
// (shared flags: burning/invisible/glowing, plus custom name) for e if any
// non-default base flag or custom name is present.
func (s *Server) EntityBaseMetadataPacket(e *world.Entity) []byte {
	if s == nil || e == nil || e.ID <= 0 {
		return nil
	}
	norm := canonicalResourceName(e.TypeName)
	if norm == "minecraft:player" || IsDecorationEntity(norm) {
		return nil
	}
	var flags byte
	if s.IsEntityOnFire(e.ID) {
		flags |= EntitySharedFlagOnFire
	}
	if s.HasEntityEffect(e.ID, EffectInvisibility) {
		flags |= EntitySharedFlagInvisible
	}
	if s.HasEntityEffect(e.ID, EffectGlowing) {
		flags |= EntitySharedFlagGlowing
	}
	customName := s.GetMobCustomName2612(e.ID)
	if flags == 0 && customName == "" {
		return nil
	}
	return EncodeEntityBaseMetadataPacket(e.ID, flags, customName, customName != "")
}

// EntitySpawnMetadataPackets builds all initial ClientboundSetEntityDataPacket
// payloads required for entity e when it enters a client's visibility range.
// This covers base Entity flags/custom name, baby flags, and species-specific
// variants/states (sheep wool, wolf/cat/horse/llama/frog/axolotl/fox/rabbit/
// parrot/panda/tropical_fish/mooshroom, slime/magma_cube/phantom sizes,
// charged creepers, blazes on fire, shulker colors, iron golem crackiness, etc.).
func (s *Server) EntitySpawnMetadataPackets(e *world.Entity) [][]byte {
	if s == nil || e == nil || e.ID <= 0 {
		return nil
	}
	norm := canonicalResourceName(e.TypeName)
	if norm == "minecraft:player" || e.IsItem() || e.IsExperienceOrb() ||
		IsDecorationEntity(norm) || e.IsVehicle() ||
		norm == EntityTypeFishingBobber || norm == EntityTypeFireworkRocket {
		return nil
	}

	var pkts [][]byte
	appendIf := func(pkt []byte) {
		if len(pkt) > 0 {
			pkts = append(pkts, pkt)
		}
	}

	// 1. Base entity flags (burning, invisible, glowing) and custom name.
	appendIf(s.EntityBaseMetadataPacket(e))

	id := e.ID
	isBaby := s.IsMobBaby(id)
	babyEncoded := false

	// 2. Species-specific metadata.
	switch norm {
	case MobTypeSheep:
		appendIf(EncodeSheepWoolDataPacket(id, s.SheepColor(id), s.IsSheepSheared(id)))

	case MobTypeWolf:
		if pkt := s.TamedMobEntityDataPacket(id, norm); len(pkt) > 0 {
			appendIf(pkt)
		}
		variant := s.WolfVariant(id)
		soundVar := s.WolfSoundVariant(id)
		if variant != "" || soundVar != "" {
			appendIf(EncodeWolfVariantAndSoundDataPacket2612(id, variant, soundVar))
		}

	case MobTypeCat:
		tst, _ := s.GetTamedMobState(id)
		cdet, hasDet := s.GetCatDetailState(id)
		variant := s.CatVariant(id)
		soundVar := s.CatSoundVariant(id)
		var lying, relaxed bool
		if hasDet {
			lying = cdet.Lying
			relaxed = cdet.Relaxed
		}
		appendIf(EncodeCatFullEntityDataPacket2612(
			id, tst.Tamed, tst.Sitting, tst.OwnerUUID,
			variant, lying, relaxed, tst.CollarColor, soundVar,
		))

	case MobTypeParrot:
		tst, _ := s.GetTamedMobState(id)
		appendIf(EncodeParrotVariantDataPacket(id, tst.Tamed, tst.Sitting, s.ParrotVariant(id)))

	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse, MobTypeLlama, MobTypeTraderLlama:
		appendIf(s.EquineOrLlamaEntityDataPacket(id, norm))

	case MobTypeFrog:
		if st, ok := s.GetFrogState(id); ok {
			appendIf(EncodeFrogEntityDataPacket(id, st.Pose, st.Variant, st.TongueTargetID))
		}

	case MobTypeAxolotl:
		if st, ok := s.GetAxolotlState(id); ok {
			appendIf(EncodeAxolotlEntityDataPacket(id, st.Variant, st.PlayingDead, st.FromBucket))
		}

	case MobTypeFox:
		if st, ok := s.GetFoxState(id); ok {
			appendIf(EncodeFoxFullEntityDataPacket2612(id, st.Variant, st.Flags, st.TrustedUUIDs))
		}

	case MobTypeRabbit:
		if st, ok := s.GetRabbitState(id); ok {
			appendIf(EncodeRabbitEntityDataPacket(id, isBaby, st.Variant))
			babyEncoded = true
		}

	case MobTypePanda:
		if st, ok := s.GetPandaState(id); ok {
			appendIf(EncodePandaEntityDataPacket(id, st.MainGene, st.HiddenGene, st.Flags, st.EatCounter, st.SneezeCounter, st.UnhappyCounter))
		}

	case MobTypeOcelot:
		if st, ok := s.GetOcelotState(id); ok {
			appendIf(EncodeOcelotEntityDataPacket(id, st.Trusting))
		}

	case MobTypeTropicalFish:
		mgr := s.aquaticManager()
		mgr.mu.RLock()
		st := mgr.fish[id]
		var fromBucket bool
		var packed int32
		hasFish := st != nil
		if st != nil {
			fromBucket = st.FromBucket
			packed = st.TropicalVariant
		}
		mgr.mu.RUnlock()
		if hasFish {
			appendIf(EncodeTropicalFishDataPacket(id, fromBucket, packed))
		}

	case MobTypeSalmon:
		mgr := s.aquaticManager()
		mgr.mu.RLock()
		st := mgr.fish[id]
		var fromBucket bool
		var sizeName string
		hasFish := st != nil
		if st != nil {
			fromBucket = st.FromBucket
			sizeName = st.SalmonSize
		}
		mgr.mu.RUnlock()
		if hasFish {
			var vID int32 = SalmonVariantMediumID
			switch sizeName {
			case SalmonVariantSmall:
				vID = SalmonVariantSmallID
			case SalmonVariantLarge:
				vID = SalmonVariantLargeID
			}
			appendIf(EncodeSalmonDataPacket(id, fromBucket, vID))
		}

	case MobTypePufferfish:
		mgr := s.aquaticManager()
		mgr.mu.RLock()
		st := mgr.fish[id]
		var fromBucket bool
		var puff int32
		hasFish := st != nil
		if st != nil {
			fromBucket = st.FromBucket
			puff = st.PuffState
		}
		mgr.mu.RUnlock()
		if hasFish {
			appendIf(EncodePufferfishDataPacket(id, fromBucket, puff))
		}

	case MobTypeGlowSquid:
		mgr := s.aquaticManager()
		mgr.mu.RLock()
		st := mgr.squids[id]
		var dark int32
		hasSq := st != nil
		if st != nil {
			dark = st.DarkTicksRemaining
		}
		mgr.mu.RUnlock()
		if hasSq && dark > 0 {
			appendIf(EncodeGlowSquidDataPacket(id, dark))
		}

	case MobTypeGuardian, MobTypeElderGuardian:
		mgr := s.aquaticManager()
		mgr.mu.RLock()
		st := mgr.guardians[id]
		var moving bool
		var target int32
		hasG := st != nil
		if st != nil {
			moving = st.Moving
			target = st.AttackTargetID
		}
		mgr.mu.RUnlock()
		if hasG {
			appendIf(EncodeGuardianDataPacket(id, moving, target))
		}

	case MobTypeMooshroom:
		appendIf(EncodeMooshroomEntityDataPacket(id, isBaby, s.MooshroomVariant(id)))
		babyEncoded = true

	case MobTypeSlime, MobTypeMagmaCube:
		sz := s.SlimeSize(id)
		if sz > 0 {
			appendIf(EncodeSlimeSizeDataPacket(id, int32(sz)))
		}

	case MobTypePhantom:
		if st, ok := s.GetPhantomState(id); ok {
			appendIf(EncodePhantomSizeDataPacket(id, st.Size))
		}

	case MobTypeCreeper:
		tr := s.entityTracker()
		tr.mu.Lock()
		mem := tr.mobStates[id]
		var swellDir int32 = -1
		var ignited bool
		if mem != nil {
			if mem.creeperSwellDir != 0 {
				swellDir = int32(mem.creeperSwellDir)
			}
			ignited = mem.creeperIgnited
		}
		tr.mu.Unlock()
		charged := s.IsCreeperCharged(id)
		if charged || ignited || swellDir > 0 {
			appendIf(EncodeCreeperEntityDataPacket(id, swellDir, charged, ignited))
		}

	case MobTypeBlaze:
		if s.IsBlazeOnFire(id) {
			appendIf(EncodeBlazeEntityDataPacket(id, true))
		}

	case MobTypeShulker:
		if st, ok := s.GetShulkerState(id); ok {
			appendIf(EncodeShulkerEntityDataPacket(id, st.AttachFace, st.Peek, st.Color))
		}

	case MobTypeIronGolem:
		appendIf(EncodeIronGolemDataPacket(id, s.IsIronGolemPlayerCreated(id)))
		// Emit LivingEntity health so client immediately renders Iron Golem crackiness
		// (cracks appear at <75%, <50%, and <25% of 100 HP).
		if hp := s.MobHealth(id); hp > 0 {
			appendIf(EncodeLivingHealthDataPacket(id, hp))
		}

	case MobTypeSnowGolem:
		hasPumpkin := true
		if st, ok := s.getSnowGolemStateSnapshot(id); ok {
			hasPumpkin = st.HasPumpkin
		}
		if !hasPumpkin {
			appendIf(EncodeSnowGolemDataPacket(id, false))
		}

	case MobTypeCopperGolem:
		if st, ok := s.GetCopperGolemState(id); ok {
			var behState int32
			if extra, hasExtra := s.getCopperGolemExtraSnapshot(id); hasExtra {
				behState = extra.BehaviorState
			}
			appendIf(EncodeCopperGolemEntityDataPacket2612(id, st.OxidationStage, behState))
		}

	case MobTypePiglin:
		if st, ok := s.GetPiglinState(id); ok {
			appendIf(EncodePiglinEntityDataPacket(id, st.ImmuneToZombification, st.Baby || isBaby, st.ChargingCrossbow, st.Dancing))
			babyEncoded = true
		}

	case MobTypePiglinBrute:
		if st, ok := s.GetPiglinState(id); ok {
			appendIf(EncodePiglinBruteEntityDataPacket(id, st.ImmuneToZombification))
		}

	case MobTypeHoglin:
		if st, ok := s.GetHoglinState(id); ok {
			appendIf(EncodeHoglinEntityDataPacket(id, st.ImmuneToZombification))
		}

	case MobTypeZoglin:
		if st, ok := s.GetHoglinState(id); ok && (st.Baby || isBaby) {
			appendIf(EncodeZoglinEntityDataPacket(id, true))
			babyEncoded = true
		}

	case MobTypeStrider:
		if st, ok := s.GetStriderState(id); ok {
			appendIf(EncodeStriderEntityDataPacket(id, st.BoostTicks, st.Shivering, st.Saddled))
		}

	case MobTypeBee:
		appendIf(s.BeeEntityDataPacket(id))
		babyEncoded = true

	case MobTypeGoat:
		if st, ok := s.GetGoatState(id); ok {
			appendIf(EncodeGoatEntityDataPacket(id, st.Pose, st.IsScreaming, st.HasLeftHorn, st.HasRightHorn))
		}

	case MobTypeCamel:
		if st, ok := s.GetCamelState(id); ok {
			appendIf(EncodeCamelEntityDataPacket(id, st.Saddled, st.Sitting, st.Dashing, st.LastPoseChangeTick))
		}

	case MobTypeBreeze:
		if st, ok := s.GetBreezeState(id); ok {
			appendIf(EncodeBreezePoseDataPacket(id, st.Pose))
		}

	case MobTypeBogged:
		if s.IsBoggedSheared(id) {
			appendIf(EncodeBoggedShearedDataPacket(id, true))
		}

	case MobTypeEnderman:
		if st, ok := s.GetEndermanState(id); ok && (st.CarriedBlockState != 0 || st.Creepy || st.StaredAt) {
			appendIf(EncodeEndermanEntityDataPacket(id, st.CarriedBlockState, st.Creepy, st.StaredAt))
		}

	case MobTypeCreaking:
		if st, ok := s.GetCreakingState(id); ok {
			appendIf(EncodeCreakingEntityDataPacket(id, st.CanMove, st.IsActive, st.IsTearingDown, st.IsHeartBound, st.HeartX, st.HeartY, st.HeartZ))
		}

	case MobTypeAllay:
		if st, ok := s.GetAllayState(id); ok {
			appendIf(EncodeAllayEntityDataPacket(id, st.Dancing, st.CanDuplicate))
		}

	case MobTypeBat:
		if st, ok := s.GetBatState(id); ok {
			appendIf(EncodeBatFlagsDataPacket(id, st.Resting))
		}
	}

	// 3. Emit AgeableMob DATA_BABY_ID for any baby mob whose species encoder didn't already include it.
	if isBaby && !babyEncoded {
		appendIf(EncodeAgeableMobDataPacket(id, true))
	}

	return pkts
}

func (s *Server) getSnowGolemStateSnapshot(entityID int32) (SnowGolemRuntimeState, bool) {
	if s == nil {
		return SnowGolemRuntimeState{}, false
	}
	v, ok := serverBatNautilusTrackers.Load(s)
	if !ok {
		return SnowGolemRuntimeState{}, false
	}
	tr := v.(*batNautilusGolemTracker)
	tr.mu.RLock()
	st := tr.snowGolems[entityID]
	var out SnowGolemRuntimeState
	found := st != nil
	if found {
		out = *st
	}
	tr.mu.RUnlock()
	return out, found
}

func (s *Server) getCopperGolemExtraSnapshot(entityID int32) (CopperGolemExtraState, bool) {
	if s == nil {
		return CopperGolemExtraState{}, false
	}
	v, ok := serverBatNautilusTrackers.Load(s)
	if !ok {
		return CopperGolemExtraState{}, false
	}
	tr := v.(*batNautilusGolemTracker)
	tr.mu.RLock()
	st := tr.copperExtra[entityID]
	var out CopperGolemExtraState
	found := st != nil
	if found {
		out = *st
	}
	tr.mu.RUnlock()
	return out, found
}

// EntitySpawnEquipmentPackets builds all initial ClientboundSetEquipmentPacket
// payloads required for entity e when it enters a client's visibility range
// (main hand, off hand, armor slots, equine body armor/carpet, wolf armor,
// allay held item). Returns nil when the entity has no equipped items.
func (s *Server) EntitySpawnEquipmentPackets(e *world.Entity) [][]byte {
	if s == nil || e == nil || e.ID <= 0 {
		return nil
	}
	norm := canonicalResourceName(e.TypeName)
	if norm == "minecraft:player" || e.IsItem() || e.IsExperienceOrb() ||
		IsDecorationEntity(norm) || e.IsVehicle() ||
		norm == EntityTypeFishingBobber || norm == EntityTypeFireworkRocket {
		return nil
	}
	// Raider equipment for illagers/vex is handled by RaiderEquipmentPacket in play_entities.go
	// (Witch still falls through so any held potion in mobEquipment is synced on spawn).
	switch norm {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner, MobTypeVex:
		return nil
	}

	id := e.ID
	var pkts [][]byte

	// Merge standard 6-slot equipment (MainHand=0, OffHand=1, Feet=2, Legs=3, Chest=4, Head=5).
	var eq [EquipmentSlotCount]world.ItemStack
	hasAny := false

	// 1. Generic mob equipment (dispenser armor/weapons, natural spawn equipment, pillagers, etc.).
	if v, ok := serverDispensers.Load(s); ok {
		ds := v.(*serverDispenserState)
		ds.mu.Lock()
		if stored, exists := ds.mobEquipment[id]; exists {
			for i := 0; i < EquipmentSlotCount; i++ {
				if !stored[i].IsEmpty() {
					eq[i] = stored[i]
					hasAny = true
				}
			}
		}
		ds.mu.Unlock()
	}

	// 2. Undead gear (skeleton bow, stray bow, bogged bow, drowned trident/nautilus/fishing rod,
	//    wither skeleton stone sword, zombie armor/tools).
	if ust, ok := s.GetUndeadState(id); ok {
		mergeSlot := func(slot int, st world.ItemStack) {
			if eq[slot].IsEmpty() && !st.IsEmpty() {
				eq[slot] = st
				hasAny = true
			}
		}
		mergeSlot(EquipmentSlotMainHand, ust.MainHand)
		mergeSlot(EquipmentSlotOffHand, ust.OffHand)
		mergeSlot(EquipmentSlotFeet, ust.Feet)
		mergeSlot(EquipmentSlotLegs, ust.Legs)
		mergeSlot(EquipmentSlotChest, ust.Chest)
		mergeSlot(EquipmentSlotHead, ust.Head)
	}

	// 3. Piglin / Piglin Brute / Zombified Piglin gear.
	switch norm {
	case MobTypePiglin, MobTypePiglinBrute:
		if pst, ok := s.GetPiglinState(id); ok {
			if eq[EquipmentSlotMainHand].IsEmpty() && !pst.MainHandItem.IsEmpty() {
				eq[EquipmentSlotMainHand] = pst.MainHandItem
				hasAny = true
			}
			if eq[EquipmentSlotOffHand].IsEmpty() && !pst.OffHandItem.IsEmpty() {
				eq[EquipmentSlotOffHand] = pst.OffHandItem
				hasAny = true
			}
		}
	case MobTypeZombifiedPiglin:
		if zst, ok := s.GetZombifiedPiglinState(id); ok {
			if eq[EquipmentSlotMainHand].IsEmpty() && !zst.MainHandItem.IsEmpty() {
				eq[EquipmentSlotMainHand] = zst.MainHandItem
				hasAny = true
			}
		}
	case MobTypeAllay:
		if ast, ok := s.GetAllayState(id); ok && !ast.HeldItem.IsEmpty() {
			if eq[EquipmentSlotMainHand].IsEmpty() {
				eq[EquipmentSlotMainHand] = ast.HeldItem
				hasAny = true
			}
		}
	case MobTypeFox:
		if fst, ok := s.GetFoxState(id); ok && !fst.HeldItem.IsEmpty() {
			if eq[EquipmentSlotMainHand].IsEmpty() {
				eq[EquipmentSlotMainHand] = fst.HeldItem
				hasAny = true
			}
		}
	}

	if hasAny {
		pkts = append(pkts, EncodeArmorStandEquipmentPacket(id, eq))
	}

	// 4. Body slot (slot 6): horse armor, llama carpet, wolf armor.
	if bodyPkt := s.EquineBodyEquipmentPacket(id); len(bodyPkt) > 0 {
		pkts = append(pkts, bodyPkt)
	} else if norm == MobTypeWolf {
		if wdet, ok := s.GetWolfDetailState(id); ok && wdet.HasArmor && !wdet.ArmorStack.IsEmpty() {
			pkts = append(pkts, EncodeBodyEquipmentPacket(id, wdet.ArmorStack))
		}
	}

	return pkts
}
