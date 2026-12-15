package blockstate

// AABB represents an axis-aligned 3D bounding box in world coordinates.
type AABB struct {
	MinX, MinY, MinZ float64
	MaxX, MaxY, MaxZ float64
}

// WidthX returns the X extent of the bounding box.
func (b AABB) WidthX() float64 { return b.MaxX - b.MinX }

// HeightY returns the Y extent of the bounding box.
func (b AABB) HeightY() float64 { return b.MaxY - b.MinY }

// WidthZ returns the Z extent of the bounding box.
func (b AABB) WidthZ() float64 { return b.MaxZ - b.MinZ }

// CenterBottom returns the bottom-center point (entity feet position) of the box.
func (b AABB) CenterBottom() (x, y, z float64) {
	return (b.MinX + b.MaxX) * 0.5, b.MinY, (b.MinZ + b.MaxZ) * 0.5
}

// EyePos returns the approximate eye position (0.85 of height) of the box.
func (b AABB) EyePos() (x, y, z float64) {
	return (b.MinX + b.MaxX) * 0.5, b.MinY + b.HeightY()*0.85, (b.MinZ + b.MaxZ) * 0.5
}

// PlayerAABB constructs a standard standing player bounding box (0.6 x 1.8 x 0.6) centered at (x, y, z).
func PlayerAABB(x, y, z float64) AABB {
	return AABB{
		MinX: x - 0.3,
		MinY: y,
		MinZ: z - 0.3,
		MaxX: x + 0.3,
		MaxY: y + 1.8,
		MaxZ: z + 0.3,
	}
}

// EntityAABB constructs an entity bounding box of width w and height h centered at (x, y, z).
func EntityAABB(x, y, z, w, h float64) AABB {
	if w <= 0 {
		w = 0.6
	}
	if h <= 0 {
		h = 1.8
	}
	hw := w * 0.5
	return AABB{
		MinX: x - hw,
		MinY: y,
		MinZ: z - hw,
		MaxX: x + hw,
		MaxY: y + h,
		MaxZ: z + hw,
	}
}
