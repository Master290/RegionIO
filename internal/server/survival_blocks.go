// Survival block breaking, block/dispenser placement state resolution,
// dispenser projectile ticking, TNT/explosions, frost walker, and block broadcasts.
package server

import (
	"math"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// BreakBlock handles block digging for a player in creative or survival mode.
// In creative mode, blocks break on START_DESTROY_BLOCK (0) or STOP_DESTROY_BLOCK (2)
// without spawning drops. In survival mode, blocks break on STOP_DESTROY_BLOCK (2)
// (or START_DESTROY_BLOCK for zero-hardness plants/torches) and spawn a dropped
// item entity at the block center.
func (s *Server) BreakBlock(session *PlayerSession, x, y, z int, status int32) (broken bool, dropEntityID int32) {
	if s == nil {
		return false, 0
	}
	mode := GameModeCreative
	dim := world.DimensionOverworld
	if session != nil {
		if session.IsDead() {
			return false, 0
		}
		snap := session.Snapshot()
		mode = snap.GameMode
		dim = world.NormalizeDimension(snap.Dimension)
	}
	if mode == GameModeSpectator {
		return false, 0
	}
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false, 0
	}

	prevState := cache.GetBlock(x, y, z)
	if prevState == world.StateAir || prevState == world.StateWater {
		return false, 0
	}

	var heldStack world.ItemStack
	var toolMeta ItemMeta
	heldSlot := -1
	if session != nil {
		heldSlot = session.HeldInventorySlot()
		if heldSlot >= 0 {
			heldStack = session.InventorySlot(heldSlot)
			toolMeta = GetSlotItemMeta(session, heldSlot)
		}
	}

	adventureAllowed := mode == GameModeAdventure && session != nil && CanBreakBlockInAdventure(toolMeta, prevState)
	if mode == GameModeAdventure && !adventureAllowed {
		return false, 0
	}
	survivalLike := mode == GameModeSurvival || adventureAllowed

	switch mode {
	case GameModeSurvival, GameModeAdventure:
		if prevState == world.StateBedrock || world.BlockName(prevState) == "minecraft:end_portal_frame" || world.BlockName(prevState) == "minecraft:end_portal" || world.BlockName(prevState) == "minecraft:end_gateway" {
			return false, 0
		}
		if status == PlayerActionStartDestroyBlock && world.IsNoteBlock(prevState) {
			if _, nbRes := s.AttackNoteBlock(session, x, y, z); len(nbRes.Changes) > 0 || len(nbRes.LightChanged) > 0 {
				s.broadcastDimensionBlockChanges(dim, cache, nbRes.Changes, nbRes.LightChanged)
			}
			return false, 0
		}
		if status == PlayerActionStartDestroyBlock && world.IsDragonEggBlock(prevState) {
			s.TeleportDragonEggBlock(dim, x, y, z, nil)
			return false, 0
		}
		if status != PlayerActionStopDestroyBlock &&
			!(status == PlayerActionStartDestroyBlock && world.IsInstantBreakBlock(prevState)) {
			return false, 0
		}
	case GameModeCreative:
		if status != PlayerActionStartDestroyBlock && status != PlayerActionStopDestroyBlock {
			return false, 0
		}
	default:
		return false, 0
	}

	if world.BlockName(prevState) == "minecraft:tripwire" {
		if survivalLike && s.DoTileDrops() {
			s.BreakTripwireBlock(dim, x, y, z, heldStack.ResolvedID())
		} else {
			withShears := canonicalResourceName(heldStack.ResolvedID()) == "minecraft:shears"
			twRes := cache.BreakTripwireAt(x, y, z, withShears)
			s.broadcastDimensionBlockChanges(dim, cache, twRes.Changes, twRes.LightChanged)
		}
		s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
		s.OnSculkBlockBroken(dim, x, y, z, prevState)
		s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, "minecraft:tripwire")
		if survivalLike {
			s.RecordBlockBreakExhaustion(session)
			s.RecordBlockMined(session, "minecraft:tripwire")
			if session != nil && heldSlot >= 0 && !heldStack.IsEmpty() {
				s.RecordItemUsed(session, heldStack.ResolvedID(), 1)
			}
		}
		return true, 0
	}

	if IsDecoratedPotBlock(prevState) {
		shatter := survivalLike && ShouldToolShatterDecoratedPot(heldStack, toolMeta)
		s.BreakDecoratedPotAt(dim, x, y, z, shatter, survivalLike)
		s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
		s.OnSculkBlockBroken(dim, x, y, z, prevState)
		s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, "minecraft:decorated_pot")
		if survivalLike {
			s.RecordBlockBreakExhaustion(session)
			s.RecordBlockMined(session, "minecraft:decorated_pot")
			if session != nil && heldSlot >= 0 && !heldStack.IsEmpty() {
				s.RecordItemUsed(session, heldStack.ResolvedID(), 1)
			}
		}
		return true, 0
	}

	if world.IsFireBlock(prevState) {
		s.ExtinguishFireAt(dim, x, y, z)
		s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
		s.OnSculkBlockBroken(dim, x, y, z, prevState)
		s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, world.BlockName(prevState))
		return true, 0
	}

	if world.IsIceBlock(prevState) {
		s.BreakIceBlock(dim, x, y, z, heldStack, toolMeta, mode == GameModeCreative)
		s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
		s.OnSculkBlockBroken(dim, x, y, z, prevState)
		s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, world.BlockName(prevState))
		if survivalLike {
			s.RecordBlockBreakExhaustion(session)
			s.RecordBlockMined(session, world.BlockName(prevState))
			if session != nil && heldSlot >= 0 && !heldStack.IsEmpty() {
				s.RecordItemUsed(session, heldStack.ResolvedID(), 1)
				if wear := toolWearForBlockBreak(heldStack, prevState); wear > 0 {
					if s.DamagePlayerItem(session, heldSlot, wear) {
						s.RecordItemBroken(session, heldStack.ResolvedID())
					}
				}
			}
		}
		return true, 0
	}

	if IsCampfireBlock(prevState) {
		if survivalLike && s.DoTileDrops() {
			s.BreakCampfireAt(dim, x, y, z, HasSilkTouch(toolMeta))
		} else {
			s.dropAndRemoveCampfireEntity(dim, x, y, z)
		}
	}

	broken, upd := cache.BreakBlockWithUpdates(x, y, z)
	if !broken {
		return false, 0
	}
	s.InvalidatePortalPOIs(dim, upd.Changes)
	if world.IsEndGatewayState(prevState) {
		s.RemoveEndGatewayAt(dim, x, y, z)
	}
	s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
	if world.IsTNTBlock(prevState) {
		usedShears := canonicalResourceName(heldStack.ResolvedID()) == "minecraft:shears"
		if mode != GameModeCreative && s.HandleTNTBlockBreak(dim, x, y, z, prevState, usedShears) {
			s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
			s.OnSculkBlockBroken(dim, x, y, z, prevState)
			s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, "minecraft:tnt")
			if survivalLike {
				s.RecordBlockBreakExhaustion(session)
				s.RecordBlockMined(session, "minecraft:tnt")
			}
			return true, 0
		}
	}
	s.CheckHangingEntitiesAroundBlock(dim, x, y, z)
	if y+1 < world.MinY+world.WorldHeight && IsCampfireBlock(cache.GetBlock(x, y+1, z)) {
		s.UpdateCampfireSignalFire(dim, x, y+1, z)
	}
	if IsBedBlock(prevState) {
		s.BreakBedPartner(dim, cache, x, y, z, prevState)
	}
	if IsChestBlock(prevState) || world.IsCopperChestBlock(prevState) || IsBarrelBlock(prevState) {
		s.DropChestContentsInDim(dim, x, y, z)
	}
	if IsCraftingTableBlock(prevState) {
		s.CloseCraftingTableViewersAt(dim, x, y, z)
	}
	if IsDispenserOrDropperBlock(prevState) {
		s.BreakDispenserOrDropper(dim, x, y, z)
	}
	if IsHopperBlock(prevState) {
		s.BreakHopperAndDropItems(dim, x, y, z)
	}
	if IsCrafterBlock(prevState) {
		if drops, _, ok := s.RemoveCrafterAt(dim, x, y, z); ok {
			for _, d := range drops {
				if !d.IsEmpty() && d.Count > 0 {
					_, _ = s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, d)
				}
			}
		}
	}
	if IsChiseledBookshelfBlock(prevState) {
		if drops, _, ok := s.RemoveChiseledBookshelfAt(dim, x, y, z); ok {
			for _, d := range drops {
				if !d.IsEmpty() && d.Count > 0 {
					_, _ = s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, d)
				}
			}
		}
	}
	isShulkerBox := IsShulkerBoxItemOrBlock(world.BlockName(prevState))
	var shulkerDropData *ShulkerBoxItemData
	if isShulkerBox {
		shulkerDropData = s.TakeShulkerBoxDropData(dim, x, y, z)
	}
	if IsFurnaceBlock(prevState) {
		s.DropFurnaceContents(x, y, z)
	}
	if IsBrewingStandBlock(prevState) {
		s.DropBrewingStandContentsInDim(dim, x, y, z)
	}
	if IsLecternBlock(prevState) {
		if book, _, _, ok := s.RemoveLecternAt(dim, x, y, z); ok && !book.IsEmpty() {
			_, _ = s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, book)
		}
	}
	if IsSignBlock(prevState) {
		s.RemoveSignAt(dim, x, y, z)
	}
	if IsJukeboxBlock(prevState) {
		_, jbRes := s.BreakJukeboxAt(dim, x, y, z)
		if len(jbRes.Changes) > 0 || len(jbRes.LightChanged) > 0 {
			s.broadcastDimensionBlockChanges(dim, cache, jbRes.Changes, jbRes.LightChanged)
		}
	}
	if IsBeaconBlock(prevState) {
		s.RemoveBeaconInDim(dim, x, y, z)
	}
	if IsConduitBlock(prevState) {
		s.RemoveConduitInDim(dim, x, y, z)
	}
	if IsCauldronBlock(prevState) {
		if compRes := s.UpdateComparatorsAt(dim, x, y, z); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
			s.broadcastDimensionBlockChanges(dim, cache, compRes.Changes, compRes.LightChanged)
		}
	}
	s.OnSculkBlockBroken(dim, x, y, z, prevState)
	s.OnWorkstationBlockBroken(dim, x, y, z)
	if world.IsLodestoneBlock(prevState) {
		s.OnLodestoneBlockBroken(dim, x, y, z)
	}
	if world.IsBellBlock(prevState) {
		s.RemoveBellBlockEntityAt(dim, x, y, z)
	}
	s.EmitPlayerBlockVibration(session, GameEventBlockDestroy, dim, x, y, z, world.BlockName(prevState))
	var bannerDrop world.ItemStack
	var bannerDropPatterns BannerPatternsComponent
	var bannerDropCustomName *ChatComponent
	var hasBannerDrop bool
	if IsBannerBlock(prevState) {
		bannerDrop, bannerDropPatterns, bannerDropCustomName, hasBannerDrop = s.RemoveBannerWithMetaAt(dim, x, y, z)
		if col, ok := BannerColorFromBlockState(prevState); ok {
			_ = DefaultRecipeBook()
			bannerDrop = world.NewNamedItemStack(BannerItemFromColor(col), 1)
			hasBannerDrop = !bannerDrop.IsEmpty()
		}
	}

	if survivalLike {
		s.RecordBlockBreakExhaustion(session)
		s.RecordBlockMined(session, world.BlockName(prevState))
		if session != nil && heldSlot >= 0 {
			if !heldStack.IsEmpty() {
				s.RecordItemUsed(session, heldStack.ResolvedID(), 1)
			}
			if wear := toolWearForBlockBreak(heldStack, prevState); wear > 0 {
				if s.DamagePlayerItem(session, heldSlot, wear) && !heldStack.IsEmpty() {
					s.RecordItemBroken(session, heldStack.ResolvedID())
				}
			}
		}
		if !s.DoTileDrops() {
			return true, 0
		}
		if isShulkerBox {
			shDrop := world.NewNamedItemStack(world.BlockName(prevState), 1)
			if !shDrop.IsEmpty() {
				dropID, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, shDrop)
				if dropID > 0 && shulkerDropData != nil && !shulkerDropData.IsEmpty() {
					s.AssociateDroppedShulkerBoxEntity(dropID, shulkerDropData)
					if shulkerDropData.CustomName != "" {
						ft := s.fishingTracker()
						ft.mu.Lock()
						ft.droppedMeta[dropID] = ItemMeta{CustomName: shulkerDropData.CustomName}
						ft.mu.Unlock()
					}
				}
				return true, dropID
			}
			return true, 0
		}
		if IsCampfireBlock(prevState) {
			return true, 0
		}
		if IsChiseledBookshelfBlock(prevState) {
			if HasSilkTouch(toolMeta) {
				bsDrop := world.NewNamedItemStack("minecraft:chiseled_bookshelf", 1)
				if !bsDrop.IsEmpty() {
					dropID, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, bsDrop)
					return true, dropID
				}
			}
			return true, 0
		}
		if hasBannerDrop && !bannerDrop.IsEmpty() {
			dropID, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, bannerDrop)
			if dropID > 0 {
				s.AssociateDroppedBannerEntity(dropID, bannerDropPatterns, bannerDropCustomName)
				if bannerDropCustomName != nil && bannerDropCustomName.PlainText() != "" {
					ft := s.fishingTracker()
					ft.mu.Lock()
					ft.droppedMeta[dropID] = ItemMeta{CustomName: bannerDropCustomName.PlainText()}
					ft.mu.Unlock()
				}
			}
			return true, dropID
		}
		if IsCauldronBlock(prevState) {
			cauldDrop := world.NewNamedItemStack("minecraft:cauldron", 1)
			if !cauldDrop.IsEmpty() {
				dropID, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, cauldDrop)
				return true, dropID
			}
		}
		blockName := world.BlockName(prevState)
		fortune := EnchantmentFortuneLevel(toolMeta)
		if isFarmingCropBlockName(blockName) && !(HasSilkTouch(toolMeta) && blockName == "minecraft:melon") {
			var firstDropID int32
			for _, d := range HarvestCropDrops(prevState, fortune, nil) {
				if id, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, d); firstDropID == 0 {
					firstDropID = id
				}
			}
			return true, firstDropID
		}
		if strings.HasSuffix(blockName, "_leaves") && !HasSilkTouch(toolMeta) && heldStack.ResolvedID() != "minecraft:shears" {
			var firstDropID int32
			for _, d := range HarvestLeafDecayDrops(prevState, fortune, nil) {
				if id, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, d); firstDropID == 0 {
					firstDropID = id
				}
			}
			return true, firstDropID
		}
		dropState := prevState
		if strings.HasSuffix(blockName, "_door") && !strings.HasSuffix(blockName, "_trapdoor") && world.BlockProperties(prevState)["half"] == "upper" {
			if lower, ok := world.WithBlockProperty(prevState, "half", "lower"); ok {
				dropState = lower
			}
		} else if IsBedBlock(prevState) && world.BlockProperties(prevState)["part"] == "head" {
			if foot, ok := world.WithBlockProperty(prevState, "part", "foot"); ok {
				dropState = foot
			}
		} else if standingTorch, ok := standingTorchForWallTorch(blockName); ok {
			if torchSt, ok := world.DefaultBlockStateID(standingTorch); ok {
				dropState = torchSt
			}
		}
		dropIDs, _, _ := s.SpawnBlockBreakDropsAndXPAt(dim, x, y, z, dropState, heldStack, toolMeta, nextServerDurabilityRand())
		var firstDropID int32
		if len(dropIDs) > 0 {
			firstDropID = dropIDs[0]
		}
		return true, firstDropID
	} else if mode == GameModeCreative && isShulkerBox && shulkerDropData != nil && (shulkerDropData.HasAnyItems() || shulkerDropData.LootTable != "") {
		// Vanilla ShulkerBoxBlock.playerWillDestroy: breaking a non-empty (or loot-seeded)
		// shulker box in Creative mode still drops the filled shulker box item entity.
		shDrop := world.NewNamedItemStack(world.BlockName(prevState), 1)
		if !shDrop.IsEmpty() {
			dropID, _ := s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, shDrop)
			if dropID > 0 {
				s.AssociateDroppedShulkerBoxEntity(dropID, shulkerDropData)
				if shulkerDropData.CustomName != "" {
					ft := s.fishingTracker()
					ft.mu.Lock()
					ft.droppedMeta[dropID] = ItemMeta{CustomName: shulkerDropData.CustomName}
					ft.mu.Unlock()
				}
			}
			return true, dropID
		}
	}
	return true, 0
}

