package network

import (
	"context"
	"log/slog"
	"math"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// streamer.go is the per-connection background chunk streamer. The read loop
// no longer generates or sends chunks inline; it pushes recenter requests here
// and stays free to handle the player's packets (movement, chat, keep-alive
// acks). The streamer holds cache tickets for the view and one predictive ring,
// admits work in distance-priority batches, and sends finished frames serially
// under the conn's write mutex.
//
// Ownership:
//   - read loop: calls requestRecenter (non-blocking), owns nothing else here.
//   - streamer goroutine: owns `loaded`, `centerX/Z`, the pool, and the sender.
//   - conn write mutex: serializes every SendFramed (keep-alive, chunk frames,
//     block updates all go through it).

// recenterReq is a request to recenter streaming on a new chunk coordinate.
type recenterReq struct{ cx, cz int32 }

// streamer streams chunks to one connection in the background.
type streamer struct {
	cache *world.Cache
	conn  *Conn
	log   *slog.Logger

	recenter chan recenterReq

	batchSendMu sync.Mutex

	switchMu          sync.Mutex
	switching         bool
	pendingCache      *world.Cache
	resetPending      bool
	pendingViewRadius int
	pendingCenterX    int32
	pendingCenterZ    int32
	hasPendingCenter  bool

	batchMu                  sync.Mutex
	desiredChunksPerTick     float32
	unacknowledgedBatches    int
	maxUnacknowledgedBatches int
	flowControlActive        bool
	batchAckCh               chan struct{}

	// The loaded-set and current center are owned solely by the streamer's run
	// goroutine — no other goroutine reads or writes them.
	loaded    map[[2]int32]bool
	centerX   int32
	centerZ   int32
	hasCenter bool

	// resident is the cross-goroutine view of chunks whose level_chunk packet
	// has reached the connection. Entity sync uses it to avoid exposing mobs or
	// players before the terrain under them exists client-side.
	residentMu sync.RWMutex
	resident   map[[2]int32]bool

	viewRadius  int // chunks within this Chebyshev radius are sent to the client
	genRadius   int // viewRadius + 1: pre-generated but not sent (predictive ring)
	poolSize    int // parallel generation workers
	tickets     *world.TicketSet
	onChunkSent func(cx, cz int32)
}

// defaultViewRadius is used when the client hasn't sent client_information or
// sent an implausible value. Vanilla generation is expensive, so keep the cold
// start bounded until nearby terrain has warmed in the cache.
const defaultViewRadius = 2

// newStreamer constructs a streamer for the given cache/conn. viewDistance comes
// from the client's client_information (clamped to a safe range); genRadius is
// one ring wider so movement into fresh territory finds ready chunks.
func newStreamer(cache *world.Cache, conn *Conn, log *slog.Logger, viewDistance int) *streamer {
	if viewDistance < 2 {
		viewDistance = defaultViewRadius
	}
	if viewDistance > 16 {
		viewDistance = 16
	}
	pool := world.GeneratorWorkers()
	if pool < 2 {
		pool = 2
	}
	s := &streamer{
		cache:                    cache,
		conn:                     conn,
		log:                      log,
		recenter:                 make(chan recenterReq, 4),
		loaded:                   make(map[[2]int32]bool),
		resident:                 make(map[[2]int32]bool),
		viewRadius:               viewDistance,
		genRadius:                viewDistance + 1,
		poolSize:                 pool,
		desiredChunksPerTick:     9.0,
		maxUnacknowledgedBatches: 1,
		batchAckCh:               make(chan struct{}, 1),
	}
	if cache != nil {
		s.tickets = cache.NewTicketSet()
	}
	return s
}

// requestRecenter asks the streamer to recenter on (cx, cz). Non-blocking: if
// the streamer is busy, the latest request wins (buffered channel drains the
// stale ones on next select).
func (s *streamer) requestRecenter(cx, cz int32) {
	for {
		select {
		case s.recenter <- recenterReq{cx, cz}:
			return
		default:
			// Channel full: a previous request is still queued. Drop it so the
			// newest recenter is what the streamer acts on next.
			select {
			case <-s.recenter:
			default:
				// Another goroutine drained it concurrently; retry the send.
				continue
			}
		}
	}
}

// prepareDimensionSwitch halts any in-flight old-dimension chunk batch writes
// synchronously before PlayRespawn is sent so old-dimension packets never arrive
// after ClientboundRespawnPacket.
func (s *streamer) prepareDimensionSwitch() {
	if s == nil {
		return
	}
	s.batchSendMu.Lock()
	s.switchMu.Lock()
	s.switching = true
	s.switchMu.Unlock()
	s.batchSendMu.Unlock()
	s.notifyBatchAck()

	s.residentMu.Lock()
	s.resident = make(map[[2]int32]bool)
	s.residentMu.Unlock()
}

// switchDimension switches the streamer to a new dimension chunk cache, clears
// client chunk residency (since ClientboundRespawnPacket resets client chunks),
// and queues a recenter on (cx, cz).
func (s *streamer) switchDimension(cache *world.Cache, cx, cz int32) {
	if s == nil {
		return
	}
	s.switchMu.Lock()
	s.switching = false
	s.pendingCache = cache
	s.resetPending = true
	s.pendingCenterX = cx
	s.pendingCenterZ = cz
	s.hasPendingCenter = true
	s.switchMu.Unlock()

	s.batchMu.Lock()
	s.unacknowledgedBatches = 0
	s.batchMu.Unlock()
	s.notifyBatchAck()

	s.residentMu.Lock()
	s.resident = make(map[[2]int32]bool)
	s.residentMu.Unlock()

	s.requestRecenter(cx, cz)
}

// onChunkBatchReceived records a ServerboundChunkBatchReceivedPacket (0x0b)
// acknowledgement from the client, clamping desiredChunksPerTick to [0.01, 64.0]
// and updating unacknowledged batch counters (vanilla PlayerChunkSender.onChunkBatchReceivedByClient).
func (s *streamer) onChunkBatchReceived(desiredChunksPerTick float32) {
	if s == nil {
		return
	}
	if math.IsNaN(float64(desiredChunksPerTick)) || desiredChunksPerTick < 0.01 {
		desiredChunksPerTick = 0.01
	} else if desiredChunksPerTick > 64.0 {
		desiredChunksPerTick = 64.0
	}
	s.batchMu.Lock()
	s.flowControlActive = true
	if s.unacknowledgedBatches > 0 {
		s.unacknowledgedBatches--
	}
	s.desiredChunksPerTick = desiredChunksPerTick
	s.maxUnacknowledgedBatches = 10
	s.batchMu.Unlock()
	s.notifyBatchAck()
}

func (s *streamer) notifyBatchAck() {
	if s == nil || s.batchAckCh == nil {
		return
	}
	select {
	case s.batchAckCh <- struct{}{}:
	default:
	}
}

// waitForBatchSlot blocks when chunk-batch flow control is active and the
// number of unacknowledged in-flight batches has reached maxUnacknowledgedBatches.
// It wakes on PlayChunkBatchReceivedSB, a pending dimension/view switch, or ctx cancellation.
func (s *streamer) waitForBatchSlot(ctx context.Context) bool {
	for {
		if s.hasPendingSwitch() {
			return false
		}
		s.batchMu.Lock()
		blocked := s.flowControlActive && s.unacknowledgedBatches >= s.maxUnacknowledgedBatches
		s.batchMu.Unlock()
		if !blocked {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-s.batchAckCh:
		}
	}
}

func (s *streamer) batchChunkLimit() int {
	limit := s.poolSize
	if limit < 1 {
		limit = 1
	}
	s.batchMu.Lock()
	active := s.flowControlActive
	desired := s.desiredChunksPerTick
	s.batchMu.Unlock()
	if !active {
		return limit
	}
	desiredLimit := int(math.Ceil(float64(desired)))
	if desiredLimit < 1 {
		desiredLimit = 1
	}
	if desiredLimit < limit {
		return desiredLimit
	}
	return limit
}

// setViewDistance updates the streamer's viewRadius dynamically on the fly and
// queues a recenter on (cx, cz) so newly in-range chunks are streamed and
// out-of-range chunks receive PlayForgetLevelChunk.
func (s *streamer) setViewDistance(viewDistance int, cx, cz int32) {
	if s == nil {
		return
	}
	if viewDistance < 2 {
		viewDistance = defaultViewRadius
	}
	if viewDistance > 16 {
		viewDistance = 16
	}
	s.switchMu.Lock()
	s.pendingViewRadius = viewDistance
	s.switchMu.Unlock()
	s.notifyBatchAck()
	s.requestRecenter(cx, cz)
}

func (s *streamer) hasPendingSwitch() bool {
	s.switchMu.Lock()
	pending := s.switching || s.resetPending || s.pendingViewRadius > 0
	s.switchMu.Unlock()
	return pending
}

func (s *streamer) applyPendingSwitch() {
	s.switchMu.Lock()
	newViewRadius := s.pendingViewRadius
	s.pendingViewRadius = 0
	if !s.resetPending {
		s.switchMu.Unlock()
		if newViewRadius > 0 {
			s.viewRadius = newViewRadius
			s.genRadius = newViewRadius + 1
		}
		return
	}
	newCache := s.pendingCache
	s.pendingCache = nil
	s.resetPending = false
	s.switching = false
	hasPendCenter := s.hasPendingCenter
	pendCX, pendCZ := s.pendingCenterX, s.pendingCenterZ
	s.hasPendingCenter = false
	s.switchMu.Unlock()

	if newViewRadius > 0 {
		s.viewRadius = newViewRadius
		s.genRadius = newViewRadius + 1
	}
	if hasPendCenter {
		s.centerX, s.centerZ, s.hasCenter = pendCX, pendCZ, true
	}
	if s.tickets != nil {
		s.tickets.Close()
		s.tickets = nil
	}
	s.cache = newCache
	if s.cache != nil {
		s.tickets = s.cache.NewTicketSet()
	}
	s.loaded = make(map[[2]int32]bool)
	s.residentMu.Lock()
	s.resident = make(map[[2]int32]bool)
	s.residentMu.Unlock()
}

// run is the streamer's main loop. It blocks until ctx is cancelled (on
// connection close). On each recenter it generates+sends the newly-in-range
// chunks in spiral order (nearest first) and pre-generates the outer ring.
func (s *streamer) run(ctx context.Context) {
	defer func() {
		if s.tickets != nil {
			s.tickets.Close()
		}
	}()
	for {
		var req recenterReq
		select {
		case <-ctx.Done():
			return
		case req = <-s.recenter:
		}
		for {
			next, superseded := s.processRecenter(ctx, req.cx, req.cz)
			if !superseded {
				break
			}
			req = next
		}
	}
}

// processRecenter generates and sends the chunks newly in range of (cx, cz),
// pre-generates the predictive ring, and drops chunks that left client view.
// It is the only place `loaded`/`centerX`/`centerZ` are mutated.
func (s *streamer) processRecenter(ctx context.Context, cx, cz int32) (recenterReq, bool) {
	s.applyPendingSwitch()
	if s.hasPendingSwitch() {
		return recenterReq{}, false
	}
	centerChanged := !s.hasCenter || s.centerX != cx || s.centerZ != cz
	s.centerX, s.centerZ, s.hasCenter = cx, cz, true

	if centerChanged {
		s.sendChunkCacheCenter(cx, cz)
	}

	// Build the desired set: everything within genRadius (the union of what we
	// send + the pre-gen ring). Sent = within viewRadius; pre-gen = the ring.
	order := spiralOrder(cx, cz, s.genRadius)
	viewCount := (2*s.viewRadius + 1) * (2*s.viewRadius + 1)
	if viewCount > len(order) {
		viewCount = len(order)
	}
	preGenCount := len(order) - viewCount
	view := make(map[[2]int32]bool, viewCount)

	// Split into "to send" (within viewRadius) and "pre-gen only" (the ring).
	toSend := make([][2]int32, 0, viewCount)
	toPreGen := make([][2]int32, 0, preGenCount)
	viewTickets := make([]world.ChunkPos, 0, viewCount)
	prefetchTickets := make([]world.ChunkPos, 0, preGenCount)
	for _, key := range order {
		if chunkDistanceFrom(cx, cz, key) <= int32(s.viewRadius) {
			view[key] = true
			toSend = append(toSend, key)
			viewTickets = append(viewTickets, world.ChunkPos{X: key[0], Z: key[1]})
		} else {
			toPreGen = append(toPreGen, key)
			prefetchTickets = append(prefetchTickets, world.ChunkPos{X: key[0], Z: key[1]})
		}
	}
	if s.tickets != nil {
		s.tickets.Replace(viewTickets, prefetchTickets)
	}

	// The center frame needs a 3x3 terrain neighborhood for lighting. Preload
	// those chunks concurrently so the first visible chunk is not delayed by
	// eight sequential generator calls inside the lighting pass.
	if !s.loaded[[2]int32{cx, cz}] && (s.cache == nil || !s.cache.HasFrame(cx, cz)) {
		s.parallelPreload(ctx, spiralOrder(cx, cz, 1))
	}

	// Client residency follows viewRadius exactly. The prefetch ring is retained
	// only server-side by tickets and never left loaded on the client.
	for key := range s.loaded {
		if !view[key] {
			s.setResident(key, false)
			s.sendForgetLevelChunk(key[0], key[1])
			delete(s.loaded, key)
		}
	}

	// Work is admitted in strict distance order. Each batch is at most poolSize,
	// so a new recenter only waits for currently-running frames, not a full ring.
	if next, superseded := s.streamPriority(ctx, cx, cz, toSend, true); superseded {
		return next, true
	}
	if s.hasPendingSwitch() {
		return recenterReq{}, false
	}
	// Preload terrain only. Building full frames here would calculate lighting
	// for off-screen chunks and recursively generate yet another outer ring.
	if next, superseded := s.streamPriority(ctx, cx, cz, toPreGen, false); superseded {
		return next, true
	}
	return recenterReq{}, false
}

func chunkDistanceFrom(cx, cz int32, key [2]int32) int32 {
	dx := key[0] - cx
	if dx < 0 {
		dx = -dx
	}
	dz := key[1] - cz
	if dz < 0 {
		dz = -dz
	}
	if dz > dx {
		return dz
	}
	return dx
}

func (s *streamer) streamPriority(ctx context.Context, cx, cz int32, keys [][2]int32, send bool) (recenterReq, bool) {
	if !send && s.cache != nil && s.cache.HasBatchGenerator() {
		s.parallelPreload(ctx, keys)
		if next, ok := s.latestRecenter(); ok {
			return next, true
		}
		return recenterReq{}, false
	}
	lastPreloadedRing := int32(0)
	for start := 0; start < len(keys); {
		ring := chunkDistanceFrom(cx, cz, keys[start])
		if send && ring > lastPreloadedRing && s.cache != nil && s.cache.HasBatchGenerator() {
			ringEnd := start
			for ringEnd < len(keys) && chunkDistanceFrom(cx, cz, keys[ringEnd]) == ring {
				ringEnd++
			}
			s.preloadLightingForRing(ctx, keys[start:ringEnd])
			lastPreloadedRing = ring
			if next, ok := s.latestRecenter(); ok {
				return next, true
			}
		}
		batchLimit := s.poolSize
		if send {
			batchLimit = s.batchChunkLimit()
		}
		end := start
		for end < len(keys) && end-start < batchLimit && chunkDistanceFrom(cx, cz, keys[end]) == ring {
			end++
		}
		if send {
			s.parallelSend(ctx, keys[start:end])
		} else {
			s.parallelPreload(ctx, keys[start:end])
		}
		if next, ok := s.latestRecenter(); ok {
			return next, true
		}
		if s.hasPendingSwitch() {
			return recenterReq{}, false
		}
		select {
		case <-ctx.Done():
			return recenterReq{}, false
		default:
		}
		start = end
	}
	return recenterReq{}, false
}

func (s *streamer) preloadLightingForRing(ctx context.Context, ringKeys [][2]int32) {
	if s.cache == nil {
		return
	}
	seen := make(map[[2]int32]bool, len(ringKeys)*3)
	neighbors := make([][2]int32, 0, len(ringKeys)*3)
	for _, k := range ringKeys {
		if s.loaded[k] || s.cache.HasFrame(k[0], k[1]) {
			continue
		}
		for dz := int32(-1); dz <= 1; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				nk := [2]int32{k[0] + dx, k[1] + dz}
				if seen[nk] || s.loaded[nk] || s.cache.IsChunkLoaded(nk[0], nk[1]) {
					continue
				}
				seen[nk] = true
				neighbors = append(neighbors, nk)
			}
		}
	}
	if len(neighbors) > 0 {
		s.parallelPreload(ctx, neighbors)
	}
}

