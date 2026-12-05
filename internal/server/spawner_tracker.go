package server

import (
	"encoding/binary"
	"math"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

type trackedEntity struct {
	id                  int32
	baseX, baseY, baseZ int64
	yaw, pitch          byte
	onGround            bool
	seenTick            uint64
}

const viewerDenseWindow = 4096

type viewerEntityState struct {
	tracked    []trackedEntity
	denseBase  int32
	denseIndex []int32       // idx+1 (0 = absent) for id in [denseBase, denseBase+len(denseIndex))
	overflow   map[int32]int // fallback for IDs outside dense window
	seenTick   uint64
}

func (st *viewerEntityState) lookup(id int32) (int, bool) {
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < int64(len(st.denseIndex)) {
		if v := st.denseIndex[off]; v > 0 {
			return int(v - 1), true
		}
		return 0, false
	}
	if st.overflow != nil {
		idx, ok := st.overflow[id]
		return idx, ok
	}
	return 0, false
}

func (st *viewerEntityState) setIndex(id int32, idx int) {
	if len(st.tracked) == 0 && len(st.overflow) == 0 {
		if id >= 0 && id < viewerDenseWindow {
			st.denseBase = 0
		} else {
			st.denseBase = (id - viewerDenseWindow/4) &^ 63
		}
	}
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < viewerDenseWindow {
		if int(off) >= len(st.denseIndex) {
			need := int(off) + 1
			newLen := len(st.denseIndex)
			if newLen < 64 {
				newLen = 64
			}
			for newLen < need {
				newLen *= 2
			}
			if newLen > viewerDenseWindow {
				newLen = viewerDenseWindow
			}
			grown := make([]int32, newLen)
			copy(grown, st.denseIndex)
			st.denseIndex = grown
		}
		st.denseIndex[off] = int32(idx + 1)
		return
	}
	if st.overflow == nil {
		st.overflow = make(map[int32]int, 8)
	}
	st.overflow[id] = idx
}

func (st *viewerEntityState) deleteIndex(id int32) {
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < int64(len(st.denseIndex)) {
		st.denseIndex[off] = 0
		return
	}
	if st.overflow != nil {
		delete(st.overflow, id)
	}
}

type viewerTarget struct {
	uuid    [16]byte
	x, y, z float64
	cx, cz  int32
	radius  int32
	send    PacketSender
}

type tickSpatialRef struct {
	id      int32
	dim     string
	x, y, z float64
}

type preparedSyncEntity struct {
	id       int32
	entIdx   int32
	cx, cz   int32
	curX     int64
	curY     int64
	curZ     int64
	yaw      byte
	pitch    byte
	onGround bool
}

type syncChunkBucket struct {
	key    uint64
	cx, cz int32
	head   int32
}

// EntityTracker maintains per-viewer entity visibility and fixed-point base
// coordinates so movement updates use compact delta packets, despawns are
// batched, and steady-state ticks avoid heap allocations.
type EntityTracker struct {
	mu              sync.Mutex
	viewers         map[[16]byte]*viewerEntityState
	mobStates       map[int32]*mobMemory
	viewerBuf       []viewerTarget
	playerTargets   []playerTarget
	allEntitiesBuf  []world.Entity
	visibleBuf      []world.Entity
	felineBuf       []tickSpatialRef
	armadilloBuf    []tickSpatialRef
	syncEntitiesBuf []world.Entity
	syncPreparedBuf []preparedSyncEntity
	syncNext        []int32
	syncBuckets     []syncChunkBucket
	syncChunkMap    map[uint64]int32
	removeBuf       []int32
	pktBuf          []byte
	tickID          uint64
	aiTickID        uint64
}

// NewEntityTracker constructs an EntityTracker with preallocated scratch buffers.
func NewEntityTracker() *EntityTracker {
	return &EntityTracker{
		viewers:        make(map[[16]byte]*viewerEntityState),
		mobStates:      make(map[int32]*mobMemory),
		viewerBuf:      make([]viewerTarget, 0, 16),
		playerTargets:  make([]playerTarget, 0, 16),
		allEntitiesBuf: make([]world.Entity, 0, 64),
		visibleBuf:     make([]world.Entity, 0, 64),
		syncChunkMap:   make(map[uint64]int32, 64),
		removeBuf:      make([]int32, 0, 32),
		pktBuf:         make([]byte, 0, 128),
	}
}

// Sync performs one visibility and movement broadcast pass across all players.
func (t *EntityTracker) Sync(s *Server) {
	t.mu.Lock()
	t.syncLocked(s)
	t.mu.Unlock()
}

func (s *Server) appendViewerTargets(dst []viewerTarget) []viewerTarget {
	maxView := s.cfg.MaxViewDistance
	if maxView < 2 {
		maxView = 2
	}
	s.playersMu.RLock()
	for _, session := range s.players {
		if session == nil || !session.IsJoined() {
			continue
		}
		session.mu.RLock()
		pos := session.position
		vd := session.viewDist
		send := session.send
		uuid := session.Profile.UUID
		session.mu.RUnlock()

		radius := vd
		if radius < 2 {
			radius = 2
		}
		if radius > maxView {
			radius = maxView
		}
		if radius > maxEntityTrackingChunks {
			radius = maxEntityTrackingChunks
		}
		dst = append(dst, viewerTarget{
			uuid:   uuid,
			x:      pos[0],
			y:      pos[1],
			z:      pos[2],
			cx:     int32(int64(math.Floor(pos[0])) >> 4),
			cz:     int32(int64(math.Floor(pos[2])) >> 4),
			radius: int32(radius),
			send:   send,
		})
	}
	s.playersMu.RUnlock()
	return dst
}

func (t *EntityTracker) syncEntityForViewerLocked(
	s *Server,
	viewer *viewerTarget,
	state *viewerEntityState,
	tickID uint64,
	ent *world.Entity,
	curX, curY, curZ int64,
	curYaw, curPitch byte,
) {
	idx, exists := state.lookup(ent.ID)
	if !exists {
		state.setIndex(ent.ID, len(state.tracked))
		state.tracked = append(state.tracked, trackedEntity{
			id:       ent.ID,
			baseX:    curX,
			baseY:    curY,
			baseZ:    curZ,
			yaw:      curYaw,
			pitch:    curPitch,
			onGround: ent.OnGround,
			seenTick: tickID,
		})
		if viewer.send != nil {
			if ent.TypeName == EntityTypeFishingBobber {
				t.pktBuf = s.EncodeFishingBobberAddEntityPacket(t.pktBuf[:0], ent)
			} else if IsDecorationEntity(ent.TypeName) {
				t.pktBuf = s.EncodeDecorationAddEntityPacket(t.pktBuf[:0], ent)
			} else {
				t.pktBuf = encodeAddEntityPacket(t.pktBuf[:0], ent)
			}
			_ = viewer.send(protocol.PlayAddEntity, t.pktBuf)
			if ent.TypeName == MobTypeVillager {
				_ = viewer.send(PlaySetEntityDataCB, s.VillagerEntityDataPacket(ent.ID))
			} else if ent.TypeName == EntityTypeFishingBobber {
				if metaPkt := s.FishingBobberEntityDataPacket(ent.ID); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
			} else if IsDecorationEntity(ent.TypeName) {
				if metaPkt := s.DecorationEntityDataPacket(ent.ID); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
				if ent.TypeName == EntityTypeArmorStand {
					if eqPkt := s.ArmorStandEquipmentPacket(ent.ID); len(eqPkt) > 0 {
						_ = viewer.send(protocol.PlaySetEquipment, eqPkt)
					}
				}
			} else if IsBossOrBossSupportEntity(ent.TypeName) {
				if metaPkt := s.BossOrSupportEntityDataPacket(ent.ID, ent.TypeName); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
			} else if IsTameableMob(ent.TypeName) {
				var wolfHP float32
				if canonicalResourceName(ent.TypeName) == MobTypeWolf {
					if mem := t.mobStates[ent.ID]; mem != nil && mem.healthInit {
						wolfHP = mem.health
					} else {
						wolfHP = MobMaxHealth(ent.TypeName)
					}
				}
				if metaPkt := s.tamedMobEntityDataPacketWithHealth(ent.ID, ent.TypeName, wolfHP); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
				if eqPkt := s.EquineBodyEquipmentPacket(ent.ID); len(eqPkt) > 0 {
					_ = viewer.send(protocol.PlaySetEquipment, eqPkt)
				}
			} else if ent.TypeName == MobTypeIronGolem {
				_ = viewer.send(PlaySetEntityDataCB, EncodeIronGolemDataPacket(ent.ID, s.IsIronGolemPlayerCreated(ent.ID)))
			}
			if mem := t.mobStates[ent.ID]; mem != nil && mem.ageTicks < 0 {
				_ = viewer.send(PlaySetEntityDataCB, EncodeAgeableMobDataPacket(ent.ID, true))
			}
		}
		return
	}

	tr := &state.tracked[idx]
	tr.seenTick = tickID
	if curX == tr.baseX && curY == tr.baseY && curZ == tr.baseZ &&
		curYaw == tr.yaw && curPitch == tr.pitch && ent.OnGround == tr.onGround {
		return
	}

	dx := curX - tr.baseX
	dy := curY - tr.baseY
	dz := curZ - tr.baseZ
	moved := dx != 0 || dy != 0 || dz != 0
	rotated := curYaw != tr.yaw || curPitch != tr.pitch

	if dx < math.MinInt16 || dx > math.MaxInt16 ||
		dy < math.MinInt16 || dy > math.MaxInt16 ||
		dz < math.MinInt16 || dz > math.MaxInt16 {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeTeleportEntityPacket(t.pktBuf[:0], ent)
			_ = viewer.send(protocol.PlayTeleportEntity, t.pktBuf)
		}
		return
	}

	if moved && rotated {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosRotPacket(t.pktBuf[:0], ent.ID, int16(dx), int16(dy), int16(dz), curYaw, curPitch, ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityPosRot, t.pktBuf)
		}
	} else if moved {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosPacket(t.pktBuf[:0], ent.ID, int16(dx), int16(dy), int16(dz), ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityPos, t.pktBuf)
		}
	} else {
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMoveRotPacket(t.pktBuf[:0], ent.ID, curYaw, curPitch, ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityRot, t.pktBuf)
		}
	}
}

