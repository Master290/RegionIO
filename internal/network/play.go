// Play phase lifecycle: join sequence, initial client state packets,
// keep-alive monitoring, respawn/stats client commands, and the 20 TPS
// server tick loop.
package network

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// handlerReconfigState tracks server-initiated Play -> Configuration -> Play
// reconfiguration state and per-handler step distance without modifying handler.go.
type handlerReconfigState struct {
	mu            sync.Mutex
	pending       atomic.Bool // PlayStartConfiguration sent, awaiting PlayConfigurationAcknowledged
	reconfiguring atomic.Bool // true from BeginReconfiguration until beginPlay re-entry completes
	stepDist      float64
}

var (
	handlerReconfigStates sync.Map // map[*handler]*handlerReconfigState
	activePlayHandlersMu  sync.RWMutex
	activePlayHandlers    = make(map[*server.Server]map[*handler]struct{})
)

func (h *handler) peekReconfigState() *handlerReconfigState {
	if h == nil {
		return nil
	}
	if v, ok := handlerReconfigStates.Load(h); ok {
		return v.(*handlerReconfigState)
	}
	return nil
}

func (h *handler) getReconfigState() *handlerReconfigState {
	if h == nil {
		return nil
	}
	if v, ok := handlerReconfigStates.Load(h); ok {
		return v.(*handlerReconfigState)
	}
	actual, _ := handlerReconfigStates.LoadOrStore(h, &handlerReconfigState{})
	return actual.(*handlerReconfigState)
}

func (h *handler) isReconfiguring() bool {
	st := h.peekReconfigState()
	return st != nil && st.reconfiguring.Load()
}

// IsReconfigurationPending reports whether PlayStartConfiguration (0x76) has
// been sent to this connection and PlayConfigurationAcknowledged (0x10) has not
// yet been received.
func (h *handler) IsReconfigurationPending() bool {
	st := h.peekReconfigState()
	return st != nil && st.pending.Load()
}

func (h *handler) registerActivePlayHandler() {
	if h == nil || h.srv == nil {
		return
	}
	activePlayHandlersMu.Lock()
	m := activePlayHandlers[h.srv]
	if m == nil {
		m = make(map[*handler]struct{})
		activePlayHandlers[h.srv] = m
	}
	m[h] = struct{}{}
	activePlayHandlersMu.Unlock()
}

func (h *handler) cleanupReconfigAndRegistry() {
	if h == nil {
		return
	}
	handlerReconfigStates.Delete(h)
	if h.session != nil {
		ClearPlayerHorizontalCollision(h.session)
	}
	if h.srv == nil {
		return
	}
	activePlayHandlersMu.Lock()
	if m := activePlayHandlers[h.srv]; m != nil {
		delete(m, h)
		if len(m) == 0 {
			delete(activePlayHandlers, h.srv)
		}
	}
	activePlayHandlersMu.Unlock()
}

// BeginReconfiguration initiates a Vanilla MC 26.1.2 Play -> Configuration
// transition by pausing outbound Play senders, flushing queued Play packets,
// and sending ClientboundStartConfigurationPacket (0x76).
func (h *handler) BeginReconfiguration() error {
	if h == nil || h.conn == nil {
		return errors.New("network: nil handler or connection")
	}
	if h.conn.State() != protocol.StatePlay {
		return errors.New("network: reconfiguration requires play state")
	}
	st := h.getReconfigState()
	st.mu.Lock()
	if st.pending.Load() || st.reconfiguring.Load() {
		st.mu.Unlock()
		return nil
	}
	st.reconfiguring.Store(true)
	st.pending.Store(true)
	st.mu.Unlock()

	if h.session != nil {
		h.session.SetJoined(false)
	}
	if h.streamer != nil {
		h.streamer.prepareDimensionSwitch()
	}
	h.entitySyncMu.Lock()
	clear(h.knownPlayers)
	clear(h.knownEntities)
	h.entitySyncMu.Unlock()

	h.keepAliveMu.Lock()
	h.keepAlivePending = false
	h.keepAliveMu.Unlock()

	_ = h.conn.Flush()
	if err := h.conn.Send(protocol.PlayStartConfiguration, nil); err != nil {
		st.pending.Store(false)
		st.reconfiguring.Store(false)
		if h.session != nil {
			h.session.SetJoined(true)
		}
		return err
	}
	return nil
}

