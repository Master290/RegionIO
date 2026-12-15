package server

import (
	"context"
	"log/slog"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
)

const (
	defaultTickInterval = 50 * time.Millisecond
	minTickInterval     = 100 * time.Microsecond
	maxTickInterval     = time.Second
	tickOverloadLimit   = 2 * time.Second
)

type tickControlAction int

const (
	tickControlNormal tickControlAction = iota
	tickControlFrozen
	tickControlStep
	tickControlSprint
)

type serverTickLoopState struct {
	refs          int
	stopCh        chan struct{}
	done          chan struct{}
	stopped       bool
	tickStartedAt atomic.Int64 // unix nanos while a tick is executing; 0 when idle

	mu                 sync.Mutex
	log                *slog.Logger
	onPeriodicAutosave func(reason string)
}

// TickLease holds a reference on a Server's unified tick loop.
// Calling Release decrements the reference count and stops the loop once all
// leases are released (or when Server.StopCh() closes).
type TickLease struct {
	srv      *Server
	state    *serverTickLoopState
	done     chan struct{}
	stopOnce sync.Once
}

// Release releases this tick lease. Safe to call multiple times or on a nil lease.
func (l *TickLease) Release() {
	if l == nil || l.srv == nil || l.state == nil {
		return
	}
	l.stopOnce.Do(func() {
		l.srv.releaseTickLease(l.state)
	})
}

// Done returns a channel that is closed when the underlying tick loop exits.
func (l *TickLease) Done() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.done
}

// AcquireTickLease ensures a single unified server tick loop is running for s
// and returns a lease keeping it alive until Release() is called or s stops.
func (s *Server) AcquireTickLease() *TickLease {
	return s.acquireTickLeaseInternal(nil, nil)
}

// StartTickLoop acquires a tick lease on s's unified tick loop, binds it to
// ctx cancellation when ctx is non-nil, and returns the lease.
func (s *Server) StartTickLoop(ctx context.Context, log *slog.Logger) *TickLease {
	if s == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	lease := s.acquireTickLeaseInternal(log, nil)
	if lease != nil && ctx != nil {
		stopAfter := context.AfterFunc(ctx, lease.Release)
		go func() {
			<-lease.Done()
			stopAfter()
		}()
	}
	return lease
}

// TickLoopDone returns the completion channel of the currently active unified
// tick loop, or nil when no unified tick loop is currently running.
func (s *Server) TickLoopDone() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.tickLoopMu.Lock()
	defer s.tickLoopMu.Unlock()
	if s.tickLoop == nil {
		return nil
	}
	return s.tickLoop.done
}

func (s *Server) acquireTickLeaseInternal(log *slog.Logger, onPeriodicAutosave func(reason string)) *TickLease {
	if s == nil || s.closed.Load() {
		return nil
	}
	select {
	case <-s.StopCh():
		return nil
	default:
	}

	s.tickLoopMu.Lock()
	if s.closed.Load() {
		s.tickLoopMu.Unlock()
		return nil
	}
	if s.tickWakeCh == nil {
		s.tickWakeCh = make(chan struct{}, 1)
	}
	if st := s.tickLoop; st != nil && !st.stopped {
		st.refs++
		if log != nil || onPeriodicAutosave != nil {
			st.mu.Lock()
			if log != nil && st.log == nil {
				st.log = log
			}
			if onPeriodicAutosave != nil && st.onPeriodicAutosave == nil {
				st.onPeriodicAutosave = onPeriodicAutosave
			}
			st.mu.Unlock()
		}
		done := st.done
		s.tickLoopMu.Unlock()
		return &TickLease{srv: s, state: st, done: done}
	}

	prevDone := s.prevTickLoopDone
	st := &serverTickLoopState{
		refs:               1,
		stopCh:             make(chan struct{}),
		done:               make(chan struct{}),
		log:                log,
		onPeriodicAutosave: onPeriodicAutosave,
	}
	s.tickLoop = st
	s.prevTickLoopDone = st.done
	wakeCh := s.tickWakeCh
	s.tickLoopMu.Unlock()

	go s.runUnifiedTickLoop(st, prevDone, wakeCh)
	return &TickLease{srv: s, state: st, done: st.done}
}

func (s *Server) releaseTickLease(st *serverTickLoopState) {
	if s == nil || st == nil {
		return
	}
	s.tickLoopMu.Lock()
	if st.refs > 0 {
		st.refs--
	}
	if st.refs == 0 && !st.stopped {
		st.stopped = true
		close(st.stopCh)
		if s.tickLoop == st {
			s.tickLoop = nil
		}
	}
	s.tickLoopMu.Unlock()
}

