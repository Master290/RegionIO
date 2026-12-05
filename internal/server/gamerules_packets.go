package server

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// DecodeAnimatePacket decodes ClientboundAnimatePacket (0x02).
func DecodeAnimatePacket(r *protocol.Reader) (entityID int32, action byte, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	action, err = r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	return entityID, action, nil
}

// EncodeSwingSBPacket encodes ServerboundSwingPacket (0x3f): VarInt(hand) where 0=main, 1=off.
func EncodeSwingSBPacket(hand int32) []byte {
	w := protocol.NewWriter(2)
	w.VarInt(hand)
	return w.Bytes()
}

// DecodeSwingSBPacket decodes ServerboundSwingPacket (0x3f).
func DecodeSwingSBPacket(r *protocol.Reader) (int32, error) {
	return r.VarInt()
}

// HandlePlayerSwingPacket processes ServerboundSwingPacket (0x3f): resets the
// player's attack cooldown and broadcasts ClientboundAnimatePacket (0x02) to
// nearby viewers in the same dimension.
func (s *Server) HandlePlayerSwingPacket(session *PlayerSession, r *protocol.Reader) error {
	hand, err := DecodeSwingSBPacket(r)
	if err != nil {
		return err
	}
	if session == nil {
		return nil
	}
	session.ResetAttackCooldown()
	if s == nil {
		return nil
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return nil
	}
	action := AnimateSwingMainHand
	if hand == 1 {
		action = AnimateSwingOffHand
	}
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunkExcept(
		world.NormalizeDimension(snap.Dimension),
		cx, cz,
		session.Profile.UUID,
		protocol.PlayAnimate,
		EncodeAnimatePacket(session.EntityID, action),
	)
	return nil
}

// EncodePingRequestSBPacket encodes ServerboundPingRequestPacket (0x26): Int64(time).
func EncodePingRequestSBPacket(timePayload int64) []byte {
	w := protocol.NewWriter(8)
	w.Int64(timePayload)
	return w.Bytes()
}

// DecodePingRequestSBPacket decodes ServerboundPingRequestPacket (0x26).
func DecodePingRequestSBPacket(r *protocol.Reader) (int64, error) {
	return r.Int64()
}

// EncodePongResponsePacket encodes ClientboundPongResponsePacket (0x3e): Int64(time).
func EncodePongResponsePacket(timePayload int64) []byte {
	w := protocol.NewWriter(8)
	w.Int64(timePayload)
	return w.Bytes()
}

// DecodePongResponsePacket decodes ClientboundPongResponsePacket (0x3e).
func DecodePongResponsePacket(r *protocol.Reader) (int64, error) {
	return r.Int64()
}

// HandlePingRequestPacket processes ServerboundPingRequestPacket (0x26) in Play
// state and replies immediately with ClientboundPongResponsePacket (0x3e).
func (s *Server) HandlePingRequestPacket(session *PlayerSession, r *protocol.Reader) error {
	payload, err := DecodePingRequestSBPacket(r)
	if err != nil {
		return err
	}
	if session != nil && session.send != nil {
		return session.send(protocol.PlayPongResponse, EncodePongResponsePacket(payload))
	}
	return nil
}

// EncodeChangeGameModeSBPacket encodes ServerboundChangeGameModePacket (0x05): VarInt(mode).
func EncodeChangeGameModeSBPacket(mode uint8) []byte {
	w := protocol.NewWriter(2)
	w.VarInt(int32(mode))
	return w.Bytes()
}

// DecodeChangeGameModeSBPacket decodes ServerboundChangeGameModePacket (0x05).
func DecodeChangeGameModeSBPacket(r *protocol.Reader) (uint8, error) {
	mode, err := r.VarInt()
	if err != nil {
		return 0, err
	}
	if mode < 0 || mode > int32(GameModeSpectator) {
		return 0, fmt.Errorf("gamemode: invalid mode %d", mode)
	}
	return uint8(mode), nil
}

