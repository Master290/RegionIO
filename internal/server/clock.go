package server

import (
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// clock.go drives the world clock, weather cycle, and player sleep state.
//
// 26.1.2 replaced the old (gameTime, dayTime, doDaylightCycle) triple with a
// registry of named clocks. set_time carries the world's game time plus a map
// of clock to (totalTicks, partialTick, rate); the client advances each clock
// locally at its rate and drives the minecraft:day timeline — a keyframe track
// over a 24000-tick period — from the overworld clock.

// worldClockOverworld is the network ID the client assigns
// minecraft:overworld in the synced minecraft:world_clock registry. Looked up
// rather than hardcoded so it cannot drift from the registry we actually send.
var worldClockOverworld = int32(registry.Index("minecraft:world_clock", "minecraft:overworld"))

func init() {
	if worldClockOverworld < 0 {
		panic("server: minecraft:overworld missing from the synced minecraft:world_clock registry")
	}
}

const (
	// TicksPerDay is period_ticks from data/minecraft/timeline/day.json.
	TicksPerDay = 24000

	// NightStartTicks and NightEndTicks bound the overworld night window within
	// a 24000-tick day (12500..23500 covers vanilla bed-sleep and monster night).
	NightStartTicks = 12500
	NightEndTicks   = 23500

	// timeSyncTicks is how often the clock is rebroadcast. The client
	// interpolates in between, so this only has to correct drift; vanilla
	// resends on the same one-second cadence.
	timeSyncTicks = 20

	// clockRateNormal is the client-side advance rate, in ticks per tick.
	clockRateNormal = 1.0
	clockRatePaused = 0.0

	// timePersistTicks is how often the clock is written back to the world
	// metadata: every 30 seconds, matching the chunk autosave interval.
	timePersistTicks = 600

	// Clientbound game_event (0x26) sub-IDs for weather transitions.
	GameEventBeginRaining       byte = 1
	GameEventEndRaining         byte = 2
	GameEventRainLevelChange    byte = 7
	GameEventThunderLevelChange byte = 8

	// Vanilla ServerLevel weather timer ranges (in game ticks at 20 TPS).
	WeatherClearMinTicks        = 12000
	WeatherClearMaxTicks        = 180000
	WeatherRainMinTicks         = 12000
	WeatherRainMaxTicks         = 24000
	WeatherThunderDelayMinTicks = 12000
	WeatherThunderDelayMaxTicks = 180000
	WeatherThunderMinTicks      = 3600
	WeatherThunderMaxTicks      = 15600
)

// WeatherKind identifies the active or requested overworld weather state.
type WeatherKind uint8

const (
	WeatherClear WeatherKind = iota
	WeatherRain
	WeatherThunder
)

// WeatherState is a consistent snapshot of the overworld weather timers and flags.
type WeatherState struct {
	Raining     bool
	Thundering  bool
	ClearTime   int64
	RainTime    int64
	ThunderTime int64
}

// Kind returns the WeatherKind corresponding to the active flags.
func (w WeatherState) Kind() WeatherKind {
	if w.Raining && w.Thundering {
		return WeatherThunder
	}
	if w.Raining {
		return WeatherRain
	}
	return WeatherClear
}

// worldClock is the tick counter behind the sky, plus weather and sleep state.
// gameTime counts every tick the world has ever run; dayTime is what the sky is
// drawn from, and vanilla lets the two diverge (a time command moves one and
// not the other). Boolean pause flags are inverted so a zero-initialized Server
// defaults to doDaylightCycle=true and doWeatherCycle=true.
type worldClock struct {
	gameTime              atomic.Int64
	dayTime               atomic.Int64
	daylightPaused        atomic.Bool
	weatherPaused         atomic.Bool
	daylightProviderBound atomic.Bool

	mu            sync.Mutex
	weatherInit   bool
	raining       bool
	thundering    bool
	clearTime     int64
	rainTime      int64
	thunderTime   int64
	sleeping      map[[16]byte]bool
	sleepingCount atomic.Int32
}

var (
	pktWeatherBeginRain    = EncodeWeatherGameEvent(GameEventBeginRaining, 0)
	pktWeatherRainOn       = EncodeWeatherGameEvent(GameEventRainLevelChange, 1.0)
	pktWeatherEndRain      = EncodeWeatherGameEvent(GameEventEndRaining, 0)
	pktWeatherRainOff      = EncodeWeatherGameEvent(GameEventRainLevelChange, 0.0)
	pktWeatherThunderOn    = EncodeWeatherGameEvent(GameEventThunderLevelChange, 1.0)
	pktWeatherThunderOff   = EncodeWeatherGameEvent(GameEventThunderLevelChange, 0.0)
	clockPlayerSessionPool = sync.Pool{
		New: func() any {
			s := make([]*PlayerSession, 0, 16)
			return &s
		},
	}
	clockChunkCoordsPool = sync.Pool{
		New: func() any {
			s := make([][2]int32, 0, 64)
			return &s
		},
	}
)

// WorldTime returns the current game time and time of day.
func (s *Server) WorldTime() (gameTime, dayTime int64) {
	return s.clock.gameTime.Load(), s.clock.dayTime.Load()
}

// SetWorldTime replaces both counters, for restoring a saved world.
func (s *Server) SetWorldTime(gameTime, dayTime int64) {
	s.clock.gameTime.Store(gameTime)
	s.clock.dayTime.Store(dayTime)
	s.syncTimeToOverworldCache(dayTime)
	s.UpdateLoadedDaylightDetectors()
	s.RunDueScheduledFunctions()
}

// AdvanceWorldTicks advances gameTime (and dayTime if DaylightCycle is enabled)
// by ticks and executes any due scheduled functions.
func (s *Server) AdvanceWorldTicks(ticks int64) (gameTime, dayTime int64) {
	if s == nil || ticks <= 0 {
		if s == nil {
			return 0, 0
		}
		return s.WorldTime()
	}
	gameTime = s.clock.gameTime.Add(ticks)
	if s.DaylightCycle() {
		dayTime = s.clock.dayTime.Add(ticks)
	} else {
		dayTime = s.clock.dayTime.Load()
	}
	s.syncTimeToOverworldCache(dayTime)
	if gameTime%timeSyncTicks == 0 || ticks >= timeSyncTicks {
		s.UpdateLoadedDaylightDetectors()
	}
	s.RunDueScheduledFunctions()
	return gameTime, dayTime
}

// DaylightCycle reports whether doDaylightCycle is enabled (true by default).
func (s *Server) DaylightCycle() bool {
	return !s.clock.daylightPaused.Load()
}

// SetDaylightCycle enables or disables doDaylightCycle and broadcasts an
// updated set_time packet so clients adjust their sky clock rate immediately.
func (s *Server) SetDaylightCycle(enabled bool) {
	s.clock.daylightPaused.Store(!enabled)
	if s.players != nil {
		s.Broadcast(protocol.PlaySetTime, s.SetTimePacket())
	}
}

// WeatherCycle reports whether doWeatherCycle is enabled (true by default).
func (s *Server) WeatherCycle() bool {
	return !s.clock.weatherPaused.Load()
}

// SetWeatherCycle enables or disables doWeatherCycle.
func (s *Server) SetWeatherCycle(enabled bool) {
	s.clock.weatherPaused.Store(!enabled)
}

// TimeOfDay returns the normalized time within the current 24000-tick day [0, 24000).
func (s *Server) TimeOfDay() int64 {
	_, dayTime := s.WorldTime()
	mod := dayTime % TicksPerDay
	if mod < 0 {
		mod += TicksPerDay
	}
	return mod
}

// IsNight reports whether the current overworld time of day is within the night
// window [NightStartTicks, NightEndTicks).
func (s *Server) IsNight() bool {
	tod := s.TimeOfDay()
	return tod >= NightStartTicks && tod < NightEndTicks
}

// SkyDarkening returns the vanilla sky light reduction caused by the current
// time of day and weather (11 at night, 10 in thunderstorm, 3 in rain, 0 in
// clear daytime).
func (s *Server) SkyDarkening() byte {
	if s.IsNight() {
		return 11
	}
	if s.IsThundering() {
		return 10
	}
	if s.IsRaining() {
		return 3
	}
	return 0
}

// syncTimeToOverworldCache mirrors the current dayTime and night flag onto the
// Overworld chunk cache (for eyeblossom and turtle_egg random ticks) and binds
// the daylight context provider once for interactive daylight detector toggles.
func (s *Server) syncTimeToOverworldCache(dayTime int64) {
	if s == nil || s.chunks == nil {
		return
	}
	s.chunks.SetDayTime(dayTime)
	tod := dayTime % TicksPerDay
	if tod < 0 {
		tod += TicksPerDay
	}
	s.chunks.SetDayTimeIsNight(tod >= NightStartTicks && tod < NightEndTicks)
	if s.clock.daylightProviderBound.CompareAndSwap(false, true) {
		s.chunks.SetDaylightContextProvider(func() (int64, bool, bool) {
			return s.TimeOfDay(), s.IsRaining(), s.IsThundering()
		})
	}
}

// UpdateLoadedDaylightDetectors recalculates all loaded Overworld
// minecraft:daylight_detector blocks for the current world time and weather
// and broadcasts any resulting state/redstone updates.
func (s *Server) UpdateLoadedDaylightDetectors() world.BlockUpdateResult {
	if s == nil || s.chunks == nil {
		return world.BlockUpdateResult{}
	}
	res := s.chunks.UpdateLoadedDaylightDetectors(s.TimeOfDay(), s.IsRaining(), s.IsThundering())
	if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
		s.ApplyBlockUpdateResult(world.DimensionOverworld, res)
	}
	return res
}

