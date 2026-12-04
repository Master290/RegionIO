package world

import "sync"

// fastJavaHashMap is a pointer-free, 1-based-index exact port of OpenJDK
// java.util.HashMap<BlockPos, Object> iteration order (including treeifyBin,
// red-black tree balancing, moveRootToFront, and splitTreeBin). Because neither
// fastHMNode nor tab contains Go pointers, the GC never scans them and updates
// incur zero write barriers.
type fastHMNode struct {
	hash   int32
	pos    [3]int
	next   int32
	prev   int32
	parent int32
	left   int32
	right  int32
	red    bool
	isTree bool
}

type fastJavaHashMap struct {
	tab       []int32
	size      int
	threshold int
	minIdx    int
	nodes     []fastHMNode
	tabBuf    [16]int32
	tabCache  [6][]int32
}

var fastJavaHashMapPool = sync.Pool{
	New: func() any {
		return &fastJavaHashMap{
			nodes: make([]fastHMNode, 0, 128),
		}
	},
}

func (m *fastJavaHashMap) reset() {
	if len(m.tab) > 0 {
		clear(m.tab)
		m.tab = nil
	}
	if cap(m.nodes) > 4096 {
		m.nodes = make([]fastHMNode, 0, 128)
	} else {
		m.nodes = m.nodes[:0]
	}
	m.size = 0
	m.threshold = 0
	m.minIdx = 0
}

func (m *fastJavaHashMap) allocNode(n fastHMNode) int32 {
	m.nodes = append(m.nodes, n)
	return int32(len(m.nodes))
}

func (m *fastJavaHashMap) allocTab(capSize int) []int32 {
	if capSize == 16 {
		clear(m.tabBuf[:])
		return m.tabBuf[:]
	}
	var slot int
	switch capSize {
	case 32:
		slot = 0
	case 64:
		slot = 1
	case 128:
		slot = 2
	case 256:
		slot = 3
	case 512:
		slot = 4
	case 1024:
		slot = 5
	default:
		return make([]int32, capSize)
	}
	if m.tabCache[slot] == nil {
		m.tabCache[slot] = make([]int32, capSize)
	}
	return m.tabCache[slot]
}

func (m *fastJavaHashMap) add(pos [3]int) {
	hash := blockPosHash(pos)
	if len(m.tab) == 0 {
		m.resize()
	}
	n := len(m.tab)
	i := int(int32(n-1) & hash)
	p := m.tab[i]
	if p == 0 {
		m.tab[i] = m.allocNode(fastHMNode{hash: hash, pos: pos})
		if i < m.minIdx {
			m.minIdx = i
		}
	} else {
		if m.nodes[p-1].pos == pos {
			return
		}
		if m.nodes[p-1].isTree {
			if m.putTreeVal(p, hash, pos) != 0 {
				return
			}
		} else {
			for binCount := 0; ; binCount++ {
				e := m.nodes[p-1].next
				if e == 0 {
					ni := m.allocNode(fastHMNode{hash: hash, pos: pos})
					m.nodes[p-1].next = ni
					if binCount >= 8-1 {
						m.treeifyBin(hash)
					}
					break
				}
				if m.nodes[e-1].pos == pos {
					return
				}
				p = e
			}
		}
	}
	m.size++
	if m.size > m.threshold {
		m.resize()
	}
}

func (m *fastJavaHashMap) resize() {
	oldTab := m.tab
	oldCap := len(oldTab)
	var newCap, newThr int
	if oldCap > 0 {
		newCap = oldCap << 1
		newThr = m.threshold << 1
	} else {
		newCap = 16
		newThr = 12
	}
	newTab := m.allocTab(newCap)
	m.tab = newTab
	m.threshold = newThr
	m.minIdx = 0
	if oldTab != nil {
		mask := int(newCap - 1)
		for j := 0; j < oldCap; j++ {
			e := oldTab[j]
			if e != 0 {
				oldTab[j] = 0
				if m.nodes[e-1].next == 0 {
					newTab[int(m.nodes[e-1].hash)&mask] = e
				} else if m.nodes[e-1].isTree {
					m.splitTreeBin(e, newTab, j, oldCap)
				} else {
					var loHead, loTail, hiHead, hiTail int32
					nodes := m.nodes
					for e != 0 {
						next := nodes[e-1].next
						if (int(nodes[e-1].hash) & oldCap) == 0 {
							if loTail == 0 {
								loHead = e
							} else {
								nodes[loTail-1].next = e
							}
							loTail = e
						} else {
							if hiTail == 0 {
								hiHead = e
							} else {
								nodes[hiTail-1].next = e
							}
							hiTail = e
						}
						e = next
					}
					if loTail != 0 {
						nodes[loTail-1].next = 0
						newTab[j] = loHead
					}
					if hiTail != 0 {
						nodes[hiTail-1].next = 0
						newTab[j+oldCap] = hiHead
					}
				}
			}
		}
	}
}

