package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// SaveWorldSettingsNBT serializes the server's difficulty, difficultyLocked,
// hardcore flag, and GameRules compound into NBT (matching vanilla level.dat format).
func (s *Server) SaveWorldSettingsNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if s == nil {
		return root
	}
	root.Set("Difficulty", nbt.Byte(int8(s.Difficulty())))
	lockedByte := int8(0)
	if s.DifficultyLocked() {
		lockedByte = 1
	}
	root.Set("DifficultyLocked", nbt.Byte(lockedByte))
	hardcoreByte := int8(0)
	if s.IsHardcore() {
		hardcoreByte = 1
	}
	root.Set("hardcore", nbt.Byte(hardcoreByte))
	root.Set("GameType", nbt.Int(int32(s.DefaultGameMode())))

	rulesComp := nbt.NewCompound()
	for _, def := range vanillaGameRules {
		_, valStr, ok := s.GameRuleString(def.Name)
		if ok {
			rulesComp.Set(def.Name, nbt.String(valStr))
		}
	}
	root.Set("GameRules", rulesComp)

	spCfg := getWorldSpawnConfig(s)
	spCfg.mu.RLock()
	if spCfg.custom {
		root.Set("SpawnCustom", nbt.Byte(1))
		root.Set("SpawnX", nbt.Int(int32(spCfg.x)))
		root.Set("SpawnY", nbt.Int(int32(spCfg.y)))
		root.Set("SpawnZ", nbt.Int(int32(spCfg.z)))
		root.Set("SpawnAngle", nbt.Float(spCfg.yaw))
	}
	spCfg.mu.RUnlock()
	return root
}

// LoadWorldSettingsNBT restores the server's difficulty, difficultyLocked,
// hardcore flag, and GameRules compound from NBT.
func (s *Server) LoadWorldSettingsNBT(root *nbt.Compound) {
	if s == nil || root == nil {
		return
	}
	if tag, ok := root.Get("Difficulty"); ok {
		if b, ok := tag.(nbt.Byte); ok && b >= 0 && b <= nbt.Byte(DifficultyHard) {
			s.SetDifficulty(Difficulty(b))
		}
	}
	if tag, ok := root.Get("GameType"); ok {
		if gm, ok := tag.(nbt.Int); ok && gm >= 0 && gm <= nbt.Int(GameModeSpectator) {
			s.SetDefaultGameMode(uint8(gm))
		}
	}
	if tag, ok := root.Get("DifficultyLocked"); ok {
		if b, ok := tag.(nbt.Byte); ok {
			ws := s.worldSettings()
			ws.mu.Lock()
			ws.difficultyLocked = b != 0
			ws.mu.Unlock()
		}
	}
	if tag, ok := root.Get("hardcore"); ok {
		if b, ok := tag.(nbt.Byte); ok {
			hc := b != 0
			ws := s.worldSettings()
			ws.mu.Lock()
			ws.hardcore = hc
			if hc {
				ws.difficultyLocked = true
			}
			ws.mu.Unlock()
			if hc {
				s.SetDifficulty(DifficultyHard)
			}
		}
	}
	if tag, ok := root.Get("GameRules"); ok {
		if rulesComp, ok := tag.(*nbt.Compound); ok && rulesComp != nil {
			for _, def := range vanillaGameRules {
				if vTag, exists := rulesComp.Get(def.Name); exists {
					if strVal, ok := vTag.(nbt.String); ok {
						if def.Type == GameRuleTypeBool {
							if b, err := strconv.ParseBool(strings.TrimSpace(string(strVal))); err == nil {
								ws := s.worldSettings()
								ws.mu.Lock()
								ws.boolRules[def.Name] = b
								ws.mu.Unlock()
								switch def.Name {
								case "doDaylightCycle":
									s.SetDaylightCycle(b)
								case "doWeatherCycle":
									s.SetWeatherCycle(b)
								case "naturalRegeneration":
									s.SetNaturalRegeneration(b)
								case "waterSourceConversion", "lavaSourceConversion":
									s.syncFluidConversionRulesToCaches()
								}
							}
						} else {
							if iv, err := strconv.Atoi(strings.TrimSpace(string(strVal))); err == nil {
								ws := s.worldSettings()
								ws.mu.Lock()
								ws.intRules[def.Name] = iv
								ws.mu.Unlock()
								if def.Name == "randomTickSpeed" && iv >= 0 {
									s.SetRandomTickSpeed(iv)
								}
							}
						}
					}
				}
			}
		}
	}
	if tag, ok := root.Get("SpawnCustom"); ok {
		if b, ok := tag.(nbt.Byte); ok && b != 0 {
			var sx, sy, sz int32
			var syaw float32
			if t, ok := root.Get("SpawnX"); ok {
				if v, ok := t.(nbt.Int); ok {
					sx = int32(v)
				}
			}
			if t, ok := root.Get("SpawnY"); ok {
				if v, ok := t.(nbt.Int); ok {
					sy = int32(v)
				}
			}
			if t, ok := root.Get("SpawnZ"); ok {
				if v, ok := t.(nbt.Int); ok {
					sz = int32(v)
				}
			}
			if t, ok := root.Get("SpawnAngle"); ok {
				if v, ok := t.(nbt.Float); ok {
					syaw = float32(v)
				}
			}
			spCfg := getWorldSpawnConfig(s)
			spCfg.mu.Lock()
			spCfg.custom = true
			spCfg.x = int(sx)
			spCfg.y = int(sy)
			spCfg.z = int(sz)
			spCfg.yaw = syaw
			spCfg.mu.Unlock()
		}
	}
}

