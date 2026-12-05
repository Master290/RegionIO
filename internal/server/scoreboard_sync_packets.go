package server

import (
	"fmt"
	"math"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
)

// Protocol 775 (26.1.2) scoreboard clientbound packet IDs.
const (
	// PlayResetScoreCB is ClientboundResetScorePacket (0x4f in protocol 775).
	PlayResetScoreCB int32 = 0x4f
	// PlaySetDisplayObjectiveCB is ClientboundSetDisplayObjectivePacket (0x62 in protocol 775).
	PlaySetDisplayObjectiveCB int32 = 0x62
	// PlaySetObjectiveCB is ClientboundSetObjectivePacket (0x6a in protocol 775).
	PlaySetObjectiveCB int32 = 0x6a
	// PlaySetScoreCB is ClientboundSetScorePacket (0x6e in protocol 775).
	PlaySetScoreCB int32 = 0x6e
)

// ClientboundSetObjectivePacket (0x6a) action modes.
const (
	ObjectiveMethodAdd    byte = 0
	ObjectiveMethodRemove byte = 1
	ObjectiveMethodChange byte = 2
)

func writeOptionalNumberFormat(w *protocol.Writer, nf *ScoreNumberFormat) {
	if nf == nil {
		w.Bool(false)
		return
	}
	w.Bool(true)
	w.VarInt(nf.Type)
	switch nf.Type {
	case NumberFormatBlank:
		// No extra payload
	case NumberFormatStyled:
		styleComp := nbt.NewCompound()
		if nf.Style.Color != "" {
			styleComp.Set("color", nbt.String(nf.Style.Color))
		}
		if nf.Style.Bold != nil {
			styleComp.Set("bold", boolToNBTByte(*nf.Style.Bold))
		}
		if nf.Style.Italic != nil {
			styleComp.Set("italic", boolToNBTByte(*nf.Style.Italic))
		}
		if nf.Style.Underlined != nil {
			styleComp.Set("underlined", boolToNBTByte(*nf.Style.Underlined))
		}
		if nf.Style.Strikethrough != nil {
			styleComp.Set("strikethrough", boolToNBTByte(*nf.Style.Strikethrough))
		}
		if nf.Style.Obfuscated != nil {
			styleComp.Set("obfuscated", boolToNBTByte(*nf.Style.Obfuscated))
		}
		w.Raw(nbt.Marshal(styleComp))
	case NumberFormatFixed:
		w.Raw(nf.Fixed.MarshalNBT())
	}
}

func readOptionalNumberFormat(r *protocol.Reader) (*ScoreNumberFormat, error) {
	has, err := r.Bool()
	if err != nil || !has {
		return nil, err
	}
	nfType, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	switch nfType {
	case NumberFormatBlank:
		return BlankNumberFormat(), nil
	case NumberFormatStyled:
		tag, err := readAnonymousNBTTag(r)
		if err != nil {
			return nil, err
		}
		return StyledNumberFormat(ChatComponentFromNBT(tag)), nil
	case NumberFormatFixed:
		comp, err := ReadChatComponentNBT(r)
		if err != nil {
			return nil, err
		}
		return FixedNumberFormat(comp), nil
	default:
		return nil, fmt.Errorf("unknown NumberFormatType %d", nfType)
	}
}

var playerAirSupplyMap sync.Map // map[*PlayerSession]int32

// AirSupply returns session's current air supply in ticks (defaults to vanilla 300 ticks).
func (session *PlayerSession) AirSupply() int32 {
	if session == nil {
		return 0
	}
	if v, ok := playerAirSupplyMap.Load(session); ok {
		return v.(int32)
	}
	return 300
}

// SetAirSupply updates session's air supply in ticks.
func (session *PlayerSession) SetAirSupply(ticks int32) {
	if session == nil {
		return
	}
	if ticks < -20 {
		ticks = -20
	}
	if ticks > 300 {
		ticks = 300
	}
	playerAirSupplyMap.Store(session, ticks)
}

