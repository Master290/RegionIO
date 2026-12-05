package server

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Clientbound Play debug overlay packet IDs in Minecraft 26.1.2 (protocol 775),
// matching vanilla net.minecraft.network.protocol.game.GamePacketTypes.
const (
	PlayDebugBlockValueCB  int32 = 0x1a
	PlayDebugChunkValueCB  int32 = 0x1b
	PlayDebugEntityValueCB int32 = 0x1c
	PlayDebugEventCB       int32 = 0x1d
	PlayDebugSampleCB      int32 = 0x1e
)

// BuiltInRegistries.BLOCK_ENTITY_TYPE IDs for GameTest blocks in 26.1.2 (protocol 775).
const (
	BlockEntityTypeTestBlock         int32 = 46
	BlockEntityTypeTestInstanceBlock int32 = 47
)

// TestBlockMode constants matching minecraft:test_block[mode=...] and
// net.minecraft.world.level.block.state.properties.TestBlockMode ordinals 0..3.
const (
	TestBlockModeStart  = "start"
	TestBlockModeLog    = "log"
	TestBlockModeFail   = "fail"
	TestBlockModeAccept = "accept"
)

// ServerboundTestInstanceBlockActionPacket.Action ordinals (protocol 775).
const (
	TestInstanceActionInit   int32 = 0
	TestInstanceActionQuery  int32 = 1
	TestInstanceActionSet    int32 = 2
	TestInstanceActionReset  int32 = 3
	TestInstanceActionSave   int32 = 4
	TestInstanceActionExport int32 = 5
	TestInstanceActionRun    int32 = 6
)

// TestInstanceBlockEntity.Status values & ordinals (protocol 775).
const (
	TestInstanceStatusCleared  = "cleared"
	TestInstanceStatusRunning  = "running"
	TestInstanceStatusFinished = "finished"
)

// BuiltInRegistries.DEBUG_SUBSCRIPTION registry IDs (protocol 775 / MC 26.1.2).
const (
	DebugSubDedicatedServerTickTime  int32 = 0  // minecraft:dedicated_server_tick_time
	DebugSubBees                     int32 = 1  // minecraft:bees
	DebugSubBrains                   int32 = 2  // minecraft:brains
	DebugSubBreezes                  int32 = 3  // minecraft:breezes
	DebugSubGoalSelectors            int32 = 4  // minecraft:goal_selectors
	DebugSubEntityPaths              int32 = 5  // minecraft:entity_paths
	DebugSubEntityBlockIntersections int32 = 6  // minecraft:entity_block_intersections
	DebugSubBeeHives                 int32 = 7  // minecraft:bee_hives
	DebugSubPOIs                     int32 = 8  // minecraft:pois
	DebugSubRedstoneWireOrientations int32 = 9  // minecraft:redstone_wire_orientations
	DebugSubVillageSections          int32 = 10 // minecraft:village_sections
	DebugSubRaids                    int32 = 11 // minecraft:raids
	DebugSubStructures               int32 = 12 // minecraft:structures
	DebugSubGameEventListeners       int32 = 13 // minecraft:game_event_listeners
	DebugSubNeighborUpdates          int32 = 14 // minecraft:neighbor_updates
	DebugSubGameEvents               int32 = 15 // minecraft:game_events
	DebugSubChunkTickets             int32 = 16 // minecraft:chunk_tickets
)

const (
	maxCustomClickActionPayloadBytes = 65536
	maxRecentCustomClickActions      = 64
	maxDebugSubscriptionsPerRequest  = 256
	maxTestInstanceSize              = 48
)

var debugSubscriptionNames = map[int32]string{
	DebugSubDedicatedServerTickTime:  "minecraft:dedicated_server_tick_time",
	DebugSubBees:                     "minecraft:bees",
	DebugSubBrains:                   "minecraft:brains",
	DebugSubBreezes:                  "minecraft:breezes",
	DebugSubGoalSelectors:            "minecraft:goal_selectors",
	DebugSubEntityPaths:              "minecraft:entity_paths",
	DebugSubEntityBlockIntersections: "minecraft:entity_block_intersections",
	DebugSubBeeHives:                 "minecraft:bee_hives",
	DebugSubPOIs:                     "minecraft:pois",
	DebugSubRedstoneWireOrientations: "minecraft:redstone_wire_orientations",
	DebugSubVillageSections:          "minecraft:village_sections",
	DebugSubRaids:                    "minecraft:raids",
	DebugSubStructures:               "minecraft:structures",
	DebugSubGameEventListeners:       "minecraft:game_event_listeners",
	DebugSubNeighborUpdates:          "minecraft:neighbor_updates",
	DebugSubGameEvents:               "minecraft:game_events",
	DebugSubChunkTickets:             "minecraft:chunk_tickets",
}

// DebugSubscriptionName returns the canonical resource name for a debug
// subscription registry ID.
func DebugSubscriptionName(id int32) string {
	if name, ok := debugSubscriptionNames[id]; ok {
		return name
	}
	return fmt.Sprintf("minecraft:debug_subscription_%d", id)
}

// DebugSubscriptionID resolves a canonical or short debug subscription name to
// its protocol 775 registry ID.
func DebugSubscriptionID(name string) (int32, bool) {
	norm := canonicalResourceName(name)
	for id, n := range debugSubscriptionNames {
		if n == norm {
			return id, true
		}
	}
	return -1, false
}

// --- Per-Server Registry & Cleanup Hooks ---

type interactivePlayerKey struct {
	entityID int32
	uuid     [16]byte
}

func makeInteractivePlayerKey(session *PlayerSession) interactivePlayerKey {
	if session == nil {
		return interactivePlayerKey{}
	}
	return interactivePlayerKey{
		entityID: session.EntityID,
		uuid:     session.Profile.UUID,
	}
}

type testBlockPosKey struct {
	dim     string
	x, y, z int
}

type savedTestTemplate struct {
	originX, originY, originZ int
	sizeX, sizeY, sizeZ       int
	blocks                    []uint16
}

type serverInteractive2612State struct {
	mu sync.Mutex

	// Dialog custom click actions.
	clickHandlers      map[string]func(*PlayerSession, nbt.Tag)
	clickCommandRunner func(*PlayerSession, string) string
	recentClicks       map[interactivePlayerKey][]CustomClickActionRecord
	activeDialogs      map[interactivePlayerKey]string

	// GameTest block entity stores.
	testBlocks    map[testBlockPosKey]*TestBlockEntityData
	testInstances map[testBlockPosKey]*TestInstanceBlockEntityData
	testTemplates map[testBlockPosKey]*savedTestTemplate

	// Per-player debug overlay subscriptions.
	debugSubs map[interactivePlayerKey][]int32
}

type interactive2612Registry struct {
	mu       sync.Mutex
	byServer map[*Server]*serverInteractive2612State
}

var interactive2612Reg interactive2612Registry

func init() {
	registerServerCleanup(cleanupInteractive2612Server)
	registerServerPlayerCleanup(cleanupInteractive2612Player)
}

func cleanupInteractive2612Server(s *Server) {
	if s == nil {
		return
	}
	interactive2612Reg.mu.Lock()
	if interactive2612Reg.byServer != nil {
		delete(interactive2612Reg.byServer, s)
	}
	interactive2612Reg.mu.Unlock()
}

func cleanupInteractive2612Player(s *Server, session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	delete(st.recentClicks, key)
	delete(st.activeDialogs, key)
	delete(st.debugSubs, key)
	st.mu.Unlock()
}

func (s *Server) peekInteractive2612State() *serverInteractive2612State {
	if s == nil {
		return nil
	}
	interactive2612Reg.mu.Lock()
	st := interactive2612Reg.byServer[s]
	interactive2612Reg.mu.Unlock()
	return st
}

func (s *Server) interactive2612State() *serverInteractive2612State {
	if s == nil {
		return nil
	}
	interactive2612Reg.mu.Lock()
	defer interactive2612Reg.mu.Unlock()
	if interactive2612Reg.byServer == nil {
		interactive2612Reg.byServer = make(map[*Server]*serverInteractive2612State)
	}
	st := interactive2612Reg.byServer[s]
	if st == nil {
		st = &serverInteractive2612State{
			clickHandlers: make(map[string]func(*PlayerSession, nbt.Tag)),
			recentClicks:  make(map[interactivePlayerKey][]CustomClickActionRecord),
			activeDialogs: make(map[interactivePlayerKey]string),
			testBlocks:    make(map[testBlockPosKey]*TestBlockEntityData),
			testInstances: make(map[testBlockPosKey]*TestInstanceBlockEntityData),
			testTemplates: make(map[testBlockPosKey]*savedTestTemplate),
			debugSubs:     make(map[interactivePlayerKey][]int32),
		}
		interactive2612Reg.byServer[s] = st
	}
	return st
}

// ============================================================================
// 1. 26.1.2 Dialog Custom Click Actions (PlayCustomClickActionSB, 0x44)
// ============================================================================

// CustomClickActionPacket represents a decoded protocol 775
// ServerboundCustomClickActionPacket (0x44 in Play, 0x08 in Configuration).
type CustomClickActionPacket struct {
	ID      string
	Payload nbt.Tag // nil when omitted / TAG_End
}

// CustomClickActionRecord records one dialog/chat custom click action submitted
// by a player.
type CustomClickActionRecord struct {
	ID      string
	Payload nbt.Tag
	Tick    int64
}

// EncodeCustomClickActionPacket encodes a protocol 775
// ServerboundCustomClickActionPacket (ResourceLocation id + optional nameless
// NBT tag payload).
func EncodeCustomClickActionPacket(id string, payload nbt.Tag) ([]byte, error) {
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("custom_click_action: empty id")
	}
	w := protocol.NewWriter(len(id) + 16)
	w.String(id)
	if payload == nil {
		w.Byte(nbt.TagEnd)
		return w.Bytes(), nil
	}
	raw, err := nbt.MarshalErr(payload)
	if err != nil {
		return nil, fmt.Errorf("custom_click_action: marshal payload: %w", err)
	}
	if len(raw) > maxCustomClickActionPayloadBytes {
		return nil, fmt.Errorf("custom_click_action: payload size %d exceeds %d", len(raw), maxCustomClickActionPayloadBytes)
	}
	w.Raw(raw)
	return w.Bytes(), nil
}

// DecodeCustomClickActionPacket decodes a protocol 775
// ServerboundCustomClickActionPacket: ResourceLocation string id + optional
// nameless NBT tag payload (supporting TAG_End / absent, nameless NBT,
// optional bool-prefixed nameless NBT, and vanilla length-prefixed NBT).
func DecodeCustomClickActionPacket(r *protocol.Reader) (CustomClickActionPacket, error) {
	if r == nil {
		return CustomClickActionPacket{}, errors.New("custom_click_action: nil reader")
	}
	id, err := r.String()
	if err != nil {
		return CustomClickActionPacket{}, fmt.Errorf("custom_click_action: read id: %w", err)
	}
	if strings.TrimSpace(id) == "" {
		return CustomClickActionPacket{}, errors.New("custom_click_action: empty id")
	}
	remLen := r.Remaining()
	if remLen == 0 {
		return CustomClickActionPacket{ID: id, Payload: nil}, nil
	}
	if remLen > maxCustomClickActionPayloadBytes+5 {
		return CustomClickActionPacket{}, fmt.Errorf("custom_click_action: payload length %d exceeds limit %d", remLen, maxCustomClickActionPayloadBytes)
	}
	raw := make([]byte, remLen)
	for i := 0; i < remLen; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return CustomClickActionPacket{}, err
		}
		raw[i] = b
	}
	tag, err := decodeOptionalCustomClickPayload(raw)
	if err != nil {
		return CustomClickActionPacket{}, fmt.Errorf("custom_click_action: decode payload: %w", err)
	}
	return CustomClickActionPacket{
		ID:      id,
		Payload: tag,
	}, nil
}