func (t *EntityTracker) syncPreparedForViewerLocked(
	s *Server,
	viewer *viewerTarget,
	state *viewerEntityState,
	tickID uint64,
	pe *preparedSyncEntity,
) {
	idx, exists := state.lookup(pe.id)
	if !exists {
		t.syncEntityForViewerLocked(s, viewer, state, tickID, &t.syncEntitiesBuf[pe.entIdx], pe.curX, pe.curY, pe.curZ, pe.yaw, pe.pitch)
		return
	}

	tr := &state.tracked[idx]
	tr.seenTick = tickID
	if pe.curX == tr.baseX && pe.curY == tr.baseY && pe.curZ == tr.baseZ &&
		pe.yaw == tr.yaw && pe.pitch == tr.pitch && pe.onGround == tr.onGround {
		return
	}

	dx := pe.curX - tr.baseX
	dy := pe.curY - tr.baseY
	dz := pe.curZ - tr.baseZ
	moved := dx != 0 || dy != 0 || dz != 0
	rotated := pe.yaw != tr.yaw || pe.pitch != tr.pitch

	if dx < math.MinInt16 || dx > math.MaxInt16 ||
		dy < math.MinInt16 || dy > math.MaxInt16 ||
		dz < math.MinInt16 || dz > math.MaxInt16 {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeTeleportEntityPacket(t.pktBuf[:0], &t.syncEntitiesBuf[pe.entIdx])
			_ = viewer.send(protocol.PlayTeleportEntity, t.pktBuf)
		}
		return
	}

	if moved && rotated {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosRotPacket(t.pktBuf[:0], pe.id, int16(dx), int16(dy), int16(dz), pe.yaw, pe.pitch, pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityPosRot, t.pktBuf)
		}
	} else if moved {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosPacket(t.pktBuf[:0], pe.id, int16(dx), int16(dy), int16(dz), pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityPos, t.pktBuf)
		}
	} else {
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMoveRotPacket(t.pktBuf[:0], pe.id, pe.yaw, pe.pitch, pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityRot, t.pktBuf)
		}
	}
}

