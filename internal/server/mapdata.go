package server

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
	"regionio/internal/worldgen"
)

// MapID aliases itemmeta.MapID for backwards compatibility.
type MapID = itemmeta.MapID

// Clientbound map_item_data packet ID and data component IDs for protocol 775 (Minecraft 26.1.2).
const (
	PlayMapItemDataCB int32 = protocol.PlayMapItemData

	// BuiltInRegistries.DATA_COMPONENT_TYPE indices for map items (26.1.2).
	DataComponentMapColor          = itemmeta.DataComponentMapColor
	DataComponentMapID             = itemmeta.DataComponentMapID
	DataComponentMapDecorations    = itemmeta.DataComponentMapDecorations
	DataComponentMapPostProcessing = itemmeta.DataComponentMapPostProcessing

	// MapPostProcessing enum ordinal values.
	MapPostProcessingLock  = itemmeta.MapPostProcessingLock
	MapPostProcessingScale = itemmeta.MapPostProcessingScale
)

// Canonical item IDs used by maps and cartography tables.
const (
	EmptyMapItemID         = itemmeta.EmptyMapItemID
	FilledMapItemID        = itemmeta.FilledMapItemID
	PaperItemID            = "minecraft:paper"
	GlassPaneItemID        = "minecraft:glass_pane"
	CompassItemID          = "minecraft:compass"
	CartographyTableItemID = "minecraft:cartography_table"
)

// Map dimensions and scale limits (vanilla MapItemSavedData constants).
const (
	MapWidth                  = 128
	MapHeight                 = 128
	MapHalfSize               = 64
	MapPixelCount             = MapWidth * MapHeight // 16384
	MapMinScale          byte = 0
	MapMaxScale          byte = 4
	MapTrackedDecorLimit      = 256
)

// BuiltInRegistries.MAP_DECORATION_TYPE 0-based IDs in Minecraft 26.1.2 (35 total).
const (
	MapDecorationPlayer          int32 = 0
	MapDecorationFrame           int32 = 1
	MapDecorationRedMarker       int32 = 2
	MapDecorationBlueMarker      int32 = 3
	MapDecorationTargetX         int32 = 4
	MapDecorationTargetPoint     int32 = 5
	MapDecorationPlayerOffMap    int32 = 6
	MapDecorationPlayerOffLimits int32 = 7
	MapDecorationMansion         int32 = 8
	MapDecorationMonument        int32 = 9
	MapDecorationBannerWhite     int32 = 10
	MapDecorationBannerOrange    int32 = 11
	MapDecorationBannerMagenta   int32 = 12
	MapDecorationBannerLightBlue int32 = 13
	MapDecorationBannerYellow    int32 = 14
	MapDecorationBannerLime      int32 = 15
	MapDecorationBannerPink      int32 = 16
	MapDecorationBannerGray      int32 = 17
	MapDecorationBannerLightGray int32 = 18
	MapDecorationBannerCyan      int32 = 19
	MapDecorationBannerPurple    int32 = 20
	MapDecorationBannerBlue      int32 = 21
	MapDecorationBannerBrown     int32 = 22
	MapDecorationBannerGreen     int32 = 23
	MapDecorationBannerRed       int32 = 24
	MapDecorationBannerBlack     int32 = 25
	MapDecorationRedX            int32 = 26
	MapDecorationVillageDesert   int32 = 27
	MapDecorationVillagePlains   int32 = 28
	MapDecorationVillageSavanna  int32 = 29
	MapDecorationVillageSnowy    int32 = 30
	MapDecorationVillageTaiga    int32 = 31
	MapDecorationJungleTemple    int32 = 32
	MapDecorationSwampHut        int32 = 33
	MapDecorationTrialChambers   int32 = 34
)

// MapDecorationTypeDef describes a registered entry in BuiltInRegistries.MAP_DECORATION_TYPE.
type MapDecorationTypeDef struct {
	ID                    string
	AssetID               string
	RegistryIndex         int32
	ShowOnItemFrame       bool
	MapColor              int32
	ExplorationMapElement bool
	TrackCount            bool
}

