package server

import (
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ExplosionSourceCategory classifies an explosion for gamerule drop-decay and griefing checks.
type ExplosionSourceCategory uint8

const (
	// ExplosionSourceTNT represents TNT blocks and TNT minecarts (uses tntExplosionDropDecay, default false).
	ExplosionSourceTNT ExplosionSourceCategory = iota
	// ExplosionSourceMob represents creeper, wither, ghast fireball, etc. (uses mobExplosionDropDecay, default true, and mobGriefing).
	ExplosionSourceMob
	// ExplosionSourceBlock represents beds in Nether/End, respawn anchors outside Nether, and end crystals (uses blockExplosionDropDecay, default true).
	ExplosionSourceBlock
)

// LevelEventParticlesExplosion is the LevelEvent ID for explosion emitter particles.
const LevelEventParticlesExplosion int32 = 2008

// ExplosionOptions configures a server-side explosion detonation.
type ExplosionOptions struct {
	Dimension      string
	X, Y, Z        float64
	Radius         float64
	Category       ExplosionSourceCategory
	DamageCause    string
	SourceEntityID int32
	SourceMobType  string
	Activator      *PlayerSession
	CausesFire     bool
	BreakBlocks    *bool // nil = automatic (true for TNT/Block, s.MobGriefing() for Mob)
	Rng            *rand.Rand
}

// ExplosionResult summarizes the effects of a detonated explosion.
type ExplosionResult struct {
	DestroyedBlocks  []world.BlockPos
	DroppedItems     []world.ItemStack
	ChainTNTEntities []int32
	FirePlaced       []world.BlockPos
	PlayersDamaged   int
	MobsDamaged      int
}

// Convenience gamerule accessors for explosions and fire spread.

// TNTExplodes returns the current value of the tntExplodes gamerule (default true).
func (s *Server) TNTExplodes() bool {
	if s == nil {
		return true
	}
	return s.GameRuleBool("tntExplodes")
}

// SetTNTExplodes updates the tntExplodes gamerule and synchronizes all dimension caches.
func (s *Server) SetTNTExplodes(v bool) {
	if s == nil {
		return
	}
	s.SetGameRuleBool("tntExplodes", v)
	s.syncTNTAndFireRulesToCaches()
}

// DoFireTick returns the current value of the doFireTick gamerule (default true).
func (s *Server) DoFireTick() bool {
	if s == nil {
		return true
	}
	return s.GameRuleBool("doFireTick")
}

// SetDoFireTick updates the doFireTick gamerule and synchronizes all dimension caches.
func (s *Server) SetDoFireTick(v bool) {
	if s == nil {
		return
	}
	s.SetGameRuleBool("doFireTick", v)
	s.syncTNTAndFireRulesToCaches()
}

// BlockExplosionDropDecay returns the blockExplosionDropDecay gamerule (default true).
func (s *Server) BlockExplosionDropDecay() bool {
	if s == nil {
		return true
	}
	return s.GameRuleBool("blockExplosionDropDecay")
}

// SetBlockExplosionDropDecay updates the blockExplosionDropDecay gamerule.
func (s *Server) SetBlockExplosionDropDecay(v bool) {
	if s == nil {
		return
	}
	s.SetGameRuleBool("blockExplosionDropDecay", v)
}

// MobExplosionDropDecay returns the mobExplosionDropDecay gamerule (default true).
func (s *Server) MobExplosionDropDecay() bool {
	if s == nil {
		return true
	}
	return s.GameRuleBool("mobExplosionDropDecay")
}

// SetMobExplosionDropDecay updates the mobExplosionDropDecay gamerule.
func (s *Server) SetMobExplosionDropDecay(v bool) {
	if s == nil {
		return
	}
	s.SetGameRuleBool("mobExplosionDropDecay", v)
}

// TNTExplosionDropDecay returns the tntExplosionDropDecay gamerule (default false).
func (s *Server) TNTExplosionDropDecay() bool {
	if s == nil {
		return false
	}
	return s.GameRuleBool("tntExplosionDropDecay")
}

// SetTNTExplosionDropDecay updates the tntExplosionDropDecay gamerule.
func (s *Server) SetTNTExplosionDropDecay(v bool) {
	if s == nil {
		return
	}
	s.SetGameRuleBool("tntExplosionDropDecay", v)
}

func (s *Server) syncTNTAndFireRulesToCaches() {
	if s == nil {
		return
	}
	tntExplodes := s.TNTExplodes()
	doFireTick := s.DoFireTick()
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if c := s.DimensionChunks(dim); c != nil {
			c.SetTNTExplodes(tntExplodes)
			c.SetDoFireTick(doFireTick)
			c.SetFireDimension(dim)
		}
	}
}

