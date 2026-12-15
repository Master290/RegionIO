// Package server holds the RegionIO core: configuration, server.properties and
// ops/whitelist/ban persistence, player sessions and inventory/playerdata state,
// status/MOTD responses, entity spawning/visibility loops, and console/command
// administration.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Game mode constants matching vanilla GameType IDs.
const (
	GameModeSurvival  uint8 = 0
	GameModeCreative  uint8 = 1
	GameModeAdventure uint8 = 2
	GameModeSpectator uint8 = 3
)

// Config holds operator-tunable settings for a RegionIO instance.
type Config struct {
	Host       string
	Port       int
	MOTD       string
	MaxPlayers int
	// OnlineMode indicates whether Mojang session authentication is enabled.
	OnlineMode bool
	// EnforceWhitelist restricts joins to whitelisted or operator players.
	EnforceWhitelist bool
	// OpsFile and WhitelistFile are optional paths to ops.json and whitelist.json.
	OpsFile       string
	WhitelistFile string
	// BannedPlayersFile is an optional path to banned-players.json.
	BannedPlayersFile string
	// BannedIPsFile is an optional path to banned-ips.json.
	BannedIPsFile string
	// EnforceSecureChat sets enforcesSecureChat in StatusJSON and requires signed chat when true.
	EnforceSecureChat bool
	// HideOnlinePlayers omits the player sample list from StatusJSON when true.
	HideOnlinePlayers bool
	// AcceptsTransfers controls whether login handshakes with NextStateTransfer (3) are accepted.
	AcceptsTransfers bool
	// Favicon is an optional "data:image/png;base64,..." string included in StatusJSON.
	Favicon string
	// BugReportLink is an optional bug-report URL from server.properties.
	BugReportLink string
	// ResourcePack configures an optional server resource pack pushed during Configuration.
	ResourcePack *ResourcePackInfo
	// CompressionThreshold is the minimum uncompressed packet size (bytes) that
	// triggers zlib compression. Negative disables compression entirely.
	CompressionThreshold int
	// WorldSeed seeds terrain generation.
	WorldSeed int64
	// WorldDir is the on-disk world directory. When non-empty, chunks are
	// read from and written to <WorldDir>/region/*.mca and player edits
	// survive restarts. Empty disables persistence (in-memory only).
	WorldDir string
	// MaxCachedChunks bounds the in-memory chunk+frame cache (LRU). 0 means
	// unbounded (use only for tests/flat worlds). At ~200KiB/chunk, 1024 ≈ 200MB.
	MaxCachedChunks int
	// MaxViewDistance caps the client-requested chunk radius. Generation is much
	// more expensive than vanilla's pregenerated worlds, so the server owns the
	// upper bound instead of accepting the client's render distance verbatim.
	MaxViewDistance int
	// Difficulty sets the initial world difficulty ("peaceful", "easy", "normal", "hard").
	Difficulty string
	// Hardcore enables hardcore mode (forces Hard difficulty and spectator mode on death).
	Hardcore bool
	// GenWorkers configures the parallel chunk generation worker pool size
	// (0 = default max(1, runtime.NumCPU()-1)).
	GenWorkers int
	// SimulationDistance sets the server simulation distance in chunks (2..32).
	SimulationDistance int
	// Gamemode sets the default game mode ("survival", "creative", "adventure", "spectator").
	Gamemode string
	// ForceGamemode forces joining players into the default game mode when true.
	ForceGamemode bool
	// PvP controls whether player-versus-player combat is enabled.
	PvP bool
	// AllowFlight controls whether survival flight anti-cheat is relaxed.
	AllowFlight bool
	// SpawnProtection sets the radius around world spawn protected from non-op edits.
	SpawnProtection int
	// MaxWorldSize sets the maximum world border radius in blocks.
	MaxWorldSize int
	// MaxTickTime sets the maximum milliseconds a single tick may take before watchdog alert (-1 disables).
	MaxTickTime int64
	// RateLimit sets the packet rate limit per second per player (0 = default cap).
	RateLimit int
	// EnableRCON enables the Source RCON TCP administration server.
	EnableRCON bool
	// RCONPort sets the TCP port for RCON (default 25575).
	RCONPort int
	// RCONPassword sets the password required to authenticate with RCON.
	RCONPassword string
	// BroadcastRCONToOps controls whether RCON command output is broadcast to online operators.
	BroadcastRCONToOps bool
	// EnableQuery enables the GS4 UDP query server.
	EnableQuery bool
	// QueryPort sets the UDP port for GS4 query (default 25565).
	QueryPort int
	// EnableStatus controls whether the server responds to status/MOTD pings.
	EnableStatus bool
	// SyncChunkWrites controls whether chunk writes are flushed synchronously.
	SyncChunkWrites bool
	// GenerateStructures controls whether worldgen structures are generated.
	GenerateStructures bool
	// LevelType sets the world preset type (e.g. "minecraft:normal", "minecraft:flat").
	LevelType string
	// GeneratorSettings configures preset-specific world generation options
	// (e.g. Vanilla JSON or classic layer strings for "minecraft:flat", or biome
	// selection for "minecraft:single_biome_surface").
	GeneratorSettings string
	// OpPermissionLevel sets the default permission level granted by /op (1..4, default 4).
	OpPermissionLevel int
	// FunctionPermissionLevel sets the permission level granted to datapack functions (1..4, default 2).
	FunctionPermissionLevel int
	// PlayerIdleTimeout sets the idle kick timeout in minutes (0 = disabled).
	PlayerIdleTimeout int
	// PreventProxyConnections disconnects players whose IP differs from session auth.
	PreventProxyConnections bool
}

