package persistence

import (
	"math"

	"regionio/internal/nbt"
)

// Vanilla 26.1.2 WorldBorder constants and defaults.
const (
	DefaultBorderCenterX         = 0.0
	DefaultBorderCenterZ         = 0.0
	DefaultBorderSize            = 59999968.0
	MinBorderSize                = 1.0
	MaxBorderSize                = 59999968.0
	MaxBorderCenterCoord         = 29999984.0
	DefaultBorderAbsoluteMaxSize = 29999984
	DefaultBorderDamagePerBlock  = 0.2
	DefaultBorderSafeZone        = 5.0
	DefaultBorderWarningBlocks   = 5
	DefaultBorderWarningTime     = 15
	BorderDamageIntervalTicks    = 20
)

// BorderStatus represents whether the world border is shrinking, growing, or stationary.
type BorderStatus uint8

const (
	BorderStatusShrinking BorderStatus = iota
	BorderStatusGrowing
	BorderStatusStationary
)

// Color returns the vanilla RGB color associated with the border status.
func (s BorderStatus) Color() int32 {
	switch s {
	case BorderStatusShrinking:
		return 0xFF3030
	case BorderStatusGrowing:
		return 0x40FF80
	default:
		return 0x20A0FF
	}
}

func (s BorderStatus) String() string {
	switch s {
	case BorderStatusShrinking:
		return "shrinking"
	case BorderStatusGrowing:
		return "growing"
	default:
		return "stationary"
	}
}

// WorldBorderSettings holds the serializable configuration of a WorldBorder,
// matching net.minecraft.world.level.border.WorldBorder$Settings.CODEC in 26.1.2.
type WorldBorderSettings struct {
	CenterX        float64
	CenterZ        float64
	DamagePerBlock float64
	SafeZone       float64
	WarningBlocks  int32
	WarningTime    int32
	Size           float64
	LerpTime       int64
	LerpTarget     float64
}

// DefaultWorldBorderSettings returns the vanilla 26.1.2 default world border settings.
func DefaultWorldBorderSettings() WorldBorderSettings {
	return WorldBorderSettings{
		CenterX:        DefaultBorderCenterX,
		CenterZ:        DefaultBorderCenterZ,
		DamagePerBlock: DefaultBorderDamagePerBlock,
		SafeZone:       DefaultBorderSafeZone,
		WarningBlocks:  DefaultBorderWarningBlocks,
		WarningTime:    DefaultBorderWarningTime,
		Size:           DefaultBorderSize,
		LerpTime:       0,
		LerpTarget:     DefaultBorderSize,
	}
}

// ToNBT serializes WorldBorderSettings to an *nbt.Compound using vanilla 26.1.2 keys.
func (s WorldBorderSettings) ToNBT() *nbt.Compound {
	c := nbt.NewCompound()
	c.Set("center_x", nbt.Double(s.CenterX))
	c.Set("center_z", nbt.Double(s.CenterZ))
	c.Set("damage_per_block", nbt.Double(s.DamagePerBlock))
	c.Set("safe_zone", nbt.Double(s.SafeZone))
	c.Set("warning_blocks", nbt.Int(s.WarningBlocks))
	c.Set("warning_time", nbt.Int(s.WarningTime))
	c.Set("size", nbt.Double(s.Size))
	c.Set("lerp_time", nbt.Long(s.LerpTime))
	c.Set("lerp_target", nbt.Double(s.LerpTarget))
	return c
}

func clampBorderFloat64(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// WorldBorderSettingsFromNBT decodes WorldBorderSettings from an *nbt.Compound,
// falling back to DefaultWorldBorderSettings for missing fields and supporting
// both 26.1.2 snake_case keys and legacy PascalCase keys.
func WorldBorderSettingsFromNBT(c *nbt.Compound) WorldBorderSettings {
	cfg := DefaultWorldBorderSettings()
	if c == nil {
		return cfg
	}
	if t, ok := c.Get("data"); ok {
		if inner, ok := t.(*nbt.Compound); ok && inner != nil {
			c = inner
		}
	}
	if t, ok := c.Get("world_border"); ok {
		if sub, ok := t.(*nbt.Compound); ok && sub != nil {
			c = sub
		}
	}
	if v, ok := Float64(c, "center_x", "BorderCenterX"); ok {
		cfg.CenterX = clampBorderFloat64(v, -MaxBorderCenterCoord, MaxBorderCenterCoord)
	}
	if v, ok := Float64(c, "center_z", "BorderCenterZ"); ok {
		cfg.CenterZ = clampBorderFloat64(v, -MaxBorderCenterCoord, MaxBorderCenterCoord)
	}
	if v, ok := Float64(c, "damage_per_block", "BorderDamagePerBlock"); ok && v >= 0 {
		cfg.DamagePerBlock = v
	}
	if v, ok := Float64(c, "safe_zone", "BorderSafeZone"); ok && v >= 0 {
		cfg.SafeZone = v
	}
	if v, ok := Int32(c, "warning_blocks", "BorderWarningBlocks"); ok && v >= 0 {
		cfg.WarningBlocks = v
	}
	if v, ok := Int32(c, "warning_time", "BorderWarningTime"); ok && v >= 0 {
		cfg.WarningTime = v
	}
	if v, ok := Float64(c, "size", "BorderSize"); ok {
		cfg.Size = clampBorderFloat64(v, MinBorderSize, MaxBorderSize)
		cfg.LerpTarget = cfg.Size
	}
	if v, ok := Int64(c, "lerp_time", "BorderSizeLerpTime"); ok && v >= 0 {
		cfg.LerpTime = v
	}
	if v, ok := Float64(c, "lerp_target", "BorderSizeLerpTarget"); ok {
		cfg.LerpTarget = clampBorderFloat64(v, MinBorderSize, MaxBorderSize)
	}
	return cfg
}
