package world

import (
	"strconv"
	"strings"

	"regionio/internal/worldgen"
)

// woodland_mansion_rooms.go ports WoodlandMansionPieces room template
// collections and piece/shell/room placement from vanilla 26.1.2 bytecode.

func makeMansionPiece(tmplName string, pos [3]int, rotation int, mirror string) *WoodlandMansionPiece {
	if mirror == "" {
		mirror = "none"
	}
	rotation &= 3
	full := "woodland_mansion/" + strings.TrimPrefix(tmplName, "woodland_mansion/")
	size := [3]int{8, 8, 8}
	if tmpl, err := loadCachedJigsawTemplate(full); err == nil && tmpl != nil {
		size = tmpl.size
	}
	c0 := worldgen.TransformBlockPos([3]int{0, 0, 0}, mirror, rotation, [3]int{0, 0, 0})
	c1 := worldgen.TransformBlockPos([3]int{size[0] - 1, size[1] - 1, size[2] - 1}, mirror, rotation, [3]int{0, 0, 0})
	box := msBox{
		minX: pos[0] + min(c0[0], c1[0]),
		minY: pos[1] + min(c0[1], c1[1]),
		minZ: pos[2] + min(c0[2], c1[2]),
		maxX: pos[0] + max(c0[0], c1[0]),
		maxY: pos[1] + max(c0[1], c1[1]),
		maxZ: pos[2] + max(c0[2], c1[2]),
	}
	return &WoodlandMansionPiece{
		Template: full,
		Pos:      pos,
		Rotation: rotation,
		Mirror:   mirror,
		Box:      box,
	}
}

// mansionZeroPosWithTransform ports StructureTemplate.getZeroPositionWithTransform(BlockPos, Mirror, Rotation, int, int).
func mansionZeroPosWithTransform(pos [3]int, mirror string, rotation int, sizeX, sizeZ int) [3]int {
	sizeX--
	sizeZ--
	mirrorX := 0
	if mirror == "front_back" {
		mirrorX = sizeX
	}
	mirrorZ := 0
	if mirror == "left_right" {
		mirrorZ = sizeZ
	}
	switch rotation & 3 {
	case 0: // NONE
		return [3]int{pos[0] + mirrorX, pos[1], pos[2] + mirrorZ}
	case 1: // CLOCKWISE_90
		return [3]int{pos[0] + sizeZ - mirrorZ, pos[1], pos[2] + mirrorX}
	case 2: // CLOCKWISE_180
		return [3]int{pos[0] + sizeX - mirrorX, pos[1], pos[2] + sizeZ - mirrorZ}
	case 3: // COUNTERCLOCKWISE_90
		return [3]int{pos[0] + mirrorZ, pos[1], pos[2] + sizeX - mirrorX}
	}
	return pos
}

func mansionRelPos(pos [3]int, rot int, dir string, dist int) [3]int {
	rDir := rotateJigsawDirection(dir, rot&3)
	s := jigsawDirStep(rDir)
	return [3]int{pos[0] + s[0]*dist, pos[1] + s[1]*dist, pos[2] + s[2]*dist}
}

func mansionAbovePos(pos [3]int, dy int) [3]int {
	return [3]int{pos[0], pos[1] + dy, pos[2]}
}

// mansionFloorRoomCollection ports WoodlandMansionPieces$FloorRoomCollection and its 3 subclasses.
type mansionFloorRoomCollection interface {
	get1x1(r worldgen.RandomSource) string
	get1x1Secret(r worldgen.RandomSource) string
	get1x2SideEntrance(r worldgen.RandomSource, isStairs bool) string
	get1x2FrontEntrance(r worldgen.RandomSource, isStairs bool) string
	get1x2Secret(r worldgen.RandomSource) string
	get2x2(r worldgen.RandomSource) string
	get2x2Secret(r worldgen.RandomSource) string
}

type mansionFirstFloorRooms struct{}

