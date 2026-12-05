// Chunk-cached local block reader and reusable generation-stamped
// open-addressing scratch sets/maps for runtime block updates.

package world

// localBlockReader caches up to 4 recently accessed chunks and holds at most
// ONE chunk RLock at a time during a short, read-only local neighborhood scan.
// Callers MUST call release() before any block mutation or returning.
type localBlockReader struct {
	c          *Cache
	minY, maxY int
	keys       [4][2]int32
	chunks     [4]*Chunk
	count      int
	locked     *Chunk
	lockedCX   int32
	lockedCZ   int32
}

func (c *Cache) newLocalBlockReader() localBlockReader {
	minY, maxY := c.yBounds()
	return localBlockReader{
		c:    c,
		minY: minY,
		maxY: maxY,
	}
}

func (r *localBlockReader) release() {
	if r.locked != nil {
		r.locked.mu.RUnlock()
		r.locked = nil
	}
}

func (r *localBlockReader) get(x, y, z int) uint16 {
	if y < r.minY || y >= r.maxY {
		return StateAir
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	if r.locked != nil && cx == r.lockedCX && cz == r.lockedCZ {
		return r.locked.getBlock(x, y, z)
	}
	return r.getSlow(x, y, z, cx, cz)
}

func (r *localBlockReader) getSlow(x, y, z int, cx, cz int32) uint16 {
	if r.locked != nil {
		r.locked.mu.RUnlock()
		r.locked = nil
	}
	key := [2]int32{cx, cz}
	var ch *Chunk
	for i := 0; i < r.count; i++ {
		if r.keys[i] == key {
			ch = r.chunks[i]
			break
		}
	}
	if ch == nil {
		r.c.mu.RLock()
		ch = r.c.chunks[key]
		if ch != nil {
			r.c.markReadLocked(key)
		}
		r.c.mu.RUnlock()
		if ch == nil {
			r.c.startUse(key)
			loaded, err := r.c.chunkAtErr(cx, cz)
			r.c.endUse(key)
			if err != nil || loaded == nil {
				return StateAir
			}
			ch = loaded
		}
		if r.count < len(r.chunks) {
			r.keys[r.count] = key
			r.chunks[r.count] = ch
			r.count++
		} else {
			r.keys[0] = key
			r.chunks[0] = ch
		}
	}
	ch.mu.RLock()
	r.locked = ch
	r.lockedCX = cx
	r.lockedCZ = cz
	return ch.getBlock(x, y, z)
}

func hashBlockPos(p BlockPos) uint32 {
	h := uint64(uint32(p.X))*0x9e3779b185ebca87 ^
		uint64(uint32(p.Y))*0xc2b2ae3d27d4eb4f ^
		uint64(uint32(p.Z))*0x165667b19e3779f9
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	return uint32(h >> 32)
}

// posSet is a reusable, generation-stamped open-addressing hash set for BlockPos.
type posSet struct {
	keys []BlockPos
	gens []uint32
	gen  uint32
	mask uint32
	used int
}

func (s *posSet) initCap(capacity int) {
	size := 64
	for size < capacity {
		size <<= 1
	}
	s.keys = make([]BlockPos, size)
	s.gens = make([]uint32, size)
	s.gen = 1
	s.mask = uint32(size - 1)
	s.used = 0
}

func (s *posSet) reset() {
	if len(s.keys) == 0 {
		s.initCap(128)
		return
	}
	s.used = 0
	s.gen++
	if s.gen == 0 {
		clear(s.gens)
		s.gen = 1
	}
}

func (s *posSet) grow() {
	oldKeys := s.keys
	oldGens := s.gens
	oldGen := s.gen
	newSize := len(oldKeys) << 1
	if newSize < 64 {
		newSize = 64
	}
	s.keys = make([]BlockPos, newSize)
	s.gens = make([]uint32, newSize)
	s.gen = 1
	s.mask = uint32(newSize - 1)
	s.used = 0
	for i, g := range oldGens {
		if g == oldGen {
			s.add(oldKeys[i])
		}
	}
}

func (s *posSet) add(p BlockPos) bool {
	if len(s.keys) == 0 {
		s.initCap(128)
	}
	if s.used*2 >= len(s.keys) {
		s.grow()
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			s.keys[idx] = p
			s.gens[idx] = gen
			s.used++
			return true
		}
		if s.keys[idx] == p {
			return false
		}
		idx = (idx + 1) & mask
	}
}