// handleConfigurationAcknowledged processes ServerboundConfigurationAcknowledgedPacket
// (0x10), transitioning the connection from Play into Configuration and
// re-running the vanilla Configuration handshake.
func (h *handler) handleConfigurationAcknowledged() error {
	st := h.peekReconfigState()
	if st == nil || !st.pending.Load() {
		return errors.New("network: unexpected configuration_acknowledged packet")
	}
	st.mu.Lock()
	st.pending.Store(false)
	st.reconfiguring.Store(true)
	st.mu.Unlock()

	if h.session != nil {
		h.session.SetJoined(false)
	}
	if h.streamer != nil {
		h.streamer.prepareDimensionSwitch()
	}
	h.configStep = configStepNone
	h.conn.SetState(protocol.StateConfiguration)
	if h.log != nil {
		h.log.Info("re-entered configuration phase", "name", h.conn.Profile.Name)
	}
	return h.beginConfiguration()
}

// ReconfigureServerPlayers triggers Play -> Configuration reconfiguration for
// every active Play-phase connection on srv and returns the number of
// connections transitioned.
func ReconfigureServerPlayers(srv *server.Server) int {
	if srv == nil {
		return 0
	}
	activePlayHandlersMu.RLock()
	m := activePlayHandlers[srv]
	handlers := make([]*handler, 0, len(m))
	for h := range m {
		handlers = append(handlers, h)
	}
	activePlayHandlersMu.RUnlock()

	triggered := 0
	for _, h := range handlers {
		if h != nil && h.conn != nil && h.conn.State() == protocol.StatePlay && !h.isReconfiguring() {
			if err := h.BeginReconfiguration(); err == nil {
				triggered++
			}
		}
	}
	return triggered
}

func (h *handler) reconfigAwareEntitySyncLoop() {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			if h.isReconfiguring() {
				continue
			}
			if err := h.syncVisibleEntities(); err != nil {
				return
			}
		}
	}
}

// Spawn column. The feet-level Y is resolved from the generated surface when
// the player enters the play phase.
const (
	spawnX      = 8.5
	spawnZ      = 8.5
	maxPlayerXZ = 30_000_000.0
	maxPlayerY  = 20_000_000.0
)

