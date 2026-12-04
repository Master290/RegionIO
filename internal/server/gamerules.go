package server

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"regionio/internal/protocol"
)

// Protocol 775 (26.1.2) packet IDs and entity event constants for difficulty and gamerules.
const (
	// PlayChangeDifficultyCB is ClientboundChangeDifficultyPacket (0x0a in protocol 775).
	PlayChangeDifficultyCB int32 = protocol.PlayChangeDifficulty
	// PlayChangeDifficultySB is ServerboundChangeDifficultyPacket (0x04 in protocol 775).
	PlayChangeDifficultySB int32 = protocol.PlayChangeDifficultySB
	// PlayLockDifficultySB is ServerboundLockDifficultyPacket (0x1d in protocol 775).
	PlayLockDifficultySB int32 = protocol.PlayLockDifficultySB

	// ClientboundEntityEventPacket (0x22) debug info event IDs.
	EntityEventReducedDebugInfo byte = 22
	EntityEventFullDebugInfo    byte = 23
)

// String returns the canonical lowercase name of the difficulty ("peaceful", "easy", "normal", "hard").
func (d Difficulty) String() string {
	switch d {
	case DifficultyPeaceful:
		return "peaceful"
	case DifficultyEasy:
		return "easy"
	case DifficultyNormal:
		return "normal"
	case DifficultyHard:
		return "hard"
	default:
		return "normal"
	}
}

// DisplayName returns the capitalized display label of the difficulty ("Peaceful", "Easy", "Normal", "Hard").
func (d Difficulty) DisplayName() string {
	switch d {
	case DifficultyPeaceful:
		return "Peaceful"
	case DifficultyEasy:
		return "Easy"
	case DifficultyNormal:
		return "Normal"
	case DifficultyHard:
		return "Hard"
	default:
		return "Normal"
	}
}

// TranslationKey returns the vanilla translation key for the difficulty.
func (d Difficulty) TranslationKey() string {
	return "options.difficulty." + d.String()
}

// ParseDifficulty parses a difficulty name, single-letter alias, or numeric ID (0..3).
func ParseDifficulty(raw string) (Difficulty, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "peaceful", "p", "0":
		return DifficultyPeaceful, true
	case "easy", "e", "1":
		return DifficultyEasy, true
	case "normal", "n", "2":
		return DifficultyNormal, true
	case "hard", "h", "3":
		return DifficultyHard, true
	default:
		return DifficultyNormal, false
	}
}

// EncodeChangeDifficultyPacket encodes ClientboundChangeDifficultyPacket (0x0a in protocol 775):
// Byte(difficulty), Bool(locked).
func EncodeChangeDifficultyPacket(d Difficulty, locked bool) []byte {
	if d > DifficultyHard {
		d = DifficultyNormal
	}
	w := protocol.NewWriter(2)
	w.Byte(byte(d))
	w.Bool(locked)
	return w.Bytes()
}

// DecodeChangeDifficultyPacket decodes ClientboundChangeDifficultyPacket (0x0a in protocol 775).
func DecodeChangeDifficultyPacket(r *protocol.Reader) (d Difficulty, locked bool, err error) {
	b, err := r.ReadByte()
	if err != nil {
		return DifficultyNormal, false, err
	}
	locked, err = r.Bool()
	if err != nil {
		return DifficultyNormal, false, err
	}
	if b > byte(DifficultyHard) {
		return DifficultyNormal, locked, fmt.Errorf("difficulty: invalid difficulty byte %d", b)
	}
	return Difficulty(b), locked, nil
}

// EncodeChangeDifficultySBPacket encodes ServerboundChangeDifficultyPacket (0x04 in protocol 775):
// Byte(difficulty).
func EncodeChangeDifficultySBPacket(d Difficulty) []byte {
	if d > DifficultyHard {
		d = DifficultyNormal
	}
	w := protocol.NewWriter(1)
	w.Byte(byte(d))
	return w.Bytes()
}

// DecodeChangeDifficultySBPacket decodes ServerboundChangeDifficultyPacket (0x04 in protocol 775).
func DecodeChangeDifficultySBPacket(r *protocol.Reader) (Difficulty, error) {
	b, err := r.ReadByte()
	if err != nil {
		return DifficultyNormal, err
	}
	if b > byte(DifficultyHard) {
		return DifficultyNormal, fmt.Errorf("difficulty: invalid difficulty byte %d", b)
	}
	return Difficulty(b), nil
}

