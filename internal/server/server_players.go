// Player session lifecycle, inventory accessors, movement/abilities/spectator
// camera controls, game-mode updates, and player query/broadcast helpers.
package server

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// PacketSender is the connection capability retained by the session registry.
// The network package supplies Conn.Send without introducing an import cycle.
type PacketSender func(id int32, body []byte) error

// PlayerSession is one active play-state client. Position is guarded separately
// so entity ticks can inspect players without holding the server registry lock.
type PlayerSession struct {
	EntityID         int32
	Profile          Profile
	send             PacketSender
	mu               sync.RWMutex
	loadedFromDisk   bool
	position         [3]float64
	yaw              float32
	pitch            float32
	onGround         bool
	viewDist         int
	gameMode         uint8
	hasPrevGameMode  bool
	prevGameMode     uint8
	nextTeleportID   int32
	ackedTeleportID  int32
	health           float32
	foodLevel        int32
	foodSaturation   float32
	selectedSlot     int32
	inventory        [world.PlayerInventorySlots]world.ItemStack
	containerStateID int32
	spawnX           int32
	spawnY           int32
	spawnZ           int32
	spawnYaw         float32
	spawnPitch       float32
	spawnForced      bool
	spawnDimension   string
	hasSpawn         bool
	flying           bool
	flySpeed         float32
	walkSpeed        float32
	cameraEntityID   int32
	recenterFn       func(cx, cz int32)
	joined           atomic.Bool
	lastActivityUnix atomic.Int64
	state            playerSessionState
}

// PlayerSnapshot is an immutable view of one play-state session.
type PlayerSnapshot struct {
	EntityID          int32
	Profile           Profile
	Dimension         string
	X, Y, Z           float64
	Yaw, Pitch        float32
	OnGround          bool
	ViewDistance      int
	GameMode          uint8
	Health            float32
	FoodLevel         int32
	FoodSaturation    float32
	SelectedSlot      int32
	Inventory         [world.PlayerInventorySlots]world.ItemStack
	SpawnX            int32
	SpawnY            int32
	SpawnZ            int32
	SpawnYaw          float32
	SpawnPitch        float32
	SpawnForced       bool
	SpawnDimension    string
	HasSpawn          bool
	Flying            bool
	FlySpeed          float32
	WalkSpeed         float32
	CameraEntityID    int32
	LoadedFromDisk    bool
	RemovedAfterDeath bool
	RespawnSeq        uint32
}

// RegisterPlayer adds a profile to the active play-state registry and restores
// persisted playerdata from disk if available. The returned session is marked
// ready to receive broadcasts immediately.
func (s *Server) RegisterPlayer(profile Profile, send PacketSender) (*PlayerSession, error) {
	return s.registerPlayer(profile, send, true)
}

// RegisterPlayerPending adds a profile to the active play-state registry while
// keeping the session unjoined (joined=false) until the network handler has
// sent PlayLogin and initial state packets and calls session.SetJoined(true).
func (s *Server) RegisterPlayerPending(profile Profile, send PacketSender) (*PlayerSession, error) {
	return s.registerPlayer(profile, send, false)
}

func (s *Server) registerPlayer(profile Profile, send PacketSender, joined bool) (*PlayerSession, error) {
	if err := s.checkAccess(profile); err != nil {
		return nil, err
	}
	var (
		persisted world.PlayerData
		hasSaved  bool
	)
	if s.store != nil {
		if loaded, ok, err := s.store.LoadPlayerData(profile.UUID); err == nil && ok {
			persisted = loaded
			hasSaved = true
		}
	} else if s.cfg.WorldDir != "" {
		target := filepath.Join(s.cfg.WorldDir, "playerdata", world.FormatPlayerUUID(profile.UUID)+".dat")
		if raw, err := os.ReadFile(target); err == nil {
			if loaded, err := world.UnmarshalPlayerDataNBT(raw); err == nil {
				persisted = loaded
				hasSaved = true
			}
		}
	}
	s.playersMu.Lock()
	defer s.playersMu.Unlock()
	nameKey := strings.ToLower(profile.Name)
	if _, exists := s.players[profile.UUID]; exists {
		return nil, ErrDuplicatePlayer
	}
	if _, exists := s.playerNames[nameKey]; exists {
		return nil, ErrDuplicatePlayer
	}
	if s.cfg.MaxPlayers > 0 && len(s.players) >= s.cfg.MaxPlayers && !s.opBypassesLimit(profile.Name) {
		return nil, ErrServerFull
	}
	s.nextPlayerID++
	session := &PlayerSession{
		EntityID:       s.nextPlayerID,
		Profile:        profile,
		send:           send,
		onGround:       true,
		viewDist:       4,
		gameMode:       GameModeCreative,
		health:         world.DefaultPlayerHealth,
		foodLevel:      world.DefaultPlayerFoodLevel,
		foodSaturation: world.DefaultPlayerSaturation,
		spawnDimension: "minecraft:overworld",
		flySpeed:       0.05,
		walkSpeed:      0.1,
	}
	session.joined.Store(joined)
	session.lastActivityUnix.Store(time.Now().UnixNano())
	if hasSaved {
		session.ApplyPlayerData(persisted)
		session.mu.Lock()
		session.loadedFromDisk = true
		session.mu.Unlock()
	}
	if s.cfg.ForceGamemode {
		mode := s.DefaultGameMode()
		session.mu.Lock()
		session.gameMode = mode
		session.flying = mode == GameModeSpectator
		session.mu.Unlock()
	}
	_ = s.LoadPlayerAdvancementsFile(session)
	_ = s.LoadPlayerStatsFile(session)
	s.players[profile.UUID] = session
	s.playerNames[nameKey] = profile.UUID
	return session, nil
}

