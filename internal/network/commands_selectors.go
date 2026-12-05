package network

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/server"
	"regionio/internal/world"
)

// trimSpaceFast avoids scanning when s has no leading or trailing whitespace
// (including non-ASCII whitespace bytes >= 0x80).
func trimSpaceFast(s string) string {
	n := len(s)
	if n == 0 {
		return s
	}
	first := s[0]
	last := s[n-1]
	if first > ' ' && first < 0x80 && last > ' ' && last < 0x80 {
		return s
	}
	return strings.TrimSpace(s)
}

// toLowerASCIIFast returns s without allocation when it is already lowercase ASCII.
func toLowerASCIIFast(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || c >= 0x80 {
			return strings.ToLower(s)
		}
	}
	return s
}

func normalizeDimensionFast(dim string) string {
	switch dim {
	case "", world.DimensionOverworld, "overworld":
		return world.DimensionOverworld
	case world.DimensionNether, "nether", "the_nether":
		return world.DimensionNether
	case world.DimensionEnd, "end", "the_end":
		return world.DimensionEnd
	case world.DimensionOverworldCaves, "overworld_caves":
		return world.DimensionOverworldCaves
	default:
		return world.NormalizeDimension(dim)
	}
}

func isValidDimensionFast(norm string) bool {
	return norm == world.DimensionOverworld || norm == world.DimensionNether || norm == world.DimensionEnd
}

// parseUUIDBytes parses a canonical 36-byte hyphenated UUID string
// ("xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx") into [16]byte without allocating.
func parseUUIDBytes(s string) ([16]byte, bool) {
	var out [16]byte
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return out, false
	}
	pos := 0
	for i := 0; i < 16; i++ {
		if pos == 8 || pos == 13 || pos == 18 || pos == 23 {
			pos++
		}
		hi := hexNibble(s[pos])
		lo := hexNibble(s[pos+1])
		if hi|lo == 0xff {
			return out, false
		}
		out[i] = (hi << 4) | lo
		pos += 2
	}
	return out, true
}

func hexNibble(b byte) byte {
	switch {
	case b >= '0' && b <= '9':
		return b - '0'
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10
	default:
		return 0xff
	}
}

// CoordArg represents a single coordinate argument: absolute, tilde-relative
// (~offset), or caret-local (^offset along entity look axes).
type CoordArg struct {
	Value    float64
	Relative bool
	Local    bool
}

// Resolve computes the world coordinate given the entity's current coordinate.
func (c CoordArg) Resolve(origin float64) float64 {
	if c.Relative || c.Local {
		return origin + c.Value
	}
	return c.Value
}

// ParseCoordArg parses an absolute coordinate ("12.5"), tilde-relative
// coordinate ("~" or "~-3.5"), or caret-local coordinate ("^" or "^2.5").
func ParseCoordArg(raw string) (CoordArg, error) {
	raw = trimSpaceFast(raw)
	if raw == "" {
		return CoordArg{}, errors.New("empty coordinate")
	}
	switch raw[0] {
	case '~':
		if len(raw) == 1 {
			return CoordArg{Value: 0, Relative: true}, nil
		}
		v, err := strconv.ParseFloat(raw[1:], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return CoordArg{}, fmt.Errorf("invalid relative coordinate %q", raw)
		}
		return CoordArg{Value: v, Relative: true}, nil
	case '^':
		if len(raw) == 1 {
			return CoordArg{Value: 0, Local: true}, nil
		}
		v, err := strconv.ParseFloat(raw[1:], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return CoordArg{}, fmt.Errorf("invalid local coordinate %q", raw)
		}
		return CoordArg{Value: v, Local: true}, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return CoordArg{}, fmt.Errorf("invalid coordinate %q", raw)
	}
	return CoordArg{Value: v, Relative: false}, nil
}

// ParseVec3Args parses three coordinate tokens and validates that local (^)
// coordinates are not mixed with world/tilde (~) coordinates.
func ParseVec3Args(rawX, rawY, rawZ string) (cx, cy, cz CoordArg, err error) {
	cx, err = ParseCoordArg(rawX)
	if err != nil {
		return cx, cy, cz, fmt.Errorf("Invalid X coordinate: %v", err)
	}
	cy, err = ParseCoordArg(rawY)
	if err != nil {
		return cx, cy, cz, fmt.Errorf("Invalid Y coordinate: %v", err)
	}
	cz, err = ParseCoordArg(rawZ)
	if err != nil {
		return cx, cy, cz, fmt.Errorf("Invalid Z coordinate: %v", err)
	}
	if cx.Local != cy.Local || cy.Local != cz.Local {
		return cx, cy, cz, errors.New("Cannot mix world & local coordinates (everything must either use ^ or not)")
	}
	return cx, cy, cz, nil
}

// ResolveVec3 resolves (cx, cy, cz) relative to (originX, originY, originZ) and
// rotation (yaw, pitch in degrees). When cx/cy/cz are local (^left ^up ^forwards),
// it uses vanilla LocalCoordinates basis vectors.
func ResolveVec3(originX, originY, originZ float64, yaw, pitch float32, cx, cy, cz CoordArg) (x, y, z float64) {
	if cx.Local && cy.Local && cz.Local {
		yawRad := float64(yaw+90.0) * math.Pi / 180.0
		pitchRad := float64(-pitch) * math.Pi / 180.0
		pitchPlus90Rad := float64(-pitch+90.0) * math.Pi / 180.0

		sinYaw, cosYaw := math.Sincos(yawRad)
		sinPitch, cosPitch := math.Sincos(pitchRad)
		sinPitch90, cosPitch90 := math.Sincos(pitchPlus90Rad)

		// Forwards vector:
		fwdX := cosYaw * cosPitch
		fwdY := sinPitch
		fwdZ := sinYaw * cosPitch

		// Up vector:
		upX := cosYaw * cosPitch90
		upY := sinPitch90
		upZ := sinYaw * cosPitch90

		// Left vector = cross(Forwards, Up) in vanilla LocalCoordinates:
		leftX := fwdY*upZ - fwdZ*upY
		leftY := fwdZ*upX - fwdX*upZ
		leftZ := fwdX*upY - fwdY*upX

		left := cx.Value
		up := cy.Value
		forwards := cz.Value

		x = originX + fwdX*forwards + upX*up + leftX*left
		y = originY + fwdY*forwards + upY*up + leftY*left
		z = originZ + fwdZ*forwards + upZ*up + leftZ*left
		return x, y, z
	}
	return cx.Resolve(originX), cy.Resolve(originY), cz.Resolve(originZ)
}

// RotArg represents a yaw or pitch angle argument (absolute or ~relative).
type RotArg struct {
	Value    float32
	Relative bool
}

// ParseRotArg parses a yaw or pitch rotation token ("90", "-45", "~", "~15").
func ParseRotArg(raw string) (RotArg, error) {
	raw = trimSpaceFast(raw)
	if raw == "" {
		return RotArg{}, errors.New("empty rotation")
	}
	if raw[0] == '~' {
		if len(raw) == 1 {
			return RotArg{Value: 0, Relative: true}, nil
		}
		v, err := strconv.ParseFloat(raw[1:], 32)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return RotArg{}, fmt.Errorf("invalid relative rotation %q", raw)
		}
		return RotArg{Value: float32(v), Relative: true}, nil
	}
	v, err := strconv.ParseFloat(raw, 32)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return RotArg{}, fmt.Errorf("invalid rotation %q", raw)
	}
	return RotArg{Value: float32(v), Relative: false}, nil
}

// ResolveYaw normalizes a resolved yaw angle to [-180, 180).
func (r RotArg) ResolveYaw(originYaw float32) float32 {
	v := r.Value
	if r.Relative {
		v += originYaw
	}
	v = float32(math.Mod(float64(v), 360.0))
	if v >= 180.0 {
		v -= 360.0
	} else if v < -180.0 {
		v += 360.0
	}
	return v
}

