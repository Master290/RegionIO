package worldgen

import (
	"reflect"
	"sync/atomic"
)

const (
	splineCoordDF      uint8 = 0
	splineCoordCache2D uint8 = 1
	splineCoordNode    uint8 = 2
)

const (
	splineValDF     uint8 = 0
	splineValConst  uint8 = 1
	splineValSpline uint8 = 2
)

type splineEntry struct {
	loc       float32
	der       float32
	span      float32 // next.loc - loc
	d0Span    float32 // der * span
	negD1Span float32 // -next.der * span
	constVal  float32
	kind      uint8
	nested    *compiledSpline
	df        DensityFunction
}

type compiledSpline struct {
	coordKind  uint8
	coordSlot  int8 // -1 if unshared/uncomparable, else 0..7
	allConst   bool
	hasShared  bool
	coordCache *cache2D
	coordNode  *dfNode
	coord      DensityFunction
	locs       []float32
	entries    []splineEntry
	firstLoc   float32
	lastLoc    float32
}

// CubicSpline is Minecraft's cubic spline over a coordinate density function.
// Each point's value is itself a density function (often a constant or a nested
// spline), enabling multi-dimensional terrain shaping.
type CubicSpline struct {
	coordinate  DensityFunction
	locations   []float32
	values      []DensityFunction
	derivatives []float32
	compiled    atomic.Pointer[compiledSpline]
}

type splineCompiler struct {
	coordCounts map[any]int
	coordSlots  map[any]int8
	nextSlot    int8
}

func splineCoordKey(df DensityFunction) any {
	if df == nil {
		return nil
	}
	if t := reflect.TypeOf(df); t == nil || !t.Comparable() {
		return nil
	}
	return df
}

func (sc *splineCompiler) countCoords(s *CubicSpline) {
	if k := splineCoordKey(s.coordinate); k != nil {
		sc.coordCounts[k]++
	}
	for _, v := range s.values {
		if sub, ok := v.(*CubicSpline); ok {
			sc.countCoords(sub)
		}
	}
}

func (sc *splineCompiler) build(s *CubicSpline) *compiledSpline {
	n := len(s.locations)
	cs := &compiledSpline{
		coord:     s.coordinate,
		coordSlot: -1,
		locs:      s.locations,
		entries:   make([]splineEntry, n),
		allConst:  true,
	}
	if k := splineCoordKey(s.coordinate); k != nil && sc.coordCounts[k] >= 2 {
		if slot, ok := sc.coordSlots[k]; ok {
			cs.coordSlot = slot
		} else if sc.nextSlot < 8 {
			slot := sc.nextSlot
			sc.nextSlot++
			sc.coordSlots[k] = slot
			cs.coordSlot = slot
		}
	}
	switch ct := s.coordinate.(type) {
	case *cache2D:
		cs.coordKind = splineCoordCache2D
		cs.coordCache = ct
	case *dfNode:
		cs.coordKind = splineCoordNode
		cs.coordNode = ct
	}
	if n > 0 {
		cs.firstLoc = s.locations[0]
		cs.lastLoc = s.locations[n-1]
	}
	for i := 0; i < n; i++ {
		e := splineEntry{
			loc: s.locations[i],
			der: s.derivatives[i],
		}
		if i < n-1 {
			span := s.locations[i+1] - e.loc
			e.span = span
			e.d0Span = e.der * span
			e.negD1Span = -s.derivatives[i+1] * span
		}
		switch vt := s.values[i].(type) {
		case Constant:
			e.kind = splineValConst
			e.constVal = float32(vt)
		case *CubicSpline:
			e.kind = splineValSpline
			e.nested = sc.build(vt)
			cs.allConst = false
		default:
			e.kind = splineValDF
			e.df = vt
			cs.allConst = false
		}
		cs.entries[i] = e
	}
	return cs
}

func compileSpline(s *CubicSpline) *compiledSpline {
	sc := splineCompiler{
		coordCounts: make(map[any]int, 8),
		coordSlots:  make(map[any]int8, 8),
	}
	sc.countCoords(s)
	cs := sc.build(s)
	cs.hasShared = sc.nextSlot > 0
	return cs
}

//go:noinline
func (s *CubicSpline) initCompiled() *compiledSpline {
	cs := compileSpline(s)
	s.compiled.Store(cs)
	return cs
}

func (s *CubicSpline) getCompiled() *compiledSpline {
	if cs := s.compiled.Load(); cs != nil {
		return cs
	}
	return s.initCompiled()
}

func (s *CubicSpline) Compute(c FunctionContext) float64 {
	cs := s.compiled.Load()
	if cs == nil {
		cs = s.initCompiled()
	}
	return float64(cs.eval32(&c))
}

func (cs *compiledSpline) eval32(c *FunctionContext) float32 {
	if !cs.hasShared {
		return cs.evalDirect(c)
	}
	var vals [8]float32
	var valid uint8
	return cs.evalMemo(c, &vals, &valid)
}

func (cs *compiledSpline) evalCoord(c *FunctionContext) float32 {
	switch cs.coordKind {
	case splineCoordCache2D:
		return float32(cs.coordCache.computeXZ(c.X, c.Z))
	case splineCoordNode:
		return float32(cs.coordNode.evalPtr(c))
	default:
		return float32(cs.coord.Compute(*c))
	}
}