// HandleChangeGameModePacket processes ServerboundChangeGameModePacket (0x05,
// F3+F4 game mode switcher in 26.1.2) for operators.
func (s *Server) HandleChangeGameModePacket(session *PlayerSession, r *protocol.Reader) error {
	mode, err := DecodeChangeGameModeSBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || session == nil || !s.HasAdminPermission(session) {
		return nil
	}
	s.SetPlayerGameMode(session, mode)
	return nil
}

// EncodeSetGameRuleSBPacket encodes ServerboundSetGameRulePacket (0x39):
// VarInt(count), followed by (ResourceKey<GameRule>, String value) entries.
func EncodeSetGameRuleSBPacket(entries map[string]string) []byte {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := protocol.NewWriter(32 * (len(keys) + 1))
	w.VarInt(int32(len(keys)))
	for _, k := range keys {
		rk := k
		if !strings.Contains(rk, ":") {
			rk = "minecraft:" + rk
		}
		w.String(rk)
		w.String(entries[k])
	}
	return w.Bytes()
}

// DecodeSetGameRuleSBPacket decodes ServerboundSetGameRulePacket (0x39).
func DecodeSetGameRuleSBPacket(r *protocol.Reader) (map[string]string, error) {
	count, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	if count < 0 || count > 256 {
		return nil, fmt.Errorf("gamerules: invalid entry count %d", count)
	}
	out := make(map[string]string, count)
	for i := int32(0); i < count; i++ {
		key, err := r.String()
		if err != nil {
			return nil, err
		}
		val, err := r.String()
		if err != nil {
			return nil, err
		}
		out[key] = val
	}
	return out, nil
}

// EncodeGameRuleValuesPacket encodes ClientboundGameRuleValuesPacket (0x27):
// VarInt(count), followed by (ResourceKey<GameRule>, String value) entries.
func EncodeGameRuleValuesPacket(values map[string]string) []byte {
	normalized := make(map[string]string, len(values))
	for k, v := range values {
		rk := GameRuleRegistryKey(k)
		// In MC 26.1.2, fire_spread_radius_around_player is an integer (128 default, 0 disabled).
		if rk == "minecraft:fire_spread_radius_around_player" {
			if strings.EqualFold(v, "true") {
				v = "128"
			} else if strings.EqualFold(v, "false") {
				v = "0"
			}
		}
		normalized[rk] = v
	}
	keys := make([]string, 0, len(normalized))
	for k := range normalized {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := protocol.NewWriter(32 * (len(keys) + 1))
	w.VarInt(int32(len(keys)))
	for _, rk := range keys {
		w.String(rk)
		w.String(normalized[rk])
	}
	return w.Bytes()
}

// DecodeGameRuleValuesPacket decodes ClientboundGameRuleValuesPacket (0x27).
func DecodeGameRuleValuesPacket(r *protocol.Reader) (map[string]string, error) {
	return DecodeSetGameRuleSBPacket(r)
}

// HandleSetGameRulePacket processes ServerboundSetGameRulePacket (0x39) for
// operators, applying valid rule changes and broadcasting ClientboundGameRuleValuesPacket (0x27).
func (s *Server) HandleSetGameRulePacket(session *PlayerSession, r *protocol.Reader) error {
	entries, err := DecodeSetGameRuleSBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || !s.HasAdminPermission(session) || len(entries) == 0 {
		return nil
	}
	applied := make(map[string]string, len(entries))
	for k, v := range entries {
		canon, formatted, err := s.SetGameRuleFromString(k, v)
		if err == nil {
			applied["minecraft:"+canon] = formatted
		}
	}
	if len(applied) > 0 && s.players != nil {
		s.Broadcast(protocol.PlayGameRuleValues, EncodeGameRuleValuesPacket(applied))
	}
	return nil
}

// HandleSpectateEntityPacket processes ServerboundSpectateEntityPacket (0x3e):
// VarInt(entityID), attaching a Spectator player's camera to targetEntityID.
func (s *Server) HandleSpectateEntityPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	targetEntityID, err := r.VarInt()
	if err != nil {
		return err
	}
	s.SetSpectatorCamera(session, targetEntityID)
	return nil
}

