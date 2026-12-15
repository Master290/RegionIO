package server

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// Vanilla 26.1.2 level.dat and Anvil DataVersion constants.
const (
	LevelDatDataVersion    int32  = persistence.LevelDatDataVersion
	LevelDatNBTVersion     int32  = persistence.LevelDatNBTVersion
	LevelDatVersionName    string = persistence.LevelDatVersionName
	LevelDatVersionID      int32  = persistence.LevelDatVersionID
	LevelDatSeries         string = persistence.LevelDatSeries
	LegacyLevelFlatCutoff  int32  = persistence.LegacyLevelFlatCutoff
	RegionIOGenVersion2612 int32  = persistence.RegionIOGenVersion2612
)

// Standard vanilla chunk ticket type names and default levels/TTLs.
const (
	TicketTypeStart        = "start"
	TicketTypeDragon       = "dragon"
	TicketTypePlayer       = "player"
	TicketTypeForced       = "forced"
	TicketTypePortal       = "portal"
	TicketTypeEnderPearl   = "ender_pearl"
	TicketTypePostTeleport = "post_teleport"
	TicketTypeUnknown      = "unknown"

	TicketLevelStart        = 22
	TicketLevelDragon       = 24
	TicketLevelPortal       = 30
	TicketLevelPlayer       = 31
	TicketLevelForced       = 31
	TicketLevelEnderPearl   = 31
	TicketLevelPostTeleport = 33
	TicketLevelUnknown      = 33
	TicketLevelMax          = 44

	TicketPortalTTLTicks       int64 = 300
	TicketEnderPearlTTLTicks   int64 = 40
	TicketPostTeleportTTLTicks int64 = 5
	TicketUnknownTTLTicks      int64 = 1

	TicketPortalChunkRadius int32 = 1 // 3x3 chunks around portal destination
)

// Deterministic server tick phases in execution order.
const (
	TickPhaseTimeWeather   = "time_weather"
	TickPhaseChunkTickets  = "chunk_tickets"
	TickPhaseBlockTicks    = "block_ticks"
	TickPhaseBlockEntities = "block_entities"
	TickPhaseEntities      = "entities"
	TickPhaseWorldBorder   = "world_border"
)

// TickPhaseOrder lists the canonical deterministic order of phases within a single server tick.
var TickPhaseOrder = []string{
	TickPhaseTimeWeather,
	TickPhaseChunkTickets,
	TickPhaseBlockTicks,
	TickPhaseBlockEntities,
	TickPhaseEntities,
	TickPhaseWorldBorder,
}

// LevelData represents the complete vanilla Minecraft 26.1.2 level.dat "Data" compound.
type LevelData = persistence.LevelData

func defaultVanillaGameRulesMap() map[string]string {
	rules := make(map[string]string, len(vanillaGameRules))
	for _, def := range vanillaGameRules {
		if def.Type == GameRuleTypeBool {
			rules[def.Name] = strconv.FormatBool(def.DefaultBool)
		} else {
			rules[def.Name] = strconv.Itoa(def.DefaultInt)
		}
	}
	return rules
}

// DefaultLevelData returns a LevelData initialized with vanilla 26.1.2 defaults.
func DefaultLevelData() LevelData {
	return persistence.DefaultLevelData(defaultVanillaGameRulesMap())
}

// ExportLevelData snapshots the server's live state (seed, time, weather, spawn,
// difficulty, hardcore, gamerules, world border, wandering trader, dragon fight,
// boss events, scheduled functions) into a LevelData struct.
func (s *Server) ExportLevelData() LevelData {
	ld := DefaultLevelData()
	if s == nil {
		return ld
	}
	if s.cfg.WorldDir != "" {
		base := filepath.Base(filepath.Clean(s.cfg.WorldDir))
		if base != "" && base != "." && base != "/" {
			ld.LevelName = base
		}
	}
	ld.Seed = s.cfg.WorldSeed
	ld.GenerateFeatures = s.cfg.GenerateStructures
	if s.cfg.LevelType != "" {
		lt := strings.ToLower(strings.TrimSpace(s.cfg.LevelType))
		if !strings.Contains(lt, ":") {
			lt = "minecraft:" + lt
		}
		ld.GeneratorName = lt
	}

	sx, sy, sz, syaw := s.WorldSpawn()
	ld.SpawnX = int32(sx)
	ld.SpawnY = int32(sy)
	ld.SpawnZ = int32(sz)
	ld.SpawnAngle = syaw

	gt, dt := s.WorldTime()
	ld.Time = gt
	ld.DayTime = dt
	ld.LastPlayed = time.Now().UnixMilli()

	ld.GameType = int32(s.DefaultGameMode())
	ld.Hardcore = s.IsHardcore()
	ld.Difficulty = byte(s.Difficulty())
	ld.DifficultyLocked = s.DifficultyLocked()

	w := s.Weather()
	ld.Raining = w.Raining
	ld.Thundering = w.Thundering
	ld.ClearWeatherTime = int32(w.ClearTime)
	ld.RainTime = int32(w.RainTime)
	ld.ThunderTime = int32(w.ThunderTime)

	if wb := s.WorldBorder(); wb != nil {
		ld.WorldBorder = wb.Settings()
	}

	for _, def := range vanillaGameRules {
		if _, valStr, ok := s.GameRuleString(def.Name); ok {
			ld.GameRules[def.Name] = valStr
		}
	}
	ld.DataPacksEnabled, ld.DataPacksDisabled = s.DatapackPersistenceState()
	return ld
}

// ApplyLevelData applies a loaded LevelData snapshot to the server's live state.
func (s *Server) ApplyLevelData(ld LevelData) {
	if s == nil {
		return
	}
	if ld.Seed != 0 && s.cfg.WorldSeed == 0 {
		s.cfg.WorldSeed = ld.Seed
	}
	s.SetWorldTime(ld.Time, ld.DayTime)

	// Restore weather state directly into worldClock without spuriously broadcasting if no players are online.
	s.clock.mu.Lock()
	s.clock.weatherInit = true
	s.clock.raining = ld.Raining
	s.clock.thundering = ld.Thundering
	s.clock.clearTime = int64(ld.ClearWeatherTime)
	s.clock.rainTime = int64(ld.RainTime)
	s.clock.thunderTime = int64(ld.ThunderTime)
	s.clock.mu.Unlock()

	if ld.GameType >= 0 && ld.GameType <= int32(GameModeSpectator) {
		s.SetDefaultGameMode(uint8(ld.GameType))
	}
	if ld.Difficulty <= byte(DifficultyHard) {
		s.SetDifficulty(Difficulty(ld.Difficulty))
	}
	s.SetHardcore(ld.Hardcore)
	s.SetDifficultyLocked(ld.DifficultyLocked || ld.Hardcore)

	for k, v := range ld.GameRules {
		_, _, _ = s.SetGameRuleFromString(k, v)
	}

	if ld.SpawnX != 0 || ld.SpawnY != 0 || ld.SpawnZ != 0 || ld.SpawnAngle != 0 {
		spCfg := getWorldSpawnConfig(s)
		spCfg.mu.Lock()
		spCfg.custom = true
		spCfg.x = int(ld.SpawnX)
		spCfg.y = int(ld.SpawnY)
		spCfg.z = int(ld.SpawnZ)
		spCfg.yaw = ld.SpawnAngle
		spCfg.mu.Unlock()
	}

	if wb := s.WorldBorder(); wb != nil && ld.WorldBorder.Size > 0 {
		wb.ApplySettings(ld.WorldBorder)
	}
	if len(ld.DataPacksEnabled) > 0 || len(ld.DataPacksDisabled) > 0 {
		s.ApplyDatapackPersistenceState(ld.DataPacksEnabled, ld.DataPacksDisabled)
	}
}