func isFarmingCropBlockName(blockName string) bool {
	switch blockName {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:melon", "minecraft:nether_wart", "minecraft:cocoa", "minecraft:sweet_berry_bush":
		return true
	default:
		return false
	}
}

func (s *Server) broadcastBlockAndLightUpdate(x, y, z int, state uint16, lightChunks []world.ChunkPos) {
	s.broadcastDimensionBlockChanges(world.DimensionOverworld, s.chunks, []world.BlockChange{{Pos: world.BlockPos{X: x, Y: y, Z: z}, NewState: state}}, lightChunks)
}

func (s *Server) broadcastDimensionBlockChanges(dim string, cache *world.Cache, changes []world.BlockChange, lightChunks []world.ChunkPos) {
	dim = world.NormalizeDimension(dim)
	for _, ch := range changes {
		w := protocol.NewWriter(12)
		w.Position(ch.Pos.X, ch.Pos.Y, ch.Pos.Z)
		w.VarInt(int32(ch.NewState))
		cx := int32(ch.Pos.X >> 4)
		cz := int32(ch.Pos.Z >> 4)
		s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
	}
	if cache != nil {
		for _, chunk := range lightChunks {
			if light, err := cache.LightUpdate(chunk.X, chunk.Z); err == nil {
				s.BroadcastDimensionChunk(dim, chunk.X, chunk.Z, protocol.PlayLightUpdate, light)
			}
		}
	}
}

