package world

import (
	"regionio/internal/worldgen"
)

// monument_mansion.go ports OceanMonumentStructure and OceanMonumentPieces core
// (room graph, fitters, start builder, palette, piece helpers, and chunk placement)
// from vanilla 26.1.2 bytecode. Exterior/room builders live in ocean_monument_rooms.go;
// Woodland Mansion lives in woodland_mansion.go and woodland_mansion_rooms.go.

// ============================================================================
// 1. OCEAN MONUMENT (OceanMonumentStructure & OceanMonumentPieces)
// ============================================================================

const (
	monDirDown  = 0
	monDirUp    = 1
	monDirNorth = 2
	monDirSouth = 3
	monDirWest  = 4
	monDirEast  = 5
)

var monDirStepX = [6]int{0, 0, 0, 0, -1, 1}
var monDirStepY = [6]int{-1, 1, 0, 0, 0, 0}
var monDirStepZ = [6]int{0, 0, -1, 1, 0, 0}

func monOppositeDir(d int) int {
	return d ^ 1
}

func monumentRoomIndex(x, y, z int) int {
	return y*25 + z*5 + x
}

type monumentRoomDef struct {
	index       int
	connections [6]*monumentRoomDef
	hasOpening  [6]bool
	claimed     bool
	isSource    bool
	scanIndex   int
}

func newMonumentRoomDef(index int) *monumentRoomDef {
	return &monumentRoomDef{index: index}
}

func (r *monumentRoomDef) setConnection(dir int, next *monumentRoomDef) {
	r.connections[dir] = next
	next.connections[monOppositeDir(dir)] = r
}

func (r *monumentRoomDef) updateOpenings() {
	for i := 0; i < 6; i++ {
		r.hasOpening[i] = r.connections[i] != nil
	}
}

func (r *monumentRoomDef) findSource(scanIdx int) bool {
	if r.isSource {
		return true
	}
	r.scanIndex = scanIdx
	for i := 0; i < 6; i++ {
		if r.connections[i] != nil && r.hasOpening[i] && r.connections[i].scanIndex != scanIdx {
			if r.connections[i].findSource(scanIdx) {
				return true
			}
		}
	}
	return false
}

func (r *monumentRoomDef) isSpecial() bool {
	return r.index >= 75
}

func (r *monumentRoomDef) countOpenings() int {
	c := 0
	for i := 0; i < 6; i++ {
		if r.hasOpening[i] {
			c++
		}
	}
	return c
}

type monumentPieceKind int

const (
	monumentPieceEntryRoom monumentPieceKind = iota
	monumentPieceCoreRoom
	monumentPiecePenthouse
	monumentPieceWingRoom
	monumentPieceSimpleRoom
	monumentPieceSimpleTopRoom
	monumentPieceDoubleXRoom
	monumentPieceDoubleZRoom
	monumentPieceDoubleYRoom
	monumentPieceDoubleXYRoom
	monumentPieceDoubleYZRoom
)

type monumentChildPiece struct {
	kind       monumentPieceKind
	piece      scatteredPiece
	roomDef    *monumentRoomDef
	mainDesign int
}

// OceanMonumentStart represents one generated OceanMonument start (MonumentBuilding).
type OceanMonumentStart struct {
	ChunkX      int32
	ChunkZ      int32
	Piece       scatteredPiece
	CoreRoomX   int
	SourceRoom  *monumentRoomDef
	CoreRoom    *monumentRoomDef
	ChildPieces []monumentChildPiece
}

