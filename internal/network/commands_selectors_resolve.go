package network

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"

	"regionio/internal/server"
	"regionio/internal/world"
)

var entitySlicePool = sync.Pool{
	New: func() any {
		s := make([]world.Entity, 0, 64)
		return &s
	},
}

func borrowEntitySlice() *[]world.Entity {
	return entitySlicePool.Get().(*[]world.Entity)
}

func returnEntitySlice(p *[]world.Entity) {
	if cap(*p) <= 4096 {
		*p = (*p)[:0]
		entitySlicePool.Put(p)
	}
}

var targetSlicePool = sync.Pool{
	New: func() any {
		s := make([]CommandTarget, 0, 16)
		return &s
	},
}

func borrowTargetSlice() *[]CommandTarget {
	return targetSlicePool.Get().(*[]CommandTarget)
}

func returnTargetSlice(p *[]CommandTarget) {
	s := *p
	clear(s)
	if cap(s) <= 256 {
		*p = s[:0]
		targetSlicePool.Put(p)
	}
}

type selectorEvalParams struct {
	refX, refY, refZ float64
	ctxDim           string
	boxMinX, boxMaxX float64
	boxMinY, boxMaxY float64
	boxMinZ, boxMaxZ float64
}

func makeEvalParams(ctx CommandContext, sel *parsedSelector) selectorEvalParams {
	p := selectorEvalParams{
		refX: ctx.X,
		refY: ctx.Y,
		refZ: ctx.Z,
	}
	if sel.hasRefX {
		p.refX = sel.refX
	}
	if sel.hasRefY {
		p.refY = sel.refY
	}
	if sel.hasRefZ {
		p.refZ = sel.refZ
	}
	if sel.requireSameDim {
		p.ctxDim = normalizeDimensionFast(ctx.Dimension)
	}
	if sel.hasBox {
		p.boxMinX, p.boxMaxX = p.refX, p.refX+sel.dxVal
		if p.boxMinX > p.boxMaxX {
			p.boxMinX, p.boxMaxX = p.boxMaxX, p.boxMinX
		}
		p.boxMinY, p.boxMaxY = p.refY, p.refY+sel.dyVal
		if p.boxMinY > p.boxMaxY {
			p.boxMinY, p.boxMaxY = p.boxMaxY, p.boxMinY
		}
		p.boxMinZ, p.boxMaxZ = p.refZ, p.refZ+sel.dzVal
		if p.boxMinZ > p.boxMaxZ {
			p.boxMinZ, p.boxMaxZ = p.boxMaxZ, p.boxMinZ
		}
	}
	return p
}

// loadCandidateEntities appends entities that could spatially match sel into buf.
// Returns (buf, true) when entities were loaded, or (buf, false) when the
// spatial bounds are empty so zero entities can match.
func loadCandidateEntities(em *world.EntityManager, buf []world.Entity, sel *parsedSelector, ep *selectorEvalParams) ([]world.Entity, bool) {
	var minX, maxX, minZ, maxZ float64
	hasXZBounds := false
	if sel.hasDistRange && sel.distRange.hasMax {
		d := sel.distRange.max
		minX, maxX = ep.refX-d, ep.refX+d
		minZ, maxZ = ep.refZ-d, ep.refZ+d
		hasXZBounds = true
	}
	if sel.hasBox {
		if !hasXZBounds {
			minX, maxX = ep.boxMinX, ep.boxMaxX
			minZ, maxZ = ep.boxMinZ, ep.boxMaxZ
			hasXZBounds = true
		} else {
			if ep.boxMinX > minX {
				minX = ep.boxMinX
			}
			if ep.boxMaxX < maxX {
				maxX = ep.boxMaxX
			}
			if ep.boxMinZ > minZ {
				minZ = ep.boxMinZ
			}
			if ep.boxMaxZ < maxZ {
				maxZ = ep.boxMaxZ
			}
		}
	}
	if hasXZBounds {
		if minX > maxX || minZ > maxZ {
			return buf[:0], false
		}
		if maxX-minX <= 4096 && maxZ-minZ <= 4096 && math.Abs(minX) < 1e9 && math.Abs(minZ) < 1e9 {
			minCX := int64(math.Floor(minX-1e-9)) >> 4
			maxCX := int64(math.Floor(maxX+1e-9)) >> 4
			minCZ := int64(math.Floor(minZ-1e-9)) >> 4
			maxCZ := int64(math.Floor(maxZ+1e-9)) >> 4
			centerCX := (minCX + maxCX) >> 1
			centerCZ := (minCZ + maxCZ) >> 1
			rx := max(maxCX-centerCX, centerCX-minCX)
			rz := max(maxCZ-centerCZ, centerCZ-minCZ)
			radius := max(rx, rz)
			if radius <= 64 {
				return em.AppendInChunkRange(buf[:0], int32(centerCX), int32(centerCZ), int32(radius)), true
			}
		}
	}
	return em.AppendAll(buf[:0]), true
}