func decodeOptionalCustomClickPayload(raw []byte) (nbt.Tag, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	// Single 0x00 byte = TAG_End / Optional.empty().
	if len(raw) == 1 && raw[0] == nbt.TagEnd {
		return nil, nil
	}
	// Primary protocol 775 format: nameless NBT tag consuming all remaining bytes.
	if len(raw) <= maxCustomClickActionPayloadBytes {
		if tag, consumed, err := nbt.UnmarshalPrefix(raw); err == nil && consumed == len(raw) {
			return tag, nil
		}
	}
	// Alternate format 1: Bool(true) (0x01) + nameless NBT tag (when raw[0]==1 and len > 2).
	if len(raw) > 2 && raw[0] == 1 {
		inner := raw[1:]
		if len(inner) <= maxCustomClickActionPayloadBytes {
			if len(inner) == 1 && inner[0] == nbt.TagEnd {
				return nil, nil
			}
			if tag, consumed, err := nbt.UnmarshalPrefix(inner); err == nil && consumed == len(inner) {
				return tag, nil
			}
		}
	}
	// Alternate format 2: vanilla ByteBufCodecs.lengthPrefixed(65536, optionalTagCodec).
	pr := protocol.NewReader(raw)
	if prefLen, err := pr.VarInt(); err == nil && prefLen >= 0 && int(prefLen) == pr.Remaining() && prefLen <= maxCustomClickActionPayloadBytes {
		inner := raw[len(raw)-pr.Remaining():]
		if len(inner) == 0 || (len(inner) == 1 && inner[0] == nbt.TagEnd) {
			return nil, nil
		}
		if tag, consumed, err := nbt.UnmarshalPrefix(inner); err == nil && consumed == len(inner) {
			return tag, nil
		}
	}
	return nil, errors.New("invalid or truncated nameless NBT payload")
}

// RegisterCustomClickActionHandler registers a server-side callback for a
// custom dialog/chat click action ResourceLocation ID. Passing fn == nil
// unregisters any existing handler for id.
func (s *Server) RegisterCustomClickActionHandler(id string, fn func(*PlayerSession, nbt.Tag)) {
	if s == nil || strings.TrimSpace(id) == "" {
		return
	}
	normID := canonicalResourceName(id)
	st := s.interactive2612State()
	st.mu.Lock()
	if fn == nil {
		delete(st.clickHandlers, normID)
	} else {
		st.clickHandlers[normID] = fn
	}
	st.mu.Unlock()
}

// SetCustomClickActionCommandRunner wires the command execution bridge (from
// internal/network) used when an authorized player invokes a built-in dialog
// command callback.
func (s *Server) SetCustomClickActionCommandRunner(fn func(*PlayerSession, string) string) {
	if s == nil {
		return
	}
	st := s.interactive2612State()
	st.mu.Lock()
	st.clickCommandRunner = fn
	st.mu.Unlock()
}

// SetPlayerActiveDialog records the currently open dialog ID for session.
func (s *Server) SetPlayerActiveDialog(session *PlayerSession, dialogID string) {
	if s == nil || session == nil {
		return
	}
	key := makeInteractivePlayerKey(session)
	st := s.interactive2612State()
	st.mu.Lock()
	if strings.TrimSpace(dialogID) == "" {
		delete(st.activeDialogs, key)
	} else {
		st.activeDialogs[key] = canonicalResourceName(dialogID)
	}
	st.mu.Unlock()
}

// ClearPlayerActiveDialog clears session's active dialog tracking state.
func (s *Server) ClearPlayerActiveDialog(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	delete(st.activeDialogs, key)
	st.mu.Unlock()
}

// PlayerActiveDialog returns the active dialog ID tracked for session, if any.
func (s *Server) PlayerActiveDialog(session *PlayerSession) (string, bool) {
	if s == nil || session == nil {
		return "", false
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return "", false
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	id, ok := st.activeDialogs[key]
	st.mu.Unlock()
	return id, ok
}

// RecentCustomClickActions returns a copy of recent custom click actions
// recorded for session in chronological order.
func (s *Server) RecentCustomClickActions(session *PlayerSession) []CustomClickActionRecord {
	if s == nil || session == nil {
		return nil
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return nil
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	src := st.recentClicks[key]
	if len(src) == 0 {
		st.mu.Unlock()
		return nil
	}
	out := make([]CustomClickActionRecord, len(src))
	copy(out, src)
	st.mu.Unlock()
	return out
}

// ClearRecentCustomClickActions clears the recorded custom click action history
// for session.
func (s *Server) ClearRecentCustomClickActions(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	delete(st.recentClicks, key)
	st.mu.Unlock()
}

// HandleCustomClickActionPacket decodes and processes a protocol 775
// PlayCustomClickActionSB (0x44) packet for session.
func (s *Server) HandleCustomClickActionPacket(session *PlayerSession, r *protocol.Reader) error {
	pkt, err := DecodeCustomClickActionPacket(r)
	if err != nil {
		return err
	}
	return s.HandleCustomClickAction(session, pkt)
}

// HandleCustomClickAction records pkt on session, invokes any registered custom
// click handler for pkt.ID, and executes built-in dialog actions (closing open
// dialogs, running authorized command callbacks, and sending clean feedback).
func (s *Server) HandleCustomClickAction(session *PlayerSession, pkt CustomClickActionPacket) error {
	if s == nil {
		return nil
	}
	if strings.TrimSpace(pkt.ID) == "" {
		return errors.New("custom_click_action: empty id")
	}
	normID := canonicalResourceName(pkt.ID)
	gt, _ := s.WorldTime()

	st := s.interactive2612State()
	st.mu.Lock()
	if session != nil {
		key := makeInteractivePlayerKey(session)
		hist := append(st.recentClicks[key], CustomClickActionRecord{
			ID:      normID,
			Payload: pkt.Payload,
			Tick:    gt,
		})
		if len(hist) > maxRecentCustomClickActions {
			hist = append([]CustomClickActionRecord(nil), hist[len(hist)-maxRecentCustomClickActions:]...)
		}
		st.recentClicks[key] = hist
	}
	handler := st.clickHandlers[normID]
	cmdRunner := st.clickCommandRunner
	st.mu.Unlock()

	if handler != nil {
		handler(session, pkt.Payload)
	}

	if session == nil {
		return nil
	}

	// Built-in dialog actions.
	closeDialog := false
	switch normID {
	case "minecraft:close_dialog", "minecraft:dialog_close", "minecraft:dismiss":
		closeDialog = true
		if msg := extractClickPayloadString(pkt.Payload, "message"); msg != "" {
			_ = s.SendSystemChat(session, msg)
		}

	case "minecraft:confirm", "minecraft:dialog_confirm":
		closeDialog = true
		msg := extractClickPayloadString(pkt.Payload, "message")
		if msg == "" {
			msg = "Dialog action confirmed"
		}
		_ = s.SendSystemChat(session, msg)

	case "minecraft:run_command", "minecraft:dialog_command":
		cmd := extractClickPayloadCommand(pkt.Payload)
		if cmd == "" {
			_ = s.SendSystemChat(session, "Invalid dialog command action: empty command")
			return nil
		}
		if !s.HasAdminPermission(session) {
			_ = s.SendSystemChat(session, "You do not have permission to execute dialog commands")
			return nil
		}
		var reply string
		if cmdRunner != nil {
			reply = cmdRunner(session, cmd)
		} else {
			snap := session.Snapshot()
			_, reply = s.ExecuteCommandBlockCommand(
				world.NormalizeDimension(snap.Dimension),
				int(math.Floor(snap.X)),
				int(math.Floor(snap.Y)),
				int(math.Floor(snap.Z)),
				cmd,
				session.Profile.Name,
			)
		}
		if strings.TrimSpace(reply) != "" {
			_ = s.SendSystemChat(session, reply)
		}
		if extractClickPayloadBool(pkt.Payload, "close") {
			closeDialog = true
		}

	default:
		if extractClickPayloadBool(pkt.Payload, "close") {
			closeDialog = true
		}
	}

	if closeDialog {
		s.ClearPlayerActiveDialog(session)
		_ = s.SendPacketToPlayer(session, protocol.PlayClearDialog, nil)
	}
	return nil
}

func extractClickPayloadString(tag nbt.Tag, key string) string {
	switch v := tag.(type) {
	case nbt.String:
		if key == "message" {
			return strings.TrimSpace(string(v))
		}
	case *nbt.Compound:
		if v == nil {
			return ""
		}
		if raw, ok := v.Get(key); ok {
			if s, ok := raw.(nbt.String); ok {
				return strings.TrimSpace(string(s))
			}
		}
	}
	return ""
}

func extractClickPayloadCommand(tag nbt.Tag) string {
	switch v := tag.(type) {
	case nbt.String:
		return strings.TrimSpace(string(v))
	case *nbt.Compound:
		if v == nil {
			return ""
		}
		for _, k := range []string{"command", "cmd"} {
			if raw, ok := v.Get(k); ok {
				if s, ok := raw.(nbt.String); ok && strings.TrimSpace(string(s)) != "" {
					return strings.TrimSpace(string(s))
				}
			}
		}
	}
	return ""
}

func extractClickPayloadBool(tag nbt.Tag, key string) bool {
	comp, ok := tag.(*nbt.Compound)
	if !ok || comp == nil {
		return false
	}
	raw, exists := comp.Get(key)
	if !exists {
		return false
	}
	switch v := raw.(type) {
	case nbt.Byte:
		return v != 0
	case nbt.Int:
		return v != 0
	case nbt.String:
		return strings.EqualFold(strings.TrimSpace(string(v)), "true")
	default:
		return false
	}
}

// ============================================================================
// 2. 26.1.2 GameTest Blocks (minecraft:test_block & minecraft:test_instance_block)
// ============================================================================

// TestBlockEntityData holds server-side state for a `minecraft:test_block`.
type TestBlockEntityData struct {
	Dimension string
	X, Y, Z   int
	Mode      string // start, log, fail, accept
	Message   string
	Triggered bool
}

// ToNBT serializes the test block entity to vanilla NBT format.
func (tb TestBlockEntityData) ToNBT() *nbt.Compound {
	mode := normalizeTestBlockMode(tb.Mode)
	powered := nbt.Byte(0)
	if tb.Triggered {
		powered = 1
	}
	return nbt.NewCompound().
		Set("id", nbt.String("minecraft:test_block")).
		Set("x", nbt.Int(tb.X)).
		Set("y", nbt.Int(tb.Y)).
		Set("z", nbt.Int(tb.Z)).
		Set("mode", nbt.String(mode)).
		Set("message", nbt.String(tb.Message)).
		Set("powered", powered)
}

// EncodeTestBlockEntityPacket encodes ClientboundBlockEntityDataPacket (0x06)
// for a `minecraft:test_block` (type ID 46).
func EncodeTestBlockEntityPacket(tb TestBlockEntityData) []byte {
	w := protocol.NewWriter(64)
	w.Position(tb.X, tb.Y, tb.Z)
	w.VarInt(BlockEntityTypeTestBlock)
	w.Raw(nbt.Marshal(tb.ToNBT()))
	return w.Bytes()
}

// SetTestBlockPacket represents a decoded protocol 775
// ServerboundSetTestBlockPacket (0x3c).
type SetTestBlockPacket struct {
	X, Y, Z int
	Mode    string // start, log, fail, accept
	Message string
}

func testBlockModeFromOrdinal(ord int32) (string, bool) {
	switch ord {
	case 0:
		return TestBlockModeStart, true
	case 1:
		return TestBlockModeLog, true
	case 2:
		return TestBlockModeFail, true
	case 3:
		return TestBlockModeAccept, true
	default:
		return "", false
	}
}

func testBlockModeOrdinal(mode string) int32 {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TestBlockModeLog:
		return 1
	case TestBlockModeFail:
		return 2
	case TestBlockModeAccept:
		return 3
	default:
		return 0
	}
}

func normalizeTestBlockMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TestBlockModeLog:
		return TestBlockModeLog
	case TestBlockModeFail:
		return TestBlockModeFail
	case TestBlockModeAccept:
		return TestBlockModeAccept
	default:
		return TestBlockModeStart
	}
}

