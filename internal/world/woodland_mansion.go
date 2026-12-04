package world

import (
	"strconv"
	"strings"

	"regionio/internal/worldgen"
)

// woodland_mansion.go ports WoodlandMansionStructure and WoodlandMansionPieces
// core types, floorplan grid layout, template mirroring, start builder, and
// chunk placement from vanilla 26.1.2 bytecode.

// ============================================================================
// 2. WOODLAND MANSION (WoodlandMansionStructure & WoodlandMansionPieces)
// ============================================================================

// WoodlandMansionPiece represents one NBT template piece in a WoodlandMansionStart.
type WoodlandMansionPiece struct {
	Template string
	Pos      [3]int
	Rotation int
	Mirror   string
	Box      msBox
}

// WoodlandMansionStart holds all template pieces of a Woodland Mansion.
type WoodlandMansionStart struct {
	ChunkX   int32
	ChunkZ   int32
	Rotation int
	StartPos [3]int
	Box      msBox
	Pieces   []*WoodlandMansionPiece
}

func mansionDirFrom2DData(v int) string {
	switch v & 3 {
	case 0:
		return "south"
	case 1:
		return "west"
	case 2:
		return "north"
	default:
		return "east"
	}
}

var mansionHorizontalDirs = [4]string{"north", "east", "south", "west"}

// mansionSimpleGrid ports WoodlandMansionPieces$SimpleGrid.
type mansionSimpleGrid struct {
	grid           [][]int
	width          int
	height         int
	valueIfOutside int
}

func newMansionSimpleGrid(width, height, valueIfOutside int) *mansionSimpleGrid {
	g := make([][]int, width)
	for x := 0; x < width; x++ {
		g[x] = make([]int, height)
	}
	return &mansionSimpleGrid{
		grid:           g,
		width:          width,
		height:         height,
		valueIfOutside: valueIfOutside,
	}
}

func (g *mansionSimpleGrid) set(x, y, val int) {
	if x >= 0 && x < g.width && y >= 0 && y < g.height {
		g.grid[x][y] = val
	}
}

func (g *mansionSimpleGrid) setRange(x0, y0, x1, y1, val int) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			g.set(x, y, val)
		}
	}
}

func (g *mansionSimpleGrid) get(x, y int) int {
	if x >= 0 && x < g.width && y >= 0 && y < g.height {
		return g.grid[x][y]
	}
	return g.valueIfOutside
}

func (g *mansionSimpleGrid) setif(x, y, ifVal, val int) {
	if g.get(x, y) == ifVal {
		g.set(x, y, val)
	}
}

func (g *mansionSimpleGrid) edgesTo(x, y, val int) bool {
	return g.get(x-1, y) == val || g.get(x+1, y) == val || g.get(x, y+1) == val || g.get(x, y-1) == val
}

const (
	mansionGridDefaultSize = 11
	mansionClear           = 0
	mansionCorridor        = 1
	mansionRoom            = 2
	mansionStartRoom       = 3
	mansionTestRoom        = 4
	mansionBlocked         = 5

	mansionRoom1x1 = 65536  // 0x10000
	mansionRoom1x2 = 131072 // 0x20000
	mansionRoom2x2 = 262144 // 0x40000

	mansionRoomOriginFlag   = 1048576 // 0x100000
	mansionRoomDoorFlag     = 2097152 // 0x200000
	mansionRoomStairsFlag   = 4194304 // 0x400000
	mansionRoomCorridorFlag = 8388608 // 0x800000

	mansionRoomTypeMask = 983040 // 0xF0000
	mansionRoomIDMask   = 65535  // 0xFFFF
)

// mansionGrid ports WoodlandMansionPieces$MansionGrid.
type mansionGrid struct {
	random         worldgen.RandomSource
	baseGrid       *mansionSimpleGrid
	thirdFloorGrid *mansionSimpleGrid
	floorRooms     [3]*mansionSimpleGrid
	entranceX      int
	entranceY      int
}