// advanceWorldTime moves the clock on by one tick, syncs day/night state onto
// the Overworld cache, refreshes loaded daylight detectors every 20 ticks,
// ticks active furnaces, and returns the new values. When doDaylightCycle is
// false, gameTime still increments while dayTime stays fixed.
func (s *Server) advanceWorldTime() (gameTime, dayTime int64) {
	gameTime = s.clock.gameTime.Add(1)
	if s.DaylightCycle() {
		dayTime = s.clock.dayTime.Add(1)
	} else {
		dayTime = s.clock.dayTime.Load()
	}
	s.syncTimeToOverworldCache(dayTime)
	if gameTime%timeSyncTicks == 0 {
		s.UpdateLoadedDaylightDetectors()
	}
	s.TickFurnaces()
	s.RunDueScheduledFunctions()
	return gameTime, dayTime
}

// SetTimePacket encodes a set_time body for the current clock and daylight rate.
func (s *Server) SetTimePacket() []byte {
	gameTime, dayTime := s.WorldTime()
	rate := float32(clockRateNormal)
	if !s.DaylightCycle() {
		rate = clockRatePaused
	}
	return encodeSetTimeWithRate(gameTime, dayTime, rate)
}

// encodeSetTime writes ClientboundSetTimePacket at the normal daylight rate.
func encodeSetTime(gameTime, dayTime int64) []byte {
	return encodeSetTimeWithRate(gameTime, dayTime, clockRateNormal)
}