// EncodeSetTestBlockPacket encodes a protocol 775 ServerboundSetTestBlockPacket (0x3c).
func EncodeSetTestBlockPacket(pkt SetTestBlockPacket) []byte {
	w := protocol.NewWriter(len(pkt.Message) + 16)
	w.Position(pkt.X, pkt.Y, pkt.Z)
	w.VarInt(testBlockModeOrdinal(pkt.Mode))
	w.String(pkt.Message)
	return w.Bytes()
}

// DecodeSetTestBlockPacket decodes a protocol 775 ServerboundSetTestBlockPacket (0x3c):
// BlockPos, VarInt(mode 0..3), String(message).
func DecodeSetTestBlockPacket(r *protocol.Reader) (SetTestBlockPacket, error) {
	if r == nil {
		return SetTestBlockPacket{}, errors.New("set_test_block: nil reader")
	}
	x, y, z, err := r.Position()
	if err != nil {
		return SetTestBlockPacket{}, fmt.Errorf("set_test_block: read pos: %w", err)
	}
	modeOrd, err := r.VarInt()
	if err != nil {
		return SetTestBlockPacket{}, fmt.Errorf("set_test_block: read mode: %w", err)
	}
	mode, ok := testBlockModeFromOrdinal(modeOrd)
	if !ok {
		return SetTestBlockPacket{}, fmt.Errorf("set_test_block: invalid mode %d", modeOrd)
	}
	msg, err := r.String()
	if err != nil {
		return SetTestBlockPacket{}, fmt.Errorf("set_test_block: read message: %w", err)
	}
	return SetTestBlockPacket{
		X:       x,
		Y:       y,
		Z:       z,
		Mode:    mode,
		Message: msg,
	}, nil
}

// TestInstanceBlockEntityData holds server-side state for a
// `minecraft:test_instance_block`.
type TestInstanceBlockEntityData struct {
	Dimension      string
	X, Y, Z        int
	TestID         string
	SizeX          int
	SizeY          int
	SizeZ          int
	Rotation       string // NONE, CLOCKWISE_90, CLOCKWISE_180, COUNTERCLOCKWISE_90
	IgnoreEntities bool
	Status         string // cleared, running, finished
	ErrorMessage   string
	Logs           []string
}

// Passed reports whether the test instance finished without an error message.
func (ti TestInstanceBlockEntityData) Passed() bool {
	return ti.Status == TestInstanceStatusFinished && strings.TrimSpace(ti.ErrorMessage) == ""
}

// Failed reports whether the test instance recorded an error message.
func (ti TestInstanceBlockEntityData) Failed() bool {
	return strings.TrimSpace(ti.ErrorMessage) != ""
}

// ToNBT serializes the test instance block entity to vanilla NBT format.
func (ti TestInstanceBlockEntityData) ToNBT() *nbt.Compound {
	dataComp := nbt.NewCompound().
		Set("size", nbt.IntArray{int32(ti.SizeX), int32(ti.SizeY), int32(ti.SizeZ)}).
		Set("rotation", nbt.String(normalizeTestRotation(ti.Rotation))).
		Set("ignore_entities", boolToNBTByte(ti.IgnoreEntities)).
		Set("status", nbt.String(normalizeTestInstanceStatus(ti.Status)))
	if strings.TrimSpace(ti.TestID) != "" {
		dataComp.Set("test", nbt.String(canonicalResourceName(ti.TestID)))
	}
	if strings.TrimSpace(ti.ErrorMessage) != "" {
		dataComp.Set("error_message", nbt.String(ti.ErrorMessage))
	}
	return nbt.NewCompound().
		Set("id", nbt.String("minecraft:test_instance_block")).
		Set("x", nbt.Int(ti.X)).
		Set("y", nbt.Int(ti.Y)).
		Set("z", nbt.Int(ti.Z)).
		Set("data", dataComp)
}

// EncodeTestInstanceBlockEntityPacket encodes ClientboundBlockEntityDataPacket
// (0x06) for a `minecraft:test_instance_block` (type ID 47).
func EncodeTestInstanceBlockEntityPacket(ti TestInstanceBlockEntityData) []byte {
	w := protocol.NewWriter(96)
	w.Position(ti.X, ti.Y, ti.Z)
	w.VarInt(BlockEntityTypeTestInstanceBlock)
	w.Raw(nbt.Marshal(ti.ToNBT()))
	return w.Bytes()
}

// EncodeTestInstanceBlockStatusPacket encodes ClientboundTestInstanceBlockStatus
// (0x7e in protocol 775): Component status + Optional<Vec3i> size.
func EncodeTestInstanceBlockStatusPacket(statusText string, size *[3]int) []byte {
	w := protocol.NewWriter(len(statusText) + 32)
	w.Raw(nbt.Marshal(nbt.String(statusText)))
	if size == nil {
		w.Bool(false)
	} else {
		w.Bool(true)
		w.VarInt(int32(size[0]))
		w.VarInt(int32(size[1]))
		w.VarInt(int32(size[2]))
	}
	return w.Bytes()
}

// DecodeTestInstanceBlockStatusPacket decodes ClientboundTestInstanceBlockStatus (0x7e).
func DecodeTestInstanceBlockStatusPacket(data []byte) (statusText string, size *[3]int, err error) {
	tag, consumed, err := nbt.UnmarshalPrefix(data)
	if err != nil {
		return "", nil, fmt.Errorf("test_instance_status: decode component: %w", err)
	}
	if s, ok := tag.(nbt.String); ok {
		statusText = string(s)
	} else if c, ok := tag.(*nbt.Compound); ok {
		if raw, exists := c.Get("text"); exists {
			if s, ok := raw.(nbt.String); ok {
				statusText = string(s)
			}
		}
	}
	r := protocol.NewReader(data[consumed:])
	hasSize, err := r.Bool()
	if err != nil {
		return "", nil, fmt.Errorf("test_instance_status: read hasSize: %w", err)
	}
	if hasSize {
		sx, err := r.VarInt()
		if err != nil {
			return "", nil, err
		}
		sy, err := r.VarInt()
		if err != nil {
			return "", nil, err
		}
		sz, err := r.VarInt()
		if err != nil {
			return "", nil, err
		}
		arr := [3]int{int(sx), int(sy), int(sz)}
		size = &arr
	}
	return statusText, size, nil
}

// EncodeGameTestHighlightPosPacket encodes ClientboundGameTestHighlightPosPacket
// (0x28 in protocol 775): BlockPos absolutePos + BlockPos relativePos.
func EncodeGameTestHighlightPosPacket(absX, absY, absZ, relX, relY, relZ int) []byte {
	w := protocol.NewWriter(16)
	w.Position(absX, absY, absZ)
	w.Position(relX, relY, relZ)
	return w.Bytes()
}

// TestInstanceBlockActionPacket represents a decoded protocol 775
// ServerboundTestInstanceBlockActionPacket (0x41).
type TestInstanceBlockActionPacket struct {
	X, Y, Z int
	Action  int32 // 0=INIT..6=RUN
	Data    TestInstanceBlockEntityData
}

func testRotationFromOrdinal(ord int32) (string, bool) {
	switch ord {
	case 0:
		return world.StructureRotationNone, true
	case 1:
		return world.StructureRotationClockwise90, true
	case 2:
		return world.StructureRotationClockwise180, true
	case 3:
		return world.StructureRotationCounterClockwise90, true
	default:
		return "", false
	}
}

func testRotationOrdinal(rot string) int32 {
	switch strings.ToUpper(strings.TrimSpace(rot)) {
	case world.StructureRotationClockwise90, "90":
		return 1
	case world.StructureRotationClockwise180, "180":
		return 2
	case world.StructureRotationCounterClockwise90, "270":
		return 3
	default:
		return 0
	}
}

func normalizeTestRotation(rot string) string {
	switch strings.ToUpper(strings.TrimSpace(rot)) {
	case world.StructureRotationClockwise90, "90":
		return world.StructureRotationClockwise90
	case world.StructureRotationClockwise180, "180":
		return world.StructureRotationClockwise180
	case world.StructureRotationCounterClockwise90, "270":
		return world.StructureRotationCounterClockwise90
	default:
		return world.StructureRotationNone
	}
}

func testInstanceStatusFromOrdinal(ord int32) (string, bool) {
	switch ord {
	case 0:
		return TestInstanceStatusCleared, true
	case 1:
		return TestInstanceStatusRunning, true
	case 2:
		return TestInstanceStatusFinished, true
	default:
		return "", false
	}
}

func testInstanceStatusOrdinal(status string) int32 {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case TestInstanceStatusRunning:
		return 1
	case TestInstanceStatusFinished:
		return 2
	default:
		return 0
	}
}

func normalizeTestInstanceStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case TestInstanceStatusRunning:
		return TestInstanceStatusRunning
	case TestInstanceStatusFinished:
		return TestInstanceStatusFinished
	default:
		return TestInstanceStatusCleared
	}
}

func clampTestSize(v int) int {
	if v < 0 {
		return 0
	}
	if v > maxTestInstanceSize {
		return maxTestInstanceSize
	}
	return v
}

// EncodeTestInstanceBlockActionPacket encodes a protocol 775
// ServerboundTestInstanceBlockActionPacket (0x41).
func EncodeTestInstanceBlockActionPacket(pkt TestInstanceBlockActionPacket) []byte {
	w := protocol.NewWriter(96)
	w.Position(pkt.X, pkt.Y, pkt.Z)
	w.VarInt(pkt.Action)

	if strings.TrimSpace(pkt.Data.TestID) != "" {
		w.Bool(true)
		w.String(pkt.Data.TestID)
	} else {
		w.Bool(false)
	}
	w.VarInt(int32(clampTestSize(pkt.Data.SizeX)))
	w.VarInt(int32(clampTestSize(pkt.Data.SizeY)))
	w.VarInt(int32(clampTestSize(pkt.Data.SizeZ)))
	w.VarInt(testRotationOrdinal(pkt.Data.Rotation))
	w.Bool(pkt.Data.IgnoreEntities)
	w.VarInt(testInstanceStatusOrdinal(pkt.Data.Status))
	if strings.TrimSpace(pkt.Data.ErrorMessage) != "" {
		w.Bool(true)
		w.Raw(nbt.Marshal(nbt.String(pkt.Data.ErrorMessage)))
	} else {
		w.Bool(false)
	}
	return w.Bytes()
}