func matchesName(name string, inc, exc []string) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if strings.EqualFold(name, want) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if strings.EqualFold(name, ex) {
			return false
		}
	}
	return true
}

func matchesType(tID string, inc, exc []string) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if tID == want {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if tID == ex {
			return false
		}
	}
	return true
}

func matchesGameMode(gm uint8, inc, exc []uint8) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if gm == want {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if gm == ex {
			return false
		}
	}
	return true
}

func matchesTeam(srv *server.Server, name string, inc, exc []string) bool {
	teamName := ""
	if tm, ok := srv.PlayerTeam(name); ok && tm != nil {
		teamName = tm.Name
	}
	for _, req := range inc {
		if !strings.EqualFold(teamName, req) {
			return false
		}
	}
	for _, ex := range exc {
		if strings.EqualFold(teamName, ex) {
			return false
		}
	}
	return true
}

func matchesPlayerTags(srv *server.Server, p *server.PlayerSession, inc, exc []string) bool {
	for _, req := range inc {
		if !srv.HasPlayerTag(p, req) {
			return false
		}
	}
	for _, ex := range exc {
		if srv.HasPlayerTag(p, ex) {
			return false
		}
	}
	return true
}

func matchesEntityTags(srv *server.Server, entityID int32, inc, exc []string) bool {
	for _, req := range inc {
		if !srv.HasEntityTag(entityID, req) {
			return false
		}
	}
	for _, ex := range exc {
		if srv.HasEntityTag(entityID, ex) {
			return false
		}
	}
	return true
}

func matchesSpatialPos(x, y, z float64, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if sel.hasBox {
		if x < ep.boxMinX || x > ep.boxMaxX || y < ep.boxMinY || y > ep.boxMaxY || z < ep.boxMinZ || z > ep.boxMaxZ {
			return 0, false
		}
	}
	if sel.hasDistRange || sel.sortMode == sortNearest || sel.sortMode == sortFurthest {
		dx := x - ep.refX
		dy := y - ep.refY
		dz := z - ep.refZ
		if sel.hasDistRange {
			if sel.distRange.hasMax {
				maxD := sel.distRange.max
				if dx > maxD || dx < -maxD || dy > maxD || dy < -maxD || dz > maxD || dz < -maxD {
					return 0, false
				}
			}
			distSq = dx*dx + dy*dy + dz*dz
			if !sel.distRange.matches(math.Sqrt(distSq)) {
				return 0, false
			}
			return distSq, true
		}
		return dx*dx + dy*dy + dz*dz, true
	}
	return 0, true
}

// matchesPlayerCheap checks all lock-free predicates on a PlayerSnapshot.
func matchesPlayerCheap(s *server.PlayerSnapshot, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if ep.ctxDim != "" && normalizeDimensionFast(s.Dimension) != ep.ctxDim {
		return 0, false
	}
	if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
		if !matchesName(s.Profile.Name, sel.nameInclude, sel.nameExclude) {
			return 0, false
		}
	}
	if len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 {
		if !matchesGameMode(s.GameMode, sel.gmInclude, sel.gmExclude) {
			return 0, false
		}
	}
	return matchesSpatialPos(s.X, s.Y, s.Z, sel, ep)
}

