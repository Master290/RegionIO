package world

import (
	"sync"

	"regionio/internal/protocol"
)

// Light is stored as vanilla nibble arrays: one 2048-byte array per 16^3
// section. The two protocol-only sections below and above the world are added
// while encoding.
const lightSections = SectionCount + 2

const lightShapeAwareFlags = flagCanOcclude | flagShapeForOcclusion

var (
	oppositeLightDir = [6]int{1, 0, 3, 2, 5, 4}
	fullLightSection = func() [2048]byte {
		var b [2048]byte
		for i := range b {
			b[i] = 0xff
		}
		return b
	}()
)

func isLightShapeAware(state uint16) bool {
	return int(state) < len(blockStateFlags) && blockStateFlags[state]&lightShapeAwareFlags == lightShapeAwareFlags
}

func fastLightShapeOccludes(from, into uint16, direction int) bool {
	if !isLightShapeAware(from) && !isLightShapeAware(into) {
		return false
	}
	return lightShapeOccludes(from, into, direction)
}

type lightVolume struct {
	minX, minZ int
	width      int
	depth      int
	minY, maxY int
	boundsSet  bool
	noSky      bool
	maxBlockY  int
	blocks     []uint16
	sky        []byte
	block      []byte
	queue      []int

	// Reusable scratch buffers for relaxBlockChange.
	queued        []bool
	skyStopY      []int
	skyStopGen    []uint32
	skyStopCurGen uint32

	// Dirty index intervals [start, end) for minimal clearing across pool reuse
	// and skipping all-zero sections in installLight.
	blocksDirtyStart, blocksDirtyEnd int
	skyDirtyStart, skyDirtyEnd       int
	blockDirtyStart, blockDirtyEnd   int

	// skyAll15FromY is a section-aligned Y above which calculateSky guarantees
	// every sky light cell is 15 (set to maxY when not active).
	skyAll15FromY int

	// Per-chunk section change masks populated by relax on 3x3 volumes.
	skyChangedSecs   [9]uint32
	blockChangedSecs [9]uint32
}

var lightVolume3x3Pool = sync.Pool{
	New: func() any {
		const count = 48 * WorldHeight * 48
		return &lightVolume{
			width:      48,
			depth:      48,
			blocks:     make([]uint16, count),
			sky:        make([]byte, count),
			block:      make([]byte, count),
			queue:      make([]int, 0, 16384),
			queued:     make([]bool, count),
			skyStopY:   make([]int, 48*48),
			skyStopGen: make([]uint32, 48*48),
		}
	},
}

func acquireLightVolume3x3(minCX, minCZ int) *lightVolume {
	v := lightVolume3x3Pool.Get().(*lightVolume)
	v.minX = minCX * 16
	v.minZ = minCZ * 16
	v.width = 48
	v.depth = 48
	v.minY = MinY
	v.maxY = MinY + WorldHeight
	v.boundsSet = false
	v.noSky = false
	v.maxBlockY = MinY - 1
	v.skyAll15FromY = MinY + WorldHeight
	v.skyChangedSecs = [9]uint32{}
	v.blockChangedSecs = [9]uint32{}
	if v.blocksDirtyStart < v.blocksDirtyEnd {
		clear(v.blocks[v.blocksDirtyStart:v.blocksDirtyEnd])
		v.blocksDirtyStart, v.blocksDirtyEnd = 0, 0
	}
	if v.skyDirtyStart < v.skyDirtyEnd {
		clear(v.sky[v.skyDirtyStart:v.skyDirtyEnd])
		v.skyDirtyStart, v.skyDirtyEnd = 0, 0
	}
	if v.blockDirtyStart < v.blockDirtyEnd {
		clear(v.block[v.blockDirtyStart:v.blockDirtyEnd])
		v.blockDirtyStart, v.blockDirtyEnd = 0, 0
	}
	return v
}

func (v *lightVolume) markBlocksDirty(start, end int) {
	if start >= end {
		return
	}
	if v.blocksDirtyStart == v.blocksDirtyEnd {
		v.blocksDirtyStart, v.blocksDirtyEnd = start, end
		return
	}
	if start < v.blocksDirtyStart {
		v.blocksDirtyStart = start
	}
	if end > v.blocksDirtyEnd {
		v.blocksDirtyEnd = end
	}
}

func (v *lightVolume) markSkyDirty(start, end int) {
	if start >= end {
		return
	}
	if v.skyDirtyStart == v.skyDirtyEnd {
		v.skyDirtyStart, v.skyDirtyEnd = start, end
		return
	}
	if start < v.skyDirtyStart {
		v.skyDirtyStart = start
	}
	if end > v.skyDirtyEnd {
		v.skyDirtyEnd = end
	}
}