// ResolvePitch clamps a resolved pitch angle to [-90, 90].
func (r RotArg) ResolvePitch(originPitch float32) float32 {
	v := r.Value
	if r.Relative {
		v += originPitch
	}
	if v > 90.0 {
		v = 90.0
	} else if v < -90.0 {
		v = -90.0
	}
	return v
}

// ComputeFacingRotation computes the vanilla yaw and pitch (in degrees) to look
// from (fromX, fromY, fromZ) toward (toX, toY, toZ).
func ComputeFacingRotation(fromX, fromY, fromZ, toX, toY, toZ float64) (yaw, pitch float32) {
	dx := toX - fromX
	dy := toY - fromY
	dz := toZ - fromZ
	horiz := math.Sqrt(dx*dx + dz*dz)
	if horiz < 1e-7 && math.Abs(dy) < 1e-7 {
		return 0, 0
	}
	yaw = float32(math.Atan2(dz, dx)*180.0/math.Pi) - 90.0
	yaw = float32(math.Mod(float64(yaw), 360.0))
	if yaw >= 180.0 {
		yaw -= 360.0
	} else if yaw < -180.0 {
		yaw += 360.0
	}
	pitch = float32(-(math.Atan2(dy, horiz) * 180.0 / math.Pi))
	if pitch > 90.0 {
		pitch = 90.0
	} else if pitch < -90.0 {
		pitch = -90.0
	}
	return yaw, pitch
}

// ParseGameMode parses a game mode name or numeric alias into server.GameMode*.
func ParseGameMode(raw string) (uint8, string, error) {
	switch toLowerASCIIFast(trimSpaceFast(raw)) {
	case "survival", "s", "0":
		return server.GameModeSurvival, "Survival", nil
	case "creative", "c", "1":
		return server.GameModeCreative, "Creative", nil
	case "adventure", "a", "2":
		return server.GameModeAdventure, "Adventure", nil
	case "spectator", "sp", "3":
		return server.GameModeSpectator, "Spectator", nil
	default:
		return 0, "", fmt.Errorf("unknown game mode %q", raw)
	}
}

// ParseTimeValue parses a time argument for /time set or /time add. Presets
// (day, noon, night, midnight, sunrise, sunset) are accepted when allowPresets
// is true; numeric values with optional t/s/d suffixes are always accepted.
func ParseTimeValue(raw string, allowPresets bool) (int64, error) {
	s := toLowerASCIIFast(trimSpaceFast(raw))
	if s == "" {
		return 0, errors.New("empty time value")
	}
	if allowPresets {
		switch s {
		case "day":
			return 1000, nil
		case "noon":
			return 6000, nil
		case "sunset", "dusk":
			return 12000, nil
		case "night":
			return 13000, nil
		case "midnight":
			return 18000, nil
		case "sunrise", "dawn":
			return 23000, nil
		}
	}
	mult := 1.0
	switch s[len(s)-1] {
	case 'd':
		mult = 24000.0
		s = s[:len(s)-1]
	case 's':
		mult = 20.0
		s = s[:len(s)-1]
	case 't':
		mult = 1.0
		s = s[:len(s)-1]
	}
	if mult == 1.0 {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			if v < 0 {
				return 0, fmt.Errorf("time value %d must be non-negative", v)
			}
			return v, nil
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, fmt.Errorf("invalid time value %q", raw)
	}
	return int64(math.Round(f * mult)), nil
}

// CommandTarget represents a resolved target entity (either a player session or
// a non-player world.Entity).
type CommandTarget struct {
	Player *server.PlayerSession
	Entity world.Entity
}

// IsPlayer reports whether this target is an online player session.
func (t CommandTarget) IsPlayer() bool {
	return t.Player != nil
}

// EntityID returns the runtime entity ID of this target.
func (t CommandTarget) EntityID() int32 {
	if t.Player != nil {
		return t.Player.EntityID
	}
	return t.Entity.ID
}

// Name returns the display/holder name for this target.
func (t CommandTarget) Name() string {
	if t.Player != nil {
		return t.Player.Profile.Name
	}
	if t.Entity.TypeName != "" {
		return t.Entity.TypeName
	}
	return server.FormatUUID(t.Entity.UUID)
}

func entityDisplayName(e *world.Entity) string {
	if e.TypeName != "" {
		return e.TypeName
	}
	return server.FormatUUID(e.UUID)
}

// UUID returns the 16-byte UUID of this target.
func (t CommandTarget) UUID() [16]byte {
	if t.Player != nil {
		return t.Player.Profile.UUID
	}
	return t.Entity.UUID
}

// TypeName returns the canonical entity type identifier (e.g. "minecraft:player").
func (t CommandTarget) TypeName() string {
	if t.Player != nil {
		return "minecraft:player"
	}
	return normalizeEntityTypeID(t.Entity.TypeName)
}

// Dimension returns the canonical dimension identifier of this target.
func (t CommandTarget) Dimension() string {
	if t.Player != nil {
		return t.Player.Dimension()
	}
	return t.Entity.EffectiveDimension()
}

// Position returns the feet coordinates (x, y, z) of this target.
func (t CommandTarget) Position() (x, y, z float64) {
	if t.Player != nil {
		snap := t.Player.Snapshot()
		return snap.X, snap.Y, snap.Z
	}
	return t.Entity.X, t.Entity.Y, t.Entity.Z
}

// EyeHeight returns the eye offset above feet for this target.
func (t CommandTarget) EyeHeight() float64 {
	if t.Player != nil {
		if t.Player.IsSneaking() {
			return 1.27
		}
		return 1.62
	}
	switch normalizeEntityTypeID(t.Entity.TypeName) {
	case "minecraft:item", "minecraft:experience_orb":
		return 0.2125
	case "minecraft:chicken", "minecraft:rabbit", "minecraft:silverfish", "minecraft:endermite", "minecraft:bat", "minecraft:parrot":
		return 0.5
	case "minecraft:pig", "minecraft:wolf", "minecraft:cat", "minecraft:ocelot", "minecraft:fox", "minecraft:spider", "minecraft:cave_spider":
		return 0.65
	case "minecraft:sheep", "minecraft:cow", "minecraft:mooshroom", "minecraft:goat":
		return 1.25
	case "minecraft:enderman":
		return 2.55
	case "minecraft:warden":
		return 2.45
	case "minecraft:iron_golem":
		return 2.3
	default:
		return 1.62
	}
}

// AnchorPosition returns the position at the given anchor ("eyes" or "feet").
func (t CommandTarget) AnchorPosition(anchor string) (x, y, z float64) {
	x, y, z = t.Position()
	if anchor == "eyes" || strings.EqualFold(anchor, "eyes") {
		y += t.EyeHeight()
	}
	return x, y, z
}

// Rotation returns the yaw and pitch (in degrees) of this target.
func (t CommandTarget) Rotation() (yaw, pitch float32) {
	if t.Player != nil {
		snap := t.Player.Snapshot()
		return snap.Yaw, snap.Pitch
	}
	return t.Entity.Yaw, t.Entity.Pitch
}

func normalizeEntityTypeID(raw string) string {
	s := trimSpaceFast(raw)
	if s == "" {
		return ""
	}
	hasUpper := false
	hasColon := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		} else if c == ':' {
			hasColon = true
		} else if c >= 0x80 {
			s = strings.ToLower(s)
			if !strings.Contains(s, ":") {
				return "minecraft:" + s
			}
			return s
		}
	}
	if hasUpper {
		s = strings.ToLower(s)
	}
	if !hasColon {
		return "minecraft:" + s
	}
	return s
}

// CommandContext holds the execution state for a command or /execute chain
// (sender, executing entity, dimension, position, rotation, and anchor).
type CommandContext struct {
	Sender         *server.PlayerSession
	ExecutorPlayer *server.PlayerSession
	ExecutorEntity *world.Entity
	Dimension      string
	X, Y, Z        float64
	Yaw, Pitch     float32
	Anchor         string // "feet" (default) or "eyes"
}

