// Server command auxiliary state, entity/player attributes and modifiers,
// /ride mounting, /tag player and entity tags, and entity relationship tracking.
package server

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// PlayUpdateAttributesCB is ClientboundUpdateAttributesPacket (0x83 in protocol 775).
const PlayUpdateAttributesCB int32 = 0x83

// AttributeModifier represents an attribute modifier applied via /attribute.
type AttributeModifier struct {
	ID        string
	Amount    float64
	Operation int // 0 = add_value, 1 = add_multiplied_base, 2 = add_multiplied_total
}

type attributeInstance struct {
	Base      float64
	Modifiers map[string]AttributeModifier
}

type serverCommandAuxState struct {
	mu                sync.RWMutex
	playerTags        map[[16]byte]map[string]bool
	entityTags        map[int32]map[string]bool
	playerAttrs       map[[16]byte]map[string]*attributeInstance
	entityAttrs       map[int32]map[string]*attributeInstance
	entityMount       map[int32]int32 // riderEntityID -> vehicleEntityID
	entityAttacker    map[int32]int32 // victimEntityID -> attackerEntityID
	entityTarget      map[int32]int32 // mobEntityID -> targetEntityID
	entityOwner       map[int32]int32 // entityID -> ownerEntityID
	entityOrigin      map[int32]int32 // entityID -> originEntityID
	forceLoadedChunks map[string]map[[2]int32]bool
	tickRate          float32
	tickFrozen        bool
	tickStepTicks     int
	tickSprintTicks   int
	bannedPlayers     map[string]BanEntry
	bannedIPs         map[string]BanEntry
	commandStorage    map[string]*nbt.Compound
	functions         map[string][]string
	schedules         []ScheduledFunctionEntry
	scheduledRunner   func(fnName string)
}

var serverAuxStates sync.Map // map[*Server]*serverCommandAuxState

func (s *Server) cmdAux() *serverCommandAuxState {
	if s == nil {
		return nil
	}
	if v, ok := serverAuxStates.Load(s); ok {
		return v.(*serverCommandAuxState)
	}
	initSt := &serverCommandAuxState{
		playerTags:        make(map[[16]byte]map[string]bool),
		entityTags:        make(map[int32]map[string]bool),
		playerAttrs:       make(map[[16]byte]map[string]*attributeInstance),
		entityAttrs:       make(map[int32]map[string]*attributeInstance),
		entityMount:       make(map[int32]int32),
		entityAttacker:    make(map[int32]int32),
		entityTarget:      make(map[int32]int32),
		entityOwner:       make(map[int32]int32),
		entityOrigin:      make(map[int32]int32),
		forceLoadedChunks: make(map[string]map[[2]int32]bool),
		tickRate:          20.0,
		bannedPlayers:     make(map[string]BanEntry),
		bannedIPs:         make(map[string]BanEntry),
		commandStorage:    make(map[string]*nbt.Compound),
		functions:         make(map[string][]string),
	}
	actual, _ := serverAuxStates.LoadOrStore(s, initSt)
	return actual.(*serverCommandAuxState)
}