func (v *lightVolume) markBlockDirty(start, end int) {
	if start >= end {
		return
	}
	if v.blockDirtyStart == v.blockDirtyEnd {
		v.blockDirtyStart, v.blockDirtyEnd = start, end
		return
	}
	if start < v.blockDirtyStart {
		v.blockDirtyStart = start
	}
	if end > v.blockDirtyEnd {
		v.blockDirtyEnd = end
	}
}

func (v *lightVolume) loadChunkBlocks(chunk *Chunk) {
	if !v.boundsSet {
		v.minY = chunk.minY()
		v.maxY = chunk.maxY()
		v.maxBlockY = v.minY - 1
		v.skyAll15FromY = v.maxY
		v.boundsSet = true
	}
	if chunk.noSkylight {
		v.noSky = true
	}
	baseX := int(chunk.X)*16 - v.minX
	baseZ := int(chunk.Z)*16 - v.minZ
	strideY := v.depth * v.width
	strideZ := v.width
	startSec, endSec := chunk.sectionBounds()
	for si := startSec; si < endSec; si++ {
		sec := chunk.sections[si]
		if sec == nil {
			continue
		}
		if topY := MinY + (si << 4) + 15; topY > v.maxBlockY {
			v.maxBlockY = topY
		}
		yBase := si << 4
		v.markBlocksDirty(yBase*strideY, (yBase+16)*strideY)
		for ly := 0; ly < 16; ly++ {
			yOff := (yBase + ly) * strideY
			secYOff := ly << 8
			for z := 0; z < 16; z++ {
				dstIdx := yOff + (baseZ+z)*strideZ + baseX
				srcIdx := secYOff | (z << 4)
				copy(v.blocks[dstIdx:dstIdx+16], sec[srcIdx:srcIdx+16])
			}
		}
	}
}

func (v *lightVolume) loadChunkBlocksAndLight(chunk *Chunk) {
	v.loadChunkData(chunk, true, true)
}

func (v *lightVolume) loadChunkData(chunk *Chunk, loadSkyLight, loadBlockLight bool) {
	if !v.boundsSet {
		v.minY = chunk.minY()
		v.maxY = chunk.maxY()
		v.maxBlockY = v.minY - 1
		v.skyAll15FromY = v.maxY
		v.boundsSet = true
	}
	if chunk.noSkylight {
		v.noSky = true
	}
	baseX := int(chunk.X)*16 - v.minX
	baseZ := int(chunk.Z)*16 - v.minZ
	strideY := v.depth * v.width
	strideZ := v.width
	startSec, endSec := chunk.sectionBounds()
	lightReady := chunk.lightReady
	loadSky := loadSkyLight && lightReady && !chunk.noSkylight
	loadBlk := loadBlockLight && lightReady
	for si := startSec; si < endSec; si++ {
		yBase := si << 4
		secStart := yBase * strideY
		secEnd := (yBase + 16) * strideY

		if sec := chunk.sections[si]; sec != nil {
			if topY := MinY + yBase + 15; topY > v.maxBlockY {
				v.maxBlockY = topY
			}
			v.markBlocksDirty(secStart, secEnd)
			for ly := 0; ly < 16; ly++ {
				yOff := (yBase + ly) * strideY
				secYOff := ly << 8
				for z := 0; z < 16; z++ {
					dstIdx := yOff + (baseZ+z)*strideZ + baseX
					srcIdx := secYOff | (z << 4)
					copy(v.blocks[dstIdx:dstIdx+16], sec[srcIdx:srcIdx+16])
				}
			}
		}

		if loadSky {
			if skySec := chunk.skyLight[si]; skySec != nil {
				v.markSkyDirty(secStart, secEnd)
				for ly := 0; ly < 16; ly++ {
					yOff := (yBase + ly) * strideY
					secYOff := ly << 7
					for z := 0; z < 16; z++ {
						dst := v.sky[yOff+(baseZ+z)*strideZ+baseX:]
						src := skySec[secYOff|(z<<3):]
						for x := 0; x < 8; x++ {
							b := src[x]
							dst[x*2] = b & 0x0f
							dst[x*2+1] = b >> 4
						}
					}
				}
			}
		}

		if loadBlk {
			if blkSec := chunk.blockLight[si]; blkSec != nil {
				v.markBlockDirty(secStart, secEnd)
				for ly := 0; ly < 16; ly++ {
					yOff := (yBase + ly) * strideY
					secYOff := ly << 7
					for z := 0; z < 16; z++ {
						dst := v.block[yOff+(baseZ+z)*strideZ+baseX:]
						src := blkSec[secYOff|(z<<3):]
						for x := 0; x < 8; x++ {
							b := src[x]
							dst[x*2] = b & 0x0f
							dst[x*2+1] = b >> 4
						}
					}
				}
			}
		}
	}
}