var vanillaMapDecorationTypes = []MapDecorationTypeDef{
	{ID: "minecraft:player", AssetID: "minecraft:player", RegistryIndex: 0, ShowOnItemFrame: false, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:frame", AssetID: "minecraft:frame", RegistryIndex: 1, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:red_marker", AssetID: "minecraft:red_marker", RegistryIndex: 2, ShowOnItemFrame: false, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:blue_marker", AssetID: "minecraft:blue_marker", RegistryIndex: 3, ShowOnItemFrame: false, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:target_x", AssetID: "minecraft:target_x", RegistryIndex: 4, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: false},
	{ID: "minecraft:target_point", AssetID: "minecraft:target_point", RegistryIndex: 5, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: false},
	{ID: "minecraft:player_off_map", AssetID: "minecraft:player_off_map", RegistryIndex: 6, ShowOnItemFrame: false, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:player_off_limits", AssetID: "minecraft:player_off_limits", RegistryIndex: 7, ShowOnItemFrame: false, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:mansion", AssetID: "minecraft:woodland_mansion", RegistryIndex: 8, ShowOnItemFrame: true, MapColor: 5393476, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:monument", AssetID: "minecraft:ocean_monument", RegistryIndex: 9, ShowOnItemFrame: true, MapColor: 3830373, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:banner_white", AssetID: "minecraft:white_banner", RegistryIndex: 10, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_orange", AssetID: "minecraft:orange_banner", RegistryIndex: 11, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_magenta", AssetID: "minecraft:magenta_banner", RegistryIndex: 12, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_light_blue", AssetID: "minecraft:light_blue_banner", RegistryIndex: 13, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_yellow", AssetID: "minecraft:yellow_banner", RegistryIndex: 14, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_lime", AssetID: "minecraft:lime_banner", RegistryIndex: 15, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_pink", AssetID: "minecraft:pink_banner", RegistryIndex: 16, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_gray", AssetID: "minecraft:gray_banner", RegistryIndex: 17, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_light_gray", AssetID: "minecraft:light_gray_banner", RegistryIndex: 18, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_cyan", AssetID: "minecraft:cyan_banner", RegistryIndex: 19, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_purple", AssetID: "minecraft:purple_banner", RegistryIndex: 20, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_blue", AssetID: "minecraft:blue_banner", RegistryIndex: 21, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_brown", AssetID: "minecraft:brown_banner", RegistryIndex: 22, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_green", AssetID: "minecraft:green_banner", RegistryIndex: 23, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_red", AssetID: "minecraft:red_banner", RegistryIndex: 24, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:banner_black", AssetID: "minecraft:black_banner", RegistryIndex: 25, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: true},
	{ID: "minecraft:red_x", AssetID: "minecraft:red_x", RegistryIndex: 26, ShowOnItemFrame: true, MapColor: -1, ExplorationMapElement: false, TrackCount: false},
	{ID: "minecraft:village_desert", AssetID: "minecraft:desert_village", RegistryIndex: 27, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:village_plains", AssetID: "minecraft:plains_village", RegistryIndex: 28, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:village_savanna", AssetID: "minecraft:savanna_village", RegistryIndex: 29, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:village_snowy", AssetID: "minecraft:snowy_village", RegistryIndex: 30, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:village_taiga", AssetID: "minecraft:taiga_village", RegistryIndex: 31, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:jungle_temple", AssetID: "minecraft:jungle_temple", RegistryIndex: 32, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:swamp_hut", AssetID: "minecraft:swamp_hut", RegistryIndex: 33, ShowOnItemFrame: true, MapColor: 10066329, ExplorationMapElement: true, TrackCount: false},
	{ID: "minecraft:trial_chambers", AssetID: "minecraft:trial_chambers", RegistryIndex: 34, ShowOnItemFrame: true, MapColor: 12741452, ExplorationMapElement: true, TrackCount: false},
}

// AllMapDecorationTypes returns a copy of all 35 vanilla 26.1.2 map decoration types.
func AllMapDecorationTypes() []MapDecorationTypeDef {
	out := make([]MapDecorationTypeDef, len(vanillaMapDecorationTypes))
	copy(out, vanillaMapDecorationTypes)
	return out
}

// MapDecorationTypeByID looks up a map decoration type by canonical or short name.
func MapDecorationTypeByID(id string) (MapDecorationTypeDef, bool) {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return MapDecorationTypeDef{}, false
	}
	if !strings.Contains(id, ":") {
		id = "minecraft:" + id
	}
	for _, d := range vanillaMapDecorationTypes {
		if d.ID == id || d.AssetID == id {
			return d, true
		}
	}
	return MapDecorationTypeDef{}, false
}