// matchesPlayerSlow checks lock-acquiring predicates (level, tags, team).
// Returns the resolved *server.PlayerSession if looked up (may be nil if not
// needed yet; ok==false if the player disconnected or failed a predicate).
func matchesPlayerSlow(srv *server.Server, s *server.PlayerSnapshot, sel *parsedSelector) (*server.PlayerSession, bool) {
	var p *server.PlayerSession
	if sel.hasLevelRange || len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
		p = srv.PlayerByName(s.Profile.Name)
		if p == nil {
			return nil, false
		}
		if sel.hasLevelRange && !sel.levelRange.matches(float64(p.ExperienceLevel())) {
			return nil, false
		}
		if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
			if !matchesPlayerTags(srv, p, sel.tagInclude, sel.tagExclude) {
				return nil, false
			}
		}
	}
	if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
		if !matchesTeam(srv, s.Profile.Name, sel.teamInclude, sel.teamExclude) {
			return nil, false
		}
	}
	return p, true
}

// matchesEntityCheap checks all lock-free predicates on a world.Entity.
func matchesEntityCheap(e *world.Entity, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if ep.ctxDim != "" && e.EffectiveDimension() != ep.ctxDim {
		return 0, false
	}
	if len(sel.typeInclude) > 0 || len(sel.typeExclude) > 0 {
		if !matchesType(normalizeEntityTypeID(e.TypeName), sel.typeInclude, sel.typeExclude) {
			return 0, false
		}
	}
	if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
		if !matchesName(entityDisplayName(e), sel.nameInclude, sel.nameExclude) {
			return 0, false
		}
	}
	return matchesSpatialPos(e.X, e.Y, e.Z, sel, ep)
}

// matchesEntitySlow checks lock-acquiring predicates (tags, team) on a world.Entity.
func matchesEntitySlow(srv *server.Server, e *world.Entity, sel *parsedSelector) bool {
	if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
		if !matchesEntityTags(srv, e.ID, sel.tagInclude, sel.tagExclude) {
			return false
		}
	}
	if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
		if !matchesTeam(srv, entityDisplayName(e), sel.teamInclude, sel.teamExclude) {
			return false
		}
	}
	return true
}

func matchesSelf(srv *server.Server, ctx CommandContext, sel *parsedSelector, ep *selectorEvalParams, t *CommandTarget) bool {
	if t.Player != nil {
		if sel.excludePlayers {
			return false
		}
		if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
			if !matchesName(t.Player.Profile.Name, sel.nameInclude, sel.nameExclude) {
				return false
			}
		}
		needSnap := ep.ctxDim != "" || len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 || sel.hasDistRange || sel.hasBox
		if needSnap {
			snap := t.Player.Snapshot()
			if ep.ctxDim != "" && normalizeDimensionFast(snap.Dimension) != ep.ctxDim {
				return false
			}
			if len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 {
				if !matchesGameMode(snap.GameMode, sel.gmInclude, sel.gmExclude) {
					return false
				}
			}
			if sel.hasDistRange || sel.hasBox {
				if _, ok := matchesSpatialPos(snap.X, snap.Y, snap.Z, sel, ep); !ok {
					return false
				}
			}
		}
		if sel.hasLevelRange && !sel.levelRange.matches(float64(t.Player.ExperienceLevel())) {
			return false
		}
		if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
			if !matchesPlayerTags(srv, t.Player, sel.tagInclude, sel.tagExclude) {
				return false
			}
		}
		if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
			if !matchesTeam(srv, t.Player.Profile.Name, sel.teamInclude, sel.teamExclude) {
				return false
			}
		}
		return true
	}

	if sel.playersOnly {
		return false
	}
	e := &t.Entity
	if _, ok := matchesEntityCheap(e, sel, ep); !ok {
		return false
	}
	return matchesEntitySlow(srv, e, sel)
}

type matchRef struct {
	player   *server.PlayerSession
	snapIdx  int32 // >= 0 for player snapshot index; -1 for entity
	entIdx   int32 // >= 0 for entBuf index; -1 for player
	entityID int32
	distSq   float64
}