// EntityDataAirSupplyID is Entity.DATA_AIR_SUPPLY_ID (index 1, INT/VarInt serializer 1).
const EntityDataAirSupplyID byte = 1

// EncodeEntityAirSupplyDataPacket encodes a clientbound PlaySetEntityData (0x61)
// packet setting Entity.DATA_AIR_SUPPLY_ID (index 1, VarInt serializer 1) to airTicks.
func EncodeEntityAirSupplyDataPacket(entityID int32, airTicks int32) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataAirSupplyID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(airTicks)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeEntityAirSupplyDataPacket decodes a PlaySetEntityData packet produced by
// EncodeEntityAirSupplyDataPacket.
func DecodeEntityAirSupplyDataPacket(r *protocol.Reader) (entityID int32, airTicks int32, ok bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, false, err
	}
	for r.Remaining() > 0 {
		idx, err := r.ReadByte()
		if err != nil {
			return entityID, 0, false, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return entityID, 0, false, err
		}
		if idx == EntityDataAirSupplyID && ser == EntityDataSerializerInt {
			v, err := r.VarInt()
			if err != nil {
				return entityID, 0, false, err
			}
			return entityID, v, true, nil
		}
		return entityID, 0, false, nil
	}
	return entityID, 0, false, nil
}

// SyncPlayerAirSupply sends Entity.DATA_AIR_SUPPLY_ID to session and nearby viewers.
func (s *Server) SyncPlayerAirSupply(session *PlayerSession, airTicks int32) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	pkt := EncodeEntityAirSupplyDataPacket(snap.EntityID, airTicks)
	if session.send != nil {
		_ = session.send(protocol.PlaySetEntityData, pkt)
	}
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunkExcept(snap.Dimension, cx, cz, session.Profile.UUID, protocol.PlaySetEntityData, pkt)
}

// TotalArmorPoints returns the total armor defense points worn by session.
func (session *PlayerSession) TotalArmorPoints() float32 {
	def, _ := session.ArmorDefense()
	return def
}

// SyncHealthObjectives updates any "health" criteria objectives for session.
func (s *Server) SyncHealthObjectives(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	hp := int32(math.Ceil(float64(snap.Health + session.AbsorptionHealth())))
	if hp < 0 {
		hp = 0
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	var matching []string
	for name, obj := range sb.objectives {
		if obj != nil && strings.EqualFold(obj.Criteria, "health") {
			matching = append(matching, name)
		}
	}
	sb.mu.RUnlock()

	for _, objName := range matching {
		_, _ = s.SetScore(snap.Profile.Name, objName, hp)
	}
}

// SyncPlayerStateObjectives synchronizes all state-based scoreboard criteria
// ("health", "food", "level", "xp", "air", "armor") for session.
func (s *Server) SyncPlayerStateObjectives(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	holder := snap.Profile.Name
	if holder == "" {
		return
	}
	hp := int32(math.Ceil(float64(snap.Health + session.AbsorptionHealth())))
	if hp < 0 {
		hp = 0
	}
	food := snap.FoodLevel
	level := session.ExperienceLevel()
	xp := session.TotalExperience()
	air := session.AirSupply()
	armor := int32(math.Round(float64(session.TotalArmorPoints())))

	sb := s.scoreboard()
	sb.mu.RLock()
	type stateUpdate struct {
		objName string
		val     int32
	}
	var updates []stateUpdate
	for name, obj := range sb.objectives {
		if obj == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(obj.Criteria)) {
		case "health":
			updates = append(updates, stateUpdate{name, hp})
		case "food":
			updates = append(updates, stateUpdate{name, food})
		case "level":
			updates = append(updates, stateUpdate{name, level})
		case "xp", "experience":
			updates = append(updates, stateUpdate{name, xp})
		case "air":
			updates = append(updates, stateUpdate{name, air})
		case "armor":
			updates = append(updates, stateUpdate{name, armor})
		}
	}
	sb.mu.RUnlock()

	for _, u := range updates {
		_, _ = s.SetScore(holder, u.objName, u.val)
	}
}