// MapDecorationTypeByIndex looks up a map decoration type by its registry index (0..34).
func MapDecorationTypeByIndex(index int32) (MapDecorationTypeDef, bool) {
	if index < 0 || int(index) >= len(vanillaMapDecorationTypes) {
		return MapDecorationTypeDef{}, false
	}
	return vanillaMapDecorationTypes[index], true
}

// --- Map Decorations, Banners, Frames, and Patches ---

// MapDecoration represents one icon displayed on a map (player, frame, banner, or structure).
type MapDecoration struct {
	Type       int32  // 0-based index in BuiltInRegistries.MAP_DECORATION_TYPE (0..34)
	X          int8   // Map X coordinate (-128..127, 2 units per pixel from center)
	Z          int8   // Map Y/Z coordinate (-128..127, 2 units per pixel from center)
	Rotation   int8   // 0..15 (16 compass directions)
	CustomName string // Optional display name (e.g. named banner)
}

// RenderOnFrame reports whether this decoration is visible when the map is placed in an item frame.
func (d MapDecoration) RenderOnFrame() bool {
	def, ok := MapDecorationTypeByIndex(d.Type)
	if !ok {
		return false
	}
	return def.ShowOnItemFrame
}

// MapBannerMarker represents a banner marker toggled on a MapItemSavedData.
type MapBannerMarker struct {
	X          int
	Y          int
	Z          int
	Color      string // Dye color ("white", "orange", ..., "black")
	CustomName string
}

// Key returns the canonical map key for this banner marker ("banner-X,Y,Z").
func (b MapBannerMarker) Key() string {
	return fmt.Sprintf("banner-%d,%d,%d", b.X, b.Y, b.Z)
}

// DecorationType returns the MapDecorationBanner* index (10..25) for this banner's dye color.
func (b MapBannerMarker) DecorationType() int32 {
	return BannerColorToDecorationType(b.Color)
}

// BannerColorToDecorationType maps a dye color name to its MapDecorationBanner* ID (10..25).
func BannerColorToDecorationType(color string) int32 {
	switch strings.ToLower(strings.TrimSpace(color)) {
	case "orange":
		return MapDecorationBannerOrange
	case "magenta":
		return MapDecorationBannerMagenta
	case "light_blue":
		return MapDecorationBannerLightBlue
	case "yellow":
		return MapDecorationBannerYellow
	case "lime":
		return MapDecorationBannerLime
	case "pink":
		return MapDecorationBannerPink
	case "gray":
		return MapDecorationBannerGray
	case "light_gray":
		return MapDecorationBannerLightGray
	case "cyan":
		return MapDecorationBannerCyan
	case "purple":
		return MapDecorationBannerPurple
	case "blue":
		return MapDecorationBannerBlue
	case "brown":
		return MapDecorationBannerBrown
	case "green":
		return MapDecorationBannerGreen
	case "red":
		return MapDecorationBannerRed
	case "black":
		return MapDecorationBannerBlack
	default:
		return MapDecorationBannerWhite
	}
}

