package server

import (
	"math"
	"math/rand"
	"sync"
	"time"

	"regionio/internal/world"
)

const (
	// Vanilla 26.1.2 natural mob spawning distances (blocks).
	naturalSpawnMinPlayerDist    = 24.0
	naturalSpawnMinPlayerDistSq  = naturalSpawnMinPlayerDist * naturalSpawnMinPlayerDist
	naturalSpawnSampleMinDist    = 24.5
	naturalSpawnSampleMaxDist    = 56.0
	naturalSpawnAttemptsPerCat   = 8
	naturalSpawnMaxPlayersPerDim = 4
	naturalSpawnLocalCapChunks   = 8
)

var naturalSpawnCategoriesOrder = [...]MobCategory2612{
	MobCategoryMonster,
	MobCategoryCreature,
	MobCategoryWaterCreature,
	MobCategoryWaterAmbient,
	MobCategoryAmbient,
	MobCategoryUndergroundWaterCreature,
	MobCategoryAxolotls,
}

func isNetherBiomeName2612(name string) bool {
	switch name {
	case "minecraft:nether_wastes", "minecraft:soul_sand_valley",
		"minecraft:crimson_forest", "minecraft:warped_forest", "minecraft:basalt_deltas":
		return true
	default:
		return false
	}
}

func isEndBiomeName2612(name string) bool {
	switch name {
	case "minecraft:the_end", "minecraft:end_highlands", "minecraft:end_midlands",
		"minecraft:small_end_islands", "minecraft:end_barrens":
		return true
	default:
		return false
	}
}

func defaultBiomeForDimension2612(dim string) string {
	switch world.NormalizeDimension(dim) {
	case world.DimensionNether:
		return "minecraft:nether_wastes"
	case world.DimensionEnd:
		return "minecraft:the_end"
	default:
		return "minecraft:plains"
	}
}

func (s *Server) naturalSpawnBiomeNameAt(dim string, cache *world.Cache, x, y, z int) string {
	normDim := world.NormalizeDimension(dim)
	if cache == nil {
		return defaultBiomeForDimension2612(normDim)
	}
	biomeName := canonicalNameFast(biomeResourceNameByID(cache.GetBiomeAt(x, y, z)))
	if biomeName == "" {
		return defaultBiomeForDimension2612(normDim)
	}
	// Synthetic flat test worlds in Nether/End default to BiomePlains unless
	// explicitly painted with a dimension biome; fall back gracefully.
	if normDim == world.DimensionNether && !isNetherBiomeName2612(biomeName) {
		return "minecraft:nether_wastes"
	}
	if normDim == world.DimensionEnd && !isEndBiomeName2612(biomeName) {
		return "minecraft:the_end"
	}
	return biomeName
}

func (s *Server) naturalSpawnLightAt(dim string, cache *world.Cache, x, y, z int) (skyEffective, blockLight, internalLight byte, canSeeSky bool) {
	if cache == nil {
		return 0, 0, 0, false
	}
	normDim := world.NormalizeDimension(dim)
	blockLight = byte(cache.BlockLightAt(x, y, z))
	if normDim == world.DimensionOverworld {
		skyRaw := byte(cache.SkyLightAt(x, y, z))
		canSeeSky = skyRaw == 15
		darken := s.SkyDarkening()
		if skyRaw > darken {
			skyEffective = skyRaw - darken
		}
	}
	internalLight = skyEffective
	if blockLight > internalLight {
		internalLight = blockLight
	}
	return skyEffective, blockLight, internalLight, canSeeSky
}

func isDespawnableMobEntity(e *world.Entity) bool {
	if e == nil || e.IsItem() || e.IsExperienceOrb() || IsDecorationEntity(e.TypeName) ||
		IsStandardProjectileEntityType(e.TypeName) || IsFireballEntityType(e.TypeName) ||
		IsWindChargeEntityType(e.TypeName) {
		return false
	}
	switch e.TypeName {
	case EntityTypeFishingBobber, EntityTypeLlamaSpit, EntityTypeLightning,
		EntityTypeEvokerFangs, EntityTypeShulkerBullet:
		return false
	default:
		return true
	}
}

type spawnPlayer struct {
	entityID int32
	dim      string
	x, y, z  float64
	cx, cz   int32
}

type naturalSpawnScratch struct {
	sessions      []*PlayerSession
	allPlayers    []spawnPlayer
	dimPlayers    [3][]spawnPlayer // 0=overworld, 1=the_end, 2=the_nether (alphabetical)
	extraDimNames []string
	extraDimPl    [][]spawnPlayer
	allEntities   []world.Entity
	localCounts   [][MobCategoryCount2612]int
	potentialCalc PotentialCalculator2612
}

var naturalSpawnScratchPool = sync.Pool{
	New: func() any {
		return &naturalSpawnScratch{
			sessions:    make([]*PlayerSession, 0, 16),
			allPlayers:  make([]spawnPlayer, 0, 16),
			allEntities: make([]world.Entity, 0, 128),
			localCounts: make([][MobCategoryCount2612]int, 0, 16),
		}
	},
}