// toolWearForBlockBreak returns the item durability consumed when breaking
// blockState with heldStack in Survival/Adventure mode (Vanilla 26.1.2
// ItemStack.mineBlock + Tool.damagePerBlock): 0 for 0-hardness blocks or
// non-damageable items, 2 for swords/tridents/maces, and 1 for mining tools.
func toolWearForBlockBreak(heldStack world.ItemStack, blockState uint16) int32 {
	if heldStack.IsEmpty() || world.BlockHardness(blockState) <= 0 {
		return 0
	}
	id := canonicalItemName(heldStack.ResolvedID())
	if MaxItemDurability(id) <= 0 {
		return 0
	}
	if strings.HasSuffix(id, "_sword") || id == "minecraft:trident" || id == "minecraft:mace" {
		return 2
	}
	return 1
}

// DispenserPlacementFacing computes the 6-direction `facing` property ("north",
// "south", "west", "east", "up", "down") opposite to a player's look direction
// (matching vanilla DispenserBlock.getStateForPlacement -> getNearestLookingDirection().getOpposite()).
func DispenserPlacementFacing(yaw, pitch float32) string {
	lx, ly, lz := ElytraLookVector(yaw, pitch)
	ax, ay, az := math.Abs(lx), math.Abs(ly), math.Abs(lz)
	if ay > ax && ay > az {
		if ly > 0 {
			return "down"
		}
		return "up"
	}
	if ax > az {
		if lx > 0 {
			return "west"
		}
		return "east"
	}
	if lz > 0 {
		return "north"
	}
	return "south"
}