// IsJoined reports whether the session has finished its play-state login
// sequence and is ready to receive broadcasts.
func (session *PlayerSession) IsJoined() bool {
	if session == nil {
		return false
	}
	return session.joined.Load()
}

// SetJoined marks whether the session is ready to receive broadcasts.
func (session *PlayerSession) SetJoined(joined bool) {
	if session == nil {
		return
	}
	session.joined.Store(joined)
}

// MarkActive updates the player's last input activity timestamp used for
// player-idle-timeout enforcement.
func (session *PlayerSession) MarkActive() {
	if session == nil {
		return
	}
	session.lastActivityUnix.Store(time.Now().UnixNano())
}

// SetLastActivityAt overrides the player's last activity timestamp (useful for tests).
func (session *PlayerSession) SetLastActivityAt(t time.Time) {
	if session == nil {
		return
	}
	session.lastActivityUnix.Store(t.UnixNano())
}

// LastActivity returns the player's last recorded activity timestamp.
func (session *PlayerSession) LastActivity() time.Time {
	if session == nil {
		return time.Time{}
	}
	ns := session.lastActivityUnix.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// PlayerIdleTimeout returns the configured idle kick timeout in minutes (0 disables).
func (s *Server) PlayerIdleTimeout() int {
	if s == nil {
		return 0
	}
	v := int(s.idleTimeoutMin.Load())
	if v < 0 {
		return 0
	}
	return v
}

// SetPlayerIdleTimeout updates the idle kick timeout in minutes (<= 0 disables).
func (s *Server) SetPlayerIdleTimeout(minutes int) {
	if s == nil {
		return
	}
	if minutes < 0 {
		minutes = 0
	}
	s.idleTimeoutMin.Store(int32(minutes))
}

// IsPlayerIdleTimedOut reports whether session has been idle for at least
// PlayerIdleTimeout minutes at timestamp now.
func (s *Server) IsPlayerIdleTimedOut(session *PlayerSession, now time.Time) bool {
	if s == nil || session == nil {
		return false
	}
	mins := s.PlayerIdleTimeout()
	if mins <= 0 {
		return false
	}
	last := session.LastActivity()
	if last.IsZero() {
		return false
	}
	return now.Sub(last) >= time.Duration(mins)*time.Minute
}

// CheckAndKickIdlePlayer kicks session with the vanilla idle timeout message
// if PlayerIdleTimeout is enabled and session has exceeded it at time now.
func (s *Server) CheckAndKickIdlePlayer(session *PlayerSession, now time.Time) bool {
	if !s.IsPlayerIdleTimedOut(session, now) {
		return false
	}
	s.KickPlayer(session, "You have been idle for too long!")
	return true
}

// UnregisterPlayer saves the session's playerdata and removes the session.
// Pointer identity keeps a delayed disconnect from removing a future session
// with the same profile.
func (s *Server) UnregisterPlayer(session *PlayerSession) {
	if session == nil {
		return
	}
	session.joined.Store(false)
	s.ClearPlayerDiggingState(session)
	s.DespawnPlayerFishingBobber(session)
	s.WakePlayerFromBed(session)
	s.DismountPlayerVehicle(session)
	_ = s.closeContainerInternal(session, 0, false, true)
	removed := false
	s.playersMu.Lock()
	if current := s.players[session.Profile.UUID]; current == session {
		delete(s.players, session.Profile.UUID)
		delete(s.playerNames, strings.ToLower(session.Profile.Name))
		removed = true
	}
	s.playersMu.Unlock()
	if removed {
		s.AwardCustomStat(session, StatLeaveGame, 1)
		if s.CanSleep() {
			if s.TrySkipNightBySleep() {
				s.ClearAllBedOccupancy()
			}
		}
		_ = s.SavePlayerData(session)
	}
	runPlayerCleanups(s, session)
}

// LoadedFromDisk reports whether this session was populated from an existing
// playerdata/<uuid>.dat file on disk.
func (session *PlayerSession) LoadedFromDisk() bool {
	if session == nil {
		return false
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.loadedFromDisk
}

// SetInventorySlot sets one slot in the player's 46-slot inventory container.
func (session *PlayerSession) SetInventorySlot(slot int, stack world.ItemStack) bool {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return false
	}
	if stack.IsEmpty() {
		stack = world.ItemStack{}
	} else {
		if stack.ID == "" && stack.ItemID > 0 {
			stack.ID = world.ItemIDToName(stack.ItemID)
		}
		if stack.ItemID <= 0 && stack.ID != "" {
			if id, ok := world.ItemNameToID(stack.ID); ok {
				stack.ItemID = id
			}
		}
	}
	session.mu.Lock()
	session.inventory[slot] = stack
	session.mu.Unlock()
	if stack.IsEmpty() || !IsCompassItem(stack) {
		ClearSlotLodestoneTracker(session, slot)
	}
	return true
}

// InventorySlot returns the ItemStack at container slot index (0..45).
func (session *PlayerSession) InventorySlot(slot int) world.ItemStack {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return world.ItemStack{}
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.inventory[slot]
}

// Inventory returns a copy of all 46 player container slots.
func (session *PlayerSession) Inventory() [world.PlayerInventorySlots]world.ItemStack {
	if session == nil {
		return [world.PlayerInventorySlots]world.ItemStack{}
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.inventory
}

// SetSelectedSlot sets the active hotbar index (0..8).
func (session *PlayerSession) SetSelectedSlot(slot int32) bool {
	if session == nil || slot < 0 || slot >= world.HotbarSlotCount {
		return false
	}
	session.mu.Lock()
	session.selectedSlot = slot
	session.mu.Unlock()
	return true
}

// SelectedSlot returns the active hotbar index (0..8).
func (session *PlayerSession) SelectedSlot() int32 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.selectedSlot
}

// HeldItem returns the ItemStack currently held in the player's selected hotbar slot.
func (session *PlayerSession) HeldItem() world.ItemStack {
	if session == nil {
		return world.ItemStack{}
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	sel := int(session.selectedSlot)
	if sel < 0 || sel >= world.HotbarSlotCount {
		sel = 0
	}
	if stack := session.inventory[world.HotbarContainerOffset+sel]; !stack.IsEmpty() {
		return stack
	}
	return session.inventory[sel]
}

// NextContainerStateID increments and returns the container state sequence ID
// matching vanilla AbstractContainerMenu.incrementStateId ((stateId + 1) & 32767).
func (session *PlayerSession) NextContainerStateID() int32 {
	if session == nil {
		return 1
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.containerStateID = (session.containerStateID + 1) & 0x7fff
	return session.containerStateID
}

// ContainerStateID returns the current container state sequence ID without incrementing.
func (session *PlayerSession) ContainerStateID() int32 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.containerStateID
}

// SetPlayerSpawnPoint records the player's respawn position.
func (s *Server) SetPlayerSpawnPoint(session *PlayerSession, x, y, z int32, yaw, pitch float32, forced bool) {
	if session == nil {
		return
	}
	dim := session.Dimension()
	session.mu.Lock()
	session.spawnX = x
	session.spawnY = y
	session.spawnZ = z
	session.spawnYaw = yaw
	session.spawnPitch = pitch
	session.spawnForced = forced
	if dim != "" {
		session.spawnDimension = world.NormalizeDimension(dim)
	} else if session.spawnDimension == "" {
		session.spawnDimension = world.DimensionOverworld
	}
	session.hasSpawn = true
	session.mu.Unlock()
}

// SetPlayerHealth updates the player's health, food, and saturation.
func (s *Server) SetPlayerHealth(session *PlayerSession, health float32, food int32, saturation float32) {
	if session == nil {
		return
	}
	session.mu.Lock()
	session.health = health
	session.foodLevel = food
	session.foodSaturation = saturation
	session.mu.Unlock()
}

// SetPlayerPosition updates a session's authoritative position snapshot.
func (s *Server) SetPlayerPosition(session *PlayerSession, x, y, z float64) {
	if session == nil {
		return
	}
	session.mu.Lock()
	session.position = [3]float64{x, y, z}
	session.mu.Unlock()
}

// SetPlayerTransform updates all movement fields received from the client.
func (s *Server) SetPlayerTransform(session *PlayerSession, x, y, z float64, yaw, pitch float32, onGround bool) {
	if session == nil {
		return
	}
	session.mu.Lock()
	session.position = [3]float64{x, y, z}
	session.yaw = yaw
	session.pitch = pitch
	session.onGround = onGround
	session.mu.Unlock()
}

// SetPlayerViewDistance records the clamped chunk radius used for visibility.
func (s *Server) SetPlayerViewDistance(session *PlayerSession, distance int) {
	if session == nil {
		return
	}
	if distance < 2 {
		distance = 4
	}
	if distance > 16 {
		distance = 16
	}
	session.mu.Lock()
	session.viewDist = distance
	session.mu.Unlock()
}

// Snapshot returns a consistent copy of this session's gameplay state.
func (session *PlayerSession) Snapshot() PlayerSnapshot {
	if session == nil {
		return PlayerSnapshot{}
	}
	dim := session.Dimension()
	removedAfterDeath := session.RemovedAfterDeath() || session.HiddenForEndCredits()
	respawnSeq := session.RespawnSeq()
	session.mu.RLock()
	fs := session.flySpeed
	if fs <= 0 {
		fs = 0.05
	}
	ws := session.walkSpeed
	if ws <= 0 {
		ws = 0.1
	}
	snapshot := PlayerSnapshot{
		EntityID:          session.EntityID,
		Profile:           session.Profile,
		Dimension:         dim,
		X:                 session.position[0],
		Y:                 session.position[1],
		Z:                 session.position[2],
		Yaw:               session.yaw,
		Pitch:             session.pitch,
		OnGround:          session.onGround,
		ViewDistance:      session.viewDist,
		GameMode:          session.gameMode,
		Health:            session.health,
		FoodLevel:         session.foodLevel,
		FoodSaturation:    session.foodSaturation,
		SelectedSlot:      session.selectedSlot,
		Inventory:         session.inventory,
		SpawnX:            session.spawnX,
		SpawnY:            session.spawnY,
		SpawnZ:            session.spawnZ,
		SpawnYaw:          session.spawnYaw,
		SpawnPitch:        session.spawnPitch,
		SpawnForced:       session.spawnForced,
		SpawnDimension:    session.spawnDimension,
		HasSpawn:          session.hasSpawn,
		Flying:            session.flying || session.gameMode == GameModeSpectator,
		FlySpeed:          fs,
		WalkSpeed:         ws,
		CameraEntityID:    session.cameraEntityID,
		LoadedFromDisk:    session.loadedFromDisk,
		RemovedAfterDeath: removedAfterDeath,
		RespawnSeq:        respawnSeq,
	}
	session.mu.RUnlock()
	return snapshot
}

// IsFlying reports whether session is currently flying.
func (session *PlayerSession) IsFlying() bool {
	if session == nil {
		return false
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.flying || session.gameMode == GameModeSpectator
}

// CanFly reports whether session is allowed to fly in its current game mode.
func (session *PlayerSession) CanFly() bool {
	if session == nil {
		return false
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.gameMode == GameModeCreative || session.gameMode == GameModeSpectator
}

// SetFlying sets whether session is currently flying (clamped to true in Spectator
// and false in Survival/Adventure).
func (session *PlayerSession) SetFlying(flying bool) {
	if session == nil {
		return
	}
	session.mu.Lock()
	switch session.gameMode {
	case GameModeSpectator:
		session.flying = true
	case GameModeCreative:
		session.flying = flying
	default:
		session.flying = false
	}
	session.mu.Unlock()
	if flying {
		if st := getSurvivalState(session); st != nil {
			st.mu.Lock()
			st.fallDistance = 0
			st.mu.Unlock()
		}
	}
}

// Abilities returns the effective vanilla PlayerAbilities for session.
func (session *PlayerSession) Abilities() world.PlayerAbilities {
	if session == nil {
		return world.DefaultPlayerAbilities(GameModeSurvival)
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	ab := world.DefaultPlayerAbilities(session.gameMode)
	if session.gameMode == GameModeSpectator {
		ab.Flying = true
	} else if session.gameMode == GameModeCreative {
		ab.Flying = session.flying
	} else {
		ab.Flying = false
	}
	if session.flySpeed > 0 {
		ab.FlySpeed = session.flySpeed
	}
	if session.walkSpeed > 0 {
		ab.WalkSpeed = session.walkSpeed
	}
	return ab
}

// SetAbilities updates session's flying flag and fly/walk speeds.
func (session *PlayerSession) SetAbilities(ab world.PlayerAbilities) {
	if session == nil {
		return
	}
	session.mu.Lock()
	if session.gameMode == GameModeSpectator {
		session.flying = true
	} else if session.gameMode == GameModeCreative {
		session.flying = ab.Flying
	} else {
		session.flying = false
	}
	if ab.FlySpeed > 0 {
		session.flySpeed = ab.FlySpeed
	}
	if ab.WalkSpeed > 0 {
		session.walkSpeed = ab.WalkSpeed
	}
	session.mu.Unlock()
}

// CameraEntityID returns the entity ID the spectator player's camera is attached to
// (0 or session.EntityID means the player's own camera).
func (session *PlayerSession) CameraEntityID() int32 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	if session.cameraEntityID == 0 {
		return session.EntityID
	}
	return session.cameraEntityID
}

// SetCameraEntityID records the entity ID attached to session's spectator camera.
func (session *PlayerSession) SetCameraEntityID(entityID int32) {
	if session == nil {
		return
	}
	session.mu.Lock()
	if entityID == session.EntityID {
		session.cameraEntityID = 0
	} else {
		session.cameraEntityID = entityID
	}
	session.mu.Unlock()
}

// SetPlayerRecenterFunc binds a chunk-streamer recenter callback to session so
// server-initiated teleports recenter the player's chunk view immediately.
func (s *Server) SetPlayerRecenterFunc(session *PlayerSession, fn func(cx, cz int32)) {
	if session == nil {
		return
	}
	session.mu.Lock()
	session.recenterFn = fn
	session.mu.Unlock()
}

// PlayerByName looks up an active play-state session by username (case-insensitive).
func (s *Server) PlayerByName(name string) *PlayerSession {
	s.playersMu.RLock()
	defer s.playersMu.RUnlock()
	uuid, ok := s.playerNames[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return nil
	}
	return s.players[uuid]
}

// TeleportPlayer updates session's server-side coordinates, sends the
// clientbound player_position packet, and recenters the player's chunk view.
// PreviousGameMode returns the player's previous game mode, if set.
func (session *PlayerSession) PreviousGameMode() (uint8, bool) {
	if session == nil {
		return 0, false
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.prevGameMode, session.hasPrevGameMode
}

// NextTeleportID allocates and returns the next monotonically increasing
// teleport synchronization ID for PlayPlayerPosition.
func (session *PlayerSession) NextTeleportID() int32 {
	if session == nil {
		return 1
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.nextTeleportID <= 0 || session.nextTeleportID == math.MaxInt32 {
		session.nextTeleportID = 1
	} else {
		session.nextTeleportID++
	}
	return session.nextTeleportID
}

// AcknowledgeTeleport records a client-acknowledged teleport ID from PlayAcceptTeleport.
func (session *PlayerSession) AcknowledgeTeleport(id int32) {
	if session == nil {
		return
	}
	session.mu.Lock()
	session.ackedTeleportID = id
	session.mu.Unlock()
}

// LastAckedTeleportID returns the most recent teleport ID acknowledged by the client.
func (session *PlayerSession) LastAckedTeleportID() int32 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.ackedTeleportID
}

func (s *Server) TeleportPlayer(session *PlayerSession, x, y, z float64, yaw, pitch float32) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	session.mu.Lock()
	session.position = [3]float64{x, y, z}
	session.yaw = yaw
	session.pitch = pitch
	session.onGround = false
	recenter := session.recenterFn
	session.mu.Unlock()

	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	if recenter != nil {
		recenter(cx, cz)
	}
	if session.send == nil {
		return nil
	}
	centerW := protocol.NewWriter(8)
	centerW.VarInt(cx)
	centerW.VarInt(cz)
	_ = session.send(protocol.PlayChunkCacheCenter, centerW.Bytes())

	w := protocol.NewWriter(64)
	w.VarInt(session.NextTeleportID())
	w.Float64(x).Float64(y).Float64(z)
	w.Float64(0).Float64(0).Float64(0)
	w.Float32(yaw)
	w.Float32(pitch)
	w.Int32(0)
	return session.send(protocol.PlayPlayerPosition, w.Bytes())
}

// EncodePlayerAbilitiesPacket encodes ClientboundPlayerAbilitiesPacket (0x3b).
func EncodePlayerAbilitiesPacket(ab world.PlayerAbilities) []byte {
	var flags byte
	if ab.Invulnerable {
		flags |= 0x01
	}
	if ab.Flying {
		flags |= 0x02
	}
	if ab.MayFly {
		flags |= 0x04
	}
	if ab.Instabuild {
		flags |= 0x08
	}
	fs := ab.FlySpeed
	if fs <= 0 {
		fs = 0.05
	}
	ws := ab.WalkSpeed
	if ws <= 0 {
		ws = 0.1
	}
	w := protocol.NewWriter(9)
	w.Byte(flags)
	w.Float32(fs)
	w.Float32(ws)
	return w.Bytes()
}

// SendPlayerAbilities sends ClientboundPlayerAbilitiesPacket (0x3b) to session.
func (s *Server) SendPlayerAbilities(session *PlayerSession) error {
	if session == nil || session.send == nil {
		return nil
	}
	return session.send(protocol.PlayAbilities, EncodePlayerAbilitiesPacket(session.Abilities()))
}

// HandlePlayerAbilitiesPacket processes ServerboundPlayerAbilitiesPacket (0x26):
// Byte(flags) where bit 0x02 indicates whether the client is flying.
func (s *Server) HandlePlayerAbilitiesPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	flags, err := r.ReadByte()
	if err != nil {
		return err
	}
	wantFlying := (flags & 0x02) != 0
	if !session.CanFly() && wantFlying {
		session.SetFlying(false)
		return s.SendPlayerAbilities(session)
	}
	session.SetFlying(wantFlying)
	return nil
}

// EncodeSetCameraPacket encodes ClientboundSetCameraPacket (0x56): VarInt(cameraEntityID).
func EncodeSetCameraPacket(cameraEntityID int32) []byte {
	w := protocol.NewWriter(5)
	w.VarInt(cameraEntityID)
	return w.Bytes()
}

// SetSpectatorCamera attaches a Spectator player's camera to targetEntityID
// (or resets it to the player's own EntityID when targetEntityID == 0 or
// targetEntityID == session.EntityID) and sends PlaySetCamera (0x56).
func (s *Server) SetSpectatorCamera(session *PlayerSession, targetEntityID int32) bool {
	if s == nil || session == nil {
		return false
	}
	if targetEntityID == 0 || targetEntityID == session.EntityID {
		session.SetCameraEntityID(session.EntityID)
		if session.send != nil {
			_ = session.send(protocol.PlaySetCamera, EncodeSetCameraPacket(session.EntityID))
		}
		return true
	}
	session.mu.RLock()
	gm := session.gameMode
	session.mu.RUnlock()
	if gm != GameModeSpectator {
		return false
	}
	normDim := fastNormalizeDim(session.Dimension())

	var targetX, targetY, targetZ float64
	var targetYaw, targetPitch float32
	found := false

	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	n := len(s.players)
	var players []*PlayerSession
	if n > 0 {
		if n <= len(playerBuf) {
			players = playerBuf[:0]
		} else {
			players = make([]*PlayerSession, 0, n)
		}
		for _, p := range s.players {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()

	for _, p := range players {
		if p != nil && p.EntityID == targetEntityID {
			if fastNormalizeDim(p.Dimension()) == normDim {
				p.mu.RLock()
				targetX, targetY, targetZ = p.position[0], p.position[1], p.position[2]
				targetYaw, targetPitch = p.yaw, p.pitch
				p.mu.RUnlock()
				found = true
			}
			break
		}
	}
	if !found && s.entities != nil {
		if ent := s.entities.Get(targetEntityID); ent != nil && !ent.IsItem() && !ent.IsExperienceOrb() {
			if ent.EffectiveDimension() == normDim {
				targetX, targetY, targetZ = ent.X, ent.Y, ent.Z
				targetYaw, targetPitch = ent.Yaw, ent.Pitch
				found = true
			}
		}
	}
	if !found {
		return false
	}

	session.SetCameraEntityID(targetEntityID)
	_ = s.TeleportPlayer(session, targetX, targetY, targetZ, targetYaw, targetPitch)
	if session.send != nil {
		_ = session.send(protocol.PlaySetCamera, EncodeSetCameraPacket(targetEntityID))
	}
	return true
}

// TickSpectatorCamera synchronizes a Spectator player's position with their
// attached camera entity, or detaches the camera back to session.EntityID if
// the target entity is removed, dead, in another dimension, or the player is sneaking
// (matching ServerPlayer.tick in vanilla 26.1.2).
func (s *Server) TickSpectatorCamera(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	session.mu.RLock()
	gm := session.gameMode
	camID := session.cameraEntityID
	sx, sy, sz := session.position[0], session.position[1], session.position[2]
	session.mu.RUnlock()
	if gm != GameModeSpectator {
		return
	}
	if camID == 0 || camID == session.EntityID {
		return
	}
	if session.IsSneaking() {
		s.SetSpectatorCamera(session, session.EntityID)
		return
	}

	normDim := fastNormalizeDim(session.Dimension())
	var targetX, targetY, targetZ float64
	var targetYaw, targetPitch float32
	alive := false

	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	n := len(s.players)
	var players []*PlayerSession
	if n > 0 {
		if n <= len(playerBuf) {
			players = playerBuf[:0]
		} else {
			players = make([]*PlayerSession, 0, n)
		}
		for _, p := range s.players {
			if p != nil && p.joined.Load() {
				players = append(players, p)
			}
		}
	}
	s.playersMu.RUnlock()

	for _, p := range players {
		if p.EntityID == camID {
			if !p.IsDead() && fastNormalizeDim(p.Dimension()) == normDim {
				p.mu.RLock()
				targetX, targetY, targetZ = p.position[0], p.position[1], p.position[2]
				targetYaw, targetPitch = p.yaw, p.pitch
				p.mu.RUnlock()
				alive = true
			}
			break
		}
	}
	if !alive && s.entities != nil {
		if ent := s.entities.Get(camID); ent != nil && !ent.IsItem() && !ent.IsExperienceOrb() && ent.EffectiveDimension() == normDim {
			targetX, targetY, targetZ = ent.X, ent.Y, ent.Z
			targetYaw, targetPitch = ent.Yaw, ent.Pitch
			alive = true
		}
	}
	if !alive {
		s.SetSpectatorCamera(session, session.EntityID)
		return
	}
	if math.Abs(sx-targetX) > 1e-4 || math.Abs(sy-targetY) > 1e-4 || math.Abs(sz-targetZ) > 1e-4 {
		_ = s.TeleportPlayer(session, targetX, targetY, targetZ, targetYaw, targetPitch)
	}
}

// HandleTeleportToEntityPacket processes ServerboundTeleportToEntityPacket (0x3d):
// 16-byte target UUID (Spectator hotbar teleport menu).
func (s *Server) HandleTeleportToEntityPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	targetUUID, err := r.UUID()
	if err != nil {
		return err
	}
	session.mu.RLock()
	gm := session.gameMode
	session.mu.RUnlock()
	if gm != GameModeSpectator {
		return nil
	}
	normDim := fastNormalizeDim(session.Dimension())

	s.playersMu.RLock()
	target := s.players[targetUUID]
	s.playersMu.RUnlock()

	if target != nil {
		target.mu.RLock()
		tx, ty, tz := target.position[0], target.position[1], target.position[2]
		tyaw, tpitch := target.yaw, target.pitch
		target.mu.RUnlock()
		targetDim := fastNormalizeDim(target.Dimension())
		if targetDim != normDim {
			return s.ChangePlayerDimension(session, targetDim, tx, ty, tz, tyaw, tpitch)
		}
		return s.TeleportPlayer(session, tx, ty, tz, tyaw, tpitch)
	}
	if s.entities != nil {
		for _, ent := range s.entities.All() {
			if ent.UUID == targetUUID {
				targetDim := ent.EffectiveDimension()
				if targetDim != normDim {
					return s.ChangePlayerDimension(session, targetDim, ent.X, ent.Y, ent.Z, ent.Yaw, ent.Pitch)
				}
				return s.TeleportPlayer(session, ent.X, ent.Y, ent.Z, ent.Yaw, ent.Pitch)
			}
		}
	}
	return nil
}

// SetPlayerGameMode updates session's game mode and sends game_event +
// player_abilities to the target player.
func (s *Server) SetPlayerGameMode(session *PlayerSession, mode uint8) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	if mode > GameModeSpectator {
		return fmt.Errorf("server: invalid game mode %d", mode)
	}
	session.mu.Lock()
	prevMode := session.gameMode
	prevCam := session.cameraEntityID
	if prevMode != mode {
		session.hasPrevGameMode = true
		session.prevGameMode = prevMode
	}
	session.gameMode = mode
	switch mode {
	case GameModeSpectator:
		session.flying = true
	case GameModeCreative:
		// Keep current flying state when switching into Creative, or enable flying by default
		// when switching from Spectator.
		if prevMode == GameModeSpectator {
			session.flying = true
		}
	default:
		session.flying = false
	}
	if mode != GameModeSpectator {
		session.cameraEntityID = 0
	}
	session.mu.Unlock()

	if mode == GameModeSpectator {
		_ = s.CloseContainer(session, 0, true)
		s.DismountPlayerVehicle(session)
	} else if prevMode == GameModeSpectator && prevCam != 0 && prevCam != session.EntityID {
		if session.send != nil {
			_ = session.send(protocol.PlaySetCamera, EncodeSetCameraPacket(session.EntityID))
		}
	}
	s.BroadcastPlayerGameModeUpdate(session)

	if session.send == nil {
		return nil
	}
	ev := protocol.NewWriter(5)
	ev.Byte(protocol.GameEventChangeGameMode)
	ev.Float32(float32(mode))
	if err := session.send(protocol.PlayGameEvent, ev.Bytes()); err != nil {
		return err
	}

	ab := session.Abilities()
	if mode == GameModeCreative && prevMode != GameModeSpectator {
		// Preserve historical protocol expectation where /gamemode creative sends 0x0F.
		ab.Flying = true
	}
	return session.send(protocol.PlayAbilities, EncodePlayerAbilitiesPacket(ab))
}

// PlayerSnapshots returns consistent copies of all active play sessions.
func (s *Server) PlayerSnapshots() []PlayerSnapshot {
	if s == nil {
		return nil
	}
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return nil
	}
	var players []*PlayerSession
	if n <= len(playerBuf) {
		players = playerBuf[:0]
	} else {
		players = make([]*PlayerSession, 0, n)
	}
	for _, player := range s.players {
		if player != nil && player.joined.Load() {
			players = append(players, player)
		}
	}
	s.playersMu.RUnlock()

	if len(players) == 0 {
		return nil
	}
	snapshots := make([]PlayerSnapshot, 0, len(players))
	for _, player := range players {
		snapshots = append(snapshots, player.Snapshot())
	}
	return snapshots
}

// PlayerCount returns the number of tracked players.
func (s *Server) PlayerCount() int {
	if s == nil {
		return 0
	}
	s.playersMu.RLock()
	n := len(s.players)
	s.playersMu.RUnlock()
	return n
}

// Broadcast sends one already-encoded packet body to every active player. A
// failed recipient cannot make another player's gameplay handler fail.
func (s *Server) Broadcast(id int32, body []byte) {
	if s == nil {
		return
	}
	var senderBuf [32]PacketSender
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var senders []PacketSender
	if n <= len(senderBuf) {
		senders = senderBuf[:0]
	} else {
		senders = make([]PacketSender, 0, n)
	}
	for _, player := range s.players {
		if player != nil && player.joined.Load() && player.send != nil {
			senders = append(senders, player.send)
		}
	}
	s.playersMu.RUnlock()
	for _, send := range senders {
		_ = send(id, body)
	}
}

// BroadcastChunk sends a packet only to players whose chunk view contains the
// target chunk. It is used for block and light changes.
func (s *Server) BroadcastChunk(cx, cz int32, id int32, body []byte) {
	if s == nil {
		return
	}
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var players []*PlayerSession
	if n <= len(playerBuf) {
		players = playerBuf[:0]
	} else {
		players = make([]*PlayerSession, 0, n)
	}
	for _, player := range s.players {
		if player != nil && player.joined.Load() && player.send != nil {
			players = append(players, player)
		}
	}
	s.playersMu.RUnlock()

	for _, player := range players {
		player.mu.RLock()
		px, pz := player.position[0], player.position[2]
		viewDist := player.viewDist
		player.mu.RUnlock()
		pcx := int32(int64(math.Floor(px)) >> 4)
		pcz := int32(int64(math.Floor(pz)) >> 4)
		if chunkDistance(pcx, pcz, cx, cz) <= int32(viewDist) {
			_ = player.send(id, body)
		}
	}
}

func chunkDistance(ax, az, bx, bz int32) int32 {
	dx := ax - bx
	if dx < 0 {
		dx = -dx
	}
	dz := az - bz
	if dz < 0 {
		dz = -dz
	}
	if dz > dx {
		return dz
	}
	return dx
}

// NearestPlayer returns the position of the nearest player to (x, y, z).
// Returns false if no players are online.
func (s *Server) NearestPlayer(x, y, z float64) (pos [3]float64, ok bool) {
	if s == nil {
		return [3]float64{}, false
	}
	minDist := float64(-1)
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return [3]float64{}, false
	}
	var players []*PlayerSession
	if n <= len(playerBuf) {
		players = playerBuf[:0]
	} else {
		players = make([]*PlayerSession, 0, n)
	}
	for _, player := range s.players {
		if player != nil && player.joined.Load() {
			players = append(players, player)
		}
	}
	s.playersMu.RUnlock()
	for _, player := range players {
		player.mu.RLock()
		p := player.position
		player.mu.RUnlock()
		dist := (p[0]-x)*(p[0]-x) + (p[1]-y)*(p[1]-y) + (p[2]-z)*(p[2]-z)
		if minDist < 0 || dist < minDist {
			minDist = dist
			pos = p
			ok = true
		}
	}
	return
}
