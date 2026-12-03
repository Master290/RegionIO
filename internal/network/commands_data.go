package network

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/server"
	"regionio/internal/world"
)

func splitTopLevelSNBT(s string) []string {
	var parts []string
	var cur strings.Builder
	depthBrace := 0
	depthBracket := 0
	inQuote := false
	var quoteCh byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			cur.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == quoteCh {
				inQuote = false
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = true
			quoteCh = ch
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case '{':
			depthBrace++
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case ',':
			if depthBrace == 0 && depthBracket == 0 {
				parts = append(parts, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func parseSimpleSNBTValue(raw string) nbt.Tag {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		return parseSimpleSNBTCompound(s)
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if idx := strings.IndexByte(inner, ';'); idx == 1 && (inner[0] == 'B' || inner[0] == 'I' || inner[0] == 'L') {
			inner = strings.TrimSpace(inner[2:])
		}
		if inner == "" {
			return &nbt.List{}
		}
		items := splitTopLevelSNBT(inner)
		elems := make([]nbt.Tag, 0, len(items))
		var elemID byte
		for _, item := range items {
			el := parseSimpleSNBTValue(item)
			if elemID == 0 && el != nil {
				elemID = el.ID()
			}
			elems = append(elems, el)
		}
		return &nbt.List{ElemID: elemID, Elems: elems}
	}
	if (strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) || strings.HasPrefix(s, `'`) && strings.HasSuffix(s, `'`)) && len(s) >= 2 {
		return nbt.String(s[1 : len(s)-1])
	}
	if strings.EqualFold(s, "true") {
		return nbt.Byte(1)
	}
	if strings.EqualFold(s, "false") {
		return nbt.Byte(0)
	}
	if strings.HasSuffix(s, "b") || strings.HasSuffix(s, "B") {
		if v, err := strconv.ParseInt(s[:len(s)-1], 10, 8); err == nil {
			return nbt.Byte(int8(v))
		}
	}
	if strings.HasSuffix(s, "s") || strings.HasSuffix(s, "S") {
		if v, err := strconv.ParseInt(s[:len(s)-1], 10, 16); err == nil {
			return nbt.Short(int16(v))
		}
	}
	if strings.HasSuffix(s, "l") || strings.HasSuffix(s, "L") {
		if v, err := strconv.ParseInt(s[:len(s)-1], 10, 64); err == nil {
			return nbt.Long(v)
		}
	}
	if strings.HasSuffix(s, "f") || strings.HasSuffix(s, "F") {
		if v, err := strconv.ParseFloat(s[:len(s)-1], 32); err == nil {
			return nbt.Float(float32(v))
		}
	}
	if strings.HasSuffix(s, "d") || strings.HasSuffix(s, "D") {
		if v, err := strconv.ParseFloat(s[:len(s)-1], 64); err == nil {
			return nbt.Double(v)
		}
	}
	if v, err := strconv.ParseInt(s, 10, 32); err == nil {
		return nbt.Int(int32(v))
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		return nbt.Double(v)
	}
	return nbt.String(s)
}

func parseSimpleSNBTCompound(raw string) *nbt.Compound {
	c := nbt.NewCompound()
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	s = strings.TrimSpace(s)
	if s == "" {
		return c
	}
	for _, pair := range splitTopLevelSNBT(s) {
		pair = strings.TrimSpace(pair)
		colon := strings.IndexByte(pair, ':')
		if colon <= 0 {
			continue
		}
		k := strings.Trim(strings.TrimSpace(pair[:colon]), `"'`)
		v := strings.TrimSpace(pair[colon+1:])
		c.Set(k, parseSimpleSNBTValue(v))
	}
	return c
}

func formatNBTTagSNBT(t nbt.Tag) string {
	switch v := t.(type) {
	case nil:
		return "{}"
	case nbt.Byte:
		return fmt.Sprintf("%db", int8(v))
	case nbt.Short:
		return fmt.Sprintf("%ds", int16(v))
	case nbt.Int:
		return fmt.Sprintf("%d", int32(v))
	case nbt.Long:
		return fmt.Sprintf("%dL", int64(v))
	case nbt.Float:
		return fmt.Sprintf("%gf", float32(v))
	case nbt.Double:
		return fmt.Sprintf("%gd", float64(v))
	case nbt.String:
		return fmt.Sprintf("%q", string(v))
	case *nbt.List:
		if v == nil || len(v.Elems) == 0 {
			return "[]"
		}
		parts := make([]string, len(v.Elems))
		for i, el := range v.Elems {
			parts[i] = formatNBTTagSNBT(el)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *nbt.Compound:
		if v == nil {
			return "{}"
		}
		keys := v.Keys()
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			val, _ := v.Get(k)
			parts = append(parts, fmt.Sprintf("%s: %s", k, formatNBTTagSNBT(val)))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func nbtNumericValue(tag nbt.Tag) (float64, bool) {
	switch v := tag.(type) {
	case nbt.Byte:
		return float64(v), true
	case nbt.Short:
		return float64(v), true
	case nbt.Int:
		return float64(v), true
	case nbt.Long:
		return float64(v), true
	case nbt.Float:
		return float64(v), true
	case nbt.Double:
		return float64(v), true
	default:
		return 0, false
	}
}

func cloneNBTTag(tag nbt.Tag) nbt.Tag {
	switch v := tag.(type) {
	case *nbt.Compound:
		if v == nil {
			return nbt.NewCompound()
		}
		out := nbt.NewCompound()
		for _, k := range v.Keys() {
			if elem, ok := v.Get(k); ok {
				out.Set(k, cloneNBTTag(elem))
			}
		}
		return out
	case *nbt.List:
		if v == nil {
			return &nbt.List{}
		}
		elems := make([]nbt.Tag, len(v.Elems))
		for i, el := range v.Elems {
			elems[i] = cloneNBTTag(el)
		}
		return &nbt.List{ElemID: v.ElemID, Elems: elems}
	default:
		return tag
	}
}

func mergeNBTCompounds(dst, src *nbt.Compound) {
	if dst == nil || src == nil {
		return
	}
	for _, k := range src.Keys() {
		val, ok := src.Get(k)
		if !ok {
			continue
		}
		if srcSub, ok := val.(*nbt.Compound); ok {
			if dstExisting, has := dst.Get(k); has {
				if dstSub, ok := dstExisting.(*nbt.Compound); ok {
					mergeNBTCompounds(dstSub, srcSub)
					continue
				}
			}
		}
		dst.Set(k, cloneNBTTag(val))
	}
}

func splitNBTPathSegments(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	var segs []string
	var cur strings.Builder
	inQuotes := false
	var quoteCh byte
	for i := 0; i < len(path); i++ {
		ch := path[i]
		if inQuotes {
			if ch == quoteCh {
				inQuotes = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuotes = true
			quoteCh = ch
			continue
		}
		if ch == '.' {
			if cur.Len() > 0 {
				segs = append(segs, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		segs = append(segs, cur.String())
	}
	return segs
}

func parseSegmentIndex(seg string) (key string, idx int, hasIdx bool) {
	open := strings.IndexByte(seg, '[')
	close := strings.LastIndexByte(seg, ']')
	if open < 0 || close <= open {
		return seg, 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(seg[open+1 : close]))
	if err != nil {
		return seg, 0, false
	}
	return seg[:open], n, true
}

func getNBTPath(root *nbt.Compound, path string) (nbt.Tag, bool) {
	if root == nil {
		return nil, false
	}
	segs := splitNBTPathSegments(path)
	if len(segs) == 0 {
		return root, true
	}
	var cur nbt.Tag = root
	for _, seg := range segs {
		key, idx, hasIdx := parseSegmentIndex(seg)
		if key != "" {
			comp, ok := cur.(*nbt.Compound)
			if !ok || comp == nil {
				return nil, false
			}
			next, ok := comp.Get(key)
			if !ok {
				return nil, false
			}
			cur = next
		}
		if hasIdx {
			list, ok := cur.(*nbt.List)
			if !ok || list == nil {
				return nil, false
			}
			resolvedIdx := idx
			if resolvedIdx < 0 {
				resolvedIdx = len(list.Elems) + resolvedIdx
			}
			if resolvedIdx < 0 || resolvedIdx >= len(list.Elems) {
				return nil, false
			}
			cur = list.Elems[resolvedIdx]
		}
	}
	return cur, true
}

func setNBTPath(root *nbt.Compound, path string, val nbt.Tag) bool {
	if root == nil {
		return false
	}
	segs := splitNBTPathSegments(path)
	if len(segs) == 0 {
		return false
	}
	cur := root
	for i := 0; i < len(segs)-1; i++ {
		key, idx, hasIdx := parseSegmentIndex(segs[i])
		if hasIdx {
			nextTag, ok := cur.Get(key)
			if !ok {
				return false
			}
			list, ok := nextTag.(*nbt.List)
			if !ok || list == nil {
				return false
			}
			rIdx := idx
			if rIdx < 0 {
				rIdx = len(list.Elems) + rIdx
			}
			if rIdx < 0 || rIdx >= len(list.Elems) {
				return false
			}
			sub, ok := list.Elems[rIdx].(*nbt.Compound)
			if !ok || sub == nil {
				return false
			}
			cur = sub
			continue
		}
		nextTag, ok := cur.Get(key)
		if !ok {
			sub := nbt.NewCompound()
			cur.Set(key, sub)
			cur = sub
			continue
		}
		sub, ok := nextTag.(*nbt.Compound)
		if !ok || sub == nil {
			sub = nbt.NewCompound()
			cur.Set(key, sub)
		}
		cur = sub
	}
	lastKey, idx, hasIdx := parseSegmentIndex(segs[len(segs)-1])
	if hasIdx {
		nextTag, ok := cur.Get(lastKey)
		if !ok {
			return false
		}
		list, ok := nextTag.(*nbt.List)
		if !ok || list == nil {
			return false
		}
		rIdx := idx
		if rIdx < 0 {
			rIdx = len(list.Elems) + rIdx
		}
		if rIdx < 0 || rIdx >= len(list.Elems) {
			return false
		}
		list.Elems[rIdx] = cloneNBTTag(val)
		return true
	}
	cur.Set(lastKey, cloneNBTTag(val))
	return true
}

func removeNBTPath(root *nbt.Compound, path string) bool {
	if root == nil {
		return false
	}
	segs := splitNBTPathSegments(path)
	if len(segs) == 0 {
		return false
	}
	cur := root
	for i := 0; i < len(segs)-1; i++ {
		key, _, hasIdx := parseSegmentIndex(segs[i])
		if hasIdx {
			return false
		}
		nextTag, ok := cur.Get(key)
		if !ok {
			return false
		}
		sub, ok := nextTag.(*nbt.Compound)
		if !ok || sub == nil {
			return false
		}
		cur = sub
	}
	lastKey, idx, hasIdx := parseSegmentIndex(segs[len(segs)-1])
	if hasIdx {
		nextTag, ok := cur.Get(lastKey)
		if !ok {
			return false
		}
		list, ok := nextTag.(*nbt.List)
		if !ok || list == nil {
			return false
		}
		rIdx := idx
		if rIdx < 0 {
			rIdx = len(list.Elems) + rIdx
		}
		if rIdx < 0 || rIdx >= len(list.Elems) {
			return false
		}
		list.Elems = append(list.Elems[:rIdx], list.Elems[rIdx+1:]...)
		return true
	}
	if _, ok := cur.Get(lastKey); !ok {
		return false
	}
	rebuilt := nbt.NewCompound()
	for _, k := range cur.Keys() {
		if k == lastKey {
			continue
		}
		if v, ok := cur.Get(k); ok {
			rebuilt.Set(k, v)
		}
	}
	*cur = *rebuilt
	return true
}

func applyEntityNBTToServer(srv *server.Server, entityID int32, root *nbt.Compound) {
	if srv == nil || entityID <= 0 || root == nil {
		return
	}
	if hpTag, ok := root.Get("Health"); ok {
		if hp, ok := nbtNumericValue(hpTag); ok && hp >= 0 {
			srv.SetMobHealth(entityID, float32(hp))
		}
	}
	if tagsTag, ok := root.Get("Tags"); ok {
		if list, ok := tagsTag.(*nbt.List); ok && list != nil {
			for _, old := range srv.EntityTags(entityID) {
				srv.RemoveEntityTag(entityID, old)
			}
			for _, el := range list.Elems {
				if s, ok := el.(nbt.String); ok && string(s) != "" {
					srv.AddEntityTag(entityID, string(s))
				}
			}
		}
	}
}

func resolveDataTargetCompound(srv *server.Server, ctx CommandContext, args []string, startIdx int) (kind string, holderLabel string, root *nbt.Compound, isPlayer bool, entityID int32, nextIdx int, errMsg string) {
	if startIdx >= len(args) {
		return "", "", nil, false, 0, startIdx, "Missing data target type (block|entity|storage)"
	}
	kind = strings.ToLower(strings.TrimSpace(args[startIdx]))
	idx := startIdx + 1
	switch kind {
	case "storage":
		if idx >= len(args) {
			return "", "", nil, false, 0, idx, "Usage: ... storage <target> ..."
		}
		storageID := args[idx]
		idx++
		return kind, fmt.Sprintf("storage %s", storageID), srv.CommandStorage(storageID), false, 0, idx, ""

	case "entity":
		if idx >= len(args) {
			return "", "", nil, false, 0, idx, "Usage: ... entity <target> ..."
		}
		targets, err := ResolveTargets(srv, ctx, args[idx])
		if err != nil || len(targets) == 0 {
			return "", "", nil, false, 0, idx, "No entity was found"
		}
		if len(targets) > 1 {
			return "", "", nil, false, 0, idx, "Only one entity is allowed"
		}
		idx++
		t := targets[0]
		holderLabel = t.Name()
		if t.IsPlayer() {
			return kind, holderLabel, buildEntityDataCompound(srv, t), true, t.EntityID(), idx, ""
		}
		store := srv.CommandStorage(fmt.Sprintf("entity:%d", t.Entity.ID))
		x, y, z := t.Position()
		store.Set("id", nbt.String(t.TypeName()))
		store.Set("Dimension", nbt.String(t.Dimension()))
		store.Set("Pos", &nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(x), nbt.Double(y), nbt.Double(z)}})
		store.Set("Health", nbt.Float(srv.MobHealth(t.Entity.ID)))
		if tags := srv.EntityTags(t.Entity.ID); len(tags) > 0 {
			elems := make([]nbt.Tag, len(tags))
			for i, tg := range tags {
				elems[i] = nbt.String(tg)
			}
			store.Set("Tags", &nbt.List{ElemID: nbt.TagString, Elems: elems})
		}
		return kind, holderLabel, store, false, t.Entity.ID, idx, ""

	case "block":
		if idx+3 > len(args) {
			return "", "", nil, false, 0, idx, "Usage: ... block <x> <y> <z> ..."
		}
		bx, by, bz, err := resolveConditionBlockPos(ctx, args[idx], args[idx+1], args[idx+2])
		if err != nil {
			return "", "", nil, false, 0, idx, fmt.Sprintf("Invalid block position: %v", err)
		}
		idx += 3
		holderLabel = fmt.Sprintf("%d, %d, %d", bx, by, bz)
		storageKey := fmt.Sprintf("block:%s:%d:%d:%d", world.NormalizeDimension(ctx.Dimension), bx, by, bz)
		store := srv.CommandStorage(storageKey)
		store.Set("x", nbt.Int(int32(bx)))
		store.Set("y", nbt.Int(int32(by)))
		store.Set("z", nbt.Int(int32(bz)))
		if cache := srv.DimensionChunks(ctx.Dimension); cache != nil {
			store.Set("id", nbt.String(world.BlockName(cache.GetBlock(bx, by, bz))))
		}
		return kind, holderLabel, store, false, 0, idx, ""

	default:
		return "", "", nil, false, 0, idx, "Usage: /data (get|merge|remove|modify) (block|entity|storage) ..."
	}
}

func execData(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 3 {
		return "Usage: /data (get|merge|remove|modify) (block <x> <y> <z> | entity <target> | storage <target>) ..."
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	_, holderLabel, root, isPlayerTarget, entityID, idx, errMsg := resolveDataTargetCompound(srv, ctx, args, 1)
	if errMsg != "" {
		return errMsg
	}

	switch sub {
	case "get":
		if idx >= len(args) {
			return fmt.Sprintf("%s has the following entity/block/storage data: %s", holderLabel, formatNBTTagSNBT(root))
		}
		path := args[idx]
		tag, ok := getNBTPath(root, path)
		if !ok {
			return fmt.Sprintf("Found no elements matching %s", path)
		}
		if idx+1 < len(args) {
			scale, err := strconv.ParseFloat(strings.TrimSpace(args[idx+1]), 64)
			if err != nil || math.IsNaN(scale) || math.IsInf(scale, 0) {
				return fmt.Sprintf("Invalid scale %q", args[idx+1])
			}
			numVal, ok := nbtNumericValue(tag)
			if !ok {
				return fmt.Sprintf("Cannot scale non-numeric tag at %s", path)
			}
			scaled := int64(math.Floor(numVal * scale))
			return fmt.Sprintf("%s has the following data at %s after scale %s: %d", holderLabel, path, args[idx+1], scaled)
		}
		return fmt.Sprintf("%s has the following data at %s: %s", holderLabel, path, formatNBTTagSNBT(tag))

	case "merge":
		if isPlayerTarget {
			return "Unable to modify player data"
		}
		if idx >= len(args) {
			return "Usage: /data merge (block|entity|storage) <target> <nbt>"
		}
		snbt := strings.Join(args[idx:], " ")
		parsed := parseSimpleSNBTCompound(snbt)
		mergeNBTCompounds(root, parsed)
		if entityID > 0 {
			applyEntityNBTToServer(srv, entityID, root)
		}
		return fmt.Sprintf("Modified data of %s", holderLabel)

	case "remove":
		if isPlayerTarget {
			return "Unable to modify player data"
		}
		if idx >= len(args) {
			return "Usage: /data remove (block|entity|storage) <target> <path>"
		}
		path := args[idx]
		if !removeNBTPath(root, path) {
			return fmt.Sprintf("Nothing changed; %s does not exist", path)
		}
		if entityID > 0 {
			applyEntityNBTToServer(srv, entityID, root)
		}
		return fmt.Sprintf("Modified data of %s", holderLabel)

	case "modify":
		if isPlayerTarget {
			return "Unable to modify player data"
		}
		if idx+3 > len(args) {
			return "Usage: /data modify (block|entity|storage) <target> <path> (set|merge|append|prepend|insert <index>) (value <value>|from ...|string ...)"
		}
		targetPath := args[idx]
		op := strings.ToLower(strings.TrimSpace(args[idx+1]))
		srcIdx := idx + 2
		insertIndex := 0
		if op == "insert" {
			if srcIdx >= len(args) {
				return "Usage: /data modify ... insert <index> (value|from|string) ..."
			}
			parsedIdx, err := strconv.Atoi(args[srcIdx])
			if err != nil {
				return fmt.Sprintf("Invalid insert index %q", args[srcIdx])
			}
			insertIndex = parsedIdx
			srcIdx++
		}
		if srcIdx >= len(args) {
			return "Usage: /data modify ... (value <snbt>|from ...|string ...)"
		}
		srcMode := strings.ToLower(strings.TrimSpace(args[srcIdx]))
		srcIdx++
		var valTag nbt.Tag
		switch srcMode {
		case "value":
			if srcIdx >= len(args) {
				return "Usage: /data modify ... value <snbt>"
			}
			valStr := strings.Join(args[srcIdx:], " ")
			valTag = parseSimpleSNBTValue(valStr)

		case "from":
			_, _, srcRoot, _, _, afterSrcIdx, srcErr := resolveDataTargetCompound(srv, ctx, args, srcIdx)
			if srcErr != "" {
				return srcErr
			}
			if afterSrcIdx < len(args) {
				found, ok := getNBTPath(srcRoot, args[afterSrcIdx])
				if !ok {
					return fmt.Sprintf("Found no elements matching %s", args[afterSrcIdx])
				}
				valTag = cloneNBTTag(found)
			} else {
				valTag = cloneNBTTag(srcRoot)
			}

		case "string":
			_, _, srcRoot, _, _, afterSrcIdx, srcErr := resolveDataTargetCompound(srv, ctx, args, srcIdx)
			if srcErr != "" {
				return srcErr
			}
			var strVal string
			if afterSrcIdx < len(args) {
				found, ok := getNBTPath(srcRoot, args[afterSrcIdx])
				if !ok {
					return fmt.Sprintf("Found no elements matching %s", args[afterSrcIdx])
				}
				if s, ok := found.(nbt.String); ok {
					strVal = string(s)
				} else {
					strVal = formatNBTTagSNBT(found)
				}
				afterSrcIdx++
			} else {
				strVal = formatNBTTagSNBT(srcRoot)
			}
			startPos := 0
			endPos := len(strVal)
			if afterSrcIdx < len(args) {
				if v, err := strconv.Atoi(args[afterSrcIdx]); err == nil {
					if v < 0 {
						v = len(strVal) + v
					}
					startPos = v
				}
				afterSrcIdx++
			}
			if afterSrcIdx < len(args) {
				if v, err := strconv.Atoi(args[afterSrcIdx]); err == nil {
					if v < 0 {
						v = len(strVal) + v
					}
					endPos = v
				}
			}
			if startPos < 0 {
				startPos = 0
			}
			if endPos > len(strVal) {
				endPos = len(strVal)
			}
			if startPos > endPos {
				return "Invalid string slice bounds"
			}
			valTag = nbt.String(strVal[startPos:endPos])

		default:
			return fmt.Sprintf("Unknown /data modify source %q (expected value, from, or string)", srcMode)
		}

		switch op {
		case "set":
			if !setNBTPath(root, targetPath, valTag) {
				return fmt.Sprintf("Unable to set %s", targetPath)
			}
		case "merge":
			srcComp, ok := valTag.(*nbt.Compound)
			if !ok || srcComp == nil {
				return "Expected compound tag for /data modify ... merge"
			}
			existing, ok := getNBTPath(root, targetPath)
			if !ok {
				setNBTPath(root, targetPath, srcComp)
			} else if dstComp, ok := existing.(*nbt.Compound); ok && dstComp != nil {
				mergeNBTCompounds(dstComp, srcComp)
			} else {
				return fmt.Sprintf("Target path %s is not a compound", targetPath)
			}
		case "append", "prepend", "insert":
			var list *nbt.List
			if existing, ok := getNBTPath(root, targetPath); ok {
				l, ok := existing.(*nbt.List)
				if !ok || l == nil {
					return fmt.Sprintf("Target path %s is not a list", targetPath)
				}
				list = l
			} else {
				list = &nbt.List{ElemID: valTag.ID()}
				setNBTPath(root, targetPath, list)
			}
			if list.ElemID == 0 && valTag != nil {
				list.ElemID = valTag.ID()
			}
			cloned := cloneNBTTag(valTag)
			switch op {
			case "append":
				list.Elems = append(list.Elems, cloned)
			case "prepend":
				list.Elems = append([]nbt.Tag{cloned}, list.Elems...)
			case "insert":
				pos := insertIndex
				if pos < 0 {
					pos = len(list.Elems) + pos + 1
				}
				if pos < 0 {
					pos = 0
				}
				if pos > len(list.Elems) {
					pos = len(list.Elems)
				}
				list.Elems = append(list.Elems[:pos], append([]nbt.Tag{cloned}, list.Elems[pos:]...)...)
			}
		default:
			return fmt.Sprintf("Unknown /data modify operation %q", op)
		}
		if entityID > 0 {
			applyEntityNBTToServer(srv, entityID, root)
		}
		return fmt.Sprintf("Modified data of %s", holderLabel)

	default:
		return "Usage: /data (get|merge|remove|modify) (block|entity|storage) ..."
	}
}

func buildEntityDataCompound(srv *server.Server, t CommandTarget) *nbt.Compound {
	root := nbt.NewCompound()
	x, y, z := t.Position()
	root.Set("id", nbt.String(t.TypeName()))
	root.Set("Dimension", nbt.String(t.Dimension()))
	root.Set("Pos", &nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(x), nbt.Double(y), nbt.Double(z)}})
	if t.IsPlayer() {
		snap := t.Player.Snapshot()
		root.Set("Health", nbt.Float(snap.Health))
		root.Set("foodLevel", nbt.Int(snap.FoodLevel))
		root.Set("XpLevel", nbt.Int(t.Player.ExperienceLevel()))
		root.Set("SelectedItemSlot", nbt.Int(snap.SelectedSlot))
	} else if srv != nil {
		root.Set("Health", nbt.Float(srv.MobHealth(t.Entity.ID)))
		storageKey := fmt.Sprintf("entity:%d", t.Entity.ID)
		ext := srv.CommandStorage(storageKey)
		for _, k := range ext.Keys() {
			if v, ok := ext.Get(k); ok {
				root.Set(k, v)
			}
		}
	}
	return root
}