// LevelDataToNBT serializes LevelData into a root NBT compound containing the
// vanilla "Data" compound.
// LevelDataToNBT serializes LevelData into a vanilla 26.1.2 level.dat root compound.
func LevelDataToNBT(ld LevelData) *nbt.Compound {
	return persistence.LevelDataToNBT(ld)
}

// LevelDataFromNBT parses a LevelData from a level.dat root compound.
func LevelDataFromNBT(root *nbt.Compound) (LevelData, error) {
	return persistence.LevelDataFromNBT(root, defaultVanillaGameRulesMap())
}

// MarshalLevelDat encodes LevelData as gzip-compressed named NBT (matching vanilla level.dat).
func MarshalLevelDat(ld LevelData) ([]byte, error) {
	return persistence.MarshalLevelDat(ld)
}

// UnmarshalLevelDat decodes LevelData from gzip-compressed or raw uncompressed NBT bytes.
func UnmarshalLevelDat(raw []byte) (LevelData, error) {
	return persistence.UnmarshalLevelDat(raw, defaultVanillaGameRulesMap())
}

func (s *Server) hasPersistentWorldDir() bool {
	if s == nil || s.cfg.WorldDir == "" {
		return false
	}
	if s.store == nil && s.cfg.WorldDir == "world" {
		return false
	}
	return true
}

func (s *Server) levelDatPath() string {
	if !s.hasPersistentWorldDir() {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "level.dat")
}

// SaveLevelDat writes <WorldDir>/level.dat atomically (rotating any previous
// level.dat to level.dat_old, matching vanilla LevelStorageSource).
func (s *Server) SaveLevelDat() error {
	path := s.levelDatPath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	encoded, err := MarshalLevelDat(s.ExportLevelData())
	if err != nil {
		return err
	}
	return writeFileAtomicWithBackup(path, path+"_old", encoded, 0o644)
}

// LoadLevelDat loads <WorldDir>/level.dat (falling back to <WorldDir>/level.dat_old
// if level.dat is corrupted) and applies its state to the Server.
func (s *Server) LoadLevelDat() error {
	path := s.levelDatPath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		rawOld, errOld := os.ReadFile(path + "_old")
		if errOld != nil {
			if os.IsNotExist(errOld) {
				s.autoLoadDatapacksIfPresent()
				return nil
			}
			return errOld
		}
		raw = rawOld
	}
	ld, err := UnmarshalLevelDat(raw)
	if err != nil {
		// Fallback to level.dat_old when primary level.dat is corrupted.
		if rawOld, errOld := os.ReadFile(path + "_old"); errOld == nil {
			if ldOld, errOld2 := UnmarshalLevelDat(rawOld); errOld2 == nil {
				s.ApplyLevelData(ldOld)
				s.autoLoadDatapacksIfPresent()
				return nil
			}
		}
		return err
	}
	s.ApplyLevelData(ld)
	s.autoLoadDatapacksIfPresent()
	return nil
}

// PackChunkPosLong packs chunk coordinates (cx, cz) into a single int64.
func PackChunkPosLong(cx, cz int32) int64 {
	return persistence.PackChunkPosLong(cx, cz)
}

// UnpackChunkPosLong unpacks a vanilla ChunkPos long back into (cx, cz).
func UnpackChunkPosLong(packed int64) (cx, cz int32) {
	return persistence.UnpackChunkPosLong(packed)
}

func (s *Server) forceLoadedChunksFilePath(dim string) string {
	if !s.hasPersistentWorldDir() {
		return ""
	}
	return persistence.ForcedChunksFilePath(s.cfg.WorldDir, dim)
}

// MarshalForcedChunksNBT encodes a slice of [2]int32 chunk coordinates into vanilla's chunks.dat NBT format.
func MarshalForcedChunksNBT(chunks [][2]int32, compress bool) ([]byte, error) {
	return persistence.MarshalForcedChunksNBT(chunks, compress)
}

// UnmarshalForcedChunksNBT decodes force-loaded chunk coordinates from vanilla's chunks.dat NBT payload.
func UnmarshalForcedChunksNBT(raw []byte) ([][2]int32, error) {
	return persistence.UnmarshalForcedChunksNBT(raw)
}

// SaveForceLoadedChunksFile persists force-loaded chunks for all three vanilla
// dimensions to their respective chunks.dat files.
func (s *Server) SaveForceLoadedChunksFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	var firstErr error
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		chunks := s.ForceLoadedChunks(dim)
		path := s.forceLoadedChunksFilePath(dim)
		if path == "" {
			continue
		}
		if len(chunks) == 0 {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		encoded, err := MarshalForcedChunksNBT(chunks, true)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := writeFileAtomic(path, encoded, 0o644); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// LoadForceLoadedChunksFile restores force-loaded chunks for all three vanilla
// dimensions from their respective chunks.dat files and registers Forced tickets.
func (s *Server) LoadForceLoadedChunksFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	var firstErr error
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		path := s.forceLoadedChunksFilePath(dim)
		if path == "" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		coords, err := UnmarshalForcedChunksNBT(raw)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, c := range coords {
			s.SetChunkForceLoaded(dim, c[0], c[1], true)
			s.AddChunkTicket(dim, c[0], c[1], TicketTypeForced, TicketLevelForced, 0)
		}
	}
	return firstErr
}

// ChunkTicket represents a vanilla DistanceManager chunk ticket holding a chunk
// loaded at a given ticket level with an optional expiration timer in game ticks.
type ChunkTicket struct {
	Type           string
	Dimension      string
	ChunkX         int32
	ChunkZ         int32
	Level          int
	CreatedAtTick  int64
	TTLTicks       int64 // 0 = does not expire automatically
	RemainingTicks int64
}

