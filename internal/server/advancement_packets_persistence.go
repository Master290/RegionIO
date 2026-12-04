package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EncodeUpdateAdvancementsPacket encodes a protocol 775 clientbound
// update_advancements (0x82) packet body matching
// ClientboundUpdateAdvancementsPacket.STREAM_CODEC.
func EncodeUpdateAdvancementsPacket(
	reset bool,
	added []*AdvancementDef,
	removed []string,
	progress map[string]*AdvancementProgress,
	showAdvancements bool,
) []byte {
	w := protocol.NewWriter(256)
	w.Bool(reset)

	// 1. Added List<AdvancementHolder>
	w.VarInt(int32(len(added)))
	for _, def := range added {
		writeAdvancementHolder(w, def)
	}

	// 2. Removed Set<Identifier>
	w.VarInt(int32(len(removed)))
	for _, remID := range removed {
		w.String(canonicalAdvancementID(remID))
	}

	// 3. Progress Map<Identifier, AdvancementProgress> (sorted keys for determinism)
	keys := make([]string, 0, len(progress))
	for k := range progress {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w.VarInt(int32(len(keys)))
	for _, k := range keys {
		w.String(canonicalAdvancementID(k))
		writeAdvancementProgress(w, progress[k])
	}

	// 4. showAdvancements flag
	w.Bool(showAdvancements)
	return w.Bytes()
}

func writeAdvancementHolder(w *protocol.Writer, def *AdvancementDef) {
	w.String(canonicalAdvancementID(def.ID))
	if def.ParentID != "" {
		w.Bool(true)
		w.String(canonicalAdvancementID(def.ParentID))
	} else {
		w.Bool(false)
	}

	if def.Display != nil {
		w.Bool(true)
		writeAdvancementDisplay(w, def.Display)
	} else {
		w.Bool(false)
	}

	// AdvancementRequirements: List<List<String>>
	w.VarInt(int32(len(def.Requirements)))
	for _, group := range def.Requirements {
		w.VarInt(int32(len(group)))
		for _, crit := range group {
			w.String(crit)
		}
	}

	w.Bool(def.SendsTelemetryEvent)
}

func writeAdvancementDisplay(w *protocol.Writer, d *AdvancementDisplay) {
	// Title & Description as trusted NBT text components.
	w.Raw(nbt.Marshal(nbt.String(d.Title)))
	w.Raw(nbt.Marshal(nbt.String(d.Description)))

	// Icon ItemStackTemplate.STREAM_CODEC:
	// Item (VarInt registry ID, must be non-air >= 1) + count (VarInt) + empty DataComponentPatch (0, 0).
	itemID, ok := world.ItemNameToID(d.IconItem)
	if !ok || itemID <= 0 {
		itemID = 1 // fallback to stone (item ID 1) so ItemStackTemplate never sees air
	}
	w.VarInt(itemID)
	w.VarInt(1)
	w.VarInt(0) // added components
	w.VarInt(0) // removed components

	// AdvancementType enum VarInt (0=TASK, 1=CHALLENGE, 2=GOAL)
	frame := d.Frame
	if frame < 0 || frame > 2 {
		frame = AdvancementFrameTask
	}
	w.VarInt(frame)

	// Flags Int32 (bit 0 = hasBackground, bit 1 = showToast, bit 2 = hidden)
	var flags int32
	if d.Background != "" {
		flags |= AdvancementFlagHasBackground
	}
	if d.ShowToast {
		flags |= AdvancementFlagShowToast
	}
	if d.Hidden {
		flags |= AdvancementFlagHidden
	}
	w.Int32(flags)

	if d.Background != "" {
		w.String(d.Background)
	}
	w.Float32(d.X)
	w.Float32(d.Y)
}

func writeAdvancementProgress(w *protocol.Writer, p *AdvancementProgress) {
	if p == nil || len(p.Criteria) == 0 {
		w.VarInt(0)
		return
	}
	critNames := make([]string, 0, len(p.Criteria))
	for name := range p.Criteria {
		critNames = append(critNames, name)
	}
	sort.Strings(critNames)

	w.VarInt(int32(len(critNames)))
	for _, name := range critNames {
		w.String(name)
		cp := p.Criteria[name]
		if cp.IsDone() {
			w.Bool(true)
			w.Int64(cp.ObtainedMillis())
		} else {
			w.Bool(false)
		}
	}
}

// EncodeSelectAdvancementsTabPacket encodes a clientbound
// select_advancements_tab (0x55) packet body.
func EncodeSelectAdvancementsTabPacket(tab string) []byte {
	w := protocol.NewWriter(32)
	tab = strings.TrimSpace(tab)
	if tab == "" {
		w.Bool(false)
	} else {
		w.Bool(true)
		w.String(canonicalAdvancementID(tab))
	}
	return w.Bytes()
}

// DecodeSeenAdvancementsPacket parses a protocol 775 serverbound
// seen_advancements (0x32) packet body.
func DecodeSeenAdvancementsPacket(r *protocol.Reader) (action int32, tab string, err error) {
	action, err = r.VarInt()
	if err != nil {
		return 0, "", err
	}
	if action == SeenAdvancementsOpenedTab {
		tab, err = r.String()
		if err != nil {
			return action, "", err
		}
	}
	return action, tab, nil
}

// HandleSeenAdvancements processes a serverbound seen_advancements packet.
func (s *Server) HandleSeenAdvancements(session *PlayerSession, action int32, tab string) error {
	if s == nil || session == nil {
		return nil
	}
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	if action == SeenAdvancementsOpenedTab {
		tr.selectedTab = canonicalAdvancementID(tab)
	}
	selected := tr.selectedTab
	tr.mu.Unlock()

	if action == SeenAdvancementsOpenedTab && session.send != nil {
		return session.send(PlaySelectAdvancementsTab, EncodeSelectAdvancementsTabPacket(selected))
	}
	return nil
}

// SendInitialAdvancements sends a full reset update_advancements packet to
// session containing all registered advancement definitions and current progress.
func (s *Server) SendInitialAdvancements(session *PlayerSession) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	reg := DefaultAdvancementRegistry()
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	added := reg.All()
	progMap := make(map[string]*AdvancementProgress, len(tr.progress))
	for _, def := range added {
		tr.sentDefs[def.ID] = true
		if p, ok := tr.progress[def.ID]; ok && p.HasProgress() {
			progMap[def.ID] = p.Clone()
		}
	}
	tr.mu.Unlock()

	if session.send == nil {
		return nil
	}
	pkt := EncodeUpdateAdvancementsPacket(true, added, nil, progMap, false)
	return session.send(PlayUpdateAdvancements, pkt)
}