func (m *fastJavaHashMap) treeifyBin(hash int32) {
	n := len(m.tab)
	if n < 64 {
		m.resize()
		return
	}
	index := int(int32(n-1) & hash)
	e := m.tab[index]
	if e != 0 {
		var hd, tl int32
		for e != 0 {
			eh := m.nodes[e-1].hash
			epos := m.nodes[e-1].pos
			enext := m.nodes[e-1].next
			p := m.allocNode(fastHMNode{hash: eh, pos: epos, isTree: true})
			if tl == 0 {
				hd = p
			} else {
				m.nodes[p-1].prev = tl
				m.nodes[tl-1].next = p
			}
			tl = p
			e = enext
		}
		m.tab[index] = hd
		if hd != 0 {
			m.treeify(hd)
		}
	}
}

func (m *fastJavaHashMap) treeify(hd int32) {
	nodes := m.nodes
	var root int32
	for x := hd; x != 0; {
		next := nodes[x-1].next
		nodes[x-1].left, nodes[x-1].right = 0, 0
		if root == 0 {
			nodes[x-1].parent = 0
			nodes[x-1].red = false
			root = x
		} else {
			h := nodes[x-1].hash
			xpos := nodes[x-1].pos
			p := root
			for {
				var dir int
				ph := nodes[p-1].hash
				if ph > h {
					dir = -1
				} else if ph < h {
					dir = 1
				} else {
					dir = blockPosCompare(xpos, nodes[p-1].pos)
				}
				xp := p
				if dir <= 0 {
					p = nodes[p-1].left
				} else {
					p = nodes[p-1].right
				}
				if p == 0 {
					nodes[x-1].parent = xp
					if dir <= 0 {
						nodes[xp-1].left = x
					} else {
						nodes[xp-1].right = x
					}
					root = fastBalanceInsertion(nodes, root, x)
					break
				}
			}
		}
		x = next
	}
	m.moveRootToFront(root)
}

func fastHMRoot(nodes []fastHMNode, p int32) int32 {
	for nodes[p-1].parent != 0 {
		p = nodes[p-1].parent
	}
	return p
}

func (m *fastJavaHashMap) putTreeVal(first, h int32, k [3]int) int32 {
	root := first
	if m.nodes[root-1].parent != 0 {
		root = fastHMRoot(m.nodes, root)
	}
	p := root
	for {
		var dir int
		ph := m.nodes[p-1].hash
		if ph > h {
			dir = -1
		} else if ph < h {
			dir = 1
		} else if m.nodes[p-1].pos == k {
			return p
		} else {
			dir = blockPosCompare(k, m.nodes[p-1].pos)
		}
		xp := p
		if dir <= 0 {
			p = m.nodes[p-1].left
		} else {
			p = m.nodes[p-1].right
		}
		if p == 0 {
			xpn := m.nodes[xp-1].next
			x := m.allocNode(fastHMNode{hash: h, pos: k, next: xpn, prev: xp, parent: xp, isTree: true})
			if dir <= 0 {
				m.nodes[xp-1].left = x
			} else {
				m.nodes[xp-1].right = x
			}
			m.nodes[xp-1].next = x
			if xpn != 0 {
				m.nodes[xpn-1].prev = x
			}
			m.moveRootToFront(fastBalanceInsertion(m.nodes, root, x))
			return 0
		}
	}
}