type inFlightEnderPearl struct {
	entityID   int32
	ownerUUID  [16]byte
	dim        string
	vx, vy, vz float64
	age        int
}

type chunkTicketManager struct {
	mu          sync.RWMutex
	tickets     map[string]map[[2]int32][]ChunkTicket // dim -> [cx, cz] -> tickets
	enderPearls map[int32]*inFlightEnderPearl
}

func (s *Server) ticketManager() *chunkTicketManager {
	if s == nil {
		return nil
	}
	return loadOrInitCore(&s.core.chunkTickets, func() *chunkTicketManager {
		return &chunkTicketManager{
			tickets:     make(map[string]map[[2]int32][]ChunkTicket),
			enderPearls: make(map[int32]*inFlightEnderPearl),
		}
	})
}

func defaultTicketLevelAndTTL(ticketType string) (level int, ttl int64) {
	switch strings.ToLower(strings.TrimSpace(ticketType)) {
	case TicketTypeStart:
		return TicketLevelStart, 0
	case TicketTypeDragon:
		return TicketLevelDragon, 0
	case TicketTypePortal:
		return TicketLevelPortal, TicketPortalTTLTicks
	case TicketTypePlayer:
		return TicketLevelPlayer, 0
	case TicketTypeForced:
		return TicketLevelForced, 0
	case TicketTypeEnderPearl:
		return TicketLevelEnderPearl, TicketEnderPearlTTLTicks
	case TicketTypePostTeleport:
		return TicketLevelPostTeleport, TicketPostTeleportTTLTicks
	case TicketTypeUnknown:
		return TicketLevelUnknown, TicketUnknownTTLTicks
	default:
		return TicketLevelPlayer, 0
	}
}

func ticketChunkRadius(ticketType string, level int) int32 {
	if ticketType == TicketTypePortal && level <= TicketLevelPortal {
		return TicketPortalChunkRadius
	}
	return 0
}

func (s *Server) loadTicketedChunkRadius(dim string, cx, cz, radius int32) {
	if s == nil {
		return
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dim))
	if cache == nil {
		return
	}
	for dz := -radius; dz <= radius; dz++ {
		for dx := -radius; dx <= radius; dx++ {
			_ = cache.GetBlock(int(cx+dx)*16, 64, int(cz+dz)*16)
		}
	}
}

// AddPortalChunkTicket registers a vanilla level-30, 300-tick (15s) 3x3 portal
// chunk ticket centered on world coordinates (x, z) in dim and actively loads
// the 3x3 chunk neighborhood in dim's chunk cache.
func (s *Server) AddPortalChunkTicket(dim string, x, z float64) ChunkTicket {
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	return s.AddChunkTicket(dim, cx, cz, TicketTypePortal, TicketLevelPortal, TicketPortalTTLTicks)
}

// RegisterEnderPearlChunkTicket registers or refreshes an MC 26.1.2 ender_pearl
// chunk ticket (level 31, 40 ticks) at world coordinates (x, z) in dim and
// actively loads the chunk in dim's chunk cache.
func (s *Server) RegisterEnderPearlChunkTicket(dim string, x, z float64) ChunkTicket {
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	return s.AddChunkTicket(dim, cx, cz, TicketTypeEnderPearl, TicketLevelEnderPearl, TicketEnderPearlTTLTicks)
}

// AddChunkTicket registers or refreshes a chunk ticket at (dim, cx, cz). If
// level <= 0 or ttlTicks < 0, the canonical vanilla level/TTL for ticketType is used.
func (s *Server) AddChunkTicket(dim string, cx, cz int32, ticketType string, level int, ttlTicks int64) ChunkTicket {
	normDim := world.NormalizeDimension(dim)
	normType := strings.ToLower(strings.TrimSpace(ticketType))
	if normType == "" {
		normType = TicketTypeUnknown
	}
	defLevel, defTTL := defaultTicketLevelAndTTL(normType)
	if level <= 0 {
		level = defLevel
	}
	if ttlTicks < 0 || (ttlTicks == 0 && defTTL > 0) {
		ttlTicks = defTTL
	}
	var nowTick int64
	if s != nil {
		nowTick, _ = s.WorldTime()
	}
	ticket := ChunkTicket{
		Type:           normType,
		Dimension:      normDim,
		ChunkX:         cx,
		ChunkZ:         cz,
		Level:          level,
		CreatedAtTick:  nowTick,
		TTLTicks:       ttlTicks,
		RemainingTicks: ttlTicks,
	}
	if s == nil {
		return ticket
	}
	mgr := s.ticketManager()
	mgr.mu.Lock()
	dimMap := mgr.tickets[normDim]
	if dimMap == nil {
		dimMap = make(map[[2]int32][]ChunkTicket)
		mgr.tickets[normDim] = dimMap
	}
	key := [2]int32{cx, cz}
	list := dimMap[key]
	replaced := false
	for i := range list {
		if list[i].Type == normType && list[i].Level == level {
			list[i] = ticket
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, ticket)
	}
	dimMap[key] = list
	mgr.mu.Unlock()

	s.loadTicketedChunkRadius(normDim, cx, cz, ticketChunkRadius(normType, level))
	return ticket
}

// RemoveChunkTicket removes all tickets of ticketType (or all tickets if
// ticketType == "") at (dim, cx, cz) and returns the number removed.
func (s *Server) RemoveChunkTicket(dim string, cx, cz int32, ticketType string) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	normType := strings.ToLower(strings.TrimSpace(ticketType))
	mgr := s.ticketManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	dimMap := mgr.tickets[normDim]
	if dimMap == nil {
		return 0
	}
	key := [2]int32{cx, cz}
	list := dimMap[key]
	if len(list) == 0 {
		return 0
	}
	if normType == "" {
		delete(dimMap, key)
		return len(list)
	}
	kept := list[:0]
	removed := 0
	for _, t := range list {
		if t.Type == normType {
			removed++
		} else {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(dimMap, key)
	} else {
		dimMap[key] = kept
	}
	return removed
}

// ChunkTicketsAt returns a copy of all active tickets at (dim, cx, cz).
func (s *Server) ChunkTicketsAt(dim string, cx, cz int32) []ChunkTicket {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	mgr := s.ticketManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	dimMap := mgr.tickets[normDim]
	if dimMap == nil {
		return nil
	}
	src := dimMap[[2]int32{cx, cz}]
	if len(src) == 0 {
		return nil
	}
	out := make([]ChunkTicket, len(src))
	copy(out, src)
	return out
}

