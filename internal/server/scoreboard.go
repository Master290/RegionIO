package server

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Objective render types (VarInt in ClientboundSetObjectivePacket).
const (
	ObjectiveRenderInteger int32 = 0 // "integer"
	ObjectiveRenderHearts  int32 = 1 // "hearts"
)

// Scoreboard DisplaySlot network IDs in vanilla 26.1.2 (0..18).
const (
	DisplaySlotList                   int32 = 0  // "list"
	DisplaySlotSidebar                int32 = 1  // "sidebar"
	DisplaySlotBelowName              int32 = 2  // "below_name"
	DisplaySlotSidebarTeamBlack       int32 = 3  // "sidebar.team.black"
	DisplaySlotSidebarTeamDarkBlue    int32 = 4  // "sidebar.team.dark_blue"
	DisplaySlotSidebarTeamDarkGreen   int32 = 5  // "sidebar.team.dark_green"
	DisplaySlotSidebarTeamDarkAqua    int32 = 6  // "sidebar.team.dark_aqua"
	DisplaySlotSidebarTeamDarkRed     int32 = 7  // "sidebar.team.dark_red"
	DisplaySlotSidebarTeamDarkPurple  int32 = 8  // "sidebar.team.dark_purple"
	DisplaySlotSidebarTeamGold        int32 = 9  // "sidebar.team.gold"
	DisplaySlotSidebarTeamGray        int32 = 10 // "sidebar.team.gray"
	DisplaySlotSidebarTeamDarkGray    int32 = 11 // "sidebar.team.dark_gray"
	DisplaySlotSidebarTeamBlue        int32 = 12 // "sidebar.team.blue"
	DisplaySlotSidebarTeamGreen       int32 = 13 // "sidebar.team.green"
	DisplaySlotSidebarTeamAqua        int32 = 14 // "sidebar.team.aqua"
	DisplaySlotSidebarTeamRed         int32 = 15 // "sidebar.team.red"
	DisplaySlotSidebarTeamLightPurple int32 = 16 // "sidebar.team.light_purple"
	DisplaySlotSidebarTeamYellow      int32 = 17 // "sidebar.team.yellow"
	DisplaySlotSidebarTeamWhite       int32 = 18 // "sidebar.team.white"
	DisplaySlotCount                  int   = 19
)

var displaySlotNames = [DisplaySlotCount]string{
	DisplaySlotList:                   "list",
	DisplaySlotSidebar:                "sidebar",
	DisplaySlotBelowName:              "below_name",
	DisplaySlotSidebarTeamBlack:       "sidebar.team.black",
	DisplaySlotSidebarTeamDarkBlue:    "sidebar.team.dark_blue",
	DisplaySlotSidebarTeamDarkGreen:   "sidebar.team.dark_green",
	DisplaySlotSidebarTeamDarkAqua:    "sidebar.team.dark_aqua",
	DisplaySlotSidebarTeamDarkRed:     "sidebar.team.dark_red",
	DisplaySlotSidebarTeamDarkPurple:  "sidebar.team.dark_purple",
	DisplaySlotSidebarTeamGold:        "sidebar.team.gold",
	DisplaySlotSidebarTeamGray:        "sidebar.team.gray",
	DisplaySlotSidebarTeamDarkGray:    "sidebar.team.dark_gray",
	DisplaySlotSidebarTeamBlue:        "sidebar.team.blue",
	DisplaySlotSidebarTeamGreen:       "sidebar.team.green",
	DisplaySlotSidebarTeamAqua:        "sidebar.team.aqua",
	DisplaySlotSidebarTeamRed:         "sidebar.team.red",
	DisplaySlotSidebarTeamLightPurple: "sidebar.team.light_purple",
	DisplaySlotSidebarTeamYellow:      "sidebar.team.yellow",
	DisplaySlotSidebarTeamWhite:       "sidebar.team.white",
}

// ParseDisplaySlot resolves a display slot name ("list", "sidebar",
// "below_name", or "sidebar.team.<color>") into its vanilla network ID (0..18).
func ParseDisplaySlot(name string) (int32, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "belowname" {
		lower = "below_name"
	} else if strings.HasPrefix(lower, "sidebar_team_") {
		lower = "sidebar.team." + strings.TrimPrefix(lower, "sidebar_team_")
	} else if strings.HasPrefix(lower, "team_") {
		lower = "sidebar.team." + strings.TrimPrefix(lower, "team_")
	}
	for i, s := range displaySlotNames {
		if s == lower {
			return int32(i), true
		}
	}
	return -1, false
}