// DefaultConfig returns sensible defaults matching vanilla expectations.
func DefaultConfig() Config {
	return Config{
		Host:                    "0.0.0.0",
		Port:                    25565,
		MOTD:                    "RegionIO — a Minecraft server in Go",
		MaxPlayers:              20,
		CompressionThreshold:    256,
		WorldSeed:               0,
		WorldDir:                "world",
		MaxCachedChunks:         1024,
		MaxViewDistance:         2,
		SimulationDistance:      10,
		Difficulty:              "normal",
		Hardcore:                false,
		AcceptsTransfers:        true,
		Gamemode:                "survival",
		PvP:                     true,
		SpawnProtection:         16,
		MaxWorldSize:            29999984,
		MaxTickTime:             60000,
		RCONPort:                25575,
		BroadcastRCONToOps:      true,
		QueryPort:               25565,
		EnableStatus:            true,
		SyncChunkWrites:         true,
		GenerateStructures:      true,
		LevelType:               "minecraft:normal",
		OpPermissionLevel:       4,
		FunctionPermissionLevel: 2,
	}
}

// Server is the top-level core shared across all connections.
type Server struct {
	cfg      Config
	chunks   *world.Cache
	store    *world.Store // nil when persistence is disabled
	entities *world.EntityManager

	playersMu    sync.RWMutex
	players      map[[16]byte]*PlayerSession
	playerNames  map[string][16]byte
	nextPlayerID int32

	aclMu            sync.RWMutex
	ops              map[string]OpEntry
	whitelist        map[string]WhitelistEntry
	enforceWhitelist bool

	stopMu   sync.Mutex
	stopOnce sync.Once
	stopCh   chan struct{}
	stopFunc func()

	spawningActive atomic.Int32
	startupLoaded  atomic.Bool
	closed         atomic.Bool
	idleTimeoutMin atomic.Int32

	tickLoopMu       sync.Mutex
	tickLoop         *serverTickLoopState
	prevTickLoopDone chan struct{}
	tickWakeCh       chan struct{}
	tickWatchdogHook func(elapsed time.Duration, stack []byte)
	tickStepHook     func()

	entityLifecycleMu sync.Mutex

	clock         worldClock
	pois          serverPOIState
	core          serverCoreState
	blockEntities serverBlockEntityState
	mobManagers   serverMobManagerState
	worldManagers serverWorldManagerState
}

var (
	ErrServerFull        = errors.New("server: player limit reached")
	ErrDuplicatePlayer   = errors.New("server: player is already connected")
	ErrNotWhitelisted    = errors.New("server: player is not whitelisted")
	ErrIPBanned          = errors.New("server: IP address is banned")
	ErrTransfersDisabled = errors.New("server: transfers are disabled")
)

// New constructs a Server from cfg. When cfg.WorldDir is set, the world is
// backed by an on-disk store under that directory; otherwise it is in-memory
// only. A returned error (e.g. the world dir cannot be created) is fatal.
func New(cfg Config) (*Server, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	genOpts := world.GeneratorOptions{Workers: cfg.GenWorkers}
	var (
		gen              world.Generator
		filteredBatchGen world.FilteredBatchGenerator
	)
	if world.IsNormalOverworldPreset(cfg.LevelType) {
		gen, filteredBatchGen = world.NewVanillaLiveGeneratorsWithOptions(cfg.WorldSeed, genOpts)
	} else {
		gen = world.NewOverworldGeneratorForPreset(cfg.WorldSeed, cfg.LevelType, cfg.GeneratorSettings)
	}
	em := world.NewEntityManager()
	if cfg.WorldDir == "" {
		chunks := world.NewCacheWithLimit(int32(cfg.CompressionThreshold), gen, nil, cfg.MaxCachedChunks)
		if cfg.GenWorkers > 0 {
			chunks.SetFrameWorkers(cfg.GenWorkers)
		}
		if filteredBatchGen != nil {
			chunks.SetFilteredBatchGenerator(filteredBatchGen)
		}
		return newServerState(cfg, chunks, nil, em), nil
	}
	store, err := world.NewStoreForSeed(cfg.WorldDir, cfg.WorldSeed)
	if err != nil {
		return nil, err
	}
	store.SetSyncChunkWrites(cfg.SyncChunkWrites)
	chunks := world.NewCacheWithLimit(int32(cfg.CompressionThreshold), gen, store, cfg.MaxCachedChunks)
	if cfg.GenWorkers > 0 {
		chunks.SetFrameWorkers(cfg.GenWorkers)
	}
	if filteredBatchGen != nil {
		chunks.SetFilteredBatchGenerator(filteredBatchGen)
	}
	chunks.SetPersistGenerated(true)
	return newServerState(cfg, chunks, store, em), nil
}