// ResolveSidebarObjectiveForPlayer returns the active sidebar display slot and
// objective name for session, preferring the team-colored sidebar slot
// (`sidebar.team.<color>`, slots 3..18) when session belongs to a colored team
// with a non-empty sidebar objective, and falling back to `DisplaySlotSidebar` (1).
func (s *Server) ResolveSidebarObjectiveForPlayer(session *PlayerSession) (slot int32, objectiveName string) {
	if s == nil {
		return DisplaySlotSidebar, ""
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	if session != nil {
		if teamName := sb.memberTeam[session.Profile.Name]; teamName != "" {
			if team := sb.teams[teamName]; team != nil && team.Color >= 0 && team.Color <= 15 {
				teamSlot := DisplaySlotSidebarTeamBlack + team.Color
				if int(teamSlot) < DisplaySlotCount && sb.displaySlots[teamSlot] != "" {
					return teamSlot, sb.displaySlots[teamSlot]
				}
			}
		}
	}
	return DisplaySlotSidebar, sb.displaySlots[DisplaySlotSidebar]
}

// RecordTeamKillObjectives increments any `teamkill.<victimColor>` objectives
// for killer and any `killedByTeam.<killerColor>` objectives for victim.
func (s *Server) RecordTeamKillObjectives(killer, victim *PlayerSession) {
	if s == nil {
		return
	}
	if killer != nil && victim != nil {
		if vt, ok := s.PlayerTeam(victim.Profile.Name); ok && vt != nil && vt.Color >= 0 && vt.Color <= 15 {
			cName := ChatColorName(vt.Color)
			s.IncrementCriteriaObjectives(killer.Profile.Name, "teamkill."+cName, 1)
		}
		if kt, ok := s.PlayerTeam(killer.Profile.Name); ok && kt != nil && kt.Color >= 0 && kt.Color <= 15 {
			cName := ChatColorName(kt.Color)
			s.IncrementCriteriaObjectives(victim.Profile.Name, "killedByTeam."+cName, 1)
		}
	}
}

// OnPlayerStatChanged updates any scoreboard objectives whose criteria match the
// changed player statistic (including compound `minecraft.<category>:minecraft.<key>`
// criteria as well as `deathCount`, `playerKillCount`, and `totalKillCount`).
func (s *Server) OnPlayerStatChanged(session *PlayerSession, category StatType, key string, delta, newValue int32) {
	if s == nil || session == nil || session.Profile.Name == "" {
		return
	}
	holder := session.Profile.Name
	catShort := strings.TrimPrefix(category.String(), "minecraft:")
	keyShort := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(key)), "minecraft:")
	fullCompound := "minecraft." + catShort + ":minecraft." + keyShort
	shortCompound := catShort + ":" + keyShort
	midCompound := "minecraft." + catShort + ":" + keyShort

	sb := s.scoreboard()
	sb.mu.RLock()
	var deltaObjs []string
	var setObjs []string
	for name, obj := range sb.objectives {
		if obj == nil {
			continue
		}
		crit := strings.ToLower(strings.TrimSpace(obj.Criteria))
		if crit == fullCompound || crit == shortCompound || crit == midCompound {
			if delta > 0 {
				deltaObjs = append(deltaObjs, name)
			} else {
				setObjs = append(setObjs, name)
			}
			continue
		}
		if category == StatTypeCustom && delta > 0 {
			switch key {
			case StatDeaths:
				if crit == "deathcount" {
					deltaObjs = append(deltaObjs, name)
				}
			case StatPlayerKills:
				if crit == "playerkillcount" || crit == "totalkillcount" {
					deltaObjs = append(deltaObjs, name)
				}
			case StatMobKills:
				if crit == "totalkillcount" {
					deltaObjs = append(deltaObjs, name)
				}
			}
		}
	}
	sb.mu.RUnlock()

	for _, objName := range deltaObjs {
		_, _ = s.AddScore(holder, objName, delta)
	}
	for _, objName := range setObjs {
		_, _ = s.SetScore(holder, objName, newValue)
	}
}