func newMonumentRoomPiece(orientation int, roomDef *monumentRoomDef, widthRooms, heightRooms, depthRooms int) scatteredPiece {
	roomIndex := roomDef.index
	gx := roomIndex % 5
	gz := (roomIndex / 5) % 5
	gy := roomIndex / 25
	p := newScatteredPiece(0, 0, 0, widthRooms*8, heightRooms*4, depthRooms*8, orientation)
	switch orientation {
	case 1: // NORTH
		p.box = msBoxOffset(p.box, gx*8, gy*4, -(gz+depthRooms)*8+1)
	case 2: // SOUTH
		p.box = msBoxOffset(p.box, gx*8, gy*4, gz*8)
	case 3: // WEST
		p.box = msBoxOffset(p.box, -(gz+depthRooms)*8+1, gy*4, gx*8)
	default: // EAST (4)
		p.box = msBoxOffset(p.box, gz*8, gy*4, gx*8)
	}
	return p
}

func msBoxOffset(b msBox, dx, dy, dz int) msBox {
	return msBox{
		minX: b.minX + dx,
		minY: b.minY + dy,
		minZ: b.minZ + dz,
		maxX: b.maxX + dx,
		maxY: b.maxY + dy,
		maxZ: b.maxZ + dz,
	}
}

func msBoxFromCorners(x0, y0, z0, x1, y1, z1 int) msBox {
	minX, maxX := x0, x1
	if minX > maxX {
		minX, maxX = maxX, minX
	}
	minY, maxY := y0, y1
	if minY > maxY {
		minY, maxY = maxY, minY
	}
	minZ, maxZ := z0, z1
	if minZ > maxZ {
		minZ, maxZ = maxZ, minZ
	}
	return msBox{minX: minX, minY: minY, minZ: minZ, maxX: maxX, maxY: maxY, maxZ: maxZ}
}

type monumentRoomFitter struct {
	fits   func(r *monumentRoomDef) bool
	create func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece
}

var monumentRoomFitters = [7]monumentRoomFitter{
	// 1. FitDoubleXYRoom
	{
		fits: func(r *monumentRoomDef) bool {
			if r.hasOpening[monDirEast] && !r.connections[monDirEast].claimed &&
				r.hasOpening[monDirUp] && !r.connections[monDirUp].claimed {
				east := r.connections[monDirEast]
				return east.hasOpening[monDirUp] && !east.connections[monDirUp].claimed
			}
			return false
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			r.connections[monDirEast].claimed = true
			r.connections[monDirUp].claimed = true
			r.connections[monDirEast].connections[monDirUp].claimed = true
			return monumentChildPiece{
				kind:    monumentPieceDoubleXYRoom,
				piece:   newMonumentRoomPiece(orientation, r, 2, 2, 1),
				roomDef: r,
			}
		},
	},
	// 2. FitDoubleYZRoom
	{
		fits: func(r *monumentRoomDef) bool {
			if r.hasOpening[monDirNorth] && !r.connections[monDirNorth].claimed &&
				r.hasOpening[monDirUp] && !r.connections[monDirUp].claimed {
				north := r.connections[monDirNorth]
				return north.hasOpening[monDirUp] && !north.connections[monDirUp].claimed
			}
			return false
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			r.connections[monDirNorth].claimed = true
			r.connections[monDirUp].claimed = true
			r.connections[monDirNorth].connections[monDirUp].claimed = true
			return monumentChildPiece{
				kind:    monumentPieceDoubleYZRoom,
				piece:   newMonumentRoomPiece(orientation, r, 1, 2, 2),
				roomDef: r,
			}
		},
	},
	// 3. FitDoubleZRoom
	{
		fits: func(r *monumentRoomDef) bool {
			return r.hasOpening[monDirNorth] && !r.connections[monDirNorth].claimed
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			target := r
			if !r.hasOpening[monDirNorth] || r.connections[monDirNorth].claimed {
				target = r.connections[monDirSouth]
			}
			target.claimed = true
			target.connections[monDirNorth].claimed = true
			return monumentChildPiece{
				kind:    monumentPieceDoubleZRoom,
				piece:   newMonumentRoomPiece(orientation, target, 1, 1, 2),
				roomDef: target,
			}
		},
	},
	// 4. FitDoubleXRoom
	{
		fits: func(r *monumentRoomDef) bool {
			return r.hasOpening[monDirEast] && !r.connections[monDirEast].claimed
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			r.connections[monDirEast].claimed = true
			return monumentChildPiece{
				kind:    monumentPieceDoubleXRoom,
				piece:   newMonumentRoomPiece(orientation, r, 2, 1, 1),
				roomDef: r,
			}
		},
	},
	// 5. FitDoubleYRoom
	{
		fits: func(r *monumentRoomDef) bool {
			return r.hasOpening[monDirUp] && !r.connections[monDirUp].claimed
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			r.connections[monDirUp].claimed = true
			return monumentChildPiece{
				kind:    monumentPieceDoubleYRoom,
				piece:   newMonumentRoomPiece(orientation, r, 1, 2, 1),
				roomDef: r,
			}
		},
	},
	// 6. FitSimpleTopRoom
	{
		fits: func(r *monumentRoomDef) bool {
			return !r.hasOpening[monDirWest] && !r.hasOpening[monDirEast] &&
				!r.hasOpening[monDirNorth] && !r.hasOpening[monDirSouth] &&
				!r.hasOpening[monDirUp]
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			return monumentChildPiece{
				kind:    monumentPieceSimpleTopRoom,
				piece:   newMonumentRoomPiece(orientation, r, 1, 1, 1),
				roomDef: r,
			}
		},
	},
	// 7. FitSimpleRoom
	{
		fits: func(r *monumentRoomDef) bool {
			return true
		},
		create: func(orientation int, r *monumentRoomDef, rng worldgen.RandomSource) monumentChildPiece {
			r.claimed = true
			return monumentChildPiece{
				kind:       monumentPieceSimpleRoom,
				piece:      newMonumentRoomPiece(orientation, r, 1, 1, 1),
				roomDef:    r,
				mainDesign: int(rng.NextIntN(3)),
			}
		},
	},
}