// NewWithCache constructs a server around an existing cache. It is useful for
// embedding and integration tests that provide a specialized world generator.
func NewWithCache(cfg Config, chunks *world.Cache) (*Server, error) {
	return NewWithCacheAndStore(cfg, chunks, nil)
}

// NewWithCacheAndStore constructs a server around an existing cache and an
// optional persistent world store.
func NewWithCacheAndStore(cfg Config, chunks *world.Cache, store *world.Store) (*Server, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if chunks == nil {
		return nil, errors.New("server: nil chunk cache")
	}
	return newServerState(cfg, chunks, store, world.NewEntityManager()), nil
}

func validateConfig(cfg Config) error {
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("server: port %d out of range", cfg.Port)
	}
	if cfg.MaxPlayers < 1 {
		return fmt.Errorf("server: max players must be positive")
	}
	if cfg.MaxCachedChunks < 0 {
		return fmt.Errorf("server: max cached chunks must not be negative")
	}
	if cfg.MaxViewDistance < 2 || cfg.MaxViewDistance > 16 {
		return fmt.Errorf("server: max view distance must be between 2 and 16")
	}
	if cfg.CompressionThreshold < -1 || cfg.CompressionThreshold > protocol.MaxPacketSize {
		return fmt.Errorf("server: compression threshold must be -1 or between 0 and %d", protocol.MaxPacketSize)
	}
	return nil
}

func newServerState(cfg Config, chunks *world.Cache, store *world.Store, entities *world.EntityManager) *Server {
	if store == nil && chunks != nil {
		store = chunks.Store()
	}
	if store != nil {
		store.SetSyncChunkWrites(cfg.SyncChunkWrites)
	}
	s := &Server{
		cfg:              cfg,
		chunks:           chunks,
		store:            store,
		entities:         entities,
		players:          make(map[[16]byte]*PlayerSession),
		playerNames:      make(map[string][16]byte),
		ops:              make(map[string]OpEntry),
		whitelist:        make(map[string]WhitelistEntry),
		enforceWhitelist: cfg.EnforceWhitelist,
		stopCh:           make(chan struct{}),
	}
	if cfg.PlayerIdleTimeout > 0 {
		s.idleTimeoutMin.Store(int32(cfg.PlayerIdleTimeout))
	}
	if chunks != nil {
		chunks.SetWaterSourceConversion(s.WaterSourceConversion())
		chunks.SetLavaSourceConversion(s.LavaSourceConversion())
		chunks.SetPressurePlateEntityCounter(func(x, y, z int) int {
			return s.CountEntitiesAtBlock(world.DimensionOverworld, x, y, z)
		})
		if store != nil {
			s.BindChunkEntityEvictionHook(world.DimensionOverworld, chunks)
		}
		s.BindPistonAndRedstoneHooks(world.DimensionOverworld)
		s.BindBellRedstone(world.DimensionOverworld)
		s.BindBrushableCallbacks(world.DimensionOverworld)
	}
	if entities != nil {
		entities.SetStepCallback(func(dim string, x, y, z int) {
			if s.store != nil && dim != world.DimensionOverworld {
				s.ensureExistingDimensionEvictionHook(dim)
			}
			s.StepPressurePlateAt(dim, x, y, z)
		})
	}
	if entries, err := LoadOpsFile(cfg.OpsFile); err == nil {
		s.SetOps(entries)
	}
	if entries, err := LoadWhitelistFile(cfg.WhitelistFile); err == nil {
		s.SetWhitelist(entries)
	}
	if cfg.BannedPlayersFile != "" {
		if entries, err := LoadBannedPlayersFile(cfg.BannedPlayersFile); err == nil {
			for _, b := range entries {
				s.BanPlayer(b.Target, b.Reason)
			}
		}
	}
	if cfg.BannedIPsFile != "" {
		if entries, err := LoadBannedIPsFile(cfg.BannedIPsFile); err == nil {
			for _, b := range entries {
				s.BanIP(b.Target, b.Reason)
			}
		}
	}
	// Resume the world clock where it was saved, so a restart does not throw
	// the sky back to dawn.
	if store != nil {
		gameTime, dayTime := store.WorldTime()
		s.SetWorldTime(gameTime, dayTime)
	}
	if cfg.Difficulty != "" {
		if d, ok := ParseDifficulty(cfg.Difficulty); ok {
			s.SetDifficulty(d)
		}
	}
	if cfg.Hardcore {
		s.SetHardcore(true)
	}
	if cfg.SimulationDistance >= 2 && cfg.SimulationDistance <= 32 {
		s.SetSimulationDistance(cfg.SimulationDistance)
	}
	if cfg.Gamemode != "" {
		ws := s.worldSettings()
		ws.mu.Lock()
		switch strings.ToLower(strings.TrimSpace(cfg.Gamemode)) {
		case "0", "survival", "s":
			ws.hasDefaultGameMode = true
			ws.defaultGameMode = GameModeSurvival
		case "1", "creative", "c":
			ws.hasDefaultGameMode = true
			ws.defaultGameMode = GameModeCreative
		case "2", "adventure", "a":
			ws.hasDefaultGameMode = true
			ws.defaultGameMode = GameModeAdventure
		case "3", "spectator", "sp":
			ws.hasDefaultGameMode = true
			ws.defaultGameMode = GameModeSpectator
		}
		ws.mu.Unlock()
	}
	s.RegisterWardenSummonHook()
	s.EnableTrialSpawnerEntityIntegration()
	if store != nil {
		_ = s.LoadShowcaseBlockEntitiesFromStore()
	}
	if store != nil || cfg.WorldDir != "" {
		_ = s.LoadStorageContainers()
		_ = s.LoadBeehives()
		_ = s.LoadFurnaces()
		_ = s.LoadBrewingStands()
		_ = s.LoadHoppers()
		_ = s.LoadDispensers()
		_ = s.LoadCrafters()
		_ = s.LoadCampfires()
	}
	if cfg.WorldDir != "" {
		_ = s.LoadWorldSettingsFile()
		_ = s.LoadLevelDat()
		_ = s.LoadForceLoadedChunksFile()
		_ = s.LoadDecorationsFile()
		_ = s.LoadAllMaps()
		_ = s.LoadScoreboardFile()
		_ = s.LoadBossBarsFile()
		_ = s.LoadWorldBorderFile()
		_ = s.LoadSignsAndLecternsFile()
		_ = s.LoadBannersFile()
		_ = s.LoadJukeboxes()
		_ = s.LoadRaids()
		_ = s.LoadDragonFightFile()
		_ = s.LoadBeacons()
		_ = s.LoadConduits()
		_ = s.LoadSculk()
		_ = s.LoadWardenFile()
		_ = s.LoadVehiclesFile()
		_ = s.LoadChiseledBookshelves()
		_ = s.LoadDecoratedPots()
		_ = s.LoadCopperBlockEntities()
		_ = s.LoadRedstoneRuntimeFile()
		_ = s.LoadPortalsFile()
		_ = s.LoadEquinesAndLlamasFile()
		_ = s.LoadVillagersFile()
		_ = s.LoadBeesAndBeehivesFile(filepath.Join(cfg.WorldDir, "bees_and_beehives.json"))
		_ = s.LoadBrushableBlocks()
		_ = s.LoadTrialSpawnersAndVaults()
	}
	if store != nil || cfg.WorldDir != "" {
		_ = s.LoadWorldEntitiesFile()
		_ = s.LoadAllPOIsFromAnvil()
	}
	s.startupLoaded.Store(true)
	return s
}