// ResolveDispenserOrDropperPlacementState resolves the placed block state for a
// `minecraft:dispenser` or `minecraft:dropper` with `facing` opposite to
// session's look direction and `triggered=false`.
func (s *Server) ResolveDispenserOrDropperPlacementState(session *PlayerSession, baseState uint16) uint16 {
	if !IsDispenserOrDropperBlock(baseState) {
		return baseState
	}
	facing := "north"
	if session != nil {
		snap := session.Snapshot()
		facing = DispenserPlacementFacing(snap.Yaw, snap.Pitch)
	}
	blockName := world.BlockName(baseState)
	if st, ok := world.BlockStateByName(blockName, map[string]string{
		"facing":    facing,
		"triggered": "false",
	}); ok {
		return st
	}
	return baseState
}

// BlockFaceDirectionName converts a protocol Face index (0..5: DOWN, UP, NORTH,
// SOUTH, WEST, EAST) into its lowercase direction name.
func BlockFaceDirectionName(face int32) string {
	switch face {
	case 0:
		return "down"
	case 1:
		return "up"
	case 2:
		return "north"
	case 3:
		return "south"
	case 4:
		return "west"
	case 5:
		return "east"
	default:
		return "up"
	}
}

// ResolvePlacedBlockState resolves orientation/facing properties for directional
// blocks placed by a player.
func (s *Server) ResolvePlacedBlockState(session *PlayerSession, baseState uint16, clickedFace int32) uint16 {
	if IsDispenserOrDropperBlock(baseState) {
		return s.ResolveDispenserOrDropperPlacementState(session, baseState)
	}
	var yaw, pitch float32
	if session != nil {
		snap := session.Snapshot()
		yaw, pitch = snap.Yaw, snap.Pitch
	}
	oppLookDir := DispenserPlacementFacing(yaw, pitch)
	lookDir := oppositeDropperDirection(oppLookDir)
	oppHorizFacing := DispenserPlacementFacing(yaw, 0)
	horizLookDir := oppositeDropperDirection(oppHorizFacing)
	faceName := BlockFaceDirectionName(clickedFace)

	if IsCrafterBlock(baseState) {
		orient := CrafterOrientationForPlacement(lookDir, horizLookDir)
		if st := CrafterBlockState(orient, false, false); st != 0 {
			return st
		}
		return baseState
	}
	if IsHopperBlock(baseState) {
		if st := HopperBlockState(HopperPlacementFacing(faceName), true); st != 0 {
			return st
		}
		return baseState
	}
	if IsChiseledBookshelfBlock(baseState) {
		if st := ChiseledBookshelfBlockState(oppHorizFacing, [ChiseledBookshelfSlotCount]bool{}); st != 0 {
			return st
		}
		return baseState
	}
	if IsDecoratedPotBlock(baseState) {
		if st := DecoratedPotBlockState(oppHorizFacing, false, false); st != 0 {
			return st
		}
		return baseState
	}
	if IsCampfireBlock(baseState) {
		if st, ok := world.WithBlockProperty(baseState, "facing", oppHorizFacing); ok {
			return st
		}
		return baseState
	}
	if IsAnvilBlock(baseState) {
		anvilFacing := clockwiseHorizontalDirection(horizLookDir)
		if st := AnvilBlockState(world.BlockName(baseState), anvilFacing); st != 0 {
			return st
		}
		return baseState
	}
	if IsGrindstoneBlock(baseState) {
		gsFace := "wall"
		gsFacing := faceName
		switch faceName {
		case "up":
			gsFace = "floor"
			gsFacing = horizLookDir
		case "down":
			gsFace = "ceiling"
			gsFacing = horizLookDir
		}
		if st := GrindstoneBlockState(gsFace, gsFacing); st != 0 {
			return st
		}
		return baseState
	}
	switch world.BlockName(baseState) {
	case "minecraft:observer":
		if st, ok := world.WithBlockProperty(baseState, "facing", world.ObserverFacingForPlacement(lookDir)); ok {
			return st
		}
	case "minecraft:piston", "minecraft:sticky_piston", "minecraft:barrel":
		if st, ok := world.WithBlockProperty(baseState, "facing", oppLookDir); ok {
			return st
		}
	case "minecraft:chest", "minecraft:trapped_chest", "minecraft:ender_chest",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker":
		if st, ok := world.WithBlockProperty(baseState, "facing", oppHorizFacing); ok {
			return st
		}
	case "minecraft:lightning_rod":
		if st, ok := world.WithBlockProperty(baseState, "facing", faceName); ok {
			return st
		}
	case "minecraft:tripwire_hook":
		hookFacing := oppHorizFacing
		switch faceName {
		case "north", "south", "west", "east":
			hookFacing = faceName
		}
		if st, ok := world.WithBlockProperty(baseState, "facing", hookFacing); ok {
			return st
		}
	case "minecraft:bell":
		attachment := "floor"
		bellFacing := horizLookDir
		switch faceName {
		case "down":
			attachment = "ceiling"
		case "north", "south", "west", "east":
			attachment = "single_wall"
			bellFacing = oppositeDropperDirection(faceName)
		}
		if st := world.BellBlockState(attachment, bellFacing, false); st != 0 {
			return st
		}
	default:
		if IsShulkerBoxItemOrBlock(world.BlockName(baseState)) {
			if st, ok := world.WithBlockProperty(baseState, "facing", faceName); ok {
				return st
			}
		}
		if world.IsFenceGateBlock(baseState) {
			if st, ok := world.WithBlockProperty(baseState, "facing", horizLookDir); ok {
				return st
			}
		}
		if world.IsStairsBlock(baseState) {
			half := "bottom"
			if faceName == "down" {
				half = "top"
			}
			if st, ok := world.BlockStateIDByProperties(world.BlockName(baseState), map[string]string{
				"facing":      horizLookDir,
				"half":        half,
				"shape":       "straight",
				"waterlogged": "false",
			}); ok {
				return st
			}
		}
		if world.IsSlabBlock(baseState) && faceName == "down" {
			if st, ok := world.WithBlockProperty(baseState, "type", "top"); ok {
				return st
			}
		}
		if world.IsSkullOrHeadBlock(baseState) {
			var cache *world.Cache
			if s != nil && session != nil {
				cache = s.PlayerChunks(session)
			}
			return cache.ResolveSkullPlacementAt(0, 0, 0, baseState, faceName, yaw)
		}
	}
	return baseState
}