// beginPlay sends the join sequence once the client enters the Play phase and
// hands chunk streaming off to the background streamer. When called after a
// server-initiated Play -> Configuration -> Play reconfiguration, it reuses the
// existing PlayerSession (preserving EntityID, position, inventory, health,
// effects, and XP) without duplicating sessions or background goroutines.
func (h *handler) beginPlay() error {
	RegisterCommandBlockDispatcher(h.srv)
	wx, wy, wz, wyaw := h.srv.WorldSpawn()

	isReconfig := h.session != nil
	var session *server.PlayerSession
	if isReconfig {
		session = h.session
		for k, v := range h.cookies {
			h.srv.SetPlayerCookie(session, k, v)
		}
		if h.hasPackStatus {
			h.srv.HandlePlayerResourcePackResponse(session, h.lastPackID, h.lastPackAction)
		}
		h.syncHotbarFromSession()
		h.heldSlot = session.SelectedSlot()
	} else {
		var err error
		session, err = h.srv.RegisterPlayerPending(h.conn.Profile, h.conn.Enqueue)
		if err != nil {
			_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.FormatDisconnectReason(err, "")))
			return err
		}
		h.session = session
		for k, v := range h.cookies {
			h.srv.SetPlayerCookie(session, k, v)
		}
		if h.hasPackStatus {
			h.srv.HandlePlayerResourcePackResponse(session, h.lastPackID, h.lastPackAction)
		}
		for i := range h.hotbar {
			h.hotbar[i] = -1 // empty
		}

		if session.LoadedFromDisk() {
			snap := session.Snapshot()
			if snap.HasSpawn {
				h.spawnY = float64(snap.SpawnY)
			} else {
				h.spawnY = float64(wy)
			}
			h.heldSlot = snap.SelectedSlot
			for i := 0; i < world.HotbarSlotCount; i++ {
				st := snap.Inventory[world.HotbarContainerOffset+i]
				if st.IsEmpty() {
					st = snap.Inventory[i]
				}
				if !st.IsEmpty() {
					h.hotbar[i] = st.ResolvedItemID()
				}
			}
		} else {
			h.spawnY = float64(wy)
			h.srv.SetPlayerTransform(session, float64(wx)+0.5, h.spawnY, float64(wz)+0.5, wyaw, 0, true)
		}
	}

	h.srv.SetPlayerViewDistance(session, h.visibilityRadius())
	if h.hasClientInfo {
		h.srv.SetPlayerClientInformation(session, h.clientInfo, false)
		h.hasClientInfo = false
	}
	snap := session.Snapshot()
	startCX := int32(int64(math.Floor(snap.X)) >> 4)
	startCZ := int32(int64(math.Floor(snap.Z)) >> 4)

	if err := h.sendPlayLogin(); err != nil {
		return err
	}
	h.srv.SendDifficultyToPlayer(session)
	_ = h.conn.Send(protocol.PlayServerData, server.EncodeServerDataPacket(h.srv.Config().MOTD, h.srv.FaviconBytes()))
	if h.srv.ReducedDebugInfo() {
		_ = h.conn.Send(protocol.PlayEntityEvent, server.EncodeEntityEventPacket(session.EntityID, server.EntityEventReducedDebugInfo))
	}
	// "Start waiting for level chunks": tells the client to show the loading
	// screen until chunks arrive.
	if err := h.sendGameEvent(protocol.GameEventStartWaitingChunks, 0); err != nil {
		return err
	}
	if err := h.sendPlayerPosition(session.NextTeleportID()); err != nil {
		return err
	}
	if err := h.sendChunkCacheCenter(startCX, startCZ); err != nil {
		return err
	}
	_ = h.conn.Send(protocol.PlayChunkCacheRadius, server.EncodeSetChunkCacheRadiusPacket(int32(h.visibilityRadius())))
	simDist := int32(h.visibilityRadius())
	if h.srv != nil {
		if sd := int32(h.srv.SimulationDistance()); sd > 0 {
			simDist = sd
		}
	}
	_ = h.conn.Send(protocol.PlaySetSimulationDistance, server.EncodeSetSimulationDistancePacket(simDist))
	if cInfo := h.srv.PlayerClientInformation(session); cInfo.MainHand != server.PlayerMainHandRight || cInfo.ModelCustomisation != server.DefaultPlayerSkinParts {
		_ = h.conn.Send(protocol.PlaySetEntityData, server.EncodePlayerAvatarEntityDataPacket(session.EntityID, cInfo.MainHand, cInfo.ModelCustomisation))
	}
	if err := h.sendDefaultSpawnPosition(); err != nil {
		return err
	}
	if err := h.sendPlayerAbilities(); err != nil {
		return err
	}
	if err := h.sendSetHeldSlot(snap.SelectedSlot); err != nil {
		return err
	}
	if err := h.srv.SendInitialRecipeBook(h.session); err != nil {
		return err
	}
	if err := h.sendContainerSetContent(); err != nil {
		return err
	}
	if err := h.sendSetHealth(snap.Health, snap.FoodLevel, snap.FoodSaturation); err != nil {
		return err
	}
	if err := h.srv.SendPlayerExperience(session); err != nil {
		return err
	}
	if err := h.srv.SendPlayerActiveEffects(h.session); err != nil {
		return err
	}
	if !isReconfig {
		_ = h.srv.LoadPlayerAdvancementsFile(h.session)
		_ = h.srv.LoadPlayerStatsFile(h.session)
	}
	if err := h.srv.SendInitialAdvancements(h.session); err != nil {
		return err
	}
	if tab := h.session.SelectedAdvancementTab(); tab != "" {
		if err := h.conn.Send(server.PlaySelectAdvancementsTab, server.EncodeSelectAdvancementsTabPacket(tab)); err != nil {
			return err
		}
	}
	if !isReconfig {
		h.srv.TriggerInventoryChanged(h.session)
		h.srv.UnlockRecipesForInventory(h.session)
	}
	if err := h.sendCommands(); err != nil {
		return err
	}
	// The client's sky stays where it started until it is told the time.
	if err := h.conn.Send(protocol.PlaySetTime, h.srv.SetTimePacket()); err != nil {
		return err
	}
	if err := h.sendInitialWeatherAndRules(); err != nil {
		return err
	}
	if err := h.sendTickingState(); err != nil {
		return err
	}
	if err := h.srv.SendPlayerAttributes(session); err != nil {
		return err
	}
	h.srv.SendWorldBorderToPlayer(session)
	session.SetJoined(true)
	if !isReconfig {
		h.srv.BroadcastPlayerInfoAdd(session)
	}
	_ = h.srv.SendFullTabListToPlayer(session)
	_ = h.srv.SendFullScoreboardToPlayer(session)
	h.srv.SyncPlayerStateObjectives(session)
	h.srv.SendBossBarsOnPlayerJoin(session)
	if !isReconfig {
		h.srv.BroadcastJoinMessage(session)
	}
	_ = h.conn.Flush()

	if isReconfig {
		if st := h.peekReconfigState(); st != nil {
			st.pending.Store(false)
			st.reconfiguring.Store(false)
		}
		if h.streamer != nil {
			h.streamer.switchDimension(h.srv.PlayerChunks(session), startCX, startCZ)
		}
		return nil
	}

	h.registerActivePlayHandler()
	if h.ctx != nil {
		context.AfterFunc(h.ctx, h.cleanupReconfigAndRegistry)
	}

	// Launch the background chunk streamer. It owns generation + sending so the
	// read loop stays free; requestRecenter is a non-blocking push.
	playerCache := h.srv.PlayerChunks(session)
	h.streamer = newStreamer(playerCache, h.conn, h.log, h.visibilityRadius())
	h.streamer.centerX, h.streamer.centerZ, h.streamer.hasCenter = startCX, startCZ, true
	h.streamer.onChunkSent = func(cx, cz int32) {
		if h.srv != nil && h.session != nil {
			dim := h.session.Dimension()
			var chunk *world.Chunk
			if cache := h.srv.DimensionChunks(dim); cache != nil {
				chunk = cache.LoadedChunk(cx, cz)
			}
			h.srv.HydrateLoadedChunk(dim, cx, cz, chunk)
			h.srv.SendChunkBlockEntityPackets(h.session, dim, cx, cz)
			h.srv.SendChunkEndGatewayBlockEntitiesToSession(h.session, dim, cx, cz)
		}
	}
	h.srv.SetPlayerRecenterFunc(session, h.streamer.requestRecenter)
	h.srv.SetPlayerDimensionPrepareFunc(session, h.streamer.prepareDimensionSwitch)
	h.srv.SetPlayerDimensionSwitchFunc(session, h.streamer.switchDimension)
	h.srv.SetPlayerEntitySyncFunc(session, func() {
		if h.isReconfiguring() {
			return
		}
		_ = h.syncVisibleEntities()
	})
	go h.streamer.run(h.ctx)
	h.streamer.requestRecenter(startCX, startCZ)
	go h.keepAliveLoop()
	go h.reconfigAwareEntitySyncLoop()
	h.startServerTickLoop()
	return nil
}