// NewCommandContext constructs the default CommandContext for sender (or world
// spawn when sender is nil / console).
func NewCommandContext(srv *server.Server, sender *server.PlayerSession) CommandContext {
	ctx := CommandContext{
		Sender:         sender,
		ExecutorPlayer: sender,
		Dimension:      world.DimensionOverworld,
		Anchor:         "feet",
	}
	if sender != nil {
		snap := sender.Snapshot()
		ctx.Dimension = normalizeDimensionFast(snap.Dimension)
		ctx.X = snap.X
		ctx.Y = snap.Y
		ctx.Z = snap.Z
		ctx.Yaw = snap.Yaw
		ctx.Pitch = snap.Pitch
	} else if srv != nil {
		wx, wy, wz, wAngle := srv.WorldSpawn()
		ctx.X = float64(wx)
		ctx.Y = float64(wy)
		ctx.Z = float64(wz)
		ctx.Yaw = wAngle
	}
	return ctx
}

// Target returns the current executing entity (`@s`) if present.
func (ctx CommandContext) Target() (CommandTarget, bool) {
	if ctx.ExecutorPlayer != nil {
		return CommandTarget{Player: ctx.ExecutorPlayer}, true
	}
	if ctx.ExecutorEntity != nil {
		return CommandTarget{Entity: *ctx.ExecutorEntity}, true
	}
	return CommandTarget{}, false
}

// hasTarget reports whether ctx has an active executor (`@s`) without copying world.Entity.
func (ctx CommandContext) hasTarget() bool {
	return ctx.ExecutorPlayer != nil || ctx.ExecutorEntity != nil
}

// AnchorOrigin returns (X, Y, Z) adjusted by the current executor's eye height
// when ctx.Anchor == "eyes".
func (ctx CommandContext) AnchorOrigin() (x, y, z float64) {
	x, y, z = ctx.X, ctx.Y, ctx.Z
	if ctx.Anchor != "feet" && (ctx.Anchor == "eyes" || strings.EqualFold(ctx.Anchor, "eyes")) {
		if ctx.ExecutorPlayer != nil {
			if ctx.ExecutorPlayer.IsSneaking() {
				y += 1.27
			} else {
				y += 1.62
			}
		} else if ctx.ExecutorEntity != nil {
			y += (CommandTarget{Entity: *ctx.ExecutorEntity}).EyeHeight()
		} else {
			y += 1.62
		}
	}
	return x, y, z
}

// WithTarget returns a copy of ctx with its executor switched to target.
func (ctx CommandContext) WithTarget(t CommandTarget) CommandContext {
	if t.Player != nil {
		ctx.ExecutorPlayer = t.Player
		ctx.ExecutorEntity = nil
	} else {
		ent := t.Entity
		ctx.ExecutorPlayer = nil
		ctx.ExecutorEntity = &ent
	}
	return ctx
}

// withTargetPtr avoids copying world.Entity onto the heap when the backing
// CommandTarget outlives the recursive /execute call.
func (ctx CommandContext) withTargetPtr(t *CommandTarget) CommandContext {
	if t.Player != nil {
		ctx.ExecutorPlayer = t.Player
		ctx.ExecutorEntity = nil
	} else {
		ctx.ExecutorPlayer = nil
		ctx.ExecutorEntity = &t.Entity
	}
	return ctx
}

// WithAtTarget returns a copy of ctx with its position, rotation, and dimension
// copied from target.
func (ctx CommandContext) WithAtTarget(t CommandTarget) CommandContext {
	if t.Player != nil {
		snap := t.Player.Snapshot()
		ctx.Dimension = normalizeDimensionFast(snap.Dimension)
		ctx.X, ctx.Y, ctx.Z = snap.X, snap.Y, snap.Z
		ctx.Yaw, ctx.Pitch = snap.Yaw, snap.Pitch
		return ctx
	}
	ctx.Dimension = t.Entity.EffectiveDimension()
	ctx.X, ctx.Y, ctx.Z = t.Entity.X, t.Entity.Y, t.Entity.Z
	ctx.Yaw, ctx.Pitch = t.Entity.Yaw, t.Entity.Pitch
	return ctx
}

func (ctx CommandContext) withAtTargetPtr(t *CommandTarget) CommandContext {
	if t.Player != nil {
		snap := t.Player.Snapshot()
		ctx.Dimension = normalizeDimensionFast(snap.Dimension)
		ctx.X, ctx.Y, ctx.Z = snap.X, snap.Y, snap.Z
		ctx.Yaw, ctx.Pitch = snap.Yaw, snap.Pitch
		return ctx
	}
	ctx.Dimension = t.Entity.EffectiveDimension()
	ctx.X, ctx.Y, ctx.Z = t.Entity.X, t.Entity.Y, t.Entity.Z
	ctx.Yaw, ctx.Pitch = t.Entity.Yaw, t.Entity.Pitch
	return ctx
}

func (ctx CommandContext) withAtSelf() (CommandContext, bool) {
	if ctx.ExecutorPlayer != nil {
		snap := ctx.ExecutorPlayer.Snapshot()
		ctx.Dimension = normalizeDimensionFast(snap.Dimension)
		ctx.X, ctx.Y, ctx.Z = snap.X, snap.Y, snap.Z
		ctx.Yaw, ctx.Pitch = snap.Yaw, snap.Pitch
		return ctx, true
	}
	if ctx.ExecutorEntity != nil {
		e := ctx.ExecutorEntity
		ctx.Dimension = e.EffectiveDimension()
		ctx.X, ctx.Y, ctx.Z = e.X, e.Y, e.Z
		ctx.Yaw, ctx.Pitch = e.Yaw, e.Pitch
		return ctx, true
	}
	return ctx, false
}

type floatRange struct {
	hasMin bool
	min    float64
	hasMax bool
	max    float64
}

func parseFloatRange(raw string) (floatRange, error) {
	s := trimSpaceFast(raw)
	if s == "" {
		return floatRange{}, errors.New("empty range")
	}
	if idx := strings.Index(s, ".."); idx >= 0 {
		left := trimSpaceFast(s[:idx])
		right := trimSpaceFast(s[idx+2:])
		if left == "" && right == "" {
			return floatRange{}, fmt.Errorf("invalid range %q", raw)
		}
		var r floatRange
		if left != "" {
			v, err := strconv.ParseFloat(left, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return floatRange{}, fmt.Errorf("invalid range min %q", left)
			}
			r.hasMin = true
			r.min = v
		}
		if right != "" {
			v, err := strconv.ParseFloat(right, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return floatRange{}, fmt.Errorf("invalid range max %q", right)
			}
			r.hasMax = true
			r.max = v
		}
		if r.hasMin && r.hasMax && r.min > r.max {
			return floatRange{}, fmt.Errorf("range min %v > max %v", r.min, r.max)
		}
		return r, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return floatRange{}, fmt.Errorf("invalid range value %q", raw)
	}
	return floatRange{hasMin: true, min: v, hasMax: true, max: v}, nil
}

func (r floatRange) matches(v float64) bool {
	if r.hasMin && v < r.min {
		return false
	}
	if r.hasMax && v > r.max {
		return false
	}
	return true
}

type selectorKind uint8

const (
	selSelf selectorKind = iota
	selNearest
	selRandom
	selAllPlayers
	selAllEntities
)

type selectorSort uint8

const (
	sortArbitrary selectorSort = iota
	sortNearest
	sortFurthest
	sortRandom
)

// parsedSelector is an immutable, pre-validated representation of a target
// selector string that can be safely shared across concurrent goroutines.
type parsedSelector struct {
	kind           selectorKind
	sortMode       selectorSort
	limit          int
	hasLimit       bool
	includeMobs    bool
	excludePlayers bool
	playersOnly    bool
	hasFilters     bool
	requireSameDim bool

	typeInclude []string
	typeExclude []string
	nameInclude []string
	nameExclude []string
	tagInclude  []string
	tagExclude  []string
	teamInclude []string
	teamExclude []string
	gmInclude   []uint8
	gmExclude   []uint8

	hasDistRange  bool
	distRange     floatRange
	hasLevelRange bool
	levelRange    floatRange

	hasRefX, hasRefY, hasRefZ bool
	refX, refY, refZ          float64
	hasDX, hasDY, hasDZ       bool
	dxVal, dyVal, dzVal       float64
	hasBox                    bool
	hasSpatial                bool

	// Inline storage for single-entry filter slices to avoid per-slice heap
	// allocations when parsing uncached selectors.
	inlineStr     [8]string
	inlineStrUsed int
	inlineGM      [2]uint8
	inlineGMUsed  int
}