// EncodeLockDifficultySBPacket encodes ServerboundLockDifficultyPacket (0x1d in protocol 775):
// Bool(locked).
func EncodeLockDifficultySBPacket(locked bool) []byte {
	w := protocol.NewWriter(1)
	w.Bool(locked)
	return w.Bytes()
}

// DecodeLockDifficultySBPacket decodes ServerboundLockDifficultyPacket (0x1d in protocol 775).
func DecodeLockDifficultySBPacket(r *protocol.Reader) (bool, error) {
	return r.Bool()
}

// GameRuleType identifies whether a game rule stores a boolean or an integer value.
type GameRuleType uint8

const (
	GameRuleTypeBool GameRuleType = iota
	GameRuleTypeInt
)

// GameRuleDef describes one vanilla 26.1.2 game rule and its default value.
type GameRuleDef struct {
	Name        string
	Type        GameRuleType
	DefaultBool bool
	DefaultInt  int
}

var vanillaGameRules = []GameRuleDef{
	// Boolean game rules
	{Name: "allowEnteringNetherUsingPortals", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "announceAdvancements", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "blockExplosionDropDecay", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "commandBlockOutput", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "disableElytraMovementCheck", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "disablePlayerMovementCheck", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "disableRaids", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "doDaylightCycle", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doEntityDrops", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doFireTick", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doImmediateRespawn", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "doInsomnia", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doLimitedCrafting", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "doMobLoot", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doMobSpawning", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doPatrolSpawning", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doTileDrops", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doTraderSpawning", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doVinesSpread", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doWardenSpawning", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "doWeatherCycle", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "drowningDamage", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "enderPearlsVanishOnDeath", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "fallDamage", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "fireDamage", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "forgiveDeadPlayers", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "freezeDamage", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "globalSoundEvents", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "keepInventory", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "lavaSourceConversion", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "locatorBar", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "logAdminCommands", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "mobExplosionDropDecay", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "mobGriefing", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "naturalRegeneration", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "projectilesCanBreakBlocks", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "pvp", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "reducedDebugInfo", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "sendCommandFeedback", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "showDeathMessages", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "spawnMonsters", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "spectatorsGenerateChunks", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "tntExplodes", Type: GameRuleTypeBool, DefaultBool: true},
	{Name: "tntExplosionDropDecay", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "universalAnger", Type: GameRuleTypeBool, DefaultBool: false},
	{Name: "waterSourceConversion", Type: GameRuleTypeBool, DefaultBool: true},

	// Integer game rules
	{Name: "commandModificationBlockLimit", Type: GameRuleTypeInt, DefaultInt: 32768},
	{Name: "maxCommandChainLength", Type: GameRuleTypeInt, DefaultInt: 65536},
	{Name: "maxCommandForkCount", Type: GameRuleTypeInt, DefaultInt: 65536},
	{Name: "maxEntityCramming", Type: GameRuleTypeInt, DefaultInt: 24},
	{Name: "minecartMaxSpeed", Type: GameRuleTypeInt, DefaultInt: 8},
	{Name: "playersNetherPortalCreativeDelay", Type: GameRuleTypeInt, DefaultInt: 1},
	{Name: "playersNetherPortalDefaultDelay", Type: GameRuleTypeInt, DefaultInt: 80},
	{Name: "playersSleepingPercentage", Type: GameRuleTypeInt, DefaultInt: 100},
	{Name: "randomTickSpeed", Type: GameRuleTypeInt, DefaultInt: 3},
	{Name: "snowAccumulationHeight", Type: GameRuleTypeInt, DefaultInt: 1},
	{Name: "spawnChunkRadius", Type: GameRuleTypeInt, DefaultInt: 2},
	{Name: "spawnRadius", Type: GameRuleTypeInt, DefaultInt: 10},
}

var gameRuleByNormalizedKey map[string]GameRuleDef

func init() {
	gameRuleByNormalizedKey = make(map[string]GameRuleDef, len(vanillaGameRules)*2)
	for _, def := range vanillaGameRules {
		key := normalizeGameRuleKey(def.Name)
		gameRuleByNormalizedKey[key] = def
	}
}

func normalizeGameRuleKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "minecraft:")
	s = strings.ReplaceAll(s, "_", "")
	return s
}

// LookupGameRule resolves a game rule definition by name (case-insensitive and
// accepting both camelCase and snake_case).
func LookupGameRule(name string) (GameRuleDef, bool) {
	def, ok := gameRuleByNormalizedKey[normalizeGameRuleKey(name)]
	return def, ok
}

// AllGameRuleNames returns a sorted slice of all canonical vanilla game rule names.
func AllGameRuleNames() []string {
	names := make([]string, 0, len(vanillaGameRules))
	for _, def := range vanillaGameRules {
		names = append(names, def.Name)
	}
	sort.Strings(names)
	return names
}

type serverWorldSettings struct {
	mu                 sync.RWMutex
	hardcore           bool
	difficultyLocked   bool
	hasDefaultGameMode bool
	defaultGameMode    uint8
	boolRules          map[string]bool
	intRules           map[string]int
}

var serverWorldSettingsMap sync.Map // map[*Server]*serverWorldSettings

func (s *Server) worldSettings() *serverWorldSettings {
	if s == nil {
		return nil
	}
	if v, ok := serverWorldSettingsMap.Load(s); ok {
		return v.(*serverWorldSettings)
	}
	boolMap := make(map[string]bool, len(vanillaGameRules))
	intMap := make(map[string]int, 16)
	for _, def := range vanillaGameRules {
		if def.Type == GameRuleTypeBool {
			boolMap[def.Name] = def.DefaultBool
		} else {
			intMap[def.Name] = def.DefaultInt
		}
	}
	created := &serverWorldSettings{
		boolRules: boolMap,
		intRules:  intMap,
	}
	actual, _ := serverWorldSettingsMap.LoadOrStore(s, created)
	return actual.(*serverWorldSettings)
}

// IsHardcore reports whether the server is running in Hardcore mode.
func (s *Server) IsHardcore() bool {
	if s == nil {
		return false
	}
	ws := s.worldSettings()
	ws.mu.RLock()
	hc := ws.hardcore
	ws.mu.RUnlock()
	return hc
}

// SetHardcore enables or disables Hardcore mode. Enabling Hardcore mode forces
// the server difficulty to DifficultyHard and locks difficulty changes.
func (s *Server) SetHardcore(hardcore bool) {
	if s == nil {
		return
	}
	ws := s.worldSettings()
	ws.mu.Lock()
	ws.hardcore = hardcore
	if hardcore {
		ws.difficultyLocked = true
	}
	ws.mu.Unlock()
	if hardcore {
		s.SetDifficulty(DifficultyHard)
		s.BroadcastDifficulty()
	}
}

// DifficultyLocked reports whether the world's difficulty is locked.
func (s *Server) DifficultyLocked() bool {
	if s == nil {
		return false
	}
	ws := s.worldSettings()
	ws.mu.RLock()
	locked := ws.difficultyLocked || ws.hardcore
	ws.mu.RUnlock()
	return locked
}

// SetDifficultyLocked locks or unlocks the world's difficulty and broadcasts
// ClientboundChangeDifficultyPacket (0x0a) to all connected players.
func (s *Server) SetDifficultyLocked(locked bool) {
	if s == nil {
		return
	}
	ws := s.worldSettings()
	ws.mu.Lock()
	if ws.hardcore {
		locked = true
	}
	ws.difficultyLocked = locked
	ws.mu.Unlock()
	s.BroadcastDifficulty()
}

// EncodeServerDifficultyPacket encodes ClientboundChangeDifficultyPacket (0x0a)
// for the server's current difficulty and lock state.
func (s *Server) EncodeServerDifficultyPacket() []byte {
	if s == nil {
		return EncodeChangeDifficultyPacket(DifficultyNormal, false)
	}
	return EncodeChangeDifficultyPacket(s.Difficulty(), s.DifficultyLocked())
}

// SendDifficultyToPlayer sends the server's current difficulty and lock state
// to session via ClientboundChangeDifficultyPacket (0x0a).
func (s *Server) SendDifficultyToPlayer(session *PlayerSession) {
	if s == nil || session == nil || session.send == nil {
		return
	}
	_ = session.send(PlayChangeDifficultyCB, s.EncodeServerDifficultyPacket())
}