func (h *handler) sendChunkCacheCenter(cx, cz int32) error {
	w := protocol.NewWriter(8)
	w.VarInt(cx)
	w.VarInt(cz)
	return h.conn.SendWriter(protocol.PlayChunkCacheCenter, w)
}

func (h *handler) sendDefaultSpawnPosition() error {
	// 26.1.2 wraps the spawn in LevelData.RespawnData: GlobalPos followed by
	// yaw and pitch. GlobalPos starts with the dimension resource key.
	dim := "minecraft:overworld"
	sx, sy, sz := 8, int(math.Floor(h.spawnY)), 8
	yaw, pitch := float32(0.0), float32(0.0)
	if h.srv != nil {
		wx, wy, wz, wyaw := h.srv.WorldSpawn()
		sx, sy, sz = wx, wy, wz
		yaw = wyaw
	}
	if h.session != nil {
		snap := h.session.Snapshot()
		if snap.HasSpawn {
			if snap.SpawnDimension != "" {
				dim = snap.SpawnDimension
			}
			sx, sy, sz = int(snap.SpawnX), int(snap.SpawnY), int(snap.SpawnZ)
			yaw, pitch = snap.SpawnYaw, snap.SpawnPitch
		}
	}
	w := protocol.NewWriter(40)
	w.String(dim)
	w.Position(sx, sy, sz)
	w.Float32(yaw)
	w.Float32(pitch)
	return h.conn.SendWriter(protocol.PlayDefaultSpawnPos, w)
}