func (mansionFirstFloorRooms) get1x1(r worldgen.RandomSource) string {
	return "1x1_a" + strconv.Itoa(int(r.NextIntN(5))+1)
}
func (mansionFirstFloorRooms) get1x1Secret(r worldgen.RandomSource) string {
	return "1x1_as" + strconv.Itoa(int(r.NextIntN(4))+1)
}
func (mansionFirstFloorRooms) get1x2SideEntrance(r worldgen.RandomSource, _ bool) string {
	return "1x2_a" + strconv.Itoa(int(r.NextIntN(9))+1)
}
func (mansionFirstFloorRooms) get1x2FrontEntrance(r worldgen.RandomSource, _ bool) string {
	return "1x2_b" + strconv.Itoa(int(r.NextIntN(5))+1)
}
func (mansionFirstFloorRooms) get1x2Secret(r worldgen.RandomSource) string {
	return "1x2_s" + strconv.Itoa(int(r.NextIntN(2))+1)
}
func (mansionFirstFloorRooms) get2x2(r worldgen.RandomSource) string {
	return "2x2_a" + strconv.Itoa(int(r.NextIntN(4))+1)
}
func (mansionFirstFloorRooms) get2x2Secret(_ worldgen.RandomSource) string {
	return "2x2_s1"
}

type mansionSecondFloorRooms struct{}

func (mansionSecondFloorRooms) get1x1(r worldgen.RandomSource) string {
	return "1x1_b" + strconv.Itoa(int(r.NextIntN(5))+1)
}
func (mansionSecondFloorRooms) get1x1Secret(r worldgen.RandomSource) string {
	return "1x1_as" + strconv.Itoa(int(r.NextIntN(4))+1)
}
func (mansionSecondFloorRooms) get1x2SideEntrance(r worldgen.RandomSource, isStairs bool) string {
	if isStairs {
		return "1x2_c_stairs"
	}
	return "1x2_c" + strconv.Itoa(int(r.NextIntN(4))+1)
}
func (mansionSecondFloorRooms) get1x2FrontEntrance(r worldgen.RandomSource, isStairs bool) string {
	if isStairs {
		return "1x2_d_stairs"
	}
	return "1x2_d" + strconv.Itoa(int(r.NextIntN(5))+1)
}
func (mansionSecondFloorRooms) get1x2Secret(r worldgen.RandomSource) string {
	return "1x2_se" + strconv.Itoa(int(r.NextIntN(1))+1)
}
func (mansionSecondFloorRooms) get2x2(r worldgen.RandomSource) string {
	return "2x2_b" + strconv.Itoa(int(r.NextIntN(5))+1)
}
func (mansionSecondFloorRooms) get2x2Secret(_ worldgen.RandomSource) string {
	return "2x2_s1"
}

type mansionThirdFloorRooms struct {
	mansionSecondFloorRooms
}

type mansionPlacementData struct {
	rotation int
	position [3]int
	wallType string
}

type mansionPiecePlacer struct {
	random worldgen.RandomSource
	startX int
	startY int
}