func clockwiseHorizontalDirection(dir string) string {
	switch dir {
	case "north":
		return "east"
	case "east":
		return "south"
	case "south":
		return "west"
	case "west":
		return "north"
	default:
		return "north"
	}
}

// BreakDispenserOrDropper drops all stored items from a broken dispenser or
// dropper at (dim, x, y, z), removes its block entity state, and updates comparators.
func (s *Server) BreakDispenserOrDropper(dim string, x, y, z int) {
	if s == nil {
		return
	}
	s.DropDispenserContentsInDimension(dim, x, y, z)
}

// BreakShulkerBox clears the stored shulker box block entity state at (dim, x, y, z)
// and updates any adjacent redstone comparators.
func (s *Server) BreakShulkerBox(dim string, x, y, z int) {
	if s == nil {
		return
	}
	_ = s.TakeShulkerBoxDropData(dim, x, y, z)
}

func (s *Server) refreshRemovedItemFrameComparators(st ItemFrameState) {
	if s == nil {
		return
	}
	normDim := normalizeDispenserDim(st.Dimension)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return
	}
	res1 := cache.UpdateComparatorsAround(st.BlockX, st.BlockY, st.BlockZ)
	dx, dy, dz := DirectionOffset(st.Direction)
	res2 := cache.UpdateComparatorsAround(st.BlockX-dx, st.BlockY-dy, st.BlockZ-dz)
	changes := append(res1.Changes, res2.Changes...)
	lightChanged := append(res1.LightChanged, res2.LightChanged...)
	if len(changes) > 0 || len(lightChanged) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, changes, lightChanged)
	}
}