func newMansionGrid(random worldgen.RandomSource) *mansionGrid {
	mg := &mansionGrid{
		random:    random,
		entranceX: 7,
		entranceY: 4,
	}
	mg.baseGrid = newMansionSimpleGrid(mansionGridDefaultSize, mansionGridDefaultSize, mansionBlocked)
	mg.baseGrid.setRange(mg.entranceX, mg.entranceY, mg.entranceX+1, mg.entranceY+1, mansionStartRoom)
	mg.baseGrid.setRange(mg.entranceX-1, mg.entranceY, mg.entranceX-1, mg.entranceY+1, mansionRoom)
	mg.baseGrid.setRange(mg.entranceX+2, mg.entranceY-2, mg.entranceX+3, mg.entranceY+3, mansionBlocked)
	mg.baseGrid.setRange(mg.entranceX+1, mg.entranceY-2, mg.entranceX+1, mg.entranceY-1, mansionCorridor)
	mg.baseGrid.setRange(mg.entranceX+1, mg.entranceY+2, mg.entranceX+1, mg.entranceY+3, mansionCorridor)
	mg.baseGrid.set(mg.entranceX-1, mg.entranceY-1, mansionCorridor)
	mg.baseGrid.set(mg.entranceX-1, mg.entranceY+2, mansionCorridor)
	mg.baseGrid.setRange(0, 0, 11, 1, mansionBlocked)
	mg.baseGrid.setRange(0, 9, 11, 11, mansionBlocked)

	mg.recursiveCorridor(mg.baseGrid, mg.entranceX, mg.entranceY-2, "west", 6)
	mg.recursiveCorridor(mg.baseGrid, mg.entranceX, mg.entranceY+3, "west", 6)
	mg.recursiveCorridor(mg.baseGrid, mg.entranceX-2, mg.entranceY-1, "west", 3)
	mg.recursiveCorridor(mg.baseGrid, mg.entranceX-2, mg.entranceY+2, "west", 3)

	for mg.cleanEdges(mg.baseGrid) {
	}

	mg.floorRooms[0] = newMansionSimpleGrid(mansionGridDefaultSize, mansionGridDefaultSize, mansionBlocked)
	mg.floorRooms[1] = newMansionSimpleGrid(mansionGridDefaultSize, mansionGridDefaultSize, mansionBlocked)
	mg.floorRooms[2] = newMansionSimpleGrid(mansionGridDefaultSize, mansionGridDefaultSize, mansionBlocked)

	mg.identifyRooms(mg.baseGrid, mg.floorRooms[0])
	mg.identifyRooms(mg.baseGrid, mg.floorRooms[1])

	mg.floorRooms[0].setRange(mg.entranceX+1, mg.entranceY, mg.entranceX+1, mg.entranceY+1, mansionRoomCorridorFlag)
	mg.floorRooms[1].setRange(mg.entranceX+1, mg.entranceY, mg.entranceX+1, mg.entranceY+1, mansionRoomCorridorFlag)

	mg.thirdFloorGrid = newMansionSimpleGrid(mg.baseGrid.width, mg.baseGrid.height, mansionBlocked)
	mg.setupThirdFloor()
	mg.identifyRooms(mg.thirdFloorGrid, mg.floorRooms[2])
	return mg
}

func mansionIsHouse(grid *mansionSimpleGrid, x, y int) bool {
	v := grid.get(x, y)
	return v == mansionCorridor || v == mansionRoom || v == mansionStartRoom || v == mansionTestRoom
}

func (mg *mansionGrid) isRoomID(grid *mansionSimpleGrid, x, y, floor, roomID int) bool {
	return (mg.floorRooms[floor].get(x, y) & mansionRoomIDMask) == roomID
}

func (mg *mansionGrid) get1x2RoomDirection(grid *mansionSimpleGrid, x, y, floor, roomID int) string {
	for _, dir := range mansionHorizontalDirs {
		step := jigsawDirStep(dir)
		if mg.isRoomID(grid, x+step[0], y+step[2], floor, roomID) {
			return dir
		}
	}
	return ""
}