func (s *streamer) latestRecenter() (recenterReq, bool) {
	var latest recenterReq
	found := false
	for {
		select {
		case latest = <-s.recenter:
			found = true
		default:
			if found && s.hasCenter && latest.cx == s.centerX && latest.cz == s.centerZ && !s.hasPendingSwitch() {
				return recenterReq{}, false
			}
			return latest, found
		}
	}
}

func (s *streamer) sendChunkCacheCenter(cx, cz int32) {
	if s.conn == nil {
		return
	}
	w := protocol.NewWriter(8)
	w.VarInt(cx)
	w.VarInt(cz)
	_ = s.conn.SendWriter(protocol.PlayChunkCacheCenter, w)
}

func (s *streamer) sendForgetLevelChunk(cx, cz int32) {
	if s.conn == nil {
		return
	}
	w := protocol.NewWriter(8)
	w.Int32(cz)
	w.Int32(cx)
	_ = s.conn.SendWriter(protocol.PlayForgetLevelChunk, w)
}

// parallelSend generates the given chunks across the worker pool, then sends
// them in caller order so the client receives a contiguous near-first view.
// Already-loaded chunks are skipped. Returns when all are sent or ctx cancels.
func (s *streamer) parallelSend(ctx context.Context, keys [][2]int32) {
	var pending []frameJob
	for _, k := range keys {
		if s.loaded[k] {
			continue
		}
		pending = append(pending, frameJob{k[0], k[1]})
	}
	if len(pending) == 0 {
		return
	}
	if s.conn != nil && !s.waitForBatchSlot(ctx) {
		return
	}

	jobs := make(chan frameJob, len(pending))
	results := make(chan frameResult, len(pending))

	var wg sync.WaitGroup
	workers := s.poolSize
	if workers > len(pending) {
		workers = len(pending)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.generateWorker(ctx, jobs, results)
		}()
	}

	// Feed the jobs.
	go func() {
		for _, j := range pending {
			select {
			case <-ctx.Done():
				close(jobs)
				return
			case jobs <- j:
			}
		}
		close(jobs)
	}()

	// Sender: drain results serially so writes don't interleave, emitting
	// contiguous spiral chunks immediately as each becomes ready.
	go func() {
		wg.Wait()
		close(results)
	}()
	generated := make(map[[2]int32]frameResult, len(pending))
	nextIdx := 0
	toWrite := make([]frameResult, 0, len(pending))
	failed := false
	for r := range results {
		if r.err != nil {
			if s.log != nil {
				s.log.Debug("streamer frame failed", "cx", r.cx, "cz", r.cz, "err", r.err)
			}
			failed = true
			continue
		}
		if failed {
			continue
		}
		generated[[2]int32{r.cx, r.cz}] = r
		for nextIdx < len(pending) {
			if s.hasPendingSwitch() {
				failed = true
				break
			}
			j := pending[nextIdx]
			ready, ok := generated[[2]int32{j.cx, j.cz}]
			if !ok {
				break
			}
			toWrite = append(toWrite, ready)
			nextIdx++
		}
	}
	if len(toWrite) == 0 {
		return
	}
	if s.conn == nil {
		for _, ready := range toWrite {
			key := [2]int32{ready.cx, ready.cz}
			s.loaded[key] = true
			s.setResident(key, true)
			if s.onChunkSent != nil {
				s.onChunkSent(ready.cx, ready.cz)
			}
		}
		return
	}

	s.batchSendMu.Lock()
	if s.hasPendingSwitch() {
		s.batchSendMu.Unlock()
		return
	}
	batchSent := int32(0)
	sentCoords := make([][2]int32, 0, len(toWrite))
	if err := s.conn.Send(protocol.PlayChunkBatchStart, nil); err != nil {
		s.batchSendMu.Unlock()
		return
	}
	for _, ready := range toWrite {
		if err := s.conn.SendFramed(ready.frame); err != nil {
			if s.log != nil {
				s.log.Debug("streamer send failed", "cx", ready.cx, "cz", ready.cz, "err", err)
			}
			break
		}
		batchSent++
		key := [2]int32{ready.cx, ready.cz}
		s.loaded[key] = true
		s.setResident(key, true)
		sentCoords = append(sentCoords, key)
	}
	if batchSent > 0 {
		s.batchMu.Lock()
		s.unacknowledgedBatches++
		s.batchMu.Unlock()
		fin := protocol.NewWriter(5)
		fin.VarInt(batchSent)
		_ = s.conn.SendWriter(protocol.PlayChunkBatchFinished, fin)
	}
	s.batchSendMu.Unlock()
	if s.onChunkSent != nil {
		for _, c := range sentCoords {
			s.onChunkSent(c[0], c[1])
		}
	}
}