// TickDispenserProjectiles advances all active projectiles launched by dispensers
// by one game tick and cleans up expired or impacted projectiles.
func (s *Server) TickDispenserProjectiles() int {
	if s == nil {
		return 0
	}
	v, ok := serverDispensers.Load(s)
	if !ok {
		return 0
	}
	ds := v.(*serverDispenserState)
	ds.mu.Lock()
	if len(ds.projectiles) == 0 {
		ds.mu.Unlock()
		return 0
	}
	var toRemoveBuf [8]int32
	toRemove := toRemoveBuf[:0]
	type bellHit struct {
		dim        string
		x, y, z    int
		projEntity int32
	}
	var bellHitsBuf [4]bellHit
	bellHits := bellHitsBuf[:0]
	ticked := 0
	for id, proj := range ds.projectiles {
		if proj == nil {
			toRemove = append(toRemove, id)
			continue
		}
		ticked++
		proj.TicksLived++
		if proj.Impacted || (proj.MaxTicks > 0 && proj.TicksLived >= proj.MaxTicks) {
			toRemove = append(toRemove, id)
			continue
		}
		proj.X += proj.VX
		proj.Y += proj.VY
		proj.Z += proj.VZ
		if proj.TypeName != EntityTypeSmallFireball && proj.TypeName != EntityTypeWindCharge {
			proj.VY -= 0.05
			proj.VX *= 0.99
			proj.VY *= 0.99
			proj.VZ *= 0.99
		}
		if cache := s.chunksForDim(proj.Dimension); cache != nil {
			bx, by, bz := int(math.Floor(proj.X)), int(math.Floor(proj.Y)), int(math.Floor(proj.Z))
			if by >= world.MinY && by < world.MinY+world.WorldHeight && world.IsBellBlock(cache.GetBlock(bx, by, bz)) {
				proj.Impacted = true
				bellHits = append(bellHits, bellHit{dim: proj.Dimension, x: bx, y: by, z: bz, projEntity: id})
			}
		}
		if s.entities != nil {
			nx, ny, nz := proj.X, proj.Y, proj.Z
			vx, vy, vz := proj.VX, proj.VY, proj.VZ
			s.entities.Update(id, func(e *world.Entity) {
				e.X = nx
				e.Y = ny
				e.Z = nz
				e.VelocityX = int16(clampDispenserFloat(vx*8000, -32767, 32767))
				e.VelocityY = int16(clampDispenserFloat(vy*8000, -32767, 32767))
				e.VelocityZ = int16(clampDispenserFloat(vz*8000, -32767, 32767))
			})
		}
	}
	for _, id := range toRemove {
		delete(ds.projectiles, id)
		if s.entities != nil {
			s.entities.Remove(id)
		}
	}
	ds.mu.Unlock()
	for _, bh := range bellHits {
		if s.RingBellAt(bh.dim, bh.x, bh.y, bh.z, "", bh.projEntity, nil) {
			s.OnVillageBellRung(bh.dim, bh.x, bh.y, bh.z)
		}
	}
	return ticked
}