// BannerBlockColor returns the dye color ("white".."black") and true if state is a banner or wall_banner block.
func BannerBlockColor(state uint16) (string, bool) {
	name := strings.TrimPrefix(world.BlockName(state), "minecraft:")
	if strings.HasSuffix(name, "_wall_banner") {
		return strings.TrimSuffix(name, "_wall_banner"), true
	}
	if strings.HasSuffix(name, "_banner") {
		return strings.TrimSuffix(name, "_banner"), true
	}
	return "", false
}

// MapFrameMarker represents an item frame holding a map at a world block position.
type MapFrameMarker struct {
	X        int
	Y        int
	Z        int
	Rotation int   // 0, 90, 180, 270 degrees
	EntityID int32 // Item frame entity ID
}

// Key returns the canonical frame marker key ("frame-X,Y,Z").
func (f MapFrameMarker) Key() string {
	return fmt.Sprintf("frame-%d,%d,%d", f.X, f.Y, f.Z)
}

// DecorationKey returns the decoration map key ("frame-<entityID>").
func (f MapFrameMarker) DecorationKey() string {
	return fmt.Sprintf("frame-%d", f.EntityID)
}

// MapTargetDecoration represents a persistent target icon on an explorer/treasure map
// (matching DataComponents.MAP_DECORATIONS entries such as "+").
type MapTargetDecoration struct {
	Key      string
	Type     int32 // MapDecorationRedX, MapDecorationMonument, MapDecorationMansion, etc.
	X        float64
	Z        float64
	Rotation float64
}

// MapColorPatch describes a rectangular sub-region of map pixels sent in ClientboundMapItemDataPacket.
type MapColorPatch struct {
	StartX int
	StartY int
	Width  int
	Height int
	Colors []byte // row-major: Colors[x + y*Width]
}

// FullMapColorPatch returns a 128x128 MapColorPatch covering the entire map canvas.
func (d *MapItemSavedData) FullMapColorPatch() *MapColorPatch {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	cp := make([]byte, MapPixelCount)
	copy(cp, d.Colors[:])
	return &MapColorPatch{
		StartX: 0,
		StartY: 0,
		Width:  MapWidth,
		Height: MapHeight,
		Colors: cp,
	}
}

// SubPatch extracts the rectangular sub-patch [minX..maxX, minY..maxY] inclusive.
func (d *MapItemSavedData) SubPatch(minX, minY, maxX, maxY int) *MapColorPatch {
	if d == nil {
		return nil
	}
	if minX < 0 {
		minX = 0
	}
	if minY < 0 {
		minY = 0
	}
	if maxX >= MapWidth {
		maxX = MapWidth - 1
	}
	if maxY >= MapHeight {
		maxY = MapHeight - 1
	}
	if minX > maxX || minY > maxY {
		return nil
	}
	w := maxX - minX + 1
	h := maxY - minY + 1
	buf := make([]byte, w*h)
	d.mu.RLock()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			buf[x+y*w] = d.Colors[(minX+x)+(minY+y)*MapWidth]
		}
	}
	d.mu.RUnlock()
	return &MapColorPatch{
		StartX: minX,
		StartY: minY,
		Width:  w,
		Height: h,
		Colors: buf,
	}
}

// --- MapItemSavedData ---

// MapItemSavedData holds the server-side state of a filled map (data/map_<id>.dat).
type MapItemSavedData struct {
	mu                sync.RWMutex
	MapID             int32
	CenterX           int32
	CenterZ           int32
	Dimension         string
	TrackingPosition  bool
	UnlimitedTracking bool
	Scale             byte
	Locked            bool
	Colors            [MapPixelCount]byte
	Banners           map[string]MapBannerMarker
	Frames            map[string]MapFrameMarker
	Targets           map[string]MapTargetDecoration
	Decorations       map[string]MapDecoration
	Dirty             bool
}

