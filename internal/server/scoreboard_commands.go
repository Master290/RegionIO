package server

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// resolveScoreHolders resolves a score-holder argument (@a, @p, @s, @r, *, or a
// literal player/fake-player name) into one or more score holder strings.
func (s *Server) resolveScoreHolders(sender *PlayerSession, token string) []string {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return nil
	}
	if trimmed == "*" {
		sb := s.scoreboard()
		sb.mu.RLock()
		seen := make(map[string]bool)
		for _, byHolder := range sb.scores {
			for h := range byHolder {
				seen[h] = true
			}
		}
		sb.mu.RUnlock()
		out := make([]string, 0, len(seen))
		for h := range seen {
			out = append(out, h)
		}
		sort.Strings(out)
		return out
	}
	if strings.HasPrefix(trimmed, "@") {
		sessions := s.ResolveCommandTargets(sender, trimmed)
		out := make([]string, 0, len(sessions))
		for _, p := range sessions {
			if p != nil {
				out = append(out, p.Profile.Name)
			}
		}
		return out
	}
	return []string{trimmed}
}

// HandleScoreboardCommand implements the vanilla /scoreboard command:
//   - /scoreboard objectives list
//   - /scoreboard objectives add <objective> <criteria> [<displayName>]
//   - /scoreboard objectives remove <objective>
//   - /scoreboard objectives setdisplay <slot> [<objective>]
//   - /scoreboard objectives modify <objective> (displayname|rendertype|numberformat) ...
//   - /scoreboard players (list|get|set|add|remove|reset|enable|operation|display) ...
func (s *Server) HandleScoreboardCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 2 {
		return "Usage: /scoreboard (objectives|players) ..."
	}
	switch strings.ToLower(args[0]) {
	case "objectives":
		return s.handleScoreboardObjectives(args[1:])
	case "players":
		return s.handleScoreboardPlayers(sender, args[1:])
	default:
		return "Usage: /scoreboard (objectives|players) ..."
	}
}

func (s *Server) handleScoreboardObjectives(args []string) string {
	if len(args) == 0 {
		return "Usage: /scoreboard objectives (list|add|remove|setdisplay|modify) ..."
	}
	switch strings.ToLower(args[0]) {
	case "list":
		objs := s.Objectives()
		if len(objs) == 0 {
			return "There are no objectives"
		}
		names := make([]string, 0, len(objs))
		for _, o := range objs {
			names = append(names, fmt.Sprintf("[%s]", o.DisplayName.PlainText()))
		}
		return fmt.Sprintf("There are %d objective(s): %s", len(objs), strings.Join(names, ", "))

	case "add":
		if len(args) < 3 {
			return "Usage: /scoreboard objectives add <objective> <criteria> [<displayName>]"
		}
		name := args[1]
		criteria := args[2]
		disp := TextComponent(name)
		if len(args) > 3 {
			disp = ParseChatComponentOrText(strings.Join(args[3:], " "))
		}
		obj, err := s.CreateObjective(name, criteria, disp)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Created new objective [%s]", obj.DisplayName.PlainText())

	case "remove":
		if len(args) < 2 {
			return "Usage: /scoreboard objectives remove <objective>"
		}
		if !s.RemoveObjective(args[1]) {
			return fmt.Sprintf("Unknown scoreboard objective %q", args[1])
		}
		return fmt.Sprintf("Removed objective [%s]", args[1])

	case "setdisplay":
		if len(args) < 2 {
			return "Usage: /scoreboard objectives setdisplay <slot> [<objective>]"
		}
		slot, ok := ParseDisplaySlot(args[1])
		if !ok {
			return fmt.Sprintf("Unknown display slot %q", args[1])
		}
		objName := ""
		if len(args) >= 3 {
			objName = args[2]
		}
		if err := s.SetDisplayObjective(slot, objName); err != nil {
			return err.Error()
		}
		if objName == "" {
			return fmt.Sprintf("Cleared Objective display slot %s", DisplaySlotName(slot))
		}
		return fmt.Sprintf("Set display slot %s to show objective %s", DisplaySlotName(slot), objName)

	case "modify":
		if len(args) < 3 {
			return "Usage: /scoreboard objectives modify <objective> (displayname|rendertype|numberformat) ..."
		}
		objName := args[1]
		cur, exists := s.Objective(objName)
		if !exists {
			return fmt.Sprintf("Unknown scoreboard objective %q", objName)
		}
		prop := strings.ToLower(args[2])
		switch prop {
		case "displayname":
			if len(args) < 4 {
				return "Usage: /scoreboard objectives modify <objective> displayname <displayName>"
			}
			disp := ParseChatComponentOrText(strings.Join(args[3:], " "))
			s.UpdateObjective(objName, disp, cur.RenderType, cur.NumberFormat)
			return fmt.Sprintf("Changed objective %s display name to %s", objName, disp.PlainText())
		case "rendertype":
			if len(args) < 4 {
				return "Usage: /scoreboard objectives modify <objective> rendertype (hearts|integer)"
			}
			rt := ObjectiveRenderInteger
			if strings.EqualFold(args[3], "hearts") {
				rt = ObjectiveRenderHearts
			} else if !strings.EqualFold(args[3], "integer") {
				return fmt.Sprintf("Unknown render type %q", args[3])
			}
			s.UpdateObjective(objName, cur.DisplayName, rt, cur.NumberFormat)
			return fmt.Sprintf("Changed objective %s render type to %s", objName, strings.ToLower(args[3]))
		case "numberformat":
			nf, err := parseCommandNumberFormat(args[3:])
			if err != nil {
				return err.Error()
			}
			s.UpdateObjective(objName, cur.DisplayName, cur.RenderType, nf)
			return fmt.Sprintf("Updated number format for objective %s", objName)
		default:
			return fmt.Sprintf("Unknown objective property %q", args[2])
		}
	default:
		return "Usage: /scoreboard objectives (list|add|remove|setdisplay|modify) ..."
	}
}