func (mg *mansionGrid) recursiveCorridor(grid *mansionSimpleGrid, x, y int, heading string, depth int) {
	if depth <= 0 {
		return
	}
	grid.set(x, y, mansionCorridor)
	hStep := jigsawDirStep(heading)
	grid.setif(x+hStep[0], y+hStep[2], mansionClear, mansionCorridor)

	for attempts := 0; attempts < 8; attempts++ {
		nextDir := mansionDirFrom2DData(int(mg.random.NextIntN(4)))
		if nextDir == jigsawOppositeDir(heading) {
			continue
		}
		if nextDir == "east" && mg.random.NextBoolean() {
			continue
		}
		nx := x + hStep[0]
		ny := y + hStep[2]
		nStep := jigsawDirStep(nextDir)
		if grid.get(nx+nStep[0], ny+nStep[2]) == 0 && grid.get(nx+nStep[0]*2, ny+nStep[2]*2) == 0 {
			mg.recursiveCorridor(grid, x+hStep[0]+nStep[0], y+hStep[2]+nStep[2], nextDir, depth-1)
			break
		}
	}

	cw := rotateJigsawDirection(heading, 1)
	ccw := rotateJigsawDirection(heading, 3)
	cwStep := jigsawDirStep(cw)
	ccwStep := jigsawDirStep(ccw)

	grid.setif(x+cwStep[0], y+cwStep[2], mansionClear, mansionRoom)
	grid.setif(x+ccwStep[0], y+ccwStep[2], mansionClear, mansionRoom)
	grid.setif(x+hStep[0]+cwStep[0], y+hStep[2]+cwStep[2], mansionClear, mansionRoom)
	grid.setif(x+hStep[0]+ccwStep[0], y+hStep[2]+ccwStep[2], mansionClear, mansionRoom)
	grid.setif(x+hStep[0]*2, y+hStep[2]*2, mansionClear, mansionRoom)
	grid.setif(x+cwStep[0]*2, y+cwStep[2]*2, mansionClear, mansionRoom)
	grid.setif(x+ccwStep[0]*2, y+ccwStep[2]*2, mansionClear, mansionRoom)
}

func (mg *mansionGrid) cleanEdges(grid *mansionSimpleGrid) bool {
	touched := false
	for y := 0; y < grid.height; y++ {
		for x := 0; x < grid.width; x++ {
			if grid.get(x, y) == mansionClear {
				directNeighbors := 0
				if mansionIsHouse(grid, x+1, y) {
					directNeighbors++
				}
				if mansionIsHouse(grid, x-1, y) {
					directNeighbors++
				}
				if mansionIsHouse(grid, x, y+1) {
					directNeighbors++
				}
				if mansionIsHouse(grid, x, y-1) {
					directNeighbors++
				}
				if directNeighbors >= 3 {
					grid.set(x, y, mansionRoom)
					touched = true
				} else if directNeighbors == 2 {
					diagNeighbors := 0
					if mansionIsHouse(grid, x+1, y+1) {
						diagNeighbors++
					}
					if mansionIsHouse(grid, x-1, y+1) {
						diagNeighbors++
					}
					if mansionIsHouse(grid, x+1, y-1) {
						diagNeighbors++
					}
					if mansionIsHouse(grid, x-1, y-1) {
						diagNeighbors++
					}
					if diagNeighbors <= 1 {
						grid.set(x, y, mansionRoom)
						touched = true
					}
				}
			}
		}
	}
	return touched
}