// CalculateMapCenter computes the vanilla grid-aligned map center (centerX, centerZ)
// for a player or structure at (x, z) and scale (0..4), matching MapItemSavedData.createFresh:
//
//	step = 128 * (1 << scale)
//	rx = floor((x + 64.0) / step)
//	rz = floor((z + 64.0) / step)
//	centerX = rx*step + step/2 - 64
//	centerZ = rz*step + step/2 - 64
func CalculateMapCenter(x, z float64, scale byte) (centerX, centerZ int32) {
	if scale > MapMaxScale {
		scale = MapMaxScale
	}
	step := 128 * (1 << scale)
	rx := int(math.Floor((x + 64.0) / float64(step)))
	rz := int(math.Floor((z + 64.0) / float64(step)))
	centerX = int32(rx*step + step/2 - 64)
	centerZ = int32(rz*step + step/2 - 64)
	return centerX, centerZ
}

// NewFreshMapSavedData constructs a fresh MapItemSavedData aligned to the vanilla grid.
func NewFreshMapSavedData(mapID int32, x, z float64, scale byte, trackingPos, unlimitedTracking bool, dimension string) *MapItemSavedData {
	if scale > MapMaxScale {
		scale = MapMaxScale
	}
	cx, cz := CalculateMapCenter(x, z, scale)
	dim := world.NormalizeDimension(dimension)
	return &MapItemSavedData{
		MapID:             mapID,
		CenterX:           cx,
		CenterZ:           cz,
		Dimension:         dim,
		TrackingPosition:  trackingPos,
		UnlimitedTracking: unlimitedTracking,
		Scale:             scale,
		Locked:            false,
		Banners:           make(map[string]MapBannerMarker),
		Frames:            make(map[string]MapFrameMarker),
		Targets:           make(map[string]MapTargetDecoration),
		Decorations:       make(map[string]MapDecoration),
		Dirty:             true,
	}
}

// Scaled returns a new zoomed-out MapItemSavedData at Scale+1 (capped at 4),
// matching MapItemSavedData.scaled().
func (d *MapItemSavedData) Scaled(newMapID int32) *MapItemSavedData {
	d.mu.RLock()
	nextScale := d.Scale + 1
	if nextScale > MapMaxScale {
		nextScale = MapMaxScale
	}
	cx, cz := d.CenterX, d.CenterZ
	dim := d.Dimension
	tracking := d.TrackingPosition
	unlimited := d.UnlimitedTracking
	targets := make(map[string]MapTargetDecoration, len(d.Targets))
	for k, v := range d.Targets {
		targets[k] = v
	}
	d.mu.RUnlock()

	out := NewFreshMapSavedData(newMapID, float64(cx), float64(cz), nextScale, tracking, unlimited, dim)
	for k, t := range targets {
		out.AddTargetDecoration(k, t.Type, t.X, t.Z, t.Rotation)
	}
	return out
}

// LockedCopy returns a new locked MapItemSavedData copying all colors, banners,
// and target decorations from d, matching MapItemSavedData.locked().
func (d *MapItemSavedData) LockedCopy(newMapID int32) *MapItemSavedData {
	d.mu.RLock()
	defer d.mu.RUnlock()

	out := &MapItemSavedData{
		MapID:             newMapID,
		CenterX:           d.CenterX,
		CenterZ:           d.CenterZ,
		Dimension:         d.Dimension,
		TrackingPosition:  d.TrackingPosition,
		UnlimitedTracking: d.UnlimitedTracking,
		Scale:             d.Scale,
		Locked:            true,
		Colors:            d.Colors,
		Banners:           make(map[string]MapBannerMarker, len(d.Banners)),
		Frames:            make(map[string]MapFrameMarker),
		Targets:           make(map[string]MapTargetDecoration, len(d.Targets)),
		Decorations:       make(map[string]MapDecoration, len(d.Decorations)),
		Dirty:             true,
	}
	for k, b := range d.Banners {
		out.Banners[k] = b
	}
	for k, t := range d.Targets {
		out.Targets[k] = t
	}
	for k, dec := range d.Decorations {
		if !strings.HasPrefix(k, "frame-") {
			out.Decorations[k] = dec
		}
	}
	return out
}