// BroadcastDifficulty broadcasts ClientboundChangeDifficultyPacket (0x0a) to all
// connected players.
func (s *Server) BroadcastDifficulty() {
	if s == nil || s.players == nil {
		return
	}
	s.Broadcast(PlayChangeDifficultyCB, s.EncodeServerDifficultyPacket())
}

// IsHostileMobType reports whether typeName is a hostile mob that despawns in Peaceful difficulty.
func IsHostileMobType(typeName string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(typeName)), "minecraft:")
	switch name {
	case "zombie", "skeleton", "creeper", "spider", "cave_spider", "enderman", "endermite",
		"witch", "slime", "magma_cube", "blaze", "ghast", "wither_skeleton", "hoglin", "zoglin",
		"piglin_brute", "zombified_piglin", "drowned", "husk", "stray", "bogged", "phantom",
		"silverfish", "vindicator", "evoker", "pillager", "ravager", "vex", "guardian",
		"elder_guardian", "shulker", "warden", "breeze", "creaking":
		return true
	default:
		return false
	}
}

// DespawnHostileMobs removes all hostile mobs across all dimensions and
// broadcasts PlayRemoveEntities to nearby viewers (used in Peaceful difficulty).
func (s *Server) DespawnHostileMobs() int {
	if s == nil || s.entities == nil {
		return 0
	}
	all := s.entities.All()
	var removed int
	for _, ent := range all {
		if ent.IsItem() || !IsHostileMobType(ent.TypeName) {
			continue
		}
		s.entities.Remove(ent.ID)
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))
		removed++
	}
	return removed
}

// ChangeDifficulty updates the server's active difficulty, despawns hostile mobs
// if switching to Peaceful, broadcasts ClientboundChangeDifficultyPacket (0x0a),
// and persists world settings. In Hardcore mode, difficulty remains Hard.
func (s *Server) ChangeDifficulty(d Difficulty) bool {
	if s == nil {
		return false
	}
	if d > DifficultyHard {
		d = DifficultyNormal
	}
	if s.IsHardcore() {
		d = DifficultyHard
	}
	prev := s.Difficulty()
	s.SetDifficulty(d)
	if d == DifficultyPeaceful {
		s.DespawnHostileMobs()
	}
	s.BroadcastDifficulty()
	_ = s.SaveWorldSettingsFile()
	return prev != d
}

// HandleChangeDifficultyPacket processes ServerboundChangeDifficultyPacket (0x04).
func (s *Server) HandleChangeDifficultyPacket(session *PlayerSession, r *protocol.Reader) error {
	d, err := DecodeChangeDifficultySBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || !s.HasAdminPermission(session) || s.DifficultyLocked() || s.IsHardcore() {
		return nil
	}
	s.ChangeDifficulty(d)
	return nil
}

// HandleLockDifficultyPacket processes ServerboundLockDifficultyPacket (0x1d).
func (s *Server) HandleLockDifficultyPacket(session *PlayerSession, r *protocol.Reader) error {
	locked, err := DecodeLockDifficultySBPacket(r)
	if err != nil {
		return err
	}
	if s == nil || !s.HasAdminPermission(session) {
		return nil
	}
	s.SetDifficultyLocked(locked)
	_ = s.SaveWorldSettingsFile()
	return nil
}

// HandleDifficultyCommand implements the vanilla /difficulty command:
//   - /difficulty
//   - /difficulty <peaceful|easy|normal|hard>
func (s *Server) HandleDifficultyCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) == 0 {
		return fmt.Sprintf("The difficulty is %s", s.Difficulty().DisplayName())
	}
	if len(args) > 1 {
		return "Usage: /difficulty [peaceful|easy|normal|hard]"
	}
	d, ok := ParseDifficulty(args[0])
	if !ok {
		return fmt.Sprintf("Unknown difficulty %q. Expected peaceful, easy, normal, or hard", args[0])
	}
	if s.IsHardcore() && d != DifficultyHard {
		return "The difficulty cannot be changed in Hardcore Mode"
	}
	changed := s.ChangeDifficulty(d)
	if !changed {
		return fmt.Sprintf("The difficulty did not change; it is already set to %s", d.DisplayName())
	}
	return fmt.Sprintf("The difficulty has been set to %s", d.DisplayName())
}
