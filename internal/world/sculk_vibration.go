package world

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"

	"regionio/internal/nbt"
)

// Exact 55-entry VIBRATION_FREQUENCY_FOR_EVENT table from VibrationSystem in 26.1.2.jar.
var sculkVibrationFrequencyByEvent = map[string]int{
	// Frequency 1
	"minecraft:step":       1,
	"minecraft:swim":       1,
	"minecraft:flap":       1,
	"minecraft:resonate_1": 1,

	// Frequency 2
	"minecraft:projectile_land": 2,
	"minecraft:hit_ground":      2,
	"minecraft:splash":          2,
	"minecraft:resonate_2":      2,

	// Frequency 3
	"minecraft:item_interact_finish": 3,
	"minecraft:projectile_shoot":     3,
	"minecraft:instrument_play":      3,
	"minecraft:resonate_3":           3,

	// Frequency 4
	"minecraft:entity_action": 4,
	"minecraft:elytra_glide":  4,
	"minecraft:unequip":       4,
	"minecraft:resonate_4":    4,

	// Frequency 5
	"minecraft:entity_dismount": 5,
	"minecraft:equip":           5,
	"minecraft:resonate_5":      5,

	// Frequency 6
	"minecraft:entity_interact": 6,
	"minecraft:shear":           6,
	"minecraft:entity_mount":    6,
	"minecraft:resonate_6":      6,

	// Frequency 7
	"minecraft:entity_damage": 7,
	"minecraft:resonate_7":    7,

	// Frequency 8
	"minecraft:drink":      8,
	"minecraft:eat":        8,
	"minecraft:resonate_8": 8,

	// Frequency 9
	"minecraft:container_close":  9,
	"minecraft:block_close":      9,
	"minecraft:block_deactivate": 9,
	"minecraft:block_detach":     9,
	"minecraft:resonate_9":       9,

	// Frequency 10
	"minecraft:container_open":  10,
	"minecraft:block_open":      10,
	"minecraft:block_activate":  10,
	"minecraft:block_attach":    10,
	"minecraft:prime_fuse":      10,
	"minecraft:note_block_play": 10,
	"minecraft:resonate_10":     10,

	// Frequency 11
	"minecraft:block_change": 11,
	"minecraft:resonate_11":  11,

	// Frequency 12
	"minecraft:block_destroy": 12,
	"minecraft:fluid_pickup":  12,
	"minecraft:resonate_12":   12,

	// Frequency 13
	"minecraft:block_place": 13,
	"minecraft:fluid_place": 13,
	"minecraft:resonate_13": 13,

	// Frequency 14
	"minecraft:entity_place":     14,
	"minecraft:lightning_strike": 14,
	"minecraft:teleport":         14,
	"minecraft:resonate_14":      14,

	// Frequency 15
	"minecraft:entity_die":  15,
	"minecraft:explode":     15,
	"minecraft:resonate_15": 15,
}

func canonicalSculkGameEvent(event string) string {
	s := strings.ToLower(strings.TrimSpace(event))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}

// VibrationFrequency returns the vanilla 26.1.2 vibration frequency (1..15) for
// gameEvent, or 0 if gameEvent does not produce a vibration.
func VibrationFrequency(gameEvent string) int {
	return sculkVibrationFrequencyByEvent[canonicalSculkGameEvent(gameEvent)]
}

// ResonateGameEvent returns the canonical "minecraft:resonate_<1..15>" game
// event identifier for a vibration frequency in 1..15.
func ResonateGameEvent(freq int) string {
	if freq < 1 || freq > 15 {
		return ""
	}
	return "minecraft:resonate_" + strconv.Itoa(freq)
}