func cmpMatchRefArbitrary(a, b matchRef) int {
	aEnt := a.entIdx >= 0
	bEnt := b.entIdx >= 0
	if aEnt != bEnt {
		if !aEnt {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.entityID, b.entityID)
}

func cmpMatchRefNearest(a, b matchRef) int {
	if a.distSq != b.distSq {
		if a.distSq < b.distSq {
			return -1
		}
		return 1
	}
	return cmpMatchRefArbitrary(a, b)
}

func cmpMatchRefFurthest(a, b matchRef) int {
	if a.distSq != b.distSq {
		if a.distSq > b.distSq {
			return -1
		}
		return 1
	}
	return cmpMatchRefArbitrary(a, b)
}

func cmpMatchRef(mode selectorSort, a, b matchRef) int {
	switch mode {
	case sortNearest:
		return cmpMatchRefNearest(a, b)
	case sortFurthest:
		return cmpMatchRefFurthest(a, b)
	default:
		return cmpMatchRefArbitrary(a, b)
	}
}

func insertTopK(refs []matchRef, limit int, mode selectorSort, cand matchRef) []matchRef {
	n := len(refs)
	if n < limit {
		refs = append(refs, cand)
		i := n
		for i > 0 && cmpMatchRef(mode, cand, refs[i-1]) < 0 {
			refs[i] = refs[i-1]
			i--
		}
		refs[i] = cand
		return refs
	}
	if cmpMatchRef(mode, cand, refs[limit-1]) >= 0 {
		return refs
	}
	i := limit - 1
	for i > 0 && cmpMatchRef(mode, cand, refs[i-1]) < 0 {
		refs[i] = refs[i-1]
		i--
	}
	refs[i] = cand
	return refs
}

// ResolveTargets resolves a vanilla target selector (@s, @p, @r, @a, @e with
// optional [...] filter arguments), player username, or entity UUID.
func ResolveTargets(srv *server.Server, ctx CommandContext, rawSelector string) ([]CommandTarget, error) {
	if rawSelector == "@s" {
		if srv == nil {
			return nil, errors.New("server unavailable")
		}
		if ctx.ExecutorPlayer != nil {
			return []CommandTarget{{Player: ctx.ExecutorPlayer}}, nil
		}
		if ctx.ExecutorEntity != nil {
			return []CommandTarget{{Entity: *ctx.ExecutorEntity}}, nil
		}
		return []CommandTarget{}, nil
	}
	out, err := resolveTargetsInto(nil, srv, ctx, rawSelector)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return []CommandTarget{}, nil
	}
	return out, nil
}