func releaseLightVolume3x3(v *lightVolume) {
	if v == nil || v.width != 48 || v.depth != 48 {
		return
	}
	v.queue = v.queue[:0]
	lightVolume3x3Pool.Put(v)
}

type lightNode struct {
	x, y, z int
}

var lightDirections = [...]lightNode{
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
	{-1, 0, 0},
	{1, 0, 0},
}

func newLightVolume(minCX, minCZ, chunksWide, chunksDeep int, chunks map[[2]int32]*Chunk) *lightVolume {
	vMinY, vMaxY := MinY, MinY+WorldHeight
	for _, chunk := range chunks {
		if chunk != nil {
			vMinY = chunk.minY()
			vMaxY = chunk.maxY()
			break
		}
	}
	v := &lightVolume{
		minX:          minCX * 16,
		minZ:          minCZ * 16,
		width:         chunksWide * 16,
		depth:         chunksDeep * 16,
		minY:          vMinY,
		maxY:          vMaxY,
		boundsSet:     true,
		maxBlockY:     vMinY - 1,
		skyAll15FromY: vMaxY,
	}
	count := v.width * WorldHeight * v.depth
	v.blocks = make([]uint16, count)
	v.sky = make([]byte, count)
	v.block = make([]byte, count)
	for _, chunk := range chunks {
		if chunk != nil {
			v.loadChunkBlocksAndLight(chunk)
		}
	}
	return v
}

func (v *lightVolume) indexLocal(x, y, z int) int {
	return ((y-MinY)*v.depth+z)*v.width + x
}

func (v *lightVolume) inside(x, y, z int) bool {
	return x >= 0 && x < v.width && z >= 0 && z < v.depth && y >= v.minY && y < v.maxY
}

func (v *lightVolume) calculate() {
	if !v.noSky {
		v.calculateSky()
	}
	v.calculateBlock()
}

func (v *lightVolume) calculateSky() {
	if v.noSky {
		return
	}
	topWorldY := v.maxY - 1
	scanStartY := topWorldY
	if v.maxBlockY >= v.minY-1 && v.maxBlockY+1 < scanStartY {
		scanStartY = v.maxBlockY + 1
	}

	strideY := v.depth * v.width
	skyAll15FromY := v.maxY
	guardEndY := v.maxY
	if scanStartY < topWorldY {
		// Round up to the first full section strictly above scanStartY so
		// installLight can shortcut every full all-15 section above it.
		nextSec := (scanStartY + 1 - MinY + 15) >> 4
		alignedY := MinY + (nextSec << 4)
		if alignedY > v.maxY {
			alignedY = v.maxY
		}
		skyAll15FromY = alignedY
		guardEndY = alignedY
		// Ensure at least one guard layer (scanStartY+1) is set to 15 so
		// propagateIncreases never leaks upward into uninitialized layers.
		if guardEndY <= scanStartY+1 && scanStartY+1 < v.maxY {
			guardEndY = scanStartY + 2
		}
		firstLayerStart := (scanStartY + 1 - MinY) * strideY
		guardLayerEnd := (guardEndY - MinY) * strideY
		topSlice := v.sky[firstLayerStart:guardLayerEnd]
		for i := range topSlice {
			topSlice[i] = 15
		}
	}
	v.skyAll15FromY = skyAll15FromY
	v.markSkyDirty((v.minY-MinY)*strideY, (guardEndY-MinY)*strideY)

	var stopYBuf [48 * 48]int
	var stopY []int
	if v.width*v.depth <= len(stopYBuf) {
		stopY = stopYBuf[:v.width*v.depth]
	} else {
		stopY = make([]int, v.width*v.depth)
	}

	for z := 0; z < v.depth; z++ {
		zOff := z * v.width
		for x := 0; x < v.width; x++ {
			from := StateAir
			colStop := v.minY
			colOff := zOff + x
			for y := scanStartY; y >= v.minY; y-- {
				idx := (y-MinY)*strideY + colOff
				state := v.blocks[idx]
				if state != StateAir && (lightOpacity(state) != 0 || fastLightShapeOccludes(from, state, 0)) {
					colStop = y + 1
					break
				}
				v.sky[idx] = 15
				from = state
			}
			stopY[colOff] = colStop
		}
	}

	queue := v.queue[:0]
	for z := 0; z < v.depth; z++ {
		zOff := z * v.width
		for x := 0; x < v.width; x++ {
			colOff := zOff + x
			sY := stopY[colOff]
			if sY > topWorldY {
				continue
			}
			topSeedY := sY
			if x > 0 {
				if ny := stopY[colOff-1] - 1; ny > topSeedY {
					topSeedY = ny
				}
			}
			if x+1 < v.width {
				if ny := stopY[colOff+1] - 1; ny > topSeedY {
					topSeedY = ny
				}
			}
			if z > 0 {
				if ny := stopY[colOff-v.width] - 1; ny > topSeedY {
					topSeedY = ny
				}
			}
			if z+1 < v.depth {
				if ny := stopY[colOff+v.width] - 1; ny > topSeedY {
					topSeedY = ny
				}
			}
			if topSeedY > topWorldY {
				topSeedY = topWorldY
			}
			for y := topSeedY; y >= sY; y-- {
				queue = append(queue, (y-MinY)*strideY+colOff)
			}
		}
	}
	v.queue, _, _ = v.propagateIncreases(v.sky, queue)
}