func (m *fastJavaHashMap) splitTreeBin(b int32, tab []int32, index, bit int) {
	var loHead, loTail, hiHead, hiTail int32
	lc, hc := 0, 0
	for e := b; e != 0; {
		next := m.nodes[e-1].next
		m.nodes[e-1].next = 0
		if (int(m.nodes[e-1].hash) & bit) == 0 {
			m.nodes[e-1].prev = loTail
			if loTail == 0 {
				loHead = e
			} else {
				m.nodes[loTail-1].next = e
			}
			loTail = e
			lc++
		} else {
			m.nodes[e-1].prev = hiTail
			if hiTail == 0 {
				hiHead = e
			} else {
				m.nodes[hiTail-1].next = e
			}
			hiTail = e
			hc++
		}
		e = next
	}
	if loHead != 0 {
		if lc <= 6 {
			tab[index] = m.untreeify(loHead)
		} else {
			tab[index] = loHead
			if hiHead != 0 {
				m.treeify(loHead)
			}
		}
	}
	if hiHead != 0 {
		if hc <= 6 {
			tab[index+bit] = m.untreeify(hiHead)
		} else {
			tab[index+bit] = hiHead
			if loHead != 0 {
				m.treeify(hiHead)
			}
		}
	}
}

func (m *fastJavaHashMap) untreeify(q int32) int32 {
	var hd, tl int32
	for q != 0 {
		qh := m.nodes[q-1].hash
		qpos := m.nodes[q-1].pos
		qnext := m.nodes[q-1].next
		p := m.allocNode(fastHMNode{hash: qh, pos: qpos, isTree: false})
		if tl == 0 {
			hd = p
		} else {
			m.nodes[tl-1].next = p
		}
		tl = p
		q = qnext
	}
	return hd
}

func (m *fastJavaHashMap) moveRootToFront(root int32) {
	if root != 0 && len(m.tab) > 0 {
		index := int(int32(len(m.tab)-1) & m.nodes[root-1].hash)
		first := m.tab[index]
		if root != first {
			nodes := m.nodes
			m.tab[index] = root
			rp := nodes[root-1].prev
			rn := nodes[root-1].next
			if rn != 0 {
				nodes[rn-1].prev = rp
			}
			if rp != 0 {
				nodes[rp-1].next = rn
			}
			if first != 0 {
				nodes[first-1].prev = root
			}
			nodes[root-1].next = first
			nodes[root-1].prev = 0
		}
	}
}

func fastRotateLeft(nodes []fastHMNode, root, p int32) int32 {
	if p != 0 {
		r := nodes[p-1].right
		if r != 0 {
			rl := nodes[r-1].left
			nodes[p-1].right = rl
			if rl != 0 {
				nodes[rl-1].parent = p
			}
			pp := nodes[p-1].parent
			nodes[r-1].parent = pp
			if pp == 0 {
				root = r
				nodes[r-1].red = false
			} else if nodes[pp-1].left == p {
				nodes[pp-1].left = r
			} else {
				nodes[pp-1].right = r
			}
			nodes[r-1].left = p
			nodes[p-1].parent = r
		}
	}
	return root
}

func fastRotateRight(nodes []fastHMNode, root, p int32) int32 {
	if p != 0 {
		l := nodes[p-1].left
		if l != 0 {
			lr := nodes[l-1].right
			nodes[p-1].left = lr
			if lr != 0 {
				nodes[lr-1].parent = p
			}
			pp := nodes[p-1].parent
			nodes[l-1].parent = pp
			if pp == 0 {
				root = l
				nodes[l-1].red = false
			} else if nodes[pp-1].right == p {
				nodes[pp-1].right = l
			} else {
				nodes[pp-1].left = l
			}
			nodes[l-1].right = p
			nodes[p-1].parent = l
		}
	}
	return root
}