func parseCommandNumberFormat(args []string) (*ScoreNumberFormat, error) {
	if len(args) == 0 {
		return nil, nil
	}
	switch strings.ToLower(args[0]) {
	case "blank":
		return BlankNumberFormat(), nil
	case "fixed":
		if len(args) < 2 {
			return nil, errors.New("Usage: ... numberformat fixed <component>")
		}
		comp := ParseChatComponentOrText(strings.Join(args[1:], " "))
		return FixedNumberFormat(comp), nil
	case "styled":
		if len(args) < 2 {
			return nil, errors.New("Usage: ... numberformat styled <style>")
		}
		raw := strings.Join(args[1:], " ")
		if comp, err := ParseChatComponentJSON(raw); err == nil {
			return StyledNumberFormat(comp), nil
		}
		if normCol, ok := NormalizeChatColor(raw); ok {
			return StyledNumberFormat(ChatComponent{Color: normCol}), nil
		}
		return nil, fmt.Errorf("invalid number format style %q", raw)
	default:
		return nil, fmt.Errorf("unknown numberformat mode %q", args[0])
	}
}

func (s *Server) handleScoreboardPlayers(sender *PlayerSession, args []string) string {
	if len(args) == 0 {
		return "Usage: /scoreboard players (list|get|set|add|remove|reset|enable|operation|display) ..."
	}
	switch strings.ToLower(args[0]) {
	case "list":
		if len(args) == 1 {
			holders := s.resolveScoreHolders(sender, "*")
			if len(holders) == 0 {
				return "There are no tracked entities"
			}
			return fmt.Sprintf("There are %d tracked entity/entities: %s", len(holders), strings.Join(holders, ", "))
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		holder := holders[0]
		objs := s.Objectives()
		var entries []string
		for _, o := range objs {
			if val, ok := s.GetScore(holder, o.Name); ok {
				entries = append(entries, fmt.Sprintf("[%s]: %d", o.DisplayName.PlainText(), val))
			}
		}
		if len(entries) == 0 {
			return fmt.Sprintf("%s has no scores", holder)
		}
		return fmt.Sprintf("%s has %d score(s): %s", holder, len(entries), strings.Join(entries, ", "))

	case "get":
		if len(args) < 3 {
			return "Usage: /scoreboard players get <target> <objective>"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		val, ok := s.GetScore(holders[0], args[2])
		if !ok {
			return fmt.Sprintf("Can't get value of %s for %s; none is set", args[2], holders[0])
		}
		return fmt.Sprintf("%s has %d [%s]", holders[0], val, args[2])

	case "set":
		if len(args) < 4 {
			return "Usage: /scoreboard players set <targets> <objective> <score>"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		scoreVal, err := strconv.ParseInt(args[3], 10, 32)
		if err != nil {
			return fmt.Sprintf("Invalid score %q", args[3])
		}
		for _, h := range holders {
			if _, err := s.SetScore(h, args[2], int32(scoreVal)); err != nil {
				return err.Error()
			}
		}
		return fmt.Sprintf("Set [%s] for %s to %d", args[2], holders[0], scoreVal)

	case "add":
		if len(args) < 4 {
			return "Usage: /scoreboard players add <targets> <objective> <score>"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		delta, err := strconv.ParseInt(args[3], 10, 32)
		if err != nil || delta < 0 {
			return fmt.Sprintf("Invalid non-negative score %q", args[3])
		}
		var lastVal int32
		for _, h := range holders {
			sc, err := s.AddScore(h, args[2], int32(delta))
			if err != nil {
				return err.Error()
			}
			lastVal = sc.Value
		}
		return fmt.Sprintf("Added %d to [%s] for %s (now %d)", delta, args[2], holders[0], lastVal)

	case "remove":
		if len(args) < 4 {
			return "Usage: /scoreboard players remove <targets> <objective> <score>"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		delta, err := strconv.ParseInt(args[3], 10, 32)
		if err != nil || delta < 0 {
			return fmt.Sprintf("Invalid non-negative score %q", args[3])
		}
		var lastVal int32
		for _, h := range holders {
			sc, err := s.AddScore(h, args[2], -int32(delta))
			if err != nil {
				return err.Error()
			}
			lastVal = sc.Value
		}
		return fmt.Sprintf("Removed %d from [%s] for %s (now %d)", delta, args[2], holders[0], lastVal)

	case "reset":
		if len(args) < 2 {
			return "Usage: /scoreboard players reset <targets> [<objective>]"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		objName := ""
		if len(args) >= 3 {
			objName = args[2]
		}
		for _, h := range holders {
			s.ResetScore(h, objName)
		}
		if objName == "" {
			return fmt.Sprintf("Reset all scores for %s", holders[0])
		}
		return fmt.Sprintf("Reset [%s] for %s", objName, holders[0])

	case "enable":
		if len(args) < 3 {
			return "Usage: /scoreboard players enable <targets> <objective>"
		}
		holders := s.resolveScoreHolders(sender, args[1])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[1])
		}
		for _, h := range holders {
			if err := s.EnableTriggerScore(h, args[2]); err != nil {
				return err.Error()
			}
		}
		return fmt.Sprintf("Enabled trigger [%s] for %s", args[2], holders[0])

	case "operation":
		if len(args) < 6 {
			return "Usage: /scoreboard players operation <targets> <targetObjective> <operation> <source> <sourceObjective>"
		}
		targets := s.resolveScoreHolders(sender, args[1])
		targetObj := args[2]
		op := args[3]
		sources := s.resolveScoreHolders(sender, args[4])
		sourceObj := args[5]
		if len(targets) == 0 || len(sources) == 0 {
			return "No matching score holders found"
		}
		var lastVal int32
		for _, tHolder := range targets {
			for _, sHolder := range sources {
				tv, _ := s.GetScore(tHolder, targetObj)
				sv, _ := s.GetScore(sHolder, sourceObj)
				switch op {
				case "+=":
					tv += sv
				case "-=":
					tv -= sv
				case "*=":
					tv *= sv
				case "/=":
					if sv == 0 {
						return "Cannot divide by zero"
					}
					tv = int32(math.Floor(float64(tv) / float64(sv)))
				case "%=":
					if sv == 0 {
						return "Cannot modulo by zero"
					}
					r := tv % sv
					if (r < 0 && sv > 0) || (r > 0 && sv < 0) {
						r += sv
					}
					tv = r
				case "=":
					tv = sv
				case "<":
					if sv < tv {
						tv = sv
					}
				case ">":
					if sv > tv {
						tv = sv
					}
				case "><":
					_, _ = s.SetScore(sHolder, sourceObj, tv)
					tv = sv
				default:
					return fmt.Sprintf("Invalid scoreboard operation %q", op)
				}
				sc, err := s.SetScore(tHolder, targetObj, tv)
				if err != nil {
					return err.Error()
				}
				lastVal = sc.Value
			}
		}
		return fmt.Sprintf("Set [%s] for %s to %d", targetObj, targets[0], lastVal)

	case "display":
		if len(args) < 4 {
			return "Usage: /scoreboard players display (name|numberformat) <targets> <objective> ..."
		}
		sub := strings.ToLower(args[1])
		holders := s.resolveScoreHolders(sender, args[2])
		if len(holders) == 0 {
			return fmt.Sprintf("No score holder found for %q", args[2])
		}
		objName := args[3]
		switch sub {
		case "name":
			if len(args) == 4 {
				for _, h := range holders {
					_, _ = s.ClearScoreDisplayName(h, objName)
				}
				return fmt.Sprintf("Cleared score display name for %s in %s", holders[0], objName)
			}
			disp := ParseChatComponentOrText(strings.Join(args[4:], " "))
			for _, h := range holders {
				if _, err := s.SetScoreDisplay(h, objName, &disp, nil); err != nil {
					return err.Error()
				}
			}
			return fmt.Sprintf("Set score display name for %s in %s", holders[0], objName)
		case "numberformat":
			nf, err := parseCommandNumberFormat(args[4:])
			if err != nil {
				return err.Error()
			}
			for _, h := range holders {
				if _, err := s.SetScoreDisplay(h, objName, nil, nf); err != nil {
					return err.Error()
				}
			}
			return fmt.Sprintf("Updated score number format for %s in %s", holders[0], objName)
		default:
			return "Usage: /scoreboard players display (name|numberformat) <targets> <objective> ..."
		}
	default:
		return "Usage: /scoreboard players (list|get|set|add|remove|reset|enable|operation|display) ..."
	}
}