func (s *Server) appendActiveSpawnPlayers(sessionsBuf []*PlayerSession, dst []spawnPlayer) ([]*PlayerSession, []spawnPlayer) {
	sessionsBuf = sessionsBuf[:0]
	s.playersMu.RLock()
	for _, player := range s.players {
		if player != nil && player.IsJoined() {
			sessionsBuf = append(sessionsBuf, player)
		}
	}
	s.playersMu.RUnlock()

	dst = dst[:0]
	for _, session := range sessionsBuf {
		if session.RemovedAfterDeath() || session.HiddenForEndCredits() {
			continue
		}
		session.mu.RLock()
		gm := session.gameMode
		hp := session.health
		pos := session.position
		eid := session.EntityID
		session.mu.RUnlock()
		if gm == GameModeSpectator || hp <= 0 {
			continue
		}
		dim := world.NormalizeDimension(session.Dimension())
		dst = append(dst, spawnPlayer{
			entityID: eid,
			dim:      dim,
			x:        pos[0],
			y:        pos[1],
			z:        pos[2],
			cx:       int32(int64(math.Floor(pos[0])) >> 4),
			cz:       int32(int64(math.Floor(pos[2])) >> 4),
		})
	}
	clear(sessionsBuf)
	return sessionsBuf[:0], dst
}

func nearestPlayerDistSq(players []PlayerSnapshot, x, y, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		dx := x - players[i].X
		dy := y - players[i].Y
		dz := z - players[i].Z
		d2 := dx*dx + dy*dy + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func nearestSpawnPlayerDistSq(players []spawnPlayer, x, y, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		p := &players[i]
		dx := x - p.x
		dy := y - p.y
		dz := z - p.z
		d2 := dx*dx + dy*dy + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func nearestSpawnPlayerHorizDistSq(players []spawnPlayer, x, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		p := &players[i]
		dx := x - p.x
		dz := z - p.z
		d2 := dx*dx + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func addLocalMobCap(players []spawnPlayer, localCounts [][MobCategoryCount2612]int, cat MobCategory2612, cx, cz int32) {
	for i := range players {
		dx := cx - players[i].cx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - players[i].cz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			localCounts[i][cat]++
		}
	}
}

func canSpawnLocalChunk(players []spawnPlayer, localCounts [][MobCategoryCount2612]int, cat MobCategory2612, globalCount, spawnableChunks int, cx, cz int32) bool {
	if cat == MobCategoryMisc {
		return false
	}
	limit := cat.MaxInstancesPerChunk()
	if limit < 0 {
		return false
	}
	if globalCount >= GlobalMobCategoryCap2612(cat, spawnableChunks) {
		return false
	}
	hasNearby := false
	for i := range players {
		dx := cx - players[i].cx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - players[i].cz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			hasNearby = true
			if localCounts[i][cat] < limit {
				return true
			}
		}
	}
	return !hasNearby
}

func nearbyPlayerIDsForChunk(players []PlayerSnapshot, cx, cz int32, dst []int32) []int32 {
	dst = dst[:0]
	for i := range players {
		pcx := int32(int64(math.Floor(players[i].X)) >> 4)
		pcz := int32(int64(math.Floor(players[i].Z)) >> 4)
		dx := cx - pcx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - pcz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			dst = append(dst, players[i].EntityID)
		}
	}
	return dst
}

type chunkRectInterval struct {
	z0, z1 int32
}

// sortInt32NonEscaping sorts a in-place without boxing a into an interface{},
// allowing caller stack buffers to remain on the stack.
func sortInt32NonEscaping(a []int32) {
	if len(a) <= 24 {
		for i := 1; i < len(a); i++ {
			v := a[i]
			j := i - 1
			for j >= 0 && a[j] > v {
				a[j+1] = a[j]
				j--
			}
			a[j+1] = v
		}
		return
	}
	// Iterative heapsort: O(N log N) worst-case, zero heap allocations, no escape.
	n := len(a)
	siftDown := func(lo, hi int) {
		root := lo
		for {
			child := 2*root + 1
			if child >= hi {
				break
			}
			if child+1 < hi && a[child] < a[child+1] {
				child++
			}
			if a[root] >= a[child] {
				return
			}
			a[root], a[child] = a[child], a[root]
			root = child
		}
	}
	for i := n/2 - 1; i >= 0; i-- {
		siftDown(i, n)
	}
	for i := n - 1; i > 0; i-- {
		a[0], a[i] = a[i], a[0]
		siftDown(0, i)
	}
}

func sortChunkRectIntervalsNonEscaping(a []chunkRectInterval) {
	if len(a) <= 24 {
		for i := 1; i < len(a); i++ {
			v := a[i]
			j := i - 1
			for j >= 0 && a[j].z0 > v.z0 {
				a[j+1] = a[j]
				j--
			}
			a[j+1] = v
		}
		return
	}
	n := len(a)
	siftDown := func(lo, hi int) {
		root := lo
		for {
			child := 2*root + 1
			if child >= hi {
				break
			}
			if child+1 < hi && a[child].z0 < a[child+1].z0 {
				child++
			}
			if a[root].z0 >= a[child].z0 {
				return
			}
			a[root], a[child] = a[child], a[root]
			root = child
		}
	}
	for i := n/2 - 1; i >= 0; i-- {
		siftDown(i, n)
	}
	for i := n - 1; i > 0; i-- {
		a[0], a[i] = a[i], a[0]
		siftDown(0, i)
	}
}