func encodeSetTimeWithRate(gameTime, dayTime int64, rate float32) []byte {
	w := protocol.NewWriter(24)
	w.Int64(gameTime)
	w.VarInt(1) // one entry in the clock map
	w.VarInt(worldClockOverworld)
	w.VarLong(dayTime)
	w.Float32(0)    // partialTick: we are exactly on a tick boundary
	w.Float32(rate) // rate: 1.0 when doDaylightCycle is true, 0.0 when paused
	return w.Bytes()
}

// EncodeWeatherGameEvent encodes a 5-byte clientbound game_event (0x26) packet
// body for weather transitions.
func EncodeWeatherGameEvent(event byte, value float32) []byte {
	w := protocol.NewWriter(5)
	w.Byte(event)
	w.Float32(value)
	return w.Bytes()
}

func randRangeInt64(rng *rand.Rand, minVal, maxVal int64) int64 {
	if maxVal <= minVal {
		return minVal
	}
	if rng == nil {
		return minVal
	}
	return minVal + rng.Int63n(maxVal-minVal+1)
}

func (s *Server) ensureWeatherInitializedLocked(rng *rand.Rand) {
	if s.clock.weatherInit {
		return
	}
	s.clock.weatherInit = true
	s.clock.rainTime = randRangeInt64(rng, WeatherClearMinTicks, WeatherClearMaxTicks)
	s.clock.thunderTime = randRangeInt64(rng, WeatherThunderDelayMinTicks, WeatherThunderDelayMaxTicks)
}

// Weather returns a snapshot of the server's current weather state and timers.
func (s *Server) Weather() WeatherState {
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	return WeatherState{
		Raining:     s.clock.raining,
		Thundering:  s.clock.thundering,
		ClearTime:   s.clock.clearTime,
		RainTime:    s.clock.rainTime,
		ThunderTime: s.clock.thunderTime,
	}
}