func appendInlineStr(sel *parsedSelector, s []string, v string) []string {
	if len(s) == 0 && sel.inlineStrUsed < len(sel.inlineStr) {
		idx := sel.inlineStrUsed
		sel.inlineStrUsed++
		sel.inlineStr[idx] = v
		return sel.inlineStr[idx : idx+1 : idx+1]
	}
	return append(s, v)
}

func appendInlineGM(sel *parsedSelector, s []uint8, v uint8) []uint8 {
	if len(s) == 0 && sel.inlineGMUsed < len(sel.inlineGM) {
		idx := sel.inlineGMUsed
		sel.inlineGMUsed++
		sel.inlineGM[idx] = v
		return sel.inlineGM[idx : idx+1 : idx+1]
	}
	return append(s, v)
}

var (
	bareSelSelf        = parsedSelector{kind: selSelf, sortMode: sortArbitrary, limit: 1, hasLimit: true}
	bareSelNearest     = parsedSelector{kind: selNearest, sortMode: sortNearest, limit: 1, hasLimit: true, requireSameDim: true}
	bareSelRandom      = parsedSelector{kind: selRandom, sortMode: sortRandom, limit: 1, hasLimit: true, requireSameDim: true}
	bareSelAllPlayers  = parsedSelector{kind: selAllPlayers, sortMode: sortArbitrary}
	bareSelAllEntities = parsedSelector{kind: selAllEntities, sortMode: sortArbitrary, includeMobs: true}
)

type selectorCacheEntry struct {
	raw string
	sel *parsedSelector
}

const selectorCacheMask = 1023

// Fixed-size lock-free direct-mapped cache for valid parsed selectors.
// Bounded memory (1024 slots), zero mutex contention, safe under -race.
var selectorCache [selectorCacheMask + 1]atomic.Pointer[selectorCacheEntry]

func hashSelectorKey(s string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

func getParsedSelector(token string) (*parsedSelector, error) {
	switch token {
	case "@s":
		return &bareSelSelf, nil
	case "@p":
		return &bareSelNearest, nil
	case "@r":
		return &bareSelRandom, nil
	case "@a":
		return &bareSelAllPlayers, nil
	case "@e":
		return &bareSelAllEntities, nil
	}

	var slot uint64
	cacheable := len(token) <= 256
	if cacheable {
		slot = hashSelectorKey(token) & selectorCacheMask
		if entry := selectorCache[slot].Load(); entry != nil && entry.raw == token {
			return entry.sel, nil
		}
	}

	sel, err := parseSelector(token)
	if err != nil {
		return nil, err
	}
	if cacheable {
		selectorCache[slot].Store(&selectorCacheEntry{raw: token, sel: sel})
	}
	return sel, nil
}

func parseSelector(token string) (*parsedSelector, error) {
	base := token
	var filterStr string
	if openIdx := strings.IndexByte(token, '['); openIdx >= 0 {
		if token[len(token)-1] != ']' {
			return nil, fmt.Errorf("invalid selector syntax %q", token)
		}
		base = token[:openIdx]
		filterStr = trimSpaceFast(token[openIdx+1 : len(token)-1])
	}
	base = toLowerASCIIFast(trimSpaceFast(base))

	sel := &parsedSelector{}
	switch base {
	case "@s":
		sel.kind = selSelf
		sel.sortMode = sortArbitrary
		sel.limit = 1
		sel.hasLimit = true
	case "@p":
		sel.kind = selNearest
		sel.sortMode = sortNearest
		sel.limit = 1
		sel.hasLimit = true
	case "@r":
		sel.kind = selRandom
		sel.sortMode = sortRandom
		sel.limit = 1
		sel.hasLimit = true
	case "@a":
		sel.kind = selAllPlayers
		sel.sortMode = sortArbitrary
	case "@e":
		sel.kind = selAllEntities
		sel.sortMode = sortArbitrary
		sel.includeMobs = true
	default:
		return nil, fmt.Errorf("unknown selector %q", base)
	}

	for rem := filterStr; rem != ""; {
		var part string
		if comma := strings.IndexByte(rem, ','); comma >= 0 {
			part = rem[:comma]
			rem = rem[comma+1:]
		} else {
			part = rem
			rem = ""
		}
		part = trimSpaceFast(part)
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("invalid selector argument %q", part)
		}
		key := toLowerASCIIFast(trimSpaceFast(part[:eq]))
		val := trimSpaceFast(part[eq+1:])
		switch key {
		case "type":
			if len(val) > 0 && val[0] == '!' {
				sel.typeExclude = appendInlineStr(sel, sel.typeExclude, normalizeEntityTypeID(val[1:]))
			} else {
				tID := normalizeEntityTypeID(val)
				sel.typeInclude = appendInlineStr(sel, sel.typeInclude, tID)
				if tID != "minecraft:player" && sel.kind == selRandom {
					sel.includeMobs = true
				}
			}
		case "name":
			neg := len(val) > 0 && val[0] == '!'
			if neg {
				val = trimSpaceFast(val[1:])
			}
			val = strings.Trim(val, `"`)
			if neg {
				sel.nameExclude = appendInlineStr(sel, sel.nameExclude, val)
			} else {
				sel.nameInclude = appendInlineStr(sel, sel.nameInclude, val)
			}
		case "tag":
			if len(val) > 0 && val[0] == '!' {
				sel.tagExclude = appendInlineStr(sel, sel.tagExclude, trimSpaceFast(val[1:]))
			} else {
				sel.tagInclude = appendInlineStr(sel, sel.tagInclude, val)
			}
		case "team":
			if len(val) > 0 && val[0] == '!' {
				sel.teamExclude = appendInlineStr(sel, sel.teamExclude, trimSpaceFast(val[1:]))
			} else {
				sel.teamInclude = appendInlineStr(sel, sel.teamInclude, val)
			}
		case "distance":
			r, err := parseFloatRange(val)
			if err != nil {
				return nil, fmt.Errorf("invalid distance=%s: %w", val, err)
			}
			if r.hasMin && r.min < 0 {
				return nil, fmt.Errorf("distance cannot be negative")
			}
			sel.hasDistRange = true
			sel.distRange = r
			sel.hasSpatial = true
		case "x":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid x=%s", val)
			}
			sel.hasRefX = true
			sel.refX = v
			sel.hasSpatial = true
		case "y":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid y=%s", val)
			}
			sel.hasRefY = true
			sel.refY = v
			sel.hasSpatial = true
		case "z":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid z=%s", val)
			}
			sel.hasRefZ = true
			sel.refZ = v
			sel.hasSpatial = true
		case "dx":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid dx=%s", val)
			}
			sel.hasDX = true
			sel.dxVal = v
			sel.hasBox = true
			sel.hasSpatial = true
		case "dy":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid dy=%s", val)
			}
			sel.hasDY = true
			sel.dyVal = v
			sel.hasBox = true
			sel.hasSpatial = true
		case "dz":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid dz=%s", val)
			}
			sel.hasDZ = true
			sel.dzVal = v
			sel.hasBox = true
			sel.hasSpatial = true
		case "limit", "c":
			n, err := strconv.Atoi(val)
			if err != nil || (key == "limit" && n <= 0) || n == 0 {
				return nil, fmt.Errorf("invalid %s=%s", key, val)
			}
			if n < 0 {
				sel.limit = -n
				sel.sortMode = sortFurthest
			} else {
				sel.limit = n
			}
			sel.hasLimit = true
		case "sort":
			switch toLowerASCIIFast(val) {
			case "nearest":
				sel.sortMode = sortNearest
			case "furthest":
				sel.sortMode = sortFurthest
			case "random":
				sel.sortMode = sortRandom
			case "arbitrary":
				sel.sortMode = sortArbitrary
			default:
				return nil, fmt.Errorf("unknown sort order %q", val)
			}
		case "gamemode":
			neg := len(val) > 0 && val[0] == '!'
			if neg {
				val = trimSpaceFast(val[1:])
			}
			gm, _, err := ParseGameMode(val)
			if err != nil {
				return nil, err
			}
			if neg {
				sel.gmExclude = appendInlineGM(sel, sel.gmExclude, gm)
			} else {
				sel.gmInclude = appendInlineGM(sel, sel.gmInclude, gm)
			}
		case "level":
			r, err := parseFloatRange(val)
			if err != nil {
				return nil, fmt.Errorf("invalid level=%s: %w", val, err)
			}
			sel.hasLevelRange = true
			sel.levelRange = r
		default:
			return nil, fmt.Errorf("unknown selector option %q", key)
		}
	}

	sel.requireSameDim = sel.hasSpatial || sel.kind == selNearest || sel.kind == selRandom
	sel.playersOnly = len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 || sel.hasLevelRange
	if len(sel.typeInclude) > 0 {
		allowsPlayer := false
		for _, want := range sel.typeInclude {
			if want == "minecraft:player" {
				allowsPlayer = true
				break
			}
		}
		if !allowsPlayer {
			sel.excludePlayers = true
		}
	}
	if !sel.excludePlayers {
		for _, ex := range sel.typeExclude {
			if ex == "minecraft:player" {
				sel.excludePlayers = true
				break
			}
		}
	}
	sel.hasFilters = sel.requireSameDim ||
		len(sel.typeInclude) > 0 || len(sel.typeExclude) > 0 ||
		len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 ||
		len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 ||
		len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 ||
		len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 ||
		sel.hasDistRange || sel.hasLevelRange || sel.hasBox

	return sel, nil
}