func (st *OceanMonumentStart) generateRoomGraph(random worldgen.RandomSource) []*monumentRoomDef {
	var definitions [75]*monumentRoomDef

	for x := 0; x < 5; x++ {
		for z := 0; z < 4; z++ {
			idx := monumentRoomIndex(x, 0, z)
			definitions[idx] = newMonumentRoomDef(idx)
		}
	}
	for x := 0; x < 5; x++ {
		for z := 0; z < 4; z++ {
			idx := monumentRoomIndex(x, 1, z)
			definitions[idx] = newMonumentRoomDef(idx)
		}
	}
	for x := 1; x < 4; x++ {
		for z := 0; z < 2; z++ {
			idx := monumentRoomIndex(x, 2, z)
			definitions[idx] = newMonumentRoomDef(idx)
		}
	}

	st.SourceRoom = definitions[2] // GRIDROOM_SOURCE_INDEX = getRoomIndex(2, 0, 0)

	for x := 0; x < 5; x++ {
		for z := 0; z < 5; z++ {
			for y := 0; y < 3; y++ {
				idx := monumentRoomIndex(x, y, z)
				if definitions[idx] == nil {
					continue
				}
				for dir := 0; dir < 6; dir++ {
					nx := x + monDirStepX[dir]
					ny := y + monDirStepY[dir]
					nz := z + monDirStepZ[dir]
					if nx >= 0 && nx < 5 && nz >= 0 && nz < 5 && ny >= 0 && ny < 3 {
						nIdx := monumentRoomIndex(nx, ny, nz)
						if definitions[nIdx] == nil {
							continue
						}
						if nz == z {
							definitions[idx].setConnection(dir, definitions[nIdx])
						} else {
							definitions[idx].setConnection(monOppositeDir(dir), definitions[nIdx])
						}
					}
				}
			}
		}
	}

	penthouse := newMonumentRoomDef(1003)
	leftWing := newMonumentRoomDef(1001)
	rightWing := newMonumentRoomDef(1002)
	definitions[52].setConnection(monDirUp, penthouse)    // GRIDROOM_TOP_CONNECT_INDEX = getRoomIndex(2, 2, 0)
	definitions[25].setConnection(monDirSouth, leftWing)  // GRIDROOM_LEFTWING_CONNECT_INDEX = getRoomIndex(0, 1, 0)
	definitions[29].setConnection(monDirSouth, rightWing) // GRIDROOM_RIGHTWING_CONNECT_INDEX = getRoomIndex(4, 1, 0)
	penthouse.claimed = true
	leftWing.claimed = true
	rightWing.claimed = true
	st.SourceRoom.isSource = true

	coreX := int(random.NextIntN(4))
	st.CoreRoomX = coreX
	st.CoreRoom = definitions[monumentRoomIndex(coreX, 0, 2)]
	st.CoreRoom.claimed = true
	st.CoreRoom.connections[monDirEast].claimed = true
	st.CoreRoom.connections[monDirNorth].claimed = true
	st.CoreRoom.connections[monDirEast].connections[monDirNorth].claimed = true
	st.CoreRoom.connections[monDirUp].claimed = true
	st.CoreRoom.connections[monDirEast].connections[monDirUp].claimed = true
	st.CoreRoom.connections[monDirNorth].connections[monDirUp].claimed = true
	st.CoreRoom.connections[monDirEast].connections[monDirNorth].connections[monDirUp].claimed = true

	roomList := make([]*monumentRoomDef, 0, 48)
	for _, def := range definitions {
		if def != nil {
			def.updateOpenings()
			roomList = append(roomList, def)
		}
	}
	penthouse.updateOpenings()

	// Util.shuffle(roomList, random)
	for i := len(roomList); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		roomList[i-1], roomList[j] = roomList[j], roomList[i-1]
	}

	scanCounter := 1
	for _, room := range roomList {
		closedCount := 0
		attempts := 0
		for closedCount < 2 && attempts < 5 {
			attempts++
			dir := int(random.NextIntN(6))
			if room.hasOpening[dir] {
				opp := monOppositeDir(dir)
				room.hasOpening[dir] = false
				room.connections[dir].hasOpening[opp] = false
				ok1 := room.findSource(scanCounter)
				scanCounter++
				ok2 := false
				if ok1 {
					ok2 = room.connections[dir].findSource(scanCounter)
					scanCounter++
				}
				if ok1 && ok2 {
					closedCount++
				} else {
					room.hasOpening[dir] = true
					room.connections[dir].hasOpening[opp] = true
				}
			}
		}
	}

	roomList = append(roomList, penthouse, leftWing, rightWing)
	return roomList
}

