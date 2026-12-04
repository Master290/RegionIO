package server

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Advancement protocol 775 (Minecraft 26.1.2) packet IDs.
const (
	PlaySelectAdvancementsTab int32 = 0x55 // clientbound select_advancements_tab
	PlayUpdateAdvancements    int32 = 0x82 // clientbound update_advancements
	PlaySeenAdvancementsSB    int32 = 0x32 // serverbound seen_advancements
)

// ServerboundSeenAdvancementsPacket action enum values.
const (
	SeenAdvancementsOpenedTab    int32 = 0
	SeenAdvancementsClosedScreen int32 = 1
)

// AdvancementType enum ordinals in DisplayInfo.serializeToNetwork.
const (
	AdvancementFrameTask      int32 = 0
	AdvancementFrameChallenge int32 = 1
	AdvancementFrameGoal      int32 = 2
)

// DisplayInfo network bitflags in DisplayInfo.serializeToNetwork.
const (
	AdvancementFlagHasBackground int32 = 1 << 0
	AdvancementFlagShowToast     int32 = 1 << 1
	AdvancementFlagHidden        int32 = 1 << 2
)

// Vanilla advancement tab background textures.
const (
	AdvancementBgStone     = "minecraft:gui/advancements/backgrounds/stone"
	AdvancementBgAdventure = "minecraft:gui/advancements/backgrounds/adventure"
	AdvancementBgHusbandry = "minecraft:gui/advancements/backgrounds/husbandry"
	AdvancementBgNether    = "minecraft:gui/advancements/backgrounds/nether"
	AdvancementBgEnd       = "minecraft:gui/advancements/backgrounds/end"
)

const advancementTimeFormat = "2006-01-02 15:04:05 -0700"

// AdvancementDisplay describes the client UI display properties of an advancement.
type AdvancementDisplay struct {
	Title          string
	Description    string
	IconItem       string
	Frame          int32
	Background     string
	ShowToast      bool
	AnnounceToChat bool
	Hidden         bool
	X              float32
	Y              float32
}

// AdvancementDef defines one registered advancement in the server tree.
type AdvancementDef struct {
	ID                  string
	ParentID            string
	Display             *AdvancementDisplay
	Criteria            []string
	Requirements        [][]string
	RewardXP            int32
	RewardRecipes       []string
	SendsTelemetryEvent bool
}

// CriterionProgress holds the completion timestamp of a single criterion.
type CriterionProgress struct {
	Obtained time.Time
}

// IsDone reports whether this criterion has been granted.
func (c CriterionProgress) IsDone() bool {
	return !c.Obtained.IsZero()
}

// ObtainedMillis returns the UTC epoch milliseconds when this criterion was
// obtained, or 0 if not yet obtained.
func (c CriterionProgress) ObtainedMillis() int64 {
	if c.Obtained.IsZero() {
		return 0
	}
	return c.Obtained.UnixMilli()
}

// AdvancementProgress tracks per-criterion completion for one advancement.
type AdvancementProgress struct {
	Criteria     map[string]CriterionProgress
	Requirements [][]string
}

// NewAdvancementProgress constructs an initialized AdvancementProgress for def.
func NewAdvancementProgress(def *AdvancementDef) *AdvancementProgress {
	p := &AdvancementProgress{
		Criteria: make(map[string]CriterionProgress),
	}
	if def != nil {
		for _, c := range def.Criteria {
			p.Criteria[c] = CriterionProgress{}
		}
		p.Requirements = cloneRequirements(def.Requirements)
	}
	return p
}

// Clone returns a deep copy of p.
func (p *AdvancementProgress) Clone() *AdvancementProgress {
	if p == nil {
		return nil
	}
	cp := &AdvancementProgress{
		Criteria:     make(map[string]CriterionProgress, len(p.Criteria)),
		Requirements: cloneRequirements(p.Requirements),
	}
	for k, v := range p.Criteria {
		cp.Criteria[k] = v
	}
	return cp
}

// IsDone reports whether all requirement groups are satisfied.
func (p *AdvancementProgress) IsDone() bool {
	if p == nil || len(p.Requirements) == 0 {
		return false
	}
	for _, group := range p.Requirements {
		if len(group) == 0 {
			continue
		}
		groupDone := false
		for _, crit := range group {
			if prog, ok := p.Criteria[crit]; ok && prog.IsDone() {
				groupDone = true
				break
			}
		}
		if !groupDone {
			return false
		}
	}
	return true
}