var entitySlicePool = sync.Pool{
	New: func() any {
		s := make([]world.Entity, 0, 64)
		return &s
	},
}

func borrowEntitySlice() *[]world.Entity {
	return entitySlicePool.Get().(*[]world.Entity)
}

func returnEntitySlice(p *[]world.Entity) {
	if cap(*p) <= 4096 {
		*p = (*p)[:0]
		entitySlicePool.Put(p)
	}
}

var targetSlicePool = sync.Pool{
	New: func() any {
		s := make([]CommandTarget, 0, 16)
		return &s
	},
}

func borrowTargetSlice() *[]CommandTarget {
	return targetSlicePool.Get().(*[]CommandTarget)
}

func returnTargetSlice(p *[]CommandTarget) {
	s := *p
	clear(s)
	if cap(s) <= 256 {
		*p = s[:0]
		targetSlicePool.Put(p)
	}
}

type selectorEvalParams struct {
	refX, refY, refZ float64
	ctxDim           string
	boxMinX, boxMaxX float64
	boxMinY, boxMaxY float64
	boxMinZ, boxMaxZ float64
}

func makeEvalParams(ctx CommandContext, sel *parsedSelector) selectorEvalParams {
	p := selectorEvalParams{
		refX: ctx.X,
		refY: ctx.Y,
		refZ: ctx.Z,
	}
	if sel.hasRefX {
		p.refX = sel.refX
	}
	if sel.hasRefY {
		p.refY = sel.refY
	}
	if sel.hasRefZ {
		p.refZ = sel.refZ
	}
	if sel.requireSameDim {
		p.ctxDim = normalizeDimensionFast(ctx.Dimension)
	}
	if sel.hasBox {
		p.boxMinX, p.boxMaxX = p.refX, p.refX+sel.dxVal
		if p.boxMinX > p.boxMaxX {
			p.boxMinX, p.boxMaxX = p.boxMaxX, p.boxMinX
		}
		p.boxMinY, p.boxMaxY = p.refY, p.refY+sel.dyVal
		if p.boxMinY > p.boxMaxY {
			p.boxMinY, p.boxMaxY = p.boxMaxY, p.boxMinY
		}
		p.boxMinZ, p.boxMaxZ = p.refZ, p.refZ+sel.dzVal
		if p.boxMinZ > p.boxMaxZ {
			p.boxMinZ, p.boxMaxZ = p.boxMaxZ, p.boxMinZ
		}
	}
	return p
}

// loadCandidateEntities appends entities that could spatially match sel into buf.
// Returns (buf, true) when entities were loaded, or (buf, false) when the
// spatial bounds are empty so zero entities can match.
func loadCandidateEntities(em *world.EntityManager, buf []world.Entity, sel *parsedSelector, ep *selectorEvalParams) ([]world.Entity, bool) {
	var minX, maxX, minZ, maxZ float64
	hasXZBounds := false
	if sel.hasDistRange && sel.distRange.hasMax {
		d := sel.distRange.max
		minX, maxX = ep.refX-d, ep.refX+d
		minZ, maxZ = ep.refZ-d, ep.refZ+d
		hasXZBounds = true
	}
	if sel.hasBox {
		if !hasXZBounds {
			minX, maxX = ep.boxMinX, ep.boxMaxX
			minZ, maxZ = ep.boxMinZ, ep.boxMaxZ
			hasXZBounds = true
		} else {
			if ep.boxMinX > minX {
				minX = ep.boxMinX
			}
			if ep.boxMaxX < maxX {
				maxX = ep.boxMaxX
			}
			if ep.boxMinZ > minZ {
				minZ = ep.boxMinZ
			}
			if ep.boxMaxZ < maxZ {
				maxZ = ep.boxMaxZ
			}
		}
	}
	if hasXZBounds {
		if minX > maxX || minZ > maxZ {
			return buf[:0], false
		}
		if maxX-minX <= 4096 && maxZ-minZ <= 4096 && math.Abs(minX) < 1e9 && math.Abs(minZ) < 1e9 {
			minCX := int64(math.Floor(minX-1e-9)) >> 4
			maxCX := int64(math.Floor(maxX+1e-9)) >> 4
			minCZ := int64(math.Floor(minZ-1e-9)) >> 4
			maxCZ := int64(math.Floor(maxZ+1e-9)) >> 4
			centerCX := (minCX + maxCX) >> 1
			centerCZ := (minCZ + maxCZ) >> 1
			rx := max(maxCX-centerCX, centerCX-minCX)
			rz := max(maxCZ-centerCZ, centerCZ-minCZ)
			radius := max(rx, rz)
			if radius <= 64 {
				return em.AppendInChunkRange(buf[:0], int32(centerCX), int32(centerCZ), int32(radius)), true
			}
		}
	}
	return em.AppendAll(buf[:0]), true
}

func matchesName(name string, inc, exc []string) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if strings.EqualFold(name, want) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if strings.EqualFold(name, ex) {
			return false
		}
	}
	return true
}

func matchesType(tID string, inc, exc []string) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if tID == want {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if tID == ex {
			return false
		}
	}
	return true
}