// BuildOceanMonumentStart constructs an OceanMonumentStart (MonumentBuilding) for chunk (sx, sz).
func BuildOceanMonumentStart(seed int64, sx, sz int32) *OceanMonumentStart {
	random := worldgen.NewLegacy(0)
	random.SetLargeFeatureSeed(seed, int(sx), int(sz))
	orientation := shHorizontalDirs[int(random.NextIntN(4))]
	startX := int(sx)*16 - 29
	startZ := int(sz)*16 - 29
	piece := newScatteredPiece(startX, 39, startZ, 58, 23, 58, orientation)

	st := &OceanMonumentStart{
		ChunkX: sx,
		ChunkZ: sz,
		Piece:  piece,
	}

	roomList := st.generateRoomGraph(random)
	st.SourceRoom.claimed = true
	st.ChildPieces = append(st.ChildPieces, monumentChildPiece{
		kind:    monumentPieceEntryRoom,
		piece:   newMonumentRoomPiece(orientation, st.SourceRoom, 1, 1, 1),
		roomDef: st.SourceRoom,
	})
	st.ChildPieces = append(st.ChildPieces, monumentChildPiece{
		kind:    monumentPieceCoreRoom,
		piece:   newMonumentRoomPiece(orientation, st.CoreRoom, 2, 2, 2),
		roomDef: st.CoreRoom,
	})

	for _, room := range roomList {
		if !room.claimed && !room.isSpecial() {
			for i := range monumentRoomFitters {
				if monumentRoomFitters[i].fits(room) {
					st.ChildPieces = append(st.ChildPieces, monumentRoomFitters[i].create(orientation, room, random))
					break
				}
			}
		}
	}

	ox, oy, oz := st.Piece.worldX(9, 22), st.Piece.worldY(0), st.Piece.worldZ(9, 22)
	for i := range st.ChildPieces {
		st.ChildPieces[i].piece.box = msBoxOffset(st.ChildPieces[i].piece.box, ox, oy, oz)
	}

	leftWingBox := msBoxFromCorners(
		st.Piece.worldX(1, 1), st.Piece.worldY(1), st.Piece.worldZ(1, 1),
		st.Piece.worldX(23, 21), st.Piece.worldY(8), st.Piece.worldZ(23, 21),
	)
	rightWingBox := msBoxFromCorners(
		st.Piece.worldX(34, 1), st.Piece.worldY(1), st.Piece.worldZ(34, 1),
		st.Piece.worldX(56, 21), st.Piece.worldY(8), st.Piece.worldZ(56, 21),
	)
	penthouseBox := msBoxFromCorners(
		st.Piece.worldX(22, 22), st.Piece.worldY(13), st.Piece.worldZ(22, 22),
		st.Piece.worldX(35, 35), st.Piece.worldY(17), st.Piece.worldZ(35, 35),
	)

	wingRoll := int(random.NextInt())
	st.ChildPieces = append(st.ChildPieces, monumentChildPiece{
		kind:       monumentPieceWingRoom,
		piece:      scatteredPiece{orientation: orientation, box: leftWingBox, heightPosition: -1},
		mainDesign: wingRoll & 1,
	})
	wingRoll++
	st.ChildPieces = append(st.ChildPieces, monumentChildPiece{
		kind:       monumentPieceWingRoom,
		piece:      scatteredPiece{orientation: orientation, box: rightWingBox, heightPosition: -1},
		mainDesign: wingRoll & 1,
	})
	st.ChildPieces = append(st.ChildPieces, monumentChildPiece{
		kind:  monumentPiecePenthouse,
		piece: scatteredPiece{orientation: orientation, box: penthouseBox, heightPosition: -1},
	})

	return st
}