func countSpawnableChunksFromCoords(coords [][2]int32) int {
	n := len(coords)
	if n <= 1 {
		return NaturalSpawnerMagicNumber
	}

	var xsStack [64]int32
	var xs []int32
	if n*2 <= len(xsStack) {
		xs = xsStack[:0]
	} else {
		xs = make([]int32, 0, n*2)
	}
	for i := range coords {
		cx := coords[i][0]
		xs = append(xs, cx-naturalSpawnLocalCapChunks, cx+naturalSpawnLocalCapChunks+1)
	}
	sortInt32NonEscaping(xs)
	uniqX := xs[:1]
	for i := 1; i < len(xs); i++ {
		if xs[i] != uniqX[len(uniqX)-1] {
			uniqX = append(uniqX, xs[i])
		}
	}

	var zStack [32]chunkRectInterval
	var zBuf []chunkRectInterval
	if n <= len(zStack) {
		zBuf = zStack[:0]
	} else {
		zBuf = make([]chunkRectInterval, 0, n)
	}

	var total int64
	for xi := 0; xi+1 < len(uniqX); xi++ {
		x0 := uniqX[xi]
		x1 := uniqX[xi+1]
		zBuf = zBuf[:0]
		for i := range coords {
			cx := coords[i][0]
			if cx-naturalSpawnLocalCapChunks <= x0 && cx+naturalSpawnLocalCapChunks+1 >= x1 {
				cz := coords[i][1]
				zBuf = append(zBuf, chunkRectInterval{
					z0: cz - naturalSpawnLocalCapChunks,
					z1: cz + naturalSpawnLocalCapChunks + 1,
				})
			}
		}
		if len(zBuf) == 0 {
			continue
		}
		sortChunkRectIntervalsNonEscaping(zBuf)
		var coveredZ int64
		curStart := zBuf[0].z0
		curEnd := zBuf[0].z1
		for i := 1; i < len(zBuf); i++ {
			if zBuf[i].z0 <= curEnd {
				if zBuf[i].z1 > curEnd {
					curEnd = zBuf[i].z1
				}
			} else {
				coveredZ += int64(curEnd - curStart)
				curStart = zBuf[i].z0
				curEnd = zBuf[i].z1
			}
		}
		coveredZ += int64(curEnd - curStart)
		total += int64(x1-x0) * coveredZ
	}
	if total < NaturalSpawnerMagicNumber {
		return NaturalSpawnerMagicNumber
	}
	return int(total)
}

func mobCategoryFast(norm string) MobCategory2612 {
	switch norm {
	case MobTypeBat:
		return MobCategoryAmbient
	case MobTypeAxolotl:
		return MobCategoryAxolotls
	case MobTypeGlowSquid:
		return MobCategoryUndergroundWaterCreature
	case MobTypeSquid, MobTypeDolphin, MobTypeNautilus:
		return MobCategoryWaterCreature
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		return MobCategoryWaterAmbient
	case MobTypeZombie, MobTypeZombieVillager, MobTypeHusk, MobTypeDrowned,
		MobTypeSkeleton, MobTypeStray, MobTypeBogged, MobTypeParched, MobTypeWitherSkeleton,
		MobTypeCreeper, MobTypeSpider, MobTypeCaveSpider, MobTypeEnderman, MobTypeEndermite,
		MobTypeSilverfish, MobTypeSlime, MobTypeMagmaCube, MobTypeBlaze, MobTypeGhast,
		MobTypePhantom, MobTypeBreeze, MobTypeWitch, MobTypeVindicator, MobTypePillager,
		MobTypeEvoker, MobTypeRavager, MobTypeVex, MobTypeIllusioner,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeShulker,
		MobTypePiglin, MobTypePiglinBrute, MobTypeZombifiedPiglin, MobTypeHoglin, MobTypeZoglin,
		MobTypeWarden, MobTypeWither, MobTypeEnderDragon, MobTypeCreaking, MobTypeZombieNautilus, MobTypeCamelHusk:
		return MobCategoryMonster
	case MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken,
		MobTypeRabbit, MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeLlama, MobTypeTraderLlama, MobTypeCamel, MobTypeSniffer, MobTypeArmadillo,
		MobTypeWolf, MobTypeCat, MobTypeOcelot, MobTypeParrot, MobTypeFox, MobTypePanda,
		MobTypeBee, MobTypeGoat, MobTypeFrog, MobTypeTadpole, MobTypeTurtle, MobTypeStrider,
		MobTypeAllay, MobTypeHappyGhast, "minecraft:polar_bear":
		return MobCategoryCreature
	default:
		return MobCategoryMisc
	}
}

func hasBiomeSpawnCostCandidateFast(norm string) bool {
	switch norm {
	case MobTypeSkeleton, MobTypeGhast, MobTypeEnderman, MobTypeStrider:
		return true
	default:
		return false
	}
}

func countSpawnableChunksForSpawnPlayers(players []spawnPlayer) int {
	if len(players) <= 1 {
		return NaturalSpawnerMagicNumber
	}
	var stackCoords [32][2]int32
	var coords [][2]int32
	if len(players) <= len(stackCoords) {
		coords = stackCoords[:len(players)]
	} else {
		coords = make([][2]int32, len(players))
	}
	for i := range players {
		coords[i] = [2]int32{players[i].cx, players[i].cz}
	}
	return countSpawnableChunksFromCoords(coords)
}