// ShouldExplosionDecayDrops reports whether block drops from an explosion of
// category are subject to 1/radius probability decay under the current gamerules:
//   - ExplosionSourceTNT   -> tntExplosionDropDecay (default false -> 100% drops)
//   - ExplosionSourceMob   -> mobExplosionDropDecay (default true  -> 1/radius drops)
//   - ExplosionSourceBlock -> blockExplosionDropDecay (default true -> 1/radius drops)
func (s *Server) ShouldExplosionDecayDrops(category ExplosionSourceCategory) bool {
	switch category {
	case ExplosionSourceTNT:
		return s.TNTExplosionDropDecay()
	case ExplosionSourceMob:
		return s.MobExplosionDropDecay()
	case ExplosionSourceBlock:
		return s.BlockExplosionDropDecay()
	default:
		return true
	}
}

// RollExplosionBlockDrop determines whether a block of state destroyed by an
// explosion of radius drops its item when decayEnabled is active.
// Blocks that survive explosions in vanilla (shulker boxes, beacons, conduits,
// dragon eggs, heads) always drop. When decayEnabled is false, all eligible
// blocks drop with 100% probability. When decayEnabled is true, each block
// drops with probability 1.0 / radius.
func RollExplosionBlockDrop(state uint16, radius float64, decayEnabled bool, rng *rand.Rand) bool {
	if world.AlwaysDropsFromExplosion(state) {
		return true
	}
	if !decayEnabled || radius <= 1.0 {
		return true
	}
	if rng == nil {
		return false
	}
	return rng.Float64() <= (1.0 / radius)
}

// PlayerArmorMetas returns the ItemMeta slice for the 4 armor slots (head=5, chest=6, legs=7, feet=8)
// currently worn by session.
func PlayerArmorMetas(session *PlayerSession) []ItemMeta {
	if session == nil {
		return nil
	}
	var metas []ItemMeta
	for _, slot := range []int{5, 6, 7, 8} {
		if !session.InventorySlot(slot).IsEmpty() {
			metas = append(metas, GetSlotItemMeta(session, slot))
		}
	}
	return metas
}

// PlayerBlastProtectionReduction returns the fractional explosion damage reduction
// in [0.0, 0.80] from Protection and Blast Protection enchantments on session's armor.
func PlayerBlastProtectionReduction(session *PlayerSession) float32 {
	metas := PlayerArmorMetas(session)
	if len(metas) == 0 {
		return 0
	}
	return EnchantmentArmorProtection(metas, "explosion")
}

// PlayerMaxBlastProtectionLevel returns the highest Blast Protection level (0..4+)
// across session's worn armor pieces (used for 15%-per-level knockback reduction).
func PlayerMaxBlastProtectionLevel(session *PlayerSession) int {
	maxLvl := 0
	for _, m := range PlayerArmorMetas(session) {
		if lvl := m.EnchantmentLevel(EnchantBlastProtection); lvl > maxLvl {
			maxLvl = lvl
		}
	}
	return maxLvl
}