func (p *mansionPiecePlacer) createMansion(startPos [3]int, rot int, pieces *[]*WoodlandMansionPiece, grid *mansionGrid) {
	data := &mansionPlacementData{
		position: startPos,
		rotation: rot,
		wallType: "wall_flat",
	}
	data2 := &mansionPlacementData{}
	p.entrance(pieces, data)
	data2.position = mansionAbovePos(data.position, 8)
	data2.rotation = data.rotation
	data2.wallType = "wall_window"

	baseGrid := grid.baseGrid
	thirdFloorGrid := grid.thirdFloorGrid
	p.startX = grid.entranceX + 1
	p.startY = grid.entranceY + 1
	endX := grid.entranceX + 1
	endY := grid.entranceY

	p.traverseOuterWalls(pieces, data, baseGrid, "south", p.startX, p.startY, endX, endY)
	p.traverseOuterWalls(pieces, data2, baseGrid, "south", p.startX, p.startY, endX, endY)

	data3 := &mansionPlacementData{
		position: mansionAbovePos(data.position, 19),
		rotation: data.rotation,
		wallType: "wall_window",
	}
	foundThirdFloor := false
	for y := 0; y < thirdFloorGrid.height && !foundThirdFloor; y++ {
		for x := thirdFloorGrid.width - 1; x >= 0 && !foundThirdFloor; x-- {
			if mansionIsHouse(thirdFloorGrid, x, y) {
				data3.position = mansionRelPos(data3.position, rot, "south", 8+(y-p.startY)*8)
				data3.position = mansionRelPos(data3.position, rot, "east", (x-p.startX)*8)
				p.traverseWallPiece(pieces, data3)
				p.traverseOuterWalls(pieces, data3, thirdFloorGrid, "south", x, y, x, y)
				foundThirdFloor = true
			}
		}
	}

	p.createRoof(pieces, mansionAbovePos(startPos, 16), rot, baseGrid, thirdFloorGrid)
	p.createRoof(pieces, mansionAbovePos(startPos, 27), rot, thirdFloorGrid, nil)

	roomCollections := [3]mansionFloorRoomCollection{
		mansionFirstFloorRooms{},
		mansionSecondFloorRooms{},
		mansionThirdFloorRooms{},
	}

	for floor := 0; floor < 3; floor++ {
		yOff := 8 * floor
		if floor == 2 {
			yOff += 3
		}
		floorOrigin := mansionAbovePos(startPos, yOff)
		floorRooms := grid.floorRooms[floor]
		floorGrid := baseGrid
		if floor == 2 {
			floorGrid = thirdFloorGrid
		}
		carpetSouth := "carpet_south_2"
		carpetWest := "carpet_west_2"
		if floor == 0 {
			carpetSouth = "carpet_south_1"
			carpetWest = "carpet_west_1"
		}

		for y := 0; y < floorGrid.height; y++ {
			for x := 0; x < floorGrid.width; x++ {
				if floorGrid.get(x, y) == mansionCorridor {
					pos := mansionRelPos(floorOrigin, rot, "south", 8+(y-p.startY)*8)
					pos = mansionRelPos(pos, rot, "east", (x-p.startX)*8)
					*pieces = append(*pieces, makeMansionPiece("corridor_floor", pos, rot, "none"))

					if floorGrid.get(x, y-1) == mansionCorridor || (floorRooms.get(x, y-1)&mansionRoomCorridorFlag) == mansionRoomCorridorFlag {
						*pieces = append(*pieces, makeMansionPiece("carpet_north", mansionAbovePos(mansionRelPos(pos, rot, "east", 1), 1), rot, "none"))
					}
					if floorGrid.get(x+1, y) == mansionCorridor || (floorRooms.get(x+1, y)&mansionRoomCorridorFlag) == mansionRoomCorridorFlag {
						*pieces = append(*pieces, makeMansionPiece("carpet_east", mansionAbovePos(mansionRelPos(mansionRelPos(pos, rot, "south", 1), rot, "east", 5), 1), rot, "none"))
					}
					if floorGrid.get(x, y+1) == mansionCorridor || (floorRooms.get(x, y+1)&mansionRoomCorridorFlag) == mansionRoomCorridorFlag {
						*pieces = append(*pieces, makeMansionPiece(carpetSouth, mansionRelPos(mansionRelPos(pos, rot, "south", 5), rot, "west", 1), rot, "none"))
					}
					if floorGrid.get(x-1, y) == mansionCorridor || (floorRooms.get(x-1, y)&mansionRoomCorridorFlag) == mansionRoomCorridorFlag {
						*pieces = append(*pieces, makeMansionPiece(carpetWest, mansionRelPos(mansionRelPos(pos, rot, "west", 1), rot, "north", 1), rot, "none"))
					}
				}
			}
		}

		wallPiece := "indoors_wall_2"
		doorPiece := "indoors_door_2"
		if floor == 0 {
			wallPiece = "indoors_wall_1"
			doorPiece = "indoors_door_1"
		}
		var doorDirs []string

		for y := 0; y < floorGrid.height; y++ {
			for x := 0; x < floorGrid.width; x++ {
				thirdFloorStartRoom := floor == 2 && floorGrid.get(x, y) == mansionStartRoom
				if floorGrid.get(x, y) == mansionRoom || thirdFloorStartRoom {
					roomVal := floorRooms.get(x, y)
					roomType := roomVal & mansionRoomTypeMask
					roomID := roomVal & mansionRoomIDMask
					thirdFloorStartRoom = thirdFloorStartRoom && (roomVal&mansionRoomCorridorFlag) == mansionRoomCorridorFlag

					doorDirs = doorDirs[:0]
					if (roomVal & mansionRoomDoorFlag) == mansionRoomDoorFlag {
						for _, dir := range mansionHorizontalDirs {
							step := jigsawDirStep(dir)
							if floorGrid.get(x+step[0], y+step[2]) == mansionCorridor {
								doorDirs = append(doorDirs, dir)
							}
						}
					}
					doorDir := ""
					if len(doorDirs) > 0 {
						doorDir = doorDirs[int(p.random.NextIntN(int32(len(doorDirs))))]
					} else if (roomVal & mansionRoomOriginFlag) == mansionRoomOriginFlag {
						doorDir = "up"
					}

					roomPos := mansionRelPos(floorOrigin, rot, "south", 8+(y-p.startY)*8)
					roomPos = mansionRelPos(roomPos, rot, "east", -1+(x-p.startX)*8)

					if mansionIsHouse(floorGrid, x-1, y) && !grid.isRoomID(floorGrid, x-1, y, floor, roomID) {
						tmpl := wallPiece
						if doorDir == "west" {
							tmpl = doorPiece
						}
						*pieces = append(*pieces, makeMansionPiece(tmpl, roomPos, rot, "none"))
					}
					if floorGrid.get(x+1, y) == mansionCorridor && !thirdFloorStartRoom {
						posE := mansionRelPos(roomPos, rot, "east", 8)
						tmpl := wallPiece
						if doorDir == "east" {
							tmpl = doorPiece
						}
						*pieces = append(*pieces, makeMansionPiece(tmpl, posE, rot, "none"))
					}
					if mansionIsHouse(floorGrid, x, y+1) && !grid.isRoomID(floorGrid, x, y+1, floor, roomID) {
						posS := mansionRelPos(mansionRelPos(roomPos, rot, "south", 7), rot, "east", 7)
						tmpl := wallPiece
						if doorDir == "south" {
							tmpl = doorPiece
						}
						*pieces = append(*pieces, makeMansionPiece(tmpl, posS, (rot+1)&3, "none"))
					}
					if floorGrid.get(x, y-1) == mansionCorridor && !thirdFloorStartRoom {
						posN := mansionRelPos(mansionRelPos(roomPos, rot, "north", 1), rot, "east", 7)
						tmpl := wallPiece
						if doorDir == "north" {
							tmpl = doorPiece
						}
						*pieces = append(*pieces, makeMansionPiece(tmpl, posN, (rot+1)&3, "none"))
					}

					if roomType == mansionRoom1x1 {
						p.addRoom1x1(pieces, roomPos, rot, doorDir, roomCollections[floor])
					} else if roomType == mansionRoom1x2 && doorDir != "" {
						roomDir := grid.get1x2RoomDirection(floorGrid, x, y, floor, roomID)
						isStairs := (roomVal & mansionRoomStairsFlag) == mansionRoomStairsFlag
						p.addRoom1x2(pieces, roomPos, rot, roomDir, doorDir, roomCollections[floor], isStairs)
					} else if roomType == mansionRoom2x2 && doorDir != "" && doorDir != "up" {
						roomDir := rotateJigsawDirection(doorDir, 1)
						step := jigsawDirStep(roomDir)
						if !grid.isRoomID(floorGrid, x+step[0], y+step[2], floor, roomID) {
							roomDir = jigsawOppositeDir(roomDir)
						}
						p.addRoom2x2(pieces, roomPos, rot, roomDir, doorDir, roomCollections[floor])
					} else if roomType == mansionRoom2x2 && doorDir == "up" {
						p.addRoom2x2Secret(pieces, roomPos, rot, roomCollections[floor])
					}
				}
			}
		}
	}
}