// DecodeTestInstanceBlockActionPacket decodes a protocol 775
// ServerboundTestInstanceBlockActionPacket (0x41).
func DecodeTestInstanceBlockActionPacket(r *protocol.Reader) (TestInstanceBlockActionPacket, error) {
	if r == nil {
		return TestInstanceBlockActionPacket{}, errors.New("test_instance_block_action: nil reader")
	}
	x, y, z, err := r.Position()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read pos: %w", err)
	}
	action, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read action: %w", err)
	}
	if action < TestInstanceActionInit || action > TestInstanceActionRun {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: invalid action %d", action)
	}
	hasTest, err := r.Bool()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read hasTest: %w", err)
	}
	var testID string
	if hasTest {
		testID, err = r.String()
		if err != nil {
			return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read testID: %w", err)
		}
	}
	sx, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read sizeX: %w", err)
	}
	sy, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read sizeY: %w", err)
	}
	sz, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read sizeZ: %w", err)
	}
	rotOrd, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read rotation: %w", err)
	}
	rot, ok := testRotationFromOrdinal(rotOrd)
	if !ok {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: invalid rotation %d", rotOrd)
	}
	ignoreEntities, err := r.Bool()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read ignoreEntities: %w", err)
	}
	statusOrd, err := r.VarInt()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read status: %w", err)
	}
	status, ok := testInstanceStatusFromOrdinal(statusOrd)
	if !ok {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: invalid status %d", statusOrd)
	}
	hasErrMsg, err := r.Bool()
	if err != nil {
		return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: read hasErrorMessage: %w", err)
	}
	var errMsg string
	if hasErrMsg {
		remLen := r.Remaining()
		if remLen == 0 {
			return TestInstanceBlockActionPacket{}, errors.New("test_instance_block_action: truncated error message")
		}
		raw := make([]byte, remLen)
		for i := 0; i < remLen; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return TestInstanceBlockActionPacket{}, err
			}
			raw[i] = b
		}
		if tag, consumed, nbtErr := nbt.UnmarshalPrefix(raw); nbtErr == nil && consumed == len(raw) {
			switch v := tag.(type) {
			case nbt.String:
				errMsg = string(v)
			case *nbt.Compound:
				if t, ok := v.Get("text"); ok {
					if s, ok := t.(nbt.String); ok {
						errMsg = string(s)
					}
				}
			}
		} else {
			sr := protocol.NewReader(raw)
			s, sErr := sr.String()
			if sErr != nil {
				return TestInstanceBlockActionPacket{}, fmt.Errorf("test_instance_block_action: decode error message: %w", nbtErr)
			}
			errMsg = s
		}
	}

	return TestInstanceBlockActionPacket{
		X:      x,
		Y:      y,
		Z:      z,
		Action: action,
		Data: TestInstanceBlockEntityData{
			X:              x,
			Y:              y,
			Z:              z,
			TestID:         testID,
			SizeX:          clampTestSize(int(sx)),
			SizeY:          clampTestSize(int(sy)),
			SizeZ:          clampTestSize(int(sz)),
			Rotation:       rot,
			IgnoreEntities: ignoreEntities,
			Status:         status,
			ErrorMessage:   errMsg,
		},
	}, nil
}

func isTestBlockState(state uint16) bool {
	return world.BlockName(state) == "minecraft:test_block"
}

func isTestInstanceBlockState(state uint16) bool {
	return world.BlockName(state) == "minecraft:test_instance_block"
}

func testBlockStateForMode(mode string) uint16 {
	m := normalizeTestBlockMode(mode)
	if st, ok := world.BlockStateByName("minecraft:test_block", map[string]string{"mode": m}); ok {
		return st
	}
	st, _ := world.BlockStateByName("minecraft:test_block", nil)
	return st
}

func testInstanceBlockState() uint16 {
	st, _ := world.BlockStateByName("minecraft:test_instance_block", nil)
	return st
}

// SetTestBlockAt places/updates a `minecraft:test_block` at (dim, x, y, z) and
// stores its TestBlockEntityData.
func (s *Server) SetTestBlockAt(dim string, x, y, z int, mode, message string) (TestBlockEntityData, bool) {
	if s == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return TestBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return TestBlockEntityData{}, false
	}
	normMode := normalizeTestBlockMode(mode)
	bs := testBlockStateForMode(normMode)
	if bs == 0 {
		return TestBlockEntityData{}, false
	}
	cache.SetBlock(x, y, z, bs)
	s.broadcastBlockUpdateInDim(normDim, x, y, z, bs)

	data := TestBlockEntityData{
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Mode:      normMode,
		Message:   message,
	}
	st := s.interactive2612State()
	st.mu.Lock()
	cp := data
	st.testBlocks[testBlockPosKey{dim: normDim, x: x, y: y, z: z}] = &cp
	st.mu.Unlock()

	s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayBlockEntityDataCB, EncodeTestBlockEntityPacket(data))
	return data, true
}

// TestBlockAt returns the TestBlockEntityData at (dim, x, y, z), falling back
// to blockstate inspection if a `minecraft:test_block` exists in the chunk.
func (s *Server) TestBlockAt(dim string, x, y, z int) (TestBlockEntityData, bool) {
	if s == nil {
		return TestBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	key := testBlockPosKey{dim: normDim, x: x, y: y, z: z}
	if st := s.peekInteractive2612State(); st != nil {
		st.mu.Lock()
		if be, ok := st.testBlocks[key]; ok && be != nil {
			cp := *be
			st.mu.Unlock()
			return cp, true
		}
		st.mu.Unlock()
	}
	if cache := s.DimensionChunks(normDim); cache != nil && y >= world.MinY && y < world.MinY+world.WorldHeight {
		bs := cache.GetBlock(x, y, z)
		if name, props, ok := world.BlockStateProperties(bs); ok && name == "minecraft:test_block" {
			return TestBlockEntityData{
				Dimension: normDim,
				X:         x,
				Y:         y,
				Z:         z,
				Mode:      normalizeTestBlockMode(props["mode"]),
			}, true
		}
	}
	return TestBlockEntityData{}, false
}

// RemoveTestBlockAt deletes stored TestBlockEntityData at (dim, x, y, z).
func (s *Server) RemoveTestBlockAt(dim string, x, y, z int) {
	if s == nil {
		return
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return
	}
	key := testBlockPosKey{dim: world.NormalizeDimension(dim), x: x, y: y, z: z}
	st.mu.Lock()
	delete(st.testBlocks, key)
	st.mu.Unlock()
}

// UpdateTestBlock applies a player or programmatic ServerboundSetTestBlockPacket
// update to an existing `minecraft:test_block` (op + Creative permission-gated).
func (s *Server) UpdateTestBlock(session *PlayerSession, dim string, x, y, z int, mode, message string) (TestBlockEntityData, bool) {
	if s == nil || !canPlayerEditGameMasterBlock(s, session) {
		return TestBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return TestBlockEntityData{}, false
	}
	if !isTestBlockState(cache.GetBlock(x, y, z)) {
		return TestBlockEntityData{}, false
	}
	return s.SetTestBlockAt(normDim, x, y, z, mode, message)
}

// SetTestInstanceBlockAt places/updates a `minecraft:test_instance_block` at
// (dim, x, y, z) and persists its TestInstanceBlockEntityData.
func (s *Server) SetTestInstanceBlockAt(dim string, x, y, z int, data TestInstanceBlockEntityData) (TestInstanceBlockEntityData, bool) {
	if s == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return TestInstanceBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return TestInstanceBlockEntityData{}, false
	}
	bs := testInstanceBlockState()
	if bs == 0 {
		return TestInstanceBlockEntityData{}, false
	}
	if !isTestInstanceBlockState(cache.GetBlock(x, y, z)) {
		cache.SetBlock(x, y, z, bs)
		s.broadcastBlockUpdateInDim(normDim, x, y, z, bs)
	}
	data.Dimension = normDim
	data.X = x
	data.Y = y
	data.Z = z
	if strings.TrimSpace(data.TestID) != "" {
		data.TestID = canonicalResourceName(data.TestID)
	}
	data.SizeX = clampTestSize(data.SizeX)
	data.SizeY = clampTestSize(data.SizeY)
	data.SizeZ = clampTestSize(data.SizeZ)
	data.Rotation = normalizeTestRotation(data.Rotation)
	data.Status = normalizeTestInstanceStatus(data.Status)

	st := s.interactive2612State()
	st.mu.Lock()
	cp := data
	cp.Logs = append([]string(nil), data.Logs...)
	st.testInstances[testBlockPosKey{dim: normDim, x: x, y: y, z: z}] = &cp
	st.mu.Unlock()

	s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayBlockEntityDataCB, EncodeTestInstanceBlockEntityPacket(cp))
	return cp, true
}

// TestInstanceBlockAt returns the TestInstanceBlockEntityData at (dim, x, y, z).
func (s *Server) TestInstanceBlockAt(dim string, x, y, z int) (TestInstanceBlockEntityData, bool) {
	if s == nil {
		return TestInstanceBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	key := testBlockPosKey{dim: normDim, x: x, y: y, z: z}
	if st := s.peekInteractive2612State(); st != nil {
		st.mu.Lock()
		if ti, ok := st.testInstances[key]; ok && ti != nil {
			cp := *ti
			cp.Logs = append([]string(nil), ti.Logs...)
			st.mu.Unlock()
			return cp, true
		}
		st.mu.Unlock()
	}
	if cache := s.DimensionChunks(normDim); cache != nil && y >= world.MinY && y < world.MinY+world.WorldHeight {
		if isTestInstanceBlockState(cache.GetBlock(x, y, z)) {
			return TestInstanceBlockEntityData{
				Dimension: normDim,
				X:         x,
				Y:         y,
				Z:         z,
				Rotation:  world.StructureRotationNone,
				Status:    TestInstanceStatusCleared,
			}, true
		}
	}
	return TestInstanceBlockEntityData{}, false
}

// TestInstanceBlocksInDimension returns all registered test instance blocks in
// dim sorted deterministically by (X, Y, Z).
func (s *Server) TestInstanceBlocksInDimension(dim string) []TestInstanceBlockEntityData {
	if s == nil {
		return nil
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	st.mu.Lock()
	var out []TestInstanceBlockEntityData
	for k, ti := range st.testInstances {
		if k.dim == normDim && ti != nil {
			cp := *ti
			cp.Logs = append([]string(nil), ti.Logs...)
			out = append(out, cp)
		}
	}
	st.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].X != out[j].X {
			return out[i].X < out[j].X
		}
		if out[i].Y != out[j].Y {
			return out[i].Y < out[j].Y
		}
		return out[i].Z < out[j].Z
	})
	return out
}

// RemoveTestInstanceBlockAt deletes stored TestInstanceBlockEntityData at (dim, x, y, z).
func (s *Server) RemoveTestInstanceBlockAt(dim string, x, y, z int) {
	if s == nil {
		return
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return
	}
	key := testBlockPosKey{dim: world.NormalizeDimension(dim), x: x, y: y, z: z}
	st.mu.Lock()
	delete(st.testInstances, key)
	delete(st.testTemplates, key)
	st.mu.Unlock()
}

// FindNearestTestInstance finds the closest registered test instance block to
// (x, y, z) in dim (within maxRadius if maxRadius > 0).
func (s *Server) FindNearestTestInstance(dim string, x, y, z, maxRadius int) (TestInstanceBlockEntityData, bool) {
	all := s.TestInstanceBlocksInDimension(dim)
	if len(all) == 0 {
		return TestInstanceBlockEntityData{}, false
	}
	var (
		best     TestInstanceBlockEntityData
		bestDist int64
		found    bool
	)
	for _, ti := range all {
		dx := int64(ti.X - x)
		dy := int64(ti.Y - y)
		dz := int64(ti.Z - z)
		if maxRadius > 0 {
			r := int64(maxRadius)
			if dx*dx+dy*dy+dz*dz > r*r {
				continue
			}
		}
		d := dx*dx + dy*dy + dz*dz
		if !found || d < bestDist {
			best = ti
			bestDist = d
			found = true
		}
	}
	return best, found
}