// DetonateExplosion executes a full vanilla 26.1.2 explosion in opts.Dimension:
//   - Casts 1352 rays through the world cache, respecting block blast resistances
//     and underwater attenuation
//   - Drops block items according to blockExplosionDropDecay / mobExplosionDropDecay /
//     tntExplosionDropDecay (and doTileDrops), plus container contents
//   - Triggers chain-detonation of any destroyed minecraft:tnt blocks with a
//     shortened 10..29 tick fuse (when tntExplodes is true)
//   - Ignites fire on 1/3 of exposed solid surfaces when opts.CausesFire is true
//   - Computes raycast exposure (shielding) for nearby players and mobs, applying
//     distance- and exposure-scaled damage and knockback reduced by Blast Protection
func (s *Server) DetonateExplosion(opts ExplosionOptions) ExplosionResult {
	var result ExplosionResult
	if s == nil || opts.Radius <= 0 {
		return result
	}
	dim := world.NormalizeDimension(opts.Dimension)
	cache := s.BindTNTAndFireMechanics(dim)

	rng := opts.Rng
	if rng == nil {
		ds := s.dispenserState()
		ds.mu.Lock()
		seed := ds.rng.Int63()
		ds.mu.Unlock()
		rng = rand.New(rand.NewSource(seed))
	}

	canGrief := true
	if opts.BreakBlocks != nil {
		canGrief = *opts.BreakBlocks
	} else if opts.Category == ExplosionSourceMob {
		canGrief = s.MobGriefing() && s.CreeperBlockGriefing()
	}

	cause := opts.DamageCause
	if cause == "" {
		switch opts.Category {
		case ExplosionSourceTNT:
			cause = "explosion"
		case ExplosionSourceMob:
			if opts.SourceMobType != "" {
				cause = opts.SourceMobType
			} else {
				cause = "explosion"
			}
		case ExplosionSourceBlock:
			cause = "bad_respawn_point"
		default:
			cause = "explosion"
		}
	}

	cx := int32(int64(math.Floor(opts.X)) >> 4)
	cz := int32(int64(math.Floor(opts.Z)) >> 4)
	soundSrc := SoundSourceBlocks
	if opts.Category == ExplosionSourceMob {
		soundSrc = SoundSourceHostile
	}
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.generic.explode", soundSrc, opts.X, opts.Y, opts.Z, 4.0, 0.8, 0))
	s.BroadcastDimensionChunk(dim, cx, cz, PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventParticlesExplosion, int(math.Floor(opts.X)), int(math.Floor(opts.Y)), int(math.Floor(opts.Z)), 0, false))
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventExplode,
		X:              opts.X,
		Y:              opts.Y,
		Z:              opts.Z,
		Player:         opts.Activator,
		SourceEntityID: opts.SourceEntityID,
	})

	// 1. Damage entities (players, mobs, decorations, items, and primed TNT) BEFORE
	// removing blocks so raycast exposure reflects the shielding blocks that absorbed the blast!
	s.applyExplosionEntityEffects(dim, cache, opts, cause, &result)

	// 2. Raycast & destroy blocks, spawn block drops & chain TNT, and ignite fire.
	if cache != nil && canGrief {
		rayRes := cache.SimulateExplosionRays(opts.X, opts.Y, opts.Z, opts.Radius, opts.CausesFire, true, rng)
		decayEnabled := s.ShouldExplosionDecayDrops(opts.Category)
		tileDrops := s.DoTileDrops()
		tntExplodes := s.TNTExplodes()

		var directChanges []world.BlockChange
		var allLight []world.ChunkPos
		var cascadedRes world.BlockUpdateResult
		seenLight := make(map[world.ChunkPos]bool)
		recordUpdate := func(primaryPos world.BlockPos, primaryState uint16, upd world.BlockUpdateResult) {
			for _, ch := range upd.Changes {
				if ch.Pos == primaryPos || isMultiBlockPartnerChange(primaryPos, primaryState, ch.Pos, ch.OldState) {
					directChanges = append(directChanges, ch)
				} else {
					cascadedRes.Changes = append(cascadedRes.Changes, ch)
				}
			}
			for _, lc := range upd.LightChanged {
				if !seenLight[lc] {
					seenLight[lc] = true
					allLight = append(allLight, lc)
				}
			}
			if len(upd.Drops) > 0 {
				cascadedRes.Drops = append(cascadedRes.Drops, upd.Drops...)
				for _, d := range upd.Drops {
					if !d.Stack.IsEmpty() {
						result.DroppedItems = append(result.DroppedItems, d.Stack)
					}
				}
			}
			if len(upd.Landings) > 0 {
				cascadedRes.Landings = append(cascadedRes.Landings, upd.Landings...)
			}
			if len(upd.EntityPushUps) > 0 {
				cascadedRes.EntityPushUps = append(cascadedRes.EntityPushUps, upd.EntityPushUps...)
			}
		}

		for _, pos := range rayRes.DestroyedBlocks {
			st := cache.GetBlock(pos.X, pos.Y, pos.Z)
			if st == world.StateAir {
				continue
			}

			// Chain-detonate TNT blocks caught in the blast!
			if world.IsTNTBlock(st) {
				if ok, upd := cache.BreakBlockWithUpdates(pos.X, pos.Y, pos.Z); ok {
					result.DestroyedBlocks = append(result.DestroyedBlocks, pos)
					recordUpdate(pos, st, upd)
					if tntExplodes {
						fuse := world.RollChainTNTFuseTicks(rng)
						entID := s.SpawnPrimedTNTWithFuse(dim, float64(pos.X)+0.5, float64(pos.Y), float64(pos.Z)+0.5, fuse, opts.Activator)
						if entID != 0 {
							result.ChainTNTEntities = append(result.ChainTNTEntities, entID)
						}
					}
				}
				continue
			}

			blockName := world.BlockName(st)
			isShulker := IsShulkerBoxItemOrBlock(blockName)
			var shulkerDropData *ShulkerBoxItemData
			if isShulker {
				shulkerDropData = s.TakeShulkerBoxDropData(dim, pos.X, pos.Y, pos.Z)
			}

			isBanner := IsBannerBlock(st)
			var bannerDrop world.ItemStack
			var bannerPatterns BannerPatternsComponent
			var bannerCustomName *ChatComponent
			var hasBannerDrop bool
			if isBanner {
				bannerDrop, bannerPatterns, bannerCustomName, hasBannerDrop = s.RemoveBannerWithMetaAt(dim, pos.X, pos.Y, pos.Z)
				if col, ok := BannerColorFromBlockState(st); ok {
					bannerDrop = world.NewNamedItemStack(BannerItemFromColor(col), 1)
					hasBannerDrop = !bannerDrop.IsEmpty()
				}
			}

			// Drop any stored container / block entity items before breaking the block.
			containerDrops, alreadySpawnedDrops, extraUpd := s.collectAndClearBlockEntityDropsDetailed(dim, pos.X, pos.Y, pos.Z, st)
			for _, stack := range alreadySpawnedDrops {
				if !stack.IsEmpty() {
					result.DroppedItems = append(result.DroppedItems, stack)
				}
			}
			for _, stack := range containerDrops {
				if !stack.IsEmpty() {
					result.DroppedItems = append(result.DroppedItems, stack)
					s.SpawnItemEntityInDimension(dim, float64(pos.X)+0.5, float64(pos.Y)+0.5, float64(pos.Z)+0.5, stack)
				}
			}
			if len(extraUpd.Changes) > 0 || len(extraUpd.LightChanged) > 0 || len(extraUpd.Drops) > 0 || len(extraUpd.Landings) > 0 || len(extraUpd.EntityPushUps) > 0 {
				recordUpdate(pos, st, extraUpd)
			}

			// Roll block drop according to drop decay rules.
			if tileDrops && !isUpperHalfOfDoubleBlock(st) {
				switch {
				case isShulker:
					// Shulker boxes always survive explosions and preserve their contents!
					shDrop := world.NewNamedItemStack(blockName, 1)
					if !shDrop.IsEmpty() {
						result.DroppedItems = append(result.DroppedItems, shDrop)
						dropID, _ := s.SpawnItemEntityInDimension(dim, float64(pos.X)+0.5, float64(pos.Y)+0.5, float64(pos.Z)+0.5, shDrop)
						if dropID > 0 && shulkerDropData != nil && !shulkerDropData.IsEmpty() {
							s.AssociateDroppedShulkerBoxEntity(dropID, shulkerDropData)
							if shulkerDropData.CustomName != "" {
								ft := s.fishingTracker()
								ft.mu.Lock()
								ft.droppedMeta[dropID] = ItemMeta{CustomName: shulkerDropData.CustomName}
								ft.mu.Unlock()
							}
						}
					}
				case isBanner:
					if hasBannerDrop && !bannerDrop.IsEmpty() && RollExplosionBlockDrop(st, opts.Radius, decayEnabled, rng) {
						result.DroppedItems = append(result.DroppedItems, bannerDrop)
						dropID, _ := s.SpawnItemEntityInDimension(dim, float64(pos.X)+0.5, float64(pos.Y)+0.5, float64(pos.Z)+0.5, bannerDrop)
						if dropID > 0 {
							s.AssociateDroppedBannerEntity(dropID, bannerPatterns, bannerCustomName)
							if bannerCustomName != nil && bannerCustomName.PlainText() != "" {
								ft := s.fishingTracker()
								ft.mu.Lock()
								ft.droppedMeta[dropID] = ItemMeta{CustomName: bannerCustomName.PlainText()}
								ft.mu.Unlock()
							}
						}
					}
				case blockName == "minecraft:decorated_pot":
					// Decorated pot already shattered into sherds/bricks + stored item above.
				default:
					if RollExplosionBlockDrop(st, opts.Radius, decayEnabled, rng) {
						if dropStack, ok := world.BlockDropItem(st); ok && !dropStack.IsEmpty() {
							result.DroppedItems = append(result.DroppedItems, dropStack)
							s.SpawnItemEntityInDimension(dim, float64(pos.X)+0.5, float64(pos.Y)+0.5, float64(pos.Z)+0.5, dropStack)
						}
					}
				}
			}

			s.OnSculkBlockBroken(dim, pos.X, pos.Y, pos.Z, st)
			s.OnWorkstationBlockBroken(dim, pos.X, pos.Y, pos.Z)
			if world.IsLodestoneBlock(st) {
				s.OnLodestoneBlockBroken(dim, pos.X, pos.Y, pos.Z)
			}
			if world.IsBellBlock(st) {
				s.RemoveBellBlockEntityAt(dim, pos.X, pos.Y, pos.Z)
			}
			if ok, upd := cache.BreakBlockWithUpdates(pos.X, pos.Y, pos.Z); ok {
				result.DestroyedBlocks = append(result.DestroyedBlocks, pos)
				recordUpdate(pos, st, upd)
				if world.IsInfestedBlock(st) && tileDrops && s.Difficulty() != DifficultyPeaceful {
					_, _ = s.OnInfestedBlockBroken(dim, pos.X, pos.Y, pos.Z, st, false)
				}
			}
		}

		// Place fire on 1/3 of destroyed cells resting on solid blocks if CausesFire is enabled.
		if opts.CausesFire {
			for _, fpos := range rayRes.FirePositions {
				if cache.GetBlock(fpos.X, fpos.Y, fpos.Z) != world.StateAir {
					continue
				}
				if fireSt, ok := cache.ResolveFireStateForPlacement(fpos.X, fpos.Y, fpos.Z, 0); ok {
					if placed, upd := cache.ApplyBlockWithUpdates(fpos.X, fpos.Y, fpos.Z, fireSt); placed {
						result.FirePlaced = append(result.FirePlaced, fpos)
						recordUpdate(fpos, world.StateAir, upd)
					}
				}
			}
		}

		if len(directChanges) > 0 || len(allLight) > 0 {
			if len(directChanges) > 0 {
				s.InvalidatePortalPOIs(dim, directChanges)
			}
			s.broadcastDimensionBlockChanges(dim, cache, directChanges, allLight)
		}
		if len(cascadedRes.Changes) > 0 || len(cascadedRes.LightChanged) > 0 || len(cascadedRes.Drops) > 0 || len(cascadedRes.Landings) > 0 || len(cascadedRes.EntityPushUps) > 0 {
			s.ApplyBlockUpdateResult(dim, cascadedRes)
		}
	}

	return result
}