func (t *EntityTracker) flushDespawnsForViewerLocked(viewer *viewerTarget, state *viewerEntityState, tickID uint64) {
	t.removeBuf = t.removeBuf[:0]
	for k := 0; k < len(state.tracked); {
		if state.tracked[k].seenTick == tickID {
			k++
			continue
		}
		removedID := state.tracked[k].id
		t.removeBuf = append(t.removeBuf, removedID)
		state.deleteIndex(removedID)
		last := len(state.tracked) - 1
		if k != last {
			movedEntry := state.tracked[last]
			state.tracked[k] = movedEntry
			state.setIndex(movedEntry.id, k)
		}
		state.tracked = state.tracked[:last]
	}
	if len(t.removeBuf) > 0 && viewer.send != nil {
		t.pktBuf = encodeRemoveEntitiesPacket(t.pktBuf[:0], t.removeBuf)
		_ = viewer.send(protocol.PlayRemoveEntities, t.pktBuf)
	}
}

func (t *EntityTracker) syncLocked(s *Server) {
	t.tickID++
	tickID := t.tickID
	t.viewerBuf = s.appendViewerTargets(t.viewerBuf[:0])
	if len(t.viewerBuf) == 0 {
		if len(t.viewers) > 0 {
			clear(t.viewers)
		}
		return
	}

	totalEntities := s.entities.Count()
	useSharedSnapshot := len(t.viewerBuf) > 1 && totalEntities > 0 && totalEntities <= len(t.viewerBuf)*256

	if useSharedSnapshot {
		// Fetch entities ONCE for all viewers and precompute fixed-point coords,
		// angles, and intrusive chunk buckets with zero per-tick allocations.
		t.syncEntitiesBuf = s.entities.AppendAll(t.syncEntitiesBuf[:0])
		n := len(t.syncEntitiesBuf)
		if cap(t.syncPreparedBuf) < n {
			t.syncPreparedBuf = make([]preparedSyncEntity, n)
			t.syncNext = make([]int32, n)
		} else {
			t.syncPreparedBuf = t.syncPreparedBuf[:n]
			t.syncNext = t.syncNext[:n]
		}
		for i := range t.syncBuckets {
			delete(t.syncChunkMap, t.syncBuckets[i].key)
		}
		t.syncBuckets = t.syncBuckets[:0]
		if t.syncChunkMap == nil {
			t.syncChunkMap = make(map[uint64]int32, 64)
		}

		for i := range t.syncEntitiesBuf {
			ent := &t.syncEntitiesBuf[i]
			cx := int32(int64(math.Floor(ent.X)) >> 4)
			cz := int32(int64(math.Floor(ent.Z)) >> 4)
			t.syncPreparedBuf[i] = preparedSyncEntity{
				id:       ent.ID,
				entIdx:   int32(i),
				cx:       cx,
				cz:       cz,
				curX:     encodeFixedCoord(ent.X),
				curY:     encodeFixedCoord(ent.Y),
				curZ:     encodeFixedCoord(ent.Z),
				yaw:      encodeAngleByte(ent.Yaw),
				pitch:    encodeAngleByte(ent.Pitch),
				onGround: ent.OnGround,
			}
			key := (uint64(uint32(cx)) << 32) | uint64(uint32(cz))
			bIdx, ok := t.syncChunkMap[key]
			if !ok {
				bIdx = int32(len(t.syncBuckets))
				t.syncBuckets = append(t.syncBuckets, syncChunkBucket{key: key, cx: cx, cz: cz, head: -1})
				t.syncChunkMap[key] = bIdx
			}
			t.syncNext[i] = t.syncBuckets[bIdx].head
			t.syncBuckets[bIdx].head = int32(i)
		}

		for i := range t.viewerBuf {
			viewer := &t.viewerBuf[i]
			state := t.viewers[viewer.uuid]
			if state == nil {
				state = &viewerEntityState{
					tracked: make([]trackedEntity, 0, 16),
				}
				t.viewers[viewer.uuid] = state
			}
			state.seenTick = tickID

			minX, maxX := viewer.cx-viewer.radius, viewer.cx+viewer.radius
			minZ, maxZ := viewer.cz-viewer.radius, viewer.cz+viewer.radius
			side := int(viewer.radius)*2 + 1
			gridCells := side * side

			if len(t.syncBuckets) <= gridCells {
				for b := range t.syncBuckets {
					bucket := &t.syncBuckets[b]
					if bucket.cx < minX || bucket.cx > maxX || bucket.cz < minZ || bucket.cz > maxZ {
						continue
					}
					for idx := bucket.head; idx >= 0; idx = t.syncNext[idx] {
						t.syncPreparedForViewerLocked(s, viewer, state, tickID, &t.syncPreparedBuf[idx])
					}
				}
			} else {
				for cx := minX; cx <= maxX; cx++ {
					rowBase := uint64(uint32(cx)) << 32
					for cz := minZ; cz <= maxZ; cz++ {
						bIdx, ok := t.syncChunkMap[rowBase|uint64(uint32(cz))]
						if !ok {
							continue
						}
						for idx := t.syncBuckets[bIdx].head; idx >= 0; idx = t.syncNext[idx] {
							t.syncPreparedForViewerLocked(s, viewer, state, tickID, &t.syncPreparedBuf[idx])
						}
					}
				}
			}

			t.flushDespawnsForViewerLocked(viewer, state, tickID)
		}
	} else {
		// Pre-size visibleBuf so EntityManager.AppendInChunkRange always takes
		// its single-pass zero-allocation fast path.
		if cap(t.visibleBuf) < totalEntities {
			t.visibleBuf = make([]world.Entity, 0, totalEntities)
		}
		for i := range t.viewerBuf {
			viewer := &t.viewerBuf[i]
			state := t.viewers[viewer.uuid]
			if state == nil {
				state = &viewerEntityState{
					tracked: make([]trackedEntity, 0, 16),
				}
				t.viewers[viewer.uuid] = state
			}
			state.seenTick = tickID

			// Query only the chunks within the viewer's tracking radius.
			t.visibleBuf = s.entities.AppendInChunkRange(t.visibleBuf[:0], viewer.cx, viewer.cz, viewer.radius)
			for j := range t.visibleBuf {
				ent := &t.visibleBuf[j]
				t.syncEntityForViewerLocked(
					s, viewer, state, tickID, ent,
					encodeFixedCoord(ent.X), encodeFixedCoord(ent.Y), encodeFixedCoord(ent.Z),
					encodeAngleByte(ent.Yaw), encodeAngleByte(ent.Pitch),
				)
			}

			t.flushDespawnsForViewerLocked(viewer, state, tickID)
		}
	}

	// Prune disconnected viewers so tracking state does not leak.
	for uuid, state := range t.viewers {
		if state.seenTick != tickID {
			delete(t.viewers, uuid)
		}
	}
}