func (p *mansionPiecePlacer) traverseOuterWalls(pieces *[]*WoodlandMansionPiece, data *mansionPlacementData, grid *mansionSimpleGrid, dir string, startX, startY, endX, endY int) {
	x := startX
	y := startY
	startDir := dir
	for {
		step := jigsawDirStep(dir)
		if !mansionIsHouse(grid, x+step[0], y+step[2]) {
			p.traverseTurn(pieces, data)
			dir = rotateJigsawDirection(dir, 1)
			if x != endX || y != endY || startDir != dir {
				p.traverseWallPiece(pieces, data)
			}
		} else {
			ccw := rotateJigsawDirection(dir, 3)
			ccwStep := jigsawDirStep(ccw)
			if mansionIsHouse(grid, x+step[0], y+step[2]) && mansionIsHouse(grid, x+step[0]+ccwStep[0], y+step[2]+ccwStep[2]) {
				p.traverseInnerTurn(pieces, data)
				x += step[0]
				y += step[2]
				dir = ccw
			} else {
				x += step[0]
				y += step[2]
				if x != endX || y != endY || startDir != dir {
					p.traverseWallPiece(pieces, data)
				}
			}
		}
		if x == endX && y == endY && startDir == dir {
			break
		}
	}
}

func (p *mansionPiecePlacer) createRoof(pieces *[]*WoodlandMansionPiece, roofOrigin [3]int, rot int, grid *mansionSimpleGrid, upperGrid *mansionSimpleGrid) {
	for y := 0; y < grid.height; y++ {
		for x := 0; x < grid.width; x++ {
			pos := mansionRelPos(roofOrigin, rot, "south", 8+(y-p.startY)*8)
			pos = mansionRelPos(pos, rot, "east", (x-p.startX)*8)
			hasUpper := upperGrid != nil && mansionIsHouse(upperGrid, x, y)
			if mansionIsHouse(grid, x, y) && !hasUpper {
				*pieces = append(*pieces, makeMansionPiece("roof", mansionAbovePos(pos, 3), rot, "none"))
				if !mansionIsHouse(grid, x+1, y) {
					posE := mansionRelPos(pos, rot, "east", 6)
					*pieces = append(*pieces, makeMansionPiece("roof_front", posE, rot, "none"))
				}
				if !mansionIsHouse(grid, x-1, y) {
					posW := mansionRelPos(mansionRelPos(pos, rot, "east", 0), rot, "south", 7)
					*pieces = append(*pieces, makeMansionPiece("roof_front", posW, (rot+2)&3, "none"))
				}
				if !mansionIsHouse(grid, x, y-1) {
					posN := mansionRelPos(pos, rot, "west", 1)
					*pieces = append(*pieces, makeMansionPiece("roof_front", posN, (rot+3)&3, "none"))
				}
				if !mansionIsHouse(grid, x, y+1) {
					posS := mansionRelPos(mansionRelPos(pos, rot, "east", 6), rot, "south", 6)
					*pieces = append(*pieces, makeMansionPiece("roof_front", posS, (rot+1)&3, "none"))
				}
			}
		}
	}

	if upperGrid != nil {
		for y := 0; y < grid.height; y++ {
			for x := 0; x < grid.width; x++ {
				pos := mansionRelPos(roofOrigin, rot, "south", 8+(y-p.startY)*8)
				pos = mansionRelPos(pos, rot, "east", (x-p.startX)*8)
				hasUpper := mansionIsHouse(upperGrid, x, y)
				if mansionIsHouse(grid, x, y) && hasUpper {
					if !mansionIsHouse(grid, x+1, y) {
						posE := mansionRelPos(pos, rot, "east", 7)
						*pieces = append(*pieces, makeMansionPiece("small_wall", posE, rot, "none"))
					}
					if !mansionIsHouse(grid, x-1, y) {
						posW := mansionRelPos(mansionRelPos(pos, rot, "west", 1), rot, "south", 6)
						*pieces = append(*pieces, makeMansionPiece("small_wall", posW, (rot+2)&3, "none"))
					}
					if !mansionIsHouse(grid, x, y-1) {
						posN := mansionRelPos(mansionRelPos(pos, rot, "west", 0), rot, "north", 1)
						*pieces = append(*pieces, makeMansionPiece("small_wall", posN, (rot+3)&3, "none"))
					}
					if !mansionIsHouse(grid, x, y+1) {
						posS := mansionRelPos(mansionRelPos(pos, rot, "east", 6), rot, "south", 7)
						*pieces = append(*pieces, makeMansionPiece("small_wall", posS, (rot+1)&3, "none"))
					}
					if !mansionIsHouse(grid, x+1, y) {
						if !mansionIsHouse(grid, x, y-1) {
							posNE := mansionRelPos(mansionRelPos(pos, rot, "east", 7), rot, "north", 2)
							*pieces = append(*pieces, makeMansionPiece("small_wall_corner", posNE, rot, "none"))
						}
						if !mansionIsHouse(grid, x, y+1) {
							posSE := mansionRelPos(mansionRelPos(pos, rot, "east", 8), rot, "south", 7)
							*pieces = append(*pieces, makeMansionPiece("small_wall_corner", posSE, (rot+1)&3, "none"))
						}
					}
					if !mansionIsHouse(grid, x-1, y) {
						if !mansionIsHouse(grid, x, y-1) {
							posNW := mansionRelPos(mansionRelPos(pos, rot, "west", 2), rot, "north", 1)
							*pieces = append(*pieces, makeMansionPiece("small_wall_corner", posNW, (rot+3)&3, "none"))
						}
						if !mansionIsHouse(grid, x, y+1) {
							posSW := mansionRelPos(mansionRelPos(pos, rot, "west", 1), rot, "south", 8)
							*pieces = append(*pieces, makeMansionPiece("small_wall_corner", posSW, (rot+2)&3, "none"))
						}
					}
				}
			}
		}
	}

	for y := 0; y < grid.height; y++ {
		for x := 0; x < grid.width; x++ {
			pos := mansionRelPos(roofOrigin, rot, "south", 8+(y-p.startY)*8)
			pos = mansionRelPos(pos, rot, "east", (x-p.startX)*8)
			hasUpper := upperGrid != nil && mansionIsHouse(upperGrid, x, y)
			if mansionIsHouse(grid, x, y) && !hasUpper {
				if !mansionIsHouse(grid, x+1, y) {
					posE := mansionRelPos(pos, rot, "east", 6)
					if !mansionIsHouse(grid, x, y+1) {
						posSE := mansionRelPos(posE, rot, "south", 6)
						*pieces = append(*pieces, makeMansionPiece("roof_corner", posSE, rot, "none"))
					} else if mansionIsHouse(grid, x+1, y+1) {
						posSE := mansionRelPos(posE, rot, "south", 5)
						*pieces = append(*pieces, makeMansionPiece("roof_inner_corner", posSE, rot, "none"))
					}
					if !mansionIsHouse(grid, x, y-1) {
						*pieces = append(*pieces, makeMansionPiece("roof_corner", posE, (rot+3)&3, "none"))
					} else if mansionIsHouse(grid, x+1, y-1) {
						posNE := mansionRelPos(mansionRelPos(pos, rot, "east", 9), rot, "north", 2)
						*pieces = append(*pieces, makeMansionPiece("roof_inner_corner", posNE, (rot+1)&3, "none"))
					}
				}
				if !mansionIsHouse(grid, x-1, y) {
					posW := mansionRelPos(mansionRelPos(pos, rot, "east", 0), rot, "south", 0)
					if !mansionIsHouse(grid, x, y+1) {
						posSW := mansionRelPos(posW, rot, "south", 6)
						*pieces = append(*pieces, makeMansionPiece("roof_corner", posSW, (rot+1)&3, "none"))
					} else if mansionIsHouse(grid, x-1, y+1) {
						posSW := mansionRelPos(mansionRelPos(posW, rot, "south", 8), rot, "west", 3)
						*pieces = append(*pieces, makeMansionPiece("roof_inner_corner", posSW, (rot+3)&3, "none"))
					}
					if !mansionIsHouse(grid, x, y-1) {
						*pieces = append(*pieces, makeMansionPiece("roof_corner", posW, (rot+2)&3, "none"))
					} else if mansionIsHouse(grid, x-1, y-1) {
						posNW := mansionRelPos(posW, rot, "south", 1)
						*pieces = append(*pieces, makeMansionPiece("roof_inner_corner", posNW, (rot+2)&3, "none"))
					}
				}
			}
		}
	}
}