// ClampMapCoordinate ports MapItemSavedData.clampMapCoordinate:
// converts pixel offset f (-63..63) to signed byte (-128..127) where 1 pixel = 2 units.
func ClampMapCoordinate(f float32) int8 {
	if f <= -63.0 {
		return -128
	}
	if f >= 63.0 {
		return 127
	}
	return int8(int(float64(f*2.0) + 0.5))
}

// IsInsideMap ports MapItemSavedData.isInsideMap(fx, fz): true when both are in [-63, 63].
func IsInsideMap(fx, fz float32) bool {
	return fx >= -63.0 && fz >= -63.0 && fx <= 63.0 && fz <= 63.0
}

// CalculateMapRotation ports MapItemSavedData.calculateRotation:
// in the Nether, returns a pseudo-random spinning direction based on gameTime/10;
// in other dimensions, quantizes yaw (degrees) to 0..15.
func CalculateMapRotation(dimension string, gameTime int64, yaw float64) int8 {
	if world.NormalizeDimension(dimension) == world.DimensionNether {
		i := int32(gameTime / 10)
		return int8(((i*i*34187121 + i*121) >> 15) & 15)
	}
	rot := math.Mod(yaw, 360.0)
	if rot < 0.0 {
		rot += 360.0
	}
	return int8(int((rot+11.25)*16.0/360.0) & 15)
}

// SetColor sets pixel (x, z) on the 128x128 canvas without checking Locked.
func (d *MapItemSavedData) SetColor(x, z int, color byte) {
	if d == nil || x < 0 || x >= MapWidth || z < 0 || z >= MapHeight {
		return
	}
	d.mu.Lock()
	d.Colors[x+z*MapWidth] = color
	d.Dirty = true
	d.mu.Unlock()
}

// UpdateColor sets pixel (x, z) to color and returns true if the pixel changed.
func (d *MapItemSavedData) UpdateColor(x, z int, color byte) bool {
	if d == nil || x < 0 || x >= MapWidth || z < 0 || z >= MapHeight {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	idx := x + z*MapWidth
	if d.Colors[idx] == color {
		return false
	}
	d.Colors[idx] = color
	d.Dirty = true
	return true
}

// ColorAt returns the packed color byte at pixel (x, z).
func (d *MapItemSavedData) ColorAt(x, z int) byte {
	if d == nil || x < 0 || x >= MapWidth || z < 0 || z >= MapHeight {
		return 0
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Colors[x+z*MapWidth]
}

// AddTargetDecoration adds or updates a persistent structure/treasure decoration
// (such as "+" on an explorer or buried treasure map).
func (d *MapItemSavedData) AddTargetDecoration(key string, decType int32, worldX, worldZ, rotDeg float64) {
	if d == nil {
		return
	}
	if key == "" {
		key = "+"
	}
	d.mu.Lock()
	if d.Targets == nil {
		d.Targets = make(map[string]MapTargetDecoration)
	}
	d.Targets[key] = MapTargetDecoration{
		Key:      key,
		Type:     decType,
		X:        worldX,
		Z:        worldZ,
		Rotation: rotDeg,
	}
	d.addDecorationLocked(decType, key, worldX, worldZ, rotDeg, "", 0)
	d.Dirty = true
	d.mu.Unlock()
}

func (d *MapItemSavedData) addDecorationLocked(decType int32, key string, worldX, worldZ, rotDeg float64, customName string, gameTime int64) {
	if d.Decorations == nil {
		d.Decorations = make(map[string]MapDecoration)
	}
	blocksPerPixel := float64(int(1) << d.Scale)
	fx := float32((worldX - float64(d.CenterX)) / blocksPerPixel)
	fz := float32((worldZ - float64(d.CenterZ)) / blocksPerPixel)
	bx := ClampMapCoordinate(fx)
	bz := ClampMapCoordinate(fz)

	actualType := decType
	var rot int8

	if decType == MapDecorationPlayer {
		if IsInsideMap(fx, fz) {
			rot = CalculateMapRotation(d.Dimension, gameTime, rotDeg)
		} else if math.Abs(float64(fx)) < 320.0 && math.Abs(float64(fz)) < 320.0 {
			actualType = MapDecorationPlayerOffMap
			rot = 0
		} else if d.UnlimitedTracking {
			actualType = MapDecorationPlayerOffLimits
			rot = 0
		} else {
			delete(d.Decorations, key)
			return
		}
	} else {
		if !IsInsideMap(fx, fz) && !d.UnlimitedTracking {
			delete(d.Decorations, key)
			return
		}
		if decType == MapDecorationRedX || decType == MapDecorationMonument ||
			decType == MapDecorationMansion || decType == MapDecorationTrialChambers ||
			(decType >= MapDecorationVillageDesert && decType <= MapDecorationSwampHut) {
			// Explorer/treasure target decorations use fixed rotation 8 when clamped to edge or inside.
			rot = CalculateMapRotation(world.DimensionOverworld, 0, rotDeg)
		} else {
			rot = CalculateMapRotation(d.Dimension, gameTime, rotDeg)
		}
	}

	d.Decorations[key] = MapDecoration{
		Type:       actualType,
		X:          bx,
		Z:          bz,
		Rotation:   rot & 15,
		CustomName: customName,
	}
}

// DecorationList returns a deterministic slice of all active decorations on d.
func (d *MapItemSavedData) DecorationList() []MapDecoration {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.Decorations) == 0 {
		return nil
	}
	keys := make([]string, 0, len(d.Decorations))
	for k := range d.Decorations {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]MapDecoration, 0, len(keys))
	for _, k := range keys {
		out = append(out, d.Decorations[k])
	}
	return out
}