// IsRaining reports whether it is currently raining in the overworld.
func (s *Server) IsRaining() bool {
	s.clock.mu.Lock()
	r := s.clock.raining
	s.clock.mu.Unlock()
	return r
}

// IsThundering reports whether a thunderstorm is currently active in the overworld.
func (s *Server) IsThundering() bool {
	s.clock.mu.Lock()
	t := s.clock.raining && s.clock.thundering
	s.clock.mu.Unlock()
	return t
}

// SetWeather sets the overworld weather to kind for durationTicks (if <= 0, a
// vanilla timer duration is chosen) and broadcasts the corresponding
// PlayGameEvent packets to all connected players.
func (s *Server) SetWeather(kind WeatherKind, durationTicks int64) {
	s.clock.mu.Lock()
	s.clock.weatherInit = true
	switch kind {
	case WeatherClear:
		dur := durationTicks
		if dur <= 0 {
			dur = WeatherClearMinTicks
		}
		s.clock.clearTime = dur
		s.clock.rainTime = 0
		s.clock.thunderTime = 0
		s.clock.raining = false
		s.clock.thundering = false
	case WeatherRain:
		dur := durationTicks
		if dur <= 0 {
			dur = WeatherRainMinTicks
		}
		s.clock.clearTime = 0
		s.clock.rainTime = dur
		s.clock.thunderTime = dur
		s.clock.raining = true
		s.clock.thundering = false
	case WeatherThunder:
		dur := durationTicks
		if dur <= 0 {
			dur = WeatherThunderMinTicks
		}
		s.clock.clearTime = 0
		s.clock.rainTime = dur
		s.clock.thunderTime = dur
		s.clock.raining = true
		s.clock.thundering = true
	}
	raining := s.clock.raining
	thundering := s.clock.raining && s.clock.thundering
	s.clock.mu.Unlock()

	s.syncWeatherToOverworldCache(raining)
	s.broadcastWeatherEvents(raining, thundering, true, true)
	s.UpdateLoadedDaylightDetectors()
}

func (s *Server) syncWeatherToOverworldCache(raining bool) {
	if s == nil || s.chunks == nil {
		return
	}
	s.chunks.SetRaining(raining)
}

func (s *Server) tickOverworldPrecipitation(rng *rand.Rand) {
	if s == nil || s.chunks == nil {
		return
	}
	cache := s.chunks
	coordsPtr := clockChunkCoordsPool.Get().(*[][2]int32)
	coords := cache.AppendLoadedChunkCoords((*coordsPtr)[:0])
	if len(coords) == 0 {
		*coordsPtr = coords[:0]
		clockChunkCoordsPool.Put(coordsPtr)
		return
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(s.clock.gameTime.Load() ^ 0x5DEECE66D))
	}
	biomeAt := cache.BiomeNameAt
	for _, cc := range coords {
		res := cache.TickChunkWeatherPrecipitation(cc[0], cc[1], biomeAt, rng)
		if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
			s.ApplyBlockUpdateResult(world.DimensionOverworld, res)
		}
		s.TickChunkCauldronsPrecipitation(world.DimensionOverworld, cc[0], cc[1], biomeAt, rng, false)
	}
	*coordsPtr = coords[:0]
	clockChunkCoordsPool.Put(coordsPtr)
}

