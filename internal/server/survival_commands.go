// Server command helpers: /kill, /damage, /summon, /playsound, /stopsound,
// /particle, datapack functions and /schedule, /forceload chunks, /tick control,
// player/IP bans, kicks, transfers, and /data command storage.
package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// KillPlayerCommand kills session via /kill (generic_kill), bypassing Creative
// and Spectator invulnerability.
func (s *Server) KillPlayerCommand(session *PlayerSession) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	session.mu.Lock()
	prevMode := session.gameMode
	if prevMode == GameModeCreative || prevMode == GameModeSpectator {
		session.gameMode = GameModeSurvival
	}
	hp := session.health
	if hp <= 0 {
		hp = 20
		session.health = 20
	}
	session.mu.Unlock()

	killed := s.DamagePlayer(session, hp+1000, "generic_kill")
	if prevMode == GameModeCreative || prevMode == GameModeSpectator {
		session.mu.Lock()
		if !s.IsHardcore() {
			session.gameMode = prevMode
		}
		session.mu.Unlock()
	}
	return killed
}

// KillEntityCommand removes a non-player entity via /kill and broadcasts its removal.
func (s *Server) KillEntityCommand(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.SetMobHealth(entityID, 0)
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	return true
}

// DamageEntityCommand applies amount damage to a non-player entity via /damage.
func (s *Server) DamageEntityCommand(entityID int32, amount float32) bool {
	if s == nil || s.entities == nil || entityID <= 0 || amount < 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayHurtAnimation, EncodeHurtAnimation(entityID, 0))
	curHP := s.MobHealth(entityID)
	if curHP > 0 {
		rem := curHP - amount
		if rem <= 0 {
			s.SetMobHealth(entityID, 0)
			s.entities.Remove(entityID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{entityID}))
		} else {
			s.SetMobHealth(entityID, rem)
		}
		return true
	}
	if amount > 0 && ent.IsItem() {
		s.entities.Remove(entityID)
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	}
	return true
}

// SummonEntityCommand spawns an entity of typeName at (x, y, z) in dim for /summon.
func (s *Server) SummonEntityCommand(dim, typeName string, x, y, z float64) (*world.Entity, error) {
	if s == nil || s.entities == nil {
		return nil, errors.New("entity manager unavailable")
	}
	normDim := world.NormalizeDimension(dim)
	normType := strings.ToLower(strings.TrimSpace(typeName))
	if !strings.Contains(normType, ":") {
		normType = "minecraft:" + normType
	}
	if IsVehicleEntity(normType) {
		_, vEnt := s.SpawnVehicle(normDim, normType, x, y, z, 0)
		if vEnt != nil {
			return vEnt, nil
		}
	}
	if normType == "minecraft:lightning_bolt" {
		boltID, _, _, _, _ := s.SpawnLightningBolt(normDim, x, y, z, nil)
		if ent := s.entities.Get(boltID); ent != nil {
			return ent, nil
		}
	}
	if normType == "minecraft:tnt" {
		tntID := s.SpawnPrimedTNTWithFuse(normDim, x, y, z, DefaultPrimedTNTFuseTicks, nil)
		if ent := s.entities.Get(tntID); ent != nil {
			return ent, nil
		}
	}
	if normType == "minecraft:player" || normType == "minecraft:fishing_bobber" {
		return nil, fmt.Errorf("Unable to summon %s", typeName)
	}
	if mobID, err := s.SpawnMobInDimension(normDim, x, y, z, normType); err == nil && mobID > 0 {
		if ent := s.entities.Get(mobID); ent != nil {
			return ent, nil
		}
	}
	typeID := ResolveEntityTypeID(normType)
	if typeID < 0 {
		return nil, fmt.Errorf("Unknown entity type %q", typeName)
	}
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  normType,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	}
	id := s.entities.Add(ent)
	s.SetMobHealth(id, 20.0)
	saved := s.entities.Get(id)
	if saved != nil {
		cp := saved.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
	}
	return saved, nil
}