func matchesGameMode(gm uint8, inc, exc []uint8) bool {
	if len(inc) > 0 {
		ok := false
		for _, want := range inc {
			if gm == want {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, ex := range exc {
		if gm == ex {
			return false
		}
	}
	return true
}

func matchesTeam(srv *server.Server, name string, inc, exc []string) bool {
	teamName := ""
	if tm, ok := srv.PlayerTeam(name); ok && tm != nil {
		teamName = tm.Name
	}
	for _, req := range inc {
		if !strings.EqualFold(teamName, req) {
			return false
		}
	}
	for _, ex := range exc {
		if strings.EqualFold(teamName, ex) {
			return false
		}
	}
	return true
}

func matchesPlayerTags(srv *server.Server, p *server.PlayerSession, inc, exc []string) bool {
	for _, req := range inc {
		if !srv.HasPlayerTag(p, req) {
			return false
		}
	}
	for _, ex := range exc {
		if srv.HasPlayerTag(p, ex) {
			return false
		}
	}
	return true
}

func matchesEntityTags(srv *server.Server, entityID int32, inc, exc []string) bool {
	for _, req := range inc {
		if !srv.HasEntityTag(entityID, req) {
			return false
		}
	}
	for _, ex := range exc {
		if srv.HasEntityTag(entityID, ex) {
			return false
		}
	}
	return true
}

func matchesSpatialPos(x, y, z float64, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if sel.hasBox {
		if x < ep.boxMinX || x > ep.boxMaxX || y < ep.boxMinY || y > ep.boxMaxY || z < ep.boxMinZ || z > ep.boxMaxZ {
			return 0, false
		}
	}
	if sel.hasDistRange || sel.sortMode == sortNearest || sel.sortMode == sortFurthest {
		dx := x - ep.refX
		dy := y - ep.refY
		dz := z - ep.refZ
		if sel.hasDistRange {
			if sel.distRange.hasMax {
				maxD := sel.distRange.max
				if dx > maxD || dx < -maxD || dy > maxD || dy < -maxD || dz > maxD || dz < -maxD {
					return 0, false
				}
			}
			distSq = dx*dx + dy*dy + dz*dz
			if !sel.distRange.matches(math.Sqrt(distSq)) {
				return 0, false
			}
			return distSq, true
		}
		return dx*dx + dy*dy + dz*dz, true
	}
	return 0, true
}

// matchesPlayerCheap checks all lock-free predicates on a PlayerSnapshot.
func matchesPlayerCheap(s *server.PlayerSnapshot, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if ep.ctxDim != "" && normalizeDimensionFast(s.Dimension) != ep.ctxDim {
		return 0, false
	}
	if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
		if !matchesName(s.Profile.Name, sel.nameInclude, sel.nameExclude) {
			return 0, false
		}
	}
	if len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 {
		if !matchesGameMode(s.GameMode, sel.gmInclude, sel.gmExclude) {
			return 0, false
		}
	}
	return matchesSpatialPos(s.X, s.Y, s.Z, sel, ep)
}

// matchesPlayerSlow checks lock-acquiring predicates (level, tags, team).
// Returns the resolved *server.PlayerSession if looked up (may be nil if not
// needed yet; ok==false if the player disconnected or failed a predicate).
func matchesPlayerSlow(srv *server.Server, s *server.PlayerSnapshot, sel *parsedSelector) (*server.PlayerSession, bool) {
	var p *server.PlayerSession
	if sel.hasLevelRange || len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
		p = srv.PlayerByName(s.Profile.Name)
		if p == nil {
			return nil, false
		}
		if sel.hasLevelRange && !sel.levelRange.matches(float64(p.ExperienceLevel())) {
			return nil, false
		}
		if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
			if !matchesPlayerTags(srv, p, sel.tagInclude, sel.tagExclude) {
				return nil, false
			}
		}
	}
	if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
		if !matchesTeam(srv, s.Profile.Name, sel.teamInclude, sel.teamExclude) {
			return nil, false
		}
	}
	return p, true
}

// matchesEntityCheap checks all lock-free predicates on a world.Entity.
func matchesEntityCheap(e *world.Entity, sel *parsedSelector, ep *selectorEvalParams) (distSq float64, ok bool) {
	if ep.ctxDim != "" && e.EffectiveDimension() != ep.ctxDim {
		return 0, false
	}
	if len(sel.typeInclude) > 0 || len(sel.typeExclude) > 0 {
		if !matchesType(normalizeEntityTypeID(e.TypeName), sel.typeInclude, sel.typeExclude) {
			return 0, false
		}
	}
	if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
		if !matchesName(entityDisplayName(e), sel.nameInclude, sel.nameExclude) {
			return 0, false
		}
	}
	return matchesSpatialPos(e.X, e.Y, e.Z, sel, ep)
}

// matchesEntitySlow checks lock-acquiring predicates (tags, team) on a world.Entity.
func matchesEntitySlow(srv *server.Server, e *world.Entity, sel *parsedSelector) bool {
	if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
		if !matchesEntityTags(srv, e.ID, sel.tagInclude, sel.tagExclude) {
			return false
		}
	}
	if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
		if !matchesTeam(srv, entityDisplayName(e), sel.teamInclude, sel.teamExclude) {
			return false
		}
	}
	return true
}

func matchesSelf(srv *server.Server, ctx CommandContext, sel *parsedSelector, ep *selectorEvalParams, t *CommandTarget) bool {
	if t.Player != nil {
		if sel.excludePlayers {
			return false
		}
		if len(sel.nameInclude) > 0 || len(sel.nameExclude) > 0 {
			if !matchesName(t.Player.Profile.Name, sel.nameInclude, sel.nameExclude) {
				return false
			}
		}
		needSnap := ep.ctxDim != "" || len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 || sel.hasDistRange || sel.hasBox
		if needSnap {
			snap := t.Player.Snapshot()
			if ep.ctxDim != "" && normalizeDimensionFast(snap.Dimension) != ep.ctxDim {
				return false
			}
			if len(sel.gmInclude) > 0 || len(sel.gmExclude) > 0 {
				if !matchesGameMode(snap.GameMode, sel.gmInclude, sel.gmExclude) {
					return false
				}
			}
			if sel.hasDistRange || sel.hasBox {
				if _, ok := matchesSpatialPos(snap.X, snap.Y, snap.Z, sel, ep); !ok {
					return false
				}
			}
		}
		if sel.hasLevelRange && !sel.levelRange.matches(float64(t.Player.ExperienceLevel())) {
			return false
		}
		if len(sel.tagInclude) > 0 || len(sel.tagExclude) > 0 {
			if !matchesPlayerTags(srv, t.Player, sel.tagInclude, sel.tagExclude) {
				return false
			}
		}
		if len(sel.teamInclude) > 0 || len(sel.teamExclude) > 0 {
			if !matchesTeam(srv, t.Player.Profile.Name, sel.teamInclude, sel.teamExclude) {
				return false
			}
		}
		return true
	}

	if sel.playersOnly {
		return false
	}
	e := &t.Entity
	if _, ok := matchesEntityCheap(e, sel, ep); !ok {
		return false
	}
	return matchesEntitySlow(srv, e, sel)
}

type matchRef struct {
	player   *server.PlayerSession
	snapIdx  int32 // >= 0 for player snapshot index; -1 for entity
	entIdx   int32 // >= 0 for entBuf index; -1 for player
	entityID int32
	distSq   float64
}

func cmpMatchRefArbitrary(a, b matchRef) int {
	aEnt := a.entIdx >= 0
	bEnt := b.entIdx >= 0
	if aEnt != bEnt {
		if !aEnt {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.entityID, b.entityID)
}

func cmpMatchRefNearest(a, b matchRef) int {
	if a.distSq != b.distSq {
		if a.distSq < b.distSq {
			return -1
		}
		return 1
	}
	return cmpMatchRefArbitrary(a, b)
}

func cmpMatchRefFurthest(a, b matchRef) int {
	if a.distSq != b.distSq {
		if a.distSq > b.distSq {
			return -1
		}
		return 1
	}
	return cmpMatchRefArbitrary(a, b)
}

func cmpMatchRef(mode selectorSort, a, b matchRef) int {
	switch mode {
	case sortNearest:
		return cmpMatchRefNearest(a, b)
	case sortFurthest:
		return cmpMatchRefFurthest(a, b)
	default:
		return cmpMatchRefArbitrary(a, b)
	}
}

func insertTopK(refs []matchRef, limit int, mode selectorSort, cand matchRef) []matchRef {
	n := len(refs)
	if n < limit {
		refs = append(refs, cand)
		i := n
		for i > 0 && cmpMatchRef(mode, cand, refs[i-1]) < 0 {
			refs[i] = refs[i-1]
			i--
		}
		refs[i] = cand
		return refs
	}
	if cmpMatchRef(mode, cand, refs[limit-1]) >= 0 {
		return refs
	}
	i := limit - 1
	for i > 0 && cmpMatchRef(mode, cand, refs[i-1]) < 0 {
		refs[i] = refs[i-1]
		i--
	}
	refs[i] = cand
	return refs
}

// ResolveTargets resolves a vanilla target selector (@s, @p, @r, @a, @e with
// optional [...] filter arguments), player username, or entity UUID.
func ResolveTargets(srv *server.Server, ctx CommandContext, rawSelector string) ([]CommandTarget, error) {
	if rawSelector == "@s" {
		if srv == nil {
			return nil, errors.New("server unavailable")
		}
		if ctx.ExecutorPlayer != nil {
			return []CommandTarget{{Player: ctx.ExecutorPlayer}}, nil
		}
		if ctx.ExecutorEntity != nil {
			return []CommandTarget{{Entity: *ctx.ExecutorEntity}}, nil
		}
		return []CommandTarget{}, nil
	}
	out, err := resolveTargetsInto(nil, srv, ctx, rawSelector)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return []CommandTarget{}, nil
	}
	return out, nil
}