func (s *Server) waitTickLoop(timeout time.Duration) {
	if s == nil {
		return
	}
	s.tickLoopMu.Lock()
	var done chan struct{}
	if s.tickLoop != nil {
		done = s.tickLoop.done
	} else {
		done = s.prevTickLoopDone
	}
	s.tickLoopMu.Unlock()
	if done == nil {
		return
	}
	if timeout <= 0 {
		select {
		case <-done:
		default:
		}
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (s *Server) notifyTickControlChanged() {
	if s == nil {
		return
	}
	s.tickLoopMu.Lock()
	ch := s.tickWakeCh
	s.tickLoopMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func tickIntervalForRate(rate float32) time.Duration {
	if rate <= 0 {
		return defaultTickInterval
	}
	d := time.Duration(float64(time.Second) / float64(rate))
	if d < minTickInterval {
		return minTickInterval
	}
	if d > maxTickInterval {
		return maxTickInterval
	}
	return d
}

func (s *Server) runUnifiedTickLoop(st *serverTickLoopState, prevDone chan struct{}, wakeCh <-chan struct{}) {
	defer func() {
		st.tickStartedAt.Store(0)
		s.tickLoopMu.Lock()
		if !st.stopped {
			st.stopped = true
			close(st.stopCh)
		}
		if s.tickLoop == st {
			s.tickLoop = nil
		}
		s.tickLoopMu.Unlock()
		close(st.done)
	}()

	srvStopCh := s.StopCh()
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-st.stopCh:
			return
		case <-srvStopCh:
			return
		}
	}

	// Start the MaxTickTime watchdog when enabled (MaxTickTime > 0; -1 disables).
	if s.cfg.MaxTickTime > 0 {
		go s.runTickWatchdog(st, time.Duration(s.cfg.MaxTickTime)*time.Millisecond)
	}

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	tracker := s.entityTracker()
	nextTickAt := time.Now().Add(defaultTickInterval)
	timer := time.NewTimer(0)
	defer timer.Stop()

	stopTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}

	for {
		select {
		case <-st.stopCh:
			return
		case <-srvStopCh:
			return
		default:
		}
		if s.closed.Load() {
			return
		}

		peekAction, _ := s.peekTickControl()
		if peekAction != tickControlSprint {
			now := time.Now()
			if wait := nextTickAt.Sub(now); wait > 0 {
				stopTimer()
				timer.Reset(wait)
				select {
				case <-st.stopCh:
					return
				case <-srvStopCh:
					return
				case <-wakeCh:
					// Re-evaluate immediately on /tick rate|freeze|step|sprint changes.
					if time.Now().Before(nextTickAt) {
						nextTickAt = time.Now()
					}
					continue
				case <-timer.C:
				}
			}
		}

		select {
		case <-st.stopCh:
			return
		case <-srvStopCh:
			return
		default:
		}
		if s.closed.Load() {
			return
		}

		action, rate := s.consumeTickControl()
		interval := tickIntervalForRate(rate)

		st.tickStartedAt.Store(time.Now().UnixNano())
		switch action {
		case tickControlFrozen:
			// Vanilla /tick freeze keeps player ticking active while freezing
			// world time, blocks, block entities, and non-player entities.
			s.tickPlayersFrozen()
			interval = defaultTickInterval
		default:
			s.executeUnifiedTickStep(st, tracker, rng)
		}
		st.tickStartedAt.Store(0)

		if action == tickControlSprint {
			nextTickAt = time.Now()
			runtime.Gosched()
			continue
		}

		nextTickAt = nextTickAt.Add(interval)
		if behind := time.Since(nextTickAt); behind >= tickOverloadLimit {
			warned, skipped := s.RecordTickOverload(behind)
			if warned {
				st.mu.Lock()
				log := st.log
				st.mu.Unlock()
				if log != nil {
					log.Warn("Can't keep up! Is the server overloaded?",
						"behindMs", behind.Milliseconds(),
						"skippedTicks", skipped)
				}
			}
			nextTickAt = time.Now()
		} else if behind > interval {
			// Cap catch-up lag to at most one interval so a startup or GC pause
			// cannot trigger a back-to-back burst of dozens of ticks in <1ms.
			nextTickAt = time.Now()
		}
	}
}