func (p *mansionPiecePlacer) entrance(pieces *[]*WoodlandMansionPiece, data *mansionPlacementData) {
	entPos := mansionRelPos(data.position, data.rotation, "west", 9)
	*pieces = append(*pieces, makeMansionPiece("entrance", entPos, data.rotation, "none"))
	data.position = mansionRelPos(data.position, data.rotation, "south", 16)
}

func (p *mansionPiecePlacer) traverseWallPiece(pieces *[]*WoodlandMansionPiece, data *mansionPlacementData) {
	wallPos := mansionRelPos(data.position, data.rotation, "east", 7)
	*pieces = append(*pieces, makeMansionPiece(data.wallType, wallPos, data.rotation, "none"))
	data.position = mansionRelPos(data.position, data.rotation, "south", 8)
}

func (p *mansionPiecePlacer) traverseTurn(pieces *[]*WoodlandMansionPiece, data *mansionPlacementData) {
	data.position = mansionRelPos(data.position, data.rotation, "south", -1)
	*pieces = append(*pieces, makeMansionPiece("wall_corner", data.position, data.rotation, "none"))
	data.position = mansionRelPos(data.position, data.rotation, "south", -7)
	data.position = mansionRelPos(data.position, data.rotation, "west", -6)
	data.rotation = (data.rotation + 1) & 3
}

