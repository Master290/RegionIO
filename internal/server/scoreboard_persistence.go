package server

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"regionio/internal/nbt"
)

func numberFormatToNBT(nf *ScoreNumberFormat) *nbt.Compound {
	if nf == nil {
		return nil
	}
	c := nbt.NewCompound()
	switch nf.Type {
	case NumberFormatBlank:
		c.Set("type", nbt.String("minecraft:blank"))
	case NumberFormatStyled:
		c.Set("type", nbt.String("minecraft:styled"))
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
		c.Set("style", styleComp)
	case NumberFormatFixed:
		c.Set("type", nbt.String("minecraft:fixed"))
		c.Set("value", nf.Fixed.ToNBT())
	}
	return c
}

func numberFormatFromNBT(c *nbt.Compound) *ScoreNumberFormat {
	if c == nil {
		return nil
	}
	t, _ := getNBTString(c, "type")
	switch canonicalResourceName(t) {
	case "minecraft:blank":
		return BlankNumberFormat()
	case "minecraft:styled":
		var style ChatComponent
		if stTag, ok := c.Get("style"); ok {
			style = ChatComponentFromNBT(stTag)
		}
		return StyledNumberFormat(style)
	case "minecraft:fixed":
		var fixed ChatComponent
		if valTag, ok := c.Get("value"); ok {
			fixed = ChatComponentFromNBT(valTag)
		}
		return FixedNumberFormat(fixed)
	default:
		return nil
	}
}

// SaveScoreboardToNBT serializes all objectives, scores, display slots, and
// teams into the vanilla <WorldDir>/data/scoreboard.dat root compound.
func (s *Server) SaveScoreboardToNBT() *nbt.Compound {
	root := nbt.NewCompound()
	root.Set("DataVersion", nbt.Int(mapDataVersion26_1_2))
	data := nbt.NewCompound()
	root.Set("data", data)
	if s == nil {
		return root
	}

	sb := s.scoreboard()
	sb.mu.RLock()
	defer sb.mu.RUnlock()

	// 1. Objectives
	objElems := make([]nbt.Tag, 0, len(sb.objectives))
	for _, obj := range sb.objectives {
		if obj == nil {
			continue
		}
		oc := nbt.NewCompound()
		oc.Set("Name", nbt.String(obj.Name))
		oc.Set("CriteriaName", nbt.String(obj.Criteria))
		oc.Set("DisplayName", nbt.String(obj.DisplayName.ToJSON()))
		renderStr := "integer"
		if obj.RenderType == ObjectiveRenderHearts {
			renderStr = "hearts"
		}
		oc.Set("RenderType", nbt.String(renderStr))
		oc.Set("display_auto_update", boolToNBTByte(obj.DisplayAutoUpdate))
		if nfComp := numberFormatToNBT(obj.NumberFormat); nfComp != nil {
			oc.Set("format", nfComp)
		}
		objElems = append(objElems, oc)
	}
	data.Set("Objectives", nbt.List{ElemID: nbt.TagCompound, Elems: objElems})

	// 2. PlayerScores
	var scoreElems []nbt.Tag
	for _, byHolder := range sb.scores {
		for _, sc := range byHolder {
			if sc == nil {
				continue
			}
			scComp := nbt.NewCompound()
			scComp.Set("Name", nbt.String(sc.Holder))
			scComp.Set("Objective", nbt.String(sc.ObjectiveName))
			scComp.Set("Score", nbt.Int(sc.Value))
			scComp.Set("Locked", boolToNBTByte(sc.Locked))
			if sc.Display != nil {
				scComp.Set("display", nbt.String(sc.Display.ToJSON()))
			}
			if nfComp := numberFormatToNBT(sc.NumberFormat); nfComp != nil {
				scComp.Set("format", nfComp)
			}
			scoreElems = append(scoreElems, scComp)
		}
	}
	data.Set("PlayerScores", nbt.List{ElemID: nbt.TagCompound, Elems: scoreElems})

	// 3. DisplaySlots
	dsComp := nbt.NewCompound()
	for slotIdx, objName := range sb.displaySlots {
		if objName != "" {
			dsComp.Set(DisplaySlotName(int32(slotIdx)), nbt.String(objName))
		}
	}
	data.Set("DisplaySlots", dsComp)

	// 4. Teams
	teamElems := make([]nbt.Tag, 0, len(sb.teams))
	for _, team := range sb.teams {
		if team == nil {
			continue
		}
		tc := nbt.NewCompound()
		tc.Set("Name", nbt.String(team.Name))
		tc.Set("DisplayName", nbt.String(team.DisplayName.ToJSON()))
		tc.Set("TeamColor", nbt.String(ChatColorName(team.Color)))
		tc.Set("AllowFriendlyFire", boolToNBTByte(team.AllowFriendlyFire))
		tc.Set("SeeFriendlyInvisibles", boolToNBTByte(team.SeeFriendlyInvisibles))
		tc.Set("MemberNamePrefix", nbt.String(team.Prefix.ToJSON()))
		tc.Set("MemberNameSuffix", nbt.String(team.Suffix.ToJSON()))
		tc.Set("NameTagVisibility", nbt.String(team.NameTagVisibility))
		tc.Set("DeathMessageVisibility", nbt.String(team.DeathMessageVisibility))
		tc.Set("CollisionRule", nbt.String(team.CollisionRule))
		players := make([]nbt.Tag, 0, len(team.Members))
		for _, m := range team.Members {
			players = append(players, nbt.String(m))
		}
		tc.Set("Players", nbt.List{ElemID: nbt.TagString, Elems: players})
		teamElems = append(teamElems, tc)
	}
	data.Set("Teams", nbt.List{ElemID: nbt.TagCompound, Elems: teamElems})

	return root
}