func (v *lightVolume) calculateBlock() {
	queue := v.queue[:0]
	if v.maxBlockY < v.minY {
		return
	}
	topY := v.maxBlockY
	if topY > v.maxY-1 {
		topY = v.maxY - 1
	}
	strideY := v.depth * v.width
	startIdx := (v.minY - MinY) * strideY
	limit := (topY - MinY + 1) * strideY
	minWritten := len(v.block)
	maxWritten := -1
	blocks := v.blocks
	blockLight := v.block
	for idx := startIdx; idx < limit; idx++ {
		state := blocks[idx]
		if state != StateAir {
			if emission := lightEmission(state); emission > 0 {
				blockLight[idx] = emission
				queue = append(queue, idx)
				if idx < minWritten {
					minWritten = idx
				}
				if idx > maxWritten {
					maxWritten = idx
				}
			}
		}
	}
	if len(queue) == 0 {
		v.queue = queue
		return
	}
	var pMin, pMax int
	v.queue, pMin, pMax = v.propagateIncreases(v.block, queue)
	if pMin < minWritten {
		minWritten = pMin
	}
	if pMax > maxWritten {
		maxWritten = pMax
	}
	if maxWritten >= minWritten {
		v.markBlockDirty(minWritten, maxWritten+1)
	}
}

func (v *lightVolume) propagateIncreases(levels []byte, queue []int) ([]int, int, int) {
	width := v.width
	depth := v.depth
	minY := v.minY
	maxY := v.maxY
	strideZ := width
	strideY := depth * width
	blocks := v.blocks
	is3x3 := width == 48 && depth == 48
	minWritten := len(levels)
	maxWritten := -1

	for head := 0; head < len(queue); head++ {
		idx := queue[head]
		level := levels[idx]
		if level <= 1 {
			continue
		}
		var x, y, z int
		if is3x3 {
			x = idx % 48
			row := idx / 48
			z = row % 48
			y = row/48 + MinY
		} else {
			x = idx % width
			row := idx / width
			z = row % depth
			y = row/depth + MinY
		}
		from := blocks[idx]
		fromShapeAware := isLightShapeAware(from)

		// Inline all 6 directions to avoid indexLocal multiplications and slice bounds overhead.
		// dir 0: (0, -1, 0)
		if y > minY {
			nidx := idx - strideY
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 0)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
		// dir 1: (0, +1, 0)
		if y+1 < maxY {
			nidx := idx + strideY
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 1)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
		// dir 2: (0, 0, -1)
		if z > 0 {
			nidx := idx - strideZ
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 2)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
		// dir 3: (0, 0, +1)
		if z+1 < depth {
			nidx := idx + strideZ
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 3)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
		// dir 4: (-1, 0, 0)
		if x > 0 {
			nidx := idx - 1
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 4)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
		// dir 5: (+1, 0, 0)
		if x+1 < width {
			nidx := idx + 1
			into := blocks[nidx]
			attenuation := lightOpacity(into)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < level {
				candidate := level - attenuation
				if candidate > levels[nidx] && (!fromShapeAware && !isLightShapeAware(into) || !lightShapeOccludes(from, into, 5)) {
					levels[nidx] = candidate
					queue = append(queue, nidx)
					if nidx < minWritten {
						minWritten = nidx
					}
					if nidx > maxWritten {
						maxWritten = nidx
					}
				}
			}
		}
	}
	return queue, minWritten, maxWritten
}

func (v *lightVolume) coordinates(idx int) (x, y, z int) {
	if v.width == 48 && v.depth == 48 {
		x = idx % 48
		row := idx / 48
		z = row % 48
		y = row/48 + MinY
		return
	}
	x = idx % v.width
	row := idx / v.width
	z = row % v.depth
	y = row/v.depth + MinY
	return
}

func (v *lightVolume) ensureRelaxScratch() {
	if len(v.queued) < len(v.block) {
		v.queued = make([]bool, len(v.block))
	}
	cols := v.width * v.depth
	if len(v.skyStopY) < cols {
		v.skyStopY = make([]int, cols)
		v.skyStopGen = make([]uint32, cols)
	}
}