func (s *Server) worldSettingsFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "data", "gamerules.dat")
}

// SaveWorldSettingsFile writes the server's difficulty, hardcore, and gamerules
// state to <WorldDir>/data/gamerules.dat.
func (s *Server) SaveWorldSettingsFile() error {
	path := s.worldSettingsFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw := nbt.MarshalNamed("", s.SaveWorldSettingsNBT())
	return writeFileAtomic(path, raw, 0o644)
}

// LoadWorldSettingsFile loads the server's difficulty, hardcore, and gamerules
// state from <WorldDir>/data/gamerules.dat if present.
func (s *Server) LoadWorldSettingsFile() error {
	path := s.worldSettingsFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok {
		return nil
	}
	s.LoadWorldSettingsNBT(comp)
	return nil
}

// EncodePlayerLoginPacket encodes the clientbound play login (0x31) packet body
// for session, populated with the server's hardcore flag and gamerules
// (reducedDebugInfo, doImmediateRespawn, doLimitedCrafting).
func (s *Server) EncodePlayerLoginPacket(session *PlayerSession, viewDistance int32) []byte {
	var (
		entityID int32 = 1
		gameMode       = GameModeCreative
		dim            = world.DimensionOverworld
	)
	if session != nil {
		snap := session.Snapshot()
		entityID = snap.EntityID
		gameMode = snap.GameMode
		dim = snap.Dimension
	}
	maxPlayers := int32(20)
	var hashedSeed int64
	isHardcore := false
	reducedDebug := false
	enableRespawnScreen := true
	limitedCrafting := false
	enforcesSecureChat := false
	if viewDistance <= 0 {
		viewDistance = 4
	}
	simDistance := viewDistance
	if s != nil {
		maxPlayers = int32(s.cfg.MaxPlayers)
		hashedSeed = ObfuscateBiomeSeed(s.cfg.WorldSeed)
		isHardcore = s.IsHardcore()
		reducedDebug = s.ReducedDebugInfo()
		enableRespawnScreen = !s.DoImmediateRespawn()
		limitedCrafting = s.DoLimitedCrafting()
		enforcesSecureChat = s.cfg.EnforceSecureChat
		if sd := int32(s.SimulationDistance()); sd > 0 {
			simDistance = sd
		}
	}
	var opts CommonSpawnInfoOptions
	if session != nil {
		if prevGM, ok := session.PreviousGameMode(); ok {
			opts.HasPrevGameMode = true
			opts.PrevGameMode = prevGM
		}
		if deathDim, deathPos, ok := session.LastDeathLocation(); ok {
			opts.HasLastDeathLocation = true
			opts.LastDeathDimension = deathDim
			opts.LastDeathPos = deathPos
		}
		if s != nil {
			opts.PortalCooldown = int32(s.PlayerPortalCooldown(session))
		}
	}
	return EncodePlayLoginPacketWithOptions(
		entityID,
		gameMode,
		dim,
		maxPlayers,
		viewDistance,
		simDistance,
		hashedSeed,
		isHardcore,
		reducedDebug,
		enableRespawnScreen,
		limitedCrafting,
		enforcesSecureChat,
		opts,
	)
}