func countSpawnableChunksForPlayers(players []PlayerSnapshot) int {
	if len(players) <= 1 {
		return NaturalSpawnerMagicNumber
	}
	var stackCoords [32][2]int32
	var coords [][2]int32
	if len(players) <= len(stackCoords) {
		coords = stackCoords[:len(players)]
	} else {
		coords = make([][2]int32, len(players))
	}
	for i := range players {
		pcx := int32(int64(math.Floor(players[i].X)) >> 4)
		pcz := int32(int64(math.Floor(players[i].Z)) >> 4)
		coords[i] = [2]int32{pcx, pcz}
	}
	return countSpawnableChunksFromCoords(coords)
}

func resolveNaturalSpawnYForCategory(dim string, cache *world.Cache, cat MobCategory2612, x, z int, playerY int) (int, bool) {
	if cache == nil {
		return 0, false
	}
	minY := cache.MinY()
	maxY := cache.MaxY()
	normDim := world.NormalizeDimension(dim)

	switch cat {
	case MobCategoryWaterCreature, MobCategoryWaterAmbient, MobCategoryUndergroundWaterCreature, MobCategoryAxolotls:
		topScan := 62
		if cat == MobCategoryUndergroundWaterCreature || cat == MobCategoryAxolotls {
			topScan = 30
		}
		if topScan > maxY-2 {
			topScan = maxY - 2
		}
		lowScan := playerY - 24
		if lowScan < minY+1 {
			lowScan = minY + 1
		}
		for y := topScan; y >= lowScan; y-- {
			if cache.GetBlock(x, y, z) == world.StateWater {
				return y, true
			}
		}
		return 0, false

	case MobCategoryCreature:
		if normDim == world.DimensionNether {
			topScan := playerY + 16
			if topScan > 124 {
				topScan = 124
			}
			if topScan > maxY-2 {
				topScan = maxY - 2
			}
			lowScan := playerY - 24
			if lowScan < minY+1 {
				lowScan = minY + 1
			}
			if topScan < lowScan {
				return 0, false
			}
			cur := cache.GetBlock(x, topScan, z)
			for y := topScan; y >= lowScan; y-- {
				below := cache.GetBlock(x, y-1, z)
				if below == world.StateLava && isPassableBlock(cur) {
					return y, true
				}
				cur = below
			}
			return 0, false
		}
		return cache.SafeSpawnY(x, z)

	case MobCategoryAmbient:
		if normDim != world.DimensionOverworld {
			return 0, false
		}
		topScan := playerY + 12
		if topScan > 62 {
			topScan = 62
		}
		lowScan := playerY - 24
		if lowScan < minY+1 {
			lowScan = minY + 1
		}
		if topScan < lowScan {
			return 0, false
		}
		cur := cache.GetBlock(x, topScan, z)
		for y := topScan; y >= lowScan; y-- {
			below := cache.GetBlock(x, y-1, z)
			if isPassableBlock(cur) && isSolidGroundBlock(below) {
				return y, true
			}
			cur = below
		}
		return 0, false

	default: // MobCategoryMonster
		if topY, ok := cache.SafeSpawnY(x, z); ok {
			return topY, true
		}
		return 0, false
	}
}

func (s *Server) canSpawnMobEntryAt(
	dim, biomeName string,
	cache *world.Cache,
	cat MobCategory2612,
	mobType string,
	x, y, z int,
	worldSeed, dayTime int64,
	rng *rand.Rand,
) (canSeeSky bool, ok bool) {
	skyEffective, blockLight, internalLight, canSeeSky := s.naturalSpawnLightAt(dim, cache, x, y, z)
	switch cat {
	case MobCategoryMonster:
		return canSeeSky, canMonsterSpawnAt2612(dim, biomeName, mobType, cache, x, y, z, skyEffective, blockLight, internalLight, canSeeSky, worldSeed, dayTime, rng)
	case MobCategoryCreature:
		floor := cache.GetBlock(x, y-1, z)
		if !canCreatureSpawnOnBlock2612(mobType, floor) {
			return canSeeSky, false
		}
		if !isColumnPassableAt(cache, x, y, z) {
			return canSeeSky, false
		}
		if canonicalNameFast(mobType) == MobTypeStrider {
			return canSeeSky, true
		}
		return canSeeSky, internalLight >= PassiveMinLightLevel
	case MobCategoryAmbient:
		if y >= 63 || canSeeSky || internalLight > 4 {
			return canSeeSky, false
		}
		return canSeeSky, isPassableBlock(cache.GetBlock(x, y, z))
	case MobCategoryWaterCreature, MobCategoryWaterAmbient:
		return canSeeSky, cache.GetBlock(x, y, z) == world.StateWater
	case MobCategoryUndergroundWaterCreature, MobCategoryAxolotls:
		if y > 30 || internalLight > 0 || cache.GetBlock(x, y, z) != world.StateWater {
			return canSeeSky, false
		}
		return canSeeSky, true
	default:
		return canSeeSky, false
	}
}