func (v *lightVolume) resetSkyStopCache() {
	v.skyStopCurGen++
	if v.skyStopCurGen == 0 {
		clear(v.skyStopGen)
		v.skyStopCurGen = 1
	}
}

func (v *lightVolume) colSkyStopY(x, z int) int {
	col := z*v.width + x
	if v.skyStopGen[col] == v.skyStopCurGen {
		return v.skyStopY[col]
	}
	stopY := v.minY
	startY := v.maxY - 1
	if v.maxBlockY >= v.minY-1 && v.maxBlockY < startY {
		startY = v.maxBlockY
	}
	strideY := v.depth * v.width
	blocks := v.blocks
	from := StateAir
	for y := startY; y >= v.minY; y-- {
		state := blocks[(y-MinY)*strideY+col]
		if state == StateAir && from == StateAir {
			continue
		}
		if lightOpacity(state) != 0 || fastLightShapeOccludes(from, state, 0) {
			stopY = y + 1
			break
		}
		from = state
	}
	v.skyStopGen[col] = v.skyStopCurGen
	v.skyStopY[col] = stopY
	return stopY
}

func (v *lightVolume) relaxBlockChange(x, y, z int) {
	v.relaxBlockChangeChannels(x, y, z, true, true)
}

func (v *lightVolume) relaxBlockChangeChannels(x, y, z int, relaxBlock, relaxSky bool) {
	v.ensureRelaxScratch()
	v.skyChangedSecs = [9]uint32{}
	v.blockChangedSecs = [9]uint32{}

	if relaxBlock {
		var blockSeedsBuf [7]int
		blockSeeds := blockSeedsBuf[:0]
		if v.inside(x, y, z) {
			idx := v.indexLocal(x, y, z)
			blockSeeds = append(blockSeeds, idx)
			for _, delta := range lightDirections {
				if v.inside(x+delta.x, y+delta.y, z+delta.z) {
					blockSeeds = append(blockSeeds, v.indexLocal(x+delta.x, y+delta.y, z+delta.z))
				}
			}
		}
		v.relax(v.block, false, blockSeeds)
	}
	if !relaxSky || v.noSky {
		return
	}

	v.resetSkyStopCache()
	var skySeedsBuf [WorldHeight * 5]int
	skySeeds := skySeedsBuf[:0]
	strideY := v.depth * v.width
	strideZ := v.width
	colBase := z*strideZ + x
	hasLeft := x > 0
	hasRight := x+1 < v.width
	hasNorth := z > 0
	hasSouth := z+1 < v.depth
	for sy := v.minY; sy < v.maxY; sy++ {
		idx := (sy-MinY)*strideY + colBase
		skySeeds = append(skySeeds, idx)
		if hasLeft {
			skySeeds = append(skySeeds, idx-1)
		}
		if hasRight {
			skySeeds = append(skySeeds, idx+1)
		}
		if hasNorth {
			skySeeds = append(skySeeds, idx-strideZ)
		}
		if hasSouth {
			skySeeds = append(skySeeds, idx+strideZ)
		}
	}
	v.relax(v.sky, true, skySeeds)
}