// EncodeServerDataPacket encodes ClientboundServerDataPacket (0x56):
// Component(motd as anonymous NBT compound), Optional<ByteArray>(iconBytes).
func EncodeServerDataPacket(motd string, iconBytes []byte) []byte {
	root := nbt.NewCompound().Set("text", nbt.String(motd))
	nbtBytes := nbt.Marshal(root)
	w := protocol.NewWriter(len(nbtBytes) + len(iconBytes) + 8)
	w.Raw(nbtBytes)
	if len(iconBytes) > 0 {
		w.Bool(true)
		w.VarInt(int32(len(iconBytes)))
		w.Raw(iconBytes)
	} else {
		w.Bool(false)
	}
	return w.Bytes()
}

// EncodeBlockEntityTagQuerySBPacket encodes ServerboundBlockEntityTagQueryPacket (0x02):
// VarInt(transactionID), Position(x, y, z).
func EncodeBlockEntityTagQuerySBPacket(transactionID int32, x, y, z int) []byte {
	w := protocol.NewWriter(14)
	w.VarInt(transactionID)
	w.Position(x, y, z)
	return w.Bytes()
}

// DecodeBlockEntityTagQuerySBPacket decodes ServerboundBlockEntityTagQueryPacket (0x02).
func DecodeBlockEntityTagQuerySBPacket(r *protocol.Reader) (transactionID int32, x, y, z int, err error) {
	transactionID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	x, y, z, err = r.Position()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return transactionID, x, y, z, nil
}

// EncodeEntityTagQuerySBPacket encodes ServerboundEntityTagQueryPacket (0x19):
// VarInt(transactionID), VarInt(entityID).
func EncodeEntityTagQuerySBPacket(transactionID, entityID int32) []byte {
	w := protocol.NewWriter(10)
	w.VarInt(transactionID)
	w.VarInt(entityID)
	return w.Bytes()
}

// DecodeEntityTagQuerySBPacket decodes ServerboundEntityTagQueryPacket (0x19).
func DecodeEntityTagQuerySBPacket(r *protocol.Reader) (transactionID, entityID int32, err error) {
	transactionID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	return transactionID, entityID, nil
}

// EncodeTagQueryPacket encodes ClientboundTagQueryPacket (0x7b):
// VarInt(transactionID), CompoundTag(tag).
func EncodeTagQueryPacket(transactionID int32, tag *nbt.Compound) []byte {
	if tag == nil {
		tag = nbt.NewCompound()
	}
	nbtBytes := nbt.Marshal(tag)
	w := protocol.NewWriter(6 + len(nbtBytes))
	w.VarInt(transactionID)
	w.Raw(nbtBytes)
	return w.Bytes()
}