// SynchedEntityData indices and serializers for Avatar/Player in Minecraft 26.1.2 (protocol 775).
const (
	EntityDataPlayerMainHandID          byte  = 15 // Avatar.DATA_PLAYER_MAIN_HAND (HUMANOID_ARM serializer = 42)
	EntityDataPlayerModeCustomisationID byte  = 16 // Avatar.DATA_PLAYER_MODE_CUSTOMISATION (BYTE serializer = 0)
	EntityDataSerializerHumanoidArm     int32 = 42

	DefaultPlayerSkinParts byte = 0x7f // cape|jacket|left_sleeve|right_sleeve|left_pants|right_pants|hat
	PlayerMainHandLeft     byte = 0
	PlayerMainHandRight    byte = 1
)

// ClientInformationState holds a player's ClientInformation settings (0x00 Config / 0x0e Play).
type ClientInformationState struct {
	Language             string
	ViewDistance         int
	ChatVisibility       int32
	ChatColors           bool
	ModelCustomisation   byte
	MainHand             byte
	TextFilteringEnabled bool
	AllowsListing        bool
	ParticleStatus       int32
}

// DefaultClientInformation returns the vanilla 26.1.2 default ClientInformationState.
func DefaultClientInformation() ClientInformationState {
	return ClientInformationState{
		Language:             "en_us",
		ViewDistance:         2,
		ChatVisibility:       0,
		ChatColors:           true,
		ModelCustomisation:   DefaultPlayerSkinParts,
		MainHand:             PlayerMainHandRight,
		TextFilteringEnabled: false,
		AllowsListing:        true,
		ParticleStatus:       0,
	}
}

// EncodeClientInformationPacket encodes ServerboundClientInformationPacket (0x00 Config / 0x0e Play).
func EncodeClientInformationPacket(info ClientInformationState) []byte {
	w := protocol.NewWriter(32)
	lang := info.Language
	if lang == "" {
		lang = "en_us"
	}
	w.String(lang)
	w.Byte(byte(info.ViewDistance))
	w.VarInt(info.ChatVisibility)
	w.Bool(info.ChatColors)
	w.Byte(info.ModelCustomisation)
	w.VarInt(int32(info.MainHand))
	w.Bool(info.TextFilteringEnabled)
	w.Bool(info.AllowsListing)
	w.VarInt(info.ParticleStatus)
	return w.Bytes()
}

// DecodeClientInformationPacket decodes ServerboundClientInformationPacket (0x00 Config / 0x0e Play).
func DecodeClientInformationPacket(r *protocol.Reader) (ClientInformationState, error) {
	info := DefaultClientInformation()
	lang, err := r.String()
	if err != nil {
		return info, err
	}
	vd, err := r.ReadByte()
	if err != nil {
		return info, err
	}
	chatMode, err := r.VarInt()
	if err != nil {
		return info, err
	}
	chatColors, err := r.Bool()
	if err != nil {
		return info, err
	}
	skinParts, err := r.ReadByte()
	if err != nil {
		return info, err
	}
	mainHand, err := r.VarInt()
	if err != nil {
		return info, err
	}
	info.Language = lang
	info.ViewDistance = int(int8(vd))
	info.ChatVisibility = chatMode
	info.ChatColors = chatColors
	info.ModelCustomisation = skinParts
	if mainHand == 0 {
		info.MainHand = PlayerMainHandLeft
	} else {
		info.MainHand = PlayerMainHandRight
	}
	if r.Remaining() > 0 {
		if tf, err := r.Bool(); err == nil {
			info.TextFilteringEnabled = tf
		}
	}
	if r.Remaining() > 0 {
		if al, err := r.Bool(); err == nil {
			info.AllowsListing = al
		}
	}
	if r.Remaining() > 0 {
		if ps, err := r.VarInt(); err == nil {
			info.ParticleStatus = ps
		}
	}
	return info, nil
}