func (s *streamer) setResident(key [2]int32, present bool) {
	s.residentMu.Lock()
	if present {
		s.resident[key] = true
	} else {
		delete(s.resident, key)
	}
	s.residentMu.Unlock()
}

func (s *streamer) isResident(cx, cz int32) bool {
	s.residentMu.RLock()
	present := s.resident[[2]int32{cx, cz}]
	s.residentMu.RUnlock()
	return present
}

// parallelPreload warms terrain for the given chunks without calculating light,
// encoding frames, or sending packets. Errors are ignored.
func (s *streamer) parallelPreload(ctx context.Context, keys [][2]int32) {
	if s.cache == nil || len(keys) == 0 {
		return
	}
	pending := make([][2]int32, 0, len(keys))
	for _, k := range keys {
		if s.loaded[k] || s.cache.IsChunkLoaded(k[0], k[1]) {
			continue
		}
		pending = append(pending, k)
	}
	if len(pending) == 0 {
		return
	}
	if s.cache.HasBatchGenerator() {
		_ = s.cache.PreloadBatchContext(ctx, s.centerX, s.centerZ, pending)
		return
	}

	jobs := make(chan frameJob, len(pending))
	var wg sync.WaitGroup
	workers := s.poolSize
	if workers > len(pending) {
		workers = len(pending)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				select {
				case <-ctx.Done():
					return
				default:
				}
				_ = s.cache.PreloadErrContext(ctx, j.cx, j.cz)
			}
		}()
	}