func (mg *mansionGrid) setupThirdFloor() {
	var potentialRooms [][2]int
	floor := mg.floorRooms[1]
	for y := 0; y < mg.thirdFloorGrid.height; y++ {
		for x := 0; x < mg.thirdFloorGrid.width; x++ {
			roomData := floor.get(x, y)
			roomType := roomData & mansionRoomTypeMask
			if roomType == mansionRoom1x2 && (roomData&mansionRoomDoorFlag) == mansionRoomDoorFlag {
				potentialRooms = append(potentialRooms, [2]int{x, y})
			}
		}
	}
	if len(potentialRooms) == 0 {
		mg.thirdFloorGrid.setRange(0, 0, mg.thirdFloorGrid.width, mg.thirdFloorGrid.height, mansionBlocked)
		return
	}
	upRoom := potentialRooms[int(mg.random.NextIntN(int32(len(potentialRooms))))]
	ux, uy := upRoom[0], upRoom[1]
	origVal := floor.get(ux, uy)
	floor.set(ux, uy, origVal|mansionRoomStairsFlag)
	roomDir := mg.get1x2RoomDirection(mg.baseGrid, ux, uy, 1, origVal&mansionRoomIDMask)
	rStep := jigsawDirStep(roomDir)
	roomEndX := ux + rStep[0]
	roomEndY := uy + rStep[2]

	for y := 0; y < mg.thirdFloorGrid.height; y++ {
		for x := 0; x < mg.thirdFloorGrid.width; x++ {
			if !mansionIsHouse(mg.baseGrid, x, y) {
				mg.thirdFloorGrid.set(x, y, mansionBlocked)
			} else if x == ux && y == uy {
				mg.thirdFloorGrid.set(x, y, mansionStartRoom)
			} else if x == roomEndX && y == roomEndY {
				mg.thirdFloorGrid.set(x, y, mansionStartRoom)
				mg.floorRooms[2].set(x, y, mansionRoomCorridorFlag)
			}
		}
	}

	var potentialCorridors []string
	for _, dir := range mansionHorizontalDirs {
		step := jigsawDirStep(dir)
		if mg.thirdFloorGrid.get(roomEndX+step[0], roomEndY+step[2]) == mansionClear {
			potentialCorridors = append(potentialCorridors, dir)
		}
	}
	if len(potentialCorridors) == 0 {
		mg.thirdFloorGrid.setRange(0, 0, mg.thirdFloorGrid.width, mg.thirdFloorGrid.height, mansionBlocked)
		floor.set(ux, uy, origVal)
		return
	}
	corridorDir := potentialCorridors[int(mg.random.NextIntN(int32(len(potentialCorridors))))]
	cStep := jigsawDirStep(corridorDir)
	mg.recursiveCorridor(mg.thirdFloorGrid, roomEndX+cStep[0], roomEndY+cStep[2], corridorDir, 4)
	for mg.cleanEdges(mg.thirdFloorGrid) {
	}
}

func (mg *mansionGrid) identifyRooms(fromGrid, roomGrid *mansionSimpleGrid) {
	var candidates [][2]int
	for y := 0; y < fromGrid.height; y++ {
		for x := 0; x < fromGrid.width; x++ {
			if fromGrid.get(x, y) == mansionRoom {
				candidates = append(candidates, [2]int{x, y})
			}
		}
	}
	jigsawShuffleSlice(candidates, mg.random)

	roomID := 10
	for _, pos := range candidates {
		x, y := pos[0], pos[1]
		if roomGrid.get(x, y) == 0 {
			x0, x1 := x, x
			y0, y1 := y, y
			roomType := mansionRoom1x1
			if roomGrid.get(x+1, y) == 0 && roomGrid.get(x, y+1) == 0 && roomGrid.get(x+1, y+1) == 0 &&
				fromGrid.get(x+1, y) == mansionRoom && fromGrid.get(x, y+1) == mansionRoom && fromGrid.get(x+1, y+1) == mansionRoom {
				x1++
				y1++
				roomType = mansionRoom2x2
			} else if roomGrid.get(x-1, y) == 0 && roomGrid.get(x, y+1) == 0 && roomGrid.get(x-1, y+1) == 0 &&
				fromGrid.get(x-1, y) == mansionRoom && fromGrid.get(x, y+1) == mansionRoom && fromGrid.get(x-1, y+1) == mansionRoom {
				x0--
				y1++
				roomType = mansionRoom2x2
			} else if roomGrid.get(x-1, y) == 0 && roomGrid.get(x, y-1) == 0 && roomGrid.get(x-1, y-1) == 0 &&
				fromGrid.get(x-1, y) == mansionRoom && fromGrid.get(x, y-1) == mansionRoom && fromGrid.get(x-1, y-1) == mansionRoom {
				x0--
				y0--
				roomType = mansionRoom2x2
			} else if roomGrid.get(x+1, y) == 0 && fromGrid.get(x+1, y) == mansionRoom {
				x1++
				roomType = mansionRoom1x2
			} else if roomGrid.get(x, y+1) == 0 && fromGrid.get(x, y+1) == mansionRoom {
				y1++
				roomType = mansionRoom1x2
			} else if roomGrid.get(x-1, y) == 0 && fromGrid.get(x-1, y) == mansionRoom {
				x0--
				roomType = mansionRoom1x2
			} else if roomGrid.get(x, y-1) == 0 && fromGrid.get(x, y-1) == mansionRoom {
				y0--
				roomType = mansionRoom1x2
			}

			doorX := x1
			if mg.random.NextBoolean() {
				doorX = x0
			}
			doorY := y1
			if mg.random.NextBoolean() {
				doorY = y0
			}
			doorFlag := mansionRoomDoorFlag
			if !fromGrid.edgesTo(doorX, doorY, mansionCorridor) {
				if doorX == x0 {
					doorX = x1
				} else {
					doorX = x0
				}
				if doorY == y0 {
					doorY = y1
				} else {
					doorY = y0
				}
				if !fromGrid.edgesTo(doorX, doorY, mansionCorridor) {
					if doorY == y0 {
						doorY = y1
					} else {
						doorY = y0
					}
					if !fromGrid.edgesTo(doorX, doorY, mansionCorridor) {
						if doorX == x0 {
							doorX = x1
						} else {
							doorX = x0
						}
						if doorY == y0 {
							doorY = y1
						} else {
							doorY = y0
						}
						if !fromGrid.edgesTo(doorX, doorY, mansionCorridor) {
							doorFlag = 0
							doorX = x0
							doorY = y0
						}
					}
				}
			}

			for ry := y0; ry <= y1; ry++ {
				for rx := x0; rx <= x1; rx++ {
					if rx == doorX && ry == doorY {
						roomGrid.set(rx, ry, mansionRoomOriginFlag|doorFlag|roomType|roomID)
					} else {
						roomGrid.set(rx, ry, roomType|roomID)
					}
				}
			}
			roomID++
		}
	}
}