func isUpperHalfOfDoubleBlock(state uint16) bool {
	props := world.BlockProperties(state)
	return props["half"] == "upper"
}

func (s *Server) collectAndClearBlockEntityDrops(dim string, x, y, z int, state uint16) []world.ItemStack {
	unspawned, _, extraUpd := s.collectAndClearBlockEntityDropsDetailed(dim, x, y, z, state)
	if len(extraUpd.Changes) > 0 || len(extraUpd.LightChanged) > 0 || len(extraUpd.Drops) > 0 || len(extraUpd.Landings) > 0 || len(extraUpd.EntityPushUps) > 0 {
		s.ApplyBlockUpdateResult(dim, extraUpd)
	}
	return unspawned
}

func (s *Server) collectAndClearBlockEntityDropsDetailed(dim string, x, y, z int, state uint16) (unspawned []world.ItemStack, alreadySpawned []world.ItemStack, extraUpd world.BlockUpdateResult) {
	normDim := world.NormalizeDimension(dim)
	name := world.BlockName(state)

	switch {
	case name == "minecraft:dispenser" || name == "minecraft:dropper":
		slots := s.DispenserSlotsInDimension(normDim, x, y, z)
		for _, it := range slots {
			if !it.IsEmpty() {
				unspawned = append(unspawned, it)
			}
		}
		ds := s.dispenserState()
		ds.mu.Lock()
		delete(ds.blocks, dispenserBlockKey{dim: normalizeDispenserDim(normDim), x: x, y: y, z: z})
		ds.mu.Unlock()

	case name == "minecraft:hopper":
		hs := s.hopperState()
		hs.mu.Lock()
		if be := hs.hoppers[hopperBlockKey{dim: normalizeHopperDim(normDim), x: x, y: y, z: z}]; be != nil {
			for _, it := range be.Slots {
				if !it.IsEmpty() && it.Count > 0 {
					alreadySpawned = append(alreadySpawned, it)
				}
			}
		}
		hs.mu.Unlock()
		s.BreakHopperAndDropItems(normDim, x, y, z)

	case name == "minecraft:crafter":
		cDrops, _, _ := s.RemoveCrafterAt(normDim, x, y, z)
		for _, it := range cDrops {
			if !it.IsEmpty() {
				unspawned = append(unspawned, it)
			}
		}

	case name == "minecraft:chiseled_bookshelf":
		bDrops, _, _ := s.RemoveChiseledBookshelfAt(normDim, x, y, z)
		for _, it := range bDrops {
			if !it.IsEmpty() {
				unspawned = append(unspawned, it)
			}
		}

	case name == "minecraft:decorated_pot":
		// When destroyed by an explosion, decorated pot shatters into its stored item + sherds/bricks.
		pDrops, _, _, _, _ := s.BreakDecoratedPotAt(normDim, x, y, z, true, false)
		for _, it := range pDrops {
			if !it.IsEmpty() {
				unspawned = append(unspawned, it)
			}
		}

	case name == "minecraft:campfire" || name == "minecraft:soul_campfire":
		for _, it := range s.BreakCampfireAt(normDim, x, y, z, false) {
			if !it.IsEmpty() {
				unspawned = append(unspawned, it)
			}
		}

	case name == "minecraft:furnace" || name == "minecraft:smoker" || name == "minecraft:blast_furnace":
		if normDim == world.DimensionOverworld {
			for _, it := range s.FurnaceSlots(x, y, z) {
				if !it.IsEmpty() {
					alreadySpawned = append(alreadySpawned, it)
				}
			}
			s.DropFurnaceContents(x, y, z)
		} else {
			// Furnace block entities are currently keyed by (x, y, z); only remove and
			// drop in non-Overworld dimensions when no Overworld furnace occupies (x, y, z).
			owHasFurnace := s.chunks != nil && IsFurnaceBlock(s.chunks.GetBlock(x, y, z))
			if !owHasFurnace {
				fs := s.furnaceState()
				fs.mu.Lock()
				key := furnaceKey{x, y, z}
				f := fs.furnaces[key]
				if f != nil {
					delete(fs.furnaces, key)
					fs.entriesGen++
				}
				fs.mu.Unlock()
				if f != nil {
					for _, it := range f.Items {
						if !it.IsEmpty() {
							unspawned = append(unspawned, it)
						}
					}
					if totalXP := calculateFurnaceRecipesXP(f.RecipesUsed); totalXP > 0 {
						s.SpawnExperienceOrbsInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
					}
				}
			}
		}

	case name == "minecraft:chest" || name == "minecraft:trapped_chest" || name == "minecraft:barrel" || world.IsCopperChestBlock(state):
		slots := s.ChestSlotsInDim(normDim, x, y, z)
		for _, it := range slots {
			if !it.IsEmpty() && it.Count > 0 {
				alreadySpawned = append(alreadySpawned, it)
			}
		}
		s.DropChestContentsInDim(normDim, x, y, z)

	case name == "minecraft:brewing_stand":
		bs := s.brewingState()
		bs.mu.Lock()
		s.ensureBrewingLoadedLocked(bs)
		if b := bs.stands[makeBrewingKey(normDim, x, y, z)]; b != nil {
			for _, it := range b.Items {
				if !it.IsEmpty() {
					alreadySpawned = append(alreadySpawned, it)
				}
			}
		}
		bs.mu.Unlock()
		s.DropBrewingStandContentsInDim(normDim, x, y, z)

	case name == "minecraft:lectern":
		if book, _, _, ok := s.RemoveLecternAt(normDim, x, y, z); ok && !book.IsEmpty() {
			unspawned = append(unspawned, book)
		}

	case name == "minecraft:jukebox":
		disc, jbRes := s.BreakJukeboxAt(normDim, x, y, z)
		if !disc.IsEmpty() {
			alreadySpawned = append(alreadySpawned, disc)
		}
		extraUpd = jbRes

	case IsSignBlock(state):
		s.RemoveSignAt(normDim, x, y, z)

	case name == "minecraft:beacon":
		s.RemoveBeaconInDim(normDim, x, y, z)

	case name == "minecraft:conduit":
		s.RemoveConduitInDim(normDim, x, y, z)
	}

	return unspawned, alreadySpawned, extraUpd
}