// HasProgress reports whether at least one criterion has been obtained.
func (p *AdvancementProgress) HasProgress() bool {
	if p == nil {
		return false
	}
	for _, prog := range p.Criteria {
		if prog.IsDone() {
			return true
		}
	}
	return false
}

// CompletedRequirements returns the number of satisfied requirement groups and
// the total number of requirement groups.
func (p *AdvancementProgress) CompletedRequirements() (done, total int) {
	if p == nil {
		return 0, 0
	}
	total = len(p.Requirements)
	for _, group := range p.Requirements {
		for _, crit := range group {
			if prog, ok := p.Criteria[crit]; ok && prog.IsDone() {
				done++
				break
			}
		}
	}
	return done, total
}

// Percent returns the completion ratio in [0.0, 1.0].
func (p *AdvancementProgress) Percent() float32 {
	done, total := p.CompletedRequirements()
	if total <= 0 {
		return 0
	}
	return float32(done) / float32(total)
}

func cloneRequirements(reqs [][]string) [][]string {
	if len(reqs) == 0 {
		return nil
	}
	out := make([][]string, len(reqs))
	for i, g := range reqs {
		cp := make([]string, len(g))
		copy(cp, g)
		out[i] = cp
	}
	return out
}

// AdvancementRegistry holds the ordered tree of vanilla 26.1.2 advancements.
type AdvancementRegistry struct {
	mu       sync.RWMutex
	defs     []*AdvancementDef
	byID     map[string]*AdvancementDef
	children map[string][]*AdvancementDef
}

var (
	defaultAdvRegOnce sync.Once
	defaultAdvReg     *AdvancementRegistry
)

// DefaultAdvancementRegistry returns the singleton advancement registry.
func DefaultAdvancementRegistry() *AdvancementRegistry {
	defaultAdvRegOnce.Do(func() {
		defaultAdvReg = buildVanillaAdvancementRegistry()
	})
	return defaultAdvReg
}

// registerIfAbsent adds def to the registry if its ID is not already present.
// It is safe for concurrent use with All, ByID, and Children.
func (r *AdvancementRegistry) registerIfAbsent(def *AdvancementDef) {
	if r == nil || def == nil || def.ID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[def.ID]; exists {
		return
	}
	r.defs = append(r.defs, def)
	r.byID[def.ID] = def
	if def.ParentID != "" {
		r.children[def.ParentID] = append(r.children[def.ParentID], def)
	}
}

// All returns all registered advancements in parent-first topological order.
func (r *AdvancementRegistry) All() []*AdvancementDef {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]*AdvancementDef, len(r.defs))
	copy(out, r.defs)
	r.mu.RUnlock()
	return out
}

// ByID looks up an advancement definition by canonical or short ID.
func (r *AdvancementRegistry) ByID(id string) (*AdvancementDef, bool) {
	if r == nil {
		return nil, false
	}
	key := canonicalAdvancementID(id)
	r.mu.RLock()
	def, ok := r.byID[key]
	r.mu.RUnlock()
	return def, ok
}

// Children returns the direct child advancements of parentID.
func (r *AdvancementRegistry) Children(parentID string) []*AdvancementDef {
	if r == nil {
		return nil
	}
	key := canonicalAdvancementID(parentID)
	r.mu.RLock()
	ch := r.children[key]
	out := make([]*AdvancementDef, len(ch))
	copy(out, ch)
	r.mu.RUnlock()
	return out
}

// AdvancementByID looks up an advancement in DefaultAdvancementRegistry.
func AdvancementByID(id string) (*AdvancementDef, bool) {
	return DefaultAdvancementRegistry().ByID(id)
}

func canonicalAdvancementID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		id = "minecraft:" + id
	}
	switch id {
	case "minecraft:nether/construct_beacon", "minecraft:construct_beacon", "minecraft:create_beacon":
		return "minecraft:nether/create_beacon"
	case "minecraft:create_full_beacon":
		return "minecraft:nether/create_full_beacon"
	}
	return id
}

func allOfCriteria(criteria ...string) ([]string, [][]string) {
	reqs := make([][]string, len(criteria))
	for i, c := range criteria {
		reqs[i] = []string{c}
	}
	return criteria, reqs
}

func anyOfCriteria(criteria ...string) ([]string, [][]string) {
	cp := make([]string, len(criteria))
	copy(cp, criteria)
	return cp, [][]string{cp}
}

