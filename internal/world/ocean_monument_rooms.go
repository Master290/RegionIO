package world

import (
	"regionio/internal/worldgen"
)

// ocean_monument_rooms.go ports OceanMonumentPieces exterior wing/wall/roof
// builders and interior room piece builders from vanilla 26.1.2 bytecode.

func (p *scatteredPiece) monumentGenerateWing(isRight bool, xOff int, region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if !p.chunkIntersects(chunkBox, xOff, 0, xOff+23, 20) {
		return
	}
	p.generateBox(region, chunkBox, xOff+0, 0, 0, xOff+24, 0, 20, pal.baseGray, pal.baseGray, false)
	p.generateWaterBox(region, chunkBox, xOff+0, 1, 0, xOff+24, 10, 20, pal.waterState)
	for i := 0; i < 4; i++ {
		p.generateBox(region, chunkBox, xOff+i, i+1, i, xOff+i, i+1, 20, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+i+7, i+5, i+7, xOff+i+7, i+5, 20, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+17-i, i+5, i+7, xOff+17-i, i+5, 20, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+24-i, i+1, i, xOff+24-i, i+1, 20, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+i+1, i+1, i, xOff+23-i, i+1, i, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, xOff+i+8, i+5, i+7, xOff+16-i, i+5, i+7, pal.baseLight, pal.baseLight, false)
	}
	p.generateBox(region, chunkBox, xOff+4, 4, 4, xOff+6, 4, 20, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, xOff+7, 4, 4, xOff+17, 4, 6, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, xOff+18, 4, 4, xOff+20, 4, 20, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, xOff+11, 8, 11, xOff+13, 8, 20, pal.baseGray, pal.baseGray, false)
	p.placeBlock(region, chunkBox, pal.dotDeco, xOff+12, 9, 12)
	p.placeBlock(region, chunkBox, pal.dotDeco, xOff+12, 9, 15)
	p.placeBlock(region, chunkBox, pal.dotDeco, xOff+12, 9, 18)

	var x1, x2 int
	if isRight {
		x1 = xOff + 19
		x2 = xOff + 5
	} else {
		x1 = xOff + 5
		x2 = xOff + 19
	}
	for z := 20; z >= 5; z -= 3 {
		p.placeBlock(region, chunkBox, pal.dotDeco, x1, 5, z)
	}
	for z := 19; z >= 7; z -= 3 {
		p.placeBlock(region, chunkBox, pal.dotDeco, x2, 5, z)
	}
	for i := 0; i < 4; i++ {
		var dx int
		if isRight {
			dx = xOff + 24 - (17 - i*3)
		} else {
			dx = xOff + 17 - i*3
		}
		p.placeBlock(region, chunkBox, pal.dotDeco, dx, 5, 5)
	}
	p.placeBlock(region, chunkBox, pal.dotDeco, x2, 5, 5)
	p.generateBox(region, chunkBox, xOff+11, 1, 12, xOff+13, 7, 12, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, xOff+12, 1, 11, xOff+12, 7, 13, pal.baseGray, pal.baseGray, false)
}

func (p *scatteredPiece) monumentGenerateEntranceArchs(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if !p.chunkIntersects(chunkBox, 22, 5, 35, 17) {
		return
	}
	p.generateWaterBox(region, chunkBox, 25, 0, 0, 32, 8, 20, pal.waterState)
	for i := 0; i < 4; i++ {
		z := 5 + i*4
		p.generateBox(region, chunkBox, 24, 2, z, 24, 4, z, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 22, 4, z, 23, 4, z, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.baseLight, 25, 5, z)
		p.placeBlock(region, chunkBox, pal.baseLight, 26, 6, z)
		p.placeBlock(region, chunkBox, pal.lampBlock, 26, 5, z)
		p.generateBox(region, chunkBox, 33, 2, z, 33, 4, z, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 34, 4, z, 35, 4, z, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.baseLight, 32, 5, z)
		p.placeBlock(region, chunkBox, pal.baseLight, 31, 6, z)
		p.placeBlock(region, chunkBox, pal.lampBlock, 31, 5, z)
		p.generateBox(region, chunkBox, 27, 6, z, 30, 6, z, pal.baseGray, pal.baseGray, false)
	}
}

func (p *scatteredPiece) monumentGenerateEntranceWall(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if !p.chunkIntersects(chunkBox, 15, 20, 42, 21) {
		return
	}
	p.generateBox(region, chunkBox, 15, 0, 21, 42, 0, 21, pal.baseGray, pal.baseGray, false)
	p.generateWaterBox(region, chunkBox, 26, 1, 21, 31, 3, 21, pal.waterState)
	p.generateBox(region, chunkBox, 21, 12, 21, 36, 12, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 17, 11, 21, 40, 11, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 16, 10, 21, 41, 10, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 15, 7, 21, 42, 9, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 16, 6, 21, 41, 6, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 17, 5, 21, 40, 5, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 21, 4, 21, 36, 4, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 22, 3, 21, 26, 3, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 31, 3, 21, 35, 3, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 23, 2, 21, 25, 2, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 32, 2, 21, 34, 2, 21, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 28, 4, 20, 29, 4, 21, pal.baseLight, pal.baseLight, false)
	p.placeBlock(region, chunkBox, pal.baseLight, 27, 3, 21)
	p.placeBlock(region, chunkBox, pal.baseLight, 30, 3, 21)
	p.placeBlock(region, chunkBox, pal.baseLight, 26, 2, 21)
	p.placeBlock(region, chunkBox, pal.baseLight, 31, 2, 21)
	p.placeBlock(region, chunkBox, pal.baseLight, 25, 1, 21)
	p.placeBlock(region, chunkBox, pal.baseLight, 32, 1, 21)
	for i := 0; i < 7; i++ {
		p.placeBlock(region, chunkBox, pal.baseBlack, 28-i, 6+i, 21)
		p.placeBlock(region, chunkBox, pal.baseBlack, 29+i, 6+i, 21)
	}
	for i := 0; i < 4; i++ {
		p.placeBlock(region, chunkBox, pal.baseBlack, 28-i, 9+i, 21)
		p.placeBlock(region, chunkBox, pal.baseBlack, 29+i, 9+i, 21)
	}
	p.placeBlock(region, chunkBox, pal.baseBlack, 28, 12, 21)
	p.placeBlock(region, chunkBox, pal.baseBlack, 29, 12, 21)
	for i := 0; i < 3; i++ {
		p.placeBlock(region, chunkBox, pal.baseBlack, 22-i*2, 8, 21)
		p.placeBlock(region, chunkBox, pal.baseBlack, 22-i*2, 9, 21)
		p.placeBlock(region, chunkBox, pal.baseBlack, 35+i*2, 8, 21)
		p.placeBlock(region, chunkBox, pal.baseBlack, 35+i*2, 9, 21)
	}
	p.generateWaterBox(region, chunkBox, 15, 13, 21, 42, 15, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 15, 1, 21, 15, 6, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 16, 1, 21, 16, 5, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 17, 1, 21, 20, 4, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 21, 1, 21, 21, 3, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 22, 1, 21, 22, 2, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 23, 1, 21, 24, 1, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 42, 1, 21, 42, 6, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 41, 1, 21, 41, 5, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 37, 1, 21, 40, 4, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 36, 1, 21, 36, 3, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 33, 1, 21, 34, 1, 21, pal.waterState)
	p.generateWaterBox(region, chunkBox, 35, 1, 21, 35, 2, 21, pal.waterState)
}