// OceanMonumentGenerationPoint checks if (sx, sz) is a valid OceanMonument start chunk.
func OceanMonumentGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, sx, sz int32) (*OceanMonumentStart, error) {
	if sets == nil {
		return nil, nil
	}
	set := sets.Sets["minecraft:ocean_monuments"]
	if set == nil || !set.IsStartChunk(seed, sx, sz) {
		return nil, nil
	}
	stub, ok := FindStructureSetStart(od, sets, "minecraft:ocean_monuments", seed, sx, sz)
	if !ok || stub == nil {
		return nil, nil
	}
	return BuildOceanMonumentStart(seed, sx, sz), nil
}

type monumentPalette struct {
	baseGray   uint16
	baseLight  uint16
	baseBlack  uint16
	dotDeco    uint16
	lampBlock  uint16
	goldBlock  uint16
	waterState uint16
	spongeWet  uint16
}

func getMonumentPalette() monumentPalette {
	baseGray, _ := nameToStateID("minecraft:prismarine", nil)
	baseLight, _ := nameToStateID("minecraft:prismarine_bricks", nil)
	baseBlack, _ := nameToStateID("minecraft:dark_prismarine", nil)
	lampBlock, _ := nameToStateID("minecraft:sea_lantern", nil)
	goldBlock, _ := nameToStateID("minecraft:gold_block", nil)
	waterState, _ := nameToStateID("minecraft:water", map[string]string{"level": "0"})
	spongeWet, _ := nameToStateID("minecraft:wet_sponge", nil)
	return monumentPalette{
		baseGray:   baseGray,
		baseLight:  baseLight,
		baseBlack:  baseBlack,
		dotDeco:    baseLight,
		lampBlock:  lampBlock,
		goldBlock:  goldBlock,
		waterState: waterState,
		spongeWet:  spongeWet,
	}
}