// mirrorTemplateState applies BlockState.mirror(Mirror) before Rotation is applied.
func mirrorTemplateState(state uint16, mirror string) uint16 {
	if mirror == "" || mirror == "none" {
		return state
	}
	entry, ok := stateByID(state)
	if !ok || len(entry.Properties) == 0 {
		return state
	}
	props := make(map[string]string, len(entry.Properties))
	for k, v := range entry.Properties {
		props[k] = v
	}
	changed := false

	if shape, hasShape := props["shape"]; hasShape {
		if facing, hasFacing := props["facing"]; hasFacing {
			// StairBlock.mirror
			if mirror == "left_right" && (facing == "north" || facing == "south") {
				if facing == "north" {
					props["facing"] = "south"
				} else {
					props["facing"] = "north"
				}
				switch shape {
				case "inner_left":
					props["shape"] = "inner_right"
				case "inner_right":
					props["shape"] = "inner_left"
				case "outer_left":
					props["shape"] = "outer_right"
				case "outer_right":
					props["shape"] = "outer_left"
				}
				changed = true
			} else if mirror == "front_back" && (facing == "east" || facing == "west") {
				if facing == "east" {
					props["facing"] = "west"
				} else {
					props["facing"] = "east"
				}
				switch shape {
				case "outer_left":
					props["shape"] = "outer_right"
				case "outer_right":
					props["shape"] = "outer_left"
				}
				changed = true
			}
		}
	} else if facing, hasFacing := props["facing"]; hasFacing {
		if mirror == "front_back" && (facing == "east" || facing == "west") {
			if facing == "east" {
				props["facing"] = "west"
			} else {
				props["facing"] = "east"
			}
			changed = true
		} else if mirror == "left_right" && (facing == "north" || facing == "south") {
			if facing == "north" {
				props["facing"] = "south"
			} else {
				props["facing"] = "north"
			}
			changed = true
		}
		if hinge, hasHinge := props["hinge"]; hasHinge {
			if hinge == "left" {
				props["hinge"] = "right"
			} else if hinge == "right" {
				props["hinge"] = "left"
			}
			changed = true
		}
		if cType, hasType := props["type"]; hasType {
			if cType == "left" {
				props["type"] = "right"
				changed = true
			} else if cType == "right" {
				props["type"] = "left"
				changed = true
			}
		}
	}

	_, hasN := props["north"]
	_, hasE := props["east"]
	_, hasS := props["south"]
	_, hasW := props["west"]
	if hasN && hasE && hasS && hasW {
		if mirror == "left_right" {
			props["north"], props["south"] = props["south"], props["north"]
			changed = true
		} else if mirror == "front_back" {
			props["east"], props["west"] = props["west"], props["east"]
			changed = true
		}
	}

	if rotStr, hasRot := props["rotation"]; hasRot {
		if rotVal, err := strconv.Atoi(rotStr); err == nil {
			half := 8
			adj := rotVal
			if rotVal > half {
				adj = rotVal - 16
			}
			newRot := rotVal
			if mirror == "front_back" {
				newRot = (16 - adj) % 16
			} else if mirror == "left_right" {
				newRot = (half - adj + 16) % 16
			}
			if newRot != rotVal {
				props["rotation"] = strconv.Itoa(newRot)
				changed = true
			}
		}
	}

	if !changed {
		return state
	}
	if id, ok := nameToStateID(entry.Name, props); ok {
		return id
	}
	return state
}