func (h *handler) sendInitialWeatherAndRules() error {
	if h.srv == nil {
		return nil
	}
	if h.srv.IsRaining() {
		if err := h.conn.Send(protocol.PlayGameEvent, server.EncodeWeatherGameEvent(server.GameEventBeginRaining, 0)); err != nil {
			return err
		}
		if err := h.conn.Send(protocol.PlayGameEvent, server.EncodeWeatherGameEvent(server.GameEventRainLevelChange, 1.0)); err != nil {
			return err
		}
	}
	if h.srv.IsThundering() {
		if err := h.conn.Send(protocol.PlayGameEvent, server.EncodeWeatherGameEvent(server.GameEventThunderLevelChange, 1.0)); err != nil {
			return err
		}
	}
	respawnScreenVal := float32(0.0)
	if h.srv.DoImmediateRespawn() {
		respawnScreenVal = 1.0
	}
	if err := h.sendGameEvent(protocol.GameEventEnableRespawnScreen, respawnScreenVal); err != nil {
		return err
	}
	limitedCraftingVal := float32(0.0)
	if h.srv.DoLimitedCrafting() {
		limitedCraftingVal = 1.0
	}
	if err := h.sendGameEvent(protocol.GameEventLimitedCrafting, limitedCraftingVal); err != nil {
		return err
	}
	ruleNames := server.AllGameRuleNames()
	ruleValues := make(map[string]string, len(ruleNames))
	for _, name := range ruleNames {
		if canon, val, ok := h.srv.GameRuleString(name); ok {
			ruleValues[server.GameRuleRegistryKey(canon)] = val
		}
	}
	if len(ruleValues) > 0 {
		if err := h.conn.Send(protocol.PlayGameRuleValues, server.EncodeGameRuleValuesPacket(ruleValues)); err != nil {
			return err
		}
	}
	return nil
}

func (h *handler) sendTickingState() error {
	rate, frozen := float32(20.0), false
	if h.srv != nil {
		r, f, _, _ := h.srv.TickState()
		if r > 0 {
			rate = r
		}
		frozen = f
	}
	w := protocol.NewWriter(5)
	w.Float32(rate)
	w.Bool(frozen)
	return h.conn.SendWriter(protocol.PlayTickingState, w)
}

func (h *handler) sendPlayerAbilities() error {
	if h.session != nil {
		ab := h.session.Abilities()
		return h.conn.Send(protocol.PlayAbilities, server.EncodePlayerAbilitiesPacket(ab))
	}
	ab := world.DefaultPlayerAbilities(server.GameModeCreative)
	return h.conn.Send(protocol.PlayAbilities, server.EncodePlayerAbilitiesPacket(ab))
}

func (h *handler) sendSetHeldSlot(slot int32) error {
	if slot < 0 || slot >= world.HotbarSlotCount {
		slot = 0
	}
	w := protocol.NewWriter(4)
	w.VarInt(slot)
	return h.conn.SendWriter(protocol.PlaySetHeldSlot, w)
}

func (h *handler) sendSetHealth(health float32, food int32, saturation float32) error {
	if health <= 0 {
		if h.session != nil && h.session.IsDead() {
			health = 0
		} else {
			health = world.DefaultPlayerHealth
		}
	}
	w := protocol.NewWriter(16)
	w.Float32(health)
	w.VarInt(food)
	w.Float32(saturation)
	return h.conn.SendWriter(protocol.PlaySetHealth, w)
}

func (h *handler) sendContainerSetContent() error {
	var inv [world.PlayerInventorySlots]world.ItemStack
	stateID := int32(1)
	if h.session != nil {
		inv = h.session.Inventory()
		stateID = h.session.NextContainerStateID()
	}
	w := protocol.NewWriter(256)
	w.VarInt(0) // containerId 0 = player inventory
	w.VarInt(stateID)
	w.VarInt(world.PlayerInventorySlots)
	for i := 0; i < world.PlayerInventorySlots; i++ {
		if h.srv != nil && h.session != nil {
			h.srv.WritePlayerInventorySlot(w, h.session, i)
		} else {
			writeItemStack(w, inv[i])
		}
	}
	writeItemStack(w, world.ItemStack{}) // carried item
	if err := h.conn.SendWriter(protocol.PlayContainerSetContent, w); err != nil {
		return err
	}
	if h.srv != nil && h.session != nil {
		h.srv.InitPlayerInventoryRemoteState(h.session)
	}
	return nil
}