func fastBalanceInsertion(nodes []fastHMNode, root, x int32) int32 {
	nodes[x-1].red = true
	for {
		xp := nodes[x-1].parent
		if xp == 0 {
			nodes[x-1].red = false
			return x
		}
		xpp := nodes[xp-1].parent
		if !nodes[xp-1].red || xpp == 0 {
			return root
		}
		xppl := nodes[xpp-1].left
		if xp == xppl {
			xppr := nodes[xpp-1].right
			if xppr != 0 && nodes[xppr-1].red {
				nodes[xppr-1].red = false
				nodes[xp-1].red = false
				nodes[xpp-1].red = true
				x = xpp
			} else {
				if x == nodes[xp-1].right {
					x = xp
					root = fastRotateLeft(nodes, root, x)
					xp = nodes[x-1].parent
					if xp != 0 {
						xpp = nodes[xp-1].parent
					} else {
						xpp = 0
					}
				}
				if xp != 0 {
					nodes[xp-1].red = false
					if xpp != 0 {
						nodes[xpp-1].red = true
						root = fastRotateRight(nodes, root, xpp)
					}
				}
			}
		} else {
			if xppl != 0 && nodes[xppl-1].red {
				nodes[xppl-1].red = false
				nodes[xp-1].red = false
				nodes[xpp-1].red = true
				x = xpp
			} else {
				if x == nodes[xp-1].left {
					x = xp
					root = fastRotateRight(nodes, root, x)
					xp = nodes[x-1].parent
					if xp != 0 {
						xpp = nodes[xp-1].parent
					} else {
						xpp = 0
					}
				}
				if xp != 0 {
					nodes[xp-1].red = false
					if xpp != 0 {
						nodes[xpp-1].red = true
						root = fastRotateLeft(nodes, root, xpp)
					}
				}
			}
		}
	}
}

func (m *fastJavaHashMap) isEmpty() bool {
	return m.size == 0
}

func (m *fastJavaHashMap) popFirst() ([3]int, bool) {
	if m.size == 0 {
		return [3]int{}, false
	}
	for i := m.minIdx; i < len(m.tab); i++ {
		b := m.tab[i]
		if b == 0 {
			continue
		}
		m.minIdx = i
		pos := m.nodes[b-1].pos
		bNext := m.nodes[b-1].next
		bIsTree := m.nodes[b-1].isTree
		m.size--
		if !bIsTree {
			m.tab[i] = bNext
			return pos, true
		}
		plain := m.untreeify(bNext)
		count := 0
		for p := plain; p != 0; p = m.nodes[p-1].next {
			count++
		}
		if count <= 6 {
			m.tab[i] = plain
		} else {
			var hd, tl int32
			for p := plain; p != 0; {
				ph := m.nodes[p-1].hash
				ppos := m.nodes[p-1].pos
				pnext := m.nodes[p-1].next
				node := m.allocNode(fastHMNode{hash: ph, pos: ppos, isTree: true})
				if tl == 0 {
					hd = node
				} else {
					m.nodes[node-1].prev = tl
					m.nodes[tl-1].next = node
				}
				tl = node
				p = pnext
			}
			m.tab[i] = hd
			m.treeify(hd)
		}
		return pos, true
	}
	return [3]int{}, false
}

func exactJavaHashSetOrderInto(positions [][3]int, dst [][3]int) [][3]int {
	if len(positions) <= 1 {
		return append(dst[:0], positions...)
	}
	m := fastJavaHashMapPool.Get().(*fastJavaHashMap)
	for _, p := range positions {
		m.add(p)
	}
	out := dst[:0]
	if cap(out) < m.size {
		out = make([][3]int, 0, m.size)
	}
	nodes := m.nodes
	for _, b := range m.tab {
		for e := b; e != 0; e = nodes[e-1].next {
			out = append(out, nodes[e-1].pos)
		}
	}
	m.reset()
	fastJavaHashMapPool.Put(m)
	return out
}

func exactJavaHashSetOrder(positions [][3]int) [][3]int {
	if len(positions) <= 1 {
		return positions
	}
	return exactJavaHashSetOrderInto(positions, make([][3]int, 0, len(positions)))
}

// javaHashSetOrder reorders positions the way Java's HashSet<BlockPos>
// iterates them: by table slot ((capacity-1) & spread(hash)), and within a
// slot in insertion order. Vec3i.hashCode is (y + 31*z)*31 + x in wrapping
// int32 arithmetic, and HashMap spreads the hash with h ^ (h >>> 16) before
// masking. The capacity grows from 16 by doubling at a load factor of 0.75.
func javaHashSetOrder(positions [][3]int) [][3]int {
	return exactJavaHashSetOrder(positions)
}