// DecodeTagQueryPacket decodes ClientboundTagQueryPacket (0x7b).
func DecodeTagQueryPacket(r *protocol.Reader) (transactionID int32, tag *nbt.Compound, err error) {
	transactionID, err = r.VarInt()
	if err != nil {
		return 0, nil, err
	}
	rem := make([]byte, r.Remaining())
	for i := range rem {
		b, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		rem[i] = b
	}
	t, err := nbt.Unmarshal(rem)
	if err != nil {
		return 0, nil, err
	}
	comp, ok := t.(*nbt.Compound)
	if !ok {
		return 0, nil, fmt.Errorf("tag_query: expected Compound tag, got %T", t)
	}
	return transactionID, comp, nil
}

// HandleBlockEntityTagQueryPacket processes ServerboundBlockEntityTagQueryPacket (0x02, F3+I on block)
// for operators and replies with ClientboundTagQueryPacket (0x7b).
func (s *Server) HandleBlockEntityTagQueryPacket(session *PlayerSession, r *protocol.Reader) error {
	txID, x, y, z, err := DecodeBlockEntityTagQuerySBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || session == nil || session.send == nil || !s.HasAdminPermission(session) {
		return nil
	}
	dim := world.NormalizeDimension(session.Dimension())
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	var found *nbt.Compound
	for _, c := range s.ChunkBlockEntitiesNBT(dim, cx, cz) {
		if c == nil {
			continue
		}
		bx, okX := c.Get("x")
		by, okY := c.Get("y")
		bz, okZ := c.Get("z")
		if okX && okY && okZ {
			ix, _ := bx.(nbt.Int)
			iy, _ := by.(nbt.Int)
			iz, _ := bz.(nbt.Int)
			if int(ix) == x && int(iy) == y && int(iz) == z {
				found = c
				break
			}
		}
	}
	if found == nil {
		found = nbt.NewCompound().
			Set("x", nbt.Int(x)).
			Set("y", nbt.Int(y)).
			Set("z", nbt.Int(z))
	}
	return session.send(protocol.PlayTagQuery, EncodeTagQueryPacket(txID, found))
}

// HandleEntityTagQueryPacket processes ServerboundEntityTagQueryPacket (0x19, F3+I on entity)
// for operators and replies with ClientboundTagQueryPacket (0x7b).
func (s *Server) HandleEntityTagQueryPacket(session *PlayerSession, r *protocol.Reader) error {
	txID, entityID, err := DecodeEntityTagQuerySBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || session == nil || session.send == nil || !s.HasAdminPermission(session) {
		return nil
	}
	tag := nbt.NewCompound()
	for _, p := range s.onlinePlayersSnapshot() {
		if p != nil && p.EntityID == entityID {
			ps := p.Snapshot()
			tag.Set("id", nbt.String("minecraft:player")).
				Set("CustomName", nbt.String(ps.Profile.Name)).
				Set("Dimension", nbt.String(world.NormalizeDimension(ps.Dimension))).
				Set("Health", nbt.Float(ps.Health)).
				Set("playerGameType", nbt.Int(int32(ps.GameMode))).
				Set("Pos", nbt.List{
					ElemID: nbt.TagDouble,
					Elems:  []nbt.Tag{nbt.Double(ps.X), nbt.Double(ps.Y), nbt.Double(ps.Z)},
				})
			return session.send(protocol.PlayTagQuery, EncodeTagQueryPacket(txID, tag))
		}
	}
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			typeName := ent.TypeName
			if typeName == "" {
				typeName = "minecraft:entity"
			}
			tag.Set("id", nbt.String(typeName)).
				Set("Dimension", nbt.String(ent.EffectiveDimension())).
				Set("Pos", nbt.List{
					ElemID: nbt.TagDouble,
					Elems:  []nbt.Tag{nbt.Double(ent.X), nbt.Double(ent.Y), nbt.Double(ent.Z)},
				}).
				Set("Rotation", nbt.List{
					ElemID: nbt.TagFloat,
					Elems:  []nbt.Tag{nbt.Float(ent.Yaw), nbt.Float(ent.Pitch)},
				})
		}
	}
	return session.send(protocol.PlayTagQuery, EncodeTagQueryPacket(txID, tag))
}