func mansionLowestY(od *worldgen.OverworldDensity, seed int64, sx, sz int32, rotation int) [3]int {
	x := int(sx)*16 + 7
	z := int(sz)*16 + 7
	if od == nil {
		return [3]int{x, 64, z}
	}
	dx, dz := 5, 5
	switch rotation & 3 {
	case 1: // CLOCKWISE_90
		dx, dz = -5, 5
	case 2: // CLOCKWISE_180
		dx, dz = -5, -5
	case 3: // COUNTERCLOCKWISE_90
		dx, dz = 5, -5
	}
	corners := [4][2]int{
		{x, z},
		{x, z + dz},
		{x + dx, z},
		{x + dx, z + dz},
	}
	minY := 1 << 30
	for _, c := range corners {
		y := preCarveFirstOccupiedHeight(od, seed, c[0], c[1], false)
		if y < minY {
			minY = y
		}
	}
	return [3]int{x, minY, z}
}

// BuildWoodlandMansionStart constructs a WoodlandMansionStart at startPos for chunk (sx, sz)
// using the exact vanilla 26.1.2 WoodlandMansionPieces.generateMansion algorithm.
func BuildWoodlandMansionStart(seed int64, sx, sz int32, startPos [3]int) *WoodlandMansionStart {
	random := worldgen.NewLegacy(0)
	random.SetLargeFeatureSeed(seed, int(sx), int(sz))
	rotation := int(random.NextIntN(4))
	if startPos == ([3]int{}) {
		startPos = [3]int{int(sx)*16 + 7, 64, int(sz)*16 + 7}
	}

	grid := newMansionGrid(random)
	placer := &mansionPiecePlacer{random: random}
	var pieces []*WoodlandMansionPiece
	placer.createMansion(startPos, rotation, &pieces, grid)

	var totalBox msBox
	if len(pieces) > 0 {
		totalBox = pieces[0].Box
		for _, p := range pieces[1:] {
			totalBox = msEncapsulate(totalBox, p.Box)
		}
	}
	return &WoodlandMansionStart{
		ChunkX:   sx,
		ChunkZ:   sz,
		Rotation: rotation,
		StartPos: startPos,
		Box:      totalBox,
		Pieces:   pieces,
	}
}

// WoodlandMansionGenerationPoint checks if (sx, sz) is a valid WoodlandMansion start chunk.
func WoodlandMansionGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, sx, sz int32) (*WoodlandMansionStart, error) {
	if sets == nil {
		return nil, nil
	}
	set := sets.Sets["minecraft:woodland_mansions"]
	if set == nil || !set.IsStartChunk(seed, sx, sz) {
		return nil, nil
	}
	stub, ok := FindStructureSetStart(od, sets, "minecraft:woodland_mansions", seed, sx, sz)
	if !ok || stub == nil {
		return nil, nil
	}
	random := worldgen.NewLegacy(0)
	random.SetLargeFeatureSeed(seed, int(sx), int(sz))
	rotation := int(random.NextIntN(4))
	startPos := mansionLowestY(od, seed, sx, sz, rotation)
	if startPos[1] < 60 {
		return nil, nil
	}
	return BuildWoodlandMansionStart(seed, sx, sz, startPos), nil
}