// ExplodeBlock triggers a block-category explosion (bed in Nether/End, respawn
// anchor outside Nether) at (x+0.5, y+0.5, z+0.5) in dimension with radius and causesFire.
func (s *Server) ExplodeBlock(dimension string, x, y, z int, radius float64, causesFire bool) ExplosionResult {
	if s == nil {
		return ExplosionResult{}
	}
	return s.DetonateExplosion(ExplosionOptions{
		Dimension:   dimension,
		X:           float64(x) + 0.5,
		Y:           float64(y) + 0.5,
		Z:           float64(z) + 0.5,
		Radius:      radius,
		Category:    ExplosionSourceBlock,
		DamageCause: "bad_respawn_point",
		CausesFire:  causesFire,
	})
}

// TryIgniteBlockOrTNTWithItem handles right-clicking block (x, y, z) on face
// (0..5) with flint_and_steel or fire_charge, priming TNT, lighting campfires/
// candles/portals, or placing fire.
func (s *Server) TryIgniteBlockOrTNTWithItem(dimension string, x, y, z int, face int32, heldStack world.ItemStack, creative bool) (world.ItemStack, bool) {
	if s == nil || heldStack.IsEmpty() {
		return heldStack, false
	}
	faceName := BlockFaceDirectionName(face)
	var dummySess *PlayerSession
	if creative {
		dummySess = &PlayerSession{gameMode: GameModeCreative, health: 20}
	}
	nextStack, _, ok := s.IgniteBlockWithItem(dummySess, dimension, x, y, z, faceName, heldStack, ItemMeta{})
	return nextStack, ok
}