// TickNaturalMobSpawning runs one vanilla 26.1.2 biome-aware natural mob
// spawning and distance/Peaceful despawn pass across all dimensions with active
// non-spectator players. Returns the total number of mobs spawned.
func (s *Server) TickNaturalMobSpawning(rng *rand.Rand) int {
	if s == nil || s.entities == nil || !s.DoMobSpawning() {
		return 0
	}

	sc := naturalSpawnScratchPool.Get().(*naturalSpawnScratch)
	defer func() {
		// Clear references to external slices/strings before returning to pool.
		clear(sc.allEntities)
		sc.allEntities = sc.allEntities[:0]
		sc.allPlayers = sc.allPlayers[:0]
		for i := range sc.dimPlayers {
			sc.dimPlayers[i] = sc.dimPlayers[i][:0]
		}
		for i := range sc.extraDimPl {
			sc.extraDimPl[i] = sc.extraDimPl[i][:0]
		}
		sc.extraDimNames = sc.extraDimNames[:0]
		sc.potentialCalc.charges = sc.potentialCalc.charges[:0]
		naturalSpawnScratchPool.Put(sc)
	}()

	sc.sessions, sc.allPlayers = s.appendActiveSpawnPlayers(sc.sessions, sc.allPlayers)
	if len(sc.allPlayers) == 0 {
		return 0
	}

	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}

	// Partition players by dimension in canonical alphabetical order:
	// 0: minecraft:overworld, 1: minecraft:the_end, 2: minecraft:the_nether.
	for i := range sc.dimPlayers {
		sc.dimPlayers[i] = sc.dimPlayers[i][:0]
	}
	sc.extraDimNames = sc.extraDimNames[:0]
	for i := range sc.extraDimPl {
		sc.extraDimPl[i] = sc.extraDimPl[i][:0]
	}
	for i := range sc.allPlayers {
		p := sc.allPlayers[i]
		switch p.dim {
		case world.DimensionOverworld:
			sc.dimPlayers[0] = append(sc.dimPlayers[0], p)
		case world.DimensionEnd:
			sc.dimPlayers[1] = append(sc.dimPlayers[1], p)
		case world.DimensionNether:
			sc.dimPlayers[2] = append(sc.dimPlayers[2], p)
		default:
			idx := -1
			for ei, name := range sc.extraDimNames {
				if name == p.dim {
					idx = ei
					break
				}
			}
			if idx < 0 {
				idx = len(sc.extraDimNames)
				sc.extraDimNames = append(sc.extraDimNames, p.dim)
				if idx >= len(sc.extraDimPl) {
					sc.extraDimPl = append(sc.extraDimPl, nil)
				}
			}
			sc.extraDimPl[idx] = append(sc.extraDimPl[idx], p)
		}
	}

	var stdDimNames = [3]string{world.DimensionOverworld, world.DimensionEnd, world.DimensionNether}
	type dimWorkItem struct {
		dim     string
		players []spawnPlayer
	}
	var workStack [4]dimWorkItem
	work := workStack[:0]
	for i := 0; i < 3; i++ {
		if len(sc.dimPlayers[i]) > 0 {
			work = append(work, dimWorkItem{dim: stdDimNames[i], players: sc.dimPlayers[i]})
		}
	}
	for i, name := range sc.extraDimNames {
		if len(sc.extraDimPl[i]) > 0 {
			work = append(work, dimWorkItem{dim: name, players: sc.extraDimPl[i]})
		}
	}
	if len(sc.extraDimNames) > 0 {
		for i := 1; i < len(work); i++ {
			v := work[i]
			j := i - 1
			for j >= 0 && work[j].dim > v.dim {
				work[j+1] = work[j]
				j--
			}
			work[j+1] = v
		}
	}

	diff := s.Difficulty()
	allowMonsters := diff != DifficultyPeaceful && s.SpawnMonsters()
	allowAnimals := s.SpawnAnimals()
	gameTime, dayTime := s.WorldTime()
	worldSeed := s.cfg.WorldSeed
	moonBright := MoonBrightness2612(dayTime)
	effectiveDiff := EffectiveRegionalDifficulty2612(diff, gameTime, 0, moonBright)
	specialMult := ClampedSpecialDifficultyMultiplier2612(effectiveDiff)

	simDistBlocks := float64(s.SimulationDistance()) * 16.0
	baseSampleMax := naturalSpawnSampleMaxDist
	if simDistBlocks > naturalSpawnSampleMinDist+4.0 && simDistBlocks < baseSampleMax {
		baseSampleMax = simDistBlocks
	}

	sc.allEntities = s.entities.AppendAll(sc.allEntities[:0])
	totalSpawned := 0

	for _, item := range work {
		dim := item.dim
		dimPlayers := item.players
		cache := s.chunksForDim(dim)
		if cache == nil {
			continue
		}

		spawnableChunks := countSpawnableChunksForSpawnPlayers(dimPlayers)
		var globalCounts [MobCategoryCount2612]int
		if cap(sc.localCounts) < len(dimPlayers) {
			sc.localCounts = make([][MobCategoryCount2612]int, len(dimPlayers))
		} else {
			sc.localCounts = sc.localCounts[:len(dimPlayers)]
			clear(sc.localCounts)
		}
		sc.potentialCalc.charges = sc.potentialCalc.charges[:0]

		// Pass 1: distance/Peaceful despawn check + per-category cap & potential energy tally.
		for i := range sc.allEntities {
			e := &sc.allEntities[i]
			if e.EffectiveDimension() != dim || e.IsItem() || e.IsExperienceOrb() {
				continue
			}
			norm := canonicalNameFast(e.TypeName)
			cat := mobCategoryFast(norm)
			if cat == MobCategoryMisc {
				continue
			}

			// Despawn check (vanilla 26.1.2 Mob.checkDespawn via EvaluateMobDespawn2612):
			//   - Peaceful: hostile monsters (except Ender Dragon) despawn immediately.
			//   - <= 32 blocks: reset idle noActionTicks to 0.
			//   - > 32 blocks: check real persistence, CustomName, tamed, leashed, and
			//     riding/ridden flags; increment noActionTicks and roll vanilla 1/800
			//     random despawn once noActionTicks > 600, or despawn immediately > 128
			//     (64 for WATER_AMBIENT) if not persistent.
			despawned := false
			if diff == DifficultyPeaceful && cat == MobCategoryMonster {
				if norm != MobTypeEnderDragon {
					despawned = true
				}
			} else if !cat.IsPersistent() {
				distSq := nearestSpawnPlayerDistSq(dimPlayers, e.X, e.Y, e.Z)
				noDespawnDist := float64(cat.NoDespawnDistance())
				if distSq <= noDespawnDist*noDespawnDist {
					s.resetMobNoActionTicksFast(e.ID)
				} else {
					persistent, hasCustomName := s.mobDespawnPersistenceFlags(e.ID, norm)
					tamed := s.isMobTamedFast(e.ID)
					leashed := s.isEntityLeashedFast(e.ID)
					isRidingOrRidden := s.isMobRidingOrRiddenFast(e.ID, norm)
					curNoAction := s.MobNoActionTicks(e.ID)
					shouldDespawn, nextNoAction := EvaluateMobDespawn2612(
						norm, math.Sqrt(distSq), curNoAction,
						persistent, hasCustomName, tamed, leashed, isRidingOrRidden,
						diff, rng,
					)
					if shouldDespawn {
						despawned = true
					} else if nextNoAction != curNoAction {
						s.SetMobNoActionTicks(e.ID, nextNoAction)
					}
				}
			}
			if despawned {
				s.entities.Remove(e.ID)
				s.deleteMobNoActionState(e.ID)
				continue
			}

			globalCounts[cat]++
			ecx := int32(int64(math.Floor(e.X)) >> 4)
			ecz := int32(int64(math.Floor(e.Z)) >> 4)
			addLocalMobCap(dimPlayers, sc.localCounts, cat, ecx, ecz)

			if hasBiomeSpawnCostCandidateFast(norm) {
				ebx := int(math.Floor(e.X))
				eby := int(math.Floor(e.Y))
				ebz := int(math.Floor(e.Z))
				eBiome := s.naturalSpawnBiomeNameAt(dim, cache, ebx, eby, ebz)
				if cost, hasCost := BiomeMobSpawnCost2612(eBiome, norm); hasCost {
					sc.potentialCalc.AddCharge(ebx, eby, ebz, cost.Charge)
				}
			}
		}

		// Bound the number of anchor players iterated per tick for predictable CPU cost.
		anchorLimit := len(dimPlayers)
		if anchorLimit > naturalSpawnMaxPlayersPerDim {
			anchorLimit = naturalSpawnMaxPlayersPerDim
		}

		// Pass 2: category-capped, biome-aware pack spawning around players.
		for _, cat := range naturalSpawnCategoriesOrder {
			if cat == MobCategoryMonster && !allowMonsters {
				continue
			}
			if cat.IsFriendly() && !allowAnimals {
				continue
			}
			// Nether biomes only have Monster + Creature (Strider) spawn tables;
			// End biomes only have Monster (Enderman) spawn tables.
			if dim == world.DimensionEnd && cat != MobCategoryMonster {
				continue
			}
			if dim == world.DimensionNether && cat != MobCategoryMonster && cat != MobCategoryCreature {
				continue
			}
			if !CanSpawnForCategory2612(cat, globalCounts[cat], spawnableChunks, nil, nil) {
				continue
			}

			despawnDist := float64(cat.DespawnDistance())
			despawnDistSq := despawnDist * despawnDist
			sampleMax := baseSampleMax
			if sampleMax > despawnDist-1.0 {
				sampleMax = despawnDist - 1.0
			}
			if sampleMax <= naturalSpawnSampleMinDist {
				continue
			}

			for pIdx := 0; pIdx < anchorLimit; pIdx++ {
				if !CanSpawnForCategory2612(cat, globalCounts[cat], spawnableChunks, nil, nil) {
					break
				}
				anchor := dimPlayers[pIdx]
				if len(dimPlayers) > anchorLimit {
					anchor = dimPlayers[rng.Intn(len(dimPlayers))]
				}
				anchorY := int(math.Floor(anchor.y))

				for attempt := 0; attempt < naturalSpawnAttemptsPerCat; attempt++ {
					angle := rng.Float64() * 2 * math.Pi
					dist := naturalSpawnSampleMinDist + rng.Float64()*(sampleMax-naturalSpawnSampleMinDist)
					ax := int(math.Floor(anchor.x + math.Cos(angle)*dist))
					az := int(math.Floor(anchor.z + math.Sin(angle)*dist))

					acx := int32(ax >> 4)
					acz := int32(az >> 4)
					if !canSpawnLocalChunk(dimPlayers, sc.localCounts, cat, globalCounts[cat], spawnableChunks, acx, acz) {
						continue
					}
					if nearestSpawnPlayerHorizDistSq(dimPlayers, float64(ax)+0.5, float64(az)+0.5) > despawnDistSq {
						continue
					}

					ay, ok := resolveNaturalSpawnYForCategory(dim, cache, cat, ax, az, anchorY)
					if !ok {
						continue
					}
					d2 := nearestSpawnPlayerDistSq(dimPlayers, float64(ax)+0.5, float64(ay), float64(az)+0.5)
					if d2 < naturalSpawnMinPlayerDistSq || d2 > despawnDistSq {
						continue
					}

					biomeName := s.naturalSpawnBiomeNameAt(dim, cache, ax, ay, az)
					entries := BiomeSpawnTableForCategory2612(biomeName, cat)
					if len(entries) == 0 {
						continue
					}
					entry, packSize, selOK := SelectWeightedBiomeSpawn2612(entries, rng)
					if !selOK || entry.TypeName == "" {
						continue
					}

					spawnedInPack := 0
					maxPackTries := packSize * 2
					if maxPackTries < 4 {
						maxPackTries = 4
					}
					capCX, capCZ := acx, acz
					for tryIdx := 0; tryIdx < maxPackTries && spawnedInPack < packSize; tryIdx++ {
						if !canSpawnLocalChunk(dimPlayers, sc.localCounts, cat, globalCounts[cat], spawnableChunks, capCX, capCZ) {
							break
						}
						mx, my, mz := ax, ay, az
						if tryIdx > 0 {
							mx = ax + rng.Intn(11) - 5
							mz = az + rng.Intn(11) - 5
							var yOK bool
							my, yOK = resolveNaturalSpawnYForCategory(dim, cache, cat, mx, mz, anchorY)
							if !yOK {
								continue
							}
						}
						md2 := nearestSpawnPlayerDistSq(dimPlayers, float64(mx)+0.5, float64(my), float64(mz)+0.5)
						if md2 < naturalSpawnMinPlayerDistSq || md2 > despawnDistSq {
							continue
						}

						mBiome := biomeName
						if tryIdx > 0 {
							mBiome = s.naturalSpawnBiomeNameAt(dim, cache, mx, my, mz)
						}
						cost, hasCost := BiomeMobSpawnCost2612(mBiome, entry.TypeName)
						if hasCost && !sc.potentialCalc.CanSpawnWithinEnergyBudget(mx, my, mz, cost) {
							continue
						}

						canSeeSky, validPos := s.canSpawnMobEntryAt(dim, mBiome, cache, cat, entry.TypeName, mx, my, mz, worldSeed, dayTime, rng)
						if !validPos {
							continue
						}

						spawnedIDs, spawned := s.SpawnNaturalMobWithEquipmentAndJockey2612(
							dim,
							float64(mx)+0.5, float64(my), float64(mz)+0.5,
							entry.TypeName, mBiome, canSeeSky, diff, specialMult, rng,
						)
						if !spawned || len(spawnedIDs) == 0 {
							continue
						}

						mcx := int32(mx >> 4)
						mcz := int32(mz >> 4)
						capCX, capCZ = mcx, mcz
						for _, sid := range spawnedIDs {
							if ent := s.entities.Get(sid); ent != nil {
								eCat := MobCategoryForEntityType(ent.TypeName)
								if eCat != MobCategoryMisc {
									globalCounts[eCat]++
									addLocalMobCap(dimPlayers, sc.localCounts, eCat, mcx, mcz)
								}
							}
						}
						if hasCost {
							sc.potentialCalc.AddCharge(mx, my, mz, cost.Charge)
						}
						spawnedInPack++
						totalSpawned += len(spawnedIDs)
					}
					if spawnedInPack > 0 {
						break
					}
				}
			}
		}
	}

	return totalSpawned
}