// TickWeather advances the vanilla rain and thunder timers by one game tick
// when doWeatherCycle is enabled, syncs raining state to the Overworld cache,
// broadcasts Game Event packets whenever the rain or thunder state flips, and
// ticks snow accumulation, water freezing, and cauldron precipitation while
// raining/thundering.
func (s *Server) TickWeather(rng *rand.Rand) {
	if !s.WeatherCycle() {
		raining := s.IsRaining()
		s.syncWeatherToOverworldCache(raining)
		if raining {
			s.tickOverworldPrecipitation(rng)
		}
		return
	}

	s.clock.mu.Lock()
	s.ensureWeatherInitializedLocked(rng)
	prevRaining := s.clock.raining
	prevThundering := s.clock.raining && s.clock.thundering

	if s.clock.clearTime > 0 {
		s.clock.clearTime--
		s.clock.rainTime = 0
		s.clock.thunderTime = 0
		s.clock.raining = false
		s.clock.thundering = false
	} else {
		if s.clock.thunderTime > 0 {
			s.clock.thunderTime--
			if s.clock.thunderTime <= 0 {
				s.clock.thundering = !s.clock.thundering
			}
		}
		if s.clock.thunderTime <= 0 {
			if s.clock.thundering {
				s.clock.thunderTime = randRangeInt64(rng, WeatherThunderMinTicks, WeatherThunderMaxTicks)
			} else {
				s.clock.thunderTime = randRangeInt64(rng, WeatherThunderDelayMinTicks, WeatherThunderDelayMaxTicks)
			}
		}

		if s.clock.rainTime > 0 {
			s.clock.rainTime--
			if s.clock.rainTime <= 0 {
				s.clock.raining = !s.clock.raining
			}
		}
		if s.clock.rainTime <= 0 {
			if s.clock.raining {
				s.clock.rainTime = randRangeInt64(rng, WeatherRainMinTicks, WeatherRainMaxTicks)
			} else {
				s.clock.rainTime = randRangeInt64(rng, WeatherClearMinTicks, WeatherClearMaxTicks)
			}
		}
	}

	nowRaining := s.clock.raining
	nowThundering := s.clock.raining && s.clock.thundering
	s.clock.mu.Unlock()

	s.syncWeatherToOverworldCache(nowRaining)

	rainChanged := nowRaining != prevRaining
	thunderChanged := nowThundering != prevThundering
	if rainChanged || thunderChanged {
		s.broadcastWeatherEvents(nowRaining, nowThundering, rainChanged, thunderChanged)
		s.UpdateLoadedDaylightDetectors()
	}
	if nowRaining {
		s.tickOverworldPrecipitation(rng)
	}
}

func (s *Server) broadcastWeatherEvents(raining, thundering, sendRain, sendThunder bool) {
	if s.players == nil {
		return
	}
	if sendRain {
		if raining {
			s.Broadcast(protocol.PlayGameEvent, pktWeatherBeginRain)
			s.Broadcast(protocol.PlayGameEvent, pktWeatherRainOn)
		} else {
			s.Broadcast(protocol.PlayGameEvent, pktWeatherEndRain)
			s.Broadcast(protocol.PlayGameEvent, pktWeatherRainOff)
		}
	}
	if sendThunder {
		if thundering {
			s.Broadcast(protocol.PlayGameEvent, pktWeatherThunderOn)
		} else {
			s.Broadcast(protocol.PlayGameEvent, pktWeatherThunderOff)
		}
	}
}

// IsBedBlock reports whether state is one of the 16 minecraft:*_bed block states.
func IsBedBlock(state uint16) bool {
	if state == world.StateAir || state == world.StateWater {
		return false
	}
	drop, ok := world.BlockDropItem(state)
	return ok && strings.HasSuffix(drop.ID, "_bed")
}

// CanSleep reports whether players are currently allowed to sleep in a bed
// (at night or during a thunderstorm).
func (s *Server) CanSleep() bool {
	return s.IsNight() || s.IsThundering()
}

// IsSleeping reports whether session is currently lying in a bed.
func (s *Server) IsPlayerSleeping(session *PlayerSession) bool {
	if s == nil || session == nil || s.clock.sleepingCount.Load() == 0 {
		return false
	}
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	return s.clock.sleeping[session.Profile.UUID]
}

// SetPlayerSleeping updates session's sleeping state. If sleeping is true and
// all online non-spectator players are now sleeping during night/thunderstorm,
// the server skips to morning, clears the weather, wakes everyone up, and
// returns true.
func (s *Server) SetPlayerSleeping(session *PlayerSession, sleeping bool) (skippedToMorning bool) {
	if s == nil || session == nil {
		return false
	}
	if sleeping && (session.IsDead() || !s.CanSleep()) {
		return false
	}
	s.clock.mu.Lock()
	if s.clock.sleeping == nil {
		s.clock.sleeping = make(map[[16]byte]bool)
	}
	if sleeping {
		s.clock.sleeping[session.Profile.UUID] = true
	} else {
		delete(s.clock.sleeping, session.Profile.UUID)
	}
	s.clock.sleepingCount.Store(int32(len(s.clock.sleeping)))
	s.clock.mu.Unlock()

	if sleeping {
		s.TriggerSleptInBed(session)
		return s.TrySkipNightBySleep()
	}
	return false
}

// WakeAllPlayers clears the sleeping state of all players.
func (s *Server) WakeAllPlayers() {
	if s == nil || s.clock.sleepingCount.Load() == 0 {
		return
	}
	s.clock.mu.Lock()
	clear(s.clock.sleeping)
	s.clock.sleepingCount.Store(0)
	s.clock.mu.Unlock()
}

