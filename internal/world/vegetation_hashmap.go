package world

import "sync"

// Exact port of OpenJDK java.util.HashMap<BlockPos, Object> iteration order
// including treeifyBin resize (< 64), TreeNode red-black treeify, putTreeVal,
// balanceInsertion, moveRootToFront, and TreeNode.split on resize.
type hmNode struct {
	hash   int32
	pos    [3]int
	next   *hmNode
	prev   *hmNode
	parent *hmNode
	left   *hmNode
	right  *hmNode
	red    bool
	isTree bool
}

func blockPosHash(p [3]int) int32 {
	h := (int32(p[1])+31*int32(p[2]))*31 + int32(p[0])
	return h ^ int32(uint32(h)>>16)
}

func blockPosCompare(a, b [3]int) int {
	if a[1] != b[1] {
		return a[1] - b[1]
	}
	if a[2] != b[2] {
		return a[2] - b[2]
	}
	return a[0] - b[0]
}

type javaHashMap struct {
	tab       []*hmNode
	size      int
	threshold int
	minIdx    int
	nodes     []hmNode
	nodeUsed  int
	tabBuf    [16]*hmNode
	tabCache  [6][]*hmNode // reusable bucket arrays for caps 32, 64, 128, 256, 512, 1024
}

var javaHashMapPool = sync.Pool{
	New: func() any {
		return &javaHashMap{
			nodes: make([]hmNode, 64),
		}
	},
}

func (m *javaHashMap) reset() {
	if len(m.tab) > 0 {
		clear(m.tab)
		m.tab = nil
	}
	if m.nodeUsed > 0 {
		clear(m.nodes[:m.nodeUsed])
		m.nodeUsed = 0
	}
	if len(m.nodes) > 4096 {
		m.nodes = make([]hmNode, 64)
	}
	m.size = 0
	m.threshold = 0
	m.minIdx = 0
}

func (m *javaHashMap) allocNode(n hmNode) *hmNode {
	if m.nodeUsed >= len(m.nodes) {
		nextCap := len(m.nodes) * 2
		if nextCap < 32 {
			nextCap = 32
		}
		m.nodes = make([]hmNode, nextCap)
		m.nodeUsed = 0
	}
	p := &m.nodes[m.nodeUsed]
	m.nodeUsed++
	*p = n
	return p
}

func (m *javaHashMap) allocTab(capSize int) []*hmNode {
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
		return make([]*hmNode, capSize)
	}
	if m.tabCache[slot] == nil {
		m.tabCache[slot] = make([]*hmNode, capSize)
	}
	return m.tabCache[slot]
}