// EffectiveChunkTicketLevel returns the minimum (strongest) ticket level at
// (dim, cx, cz), including 3x3 radius propagation from level-30 portal tickets,
// or TicketLevelMax+1 if the chunk has no active tickets.
func (s *Server) EffectiveChunkTicketLevel(dim string, cx, cz int32) int {
	if s == nil {
		return TicketLevelMax + 1
	}
	normDim := world.NormalizeDimension(dim)
	best := TicketLevelMax + 1
	if s.IsChunkForceLoaded(normDim, cx, cz) {
		best = TicketLevelForced
	}
	mgr := s.ticketManager()
	mgr.mu.RLock()
	if dimMap := mgr.tickets[normDim]; dimMap != nil {
		for _, t := range dimMap[[2]int32{cx, cz}] {
			if t.Level < best {
				best = t.Level
			}
		}
		for dz := -TicketPortalChunkRadius; dz <= TicketPortalChunkRadius; dz++ {
			for dx := -TicketPortalChunkRadius; dx <= TicketPortalChunkRadius; dx++ {
				if dx == 0 && dz == 0 {
					continue
				}
				dist := int(chunkDistance(cx, cz, cx+dx, cz+dz))
				for _, t := range dimMap[[2]int32{cx + dx, cz + dz}] {
					if int32(dist) <= ticketChunkRadius(t.Type, t.Level) {
						if eff := t.Level + dist; eff < best {
							best = eff
						}
					}
				}
			}
		}
	}
	mgr.mu.RUnlock()
	return best
}

// IsChunkEntityTicking reports whether chunk (cx, cz) in dim is in entity-ticking
// range (either via a ticket with level <= 31, force-loading, or within
// SimulationDistance of an online player in dim).
func (s *Server) IsChunkEntityTicking(dim string, cx, cz int32) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	if s.EffectiveChunkTicketLevel(normDim, cx, cz) <= TicketLevelPlayer {
		return true
	}
	simDist := int32(s.SimulationDistance())
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != normDim {
			continue
		}
		pcx := int32(int64(math.Floor(snap.X)) >> 4)
		pcz := int32(int64(math.Floor(snap.Z)) >> 4)
		if chunkDistance(pcx, pcz, cx, cz) <= simDist {
			return true
		}
	}
	return false
}

// ActiveTicketedChunks returns all chunk coordinates in dim that currently hold
// at least one ticket or are force-loaded.
func (s *Server) ActiveTicketedChunks(dim string) [][2]int32 {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	seen := make(map[[2]int32]bool)
	for _, fc := range s.ForceLoadedChunks(normDim) {
		seen[fc] = true
	}
	mgr := s.ticketManager()
	mgr.mu.RLock()
	if dimMap := mgr.tickets[normDim]; dimMap != nil {
		for k, list := range dimMap {
			if len(list) == 0 {
				continue
			}
			maxRad := int32(0)
			for _, t := range list {
				if r := ticketChunkRadius(t.Type, t.Level); r > maxRad {
					maxRad = r
				}
			}
			for dz := -maxRad; dz <= maxRad; dz++ {
				for dx := -maxRad; dx <= maxRad; dx++ {
					seen[[2]int32{k[0] + dx, k[1] + dz}] = true
				}
			}
		}
	}
	mgr.mu.RUnlock()
	out := make([][2]int32, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}

// TickChunkTickets advances all timed chunk tickets by 1 tick, expires any
// tickets whose RemainingTicks reaches 0, refreshes active in-flight ender
// pearl chunk tickets (level 31, 40 ticks), and keeps all ticketed chunk radii
// actively loaded in their dimension caches. Returns the number of expired tickets.
func (s *Server) TickChunkTickets() int {
	if s == nil {
		return 0
	}
	type ticketLoadReq struct {
		dim    string
		cx, cz int32
		radius int32
	}
	type pearlRefreshReq struct {
		dim  string
		x, z float64
	}
	var toKeepLoaded []ticketLoadReq
	var pearlsToRefresh []pearlRefreshReq

	mgr := s.ticketManager()
	mgr.mu.Lock()
	expired := 0
	for dim, dimMap := range mgr.tickets {
		for key, list := range dimMap {
			kept := list[:0]
			maxRad := int32(0)
			for _, t := range list {
				if t.TTLTicks > 0 {
					t.RemainingTicks--
					if t.RemainingTicks <= 0 {
						expired++
						continue
					}
				}
				if r := ticketChunkRadius(t.Type, t.Level); r > maxRad {
					maxRad = r
				}
				kept = append(kept, t)
			}
			if len(kept) == 0 {
				delete(dimMap, key)
			} else {
				dimMap[key] = kept
				toKeepLoaded = append(toKeepLoaded, ticketLoadReq{
					dim:    dim,
					cx:     key[0],
					cz:     key[1],
					radius: maxRad,
				})
			}
		}
	}
	if len(mgr.enderPearls) > 0 && s.entities != nil {
		for id, ep := range mgr.enderPearls {
			ent := s.entities.Get(id)
			if ent == nil {
				delete(mgr.enderPearls, id)
				continue
			}
			pearlsToRefresh = append(pearlsToRefresh, pearlRefreshReq{
				dim: ent.EffectiveDimension(),
				x:   ent.X,
				z:   ent.Z,
			})
			ep.dim = ent.EffectiveDimension()
		}
	}
	mgr.mu.Unlock()

	for _, req := range toKeepLoaded {
		s.loadTicketedChunkRadius(req.dim, req.cx, req.cz, req.radius)
	}
	for _, pr := range pearlsToRefresh {
		s.RegisterEnderPearlChunkTicket(pr.dim, pr.x, pr.z)
	}
	return expired
}

// SpawnEnderPearlProjectile spawns an in-flight `minecraft:ender_pearl` entity
// thrown by owner in dim at (x, y, z) with velocity (vx, vy, vz) blocks/tick,
// registers an MC 26.1.2 `ender_pearl` chunk ticket (level 31, 40 ticks) at its
// chunk, and tracks it for per-tick cross-chunk flight & landing via
// TickInFlightEnderPearls.
func (s *Server) SpawnEnderPearlProjectile(owner *PlayerSession, dim string, x, y, z, vx, vy, vz float64) int32 {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	typeID := registry.EntityTypeIndex("minecraft:ender_pearl")
	if typeID < 0 {
		typeID = 0
	}
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  "minecraft:ender_pearl",
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
	}
	id := s.entities.Add(ent)
	var ownerUUID [16]byte
	if owner != nil {
		ownerUUID = owner.Profile.UUID
		s.RegisterPlayerEnderPearl(owner, id)
	}
	mgr := s.ticketManager()
	mgr.mu.Lock()
	if mgr.enderPearls == nil {
		mgr.enderPearls = make(map[int32]*inFlightEnderPearl)
	}
	mgr.enderPearls[id] = &inFlightEnderPearl{
		entityID:  id,
		ownerUUID: ownerUUID,
		dim:       normDim,
		vx:        vx,
		vy:        vy,
		vz:        vz,
	}
	mgr.mu.Unlock()

	s.RegisterEnderPearlChunkTicket(normDim, x, z)
	if saved := s.entities.Get(id); saved != nil && s.hasConnectedPlayers() {
		wireEnt := *saved
		wireEnt.VelocityX = clampVelocityShort(vx)
		wireEnt.VelocityY = clampVelocityShort(vy)
		wireEnt.VelocityZ = clampVelocityShort(vz)
		cp := wireEnt.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, &wireEnt))
	}
	return id
}

