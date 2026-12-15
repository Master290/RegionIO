// Block digging, block placement and item-use interactions, held-block
// resolution, placement rollback, and block/light update broadcasts.
package network

import (
	"errors"
	"math"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// handlePlayerAction processes digging and item-use release. In creative the
// client sends START_DESTROY_BLOCK (status 0) for an instant break; survival
// sends STOP_DESTROY_BLOCK (status 2) when digging finishes and spawns an item
// drop; RELEASE_USE_ITEM (status 5) aborts active food consumption.
func (h *handler) handlePlayerAction(pkt protocol.Packet) error {
	if h.session != nil {
		h.session.MarkActive()
	}
	r := pkt.Body()
	status, err := r.VarInt()
	if err != nil {
		return err
	}
	switch status {
	case server.PlayerActionReleaseUseItem:
		if h.session != nil {
			h.session.SetBlockingWithShield(false)
		}
		if h.srv != nil {
			h.srv.CancelEating(h.session)
			h.srv.StopUsingSpyglass(h.session)
			if h.srv.ReleaseProjectileWeapon(h.session) {
				h.syncHotbarFromSession()
			}
		}
		if r.Remaining() == 0 {
			return nil
		}
	case server.PlayerActionDropAllItems, server.PlayerActionDropItem:
		if h.srv != nil && h.session != nil {
			_ = h.syncHeldHandSlot(server.HandMain)
			h.srv.DropSelectedItem(h.session, status == server.PlayerActionDropAllItems)
			h.syncHotbarFromSession()
		}
		if r.Remaining() == 0 {
			return nil
		}
	case server.PlayerActionSwapItemWithOffHand:
		if h.srv != nil && h.session != nil {
			_ = h.syncHeldHandSlot(server.HandMain)
			h.srv.SwapHeldWithOffhand(h.session)
			h.syncHotbarFromSession()
		}
		if r.Remaining() == 0 {
			return nil
		}
	}
	x, y, z, err := r.Position()
	if err != nil {
		return err
	}
	faceByte, err := r.ReadByte() // face
	if err != nil {
		return err
	}
	seq, err := r.VarInt()
	if err != nil {
		return err
	}
	if seq < 0 {
		return errors.New("player_action: negative sequence")
	}
	if status == server.PlayerActionReleaseUseItem ||
		status == server.PlayerActionDropAllItems ||
		status == server.PlayerActionDropItem ||
		status == server.PlayerActionSwapItemWithOffHand {
		return h.sendBlockChangedAck(seq)
	}

	if h.srv != nil {
		if broken, _ := h.srv.HandlePlayerBlockBreakAction(h.session, x, y, z, status, faceByte); broken {
			h.syncHotbarFromSession()
			h.log.Debug("block broken", "x", x, "y", y, "z", z)
		}
	}
	return h.sendBlockChangedAck(seq)
}

// faceOffsets maps a Direction (block face) to the unit offset of the block
// placed against it: DOWN, UP, NORTH, SOUTH, WEST, EAST.
var faceOffsets = [6][3]int{
	{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0},
}

// handleUseItemOn places the held block against the clicked face. Layout
// (captured from the client): Hand, Position, Face, cursor XYZ floats,
// insideBlock bool, worldBorderHit bool, sequence.
func (h *handler) handleUseItemOn(pkt protocol.Packet) error {
	r := pkt.Body()
	hand, err := r.VarInt()
	if err != nil {
		return err
	}
	x, y, z, err := r.Position()
	if err != nil {
		return err
	}
	face, err := r.VarInt()
	if err != nil {
		return err
	}
	cursorX, err := r.Float32()
	if err != nil {
		return err
	}
	cursorY, err := r.Float32()
	if err != nil {
		return err
	}
	cursorZ, err := r.Float32()
	if err != nil {
		return err
	}
	inside, err := r.Bool()
	if err != nil {
		return err
	}
	if _, err := r.Bool(); err != nil {
		return err
	}
	seq, err := r.VarInt()
	if err != nil {
		return err
	}
	if seq < 0 {
		return errors.New("use_item_on: negative sequence")
	}
	if hand != server.HandMain && hand != server.HandOffHand {
		return errors.New("use_item_on: invalid hand")
	}
	if face < 0 || face > 5 {
		return errors.New("use_item_on: invalid block face")
	}
	if math.IsNaN(float64(cursorX)) || math.IsNaN(float64(cursorY)) || math.IsNaN(float64(cursorZ)) ||
		math.IsInf(float64(cursorX), 0) || math.IsInf(float64(cursorY), 0) || math.IsInf(float64(cursorZ), 0) {
		return errors.New("use_item_on: invalid cursor coordinates")
	}

	if h.session != nil {
		h.session.MarkActive()
	}
	if h.session != nil && h.session.Snapshot().GameMode == server.GameModeSpectator {
		return h.sendBlockChangedAck(seq)
	}
	if h.srv != nil && h.session != nil && !h.srv.CanInteractWithBlock(h.session, x, y, z) {
		h.sendUseItemOnRollback(h.srv.PlayerChunks(h.session), x, y, z, face)
		return h.sendBlockChangedAck(seq)
	}
	if h.srv != nil && h.session != nil {
		dim := h.session.Dimension()
		tx := x + faceOffsets[face][0]
		tz := z + faceOffsets[face][2]
		if h.srv.IsBlockSpawnProtected(h.session, dim, x, z) || h.srv.IsBlockSpawnProtected(h.session, dim, tx, tz) {
			h.sendUseItemOnRollback(h.srv.PlayerChunks(h.session), x, y, z, face)
			return h.sendBlockChangedAck(seq)
		}
	}
	isAdventure := h.session != nil && h.session.Snapshot().GameMode == server.GameModeAdventure

	if h.srv != nil && h.session != nil {
		if h.srv.UseMapItemOn(h.session, hand, x, y, z) {
			h.syncHotbarFromSession()
			return h.sendBlockChangedAck(seq)
		}
		skipInteractBlockWithHand := false
		if cache := h.srv.PlayerChunks(h.session); cache != nil {
			clickedState := cache.GetBlock(x, y, z)
			if !isAdventure && server.IsChiseledBookshelfBlock(clickedState) && !h.session.IsSneaking() {
				_ = h.syncHeldHandSlot(hand)
				if handled, _ := h.srv.InteractChiseledBookshelf(h.session, h.session.Dimension(), x, y, z, server.BlockFaceDirectionName(face), float64(cursorX), float64(cursorY), float64(cursorZ)); handled {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
			if server.IsLecternBlock(clickedState) {
				if h.srv.InteractWithLectern(h.session, hand, x, y, z) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
			if server.IsSignBlock(clickedState) {
				if h.srv.InteractWithSign(h.session, hand, x, y, z, true) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
			if server.IsJukeboxBlock(clickedState) {
				_ = h.syncHeldHandSlot(hand)
				if handled, res := h.srv.InteractJukebox(h.session, hand, x, y, z); handled {
					h.broadcastBlockChanges(h.session.Dimension(), cache, res)
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
			if world.IsNoteBlock(clickedState) {
				invSlot := h.syncHeldHandSlot(hand)
				var held world.ItemStack
				if invSlot >= 0 {
					held = h.session.InventorySlot(invSlot)
				}
				if !(h.session.IsSneaking() && !held.IsEmpty()) {
					if handled, res := h.srv.InteractNoteBlockOnFace(h.session, hand, server.BlockFaceDirectionName(face), x, y, z); handled {
						h.srv.AwardCustomStat(h.session, server.StatTuneNoteBlock, 1)
						h.broadcastBlockChanges(h.session.Dimension(), cache, res)
						return h.sendBlockChangedAck(seq)
					}
				}
				skipInteractBlockWithHand = true
			}
			if server.IsCauldronBlock(clickedState) {
				invSlot := h.syncHeldHandSlot(hand)
				var prevItem string
				var prevHasDyed bool
				if invSlot >= 0 {
					prevItem = h.session.InventorySlot(invSlot).ResolvedID()
					prevHasDyed = server.HasSlotDyedColor(h.session, invSlot)
				}
				if handled, _ := h.srv.InteractCauldronAtInDim(h.session, h.session.Dimension(), x, y, z, invSlot); handled {
					h.srv.RecordCauldronInteractionStat(h.session, prevItem, prevHasDyed, clickedState)
					h.syncHotbarFromSession()
					h.syncInventorySlot(invSlot)
					return h.sendBlockChangedAck(seq)
				}
				if world.BlockName(clickedState) == "minecraft:water_cauldron" {
					if h.srv.CleanBannerInCauldron(h.session, hand, x, y, z) {
						h.srv.AwardCustomStat(h.session, server.StatCleanBanner, 1)
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
			}
			dim := h.session.Dimension()
			if dim == "" {
				dim = world.DimensionOverworld
			}
			invSlot := h.syncHeldHandSlot(hand)
			var heldStack world.ItemStack
			var heldMeta server.ItemMeta
			if invSlot >= 0 {
				heldStack = h.session.InventorySlot(invSlot)
				heldMeta = server.GetSlotItemMeta(h.session, invSlot)
			}
			creative := h.session.Snapshot().GameMode == server.GameModeCreative
			sneaking := h.session.IsSneaking()

			if world.IsBellBlock(clickedState) && !sneaking {
				faceDir := server.BlockFaceDirectionName(face)
				if h.srv.InteractBell(h.session, dim, x, y, z, faceDir, float64(cursorY)) {
					return h.sendBlockChangedAck(seq)
				}
			}
			if world.IsCaveVinesBlock(clickedState) && world.BlockProperties(clickedState)["berries"] == "true" {
				if _, harvested := h.srv.HarvestCaveVinesBerries(h.session, dim, x, y, z, true); harvested {
					return h.sendBlockChangedAck(seq)
				}
			}
			if server.IsFenceBlockForLeash(world.BlockName(clickedState)) {
				if _, tied := h.srv.TieLeashedMobsToFence(h.session, dim, x, y, z); tied > 0 {
					return h.sendBlockChangedAck(seq)
				}
			}
			if _, _, _, isVault := server.ParseVaultBlockState(clickedState); isVault && (!sneaking || heldStack.IsEmpty()) {
				heldKeyID := heldStack.ResolvedID()
				if heldKeyID == server.ItemTrialKey || heldKeyID == server.ItemOminousTrialKey {
					if action, ok := h.srv.InteractWithVault(h.session, dim, x, y, z, hand); ok {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					} else if action == "reject" || action == "busy" {
						return h.sendBlockChangedAck(seq)
					}
				}
			}
			if world.IsBeehiveOrBeeNestBlock(clickedState) {
				if heldStack.ResolvedID() == "minecraft:shears" {
					if harvested, _ := h.srv.HarvestBeehiveWithShears(h.session, dim, x, y, z, hand, nil); harvested {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				} else if heldStack.ResolvedID() == "minecraft:glass_bottle" {
					if harvested, _ := h.srv.HarvestBeehiveWithBottle(h.session, dim, x, y, z, hand, nil); harvested {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
			}
			if !isAdventure && !sneaking && world.BlockName(clickedState) == "minecraft:light" && heldStack.ResolvedID() == "minecraft:light" {
				if _, ok := h.srv.InteractWithLightBlock(h.session, dim, x, y, z); ok {
					return h.sendBlockChangedAck(seq)
				}
			}
			if heldStack.ResolvedID() == "minecraft:bucket" {
				if res, _, handled := h.srv.UseFluidBucketOnBlock(h.session, hand, x, y, z, face); handled {
					h.srv.ApplyBlockUpdateSideEffects(dim, res, nil, 0)
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if _, handled := h.srv.UsePowderSnowBucketOnBlock(h.session, hand, x, y, z, face); handled {
					h.syncHotbarFromSession()
					if invSlot >= 0 {
						h.syncInventorySlot(invSlot)
					}
					return h.sendBlockChangedAck(seq)
				}
			}
			if !isAdventure {
				if world.IsLodestoneBlock(clickedState) && server.IsCompassItem(heldStack) {
					if h.srv.UseCompassOnLodestone(h.session, hand, x, y, z) {
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if heldStack.ResolvedID() == server.BrushItemID && world.IsBrushableBlock(clickedState) {
					if _, _, _, handled := h.srv.UsePlayerBrushOnBlock(h.session, hand, x, y, z, face); handled {
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if heldStack.ResolvedID() == "minecraft:bone_meal" {
					if newStack, grown := h.srv.BoneMealHangingFloraAt(dim, x, y, z, heldStack, creative, nil); grown {
						if invSlot >= 0 {
							h.session.SetInventorySlot(invSlot, newStack)
							h.syncInventorySlot(invSlot)
						}
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if heldStack.ResolvedID() == "minecraft:shears" {
					if newStack, newMeta, sheared := h.srv.ShearGrowingPlantTip(dim, x, y, z, heldStack, heldMeta, creative); sheared {
						if invSlot >= 0 {
							h.session.SetInventorySlot(invSlot, newStack)
							server.SetSlotItemMeta(h.session, invSlot, newMeta)
							h.syncInventorySlot(invSlot)
						}
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if newStack, newMeta, soundEvent, handled := h.srv.TryInteractCopperBlock(dim, x, y, z, heldStack, heldMeta, sneaking, creative); handled {
					if invSlot >= 0 {
						h.session.SetInventorySlot(invSlot, newStack)
						server.SetSlotItemMeta(h.session, invSlot, newMeta)
						h.syncInventorySlot(invSlot)
					}
					if soundEvent != "" {
						h.srv.BroadcastDimensionChunk(dim, int32(x>>4), int32(z>>4), server.PlaySoundPacketID,
							server.EncodeSoundPacket(soundEvent, server.SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
					}
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
		}
		if !skipInteractBlockWithHand {
			opened, _, err := h.srv.InteractBlockWithHand(h.session, h.session.Dimension(), x, y, z, int(face), int(hand))
			if err != nil {
				return err
			}
			if opened {
				h.syncHotbarFromSession()
				if hand == server.HandOffHand {
					h.syncInventorySlot(server.OffHandContainerSlot)
				}
				return h.sendBlockChangedAck(seq)
			}
		}
	}

	if h.srv != nil {
		dim := world.DimensionOverworld
		if h.session != nil {
			dim = h.session.Dimension()
		}
		if cache := h.srv.PlayerChunks(h.session); cache != nil {
			var heldForInteract world.ItemStack
			if h.session != nil {
				if slot := h.syncHeldHandSlot(hand); slot >= 0 {
					heldForInteract = h.session.InventorySlot(slot)
				}
			}
			allowBlockInteract := h.session == nil || !(h.session.IsSneaking() && !heldForInteract.IsEmpty())
			if allowBlockInteract {
				clickedNow := cache.GetBlock(x, y, z)
				if world.IsFenceGateBlock(clickedNow) {
					playerFacing := "south"
					if h.session != nil {
						playerFacing = server.HorizontalFacingFromYaw(h.session.Snapshot().Yaw)
					}
					if _, toggled := h.srv.InteractFenceGate(h.session, dim, x, y, z, playerFacing); toggled {
						return h.sendBlockChangedAck(seq)
					}
				}
				if _, toggled := h.srv.InteractDoorWithPartner(h.session, dim, x, y, z); toggled {
					return h.sendBlockChangedAck(seq)
				}
				if strings.HasSuffix(world.BlockName(clickedNow), "_trapdoor") {
					if _, toggled := h.srv.InteractTrapdoor(h.session, dim, x, y, z); toggled {
						return h.sendBlockChangedAck(seq)
					}
				}
				if !world.IsNoteBlock(clickedNow) {
					if handled, res := cache.InteractRedstoneBlock(x, y, z); handled {
						h.srv.ApplyBlockUpdateResult(dim, res)
						newState := cache.GetBlock(x, y, z)
						evType := server.GameEventBlockDeactivate
						if server.IsBlockActivatedState(newState) {
							evType = server.GameEventBlockActivate
						}
						h.srv.EmitPlayerBlockVibration(h.session, evType, dim, x, y, z, world.BlockName(newState))
						return h.sendBlockChangedAck(seq)
					}
				}
			}
			if h.session != nil && !h.session.IsDead() {
				invSlot := h.syncHeldHandSlot(hand)
				heldItem := h.session.InventorySlot(invSlot)
				switch heldItem.ResolvedID() {
				case "minecraft:bucket", "minecraft:water_bucket", "minecraft:lava_bucket":
					if res, _, handled := h.srv.UseFluidBucketOnBlock(h.session, hand, x, y, z, face); handled {
						h.srv.ApplyBlockUpdateSideEffects(dim, res, nil, 0)
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
					if heldItem.ResolvedID() == "minecraft:bucket" {
						if _, handled := h.srv.UsePowderSnowBucketOnBlock(h.session, hand, x, y, z, face); handled {
							h.syncHotbarFromSession()
							if invSlot >= 0 {
								h.syncInventorySlot(invSlot)
							}
							return h.sendBlockChangedAck(seq)
						}
					}
				case "minecraft:powder_snow_bucket":
					if _, handled := h.srv.UsePowderSnowBucketOnBlock(h.session, hand, x, y, z, face); handled {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
			}
			if !isAdventure && h.session != nil && !h.session.IsDead() {
				invSlot := h.syncHeldHandSlot(hand)
				heldItem := h.session.InventorySlot(invSlot)
				if world.IsSnowLayerBlock(cache.GetBlock(x, y, z)) && heldItem.ResolvedID() == "minecraft:snow" {
					creative := h.session.Snapshot().GameMode == server.GameModeCreative
					if newStack, stacked := h.srv.StackSnowLayerWithItem(dim, x, y, z, heldItem, creative); stacked {
						if invSlot >= 0 {
							h.session.SetInventorySlot(invSlot, newStack)
						}
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if server.IsEnderEyeItem(heldItem) && world.IsEndPortalFrameState(cache.GetBlock(x, y, z)) {
					if placedEye, _, _, err := h.srv.UseEyeOfEnderOnFrame(h.session, x, y, z); err != nil {
						return err
					} else if placedEye {
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if heldItem.ResolvedID() == server.EndCrystalItemID {
					if _, placed := h.srv.PlaceEndCrystalItem(h.session, dim, x, y, z); placed {
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if heldItem.ResolvedID() == "minecraft:glass_bottle" {
					if h.srv.TryCollectDragonBreath(h.session) {
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if world.BlockName(cache.GetBlock(x, y, z)) == "minecraft:sweet_berry_bush" && heldItem.ResolvedID() != "minecraft:bone_meal" {
					if berries, res := h.srv.HarvestSweetBerries(h.session, x, y, z, nil); berries > 0 {
						h.broadcastBlockChanges(dim, cache, res)
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
				if consumed, res := h.srv.UseBoneMeal(h.session, x, y, z, invSlot, nil); consumed {
					h.broadcastBlockChanges(dim, cache, res)
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if tilled, res := h.srv.TillBlockWithHoe(h.session, x, y, z, invSlot, nil); tilled {
					h.broadcastBlockChanges(dim, cache, res)
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if server.IsShovelItem(heldItem.ResolvedID()) {
					if changed, _, _ := h.srv.UseShovelOnBlock(h.session, x, y, z, server.BlockFaceDirectionName(face), invSlot, nil); changed {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
				if world.IsAxeItemID(heldItem.ResolvedID()) {
					if _, _, ok, _ := h.srv.UseAxeOnBlock(h.session, x, y, z, invSlot, nil); ok {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
				heldToolID := heldItem.ResolvedID()
				if heldToolID != "" && heldToolID != "minecraft:bucket" && heldToolID != "minecraft:water_bucket" &&
					heldToolID != "minecraft:lava_bucket" && heldToolID != "minecraft:powder_snow_bucket" &&
					heldToolID != "minecraft:flint_and_steel" && heldToolID != "minecraft:fire_charge" &&
					heldToolID != "minecraft:bone_meal" && heldToolID != "minecraft:glass_bottle" {
					if handled, _, _ := h.srv.InteractBlockWithToolOrItem(h.session, x, y, z, server.BlockFaceDirectionName(face), invSlot, nil); handled {
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
				if face >= 0 && int(face) < len(faceOffsets) {
					if planted, _, res := h.srv.PlantSeedOrCrop(h.session, x, y, z, int(face), invSlot); planted {
						h.broadcastBlockChanges(dim, cache, res)
						h.syncHotbarFromSession()
						return h.sendBlockChangedAck(seq)
					}
				}
			}
		}
	}

	if isAdventure {
		allowed := false
		if h.srv != nil && h.session != nil {
			advSlot := h.session.HeldInventorySlot()
			if hand == server.HandOffHand {
				advSlot = server.OffHandContainerSlot
			}
			if cache := h.srv.PlayerChunks(h.session); cache != nil && advSlot >= 0 && y >= world.MinY && y < world.MinY+world.WorldHeight {
				allowed = server.CanPlaceOnBlockInAdventure(server.GetSlotItemMeta(h.session, advSlot), cache.GetBlock(x, y, z))
			}
		}
		if !allowed {
			if h.srv != nil && h.session != nil {
				h.sendUseItemOnRollback(h.srv.PlayerChunks(h.session), x, y, z, face)
			}
			return h.sendBlockChangedAck(seq)
		}
	}

	if face >= 0 && int(face) < len(faceOffsets) && (h.session == nil || !h.session.IsDead()) {
		if h.srv != nil && h.session != nil {
			invSlot := h.syncHeldHandSlot(hand)
			heldStack := h.session.InventorySlot(invSlot)
			itemID := heldStack.ResolvedID()
			if itemID == "minecraft:flint_and_steel" || itemID == "minecraft:fire_charge" {
				dim := h.session.Dimension()
				creative := h.session.Snapshot().GameMode == server.GameModeCreative
				if newStack, handled := h.srv.TryIgniteBlockOrTNTWithItem(dim, x, y, z, face, heldStack, creative); handled {
					if invSlot >= 0 {
						h.session.SetInventorySlot(invSlot, newStack)
					}
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
		}
		if h.isHoldingFlintAndSteel() && h.srv != nil {
			if h.session != nil && h.session.HeldItem().IsEmpty() && h.heldSlot >= 0 && int(h.heldSlot) < len(h.hotbar) {
				if flintID, ok := world.ItemNameToID("minecraft:flint_and_steel"); ok && h.hotbar[h.heldSlot] == flintID {
					h.session.SetInventorySlot(int(world.HotbarContainerOffset+h.heldSlot), world.NewItemStack(flintID, 1))
				}
			}
			lit, used, err := h.srv.UseFlintAndSteel(h.session, x, y, z, int(face))
			if err != nil {
				return err
			}
			if lit || used {
				return h.sendBlockChangedAck(seq)
			}
		}
		if h.srv != nil && h.session != nil {
			invSlot := h.syncHeldHandSlot(hand)
			if rocketID, launched := h.srv.UseFireworkRocketOnBlock(h.session, hand, x, y, z, face, cursorX, cursorY, cursorZ); launched {
				snap := h.session.Snapshot()
				h.srv.EmitVibration(server.VibrationEvent{
					Dimension:          snap.Dimension,
					Type:               server.GameEventProjectileShoot,
					X:                  float64(x) + 0.5,
					Y:                  float64(y) + 0.5,
					Z:                  float64(z) + 0.5,
					SourceEntityID:     snap.EntityID,
					ProjectileEntityID: rocketID,
					Player:             h.session,
					Sneaking:           h.session.IsSneaking(),
					BlockOrItemID:      server.FireworkRocketItemID,
				})
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
			}
			if _, placed := h.srv.UseDecorationItemOn(h.session, hand, x, y, z, int(face)); placed {
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
			}
			if _, placed := h.srv.UseVehicleItemOnBlock(h.session, hand, x, y, z, face, cursorX, cursorY, cursorZ); placed {
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
			}
			off := faceOffsets[face]
			px, py, pz := x+off[0], y+off[1], z+off[2]
			dim := h.session.Dimension()
			if dim == "" {
				dim = world.DimensionOverworld
			}
			heldInHand := h.session.InventorySlot(invSlot)
			switch heldInHand.ResolvedID() {
			case server.TadpoleBucketItemID:
				if _, ok := h.srv.ReleaseTadpoleFromBucket(h.session, dim, px, py, pz); ok {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			case server.AxolotlBucketItemID:
				if _, ok := h.srv.ReleaseAxolotlFromBucket(h.session, dim, px, py, pz); ok {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			case "minecraft:cod_bucket", "minecraft:salmon_bucket", "minecraft:pufferfish_bucket", "minecraft:tropical_fish_bucket":
				if _, ok := h.srv.PlaceAquaticMobFromBucket(h.session, dim, float64(px)+0.5, float64(py)+0.5, float64(pz)+0.5); ok {
					h.syncHotbarFromSession()
					if invSlot >= 0 {
						h.syncInventorySlot(invSlot)
					}
					return h.sendBlockChangedAck(seq)
				}
			case server.GoatHornItemID:
				if h.srv.UsePlayerGoatHorn(h.session, hand) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
			}
			if entID, isSpawnEgg := server.SpawnEggEntityID(heldInHand.ResolvedID()); isSpawnEgg {
				clickedSt := uint16(world.StateAir)
				if cache := h.srv.PlayerChunks(h.session); cache != nil && y >= world.MinY && y < world.MinY+world.WorldHeight {
					clickedSt = cache.GetBlock(x, y, z)
				}
				if world.IsSpawnerBlock(clickedSt) || world.IsTrialSpawnerBlock(clickedSt) {
					prevCount := heldInHand.Count
					if _, ok := h.srv.InteractSpawnerWithSpawnEgg(h.session, dim, x, y, z, heldInHand.ResolvedID()); ok {
						if hand == server.HandOffHand && h.session.Snapshot().GameMode != server.GameModeCreative && invSlot >= 0 {
							if cur := h.session.InventorySlot(invSlot); cur.Count == prevCount {
								h.srv.ConsumeInventorySlotItem(h.session, invSlot, 1)
							}
						}
						h.syncHotbarFromSession()
						if invSlot >= 0 {
							h.syncInventorySlot(invSlot)
						}
						return h.sendBlockChangedAck(seq)
					}
				}
				spawnX, spawnY, spawnZ := float64(px)+0.5, float64(py), float64(pz)+0.5
				if len(world.BlockCollisionBoxesAt(x, y, z, clickedSt)) == 0 {
					spawnX, spawnY, spawnZ = float64(x)+0.5, float64(y), float64(z)+0.5
				}
				if mobID, err := h.srv.SpawnMobInDimension(dim, spawnX, spawnY, spawnZ, entID); err == nil && mobID > 0 {
					if h.session.Snapshot().GameMode != server.GameModeCreative && invSlot >= 0 {
						h.srv.ConsumeInventorySlotItem(h.session, invSlot, 1)
					}
					h.syncHotbarFromSession()
					if invSlot >= 0 {
						h.syncInventorySlot(invSlot)
					}
					return h.sendBlockChangedAck(seq)
				}
			}
			if h.srv.PlaceBannerBlock(h.session, hand, face, px, py, pz) {
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
			}
		}
		if baseState, placeInvSlot, ok := h.heldBlockForHand(hand); ok {
			cache := h.srv.PlayerChunks(h.session)
			if cache != nil {
				dim := world.DimensionOverworld
				if h.session != nil {
					dim = h.session.Dimension()
				}
				var px, py, pz int
				state := baseState
				scHorizDir, scSneak := "north", false
				if world.IsScaffoldingBlock(baseState) {
					if h.session != nil {
						scHorizDir = server.HorizontalFacingFromYaw(h.session.Snapshot().Yaw)
						scSneak = h.session.IsSneaking()
					}
					scTarget, _, scCtxOK := cache.UpdateScaffoldingPlacementContext(x, y, z, server.BlockFaceDirectionName(face), scHorizDir, inside, scSneak)
					if !scCtxOK {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						return h.sendBlockChangedAck(seq)
					}
					px, py, pz = scTarget.X, scTarget.Y, scTarget.Z
					state = cache.ResolveScaffoldingStateAt(px, py, pz, baseState)
				} else {
					clickedState := uint16(world.StateAir)
					if y >= world.MinY && y < world.MinY+world.WorldHeight {
						clickedState = cache.GetBlock(x, y, z)
					}
					off := faceOffsets[face]
					px, py, pz = x+off[0], y+off[1], z+off[2]
					baseName := world.BlockName(baseState)
					stackingPickleOrEgg := (baseName == "minecraft:sea_pickle" && world.BlockName(clickedState) == "minecraft:sea_pickle" && world.BlockProperties(clickedState)["pickles"] != "4") ||
						(baseName == "minecraft:turtle_egg" && world.BlockName(clickedState) == "minecraft:turtle_egg" && world.BlockProperties(clickedState)["eggs"] != "4")
					if y >= world.MinY && y < world.MinY+world.WorldHeight &&
						(stackingPickleOrEgg || server.CanReplaceBlockForPlacement(clickedState, baseState, face, cursorY, true)) {
						px, py, pz = x, y, z
					} else {
						targetExisting := uint16(world.StateAir)
						if py >= world.MinY && py < world.MinY+world.WorldHeight {
							targetExisting = cache.GetBlock(px, py, pz)
						}
						targetStacking := (baseName == "minecraft:sea_pickle" && world.BlockName(targetExisting) == "minecraft:sea_pickle" && world.BlockProperties(targetExisting)["pickles"] != "4") ||
							(baseName == "minecraft:turtle_egg" && world.BlockName(targetExisting) == "minecraft:turtle_egg" && world.BlockProperties(targetExisting)["eggs"] != "4")
						if py < world.MinY || py >= world.MinY+world.WorldHeight ||
							(!targetStacking && !server.CanReplaceBlockForPlacement(targetExisting, baseState, face, cursorY, false)) {
							h.sendUseItemOnRollback(cache, x, y, z, face)
							return h.sendBlockChangedAck(seq)
						}
					}
					if py < world.MinY || py >= world.MinY+world.WorldHeight {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						return h.sendBlockChangedAck(seq)
					}

					if resolvedTorch, torchOK := server.ResolveTorchPlacementAt(cache, px, py, pz, state, face); !torchOK {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						return h.sendBlockChangedAck(seq)
					} else {
						state = resolvedTorch
					}
					if h.srv != nil {
						state = h.srv.ResolvePlacedBlockStateWithCursor(h.session, state, face, cursorY)
					}
				}
				playerHorizFacing := "north"
				if h.session != nil {
					playerHorizFacing = server.HorizontalFacingFromYaw(h.session.Snapshot().Yaw)
				}
				if world.IsBellBlock(state) {
					bellSt, ok := cache.ResolveBellPlacementState(px, py, pz, server.BlockFaceDirectionName(face), playerHorizFacing)
					if !ok {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						return h.sendBlockChangedAck(seq)
					}
					state = bellSt
				}
				if world.IsFenceGateBlock(state) && h.session != nil {
					if fgState, ok := cache.ResolveFenceGatePlacementAt(px, py, pz, world.BlockName(state), playerHorizFacing); ok {
						state = fgState
					}
				}
				if world.IsStairsBlock(state) {
					state = cache.ResolveStairsPlacementAt(px, py, pz, state, playerHorizFacing, server.BlockFaceDirectionName(face), float64(cursorY))
				} else if world.IsSlabBlock(state) {
					state, _ = cache.ResolveSlabPlacementAt(px, py, pz, state, server.BlockFaceDirectionName(face), float64(cursorY))
				} else if world.IsFenceBlock(state) {
					state = cache.ResolveFenceStateAt(px, py, pz, state)
				} else if world.IsPaneOrBarsBlock(state) {
					state = cache.ResolvePaneOrBarsStateAt(px, py, pz, state)
				} else if world.IsWallBlock(state) {
					state = cache.ResolveWallStateAt(px, py, pz, state)
				} else if world.IsSkullOrHeadBlock(state) {
					var yaw float32
					if h.session != nil {
						yaw = h.session.Snapshot().Yaw
					}
					state = cache.ResolveSkullPlacementAt(px, py, pz, state, server.BlockFaceDirectionName(face), yaw)
				} else if sculkSt, isSculk := cache.ResolveSculkPlacementStateAt(px, py, pz, world.BlockName(state), playerHorizFacing); isSculk {
					state = sculkSt
				} else if server.IsConduitBlock(state) {
					if condSt, ok := cache.ResolveConduitPlacementStateAt(px, py, pz); ok {
						state = condSt
					}
				}
				if server.IsRailBlockState(state) {
					railFacing := "south"
					if h.session != nil {
						railFacing = playerHorizFacing
					}
					state = server.ResolveRailPlacementAt(cache, px, py, pz, state, railFacing)
				}
				if world.CanBlockBeWaterlogged(state) {
					if cache.IsWaterEvaporatingDimension() {
						if dry, ok := world.SetWaterlogged(state, false); ok {
							state = dry
						}
					} else if existing := cache.GetBlock(px, py, pz); existing == world.StateWater || world.IsBubbleColumnBlock(existing) {
						if wl, ok := world.SetWaterlogged(state, true); ok {
							state = wl
						}
					}
				}
				placed := false
				if world.IsCopperDoorBlock(state) && h.srv != nil {
					doorClickX := (float64(x) + float64(cursorX)) - float64(px)
					doorClickZ := (float64(z) + float64(cursorZ)) - float64(pz)
					if dFacing, dHinge, canPlace := h.srv.CanPlaceAndResolveDoorHinge(h.session, dim, px, py, pz, state, doorClickX, doorClickZ); canPlace {
						if okDoor, doorRes := cache.PlaceCopperDoorAt(px, py, pz, world.BlockName(state), dFacing, dHinge); okDoor {
							state = cache.GetBlock(px, py, pz)
							h.srv.ApplyBlockUpdateResultExcluding(dim, doorRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
							if nb1 := cache.UpdateNeighbors(px, py, pz); len(nb1.Changes) > 0 || len(nb1.LightChanged) > 0 || len(nb1.Drops) > 0 || len(nb1.EntityPushUps) > 0 {
								h.srv.ApplyBlockUpdateResult(dim, nb1)
							}
							if nb2 := cache.UpdateNeighbors(px, py+1, pz); len(nb2.Changes) > 0 || len(nb2.LightChanged) > 0 || len(nb2.Drops) > 0 || len(nb2.EntityPushUps) > 0 {
								h.srv.ApplyBlockUpdateResult(dim, nb2)
							}
							placed = true
						}
					}
					if !placed {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						if h.conn != nil && py+1 < world.MinY+world.WorldHeight {
							wUp := protocol.NewWriter(12)
							wUp.Position(px, py+1, pz)
							wUp.VarInt(int32(cache.GetBlock(px, py+1, pz)))
							_ = h.conn.SendWriter(protocol.PlayBlockUpdate, wUp)
						}
						return h.sendBlockChangedAck(seq)
					}
				} else if server.IsDoorBlockState(state) && h.srv != nil {
					doorClickX := (float64(x) + float64(cursorX)) - float64(px)
					doorClickZ := (float64(z) + float64(cursorZ)) - float64(pz)
					if finalDoor, ok := h.srv.PlaceDoorBlock(h.session, dim, px, py, pz, state, doorClickX, doorClickZ); ok {
						state = finalDoor
						if nb1 := cache.UpdateNeighbors(px, py, pz); len(nb1.Changes) > 0 || len(nb1.LightChanged) > 0 || len(nb1.Drops) > 0 || len(nb1.EntityPushUps) > 0 {
							h.srv.ApplyBlockUpdateResult(dim, nb1)
						}
						if nb2 := cache.UpdateNeighbors(px, py+1, pz); len(nb2.Changes) > 0 || len(nb2.LightChanged) > 0 || len(nb2.Drops) > 0 || len(nb2.EntityPushUps) > 0 {
							h.srv.ApplyBlockUpdateResult(dim, nb2)
						}
						placed = true
					} else {
						h.sendUseItemOnRollback(cache, x, y, z, face)
						if h.conn != nil && py+1 < world.MinY+world.WorldHeight {
							wUp := protocol.NewWriter(12)
							wUp.Position(px, py+1, pz)
							wUp.VarInt(int32(cache.GetBlock(px, py+1, pz)))
							_ = h.conn.SendWriter(protocol.PlayBlockUpdate, wUp)
						}
						return h.sendBlockChangedAck(seq)
					}
				} else if h.srv != nil && !h.srv.IsBlockPlacementUnobstructed(dim, px, py, pz, state) {
					h.sendUseItemOnRollback(cache, x, y, z, face)
					return h.sendBlockChangedAck(seq)
				} else if server.IsBedBlock(state) && h.srv != nil {
					if h.srv.PlaceBedBlock(h.session, px, py, pz, state) {
						state = cache.GetBlock(px, py, pz)
						if nb1 := cache.UpdateNeighbors(px, py, pz); len(nb1.Changes) > 0 || len(nb1.LightChanged) > 0 || len(nb1.Drops) > 0 || len(nb1.EntityPushUps) > 0 {
							h.srv.ApplyBlockUpdateResult(dim, nb1)
						}
						headDX, headDZ := server.HorizontalFacingOffset(world.BlockProperties(state)["facing"])
						if headDX != 0 || headDZ != 0 {
							if nb2 := cache.UpdateNeighbors(px+headDX, py, pz+headDZ); len(nb2.Changes) > 0 || len(nb2.LightChanged) > 0 || len(nb2.Drops) > 0 || len(nb2.EntityPushUps) > 0 {
								h.srv.ApplyBlockUpdateResult(dim, nb2)
							}
						}
						placed = true
					}
				} else if server.IsChestBlock(state) && h.srv != nil && h.session != nil {
					if finalSt, ok := h.srv.PlaceChestAt(h.session, px, py, pz, state); ok {
						state = finalSt
						if nbRes := cache.UpdateNeighbors(px, py, pz); len(nbRes.Changes) > 0 || len(nbRes.LightChanged) > 0 || len(nbRes.Drops) > 0 || len(nbRes.EntityPushUps) > 0 {
							h.srv.ApplyBlockUpdateResult(dim, nbRes)
						}
						placed = true
					}
				} else if server.IsDecoratedPotBlock(state) && h.srv != nil {
					sherds := h.srv.LastCraftedDecoratedPotSherds()
					if h.session != nil {
						if sh, hasSlotSherds := server.GetSlotDecoratedPotSherds(h.srv, h.session, placeInvSlot); hasSlotSherds {
							sherds = sh
						}
					}
					if dp, _ := h.srv.PlaceDecoratedPotAt(dim, px, py, pz, server.DecoratedPotFacing(state), sherds); dp != nil {
						placed = true
					}
				} else if world.BlockName(state) == "minecraft:wet_sponge" && h.srv != nil {
					if finalSt, _ := h.srv.PlaceWetSpongeAt(dim, px, py, pz); finalSt != world.StateAir {
						state = finalSt
						placed = true
					}
				} else if world.IsPointedDripstoneBlock(state) {
					preferredDir := "up"
					switch face {
					case 0:
						preferredDir = "down"
					case 1:
						preferredDir = "up"
					default:
						if cursorY > 0.5 {
							preferredDir = "down"
						}
					}
					dsSneak := h.session != nil && h.session.IsSneaking()
					if dsState, dsRes, dsOK := cache.PlacePointedDripstoneAt(px, py, pz, preferredDir, dsSneak); dsOK {
						state = dsState
						if h.srv != nil {
							h.srv.ApplyBlockUpdateResultExcluding(dim, dsRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
						} else {
							h.broadcastBlockChanges(dim, cache, dsRes)
						}
						placed = true
					}
				} else if world.BlockName(state) == "minecraft:sea_pickle" {
					if spState, spOK, spRes := cache.PlaceOrStackSeaPickleAt(px, py, pz); spOK {
						state = spState
						if h.srv != nil {
							h.srv.ApplyBlockUpdateResultExcluding(dim, spRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
						} else {
							h.broadcastBlockChanges(dim, cache, spRes)
						}
						placed = true
					}
				} else if world.BlockName(state) == "minecraft:turtle_egg" && h.srv != nil {
					if eggState, eggOK := h.srv.PlaceOrStackTurtleEggAt(dim, px, py, pz); eggOK {
						state = eggState
						placed = true
					}
				} else if world.IsPowderSnowBlock(state) {
					if psOK, psRes := cache.PlacePowderSnowAt(px, py, pz); psOK {
						state = cache.GetBlock(px, py, pz)
						if h.srv != nil {
							h.srv.ApplyBlockUpdateResultExcluding(dim, psRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
						} else {
							h.broadcastBlockChanges(dim, cache, psRes)
						}
						placed = true
					}
				} else if world.IsNoteBlock(state) && h.srv != nil {
					if nbState, nbRes := h.srv.OnNoteBlockPlaced(dim, px, py, pz); nbState != 0 {
						state = nbState
						h.srv.ApplyBlockUpdateSideEffects(dim, nbRes, &world.BlockPos{X: px, Y: py, Z: pz}, 0)
						placed = true
					}
				} else if world.IsCommandBlock(state) && h.srv != nil {
					look3D := "north"
					if h.session != nil {
						snap := h.session.Snapshot()
						look3D = server.LookDirection3D(snap.Yaw, snap.Pitch)
					}
					if cbState, _, cbOK := h.srv.PlaceCommandBlock(dim, px, py, pz, world.BlockName(state), look3D); cbOK {
						state = cbState
						placed = true
					}
				} else if world.IsJigsawBlock(state) && h.srv != nil {
					look3D := "north"
					if h.session != nil {
						snap := h.session.Snapshot()
						look3D = server.LookDirection3D(snap.Yaw, snap.Pitch)
					}
					if jgState, _, jgOK := h.srv.PlaceJigsawBlock(dim, px, py, pz, look3D, playerHorizFacing); jgOK {
						state = jgState
						placed = true
					}
				} else if world.IsScaffoldingBlock(state) {
					if scPos, scState, scOK, scRes := cache.PlaceScaffoldingWithContext(x, y, z, server.BlockFaceDirectionName(face), scHorizDir, inside, scSneak); scOK {
						px, py, pz = scPos.X, scPos.Y, scPos.Z
						state = scState
						if h.srv != nil {
							h.srv.ApplyBlockUpdateResultExcluding(dim, scRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
						} else {
							h.broadcastBlockChanges(dim, cache, scRes)
						}
						placed = true
					}
				} else {
					prevBeforePlace := cache.GetBlock(px, py, pz)
					if valid, updRes := cache.ApplyBlockWithUpdates(px, py, pz, state); valid {
						finalSt := cache.GetBlock(px, py, pz)
						if finalSt == prevBeforePlace && state != prevBeforePlace && len(updRes.Drops) == 0 && !world.IsTNTBlock(state) {
							// Block immediately failed survival at (px, py, pz) and reverted.
							placed = false
						} else {
							state = finalSt
							if h.srv != nil {
								h.srv.ApplyBlockUpdateResultExcluding(dim, updRes, world.BlockPos{X: px, Y: py, Z: pz}, 0)
							} else {
								h.broadcastBlockChanges(dim, cache, updRes)
							}
							placed = true
						}
					}
				}
				if !placed {
					h.sendUseItemOnRollback(cache, x, y, z, face)
				}
				if placed {
					blockName := world.BlockName(state)
					if server.IsRailBlockState(state) && h.srv != nil {
						h.srv.UpdateAdjacentRails(dim, px, py, pz)
					}
					if world.IsBeehiveOrBeeNestBlock(state) && h.srv != nil {
						var hiveMeta string
						if h.session != nil && placeInvSlot >= 0 {
							hiveMeta = server.GetSlotItemMeta(h.session, placeInvSlot).CustomName
						}
						h.srv.OnBeehivePlaced(dim, px, py, pz, hiveMeta)
					}
					if h.srv != nil {
						h.srv.OnSculkBlockPlaced(dim, px, py, pz, state)
						h.srv.EmitPlayerBlockVibration(h.session, server.GameEventBlockPlace, dim, px, py, pz, blockName)
					}
					if blockName == "minecraft:fire" || blockName == "minecraft:soul_fire" {
						_, _ = h.srv.LightPortalAt(dim, px, py, pz)
					}
					if server.IsCampfireBlock(state) && h.srv != nil {
						h.srv.UpdateCampfireSignalFire(dim, px, py, pz)
					}
					if blockName == "minecraft:hay_block" && h.srv != nil {
						h.srv.UpdateCampfireSignalFire(dim, px, py+1, pz)
					}
					if server.IsSignBlock(state) && h.srv != nil && h.session != nil {
						h.srv.OnSignPlaced(h.session, px, py, pz, true)
					}
					if server.IsBannerBlock(state) && h.srv != nil && h.session != nil {
						h.srv.OnBannerPlaced(h.session, placeInvSlot, px, py, pz)
						h.srv.SendBannerBlockEntityPacket(h.session, px, py, pz)
					}
					if server.IsBeaconBlock(state) && h.srv != nil {
						h.srv.UpdateBeaconAtInDim(dim, px, py, pz, h.session)
					}
					if world.IsBellBlock(state) && h.srv != nil {
						h.srv.EnsureBellBlockEntityAt(dim, px, py, pz)
					}
					if server.IsConduitBlock(state) && h.srv != nil {
						h.srv.UpdateConduitAtInDim(dim, px, py, pz)
					}
					if server.IsCauldronBlock(state) && h.srv != nil {
						if compRes := h.srv.UpdateComparatorsAt(dim, px, py, pz); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
							h.broadcastBlockChanges(dim, cache, compRes)
						}
					}
					if server.IsBrewingStandBlock(state) && h.srv != nil {
						var customName string
						if h.session != nil && placeInvSlot >= 0 {
							customName = server.GetSlotItemMeta(h.session, placeInvSlot).CustomName
						}
						h.srv.OnBrewingStandPlacedInDim(dim, px, py, pz, customName)
					}
					if server.IsFurnaceBlock(state) && h.srv != nil && h.session != nil && placeInvSlot >= 0 {
						if customName := server.GetSlotItemMeta(h.session, placeInvSlot).CustomName; customName != "" {
							h.srv.SetFurnaceState(world.FurnaceBlockEntity{
								ID:         blockName,
								X:          px,
								Y:          py,
								Z:          pz,
								CustomName: customName,
							})
						}
					}
					if blockName == "minecraft:hopper" && h.srv != nil && h.session != nil && placeInvSlot >= 0 {
						if customName := server.GetSlotItemMeta(h.session, placeInvSlot).CustomName; customName != "" {
							h.srv.SetHopperCustomName(dim, px, py, pz, customName)
						}
					}
					if server.IsBarrelBlock(state) && h.srv != nil && h.session != nil && placeInvSlot >= 0 {
						if customName := server.GetSlotItemMeta(h.session, placeInvSlot).CustomName; customName != "" {
							h.srv.SetStorageCustomName(dim, px, py, pz, customName)
						}
					}
					if server.IsShulkerBoxItemOrBlock(blockName) && h.srv != nil {
						h.srv.OnShulkerBoxPlacedFromSlot(h.session, placeInvSlot, dim, px, py, pz)
					}
					if blockName == "minecraft:sniffer_egg" && h.srv != nil {
						h.srv.PlaceSnifferEgg(dim, px, py, pz)
					}
					if h.session != nil {
						h.srv.RecordItemUsed(h.session, blockName, 1)
						h.srv.TriggerPlantedSeed(h.session, blockName)
					}
					if h.session != nil && h.srv != nil {
						gm := h.session.Snapshot().GameMode
						if gm == server.GameModeSurvival || gm == server.GameModeAdventure {
							if updated, consumed := h.srv.ConsumeInventorySlotItem(h.session, placeInvSlot, 1); consumed {
								if hotbarIdx := placeInvSlot - hotbarInvStart; hotbarIdx >= 0 && hotbarIdx < len(h.hotbar) {
									if updated.IsEmpty() {
										h.hotbar[hotbarIdx] = -1
									} else {
										h.hotbar[hotbarIdx] = updated.ResolvedItemID()
									}
								}
							}
						}
					}
					if (server.IsWitherSkullBlockState(state) || server.IsWitherBaseBlockState(state)) && h.srv != nil {
						h.srv.TrySummonWitherAt(dim, px, py, pz, h.session)
					}
					if (blockName == "minecraft:carved_pumpkin" || blockName == "minecraft:jack_o_lantern") && h.srv != nil {
						h.srv.TrySummonIronGolemAt(dim, px, py, pz, h.session)
						h.srv.TrySummonSnowGolemAt(dim, px, py, pz, h.session)
					}
					h.log.Debug("block placed", "x", px, "y", py, "z", pz, "state", state)
				}
			}
		}
	}
	return h.sendBlockChangedAck(seq)
}

func (h *handler) isHoldingFlintAndSteel() bool {
	if h.session != nil {
		if held := h.session.HeldItem(); !held.IsEmpty() {
			return server.IsFlintAndSteelItem(held)
		}
	}
	flintID, ok := world.ItemNameToID("minecraft:flint_and_steel")
	if !ok {
		return false
	}
	if h.heldSlot >= 0 && int(h.heldSlot) < len(h.hotbar) {
		return h.hotbar[h.heldSlot] == flintID
	}
	return false
}

// heldBlockForHand returns the block state, inventory slot, and whether the item
// held in hand is a placeable block.
func (h *handler) heldBlockForHand(hand int32) (uint16, int, bool) {
	if h.session != nil {
		if hand == server.HandOffHand {
			held := h.session.InventorySlot(server.OffHandContainerSlot)
			if !held.IsEmpty() {
				if itemID := held.ResolvedItemID(); itemID >= 0 {
					st, ok := world.ItemToBlock(itemID)
					return st, server.OffHandContainerSlot, ok
				}
			}
			return 0, server.OffHandContainerSlot, false
		}
		if held := h.session.HeldItem(); !held.IsEmpty() {
			if itemID := held.ResolvedItemID(); itemID >= 0 {
				st, ok := world.ItemToBlock(itemID)
				return st, h.session.HeldInventorySlot(), ok
			}
		}
	}
	if hand == server.HandOffHand {
		return 0, server.OffHandContainerSlot, false
	}
	if h.heldSlot < 0 || int(h.heldSlot) >= len(h.hotbar) {
		return 0, -1, false
	}
	itemID := h.hotbar[h.heldSlot]
	if itemID < 0 {
		return 0, -1, false
	}
	st, ok := world.ItemToBlock(itemID)
	return st, hotbarInvStart + int(h.heldSlot), ok
}

// sendUseItemOnRollback sends authoritative PlayBlockUpdate packets for the
// clicked block and its face-adjacent target cell back to this client.
func (h *handler) sendUseItemOnRollback(cache *world.Cache, x, y, z int, face int32) {
	if cache == nil || h.conn == nil {
		return
	}
	sendPos := func(bx, by, bz int) {
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			return
		}
		w := protocol.NewWriter(12)
		w.Position(bx, by, bz)
		w.VarInt(int32(cache.GetBlock(bx, by, bz)))
		_ = h.conn.SendWriter(protocol.PlayBlockUpdate, w)
	}
	sendPos(x, y, z)
	if face >= 0 && int(face) < len(faceOffsets) {
		off := faceOffsets[face]
		sendPos(x+off[0], y+off[1], z+off[2])
	}
}

// heldBlock returns the block state for the currently held item, if it is a
// placeable block.
func (h *handler) heldBlock() (uint16, bool) {
	st, _, ok := h.heldBlockForHand(server.HandMain)
	return st, ok
}

func (h *handler) broadcastBlockUpdate(x, y, z int, state uint16, lightChunks []world.ChunkPos) {
	dim := world.DimensionOverworld
	if h.session != nil {
		dim = h.session.Dimension()
	}
	cache := h.srv.PlayerChunks(h.session)
	w := protocol.NewWriter(12)
	w.Position(x, y, z)
	w.VarInt(int32(state))
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	h.srv.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
	if cache != nil {
		for _, chunk := range lightChunks {
			if light, err := cache.LightUpdate(chunk.X, chunk.Z); err == nil {
				h.srv.BroadcastDimensionChunk(dim, chunk.X, chunk.Z, protocol.PlayLightUpdate, light)
			}
		}
	}
}

func (h *handler) broadcastBlockChanges(dim string, cache *world.Cache, res world.BlockUpdateResult) {
	broadcastServerBlockChanges(h.srv, dim, cache, res)
}

func broadcastServerBlockChanges(srv *server.Server, dim string, cache *world.Cache, res world.BlockUpdateResult) {
	if srv == nil {
		return
	}
	dim = world.NormalizeDimension(dim)
	for _, ch := range res.Changes {
		w := protocol.NewWriter(12)
		w.Position(ch.Pos.X, ch.Pos.Y, ch.Pos.Z)
		w.VarInt(int32(ch.NewState))
		cx := int32(ch.Pos.X >> 4)
		cz := int32(ch.Pos.Z >> 4)
		srv.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
	}
	if cache != nil {
		for _, chunk := range res.LightChanged {
			if light, err := cache.LightUpdate(chunk.X, chunk.Z); err == nil {
				srv.BroadcastDimensionChunk(dim, chunk.X, chunk.Z, protocol.PlayLightUpdate, light)
			}
		}
	}
}

// sendBlockChangedAck confirms a block-action sequence so the client does not
// roll back its predicted change.
func (h *handler) sendBlockChangedAck(sequence int32) error {
	w := protocol.NewWriter(4)
	w.VarInt(sequence)
	return h.conn.SendWriter(protocol.PlayBlockChangedAck, w)
}