func (m *javaHashMap) add(pos [3]int) {
	hash := blockPosHash(pos)
	if len(m.tab) == 0 {
		m.resize()
	}
	n := len(m.tab)
	i := int(int32(n-1) & hash)
	p := m.tab[i]
	if p == nil {
		m.tab[i] = m.allocNode(hmNode{hash: hash, pos: pos})
		if i < m.minIdx {
			m.minIdx = i
		}
	} else {
		if p.pos == pos {
			return
		}
		if p.isTree {
			if m.putTreeVal(p, hash, pos) != nil {
				return
			}
		} else {
			for binCount := 0; ; binCount++ {
				e := p.next
				if e == nil {
					p.next = m.allocNode(hmNode{hash: hash, pos: pos})
					if binCount >= 8-1 {
						m.treeifyBin(hash)
					}
					break
				}
				if e.pos == pos {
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

func (m *javaHashMap) resize() {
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
		for j := 0; j < oldCap; j++ {
			e := oldTab[j]
			if e != nil {
				oldTab[j] = nil
				if e.next == nil {
					newTab[int(e.hash)&int(newCap-1)] = e
				} else if e.isTree {
					m.splitTreeBin(e, newTab, j, oldCap)
				} else {
					var loHead, loTail, hiHead, hiTail *hmNode
					for e != nil {
						next := e.next
						if (int(e.hash) & oldCap) == 0 {
							if loTail == nil {
								loHead = e
							} else {
								loTail.next = e
							}
							loTail = e
						} else {
							if hiTail == nil {
								hiHead = e
							} else {
								hiTail.next = e
							}
							hiTail = e
						}
						e = next
					}
					if loTail != nil {
						loTail.next = nil
						newTab[j] = loHead
					}
					if hiTail != nil {
						hiTail.next = nil
						newTab[j+oldCap] = hiHead
					}
				}
			}
		}
	}
}

func (m *javaHashMap) treeifyBin(hash int32) {
	n := len(m.tab)
	if n < 64 {
		m.resize()
		return
	}
	index := int(int32(n-1) & hash)
	e := m.tab[index]
	if e != nil {
		var hd, tl *hmNode
		for e != nil {
			p := m.allocNode(hmNode{hash: e.hash, pos: e.pos, isTree: true})
			if tl == nil {
				hd = p
			} else {
				p.prev = tl
				tl.next = p
			}
			tl = p
			e = e.next
		}
		m.tab[index] = hd
		if hd != nil {
			m.treeify(hd)
		}
	}
}

func (m *javaHashMap) treeify(hd *hmNode) {
	var root *hmNode
	for x := hd; x != nil; {
		next := x.next
		x.left, x.right = nil, nil
		if root == nil {
			x.parent = nil
			x.red = false
			root = x
		} else {
			h := x.hash
			p := root
			for {
				var dir int
				ph := p.hash
				if ph > h {
					dir = -1
				} else if ph < h {
					dir = 1
				} else {
					dir = blockPosCompare(x.pos, p.pos)
				}
				xp := p
				if dir <= 0 {
					p = p.left
				} else {
					p = p.right
				}
				if p == nil {
					x.parent = xp
					if dir <= 0 {
						xp.left = x
					} else {
						xp.right = x
					}
					root = balanceInsertion(root, x)
					break
				}
			}
		}
		x = next
	}
	m.moveRootToFront(root)
}

func hmRoot(p *hmNode) *hmNode {
	for p.parent != nil {
		p = p.parent
	}
	return p
}

func (m *javaHashMap) putTreeVal(first *hmNode, h int32, k [3]int) *hmNode {
	root := first
	if root.parent != nil {
		root = hmRoot(root)
	}
	p := root
	for {
		var dir int
		ph := p.hash
		if ph > h {
			dir = -1
		} else if ph < h {
			dir = 1
		} else if p.pos == k {
			return p
		} else {
			dir = blockPosCompare(k, p.pos)
		}
		xp := p
		if dir <= 0 {
			p = p.left
		} else {
			p = p.right
		}
		if p == nil {
			xpn := xp.next
			x := m.allocNode(hmNode{hash: h, pos: k, next: xpn, prev: xp, parent: xp, isTree: true})
			if dir <= 0 {
				xp.left = x
			} else {
				xp.right = x
			}
			xp.next = x
			if xpn != nil {
				xpn.prev = x
			}
			m.moveRootToFront(balanceInsertion(root, x))
			return nil
		}
	}
}

func (m *javaHashMap) splitTreeBin(b *hmNode, tab []*hmNode, index, bit int) {
	var loHead, loTail, hiHead, hiTail *hmNode
	lc, hc := 0, 0
	for e := b; e != nil; {
		next := e.next
		e.next = nil
		if (int(e.hash) & bit) == 0 {
			e.prev = loTail
			if loTail == nil {
				loHead = e
			} else {
				loTail.next = e
			}
			loTail = e
			lc++
		} else {
			e.prev = hiTail
			if hiTail == nil {
				hiHead = e
			} else {
				hiTail.next = e
			}
			hiTail = e
			hc++
		}
		e = next
	}
	if loHead != nil {
		if lc <= 6 {
			tab[index] = m.untreeify(loHead)
		} else {
			tab[index] = loHead
			if hiHead != nil {
				m.treeify(loHead)
			}
		}
	}
	if hiHead != nil {
		if hc <= 6 {
			tab[index+bit] = m.untreeify(hiHead)
		} else {
			tab[index+bit] = hiHead
			if loHead != nil {
				m.treeify(hiHead)
			}
		}
	}
}

func (m *javaHashMap) untreeify(q *hmNode) *hmNode {
	var hd, tl *hmNode
	for q != nil {
		p := m.allocNode(hmNode{hash: q.hash, pos: q.pos, isTree: false})
		if tl == nil {
			hd = p
		} else {
			tl.next = p
		}
		tl = p
		q = q.next
	}
	return hd
}

func (m *javaHashMap) moveRootToFront(root *hmNode) {
	if root != nil && len(m.tab) > 0 {
		index := int(int32(len(m.tab)-1) & root.hash)
		first := m.tab[index]
		if root != first {
			m.tab[index] = root
			rp := root.prev
			rn := root.next
			if rn != nil {
				rn.prev = rp
			}
			if rp != nil {
				rp.next = rn
			}
			if first != nil {
				first.prev = root
			}
			root.next = first
			root.prev = nil
		}
	}
}

func rotateLeft(root, p *hmNode) *hmNode {
	if p != nil {
		r := p.right
		if r != nil {
			rl := r.left
			p.right = rl
			if rl != nil {
				rl.parent = p
			}
			pp := p.parent
			r.parent = pp
			if pp == nil {
				root = r
				r.red = false
			} else if pp.left == p {
				pp.left = r
			} else {
				pp.right = r
			}
			r.left = p
			p.parent = r
		}
	}
	return root
}

func rotateRight(root, p *hmNode) *hmNode {
	if p != nil {
		l := p.left
		if l != nil {
			lr := l.right
			p.left = lr
			if lr != nil {
				lr.parent = p
			}
			pp := p.parent
			l.parent = pp
			if pp == nil {
				root = l
				l.red = false
			} else if pp.right == p {
				pp.right = l
			} else {
				pp.left = l
			}
			l.right = p
			p.parent = l
		}
	}
	return root
}

func balanceInsertion(root, x *hmNode) *hmNode {
	x.red = true
	for {
		xp := x.parent
		if xp == nil {
			x.red = false
			return x
		}
		xpp := xp.parent
		if !xp.red || xpp == nil {
			return root
		}
		xppl := xpp.left
		if xp == xppl {
			xppr := xpp.right
			if xppr != nil && xppr.red {
				xppr.red = false
				xp.red = false
				xpp.red = true
				x = xpp
			} else {
				if x == xp.right {
					x = xp
					root = rotateLeft(root, x)
					xp = x.parent
					if xp != nil {
						xpp = xp.parent
					} else {
						xpp = nil
					}
				}
				if xp != nil {
					xp.red = false
					if xpp != nil {
						xpp.red = true
						root = rotateRight(root, xpp)
					}
				}
			}
		} else {
			if xppl != nil && xppl.red {
				xppl.red = false
				xp.red = false
				xpp.red = true
				x = xpp
			} else {
				if x == xp.left {
					x = xp
					root = rotateRight(root, x)
					xp = x.parent
					if xp != nil {
						xpp = xp.parent
					} else {
						xpp = nil
					}
				}
				if xp != nil {
					xp.red = false
					if xpp != nil {
						xpp.red = true
						root = rotateLeft(root, xpp)
					}
				}
			}
		}
	}
}

func (m *javaHashMap) isEmpty() bool {
	return m.size == 0
}

func (m *javaHashMap) popFirst() ([3]int, bool) {
	if m.size == 0 {
		return [3]int{}, false
	}
	for i := m.minIdx; i < len(m.tab); i++ {
		b := m.tab[i]
		if b == nil {
			continue
		}
		m.minIdx = i
		pos := b.pos
		m.size--
		if !b.isTree {
			m.tab[i] = b.next
			return pos, true
		}
		plain := m.untreeify(b.next)
		count := 0
		for p := plain; p != nil; p = p.next {
			count++
		}
		if count <= 6 {
			m.tab[i] = plain
		} else {
			var hd, tl *hmNode
			for p := plain; p != nil; p = p.next {
				node := m.allocNode(hmNode{hash: p.hash, pos: p.pos, isTree: true})
				if tl == nil {
					hd = node
				} else {
					node.prev = tl
					tl.next = node
				}
				tl = node
			}
			m.tab[i] = hd
			m.treeify(hd)
		}
		return pos, true
	}
	return [3]int{}, false
}