// HandleTNTBlockBreak checks whether breaking a minecraft:tnt block with state
// at (x, y, z) in dimension should prime the TNT instead of dropping an item
// (i.e. when unstable=true and not broken with shears).
func (s *Server) HandleTNTBlockBreak(dimension string, x, y, z int, state uint16, usedShears bool) bool {
	if s == nil || !world.IsTNTBlock(state) {
		return false
	}
	if world.IsUnstableTNTState(state) && !usedShears {
		if s.TNTExplodes() {
			s.SpawnPrimedTNTWithFuse(dimension, float64(x)+0.5, float64(y), float64(z)+0.5, DefaultPrimedTNTFuseTicks, nil)
		}
		return true
	}
	return false
}

// BroadcastDimensionBlocks invalidates any affected Portal POIs and broadcasts
// block and lighting updates in dim.
func (s *Server) BroadcastDimensionBlocks(dim string, changes []world.BlockChange, lightChunks []world.ChunkPos) {
	if s == nil || len(changes) == 0 {
		return
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	s.InvalidatePortalPOIs(normDim, changes)
	s.broadcastDimensionBlockChanges(normDim, cache, changes, lightChunks)
}

func (s *Server) broadcastBlockUpdate(x, y, z int, state uint16) {
	s.broadcastBlockUpdateInDim(world.DimensionOverworld, x, y, z, state)
}

// ApplyPlayerFrostWalker freezes exposed source water around (blockX, blockY, blockZ)
// into frosted_ice[age=0] when session is wearing boots enchanted with frost_walker.
func (s *Server) ApplyPlayerFrostWalker(session *PlayerSession, blockX, blockY, blockZ int) int {
	if s == nil || session == nil {
		return 0
	}
	session.mu.RLock()
	health := session.health
	gm := session.gameMode
	onGround := session.onGround
	bootsEmpty := session.inventory[ArmorSlotFeet].IsEmpty()
	session.mu.RUnlock()
	if health <= 0 || gm == GameModeSpectator || !onGround || bootsEmpty {
		return 0
	}
	lvl := playerSlotEnchantmentLevelFast(session, ArmorSlotFeet, "minecraft:frost_walker")
	if lvl <= 0 {
		return 0
	}
	dim := session.Dimension()
	if dim != world.DimensionOverworld {
		dim = world.NormalizeDimension(dim)
	}
	cache := s.chunksForDim(dim)
	if cache == nil {
		return 0
	}
	placed, upd := cache.ApplyFrostWalkerAround(blockX, blockY, blockZ, lvl)
	if placed > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
	}
	return placed
}