func (s *Server) playerSessionByUUID(uuid [16]byte) *PlayerSession {
	if s == nil || uuid == ([16]byte{}) {
		return nil
	}
	s.playersMu.RLock()
	sess := s.players[uuid]
	s.playersMu.RUnlock()
	return sess
}

// TickInFlightEnderPearls advances all tracked in-flight `minecraft:ender_pearl`
// projectiles by one game tick, refreshing their MC 26.1.2 `ender_pearl` chunk
// tickets (level 31, 40 ticks) along their trajectory so pearls travelling into
// unloaded chunks load the target chunks, land, and teleport their owner.
// Returns the number of pearls that landed this tick.
func (s *Server) TickInFlightEnderPearls() int {
	if s == nil || s.entities == nil {
		return 0
	}
	mgr := s.ticketManager()
	mgr.mu.Lock()
	if len(mgr.enderPearls) == 0 {
		mgr.mu.Unlock()
		return 0
	}
	pearls := make([]inFlightEnderPearl, 0, len(mgr.enderPearls))
	for _, ep := range mgr.enderPearls {
		if ep != nil {
			pearls = append(pearls, *ep)
		}
	}
	mgr.mu.Unlock()

	landed := 0
	for _, ep := range pearls {
		ent := s.entities.Get(ep.entityID)
		if ent == nil {
			mgr.mu.Lock()
			delete(mgr.enderPearls, ep.entityID)
			mgr.mu.Unlock()
			continue
		}
		owner := s.playerSessionByUUID(ep.ownerUUID)
		if owner != nil && owner.IsDead() && s.EnderPearlsVanishOnDeath() {
			s.entities.Remove(ep.entityID)
			mgr.mu.Lock()
			delete(mgr.enderPearls, ep.entityID)
			mgr.mu.Unlock()
			continue
		}

		dim := ent.EffectiveDimension()
		curX, curY, curZ := ent.X, ent.Y, ent.Z
		nextX := curX + ep.vx
		nextY := curY + ep.vy
		nextZ := curZ + ep.vz

		// Refresh MC 26.1.2 ender_pearl chunk ticket (level 31, 40 ticks) at destination chunk
		// BEFORE querying blocks so unloaded target chunks are actively loaded.
		s.RegisterEnderPearlChunkTicket(dim, nextX, nextZ)
		cache := s.DimensionChunks(dim)

		hit := false
		hitGateway := false
		landX, landY, landZ := nextX, nextY, nextZ
		if cache != nil {
			const substeps = 4
			for step := 1; step <= substeps; step++ {
				t := float64(step) / float64(substeps)
				rx := curX + (nextX-curX)*t
				ry := curY + (nextY-curY)*t
				rz := curZ + (nextZ-curZ)*t
				bx, by, bz := int(math.Floor(rx)), int(math.Floor(ry)), int(math.Floor(rz))
				if by < world.MinY {
					hit = true
					landX, landY, landZ = rx, float64(world.MinY), rz
					break
				}
				if by >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(bx, by, bz)
				if world.IsEndGatewayState(st) {
					hit = true
					hitGateway = true
					landX, landY, landZ = rx, ry, rz
					break
				}
				if !isPassableBlock(st) {
					hit = true
					// Place landing point cleanly just before impact / above floor block.
					prevT := float64(step-1) / float64(substeps)
					landX = curX + (nextX-curX)*prevT
					landY = curY + (nextY-curY)*prevT
					landZ = curZ + (nextZ-curZ)*prevT
					if ep.vy < 0 && int(math.Floor(landY)) > by {
						landY = float64(by + 1)
					}
					break
				}
			}
		}

		ep.age++
		if !hit && ep.age < 600 {
			// Apply vanilla thrown-pearl drag (0.99 air, 0.8 water) and gravity (0.03).
			drag := 0.99
			if cache != nil {
				st := cache.GetBlock(int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ)))
				if st == world.StateWater || world.IsBubbleColumnBlock(st) {
					drag = 0.8
				}
			}
			nvx := ep.vx * drag
			nvy := ep.vy*drag - 0.03
			nvz := ep.vz * drag
			s.entities.Update(ep.entityID, func(e *world.Entity) {
				e.X = nextX
				e.Y = nextY
				e.Z = nextZ
			})
			mgr.mu.Lock()
			if live := mgr.enderPearls[ep.entityID]; live != nil {
				live.dim = dim
				live.vx = nvx
				live.vy = nvy
				live.vz = nvz
				live.age = ep.age
			}
			mgr.mu.Unlock()
			continue
		}

		// Pearl landed (or expired max age): remove entity, refresh landing chunk ticket, teleport owner.
		landed++
		s.RegisterEnderPearlChunkTicket(dim, landX, landZ)
		cp := ent.ChunkPos()
		s.entities.Remove(ep.entityID)
		if s.hasConnectedPlayers() {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{ep.entityID}))
		}
		mgr.mu.Lock()
		delete(mgr.enderPearls, ep.entityID)
		mgr.mu.Unlock()

		if owner != nil && !(owner.IsDead() && s.EnderPearlsVanishOnDeath()) {
			snap := owner.Snapshot()
			travelled := false
			if hitGateway {
				_, travelled = s.CheckEnderPearlGateway(owner, dim, landX, landY, landZ)
			}
			if !travelled {
				if world.NormalizeDimension(snap.Dimension) != dim {
					_ = s.ChangePlayerDimension(owner, dim, landX, landY, landZ, snap.Yaw, snap.Pitch)
				} else {
					_ = s.TeleportPlayer(owner, landX, landY, landZ, snap.Yaw, snap.Pitch)
				}
				if snap.GameMode != GameModeCreative && snap.GameMode != GameModeSpectator {
					s.DamagePlayerWithEffects(owner, 5.0, "fall")
				}
			}
			s.EmitVibration(VibrationEvent{
				Dimension:          dim,
				Type:               GameEventProjectileLand,
				X:                  landX,
				Y:                  landY,
				Z:                  landZ,
				SourceEntityID:     snap.EntityID,
				ProjectileEntityID: ep.entityID,
				Player:             owner,
				BlockOrItemID:      "minecraft:ender_pearl",
			})
		}
	}
	return landed
}