func (v *lightVolume) relax(levels []byte, isSky bool, seeds []int) {
	queued := v.queued
	queue := v.queue[:0]
	for _, idx := range seeds {
		if idx >= 0 && idx < len(levels) && !queued[idx] {
			queued[idx] = true
			queue = append(queue, idx)
		}
	}
	width := v.width
	depth := v.depth
	minY := v.minY
	maxY := v.maxY
	strideZ := width
	strideY := depth * width
	is3x3 := width == 48 && depth == 48
	minWritten := len(levels)
	maxWritten := -1
	var changedSecs *[9]uint32
	if is3x3 {
		if isSky {
			changedSecs = &v.skyChangedSecs
		} else {
			changedSecs = &v.blockChangedSecs
		}
	}

	for head := 0; head < len(queue); head++ {
		idx := queue[head]
		queued[idx] = false
		var x, y, z int
		if is3x3 {
			x = idx % 48
			row := idx / 48
			z = row % 48
			y = row/48 + MinY
		} else {
			x = idx % width
			row := idx / width
			z = row % depth
			y = row/depth + MinY
		}
		desired := v.desiredLightAt(levels, isSky, idx, x, y, z)
		if desired == levels[idx] {
			continue
		}
		levels[idx] = desired
		if idx < minWritten {
			minWritten = idx
		}
		if idx > maxWritten {
			maxWritten = idx
		}
		if changedSecs != nil {
			slot := (z>>4)*3 + (x >> 4)
			changedSecs[slot] |= uint32(1) << uint((y-MinY)>>4)
		}
		if y > minY {
			nidx := idx - strideY
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
		if y+1 < maxY {
			nidx := idx + strideY
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
		if z > 0 {
			nidx := idx - strideZ
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
		if z+1 < depth {
			nidx := idx + strideZ
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
		if x > 0 {
			nidx := idx - 1
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
		if x+1 < width {
			nidx := idx + 1
			if !queued[nidx] {
				queued[nidx] = true
				queue = append(queue, nidx)
			}
		}
	}
	v.queue = queue
	if maxWritten >= minWritten {
		if isSky {
			v.markSkyDirty(minWritten, maxWritten+1)
		} else {
			v.markBlockDirty(minWritten, maxWritten+1)
		}
	}
}

func (v *lightVolume) desiredLightAt(levels []byte, isSky bool, idx, x, y, z int) byte {
	blocks := v.blocks
	state := blocks[idx]
	var desired byte
	if isSky {
		if y >= v.colSkyStopY(x, z) {
			return 15
		}
	} else {
		desired = lightEmission(state)
		if desired >= 14 {
			return desired
		}
	}
	attenuation := lightOpacity(state)
	if attenuation < 1 {
		attenuation = 1
	}
	if attenuation >= 15 {
		return desired
	}
	stateShapeAware := isLightShapeAware(state)
	strideZ := v.width
	strideY := v.depth * v.width

	// dir 0: (0, -1, 0), opposite = 1
	if y > v.minY {
		nidx := idx - strideY
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 1) {
					desired = cand
				}
			}
		}
	}
	// dir 1: (0, +1, 0), opposite = 0
	if y+1 < v.maxY {
		nidx := idx + strideY
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 0) {
					desired = cand
				}
			}
		}
	}
	// dir 2: (0, 0, -1), opposite = 3
	if z > 0 {
		nidx := idx - strideZ
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 3) {
					desired = cand
				}
			}
		}
	}
	// dir 3: (0, 0, +1), opposite = 2
	if z+1 < v.depth {
		nidx := idx + strideZ
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 2) {
					desired = cand
				}
			}
		}
	}
	// dir 4: (-1, 0, 0), opposite = 5
	if x > 0 {
		nidx := idx - 1
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 5) {
					desired = cand
				}
			}
		}
	}
	// dir 5: (+1, 0, 0), opposite = 4
	if x+1 < v.width {
		nidx := idx + 1
		if neighbor := levels[nidx]; neighbor > attenuation {
			if cand := neighbor - attenuation; cand > desired {
				nstate := blocks[nidx]
				if (!stateShapeAware && !isLightShapeAware(nstate)) || !lightShapeOccludes(nstate, state, 4) {
					desired = cand
				}
			}
		}
	}
	return desired
}

func (c *Chunk) getLight(block bool, x, y, z int) byte {
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return 0
	}
	layers := &c.skyLight
	if block {
		layers = &c.blockLight
	}
	section := layers[si]
	if section == nil {
		return 0
	}
	idx := blockIndex(x, y, z)
	b := section[idx>>1]
	if idx&1 == 0 {
		return b & 0x0f
	}
	return b >> 4
}

func (c *Chunk) setLight(block bool, x, y, z int, value byte) bool {
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return false
	}
	layers := &c.skyLight
	if block {
		layers = &c.blockLight
	}
	section := layers[si]
	if section == nil {
		if value == 0 {
			return false
		}
		section = new([2048]byte)
		layers[si] = section
	}
	idx := blockIndex(x, y, z)
	old := section[idx>>1]
	if idx&1 == 0 {
		section[idx>>1] = old&0xf0 | value&0x0f
	} else {
		section[idx>>1] = old&0x0f | value<<4
	}
	return old != section[idx>>1]
}

// LightAt returns the stored sky and block light at a local block coordinate.
func (c *Chunk) LightAt(x, y, z int) (sky, block byte, ready bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.getLight(false, x, y, z), c.getLight(true, x, y, z), c.lightReady
}

func (c *Chunk) installLight(v *lightVolume) bool {
	return c.installLightMasked(v, ^uint32(0), ^uint32(0), true)
}