// LoadScoreboardFromNBT populates the server's scoreboard state from a
// deserialized data/scoreboard.dat root compound.
func (s *Server) LoadScoreboardFromNBT(root *nbt.Compound) error {
	if s == nil || root == nil {
		return nil
	}
	data := root
	if inner, ok := root.Get("data"); ok {
		if c, ok := inner.(*nbt.Compound); ok && c != nil {
			data = c
		}
	}

	sb := s.scoreboard()
	sb.mu.Lock()
	defer sb.mu.Unlock()

	sb.objectives = make(map[string]*ScoreboardObjective)
	sb.scores = make(map[string]map[string]*ScoreEntry)
	sb.displaySlots = [DisplaySlotCount]string{}
	sb.teams = make(map[string]*ScoreboardTeam)
	sb.memberTeam = make(map[string]string)

	// 1. Objectives
	if objsTag, ok := data.Get("Objectives"); ok {
		if list, ok := objsTag.(nbt.List); ok {
			for _, elem := range list.Elems {
				oc, ok := elem.(*nbt.Compound)
				if !ok || oc == nil {
					continue
				}
				name, _ := getNBTString(oc, "Name")
				if name == "" {
					continue
				}
				criteria, _ := getNBTString(oc, "CriteriaName")
				if criteria == "" {
					criteria = "dummy"
				}
				dispRaw, _ := getNBTString(oc, "DisplayName")
				disp := ParseChatComponentOrText(dispRaw)
				if disp.IsEmpty() {
					disp = TextComponent(name)
				}
				renderStr, _ := getNBTString(oc, "RenderType")
				renderType := ObjectiveRenderInteger
				if strings.EqualFold(renderStr, "hearts") {
					renderType = ObjectiveRenderHearts
				}
				autoUpd, _ := getNBTBool(oc, "display_auto_update")
				var nf *ScoreNumberFormat
				if fmtTag, ok := oc.Get("format"); ok {
					if fc, ok := fmtTag.(*nbt.Compound); ok {
						nf = numberFormatFromNBT(fc)
					}
				}
				sb.objectives[name] = &ScoreboardObjective{
					Name:              name,
					Criteria:          criteria,
					DisplayName:       disp,
					RenderType:        renderType,
					DisplayAutoUpdate: autoUpd,
					NumberFormat:      nf,
				}
				sb.scores[name] = make(map[string]*ScoreEntry)
			}
		}
	}

	// 2. PlayerScores
	if scoresTag, ok := data.Get("PlayerScores"); ok {
		if list, ok := scoresTag.(nbt.List); ok {
			for _, elem := range list.Elems {
				sc, ok := elem.(*nbt.Compound)
				if !ok || sc == nil {
					continue
				}
				holder, _ := getNBTString(sc, "Name")
				objName, _ := getNBTString(sc, "Objective")
				if holder == "" || objName == "" {
					continue
				}
				if _, exists := sb.objectives[objName]; !exists {
					continue
				}
				val, _ := getNBTInt(sc, "Score")
				locked, hasLocked := getNBTBool(sc, "Locked")
				if !hasLocked {
					locked = true
				}
				entry := &ScoreEntry{
					Holder:        holder,
					ObjectiveName: objName,
					Value:         val,
					Locked:        locked,
				}
				if dispRaw, ok := getNBTString(sc, "display"); ok && dispRaw != "" {
					d := ParseChatComponentOrText(dispRaw)
					entry.Display = &d
				}
				if fmtTag, ok := sc.Get("format"); ok {
					if fc, ok := fmtTag.(*nbt.Compound); ok {
						entry.NumberFormat = numberFormatFromNBT(fc)
					}
				}
				if sb.scores[objName] == nil {
					sb.scores[objName] = make(map[string]*ScoreEntry)
				}
				sb.scores[objName][holder] = entry
			}
		}
	}

	// 3. DisplaySlots
	if dsTag, ok := data.Get("DisplaySlots"); ok {
		if dsComp, ok := dsTag.(*nbt.Compound); ok && dsComp != nil {
			for slotIdx := 0; slotIdx < DisplaySlotCount; slotIdx++ {
				slotName := DisplaySlotName(int32(slotIdx))
				if objName, ok := getNBTString(dsComp, slotName); ok && objName != "" {
					if _, exists := sb.objectives[objName]; exists {
						sb.displaySlots[slotIdx] = objName
					}
				}
			}
			// Legacy slot_0 / slot_1 / slot_2 compatibility
			for legacyIdx, slot := range []int32{DisplaySlotList, DisplaySlotSidebar, DisplaySlotBelowName} {
				key := fmt.Sprintf("slot_%d", legacyIdx)
				if objName, ok := getNBTString(dsComp, key); ok && objName != "" && sb.displaySlots[slot] == "" {
					if _, exists := sb.objectives[objName]; exists {
						sb.displaySlots[slot] = objName
					}
				}
			}
		}
	}

	// 4. Teams
	if teamsTag, ok := data.Get("Teams"); ok {
		if list, ok := teamsTag.(nbt.List); ok {
			for _, elem := range list.Elems {
				tc, ok := elem.(*nbt.Compound)
				if !ok || tc == nil {
					continue
				}
				name, _ := getNBTString(tc, "Name")
				if name == "" {
					continue
				}
				dispRaw, _ := getNBTString(tc, "DisplayName")
				disp := ParseChatComponentOrText(dispRaw)
				if disp.IsEmpty() {
					disp = TextComponent(name)
				}
				colName, _ := getNBTString(tc, "TeamColor")
				colID, ok := ChatColorID(colName)
				if !ok {
					colID = ChatColorReset
				}
				ff, hasFF := getNBTBool(tc, "AllowFriendlyFire")
				if !hasFF {
					ff = true
				}
				seeInv, hasSee := getNBTBool(tc, "SeeFriendlyInvisibles")
				if !hasSee {
					seeInv = true
				}
				prefixRaw, _ := getNBTString(tc, "MemberNamePrefix")
				suffixRaw, _ := getNBTString(tc, "MemberNameSuffix")
				nameVis, _ := getNBTString(tc, "NameTagVisibility")
				if nameVis == "" {
					nameVis = TeamVisibilityAlways
				}
				deathVis, _ := getNBTString(tc, "DeathMessageVisibility")
				if deathVis == "" {
					deathVis = TeamVisibilityAlways
				}
				collRule, _ := getNBTString(tc, "CollisionRule")
				if collRule == "" {
					collRule = TeamCollisionAlways
				}
				var members []string
				if pTag, ok := tc.Get("Players"); ok {
					if pList, ok := pTag.(nbt.List); ok {
						for _, pe := range pList.Elems {
							if ps, ok := pe.(nbt.String); ok && string(ps) != "" {
								m := string(ps)
								members = append(members, m)
								sb.memberTeam[m] = name
							}
						}
					}
				}
				sb.teams[name] = &ScoreboardTeam{
					Name:                   name,
					DisplayName:            disp,
					Color:                  colID,
					AllowFriendlyFire:      ff,
					SeeFriendlyInvisibles:  seeInv,
					Prefix:                 ParseChatComponentOrText(prefixRaw),
					Suffix:                 ParseChatComponentOrText(suffixRaw),
					NameTagVisibility:      nameVis,
					DeathMessageVisibility: deathVis,
					CollisionRule:          collRule,
					Members:                members,
				}
			}
		}
	}

	return nil
}