// SculkSensorSignalForDistance calculates the redstone power output (1..15) of a
// sculk sensor or calibrated sculk sensor for a vibration at distance dist
// within maxDist, matching vanilla VibrationSystem.getRedstoneStrengthForDistance:
//
//	scale = 15.0 / maxDist
//	max(1, 15 - floor(scale * float32(dist)))
func SculkSensorSignalForDistance(dist, maxDist float64) int {
	if maxDist <= 0 || dist > maxDist {
		return 0
	}
	if dist <= 0 {
		return MaxRedstonePower
	}
	scale := 15.0 / maxDist
	sig := 15 - int(math.Floor(scale*float64(float32(dist))))
	if sig < 1 {
		sig = 1
	}
	if sig > MaxRedstonePower {
		sig = MaxRedstonePower
	}
	return sig
}

// VibrationTravelTicks returns the effective tick delay until activation for a
// vibration at distance blocks (`max(1, floor(float32(distance)))`).
func VibrationTravelTicks(distance float64) int {
	d := int(math.Floor(float64(float32(distance))))
	if d <= 1 {
		return 1
	}
	return d
}

func mthLerp(delta, start, end float64) float64 {
	return start + delta*(end-start)
}

func mthSign(v float64) int {
	if v == 0 || math.IsNaN(v) {
		return 0
	}
	if v > 0 {
		return 1
	}
	return -1
}

func mthFrac(v float64) float64 {
	return v - math.Floor(v)
}

// isBlockInLineMatch mirrors vanilla BlockGetter.isBlockInLine / traverseBlocks
// between from=(fx,fy,fz) and to=(tx,ty,tz).
func isBlockInLineMatch(fx, fy, fz, tx, ty, tz float64, match func(x, y, z int) bool) bool {
	if fx == tx && fy == ty && fz == tz {
		return false
	}
	const eps = -1.0e-7
	endX := mthLerp(eps, tx, fx)
	endY := mthLerp(eps, ty, fy)
	endZ := mthLerp(eps, tz, fz)
	startX := mthLerp(eps, fx, tx)
	startY := mthLerp(eps, fy, ty)
	startZ := mthLerp(eps, fz, tz)

	bx := int(math.Floor(startX))
	by := int(math.Floor(startY))
	bz := int(math.Floor(startZ))
	if match(bx, by, bz) {
		return true
	}

	dx := endX - startX
	dy := endY - startY
	dz := endZ - startZ
	sx := mthSign(dx)
	sy := mthSign(dy)
	sz := mthSign(dz)

	tDeltaX := math.MaxFloat64
	if sx != 0 {
		tDeltaX = float64(sx) / dx
	}
	tDeltaY := math.MaxFloat64
	if sy != 0 {
		tDeltaY = float64(sy) / dy
	}
	tDeltaZ := math.MaxFloat64
	if sz != 0 {
		tDeltaZ = float64(sz) / dz
	}

	var tMaxX, tMaxY, tMaxZ float64
	if sx > 0 {
		tMaxX = tDeltaX * (1.0 - mthFrac(startX))
	} else {
		tMaxX = tDeltaX * mthFrac(startX)
	}
	if sy > 0 {
		tMaxY = tDeltaY * (1.0 - mthFrac(startY))
	} else {
		tMaxY = tDeltaY * mthFrac(startY)
	}
	if sz > 0 {
		tMaxZ = tDeltaZ * (1.0 - mthFrac(startZ))
	} else {
		tMaxZ = tDeltaZ * mthFrac(startZ)
	}

	for tMaxX <= 1.0 || tMaxY <= 1.0 || tMaxZ <= 1.0 {
		if tMaxX < tMaxY {
			if tMaxX < tMaxZ {
				bx += sx
				tMaxX += tDeltaX
			} else {
				bz += sz
				tMaxZ += tDeltaZ
			}
		} else if tMaxY < tMaxZ {
			by += sy
			tMaxY += tDeltaY
		} else {
			bz += sz
			tMaxZ += tDeltaZ
		}
		if match(bx, by, bz) {
			return true
		}
	}
	return false
}