// --- Persistence: Player NBT Compound & Vanilla JSON ---

// EncodePlayerAdvancementsNBT serializes session's advancement progress into an
// NBT compound suitable for storing under the "Advancements" tag in playerdata.
func EncodePlayerAdvancementsNBT(session *PlayerSession) *nbt.Compound {
	root := nbt.NewCompound()
	if session == nil {
		return root
	}
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()

	if tr.selectedTab != "" {
		root.Set("SelectedTab", nbt.String(tr.selectedTab))
	}

	advComp := nbt.NewCompound()
	keys := make([]string, 0, len(tr.progress))
	for k := range tr.progress {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, id := range keys {
		prog := tr.progress[id]
		if prog == nil || !prog.HasProgress() {
			continue
		}
		entryComp := nbt.NewCompound()
		critComp := nbt.NewCompound()

		cNames := make([]string, 0, len(prog.Criteria))
		for c := range prog.Criteria {
			cNames = append(cNames, c)
		}
		sort.Strings(cNames)
		for _, c := range cNames {
			cp := prog.Criteria[c]
			if cp.IsDone() {
				critComp.Set(c, nbt.Long(cp.ObtainedMillis()))
			}
		}
		entryComp.Set("criteria", critComp)
		if prog.IsDone() {
			entryComp.Set("done", nbt.Byte(1))
		} else {
			entryComp.Set("done", nbt.Byte(0))
		}
		advComp.Set(id, entryComp)
	}
	root.Set("Progress", advComp)
	return root
}

// DecodePlayerAdvancementsNBT restores session's advancement progress from an
// NBT compound previously produced by EncodePlayerAdvancementsNBT.
func DecodePlayerAdvancementsNBT(session *PlayerSession, comp *nbt.Compound) {
	if session == nil || comp == nil {
		return
	}
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()

	if tabTag, ok := comp.Get("SelectedTab"); ok {
		if s, ok := tabTag.(nbt.String); ok {
			tr.selectedTab = string(s)
		}
	}

	progTag, ok := comp.Get("Progress")
	if !ok {
		return
	}
	progComp, ok := progTag.(*nbt.Compound)
	if !ok {
		return
	}

	for _, def := range DefaultAdvancementRegistry().All() {
		rawEntry, ok := progComp.Get(def.ID)
		if !ok {
			continue
		}
		entryComp, ok := rawEntry.(*nbt.Compound)
		if !ok {
			continue
		}
		rawCrit, ok := entryComp.Get("criteria")
		if !ok {
			continue
		}
		critComp, ok := rawCrit.(*nbt.Compound)
		if !ok {
			continue
		}
		p := tr.progress[def.ID]
		if p == nil {
			p = NewAdvancementProgress(def)
			tr.progress[def.ID] = p
		}
		for _, cName := range def.Criteria {
			tVal, ok := critComp.Get(cName)
			if !ok {
				continue
			}
			switch v := tVal.(type) {
			case nbt.Long:
				if int64(v) > 0 {
					p.Criteria[cName] = CriterionProgress{Obtained: time.UnixMilli(int64(v)).UTC()}
				}
			case nbt.String:
				if parsed, err := time.Parse(advancementTimeFormat, string(v)); err == nil {
					p.Criteria[cName] = CriterionProgress{Obtained: parsed.UTC()}
				}
			}
		}
	}
}

// SaveAdvancementsToPlayerCompound writes session's advancement state under the
// "Advancements" key of a playerdata root NBT compound.
func SaveAdvancementsToPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	root.Set("Advancements", EncodePlayerAdvancementsNBT(session))
}