func (s *Server) spawnRandomMobNearPlayer(rng *rand.Rand) bool {
	return s.TickNaturalMobSpawning(rng) > 0
}

// MobNoActionTicks returns the accumulated idle ticks (vanilla `LivingEntity.noActionTime`)
// spent by entityID beyond 32 blocks from the nearest player.
func (s *Server) MobNoActionTicks(entityID int32) int {
	if s == nil || entityID <= 0 {
		return 0
	}
	raw, ok := mobSystemsManagers.Load(s)
	if !ok {
		return 0
	}
	mgr := raw.(*serverMobSystemsManager)
	mgr.mu.RLock()
	st := mgr.meta[entityID]
	var ticks int
	if st != nil {
		ticks = st.NoActionTicks
	}
	mgr.mu.RUnlock()
	return ticks
}

// SetMobNoActionTicks updates the idle `NoActionTicks` counter for entityID.
func (s *Server) SetMobNoActionTicks(entityID int32, ticks int) {
	if s == nil || entityID <= 0 {
		return
	}
	if ticks <= 0 {
		s.resetMobNoActionTicksFast(entityID)
		return
	}
	mgr := s.mobSystemsMgr()
	mgr.mu.Lock()
	st := mgr.getOrCreate(entityID)
	st.NoActionTicks = ticks
	mgr.mu.Unlock()
}