// EncodePlayerAvatarEntityDataPacket encodes ClientboundSetEntityDataPacket (0x63)
// for Avatar.DATA_PLAYER_MAIN_HAND (15) and Avatar.DATA_PLAYER_MODE_CUSTOMISATION (16).
func EncodePlayerAvatarEntityDataPacket(entityID int32, mainHand byte, skinParts byte) []byte {
	if mainHand > PlayerMainHandRight {
		mainHand = PlayerMainHandRight
	}
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataPlayerMainHandID)
	w.VarInt(EntityDataSerializerHumanoidArm)
	w.VarInt(int32(mainHand))
	w.Byte(EntityDataPlayerModeCustomisationID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(skinParts)
	w.Byte(0xff)
	return w.Bytes()
}

// DecodePlayerAvatarEntityDataPacket decodes a packet produced by EncodePlayerAvatarEntityDataPacket.
func DecodePlayerAvatarEntityDataPacket(r *protocol.Reader) (entityID int32, mainHand byte, skinParts byte, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, err
	}
	mainHand = PlayerMainHandRight
	skinParts = DefaultPlayerSkinParts
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, err
		}
		if idx == 0xff {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, 0, err
		}
		switch idx {
		case EntityDataPlayerMainHandID:
			if ser != EntityDataSerializerHumanoidArm {
				return 0, 0, 0, fmt.Errorf("avatar entity data: unexpected main hand serializer %d", ser)
			}
			v, err := r.VarInt()
			if err != nil {
				return 0, 0, 0, err
			}
			mainHand = byte(v)
		case EntityDataPlayerModeCustomisationID:
			if ser != EntityDataSerializerByte {
				return 0, 0, 0, fmt.Errorf("avatar entity data: unexpected skin parts serializer %d", ser)
			}
			b, err := r.ReadByte()
			if err != nil {
				return 0, 0, 0, err
			}
			skinParts = b
		default:
			return 0, 0, 0, fmt.Errorf("avatar entity data: unexpected index %d", idx)
		}
	}
	return entityID, mainHand, skinParts, nil
}

var playerClientInfoStore sync.Map // map[*PlayerSession]ClientInformationState

// SetPlayerClientInformation stores session's ClientInformationState, updates
// view distance, sends ClientboundSetChunkCacheRadiusPacket (0x5f) when in Play,
// and broadcasts the player's Avatar SynchedEntityData (main hand & skin parts).
func (s *Server) SetPlayerClientInformation(session *PlayerSession, info ClientInformationState, inPlay bool) int {
	vd := info.ViewDistance
	if vd < 2 {
		vd = 2
	}
	if s != nil && s.cfg.MaxViewDistance > 0 && vd > s.cfg.MaxViewDistance {
		vd = s.cfg.MaxViewDistance
	}
	info.ViewDistance = vd
	if session == nil {
		return vd
	}
	playerClientInfoStore.Store(session, info)
	if s != nil {
		s.SetPlayerViewDistance(session, vd)
	}
	if inPlay && s != nil {
		if session.send != nil {
			_ = session.send(protocol.PlayChunkCacheRadius, EncodeSetChunkCacheRadiusPacket(int32(vd)))
		}
		snap := session.Snapshot()
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(
			world.NormalizeDimension(snap.Dimension),
			cx, cz,
			protocol.PlaySetEntityData,
			EncodePlayerAvatarEntityDataPacket(session.EntityID, info.MainHand, info.ModelCustomisation),
		)
	}
	return vd
}

// PlayerClientInformation returns session's current ClientInformationState.
func (s *Server) PlayerClientInformation(session *PlayerSession) ClientInformationState {
	if session != nil {
		if v, ok := playerClientInfoStore.Load(session); ok {
			return v.(ClientInformationState)
		}
	}
	return DefaultClientInformation()
}