type playerAdvancementTracker struct {
	mu          sync.Mutex
	progress    map[string]*AdvancementProgress
	sentDefs    map[string]bool
	selectedTab string
}

var playerAdvancements sync.Map // map[*PlayerSession]*playerAdvancementTracker

func getAdvancementTracker(session *PlayerSession) *playerAdvancementTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerAdvancements.Load(session); ok {
		return v.(*playerAdvancementTracker)
	}
	tr := &playerAdvancementTracker{
		progress: make(map[string]*AdvancementProgress),
		sentDefs: make(map[string]bool),
	}
	for _, def := range DefaultAdvancementRegistry().All() {
		tr.progress[def.ID] = NewAdvancementProgress(def)
	}
	actual, _ := playerAdvancements.LoadOrStore(session, tr)
	return actual.(*playerAdvancementTracker)
}

// AdvancementProgressFor returns a copy of session's progress on advancementID.
func (session *PlayerSession) AdvancementProgressFor(advancementID string) (*AdvancementProgress, bool) {
	if session == nil {
		return nil, false
	}
	id := canonicalAdvancementID(advancementID)
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	p, ok := tr.progress[id]
	if !ok {
		return nil, false
	}
	return p.Clone(), true
}

// HasCompletedAdvancement reports whether session has completed advancementID.
func (session *PlayerSession) HasCompletedAdvancement(advancementID string) bool {
	p, ok := session.AdvancementProgressFor(advancementID)
	return ok && p.IsDone()
}

// SelectedAdvancementTab returns the advancement tab identifier last opened by session.
func (session *PlayerSession) SelectedAdvancementTab() string {
	if session == nil {
		return ""
	}
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.selectedTab
}

// GrantCriterion grants a single criterion on advancementID for session.
// Returns true if the criterion was newly granted. When the advancement is
// completed as a result, XP rewards are awarded, a chat announcement is
// broadcast (if configured), and an incremental update_advancements packet is sent.
func (s *Server) GrantCriterion(session *PlayerSession, advancementID, criterion string) bool {
	return s.grantCriterionAt(session, advancementID, criterion, time.Now().UTC())
}

func (s *Server) grantCriterionAt(session *PlayerSession, advancementID, criterion string, when time.Time) bool {
	if session == nil {
		return false
	}
	advID := canonicalAdvancementID(advancementID)
	def, ok := AdvancementByID(advID)
	if !ok {
		return false
	}
	if when.IsZero() {
		when = time.Now().UTC()
	}

	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	prog, exists := tr.progress[advID]
	if !exists {
		prog = NewAdvancementProgress(def)
		tr.progress[advID] = prog
	}
	critProg, validCrit := prog.Criteria[criterion]
	if !validCrit || critProg.IsDone() {
		tr.mu.Unlock()
		return false
	}

	wasDone := prog.IsDone()
	prog.Criteria[criterion] = CriterionProgress{Obtained: when}
	nowDone := prog.IsDone()
	progSnapshot := prog.Clone()

	var newlyAdded []*AdvancementDef
	if !tr.sentDefs[advID] {
		newlyAdded = append(newlyAdded, def)
		tr.sentDefs[advID] = true
	}
	tr.mu.Unlock()

	if session.send != nil {
		updateProg := map[string]*AdvancementProgress{
			advID: progSnapshot,
		}
		pkt := EncodeUpdateAdvancementsPacket(false, newlyAdded, nil, updateProg, nowDone && !wasDone)
		_ = session.send(PlayUpdateAdvancements, pkt)
	}

	if !wasDone && nowDone {
		s.onAdvancementCompleted(session, def)
	}
	return true
}

func (s *Server) onAdvancementCompleted(session *PlayerSession, def *AdvancementDef) {
	if session == nil || def == nil {
		return
	}
	if s != nil && def.RewardXP > 0 {
		_ = s.AddPlayerExperience(session, def.RewardXP)
	}
	if s != nil && len(def.RewardRecipes) > 0 {
		s.UnlockRecipesByNames(session, def.RewardRecipes)
	}
	if s != nil && def.Display != nil && def.Display.AnnounceToChat && s.AnnounceAdvancements() {
		msg := FormatAdvancementChatAnnouncement(session.Profile.Name, def)
		if msg != "" {
			s.BroadcastSystemChat(msg)
		}
	}
}