func resolveTargetsInto(dst []CommandTarget, srv *server.Server, ctx CommandContext, rawSelector string) ([]CommandTarget, error) {
	if srv == nil {
		return nil, errors.New("server unavailable")
	}
	token := trimSpaceFast(rawSelector)
	if token == "" {
		return nil, errors.New("empty target selector")
	}

	if token[0] != '@' {
		if p := srv.PlayerByName(token); p != nil {
			return append(dst, CommandTarget{Player: p}), nil
		}
		if wantUUID, ok := parseUUIDBytes(token); ok && srv.Entities() != nil {
			entPtr := borrowEntitySlice()
			entBuf := srv.Entities().AppendAll((*entPtr)[:0])
			for i := range entBuf {
				if entBuf[i].UUID == wantUUID {
					ent := entBuf[i]
					*entPtr = entBuf
					returnEntitySlice(entPtr)
					return append(dst, CommandTarget{Entity: ent}), nil
				}
			}
			*entPtr = entBuf
			returnEntitySlice(entPtr)
		}
		return nil, fmt.Errorf("Player %q not found", token)
	}

	sel, err := getParsedSelector(token)
	if err != nil {
		return nil, err
	}

	if sel.kind == selSelf {
		t, ok := ctx.Target()
		if !ok {
			return dst, nil
		}
		if !sel.hasFilters {
			return append(dst, t), nil
		}
		ep := makeEvalParams(ctx, sel)
		if matchesSelf(srv, ctx, sel, &ep, &t) {
			return append(dst, t), nil
		}
		return dst, nil
	}

	ep := makeEvalParams(ctx, sel)
	checkPlayers := !sel.excludePlayers
	checkMobs := sel.includeMobs && !sel.playersOnly && srv.Entities() != nil

	// Fast path for single-target selectors (@p, @r, @e[...,limit=1], etc.).
	if sel.hasLimit && sel.limit == 1 {
		if res, ok := resolveSingleTarget(dst, srv, sel, &ep, checkPlayers, checkMobs); ok {
			return res, nil
		}
		// Fall through to general path only if a winning player disconnected
		// between PlayerSnapshots() and PlayerByName().
	}

	var snaps []server.PlayerSnapshot
	if checkPlayers {
		snaps = srv.PlayerSnapshots()
	}

	var refBuf [32]matchRef
	refs := refBuf[:0]
	topK := sel.hasLimit && sel.limit <= 16 && sel.sortMode != sortRandom

	for i := range snaps {
		s := &snaps[i]
		distSq, ok := matchesPlayerCheap(s, sel, &ep)
		if !ok {
			continue
		}
		cand := matchRef{
			snapIdx:  int32(i),
			entIdx:   -1,
			entityID: s.EntityID,
			distSq:   distSq,
		}
		if topK && len(refs) == sel.limit && cmpMatchRef(sel.sortMode, cand, refs[sel.limit-1]) >= 0 {
			continue
		}
		p, ok := matchesPlayerSlow(srv, s, sel)
		if !ok {
			continue
		}
		cand.player = p
		if topK {
			refs = insertTopK(refs, sel.limit, sel.sortMode, cand)
		} else {
			refs = append(refs, cand)
		}
	}

	// For sortArbitrary, all players precede all entities; if we already have
	// enough matching players to satisfy limit, skip entity scanning completely.
	if checkMobs && sel.sortMode == sortArbitrary && sel.hasLimit && len(refs) >= sel.limit {
		checkMobs = false
	}

	var entPtr *[]world.Entity
	var entBuf []world.Entity
	if checkMobs {
		entPtr = borrowEntitySlice()
		var ok bool
		entBuf, ok = loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, &ep)
		if ok {
			arbPrune := topK && sel.sortMode == sortArbitrary
			for i := range entBuf {
				e := &entBuf[i]
				if arbPrune && len(refs) == sel.limit && refs[sel.limit-1].entIdx >= 0 && e.ID >= refs[sel.limit-1].entityID {
					continue
				}
				distSq, ok := matchesEntityCheap(e, sel, &ep)
				if !ok {
					continue
				}
				cand := matchRef{
					snapIdx:  -1,
					entIdx:   int32(i),
					entityID: e.ID,
					distSq:   distSq,
				}
				if topK && len(refs) == sel.limit && cmpMatchRef(sel.sortMode, cand, refs[sel.limit-1]) >= 0 {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				if topK {
					refs = insertTopK(refs, sel.limit, sel.sortMode, cand)
				} else {
					refs = append(refs, cand)
				}
			}
		}
	}

	if !topK && len(refs) > 1 {
		switch sel.sortMode {
		case sortArbitrary:
			slices.SortFunc(refs, cmpMatchRefArbitrary)
		case sortNearest:
			slices.SortFunc(refs, cmpMatchRefNearest)
		case sortFurthest:
			slices.SortFunc(refs, cmpMatchRefFurthest)
		case sortRandom:
			rand.Shuffle(len(refs), func(i, j int) {
				refs[i], refs[j] = refs[j], refs[i]
			})
		}
	}

	if sel.hasLimit && len(refs) > sel.limit {
		refs = refs[:sel.limit]
	}

	if len(refs) > 0 {
		if dst == nil {
			dst = make([]CommandTarget, 0, len(refs))
		}
		for i := range refs {
			r := &refs[i]
			if r.entIdx >= 0 {
				dst = append(dst, CommandTarget{Entity: entBuf[r.entIdx]})
			} else {
				p := r.player
				if p == nil {
					p = srv.PlayerByName(snaps[r.snapIdx].Profile.Name)
				}
				if p != nil {
					dst = append(dst, CommandTarget{Player: p})
				}
			}
		}
	}

	if entPtr != nil {
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	return dst, nil
}

// resolveSingleTarget handles limit==1 selectors (@p, @r, @e[...,limit=1]) in a
// single pass without allocating candidate slices or sorting.
func resolveSingleTarget(dst []CommandTarget, srv *server.Server, sel *parsedSelector, ep *selectorEvalParams, checkPlayers, checkMobs bool) ([]CommandTarget, bool) {
	var snaps []server.PlayerSnapshot
	if checkPlayers {
		snaps = srv.PlayerSnapshots()
	}

	hasBest := false
	var best matchRef
	randomSeen := 0

	for i := range snaps {
		s := &snaps[i]
		distSq, ok := matchesPlayerCheap(s, sel, ep)
		if !ok {
			continue
		}
		cand := matchRef{
			snapIdx:  int32(i),
			entIdx:   -1,
			entityID: s.EntityID,
			distSq:   distSq,
		}
		if sel.sortMode != sortRandom && hasBest && cmpMatchRef(sel.sortMode, cand, best) >= 0 {
			continue
		}
		p, ok := matchesPlayerSlow(srv, s, sel)
		if !ok {
			continue
		}
		cand.player = p
		if sel.sortMode == sortRandom {
			randomSeen++
			if randomSeen == 1 || rand.Intn(randomSeen) == 0 {
				best = cand
				hasBest = true
			}
		} else {
			best = cand
			hasBest = true
		}
	}

	// For sortArbitrary, any matching player beats every entity.
	if checkMobs && sel.sortMode == sortArbitrary && hasBest {
		checkMobs = false
	}

	var entPtr *[]world.Entity
	var entBuf []world.Entity
	if checkMobs {
		entPtr = borrowEntitySlice()
		var ok bool
		entBuf, ok = loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, ep)
		if ok {
			arbPrune := sel.sortMode == sortArbitrary
			for i := range entBuf {
				e := &entBuf[i]
				if arbPrune && hasBest && e.ID >= best.entityID {
					continue
				}
				distSq, ok := matchesEntityCheap(e, sel, ep)
				if !ok {
					continue
				}
				cand := matchRef{
					snapIdx:  -1,
					entIdx:   int32(i),
					entityID: e.ID,
					distSq:   distSq,
				}
				if sel.sortMode != sortRandom && hasBest && cmpMatchRef(sel.sortMode, cand, best) >= 0 {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				if sel.sortMode == sortRandom {
					randomSeen++
					if randomSeen == 1 || rand.Intn(randomSeen) == 0 {
						best = cand
						hasBest = true
					}
				} else {
					best = cand
					hasBest = true
				}
			}
		}
	}

	if !hasBest {
		if entPtr != nil {
			*entPtr = entBuf
			returnEntitySlice(entPtr)
		}
		return dst, true
	}

	if best.entIdx >= 0 {
		ent := entBuf[best.entIdx]
		*entPtr = entBuf
		returnEntitySlice(entPtr)
		return append(dst, CommandTarget{Entity: ent}), true
	}

	if entPtr != nil {
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	p := best.player
	if p == nil {
		p = srv.PlayerByName(snaps[best.snapIdx].Profile.Name)
	}
	if p == nil {
		return dst, false
	}
	return append(dst, CommandTarget{Player: p}), true
}

// selectorCount counts targets matching rawSelector without allocating
// CommandTarget slices or sorting. When stopAtFirst is true, it short-circuits
// as soon as 1 matching target is found (used by non-terminal /execute if|unless entity).
func selectorCount(srv *server.Server, ctx CommandContext, rawSelector string, stopAtFirst bool) (int, error) {
	if srv == nil {
		return 0, errors.New("server unavailable")
	}
	token := trimSpaceFast(rawSelector)
	if token == "" {
		return 0, errors.New("empty target selector")
	}
	if token[0] != '@' {
		if srv.PlayerByName(token) != nil {
			return 1, nil
		}
		if wantUUID, ok := parseUUIDBytes(token); ok && srv.Entities() != nil {
			entPtr := borrowEntitySlice()
			entBuf := srv.Entities().AppendAll((*entPtr)[:0])
			found := 0
			for i := range entBuf {
				if entBuf[i].UUID == wantUUID {
					found = 1
					break
				}
			}
			*entPtr = entBuf
			returnEntitySlice(entPtr)
			if found > 0 {
				return 1, nil
			}
		}
		return 0, fmt.Errorf("Player %q not found", token)
	}

	sel, err := getParsedSelector(token)
	if err != nil {
		return 0, err
	}

	if sel.kind == selSelf {
		if !ctx.hasTarget() {
			return 0, nil
		}
		if !sel.hasFilters {
			return 1, nil
		}
		t, _ := ctx.Target()
		ep := makeEvalParams(ctx, sel)
		if matchesSelf(srv, ctx, sel, &ep, &t) {
			return 1, nil
		}
		return 0, nil
	}

	ep := makeEvalParams(ctx, sel)
	maxCount := 0
	if stopAtFirst {
		maxCount = 1
	} else if sel.hasLimit {
		maxCount = sel.limit
	}

	count := 0
	if !sel.excludePlayers {
		snaps := srv.PlayerSnapshots()
		for i := range snaps {
			s := &snaps[i]
			if _, ok := matchesPlayerCheap(s, sel, &ep); !ok {
				continue
			}
			p, ok := matchesPlayerSlow(srv, s, sel)
			if !ok {
				continue
			}
			if p == nil && srv.PlayerByName(s.Profile.Name) == nil {
				continue
			}
			count++
			if maxCount > 0 && count >= maxCount {
				return count, nil
			}
		}
	}

	if sel.includeMobs && !sel.playersOnly && srv.Entities() != nil {
		entPtr := borrowEntitySlice()
		entBuf, ok := loadCandidateEntities(srv.Entities(), (*entPtr)[:0], sel, &ep)
		if ok {
			for i := range entBuf {
				e := &entBuf[i]
				if _, ok := matchesEntityCheap(e, sel, &ep); !ok {
					continue
				}
				if !matchesEntitySlow(srv, e, sel) {
					continue
				}
				count++
				if maxCount > 0 && count >= maxCount {
					*entPtr = entBuf
					returnEntitySlice(entPtr)
					return count, nil
				}
			}
		}
		*entPtr = entBuf
		returnEntitySlice(entPtr)
	}
	return count, nil
}

// ResolveTargetSessions resolves a selector or player name to matching online
// player sessions.
func ResolveTargetSessions(srv *server.Server, ctx CommandContext, token string) ([]*server.PlayerSession, error) {
	tp := borrowTargetSlice()
	targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, token)
	if err != nil {
		*tp = targets
		returnTargetSlice(tp)
		return nil, err
	}
	players := make([]*server.PlayerSession, 0, len(targets))
	for i := range targets {
		if targets[i].Player != nil {
			players = append(players, targets[i].Player)
		}
	}
	*tp = targets
	returnTargetSlice(tp)
	return players, nil
}

func resolveTargetSession(srv *server.Server, sender *server.PlayerSession, token string) *server.PlayerSession {
	players, err := ResolveTargetSessions(srv, NewCommandContext(srv, sender), token)
	if err != nil || len(players) == 0 {
		return nil
	}
	return players[0]
}

func resolveScoreHolder(srv *server.Server, ctx CommandContext, token string) (string, bool) {
	if len(token) > 0 && token[0] == '@' {
		if token == "@s" {
			if ctx.ExecutorPlayer != nil {
				return ctx.ExecutorPlayer.Profile.Name, true
			}
			if ctx.ExecutorEntity != nil {
				return entityDisplayName(ctx.ExecutorEntity), true
			}
			return "", false
		}
		tp := borrowTargetSlice()
		targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, token)
		var name string
		ok := err == nil && len(targets) == 1
		if ok {
			name = targets[0].Name()
		}
		*tp = targets
		returnTargetSlice(tp)
		return name, ok
	}
	return trimSpaceFast(token), token != ""
}