Loop:
	for _, k := range pending {
		select {
		case <-ctx.Done():
			break Loop
		case jobs <- frameJob{k[0], k[1]}:
		}
	}
	close(jobs)
	wg.Wait()
}

// frameJob is one chunk coordinate awaiting generation.
type frameJob struct{ cx, cz int32 }

// frameResult is a generated chunk frame plus any send error.
type frameResult struct {
	cx, cz int32
	frame  []byte
	err    error
}

// generateWorker reads jobs and generates+frames chunks via the thread-safe
// cache. It exits when jobs closes.
func (s *streamer) generateWorker(ctx context.Context, jobs <-chan frameJob, results chan<- frameResult) {
	for j := range jobs {
		select {
		case <-ctx.Done():
			return
		default:
		}
		frame, err := s.cache.FrameErrContext(ctx, j.cx, j.cz)
		if err != nil {
			select {
			case results <- frameResult{cx: j.cx, cz: j.cz, err: err}:
			case <-ctx.Done():
			}
			return
		}
		select {
		case results <- frameResult{cx: j.cx, cz: j.cz, frame: frame}:
		case <-ctx.Done():
			return
		}
	}
}

// spiralOrder returns chunk coordinates in a square of side (2*radius+1) around
// (cx, cz), ordered from the centre outward in contiguous Chebyshev rings.
func spiralOrder(cx, cz int32, radius int) [][2]int32 {
	if radius < 0 {
		radius = 0
	}
	out := make([][2]int32, 0, (2*radius+1)*(2*radius+1))
	out = append(out, [2]int32{cx, cz})
	for r := 1; r <= radius; r++ {
		// Walk one continuous perimeter: top, right, bottom, left.
		for x := -r; x <= r; x++ {
			out = append(out, [2]int32{cx + int32(x), cz - int32(r)})
		}
		for z := -r + 1; z <= r; z++ {
			out = append(out, [2]int32{cx + int32(r), cz + int32(z)})
		}
		for x := r - 1; x >= -r; x-- {
			out = append(out, [2]int32{cx + int32(x), cz + int32(r)})
		}
		for z := r - 1; z >= -r+1; z-- {
			out = append(out, [2]int32{cx - int32(r), cz + int32(z)})
		}
	}
	return out
}