// DisplaySlotName returns the canonical name of a display slot ID (0..18).
func DisplaySlotName(slot int32) string {
	if slot < 0 || int(slot) >= len(displaySlotNames) {
		return ""
	}
	return displaySlotNames[slot]
}

// Vanilla 26.1.2 NumberFormatType network IDs.
const (
	NumberFormatBlank  int32 = 0 // minecraft:blank
	NumberFormatStyled int32 = 1 // minecraft:styled
	NumberFormatFixed  int32 = 2 // minecraft:fixed
)

// ScoreNumberFormat describes an optional custom number format for an objective
// or individual score entry.
type ScoreNumberFormat struct {
	Type  int32         // NumberFormatBlank (0), NumberFormatStyled (1), NumberFormatFixed (2)
	Style ChatComponent // Style fields (Color, Bold, Italic, ...) when Type == NumberFormatStyled
	Fixed ChatComponent // Replacement component when Type == NumberFormatFixed
}

// BlankNumberFormat constructs a blank ScoreNumberFormat (hides score numbers).
func BlankNumberFormat() *ScoreNumberFormat {
	return &ScoreNumberFormat{Type: NumberFormatBlank}
}

// StyledNumberFormat constructs a styled ScoreNumberFormat.
func StyledNumberFormat(style ChatComponent) *ScoreNumberFormat {
	return &ScoreNumberFormat{Type: NumberFormatStyled, Style: style}
}

// FixedNumberFormat constructs a fixed replacement ScoreNumberFormat.
func FixedNumberFormat(fixed ChatComponent) *ScoreNumberFormat {
	return &ScoreNumberFormat{Type: NumberFormatFixed, Fixed: fixed}
}

func cloneNumberFormat(nf *ScoreNumberFormat) *ScoreNumberFormat {
	if nf == nil {
		return nil
	}
	cp := *nf
	return &cp
}

// ScoreboardObjective represents one scoreboard objective.
type ScoreboardObjective struct {
	Name              string
	Criteria          string
	DisplayName       ChatComponent
	RenderType        int32 // ObjectiveRenderInteger (0) or ObjectiveRenderHearts (1)
	DisplayAutoUpdate bool
	NumberFormat      *ScoreNumberFormat
}

// ScoreEntry represents one holder's score in a ScoreboardObjective.
type ScoreEntry struct {
	Holder        string
	ObjectiveName string
	Value         int32
	Locked        bool
	Display       *ChatComponent
	NumberFormat  *ScoreNumberFormat
}

type scoreboardManager struct {
	mu           sync.RWMutex
	objectives   map[string]*ScoreboardObjective
	scores       map[string]map[string]*ScoreEntry // objectiveName -> holderName -> *ScoreEntry
	displaySlots [DisplaySlotCount]string          // slot -> objectiveName
	teams        map[string]*ScoreboardTeam        // teamName -> *ScoreboardTeam
	memberTeam   map[string]string                 // memberName -> teamName
}

var serverScoreboards sync.Map // map[*Server]*scoreboardManager

func newScoreboardManager() *scoreboardManager {
	return &scoreboardManager{
		objectives: make(map[string]*ScoreboardObjective),
		scores:     make(map[string]map[string]*ScoreEntry),
		teams:      make(map[string]*ScoreboardTeam),
		memberTeam: make(map[string]string),
	}
}

func (s *Server) scoreboard() *scoreboardManager {
	if s == nil {
		return newScoreboardManager()
	}
	if v, ok := serverScoreboards.Load(s); ok {
		return v.(*scoreboardManager)
	}
	sb := newScoreboardManager()
	actual, _ := serverScoreboards.LoadOrStore(s, sb)
	return actual.(*scoreboardManager)
}

func defaultRenderTypeForCriteria(criteria string) int32 {
	if strings.EqualFold(strings.TrimSpace(criteria), "health") {
		return ObjectiveRenderHearts
	}
	return ObjectiveRenderInteger
}