func (h *handler) sendContainerSetSlot(slot int, stack world.ItemStack) error {
	stateID := int32(1)
	if h.session != nil {
		stateID = h.session.NextContainerStateID()
	}
	w := protocol.NewWriter(32)
	w.VarInt(0) // containerId 0 = player inventory
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	if h.srv != nil && h.session != nil && !stack.IsEmpty() {
		h.srv.WritePlayerInventorySlot(w, h.session, slot)
	} else {
		writeItemStack(w, stack)
	}
	return h.conn.SendWriter(protocol.PlayContainerSetSlot, w)
}

func writeItemStack(w *protocol.Writer, stack world.ItemStack) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(0) // added data components
	w.VarInt(0) // removed data components
}

func (h *handler) visibilityRadius() int {
	distance := h.viewDistance
	if distance < 2 {
		distance = defaultViewRadius
	}
	if max := h.srv.Config().MaxViewDistance; distance > max {
		distance = max
	}
	return distance
}

// sendPlayLogin writes the clientbound play "login" packet. Field layout was
// confirmed against the 26.1.2 vanilla server capture.
func (h *handler) sendPlayLogin() error {
	if h.srv != nil {
		return h.conn.Send(protocol.PlayLogin, h.srv.EncodePlayerLoginPacket(h.session, int32(h.visibilityRadius())))
	}
	entityID := int32(1)
	gameMode := byte(server.GameModeCreative)
	dim := world.DimensionOverworld
	if h.session != nil {
		snap := h.session.Snapshot()
		entityID = h.session.EntityID
		gameMode = snap.GameMode
		dim = world.NormalizeDimension(snap.Dimension)
	}
	payload := server.EncodePlayLoginPacket(
		entityID,
		gameMode,
		dim,
		20,
		int32(h.visibilityRadius()),
		0,
	)
	return h.conn.Send(protocol.PlayLogin, payload)
}

// sendGameEvent writes a game_event packet (event id + float value).
func (h *handler) sendGameEvent(event byte, value float32) error {
	w := protocol.NewWriter(5)
	w.Byte(event)
	w.Float32(value)
	return h.conn.SendWriter(protocol.PlayGameEvent, w)
}

// sendPlayerPosition teleports the player to their current/spawn position.
// The client must echo the teleport ID back via accept_teleportation.
func (h *handler) sendPlayerPosition(teleportID int32) error {
	if teleportID <= 0 {
		if h.session != nil {
			teleportID = h.session.NextTeleportID()
		} else {
			teleportID = 1
		}
	}
	x, y, z := spawnX, h.spawnY, spawnZ
	yaw, pitch := float32(0), float32(0)
	if h.session != nil {
		snap := h.session.Snapshot()
		x, y, z = snap.X, snap.Y, snap.Z
		yaw, pitch = snap.Yaw, snap.Pitch
	}
	w := protocol.NewWriter(64)
	w.VarInt(teleportID)
	w.Float64(x).Float64(y).Float64(z) // position
	w.Float64(0).Float64(0).Float64(0) // velocity
	w.Float32(yaw)                     // yaw
	w.Float32(pitch)                   // pitch
	w.Int32(0)                         // relative flags
	return h.conn.SendWriter(protocol.PlayPlayerPosition, w)
}

// keepAliveLoop sends a keep-alive every 15 seconds. It exits as soon as a send
// fails, which happens when the connection closes.
func (h *handler) keepAliveLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	defer func() {
		h.cleanupReconfigAndRegistry()
		if h.srv != nil && h.session != nil {
			h.srv.DespawnPlayerFishingBobber(h.session)
			h.srv.WakePlayerFromBed(h.session)
			h.srv.DismountPlayerVehicle(h.session)
			h.srv.CloseLecternIfOpen(h.session)
			_ = h.srv.CloseLoomContainer(h.session, 0, false)
			_ = h.srv.CloseStonecutterContainer(h.session, 0, false)
			_ = h.srv.CloseSmithingContainer(h.session, 0, false)
			_ = h.srv.CloseCartographyContainer(h.session, 0, false)
			_ = h.srv.CloseMerchantContainer(h.session, 0, false)
			h.srv.OnPlayerQuitBossBars(h.session)
			h.srv.BroadcastPlayerInfoRemove(h.session.Profile.UUID)
			h.srv.BroadcastLeaveMessage(h.session)
		}
	}()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			if h.isReconfiguring() {
				continue
			}
			h.keepAliveMu.Lock()
			if h.keepAlivePending {
				timedOut := time.Since(h.keepAliveSent) >= 30*time.Second
				h.keepAliveMu.Unlock()
				if timedOut {
					_ = h.conn.Close()
					return
				}
				continue
			}
			id := time.Now().UnixMilli()
			h.keepAlivePending = true
			h.keepAliveID = id
			h.keepAliveSent = time.Now()
			h.keepAliveMu.Unlock()
			w := protocol.NewWriter(8)
			w.Int64(id)
			if err := h.conn.SendWriter(protocol.PlayKeepAliveCB, w); err != nil {
				return
			}
		}
	}
}