func (p *mansionPiecePlacer) traverseInnerTurn(_ *[]*WoodlandMansionPiece, data *mansionPlacementData) {
	data.position = mansionRelPos(data.position, data.rotation, "south", 6)
	data.position = mansionRelPos(data.position, data.rotation, "east", 8)
	data.rotation = (data.rotation + 3) & 3
}

func (p *mansionPiecePlacer) addRoom1x1(pieces *[]*WoodlandMansionPiece, roomPos [3]int, rot int, doorDir string, rooms mansionFloorRoomCollection) {
	pieceRot := 0
	roomName := rooms.get1x1(p.random)
	if doorDir != "east" {
		if doorDir == "north" {
			pieceRot = (pieceRot + 3) & 3
		} else if doorDir == "west" {
			pieceRot = (pieceRot + 2) & 3
		} else if doorDir == "south" {
			pieceRot = (pieceRot + 1) & 3
		} else {
			roomName = rooms.get1x1Secret(p.random)
		}
	}
	zeroPos := mansionZeroPosWithTransform([3]int{1, 0, 0}, "none", pieceRot, 7, 7)
	pieceRot = (pieceRot + rot) & 3
	zeroPos = worldgen.TransformBlockPos(zeroPos, "none", rot, [3]int{0, 0, 0})
	finalPos := [3]int{roomPos[0] + zeroPos[0], roomPos[1], roomPos[2] + zeroPos[2]}
	*pieces = append(*pieces, makeMansionPiece(roomName, finalPos, pieceRot, "none"))
}