func (s *Server) resetMobNoActionTicksFast(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	raw, ok := mobSystemsManagers.Load(s)
	if !ok {
		return
	}
	mgr := raw.(*serverMobSystemsManager)
	mgr.mu.RLock()
	st := mgr.meta[entityID]
	needsReset := st != nil && st.NoActionTicks != 0
	mgr.mu.RUnlock()
	if !needsReset {
		return
	}
	mgr.mu.Lock()
	if cur := mgr.meta[entityID]; cur != nil {
		cur.NoActionTicks = 0
	}
	mgr.mu.Unlock()
}

func (s *Server) deleteMobNoActionState(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	raw, ok := mobSystemsManagers.Load(s)
	if !ok {
		return
	}
	mgr := raw.(*serverMobSystemsManager)
	mgr.mu.Lock()
	delete(mgr.meta, entityID)
	mgr.mu.Unlock()
}

func (s *Server) mobDespawnPersistenceFlags(entityID int32, norm string) (persistent, hasCustomName bool) {
	if s == nil || entityID <= 0 {
		return false, false
	}
	if raw, ok := mobSystemsManagers.Load(s); ok {
		mgr := raw.(*serverMobSystemsManager)
		mgr.mu.RLock()
		if st := mgr.meta[entityID]; st != nil {
			persistent = st.PersistenceRequired
			hasCustomName = st.CustomName != ""
		}
		mgr.mu.RUnlock()
	}
	if persistent && hasCustomName {
		return true, true
	}
	switch norm {
	case MobTypeGuardian, MobTypeElderGuardian:
		if _, ok := aquaticManagers.Load(s); ok {
			if st, found := s.GetGuardianState(entityID); found && st.PersistenceRequired {
				persistent = true
			}
		}
	case MobTypeEndermite:
		if _, ok := serverEndermanManagers.Load(s); ok {
			if st, found := s.GetEndermiteState(entityID); found && st.PersistenceRequired {
				persistent = true
			}
		}
	case MobTypeCamelHusk:
		if _, ok := happyGhastParchedManagers.Load(s); ok {
			if st, found := s.GetCamelHuskState(entityID); found && st.PersistenceRequired {
				persistent = true
			}
		}
	case MobTypeWarden:
		if _, ok := serverWardens.Load(s); ok {
			if st, found := s.GetWardenState(entityID); found && st.PersistenceRequired {
				persistent = true
			}
		}
	case MobTypeCreaking:
		if st, found := s.GetCreakingState(entityID); found && st.PersistenceRequired {
			persistent = true
		}
	case MobTypeBee:
		if !hasCustomName && s.BeeCustomName(entityID) != "" {
			hasCustomName = true
		}
	case MobTypeRabbit:
		if !hasCustomName {
			if st, found := s.GetRabbitState(entityID); found && st.CustomName != "" {
				hasCustomName = true
			}
		}
	case MobTypeVindicator:
		if !hasCustomName {
			if raw, ok := illagerManagers.Load(s); ok {
				mgr := raw.(*serverIllagerManager)
				mgr.mu.RLock()
				if st := mgr.illagers[entityID]; st != nil && st.CustomName != "" {
					hasCustomName = true
				}
				mgr.mu.RUnlock()
			}
		}
	}
	return persistent, hasCustomName
}