func (s *Server) applyExplosionEntityEffects(dim string, cache *world.Cache, opts ExplosionOptions, cause string, result *ExplosionResult) {
	diameter := opts.Radius * 2.0
	if diameter <= 0 {
		return
	}

	// 1. Damage decorations (Armor Stands, Item Frames, Paintings) in radius.
	s.DamageDecorationsInRadius(dim, opts.X, opts.Y, opts.Z, diameter, float32(opts.Radius*7.0), "explosion")

	// 2. Damage and knock back players in dim within 2*Radius.
	var sessions []*PlayerSession
	s.playersMu.RLock()
	for _, sess := range s.players {
		if sess != nil && !sess.IsDead() {
			sessions = append(sessions, sess)
		}
	}
	s.playersMu.RUnlock()
	if opts.Activator != nil && !opts.Activator.IsDead() {
		found := false
		for _, sess := range sessions {
			if sess == opts.Activator {
				found = true
				break
			}
		}
		if !found {
			sessions = append(sessions, opts.Activator)
		}
	}

	for _, sess := range sessions {
		snap := sess.Snapshot()
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			continue
		}
		if world.NormalizeDimension(snap.Dimension) != dim {
			continue
		}
		box := world.PlayerAABB(snap.X, snap.Y, snap.Z)
		dx := snap.X - opts.X
		dy := snap.Y - opts.Y
		dz := snap.Z - opts.Z
		if math.Sqrt(dx*dx+dy*dy+dz*dz) >= diameter {
			continue
		}

		exposure := 1.0
		if cache != nil {
			exposure = cache.ComputeExplosionExposure(opts.X, opts.Y, opts.Z, box)
		}
		impact, baseDmg := world.ComputeExplosionImpactAndDamage(opts.X, opts.Y, opts.Z, opts.Radius, box, exposure)
		if impact <= 0 || baseDmg <= 0 {
			continue
		}

		scaled := ScaleDamageByDifficulty(baseDmg, s.Difficulty())
		if scaled <= 0 {
			continue
		}

		dealt := s.damagePlayerFromExplosion(sess, scaled, cause)
		if dealt > 0 {
			result.PlayersDamaged++
			if sess.IsDead() {
				if opts.SourceMobType != "" {
					s.TriggerKilledByEntity(sess, opts.SourceMobType)
				}
				s.BroadcastDeathMessage(sess, cause, opts.SourceMobType)
			}
		}

		bpLevel := PlayerMaxBlastProtectionLevel(sess)
		vx, vy, vz := world.ComputeExplosionKnockbackVector(opts.X, opts.Y, opts.Z, box, impact, bpLevel)
		if (vx != 0 || vy != 0 || vz != 0) && sess.send != nil {
			_ = sess.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(sess.EntityID, vx, vy, vz))
		}
	}

	// 3. Damage and knock back mobs, destroy fragile dropped item entities, and
	// chain-detonate exposed End Crystals within 2*Radius.
	type crystalDetonation struct {
		id  int32
		dmg float32
	}
	var crystalsToDetonate []crystalDetonation
	if s.entities != nil {
		chunkRadius := int32(math.Ceil(diameter/16.0)) + 1
		cx := int32(int64(math.Floor(opts.X)) >> 4)
		cz := int32(int64(math.Floor(opts.Z)) >> 4)
		ents := s.entities.AppendInChunkRange(nil, cx, cz, chunkRadius)
		for i := range ents {
			ent := &ents[i]
			if ent.ID == opts.SourceEntityID || ent.EffectiveDimension() != dim {
				continue
			}
			dx := ent.X - opts.X
			dy := ent.Y - opts.Y
			dz := ent.Z - opts.Z
			dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
			if dist >= diameter {
				continue
			}

			if ent.IsItem() {
				if !isExplosionImmuneItem(ent.Item.ResolvedID()) {
					box := world.EntityAABB(ent.X, ent.Y, ent.Z, 0.25, 0.25)
					exp := 1.0
					if cache != nil {
						exp = cache.ComputeExplosionExposure(opts.X, opts.Y, opts.Z, box)
					}
					if exp > 0 {
						s.entities.Remove(ent.ID)
						cp := ent.ChunkPos()
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
							encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))
					}
				}
				continue
			}

			if ent.IsExperienceOrb() {
				continue
			}

			normType := canonicalResourceName(ent.TypeName)
			if normType == EntityTypeEndCrystal {
				box := world.EntityAABB(ent.X, ent.Y, ent.Z, 2.0, 2.0)
				exposure := 1.0
				if cache != nil {
					exposure = cache.ComputeExplosionExposure(opts.X, opts.Y, opts.Z, box)
				}
				impact, baseDmg := world.ComputeExplosionImpactAndDamage(opts.X, opts.Y, opts.Z, opts.Radius, box, exposure)
				if impact > 0 && baseDmg > 0 {
					crystalsToDetonate = append(crystalsToDetonate, crystalDetonation{id: ent.ID, dmg: baseDmg})
				}
				continue
			}

			if IsDecorationEntity(ent.TypeName) {
				continue
			}

			curHP := s.MobHealth(ent.ID)
			if curHP <= 0 {
				continue
			}
			box := world.EntityAABB(ent.X, ent.Y, ent.Z, 0.6, 1.8)
			exposure := 1.0
			if cache != nil {
				exposure = cache.ComputeExplosionExposure(opts.X, opts.Y, opts.Z, box)
			}
			impact, baseDmg := world.ComputeExplosionImpactAndDamage(opts.X, opts.Y, opts.Z, opts.Radius, box, exposure)
			if impact <= 0 || baseDmg <= 0 {
				continue
			}

			if normType == MobTypeWither {
				if canonicalResourceName(opts.SourceMobType) != MobTypeWither {
					dealt, _ := s.DamageWither(ent.ID, baseDmg, opts.Activator, false)
					if dealt > 0 {
						result.MobsDamaged++
					}
				}
				continue
			}
			if normType == MobTypeEnderDragon {
				dealt, _ := s.DamageEnderDragon(ent.ID, baseDmg, opts.Activator, false)
				if dealt > 0 {
					result.MobsDamaged++
				}
				continue
			}

			prevVX := float64(ent.VelocityX) / 8000.0
			prevVY := float64(ent.VelocityY) / 8000.0
			prevVZ := float64(ent.VelocityZ) / 8000.0

			killed := s.applyDamageToMobInternal(ent, baseDmg, opts.Activator, 0, false, false, false, true, false)
			result.MobsDamaged++

			if killed {
				if dim != world.DimensionOverworld {
					cp := ent.ChunkPos()
					s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
						EncodeEntityEventPacket(ent.ID, EntityEventDeath))
					s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
						encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))
				}
				// Idempotent fallback for Slime / Magma Cube splitting if OnRaiderKilled in
				// applyDamageToMobInternal removed the entity before SplitSlimeOrMagmaCubeOnDeath
				// could run; becomes a no-op once SplitSlimeOrMagmaCubeOnDeath consumes slimeSizes[id].
				if normType == MobTypeSlime || normType == MobTypeMagmaCube {
					if remSize := s.SlimeSize(ent.ID); remSize > 1 {
						fm := s.frogManager()
						fm.mu.Lock()
						delete(fm.slimeSizes, ent.ID)
						fm.mu.Unlock()
						if nextSize := remSize / 2; nextSize >= 1 {
							gameTime, _ := s.WorldTime()
							splitRng := rand.New(rand.NewSource(int64(ent.ID)*1103515245 + gameTime + 12345))
							count := 2 + splitRng.Intn(3)
							for ci := 0; ci < count; ci++ {
								ox, dy, oz := ComputeSlimeSplitChildOffset2612(remSize, ci)
								if normType == MobTypeMagmaCube {
									_, _ = s.SpawnMagmaCube(dim, ent.X+ox, ent.Y+dy, ent.Z+oz, nextSize)
								} else {
									_, _ = s.SpawnSlime(dim, ent.X+ox, ent.Y+dy, ent.Z+oz, nextSize)
								}
							}
						}
						if normType == MobTypeMagmaCube && s.DoMobLoot() {
							if cream := world.NewNamedItemStack(MagmaCreamItemID, 1); !cream.IsEmpty() {
								_, _ = s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.25, ent.Z, cream)
							}
						}
					}
				}
				if canonicalResourceName(opts.SourceMobType) == MobTypeCreeper && opts.Radius >= ChargedCreeperExplosionRadius && s.DoMobLoot() {
					for _, headDrop := range EvaluateSpecialKillerMobDrop2612(ent.TypeName, MobTypeCreeper, true, opts.Rng) {
						if !headDrop.IsEmpty() {
							s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.25, ent.Z, headDrop)
						}
					}
				}
				continue
			}

			// Apply vanilla 3D explosion knockback velocity scaled by exposure, distance,
			// and mob knockback resistance (Shulker.setDeltaMovement is a no-op in vanilla).
			if normType != MobTypeShulker {
				vx, vy, vz := world.ComputeExplosionKnockbackVector(opts.X, opts.Y, opts.Z, box, impact, 0)
				if kbRes := ResolveMobKnockbackResistance2612(s, ent); kbRes > 0 {
					scale := 1.0 - kbRes
					if scale < 0 {
						scale = 0
					}
					vx *= scale
					vy *= scale
					vz *= scale
				}
				if vx != 0 || vy != 0 || vz != 0 {
					nvx, nvy, nvz := prevVX+vx, prevVY+vy, prevVZ+vz
					s.entities.Update(ent.ID, func(e *world.Entity) {
						e.VelocityX = clampVelocityShort(nvx)
						e.VelocityY = clampVelocityShort(nvy)
						e.VelocityZ = clampVelocityShort(nvz)
					})
					if updated := s.entities.Get(ent.ID); updated != nil {
						cp := updated.ChunkPos()
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
							EncodeSetEntityMotionPacket(ent.ID, nvx, nvy, nvz))
					}
				}
			}
		}
	}

	// 4. Propel any active PrimedTNT entities within 2*Radius away from the explosion center.
	ds := s.dispenserState()
	ds.mu.Lock()
	for id, tnt := range ds.primedTNTs {
		if id == opts.SourceEntityID || tnt.Dimension != dim {
			continue
		}
		box := world.EntityAABB(tnt.X, tnt.Y, tnt.Z, 0.98, 0.98)
		exp := 1.0
		if cache != nil {
			exp = cache.ComputeExplosionExposure(opts.X, opts.Y, opts.Z, box)
		}
		impact, _ := world.ComputeExplosionImpactAndDamage(opts.X, opts.Y, opts.Z, opts.Radius, box, exp)
		if impact > 0 {
			vx, vy, vz := world.ComputeExplosionKnockbackVector(opts.X, opts.Y, opts.Z, box, impact, 0)
			tnt.VX += vx
			tnt.VY += vy
			tnt.VZ += vz
		}
	}
	ds.mu.Unlock()

	// 5. Chain-detonate any exposed End Crystals caught in the blast radius
	// (ignoring explosions sourced from the Ender Dragon itself per vanilla).
	if canonicalResourceName(cause) != MobTypeEnderDragon && canonicalResourceName(opts.SourceMobType) != MobTypeEnderDragon {
		for _, c := range crystalsToDetonate {
			s.DestroyEndCrystal(c.id, opts.Activator)
		}
	}
}

func (s *Server) damagePlayerFromExplosion(session *PlayerSession, scaledDamage float32, cause string) float32 {
	if s == nil || session == nil || scaledDamage <= 0 || session.IsDead() {
		return 0
	}
	prot := PlayerBlastProtectionReduction(session)
	if prot <= 0 {
		return s.DamagePlayerWithArmor(session, scaledDamage, cause)
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return 0
	}
	def, tough := session.ArmorDefense()
	afterArmor := DamageAfterArmor(scaledDamage, def, tough)
	afterEnch := afterArmor * (1.0 - prot)
	if afterEnch <= 0 {
		return 0
	}
	effective := afterEnch * session.ResistanceDamageMultiplier(cause)
	if effective <= 0 {
		return 0
	}
	s.DamagePlayerWithEffects(session, afterEnch, cause)
	s.RecordDamageExhaustion(session)
	s.SyncHealthObjectives(session)
	return effective
}

func isExplosionImmuneItem(itemID string) bool {
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemID)), "minecraft:")
	if norm == "nether_star" || norm == "ancient_debris" || norm == "netherite_ingot" || norm == "netherite_scrap" || norm == "netherite_block" {
		return true
	}
	return strings.HasPrefix(norm, "netherite_")
}