// SaveWorldTime persists the current clock. It is a no-op without a store.
func (s *Server) SaveWorldTime() error {
	if s.store == nil {
		return nil
	}
	gameTime, dayTime := s.WorldTime()
	return s.store.SaveWorldTime(gameTime, dayTime)
}

// SaveAll flushes all dirty chunks, persists the world clock, and saves all
// connected players' playerdata.
func (s *Server) SaveAll() error {
	var firstErr error
	if s.chunks != nil {
		if err := s.chunks.SaveAll(); err != nil {
			firstErr = err
		}
	}
	if err := s.SaveAllDimensions(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveStorageContainers(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveShowcaseBlockEntitiesToStore(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveBeehives(); err != nil && firstErr == nil {
		firstErr = err
	}
	if s.cfg.WorldDir != "" {
		if err := s.SaveBeesAndBeehivesFile(filepath.Join(s.cfg.WorldDir, "bees_and_beehives.json")); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := s.SaveBrushableBlocks(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveTrialSpawnersAndVaults(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveFurnaces(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveBrewingStands(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveSculk(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveWardenFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveVehiclesFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveDispensers(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveHoppers(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveCrafters(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveChiseledBookshelves(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveDecoratedPots(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveCampfires(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SavePortalsFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveEquinesAndLlamasFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveVillagersFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveDecorationsFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveWorldEntitiesFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveAllPOIsToAnvil(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveAllMaps(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveScoreboardFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveBossBarsFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveWorldBorderFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveSignsAndLecternsFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveBannersFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveJukeboxes(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveRaids(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveDragonFightFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveBeacons(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveConduits(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveCopperBlockEntities(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveRedstoneRuntimeFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveWorldSettingsFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveLevelDat(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveForceLoadedChunksFile(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveWorldTime(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SaveAllPlayers(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Config returns the active configuration.
func (s *Server) Config() Config { return s.cfg }

// Chunks returns the shared chunk cache.
func (s *Server) Chunks() *world.Cache { return s.chunks }

// Entities returns the shared entity manager.
func (s *Server) Entities() *world.EntityManager { return s.entities }

// SetDayTime sets the world's time-of-day counter and broadcasts set_time to
// all connected players.
func (s *Server) SetDayTime(dayTime int64) (gameTime, newDayTime int64) {
	s.clock.dayTime.Store(dayTime)
	gameTime, newDayTime = s.WorldTime()
	s.Broadcast(protocol.PlaySetTime, encodeSetTime(gameTime, newDayTime))
	return gameTime, newDayTime
}

// AddDayTime advances the world's time-of-day counter by delta ticks and
// broadcasts set_time to all connected players.
func (s *Server) AddDayTime(delta int64) (gameTime, newDayTime int64) {
	newDayTime = s.clock.dayTime.Add(delta)
	gameTime = s.clock.gameTime.Load()
	s.Broadcast(protocol.PlaySetTime, encodeSetTime(gameTime, newDayTime))
	return gameTime, newDayTime
}

// SendSystemChat sends a system_chat message to a single player session.
func (s *Server) SendSystemChat(session *PlayerSession, text string) error {
	if session == nil || session.send == nil {
		return nil
	}
	w := protocol.NewWriter(len(text) + 8)
	w.Raw(nbt.Marshal(nbt.String(text)))
	w.Bool(false)
	return session.send(protocol.PlaySystemChat, w.Bytes())
}

// BroadcastSystemChat sends a system_chat message to all connected players.
func (s *Server) BroadcastSystemChat(text string) {
	w := protocol.NewWriter(len(text) + 8)
	w.Raw(nbt.Marshal(nbt.String(text)))
	w.Bool(false)
	s.Broadcast(protocol.PlaySystemChat, w.Bytes())
}

// SetStopFunc registers an optional callback invoked when RequestStop runs
// (for example, cancelling the main listener context).
func (s *Server) SetStopFunc(fn func()) {
	s.stopMu.Lock()
	s.stopFunc = fn
	s.stopMu.Unlock()
}

// StopCh returns a channel that is closed when RequestStop is called.
func (s *Server) StopCh() <-chan struct{} {
	return s.stopCh
}

// IsSpawningActive reports whether StartSpawning's 20 TPS entity tick loop
// is currently running.
func (s *Server) IsSpawningActive() bool {
	return s != nil && s.spawningActive.Load() > 0
}

// signalStop closes stopCh and invokes stopFunc once without saving to disk.
func (s *Server) signalStop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		if s.stopCh != nil {
			close(s.stopCh)
		}
		s.stopMu.Lock()
		fn := s.stopFunc
		s.stopMu.Unlock()
		if fn != nil {
			fn()
		}
	})
}

// StopSpawning signals the background entity/spawning and unified tick loops to
// stop and waits until they have exited. Safe to call when StartSpawning was
// never started, multiple times, or concurrently.
func (s *Server) StopSpawning() {
	if s == nil {
		return
	}
	s.signalStop()
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; s.spawningActive.Load() > 0; i++ {
		if time.Now().After(deadline) {
			break
		}
		if i < 8 {
			runtime.Gosched()
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	s.waitTickLoop(time.Until(deadline))
}

// RequestStop saves the world (dirty chunks + world clock) and signals the
// server to shut down. Safe to call multiple times.
func (s *Server) RequestStop() error {
	err := s.SaveAll()
	s.signalStop()
	return err
}

// OpPermissionLevel returns the configured default operator permission level
// granted by /op and level-0 ops.json entries (clamped to [1..4], default 4).
func (s *Server) OpPermissionLevel() int {
	if s == nil || s.cfg.OpPermissionLevel <= 0 {
		return 4
	}
	if s.cfg.OpPermissionLevel > 4 {
		return 4
	}
	return s.cfg.OpPermissionLevel
}

// SetOps replaces the in-memory operator table.
func (s *Server) SetOps(entries []OpEntry) {
	defaultLevel := s.OpPermissionLevel()
	s.aclMu.Lock()
	s.ops = make(map[string]OpEntry, len(entries))
	for _, e := range entries {
		key := strings.ToLower(strings.TrimSpace(e.Name))
		if key == "" {
			continue
		}
		if e.UUID == "" {
			e.UUID = FormatUUID(OfflineUUID(e.Name))
		}
		if e.Level == 0 {
			e.Level = defaultLevel
		}
		s.ops[key] = e
	}
	s.aclMu.Unlock()
}

// Ops returns a sorted copy of the operator list.
func (s *Server) Ops() []OpEntry {
	s.aclMu.RLock()
	out := make([]OpEntry, 0, len(s.ops))
	for _, e := range s.ops {
		out = append(out, e)
	}
	s.aclMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// IsOp reports whether name is in the operator list.
func (s *Server) IsOp(name string) bool {
	s.aclMu.RLock()
	_, ok := s.ops[strings.ToLower(strings.TrimSpace(name))]
	s.aclMu.RUnlock()
	return ok
}

// HasAdminPermission reports whether session may execute operator commands.
// Console (session == nil) always has permission; when no operators are
// configured yet, all players are permitted; otherwise the player must be an op.
func (s *Server) HasAdminPermission(session *PlayerSession) bool {
	if session == nil {
		return true
	}
	s.aclMu.RLock()
	defer s.aclMu.RUnlock()
	if len(s.ops) == 0 {
		return true
	}
	_, ok := s.ops[strings.ToLower(strings.TrimSpace(session.Profile.Name))]
	return ok
}

// GrantOp adds profile to the operator list and saves ops.json if configured.
func (s *Server) GrantOp(profile Profile) error {
	key := strings.ToLower(strings.TrimSpace(profile.Name))
	if key == "" {
		return errors.New("server: empty operator name")
	}
	uuid := profile.UUID
	if uuid == ([16]byte{}) {
		uuid = OfflineUUID(profile.Name)
	}
	level := s.OpPermissionLevel()
	s.aclMu.Lock()
	s.ops[key] = OpEntry{
		UUID:  FormatUUID(uuid),
		Name:  strings.TrimSpace(profile.Name),
		Level: level,
	}
	path := s.cfg.OpsFile
	s.aclMu.Unlock()
	if path != "" {
		return SaveOpsFile(path, s.Ops())
	}
	return nil
}

// RevokeOp removes name from the operator list and saves ops.json if configured.
func (s *Server) RevokeOp(name string) error {
	key := strings.ToLower(strings.TrimSpace(name))
	s.aclMu.Lock()
	delete(s.ops, key)
	path := s.cfg.OpsFile
	s.aclMu.Unlock()
	if path != "" {
		return SaveOpsFile(path, s.Ops())
	}
	return nil
}

// SetWhitelist replaces the in-memory whitelist.
func (s *Server) SetWhitelist(entries []WhitelistEntry) {
	s.aclMu.Lock()
	s.whitelist = make(map[string]WhitelistEntry, len(entries))
	for _, e := range entries {
		key := strings.ToLower(strings.TrimSpace(e.Name))
		if key == "" {
			continue
		}
		if e.UUID == "" {
			e.UUID = FormatUUID(OfflineUUID(e.Name))
		}
		s.whitelist[key] = e
	}
	s.aclMu.Unlock()
}

// Whitelist returns a sorted copy of the whitelist.
func (s *Server) Whitelist() []WhitelistEntry {
	s.aclMu.RLock()
	out := make([]WhitelistEntry, 0, len(s.whitelist))
	for _, e := range s.whitelist {
		out = append(out, e)
	}
	s.aclMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// IsWhitelisted reports whether name is in the whitelist (or is an operator).
func (s *Server) IsWhitelisted(name string) bool {
	key := strings.ToLower(strings.TrimSpace(name))
	s.aclMu.RLock()
	_, inWL := s.whitelist[key]
	_, isOp := s.ops[key]
	s.aclMu.RUnlock()
	return inWL || isOp
}

// SetWhitelistEnabled toggles whitelist enforcement at runtime.
func (s *Server) SetWhitelistEnabled(enabled bool) {
	s.aclMu.Lock()
	s.enforceWhitelist = enabled
	s.aclMu.Unlock()
}

// WhitelistEnabled reports whether whitelist enforcement is active.
func (s *Server) WhitelistEnabled() bool {
	s.aclMu.RLock()
	defer s.aclMu.RUnlock()
	return s.enforceWhitelist
}

// AddWhitelist adds profile to the whitelist and saves whitelist.json if configured.
func (s *Server) AddWhitelist(profile Profile) error {
	key := strings.ToLower(strings.TrimSpace(profile.Name))
	if key == "" {
		return errors.New("server: empty whitelist name")
	}
	uuid := profile.UUID
	if uuid == ([16]byte{}) {
		uuid = OfflineUUID(profile.Name)
	}
	s.aclMu.Lock()
	s.whitelist[key] = WhitelistEntry{
		UUID: FormatUUID(uuid),
		Name: strings.TrimSpace(profile.Name),
	}
	path := s.cfg.WhitelistFile
	s.aclMu.Unlock()
	if path != "" {
		return SaveWhitelistFile(path, s.Whitelist())
	}
	return nil
}

// RemoveWhitelist removes name from the whitelist and saves whitelist.json if configured.
func (s *Server) RemoveWhitelist(name string) error {
	key := strings.ToLower(strings.TrimSpace(name))
	s.aclMu.Lock()
	delete(s.whitelist, key)
	path := s.cfg.WhitelistFile
	s.aclMu.Unlock()
	if path != "" {
		return SaveWhitelistFile(path, s.Whitelist())
	}
	return nil
}

func (s *Server) checkAccess(profile Profile) error {
	if _, banned := s.IsPlayerBanned(profile.Name); banned {
		return ErrPlayerBanned
	}
	key := strings.ToLower(strings.TrimSpace(profile.Name))
	s.aclMu.RLock()
	enforce := s.enforceWhitelist
	_, inWL := s.whitelist[key]
	_, isOp := s.ops[key]
	s.aclMu.RUnlock()
	if enforce && !inWL && !isOp {
		return ErrNotWhitelisted
	}
	return nil
}

// CheckLoginAccess verifies whether profile connecting from remoteIP is allowed
// to join, returning a vanilla disconnect ChatComponent and error if rejected.
func (s *Server) CheckLoginAccess(profile Profile, remoteIP string) (*ChatComponent, error) {
	if s == nil {
		return nil, nil
	}
	if ban, banned := s.IsPlayerBanned(profile.Name); banned {
		comp := FormatDisconnectReason(ErrPlayerBanned, ban.Reason)
		return &comp, ErrPlayerBanned
	}
	if remoteIP != "" {
		if ban, banned := s.IsIPBanned(remoteIP); banned {
			comp := FormatDisconnectReason(ErrIPBanned, ban.Reason)
			return &comp, ErrIPBanned
		}
	}
	if err := s.checkAccess(profile); err != nil {
		comp := FormatDisconnectReason(err, "")
		return &comp, err
	}
	s.playersMu.RLock()
	nameKey := strings.ToLower(profile.Name)
	_, dupUUID := s.players[profile.UUID]
	_, dupName := s.playerNames[nameKey]
	count := len(s.players)
	s.playersMu.RUnlock()
	if dupUUID || dupName {
		comp := FormatDisconnectReason(ErrDuplicatePlayer, "")
		return &comp, ErrDuplicatePlayer
	}
	if s.cfg.MaxPlayers > 0 && count >= s.cfg.MaxPlayers && !s.opBypassesLimit(profile.Name) {
		comp := FormatDisconnectReason(ErrServerFull, "")
		return &comp, ErrServerFull
	}
	return nil, nil
}

func (s *Server) opBypassesLimit(name string) bool {
	s.aclMu.RLock()
	defer s.aclMu.RUnlock()
	op, ok := s.ops[strings.ToLower(strings.TrimSpace(name))]
	return ok && op.BypassesPlayerLimit
}

// Store returns the on-disk world store, or nil if persistence is disabled.
func (s *Server) Store() *world.Store { return s.store }

// statusResponse mirrors the JSON shape the client expects for the server-list
// ping. Field names and nesting are part of the protocol contract.
type statusResponse struct {
	Version            statusVersion `json:"version"`
	Players            statusPlayers `json:"players"`
	Description        statusText    `json:"description"`
	Favicon            string        `json:"favicon,omitempty"`
	EnforcesSecureChat bool          `json:"enforcesSecureChat"`
}

type statusVersion struct {
	Name     string `json:"name"`
	Protocol int    `json:"protocol"`
}

// StatusPlayerSample represents one entry in players.sample of the server status response.
type StatusPlayerSample struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

type statusPlayers struct {
	Max    int                  `json:"max"`
	Online int                  `json:"online"`
	Sample []StatusPlayerSample `json:"sample,omitempty"`
}

type statusText struct {
	Text string `json:"text"`
}

// FaviconURI returns the "data:image/png;base64,..." status icon URI if configured.
func (s *Server) FaviconURI() string {
	if s == nil {
		return ""
	}
	s.aclMu.RLock()
	fav := s.cfg.Favicon
	s.aclMu.RUnlock()
	return fav
}

// FaviconBytes returns the raw PNG icon bytes for ClientboundServerDataPacket (0x56).
func (s *Server) FaviconBytes() []byte {
	if s == nil {
		return nil
	}
	s.aclMu.RLock()
	fav := s.cfg.Favicon
	s.aclMu.RUnlock()
	if fav != "" {
		if decoded, err := ParseFaviconDataURI(fav); err == nil {
			return decoded
		}
	}
	return nil
}

// SetFaviconPNG sets the server icon PNG bytes at runtime.
func (s *Server) SetFaviconPNG(png []byte) {
	if s == nil {
		return
	}
	s.aclMu.Lock()
	if len(png) > 0 {
		s.cfg.Favicon = FormatFaviconDataURI(png)
	} else {
		s.cfg.Favicon = ""
	}
	s.aclMu.Unlock()
}

// ServerLinks returns the configured server links for ClientboundServerLinksPacket.
func (s *Server) ServerLinks() []ServerLinkEntry {
	if s == nil {
		return nil
	}
	if p := s.core.serverLinks.Load(); p != nil {
		return append([]ServerLinkEntry(nil), (*p)...)
	}
	s.aclMu.RLock()
	bugURL := s.cfg.BugReportLink
	s.aclMu.RUnlock()
	if bugURL != "" {
		return []ServerLinkEntry{NewKnownServerLink(ServerLinkBugReport, bugURL)}
	}
	return nil
}

// ResourcePack returns a copy of the configured server ResourcePackInfo, or nil.
func (s *Server) ResourcePack() *ResourcePackInfo {
	if s == nil {
		return nil
	}
	s.aclMu.RLock()
	defer s.aclMu.RUnlock()
	if s.cfg.ResourcePack == nil || s.cfg.ResourcePack.URL == "" {
		return nil
	}
	cp := *s.cfg.ResourcePack
	if s.cfg.ResourcePack.Prompt != nil {
		p := *s.cfg.ResourcePack.Prompt
		cp.Prompt = &p
	}
	return &cp
}

// SetResourcePack sets or clears the server's configured ResourcePackInfo.
func (s *Server) SetResourcePack(rp *ResourcePackInfo) {
	if s == nil {
		return
	}
	s.aclMu.Lock()
	if rp != nil {
		cp := *rp
		if rp.Prompt != nil {
			p := *rp.Prompt
			cp.Prompt = &p
		}
		s.cfg.ResourcePack = &cp
	} else {
		s.cfg.ResourcePack = nil
	}
	s.aclMu.Unlock()
}

// SetServerLinks updates the server links and broadcasts ClientboundServerLinksPacket (0x89) to joined players.
func (s *Server) SetServerLinks(links []ServerLinkEntry) {
	if s == nil {
		return
	}
	cp := append([]ServerLinkEntry(nil), links...)
	s.core.serverLinks.Store(&cp)
	s.Broadcast(protocol.PlayServerLinks, EncodeServerLinksPacket(cp))
}

// StatusJSON returns the marshaled status response for the server-list ping.
func (s *Server) StatusJSON(onlinePlayers int) ([]byte, error) {
	var sample []StatusPlayerSample
	hide := s.cfg.HideOnlinePlayers
	if !hide {
		online := s.onlinePlayersSnapshot()
		if len(online) > 12 {
			online = online[:12]
		}
		for _, p := range online {
			if p == nil {
				continue
			}
			info := s.PlayerClientInformation(p)
			if !info.AllowsListing {
				sample = append(sample, StatusPlayerSample{
					Name: "Anonymous Player",
					ID:   "00000000-0000-0000-0000-000000000000",
				})
			} else {
				sample = append(sample, StatusPlayerSample{
					Name: p.Profile.Name,
					ID:   FormatUUID(p.Profile.UUID),
				})
			}
		}
	}
	onlineCount := onlinePlayers
	if hide {
		onlineCount = 0
	}
	resp := statusResponse{
		Version: statusVersion{
			Name:     protocol.GameVersion,
			Protocol: protocol.ProtocolVersion,
		},
		Players: statusPlayers{
			Max:    s.cfg.MaxPlayers,
			Online: onlineCount,
			Sample: sample,
		},
		Description:        statusText{Text: s.cfg.MOTD},
		Favicon:            s.FaviconURI(),
		EnforcesSecureChat: s.cfg.EnforceSecureChat,
	}
	return json.Marshal(resp)
}

type serverEntityKey struct {
	srv      *Server
	entityID int32
}

var (
	serverCleanupMu          sync.RWMutex
	serverCleanupHooks       []func(*Server)
	playerCleanupMu          sync.RWMutex
	playerCleanupHooks       []func(*PlayerSession)
	serverPlayerCleanupMu    sync.RWMutex
	serverPlayerCleanupHooks []func(*Server, *PlayerSession)
)

// registerServerCleanup registers a subsystem hook invoked by Server.Close to
// purge per-server state from package-level registries.
func registerServerCleanup(fn func(*Server)) {
	if fn == nil {
		return
	}
	serverCleanupMu.Lock()
	serverCleanupHooks = append(serverCleanupHooks, fn)
	serverCleanupMu.Unlock()
}

// registerPlayerCleanup registers a subsystem hook invoked by UnregisterPlayer
// (and Server.Close for any remaining connected sessions) to purge per-session
// state from package-level registries.
func registerPlayerCleanup(fn func(*PlayerSession)) {
	if fn == nil {
		return
	}
	playerCleanupMu.Lock()
	playerCleanupHooks = append(playerCleanupHooks, fn)
	playerCleanupMu.Unlock()
}

// registerServerPlayerCleanup registers a subsystem hook invoked by
// UnregisterPlayer (and Server.Close for any remaining connected sessions) to
// purge per-session entries stored inside per-server manager structs.
func registerServerPlayerCleanup(fn func(*Server, *PlayerSession)) {
	if fn == nil {
		return
	}
	serverPlayerCleanupMu.Lock()
	serverPlayerCleanupHooks = append(serverPlayerCleanupHooks, fn)
	serverPlayerCleanupMu.Unlock()
}

func runPlayerCleanups(s *Server, session *PlayerSession) {
	if session == nil {
		return
	}
	if s != nil {
		serverPlayerCleanupMu.RLock()
		spHooks := make([]func(*Server, *PlayerSession), len(serverPlayerCleanupHooks))
		copy(spHooks, serverPlayerCleanupHooks)
		serverPlayerCleanupMu.RUnlock()
		for _, fn := range spHooks {
			fn(s, session)
		}
	}
	playerCleanupMu.RLock()
	pHooks := make([]func(*PlayerSession), len(playerCleanupHooks))
	copy(pHooks, playerCleanupHooks)
	playerCleanupMu.RUnlock()
	for _, fn := range pHooks {
		fn(session)
	}
}

// Close releases per-server and remaining per-player subsystem state held in
// package-level registries, signals StopCh, and closes the server's chunk
// caches so discarded Server instances can be garbage collected. It is safe to
// call on a nil receiver, multiple times, or concurrently. Like world.Cache.Close,
// Close does not save data to disk or close the underlying world.Store; callers
// should call SaveAll before Close and Store().Close() after Close.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closed.Store(true)
	s.StopSpawning()

	s.playersMu.Lock()
	remaining := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		remaining = append(remaining, p)
	}
	clear(s.players)
	clear(s.playerNames)
	s.playersMu.Unlock()
	for _, p := range remaining {
		if p != nil {
			p.joined.Store(false)
			runPlayerCleanups(s, p)
		}
	}

	serverCleanupMu.RLock()
	hooks := make([]func(*Server), len(serverCleanupHooks))
	copy(hooks, serverCleanupHooks)
	serverCleanupMu.RUnlock()
	for _, fn := range hooks {
		fn(s)
	}

	if s.chunks != nil {
		s.chunks.Close()
	}
	if s.store != nil {
		_ = s.store.Sync()
		_ = s.store.Close()
	}
}