// SendFullScoreboardToPlayer sends all current teams, objectives, display
// slots, and scores to recipient on join.
func (s *Server) SendFullScoreboardToPlayer(recipient *PlayerSession) error {
	if s == nil || recipient == nil || recipient.send == nil {
		return nil
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	teams := make([]*ScoreboardTeam, 0, len(sb.teams))
	for _, t := range sb.teams {
		if t != nil {
			teams = append(teams, cloneTeam(t))
		}
	}
	objs := make([]*ScoreboardObjective, 0, len(sb.objectives))
	for _, o := range sb.objectives {
		if o != nil {
			objs = append(objs, cloneObjective(o))
		}
	}
	slots := sb.displaySlots
	var allScores []ScoreEntry
	for _, byHolder := range sb.scores {
		for _, sc := range byHolder {
			if sc != nil {
				allScores = append(allScores, *cloneScoreEntry(sc))
			}
		}
	}
	sb.mu.RUnlock()

	for _, t := range teams {
		if err := recipient.send(PlaySetPlayerTeamCB, EncodeSetPlayerTeamPacket(TeamMethodAdd, t, t.Members)); err != nil {
			return err
		}
	}
	for _, o := range objs {
		if err := recipient.send(PlaySetObjectiveCB, EncodeSetObjectivePacket(ObjectiveMethodAdd, o)); err != nil {
			return err
		}
	}
	for slotIdx, objName := range slots {
		if objName != "" {
			if err := recipient.send(PlaySetDisplayObjectiveCB, EncodeSetDisplayObjectivePacket(int32(slotIdx), objName)); err != nil {
				return err
			}
		}
	}
	for _, sc := range allScores {
		if err := recipient.send(PlaySetScoreCB, EncodeSetScorePacket(sc)); err != nil {
			return err
		}
	}
	return nil
}

// EncodeSetObjectivePacket encodes ClientboundSetObjectivePacket (0x6a in
// protocol 775).
// Wire layout:
//   - ObjectiveName (String)
//   - Mode (Byte: 0 = add, 1 = remove, 2 = change)
//   - If Mode == 0 || Mode == 2:
//   - DisplayName (NBT Tag)
//   - RenderType (VarInt: 0 = integer, 1 = hearts)
//   - Optional NumberFormat (Bool + [VarInt type + payload])
func EncodeSetObjectivePacket(mode byte, obj *ScoreboardObjective) []byte {
	w := protocol.NewWriter(64)
	name := ""
	if obj != nil {
		name = obj.Name
	}
	w.String(name)
	w.Byte(mode)
	if mode == ObjectiveMethodAdd || mode == ObjectiveMethodChange {
		disp := TextComponent(name)
		renderType := ObjectiveRenderInteger
		var nf *ScoreNumberFormat
		if obj != nil {
			if !obj.DisplayName.IsEmpty() {
				disp = obj.DisplayName
			}
			renderType = obj.RenderType
			nf = obj.NumberFormat
		}
		w.Raw(disp.MarshalNBT())
		w.VarInt(renderType)
		writeOptionalNumberFormat(w, nf)
	}
	return w.Bytes()
}

// DecodeSetObjectivePacket decodes ClientboundSetObjectivePacket (0x6a).
func DecodeSetObjectivePacket(r *protocol.Reader) (mode byte, obj ScoreboardObjective, err error) {
	obj.Name, err = r.String()
	if err != nil {
		return 0, ScoreboardObjective{}, err
	}
	mode, err = r.ReadByte()
	if err != nil {
		return 0, ScoreboardObjective{}, err
	}
	if mode == ObjectiveMethodAdd || mode == ObjectiveMethodChange {
		obj.DisplayName, err = ReadChatComponentNBT(r)
		if err != nil {
			return 0, ScoreboardObjective{}, err
		}
		obj.RenderType, err = r.VarInt()
		if err != nil {
			return 0, ScoreboardObjective{}, err
		}
		obj.NumberFormat, err = readOptionalNumberFormat(r)
		if err != nil {
			return 0, ScoreboardObjective{}, err
		}
	}
	return mode, obj, nil
}

// EncodeSetDisplayObjectivePacket encodes ClientboundSetDisplayObjectivePacket
// (0x62 in protocol 775).
// Wire layout:
//   - Slot (VarInt: 0 = list, 1 = sidebar, 2 = below_name, 3..18 = sidebar.team.<color>)
//   - ObjectiveName (String, "" to clear)
func EncodeSetDisplayObjectivePacket(slot int32, objectiveName string) []byte {
	w := protocol.NewWriter(4 + len(objectiveName) + 2)
	w.VarInt(slot)
	w.String(objectiveName)
	return w.Bytes()
}

// DecodeSetDisplayObjectivePacket decodes ClientboundSetDisplayObjectivePacket (0x62).
func DecodeSetDisplayObjectivePacket(r *protocol.Reader) (slot int32, objectiveName string, err error) {
	slot, err = r.VarInt()
	if err != nil {
		return 0, "", err
	}
	objectiveName, err = r.String()
	return slot, objectiveName, err
}

// EncodeSetScorePacket encodes ClientboundSetScorePacket (0x6e in protocol 775).
// Wire layout:
//   - Owner (String)
//   - ObjectiveName (String)
//   - Value (VarInt)
//   - HasDisplay (Bool) + [Display (NBT Tag)]
//   - HasNumberFormat (Bool) + [NumberFormat]
func EncodeSetScorePacket(entry ScoreEntry) []byte {
	w := protocol.NewWriter(64)
	w.String(entry.Holder)
	w.String(entry.ObjectiveName)
	w.VarInt(entry.Value)
	if entry.Display != nil {
		w.Bool(true)
		w.Raw(entry.Display.MarshalNBT())
	} else {
		w.Bool(false)
	}
	writeOptionalNumberFormat(w, entry.NumberFormat)
	return w.Bytes()
}

// DecodeSetScorePacket decodes ClientboundSetScorePacket (0x6e).
func DecodeSetScorePacket(r *protocol.Reader) (entry ScoreEntry, err error) {
	entry.Holder, err = r.String()
	if err != nil {
		return ScoreEntry{}, err
	}
	entry.ObjectiveName, err = r.String()
	if err != nil {
		return ScoreEntry{}, err
	}
	entry.Value, err = r.VarInt()
	if err != nil {
		return ScoreEntry{}, err
	}
	hasDisp, err := r.Bool()
	if err != nil {
		return ScoreEntry{}, err
	}
	if hasDisp {
		disp, err := ReadChatComponentNBT(r)
		if err != nil {
			return ScoreEntry{}, err
		}
		entry.Display = &disp
	}
	entry.NumberFormat, err = readOptionalNumberFormat(r)
	if err != nil {
		return ScoreEntry{}, err
	}
	return entry, nil
}

// EncodeResetScorePacket encodes ClientboundResetScorePacket (0x4f in protocol 775).
// Wire layout:
//   - Owner (String)
//   - HasObjectiveName (Bool) + [ObjectiveName (String)]
func EncodeResetScorePacket(holder, objectiveName string) []byte {
	w := protocol.NewWriter(32)
	w.String(holder)
	if objectiveName != "" {
		w.Bool(true)
		w.String(objectiveName)
	} else {
		w.Bool(false)
	}
	return w.Bytes()
}

// DecodeResetScorePacket decodes ClientboundResetScorePacket (0x4f).
func DecodeResetScorePacket(r *protocol.Reader) (holder, objectiveName string, err error) {
	holder, err = r.String()
	if err != nil {
		return "", "", err
	}
	hasObj, err := r.Bool()
	if err != nil {
		return "", "", err
	}
	if hasObj {
		objectiveName, err = r.String()
		if err != nil {
			return "", "", err
		}
	}
	return holder, objectiveName, nil
}