// PlayStopSoundCB is ClientboundStopSoundPacket (0x77 in protocol 775).
const PlayStopSoundCB int32 = protocol.PlayStopSound

// SendPacketToPlayer sends an encoded Play packet directly to session when connected.
func (s *Server) SendPacketToPlayer(session *PlayerSession, packetID int32, payload []byte) error {
	if session == nil || session.send == nil {
		return nil
	}
	return session.send(packetID, payload)
}

// PlayTransferCB is ClientboundTransferPacket (0x81 in protocol 775).
const PlayTransferCB int32 = protocol.PlayTransfer

// ErrPlayerBanned is returned when a banned player attempts to join.
var ErrPlayerBanned = errors.New("server: player is banned from this server")

// ParseSoundSource parses a vanilla sound source name into its SoundSource enum index.
func ParseSoundSource(name string) (int32, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "master":
		return SoundSourceMaster, true
	case "music":
		return SoundSourceMusic, true
	case "record", "records":
		return SoundSourceRecords, true
	case "weather":
		return SoundSourceWeather, true
	case "block", "blocks":
		return SoundSourceBlocks, true
	case "hostile":
		return SoundSourceHostile, true
	case "neutral":
		return SoundSourceNeutral, true
	case "player", "players":
		return SoundSourcePlayers, true
	case "ambient":
		return SoundSourceAmbient, true
	case "voice":
		return SoundSourceVoice, true
	case "ui":
		return SoundSourceUI, true
	default:
		return SoundSourceMaster, false
	}
}

// SendPlaySoundToPlayer sends a ClientboundSoundPacket directly to session.
func (s *Server) SendPlaySoundToPlayer(session *PlayerSession, soundName string, source int32, x, y, z float64, volume, pitch float32, seed int64) {
	if session == nil || session.send == nil {
		return
	}
	name := strings.ToLower(strings.TrimSpace(soundName))
	if !strings.Contains(name, ":") {
		name = "minecraft:" + name
	}
	_ = session.send(PlaySoundPacketID, EncodeSoundPacket(name, source, x, y, z, volume, pitch, seed))
}

// EncodeStopSoundPacket encodes a ClientboundStopSoundPacket (0x76 in protocol 775).
func EncodeStopSoundPacket(hasSource bool, source int32, soundName string) []byte {
	var flags byte
	if hasSource {
		flags |= 0x01
	}
	if soundName != "" {
		flags |= 0x02
	}
	w := protocol.NewWriter(32)
	w.Byte(flags)
	if hasSource {
		w.VarInt(source)
	}
	if soundName != "" {
		name := strings.ToLower(strings.TrimSpace(soundName))
		if !strings.Contains(name, ":") {
			name = "minecraft:" + name
		}
		w.String(name)
	}
	return w.Bytes()
}

// SendStopSoundToPlayer sends a ClientboundStopSoundPacket directly to session.
func (s *Server) SendStopSoundToPlayer(session *PlayerSession, hasSource bool, source int32, soundName string) {
	if session == nil || session.send == nil {
		return
	}
	_ = session.send(PlayStopSoundCB, EncodeStopSoundPacket(hasSource, source, soundName))
}