func findTargetByEntityID(srv *server.Server, entityID int32) (CommandTarget, bool) {
	if srv == nil || entityID <= 0 {
		return CommandTarget{}, false
	}
	if entityID > 1000 && srv.Entities() != nil {
		if ent := srv.Entities().Get(entityID); ent != nil {
			return CommandTarget{Entity: *ent}, true
		}
	}
	for _, snap := range srv.PlayerSnapshots() {
		if snap.EntityID == entityID {
			if p := srv.PlayerByName(snap.Profile.Name); p != nil {
				return CommandTarget{Player: p}, true
			}
		}
	}
	if entityID <= 1000 && srv.Entities() != nil {
		if ent := srv.Entities().Get(entityID); ent != nil {
			return CommandTarget{Entity: *ent}, true
		}
	}
	return CommandTarget{}, false
}

func expandSelectorTokenToPlayerNames(srv *server.Server, ctx CommandContext, tok string) []string {
	if len(tok) == 0 || tok[0] != '@' {
		return []string{tok}
	}
	tp := borrowTargetSlice()
	targets, err := resolveTargetsInto((*tp)[:0], srv, ctx, tok)
	if err != nil || len(targets) == 0 {
		*tp = targets
		returnTargetSlice(tp)
		return []string{tok}
	}
	out := make([]string, 0, len(targets))
	for i := range targets {
		out = append(out, targets[i].Name())
	}
	*tp = targets
	returnTargetSlice(tp)
	return out
}