// PlayerAvatarEntityDataPacketByEntityID returns the ClientboundSetEntityDataPacket (0x63)
// payload for a player's Avatar metadata (main hand + displayed skin parts).
func (s *Server) PlayerAvatarEntityDataPacketByEntityID(entityID int32) []byte {
	info := DefaultClientInformation()
	if s != nil {
		for _, p := range s.onlinePlayersSnapshot() {
			if p != nil && p.EntityID == entityID {
				info = s.PlayerClientInformation(p)
				break
			}
		}
	}
	return EncodePlayerAvatarEntityDataPacket(entityID, info.MainHand, info.ModelCustomisation)
}

// EncodeRotateHeadPacket encodes ClientboundRotateHeadPacket (0x53):
// VarInt(entityID), Byte(yHeadRot).
func EncodeRotateHeadPacket(entityID int32, headYawDeg float32) []byte {
	w := protocol.NewWriter(6)
	w.VarInt(entityID)
	w.Byte(byte(headYawDeg * 256.0 / 360.0))
	return w.Bytes()
}

// DecodeRotateHeadPacket decodes ClientboundRotateHeadPacket (0x53).
func DecodeRotateHeadPacket(r *protocol.Reader) (entityID int32, headYawAngleByte byte, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	headYawAngleByte, err = r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	return entityID, headYawAngleByte, nil
}

// EncodeSetChunkCacheRadiusPacket encodes ClientboundSetChunkCacheRadiusPacket (0x5f): VarInt(radius).
func EncodeSetChunkCacheRadiusPacket(radius int32) []byte {
	w := protocol.NewWriter(5)
	w.VarInt(radius)
	return w.Bytes()
}

// DecodeSetChunkCacheRadiusPacket decodes ClientboundSetChunkCacheRadiusPacket (0x5f).
func DecodeSetChunkCacheRadiusPacket(r *protocol.Reader) (int32, error) {
	return r.VarInt()
}

// EncodeSetSimulationDistancePacket encodes ClientboundSetSimulationDistancePacket (0x6f): VarInt(simulationDistance).
func EncodeSetSimulationDistancePacket(distance int32) []byte {
	w := protocol.NewWriter(5)
	w.VarInt(distance)
	return w.Bytes()
}

// DecodeSetSimulationDistancePacket decodes ClientboundSetSimulationDistancePacket (0x6f).
func DecodeSetSimulationDistancePacket(r *protocol.Reader) (int32, error) {
	return r.VarInt()
}

var serverSimulationDistanceStore sync.Map // map[*Server]int

// SimulationDistance returns the server's current simulation distance in chunks (clamped to [2, 32]).
func (s *Server) SimulationDistance() int {
	if s != nil {
		if v, ok := serverSimulationDistanceStore.Load(s); ok {
			return v.(int)
		}
		if s.cfg.MaxViewDistance >= 2 {
			return s.cfg.MaxViewDistance
		}
	}
	return 10
}

// SetSimulationDistance updates the server's simulation distance dynamically and broadcasts
// ClientboundSetSimulationDistancePacket (0x6f) to all online players.
func (s *Server) SetSimulationDistance(distance int) int {
	if distance < 2 {
		distance = 2
	}
	if distance > 32 {
		distance = 32
	}
	if s != nil {
		serverSimulationDistanceStore.Store(s, distance)
		pkt := EncodeSetSimulationDistancePacket(int32(distance))
		for _, p := range s.onlinePlayersSnapshot() {
			if p != nil && p.send != nil {
				_ = p.send(protocol.PlaySetSimulationDistance, pkt)
			}
		}
	}
	return distance
}