func resolveTargetsInto(dst []CommandTarget, srv *server.Server, ctx CommandContext, rawSelector string) ([]CommandTarget, error) {
	if srv == nil {
		return nil, errors.New("server unavailable")
	}
	token := trimSpaceFast(rawSelector)
	if token == "" {
		return nil, errors.New("empty target selector")
	}

	if token[0] != '@' {
		if p := srv.PlayerByName(token); p != nil {
			return append(dst, CommandTarget{Player: p}), nil
		}
		if wantUUID, ok := parseUUIDBytes(token); ok && srv.Entities() != nil {
			entPtr := borrowEntitySlice()
			entBuf := srv.Entities().AppendAll((*entPtr)[:0])
			for i := range entBuf {
				if entBuf[i].UUID == wantUUID {
					ent := entBuf[i]
					*entPtr = entBuf
					returnEntitySlice(entPtr)
					return append(dst, CommandTarget{Entity: ent}), nil
				}
			}
			*entPtr = entBuf
			returnEntitySlice(entPtr)
		}
		return nil, fmt.Errorf("Player %q not found", token)
	}

	sel, err := getParsedSelector(token)
	if err != nil {
		return nil, err
	}

	if sel.kind == selSelf {
		t, ok := ctx.Target()
		if !ok {
			return dst, nil
		}
		if !sel.hasFilters {
			return append(dst, t), nil
		}
		ep := makeEvalParams(ctx, sel)
		if matchesSelf(srv, ctx, sel, &ep, &t) {
			return append(dst, t), nil
		}
		return dst, nil
	}

	ep := makeEvalParams(ctx, sel)
	checkPlayers := !sel.excludePlayers
	checkMobs := sel.includeMobs && !sel.playersOnly && srv.Entities() != nil

	// Fast path for single-target selectors (@p, @r, @e[...,limit=1], etc.).
	if sel.hasLimit && sel.limit == 1 {
		if res, ok := resolveSingleTarget(dst, srv, sel, &ep, checkPlayers, checkMobs); ok {
			return res, nil
		}
		// Fall through to general path only if a winning player disconnected
		// between PlayerSnapshots() and PlayerByName().
	}

	var snaps []server.PlayerSnapshot
	if checkPlayers {
		snaps = srv.PlayerSnapshots()
	}

	var refBuf [32]matchRef
	refs := refBuf[:0]
	topK := sel.hasLimit && sel.limit <= 16 && sel.sortMode != sortRandom

	for i := range snaps {
		s := &snaps[i]
		distSq, ok := matchesPlayerCheap(s, sel, &ep)
		if !ok {
			continue
		}
		cand := matchRef{
			snapIdx:  int32(i),
			entIdx:   -1,
			entityID: s.EntityID,
			distSq:   distSq,
		}
		if topK && len(refs) == sel.limit && cmpMatchRef(sel.sortMode, cand, refs[sel.limit-1]) >= 0 {
			continue
		}
		p, ok := matchesPlayerSlow(srv, s, sel)
		if !ok {
			continue
		}
		cand.player = p
		if topK {
			refs = insertTopK(refs, sel.limit, sel.sortMode, cand)
		} else {
			refs = append(refs, cand)
		}
	}

	// For sortArbitrary, all players precede all entities; if we already have
	// enough matching players to satisfy limit, skip entity scanning completely.
	if checkMobs && sel.sortMode == sortArbitrary && sel.hasLimit && len(refs) >= sel.limit {
		checkMobs = false
	}

	var entPtr *[]world.Entity
	var entBuf []world.Entity
	if checkMobs {
		entPtr = borrowEntitySlice()
		var ok bool
		entBuf, ok = loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, &ep)
		if ok {
			arbPrune := topK && sel.sortMode == sortArbitrary
			for i := range entBuf {
				e := &entBuf[i]
				if arbPrune && len(refs) == sel.limit && refs[sel.limit-1].entIdx >= 0 && e.ID >= refs[sel.limit-1].entityID {
					continue
				}
				distSq, ok := matchesEntityCheap(e, sel, &ep)
				if !ok {
					continue
				}
				cand := matchRef{
					snapIdx:  -1,
					entIdx:   int32(i),
					entityID: e.ID,
					distSq:   distSq,
				}
				if topK && len(refs) == sel.limit && cmpMatchRef(sel.sortMode, cand, refs[sel.limit-1]) >= 0 {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				if topK {
					refs = insertTopK(refs, sel.limit, sel.sortMode, cand)
				} else {
					refs = append(refs, cand)
				}
			}
		}
	}

	if !topK && len(refs) > 1 {
		switch sel.sortMode {
		case sortArbitrary:
			slices.SortFunc(refs, cmpMatchRefArbitrary)
		case sortNearest:
			slices.SortFunc(refs, cmpMatchRefNearest)
		case sortFurthest:
			slices.SortFunc(refs, cmpMatchRefFurthest)
		case sortRandom:
			rand.Shuffle(len(refs), func(i, j int) {
				refs[i], refs[j] = refs[j], refs[i]
			})
		}
	}

	if sel.hasLimit && len(refs) > sel.limit {
		refs = refs[:sel.limit]
	}

	if len(refs) > 0 {
		if dst == nil {
			dst = make([]CommandTarget, 0, len(refs))
		}
		for i := range refs {
			r := &refs[i]
			if r.entIdx >= 0 {
				dst = append(dst, CommandTarget{Entity: entBuf[r.entIdx]})
			} else {
				p := r.player
				if p == nil {
					p = srv.PlayerByName(snaps[r.snapIdx].Profile.Name)
				}
				if p != nil {
					dst = append(dst, CommandTarget{Player: p})
				}
			}
		}
	}

	if entPtr != nil {
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	return dst, nil
}

// resolveSingleTarget handles limit==1 selectors (@p, @r, @e[...,limit=1]) in a
// single pass without allocating candidate slices or sorting.
func resolveSingleTarget(dst []CommandTarget, srv *server.Server, sel *parsedSelector, ep *selectorEvalParams, checkPlayers, checkMobs bool) ([]CommandTarget, bool) {
	var snaps []server.PlayerSnapshot
	if checkPlayers {
		snaps = srv.PlayerSnapshots()
	}

	hasBest := false
	var best matchRef
	randomSeen := 0

	for i := range snaps {
		s := &snaps[i]
		distSq, ok := matchesPlayerCheap(s, sel, ep)
		if !ok {
			continue
		}
		cand := matchRef{
			snapIdx:  int32(i),
			entIdx:   -1,
			entityID: s.EntityID,
			distSq:   distSq,
		}
		if sel.sortMode != sortRandom && hasBest && cmpMatchRef(sel.sortMode, cand, best) >= 0 {
			continue
		}
		p, ok := matchesPlayerSlow(srv, s, sel)
		if !ok {
			continue
		}
		cand.player = p
		if sel.sortMode == sortRandom {
			randomSeen++
			if randomSeen == 1 || rand.Intn(randomSeen) == 0 {
				best = cand
				hasBest = true
			}
		} else {
			best = cand
			hasBest = true
		}
	}

	// For sortArbitrary, any matching player beats every entity.
	if checkMobs && sel.sortMode == sortArbitrary && hasBest {
		checkMobs = false
	}

	var entPtr *[]world.Entity
	var entBuf []world.Entity
	if checkMobs {
		entPtr = borrowEntitySlice()
		var ok bool
		entBuf, ok = loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, ep)
		if ok {
			arbPrune := sel.sortMode == sortArbitrary
			for i := range entBuf {
				e := &entBuf[i]
				if arbPrune && hasBest && e.ID >= best.entityID {
					continue
				}
				distSq, ok := matchesEntityCheap(e, sel, ep)
				if !ok {
					continue
				}
				cand := matchRef{
					snapIdx:  -1,
					entIdx:   int32(i),
					entityID: e.ID,
					distSq:   distSq,
				}
				if sel.sortMode != sortRandom && hasBest && cmpMatchRef(sel.sortMode, cand, best) >= 0 {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				if sel.sortMode == sortRandom {
					randomSeen++
					if randomSeen == 1 || rand.Intn(randomSeen) == 0 {
						best = cand
						hasBest = true
					}
				} else {
					best = cand
					hasBest = true
				}
			}
		}
	}

	if !hasBest {
		if entPtr != nil {
			*entPtr = entBuf
			returnEntitySlice(entPtr)
		}
		return dst, true
	}

	if best.entIdx >= 0 {
		ent := entBuf[best.entIdx]
		*entPtr = entBuf
		returnEntitySlice(entPtr)
		return append(dst, CommandTarget{Entity: ent}), true
	}

	if entPtr != nil {
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	p := best.player
	if p == nil {
		p = srv.PlayerByName(snaps[best.snapIdx].Profile.Name)
	}
	if p == nil {
		return dst, false
	}
	return append(dst, CommandTarget{Player: p}), true
}

// selectorCount counts targets matching rawSelector without allocating
// CommandTarget slices or sorting. When stopAtFirst is true, it short-circuits
// as soon as 1 matching target is found (used by non-terminal /execute if|unless entity).
func selectorCount(srv *server.Server, ctx CommandContext, rawSelector string, stopAtFirst bool) (int, error) {
	if srv == nil {
		return 0, errors.New("server unavailable")
	}
	token := trimSpaceFast(rawSelector)
	if token == "" {
		return 0, errors.New("empty target selector")
	}
	if token[0] != '@' {
		if srv.PlayerByName(token) != nil {
			return 1, nil
		}
		if wantUUID, ok := parseUUIDBytes(token); ok && srv.Entities() != nil {
			entPtr := borrowEntitySlice()
			entBuf := srv.Entities().AppendAll((*entPtr)[:0])
			found := 0
			for i := range entBuf {
				if entBuf[i].UUID == wantUUID {
					found = 1
					break
				}
			}
			*entPtr = entBuf
			returnEntitySlice(entPtr)
			if found > 0 {
				return 1, nil
			}
		}
		return 0, fmt.Errorf("Player %q not found", token)
	}

	sel, err := getParsedSelector(token)
	if err != nil {
		return 0, err
	}

	if sel.kind == selSelf {
		if !ctx.hasTarget() {
			return 0, nil
		}
		if !sel.hasFilters {
			return 1, nil
		}
		t, _ := ctx.Target()
		ep := makeEvalParams(ctx, sel)
		if matchesSelf(srv, ctx, sel, &ep, &t) {
			return 1, nil
		}
		return 0, nil
	}

	ep := makeEvalParams(ctx, sel)
	maxCount := 0
	if stopAtFirst {
		maxCount = 1
	} else if sel.hasLimit {
		maxCount = sel.limit
	}

	count := 0
	if !sel.excludePlayers {
		snaps := srv.PlayerSnapshots()
		for i := range snaps {
			s := &snaps[i]
			if _, ok := matchesPlayerCheap(s, sel, &ep); !ok {
				continue
			}
			p, ok := matchesPlayerSlow(srv, s, sel)
			if !ok {
				continue
			}
			if p == nil && srv.PlayerByName(s.Profile.Name) == nil {
				continue
			}
			count++
			if maxCount > 0 && count >= maxCount {
				return count, nil
			}
		}
	}

	if sel.includeMobs && !sel.playersOnly && srv.Entities() != nil {
		entPtr := borrowEntitySlice()
		entBuf, ok := loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, &ep)
		if ok {
			for i := range entBuf {
				e := &entBuf[i]
				if _, ok := matchesEntityCheap(e, sel, &ep); !ok {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				count++
				if maxCount > 0 && count >= maxCount {
					*entPtr = entBuf
					returnEntitySlice(entPtr)
					return count, nil
				}
			}
		}
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	return count, nil
}

// ResolveTargetSessions resolves a selector or player name to matching online
// player sessions.
func ResolveTargetSessions(srv *server.Server, ctx CommandContext, token string) ([]*server.PlayerSession, error) {
	tp := borrowTargetSlice()
	targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, token)
	if err != nil {
		*tp = targets
		returnTargetSlice(tp)
		return nil, err
	}
	players := make([]*server.PlayerSession, 0, len(targets))
	for i := range targets {
		if targets[i].Player != nil {
			players = append(players, targets[i].Player)
		}
	}
	*tp = targets
	returnTargetSlice(tp)
	return players, nil
}

func resolveTargetSession(srv *server.Server, sender *server.PlayerSession, token string) *server.PlayerSession {
	players, err := ResolveTargetSessions(srv, NewCommandContext(srv, sender), token)
	if err != nil || len(players) == 0 {
		return nil
	}
	return players[0]
}

func resolveScoreHolder(srv *server.Server, ctx CommandContext, token string) (string, bool) {
	if len(token) > 0 && token[0] == '@' {
		if token == "@s" {
			if ctx.ExecutorPlayer != nil {
				return ctx.ExecutorPlayer.Profile.Name, true
			}
			if ctx.ExecutorEntity != nil {
				return entityDisplayName(ctx.ExecutorEntity), true
			}
			return "", false
		}
		tp := borrowTargetSlice()
		targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, token)
		var name string
		ok := err == nil && len(targets) == 1
		if ok {
			name = targets[0].Name()
		}
		*tp = targets
		returnTargetSlice(tp)
		return name, ok
	}
	return trimSpaceFast(token), token != ""
}

func findTargetByEntityID(srv *server.Server, entityID int32) (CommandTarget, bool) {
	if srv == nil || entityID <= 0 {
		return CommandTarget{}, false
	}
	if entityID > 1000 && srv.Entities() != nil {
		if ent := srv.Entities().Get(entityID); ent != nil {
			return CommandTarget{Entity: *ent}, true
		}
	}
	for _, snap := range srv.PlayerSnapshots() {
		if snap.EntityID == entityID {
			if p := srv.PlayerByName(snap.Profile.Name); p != nil {
				return CommandTarget{Player: p}, true
			}
		}
	}
	if entityID <= 1000 && srv.Entities() != nil {
		if ent := srv.Entities().Get(entityID); ent != nil {
			return CommandTarget{Entity: *ent}, true
		}
	}
	return CommandTarget{}, false
}

func expandSelectorTokenToPlayerNames(srv *server.Server, ctx CommandContext, tok string) []string {
	if len(tok) == 0 || tok[0] != '@' {
		return []string{tok}
	}
	tp := borrowTargetSlice()
	targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, tok)
	if err != nil || len(targets) == 0 {
		*tp = targets
		returnTargetSlice(tp)
		return []string{tok}
	}
	out := make([]string, 0, len(targets))
	for i := range targets {
		out = append(out, targets[i].Name())
	}
	*tp = targets
	returnTargetSlice(tp)
	return out
}