var (
	activeServerTickLoops sync.Map // map[*server.Server]chan struct{}
	serverTickMu          sync.Mutex
	serverTickControllers = make(map[*server.Server]*serverTickController)
)

type serverTickController struct {
	refs     int
	stopCh   chan struct{} // closed when refs reaches 0 or server stops
	loopDone chan struct{} // closed when runServerTickLoop exits
	stopped  bool
}

// startServerTickLoop ensures a single 20 TPS server tick loop is running for
// h.srv and stays alive as long as at least one play connection on h.srv is
// active (and h.srv.StopCh() has not closed), independent of whether the first
// joining player disconnects.
func (h *handler) startServerTickLoop() {
	if h == nil || h.srv == nil {
		return
	}
	if h.ctx != nil && h.ctx.Err() != nil {
		return
	}
	srv := h.srv
	select {
	case <-srv.StopCh():
		return
	default:
	}

	ctrl := acquireServerTickController(srv)
	h.tickLoopCtrl = ctrl
	if h.ctx != nil {
		h.tickLoopStopAfter = context.AfterFunc(h.ctx, func() {
			h.stopTickLoopOnce.Do(func() {
				releaseServerTickController(srv, ctrl)
			})
		})
	}
}

func (h *handler) releaseServerTickLoop() {
	if h == nil || h.srv == nil {
		return
	}
	ctrl := h.tickLoopCtrl
	if ctrl == nil {
		return
	}
	if h.tickLoopStopAfter != nil {
		h.tickLoopStopAfter()
	}
	h.stopTickLoopOnce.Do(func() {
		releaseServerTickController(h.srv, ctrl)
	})
}