// CreateObjective registers a new scoreboard objective and broadcasts
// ClientboundSetObjectivePacket (mode 0) to all connected players.
func (s *Server) CreateObjective(name, criteria string, displayName ChatComponent) (*ScoreboardObjective, error) {
	if s == nil {
		return nil, errors.New("scoreboard: nil server")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("objective name must not be empty")
	}
	if len(name) > 32767 {
		return nil, errors.New("objective name is too long")
	}
	criteria = strings.TrimSpace(criteria)
	if criteria == "" {
		criteria = "dummy"
	}
	if displayName.IsEmpty() {
		displayName = TextComponent(name)
	}

	sb := s.scoreboard()
	sb.mu.Lock()
	if _, exists := sb.objectives[name]; exists {
		sb.mu.Unlock()
		return nil, fmt.Errorf("an objective already exists by the name %q", name)
	}
	obj := &ScoreboardObjective{
		Name:         name,
		Criteria:     criteria,
		DisplayName:  displayName,
		RenderType:   defaultRenderTypeForCriteria(criteria),
		NumberFormat: nil,
	}
	sb.objectives[name] = obj
	sb.scores[name] = make(map[string]*ScoreEntry)
	cp := cloneObjective(obj)
	sb.mu.Unlock()

	s.Broadcast(PlaySetObjectiveCB, EncodeSetObjectivePacket(ObjectiveMethodAdd, cp))
	return cp, nil
}

// RemoveObjective deletes a scoreboard objective, clears any display slots
// referencing it, and broadcasts ClientboundSetObjectivePacket (mode 1).
func (s *Server) RemoveObjective(name string) bool {
	if s == nil {
		return false
	}
	sb := s.scoreboard()
	sb.mu.Lock()
	obj, exists := sb.objectives[name]
	if !exists || obj == nil {
		sb.mu.Unlock()
		return false
	}
	cp := cloneObjective(obj)
	delete(sb.objectives, name)
	delete(sb.scores, name)
	var clearedSlots []int32
	for slotIdx := 0; slotIdx < DisplaySlotCount; slotIdx++ {
		if sb.displaySlots[slotIdx] == name {
			sb.displaySlots[slotIdx] = ""
			clearedSlots = append(clearedSlots, int32(slotIdx))
		}
	}
	sb.mu.Unlock()

	for _, slot := range clearedSlots {
		s.Broadcast(PlaySetDisplayObjectiveCB, EncodeSetDisplayObjectivePacket(slot, ""))
	}
	s.Broadcast(PlaySetObjectiveCB, EncodeSetObjectivePacket(ObjectiveMethodRemove, cp))
	return true
}

// UpdateObjective updates an existing objective's display name, render type, or
// number format and broadcasts ClientboundSetObjectivePacket (mode 2).
func (s *Server) UpdateObjective(name string, displayName ChatComponent, renderType int32, numberFormat *ScoreNumberFormat) bool {
	if s == nil {
		return false
	}
	sb := s.scoreboard()
	sb.mu.Lock()
	obj, exists := sb.objectives[name]
	if !exists || obj == nil {
		sb.mu.Unlock()
		return false
	}
	obj.DisplayName = displayName
	if renderType == ObjectiveRenderHearts {
		obj.RenderType = ObjectiveRenderHearts
	} else {
		obj.RenderType = ObjectiveRenderInteger
	}
	obj.NumberFormat = cloneNumberFormat(numberFormat)
	cp := cloneObjective(obj)
	sb.mu.Unlock()

	s.Broadcast(PlaySetObjectiveCB, EncodeSetObjectivePacket(ObjectiveMethodChange, cp))
	return true
}