func (p *mansionPiecePlacer) addRoom1x2(pieces *[]*WoodlandMansionPiece, roomPos [3]int, rot int, roomDir, doorDir string, rooms mansionFloorRoomCollection, isStairs bool) {
	if doorDir == "east" && roomDir == "south" {
		pos := mansionRelPos(roomPos, rot, "east", 1)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, rot, "none"))
	} else if doorDir == "east" && roomDir == "north" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 1), rot, "south", 6)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, rot, "left_right"))
	} else if doorDir == "west" && roomDir == "north" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 7), rot, "south", 6)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, (rot+2)&3, "none"))
	} else if doorDir == "west" && roomDir == "south" {
		pos := mansionRelPos(roomPos, rot, "east", 7)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, rot, "front_back"))
	} else if doorDir == "south" && roomDir == "east" {
		pos := mansionRelPos(roomPos, rot, "east", 1)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, (rot+1)&3, "left_right"))
	} else if doorDir == "south" && roomDir == "west" {
		pos := mansionRelPos(roomPos, rot, "east", 7)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, (rot+1)&3, "none"))
	} else if doorDir == "north" && roomDir == "west" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 7), rot, "south", 6)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, (rot+1)&3, "front_back"))
	} else if doorDir == "north" && roomDir == "east" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 1), rot, "south", 6)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2SideEntrance(p.random, isStairs), pos, (rot+3)&3, "none"))
	} else if doorDir == "south" && roomDir == "north" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 1), rot, "north", 8)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2FrontEntrance(p.random, isStairs), pos, rot, "none"))
	} else if doorDir == "north" && roomDir == "south" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 7), rot, "south", 14)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2FrontEntrance(p.random, isStairs), pos, (rot+2)&3, "none"))
	} else if doorDir == "west" && roomDir == "east" {
		pos := mansionRelPos(roomPos, rot, "east", 15)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2FrontEntrance(p.random, isStairs), pos, (rot+1)&3, "none"))
	} else if doorDir == "east" && roomDir == "west" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "west", 7), rot, "south", 6)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2FrontEntrance(p.random, isStairs), pos, (rot+3)&3, "none"))
	} else if doorDir == "up" && roomDir == "east" {
		pos := mansionRelPos(roomPos, rot, "east", 15)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2Secret(p.random), pos, (rot+1)&3, "none"))
	} else if doorDir == "up" && roomDir == "south" {
		pos := mansionRelPos(mansionRelPos(roomPos, rot, "east", 1), rot, "north", 0)
		*pieces = append(*pieces, makeMansionPiece(rooms.get1x2Secret(p.random), pos, rot, "none"))
	}
}