// testInstanceBounds computes the inclusive bounding box [minX..maxX, minY..maxY, minZ..maxZ]
// for a test instance block.
func testInstanceBounds(ti TestInstanceBlockEntityData) (minX, minY, minZ, maxX, maxY, maxZ int) {
	sx := ti.SizeX
	sy := ti.SizeY
	sz := ti.SizeZ
	if sx <= 0 {
		sx = 1
	}
	if sy <= 0 {
		sy = 1
	}
	if sz <= 0 {
		sz = 1
	}
	// Apply 90/180/270 rotation to horizontal extents.
	rx, rz := sx, sz
	switch normalizeTestRotation(ti.Rotation) {
	case world.StructureRotationClockwise90:
		rx, rz = -sz, sx
	case world.StructureRotationClockwise180:
		rx, rz = -sx, -sz
	case world.StructureRotationCounterClockwise90:
		rx, rz = sz, -sx
	}
	x0, x1 := ti.X, ti.X+rx
	if x0 > x1 {
		x0, x1 = x1, x0
	}
	z0, z1 := ti.Z, ti.Z+rz
	if z0 > z1 {
		z0, z1 = z1, z0
	}
	return x0, ti.Y, z0, x1, ti.Y + sy, z1
}

func posInTestBounds(ti TestInstanceBlockEntityData, x, y, z int) bool {
	minX, minY, minZ, maxX, maxY, maxZ := testInstanceBounds(ti)
	return x >= minX && x <= maxX && y >= minY && y <= maxY && z >= minZ && z <= maxZ
}

// TestBlockTriggerResult summarizes the outcome of triggering a `minecraft:test_block`.
type TestBlockTriggerResult struct {
	Mode            string
	Message         string
	Status          string
	HasInstance     bool
	TestInstancePos [3]int
}

// TriggerTestBlockAt triggers the `minecraft:test_block` at (dim, x, y, z)
// (e.g., via redstone pulse or GameTest runner), updating its triggered state
// and propagating `start`/`log`/`fail`/`accept` signals to any enclosing
// `minecraft:test_instance_block`.
func (s *Server) TriggerTestBlockAt(dim string, x, y, z int) (TestBlockTriggerResult, bool) {
	if s == nil {
		return TestBlockTriggerResult{}, false
	}
	normDim := world.NormalizeDimension(dim)
	tb, ok := s.TestBlockAt(normDim, x, y, z)
	if !ok {
		return TestBlockTriggerResult{}, false
	}
	tb.Triggered = true
	tb.Mode = normalizeTestBlockMode(tb.Mode)

	st := s.interactive2612State()
	st.mu.Lock()
	cp := tb
	st.testBlocks[testBlockPosKey{dim: normDim, x: x, y: y, z: z}] = &cp

	var enclosing *TestInstanceBlockEntityData
	var enclosingKey testBlockPosKey
	for k, ti := range st.testInstances {
		if k.dim == normDim && ti != nil && posInTestBounds(*ti, x, y, z) {
			enclosing = ti
			enclosingKey = k
			break
		}
	}

	res := TestBlockTriggerResult{
		Mode:    tb.Mode,
		Message: tb.Message,
	}
	if enclosing != nil {
		res.HasInstance = true
		res.TestInstancePos = [3]int{enclosingKey.x, enclosingKey.y, enclosingKey.z}
		switch tb.Mode {
		case TestBlockModeStart:
			enclosing.Status = TestInstanceStatusRunning
			enclosing.ErrorMessage = ""
		case TestBlockModeLog:
			if tb.Message != "" {
				enclosing.Logs = append(enclosing.Logs, tb.Message)
			}
		case TestBlockModeFail:
			msg := strings.TrimSpace(tb.Message)
			if msg == "" {
				msg = fmt.Sprintf("Test failed at (%d, %d, %d)", x, y, z)
			}
			enclosing.Status = TestInstanceStatusFinished
			enclosing.ErrorMessage = msg
		case TestBlockModeAccept:
			if strings.TrimSpace(enclosing.ErrorMessage) == "" {
				enclosing.Status = TestInstanceStatusFinished
			}
		}
		res.Status = enclosing.Status
		enclosingCopy := *enclosing
		st.mu.Unlock()
		s.BroadcastDimensionChunk(normDim, int32(enclosingCopy.X>>4), int32(enclosingCopy.Z>>4), PlayBlockEntityDataCB, EncodeTestInstanceBlockEntityPacket(enclosingCopy))
	} else {
		switch tb.Mode {
		case TestBlockModeStart:
			res.Status = TestInstanceStatusRunning
		case TestBlockModeFail, TestBlockModeAccept:
			res.Status = TestInstanceStatusFinished
		default:
			res.Status = TestInstanceStatusCleared
		}
		st.mu.Unlock()
	}

	s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayBlockEntityDataCB, EncodeTestBlockEntityPacket(tb))
	return res, true
}

// TestInstanceRunResult reports the outcome of running a `minecraft:test_instance_block`.
type TestInstanceRunResult struct {
	Dimension    string
	X, Y, Z      int
	TestID       string
	Passed       bool
	Status       string
	ErrorMessage string
	Logs         []string
	StartCount   int
	LogCount     int
	FailCount    int
	AcceptCount  int
	FailPos      *[3]int
}

// RunTestInstanceAt executes the `minecraft:test_instance_block` at (dim, x, y, z),
// discovering and evaluating all `start`, `log`, `fail`, and `accept`
// `minecraft:test_block` entries inside the test bounding box, updating the
// instance block status, and reporting pass/fail.
func (s *Server) RunTestInstanceAt(dim string, x, y, z int) (TestInstanceRunResult, bool) {
	if s == nil {
		return TestInstanceRunResult{}, false
	}
	normDim := world.NormalizeDimension(dim)
	ti, ok := s.TestInstanceBlockAt(normDim, x, y, z)
	if !ok {
		return TestInstanceRunResult{}, false
	}

	minX, minY, minZ, maxX, maxY, maxZ := testInstanceBounds(ti)
	cache := s.DimensionChunks(normDim)

	// Collect all test_block entries inside the bounding box from both the store
	// and live chunk blocks.
	found := make(map[[3]int]TestBlockEntityData)
	st := s.interactive2612State()
	st.mu.Lock()
	for k, tb := range st.testBlocks {
		if k.dim == normDim && tb != nil &&
			k.x >= minX && k.x <= maxX &&
			k.y >= minY && k.y <= maxY &&
			k.z >= minZ && k.z <= maxZ {
			found[[3]int{k.x, k.y, k.z}] = *tb
		}
	}
	st.mu.Unlock()

	if cache != nil {
		vol := (maxX - minX + 1) * (maxY - minY + 1) * (maxZ - minZ + 1)
		if vol > 0 && vol <= (maxTestInstanceSize+1)*(maxTestInstanceSize+1)*(maxTestInstanceSize+1) {
			for by := minY; by <= maxY; by++ {
				if by < world.MinY || by >= world.MinY+world.WorldHeight {
					continue
				}
				for bz := minZ; bz <= maxZ; bz++ {
					for bx := minX; bx <= maxX; bx++ {
						pos := [3]int{bx, by, bz}
						if _, exists := found[pos]; exists {
							continue
						}
						bs := cache.GetBlock(bx, by, bz)
						if name, props, ok := world.BlockStateProperties(bs); ok && name == "minecraft:test_block" {
							found[pos] = TestBlockEntityData{
								Dimension: normDim,
								X:         bx,
								Y:         by,
								Z:         bz,
								Mode:      normalizeTestBlockMode(props["mode"]),
							}
						}
					}
				}
			}
		}
	}

	blocks := make([]TestBlockEntityData, 0, len(found))
	for _, tb := range found {
		blocks = append(blocks, tb)
	}
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].Y != blocks[j].Y {
			return blocks[i].Y < blocks[j].Y
		}
		if blocks[i].X != blocks[j].X {
			return blocks[i].X < blocks[j].X
		}
		return blocks[i].Z < blocks[j].Z
	})

	// Evaluate start -> log -> fail -> accept.
	res := TestInstanceRunResult{
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		TestID:    ti.TestID,
		Status:    TestInstanceStatusRunning,
	}

	var firstFailMsg string
	var firstFailPos *[3]int
	for _, tb := range blocks {
		mode := normalizeTestBlockMode(tb.Mode)
		switch mode {
		case TestBlockModeStart:
			res.StartCount++
			if tb.Message != "" {
				res.Logs = append(res.Logs, tb.Message)
			}
		case TestBlockModeLog:
			res.LogCount++
			if tb.Message != "" {
				res.Logs = append(res.Logs, tb.Message)
			}
		case TestBlockModeFail:
			res.FailCount++
			if firstFailMsg == "" {
				if strings.TrimSpace(tb.Message) != "" {
					firstFailMsg = tb.Message
				} else {
					firstFailMsg = fmt.Sprintf("Test failed at (%d, %d, %d)", tb.X, tb.Y, tb.Z)
				}
				p := [3]int{tb.X, tb.Y, tb.Z}
				firstFailPos = &p
			}
		case TestBlockModeAccept:
			res.AcceptCount++
		}
		// Mark each evaluated test block as triggered.
		tb.Triggered = true
		st.mu.Lock()
		cp := tb
		st.testBlocks[testBlockPosKey{dim: normDim, x: tb.X, y: tb.Y, z: tb.Z}] = &cp
		st.mu.Unlock()
	}

	res.Status = TestInstanceStatusFinished
	switch {
	case res.FailCount > 0:
		res.Passed = false
		res.ErrorMessage = firstFailMsg
		res.FailPos = firstFailPos
	case res.AcceptCount > 0:
		res.Passed = true
		res.ErrorMessage = ""
	case canonicalResourceName(ti.TestID) == "minecraft:always_pass":
		res.Passed = true
		res.ErrorMessage = ""
	default:
		res.Passed = false
		res.ErrorMessage = "Test did not reach an accept test block"
	}

	ti.Status = res.Status
	ti.ErrorMessage = res.ErrorMessage
	ti.Logs = append([]string(nil), res.Logs...)
	s.SetTestInstanceBlockAt(normDim, x, y, z, ti)
	return res, true
}

// ResetTestInstanceAt clears a test instance's status, error, logs, and
// restores any saved template blocks (as well as resetting Triggered on test blocks).
func (s *Server) ResetTestInstanceAt(dim string, x, y, z int) (TestInstanceBlockEntityData, bool) {
	if s == nil {
		return TestInstanceBlockEntityData{}, false
	}
	normDim := world.NormalizeDimension(dim)
	ti, ok := s.TestInstanceBlockAt(normDim, x, y, z)
	if !ok {
		return TestInstanceBlockEntityData{}, false
	}

	minX, minY, minZ, maxX, maxY, maxZ := testInstanceBounds(ti)
	st := s.interactive2612State()
	key := testBlockPosKey{dim: normDim, x: x, y: y, z: z}

	st.mu.Lock()
	tpl := st.testTemplates[key]
	for tk, tb := range st.testBlocks {
		if tk.dim == normDim && tb != nil &&
			tk.x >= minX && tk.x <= maxX &&
			tk.y >= minY && tk.y <= maxY &&
			tk.z >= minZ && tk.z <= maxZ {
			tb.Triggered = false
		}
	}
	st.mu.Unlock()

	if tpl != nil {
		if cache := s.DimensionChunks(normDim); cache != nil {
			idx := 0
			for dy := 0; dy < tpl.sizeY; dy++ {
				by := tpl.originY + dy
				for dz := 0; dz < tpl.sizeZ; dz++ {
					bz := tpl.originZ + dz
					for dx := 0; dx < tpl.sizeX; dx++ {
						bx := tpl.originX + dx
						if idx < len(tpl.blocks) && by >= world.MinY && by < world.MinY+world.WorldHeight {
							bs := tpl.blocks[idx]
							cache.SetBlock(bx, by, bz, bs)
							s.broadcastBlockUpdateInDim(normDim, bx, by, bz, bs)
						}
						idx++
					}
				}
			}
		}
	}

	ti.Status = TestInstanceStatusCleared
	ti.ErrorMessage = ""
	ti.Logs = nil
	return s.SetTestInstanceBlockAt(normDim, x, y, z, ti)
}

