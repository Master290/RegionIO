// Serverbound Play packet dispatcher, container/inventory/creative-slot
// handlers, hotbar/hand synchronization helpers, and chat handling.
package network

import (
	"errors"
	"math"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// handlePlay dispatches serverbound play packets. Most are tolerated for now;
// teleport and keep-alive are acknowledged/logged.
func (h *handler) handlePlay(pkt protocol.Packet) error {
	if err := h.checkPacketRateLimit(time.Now()); err != nil {
		return err
	}
	switch pkt.ID {
	case protocol.PlayAcceptTeleport:
		id, err := pkt.Body().VarInt()
		if err != nil {
			return err
		}
		if h.session != nil {
			h.session.AcknowledgeTeleport(id)
		}
		h.log.Debug("teleport confirmed", "id", id)
		return nil

	case protocol.PlayKeepAliveServer:
		return h.handleKeepAlive(pkt)

	case protocol.PlayPlayerLoaded:
		h.log.Info("player loaded into world", "name", h.conn.Profile.Name)
		return nil

	case protocol.PlayMovePos, protocol.PlayMovePosRot:
		r := pkt.Body()
		x, err := r.Float64()
		if err != nil {
			return err
		}
		y, err := r.Float64() // feet Y
		if err != nil {
			return err
		}
		z, err := r.Float64()
		if err != nil {
			return err
		}
		snapshot := h.session.Snapshot()
		yaw, pitch := snapshot.Yaw, snapshot.Pitch
		if pkt.ID == protocol.PlayMovePosRot {
			yaw, err = r.Float32()
			if err != nil {
				return err
			}
			pitch, err = r.Float32()
			if err != nil {
				return err
			}
		}
		flags, err := r.ReadByte()
		if err != nil {
			return err
		}
		return h.onPlayerMove(x, y, z, yaw, pitch, flags&1 != 0)

	case protocol.PlayMoveRot:
		r := pkt.Body()
		yaw, err := r.Float32()
		if err != nil {
			return err
		}
		pitch, err := r.Float32()
		if err != nil {
			return err
		}
		flags, err := r.ReadByte()
		if err != nil {
			return err
		}
		snapshot := h.session.Snapshot()
		return h.onPlayerMove(snapshot.X, snapshot.Y, snapshot.Z, yaw, pitch, flags&1 != 0)

	case protocol.PlayMoveStatusOnly:
		flags, err := pkt.Body().ReadByte()
		if err != nil {
			return err
		}
		snapshot := h.session.Snapshot()
		return h.onPlayerMove(snapshot.X, snapshot.Y, snapshot.Z, snapshot.Yaw, snapshot.Pitch, flags&1 != 0)

	case protocol.PlayPlayerAction:
		return h.handlePlayerAction(pkt)

	case protocol.PlayClientCommand:
		return h.handleClientCommand(pkt)

	case protocol.PlayChatMessage:
		return h.handleChat(pkt)

	case protocol.PlayChatCommand, protocol.PlayChatCommandSigned:
		return h.handleChatCommand(pkt)

	case protocol.PlayUseItemOn:
		return h.handleUseItemOn(pkt)

	case server.PlayAttackSB:
		if h.srv != nil {
			_ = h.srv.HandlePlayerAttackPacket(h.session, pkt.Body())
			h.syncHotbarFromSession()
		}
		return nil

	case server.PlayInteractSB:
		if h.srv != nil {
			if err := h.srv.HandlePlayerInteractPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case server.PlayUseItemSB:
		if h.srv != nil && h.session != nil {
			_ = h.srv.TryCollectDragonBreath(h.session)
			if hand, seq, yaw, pitch, err := server.DecodeUseItemPacket(pkt.Body()); err == nil {
				if (hand != server.HandMain && hand != server.HandOffHand) ||
					math.IsNaN(float64(yaw)) || math.IsNaN(float64(pitch)) ||
					math.IsInf(float64(yaw), 0) || math.IsInf(float64(pitch), 0) {
					return errors.New("use_item: invalid packet fields")
				}
				_ = h.syncHeldHandSlot(hand)
				if _, handled := h.srv.UseEmptyBucketInAir(h.session, hand); handled {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if _, handled := h.srv.UseBundleInAir(h.session, hand); handled {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if h.srv.OpenPlayerWrittenBook(h.session, hand) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if _, started := h.srv.StartUsingSpyglass(h.session, hand); started {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if h.srv.UsePlayerGoatHorn(h.session, hand) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if h.srv.UseBeverageOrThrownPotion(h.session, hand) || h.srv.UseExperienceBottle(h.session, hand, nil) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if _, placed := h.srv.UseBoatItemInAir(h.session, hand); placed {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if _, boosted := h.srv.UseFireworkRocketInAir(h.session, hand); boosted {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				if h.srv.UseEquippableArmorOrElytra(h.session, hand) {
					h.syncHotbarFromSession()
					return h.sendBlockChangedAck(seq)
				}
				_ = h.srv.UseProjectileItem(h.session, hand)
			}
			if err := h.srv.HandleUseItemPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case server.PlayPlayerCommandSB:
		if h.srv != nil {
			if _, action, jumpBoost, decErr := server.DecodePlayerCommandPacket(pkt.Body()); decErr == nil && h.session != nil {
				switch action {
				case 3: // START_RIDING_JUMP
					if jumpBoost >= 1 && jumpBoost <= 100 {
						if mountID := h.srv.PlayerMountedEquine(h.session); mountID > 0 && h.srv.EquineRider(mountID) == h.session.EntityID {
							_, _, _, _ = h.srv.ExecuteEquineJump(mountID, jumpBoost)
						} else if camelID := h.srv.PlayerMountedCamel(h.session); camelID > 0 && h.srv.CamelDriver(camelID) == h.session.EntityID {
							_, _, _, _ = h.srv.ExecuteCamelDash(camelID, int(jumpBoost))
						}
					}
				case 5: // OPEN_INVENTORY (also legacy test action for camel dash when jumpBoost > 0)
					if mountID := h.srv.PlayerMountedEquine(h.session); mountID > 0 && h.srv.EquineRider(mountID) == h.session.EntityID {
						if jumpBoost >= 1 && jumpBoost <= 100 {
							_, _, _, _ = h.srv.ExecuteEquineJump(mountID, jumpBoost)
						} else if h.srv.IsMobTamed(mountID) {
							_, _ = h.srv.OpenEquineInventory(h.session, mountID)
						}
					} else if camelID := h.srv.PlayerMountedCamel(h.session); camelID > 0 && h.srv.CamelDriver(camelID) == h.session.EntityID && jumpBoost > 0 {
						_, _, _, _ = h.srv.ExecuteCamelDash(camelID, int(jumpBoost))
					} else if vid := h.srv.PlayerMountedVehicle(h.session); vid > 0 {
						if st, ok := h.srv.VehicleStateByID(vid); ok && server.IsChestBoatEntity(st.TypeName) {
							_, _ = h.srv.OpenVehicleContainer(h.session, vid)
						}
					}
				}
			}
			_ = h.srv.HandlePlayerCommandPacket(h.session, pkt.Body())
			if h.session != nil && !h.srv.IsPlayerSleeping(h.session) {
				h.srv.ClearPlayerBedOccupancy(h.session)
			}
		}
		return nil

	case protocol.PlaySetCarriedItem:
		slot, err := pkt.Body().Uint16()
		if err != nil {
			return err
		}
		if slot < world.HotbarSlotCount {
			h.heldSlot = int32(slot)
			if h.session != nil {
				h.session.SetSelectedSlot(int32(slot))
				h.session.SetBlockingWithShield(false)
				if h.srv != nil {
					h.srv.CancelEating(h.session)
					h.srv.StopUsingSpyglass(h.session)
					h.srv.DespawnPlayerFishingBobber(h.session)
				}
				h.session.ResetAttackCooldown()
			}
		}
		return nil

	case protocol.PlaySetCreativeSlot:
		return h.handleCreativeSlot(pkt)

	case protocol.PlayContainerClick:
		return h.handleContainerClick(pkt)

	case protocol.PlayContainerCloseSB:
		return h.handleContainerClose(pkt)

	case protocol.PlayContainerButtonClick:
		cid, btn, err := server.DecodeContainerButtonClickPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if handled, err := h.srv.HandleLecternButtonClick(h.session, cid, btn); handled {
				h.syncHotbarFromSession()
				return err
			}
			if handled, err := h.srv.HandleLoomButtonClick(h.session, cid, btn); handled {
				h.syncHotbarFromSession()
				return err
			}
			if handled, err := h.srv.HandleStonecutterButtonClick(h.session, cid, btn); handled {
				h.syncHotbarFromSession()
				return err
			}
			prevSeed := h.session.EnchantmentSeed()
			if err := h.srv.HandleContainerButtonClick(h.session, cid, btn); err != nil {
				return err
			}
			if h.session.EnchantmentSeed() != prevSeed {
				h.srv.AwardCustomStat(h.session, server.StatEnchantItem, 1)
			}
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlayEditBook:
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandleEditBookPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlaySignUpdate:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleSignUpdatePacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayRenameItem:
		name, err := server.DecodeRenameItemPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandleRenameItem(h.session, name); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlaySelectTrade:
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandleSelectTradePacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case server.PlaySetBeaconSB:
		prim, sec, err := server.DecodeSetBeaconPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandleSetBeaconPacket(h.session, prim, sec); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case server.PlaySeenAdvancementsSB:
		action, tab, err := server.DecodeSeenAdvancementsPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			return h.srv.HandleSeenAdvancements(h.session, action, tab)
		}
		return nil

	case protocol.PlayPlaceRecipe:
		cid, displayID, useMax, err := server.DecodePlaceRecipePacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandlePlaceRecipe(h.session, cid, displayID, useMax); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlayRecipeBookChangeSettings:
		bookType, isOpen, isFiltering, err := server.DecodeRecipeBookChangeSettingsPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			return h.srv.HandleRecipeBookChangeSettings(h.session, bookType, isOpen, isFiltering)
		}
		return nil

	case protocol.PlayRecipeBookSeenRecipe:
		displayID, err := server.DecodeRecipeBookSeenRecipePacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			return h.srv.HandleRecipeBookSeenRecipe(h.session, displayID)
		}
		return nil

	case protocol.PlayContainerSlotStateChanged:
		if h.srv != nil && h.session != nil {
			r := pkt.Body()
			slotID, err := r.VarInt()
			if err != nil {
				return err
			}
			containerID, err := r.VarInt()
			if err != nil {
				return err
			}
			newState, err := r.Bool()
			if err != nil {
				return err
			}
			if open := h.session.OpenContainer(); open != nil && open.MenuType == server.CrafterMenuType && open.ContainerID == containerID {
				dim := h.session.Dimension()
				if dim == "" {
					dim = world.DimensionOverworld
				}
				if h.srv.SetCrafterSlotDisabled(dim, open.BlockX, open.BlockY, open.BlockZ, int(slotID), !newState) {
					h.srv.SyncCrafterViewers(h.session, open.BlockX, open.BlockY, open.BlockZ)
				}
			}
		}
		return nil

	case protocol.PlayChangeDifficultySB:
		if h.srv != nil {
			return h.srv.HandleChangeDifficultyPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayLockDifficultySB:
		if h.srv != nil {
			return h.srv.HandleLockDifficultyPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayPlayerInputSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandlePlayerInputPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayMoveVehicleSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleMoveVehiclePacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayPaddleBoatSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandlePaddleBoatPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayPickItemFromBlockSB:
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandlePickItemFromBlockPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.heldSlot = h.session.SelectedSlot()
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlayPickItemFromEntitySB:
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandlePickItemFromEntityPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.heldSlot = h.session.SelectedSlot()
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlayPlayerAbilitiesSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandlePlayerAbilitiesPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlaySpectateEntitySB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleSpectateEntityPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayTeleportToEntitySB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleTeleportToEntityPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayCommandSuggestionSB:
		return h.handleCommandSuggestion(pkt)

	case protocol.PlayPingRequestSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandlePingRequestPacket(h.session, pkt.Body())
		}
		payload, err := server.DecodePingRequestSBPacket(pkt.Body())
		if err != nil {
			return err
		}
		return h.conn.Send(protocol.PlayPongResponse, server.EncodePongResponsePacket(payload))

	case protocol.PlaySwingSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandlePlayerSwingPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayChangeGameModeSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleChangeGameModePacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlaySetGameRuleSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleSetGameRulePacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayClientInformation:
		return h.handleClientInformation(pkt)

	case protocol.PlayBlockEntityTagQuerySB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleBlockEntityTagQueryPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayEntityTagQuerySB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleEntityTagQueryPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayBundleItemSelectedSB:
		if h.srv != nil && h.session != nil {
			return h.srv.HandleBundleItemSelectedPacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayChatSessionUpdateSB:
		cs, err := server.DecodeChatSessionUpdatePacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			h.srv.SetPlayerChatSession(h.session, &cs)
		}
		return nil

	case protocol.PlayChatAckSB:
		if _, err := server.DecodeChatAckPacket(pkt.Body()); err != nil {
			return err
		}
		return nil

	case protocol.PlayCookieResponseSB:
		key, payload, err := server.DecodeCookieResponsePacket(pkt.Body())
		if err != nil {
			return err
		}
		h.setCookie(key, payload)
		return nil

	case protocol.PlayResourcePackSB:
		id, action, err := server.DecodeResourcePackResponsePacket(pkt.Body())
		if err != nil {
			return err
		}
		h.lastPackID = id
		h.lastPackAction = action
		h.hasPackStatus = true
		if h.srv != nil && h.srv.HandlePlayerResourcePackResponse(h.session, id, action) {
			return errors.New("network: required resource pack declined or failed")
		}
		return nil

	case protocol.PlayChunkBatchReceivedSB:
		desired, err := pkt.Body().Float32()
		if err != nil {
			return err
		}
		if h.streamer != nil {
			h.streamer.onChunkBatchReceived(desired)
		}
		return nil

	case protocol.PlayClientTickEnd,
		protocol.PlayPongSB,
		protocol.PlayConfigurationAcknowledged,
		protocol.PlayCustomPayload, protocol.PlayDebugSubscriptionRequestSB,
		protocol.PlayCustomClickActionSB,
		protocol.PlayJigsawGenerateSB,
		protocol.PlaySetCommandBlockSB, protocol.PlaySetCommandMinecartSB,
		protocol.PlaySetJigsawBlockSB, protocol.PlaySetStructureBlockSB,
		protocol.PlaySetTestBlockSB, protocol.PlayTestInstanceBlockActionSB:
		return nil

	default:
		h.log.Debug("play packet ignored", "id", pkt.ID)
		return nil
	}
}

func (h *handler) handleContainerClick(pkt protocol.Packet) error {
	click, err := server.DecodeContainerClickPacket(pkt.Body())
	if err != nil {
		return err
	}
	if h.srv != nil && h.session != nil {
		if err := h.srv.HandleContainerClickPacket(h.session, click); err != nil {
			return err
		}
		h.syncHotbarFromSession()
	}
	return nil
}

func (h *handler) handleContainerClose(pkt protocol.Packet) error {
	cid, err := pkt.Body().VarInt()
	if err != nil {
		return err
	}
	if h.srv != nil && h.session != nil {
		h.srv.CloseLecternIfOpen(h.session)
		if open := h.session.OpenContainer(); open != nil && open.MenuType == server.MenuTypeCartographyTable {
			bx, by, bz := open.BlockX, open.BlockY, open.BlockZ
			if err := h.srv.CloseCartographyContainer(h.session, cid, false); err != nil {
				return err
			}
			h.srv.EmitPlayerBlockVibration(h.session, server.GameEventContainerClose, h.session.Dimension(), bx, by, bz, "")
		} else if open != nil && open.MenuType == server.MenuTypeLoom {
			bx, by, bz := open.BlockX, open.BlockY, open.BlockZ
			if err := h.srv.CloseLoomContainer(h.session, cid, false); err != nil {
				return err
			}
			h.srv.EmitPlayerBlockVibration(h.session, server.GameEventContainerClose, h.session.Dimension(), bx, by, bz, "")
		} else if open != nil && open.MenuType == server.MenuTypeStonecutter {
			bx, by, bz := open.BlockX, open.BlockY, open.BlockZ
			if err := h.srv.CloseStonecutterContainer(h.session, cid, false); err != nil {
				return err
			}
			h.srv.EmitPlayerBlockVibration(h.session, server.GameEventContainerClose, h.session.Dimension(), bx, by, bz, "")
		} else if open != nil && open.MenuType == server.MenuTypeSmithing {
			bx, by, bz := open.BlockX, open.BlockY, open.BlockZ
			if err := h.srv.CloseSmithingContainer(h.session, cid, false); err != nil {
				return err
			}
			h.srv.EmitPlayerBlockVibration(h.session, server.GameEventContainerClose, h.session.Dimension(), bx, by, bz, "")
		} else if err := h.srv.CloseMerchantContainer(h.session, cid, false); err != nil {
			return err
		}
		h.syncHotbarFromSession()
	}
	return nil
}

func (h *handler) syncHotbarFromSession() {
	if h.session == nil {
		return
	}
	inv := h.session.Inventory()
	for i := 0; i < world.HotbarSlotCount; i++ {
		st := inv[world.HotbarContainerOffset+i]
		if st.IsEmpty() {
			h.hotbar[i] = -1
		} else {
			h.hotbar[i] = st.ResolvedItemID()
		}
	}
}

// syncHeldHandSlot resolves the player inventory slot index for hand (main
// hand or off-hand) and mirrors a locally tracked creative hotbar item into
// the session slot when the main-hand session slot is empty.
func (h *handler) syncHeldHandSlot(hand int32) int {
	if h.session == nil {
		return -1
	}
	invSlot := h.session.HeldInventorySlot()
	if hand == server.HandOffHand {
		invSlot = server.OffHandContainerSlot
	}
	if invSlot >= 0 && h.session.InventorySlot(invSlot).IsEmpty() && hand == server.HandMain &&
		h.heldSlot >= 0 && int(h.heldSlot) < len(h.hotbar) && h.hotbar[h.heldSlot] > 0 {
		h.session.SetInventorySlot(invSlot, world.NewItemStack(h.hotbar[h.heldSlot], 1))
	}
	return invSlot
}

// syncInventorySlot sends the session's current item stack for slot back to
// this client when slot is a valid player inventory slot.
func (h *handler) syncInventorySlot(slot int) {
	if h.session == nil || h.conn == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	_ = h.sendContainerSetSlot(slot, h.session.InventorySlot(slot))
}

// handleChat reads a ServerboundChatPacket (0x09) and broadcasts it via the
// server's formatted chat system. When enforce-secure-chat is enabled, unsigned
// messages disconnect the client with multiplayer.disconnect.unsigned_chat.
func (h *handler) handleChat(pkt protocol.Packet) error {
	if err := h.checkChatRateLimit(time.Now()); err != nil {
		return err
	}
	chatMsg, err := server.DecodeServerboundChatPacket(pkt.Body())
	if err != nil {
		return err
	}
	if h.srv != nil && h.srv.Config().EnforceSecureChat && chatMsg.Signature == nil {
		_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.unsigned_chat")))
		return errors.New("network: unsigned chat rejected by enforce-secure-chat")
	}
	msg := chatMsg.Message
	line := "<" + h.conn.Profile.Name + "> " + msg
	h.log.Info("chat", "msg", line)
	if h.srv != nil && h.session != nil {
		h.srv.BroadcastPlayerChat(h.session, msg)
		return nil
	}
	return h.broadcastSystemChat(line)
}

func (h *handler) broadcastSystemChat(text string) error {
	w := protocol.NewWriter(len(text) + 8)
	w.Raw(nbt.Marshal(nbt.String(text)))
	w.Bool(false)
	h.srv.Broadcast(protocol.PlaySystemChat, w.Bytes())
	return nil
}

// hotbarInvStart is the inventory slot index of hotbar slot 0.
const hotbarInvStart = world.HotbarContainerOffset

// handleCreativeSlot records the item a creative player placed into a slot so we
// know what block to place and keeps the player's container synchronized.
// Matches vanilla 26.1.2 ServerGamePacketListenerImpl.handleSetCreativeModeSlot.
func (h *handler) handleCreativeSlot(pkt protocol.Packet) error {
	if h.srv != nil && h.session != nil {
		slot, stack, accepted, err := h.srv.ApplyCreativeModeSlot(h.session, pkt.Body())
		if err != nil {
			return err
		}
		if accepted && slot >= 1 && slot < world.PlayerInventorySlots {
			if hotbarIdx := slot - hotbarInvStart; hotbarIdx >= 0 && hotbarIdx < len(h.hotbar) {
				if stack.IsEmpty() {
					h.hotbar[hotbarIdx] = -1
				} else {
					h.hotbar[hotbarIdx] = stack.ResolvedItemID()
				}
			}
			if h.conn != nil {
				if slotPkt := server.EncodePlayerSlotSetPacket(h.session, slot); len(slotPkt) > 0 {
					return h.conn.Send(protocol.PlayContainerSetSlot, slotPkt)
				}
			}
		}
		return nil
	}

	r := pkt.Body()
	slotRaw, err := r.Uint16()
	if err != nil {
		return err
	}
	count, err := r.VarInt()
	if err != nil {
		return err
	}
	var stack world.ItemStack
	if count > 0 {
		itemID, err := r.VarInt()
		if err != nil {
			return err
		}
		stack = world.NewItemStack(itemID, count)
	}

	slot := int(int16(slotRaw))
	if hotbarIdx := slot - hotbarInvStart; hotbarIdx >= 0 && hotbarIdx < len(h.hotbar) {
		if stack.IsEmpty() {
			h.hotbar[hotbarIdx] = -1
		} else {
			h.hotbar[hotbarIdx] = stack.ResolvedItemID()
		}
	}
	if slot >= 1 && slot < world.PlayerInventorySlots && h.conn != nil {
		return h.sendContainerSetSlot(slot, stack)
	}
	return nil
}