func (p *scatteredPiece) generateWaterBox(region *decorationRegion, chunkBox msBox, x0, y0, z0, x1, y1, z1 int, waterState uint16) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			for z := z0; z <= z1; z++ {
				cur := p.getBlock(region, chunkBox, x, y, z)
				if isWaterState(cur) {
					continue
				}
				if st, ok := stateByID(cur); ok {
					if st.Name == "minecraft:ice" || st.Name == "minecraft:packed_ice" || st.Name == "minecraft:blue_ice" {
						continue
					}
				}
				if p.worldY(y) >= 63 && cur != waterState {
					p.placeBlock(region, chunkBox, StateAir, x, y, z)
				} else {
					p.placeBlock(region, chunkBox, waterState, x, y, z)
				}
			}
		}
	}
}

func (p *scatteredPiece) generateDefaultFloor(region *decorationRegion, chunkBox msBox, xOff, zOff int, hasDownOpening bool, pal monumentPalette) {
	if hasDownOpening {
		p.generateBox(region, chunkBox, xOff+0, 0, zOff+0, xOff+2, 0, zOff+8-1, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, xOff+5, 0, zOff+0, xOff+8-1, 0, zOff+8-1, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, xOff+3, 0, zOff+0, xOff+4, 0, zOff+2, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, xOff+3, 0, zOff+5, xOff+4, 0, zOff+8-1, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, xOff+3, 0, zOff+2, xOff+4, 0, zOff+2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+3, 0, zOff+5, xOff+4, 0, zOff+5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+2, 0, zOff+3, xOff+2, 0, zOff+4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+5, 0, zOff+3, xOff+5, 0, zOff+4, pal.baseLight, pal.baseLight, false)
	} else {
		p.generateBox(region, chunkBox, xOff+0, 0, zOff+0, xOff+8-1, 0, zOff+8-1, pal.baseGray, pal.baseGray, false)
	}
}

func (p *scatteredPiece) generateBoxOnFillOnly(region *decorationRegion, chunkBox msBox, x0, y0, z0, x1, y1, z1 int, state, waterState uint16) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			for z := z0; z <= z1; z++ {
				if p.getBlock(region, chunkBox, x, y, z) == waterState {
					p.placeBlock(region, chunkBox, state, x, y, z)
				}
			}
		}
	}
}

func (p *scatteredPiece) chunkIntersects(chunkBox msBox, x0, z0, x1, z1 int) bool {
	wx0, wz0 := p.worldX(x0, z0), p.worldZ(x0, z0)
	wx1, wz1 := p.worldX(x1, z1), p.worldZ(x1, z1)
	minX, maxX := wx0, wx1
	if minX > maxX {
		minX, maxX = maxX, minX
	}
	minZ, maxZ := wz0, wz1
	if minZ > maxZ {
		minZ, maxZ = maxZ, minZ
	}
	return chunkBox.maxX >= minX && chunkBox.minX <= maxX && chunkBox.maxZ >= minZ && chunkBox.minZ <= maxZ
}

func (p *scatteredPiece) spawnElder(region *decorationRegion, chunkBox msBox, x, y, z int) {
	wx, wy, wz := p.worldX(x, z), p.worldY(y), p.worldZ(x, z)
	if msBoxContains(chunkBox, wx, wy, wz) {
		region.addStructureEntity(StructureEntity{
			ID:                  "minecraft:elder_guardian",
			X:                   float64(wx) + 0.5,
			Y:                   float64(wy),
			Z:                   float64(wz) + 0.5,
			BlockX:              wx,
			BlockY:              wy,
			BlockZ:              wz,
			PersistenceRequired: true,
		})
	}
}