// SaveScoreboardFile writes the scoreboard state to <WorldDir>/data/scoreboard.dat
// in GZip-compressed NBT format.
func (s *Server) SaveScoreboardFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	dataDir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	root := s.SaveScoreboardToNBT()
	raw := nbt.MarshalNamed("", root)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	path := filepath.Join(dataDir, "scoreboard.dat")
	return writeFileAtomic(path, buf.Bytes(), 0o644)
}

// LoadScoreboardFile loads <WorldDir>/data/scoreboard.dat if it exists.
func (s *Server) LoadScoreboardFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	path := filepath.Join(s.cfg.WorldDir, "data", "scoreboard.dat")
	rawFile, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var nbtBytes []byte
	if len(rawFile) >= 2 && rawFile[0] == 0x1f && rawFile[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(rawFile))
		if err != nil {
			return err
		}
		nbtBytes, err = io.ReadAll(gz)
		_ = gz.Close()
		if err != nil {
			return err
		}
	} else {
		nbtBytes = rawFile
	}
	_, root, err := nbt.UnmarshalNamed(nbtBytes)
	if err != nil {
		return err
	}
	rootComp, ok := root.(*nbt.Compound)
	if !ok || rootComp == nil {
		return errors.New("server: scoreboard.dat root is not Compound")
	}
	return s.LoadScoreboardFromNBT(rootComp)
}