// SaveTestInstanceTemplateAt snapshots the blocks inside the test instance's
// bounding box so subsequent RESET actions restore them.
func (s *Server) SaveTestInstanceTemplateAt(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	ti, ok := s.TestInstanceBlockAt(normDim, x, y, z)
	if !ok {
		return false
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}
	minX, minY, minZ, maxX, maxY, maxZ := testInstanceBounds(ti)
	sx := maxX - minX + 1
	sy := maxY - minY + 1
	sz := maxZ - minZ + 1
	vol := sx * sy * sz
	if vol <= 0 || vol > (maxTestInstanceSize+1)*(maxTestInstanceSize+1)*(maxTestInstanceSize+1) {
		return false
	}
	blocks := make([]uint16, 0, vol)
	for dy := 0; dy < sy; dy++ {
		by := minY + dy
		for dz := 0; dz < sz; dz++ {
			bz := minZ + dz
			for dx := 0; dx < sx; dx++ {
				bx := minX + dx
				if by >= world.MinY && by < world.MinY+world.WorldHeight {
					blocks = append(blocks, cache.GetBlock(bx, by, bz))
				} else {
					blocks = append(blocks, 0)
				}
			}
		}
	}
	st := s.interactive2612State()
	st.mu.Lock()
	st.testTemplates[testBlockPosKey{dim: normDim, x: x, y: y, z: z}] = &savedTestTemplate{
		originX: minX,
		originY: minY,
		originZ: minZ,
		sizeX:   sx,
		sizeY:   sy,
		sizeZ:   sz,
		blocks:  blocks,
	}
	st.mu.Unlock()
	return true
}

// ClearAllTestInstances resets and clears test instance blocks in dim (within
// radius of (cx, cy, cz) when radius > 0), returning the number cleared.
func (s *Server) ClearAllTestInstances(dim string, cx, cy, cz, radius int) int {
	all := s.TestInstanceBlocksInDimension(dim)
	if len(all) == 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cleared := 0
	for _, ti := range all {
		if radius > 0 {
			dx := ti.X - cx
			dy := ti.Y - cy
			dz := ti.Z - cz
			if dx*dx+dy*dy+dz*dz > radius*radius {
				continue
			}
		}
		if _, ok := s.ResetTestInstanceAt(normDim, ti.X, ti.Y, ti.Z); ok {
			cleared++
		}
	}
	return cleared
}

// HandleTestInstanceBlockAction processes a decoded
// ServerboundTestInstanceBlockActionPacket (0x41) for session (op + Creative gated).
func (s *Server) HandleTestInstanceBlockAction(session *PlayerSession, pkt TestInstanceBlockActionPacket) error {
	if s == nil || !canPlayerEditGameMasterBlock(s, session) {
		return nil
	}
	normDim := world.DimensionOverworld
	if session != nil {
		normDim = world.NormalizeDimension(session.Dimension())
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil || pkt.Y < world.MinY || pkt.Y >= world.MinY+world.WorldHeight {
		return nil
	}
	if !isTestInstanceBlockState(cache.GetBlock(pkt.X, pkt.Y, pkt.Z)) {
		return nil
	}

	sendStatus := func(text string, ti TestInstanceBlockEntityData) {
		if session == nil {
			return
		}
		sz := [3]int{ti.SizeX, ti.SizeY, ti.SizeZ}
		_ = s.SendPacketToPlayer(session, protocol.PlayTestInstanceBlockStatus, EncodeTestInstanceBlockStatusPacket(text, &sz))
	}

	switch pkt.Action {
	case TestInstanceActionInit:
		data := pkt.Data
		data.Status = TestInstanceStatusCleared
		data.ErrorMessage = ""
		updated, _ := s.SetTestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z, data)
		sendStatus("Initialized", updated)

	case TestInstanceActionQuery:
		ti, _ := s.TestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z)
		statusText := ti.Status
		if ti.ErrorMessage != "" {
			statusText = ti.ErrorMessage
		}
		sendStatus(statusText, ti)

	case TestInstanceActionSet:
		updated, _ := s.SetTestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z, pkt.Data)
		sendStatus("Updated", updated)

	case TestInstanceActionReset:
		updated, _ := s.ResetTestInstanceAt(normDim, pkt.X, pkt.Y, pkt.Z)
		sendStatus("Reset", updated)
		if session != nil {
			_ = s.SendSystemChat(session, fmt.Sprintf("Reset test instance at (%d, %d, %d)", pkt.X, pkt.Y, pkt.Z))
		}

	case TestInstanceActionSave:
		updated, _ := s.SetTestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z, pkt.Data)
		s.SaveTestInstanceTemplateAt(normDim, pkt.X, pkt.Y, pkt.Z)
		sendStatus("Saved", updated)
		if session != nil {
			_ = s.SendSystemChat(session, fmt.Sprintf("Saved test structure at (%d, %d, %d)", pkt.X, pkt.Y, pkt.Z))
		}

	case TestInstanceActionExport:
		ti, _ := s.TestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z)
		if pkt.Data.TestID != "" || pkt.Data.SizeX > 0 {
			ti, _ = s.SetTestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z, pkt.Data)
		}
		s.SaveTestInstanceTemplateAt(normDim, pkt.X, pkt.Y, pkt.Z)
		sendStatus("Exported", ti)
		if session != nil {
			_ = s.SendSystemChat(session, fmt.Sprintf("Exported test %q (%dx%dx%d)", ti.TestID, ti.SizeX, ti.SizeY, ti.SizeZ))
		}

	case TestInstanceActionRun:
		if pkt.Data.TestID != "" || pkt.Data.SizeX > 0 || pkt.Data.SizeY > 0 || pkt.Data.SizeZ > 0 {
			_, _ = s.SetTestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z, pkt.Data)
		}
		res, ok := s.RunTestInstanceAt(normDim, pkt.X, pkt.Y, pkt.Z)
		if !ok {
			return nil
		}
		ti, _ := s.TestInstanceBlockAt(normDim, pkt.X, pkt.Y, pkt.Z)
		if res.Passed {
			sendStatus("Passed", ti)
			if session != nil {
				_ = s.SendSystemChat(session, fmt.Sprintf("Test %s passed!", testDisplayName(res.TestID, res.X, res.Y, res.Z)))
			}
		} else {
			sendStatus(res.ErrorMessage, ti)
			if session != nil {
				if res.FailPos != nil {
					_ = s.SendPacketToPlayer(session, protocol.PlayGameTestHighlightPos, EncodeGameTestHighlightPosPacket(
						res.FailPos[0], res.FailPos[1], res.FailPos[2],
						res.FailPos[0]-res.X, res.FailPos[1]-res.Y, res.FailPos[2]-res.Z,
					))
				}
				_ = s.SendSystemChat(session, fmt.Sprintf("Test %s failed: %s", testDisplayName(res.TestID, res.X, res.Y, res.Z), res.ErrorMessage))
			}
		}
	}
	return nil
}

func testDisplayName(testID string, x, y, z int) string {
	if strings.TrimSpace(testID) != "" {
		return testID
	}
	return fmt.Sprintf("(%d,%d,%d)", x, y, z)
}

// ============================================================================
// 3. 26.1.2 Debug Subscription Overlays (PlayDebugSubscriptionRequestSB, 0x17)
// ============================================================================

// EncodeDebugSubscriptionRequestPacket encodes a protocol 775
// ServerboundDebugSubscriptionRequestPacket (0x17): VarInt count + array of
// VarInt BuiltInRegistries.DEBUG_SUBSCRIPTION IDs.
func EncodeDebugSubscriptionRequestPacket(ids []int32) []byte {
	w := protocol.NewWriter(4 + len(ids)*2)
	w.VarInt(int32(len(ids)))
	for _, id := range ids {
		w.VarInt(id)
	}
	return w.Bytes()
}