func (p *scatteredPiece) monumentGenerateRoofPiece(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if !p.chunkIntersects(chunkBox, 21, 21, 36, 36) {
		return
	}
	p.generateBox(region, chunkBox, 21, 0, 22, 36, 0, 36, pal.baseGray, pal.baseGray, false)
	p.generateWaterBox(region, chunkBox, 21, 1, 22, 36, 23, 36, pal.waterState)
	for i := 0; i < 4; i++ {
		p.generateBox(region, chunkBox, 21+i, 13+i, 21+i, 36-i, 13+i, 21+i, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 21+i, 13+i, 36-i, 36-i, 13+i, 36-i, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 21+i, 13+i, 22+i, 21+i, 13+i, 35-i, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 36-i, 13+i, 22+i, 36-i, 13+i, 35-i, pal.baseLight, pal.baseLight, false)
	}
	p.generateBox(region, chunkBox, 25, 16, 25, 32, 16, 32, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 25, 17, 25, 25, 19, 25, pal.baseLight, pal.baseLight, false)
	p.generateBox(region, chunkBox, 32, 17, 25, 32, 19, 25, pal.baseLight, pal.baseLight, false)
	p.generateBox(region, chunkBox, 25, 17, 32, 25, 19, 32, pal.baseLight, pal.baseLight, false)
	p.generateBox(region, chunkBox, 32, 17, 32, 32, 19, 32, pal.baseLight, pal.baseLight, false)
	p.placeBlock(region, chunkBox, pal.baseLight, 26, 20, 26)
	p.placeBlock(region, chunkBox, pal.baseLight, 27, 21, 27)
	p.placeBlock(region, chunkBox, pal.lampBlock, 27, 20, 27)
	p.placeBlock(region, chunkBox, pal.baseLight, 26, 20, 31)
	p.placeBlock(region, chunkBox, pal.baseLight, 27, 21, 30)
	p.placeBlock(region, chunkBox, pal.lampBlock, 27, 20, 30)
	p.placeBlock(region, chunkBox, pal.baseLight, 31, 20, 31)
	p.placeBlock(region, chunkBox, pal.baseLight, 30, 21, 30)
	p.placeBlock(region, chunkBox, pal.lampBlock, 30, 20, 30)
	p.placeBlock(region, chunkBox, pal.baseLight, 31, 20, 26)
	p.placeBlock(region, chunkBox, pal.baseLight, 30, 21, 27)
	p.placeBlock(region, chunkBox, pal.lampBlock, 30, 20, 27)
	p.generateBox(region, chunkBox, 28, 21, 27, 29, 21, 27, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 27, 21, 28, 27, 21, 29, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 28, 21, 30, 29, 21, 30, pal.baseGray, pal.baseGray, false)
	p.generateBox(region, chunkBox, 30, 21, 28, 30, 21, 29, pal.baseGray, pal.baseGray, false)
}

func (p *scatteredPiece) monumentGenerateLowerWall(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if p.chunkIntersects(chunkBox, 0, 21, 6, 58) {
		p.generateBox(region, chunkBox, 0, 0, 21, 6, 0, 57, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 0, 1, 21, 6, 7, 57, pal.waterState)
		p.generateBox(region, chunkBox, 4, 4, 21, 6, 4, 53, pal.baseGray, pal.baseGray, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, i, i+1, 21, i, i+1, 57-i, pal.baseLight, pal.baseLight, false)
		}
		for z := 23; z < 53; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 5, 5, z)
		}
		p.placeBlock(region, chunkBox, pal.dotDeco, 5, 5, 52)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, i, i+1, 21, i, i+1, 57-i, pal.baseLight, pal.baseLight, false)
		}
		p.generateBox(region, chunkBox, 4, 1, 52, 6, 3, 52, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 5, 1, 51, 5, 3, 53, pal.baseGray, pal.baseGray, false)
	}
	if p.chunkIntersects(chunkBox, 51, 21, 58, 58) {
		p.generateBox(region, chunkBox, 51, 0, 21, 57, 0, 57, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 51, 1, 21, 57, 7, 57, pal.waterState)
		p.generateBox(region, chunkBox, 51, 4, 21, 53, 4, 53, pal.baseGray, pal.baseGray, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, 57-i, i+1, 21, 57-i, i+1, 57-i, pal.baseLight, pal.baseLight, false)
		}
		for z := 23; z < 53; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 52, 5, z)
		}
		p.placeBlock(region, chunkBox, pal.dotDeco, 52, 5, 52)
		p.generateBox(region, chunkBox, 51, 1, 52, 53, 3, 52, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 52, 1, 51, 52, 3, 53, pal.baseGray, pal.baseGray, false)
	}
	if p.chunkIntersects(chunkBox, 0, 51, 57, 57) {
		p.generateBox(region, chunkBox, 7, 0, 51, 50, 0, 57, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 7, 1, 51, 50, 10, 57, pal.waterState)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, i+1, i+1, 57-i, 56-i, i+1, 57-i, pal.baseLight, pal.baseLight, false)
		}
	}
}