// installLightMasked packs sections selected by skyMask/blockMask from v into c.
// When fullSync is true, sections outside [startSec, endSec) are cleared and all
// in-bounds sections are synchronized against v; when fullSync is false (used
// after incremental relax on a lightReady chunk), only the masked sections are
// re-packed.
func (c *Chunk) installLightMasked(v *lightVolume, skyMask, blockMask uint32, fullSync bool) bool {
	changed := !c.lightReady
	baseX := int(c.X)*16 - v.minX
	baseZ := int(c.Z)*16 - v.minZ
	strideY := v.depth * v.width
	strideZ := v.width
	startSec, endSec := c.sectionBounds()

	if fullSync {
		for si := 0; si < startSec; si++ {
			if c.skyLight[si] != nil {
				c.skyLight[si] = nil
				changed = true
			}
			if c.blockLight[si] != nil {
				c.blockLight[si] = nil
				changed = true
			}
		}
		for si := endSec; si < SectionCount; si++ {
			if c.skyLight[si] != nil {
				c.skyLight[si] = nil
				changed = true
			}
			if c.blockLight[si] != nil {
				c.blockLight[si] = nil
				changed = true
			}
		}
	}

	var buf [2048]byte
	for si := startSec; si < endSec; si++ {
		bit := uint32(1) << uint(si)
		yBase := si << 4
		secStart := yBase * strideY
		secEnd := (yBase + 16) * strideY

		if skyMask&bit != 0 {
			if v.noSky {
				if c.skyLight[si] != nil {
					c.skyLight[si] = nil
					changed = true
				}
			} else if MinY+yBase >= v.skyAll15FromY {
				if c.skyLight[si] == nil || *c.skyLight[si] != fullLightSection {
					sec := new([2048]byte)
					*sec = fullLightSection
					c.skyLight[si] = sec
					changed = true
				}
			} else if secEnd <= v.skyDirtyStart || secStart >= v.skyDirtyEnd {
				if c.skyLight[si] != nil {
					c.skyLight[si] = nil
					changed = true
				}
			} else {
				var anyNonZero byte
				for ly := 0; ly < 16; ly++ {
					yOff := (yBase + ly) * strideY
					secYOff := ly << 7
					for z := 0; z < 16; z++ {
						src := v.sky[yOff+(baseZ+z)*strideZ+baseX:]
						dst := buf[secYOff|(z<<3):]
						for x := 0; x < 8; x++ {
							b := (src[x*2] & 0x0f) | (src[x*2+1] << 4)
							dst[x] = b
							anyNonZero |= b
						}
					}
				}
				if anyNonZero == 0 {
					if c.skyLight[si] != nil {
						c.skyLight[si] = nil
						changed = true
					}
				} else if c.skyLight[si] == nil || *c.skyLight[si] != buf {
					sec := new([2048]byte)
					*sec = buf
					c.skyLight[si] = sec
					changed = true
				}
			}
		}

		if blockMask&bit != 0 {
			if secEnd <= v.blockDirtyStart || secStart >= v.blockDirtyEnd {
				if c.blockLight[si] != nil {
					c.blockLight[si] = nil
					changed = true
				}
			} else {
				var anyNonZero byte
				for ly := 0; ly < 16; ly++ {
					yOff := (yBase + ly) * strideY
					secYOff := ly << 7
					for z := 0; z < 16; z++ {
						src := v.block[yOff+(baseZ+z)*strideZ+baseX:]
						dst := buf[secYOff|(z<<3):]
						for x := 0; x < 8; x++ {
							b := (src[x*2] & 0x0f) | (src[x*2+1] << 4)
							dst[x] = b
							anyNonZero |= b
						}
					}
				}
				if anyNonZero == 0 {
					if c.blockLight[si] != nil {
						c.blockLight[si] = nil
						changed = true
					}
				} else if c.blockLight[si] == nil || *c.blockLight[si] != buf {
					sec := new([2048]byte)
					*sec = buf
					c.blockLight[si] = sec
					changed = true
				}
			}
		}
	}

	c.lightReady = true
	c.lightValidated = true
	return changed
}

func installNibble(layers *[SectionCount]*[2048]byte, x, y, z int, value byte) {
	if value == 0 {
		return
	}
	si := (y - MinY) >> 4
	if layers[si] == nil {
		layers[si] = new([2048]byte)
	}
	idx := blockIndex(x, y, z)
	if idx&1 == 0 {
		layers[si][idx>>1] |= value
	} else {
		layers[si][idx>>1] |= value << 4
	}
}

func lightLayersEqual(a, b [SectionCount]*[2048]byte) bool {
	for i := 0; i < SectionCount; i++ {
		if a[i] == nil || b[i] == nil {
			if a[i] != nil || b[i] != nil {
				return false
			}
			continue
		}
		if *a[i] != *b[i] {
			return false
		}
	}
	return true
}

func (c *Chunk) writeLight(w *protocol.Writer) {
	sky, block, highest := c.skyLight, c.blockLight, c.highestFilledSection()
	if !c.lightReady {
		chunks := map[[2]int32]*Chunk{{c.X, c.Z}: c}
		v := newLightVolume(int(c.X), int(c.Z), 1, 1, chunks)
		v.calculate()
		standalone := &Chunk{
			X:            c.X,
			Z:            c.Z,
			customBounds: c.customBounds,
			dimMinY:      c.dimMinY,
			dimHeight:    c.dimHeight,
			noSkylight:   c.noSkylight,
		}
		standalone.installLight(v)
		sky, block = standalone.skyLight, standalone.blockLight
	}
	maxLightSection := highest + 2
	if maxLightSection < 0 {
		maxLightSection = 0
	}
	startSec, endSec := c.sectionBounds()
	writeLightLayersForBounds(w, sky, block, startSec, endSec, maxLightSection, c.noSkylight)
}