// MigrateVanillaChunkNBT upgrades a vanilla chunk NBT compound (including pre-1.18
// DataVersion < 2844 chunks nested under a "Level" compound and legacy "Sections" /
// "TileEntities" / "Ticks" tags) into the flat 26.1.2 (DataVersion 4790) layout
// expected by world.Store. Returns the migrated compound and its original DataVersion.
func MigrateVanillaChunkNBT(root *nbt.Compound) (migrated *nbt.Compound, originalDataVersion int32, err error) {
	return persistence.MigrateVanillaChunkNBT(root)
}

func currentWorldGeneratorVersion() int32 {
	return persistence.CurrentWorldGeneratorVersion()
}

// ImportVanillaRegionFile reads all chunks in a vanilla region file r.<rx>.<rz>.mca
// from srcRegionDir, migrates their NBT to 26.1.2 (DataVersion 4790) with
// MigrateVanillaChunkNBT, and writes them into the server's region directory.
// Any corrupted chunk entries are caught and counted in recovered without aborting.
func (s *Server) ImportVanillaRegionFile(srcRegionDir string, rx, rz int) (imported int, recovered int, err error) {
	if s == nil || s.cfg.WorldDir == "" {
		return 0, 0, errors.New("server: WorldDir is required to import region files")
	}
	srcRF, err := world.OpenRegion(srcRegionDir, rx, rz)
	if err != nil {
		return 0, 0, err
	}
	defer srcRF.Close()

	dstRegionDir := filepath.Join(s.cfg.WorldDir, "region")
	if err := os.MkdirAll(dstRegionDir, 0o755); err != nil {
		return 0, 0, err
	}
	dstRF, err := world.OpenRegion(dstRegionDir, rx, rz)
	if err != nil {
		return 0, 0, err
	}
	defer dstRF.Close()

	for lz := 0; lz < 32; lz++ {
		for lx := 0; lx < 32; lx++ {
			raw, rErr := srcRF.ReadChunk(lx, lz)
			if errors.Is(rErr, world.ErrChunkNotFound) {
				continue
			}
			if rErr != nil {
				recovered++
				s.recordCorruptedChunkRecovery()
				continue
			}
			_, tag, uErr := nbt.UnmarshalNamed(raw)
			if uErr != nil {
				recovered++
				s.recordCorruptedChunkRecovery()
				continue
			}
			comp, ok := tag.(*nbt.Compound)
			if !ok || comp == nil {
				recovered++
				s.recordCorruptedChunkRecovery()
				continue
			}
			migrated, _, mErr := MigrateVanillaChunkNBT(comp)
			if mErr != nil {
				recovered++
				s.recordCorruptedChunkRecovery()
				continue
			}
			if wErr := dstRF.WriteChunk(lx, lz, nbt.MarshalNamed("", migrated)); wErr != nil {
				recovered++
				s.recordCorruptedChunkRecovery()
				continue
			}
			imported++
		}
	}
	return imported, recovered, nil
}

type serverResilienceState struct {
	corruptedChunksRecovered atomic.Int64
	chunkPanicsRecovered     atomic.Int64
	statusDisabled           atomic.Bool
	driedGhastMu             sync.Mutex
	driedGhasts              map[hopperBlockKey]int
}

// RegisterDriedGhastAt registers a `minecraft:dried_ghast` block at (dim, x, y, z)
// for scheduled hydration ticking via TickDriedGhasts -> TickDriedGhastHydration2612.
// When delayTicks <= 0, defaults to DriedGhastHydrationTickDelay (5000 ticks).
func (s *Server) RegisterDriedGhastAt(dim string, x, y, z int, delayTicks int) {
	if s == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return
	}
	if delayTicks <= 0 {
		delayTicks = DriedGhastHydrationTickDelay
	}
	key := hopperBlockKey{dim: world.NormalizeDimension(dim), x: x, y: y, z: z}
	st := s.resilienceState()
	st.driedGhastMu.Lock()
	if st.driedGhasts == nil {
		st.driedGhasts = make(map[hopperBlockKey]int)
	}
	st.driedGhasts[key] = delayTicks
	st.driedGhastMu.Unlock()
}

// TickDriedGhasts advances all registered `minecraft:dried_ghast` blocks by 1
// server tick, invoking TickDriedGhastHydration2612 whenever a block's hydration
// interval expires and updating the world block state (or clearing the entry
// once a baby Happy Ghast spawns or the block is removed/fully dried).
func (s *Server) TickDriedGhasts() int {
	if s == nil {
		return 0
	}
	st := s.core.resilience.Load()
	if st == nil {
		return 0
	}
	st.driedGhastMu.Lock()
	if len(st.driedGhasts) == 0 {
		st.driedGhastMu.Unlock()
		return 0
	}
	var due []hopperBlockKey
	for k, rem := range st.driedGhasts {
		rem--
		if rem <= 0 {
			due = append(due, k)
		} else {
			st.driedGhasts[k] = rem
		}
	}
	st.driedGhastMu.Unlock()

	if len(due) == 0 {
		return 0
	}
	ticked := 0
	for _, k := range due {
		cache := s.DimensionChunks(k.dim)
		if cache == nil {
			continue
		}
		blk := cache.GetBlock(k.x, k.y, k.z)
		name, props, ok := world.BlockStateProperties(blk)
		if !ok || name != DriedGhastBlockName {
			st.driedGhastMu.Lock()
			delete(st.driedGhasts, k)
			st.driedGhastMu.Unlock()
			continue
		}
		waterlogged := props["waterlogged"] == "true"
		hydration, _ := strconv.Atoi(props["hydration"])
		facing := props["facing"]
		if facing == "" {
			facing = "north"
		}
		nextHyd, ghastlingID, _ := s.TickDriedGhastHydration2612(k.dim, k.x, k.y, k.z, waterlogged, hydration, facing)
		ticked++
		if ghastlingID > 0 {
			st.driedGhastMu.Lock()
			delete(st.driedGhasts, k)
			st.driedGhastMu.Unlock()
			continue
		}
		if nextHyd != hydration {
			wlStr := "false"
			if waterlogged {
				wlStr = "true"
			}
			if nextState, ok := world.BlockStateByName(DriedGhastBlockName, map[string]string{
				"facing":      facing,
				"hydration":   strconv.Itoa(nextHyd),
				"waterlogged": wlStr,
			}); ok {
				cache.SetBlock(k.x, k.y, k.z, nextState)
				s.broadcastMobBlockUpdate(k.dim, k.x, k.y, k.z, nextState)
			}
		}
		if !waterlogged && nextHyd <= 0 {
			st.driedGhastMu.Lock()
			delete(st.driedGhasts, k)
			st.driedGhastMu.Unlock()
		} else {
			st.driedGhastMu.Lock()
			if _, stillTracked := st.driedGhasts[k]; stillTracked {
				st.driedGhasts[k] = DriedGhastHydrationTickDelay
			}
			st.driedGhastMu.Unlock()
		}
	}
	return ticked
}