// SetMaxViewDistance updates the server's MaxViewDistance dynamically, clamps each online
// player's effective view distance, and sends ClientboundSetChunkCacheRadiusPacket (0x5f).
func (s *Server) SetMaxViewDistance(distance int) int {
	if distance < 2 {
		distance = 2
	}
	if distance > 32 {
		distance = 32
	}
	if s != nil {
		s.cfg.MaxViewDistance = distance
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil {
				continue
			}
			info := s.PlayerClientInformation(p)
			vd := info.ViewDistance
			if vd < 2 {
				vd = 2
			}
			if vd > distance {
				vd = distance
			}
			s.SetPlayerViewDistance(p, vd)
			if p.send != nil {
				_ = p.send(protocol.PlayChunkCacheRadius, EncodeSetChunkCacheRadiusPacket(int32(vd)))
			}
		}
	}
	return distance
}

// EncodeMoveEntityPosPacket encodes ClientboundMoveEntityPacket.Pos (0x35):
// VarInt(entityID), Int16(xa), Int16(ya), Int16(za), Bool(onGround).
func EncodeMoveEntityPosPacket(entityID int32, dx, dy, dz int16, onGround bool) []byte {
	return encodeMovePosPacket(nil, entityID, dx, dy, dz, onGround)
}

// DecodeMoveEntityPosPacket decodes ClientboundMoveEntityPacket.Pos (0x35).
func DecodeMoveEntityPosPacket(r *protocol.Reader) (entityID int32, dx, dy, dz int16, onGround bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, false, err
	}
	ux, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, false, err
	}
	uy, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, false, err
	}
	uz, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, false, err
	}
	onGround, err = r.Bool()
	if err != nil {
		return 0, 0, 0, 0, false, err
	}
	return entityID, int16(ux), int16(uy), int16(uz), onGround, nil
}

// EncodeMoveEntityPosRotPacket encodes ClientboundMoveEntityPacket.PosRot (0x36):
// VarInt(entityID), Int16(xa), Int16(ya), Int16(za), Byte(yRot), Byte(xRot), Bool(onGround).
func EncodeMoveEntityPosRotPacket(entityID int32, dx, dy, dz int16, yawByte, pitchByte byte, onGround bool) []byte {
	return encodeMovePosRotPacket(nil, entityID, dx, dy, dz, yawByte, pitchByte, onGround)
}

// DecodeMoveEntityPosRotPacket decodes ClientboundMoveEntityPacket.PosRot (0x36).
func DecodeMoveEntityPosRotPacket(r *protocol.Reader) (entityID int32, dx, dy, dz int16, yawByte, pitchByte byte, onGround bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	ux, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	uy, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	uz, err := r.Uint16()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	yawByte, err = r.ReadByte()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	pitchByte, err = r.ReadByte()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	onGround, err = r.Bool()
	if err != nil {
		return 0, 0, 0, 0, 0, 0, false, err
	}
	return entityID, int16(ux), int16(uy), int16(uz), yawByte, pitchByte, onGround, nil
}

// EncodeMoveEntityRotPacket encodes ClientboundMoveEntityPacket.Rot (0x38):
// VarInt(entityID), Byte(yRot), Byte(xRot), Bool(onGround).
func EncodeMoveEntityRotPacket(entityID int32, yawByte, pitchByte byte, onGround bool) []byte {
	return encodeMoveRotPacket(nil, entityID, yawByte, pitchByte, onGround)
}

// DecodeMoveEntityRotPacket decodes ClientboundMoveEntityPacket.Rot (0x38).
func DecodeMoveEntityRotPacket(r *protocol.Reader) (entityID int32, yawByte, pitchByte byte, onGround bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, false, err
	}
	yawByte, err = r.ReadByte()
	if err != nil {
		return 0, 0, 0, false, err
	}
	pitchByte, err = r.ReadByte()
	if err != nil {
		return 0, 0, 0, false, err
	}
	onGround, err = r.Bool()
	if err != nil {
		return 0, 0, 0, false, err
	}
	return entityID, yawByte, pitchByte, onGround, nil
}