// DecodeDebugSubscriptionRequestPacket decodes a protocol 775
// ServerboundDebugSubscriptionRequestPacket (0x17).
func DecodeDebugSubscriptionRequestPacket(r *protocol.Reader) ([]int32, error) {
	if r == nil {
		return nil, errors.New("debug_subscription_request: nil reader")
	}
	count, err := r.VarInt()
	if err != nil {
		return nil, fmt.Errorf("debug_subscription_request: read count: %w", err)
	}
	if count < 0 || count > maxDebugSubscriptionsPerRequest {
		return nil, fmt.Errorf("debug_subscription_request: invalid count %d", count)
	}
	seen := make(map[int32]bool, count)
	out := make([]int32, 0, count)
	for i := int32(0); i < count; i++ {
		id, err := r.VarInt()
		if err != nil {
			return nil, fmt.Errorf("debug_subscription_request: read id[%d]: %w", i, err)
		}
		if id < 0 {
			return nil, fmt.Errorf("debug_subscription_request: negative subscription id %d", id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// HandleDebugSubscriptionRequestPacket decodes and handles a protocol 775
// PlayDebugSubscriptionRequestSB (0x17) packet for session.
func (s *Server) HandleDebugSubscriptionRequestPacket(session *PlayerSession, r *protocol.Reader) error {
	ids, err := DecodeDebugSubscriptionRequestPacket(r)
	if err != nil {
		return err
	}
	return s.HandleDebugSubscriptionRequest(session, ids)
}

// HandleDebugSubscriptionRequest updates session's active debug subscriptions
// (op-gated, matching vanilla ServerGamePacketListenerImpl.handleDebugSubscriptionRequest)
// and emits an initial debug overlay snapshot when subscriptions are active.
func (s *Server) HandleDebugSubscriptionRequest(session *PlayerSession, ids []int32) error {
	if s == nil || session == nil {
		return nil
	}
	// Vanilla op-gate: non-operators cannot subscribe to server debug feeds.
	if !s.HasAdminPermission(session) {
		return nil
	}
	dedup := make([]int32, 0, len(ids))
	seen := make(map[int32]bool, len(ids))
	for _, id := range ids {
		if id < 0 || seen[id] {
			continue
		}
		seen[id] = true
		dedup = append(dedup, id)
	}
	sort.Slice(dedup, func(i, j int) bool { return dedup[i] < dedup[j] })

	key := makeInteractivePlayerKey(session)
	st := s.interactive2612State()
	st.mu.Lock()
	if len(dedup) == 0 {
		delete(st.debugSubs, key)
	} else {
		st.debugSubs[key] = dedup
	}
	st.mu.Unlock()

	if len(dedup) > 0 {
		_, _ = s.SendDebugSubscriptionUpdate(session)
	}
	return nil
}

// PlayerDebugSubscriptions returns a sorted copy of session's active debug
// subscription registry IDs.
func (s *Server) PlayerDebugSubscriptions(session *PlayerSession) []int32 {
	if s == nil || session == nil {
		return nil
	}
	st := s.peekInteractive2612State()
	if st == nil {
		return nil
	}
	key := makeInteractivePlayerKey(session)
	st.mu.Lock()
	src := st.debugSubs[key]
	if len(src) == 0 {
		st.mu.Unlock()
		return nil
	}
	out := make([]int32, len(src))
	copy(out, src)
	st.mu.Unlock()
	return out
}

// DebugPOISnapshot captures one Point of Interest for debug overlays.
type DebugPOISnapshot struct {
	X, Y, Z     int
	Type        string
	FreeTickets int32
}

// DebugChunkTicketSnapshot captures active chunk tickets for one chunk.
type DebugChunkTicketSnapshot struct {
	ChunkX         int32
	ChunkZ         int32
	EffectiveLevel int
	Tickets        []ChunkTicket
}

// DebugRaidSnapshot captures one active raid for debug overlays.
type DebugRaidSnapshot struct {
	ID            int32
	CenterX       float64
	CenterY       float64
	CenterZ       float64
	Status        RaidStatus
	GroupsSpawned int
	TotalWaves    int
	ActiveRaiders int
}

// DebugBeehiveSnapshot captures one active beehive/bee_nest for debug overlays.
type DebugBeehiveSnapshot struct {
	X, Y, Z       int
	BlockName     string
	OccupantCount int
	HoneyLevel    int
	Sedated       bool
	HasFlower     bool
	FlowerPos     [3]int
}

// DebugEntityPathSnapshot captures one active mob navigation path for debug overlays.
type DebugEntityPathSnapshot struct {
	EntityID     int32
	Waypoints    []PathNode
	CurrentIndex int
	TargetX      float64
	TargetY      float64
	TargetZ      float64
	ReachedGoal  bool
}

// DebugSubscriptionSnapshot is a structured point-in-time snapshot of all
// subscribed debug overlays for a player session.
type DebugSubscriptionSnapshot struct {
	Dimension     string
	GameTime      int64
	Subscriptions []int32
	POIs          []DebugPOISnapshot
	ChunkTickets  []DebugChunkTicketSnapshot
	Raids         []DebugRaidSnapshot
	Beehives      []DebugBeehiveSnapshot
	Paths         []DebugEntityPathSnapshot
}

// SetMobCachedPath stores a cached 3D path on the server's EntityTracker for
// entityID so pathfinding AI and debug overlays can observe it.
func (s *Server) SetMobCachedPath(entityID int32, path MobPath) {
	if s == nil || entityID <= 0 {
		return
	}
	tr := s.entityTracker()
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if tr.mobStates == nil {
		tr.mobStates = make(map[int32]*mobMemory)
	}
	mem := tr.mobStates[entityID]
	if mem == nil {
		mem = &mobMemory{}
		tr.mobStates[entityID] = mem
	}
	cp := path
	cp.Nodes = append([]PathNode(nil), path.Nodes...)
	mem.cachedPath = cp
	tr.mu.Unlock()
}

// BuildDebugSubscriptionSnapshot constructs a structured snapshot of active
// POIs, chunk tickets, raids, beehives, and mob pathfinding matching session's
// current debug subscriptions.
func (s *Server) BuildDebugSubscriptionSnapshot(session *PlayerSession) DebugSubscriptionSnapshot {
	if s == nil || session == nil {
		return DebugSubscriptionSnapshot{}
	}
	subs := s.PlayerDebugSubscriptions(session)
	dim := world.NormalizeDimension(session.Dimension())
	gt, _ := s.WorldTime()
	snap := DebugSubscriptionSnapshot{
		Dimension:     dim,
		GameTime:      gt,
		Subscriptions: subs,
	}
	if len(subs) == 0 {
		return snap
	}
	subSet := make(map[int32]bool, len(subs))
	for _, id := range subs {
		subSet[id] = true
	}

	// 1. POIs.
	if subSet[DebugSubPOIs] || subSet[DebugSubVillageSections] {
		pois := s.POIsInDimension(dim)
		snap.POIs = make([]DebugPOISnapshot, 0, len(pois))
		for _, rec := range pois {
			snap.POIs = append(snap.POIs, DebugPOISnapshot{
				X:           int(rec.X),
				Y:           int(rec.Y),
				Z:           int(rec.Z),
				Type:        rec.Type,
				FreeTickets: rec.FreeTickets,
			})
		}
	}

	// 2. Chunk tickets.
	if subSet[DebugSubChunkTickets] || subSet[DebugSubDedicatedServerTickTime] {
		chunks := s.ActiveTicketedChunks(dim)
		snap.ChunkTickets = make([]DebugChunkTicketSnapshot, 0, len(chunks))
		for _, cc := range chunks {
			tks := s.ChunkTicketsAt(dim, cc[0], cc[1])
			eff := s.EffectiveChunkTicketLevel(dim, cc[0], cc[1])
			snap.ChunkTickets = append(snap.ChunkTickets, DebugChunkTicketSnapshot{
				ChunkX:         cc[0],
				ChunkZ:         cc[1],
				EffectiveLevel: eff,
				Tickets:        tks,
			})
		}
	}

	// 3. Raids.
	if subSet[DebugSubRaids] {
		raids := s.ActiveRaids()
		for _, r := range raids {
			if r == nil || world.NormalizeDimension(r.Dimension) != dim {
				continue
			}
			activeRaiders := 0
			for _, rs := range r.Raiders {
				if rs != nil {
					activeRaiders++
				}
			}
			snap.Raids = append(snap.Raids, DebugRaidSnapshot{
				ID:            r.ID,
				CenterX:       r.CenterX,
				CenterY:       r.CenterY,
				CenterZ:       r.CenterZ,
				Status:        r.Status,
				GroupsSpawned: r.GroupsSpawned,
				TotalWaves:    r.TotalWaves,
				ActiveRaiders: activeRaiders,
			})
		}
	}

	// 4. Beehives.
	if subSet[DebugSubBeeHives] || subSet[DebugSubBees] {
		beeManagersMu.Lock()
		mgr := beeManagers[s]
		beeManagersMu.Unlock()
		if mgr != nil {
			type rawHive struct {
				x, y, z   int
				blockName string
				occCount  int
				hasFlower bool
				flowerPos [3]int
			}
			var hives []rawHive
			mgr.mu.RLock()
			for _, h := range mgr.hives {
				if h == nil || world.NormalizeDimension(h.Dimension) != dim {
					continue
				}
				rh := rawHive{
					x:         h.X,
					y:         h.Y,
					z:         h.Z,
					blockName: h.BlockName,
					occCount:  len(h.Occupants),
				}
				if h.FlowerPos != nil {
					rh.hasFlower = true
					rh.flowerPos = *h.FlowerPos
				}
				hives = append(hives, rh)
			}
			mgr.mu.RUnlock()
			sort.Slice(hives, func(i, j int) bool {
				if hives[i].x != hives[j].x {
					return hives[i].x < hives[j].x
				}
				if hives[i].y != hives[j].y {
					return hives[i].y < hives[j].y
				}
				return hives[i].z < hives[j].z
			})
			snap.Beehives = make([]DebugBeehiveSnapshot, 0, len(hives))
			for _, h := range hives {
				snap.Beehives = append(snap.Beehives, DebugBeehiveSnapshot{
					X:             h.x,
					Y:             h.y,
					Z:             h.z,
					BlockName:     h.blockName,
					OccupantCount: h.occCount,
					HoneyLevel:    s.BeehiveHoneyLevelAt(dim, h.x, h.y, h.z),
					Sedated:       s.IsBeehiveSmokedByCampfire(dim, h.x, h.y, h.z),
					HasFlower:     h.hasFlower,
					FlowerPos:     h.flowerPos,
				})
			}
		}
	}

	// 5. Mob pathfinding.
	if subSet[DebugSubEntityPaths] || subSet[DebugSubBrains] {
		if v, ok := serverTrackers.Load(s); ok {
			tr := v.(*EntityTracker)
			tr.mu.Lock()
			for entID, mem := range tr.mobStates {
				if mem == nil {
					continue
				}
				nodes := mem.cachedPath.Nodes
				idx := mem.cachedPath.Index
				tx, ty, tz := mem.cachedPath.TargetX, mem.cachedPath.TargetY, mem.cachedPath.TargetZ
				reached := mem.cachedPath.ReachedGoal
				if len(nodes) == 0 && len(mem.waypoints) > 0 {
					nodes = mem.waypoints
					idx = mem.waypointIdx
					tx, ty, tz = mem.goalX, mem.goalY, mem.goalZ
				}
				if len(nodes) == 0 {
					continue
				}
				if s.entities != nil {
					if ent := s.entities.Get(entID); ent != nil && ent.EffectiveDimension() != dim {
						continue
					}
				}
				wpCopy := make([]PathNode, len(nodes))
				copy(wpCopy, nodes)
				snap.Paths = append(snap.Paths, DebugEntityPathSnapshot{
					EntityID:     entID,
					Waypoints:    wpCopy,
					CurrentIndex: idx,
					TargetX:      tx,
					TargetY:      ty,
					TargetZ:      tz,
					ReachedGoal:  reached,
				})
			}
			tr.mu.Unlock()
			sort.Slice(snap.Paths, func(i, j int) bool {
				return snap.Paths[i].EntityID < snap.Paths[j].EntityID
			})
		}
	}

	return snap
}

// EncodeDebugEventPacket encodes ClientboundDebugEventPacket (0x1d, protocol 775):
// VarInt(subscriptionID) + structured event payload.
func EncodeDebugEventPacket(subscriptionID int32, payload []byte) []byte {
	w := protocol.NewWriter(4 + len(payload))
	w.VarInt(subscriptionID)
	w.Raw(payload)
	return w.Bytes()
}

// DecodeDebugEventPacket decodes ClientboundDebugEventPacket (0x1d, protocol 775).
func DecodeDebugEventPacket(data []byte) (subscriptionID int32, payload []byte, err error) {
	r := protocol.NewReader(data)
	id, err := r.VarInt()
	if err != nil {
		return 0, nil, fmt.Errorf("debug_event: read subscription id: %w", err)
	}
	rem := r.Remaining()
	out := make([]byte, rem)
	for i := 0; i < rem; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		out[i] = b
	}
	return id, out, nil
}

// EncodeDebugBlockValuePacket encodes ClientboundDebugBlockValuePacket (0x1a):
// BlockPos + VarInt(subscriptionID) + Bool(present) + optional payload.
func EncodeDebugBlockValuePacket(x, y, z int, subscriptionID int32, present bool, payload []byte) []byte {
	w := protocol.NewWriter(16 + len(payload))
	w.Position(x, y, z)
	w.VarInt(subscriptionID)
	w.Bool(present)
	if present {
		w.Raw(payload)
	}
	return w.Bytes()
}

// EncodeDebugChunkValuePacket encodes ClientboundDebugChunkValuePacket (0x1b):
// Int32(cz) + Int32(cx) (ChunkPos long) + VarInt(subscriptionID) + Bool(present) + optional payload.
func EncodeDebugChunkValuePacket(cx, cz int32, subscriptionID int32, present bool, payload []byte) []byte {
	w := protocol.NewWriter(16 + len(payload))
	w.Int32(cz)
	w.Int32(cx)
	w.VarInt(subscriptionID)
	w.Bool(present)
	if present {
		w.Raw(payload)
	}
	return w.Bytes()
}

// EncodeDebugEntityValuePacket encodes ClientboundDebugEntityValuePacket (0x1c):
// VarInt(entityID) + VarInt(subscriptionID) + Bool(present) + optional payload.
func EncodeDebugEntityValuePacket(entityID, subscriptionID int32, present bool, payload []byte) []byte {
	w := protocol.NewWriter(12 + len(payload))
	w.VarInt(entityID)
	w.VarInt(subscriptionID)
	w.Bool(present)
	if present {
		w.Raw(payload)
	}
	return w.Bytes()
}

// EncodeDebugPOIsPayload encodes a structured POI debug payload.
func EncodeDebugPOIsPayload(pois []DebugPOISnapshot) []byte {
	w := protocol.NewWriter(4 + len(pois)*24)
	w.VarInt(int32(len(pois)))
	for _, p := range pois {
		w.Position(p.X, p.Y, p.Z)
		w.String(p.Type)
		w.VarInt(p.FreeTickets)
	}
	return w.Bytes()
}

// DecodeDebugPOIsPayload decodes a structured POI debug payload.
func DecodeDebugPOIsPayload(data []byte) ([]DebugPOISnapshot, error) {
	r := protocol.NewReader(data)
	n, err := r.VarInt()
	if err != nil || n < 0 {
		return nil, fmt.Errorf("debug_pois: invalid count %d: %w", n, err)
	}
	out := make([]DebugPOISnapshot, 0, n)
	for i := int32(0); i < n; i++ {
		x, y, z, err := r.Position()
		if err != nil {
			return nil, err
		}
		typ, err := r.String()
		if err != nil {
			return nil, err
		}
		free, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		out = append(out, DebugPOISnapshot{X: x, Y: y, Z: z, Type: typ, FreeTickets: free})
	}
	return out, nil
}

// EncodeDebugChunkTicketsPayload encodes a structured chunk tickets debug payload.
func EncodeDebugChunkTicketsPayload(chunks []DebugChunkTicketSnapshot) []byte {
	w := protocol.NewWriter(4 + len(chunks)*24)
	w.VarInt(int32(len(chunks)))
	for _, c := range chunks {
		w.Int32(c.ChunkX)
		w.Int32(c.ChunkZ)
		w.VarInt(int32(c.EffectiveLevel))
		w.VarInt(int32(len(c.Tickets)))
		for _, tk := range c.Tickets {
			w.String(tk.Type)
			w.VarInt(int32(tk.Level))
			w.VarLong(tk.RemainingTicks)
		}
	}
	return w.Bytes()
}

// DecodeDebugChunkTicketsPayload decodes a structured chunk tickets debug payload.
func DecodeDebugChunkTicketsPayload(data []byte) ([]DebugChunkTicketSnapshot, error) {
	r := protocol.NewReader(data)
	n, err := r.VarInt()
	if err != nil || n < 0 {
		return nil, fmt.Errorf("debug_chunk_tickets: invalid count %d: %w", n, err)
	}
	out := make([]DebugChunkTicketSnapshot, 0, n)
	for i := int32(0); i < n; i++ {
		cx, err := r.Int32()
		if err != nil {
			return nil, err
		}
		cz, err := r.Int32()
		if err != nil {
			return nil, err
		}
		eff, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		tCount, err := r.VarInt()
		if err != nil || tCount < 0 {
			return nil, fmt.Errorf("debug_chunk_tickets: invalid ticket count %d: %w", tCount, err)
		}
		tickets := make([]ChunkTicket, 0, tCount)
		for j := int32(0); j < tCount; j++ {
			typ, err := r.String()
			if err != nil {
				return nil, err
			}
			lvl, err := r.VarInt()
			if err != nil {
				return nil, err
			}
			ttl, err := r.VarLong()
			if err != nil {
				return nil, err
			}
			tickets = append(tickets, ChunkTicket{Type: typ, Level: int(lvl), RemainingTicks: ttl})
		}
		out = append(out, DebugChunkTicketSnapshot{
			ChunkX:         cx,
			ChunkZ:         cz,
			EffectiveLevel: int(eff),
			Tickets:        tickets,
		})
	}
	return out, nil
}

// EncodeDebugRaidsPayload encodes a structured active raids debug payload.
func EncodeDebugRaidsPayload(raids []DebugRaidSnapshot) []byte {
	w := protocol.NewWriter(4 + len(raids)*40)
	w.VarInt(int32(len(raids)))
	for _, rd := range raids {
		w.VarInt(rd.ID)
		w.Float64(rd.CenterX)
		w.Float64(rd.CenterY)
		w.Float64(rd.CenterZ)
		w.String(string(rd.Status))
		w.VarInt(int32(rd.GroupsSpawned))
		w.VarInt(int32(rd.TotalWaves))
		w.VarInt(int32(rd.ActiveRaiders))
	}
	return w.Bytes()
}

// DecodeDebugRaidsPayload decodes a structured active raids debug payload.
func DecodeDebugRaidsPayload(data []byte) ([]DebugRaidSnapshot, error) {
	r := protocol.NewReader(data)
	n, err := r.VarInt()
	if err != nil || n < 0 {
		return nil, fmt.Errorf("debug_raids: invalid count %d: %w", n, err)
	}
	out := make([]DebugRaidSnapshot, 0, n)
	for i := int32(0); i < n; i++ {
		id, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		cx, err := r.Float64()
		if err != nil {
			return nil, err
		}
		cy, err := r.Float64()
		if err != nil {
			return nil, err
		}
		cz, err := r.Float64()
		if err != nil {
			return nil, err
		}
		st, err := r.String()
		if err != nil {
			return nil, err
		}
		gs, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		tw, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		ar, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		out = append(out, DebugRaidSnapshot{
			ID:            id,
			CenterX:       cx,
			CenterY:       cy,
			CenterZ:       cz,
			Status:        RaidStatus(st),
			GroupsSpawned: int(gs),
			TotalWaves:    int(tw),
			ActiveRaiders: int(ar),
		})
	}
	return out, nil
}

// EncodeDebugBeehivesPayload encodes a structured beehives debug payload.
func EncodeDebugBeehivesPayload(hives []DebugBeehiveSnapshot) []byte {
	w := protocol.NewWriter(4 + len(hives)*32)
	w.VarInt(int32(len(hives)))
	for _, h := range hives {
		w.Position(h.X, h.Y, h.Z)
		w.String(h.BlockName)
		w.VarInt(int32(h.OccupantCount))
		w.VarInt(int32(h.HoneyLevel))
		w.Bool(h.Sedated)
		w.Bool(h.HasFlower)
		if h.HasFlower {
			w.Position(h.FlowerPos[0], h.FlowerPos[1], h.FlowerPos[2])
		}
	}
	return w.Bytes()
}

// DecodeDebugBeehivesPayload decodes a structured beehives debug payload.
func DecodeDebugBeehivesPayload(data []byte) ([]DebugBeehiveSnapshot, error) {
	r := protocol.NewReader(data)
	n, err := r.VarInt()
	if err != nil || n < 0 {
		return nil, fmt.Errorf("debug_beehives: invalid count %d: %w", n, err)
	}
	out := make([]DebugBeehiveSnapshot, 0, n)
	for i := int32(0); i < n; i++ {
		x, y, z, err := r.Position()
		if err != nil {
			return nil, err
		}
		bname, err := r.String()
		if err != nil {
			return nil, err
		}
		occ, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		honey, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		sed, err := r.Bool()
		if err != nil {
			return nil, err
		}
		hasFl, err := r.Bool()
		if err != nil {
			return nil, err
		}
		var flPos [3]int
		if hasFl {
			fx, fy, fz, err := r.Position()
			if err != nil {
				return nil, err
			}
			flPos = [3]int{fx, fy, fz}
		}
		out = append(out, DebugBeehiveSnapshot{
			X:             x,
			Y:             y,
			Z:             z,
			BlockName:     bname,
			OccupantCount: int(occ),
			HoneyLevel:    int(honey),
			Sedated:       sed,
			HasFlower:     hasFl,
			FlowerPos:     flPos,
		})
	}
	return out, nil
}

// EncodeDebugEntityPathsPayload encodes a structured entity pathfinding debug payload.
func EncodeDebugEntityPathsPayload(paths []DebugEntityPathSnapshot) []byte {
	w := protocol.NewWriter(4 + len(paths)*48)
	w.VarInt(int32(len(paths)))
	for _, p := range paths {
		w.VarInt(p.EntityID)
		w.VarInt(int32(p.CurrentIndex))
		w.Float64(p.TargetX)
		w.Float64(p.TargetY)
		w.Float64(p.TargetZ)
		w.Bool(p.ReachedGoal)
		w.VarInt(int32(len(p.Waypoints)))
		for _, wp := range p.Waypoints {
			w.Position(wp.X, wp.Y, wp.Z)
		}
	}
	return w.Bytes()
}

// DecodeDebugEntityPathsPayload decodes a structured entity pathfinding debug payload.
func DecodeDebugEntityPathsPayload(data []byte) ([]DebugEntityPathSnapshot, error) {
	r := protocol.NewReader(data)
	n, err := r.VarInt()
	if err != nil || n < 0 {
		return nil, fmt.Errorf("debug_entity_paths: invalid count %d: %w", n, err)
	}
	out := make([]DebugEntityPathSnapshot, 0, n)
	for i := int32(0); i < n; i++ {
		entID, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		curIdx, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		tx, err := r.Float64()
		if err != nil {
			return nil, err
		}
		ty, err := r.Float64()
		if err != nil {
			return nil, err
		}
		tz, err := r.Float64()
		if err != nil {
			return nil, err
		}
		reached, err := r.Bool()
		if err != nil {
			return nil, err
		}
		wpCount, err := r.VarInt()
		if err != nil || wpCount < 0 {
			return nil, fmt.Errorf("debug_entity_paths: invalid waypoint count %d: %w", wpCount, err)
		}
		wps := make([]PathNode, 0, wpCount)
		for j := int32(0); j < wpCount; j++ {
			wx, wy, wz, err := r.Position()
			if err != nil {
				return nil, err
			}
			wps = append(wps, PathNode{X: wx, Y: wy, Z: wz})
		}
		out = append(out, DebugEntityPathSnapshot{
			EntityID:     entID,
			Waypoints:    wps,
			CurrentIndex: int(curIdx),
			TargetX:      tx,
			TargetY:      ty,
			TargetZ:      tz,
			ReachedGoal:  reached,
		})
	}
	return out, nil
}

// SendDebugSubscriptionUpdate builds a fresh debug snapshot for session and
// emits structured protocol 775 PlayDebugEventCB (0x1d) packets for each
// subscribed overlay category (POIs, chunk tickets, raids, beehives, pathfinding).
func (s *Server) SendDebugSubscriptionUpdate(session *PlayerSession) (int, error) {
	if s == nil || session == nil {
		return 0, nil
	}
	if !s.HasAdminPermission(session) {
		return 0, nil
	}
	snap := s.BuildDebugSubscriptionSnapshot(session)
	if len(snap.Subscriptions) == 0 {
		return 0, nil
	}
	subSet := make(map[int32]bool, len(snap.Subscriptions))
	for _, id := range snap.Subscriptions {
		subSet[id] = true
	}

	sent := 0
	sendEvent := func(subID int32, payload []byte) error {
		if err := s.SendPacketToPlayer(session, PlayDebugEventCB, EncodeDebugEventPacket(subID, payload)); err != nil {
			return err
		}
		sent++
		return nil
	}

	if subSet[DebugSubPOIs] || subSet[DebugSubVillageSections] {
		if err := sendEvent(DebugSubPOIs, EncodeDebugPOIsPayload(snap.POIs)); err != nil {
			return sent, err
		}
	}
	if subSet[DebugSubChunkTickets] || subSet[DebugSubDedicatedServerTickTime] {
		if err := sendEvent(DebugSubChunkTickets, EncodeDebugChunkTicketsPayload(snap.ChunkTickets)); err != nil {
			return sent, err
		}
	}
	if subSet[DebugSubRaids] {
		if err := sendEvent(DebugSubRaids, EncodeDebugRaidsPayload(snap.Raids)); err != nil {
			return sent, err
		}
	}
	if subSet[DebugSubBeeHives] || subSet[DebugSubBees] {
		if err := sendEvent(DebugSubBeeHives, EncodeDebugBeehivesPayload(snap.Beehives)); err != nil {
			return sent, err
		}
	}
	if subSet[DebugSubEntityPaths] || subSet[DebugSubBrains] {
		if err := sendEvent(DebugSubEntityPaths, EncodeDebugEntityPathsPayload(snap.Paths)); err != nil {
			return sent, err
		}
	}
	return sent, nil
}