func (p *scatteredPiece) spawnGuardian(region *decorationRegion, chunkBox msBox, x, y, z int) {
	wx, wy, wz := p.worldX(x, z), p.worldY(y), p.worldZ(x, z)
	if msBoxContains(chunkBox, wx, wy, wz) {
		region.addStructureEntity(StructureEntity{
			ID:                  "minecraft:guardian",
			X:                   float64(wx) + 0.5,
			Y:                   float64(wy),
			Z:                   float64(wz) + 0.5,
			BlockX:              wx,
			BlockY:              wy,
			BlockZ:              wz,
			PersistenceRequired: true,
		})
	}
}

func postProcessOceanMonument(region *decorationRegion, st *OceanMonumentStart, chunkBox msBox, random worldgen.RandomSource) {
	p := &st.Piece
	pal := getMonumentPalette()

	waterHeight := 64 - p.box.minY
	p.generateWaterBox(region, chunkBox, 0, 0, 0, 58, waterHeight, 58, pal.waterState)

	p.monumentGenerateWing(false, 0, region, chunkBox, pal)
	p.monumentGenerateWing(true, 33, region, chunkBox, pal)
	p.monumentGenerateEntranceArchs(region, chunkBox, pal)
	p.monumentGenerateEntranceWall(region, chunkBox, pal)
	p.monumentGenerateRoofPiece(region, chunkBox, pal)
	p.monumentGenerateLowerWall(region, chunkBox, pal)
	p.monumentGenerateMiddleWall(region, chunkBox, pal)
	p.monumentGenerateUpperWall(region, chunkBox, pal)

	for gx := 0; gx < 7; gx++ {
		for gz := 0; gz < 7; {
			if gz == 0 && gx == 3 {
				gz = 6
			}
			bx := gx * 9
			bz := gz * 9
			for dx := 0; dx < 4; dx++ {
				for dz := 0; dz < 4; dz++ {
					p.placeBlock(region, chunkBox, pal.baseLight, bx+dx, 0, bz+dz)
					p.fillColumnDown(region, chunkBox, pal.baseLight, bx+dx, -1, bz+dz)
				}
			}
			if gx != 0 && gx != 6 {
				gz += 6
			} else {
				gz++
			}
		}
	}

	for i := 0; i < 5; i++ {
		p.generateWaterBox(region, chunkBox, -1-i, i*2, -1-i, -1-i, 23, 58+i, pal.waterState)
		p.generateWaterBox(region, chunkBox, 58+i, i*2, -1-i, 58+i, 23, 58+i, pal.waterState)
		p.generateWaterBox(region, chunkBox, 0-i, i*2, -1-i, 57+i, 23, -1-i, pal.waterState)
		p.generateWaterBox(region, chunkBox, 0-i, i*2, 58+i, 57+i, 23, 58+i, pal.waterState)
	}

	for i := range st.ChildPieces {
		if msBoxesIntersect(st.ChildPieces[i].piece.box, chunkBox) {
			st.ChildPieces[i].postProcess(region, random, chunkBox, pal)
		}
	}
}

// PlaceOceanMonumentsForChunk places all OceanMonument starts intersecting chunk (chunkX, chunkZ).
func PlaceOceanMonumentsForChunk(region *decorationRegion, starts []*OceanMonumentStart, seed int64, chunkX, chunkZ int32) {
	if len(starts) == 0 {
		return
	}
	stateByIDOnce.Do(buildStateTable)
	chunkBox := msChunkBox(chunkX, chunkZ)

	type startCandidate struct {
		start *OceanMonumentStart
		key   int64
	}
	var candidates []startCandidate
	var set fastutilLongSet
	for _, st := range starts {
		if !msBoxesIntersect(st.Piece.box, chunkBox) {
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
	random.SetFeatureSeed(decorationSeed, worldgen.StructureIndexInStep("minecraft:monument"), 4)

	for _, key := range set.elements() {
		for _, cand := range candidates {
			if cand.key == key {
				postProcessOceanMonument(region, cand.start, chunkBox, random)
				recordStructureStartInRegion(region, oceanMonumentStartRecord(cand.start))
				break
			}
		}
	}
}