// --- Per-Player Inventory MapID Tracker ---

type sessionMapMetaTracker struct {
	mu             sync.Mutex
	slotMapID      [world.PlayerInventorySlots]int32
	hasSlotMap     [world.PlayerInventorySlots]bool
	carriedMapID   int32
	hasCarried     bool
	cartoMapID     int32
	hasCartoMap    bool
	resMapID       int32
	hasResMap      bool
	resPostProc    int32
	hasResPostProc bool
}

var playerMapMetas sync.Map // map[*PlayerSession]*sessionMapMetaTracker

func getMapMetaTracker(session *PlayerSession) *sessionMapMetaTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerMapMetas.Load(session); ok {
		return v.(*sessionMapMetaTracker)
	}
	actual, _ := playerMapMetas.LoadOrStore(session, &sessionMapMetaTracker{})
	return actual.(*sessionMapMetaTracker)
}

// GetSlotMapID returns the mapId associated with player inventory slot (0..45).
func GetSlotMapID(session *PlayerSession, slot int) (int32, bool) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return 0, false
	}
	tr := getMapMetaTracker(session)
	tr.mu.Lock()
	id, ok := tr.slotMapID[slot], tr.hasSlotMap[slot]
	tr.mu.Unlock()
	return id, ok
}

// SetSlotMapID associates mapID with player inventory slot (0..45).
func SetSlotMapID(session *PlayerSession, slot int, mapID int32) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getMapMetaTracker(session)
	tr.mu.Lock()
	tr.slotMapID[slot] = mapID
	tr.hasSlotMap[slot] = true
	tr.mu.Unlock()
}

// ClearSlotMapID clears any mapId association on player inventory slot (0..45).
func ClearSlotMapID(session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getMapMetaTracker(session)
	tr.mu.Lock()
	tr.slotMapID[slot] = 0
	tr.hasSlotMap[slot] = false
	tr.mu.Unlock()
}

// GetCarriedMapID returns the mapId of the filled_map on the player's cursor.
func GetCarriedMapID(session *PlayerSession) (int32, bool) {
	if session == nil {
		return 0, false
	}
	tr := getMapMetaTracker(session)
	tr.mu.Lock()
	id, ok := tr.carriedMapID, tr.hasCarried
	tr.mu.Unlock()
	return id, ok
}