var vanillaParticleIDs = map[string]int32{
	"minecraft:angry_villager":          0,
	"minecraft:Bubble":                  4,
	"minecraft:bubble":                  4,
	"minecraft:cloud":                   7,
	"minecraft:crit":                    8,
	"minecraft:damage_indicator":        9,
	"minecraft:dragon_breath":           10,
	"minecraft:enchant":                 17,
	"minecraft:end_rod":                 18,
	"minecraft:explosion":               20,
	"minecraft:explosion_emitter":       19,
	"minecraft:firework":                24,
	"minecraft:flame":                   26,
	"minecraft:happy_villager":          34,
	"minecraft:heart":                   35,
	"minecraft:instant_effect":          36,
	"minecraft:large_smoke":             41,
	"minecraft:lava":                    42,
	"minecraft:mycelium":                43,
	"minecraft:nautilus":                44,
	"minecraft:note":                    ParticleTypeNoteID,
	"minecraft:poof":                    46,
	"minecraft:portal":                  47,
	"minecraft:rain":                    48,
	"minecraft:smoke":                   50,
	"minecraft:white_smoke":             51,
	"minecraft:sneeze":                  52,
	"minecraft:spit":                    53,
	"minecraft:squid_ink":               54,
	"minecraft:sweep_attack":            55,
	"minecraft:totem_of_undying":        56,
	"minecraft:witch":                   60,
	"minecraft:soul_fire_flame":         30,
	"minecraft:soul":                    31,
	"minecraft:campfire_cosy_smoke":     64,
	"minecraft:campfire_signal_smoke":   65,
	"minecraft:Ash":                     70,
	"minecraft:ash":                     70,
	"minecraft:crimson_spore":           71,
	"minecraft:warped_spore":            72,
	"minecraft:reverse_portal":          77,
	"minecraft:white_ash":               78,
	"minecraft:snowflake":               87,
	"minecraft:sonic_boom":              91,
	"minecraft:sculk_soul":              92,
	"minecraft:trial_spawner_detection": 102,
}

// EncodeGenericParticlePacket encodes a ClientboundLevelParticlesPacket (0x2f) for a simple particle.
func EncodeGenericParticlePacket(particleName string, x, y, z float64, dx, dy, dz, speed float32, count int32, force bool) []byte {
	norm := strings.ToLower(strings.TrimSpace(particleName))
	if !strings.Contains(norm, ":") {
		norm = "minecraft:" + norm
	}
	pid, ok := vanillaParticleIDs[norm]
	if !ok {
		pid = 50 // default to minecraft:smoke for unknown simple particle names
	}
	w := protocol.NewWriter(64)
	w.Bool(force)
	w.Bool(force)
	w.Float64(x)
	w.Float64(y)
	w.Float64(z)
	w.Float32(dx)
	w.Float32(dy)
	w.Float32(dz)
	w.Float32(speed)
	w.Int32(count)
	w.VarInt(pid)
	return w.Bytes()
}

// SendParticleToPlayer sends a ClientboundLevelParticlesPacket to session.
func (s *Server) SendParticleToPlayer(session *PlayerSession, particleName string, x, y, z float64, dx, dy, dz, speed float32, count int32, force bool) {
	if session == nil || session.send == nil {
		return
	}
	_ = session.send(PlayLevelParticlesCB, EncodeGenericParticlePacket(particleName, x, y, z, dx, dy, dz, speed, count, force))
}

// BanEntry represents a player or IP ban entry.
type BanEntry struct {
	Target string
	Reason string
}

// ScheduledFunctionEntry represents a pending /schedule function task.
type ScheduledFunctionEntry struct {
	Function      string
	ExecuteAtTick int64
}

func normalizeFunctionName(name string) string {
	n := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "#")))
	if n == "" {
		return ""
	}
	if !strings.Contains(n, ":") {
		n = "minecraft:" + n
	}
	return n
}

func cleanFunctionLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "/") {
			line = strings.TrimSpace(line[1:])
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// RegisterFunction registers a command function (.mcfunction) under name.
func (s *Server) RegisterFunction(name string, lines []string) {
	if s == nil {
		return
	}
	norm := normalizeFunctionName(name)
	if norm == "" {
		return
	}
	cleaned := cleanFunctionLines(lines)
	aux := s.cmdAux()
	aux.mu.Lock()
	aux.functions[norm] = cleaned
	aux.mu.Unlock()
}

// GetFunction returns the command lines for function name, checking in-memory
// registered functions first and then <WorldDir>/datapacks/*/data/<ns>/function(s)/<path>.mcfunction.
func (s *Server) GetFunction(name string) ([]string, bool) {
	if s == nil {
		return nil, false
	}
	norm := normalizeFunctionName(name)
	if norm == "" {
		return nil, false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	lines, ok := aux.functions[norm]
	aux.mu.RUnlock()
	if ok {
		cp := make([]string, len(lines))
		copy(cp, lines)
		return cp, true
	}
	if s.cfg.WorldDir != "" {
		parts := strings.SplitN(norm, ":", 2)
		if len(parts) == 2 {
			ns, relPath := parts[0], filepath.FromSlash(parts[1]+".mcfunction")
			for _, subDir := range []string{"function", "functions"} {
				pattern := filepath.Join(s.cfg.WorldDir, "datapacks", "*", "data", ns, subDir, relPath)
				if matches, err := filepath.Glob(pattern); err == nil && len(matches) > 0 {
					if raw, err := os.ReadFile(matches[len(matches)-1]); err == nil {
						parsed := cleanFunctionLines(strings.Split(string(raw), "\n"))
						s.RegisterFunction(norm, parsed)
						return parsed, true
					}
				}
			}
		}
	}
	return nil, false
}

// FunctionNames returns all registered function identifiers sorted alphabetically.
func (s *Server) FunctionNames() []string {
	if s == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	out := make([]string, 0, len(aux.functions))
	for k := range aux.functions {
		out = append(out, k)
	}
	aux.mu.RUnlock()
	sort.Strings(out)
	return out
}

// ScheduleFunction schedules a function to run at WorldAge() + delayTicks.
// When appendMode is false ("replace"), existing schedules for the same function are replaced.
func (s *Server) ScheduleFunction(name string, delayTicks int64, appendMode bool) (int64, error) {
	if s == nil {
		return 0, errors.New("server unavailable")
	}
	if delayTicks <= 0 {
		return 0, errors.New("Time cannot be 0 ticks or negative")
	}
	norm := normalizeFunctionName(name)
	if norm == "" {
		return 0, errors.New("Invalid function name")
	}
	now, _ := s.WorldTime()
	targetTick := now + delayTicks
	aux := s.cmdAux()
	aux.mu.Lock()
	if !appendMode {
		filtered := aux.schedules[:0]
		for _, e := range aux.schedules {
			if e.Function != norm {
				filtered = append(filtered, e)
			}
		}
		aux.schedules = filtered
	}
	aux.schedules = append(aux.schedules, ScheduledFunctionEntry{
		Function:      norm,
		ExecuteAtTick: targetTick,
	})
	sort.SliceStable(aux.schedules, func(i, j int) bool {
		return aux.schedules[i].ExecuteAtTick < aux.schedules[j].ExecuteAtTick
	})
	aux.mu.Unlock()
	return targetTick, nil
}

// ClearScheduledFunction removes all pending schedules for function name, returning the count removed.
func (s *Server) ClearScheduledFunction(name string) int {
	if s == nil {
		return 0
	}
	norm := normalizeFunctionName(name)
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	removed := 0
	filtered := aux.schedules[:0]
	for _, e := range aux.schedules {
		if e.Function == norm {
			removed++
		} else {
			filtered = append(filtered, e)
		}
	}
	aux.schedules = filtered
	return removed
}

// ScheduledFunctions returns a copy of all pending scheduled function entries.
func (s *Server) ScheduledFunctions() []ScheduledFunctionEntry {
	if s == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	out := make([]ScheduledFunctionEntry, len(aux.schedules))
	copy(out, aux.schedules)
	return out
}

// PopDueScheduledFunctions removes and returns all scheduled function names whose
// ExecuteAtTick <= current WorldAge().
func (s *Server) PopDueScheduledFunctions() []string {
	if s == nil {
		return nil
	}
	now, _ := s.WorldTime()
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	if len(aux.schedules) == 0 {
		return nil
	}
	var due []string
	var rem []ScheduledFunctionEntry
	for _, e := range aux.schedules {
		if e.ExecuteAtTick <= now {
			due = append(due, e.Function)
		} else {
			rem = append(rem, e)
		}
	}
	aux.schedules = rem
	return due
}

// SetScheduledFunctionRunner registers a callback invoked by RunDueScheduledFunctions.
func (s *Server) SetScheduledFunctionRunner(runner func(fnName string)) {
	if s == nil {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	aux.scheduledRunner = runner
	aux.mu.Unlock()
}

// RunDueScheduledFunctions pops and executes all scheduled functions due at or before WorldAge().
func (s *Server) RunDueScheduledFunctions() int {
	if s == nil {
		return 0
	}
	due := s.PopDueScheduledFunctions()
	if len(due) == 0 {
		return 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	runner := aux.scheduledRunner
	aux.mu.RUnlock()
	if runner != nil {
		for _, fn := range due {
			runner(fn)
		}
	}
	return len(due)
}

// SetChunkForceLoaded sets or clears the force-loaded status of chunk (cx, cz) in dim.
func (s *Server) SetChunkForceLoaded(dim string, cx, cz int32, forced bool) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	aux := s.cmdAux()
	aux.mu.Lock()
	m := aux.forceLoadedChunks[normDim]
	if m == nil {
		m = make(map[[2]int32]bool)
		aux.forceLoadedChunks[normDim] = m
	}
	key := [2]int32{cx, cz}
	changed := false
	if forced {
		if !m[key] {
			m[key] = true
			changed = true
		}
	} else {
		if m[key] {
			delete(m, key)
			changed = true
		}
	}
	aux.mu.Unlock()
	if forced {
		s.AddChunkTicket(normDim, cx, cz, TicketTypeForced, TicketLevelForced, 0)
		if cache := s.DimensionChunks(normDim); cache != nil {
			_ = cache.GetBlock(int(cx)*16, 64, int(cz)*16)
		}
	} else {
		s.RemoveChunkTicket(normDim, cx, cz, TicketTypeForced)
	}
	if changed {
		_ = s.SaveForceLoadedChunksFile()
	}
	return changed
}

// IsChunkForceLoaded reports whether chunk (cx, cz) in dim is force-loaded.
func (s *Server) IsChunkForceLoaded(dim string, cx, cz int32) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.forceLoadedChunks[normDim]
	return m != nil && m[[2]int32{cx, cz}]
}

// ForceLoadedChunks returns all force-loaded chunk coordinates in dim.
func (s *Server) ForceLoadedChunks(dim string) [][2]int32 {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.forceLoadedChunks[normDim]
	out := make([][2]int32, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ClearForceLoadedChunks removes all force-loaded chunks in dim.
func (s *Server) ClearForceLoadedChunks(dim string) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	aux := s.cmdAux()
	aux.mu.Lock()
	old := aux.forceLoadedChunks[normDim]
	coords := make([][2]int32, 0, len(old))
	for k := range old {
		coords = append(coords, k)
	}
	n := len(old)
	delete(aux.forceLoadedChunks, normDim)
	aux.mu.Unlock()
	for _, c := range coords {
		s.RemoveChunkTicket(normDim, c[0], c[1], TicketTypeForced)
	}
	if n > 0 {
		_ = s.SaveForceLoadedChunksFile()
	}
	return n
}

// TickState returns the current tick rate, frozen status, step ticks, and sprint ticks.
func (s *Server) TickState() (rate float32, frozen bool, stepTicks, sprintTicks int) {
	if s == nil {
		return 20.0, false, 0, 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	return aux.tickRate, aux.tickFrozen, aux.tickStepTicks, aux.tickSprintTicks
}

// SetTickRate updates the target server tick rate (1..10000 TPS).
func (s *Server) SetTickRate(rate float32) {
	if s == nil {
		return
	}
	if rate < 1.0 {
		rate = 1.0
	}
	if rate > 10000.0 {
		rate = 10000.0
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	aux.tickRate = rate
	aux.mu.Unlock()
	s.notifyTickControlChanged()
}

// SetTickFrozen sets whether the server tick loop is frozen.
func (s *Server) SetTickFrozen(frozen bool) {
	if s == nil {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	aux.tickFrozen = frozen
	if !frozen {
		aux.tickStepTicks = 0
	}
	aux.mu.Unlock()
	s.notifyTickControlChanged()
}

// StepServerTicks schedules ticks to advance while frozen (or stops stepping when ticks == 0).
func (s *Server) StepServerTicks(ticks int) bool {
	if s == nil {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if ticks > 0 && !aux.tickFrozen {
		aux.mu.Unlock()
		return false
	}
	aux.tickStepTicks = ticks
	aux.mu.Unlock()
	s.notifyTickControlChanged()
	return true
}

// SprintServerTicks schedules ticks to sprint at maximum speed (or stops sprinting when ticks == 0).
func (s *Server) SprintServerTicks(ticks int) (wasActive bool) {
	if s == nil {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	wasActive = aux.tickSprintTicks > 0
	aux.tickSprintTicks = ticks
	aux.mu.Unlock()
	s.notifyTickControlChanged()
	return wasActive
}

// peekTickControl inspects the current /tick state without decrementing any
// pending step or sprint counter.
func (s *Server) peekTickControl() (tickControlAction, float32) {
	if s == nil {
		return tickControlNormal, 20.0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	rate := aux.tickRate
	if rate <= 0 {
		rate = 20.0
	}
	if aux.tickSprintTicks > 0 {
		return tickControlSprint, rate
	}
	if aux.tickFrozen {
		if aux.tickStepTicks > 0 {
			return tickControlStep, rate
		}
		return tickControlFrozen, rate
	}
	return tickControlNormal, rate
}

// consumeTickControl atomically inspects and decrements any pending /tick step
// or sprint counter for one iteration of the unified tick loop.
func (s *Server) consumeTickControl() (tickControlAction, float32) {
	if s == nil {
		return tickControlNormal, 20.0
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	rate := aux.tickRate
	if rate <= 0 {
		rate = 20.0
	}
	if aux.tickSprintTicks > 0 {
		aux.tickSprintTicks--
		return tickControlSprint, rate
	}
	if aux.tickFrozen {
		if aux.tickStepTicks > 0 {
			aux.tickStepTicks--
			return tickControlStep, rate
		}
		return tickControlFrozen, rate
	}
	return tickControlNormal, rate
}

// KickPlayer disconnects session with aPlayDisconnect packet and unregisters them.
func (s *Server) KickPlayer(session *PlayerSession, reason string) {
	if s == nil || session == nil {
		return
	}
	if reason == "" {
		reason = "Kicked by an operator"
	}
	if session.send != nil {
		w := protocol.NewWriter(len(reason) + 8)
		w.Raw(nbt.Marshal(nbt.String(reason)))
		_ = session.send(protocol.PlayDisconnect, w.Bytes())
	}
	s.UnregisterPlayer(session)
}

// IsPlayerBanned reports whether name is in the banned players list.
func (s *Server) IsPlayerBanned(name string) (BanEntry, bool) {
	if s == nil {
		return BanEntry{}, false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return BanEntry{}, false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	entry, ok := aux.bannedPlayers[key]
	return entry, ok
}

// IsIPBanned reports whether ip is in the banned IP list.
func (s *Server) IsIPBanned(ip string) (BanEntry, bool) {
	if s == nil {
		return BanEntry{}, false
	}
	key := strings.ToLower(strings.TrimSpace(ip))
	if key == "" {
		return BanEntry{}, false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	entry, ok := aux.bannedIPs[key]
	return entry, ok
}

// BanPlayer adds name to the banned players list and kicks them if online.
func (s *Server) BanPlayer(name, reason string) bool {
	if s == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return false
	}
	if reason == "" {
		reason = "Banned by an operator."
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if _, exists := aux.bannedPlayers[key]; exists {
		aux.mu.Unlock()
		return false
	}
	aux.bannedPlayers[key] = BanEntry{Target: strings.TrimSpace(name), Reason: reason}
	aux.mu.Unlock()
	if s.cfg.BannedPlayersFile != "" {
		_ = SaveBannedPlayersFile(s.cfg.BannedPlayersFile, s.BannedPlayers())
	}
	if online := s.PlayerByName(name); online != nil {
		s.KickPlayer(online, "You are banned from this server. Reason: "+reason)
	}
	return true
}

// PardonPlayer removes name from the banned players list.
func (s *Server) PardonPlayer(name string) bool {
	if s == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	aux := s.cmdAux()
	aux.mu.Lock()
	if _, exists := aux.bannedPlayers[key]; !exists {
		aux.mu.Unlock()
		return false
	}
	delete(aux.bannedPlayers, key)
	aux.mu.Unlock()
	if s.cfg.BannedPlayersFile != "" {
		_ = SaveBannedPlayersFile(s.cfg.BannedPlayersFile, s.BannedPlayers())
	}
	return true
}

// BannedPlayers returns all active player bans.
func (s *Server) BannedPlayers() []BanEntry {
	if s == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	out := make([]BanEntry, 0, len(aux.bannedPlayers))
	for _, b := range aux.bannedPlayers {
		out = append(out, b)
	}
	return out
}

// BanIP adds ip to the banned IP list.
func (s *Server) BanIP(ip, reason string) bool {
	if s == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(ip))
	if key == "" {
		return false
	}
	if reason == "" {
		reason = "Banned by an operator."
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if _, exists := aux.bannedIPs[key]; exists {
		aux.mu.Unlock()
		return false
	}
	aux.bannedIPs[key] = BanEntry{Target: strings.TrimSpace(ip), Reason: reason}
	aux.mu.Unlock()
	if s.cfg.BannedIPsFile != "" {
		_ = SaveBannedIPsFile(s.cfg.BannedIPsFile, s.BannedIPs())
	}
	return true
}

// PardonIP removes ip from the banned IP list.
func (s *Server) PardonIP(ip string) bool {
	if s == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(ip))
	aux := s.cmdAux()
	aux.mu.Lock()
	if _, exists := aux.bannedIPs[key]; !exists {
		aux.mu.Unlock()
		return false
	}
	delete(aux.bannedIPs, key)
	aux.mu.Unlock()
	if s.cfg.BannedIPsFile != "" {
		_ = SaveBannedIPsFile(s.cfg.BannedIPsFile, s.BannedIPs())
	}
	return true
}

// BannedIPs returns all active IP bans.
func (s *Server) BannedIPs() []BanEntry {
	if s == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	out := make([]BanEntry, 0, len(aux.bannedIPs))
	for _, b := range aux.bannedIPs {
		out = append(out, b)
	}
	return out
}

// TransferPlayer sends a ClientboundTransferPacket (0x81) to session.
func (s *Server) TransferPlayer(session *PlayerSession, host string, port int) {
	if session == nil || session.send == nil {
		return
	}
	_ = session.send(PlayTransferCB, EncodeTransferPacket(host, int32(port)))
}

// CommandStorage returns or initializes the NBT compound for command storage id.
func (s *Server) CommandStorage(id string) *nbt.Compound {
	if s == nil {
		return nbt.NewCompound()
	}
	norm := strings.ToLower(strings.TrimSpace(id))
	if !strings.Contains(norm, ":") {
		norm = "minecraft:" + norm
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	c := aux.commandStorage[norm]
	if c == nil {
		c = nbt.NewCompound()
		aux.commandStorage[norm] = c
	}
	return c
}

// DeleteCommandStorageKey removes key from the command storage compound id.
func (s *Server) DeleteCommandStorageKey(id, key string) bool {
	if s == nil {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(id))
	if !strings.Contains(norm, ":") {
		norm = "minecraft:" + norm
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	c := aux.commandStorage[norm]
	if c == nil {
		return false
	}
	if _, ok := c.Get(key); !ok {
		return false
	}
	next := nbt.NewCompound()
	for _, k := range c.Keys() {
		if k == key {
			continue
		}
		if v, ok := c.Get(k); ok {
			next.Set(k, v)
		}
	}
	aux.commandStorage[norm] = next
	return true
}