func (c *Chunk) highestFilledSection() int {
	startSec, endSec := c.sectionBounds()
	for si := endSec - 1; si >= startSec; si-- {
		if c.sections[si] == nil {
			continue
		}
		for _, state := range c.sections[si] {
			if state != StateAir {
				return si - startSec
			}
		}
	}
	return -1
}

func writeLightLayers(w *protocol.Writer, sky, block [SectionCount]*[2048]byte, maxLightSection int) {
	writeLightLayersForBounds(w, sky, block, 0, SectionCount, maxLightSection, false)
}

func writeLightLayersForBounds(w *protocol.Writer, sky, block [SectionCount]*[2048]byte, startSec, endSec, maxLightSection int, noSkylight bool) {
	numWorldSecs := endSec - startSec
	totalLightSecs := numWorldSecs + 2
	if totalLightSecs > lightSections {
		totalLightSecs = lightSections
	}
	if maxLightSection >= totalLightSecs {
		maxLightSection = totalLightSecs - 1
	}
	var skySections [lightSections]*[2048]byte
	var blockSections [lightSections]*[2048]byte
	for i := 0; i < numWorldSecs && i+1 <= maxLightSection; i++ {
		if !noSkylight {
			skySections[i+1] = sky[startSec+i]
		}
		blockSections[i+1] = block[startSec+i]
	}
	if !noSkylight && maxLightSection == totalLightSecs-1 {
		skySections[maxLightSection] = &fullLightSection
	}

	var skyMask, blockMask, emptySkyMask, emptyBlockMask uint64
	for i := 0; i <= maxLightSection; i++ {
		if skySections[i] == nil {
			emptySkyMask |= 1 << i
		} else {
			skyMask |= 1 << i
		}
		if blockSections[i] == nil {
			emptyBlockMask |= 1 << i
		} else {
			blockMask |= 1 << i
		}
	}
	writeBitSet(w, []uint64{skyMask})
	writeBitSet(w, []uint64{blockMask})
	writeBitSet(w, []uint64{emptySkyMask})
	writeBitSet(w, []uint64{emptyBlockMask})
	writeLightArrays(w, skySections[:totalLightSecs])
	writeLightArrays(w, blockSections[:totalLightSecs])
}

func writeLightArrays(w *protocol.Writer, sections []*[2048]byte) {
	count := 0
	for _, section := range sections {
		if section != nil {
			count++
		}
	}
	w.VarInt(int32(count))
	for _, section := range sections {
		if section != nil {
			w.VarInt(2048)
			w.Raw(section[:])
		}
	}
}

// EncodeLightUpdate serializes a standalone light_update packet body from a
// consistent chunk snapshot.
func (c *Chunk) EncodeLightUpdate() []byte {
	snapshot, _ := c.snapshot()
	w := protocol.NewWriter(8192)
	w.VarInt(snapshot.X)
	w.VarInt(snapshot.Z)
	sky, block := snapshot.skyLight, snapshot.blockLight
	if !snapshot.lightReady {
		chunks := map[[2]int32]*Chunk{{snapshot.X, snapshot.Z}: snapshot}
		volume := newLightVolume(int(snapshot.X), int(snapshot.Z), 1, 1, chunks)
		volume.calculate()
		standalone := &Chunk{
			X:            snapshot.X,
			Z:            snapshot.Z,
			customBounds: snapshot.customBounds,
			dimMinY:      snapshot.dimMinY,
			dimHeight:    snapshot.dimHeight,
			noSkylight:   snapshot.noSkylight,
		}
		standalone.installLight(volume)
		sky, block = standalone.skyLight, standalone.blockLight
	}
	startSec, endSec := snapshot.sectionBounds()
	writeLightLayersForBounds(w, sky, block, startSec, endSec, (endSec-startSec)+1, snapshot.noSkylight)
	return w.Bytes()
}

func allSectionsMask() []uint64 {
	return []uint64{(uint64(1) << lightSections) - 1}
}

func writeBitSet(w *protocol.Writer, longs []uint64) {
	for len(longs) > 0 && longs[len(longs)-1] == 0 {
		longs = longs[:len(longs)-1]
	}
	w.VarInt(int32(len(longs)))
	for _, value := range longs {
		w.Int64(int64(value))
	}
}