func (s *posSet) has(p BlockPos) bool {
	if s.used == 0 {
		return false
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			return false
		}
		if s.keys[idx] == p {
			return true
		}
		idx = (idx + 1) & mask
	}
}

func (s *posSet) delete(p BlockPos) {
	if s.used == 0 {
		return
	}
	gen := s.gen
	mask := s.mask
	idx := hashBlockPos(p) & mask
	for {
		if s.gens[idx] != gen {
			return
		}
		if s.keys[idx] == p {
			break
		}
		idx = (idx + 1) & mask
	}
	s.used--
	hole := idx
	cur := (hole + 1) & mask
	for s.gens[cur] == gen {
		ideal := hashBlockPos(s.keys[cur]) & mask
		if ((cur - ideal) & mask) >= ((cur - hole) & mask) {
			s.keys[hole] = s.keys[cur]
			hole = cur
		}
		cur = (cur + 1) & mask
	}
	s.gens[hole] = 0
}

// posIntMap is a reusable, generation-stamped open-addressing map[BlockPos]int.
type posIntMap struct {
	keys []BlockPos
	vals []int
	gens []uint32
	gen  uint32
	mask uint32
	used int
}

func (m *posIntMap) initCap(capacity int) {
	size := 64
	for size < capacity {
		size <<= 1
	}
	m.keys = make([]BlockPos, size)
	m.vals = make([]int, size)
	m.gens = make([]uint32, size)
	m.gen = 1
	m.mask = uint32(size - 1)
	m.used = 0
}

func (m *posIntMap) reset() {
	if len(m.keys) == 0 {
		m.initCap(128)
		return
	}
	m.used = 0
	m.gen++
	if m.gen == 0 {
		clear(m.gens)
		m.gen = 1
	}
}

func (m *posIntMap) grow() {
	oldKeys := m.keys
	oldVals := m.vals
	oldGens := m.gens
	oldGen := m.gen
	newSize := len(oldKeys) << 1
	if newSize < 64 {
		newSize = 64
	}
	m.keys = make([]BlockPos, newSize)
	m.vals = make([]int, newSize)
	m.gens = make([]uint32, newSize)
	m.gen = 1
	m.mask = uint32(newSize - 1)
	m.used = 0
	for i, g := range oldGens {
		if g == oldGen {
			m.set(oldKeys[i], oldVals[i])
		}
	}
}

func (m *posIntMap) get(p BlockPos) (int, bool) {
	if m.used == 0 {
		return 0, false
	}
	gen := m.gen
	mask := m.mask
	idx := hashBlockPos(p) & mask
	for {
		if m.gens[idx] != gen {
			return 0, false
		}
		if m.keys[idx] == p {
			return m.vals[idx], true
		}
		idx = (idx + 1) & mask
	}
}

func (m *posIntMap) set(p BlockPos, v int) {
	if len(m.keys) == 0 {
		m.initCap(128)
	}
	if m.used*2 >= len(m.keys) {
		m.grow()
	}
	gen := m.gen
	mask := m.mask
	idx := hashBlockPos(p) & mask
	for {
		if m.gens[idx] != gen {
			m.keys[idx] = p
			m.vals[idx] = v
			m.gens[idx] = gen
			m.used++
			return
		}
		if m.keys[idx] == p {
			m.vals[idx] = v
			return
		}
		idx = (idx + 1) & mask
	}
}