// SetCarriedMapID sets or clears the mapId of the item on the player's cursor.
func SetCarriedMapID(session *PlayerSession, mapID int32, has bool) {
	if session == nil {
		return
	}
	tr := getMapMetaTracker(session)
	tr.mu.Lock()
	if has {
		tr.carriedMapID = mapID
		tr.hasCarried = true
	} else {
		tr.carriedMapID = 0
		tr.hasCarried = false
	}
	tr.mu.Unlock()
}

// --- Server Map Registry & Tracker ---

type mapHoldingProgress struct {
	step     int
	sentFull bool
}

type chestMapSlotKey struct {
	x, y, z int
	slot    int
}

type serverMapStore struct {
	mu          sync.RWMutex
	maps        map[int32]*MapItemSavedData
	nextMapID   int32
	itemEntMaps map[int32]int32 // dropped item entityID -> mapID
	chestMaps   map[chestMapSlotKey]int32
	holding     map[*PlayerSession]map[int32]*mapHoldingProgress

	worldgenOnce sync.Once
	sets         *worldgen.StructureSets
	odBySeed     map[int64]*worldgen.OverworldDensity
}

func (s *Server) mapStore() *serverMapStore {
	if s == nil {
		return nil
	}
	return loadOrInitCore(&s.blockEntities.mapsRegistry, func() *serverMapStore {
		return &serverMapStore{
			maps:        make(map[int32]*MapItemSavedData),
			nextMapID:   0,
			itemEntMaps: make(map[int32]int32),
			chestMaps:   make(map[chestMapSlotKey]int32),
			holding:     make(map[*PlayerSession]map[int32]*mapHoldingProgress),
			odBySeed:    make(map[int64]*worldgen.OverworldDensity),
		}
	})
}

// AllocateMapID reserves and returns the next free map ID (0, 1, 2, ...).
func (s *Server) AllocateMapID() int32 {
	st := s.mapStore()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	id := st.nextMapID
	st.nextMapID++
	st.mu.Unlock()
	return id
}

// GetMapData retrieves the MapItemSavedData for mapID, or (nil, false) if not found.
func (s *Server) GetMapData(mapID int32) (*MapItemSavedData, bool) {
	st := s.mapStore()
	if st == nil {
		return nil, false
	}
	st.mu.RLock()
	data, ok := st.maps[mapID]
	st.mu.RUnlock()
	return data, ok
}

// SetMapData stores data under mapID in the server's map registry.
func (s *Server) SetMapData(mapID int32, data *MapItemSavedData) {
	st := s.mapStore()
	if st == nil || data == nil {
		return
	}
	data.MapID = mapID
	st.mu.Lock()
	st.maps[mapID] = data
	if mapID >= st.nextMapID {
		st.nextMapID = mapID + 1
	}
	st.mu.Unlock()
}

// CreateNewMap allocates a new mapId, initializes a fresh MapItemSavedData around (x, z),
// registers it on the server, and returns the saved data and a 1-count minecraft:filled_map stack.
func (s *Server) CreateNewMap(x, z float64, scale byte, trackingPos, unlimitedTracking bool, dimension string) (*MapItemSavedData, world.ItemStack) {
	mapID := s.AllocateMapID()
	data := NewFreshMapSavedData(mapID, x, z, scale, trackingPos, unlimitedTracking, dimension)
	s.SetMapData(mapID, data)
	return data, world.NewNamedItemStack(FilledMapItemID, 1)
}

// AssociateDroppedMapEntity records the mapID carried by a dropped filled_map item entity.
func (s *Server) AssociateDroppedMapEntity(entityID, mapID int32) {
	st := s.mapStore()
	if st == nil || entityID <= 0 {
		return
	}
	st.mu.Lock()
	st.itemEntMaps[entityID] = mapID
	st.mu.Unlock()
}

// DroppedMapEntityID returns the mapID associated with a dropped item entity, if any.
func (s *Server) DroppedMapEntityID(entityID int32) (int32, bool) {
	st := s.mapStore()
	if st == nil {
		return 0, false
	}
	st.mu.RLock()
	id, ok := st.itemEntMaps[entityID]
	st.mu.RUnlock()
	return id, ok
}
