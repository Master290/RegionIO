package network

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
)

// handler drives one connection through its state machine until it closes.
// It is owned by a single goroutine (the read loop); play-phase chunk streaming
// is delegated to a background streamer goroutine.
type handler struct {
	conn *Conn
	srv  *server.Server
	log  *slog.Logger

	// ctx is the connection lifetime context, set in serve(). It cancels when
	// the read loop ends, stopping the streamer and any derived work.
	ctx context.Context

	// Background chunk streamer (Play phase). requestRecenter pushes here.
	streamer *streamer
	// viewDistance is the client's requested view distance (from
	// client_information), clamped; used to size the streamer.
	viewDistance    int
	session         *server.PlayerSession
	knownPlayers    map[[16]byte]bool
	knownEntities   map[int32]visibleEntity
	entitySyncMu    sync.Mutex
	spawnY          float64
	protocolVersion int32
	handshakeIntent int32
	cookies         map[string][]byte
	clientInfo      server.ClientInformationState
	hasClientInfo   bool
	lastPackID      [16]byte
	lastPackAction  int32
	hasPackStatus   bool

	stopTickLoopOnce  sync.Once
	tickLoopCtrl      *serverTickController
	tickLoopStopAfter func() bool

	keepAliveMu      sync.Mutex
	keepAlivePending bool
	keepAliveID      int64
	keepAliveSent    time.Time

	rateLimitMaxPerSec int
	rateWindowStart    time.Time
	ratePacketCount    int
	chatRateLimit      bool
	chatSpamPoints     int
	lastChatAt         time.Time

	statusRequested bool
	statusDone      bool

	handshakePhaseTimeout time.Duration
	loginPhaseTimeout     time.Duration
	configPhaseTimeout    time.Duration
	phaseTimer            *time.Timer
	phaseTimerGroup       uint8

	// Creative inventory state for block placement.
	heldSlot int32    // selected hotbar index (0-8)
	hotbar   [9]int32 // item network IDs per hotbar slot (-1 = empty)
}

const (
	maxHandshakeAddrLen  = 255
	handshakePhaseWindow = 10 * time.Second
	loginPhaseWindow     = 30 * time.Second
	configPhaseWindow    = 60 * time.Second
)

const (
	phaseGroupNone uint8 = iota
	phaseGroupHandshakeStatus
	phaseGroupLogin
	phaseGroupConfig
)

var (
	// ErrPacketRateLimitExceeded is returned when a connection exceeds its configured packet rate limit.
	ErrPacketRateLimitExceeded = errors.New("network: packet rate limit exceeded")
	// ErrChatSpamDisconnect is returned when a player exceeds the vanilla chat/command spam threshold.
	ErrChatSpamDisconnect = errors.New("network: disconnect.spam")
)

func (h *handler) phaseTimeoutForState(s protocol.State) (uint8, time.Duration) {
	switch s {
	case protocol.StateHandshaking, protocol.StateStatus:
		d := handshakePhaseWindow
		if h.handshakePhaseTimeout > 0 {
			d = h.handshakePhaseTimeout
		}
		return phaseGroupHandshakeStatus, d
	case protocol.StateLogin:
		d := loginPhaseWindow
		if h.loginPhaseTimeout > 0 {
			d = h.loginPhaseTimeout
		}
		return phaseGroupLogin, d
	case protocol.StateConfiguration:
		d := configPhaseWindow
		if h.configPhaseTimeout > 0 {
			d = h.configPhaseTimeout
		}
		return phaseGroupConfig, d
	default:
		return phaseGroupNone, 0
	}
}

func (h *handler) updatePhaseDeadline(state protocol.State) {
	group, d := h.phaseTimeoutForState(state)
	if group == h.phaseTimerGroup {
		return
	}
	h.stopPhaseTimer()
	h.phaseTimerGroup = group
	if group == phaseGroupNone || d <= 0 || h.conn == nil {
		return
	}
	conn := h.conn
	h.phaseTimer = time.AfterFunc(d, func() {
		conn.abort()
	})
}

func (h *handler) stopPhaseTimer() {
	if h.phaseTimer != nil {
		h.phaseTimer.Stop()
		h.phaseTimer = nil
	}
	h.phaseTimerGroup = phaseGroupNone
}

func (h *handler) checkPacketRateLimit(now time.Time) error {
	if h == nil {
		return nil
	}
	limit := h.rateLimitMaxPerSec
	if limit == 0 && h.srv != nil {
		limit = h.srv.Config().RateLimit
	}
	if limit <= 0 {
		return nil
	}
	if h.rateWindowStart.IsZero() || now.Sub(h.rateWindowStart) >= time.Second {
		h.rateWindowStart = now
		h.ratePacketCount = 0
	}
	h.ratePacketCount++
	if h.ratePacketCount > limit {
		if h.conn != nil && h.conn.State() == protocol.StatePlay {
			_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("disconnect.exceeded_packet_rate")))
		}
		return ErrPacketRateLimitExceeded
	}
	return nil
}

func (h *handler) checkChatRateLimit(now time.Time) error {
	if h == nil || !h.chatRateLimit {
		return nil
	}
	// Vanilla ServerGamePacketListenerImpl.detectRateSpam exempts operators from
	// disconnect.spam.
	if h.srv != nil && h.session != nil && h.srv.IsOp(h.session.Profile.Name) {
		return nil
	}
	if !h.lastChatAt.IsZero() {
		elapsedTicks := int(now.Sub(h.lastChatAt) / (50 * time.Millisecond))
		if elapsedTicks > 0 {
			h.chatSpamPoints -= elapsedTicks
			if h.chatSpamPoints < 0 {
				h.chatSpamPoints = 0
			}
		}
	}
	h.lastChatAt = now
	h.chatSpamPoints += 20
	if h.chatSpamPoints > 200 {
		if h.conn != nil && h.conn.State() == protocol.StatePlay {
			_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("disconnect.spam")))
		}
		return ErrChatSpamDisconnect
	}
	return nil
}