// LoadAdvancementsFromPlayerCompound restores session's advancement state from
// the "Advancements" key of a playerdata root NBT compound, if present.
func LoadAdvancementsFromPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	if tag, ok := root.Get("Advancements"); ok {
		if comp, ok := tag.(*nbt.Compound); ok {
			DecodePlayerAdvancementsNBT(session, comp)
		}
	}
}

type jsonAdvancementEntry struct {
	Criteria map[string]string `json:"criteria"`
	Done     bool              `json:"done"`
}

// MarshalPlayerAdvancementsJSON serializes session's advancement progress in
// vanilla's <world>/advancements/<uuid>.json format.
func MarshalPlayerAdvancementsJSON(session *PlayerSession) ([]byte, error) {
	if session == nil {
		return nil, errors.New("server: nil player session")
	}
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	rawMap := make(map[string]any)
	for id, prog := range tr.progress {
		if prog == nil || !prog.HasProgress() {
			continue
		}
		critMap := make(map[string]string)
		for c, cp := range prog.Criteria {
			if cp.IsDone() {
				critMap[c] = cp.Obtained.UTC().Format(advancementTimeFormat)
			}
		}
		rawMap[id] = jsonAdvancementEntry{
			Criteria: critMap,
			Done:     prog.IsDone(),
		}
	}
	rawMap["DataVersion"] = 4788
	tr.mu.Unlock()
	return json.MarshalIndent(rawMap, "", "  ")
}

// UnmarshalPlayerAdvancementsJSON loads session's advancement progress from
// vanilla's <world>/advancements/<uuid>.json format.
func UnmarshalPlayerAdvancementsJSON(session *PlayerSession, data []byte) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()

	for k, msg := range raw {
		if k == "DataVersion" {
			continue
		}
		advID := canonicalAdvancementID(k)
		def, ok := AdvancementByID(advID)
		if !ok {
			continue
		}
		var entry jsonAdvancementEntry
		if err := json.Unmarshal(msg, &entry); err != nil {
			continue
		}
		p := tr.progress[advID]
		if p == nil {
			p = NewAdvancementProgress(def)
			tr.progress[advID] = p
		}
		for cName, timeStr := range entry.Criteria {
			if _, valid := p.Criteria[cName]; !valid {
				continue
			}
			t, err := time.Parse(advancementTimeFormat, timeStr)
			if err != nil {
				t = time.UnixMilli(1).UTC()
			}
			p.Criteria[cName] = CriterionProgress{Obtained: t.UTC()}
		}
	}
	return nil
}

// SavePlayerAdvancementsFile writes session's advancement progress to
// <WorldDir>/advancements/<uuid>.json when world persistence is enabled.
func (s *Server) SavePlayerAdvancementsFile(session *PlayerSession) error {
	if s == nil || session == nil || s.cfg.WorldDir == "" {
		return nil
	}
	advDir := filepath.Join(s.cfg.WorldDir, "advancements")
	if err := os.MkdirAll(advDir, 0o755); err != nil {
		return err
	}
	data, err := MarshalPlayerAdvancementsJSON(session)
	if err != nil {
		return err
	}
	target := filepath.Join(advDir, world.FormatPlayerUUID(session.Profile.UUID)+".json")
	return writeFileAtomic(target, data, 0o644)
}

// LoadPlayerAdvancementsFile loads session's advancement progress from
// <WorldDir>/advancements/<uuid>.json if the file exists on disk.
func (s *Server) LoadPlayerAdvancementsFile(session *PlayerSession) error {
	if s == nil || session == nil || s.cfg.WorldDir == "" {
		return nil
	}
	target := filepath.Join(s.cfg.WorldDir, "advancements", world.FormatPlayerUUID(session.Profile.UUID)+".json")
	data, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return UnmarshalPlayerAdvancementsJSON(session, data)
}