func (p *mansionPiecePlacer) addRoom2x2(pieces *[]*WoodlandMansionPiece, roomPos [3]int, rot int, roomDir, doorDir string, rooms mansionFloorRoomCollection) {
	eastOff := 0
	southOff := 0
	pieceRot := rot
	mirror := "none"

	if doorDir == "east" && roomDir == "south" {
		eastOff = -7
	} else if doorDir == "east" && roomDir == "north" {
		eastOff = -7
		southOff = 6
		mirror = "left_right"
	} else if doorDir == "north" && roomDir == "east" {
		eastOff = 1
		southOff = 14
		pieceRot = (rot + 3) & 3
	} else if doorDir == "north" && roomDir == "west" {
		eastOff = 7
		southOff = 14
		pieceRot = (rot + 3) & 3
		mirror = "left_right"
	} else if doorDir == "south" && roomDir == "west" {
		eastOff = 7
		southOff = -8
		pieceRot = (rot + 1) & 3
	} else if doorDir == "south" && roomDir == "east" {
		eastOff = 1
		southOff = -8
		pieceRot = (rot + 1) & 3
		mirror = "left_right"
	} else if doorDir == "west" && roomDir == "north" {
		eastOff = 15
		southOff = 6
		pieceRot = (rot + 2) & 3
	} else if doorDir == "west" && roomDir == "south" {
		eastOff = 15
		mirror = "front_back"
	}

	pos := mansionRelPos(roomPos, rot, "east", eastOff)
	pos = mansionRelPos(pos, rot, "south", southOff)
	*pieces = append(*pieces, makeMansionPiece(rooms.get2x2(p.random), pos, pieceRot, mirror))
}

func (p *mansionPiecePlacer) addRoom2x2Secret(pieces *[]*WoodlandMansionPiece, roomPos [3]int, rot int, rooms mansionFloorRoomCollection) {
	pos := mansionRelPos(roomPos, rot, "east", 1)
	*pieces = append(*pieces, makeMansionPiece(rooms.get2x2Secret(p.random), pos, rot, "none"))
}