func acquireServerTickController(srv *server.Server) *serverTickController {
	serverTickMu.Lock()
	if ctrl := serverTickControllers[srv]; ctrl != nil {
		ctrl.refs++
		serverTickMu.Unlock()
		return ctrl
	}
	var prevDone chan struct{}
	if v, ok := activeServerTickLoops.Load(srv); ok {
		if ch, ok := v.(chan struct{}); ok {
			prevDone = ch
		}
	}
	ctrl := &serverTickController{
		refs:     1,
		stopCh:   make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	serverTickControllers[srv] = ctrl
	activeServerTickLoops.Store(srv, ctrl.loopDone)
	serverTickMu.Unlock()

	go runServerTickLoop(srv, ctrl, prevDone)
	return ctrl
}

func releaseServerTickController(srv *server.Server, ctrl *serverTickController) {
	serverTickMu.Lock()
	if ctrl.refs > 0 {
		ctrl.refs--
	}
	if ctrl.refs == 0 && !ctrl.stopped {
		ctrl.stopped = true
		close(ctrl.stopCh)
		if serverTickControllers[srv] == ctrl {
			delete(serverTickControllers, srv)
		}
	}
	serverTickMu.Unlock()
}

// runServerTickLoop drives the 20 TPS world-block, container, world-border,
// jukebox, random-block, and fallback entity/effect ticks for srv while at
// least one play connection is active (and until srv.StopCh() closes).
func runServerTickLoop(srv *server.Server, ctrl *serverTickController, prevDone chan struct{}) {
	defer func() {
		serverTickMu.Lock()
		if !ctrl.stopped {
			ctrl.stopped = true
			close(ctrl.stopCh)
		}
		if serverTickControllers[srv] == ctrl {
			delete(serverTickControllers, srv)
		}
		activeServerTickLoops.CompareAndDelete(srv, ctrl.loopDone)
		serverTickMu.Unlock()
		close(ctrl.loopDone)
	}()

	srvStopCh := srv.StopCh()
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-ctrl.stopCh:
			return
		case <-srvStopCh:
			return
		}
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	var fallbackTick uint64
	for {
		select {
		case <-ctrl.stopCh:
			return
		case <-srvStopCh:
			return
		case <-ticker.C:
			select {
			case <-ctrl.stopCh:
				return
			case <-srvStopCh:
				return
			default:
			}
			fallbackTick++
			if srv.Difficulty() == server.DifficultyPeaceful {
				srv.DespawnHostileMobs()
			}
			srv.TickHoppers()
			srv.TickCrafters()
			srv.TickCampfires()
			srv.TickAllPlayersCampfireContactDamage()
			srv.TickFire()
			srv.TickWorldBorder()
			srv.TickJukeboxes()
			srv.TickBeacons()
			srv.TickConduits()
			srv.TickAllSculk()
			srv.TickCauldrons(nil)
			srv.TickVehicles()
			srv.TickPortals()
			srv.TickPrimedTNT()
			srv.TickDispenserProjectiles()
			srv.TickRangedWeaponsAndProjectiles()
			srv.TickAllPlayerStats()
			srv.TickAllPlayerDeaths()
			srv.TickAllBlockUpdates()
			// TickRandomBlocks ticks all active dimensions (Overworld, Nether, End)
			// and broadcasts each dimension's block and light updates to its own
			// players via ApplyBlockUpdateResult.
			_ = srv.TickRandomBlocks()
			if !srv.IsSpawningActive() {
				// StartSpawning is not running its 20 TPS entityTickLoop;
				// tick player hunger/eating/regen/effects/elytra, lingering clouds,
				// brewing stands, maps, block breaking, raids, XP orbs,
				// trial spawners/vaults, bells, brushables, lecterns, mob spawners,
				// chunk tickets, dried ghasts, wandering trader, and boss/entity loops here.
				srv.TickAllPlayersHunger()
				srv.TickElytraPlayers()
				srv.TickLingeringClouds()
				srv.TickBrewingStands()
				srv.TickMaps()
				srv.TickAllPlayersBlockBreaking()
				srv.TickVillagers()
				srv.TickRaids()
				srv.TickIllagersWitchesRavagersAndVexes(nil)
				srv.TickWithers(nil)
				srv.TickEnderDragons(nil)
				srv.TickWardens(nil)
				srv.TickFishingBobbers(nil)
				srv.TickExperienceOrbs()
				srv.TickTrialSpawnersAndVaults()
				srv.TickFireworkRockets()
				srv.TickBells("")
				srv.TickBrushableBlocks()
				srv.TickLecterns()
				srv.TickAllMobSpawners(nil)
				srv.TickChunkTickets()
				srv.TickDriedGhasts()
				srv.TickMobsInCauldrons()
				srv.StepWanderingTraderSpawner2612(nil, 1)
				if fallbackTick%20 == 0 {
					srv.TickAllPlayerLodestoneCompasses()
				}
			}
		}
	}
}

func (h *handler) handleClientCommand(pkt protocol.Packet) error {
	action, err := pkt.Body().VarInt()
	if err != nil {
		return err
	}
	if h.srv != nil && h.session != nil {
		switch action {
		case server.ClientCommandPerformRespawn:
			if !h.session.IsDead() &&
				h.session.Dimension() != world.DimensionEnd &&
				!h.srv.HasPendingEndCreditsExit(h.session) {
				return nil
			}
			if err := h.srv.RespawnPlayer(h.session); err != nil {
				return err
			}
			h.syncHotbarFromSession()
			return nil
		case server.ClientCommandRequestStats:
			return h.srv.HandleRequestStats(h.session)
		}
	}
	return nil
}

func (h *handler) handleKeepAlive(pkt protocol.Packet) error {
	id, err := pkt.Body().Int64()
	if err != nil {
		return err
	}
	h.keepAliveMu.Lock()
	valid := h.keepAlivePending && id == h.keepAliveID
	sentAt := h.keepAliveSent
	if valid {
		h.keepAlivePending = false
	}
	h.keepAliveMu.Unlock()
	if !valid {
		return errors.New("unexpected keep-alive response")
	}
	if h.srv != nil && h.session != nil && !sentAt.IsZero() {
		h.srv.SetPlayerLatency(h.session, int32(time.Since(sentAt).Milliseconds()))
	}
	h.log.Debug("keep-alive ack", "id", id)
	return nil
}