func (cs *compiledSpline) evalDirect(c *FunctionContext) float32 {
	t := cs.evalCoord(c)
	locs := cs.locs
	n := len(locs)

	if t < cs.firstLoc {
		e := &cs.entries[0]
		v := e.constVal
		if e.kind != splineValConst {
			if e.kind == splineValSpline {
				v = e.nested.evalDirect(c)
			} else {
				v = float32(e.df.Compute(*c))
			}
		}
		return v + e.der*(t-e.loc)
	}
	if t >= cs.lastLoc {
		e := &cs.entries[n-1]
		v := e.constVal
		if e.kind != splineValConst {
			if e.kind == splineValSpline {
				v = e.nested.evalDirect(c)
			} else {
				v = float32(e.df.Compute(*c))
			}
		}
		return v + e.der*(t-e.loc)
	}

	i := 0
	for i+1 < n && locs[i+1] <= t {
		i++
	}

	e0 := &cs.entries[i]
	e1 := &cs.entries[i+1]
	p0 := e0.constVal
	p1 := e1.constVal
	if !cs.allConst {
		if e0.kind != splineValConst {
			if e0.kind == splineValSpline {
				p0 = e0.nested.evalDirect(c)
			} else {
				p0 = float32(e0.df.Compute(*c))
			}
		}
		if e1.kind != splineValConst {
			if e1.kind == splineValSpline {
				p1 = e1.nested.evalDirect(c)
			} else {
				p1 = float32(e1.df.Compute(*c))
			}
		}
	}

	k := (t - e0.loc) / e0.span
	dp := p1 - p0
	l := e0.d0Span - dp
	m := e0.negD1Span + dp
	return (p0 + k*dp) + k*(1-k)*(l+k*(m-l))
}

func (cs *compiledSpline) evalLeaf(t float32) float32 {
	locs := cs.locs
	n := len(locs)
	if t < cs.firstLoc {
		e := &cs.entries[0]
		return e.constVal + e.der*(t-e.loc)
	}
	if t >= cs.lastLoc {
		e := &cs.entries[n-1]
		return e.constVal + e.der*(t-e.loc)
	}
	i := 0
	for i+1 < n && locs[i+1] <= t {
		i++
	}
	e0 := &cs.entries[i]
	p0 := e0.constVal
	p1 := cs.entries[i+1].constVal
	k := (t - e0.loc) / e0.span
	dp := p1 - p0
	l := e0.d0Span - dp
	m := e0.negD1Span + dp
	return (p0 + k*dp) + k*(1-k)*(l+k*(m-l))
}

func (cs *compiledSpline) evalMemo(c *FunctionContext, vals *[8]float32, valid *uint8) float32 {
	var t float32
	if slot := cs.coordSlot; slot >= 0 {
		bit := uint8(1) << uint(slot)
		if *valid&bit != 0 {
			t = vals[slot]
		} else {
			if cs.coordKind == splineCoordCache2D {
				t = float32(cs.coordCache.computeXZ(c.X, c.Z))
			} else if cs.coordKind == splineCoordNode {
				t = float32(cs.coordNode.evalPtr(c))
			} else {
				t = float32(cs.coord.Compute(*c))
			}
			vals[slot] = t
			*valid |= bit
		}
	} else if cs.coordKind == splineCoordCache2D {
		t = float32(cs.coordCache.computeXZ(c.X, c.Z))
	} else if cs.coordKind == splineCoordNode {
		t = float32(cs.coordNode.evalPtr(c))
	} else {
		t = float32(cs.coord.Compute(*c))
	}

	if cs.allConst {
		return cs.evalLeaf(t)
	}

	locs := cs.locs
	n := len(locs)

	if t < cs.firstLoc {
		e := &cs.entries[0]
		v := e.constVal
		if e.kind != splineValConst {
			if e.kind == splineValSpline {
				v = e.nested.evalMemo(c, vals, valid)
			} else {
				v = float32(e.df.Compute(*c))
			}
		}
		return v + e.der*(t-e.loc)
	}
	if t >= cs.lastLoc {
		e := &cs.entries[n-1]
		v := e.constVal
		if e.kind != splineValConst {
			if e.kind == splineValSpline {
				v = e.nested.evalMemo(c, vals, valid)
			} else {
				v = float32(e.df.Compute(*c))
			}
		}
		return v + e.der*(t-e.loc)
	}

	i := 0
	for i+1 < n && locs[i+1] <= t {
		i++
	}

	e0 := &cs.entries[i]
	e1 := &cs.entries[i+1]
	p0 := e0.constVal
	if e0.kind != splineValConst {
		if e0.kind == splineValSpline {
			p0 = e0.nested.evalMemo(c, vals, valid)
		} else {
			p0 = float32(e0.df.Compute(*c))
		}
	}
	p1 := e1.constVal
	if e1.kind != splineValConst {
		if e1.kind == splineValSpline {
			p1 = e1.nested.evalMemo(c, vals, valid)
		} else {
			p1 = float32(e1.df.Compute(*c))
		}
	}

	k := (t - e0.loc) / e0.span
	dp := p1 - p0
	l := e0.d0Span - dp
	m := e0.negD1Span + dp
	return (p0 + k*dp) + k*(1-k)*(l+k*(m-l))
}