func placeMansionPieceInChunk(region *decorationRegion, piece *WoodlandMansionPiece, chunkBox msBox, random worldgen.RandomSource) {
	tmpl, err := loadCachedJigsawTemplate(piece.Template)
	if err != nil || tmpl == nil {
		return
	}
	pal := selectJigsawPalette(tmpl, piece.Pos)
	if pal == nil {
		return
	}
	initStrongholdStates()

	type dataMarkerInfo struct {
		marker   string
		worldPos [3]int
	}
	var markers []dataMarkerInfo

	// Step 1: StructureTemplate.placeInWorld (BlockIgnoreProcessor.STRUCTURE_BLOCK skips structure_block).
	for _, orig := range pal.blocks {
		rel := worldgen.TransformBlockPos(orig.Pos, piece.Mirror, piece.Rotation, [3]int{0, 0, 0})
		worldPos := [3]int{piece.Pos[0] + rel[0], piece.Pos[1] + rel[1], piece.Pos[2] + rel[2]}
		if !msBoxContains(chunkBox, worldPos[0], worldPos[1], worldPos[2]) {
			continue
		}
		if orig.BlockName == "minecraft:structure_block" {
			if orig.Marker != "" {
				markers = append(markers, dataMarkerInfo{marker: orig.Marker, worldPos: worldPos})
			}
			continue
		}
		if orig.BlockName == "minecraft:structure_void" {
			continue
		}
		stateToPlace := rotateTemplateState(mirrorTemplateState(orig.State, piece.Mirror), piece.Rotation)
		var containerLootSeed int64
		if orig.IsRandomizableContainer {
			containerLootSeed = random.NextLong()
		}
		region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], stateToPlace)
		if orig.NBT != nil {
			if be, ok := extractTemplateBlockEntity(worldPos[0], worldPos[1], worldPos[2], orig.BlockName, orig.NBT, containerLootSeed); ok {
				region.addStructureBlockEntity(be)
			} else {
				region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
			}
		} else if be, ok := defaultBlockEntityForBlock(orig.BlockName, worldPos[0], worldPos[1], worldPos[2]); ok {
			region.addStructureBlockEntity(be)
		} else {
			region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
		}
	}

	// Step 2: TemplateStructurePiece.postProcess filterBlocks(Blocks.STRUCTURE_BLOCK) -> handleDataMarker.
	for _, m := range markers {
		worldPos := m.worldPos
		if strings.HasPrefix(m.marker, "Chest") {
			if st, ok := stateByID(region.getBlock(worldPos[0], worldPos[1], worldPos[2])); ok && st.Name == "minecraft:chest" {
				continue
			}
			facing := "north"
			switch m.marker {
			case "ChestWest":
				facing = rotateJigsawDirection("west", piece.Rotation)
			case "ChestEast":
				facing = rotateJigsawDirection("east", piece.Rotation)
			case "ChestSouth":
				facing = rotateJigsawDirection("south", piece.Rotation)
			case "ChestNorth":
				facing = rotateJigsawDirection("north", piece.Rotation)
			}
			chestState, ok := nameToStateID("minecraft:chest", map[string]string{
				"facing":      facing,
				"type":        "single",
				"waterlogged": "false",
			})
			if !ok {
				chestState, _ = nameToStateID("minecraft:chest", nil)
			}
			region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], chestState)
			lootSeed := random.NextLong()
			region.addStructureBlockEntity(StructureBlockEntity{
				ID:            "minecraft:chest",
				X:             worldPos[0],
				Y:             worldPos[1],
				Z:             worldPos[2],
				LootTable:     "minecraft:chests/woodland_mansion",
				LootTableSeed: lootSeed,
			})
		} else {
			switch m.marker {
			case "Mage":
				region.addStructureEntity(StructureEntity{
					ID:                  "minecraft:evoker",
					X:                   float64(worldPos[0]) + 0.5,
					Y:                   float64(worldPos[1]),
					Z:                   float64(worldPos[2]) + 0.5,
					BlockX:              worldPos[0],
					BlockY:              worldPos[1],
					BlockZ:              worldPos[2],
					PersistenceRequired: true,
				})
				region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], StateAir)
			case "Warrior":
				region.addStructureEntity(StructureEntity{
					ID:                  "minecraft:vindicator",
					X:                   float64(worldPos[0]) + 0.5,
					Y:                   float64(worldPos[1]),
					Z:                   float64(worldPos[2]) + 0.5,
					BlockX:              worldPos[0],
					BlockY:              worldPos[1],
					BlockZ:              worldPos[2],
					PersistenceRequired: true,
				})
				region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], StateAir)
			case "Group of Allays":
				for aIdx := 0; aIdx < 3; aIdx++ {
					region.addStructureEntity(StructureEntity{
						ID:                  "minecraft:allay",
						X:                   float64(worldPos[0]) + 0.5,
						Y:                   float64(worldPos[1]),
						Z:                   float64(worldPos[2]) + 0.5,
						BlockX:              worldPos[0] + aIdx,
						BlockY:              worldPos[1],
						BlockZ:              worldPos[2],
						PersistenceRequired: true,
					})
				}
				region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], StateAir)
			}
		}
	}
}