func encodeFixedCoord(v float64) int64 {
	return int64(math.Round(v * fixedPointScale))
}

func encodeAngleByte(deg float32) byte {
	return byte(deg * 256.0 / 360.0)
}

func appendBoolByte(dst []byte, v bool) []byte {
	if v {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func encodeAddEntityPacket(dst []byte, e *world.Entity) []byte {
	dst = protocol.AppendVarInt(dst, e.ID)
	dst = append(dst, e.UUID[:]...)
	dst = protocol.AppendVarInt(dst, int32(e.TypeID))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.X))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Z))
	if e.VelocityX == 0 && e.VelocityY == 0 && e.VelocityZ == 0 {
		dst = append(dst, 0)
	} else {
		var w protocol.Writer
		w.LPVec3(
			float64(e.VelocityX)/8000.0,
			float64(e.VelocityY)/8000.0,
			float64(e.VelocityZ)/8000.0,
		)
		dst = append(dst, w.Bytes()...)
	}
	dst = append(dst,
		encodeAngleByte(e.Pitch),
		encodeAngleByte(e.Yaw),
		encodeAngleByte(e.HeadYaw),
	)
	dst = protocol.AppendVarInt(dst, 0)
	return dst
}

func encodeMovePosPacket(dst []byte, id int32, dx, dy, dz int16, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = binary.BigEndian.AppendUint16(dst, uint16(dx))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dy))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dz))
	return appendBoolByte(dst, onGround)
}

func encodeMovePosRotPacket(dst []byte, id int32, dx, dy, dz int16, yaw, pitch byte, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = binary.BigEndian.AppendUint16(dst, uint16(dx))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dy))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dz))
	dst = append(dst, yaw, pitch)
	return appendBoolByte(dst, onGround)
}

func encodeMoveRotPacket(dst []byte, id int32, yaw, pitch byte, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = append(dst, yaw, pitch)
	return appendBoolByte(dst, onGround)
}

func encodeTeleportEntityPacket(dst []byte, e *world.Entity) []byte {
	dst = protocol.AppendVarInt(dst, e.ID)
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.X))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Z))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityX)/8000.0))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityY)/8000.0))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityZ)/8000.0))
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(e.Yaw))
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(e.Pitch))
	dst = binary.BigEndian.AppendUint32(dst, 0)
	return appendBoolByte(dst, e.OnGround)
}

func encodeRemoveEntitiesPacket(dst []byte, ids []int32) []byte {
	dst = protocol.AppendVarInt(dst, int32(len(ids)))
	for _, id := range ids {
		dst = protocol.AppendVarInt(dst, id)
	}
	return dst
}
