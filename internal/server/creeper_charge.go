package server

import (
	"errors"
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 4. CHARGED CREEPER (LIGHTNING STRIKE, DATA_IS_POWERED, IGNITION, SKULL DROPS)
// ============================================================================

// EncodeCreeperEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating Creeper.DATA_SWELL_DIR (index 17, INT), DATA_IS_POWERED (index 18,
// BOOLEAN), and DATA_IS_IGNITED (index 19, BOOLEAN).
func EncodeCreeperEntityDataPacket(entityID, swellDir int32, powered, ignited bool) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataCreeperSwellDirID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(swellDir)
	w.Byte(EntityDataCreeperPoweredID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(powered)
	w.Byte(EntityDataCreeperIgnitedID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(ignited)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeCreeperEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeCreeperEntityDataPacket.
func DecodeCreeperEntityDataPacket(data []byte) (entityID, swellDir int32, powered, ignited bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, false, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, false, false, err
		}
		if idx == 0xFF {
			return entityID, swellDir, powered, ignited, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, false, false, err
		}
		switch idx {
		case EntityDataCreeperSwellDirID:
			if ser != EntityDataSerializerInt {
				return 0, 0, false, false, errors.New("creeper: unexpected swell_dir serializer")
			}
			swellDir, err = r.VarInt()
		case EntityDataCreeperPoweredID:
			if ser != EntityDataSerializerBool {
				return 0, 0, false, false, errors.New("creeper: unexpected is_powered serializer")
			}
			powered, err = r.Bool()
		case EntityDataCreeperIgnitedID:
			if ser != EntityDataSerializerBool {
				return 0, 0, false, false, errors.New("creeper: unexpected is_ignited serializer")
			}
			ignited, err = r.Bool()
		default:
			return 0, 0, false, false, errors.New("creeper: unexpected entity data index")
		}
		if err != nil {
			return 0, 0, false, false, err
		}
	}
}

// OnLightningStrikeCreeper charges the `minecraft:creeper` with entityID when
// struck by lightning, setting `DATA_IS_POWERED = true` (explosion radius 6.0)
// and broadcasting its updated SynchedEntityData packet.
func (s *Server) OnLightningStrikeCreeper(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCreeper {
		return false
	}
	s.SetCreeperCharged(entityID, true)
	return true
}

// ChargeCreepersNearLightning scans within `CreeperLightningStrikeRadius` (4.0
// blocks horizontally, -3..+6 blocks vertically) of a lightning strike at
// (strikeX, strikeY, strikeZ) in dimension and charges all `minecraft:creeper`
// entities found.
func (s *Server) ChargeCreepersNearLightning(dimension string, strikeX, strikeY, strikeZ float64) []int32 {
	if s == nil || s.entities == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	var chargedIDs []int32
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		ent := &allEnts[i]
		if ent.EffectiveDimension() != normDim || canonicalResourceName(ent.TypeName) != MobTypeCreeper {
			continue
		}
		dx := math.Abs(ent.X - strikeX)
		dy := ent.Y - strikeY
		dz := math.Abs(ent.Z - strikeZ)
		if dx <= CreeperLightningStrikeRadius && dz <= CreeperLightningStrikeRadius && dy >= -3.0 && dy <= 6.0 {
			if s.OnLightningStrikeCreeper(ent.ID) {
				chargedIDs = append(chargedIDs, ent.ID)
			}
		}
	}
	return chargedIDs
}

// IgniteCreeper manually ignites a `minecraft:creeper` (e.g. when a player uses
// `minecraft:flint_and_steel` or `minecraft:fire_charge` on it), setting
// `DATA_IS_IGNITED = true` and `DATA_SWELL_DIR = 1` so it swells for 30 ticks
// and explodes even without a nearby target player.
func (s *Server) IgniteCreeper(entityID int32, session *PlayerSession) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCreeper {
		return false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.creeperIgnited = true
	mem.creeperSwellDir = 1
	tr.mu.Unlock()

	powered := s.IsCreeperCharged(entityID)
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeCreeperEntityDataPacket(entityID, 1, powered, true))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.creeper.primed", SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 0.5, 0))
	return true
}

// IsCreeperIgnited reports whether the Creeper with entityID has been manually
// ignited (`DATA_IS_IGNITED == true`).
func (s *Server) IsCreeperIgnited(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	mem := tr.mobStates[entityID]
	return mem != nil && mem.creeperIgnited
}

// CreeperHeadDropForVictim returns the vanilla 26.1.2 mob head item ID dropped
// when a Charged Creeper explosion kills a mob of `victimType` (`zombie`,
// `skeleton`, `wither_skeleton`, `creeper`, `piglin`).
func CreeperHeadDropForVictim(victimType string) (headItemID string, ok bool) {
	switch canonicalResourceName(victimType) {
	case MobTypeZombie:
		return "minecraft:zombie_head", true
	case MobTypeSkeleton:
		return "minecraft:skeleton_skull", true
	case MobTypeWitherSkeleton:
		return "minecraft:wither_skeleton_skull", true
	case MobTypeCreeper:
		return "minecraft:creeper_head", true
	case MobTypePiglin:
		return "minecraft:piglin_head", true
	default:
		return "", false
	}
}