func afterPlaceWoodlandMansion(region *decorationRegion, st *WoodlandMansionStart, chunkBox msBox) {
	cobble, _ := nameToStateID("minecraft:cobblestone", nil)
	minY := st.Box.minY
	for x := chunkBox.minX; x <= chunkBox.maxX; x++ {
		for z := chunkBox.minZ; z <= chunkBox.maxZ; z++ {
			if x < st.Box.minX || x > st.Box.maxX || z < st.Box.minZ || z > st.Box.maxZ {
				continue
			}
			if isAirState(region.getBlock(x, minY, z)) {
				continue
			}
			insidePiece := false
			for _, p := range st.Pieces {
				if msBoxContains(p.Box, x, minY, z) {
					insidePiece = true
					break
				}
			}
			if !insidePiece {
				continue
			}
			for y := minY - 1; y > MinY+1; y-- {
				cur := region.getBlock(x, y, z)
				if isAirOrLiquidState(cur) {
					region.setBlockGlobal(x, y, z, cobble)
				} else {
					break
				}
			}
		}
	}
}

// PlaceWoodlandMansionsForChunk places all WoodlandMansion starts intersecting chunk (chunkX, chunkZ).
func PlaceWoodlandMansionsForChunk(region *decorationRegion, starts []*WoodlandMansionStart, seed int64, chunkX, chunkZ int32) {
	if len(starts) == 0 {
		return
	}
	stateByIDOnce.Do(buildStateTable)
	chunkBox := msChunkBox(chunkX, chunkZ)

	type startCandidate struct {
		start *WoodlandMansionStart
		key   int64
	}
	var candidates []startCandidate
	var set fastutilLongSet
	for _, st := range starts {
		if !msBoxesIntersect(st.Box, chunkBox) {
			continue
		}
		key := packChunkPos(st.ChunkX, st.ChunkZ)
		set.add(key)
		candidates = append(candidates, startCandidate{start: st, key: key})
	}
	if len(candidates) == 0 {
		return
	}

	random, decorationSeed := worldgen.DecorationRandom(seed, int(chunkX), int(chunkZ))
	random.SetFeatureSeed(decorationSeed, worldgen.StructureIndexInStep("minecraft:mansion"), 4)

	for _, key := range set.elements() {
		for _, cand := range candidates {
			if cand.key == key {
				for _, piece := range cand.start.Pieces {
					if msBoxesIntersect(piece.Box, chunkBox) {
						placeMansionPieceInChunk(region, piece, chunkBox, random)
					}
				}
				afterPlaceWoodlandMansion(region, cand.start, chunkBox)
				recordStructureStartInRegion(region, woodlandMansionStartRecord(cand.start))
				break
			}
		}
	}
}