// Objective returns a copy of the named objective if it exists.
func (s *Server) Objective(name string) (*ScoreboardObjective, bool) {
	if s == nil {
		return nil, false
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	obj, ok := sb.objectives[name]
	if !ok || obj == nil {
		return nil, false
	}
	return cloneObjective(obj), true
}

// Objectives returns a sorted slice of all registered scoreboard objectives.
func (s *Server) Objectives() []*ScoreboardObjective {
	if s == nil {
		return nil
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	out := make([]*ScoreboardObjective, 0, len(sb.objectives))
	for _, obj := range sb.objectives {
		if obj != nil {
			out = append(out, cloneObjective(obj))
		}
	}
	sb.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func cloneObjective(obj *ScoreboardObjective) *ScoreboardObjective {
	if obj == nil {
		return nil
	}
	cp := *obj
	cp.NumberFormat = cloneNumberFormat(obj.NumberFormat)
	return &cp
}

func cloneScoreEntry(sc *ScoreEntry) *ScoreEntry {
	if sc == nil {
		return nil
	}
	cp := *sc
	if sc.Display != nil {
		d := *sc.Display
		cp.Display = &d
	}
	cp.NumberFormat = cloneNumberFormat(sc.NumberFormat)
	return &cp
}

// SetDisplayObjective assigns objectiveName (or "" to clear) to a display slot
// (0..18) and broadcasts ClientboundSetDisplayObjectivePacket (0x62).
func (s *Server) SetDisplayObjective(slot int32, objectiveName string) error {
	if s == nil {
		return errors.New("scoreboard: nil server")
	}
	if slot < 0 || int(slot) >= DisplaySlotCount {
		return fmt.Errorf("invalid display slot %d", slot)
	}
	objectiveName = strings.TrimSpace(objectiveName)
	sb := s.scoreboard()
	sb.mu.Lock()
	if objectiveName != "" {
		if _, exists := sb.objectives[objectiveName]; !exists {
			sb.mu.Unlock()
			return fmt.Errorf("unknown scoreboard objective %q", objectiveName)
		}
	}
	sb.displaySlots[slot] = objectiveName
	sb.mu.Unlock()

	s.Broadcast(PlaySetDisplayObjectiveCB, EncodeSetDisplayObjectivePacket(slot, objectiveName))
	return nil
}

// DisplayObjective returns the objective name currently assigned to slot (0..18).
func (s *Server) DisplayObjective(slot int32) string {
	if s == nil || slot < 0 || int(slot) >= DisplaySlotCount {
		return ""
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	return sb.displaySlots[slot]
}

// SetScore sets holder's score in objectiveName and broadcasts
// ClientboundSetScorePacket (0x6e).
func (s *Server) SetScore(holder, objectiveName string, value int32) (*ScoreEntry, error) {
	if s == nil {
		return nil, errors.New("scoreboard: nil server")
	}
	holder = strings.TrimSpace(holder)
	objectiveName = strings.TrimSpace(objectiveName)
	if holder == "" || objectiveName == "" {
		return nil, errors.New("score holder and objective name must not be empty")
	}

	sb := s.scoreboard()
	sb.mu.Lock()
	obj, exists := sb.objectives[objectiveName]
	if !exists || obj == nil {
		sb.mu.Unlock()
		return nil, fmt.Errorf("unknown scoreboard objective %q", objectiveName)
	}
	byHolder := sb.scores[objectiveName]
	if byHolder == nil {
		byHolder = make(map[string]*ScoreEntry)
		sb.scores[objectiveName] = byHolder
	}
	entry := byHolder[holder]
	if entry == nil {
		entry = &ScoreEntry{
			Holder:        holder,
			ObjectiveName: objectiveName,
			Locked:        true,
		}
		byHolder[holder] = entry
	}
	entry.Value = value
	entry.Locked = true
	cp := cloneScoreEntry(entry)
	sb.mu.Unlock()

	s.Broadcast(PlaySetScoreCB, EncodeSetScorePacket(*cp))
	return cp, nil
}

// AddScore adds delta to holder's score in objectiveName (initializing to 0 if
// not yet tracked) and broadcasts ClientboundSetScorePacket (0x6e).
func (s *Server) AddScore(holder, objectiveName string, delta int32) (*ScoreEntry, error) {
	cur, _ := s.GetScore(holder, objectiveName)
	return s.SetScore(holder, objectiveName, cur+delta)
}

// GetScore returns holder's score in objectiveName and whether a score entry is
// currently tracked.
func (s *Server) GetScore(holder, objectiveName string) (int32, bool) {
	if s == nil {
		return 0, false
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	byHolder := sb.scores[objectiveName]
	if byHolder == nil {
		return 0, false
	}
	entry, ok := byHolder[holder]
	if !ok || entry == nil {
		return 0, false
	}
	return entry.Value, true
}

// GetScoreEntry returns a copy of holder's full ScoreEntry in objectiveName.
func (s *Server) GetScoreEntry(holder, objectiveName string) (*ScoreEntry, bool) {
	if s == nil {
		return nil, false
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()
	byHolder := sb.scores[objectiveName]
	if byHolder == nil {
		return nil, false
	}
	entry, ok := byHolder[holder]
	if !ok || entry == nil {
		return nil, false
	}
	return cloneScoreEntry(entry), true
}

// SetScoreDisplay updates the custom display name and/or number format of an
// individual score entry and broadcasts ClientboundSetScorePacket (0x6e).
func (s *Server) SetScoreDisplay(holder, objectiveName string, display *ChatComponent, numberFormat *ScoreNumberFormat) (*ScoreEntry, error) {
	if s == nil {
		return nil, errors.New("scoreboard: nil server")
	}
	sb := s.scoreboard()
	sb.mu.Lock()
	if _, exists := sb.objectives[objectiveName]; !exists {
		sb.mu.Unlock()
		return nil, fmt.Errorf("unknown scoreboard objective %q", objectiveName)
	}
	byHolder := sb.scores[objectiveName]
	if byHolder == nil {
		byHolder = make(map[string]*ScoreEntry)
		sb.scores[objectiveName] = byHolder
	}
	entry := byHolder[holder]
	if entry == nil {
		entry = &ScoreEntry{
			Holder:        holder,
			ObjectiveName: objectiveName,
			Locked:        true,
		}
		byHolder[holder] = entry
	}
	if display != nil {
		d := *display
		entry.Display = &d
	}
	if numberFormat != nil {
		entry.NumberFormat = cloneNumberFormat(numberFormat)
	}
	cp := cloneScoreEntry(entry)
	sb.mu.Unlock()

	s.Broadcast(PlaySetScoreCB, EncodeSetScorePacket(*cp))
	return cp, nil
}

// ClearScoreDisplayName clears the custom display text on an individual score.
func (s *Server) ClearScoreDisplayName(holder, objectiveName string) (*ScoreEntry, error) {
	if s == nil {
		return nil, errors.New("scoreboard: nil server")
	}
	sb := s.scoreboard()
	sb.mu.Lock()
	byHolder := sb.scores[objectiveName]
	if byHolder == nil || byHolder[holder] == nil {
		sb.mu.Unlock()
		return nil, fmt.Errorf("no score for %s in %s", holder, objectiveName)
	}
	byHolder[holder].Display = nil
	cp := cloneScoreEntry(byHolder[holder])
	sb.mu.Unlock()

	s.Broadcast(PlaySetScoreCB, EncodeSetScorePacket(*cp))
	return cp, nil
}

// EnableTriggerScore unlocks a "trigger" objective score for holder.
func (s *Server) EnableTriggerScore(holder, objectiveName string) error {
	if s == nil {
		return errors.New("scoreboard: nil server")
	}
	sb := s.scoreboard()
	sb.mu.Lock()
	obj, exists := sb.objectives[objectiveName]
	if !exists || obj == nil {
		sb.mu.Unlock()
		return fmt.Errorf("unknown scoreboard objective %q", objectiveName)
	}
	if !strings.EqualFold(obj.Criteria, "trigger") {
		sb.mu.Unlock()
		return fmt.Errorf("objective %q is not a trigger objective", objectiveName)
	}
	byHolder := sb.scores[objectiveName]
	if byHolder == nil {
		byHolder = make(map[string]*ScoreEntry)
		sb.scores[objectiveName] = byHolder
	}
	entry := byHolder[holder]
	if entry == nil {
		entry = &ScoreEntry{
			Holder:        holder,
			ObjectiveName: objectiveName,
		}
		byHolder[holder] = entry
	}
	entry.Locked = false
	cp := cloneScoreEntry(entry)
	sb.mu.Unlock()

	s.Broadcast(PlaySetScoreCB, EncodeSetScorePacket(*cp))
	return nil
}

// ResetScore removes holder's score in objectiveName (or in all objectives when
// objectiveName == "") and broadcasts ClientboundResetScorePacket (0x4f).
func (s *Server) ResetScore(holder, objectiveName string) int {
	if s == nil {
		return 0
	}
	holder = strings.TrimSpace(holder)
	objectiveName = strings.TrimSpace(objectiveName)
	if holder == "" {
		return 0
	}

	sb := s.scoreboard()
	sb.mu.Lock()
	removed := 0
	if objectiveName != "" {
		if byHolder := sb.scores[objectiveName]; byHolder != nil {
			if _, ok := byHolder[holder]; ok {
				delete(byHolder, holder)
				removed = 1
			}
		}
		sb.mu.Unlock()
		if removed > 0 {
			s.Broadcast(PlayResetScoreCB, EncodeResetScorePacket(holder, objectiveName))
		}
		return removed
	}

	for _, byHolder := range sb.scores {
		if byHolder != nil {
			if _, ok := byHolder[holder]; ok {
				delete(byHolder, holder)
				removed++
			}
		}
	}
	sb.mu.Unlock()
	if removed > 0 {
		s.Broadcast(PlayResetScoreCB, EncodeResetScorePacket(holder, ""))
	}
	return removed
}

// IncrementCriteriaObjectives increments all scoreboard objectives matching
// criteria (e.g. "deathCount", "totalKillCount", "playerKillCount") for holder.
func (s *Server) IncrementCriteriaObjectives(holder, criteria string, delta int32) {
	if s == nil || holder == "" {
		return
	}
	sb := s.scoreboard()
	sb.mu.RLock()
	var matching []string
	for name, obj := range sb.objectives {
		if obj != nil && strings.EqualFold(obj.Criteria, criteria) {
			matching = append(matching, name)
		}
	}
	sb.mu.RUnlock()

	for _, objName := range matching {
		_, _ = s.AddScore(holder, objName, delta)
	}
}