// StatusEnabled reports whether the server responds to Server List Ping status requests.
func (s *Server) StatusEnabled() bool {
	if s == nil {
		return true
	}
	return !s.resilienceState().statusDisabled.Load()
}

// SetStatusEnabled enables or disables Server List Ping status responses at runtime.
func (s *Server) SetStatusEnabled(enabled bool) {
	if s == nil {
		return
	}
	s.resilienceState().statusDisabled.Store(!enabled)
	s.aclMu.Lock()
	s.cfg.EnableStatus = enabled
	s.aclMu.Unlock()
}

func (s *Server) resilienceState() *serverResilienceState {
	if s == nil {
		return &serverResilienceState{}
	}
	return loadOrInitCore(&s.core.resilience, func() *serverResilienceState {
		return &serverResilienceState{}
	})
}

func (s *Server) recordCorruptedChunkRecovery() {
	if s != nil {
		s.resilienceState().corruptedChunksRecovered.Add(1)
	}
}

// CorruptedChunksRecovered returns the total number of corrupted chunks or
// chunk panics recovered by the server without crashing.
func (s *Server) CorruptedChunksRecovered() int64 {
	if s == nil {
		return 0
	}
	st := s.resilienceState()
	return st.corruptedChunksRecovered.Load() + st.chunkPanicsRecovered.Load()
}

// SafeRunChunkCallback runs fn for chunk (dim, cx, cz) inside a panic-recovery
// boundary so a malformed chunk or block entity cannot crash the server process.
func (s *Server) SafeRunChunkCallback(dim string, cx, cz int32, fn func()) (recovered bool, err error) {
	if fn == nil {
		return false, nil
	}
	defer func() {
		if r := recover(); r != nil {
			recovered = true
			err = fmt.Errorf("server: recovered panic in chunk (%s, %d, %d): %v", world.NormalizeDimension(dim), cx, cz, r)
			if s != nil {
				s.resilienceState().chunkPanicsRecovered.Add(1)
			}
		}
	}()
	fn()
	return false, nil
}

// SafeLoadOrRecoverChunk loads chunk (cx, cz) from the server's store (including
// migrating vanilla chunks if needed). If the stored chunk is corrupted or panics
// during decoding, SafeLoadOrRecoverChunk catches the failure, increments the
// recovery counter, regenerates a clean replacement chunk, persists it over the
// damaged slot, and returns recovered=true without crashing the server.
func (s *Server) SafeLoadOrRecoverChunk(dim string, cx, cz int32) (ch *world.Chunk, recovered bool, err error) {
	if s == nil {
		return nil, false, errors.New("server: nil server")
	}
	normDim := world.NormalizeDimension(dim)
	var targetStore *world.Store
	if s.store != nil {
		if normDim == world.DimensionOverworld {
			targetStore = s.store
		} else if ds, dErr := s.store.DimensionStore(normDim); dErr == nil {
			targetStore = ds
		}
	}

	regenerate := func() (*world.Chunk, error) {
		var gen world.Generator
		switch normDim {
		case world.DimensionNether:
			gen, _ = world.NewNetherGenerators(s.cfg.WorldSeed)
		case world.DimensionEnd:
			gen, _ = world.NewEndGenerators(s.cfg.WorldSeed)
		default:
			gen, _ = world.NewVanillaRegionGenerators(s.cfg.WorldSeed)
		}
		fresh := gen(cx, cz)
		if targetStore != nil && fresh != nil {
			_ = targetStore.SaveChunk(fresh)
		}
		return fresh, nil
	}

	defer func() {
		if r := recover(); r != nil {
			s.resilienceState().chunkPanicsRecovered.Add(1)
			recovered = true
			ch, err = regenerate()
		}
	}()

	if targetStore != nil {
		loaded, lErr := targetStore.LoadChunk(cx, cz)
		if lErr == nil && loaded != nil {
			return loaded, false, nil
		}
		if errors.Is(lErr, world.ErrChunkNotFound) {
			// Check if a vanilla chunk without RegionIOGeneratorVersion exists on disk.
			if vLoaded, vErr := targetStore.LoadVanillaChunk(cx, cz); vErr == nil && vLoaded != nil {
				_ = targetStore.SaveChunk(vLoaded)
				return vLoaded, false, nil
			}
		} else if lErr != nil {
			// Corrupted chunk on disk! Recover by regenerating and overwriting.
			s.recordCorruptedChunkRecovery()
			fresh, gErr := regenerate()
			return fresh, true, gErr
		}
	}

	fresh, gErr := regenerate()
	return fresh, false, gErr
}

// TickPhaseDurations records the wall-clock duration spent in each phase of a tick.
type TickPhaseDurations struct {
	TimeWeather   time.Duration
	ChunkTickets  time.Duration
	BlockTicks    time.Duration
	BlockEntities time.Duration
	Entities      time.Duration
	WorldBorder   time.Duration
	Total         time.Duration
}

// TickMetricsSnapshot provides a concurrency-safe summary of server tick performance.
type TickMetricsSnapshot struct {
	TotalTicks       int64
	AverageMSPT      float64
	MinMSPT          float64
	MaxMSPT          float64
	P50MSPT          float64
	P95MSPT          float64
	P99MSPT          float64
	TPS              float64
	OverloadWarnings int64
	SkippedTicks     int64
	LastPhaseOrder   []string
	LastPhases       TickPhaseDurations
}

// RecordTickOverload evaluates a tick loop lag duration against vanilla's 2000ms
// overload warning threshold ("Can't keep up! Is the server overloaded?"),
// recording skipped ticks (behind / 50ms) when behind >= 2000ms into the
// server's unified serverAntiCheatProfiler.
func (s *Server) RecordTickOverload(behind time.Duration) (warned bool, skipped int64) {
	if s == nil || behind < 2*time.Second {
		return false, 0
	}
	skipped = int64(behind / (50 * time.Millisecond))
	s.antiCheatProfiler().recordTickOverload(skipped)
	return true, skipped
}

// StepServerTick executes one complete server tick in deterministic phase order
// via the unified tickOnce engine and returns the updated rolling tick metrics.
func (s *Server) StepServerTick(rng *rand.Rand) TickMetricsSnapshot {
	if s == nil {
		return TickMetricsSnapshot{}
	}
	_ = s.tickOnce(rng)
	return s.TickMetrics()
}