// IsVibrationOccluded checks whether a vibration between (srcX, srcY, srcZ) and
// (dstX, dstY, dstZ) is occluded by `#minecraft:occludes_vibration_signals` (`*_wool`),
// matching vanilla `VibrationSystem.Listener.isOccluded` in 26.1.2.jar:
// snaps both endpoints to block centers `(floor + 0.5)`, nudges `fromCenter` by
// `float32(1e-5)` along each of the 6 `Direction`s, and returns true iff all 6
// rays intersect an occluding wool block via `BlockGetter.isBlockInLine`.
func IsVibrationOccluded(getBlock func(x, y, z int) uint16, srcX, srcY, srcZ, dstX, dstY, dstZ float64) bool {
	if getBlock == nil {
		return false
	}
	fromX := math.Floor(srcX) + 0.5
	fromY := math.Floor(srcY) + 0.5
	fromZ := math.Floor(srcZ) + 0.5
	toX := math.Floor(dstX) + 0.5
	toY := math.Floor(dstY) + 0.5
	toZ := math.Floor(dstZ) + 0.5

	nudge := float64(float32(1.0e-5))
	match := func(x, y, z int) bool {
		return IsWoolBlock(getBlock(x, y, z))
	}
	for _, dir := range allMultifaceDirs {
		nx := fromX + float64(dir.dx)*nudge
		ny := fromY + float64(dir.dy)*nudge
		nz := fromZ + float64(dir.dz)*nudge
		if !isBlockInLineMatch(nx, ny, nz, toX, toY, toZ, match) {
			return false
		}
	}
	return true
}

// IsVibrationOccluded checks whether a vibration between (srcX, srcY, srcZ) and
// (dstX, dstY, dstZ) on c is occluded by any wool block.
func (c *Cache) IsVibrationOccluded(srcX, srcY, srcZ, dstX, dstY, dstZ float64) bool {
	if c == nil {
		return false
	}
	return IsVibrationOccluded(c.GetBlock, srcX, srcY, srcZ, dstX, dstY, dstZ)
}

// --- Vanilla 26.1.2 VibrationSystem$Data Codecs ---

// VibrationInfoData mirrors `net.minecraft.world.level.gameevent.vibrations.VibrationInfo`.
type VibrationInfoData struct {
	GameEvent              string
	Distance               float32
	Pos                    [3]float64
	HasSourceUUID          bool
	SourceUUID             [16]byte
	HasProjectileOwnerUUID bool
	ProjectileOwnerUUID    [16]byte
	SourceEntityID         int32
}

