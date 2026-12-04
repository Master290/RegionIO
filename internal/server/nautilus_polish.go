package server

import (
	"errors"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- 3. Nautilus (`minecraft:nautilus`) & Zombie Nautilus (`minecraft:zombie_nautilus`) Implementation ---

// IsNautilusMobType reports whether typeName is `minecraft:nautilus` or `minecraft:zombie_nautilus`.
func IsNautilusMobType(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeNautilus, MobTypeZombieNautilus:
		return true
	default:
		return false
	}
}

// IsNautilusTamingItem2612 reports whether itemName is in `#minecraft:nautilus_taming_items`
// (`minecraft:pufferfish` or `minecraft:pufferfish_bucket`, verified from 26.1.2.jar).
func IsNautilusTamingItem2612(itemName string) bool {
	switch canonicalResourceName(itemName) {
	case "minecraft:pufferfish", "minecraft:pufferfish_bucket":
		return true
	default:
		return false
	}
}

// IsNautilusBucketFood2612 reports whether itemName is in `#minecraft:nautilus_bucket_food`
// (`pufferfish_bucket`, `cod_bucket`, `salmon_bucket`, `tropical_fish_bucket`, verified from 26.1.2.jar).
// Feeding any bucket food to a Nautilus or Zombie Nautilus returns `minecraft:water_bucket`!
func IsNautilusBucketFood2612(itemName string) bool {
	switch canonicalResourceName(itemName) {
	case "minecraft:pufferfish_bucket",
		"minecraft:cod_bucket",
		"minecraft:salmon_bucket",
		"minecraft:tropical_fish_bucket":
		return true
	default:
		return false
	}
}

// IsNautilusFoodItem2612 reports whether itemName is in `#minecraft:nautilus_food`
// (`#minecraft:fishes` + `#minecraft:nautilus_bucket_food`, verified from 26.1.2.jar).
func IsNautilusFoodItem2612(itemName string) bool {
	if IsNautilusBucketFood2612(itemName) {
		return true
	}
	switch canonicalResourceName(itemName) {
	case "minecraft:cod",
		"minecraft:cooked_cod",
		"minecraft:salmon",
		"minecraft:cooked_salmon",
		"minecraft:tropical_fish",
		"minecraft:pufferfish":
		return true
	default:
		return false
	}
}

// IsNautilusArmorItem2612 reports whether itemName is a 26.1.2 Nautilus body armor item
// and returns its armor defense and toughness values.
func IsNautilusArmorItem2612(itemName string) (defense, toughness float32, ok bool) {
	switch canonicalResourceName(itemName) {
	case "minecraft:copper_nautilus_armor":
		return 4.0, 0.0, true
	case "minecraft:golden_nautilus_armor":
		return 7.0, 0.0, true
	case "minecraft:iron_nautilus_armor":
		return 5.0, 0.0, true
	case "minecraft:diamond_nautilus_armor":
		return 11.0, 2.0, true
	case "minecraft:netherite_nautilus_armor":
		return 13.0, 3.0, true
	default:
		return 0, 0, false
	}
}

// CanNautilusBeAffectedByEffect2612 implements `AbstractNautilus.canBeAffected`:
// both `minecraft:nautilus` and `minecraft:zombie_nautilus` are immune to `minecraft:poison`.
func CanNautilusBeAffectedByEffect2612(effectID string) bool {
	return canonicalEffectID(effectID) != EffectPoison
}

// SelectZombieNautilusVariantForBiome returns `ZombieNautilusVariantWarm` (1) for
// warm/lukewarm ocean biomes (`#minecraft:spawns_warm_variant_zombie_nautilus`)
// and `ZombieNautilusVariantTemperate` (0) otherwise.
func SelectZombieNautilusVariantForBiome(biomeName string) int32 {
	b := strings.ToLower(strings.TrimSpace(biomeName))
	if strings.Contains(b, "warm_ocean") || strings.Contains(b, "lukewarm_ocean") {
		return ZombieNautilusVariantWarm
	}
	return ZombieNautilusVariantTemperate
}

// EncodeNautilusEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// for `minecraft:nautilus`:
//   - index 17 (`TamableAnimal.DATA_FLAGS_ID`, BYTE serializer 0: `0x04` = tamed)
//   - index 18 (`TamableAnimal.DATA_OWNERUUID_ID`, OPTIONAL_LIVING_ENTITY_REFERENCE serializer 14)
//   - index 19 (`AbstractNautilus.DASH`, BOOLEAN serializer 8)
func EncodeNautilusEntityDataPacket(entityID int32, tamed bool, ownerUUID *[16]byte, dashing bool) []byte {
	var flags byte
	if tamed {
		flags |= TamableFlagTamed
	}
	w := protocol.NewWriter(36)
	w.VarInt(entityID)
	w.Byte(EntityDataTamableFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)

	w.Byte(EntityDataTamableOwnerID)
	w.VarInt(EntityDataSerializerOptionalUUID)
	if ownerUUID != nil {
		w.Bool(true)
		w.UUID(*ownerUUID)
	} else {
		w.Bool(false)
	}

	w.Byte(EntityDataNautilusDashID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(dashing)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeNautilusEntityDataPacket decodes a ClientboundSetEntityDataPacket payload
// produced by EncodeNautilusEntityDataPacket.
func DecodeNautilusEntityDataPacket(r *protocol.Reader) (entityID int32, flags byte, ownerUUID *[16]byte, dashing bool, err error) {
	if r == nil {
		return 0, 0, nil, false, errors.New("nil reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, nil, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, nil, false, err
		}
		if idx == 0xFF {
			return entityID, flags, ownerUUID, dashing, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, nil, false, err
		}
		switch idx {
		case EntityDataTamableFlagsID:
			if ser != EntityDataSerializerByte {
				return 0, 0, nil, false, errors.New("unexpected tamable flags serializer")
			}
			flags, err = r.ReadByte()
			if err != nil {
				return 0, 0, nil, false, err
			}
		case EntityDataTamableOwnerID:
			if ser != EntityDataSerializerOptionalUUID {
				return 0, 0, nil, false, errors.New("unexpected owner uuid serializer")
			}
			present, err := r.Bool()
			if err != nil {
				return 0, 0, nil, false, err
			}
			if present {
				u, err := r.UUID()
				if err != nil {
					return 0, 0, nil, false, err
				}
				ownerUUID = &u
			}
		case EntityDataNautilusDashID:
			if ser != EntityDataSerializerBool {
				return 0, 0, nil, false, errors.New("unexpected nautilus dash serializer")
			}
			dashing, err = r.Bool()
			if err != nil {
				return 0, 0, nil, false, err
			}
		default:
			return 0, 0, nil, false, errors.New("unexpected entity data index in nautilus packet")
		}
	}
}

// EncodeZombieNautilusEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// for `minecraft:zombie_nautilus` (indices 17, 18, 19 from `AbstractNautilus`, plus
// index 20 `DATA_VARIANT_ID` with serializer 32 `ZOMBIE_NAUTILUS_VARIANT`).
func EncodeZombieNautilusEntityDataPacket(entityID int32, tamed bool, ownerUUID *[16]byte, dashing bool, variantID int32) []byte {
	if variantID < ZombieNautilusVariantTemperate || variantID > ZombieNautilusVariantWarm {
		variantID = ZombieNautilusVariantTemperate
	}
	var flags byte
	if tamed {
		flags |= TamableFlagTamed
	}
	w := protocol.NewWriter(40)
	w.VarInt(entityID)
	w.Byte(EntityDataTamableFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)

	w.Byte(EntityDataTamableOwnerID)
	w.VarInt(EntityDataSerializerOptionalUUID)
	if ownerUUID != nil {
		w.Bool(true)
		w.UUID(*ownerUUID)
	} else {
		w.Bool(false)
	}

	w.Byte(EntityDataNautilusDashID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(dashing)

	w.Byte(EntityDataZombieNautilusVariantID)
	w.VarInt(EntityDataSerializerZombieNautilusVar)
	w.VarInt(variantID)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeZombieNautilusEntityDataPacket decodes a ClientboundSetEntityDataPacket payload
// produced by EncodeZombieNautilusEntityDataPacket.
func DecodeZombieNautilusEntityDataPacket(r *protocol.Reader) (entityID int32, flags byte, ownerUUID *[16]byte, dashing bool, variantID int32, err error) {
	if r == nil {
		return 0, 0, nil, false, 0, errors.New("nil reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, nil, false, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, nil, false, 0, err
		}
		if idx == 0xFF {
			return entityID, flags, ownerUUID, dashing, variantID, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, nil, false, 0, err
		}
		switch idx {
		case EntityDataTamableFlagsID:
			if ser != EntityDataSerializerByte {
				return 0, 0, nil, false, 0, errors.New("unexpected tamable flags serializer")
			}
			flags, err = r.ReadByte()
			if err != nil {
				return 0, 0, nil, false, 0, err
			}
		case EntityDataTamableOwnerID:
			if ser != EntityDataSerializerOptionalUUID {
				return 0, 0, nil, false, 0, errors.New("unexpected owner uuid serializer")
			}
			present, err := r.Bool()
			if err != nil {
				return 0, 0, nil, false, 0, err
			}
			if present {
				u, err := r.UUID()
				if err != nil {
					return 0, 0, nil, false, 0, err
				}
				ownerUUID = &u
			}
		case EntityDataNautilusDashID:
			if ser != EntityDataSerializerBool {
				return 0, 0, nil, false, 0, errors.New("unexpected nautilus dash serializer")
			}
			dashing, err = r.Bool()
			if err != nil {
				return 0, 0, nil, false, 0, err
			}
		case EntityDataZombieNautilusVariantID:
			if ser != EntityDataSerializerZombieNautilusVar {
				return 0, 0, nil, false, 0, errors.New("unexpected zombie nautilus variant serializer")
			}
			variantID, err = r.VarInt()
			if err != nil {
				return 0, 0, nil, false, 0, err
			}
		default:
			return 0, 0, nil, false, 0, errors.New("unexpected entity data index in zombie nautilus packet")
		}
	}
}

// SpawnNautilus spawns a `minecraft:nautilus` (entity ID 88, 15.0 HP) at (x, y, z) in dimension.
func (s *Server) SpawnNautilus(dimension string, x, y, z float64, baby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeNautilus)
	if typeID < 0 {
		typeID = EntityTypeNautilusID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeNautilus,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultNautilusMaxHealth
	mem.lastHealth = DefaultNautilusMaxHealth
	tr.mu.Unlock()

	if baby {
		s.SetMobBaby(id, true)
	}

	bt := s.batNautilusTracker()
	bt.mu.Lock()
	bt.nautiluses[id] = &NautilusState{
		EntityID:  id,
		TypeName:  MobTypeNautilus,
		Dimension: normDim,
		Baby:      baby,
		AirSupply: NautilusTotalAirSupplyTick,
	}
	bt.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeNautilusEntityDataPacket(id, false, nil, false))
	}
	return id, nil
}

// SpawnZombieNautilus spawns a `minecraft:zombie_nautilus` (entity ID 152, 15.0 HP) at (x, y, z) in dimension.
// Note: `ZombieNautilus.isBaby()` is always `false` in vanilla 26.1.2.
func (s *Server) SpawnZombieNautilus(dimension string, x, y, z float64, variantID int32) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	if variantID < ZombieNautilusVariantTemperate || variantID > ZombieNautilusVariantWarm {
		variantID = ZombieNautilusVariantTemperate
	}
	typeID := ResolveEntityTypeID(MobTypeZombieNautilus)
	if typeID < 0 {
		typeID = EntityTypeZombieNautilusID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeZombieNautilus,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultZombieNautilusMaxHealth
	mem.lastHealth = DefaultZombieNautilusMaxHealth
	tr.mu.Unlock()

	bt := s.batNautilusTracker()
	bt.mu.Lock()
	bt.nautiluses[id] = &NautilusState{
		EntityID:  id,
		TypeName:  MobTypeZombieNautilus,
		Dimension: normDim,
		Baby:      false,
		VariantID: variantID,
		AirSupply: NautilusTotalAirSupplyTick,
	}
	bt.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeZombieNautilusEntityDataPacket(id, false, nil, false, variantID))
	}
	return id, nil
}

// GetNautilusState returns a snapshot of the NautilusState for entityID.
func (s *Server) GetNautilusState(entityID int32) (NautilusState, bool) {
	if s == nil || entityID <= 0 {
		return NautilusState{}, false
	}
	bt := s.batNautilusTracker()
	bt.mu.RLock()
	defer bt.mu.RUnlock()
	st, ok := bt.nautiluses[entityID]
	if !ok || st == nil {
		return NautilusState{}, false
	}
	return *st, true
}

func (s *Server) broadcastNautilusSyncData(entityID int32, st *NautilusState) {
	if s == nil || s.entities == nil || st == nil {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	var ownerPtr *[16]byte
	if st.HasOwner {
		u := st.OwnerUUID
		ownerPtr = &u
	}
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	if canonicalResourceName(ent.TypeName) == MobTypeZombieNautilus {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeZombieNautilusEntityDataPacket(entityID, st.Tamed, ownerPtr, st.Dashing, st.VariantID))
	} else {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeNautilusEntityDataPacket(entityID, st.Tamed, ownerPtr, st.Dashing))
	}
}