// TickMetrics returns a snapshot of the server's rolling tick performance
// metrics from the unified serverAntiCheatProfiler.
func (s *Server) TickMetrics() TickMetricsSnapshot {
	if s == nil {
		return TickMetricsSnapshot{TPS: 20.0}
	}
	return s.antiCheatProfiler().snapshotMetrics()
}

// TickThunderstormChunkLightning executes vanilla ServerLevel.tickThunder lightning
// strike logic for Overworld chunk (cx, cz) when it is thundering: picks a random
// column in the chunk (or uses (cx*16+8, cz*16+8) when rng is nil), resolves the
// surface strike Y (and any lightning rod redirection within 128 blocks), and spawns
// a lightning bolt (plus optional skeleton trap horse on natural unredirected strikes).
func (s *Server) TickThunderstormChunkLightning(cx, cz int32, rng *rand.Rand) (boltID int32, strikePos [3]float64, struck bool) {
	if s == nil || !s.IsThundering() {
		return 0, [3]float64{}, false
	}
	cache := s.DimensionChunks(world.DimensionOverworld)
	if cache == nil {
		return 0, [3]float64{}, false
	}
	ox := int(cx) * 16
	oz := int(cz) * 16
	lx, lz := 8, 8
	if rng != nil {
		v := rng.Intn(256)
		lx = v & 15
		lz = (v >> 4) & 15
	}
	bx := ox + lx
	bz := oz + lz
	by := world.FlatSurfaceY + 1
	if safeY, ok := cache.SafeSpawnY(bx, bz); ok {
		by = safeY
	}
	// Check if precipitation is blocked (e.g. dry biome like desert/savanna) unless redirected to a lightning rod.
	biomeName := biomeResourceNameByID(cache.GetBiomeAt(bx, by, bz))
	if strings.Contains(biomeName, "desert") || strings.Contains(biomeName, "savanna") || strings.Contains(biomeName, "badlands") {
		if _, _, _, redir := s.RedirectLightningToCopperRod(world.DimensionOverworld, bx, by, bz, 128); !redir {
			return 0, [3]float64{}, false
		}
	}
	id, sx, sy, sz, _ := s.SpawnLightningBolt(world.DimensionOverworld, float64(bx)+0.5, float64(by), float64(bz)+0.5, rng)
	if id <= 0 {
		return 0, [3]float64{}, false
	}
	var boltUUID [16]byte
	if s.entities != nil {
		if bolt := s.entities.Get(id); bolt != nil {
			boltUUID = bolt.UUID
		}
	}
	s.ApplyLightningEntityConversions(world.DimensionOverworld, sx, sy, sz, boltUUID)
	return id, [3]float64{sx, sy, sz}, true
}

// StrikeLightning spawns a lightning bolt at (dimension, x, y, z) via
// SpawnLightningBolt and applies all vanilla 26.1.2 lightning mob conversions
// (Creeper -> Charged, Villager -> Witch, Pig -> Zombified Piglin, Mooshroom
// red/brown toggle, Copper Golem deoxidize) to entities near the strike point.
func (s *Server) StrikeLightning(dimension string, x, y, z float64, rng *rand.Rand) (boltID int32, strikePos [3]float64, struck bool) {
	if s == nil {
		return 0, [3]float64{}, false
	}
	normDim := world.NormalizeDimension(dimension)
	id, sx, sy, sz, _ := s.SpawnLightningBolt(normDim, x, y, z, rng)
	if id <= 0 {
		return 0, [3]float64{}, false
	}
	var boltUUID [16]byte
	if s.entities != nil {
		if bolt := s.entities.Get(id); bolt != nil {
			boltUUID = bolt.UUID
		}
	}
	s.ApplyLightningEntityConversions(normDim, sx, sy, sz, boltUUID)
	return id, [3]float64{sx, sy, sz}, true
}

// ApplyLightningEntityConversions scans entities near a lightning bolt strike at
// (strikeX, strikeY, strikeZ) in dimension and applies vanilla 26.1.2 lightning
// conversions:
//   - Creeper -> Charged Creeper (`OnLightningStrikeCreeper`)
//   - Villager -> Witch (`OnVillagerStruckByLightning`)
//   - Pig -> Zombified Piglin (`OnPigStruckByLightning`)
//   - Mooshroom -> Red/Brown toggle (`OnMooshroomStruckByLightning`, deduplicated by boltUUID)
//   - Copper Golem -> Deoxidize one stage (`OnCopperGolemStruckByLightning`)
func (s *Server) ApplyLightningEntityConversions(dimension string, strikeX, strikeY, strikeZ float64, boltUUID [16]byte) int {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	allEnts := s.entities.AppendAll(nil)
	converted := 0
	for i := range allEnts {
		ent := &allEnts[i]
		if ent.EffectiveDimension() != normDim || ent.IsItem() || ent.IsExperienceOrb() {
			continue
		}
		dx := math.Abs(ent.X - strikeX)
		dy := ent.Y - strikeY
		dz := math.Abs(ent.Z - strikeZ)
		if dx > CreeperLightningStrikeRadius || dz > CreeperLightningStrikeRadius || dy < -3.0 || dy > 6.0 {
			continue
		}
		switch canonicalNameFast(ent.TypeName) {
		case MobTypeCreeper:
			if s.OnLightningStrikeCreeper(ent.ID) {
				converted++
			}
		case MobTypeVillager:
			if _, ok := s.OnVillagerStruckByLightning(ent.ID); ok {
				converted++
			}
		case MobTypePig:
			if _, ok := s.OnPigStruckByLightning(ent.ID); ok {
				converted++
			}
		case MobTypeMooshroom:
			if _, ok := s.OnMooshroomStruckByLightning(ent.ID, boltUUID); ok {
				converted++
			}
		case MobTypeCopperGolem:
			if _, ok := s.OnCopperGolemStruckByLightning(ent.ID); ok {
				converted++
			}
		}
	}
	return converted
}

func biomeResourceNameByID(id uint16) string {
	for _, reg := range registry.Synced() {
		if reg.Name == "minecraft:worldgen/biome" {
			if int(id) < len(reg.Entries) {
				return reg.Entries[id]
			}
			break
		}
	}
	return "minecraft:plains"
}

func stringsToNBTList(items []string) nbt.List {
	return persistence.StringsToNBTList(items)
}

func nbtStringVal(c *nbt.Compound, key string) (string, bool) {
	return persistence.StringTag(c, key)
}

func nbtBoolVal(c *nbt.Compound, key string) (bool, bool) {
	return persistence.BoolVal(c, key)
}

func nbtStringSlice(c *nbt.Compound, key string) ([]string, bool) {
	return persistence.StringSlice(c, key)
}
