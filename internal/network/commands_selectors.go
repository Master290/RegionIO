package network

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"

	"regionio/internal/server"
	"regionio/internal/world"
)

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
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return CoordArg{}, errors.New("empty coordinate")
	}
	if strings.HasPrefix(raw, "~") {
		rest := strings.TrimPrefix(raw, "~")
		if rest == "" {
			return CoordArg{Value: 0, Relative: true}, nil
		}
		v, err := strconv.ParseFloat(rest, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return CoordArg{}, fmt.Errorf("invalid relative coordinate %q", raw)
		}
		return CoordArg{Value: v, Relative: true}, nil
	}
	if strings.HasPrefix(raw, "^") {
		rest := strings.TrimPrefix(raw, "^")
		if rest == "" {
			return CoordArg{Value: 0, Local: true}, nil
		}
		v, err := strconv.ParseFloat(rest, 64)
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
	localCount := 0
	if cx.Local {
		localCount++
	}
	if cy.Local {
		localCount++
	}
	if cz.Local {
		localCount++
	}
	if localCount > 0 && localCount < 3 {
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

		cosYaw := math.Cos(yawRad)
		sinYaw := math.Sin(yawRad)
		cosPitch := math.Cos(pitchRad)
		sinPitch := math.Sin(pitchRad)
		cosPitch90 := math.Cos(pitchPlus90Rad)
		sinPitch90 := math.Sin(pitchPlus90Rad)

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
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RotArg{}, errors.New("empty rotation")
	}
	if strings.HasPrefix(raw, "~") {
		rest := strings.TrimPrefix(raw, "~")
		if rest == "" {
			return RotArg{Value: 0, Relative: true}, nil
		}
		v, err := strconv.ParseFloat(rest, 32)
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
	switch strings.ToLower(strings.TrimSpace(raw)) {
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
	s := strings.ToLower(strings.TrimSpace(raw))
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
	switch {
	case strings.HasSuffix(s, "d"):
		mult = 24000.0
		s = strings.TrimSuffix(s, "d")
	case strings.HasSuffix(s, "s"):
		mult = 20.0
		s = strings.TrimSuffix(s, "s")
	case strings.HasSuffix(s, "t"):
		mult = 1.0
		s = strings.TrimSuffix(s, "t")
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
	if strings.EqualFold(anchor, "eyes") {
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
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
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
		ctx.Dimension = world.NormalizeDimension(snap.Dimension)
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

// AnchorOrigin returns (X, Y, Z) adjusted by the current executor's eye height
// when ctx.Anchor == "eyes".
func (ctx CommandContext) AnchorOrigin() (x, y, z float64) {
	x, y, z = ctx.X, ctx.Y, ctx.Z
	if strings.EqualFold(ctx.Anchor, "eyes") {
		if t, ok := ctx.Target(); ok {
			y += t.EyeHeight()
		} else {
			y += 1.62
		}
	}
	return x, y, z
}

// WithTarget returns a copy of ctx with its executor switched to target.
func (ctx CommandContext) WithTarget(t CommandTarget) CommandContext {
	if t.IsPlayer() {
		ctx.ExecutorPlayer = t.Player
		ctx.ExecutorEntity = nil
	} else {
		ent := t.Entity
		ctx.ExecutorPlayer = nil
		ctx.ExecutorEntity = &ent
	}
	return ctx
}

// WithAtTarget returns a copy of ctx with its position, rotation, and dimension
// copied from target.
func (ctx CommandContext) WithAtTarget(t CommandTarget) CommandContext {
	ctx.Dimension = world.NormalizeDimension(t.Dimension())
	ctx.X, ctx.Y, ctx.Z = t.Position()
	ctx.Yaw, ctx.Pitch = t.Rotation()
	return ctx
}

type floatRange struct {
	hasMin bool
	min    float64
	hasMax bool
	max    float64
}

func parseFloatRange(raw string) (floatRange, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return floatRange{}, errors.New("empty range")
	}
	if idx := strings.Index(s, ".."); idx >= 0 {
		left := strings.TrimSpace(s[:idx])
		right := strings.TrimSpace(s[idx+2:])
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

// ResolveTargets resolves a vanilla target selector (@s, @p, @r, @a, @e with
// optional [...] filter arguments), player username, or entity UUID.
func ResolveTargets(srv *server.Server, ctx CommandContext, rawSelector string) ([]CommandTarget, error) {
	if srv == nil {
		return nil, errors.New("server unavailable")
	}
	token := strings.TrimSpace(rawSelector)
	if token == "" {
		return nil, errors.New("empty target selector")
	}

	if !strings.HasPrefix(token, "@") {
		if p := srv.PlayerByName(token); p != nil {
			return []CommandTarget{{Player: p}}, nil
		}
		if srv.Entities() != nil {
			for _, ent := range srv.Entities().All() {
				if strings.EqualFold(server.FormatUUID(ent.UUID), token) {
					return []CommandTarget{{Entity: ent}}, nil
				}
			}
		}
		return nil, fmt.Errorf("Player %q not found", token)
	}

	base := token
	var filterStr string
	if openIdx := strings.IndexByte(token, '['); openIdx >= 0 {
		if !strings.HasSuffix(token, "]") {
			return nil, fmt.Errorf("invalid selector syntax %q", token)
		}
		base = token[:openIdx]
		filterStr = strings.TrimSpace(token[openIdx+1 : len(token)-1])
	}
	base = strings.ToLower(strings.TrimSpace(base))

	var (
		defaultSort  string
		defaultLimit int
		includeMobs  bool
		selfOnly     bool
	)
	switch base {
	case "@s":
		selfOnly = true
		defaultSort = "arbitrary"
		defaultLimit = 1
	case "@p":
		defaultSort = "nearest"
		defaultLimit = 1
	case "@r":
		defaultSort = "random"
		defaultLimit = 1
	case "@a":
		defaultSort = "arbitrary"
	case "@e":
		defaultSort = "arbitrary"
		includeMobs = true
	default:
		return nil, fmt.Errorf("unknown selector %q", base)
	}

	refX, refY, refZ := ctx.X, ctx.Y, ctx.Z
	sortMode := defaultSort
	limit := defaultLimit
	hasLimit := defaultLimit > 0

	var (
		typeInclude         []string
		typeExclude         []string
		nameInclude         []string
		nameExclude         []string
		tagInclude          []string
		tagExclude          []string
		teamInclude         []string
		teamExclude         []string
		gmInclude           []uint8
		gmExclude           []uint8
		hasDistRange        bool
		distRange           floatRange
		hasLevelRange       bool
		levelRange          floatRange
		hasDX, hasDY, hasDZ bool
		dxVal, dyVal, dzVal float64
		hasSpatial          bool
	)

	if filterStr != "" {
		parts := strings.Split(filterStr, ",")
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			eq := strings.IndexByte(part, '=')
			if eq <= 0 {
				return nil, fmt.Errorf("invalid selector argument %q", part)
			}
			key := strings.ToLower(strings.TrimSpace(part[:eq]))
			val := strings.TrimSpace(part[eq+1:])
			switch key {
			case "type":
				if strings.HasPrefix(val, "!") {
					typeExclude = append(typeExclude, normalizeEntityTypeID(val[1:]))
				} else {
					tID := normalizeEntityTypeID(val)
					typeInclude = append(typeInclude, tID)
					if tID != "minecraft:player" && base == "@r" {
						includeMobs = true
					}
				}
			case "name":
				neg := strings.HasPrefix(val, "!")
				if neg {
					val = strings.TrimSpace(val[1:])
				}
				val = strings.Trim(val, `"`)
				if neg {
					nameExclude = append(nameExclude, val)
				} else {
					nameInclude = append(nameInclude, val)
				}
			case "tag":
				neg := strings.HasPrefix(val, "!")
				if neg {
					val = strings.TrimSpace(val[1:])
					tagExclude = append(tagExclude, val)
				} else {
					tagInclude = append(tagInclude, val)
				}
			case "team":
				neg := strings.HasPrefix(val, "!")
				if neg {
					val = strings.TrimSpace(val[1:])
					teamExclude = append(teamExclude, val)
				} else {
					teamInclude = append(teamInclude, val)
				}
			case "distance":
				r, err := parseFloatRange(val)
				if err != nil {
					return nil, fmt.Errorf("invalid distance=%s: %w", val, err)
				}
				if r.hasMin && r.min < 0 {
					return nil, fmt.Errorf("distance cannot be negative")
				}
				hasDistRange = true
				distRange = r
				hasSpatial = true
			case "x":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid x=%s", val)
				}
				refX = v
				hasSpatial = true
			case "y":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid y=%s", val)
				}
				refY = v
				hasSpatial = true
			case "z":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid z=%s", val)
				}
				refZ = v
				hasSpatial = true
			case "dx":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid dx=%s", val)
				}
				hasDX = true
				dxVal = v
				hasSpatial = true
			case "dy":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid dy=%s", val)
				}
				hasDY = true
				dyVal = v
				hasSpatial = true
			case "dz":
				v, err := strconv.ParseFloat(val, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, fmt.Errorf("invalid dz=%s", val)
				}
				hasDZ = true
				dzVal = v
				hasSpatial = true
			case "limit", "c":
				n, err := strconv.Atoi(val)
				if err != nil || (key == "limit" && n <= 0) || n == 0 {
					return nil, fmt.Errorf("invalid %s=%s", key, val)
				}
				if n < 0 {
					limit = -n
					sortMode = "furthest"
				} else {
					limit = n
				}
				hasLimit = true
			case "sort":
				sm := strings.ToLower(val)
				switch sm {
				case "nearest", "furthest", "random", "arbitrary":
					sortMode = sm
				default:
					return nil, fmt.Errorf("unknown sort order %q", val)
				}
			case "gamemode":
				neg := strings.HasPrefix(val, "!")
				if neg {
					val = strings.TrimSpace(val[1:])
				}
				gm, _, err := ParseGameMode(val)
				if err != nil {
					return nil, err
				}
				if neg {
					gmExclude = append(gmExclude, gm)
				} else {
					gmInclude = append(gmInclude, gm)
				}
			case "level":
				r, err := parseFloatRange(val)
				if err != nil {
					return nil, fmt.Errorf("invalid level=%s: %w", val, err)
				}
				hasLevelRange = true
				levelRange = r
			default:
				return nil, fmt.Errorf("unknown selector option %q", key)
			}
		}
	}

	var candidates []CommandTarget
	if selfOnly {
		if t, ok := ctx.Target(); ok {
			candidates = append(candidates, t)
		}
	} else {
		snaps := srv.PlayerSnapshots()
		sort.Slice(snaps, func(i, j int) bool {
			return snaps[i].EntityID < snaps[j].EntityID
		})
		for _, s := range snaps {
			if p := srv.PlayerByName(s.Profile.Name); p != nil {
				candidates = append(candidates, CommandTarget{Player: p})
			}
		}
		if includeMobs && srv.Entities() != nil {
			ents := srv.Entities().All()
			sort.Slice(ents, func(i, j int) bool {
				return ents[i].ID < ents[j].ID
			})
			for _, ent := range ents {
				candidates = append(candidates, CommandTarget{Entity: ent})
			}
		}
	}

	ctxDim := world.NormalizeDimension(ctx.Dimension)
	requireSameDim := hasSpatial || base == "@p" || base == "@r"

	matches := make([]CommandTarget, 0, len(candidates))
	for _, c := range candidates {
		if requireSameDim && ctxDim != "" && world.NormalizeDimension(c.Dimension()) != ctxDim {
			continue
		}
		tID := c.TypeName()
		if len(typeInclude) > 0 {
			ok := false
			for _, want := range typeInclude {
				if tID == want {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		excluded := false
		for _, ex := range typeExclude {
			if tID == ex {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}

		name := c.Name()
		if len(nameInclude) > 0 {
			ok := false
			for _, want := range nameInclude {
				if strings.EqualFold(name, want) {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		for _, ex := range nameExclude {
			if strings.EqualFold(name, ex) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}

		if len(tagInclude) > 0 || len(tagExclude) > 0 {
			hasTag := func(tag string) bool {
				if c.IsPlayer() {
					return srv.HasPlayerTag(c.Player, tag)
				}
				return srv.HasEntityTag(c.Entity.ID, tag)
			}
			for _, req := range tagInclude {
				if !hasTag(req) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
			for _, ex := range tagExclude {
				if hasTag(ex) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
		}

		if len(teamInclude) > 0 || len(teamExclude) > 0 {
			teamName := ""
			if tm, ok := srv.PlayerTeam(c.Name()); ok && tm != nil {
				teamName = tm.Name
			}
			for _, req := range teamInclude {
				if !strings.EqualFold(teamName, req) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
			for _, ex := range teamExclude {
				if strings.EqualFold(teamName, ex) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
		}

		if len(gmInclude) > 0 || len(gmExclude) > 0 {
			if !c.IsPlayer() {
				continue
			}
			gm := c.Player.Snapshot().GameMode
			if len(gmInclude) > 0 {
				ok := false
				for _, want := range gmInclude {
					if gm == want {
						ok = true
						break
					}
				}
				if !ok {
					continue
				}
			}
			for _, ex := range gmExclude {
				if gm == ex {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
		}

		if hasLevelRange {
			if !c.IsPlayer() {
				continue
			}
			lvl := float64(c.Player.ExperienceLevel())
			if !levelRange.matches(lvl) {
				continue
			}
		}

		cx, cy, cz := c.Position()
		if hasDistRange {
			dist := math.Sqrt((cx-refX)*(cx-refX) + (cy-refY)*(cy-refY) + (cz-refZ)*(cz-refZ))
			if !distRange.matches(dist) {
				continue
			}
		}
		if hasDX || hasDY || hasDZ {
			minX, maxX := refX, refX+dxVal
			if minX > maxX {
				minX, maxX = maxX, minX
			}
			minY, maxY := refY, refY+dyVal
			if minY > maxY {
				minY, maxY = maxY, minY
			}
			minZ, maxZ := refZ, refZ+dzVal
			if minZ > maxZ {
				minZ, maxZ = maxZ, minZ
			}
			if cx < minX || cx > maxX || cy < minY || cy > maxY || cz < minZ || cz > maxZ {
				continue
			}
		}

		matches = append(matches, c)
	}

	distSq := func(t CommandTarget) float64 {
		tx, ty, tz := t.Position()
		dx := tx - refX
		dy := ty - refY
		dz := tz - refZ
		return dx*dx + dy*dy + dz*dz
	}

	switch sortMode {
	case "nearest":
		sort.SliceStable(matches, func(i, j int) bool {
			return distSq(matches[i]) < distSq(matches[j])
		})
	case "furthest":
		sort.SliceStable(matches, func(i, j int) bool {
			return distSq(matches[i]) > distSq(matches[j])
		})
	case "random":
		rand.Shuffle(len(matches), func(i, j int) {
			matches[i], matches[j] = matches[j], matches[i]
		})
	}

	if hasLimit && len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

// ResolveTargetSessions resolves a selector or player name to matching online
// player sessions.
func ResolveTargetSessions(srv *server.Server, ctx CommandContext, token string) ([]*server.PlayerSession, error) {
	targets, err := ResolveTargets(srv, ctx, token)
	if err != nil {
		return nil, err
	}
	players := make([]*server.PlayerSession, 0, len(targets))
	for _, t := range targets {
		if t.Player != nil {
			players = append(players, t.Player)
		}
	}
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
	if strings.HasPrefix(token, "@") {
		targets, err := ResolveTargets(srv, ctx, token)
		if err != nil || len(targets) != 1 {
			return "", false
		}
		return targets[0].Name(), true
	}
	return strings.TrimSpace(token), token != ""
}

func findTargetByEntityID(srv *server.Server, entityID int32) (CommandTarget, bool) {
	if srv == nil || entityID <= 0 {
		return CommandTarget{}, false
	}
	for _, snap := range srv.PlayerSnapshots() {
		if snap.EntityID == entityID {
			if p := srv.PlayerByName(snap.Profile.Name); p != nil {
				return CommandTarget{Player: p}, true
			}
		}
	}
	if srv.Entities() != nil {
		if ent := srv.Entities().Get(entityID); ent != nil {
			return CommandTarget{Entity: *ent}, true
		}
	}
	return CommandTarget{}, false
}

func expandSelectorTokenToPlayerNames(srv *server.Server, ctx CommandContext, tok string) []string {
	if !strings.HasPrefix(tok, "@") {
		return []string{tok}
	}
	targets, err := ResolveTargets(srv, ctx, tok)
	if err != nil || len(targets) == 0 {
		return []string{tok}
	}
	out := make([]string, 0, len(targets))
	for _, t := range targets {
		out = append(out, t.Name())
	}
	return out
}