// SleepingPlayerCount returns the number of currently sleeping players and the
// total number of online Overworld players eligible to sleep (alive, non-spectator).
func (s *Server) SleepingPlayerCount() (sleeping, eligible int) {
	if s == nil {
		return 0, 0
	}
	bufPtr := clockPlayerSessionPool.Get().(*[]*PlayerSession)
	sessions := (*bufPtr)[:0]
	s.playersMu.RLock()
	for _, p := range s.players {
		sessions = append(sessions, p)
	}
	s.playersMu.RUnlock()

	hasSleeping := s.clock.sleepingCount.Load() > 0
	if hasSleeping {
		s.clock.mu.Lock()
	}
	for _, p := range sessions {
		if p == nil || p.IsDead() {
			continue
		}
		p.mu.RLock()
		gm := p.gameMode
		hp := p.health
		p.mu.RUnlock()
		if gm == GameModeSpectator || hp <= 0 {
			continue
		}
		if p.Dimension() != world.DimensionOverworld {
			continue
		}
		eligible++
		if hasSleeping && s.clock.sleeping[p.Profile.UUID] {
			sleeping++
		}
	}
	if hasSleeping {
		s.clock.mu.Unlock()
	}
	clear(sessions)
	*bufPtr = sessions[:0]
	clockPlayerSessionPool.Put(bufPtr)
	return sleeping, eligible
}

// TrySkipNightBySleep checks whether enough online eligible Overworld players are
// sleeping during night or a thunderstorm (per the playersSleepingPercentage gamerule);
// if so, it advances dayTime to the next morning (0 ticks into the new day), clears
// rain/thunder, resets time_since_rest for sleeping players, wakes all players, and
// clears bed occupancy.
func (s *Server) TrySkipNightBySleep() bool {
	if s == nil {
		return false
	}
	if !s.CanSleep() {
		if s.clock.sleepingCount.Load() != 0 {
			s.WakeAllPlayers()
		}
		s.ClearAllBedOccupancy()
		return false
	}
	if s.clock.sleepingCount.Load() == 0 {
		return false
	}
	sleeping, eligible := s.SleepingPlayerCount()
	if !s.CanSkipNightWithSleepingPlayers(sleeping, eligible) {
		return false
	}

	// Reset time_since_rest for all sleeping players waking up to morning.
	for _, p := range s.onlinePlayersSnapshot() {
		if p != nil && s.IsPlayerSleeping(p) {
			s.SetPlayerStat(p, StatTypeCustom, StatTimeSinceRest, 0)
		}
	}

	_, dayTime := s.WorldTime()
	var nextMorning int64
	if dayTime >= 0 {
		nextMorning = ((dayTime / TicksPerDay) + 1) * TicksPerDay
	} else {
		nextMorning = 0
	}
	s.SetDayTime(nextMorning)
	s.SetWeather(WeatherClear, 0)
	s.WakeAllPlayers()
	s.ClearAllBedOccupancy()
	return true
}

// SleepInBed sets session's respawn point to (bedX, bedY, bedZ) and attempts
// to put the player to sleep. If it is neither night nor thundering, slept is
// false (though the respawn point is still recorded) and a system chat notice
// is sent. When enough online players are in bed, time skips to morning and
// weather is cleared.
func (s *Server) SleepInBed(session *PlayerSession, bedX, bedY, bedZ int) (slept bool, skippedToMorning bool) {
	if s == nil || session == nil || session.IsDead() {
		return false, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false, false
	}
	s.SetPlayerSpawnPoint(session, int32(bedX), int32(bedY), int32(bedZ), snap.Yaw, snap.Pitch, false)
	if !s.CanSleep() {
		_ = s.SendSystemChat(session, "You can sleep only at night or during thunderstorms")
		return false, false
	}
	s.RecordPlayerSleepInBed(session)
	skipped := s.SetPlayerSleeping(session, true)
	return true, skipped
}

// UseBed handles right-clicking a block at (x, y, z): if the block is a bed,
// it records the player's respawn point, enters sleep if allowed, and returns
// true so play.go can consume the interaction instead of placing a block.
func (s *Server) UseBed(session *PlayerSession, x, y, z int) bool {
	if s == nil || s.chunks == nil || session == nil {
		return false
	}
	if !IsBedBlock(s.chunks.GetBlock(x, y, z)) {
		return false
	}
	s.SleepInBed(session, x, y, z)
	return true
}