func (s *Server) isMobTamedFast(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	if _, ok := serverTamedManagers.Load(s); !ok {
		return false
	}
	return s.IsMobTamed(entityID)
}

func (s *Server) isEntityLeashedFast(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	if _, ok := leashManagers.Load(s); !ok {
		return false
	}
	return s.IsEntityLeashed(entityID)
}

// isMobRidingOrRiddenFast reports whether entityID is currently riding a vehicle/mount
// or carrying a passenger/rider (protecting both riders and mounts from natural despawn).
func (s *Server) isMobRidingOrRiddenFast(entityID int32, norm string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	if raw, ok := serverVehicleManagers.Load(s); ok {
		vm := raw.(*serverVehicleManager)
		vm.mu.Lock()
		riding := vm.byPassengerEntity[entityID] > 0
		ridden := false
		if !riding {
			if vst := vm.vehicles[entityID]; vst != nil && len(vst.Passengers) > 0 {
				ridden = true
			}
		}
		vm.mu.Unlock()
		if riding || ridden {
			return true
		}
	}
	if raw, ok := equineManagers.Load(s); ok {
		em := raw.(*serverEquineManager)
		em.mu.RLock()
		mounted := false
		if est := em.equines[entityID]; est != nil && est.RiderEntityID > 0 {
			mounted = true
		} else {
			for _, est := range em.equines {
				if est != nil && est.RiderEntityID == entityID {
					mounted = true
					break
				}
			}
		}
		em.mu.RUnlock()
		if mounted {
			return true
		}
	}
	if raw, ok := camelManagers.Load(s); ok {
		cm := raw.(*serverCamelManager)
		cm.mu.RLock()
		mounted := false
		if cst := cm.camels[entityID]; cst != nil && len(cst.Passengers) > 0 {
			mounted = true
		} else {
			for _, cst := range cm.camels {
				if cst == nil {
					continue
				}
				for _, pid := range cst.Passengers {
					if pid == entityID {
						mounted = true
						break
					}
				}
				if mounted {
					break
				}
			}
		}
		cm.mu.RUnlock()
		if mounted {
			return true
		}
	}
	if raw, ok := illagerManagers.Load(s); ok {
		im := raw.(*serverIllagerManager)
		im.mu.RLock()
		mounted := false
		if rst := im.ravagers[entityID]; rst != nil && rst.RiderEntityID > 0 {
			mounted = true
		} else {
			for _, rst := range im.ravagers {
				if rst != nil && rst.RiderEntityID == entityID {
					mounted = true
					break
				}
			}
		}
		im.mu.RUnlock()
		if mounted {
			return true
		}
	}
	if norm == MobTypeStrider {
		if st, ok := s.GetStriderState(entityID); ok && st.RiderEntityID > 0 {
			return true
		}
	}
	return false
}