func (s *Server) executeUnifiedTickStep(st *serverTickLoopState, tracker *EntityTracker, rng *rand.Rand) {
	st.mu.Lock()
	onAutosave := st.onPeriodicAutosave
	st.mu.Unlock()
	s.tickOnceWithOptions(rng, tickOnceOptions{
		tracker:            tracker,
		onPeriodicAutosave: onAutosave,
	})
}

func (s *Server) runTickWatchdog(st *serverTickLoopState, maxTick time.Duration) {
	checkInterval := maxTick / 4
	if checkInterval < 10*time.Millisecond {
		checkInterval = 10 * time.Millisecond
	}
	if checkInterval > time.Second {
		checkInterval = time.Second
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	srvStopCh := s.StopCh()
	for {
		select {
		case <-st.done:
			return
		case <-srvStopCh:
			return
		case <-ticker.C:
			started := st.tickStartedAt.Load()
			if started <= 0 {
				continue
			}
			elapsed := time.Since(time.Unix(0, started))
			if elapsed < maxTick {
				continue
			}

			buf := make([]byte, 64*1024)
			n := runtime.Stack(buf, true)
			stack := append([]byte(nil), buf[:n]...)

			st.mu.Lock()
			log := st.log
			st.mu.Unlock()
			if log == nil {
				log = slog.Default()
			}
			if log != nil {
				log.Error("server tick watchdog triggered: single tick exceeded max-tick-time",
					"elapsedMs", elapsed.Milliseconds(),
					"maxTickTimeMs", maxTick.Milliseconds(),
					"stack", string(stack))
			}

			s.tickLoopMu.Lock()
			hook := s.tickWatchdogHook
			s.tickLoopMu.Unlock()
			if hook != nil {
				hook(elapsed, stack)
			}

			s.signalStop()
			return
		}
	}
}

type tickOnceOptions struct {
	tracker            *EntityTracker
	onPeriodicAutosave func(reason string)
}

// tickPlayersFrozen advances player-only ticks while /tick freeze is active,
// matching vanilla ServerTickRateManager where players continue to eat,
// regenerate, break blocks, and take environmental/campfire damage while world
// time, block ticks, and non-player entities stay paused.
func (s *Server) tickPlayersFrozen() {
	if s == nil {
		return
	}
	s.TickAllPlayersHunger()
	s.TickAllPlayersEnvironment()
	s.TickAllPlayersBlockBreaking()
	s.TickAllPlayersCampfireContactDamage()
	s.TickAllPlayerStats()
	s.TickAllPlayerDeaths()
	if s.PlayerCount() > 0 {
		s.TickElytraPlayers()
		s.TickAllPlayersAntiFlight()
	}
}

// tickOnce executes one complete server tick in deterministic phase order
// (TickPhaseOrder) and records total MSPT, phase timings, and (when /debug is
// active) per-subsystem durations including block_updates and random_ticks into
// the server's single unified serverAntiCheatProfiler.
func (s *Server) tickOnce(rng *rand.Rand) TickPhaseDurations {
	return s.tickOnceWithOptions(rng, tickOnceOptions{})
}

func (s *Server) tickOnceWithOptions(rng *rand.Rand, opts tickOnceOptions) TickPhaseDurations {
	if s == nil {
		return TickPhaseDurations{}
	}
	s.tickLoopMu.Lock()
	stepHook := s.tickStepHook
	s.tickLoopMu.Unlock()
	if stepHook != nil {
		stepHook()
	}

	if rng == nil {
		gt, _ := s.WorldTime()
		rng = rand.New(rand.NewSource(gt + 0x5E27E2))
	}
	tracker := opts.tracker
	if tracker == nil {
		tracker = s.entityTracker()
	}
	prof := s.antiCheatProfiler()
	profiling := prof.debugActive.Load()

	tickStart := time.Now()
	var phases TickPhaseDurations

	// Phase 1: time_weather (world clock, weather cycle, sleep night-skip).
	t0 := tickStart
	gameTime, _ := s.advanceWorldTime()
	if gameTime%timeSyncTicks == 0 {
		s.Broadcast(protocol.PlaySetTime, s.SetTimePacket())
		s.TickAllPlayerLodestoneCompasses()
		if opts.onPeriodicAutosave != nil && gameTime%timePersistTicks == 0 {
			opts.onPeriodicAutosave("periodic autosave")
		}
	}
	s.TickWeather(rng)
	s.TrySkipNightBySleep()
	phases.TimeWeather = time.Since(t0)
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.TimeWeather)
	}

	// Phase 2: chunk_tickets (ticket TTL expiry and thunderstorm lightning).
	t1 := time.Now()
	if s.core.chunkTickets.Load() != nil {
		s.TickChunkTickets()
	}
	if s.IsRaining() && s.IsThundering() {
		s.tickThunderstormLightning(rng)
	}
	phases.ChunkTickets = time.Since(t1)
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.ChunkTickets)
	}

	// Phase 3: block_ticks (scheduled block updates, fire, cauldrons, spawners/vaults, dried ghasts, random ticks).
	t2 := time.Now()
	s.TickAllBlockUpdates()
	s.TickFire()
	s.TickCauldrons(rng)
	s.TickTrialSpawnersAndVaults()
	s.TickAllMobSpawners(rng)
	s.TickDriedGhasts()
	blockUpdateDur := time.Since(t2)
	if profiling {
		prof.recordSubsystem(TickSubsystemBlockUpdates, blockUpdateDur)
	}

	tRand := time.Now()
	_ = s.TickRandomBlocks()
	randomTickDur := time.Since(tRand)
	if profiling {
		prof.recordSubsystem(TickSubsystemRandomTicks, randomTickDur)
	}
	phases.BlockTicks = blockUpdateDur + randomTickDur

	// Phase 4: block_entities (workstations and containers; furnaces already ticked in Phase 1).
	t3 := time.Now()
	s.TickBrewingStands()
	if s.blockEntities.brushables.Load() != nil {
		s.tickUntrackedBrushableBlocks()
	}
	if s.blockEntities.lecterns.Load() != nil {
		s.TickLecterns()
	}
	s.TickHoppers()
	s.TickCrafters()
	s.TickCampfires()
	s.TickJukeboxes()
	s.TickBeacons()
	s.TickConduits()
	s.TickAllSculk()
	phases.BlockEntities = time.Since(t3)
	if profiling {
		prof.recordSubsystem(TickSubsystemContainersWorkstations, phases.BlockEntities)
	}

	// Phase 5: entities (players, world events, datapacks, entity AI & broadcast).
	t4 := time.Now()
	subStart := t4
	s.TickAllPlayersHunger()
	s.TickAllPlayersEnvironment()
	s.TickAllPlayersBlockBreaking()
	s.TickAllPlayersCampfireContactDamage()
	s.TickAllPlayerStats()
	s.TickAllPlayerDeaths()
	if s.PlayerCount() > 0 {
		s.TickElytraPlayers()
		s.TickAllPlayersAntiFlight()
	}
	if profiling {
		prof.recordSubsystem(TickSubsystemPlayers, time.Since(subStart))
		subStart = time.Now()
	}

	s.TickPortals()
	s.TickRaids()
	s.TickMaps()
	if s.blockEntities.bells.Load() != nil {
		s.TickBells("")
	}
	if s.PlayerCount() > 0 {
		s.StepWanderingTraderSpawner2612(rng, 1)
	} else if _, ok := happyGhastParchedManagers.Load(s); ok {
		s.StepWanderingTraderSpawner2612(rng, 1)
	}
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, time.Since(subStart))
		subStart = time.Now()
	}

	s.TickDatapackFunctions()
	if profiling {
		prof.recordSubsystem(TickSubsystemDatapacks, time.Since(subStart))
		subStart = time.Now()
	}

	if s.Difficulty() == DifficultyPeaceful {
		s.DespawnHostileMobs()
	}
	s.TickLingeringClouds()
	s.TickVillagers()
	s.TickExperienceOrbs()
	s.TickVehicles()
	s.TickPrimedTNT()
	s.TickDispenserProjectiles()
	s.TickRangedWeaponsAndProjectiles()
	// Note: TickMobsInCauldrons is executed via the pooled fast-path
	// s.tickMobsInCauldronsFast() inside tracker.TickAndBroadcast.
	tracker.TickAndBroadcast(s, rng)
	s.TickInFlightEnderPearls()
	if profiling {
		prof.recordSubsystem(TickSubsystemEntitiesAI, time.Since(subStart))
	}
	phases.Entities = time.Since(t4)

	// Phase 6: world_border.
	t5 := time.Now()
	s.TickWorldBorder()
	phases.WorldBorder = time.Since(t5)
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.WorldBorder)
	}

	phases.Total = time.Since(tickStart)
	if phases.Total <= 0 {
		phases.Total = time.Nanosecond
	}

	prof.recordTickDuration(phases.Total)
	prof.recordTickPhases(TickPhaseOrder, phases)
	if profiling {
		prof.debugTicks.Add(1)
	}
	return phases
}