// MountEntityCommand mounts a rider (player or entity) onto vehicleEntityID for /ride.
func (s *Server) MountEntityCommand(riderPlayer *PlayerSession, riderEntityID, vehicleEntityID int32) error {
	if s == nil {
		return errors.New("server unavailable")
	}
	if riderEntityID == vehicleEntityID || (riderPlayer != nil && riderPlayer.EntityID == vehicleEntityID) {
		return errors.New("Entity cannot ride itself")
	}
	if riderPlayer != nil {
		riderEntityID = riderPlayer.EntityID
		if _, ok := s.MountPlayerOnVehicle(riderPlayer, vehicleEntityID); ok {
			return nil
		}
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	// Check cycle
	cur := vehicleEntityID
	for cur != 0 {
		if cur == riderEntityID {
			aux.mu.Unlock()
			return errors.New("Cannot mount entity in a riding loop")
		}
		cur = aux.entityMount[cur]
	}
	aux.entityMount[riderEntityID] = vehicleEntityID
	var passengers []int32
	for r, v := range aux.entityMount {
		if v == vehicleEntityID {
			passengers = append(passengers, r)
		}
	}
	aux.mu.Unlock()

	dim := world.DimensionOverworld
	var cx, cz int32
	if ent := s.entities.Get(vehicleEntityID); ent != nil {
		dim = ent.EffectiveDimension()
		cp := ent.ChunkPos()
		cx, cz = cp.X, cp.Z
	} else if riderPlayer != nil {
		snap := riderPlayer.Snapshot()
		dim = snap.Dimension
		cx = int32(int64(math.Floor(snap.X)) >> 4)
		cz = int32(int64(math.Floor(snap.Z)) >> 4)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlaySetPassengers, EncodeSetPassengersPacket(vehicleEntityID, passengers))
	return nil
}

// DismountEntityCommand dismounts a rider (player or entity) from its current vehicle for /ride.
func (s *Server) DismountEntityCommand(riderPlayer *PlayerSession, riderEntityID int32) bool {
	if s == nil {
		return false
	}
	if riderPlayer != nil {
		riderEntityID = riderPlayer.EntityID
		if s.DismountPlayerVehicle(riderPlayer) {
			return true
		}
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	vehicleID, ok := aux.entityMount[riderEntityID]
	if ok {
		delete(aux.entityMount, riderEntityID)
	}
	var passengers []int32
	if ok {
		for r, v := range aux.entityMount {
			if v == vehicleID {
				passengers = append(passengers, r)
			}
		}
	}
	aux.mu.Unlock()
	if !ok {
		return false
	}
	dim := world.DimensionOverworld
	var cx, cz int32
	if ent := s.entities.Get(vehicleID); ent != nil {
		dim = ent.EffectiveDimension()
		cp := ent.ChunkPos()
		cx, cz = cp.X, cp.Z
	} else if riderPlayer != nil {
		snap := riderPlayer.Snapshot()
		dim = snap.Dimension
		cx = int32(int64(math.Floor(snap.X)) >> 4)
		cz = int32(int64(math.Floor(snap.Z)) >> 4)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlaySetPassengers, EncodeSetPassengersPacket(vehicleID, passengers))
	return true
}

// MountedVehicleOfEntity returns the vehicle entity ID currently ridden by riderPlayer / riderEntityID.
func (s *Server) MountedVehicleOfEntity(riderPlayer *PlayerSession, riderEntityID int32) int32 {
	if s == nil {
		return 0
	}
	if riderPlayer != nil {
		riderEntityID = riderPlayer.EntityID
		if v := s.PlayerMountedVehicle(riderPlayer); v > 0 {
			return v
		}
		if v := s.PlayerMountedEquine(riderPlayer); v > 0 {
			return v
		}
		if v := s.PlayerMountedCamel(riderPlayer); v > 0 {
			return v
		}
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	v := aux.entityMount[riderEntityID]
	aux.mu.RUnlock()
	return v
}

// PassengersOfEntity returns all passenger entity IDs currently riding vehicleEntityID.
func (s *Server) PassengersOfEntity(vehicleEntityID int32) []int32 {
	if s == nil || vehicleEntityID <= 0 {
		return nil
	}
	seen := make(map[int32]bool)
	var out []int32
	for _, id := range s.VehiclePassengers(vehicleEntityID) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	for r, v := range aux.entityMount {
		if v == vehicleEntityID && r > 0 && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	aux.mu.RUnlock()
	return out
}

// AddPlayerTag adds a scoreboard tag to session, returning false if already present.
func (s *Server) AddPlayerTag(session *PlayerSession, tag string) bool {
	if s == nil || session == nil || tag == "" {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	m := aux.playerTags[session.Profile.UUID]
	if m == nil {
		m = make(map[string]bool)
		aux.playerTags[session.Profile.UUID] = m
	}
	if m[tag] {
		return false
	}
	m[tag] = true
	return true
}

// RemovePlayerTag removes a scoreboard tag from session.
func (s *Server) RemovePlayerTag(session *PlayerSession, tag string) bool {
	if s == nil || session == nil || tag == "" {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	m := aux.playerTags[session.Profile.UUID]
	if m == nil || !m[tag] {
		return false
	}
	delete(m, tag)
	return true
}

// PlayerTags returns a sorted list of tags on session.
func (s *Server) PlayerTags(session *PlayerSession) []string {
	if s == nil || session == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.playerTags[session.Profile.UUID]
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// HasPlayerTag reports whether session has the specified scoreboard tag.
func (s *Server) HasPlayerTag(session *PlayerSession, tag string) bool {
	if s == nil || session == nil {
		return false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.playerTags[session.Profile.UUID]
	if tag == "" {
		return len(m) == 0
	}
	return m != nil && m[tag]
}

// AddEntityTag adds a scoreboard tag to entityID.
func (s *Server) AddEntityTag(entityID int32, tag string) bool {
	if s == nil || entityID <= 0 || tag == "" {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	m := aux.entityTags[entityID]
	if m == nil {
		m = make(map[string]bool)
		aux.entityTags[entityID] = m
	}
	if m[tag] {
		return false
	}
	m[tag] = true
	return true
}

// RemoveEntityTag removes a scoreboard tag from entityID.
func (s *Server) RemoveEntityTag(entityID int32, tag string) bool {
	if s == nil || entityID <= 0 || tag == "" {
		return false
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	m := aux.entityTags[entityID]
	if m == nil || !m[tag] {
		return false
	}
	delete(m, tag)
	return true
}

// EntityTags returns all scoreboard tags on entityID.
func (s *Server) EntityTags(entityID int32) []string {
	if s == nil || entityID <= 0 {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.entityTags[entityID]
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// HasEntityTag reports whether entityID has the specified scoreboard tag.
func (s *Server) HasEntityTag(entityID int32, tag string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	defer aux.mu.RUnlock()
	m := aux.entityTags[entityID]
	if tag == "" {
		return len(m) == 0
	}
	return m != nil && m[tag]
}

var defaultAttributeBases = map[string]float64{
	"minecraft:armor":                          0.0,
	"minecraft:armor_toughness":                0.0,
	"minecraft:attack_damage":                  1.0,
	"minecraft:attack_knockback":               0.0,
	"minecraft:attack_speed":                   4.0,
	"minecraft:block_break_speed":              1.0,
	"minecraft:block_interaction_range":        4.5,
	"minecraft:burning_time":                   1.0,
	"minecraft:camera_distance":                4.0,
	"minecraft:explosion_knockback_resistance": 0.0,
	"minecraft:entity_interaction_range":       3.0,
	"minecraft:fall_damage_multiplier":         1.0,
	"minecraft:flying_speed":                   0.4,
	"minecraft:follow_range":                   32.0,
	"minecraft:gravity":                        0.08,
	"minecraft:jump_strength":                  0.42,
	"minecraft:knockback_resistance":           0.0,
	"minecraft:luck":                           0.0,
	"minecraft:max_absorption":                 0.0,
	"minecraft:max_health":                     20.0,
	"minecraft:mining_efficiency":              0.0,
	"minecraft:movement_efficiency":            0.0,
	"minecraft:movement_speed":                 0.1,
	"minecraft:oxygen_bonus":                   0.0,
	"minecraft:safe_fall_distance":             3.0,
	"minecraft:scale":                          1.0,
	"minecraft:sneaking_speed":                 0.3,
	"minecraft:spawn_reinforcements":           0.0,
	"minecraft:step_height":                    0.6,
	"minecraft:submerged_mining_speed":         0.2,
	"minecraft:sweeping_damage_ratio":          0.0,
	"minecraft:tempt_range":                    10.0,
	"minecraft:water_movement_efficiency":      0.0,
	"minecraft:waypoint_transmit_range":        0.0,
	"minecraft:waypoint_receive_range":         0.0,
}

// attributeRegistryIDs maps canonical attribute names to BuiltInRegistries.ATTRIBUTE
// numeric IDs in Minecraft 26.1.2 (protocol 775), verified from Attributes.class.
var attributeRegistryIDs = map[string]int32{
	"minecraft:armor":                          0,
	"minecraft:armor_toughness":                1,
	"minecraft:attack_damage":                  2,
	"minecraft:attack_knockback":               3,
	"minecraft:attack_speed":                   4,
	"minecraft:block_break_speed":              5,
	"minecraft:block_interaction_range":        6,
	"minecraft:burning_time":                   7,
	"minecraft:camera_distance":                8,
	"minecraft:explosion_knockback_resistance": 9,
	"minecraft:entity_interaction_range":       10,
	"minecraft:fall_damage_multiplier":         11,
	"minecraft:flying_speed":                   12,
	"minecraft:follow_range":                   13,
	"minecraft:gravity":                        14,
	"minecraft:jump_strength":                  15,
	"minecraft:knockback_resistance":           16,
	"minecraft:luck":                           17,
	"minecraft:max_absorption":                 18,
	"minecraft:max_health":                     19,
	"minecraft:mining_efficiency":              20,
	"minecraft:movement_efficiency":            21,
	"minecraft:movement_speed":                 22,
	"minecraft:oxygen_bonus":                   23,
	"minecraft:safe_fall_distance":             24,
	"minecraft:scale":                          25,
	"minecraft:sneaking_speed":                 26,
	"minecraft:spawn_reinforcements":           27,
	"minecraft:step_height":                    28,
	"minecraft:submerged_mining_speed":         29,
	"minecraft:sweeping_damage_ratio":          30,
	"minecraft:tempt_range":                    31,
	"minecraft:water_movement_efficiency":      32,
	"minecraft:waypoint_transmit_range":        33,
	"minecraft:waypoint_receive_range":         34,
}

// AttributeSnapshotEntry represents one AttributeSnapshot in ClientboundUpdateAttributesPacket (0x83).
type AttributeSnapshotEntry struct {
	AttributeID int32
	Base        float64
	Modifiers   []AttributeModifier
}

// AttributeRegistryID returns the 26.1.2 BuiltInRegistries.ATTRIBUTE ID for attr.
func AttributeRegistryID(attr string) (int32, bool) {
	canon, _, ok := CanonicalAttributeName(attr)
	if !ok {
		return 0, false
	}
	id, ok := attributeRegistryIDs[canon]
	return id, ok
}

// EncodeUpdateAttributesPacket encodes a 26.1.2 ClientboundUpdateAttributesPacket (0x83).
func EncodeUpdateAttributesPacket(entityID int32, attrs []AttributeSnapshotEntry) []byte {
	w := protocol.NewWriter(32 + len(attrs)*24)
	w.VarInt(entityID)
	w.VarInt(int32(len(attrs)))
	for _, a := range attrs {
		w.VarInt(a.AttributeID)
		w.Float64(a.Base)
		w.VarInt(int32(len(a.Modifiers)))
		for _, m := range a.Modifiers {
			w.String(m.ID)
			w.Float64(m.Amount)
			w.VarInt(int32(m.Operation))
		}
	}
	return w.Bytes()
}

var defaultPlayerSyncedAttributes = []string{
	"minecraft:armor",
	"minecraft:armor_toughness",
	"minecraft:attack_damage",
	"minecraft:attack_speed",
	"minecraft:block_break_speed",
	"minecraft:block_interaction_range",
	"minecraft:entity_interaction_range",
	"minecraft:fall_damage_multiplier",
	"minecraft:gravity",
	"minecraft:jump_strength",
	"minecraft:knockback_resistance",
	"minecraft:luck",
	"minecraft:max_health",
	"minecraft:movement_speed",
	"minecraft:safe_fall_distance",
	"minecraft:scale",
	"minecraft:step_height",
}

// SendPlayerAttributes sends ClientboundUpdateAttributesPacket (0x83) with the
// player's current attribute base values and modifiers.
func (s *Server) SendPlayerAttributes(session *PlayerSession) error {
	if s == nil || session == nil || session.send == nil {
		return nil
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	customMap := aux.playerAttrs[session.Profile.UUID]
	seen := make(map[string]bool, len(defaultPlayerSyncedAttributes)+len(customMap))
	entries := make([]AttributeSnapshotEntry, 0, len(defaultPlayerSyncedAttributes)+len(customMap))
	addEntry := func(canon string) {
		if seen[canon] {
			return
		}
		id, ok := attributeRegistryIDs[canon]
		if !ok {
			return
		}
		seen[canon] = true
		base := defaultAttributeBases[canon]
		var mods []AttributeModifier
		if customMap != nil {
			if inst := customMap[canon]; inst != nil {
				base = inst.Base
				if len(inst.Modifiers) > 0 {
					mods = make([]AttributeModifier, 0, len(inst.Modifiers))
					for _, m := range inst.Modifiers {
						mods = append(mods, m)
					}
					sort.Slice(mods, func(i, j int) bool { return mods[i].ID < mods[j].ID })
				}
			}
		}
		entries = append(entries, AttributeSnapshotEntry{
			AttributeID: id,
			Base:        base,
			Modifiers:   mods,
		})
	}
	for _, attr := range defaultPlayerSyncedAttributes {
		addEntry(attr)
	}
	for attr := range customMap {
		addEntry(attr)
	}
	aux.mu.RUnlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].AttributeID < entries[j].AttributeID })
	return session.send(protocol.PlayUpdateAttributes, EncodeUpdateAttributesPacket(session.EntityID, entries))
}

// CanonicalAttributeName normalizes an attribute identifier (supporting both
// "minecraft:generic.max_health" and 26.1.2 "minecraft:max_health").
func CanonicalAttributeName(attr string) (string, float64, bool) {
	a := strings.ToLower(strings.TrimSpace(attr))
	if !strings.Contains(a, ":") {
		a = "minecraft:" + a
	}
	a = strings.Replace(a, "minecraft:generic.", "minecraft:", 1)
	a = strings.Replace(a, "minecraft:player.", "minecraft:", 1)
	a = strings.Replace(a, "minecraft:horse.", "minecraft:", 1)
	base, ok := defaultAttributeBases[a]
	return a, base, ok
}

func (s *Server) getOrCreateAttrLocked(aux *serverCommandAuxState, session *PlayerSession, entityID int32, canonAttr string, defaultBase float64) *attributeInstance {
	if session != nil {
		m := aux.playerAttrs[session.Profile.UUID]
		if m == nil {
			m = make(map[string]*attributeInstance)
			aux.playerAttrs[session.Profile.UUID] = m
		}
		inst := m[canonAttr]
		if inst == nil {
			inst = &attributeInstance{Base: defaultBase, Modifiers: make(map[string]AttributeModifier)}
			m[canonAttr] = inst
		}
		return inst
	}
	m := aux.entityAttrs[entityID]
	if m == nil {
		m = make(map[string]*attributeInstance)
		aux.entityAttrs[entityID] = m
	}
	inst := m[canonAttr]
	if inst == nil {
		if canonAttr == "minecraft:max_health" {
			if hp := s.MobHealth(entityID); hp > 0 {
				defaultBase = float64(hp)
			}
		}
		inst = &attributeInstance{Base: defaultBase, Modifiers: make(map[string]AttributeModifier)}
		m[canonAttr] = inst
	}
	return inst
}

func computeAttributeTotal(inst *attributeInstance) float64 {
	if inst == nil {
		return 0
	}
	v := inst.Base
	for _, mod := range inst.Modifiers {
		if mod.Operation == 0 {
			v += mod.Amount
		}
	}
	multBase := 0.0
	for _, mod := range inst.Modifiers {
		if mod.Operation == 1 {
			multBase += mod.Amount
		}
	}
	v *= (1.0 + multBase)
	for _, mod := range inst.Modifiers {
		if mod.Operation == 2 {
			v *= (1.0 + mod.Amount)
		}
	}
	return v
}

// GetTargetAttributeBase returns the base value of attr on session or entityID.
func (s *Server) GetTargetAttributeBase(session *PlayerSession, entityID int32, attr string) (float64, error) {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return 0, fmt.Errorf("Unknown attribute %q", attr)
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	return inst.Base, nil
}

// SetTargetAttributeBase sets the base value of attr on session or entityID.
func (s *Server) SetTargetAttributeBase(session *PlayerSession, entityID int32, attr string, base float64) error {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return fmt.Errorf("Unknown attribute %q", attr)
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	inst.Base = base
	total := computeAttributeTotal(inst)
	aux.mu.Unlock()
	s.syncAttributeChange(session, entityID, canon, total)
	return nil
}

// ResetTargetAttributeBase resets the base value of attr to its vanilla default.
func (s *Server) ResetTargetAttributeBase(session *PlayerSession, entityID int32, attr string) (float64, error) {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return 0, fmt.Errorf("Unknown attribute %q", attr)
	}
	_ = s.SetTargetAttributeBase(session, entityID, canon, defBase)
	return defBase, nil
}

// GetTargetAttributeTotal returns the computed total value of attr (including modifiers).
func (s *Server) GetTargetAttributeTotal(session *PlayerSession, entityID int32, attr string) (float64, error) {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return 0, fmt.Errorf("Unknown attribute %q", attr)
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	return computeAttributeTotal(inst), nil
}

// AddTargetAttributeModifier adds a modifier to attr on session or entityID.
func (s *Server) AddTargetAttributeModifier(session *PlayerSession, entityID int32, attr, modID string, amount float64, op int) error {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return fmt.Errorf("Unknown attribute %q", attr)
	}
	normID := strings.ToLower(strings.TrimSpace(modID))
	if !strings.Contains(normID, ":") {
		normID = "minecraft:" + normID
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	if _, exists := inst.Modifiers[normID]; exists {
		aux.mu.Unlock()
		return fmt.Errorf("Modifier %s is already present on attribute %s", normID, canon)
	}
	inst.Modifiers[normID] = AttributeModifier{ID: normID, Amount: amount, Operation: op}
	total := computeAttributeTotal(inst)
	aux.mu.Unlock()
	s.syncAttributeChange(session, entityID, canon, total)
	return nil
}

// RemoveTargetAttributeModifier removes a modifier from attr on session or entityID.
func (s *Server) RemoveTargetAttributeModifier(session *PlayerSession, entityID int32, attr, modID string) (bool, error) {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return false, fmt.Errorf("Unknown attribute %q", attr)
	}
	normID := strings.ToLower(strings.TrimSpace(modID))
	if !strings.Contains(normID, ":") {
		normID = "minecraft:" + normID
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	if _, exists := inst.Modifiers[normID]; !exists {
		aux.mu.Unlock()
		return false, nil
	}
	delete(inst.Modifiers, normID)
	total := computeAttributeTotal(inst)
	aux.mu.Unlock()
	s.syncAttributeChange(session, entityID, canon, total)
	return true, nil
}

// GetTargetAttributeModifierValue returns the amount of a modifier on attr.
func (s *Server) GetTargetAttributeModifierValue(session *PlayerSession, entityID int32, attr, modID string) (float64, bool, error) {
	canon, defBase, ok := CanonicalAttributeName(attr)
	if !ok {
		return 0, false, fmt.Errorf("Unknown attribute %q", attr)
	}
	normID := strings.ToLower(strings.TrimSpace(modID))
	if !strings.Contains(normID, ":") {
		normID = "minecraft:" + normID
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	defer aux.mu.Unlock()
	inst := s.getOrCreateAttrLocked(aux, session, entityID, canon, defBase)
	mod, exists := inst.Modifiers[normID]
	if !exists {
		return 0, false, nil
	}
	return mod.Amount, true, nil
}

func (s *Server) syncAttributeChange(session *PlayerSession, entityID int32, canonAttr string, total float64) {
	if session != nil && session.send != nil {
		if attrID, ok := attributeRegistryIDs[canonAttr]; ok {
			aux := s.cmdAux()
			aux.mu.RLock()
			base := defaultAttributeBases[canonAttr]
			var mods []AttributeModifier
			if m := aux.playerAttrs[session.Profile.UUID]; m != nil {
				if inst := m[canonAttr]; inst != nil {
					base = inst.Base
					for _, mod := range inst.Modifiers {
						mods = append(mods, mod)
					}
					sort.Slice(mods, func(i, j int) bool { return mods[i].ID < mods[j].ID })
				}
			}
			aux.mu.RUnlock()
			_ = session.send(protocol.PlayUpdateAttributes, EncodeUpdateAttributesPacket(session.EntityID, []AttributeSnapshotEntry{
				{AttributeID: attrID, Base: base, Modifiers: mods},
			}))
		}
	}
	if canonAttr == "minecraft:max_health" {
		if session != nil {
			snap := session.Snapshot()
			if float64(snap.Health) > total && total > 0 {
				s.SetPlayerHealth(session, float32(total), snap.FoodLevel, snap.FoodSaturation)
				if session.send != nil {
					w := protocol.NewWriter(16)
					w.Float32(float32(total))
					w.VarInt(snap.FoodLevel)
					w.Float32(snap.FoodSaturation)
					_ = session.send(protocol.PlaySetHealth, w.Bytes())
				}
			}
		} else if entityID > 0 && total > 0 {
			if cur := s.MobHealth(entityID); float64(cur) > total {
				s.SetMobHealth(entityID, float32(total))
			}
		}
	}
}

// SetEntityAttacker records the last entity ID that attacked victimEntityID.
func (s *Server) SetEntityAttacker(victimEntityID, attackerEntityID int32) {
	if s == nil || victimEntityID <= 0 {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if attackerEntityID <= 0 {
		delete(aux.entityAttacker, victimEntityID)
	} else {
		aux.entityAttacker[victimEntityID] = attackerEntityID
	}
	aux.mu.Unlock()
}

// EntityAttacker returns the last attacker entity ID for victimEntityID, or 0.
func (s *Server) EntityAttacker(victimEntityID int32) int32 {
	if s == nil || victimEntityID <= 0 {
		return 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	id := aux.entityAttacker[victimEntityID]
	aux.mu.RUnlock()
	return id
}

// SetEntityTarget sets the current combat target entity ID for mobEntityID.
func (s *Server) SetEntityTarget(mobEntityID, targetEntityID int32) {
	if s == nil || mobEntityID <= 0 {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if targetEntityID <= 0 {
		delete(aux.entityTarget, mobEntityID)
	} else {
		aux.entityTarget[mobEntityID] = targetEntityID
	}
	aux.mu.Unlock()
}

// EntityTarget returns the current combat target entity ID for mobEntityID, or 0.
func (s *Server) EntityTarget(mobEntityID int32) int32 {
	if s == nil || mobEntityID <= 0 {
		return 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	id := aux.entityTarget[mobEntityID]
	aux.mu.RUnlock()
	if id > 0 {
		return id
	}
	if st, ok := s.GetTamedMobState(mobEntityID); ok {
		if st.TargetEntityID > 0 {
			return st.TargetEntityID
		}
		if st.TargetPlayer != nil {
			return st.TargetPlayer.EntityID
		}
	}
	return 0
}

// SetEntityOwner sets the owner entity ID for entityID.
func (s *Server) SetEntityOwner(entityID, ownerEntityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if ownerEntityID <= 0 {
		delete(aux.entityOwner, entityID)
	} else {
		aux.entityOwner[entityID] = ownerEntityID
	}
	aux.mu.Unlock()
}

// EntityOwner returns the owner entity ID for entityID (checking explicit owner
// and tamed mob owner UUID), or 0.
func (s *Server) EntityOwner(entityID int32) int32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	id := aux.entityOwner[entityID]
	aux.mu.RUnlock()
	if id > 0 {
		return id
	}
	if ownerUUID, ok := s.MobOwnerUUID(entityID); ok {
		for _, snap := range s.PlayerSnapshots() {
			if snap.Profile.UUID == ownerUUID {
				return snap.EntityID
			}
		}
	}
	return 0
}

// SetEntityOrigin sets the origin (shooter/thrower/dropper) entity ID for entityID.
func (s *Server) SetEntityOrigin(entityID, originEntityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	aux := s.cmdAux()
	aux.mu.Lock()
	if originEntityID <= 0 {
		delete(aux.entityOrigin, entityID)
	} else {
		aux.entityOrigin[entityID] = originEntityID
	}
	aux.mu.Unlock()
}

// EntityOrigin returns the origin entity ID for entityID, or 0.
func (s *Server) EntityOrigin(entityID int32) int32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	id := aux.entityOrigin[entityID]
	aux.mu.RUnlock()
	return id
}

// EntityLeasher returns the leash holder entity ID for entityID, or 0.
func (s *Server) EntityLeasher(entityID int32) int32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	return s.LeashHolderID(entityID)
}