// serve runs the read/dispatch loop for a single connection. It owns the
// streamer's lifecycle: the streamer context is cancelled when this loop exits,
// stopping generation and sending so no goroutine outlives the connection.
func (h *handler) serve() {
	defer h.conn.Close()
	defer h.stopPhaseTimer()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // stops the streamer when the read loop ends
	defer h.releaseServerTickLoop()
	h.ctx = ctx

	defer func() {
		if h.srv != nil {
			h.srv.UnregisterPlayer(h.session)
		}
	}()

	h.updatePhaseDeadline(h.conn.State())

	for {
		pkt, err := h.conn.ReadPacket()
		if err != nil {
			if h.log != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				h.log.Debug("connection closed", "err", err)
			}
			return
		}

		if err := h.dispatch(pkt); err != nil {
			if h.log != nil {
				h.log.Debug("dispatch error", "state", h.conn.State(), "id", pkt.ID, "err", err)
			}
			return
		}
		if h.statusDone {
			return
		}
		h.updatePhaseDeadline(h.conn.State())
	}
}

// dispatch routes a packet to the handler for the current state. The Play
// handler reads h.ctx (the connection lifetime context) to launch the streamer.
func (h *handler) dispatch(pkt protocol.Packet) error {
	switch h.conn.State() {
	case protocol.StateHandshaking:
		return h.handleHandshake(pkt)
	case protocol.StateStatus:
		return h.handleStatus(pkt)
	case protocol.StateLogin:
		return h.handleLogin(pkt)
	case protocol.StateConfiguration:
		return h.handleConfiguration(pkt)
	case protocol.StatePlay:
		return h.handlePlay(pkt)
	default:
		return errors.New("no handler for state " + h.conn.State().String())
	}
}

// handleHandshake reads the single handshake packet and transitions state.
func (h *handler) handleHandshake(pkt protocol.Packet) error {
	if pkt.ID != protocol.HandshakeID {
		return errors.New("unexpected packet in handshaking state")
	}
	r := pkt.Body()

	protoVer, err := r.VarInt()
	if err != nil {
		return err
	}
	addr, err := r.String()
	if err != nil {
		return err
	}
	if len(addr) > maxHandshakeAddrLen {
		return errors.New("network: handshake server address exceeds 255 bytes")
	}
	port, err := r.Uint16()
	if err != nil {
		return err
	}
	next, err := r.VarInt()
	if err != nil {
		return err
	}
	if r.Remaining() != 0 {
		return errors.New("network: trailing bytes in handshake")
	}

	h.log.Debug("handshake",
		"protocol", protoVer, "addr", addr, "port", port, "next", next)
	h.protocolVersion = protoVer
	h.handshakeIntent = next

	switch next {
	case protocol.NextStateStatus:
		h.conn.SetState(protocol.StateStatus)
	case protocol.NextStateLogin, protocol.NextStateTransfer:
		h.conn.SetState(protocol.StateLogin)
	default:
		return errors.New("invalid next state in handshake")
	}
	return nil
}

// handleStatus answers the server-list ping: status request and ping/pong.
func (h *handler) handleStatus(pkt protocol.Packet) error {
	if h.statusDone {
		return errors.New("network: status exchange already complete")
	}
	switch pkt.ID {
	case protocol.StatusRequestID:
		if h.statusRequested {
			return errors.New("network: duplicate status request")
		}
		if pkt.Body().Remaining() != 0 {
			return errors.New("network: trailing bytes in status request")
		}
		h.statusRequested = true
		if h.srv != nil && !h.srv.StatusEnabled() {
			return nil
		}
		jsonBytes, err := h.srv.StatusJSON(h.srv.PlayerCount())
		if err != nil {
			return err
		}
		w := protocol.NewWriter(len(jsonBytes) + 4)
		w.String(string(jsonBytes))
		return h.conn.SendWriter(protocol.StatusResponseID, w)

	case protocol.PingRequestID:
		// Echo the client's payload back verbatim for latency measurement, then
		// mark the status exchange complete so serve() closes the connection.
		r := pkt.Body()
		payload, err := r.Int64()
		if err != nil {
			return err
		}
		if r.Remaining() != 0 {
			return errors.New("network: trailing bytes in ping request")
		}
		w := protocol.NewWriter(8)
		w.Int64(payload)
		if err := h.conn.SendWriter(protocol.PongResponseID, w); err != nil {
			return err
		}
		h.statusDone = true
		return nil

	default:
		return errors.New("unexpected packet in status state")
	}
}

func (h *handler) remoteIP() string {
	if h == nil || h.conn == nil || h.conn.raw == nil || h.conn.raw.RemoteAddr() == nil {
		return ""
	}
	addrStr := h.conn.raw.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addrStr); err == nil {
		return host
	}
	return addrStr
}

func (h *handler) setCookie(key string, payload []byte) {
	if h == nil {
		return
	}
	if h.cookies == nil {
		h.cookies = make(map[string][]byte)
	}
	if payload == nil {
		delete(h.cookies, key)
	} else {
		h.cookies[key] = append([]byte(nil), payload...)
	}
	if h.srv != nil && h.session != nil {
		h.srv.SetPlayerCookie(h.session, key, payload)
	}
}