// Clone returns a value copy of v.
func (v *VibrationInfoData) Clone() *VibrationInfoData {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func sculkUUIDToIntArray(u [16]byte) nbt.IntArray {
	return nbt.IntArray{
		int32(binary.BigEndian.Uint32(u[0:4])),
		int32(binary.BigEndian.Uint32(u[4:8])),
		int32(binary.BigEndian.Uint32(u[8:12])),
		int32(binary.BigEndian.Uint32(u[12:16])),
	}
}

func sculkIntArrayToUUID(arr []int32) ([16]byte, bool) {
	var out [16]byte
	if len(arr) != 4 {
		return out, false
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(arr[0]))
	binary.BigEndian.PutUint32(out[4:8], uint32(arr[1]))
	binary.BigEndian.PutUint32(out[8:12], uint32(arr[2]))
	binary.BigEndian.PutUint32(out[12:16], uint32(arr[3]))
	return out, true
}

// ToNBT serializes v using vanilla `VibrationInfo.CODEC`.
func (v *VibrationInfoData) ToNBT() *nbt.Compound {
	if v == nil {
		return nil
	}
	c := nbt.NewCompound().
		Set("game_event", nbt.String(canonicalSculkGameEvent(v.GameEvent))).
		Set("distance", nbt.Float(v.Distance)).
		Set("pos", nbt.List{
			ElemID: nbt.TagDouble,
			Elems: []nbt.Tag{
				nbt.Double(v.Pos[0]),
				nbt.Double(v.Pos[1]),
				nbt.Double(v.Pos[2]),
			},
		})
	if v.HasSourceUUID {
		c.Set("source", sculkUUIDToIntArray(v.SourceUUID))
	}
	if v.HasProjectileOwnerUUID {
		c.Set("projectile_owner", sculkUUIDToIntArray(v.ProjectileOwnerUUID))
	}
	return c
}

// VibrationInfoDataFromNBT decodes a `VibrationInfo` compound written by vanilla `VibrationInfo.CODEC`.
func VibrationInfoDataFromNBT(c *nbt.Compound) (*VibrationInfoData, bool) {
	if c == nil {
		return nil, false
	}
	evTag, ok := c.Get("game_event")
	if !ok {
		return nil, false
	}
	evStr, ok := evTag.(nbt.String)
	if !ok || string(evStr) == "" {
		return nil, false
	}
	out := &VibrationInfoData{
		GameEvent: canonicalSculkGameEvent(string(evStr)),
	}
	if dTag, ok := c.Get("distance"); ok {
		switch dv := dTag.(type) {
		case nbt.Float:
			out.Distance = float32(dv)
		case nbt.Double:
			out.Distance = float32(dv)
		}
	}
	if posTag, ok := c.Get("pos"); ok {
		if list, ok := posTag.(nbt.List); ok && len(list.Elems) == 3 {
			for i := 0; i < 3; i++ {
				switch pv := list.Elems[i].(type) {
				case nbt.Double:
					out.Pos[i] = float64(pv)
				case nbt.Float:
					out.Pos[i] = float64(pv)
				}
			}
		}
	}
	if srcArr, ok := nbtGetIntArray(c, "source"); ok {
		if u, valid := sculkIntArrayToUUID(srcArr); valid {
			out.HasSourceUUID = true
			out.SourceUUID = u
		}
	}
	if projArr, ok := nbtGetIntArray(c, "projectile_owner"); ok {
		if u, valid := sculkIntArrayToUUID(projArr); valid {
			out.HasProjectileOwnerUUID = true
			out.ProjectileOwnerUUID = u
		}
	}
	return out, true
}

// VibrationSelectorData mirrors `net.minecraft.world.level.gameevent.vibrations.VibrationSelector`.
type VibrationSelectorData struct {
	Candidate *VibrationInfoData
	Tick      int64
}

// NewVibrationSelectorData returns an empty VibrationSelector (`tick = -1`).
func NewVibrationSelectorData() VibrationSelectorData {
	return VibrationSelectorData{Tick: -1}
}

// AddCandidate evaluates candidate against any existing candidate on tick,
// matching `VibrationSelector.shouldReplaceVibration` in 26.1.2.jar:
//   - Accepts unconditionally when empty.
//   - Rejects when `tick != s.Tick` (an earlier tick's unpromoted candidate always wins).
//   - On the same tick, prefers strictly smaller `Distance`, breaking ties by strictly higher frequency.
func (s *VibrationSelectorData) AddCandidate(info VibrationInfoData, tick int64) bool {
	if s.Candidate == nil {
		cp := info
		s.Candidate = &cp
		s.Tick = tick
		return true
	}
	if tick != s.Tick {
		return false
	}
	if info.Distance < s.Candidate.Distance {
		cp := info
		s.Candidate = &cp
		return true
	}
	if info.Distance > s.Candidate.Distance {
		return false
	}
	if VibrationFrequency(info.GameEvent) > VibrationFrequency(s.Candidate.GameEvent) {
		cp := info
		s.Candidate = &cp
		return true
	}
	return false
}

// ChosenCandidate returns the winning candidate if `s.Tick < currentGameTime`.
func (s *VibrationSelectorData) ChosenCandidate(currentGameTime int64) (*VibrationInfoData, bool) {
	if s.Candidate == nil {
		return nil, false
	}
	if s.Tick < currentGameTime {
		return s.Candidate.Clone(), true
	}
	return nil, false
}

// StartOver clears the selector (`tick = -1`).
func (s *VibrationSelectorData) StartOver() {
	s.Candidate = nil
	s.Tick = -1
}

// ToNBT serializes s using vanilla `VibrationSelector.CODEC`.
func (s VibrationSelectorData) ToNBT() *nbt.Compound {
	tick := s.Tick
	if s.Candidate == nil {
		tick = -1
	}
	c := nbt.NewCompound()
	if s.Candidate != nil {
		c.Set("event", s.Candidate.ToNBT())
	}
	c.Set("tick", nbt.Long(tick))
	return c
}

// VibrationSelectorDataFromNBT decodes a `VibrationSelector` compound.
func VibrationSelectorDataFromNBT(c *nbt.Compound) VibrationSelectorData {
	out := NewVibrationSelectorData()
	if c == nil {
		return out
	}
	if tTag, ok := c.Get("tick"); ok {
		if tv, ok := tTag.(nbt.Long); ok {
			out.Tick = int64(tv)
		}
	}
	if evTag, ok := c.Get("event"); ok {
		if evComp, ok := evTag.(*nbt.Compound); ok {
			if info, valid := VibrationInfoDataFromNBT(evComp); valid {
				out.Candidate = info
			}
		}
	}
	if out.Candidate == nil {
		out.Tick = -1
	}
	return out
}

// VibrationSystemData mirrors `VibrationSystem.Data` (`listener` in block entity NBT).
type VibrationSystemData struct {
	Current           *VibrationInfoData
	Selector          VibrationSelectorData
	TravelTimeInTicks int
}

// NewVibrationSystemData returns a fresh idle `VibrationSystemData`.
func NewVibrationSystemData() VibrationSystemData {
	return VibrationSystemData{
		Selector: NewVibrationSelectorData(),
	}
}

// Clone returns a deep copy of d.
func (d VibrationSystemData) Clone() VibrationSystemData {
	return VibrationSystemData{
		Current:           d.Current.Clone(),
		Selector:          VibrationSelectorData{Candidate: d.Selector.Candidate.Clone(), Tick: d.Selector.Tick},
		TravelTimeInTicks: d.TravelTimeInTicks,
	}
}

// IsIdle reports whether no vibration is in flight and no candidate is pending.
func (d VibrationSystemData) IsIdle() bool {
	return d.Current == nil && d.Selector.Candidate == nil && d.TravelTimeInTicks <= 0
}

// ToNBT serializes d using vanilla `VibrationSystem.Data.CODEC` (`event`, `selector`, `event_delay`).
func (d VibrationSystemData) ToNBT() *nbt.Compound {
	c := nbt.NewCompound()
	if d.Current != nil {
		c.Set("event", d.Current.ToNBT())
	}
	c.Set("selector", d.Selector.ToNBT())
	delay := d.TravelTimeInTicks
	if delay < 0 {
		delay = 0
	}
	c.Set("event_delay", nbt.Int(delay))
	return c
}

// VibrationSystemDataFromNBT decodes a `listener` compound written by `VibrationSystem.Data.CODEC`.
func VibrationSystemDataFromNBT(c *nbt.Compound) VibrationSystemData {
	out := NewVibrationSystemData()
	if c == nil {
		return out
	}
	if evTag, ok := c.Get("event"); ok {
		if evComp, ok := evTag.(*nbt.Compound); ok {
			if info, valid := VibrationInfoDataFromNBT(evComp); valid {
				out.Current = info
			}
		}
	}
	if selTag, ok := c.Get("selector"); ok {
		if selComp, ok := selTag.(*nbt.Compound); ok {
			out.Selector = VibrationSelectorDataFromNBT(selComp)
		}
	}
	if dTag, ok := c.Get("event_delay"); ok {
		if dv, ok := dTag.(nbt.Int); ok && int(dv) >= 0 {
			out.TravelTimeInTicks = int(dv)
		}
	}
	return out
}