func (p *scatteredPiece) monumentGenerateMiddleWall(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if p.chunkIntersects(chunkBox, 7, 21, 13, 50) {
		p.generateBox(region, chunkBox, 7, 0, 21, 13, 0, 50, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 7, 1, 21, 13, 10, 50, pal.waterState)
		p.generateBox(region, chunkBox, 11, 8, 21, 13, 8, 53, pal.baseGray, pal.baseGray, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, i+7, i+5, 21, i+7, i+5, 54, pal.baseLight, pal.baseLight, false)
		}
		for z := 21; z <= 45; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 12, 9, z)
		}
	}
	if p.chunkIntersects(chunkBox, 44, 21, 50, 54) {
		p.generateBox(region, chunkBox, 44, 0, 21, 50, 0, 50, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 44, 1, 21, 50, 10, 50, pal.waterState)
		p.generateBox(region, chunkBox, 44, 8, 21, 46, 8, 53, pal.baseGray, pal.baseGray, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, 50-i, i+5, 21, 50-i, i+5, 54, pal.baseLight, pal.baseLight, false)
		}
		for z := 21; z <= 45; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 45, 9, z)
		}
	}
	if p.chunkIntersects(chunkBox, 8, 44, 49, 54) {
		p.generateBox(region, chunkBox, 14, 0, 44, 43, 0, 50, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 14, 1, 44, 43, 10, 50, pal.waterState)
		for x := 12; x <= 45; x += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, x, 9, 45)
			p.placeBlock(region, chunkBox, pal.dotDeco, x, 9, 52)
			if x == 12 || x == 18 || x == 24 || x == 33 || x == 39 || x == 45 {
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 9, 47)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 9, 50)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 10, 45)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 10, 46)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 10, 51)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 10, 52)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 11, 47)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 11, 50)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 12, 48)
				p.placeBlock(region, chunkBox, pal.dotDeco, x, 12, 49)
			}
		}
		for i := 0; i < 3; i++ {
			p.generateBox(region, chunkBox, 8+i, 5+i, 54, 49-i, 5+i, 54, pal.baseGray, pal.baseGray, false)
		}
		p.generateBox(region, chunkBox, 11, 8, 54, 46, 8, 54, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 14, 8, 44, 43, 8, 53, pal.baseGray, pal.baseGray, false)
	}
}

func (p *scatteredPiece) monumentGenerateUpperWall(region *decorationRegion, chunkBox msBox, pal monumentPalette) {
	if p.chunkIntersects(chunkBox, 14, 21, 20, 43) {
		p.generateBox(region, chunkBox, 14, 0, 21, 20, 0, 43, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 14, 1, 22, 20, 14, 43, pal.waterState)
		p.generateBox(region, chunkBox, 18, 12, 22, 20, 12, 39, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 18, 12, 21, 20, 12, 21, pal.baseLight, pal.baseLight, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, i+14, i+9, 21, i+14, i+9, 43-i, pal.baseLight, pal.baseLight, false)
		}
		for z := 23; z <= 39; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 19, 13, z)
		}
	}
	if p.chunkIntersects(chunkBox, 37, 21, 43, 43) {
		p.generateBox(region, chunkBox, 37, 0, 21, 43, 0, 43, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 37, 1, 22, 43, 14, 43, pal.waterState)
		p.generateBox(region, chunkBox, 37, 12, 22, 39, 12, 39, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 37, 12, 21, 39, 12, 21, pal.baseLight, pal.baseLight, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, 43-i, i+9, 21, 43-i, i+9, 43-i, pal.baseLight, pal.baseLight, false)
		}
		for z := 23; z <= 39; z += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, 38, 13, z)
		}
	}
	if p.chunkIntersects(chunkBox, 15, 37, 42, 43) {
		p.generateBox(region, chunkBox, 21, 0, 37, 36, 0, 43, pal.baseGray, pal.baseGray, false)
		p.generateWaterBox(region, chunkBox, 21, 1, 37, 36, 14, 43, pal.waterState)
		p.generateBox(region, chunkBox, 21, 12, 37, 36, 12, 39, pal.baseGray, pal.baseGray, false)
		for i := 0; i < 4; i++ {
			p.generateBox(region, chunkBox, 15+i, i+9, 43-i, 42-i, i+9, 43-i, pal.baseLight, pal.baseLight, false)
		}
		for x := 21; x <= 36; x += 3 {
			p.placeBlock(region, chunkBox, pal.dotDeco, x, 13, 38)
		}
	}
}