// AdvancementAncestors returns advancementID along with all its parent/ancestor
// advancement IDs in root-first order (for `/advancement ... until|through`).
func AdvancementAncestors(advancementID string) []string {
	reg := DefaultAdvancementRegistry()
	if reg == nil {
		return nil
	}
	var chain []string
	seen := make(map[string]bool)
	cur := canonicalAdvancementID(advancementID)
	for cur != "" && !seen[cur] {
		seen[cur] = true
		def, ok := reg.ByID(cur)
		if !ok || def == nil {
			break
		}
		chain = append(chain, def.ID)
		cur = canonicalAdvancementID(def.ParentID)
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// AdvancementDescendants returns advancementID along with all its descendant
// advancement IDs in breadth-first order (for `/advancement ... from|through`).
func AdvancementDescendants(advancementID string) []string {
	reg := DefaultAdvancementRegistry()
	if reg == nil {
		return nil
	}
	rootDef, ok := reg.ByID(advancementID)
	if !ok || rootDef == nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	queue := []*AdvancementDef{rootDef}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil || seen[cur.ID] {
			continue
		}
		seen[cur.ID] = true
		out = append(out, cur.ID)
		queue = append(queue, reg.Children(cur.ID)...)
	}
	return out
}

// FormatAdvancementChatAnnouncement formats the vanilla chat message broadcast
// when playerName completes def.
func FormatAdvancementChatAnnouncement(playerName string, def *AdvancementDef) string {
	if def == nil || def.Display == nil || playerName == "" {
		return ""
	}
	switch def.Display.Frame {
	case AdvancementFrameChallenge:
		return fmt.Sprintf("%s has completed the challenge [%s]", playerName, def.Display.Title)
	case AdvancementFrameGoal:
		return fmt.Sprintf("%s has reached the goal [%s]", playerName, def.Display.Title)
	default:
		return fmt.Sprintf("%s has made the advancement [%s]", playerName, def.Display.Title)
	}
}

// GrantAdvancement grants all criteria required to complete advancementID for
// session. Returns true if any criterion was newly granted.
func (s *Server) GrantAdvancement(session *PlayerSession, advancementID string) bool {
	def, ok := AdvancementByID(advancementID)
	if !ok || session == nil {
		return false
	}
	changed := false
	now := time.Now().UTC()
	for _, crit := range def.Criteria {
		if s.grantCriterionAt(session, def.ID, crit, now) {
			changed = true
		}
	}
	return changed
}

// RevokeCriterion revokes a single criterion on advancementID for session.
// Returns true if the criterion had previously been granted.
func (s *Server) RevokeCriterion(session *PlayerSession, advancementID, criterion string) bool {
	if session == nil {
		return false
	}
	advID := canonicalAdvancementID(advancementID)
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	prog, ok := tr.progress[advID]
	if !ok {
		tr.mu.Unlock()
		return false
	}
	cp, exists := prog.Criteria[criterion]
	if !exists || !cp.IsDone() {
		tr.mu.Unlock()
		return false
	}
	prog.Criteria[criterion] = CriterionProgress{}
	progSnapshot := prog.Clone()
	tr.mu.Unlock()

	if session.send != nil {
		pkt := EncodeUpdateAdvancementsPacket(false, nil, nil, map[string]*AdvancementProgress{
			advID: progSnapshot,
		}, false)
		_ = session.send(PlayUpdateAdvancements, pkt)
	}
	return true
}

// RevokeAdvancement revokes all criteria on advancementID for session.
func (s *Server) RevokeAdvancement(session *PlayerSession, advancementID string) bool {
	def, ok := AdvancementByID(advancementID)
	if !ok || session == nil {
		return false
	}
	changed := false
	for _, crit := range def.Criteria {
		if s.RevokeCriterion(session, def.ID, crit) {
			changed = true
		}
	}
	return changed
}

// GrantAllAdvancements grants every registered advancement to session and
// returns the number of advancements that were newly modified.
func (s *Server) GrantAllAdvancements(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	count := 0
	for _, def := range DefaultAdvancementRegistry().All() {
		if s.GrantAdvancement(session, def.ID) {
			count++
		}
	}
	return count
}

// RevokeAllAdvancements revokes every registered advancement from session and
// returns the number of advancements that were modified.
func (s *Server) RevokeAllAdvancements(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	count := 0
	for _, def := range DefaultAdvancementRegistry().All() {
		if s.RevokeAdvancement(session, def.ID) {
			count++
		}
	}
	return count
}