func (c *monumentChildPiece) postProcess(region *decorationRegion, random worldgen.RandomSource, chunkBox msBox, pal monumentPalette) {
	p := &c.piece
	r := c.roomDef
	switch c.kind {
	case monumentPieceEntryRoom:
		p.generateBox(region, chunkBox, 0, 3, 0, 2, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 3, 0, 7, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 2, 0, 1, 2, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 2, 0, 7, 2, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 1, 0, 0, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 1, 0, 7, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 1, 7, 7, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 0, 2, 3, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 0, 6, 3, 0, pal.baseLight, pal.baseLight, false)
		if r.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.waterState)
		}
		if r.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 3, 1, 2, 4, pal.waterState)
		}
		if r.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 6, 1, 3, 7, 2, 4, pal.waterState)
		}

	case monumentPieceCoreRoom:
		p.generateBoxOnFillOnly(region, chunkBox, 1, 8, 0, 14, 8, 14, pal.baseGray, pal.waterState)
		p.generateBox(region, chunkBox, 0, 7, 0, 0, 7, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 15, 7, 0, 15, 7, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 7, 0, 15, 7, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 7, 15, 14, 7, 15, pal.baseLight, pal.baseLight, false)
		for y := 1; y <= 6; y++ {
			st := pal.baseLight
			if y == 2 || y == 6 {
				st = pal.baseGray
			}
			for x := 0; x <= 15; x += 15 {
				p.generateBox(region, chunkBox, x, y, 0, x, y, 1, st, st, false)
				p.generateBox(region, chunkBox, x, y, 6, x, y, 9, st, st, false)
				p.generateBox(region, chunkBox, x, y, 14, x, y, 15, st, st, false)
			}
			p.generateBox(region, chunkBox, 1, y, 0, 1, y, 0, st, st, false)
			p.generateBox(region, chunkBox, 6, y, 0, 9, y, 0, st, st, false)
			p.generateBox(region, chunkBox, 14, y, 0, 14, y, 0, st, st, false)
			p.generateBox(region, chunkBox, 1, y, 15, 14, y, 15, st, st, false)
		}
		p.generateBox(region, chunkBox, 6, 3, 6, 9, 6, 9, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 7, 4, 7, 8, 5, 8, pal.goldBlock, pal.goldBlock, false)
		for y := 3; y <= 6; y += 3 {
			for x := 6; x <= 9; x += 3 {
				p.placeBlock(region, chunkBox, pal.lampBlock, x, y, 6)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, y, 9)
			}
		}
		p.generateBox(region, chunkBox, 5, 1, 6, 5, 2, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 9, 5, 2, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 1, 6, 10, 2, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 1, 9, 10, 2, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 1, 5, 6, 2, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 1, 5, 9, 2, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 1, 10, 6, 2, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 1, 10, 9, 2, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 2, 5, 5, 6, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 2, 10, 5, 6, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 2, 5, 10, 6, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 2, 10, 10, 6, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 7, 1, 5, 7, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 7, 1, 10, 7, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 7, 9, 5, 7, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 7, 9, 10, 7, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 7, 5, 6, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 7, 10, 6, 7, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 7, 5, 14, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 7, 10, 14, 7, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 1, 2, 2, 1, 3, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 1, 2, 3, 1, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 13, 1, 2, 13, 1, 3, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 12, 1, 2, 12, 1, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 1, 12, 2, 1, 13, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 1, 13, 3, 1, 13, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 13, 1, 12, 13, 1, 13, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 12, 1, 13, 12, 1, 13, pal.baseLight, pal.baseLight, false)
		p.spawnGuardian(region, chunkBox, 7, 2, 7)
		p.spawnGuardian(region, chunkBox, 8, 2, 8)

	case monumentPiecePenthouse:
		p.generateBox(region, chunkBox, 2, -1, 2, 11, -1, 11, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, -1, 0, 1, -1, 11, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 12, -1, 0, 13, -1, 11, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 2, -1, 0, 11, -1, 1, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 2, -1, 12, 11, -1, 13, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 0, 0, 0, 0, 0, 13, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 13, 0, 0, 13, 0, 13, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 0, 0, 12, 0, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 0, 13, 12, 0, 13, pal.baseLight, pal.baseLight, false)
		for i := 2; i <= 11; i += 3 {
			p.placeBlock(region, chunkBox, pal.lampBlock, 0, 0, i)
			p.placeBlock(region, chunkBox, pal.lampBlock, 13, 0, i)
			p.placeBlock(region, chunkBox, pal.lampBlock, i, 0, 0)
		}
		p.generateBox(region, chunkBox, 2, 0, 3, 4, 0, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 0, 3, 11, 0, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 4, 0, 9, 9, 0, 11, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.baseLight, 5, 0, 8)
		p.placeBlock(region, chunkBox, pal.baseLight, 8, 0, 8)
		p.placeBlock(region, chunkBox, pal.baseLight, 10, 0, 10)
		p.placeBlock(region, chunkBox, pal.baseLight, 3, 0, 10)
		p.generateBox(region, chunkBox, 3, 0, 3, 3, 0, 7, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 10, 0, 3, 10, 0, 7, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 6, 0, 10, 7, 0, 10, pal.baseBlack, pal.baseBlack, false)
		x := 3
		for i := 0; i < 2; i++ {
			for z := 2; z <= 8; z += 3 {
				p.generateBox(region, chunkBox, x, 0, z, x, 2, z, pal.baseLight, pal.baseLight, false)
			}
			x = 10
		}
		p.generateBox(region, chunkBox, 5, 0, 10, 5, 2, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 8, 0, 10, 8, 2, 10, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, -1, 7, 7, -1, 8, pal.baseBlack, pal.baseBlack, false)
		p.generateWaterBox(region, chunkBox, 6, -1, 3, 7, -1, 4, pal.waterState)
		p.spawnElder(region, chunkBox, 6, 1, 6)

	case monumentPieceWingRoom:
		if c.mainDesign == 0 {
			for i := 0; i < 4; i++ {
				p.generateBox(region, chunkBox, 10-i, 3-i, 20-i, 12+i, 3-i, 20, pal.baseLight, pal.baseLight, false)
			}
			p.generateBox(region, chunkBox, 7, 0, 6, 15, 0, 16, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 0, 6, 6, 3, 20, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 16, 0, 6, 16, 3, 20, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 1, 7, 7, 1, 20, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 15, 1, 7, 15, 1, 20, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 1, 6, 9, 3, 6, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 13, 1, 6, 15, 3, 6, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 8, 1, 7, 9, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 13, 1, 7, 14, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 9, 0, 5, 13, 0, 5, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 10, 0, 7, 12, 0, 7, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 8, 0, 10, 8, 0, 12, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 14, 0, 10, 14, 0, 12, pal.baseBlack, pal.baseBlack, false)
			for z := 18; z >= 7; z -= 3 {
				p.placeBlock(region, chunkBox, pal.lampBlock, 6, 3, z)
				p.placeBlock(region, chunkBox, pal.lampBlock, 16, 3, z)
			}
			p.placeBlock(region, chunkBox, pal.lampBlock, 10, 0, 10)
			p.placeBlock(region, chunkBox, pal.lampBlock, 12, 0, 10)
			p.placeBlock(region, chunkBox, pal.lampBlock, 10, 0, 12)
			p.placeBlock(region, chunkBox, pal.lampBlock, 12, 0, 12)
			p.placeBlock(region, chunkBox, pal.lampBlock, 8, 3, 6)
			p.placeBlock(region, chunkBox, pal.lampBlock, 14, 3, 6)
			p.placeBlock(region, chunkBox, pal.baseLight, 4, 2, 4)
			p.placeBlock(region, chunkBox, pal.lampBlock, 4, 1, 4)
			p.placeBlock(region, chunkBox, pal.baseLight, 4, 0, 4)
			p.placeBlock(region, chunkBox, pal.baseLight, 18, 2, 4)
			p.placeBlock(region, chunkBox, pal.lampBlock, 18, 1, 4)
			p.placeBlock(region, chunkBox, pal.baseLight, 18, 0, 4)
			p.placeBlock(region, chunkBox, pal.baseLight, 4, 2, 18)
			p.placeBlock(region, chunkBox, pal.lampBlock, 4, 1, 18)
			p.placeBlock(region, chunkBox, pal.baseLight, 4, 0, 18)
			p.placeBlock(region, chunkBox, pal.baseLight, 18, 2, 18)
			p.placeBlock(region, chunkBox, pal.lampBlock, 18, 1, 18)
			p.placeBlock(region, chunkBox, pal.baseLight, 18, 0, 18)
			p.placeBlock(region, chunkBox, pal.baseLight, 9, 7, 20)
			p.placeBlock(region, chunkBox, pal.baseLight, 13, 7, 20)
			p.generateBox(region, chunkBox, 6, 0, 21, 7, 4, 21, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 15, 0, 21, 16, 4, 21, pal.baseLight, pal.baseLight, false)
			p.spawnElder(region, chunkBox, 11, 2, 16)
		} else if c.mainDesign == 1 {
			p.generateBox(region, chunkBox, 9, 3, 18, 13, 3, 20, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 9, 0, 18, 9, 2, 18, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 13, 0, 18, 13, 2, 18, pal.baseLight, pal.baseLight, false)
			x := 9
			for i := 0; i < 2; i++ {
				p.placeBlock(region, chunkBox, pal.baseLight, x, 6, 20)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, 5, 20)
				p.placeBlock(region, chunkBox, pal.baseLight, x, 4, 20)
				x = 13
			}
			p.generateBox(region, chunkBox, 7, 3, 7, 15, 3, 14, pal.baseLight, pal.baseLight, false)
			x = 10
			for i := 0; i < 2; i++ {
				p.generateBox(region, chunkBox, x, 0, 10, x, 6, 10, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, 0, 12, x, 6, 12, pal.baseLight, pal.baseLight, false)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, 0, 10)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, 0, 12)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, 4, 10)
				p.placeBlock(region, chunkBox, pal.lampBlock, x, 4, 12)
				x = 12
			}
			x = 8
			for i := 0; i < 2; i++ {
				p.generateBox(region, chunkBox, x, 0, 7, x, 2, 7, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, 0, 14, x, 2, 14, pal.baseLight, pal.baseLight, false)
				x = 14
			}
			p.generateBox(region, chunkBox, 8, 3, 8, 8, 3, 13, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 14, 3, 8, 14, 3, 13, pal.baseBlack, pal.baseBlack, false)
			p.spawnElder(region, chunkBox, 11, 5, 13)
		}

	case monumentPieceSimpleRoom:
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 0, 0, r.hasOpening[monDirDown], pal)
		}
		if r.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 4, 1, 6, 4, 6, pal.baseGray, pal.waterState)
		}
		centerPillar := c.mainDesign != 0 && random.NextBoolean() && !r.hasOpening[monDirDown] && !r.hasOpening[monDirUp] && r.countOpenings() > 1
		if c.mainDesign == 0 {
			p.generateBox(region, chunkBox, 0, 1, 0, 2, 1, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 3, 0, 2, 3, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 2, 0, 0, 2, 2, pal.baseGray, pal.baseGray, false)
			p.generateBox(region, chunkBox, 1, 2, 0, 2, 2, 0, pal.baseGray, pal.baseGray, false)
			p.placeBlock(region, chunkBox, pal.lampBlock, 1, 2, 1)
			p.generateBox(region, chunkBox, 5, 1, 0, 7, 1, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 5, 3, 0, 7, 3, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 2, 0, 7, 2, 2, pal.baseGray, pal.baseGray, false)
			p.generateBox(region, chunkBox, 5, 2, 0, 6, 2, 0, pal.baseGray, pal.baseGray, false)
			p.placeBlock(region, chunkBox, pal.lampBlock, 6, 2, 1)
			p.generateBox(region, chunkBox, 0, 1, 5, 2, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 3, 5, 2, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 2, 5, 0, 2, 7, pal.baseGray, pal.baseGray, false)
			p.generateBox(region, chunkBox, 1, 2, 7, 2, 2, 7, pal.baseGray, pal.baseGray, false)
			p.placeBlock(region, chunkBox, pal.lampBlock, 1, 2, 6)
			p.generateBox(region, chunkBox, 5, 1, 5, 7, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 5, 3, 5, 7, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 2, 5, 7, 2, 7, pal.baseGray, pal.baseGray, false)
			p.generateBox(region, chunkBox, 5, 2, 7, 6, 2, 7, pal.baseGray, pal.baseGray, false)
			p.placeBlock(region, chunkBox, pal.lampBlock, 6, 2, 6)
			if r.hasOpening[monDirSouth] {
				p.generateBox(region, chunkBox, 3, 3, 0, 4, 3, 0, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 3, 3, 0, 4, 3, 1, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 3, 2, 0, 4, 2, 0, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 3, 1, 0, 4, 1, 1, pal.baseLight, pal.baseLight, false)
			}
			if r.hasOpening[monDirNorth] {
				p.generateBox(region, chunkBox, 3, 3, 7, 4, 3, 7, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 3, 3, 6, 4, 3, 7, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 3, 2, 7, 4, 2, 7, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 3, 1, 6, 4, 1, 7, pal.baseLight, pal.baseLight, false)
			}
			if r.hasOpening[monDirWest] {
				p.generateBox(region, chunkBox, 0, 3, 3, 0, 3, 4, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 0, 3, 3, 1, 3, 4, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 0, 2, 3, 0, 2, 4, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 0, 1, 3, 1, 1, 4, pal.baseLight, pal.baseLight, false)
			}
			if r.hasOpening[monDirEast] {
				p.generateBox(region, chunkBox, 7, 3, 3, 7, 3, 4, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 6, 3, 3, 7, 3, 4, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 7, 2, 3, 7, 2, 4, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 6, 1, 3, 7, 1, 4, pal.baseLight, pal.baseLight, false)
			}
		} else if c.mainDesign == 1 {
			p.generateBox(region, chunkBox, 2, 1, 2, 2, 3, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 2, 1, 5, 2, 3, 5, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 5, 1, 5, 5, 3, 5, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 5, 1, 2, 5, 3, 2, pal.baseLight, pal.baseLight, false)
			p.placeBlock(region, chunkBox, pal.lampBlock, 2, 2, 2)
			p.placeBlock(region, chunkBox, pal.lampBlock, 2, 2, 5)
			p.placeBlock(region, chunkBox, pal.lampBlock, 5, 2, 5)
			p.placeBlock(region, chunkBox, pal.lampBlock, 5, 2, 2)
			p.generateBox(region, chunkBox, 0, 1, 0, 1, 3, 0, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 1, 1, 0, 3, 1, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 1, 7, 1, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 1, 6, 0, 3, 6, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 7, 7, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 1, 6, 7, 3, 6, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 0, 7, 3, 0, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 1, 1, 7, 3, 1, pal.baseLight, pal.baseLight, false)
			p.placeBlock(region, chunkBox, pal.baseGray, 1, 2, 0)
			p.placeBlock(region, chunkBox, pal.baseGray, 0, 2, 1)
			p.placeBlock(region, chunkBox, pal.baseGray, 1, 2, 7)
			p.placeBlock(region, chunkBox, pal.baseGray, 0, 2, 6)
			p.placeBlock(region, chunkBox, pal.baseGray, 6, 2, 7)
			p.placeBlock(region, chunkBox, pal.baseGray, 7, 2, 6)
			p.placeBlock(region, chunkBox, pal.baseGray, 6, 2, 0)
			p.placeBlock(region, chunkBox, pal.baseGray, 7, 2, 1)
			if !r.hasOpening[monDirSouth] {
				p.generateBox(region, chunkBox, 1, 3, 0, 6, 3, 0, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 1, 2, 0, 6, 2, 0, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 1, 1, 0, 6, 1, 0, pal.baseLight, pal.baseLight, false)
			}
			if !r.hasOpening[monDirNorth] {
				p.generateBox(region, chunkBox, 1, 3, 7, 6, 3, 7, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 1, 2, 7, 6, 2, 7, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 1, 1, 7, 6, 1, 7, pal.baseLight, pal.baseLight, false)
			}
			if !r.hasOpening[monDirWest] {
				p.generateBox(region, chunkBox, 0, 3, 1, 0, 3, 6, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 0, 2, 1, 0, 2, 6, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 0, 1, 1, 0, 1, 6, pal.baseLight, pal.baseLight, false)
			}
			if !r.hasOpening[monDirEast] {
				p.generateBox(region, chunkBox, 7, 3, 1, 7, 3, 6, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 7, 2, 1, 7, 2, 6, pal.baseGray, pal.baseGray, false)
				p.generateBox(region, chunkBox, 7, 1, 1, 7, 1, 6, pal.baseLight, pal.baseLight, false)
			}
		} else if c.mainDesign == 2 {
			p.generateBox(region, chunkBox, 0, 1, 0, 0, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 1, 0, 7, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 0, 6, 1, 0, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 7, 6, 1, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 2, 0, 0, 2, 7, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 7, 2, 0, 7, 2, 7, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 1, 2, 0, 6, 2, 0, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 1, 2, 7, 6, 2, 7, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 0, 3, 0, 0, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 7, 3, 0, 7, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 3, 0, 6, 3, 0, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 3, 7, 6, 3, 7, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 7, 1, 3, 7, 2, 4, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.baseBlack, pal.baseBlack, false)
			p.generateBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.baseBlack, pal.baseBlack, false)
			if r.hasOpening[monDirSouth] {
				p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
			}
			if r.hasOpening[monDirNorth] {
				p.generateWaterBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.waterState)
			}
			if r.hasOpening[monDirWest] {
				p.generateWaterBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.waterState)
			}
			if r.hasOpening[monDirEast] {
				p.generateWaterBox(region, chunkBox, 7, 1, 3, 7, 2, 4, pal.waterState)
			}
		}
		if centerPillar {
			p.generateBox(region, chunkBox, 3, 1, 3, 4, 1, 4, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 3, 2, 3, 4, 2, 4, pal.baseGray, pal.baseGray, false)
			p.generateBox(region, chunkBox, 3, 3, 3, 4, 3, 4, pal.baseLight, pal.baseLight, false)
		}

	case monumentPieceSimpleTopRoom:
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 0, 0, r.hasOpening[monDirDown], pal)
		}
		if r.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 4, 1, 6, 4, 6, pal.baseGray, pal.waterState)
		}
		for x := 1; x <= 6; x++ {
			for z := 1; z <= 6; z++ {
				if random.NextIntN(3) != 0 {
					y0 := 3
					if random.NextIntN(4) == 0 {
						y0 = 2
					}
					p.generateBox(region, chunkBox, x, y0, z, x, 3, z, pal.spongeWet, pal.spongeWet, false)
				}
			}
		}
		p.generateBox(region, chunkBox, 0, 1, 0, 0, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 1, 0, 7, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 0, 6, 1, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 7, 6, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 2, 0, 0, 2, 7, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 7, 2, 0, 7, 2, 7, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 1, 2, 0, 6, 2, 0, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 1, 2, 7, 6, 2, 7, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 0, 3, 0, 0, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 3, 0, 7, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 0, 6, 3, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 7, 6, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 7, 1, 3, 7, 2, 4, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.baseBlack, pal.baseBlack, false)
		p.generateBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.baseBlack, pal.baseBlack, false)
		if r.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
		}

	case monumentPieceDoubleXRoom:
		east := r.connections[monDirEast]
		west := r
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 8, 0, east.hasOpening[monDirDown], pal)
			p.generateDefaultFloor(region, chunkBox, 0, 0, west.hasOpening[monDirDown], pal)
		}
		if west.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 4, 1, 7, 4, 6, pal.baseGray, pal.waterState)
		}
		if east.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 8, 4, 1, 14, 4, 6, pal.baseGray, pal.waterState)
		}
		p.generateBox(region, chunkBox, 0, 3, 0, 0, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 15, 3, 0, 15, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 0, 15, 3, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 7, 14, 3, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 2, 0, 0, 2, 7, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 15, 2, 0, 15, 2, 7, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 1, 2, 0, 15, 2, 0, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 1, 2, 7, 14, 2, 7, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 0, 1, 0, 0, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 15, 1, 0, 15, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 0, 15, 1, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 7, 14, 1, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 0, 10, 1, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 2, 0, 9, 2, 3, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 5, 3, 0, 10, 3, 4, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.lampBlock, 6, 2, 3)
		p.placeBlock(region, chunkBox, pal.lampBlock, 9, 2, 3)
		if west.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
		}
		if west.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.waterState)
		}
		if west.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.waterState)
		}
		if east.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 11, 1, 0, 12, 2, 0, pal.waterState)
		}
		if east.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 11, 1, 7, 12, 2, 7, pal.waterState)
		}
		if east.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 15, 1, 3, 15, 2, 4, pal.waterState)
		}

	case monumentPieceDoubleZRoom:
		north := r.connections[monDirNorth]
		south := r
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 0, 8, north.hasOpening[monDirDown], pal)
			p.generateDefaultFloor(region, chunkBox, 0, 0, south.hasOpening[monDirDown], pal)
		}
		if south.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 4, 1, 6, 4, 7, pal.baseGray, pal.waterState)
		}
		if north.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 4, 8, 6, 4, 14, pal.baseGray, pal.waterState)
		}
		p.generateBox(region, chunkBox, 0, 3, 0, 0, 3, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 3, 0, 7, 3, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 0, 7, 3, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 15, 6, 3, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 0, 2, 0, 0, 2, 15, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 7, 2, 0, 7, 2, 15, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 1, 2, 0, 7, 2, 0, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 1, 2, 15, 6, 2, 15, pal.baseGray, pal.baseGray, false)
		p.generateBox(region, chunkBox, 0, 1, 0, 0, 1, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 1, 0, 7, 1, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 0, 7, 1, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 15, 6, 1, 15, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 1, 1, 1, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 1, 1, 6, 1, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 1, 1, 3, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 3, 1, 6, 3, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 1, 13, 1, 1, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 1, 13, 6, 1, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 3, 13, 1, 3, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 3, 13, 6, 3, 14, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 1, 6, 2, 3, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 6, 5, 3, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 1, 9, 2, 3, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 9, 5, 3, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 2, 6, 4, 2, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 2, 9, 4, 2, 9, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 2, 7, 2, 2, 8, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 2, 7, 5, 2, 8, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.lampBlock, 2, 2, 5)
		p.placeBlock(region, chunkBox, pal.lampBlock, 5, 2, 5)
		p.placeBlock(region, chunkBox, pal.lampBlock, 2, 2, 10)
		p.placeBlock(region, chunkBox, pal.lampBlock, 5, 2, 10)
		p.placeBlock(region, chunkBox, pal.baseLight, 2, 3, 5)
		p.placeBlock(region, chunkBox, pal.baseLight, 5, 3, 5)
		p.placeBlock(region, chunkBox, pal.baseLight, 2, 3, 10)
		p.placeBlock(region, chunkBox, pal.baseLight, 5, 3, 10)
		if south.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
		}
		if south.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 1, 3, 7, 2, 4, pal.waterState)
		}
		if south.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.waterState)
		}
		if north.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 15, 4, 2, 15, pal.waterState)
		}
		if north.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 11, 0, 2, 12, pal.waterState)
		}
		if north.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 1, 11, 7, 2, 12, pal.waterState)
		}

	case monumentPieceDoubleYRoom:
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 0, 0, r.hasOpening[monDirDown], pal)
		}
		up := r.connections[monDirUp]
		if up.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 8, 1, 6, 8, 6, pal.baseGray, pal.waterState)
		}
		p.generateBox(region, chunkBox, 0, 4, 0, 0, 4, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 7, 4, 0, 7, 4, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 4, 0, 6, 4, 0, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 4, 7, 6, 4, 7, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 4, 1, 2, 4, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 4, 2, 1, 4, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 4, 1, 5, 4, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 4, 2, 6, 4, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 2, 4, 5, 2, 4, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 1, 4, 5, 1, 4, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 4, 5, 5, 4, 6, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 6, 4, 5, 6, 4, 5, pal.baseLight, pal.baseLight, false)
		cur := r
		for y := 1; y <= 5; y += 4 {
			z := 0
			if cur.hasOpening[monDirSouth] {
				p.generateBox(region, chunkBox, 2, y, z, 2, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 5, y, z, 5, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 3, y+2, z, 4, y+2, z, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 0, y, z, 7, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 0, y+1, z, 7, y+1, z, pal.baseGray, pal.baseGray, false)
			}
			z = 7
			if cur.hasOpening[monDirNorth] {
				p.generateBox(region, chunkBox, 2, y, z, 2, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 5, y, z, 5, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 3, y+2, z, 4, y+2, z, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, 0, y, z, 7, y+2, z, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, 0, y+1, z, 7, y+1, z, pal.baseGray, pal.baseGray, false)
			}
			x := 0
			if cur.hasOpening[monDirWest] {
				p.generateBox(region, chunkBox, x, y, 2, x, y+2, 2, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y, 5, x, y+2, 5, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y+2, 3, x, y+2, 4, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, x, y, 0, x, y+2, 7, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y+1, 0, x, y+1, 7, pal.baseGray, pal.baseGray, false)
			}
			x = 7
			if cur.hasOpening[monDirEast] {
				p.generateBox(region, chunkBox, x, y, 2, x, y+2, 2, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y, 5, x, y+2, 5, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y+2, 3, x, y+2, 4, pal.baseLight, pal.baseLight, false)
			} else {
				p.generateBox(region, chunkBox, x, y, 0, x, y+2, 7, pal.baseLight, pal.baseLight, false)
				p.generateBox(region, chunkBox, x, y+1, 0, x, y+1, 7, pal.baseGray, pal.baseGray, false)
			}
			cur = up
		}

	case monumentPieceDoubleXYRoom:
		east := r.connections[monDirEast]
		west := r
		westUp := west.connections[monDirUp]
		eastUp := east.connections[monDirUp]
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 8, 0, east.hasOpening[monDirDown], pal)
			p.generateDefaultFloor(region, chunkBox, 0, 0, west.hasOpening[monDirDown], pal)
		}
		if westUp.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 8, 1, 7, 8, 6, pal.baseGray, pal.waterState)
		}
		if eastUp.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 8, 8, 1, 14, 8, 6, pal.baseGray, pal.waterState)
		}
		for y := 1; y <= 7; y++ {
			st := pal.baseLight
			if y == 2 || y == 6 {
				st = pal.baseGray
			}
			p.generateBox(region, chunkBox, 0, y, 0, 0, y, 7, st, st, false)
			p.generateBox(region, chunkBox, 15, y, 0, 15, y, 7, st, st, false)
			p.generateBox(region, chunkBox, 1, y, 0, 15, y, 0, st, st, false)
			p.generateBox(region, chunkBox, 1, y, 7, 14, y, 7, st, st, false)
		}
		p.generateBox(region, chunkBox, 2, 1, 3, 2, 7, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 1, 2, 4, 7, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 3, 1, 5, 4, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 13, 1, 3, 13, 7, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 11, 1, 2, 12, 7, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 11, 1, 5, 12, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 1, 3, 5, 3, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 1, 3, 10, 3, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 7, 2, 10, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 5, 2, 5, 7, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 5, 2, 10, 7, 2, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 5, 5, 5, 5, 7, 5, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 10, 5, 5, 10, 7, 5, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.baseLight, 6, 6, 2)
		p.placeBlock(region, chunkBox, pal.baseLight, 9, 6, 2)
		p.placeBlock(region, chunkBox, pal.baseLight, 6, 6, 5)
		p.placeBlock(region, chunkBox, pal.baseLight, 9, 6, 5)
		p.generateBox(region, chunkBox, 5, 4, 3, 6, 4, 4, pal.baseLight, pal.baseLight, false)
		p.generateBox(region, chunkBox, 9, 4, 3, 10, 4, 4, pal.baseLight, pal.baseLight, false)
		p.placeBlock(region, chunkBox, pal.lampBlock, 5, 4, 2)
		p.placeBlock(region, chunkBox, pal.lampBlock, 5, 4, 5)
		p.placeBlock(region, chunkBox, pal.lampBlock, 10, 4, 2)
		p.placeBlock(region, chunkBox, pal.lampBlock, 10, 4, 5)
		if west.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
		}
		if west.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 7, 4, 2, 7, pal.waterState)
		}
		if west.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.waterState)
		}
		if east.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 11, 1, 0, 12, 2, 0, pal.waterState)
		}
		if east.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 11, 1, 7, 12, 2, 7, pal.waterState)
		}
		if east.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 15, 1, 3, 15, 2, 4, pal.waterState)
		}
		if westUp.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 5, 0, 4, 6, 0, pal.waterState)
		}
		if westUp.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 5, 7, 4, 6, 7, pal.waterState)
		}
		if westUp.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 5, 3, 0, 6, 4, pal.waterState)
		}
		if eastUp.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 11, 5, 0, 12, 6, 0, pal.waterState)
		}
		if eastUp.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 11, 5, 7, 12, 6, 7, pal.waterState)
		}
		if eastUp.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 15, 5, 3, 15, 6, 4, pal.waterState)
		}

	case monumentPieceDoubleYZRoom:
		north := r.connections[monDirNorth]
		south := r
		northUp := north.connections[monDirUp]
		southUp := south.connections[monDirUp]
		if r.index/25 > 0 {
			p.generateDefaultFloor(region, chunkBox, 0, 8, north.hasOpening[monDirDown], pal)
			p.generateDefaultFloor(region, chunkBox, 0, 0, south.hasOpening[monDirDown], pal)
		}
		if southUp.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 8, 1, 6, 8, 7, pal.baseGray, pal.waterState)
		}
		if northUp.connections[monDirUp] == nil {
			p.generateBoxOnFillOnly(region, chunkBox, 1, 8, 8, 6, 8, 14, pal.baseGray, pal.waterState)
		}
		for y := 1; y <= 7; y++ {
			st := pal.baseLight
			if y == 2 || y == 6 {
				st = pal.baseGray
			}
			p.generateBox(region, chunkBox, 0, y, 0, 0, y, 15, st, st, false)
			p.generateBox(region, chunkBox, 7, y, 0, 7, y, 15, st, st, false)
			p.generateBox(region, chunkBox, 1, y, 0, 6, y, 0, st, st, false)
			p.generateBox(region, chunkBox, 1, y, 15, 6, y, 15, st, st, false)
		}
		for y := 1; y <= 7; y++ {
			st := pal.baseBlack
			if y == 2 || y == 6 {
				st = pal.lampBlock
			}
			p.generateBox(region, chunkBox, 3, y, 7, 4, y, 8, st, st, false)
		}
		if south.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 0, 4, 2, 0, pal.waterState)
		}
		if south.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 1, 3, 7, 2, 4, pal.waterState)
		}
		if south.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 3, 0, 2, 4, pal.waterState)
		}
		if north.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 1, 15, 4, 2, 15, pal.waterState)
		}
		if north.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 1, 11, 0, 2, 12, pal.waterState)
		}
		if north.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 1, 11, 7, 2, 12, pal.waterState)
		}
		if southUp.hasOpening[monDirSouth] {
			p.generateWaterBox(region, chunkBox, 3, 5, 0, 4, 6, 0, pal.waterState)
		}
		if southUp.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 5, 3, 7, 6, 4, pal.waterState)
			p.generateBox(region, chunkBox, 5, 4, 2, 6, 4, 5, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 2, 6, 3, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 5, 6, 3, 5, pal.baseLight, pal.baseLight, false)
		}
		if southUp.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 5, 3, 0, 6, 4, pal.waterState)
			p.generateBox(region, chunkBox, 1, 4, 2, 2, 4, 5, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 2, 1, 3, 2, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 5, 1, 3, 5, pal.baseLight, pal.baseLight, false)
		}
		if northUp.hasOpening[monDirNorth] {
			p.generateWaterBox(region, chunkBox, 3, 5, 15, 4, 6, 15, pal.waterState)
		}
		if northUp.hasOpening[monDirWest] {
			p.generateWaterBox(region, chunkBox, 0, 5, 11, 0, 6, 12, pal.waterState)
			p.generateBox(region, chunkBox, 1, 4, 10, 2, 4, 13, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 10, 1, 3, 10, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 1, 1, 13, 1, 3, 13, pal.baseLight, pal.baseLight, false)
		}
		if northUp.hasOpening[monDirEast] {
			p.generateWaterBox(region, chunkBox, 7, 5, 11, 7, 6, 12, pal.waterState)
			p.generateBox(region, chunkBox, 5, 4, 10, 6, 4, 13, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 10, 6, 3, 10, pal.baseLight, pal.baseLight, false)
			p.generateBox(region, chunkBox, 6, 1, 13, 6, 3, 13, pal.baseLight, pal.baseLight, false)
		}
	}
}
