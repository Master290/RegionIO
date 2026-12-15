// Serverbound Play packet dispatcher, container/inventory/creative-slot
// handlers, hotbar/hand synchronization helpers, and chat handling.
package network

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// Protocol 775 ServerboundMovePlayerPacket movement flags bitmask
// (net.minecraft.network.protocol.game.ServerboundMovePlayerPacket).
const (
	MovePlayerFlagOnGround            byte = 0x01
	MovePlayerFlagHorizontalCollision byte = 0x02
)

// DecodeMovePlayerFlags decodes the protocol 775 movement packet flags byte
// into onGround (bit 0) and horizontalCollision (bit 1).
func DecodeMovePlayerFlags(flags byte) (onGround, horizontalCollision bool) {
	return flags&MovePlayerFlagOnGround != 0, flags&MovePlayerFlagHorizontalCollision != 0
}

func (h *handler) setHorizontalCollision(collided bool) {
	if h == nil {
		return
	}
	h.horizCollision.Store(collided)
	if h.session == nil {
		return
	}
	srv := h.srv
	if srv == nil && h.listener != nil {
		srv = h.listener.srv
	}
	if srv != nil {
		if collided {
			getServerNetState(srv).setHorizCollision(h.session, h, true)
		} else if st := peekServerNetState(srv); st != nil {
			st.setHorizCollision(h.session, h, false)
		}
	}
}

// PlayerHorizontalCollision reports the most recently received protocol 775
// horizontalCollision flag (bit 1) for session.
func PlayerHorizontalCollision(session *server.PlayerSession) bool {
	if session == nil {
		return false
	}
	for _, st := range snapshotAllServerNetStates() {
		if st.hasHorizCollision(session) {
			return true
		}
	}
	return false
}

// ClearPlayerHorizontalCollision clears any stored horizontalCollision state for session.
func ClearPlayerHorizontalCollision(session *server.PlayerSession) {
	if session == nil {
		return
	}
	for _, st := range snapshotAllServerNetStates() {
		st.clearHorizCollision(session)
	}
}

func (h *handler) horizontalCollision() bool {
	if h == nil {
		return false
	}
	return h.horizCollision.Load()
}

// blockStepSoundName maps a stepped-on block name to its Vanilla 26.1.2
// SoundEvent ID for multiplayer footstep broadcasts.
func blockStepSoundName(blockName string) string {
	short := strings.TrimPrefix(strings.ToLower(blockName), "minecraft:")
	switch {
	case short == "" || short == "air" || short == "cave_air" || short == "void_air" || short == "water" || short == "lava":
		return ""
	case strings.Contains(short, "wool") || strings.Contains(short, "carpet"):
		return "minecraft:block.wool.step"
	case strings.Contains(short, "snow") || strings.Contains(short, "powder_snow"):
		return "minecraft:block.snow.step"
	case strings.Contains(short, "sand") && !strings.Contains(short, "sandstone"):
		return "minecraft:block.sand.step"
	case strings.Contains(short, "gravel") || strings.Contains(short, "dirt") || strings.Contains(short, "farmland") || strings.Contains(short, "mud"):
		return "minecraft:block.gravel.step"
	case strings.Contains(short, "grass") || strings.Contains(short, "moss") || strings.Contains(short, "leaves") || strings.Contains(short, "azalea") || strings.Contains(short, "podzol") || strings.Contains(short, "mycelium"):
		return "minecraft:block.grass.step"
	case strings.Contains(short, "log") || strings.Contains(short, "planks") || strings.Contains(short, "wood") || strings.Contains(short, "slab") && strings.Contains(short, "oak") ||
		strings.Contains(short, "chest") || strings.Contains(short, "barrel") || strings.Contains(short, "bookshelf") || strings.Contains(short, "crafting_table") ||
		strings.Contains(short, "fence") || strings.Contains(short, "sign") || strings.Contains(short, "door") && !strings.Contains(short, "iron") && !strings.Contains(short, "copper"):
		return "minecraft:block.wood.step"
	case strings.Contains(short, "iron") || strings.Contains(short, "gold") || strings.Contains(short, "copper") || strings.Contains(short, "netherite") || strings.Contains(short, "anvil") || strings.Contains(short, "chain"):
		return "minecraft:block.metal.step"
	case strings.Contains(short, "glass") || strings.Contains(short, "ice") || strings.Contains(short, "sea_lantern") || strings.Contains(short, "glowstone"):
		return "minecraft:block.glass.step"
	case strings.Contains(short, "deepslate"):
		return "minecraft:block.deepslate.step"
	case strings.Contains(short, "amethyst"):
		return "minecraft:block.amethyst_block.step"
	case strings.Contains(short, "sculk"):
		return "minecraft:block.sculk.step"
	default:
		return "minecraft:block.stone.step"
	}
}

// maybeBroadcastPlayerStepSound mirrors Vanilla Entity.playStepSound for
// multiplayer observers: when a non-sneaking, non-spectator player walks on
// ground across ~1.6 blocks, broadcast the stepped block's step sound to nearby
// players in the same dimension (excluding self, who plays footsteps locally).
func (h *handler) maybeBroadcastPlayerStepSound(prev server.PlayerSnapshot, x, y, z float64, onGround bool) {
	if h == nil || h.srv == nil || h.session == nil || !onGround {
		return
	}
	if prev.GameMode == server.GameModeSpectator || h.session.IsSneaking() || h.session.IsDead() {
		return
	}
	dx := x - prev.X
	dz := z - prev.Z
	dist := math.Hypot(dx, dz)
	if dist < 1e-4 || dist > 16.0 {
		return
	}
	st := h.getReconfigState()
	st.mu.Lock()
	st.stepDist += dist
	shouldEmit := false
	if st.stepDist >= 1.6 {
		st.stepDist = math.Mod(st.stepDist, 1.6)
		shouldEmit = true
	}
	st.mu.Unlock()
	if !shouldEmit {
		return
	}
	dim := world.NormalizeDimension(h.session.Dimension())
	cache := h.srv.DimensionChunks(dim)
	if cache == nil {
		return
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y - 0.2))
	bz := int(math.Floor(z))
	below := cache.GetBlock(bx, by, bz)
	sound := blockStepSoundName(world.BlockName(below))
	if sound == "" {
		return
	}
	cx := int32(int64(bx) >> 4)
	cz := int32(int64(bz) >> 4)
	h.srv.BroadcastDimensionChunkExcept(
		dim, cx, cz,
		h.session.Profile.UUID,
		protocol.PlaySound,
		server.EncodeSoundPacket(sound, server.SoundSourcePlayers, x, y, z, 0.15, 1.0, 0),
	)
}

// handlePlay dispatches serverbound play packets. Most are tolerated for now;
// teleport and keep-alive are acknowledged/logged.
func (h *handler) handlePlay(pkt protocol.Packet) error {
	// While awaiting PlayConfigurationAcknowledged (0x10) after sending
	// PlayStartConfiguration (0x76), drop late in-flight Play packets so no
	// outbound Play responses are emitted after PlayStartConfiguration.
	if h.IsReconfigurationPending() && pkt.ID != protocol.PlayConfigurationAcknowledged {
		return nil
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
		onGround, horizontalCollision := DecodeMovePlayerFlags(flags)
		h.setHorizontalCollision(horizontalCollision)
		if err := h.onPlayerMove(x, y, z, yaw, pitch, onGround); err != nil {
			return err
		}
		h.maybeBroadcastPlayerStepSound(snapshot, x, y, z, onGround)
		return nil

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
		onGround, horizontalCollision := DecodeMovePlayerFlags(flags)
		h.setHorizontalCollision(horizontalCollision)
		snapshot := h.session.Snapshot()
		return h.onPlayerMove(snapshot.X, snapshot.Y, snapshot.Z, yaw, pitch, onGround)

	case protocol.PlayMoveStatusOnly:
		flags, err := pkt.Body().ReadByte()
		if err != nil {
			return err
		}
		onGround, horizontalCollision := DecodeMovePlayerFlags(flags)
		h.setHorizontalCollision(horizontalCollision)
		snapshot := h.session.Snapshot()
		return h.onPlayerMove(snapshot.X, snapshot.Y, snapshot.Z, snapshot.Yaw, snapshot.Pitch, onGround)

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
			hand, seq, yaw, pitch, err := server.DecodeUseItemPacket(pkt.Body())
			if err != nil {
				return err
			}
			if (hand != server.HandMain && hand != server.HandOffHand) ||
				math.IsNaN(float64(yaw)) || math.IsNaN(float64(pitch)) ||
				math.IsInf(float64(yaw), 0) || math.IsInf(float64(pitch), 0) {
				return errors.New("use_item: invalid packet fields")
			}
			_ = h.syncHeldHandSlot(hand)
			if h.srv.TryCollectDragonBreath(h.session) {
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
			}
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
			if h.srv.UseProjectileItem(h.session, hand) {
				h.syncHotbarFromSession()
				return h.sendBlockChangedAck(seq)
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
		r := pkt.Body()
		slot, err := r.Uint16()
		if err != nil {
			return err
		}
		if r.Remaining() != 0 {
			return errors.New("set_carried_item: trailing bytes")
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
		if err := h.checkHeavyOpRateLimit(heavyOpEditBook, time.Now()); err != nil {
			return err
		}
		if err := validateEditBookPayload(pkt.Data); err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandleEditBookPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlaySignUpdate:
		if err := h.checkHeavyOpRateLimit(heavyOpSignUpdate, time.Now()); err != nil {
			return err
		}
		if err := validateSignUpdatePayload(pkt.Data); err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			return h.srv.HandleSignUpdatePacket(h.session, pkt.Body())
		}
		return nil

	case protocol.PlayRenameItem:
		name, err := validateRenameItemPayload(pkt.Data)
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
		if err := validateSelectTradePayload(pkt.Data); err != nil {
			return err
		}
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
		if err := h.checkHeavyOpRateLimit(heavyOpPlaceRecipe, time.Now()); err != nil {
			return err
		}
		cid, displayID, useMax, err := validatePlaceRecipePayload(pkt.Data)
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
			return h.srv.HandleContainerSlotStateChangedPacket(h.session, pkt.Body())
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
		if err := validatePickItemFromBlockPayload(pkt.Data); err != nil {
			return err
		}
		if h.srv != nil && h.session != nil {
			if err := h.srv.HandlePickItemFromBlockPacket(h.session, pkt.Body()); err != nil {
				return err
			}
			h.heldSlot = h.session.SelectedSlot()
			h.syncHotbarFromSession()
		}
		return nil

	case protocol.PlayPickItemFromEntitySB:
		if err := validatePickItemFromEntityPayload(pkt.Data); err != nil {
			return err
		}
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
			hand, err := server.DecodeSwingSBPacket(pkt.Body())
			if err != nil {
				return err
			}
			if hand != server.HandMain && hand != server.HandOffHand {
				return errors.New("swing: invalid hand")
			}
			return h.srv.HandlePlayerSwingPacket(h.session, protocol.NewReader(server.EncodeSwingSBPacket(hand)))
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
		if h.srv != nil && h.srv.Config().OnlineMode {
			validator, err := server.NewVerifiedChatSessionValidator(h.conn.Profile.UUID, cs, time.Now())
			if err != nil {
				_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent(server.ChatValidationDisconnectKey(err))))
				return err
			}
			h.chatValidator = validator
		}
		if h.srv != nil && h.session != nil {
			h.srv.SetPlayerChatSession(h.session, &cs)
		}
		return nil

	case protocol.PlayChatAckSB:
		offset, err := server.DecodeChatAckPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.chatValidator != nil {
			if err := h.chatValidator.ApplyAck(offset); err != nil {
				_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent(server.ChatValidationDisconnectKey(err))))
				return err
			}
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
		if err := h.checkHeavyOpRateLimit(heavyOpChunkBatch, time.Now()); err != nil {
			return err
		}
		r := pkt.Body()
		desired, err := r.Float32()
		if err != nil {
			return err
		}
		if r.Remaining() != 0 {
			return errors.New("chunk_batch_received: trailing bytes")
		}
		if math.IsNaN(float64(desired)) || math.IsInf(float64(desired), 0) {
			return errors.New("chunk_batch_received: non-finite desired chunks per tick")
		}
		if h.streamer != nil {
			h.streamer.onChunkBatchReceived(desired)
		}
		return nil

	case protocol.PlaySetCommandBlockSB:
		return h.handleSetCommandBlock(pkt)

	case protocol.PlaySetCommandMinecartSB:
		return h.handleSetCommandMinecart(pkt)

	case protocol.PlaySetStructureBlockSB:
		return h.handleSetStructureBlock(pkt)

	case protocol.PlaySetJigsawBlockSB:
		return h.handleSetJigsawBlock(pkt)

	case protocol.PlayJigsawGenerateSB:
		return h.handleJigsawGenerate(pkt)

	case protocol.PlayConfigurationAcknowledged:
		return h.handleConfigurationAcknowledged()

	case protocol.PlayDebugSubscriptionRequestSB:
		return h.handleDebugSubscriptionRequest(pkt)

	case protocol.PlayCustomClickActionSB:
		return h.handleCustomClickAction(pkt)

	case protocol.PlaySetTestBlockSB:
		return h.handleSetTestBlock(pkt)

	case protocol.PlayTestInstanceBlockActionSB:
		return h.handleTestInstanceBlockAction(pkt)

	case protocol.PlayClientTickEnd,
		protocol.PlayPongSB,
		protocol.PlayCustomPayload:
		return nil

	default:
		h.log.Debug("play packet ignored", "id", pkt.ID)
		return nil
	}
}

func (h *handler) handleContainerClick(pkt protocol.Packet) error {
	if err := validateContainerClickPayload(pkt.Data); err != nil {
		return err
	}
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
	r := pkt.Body()
	cid, err := r.VarInt()
	if err != nil {
		return err
	}
	if cid < 0 {
		return fmt.Errorf("container_close: negative container id %d", cid)
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("container_close: %d trailing bytes", r.Remaining())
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
	if h.srv != nil && h.srv.Config().EnforceSecureChat {
		if chatMsg.Signature == nil {
			_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.unsigned_chat")))
			return errors.New("network: unsigned chat rejected by enforce-secure-chat")
		}
		if h.srv.Config().OnlineMode || h.chatValidator != nil {
			if h.chatValidator == nil {
				_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.missing_public_key")))
				return server.ErrMissingChatSession
			}
			if err := h.chatValidator.VerifyChatMessage(chatMsg, time.Now()); err != nil {
				_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent(server.ChatValidationDisconnectKey(err))))
				return err
			}
		}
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
		// Reject non-creative/dead players before decoding any creative item components.
		if h.session.Snapshot().GameMode != server.GameModeCreative || h.session.IsDead() {
			return nil
		}
		if err := validateCreativeSlotPayload(pkt.Data); err != nil {
			return err
		}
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

	if err := validateCreativeSlotPayload(pkt.Data); err != nil {
		return err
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

// RegisterCommandBlockDispatcher wires ExecuteCommandWithContext into srv so
// command blocks can execute the full command set (/tp, /give, /summon,
// /setblock, /fill, /execute, etc.) positioned at the command block center.
func RegisterCommandBlockDispatcher(srv *server.Server) {
	if srv == nil {
		return
	}
	srv.SetCustomCommandBlockDispatcher(func(dim string, x, y, z int, cmd string) (int, string, bool) {
		ctx := CommandContext{
			Sender:    nil,
			Dimension: world.NormalizeDimension(dim),
			X:         float64(x) + 0.5,
			Y:         float64(y) + 0.5,
			Z:         float64(z) + 0.5,
			Anchor:    "feet",
		}
		reply := ExecuteCommandWithContext(srv, ctx, cmd)
		parsed, parseErr := ParseCommandLine(cmd)
		if parseErr == nil {
			if parsed.Name == "gamerule" {
				srv.BindCommandBlockCaches()
			}
			if reply == "" {
				switch parsed.Name {
				case "say", "me", "tellraw", "msg", "tell", "w", "teammsg", "tm":
					return 1, "", true
				}
			}
		}
		succ, _ := evaluateReplySuccessAndResult(reply)
		return int(succ), reply, true
	})
}

// SetCommandBlockPacket represents a decoded ServerboundSetCommandBlockPacket (0x36).
type SetCommandBlockPacket struct {
	X, Y, Z     int
	Command     string
	Mode        string // world.CommandBlockModeSequence / Auto / Redstone
	TrackOutput bool
	Conditional bool
	Automatic   bool
}

// DecodeSetCommandBlockPacket decodes ServerboundSetCommandBlockPacket (0x36, protocol 775):
// BlockPos, String(command), VarInt(mode: 0=SEQUENCE, 1=AUTO, 2=REDSTONE), Byte(flags).
func DecodeSetCommandBlockPacket(r *protocol.Reader) (SetCommandBlockPacket, error) {
	x, y, z, err := r.Position()
	if err != nil {
		return SetCommandBlockPacket{}, err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return SetCommandBlockPacket{}, err
	}
	cmd, err := r.String()
	if err != nil {
		return SetCommandBlockPacket{}, err
	}
	if utf8.RuneCountInString(cmd) > maxCommandBlockCommandRunes {
		return SetCommandBlockPacket{}, fmt.Errorf("set_command_block: command exceeds %d runes", maxCommandBlockCommandRunes)
	}
	modeOrdinal, err := r.VarInt()
	if err != nil {
		return SetCommandBlockPacket{}, err
	}
	var mode string
	switch modeOrdinal {
	case 0:
		mode = world.CommandBlockModeSequence
	case 1:
		mode = world.CommandBlockModeAuto
	case 2:
		mode = world.CommandBlockModeRedstone
	default:
		return SetCommandBlockPacket{}, fmt.Errorf("set_command_block: invalid mode %d", modeOrdinal)
	}
	flags, err := r.ReadByte()
	if err != nil {
		return SetCommandBlockPacket{}, err
	}
	if r.Remaining() != 0 {
		return SetCommandBlockPacket{}, fmt.Errorf("set_command_block: %d trailing bytes", r.Remaining())
	}
	return SetCommandBlockPacket{
		X:           x,
		Y:           y,
		Z:           z,
		Command:     cmd,
		Mode:        mode,
		TrackOutput: flags&0x01 != 0,
		Conditional: flags&0x02 != 0,
		Automatic:   flags&0x04 != 0,
	}, nil
}

// SetCommandMinecartPacket represents a decoded ServerboundSetCommandMinecartPacket (0x37).
type SetCommandMinecartPacket struct {
	EntityID    int32
	Command     string
	TrackOutput bool
}

// DecodeSetCommandMinecartPacket decodes ServerboundSetCommandMinecartPacket (0x37, protocol 775):
// VarInt(entityID), String(command), Bool(trackOutput).
func DecodeSetCommandMinecartPacket(r *protocol.Reader) (SetCommandMinecartPacket, error) {
	entityID, err := r.VarInt()
	if err != nil {
		return SetCommandMinecartPacket{}, err
	}
	if entityID <= 0 {
		return SetCommandMinecartPacket{}, fmt.Errorf("set_command_minecart: invalid entity id %d", entityID)
	}
	cmd, err := r.String()
	if err != nil {
		return SetCommandMinecartPacket{}, err
	}
	if utf8.RuneCountInString(cmd) > maxCommandBlockCommandRunes {
		return SetCommandMinecartPacket{}, fmt.Errorf("set_command_minecart: command exceeds %d runes", maxCommandBlockCommandRunes)
	}
	trackOutput, err := r.Bool()
	if err != nil {
		return SetCommandMinecartPacket{}, err
	}
	if r.Remaining() != 0 {
		return SetCommandMinecartPacket{}, fmt.Errorf("set_command_minecart: %d trailing bytes", r.Remaining())
	}
	return SetCommandMinecartPacket{
		EntityID:    entityID,
		Command:     cmd,
		TrackOutput: trackOutput,
	}, nil
}

// SetStructureBlockPacket represents a decoded ServerboundSetStructureBlockPacket (0x3b).
type SetStructureBlockPacket struct {
	X, Y, Z int
	Action  string // "UPDATE_DATA", "SAVE_AREA", "LOAD_AREA", "SCAN_AREA"
	Data    world.StructureBlockEntityData
}

func clampIntRange(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// DecodeSetStructureBlockPacket decodes ServerboundSetStructureBlockPacket (0x3b, protocol 775):
// BlockPos, VarInt(updateType), VarInt(mode), String(name), 3xInt8(offset), 3xInt8(size),
// VarInt(mirror), VarInt(rotation), String(data), Float32(integrity), VarLong(seed), Byte(flags).
func DecodeSetStructureBlockPacket(r *protocol.Reader) (SetStructureBlockPacket, error) {
	x, y, z, err := r.Position()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return SetStructureBlockPacket{}, err
	}
	updateTypeOrd, err := r.VarInt()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	var action string
	switch updateTypeOrd {
	case 0:
		action = "UPDATE_DATA"
	case 1:
		action = "SAVE_AREA"
	case 2:
		action = "LOAD_AREA"
	case 3:
		action = "SCAN_AREA"
	default:
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: invalid update type %d", updateTypeOrd)
	}
	modeOrd, err := r.VarInt()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	var mode string
	switch modeOrd {
	case 0:
		mode = world.StructureModeSave
	case 1:
		mode = world.StructureModeLoad
	case 2:
		mode = world.StructureModeCorner
	case 3:
		mode = world.StructureModeData
	default:
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: invalid mode %d", modeOrd)
	}
	name, err := r.String()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	if utf8.RuneCountInString(name) > maxStructureBlockFieldRunes {
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: name exceeds %d runes", maxStructureBlockFieldRunes)
	}
	ox, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	oy, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	oz, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	sx, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	sy, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	sz, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	mirrorOrd, err := r.VarInt()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	var mirror string
	switch mirrorOrd {
	case 0:
		mirror = world.StructureMirrorNone
	case 1:
		mirror = world.StructureMirrorLeftRight
	case 2:
		mirror = world.StructureMirrorFrontBack
	default:
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: invalid mirror %d", mirrorOrd)
	}
	rotOrd, err := r.VarInt()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	var rotation string
	switch rotOrd {
	case 0:
		rotation = world.StructureRotationNone
	case 1:
		rotation = world.StructureRotationClockwise90
	case 2:
		rotation = world.StructureRotationClockwise180
	case 3:
		rotation = world.StructureRotationCounterClockwise90
	default:
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: invalid rotation %d", rotOrd)
	}
	metadata, err := r.String()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	if utf8.RuneCountInString(metadata) > maxStructureBlockFieldRunes {
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: metadata exceeds %d runes", maxStructureBlockFieldRunes)
	}
	integrity, err := r.Float32()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	if math.IsNaN(float64(integrity)) || math.IsInf(float64(integrity), 0) {
		return SetStructureBlockPacket{}, errors.New("set_structure_block: invalid integrity")
	}
	if integrity < 0 {
		integrity = 0
	} else if integrity > 1 {
		integrity = 1
	}
	seed, err := r.VarLong()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	flags, err := r.ReadByte()
	if err != nil {
		return SetStructureBlockPacket{}, err
	}
	if r.Remaining() != 0 {
		return SetStructureBlockPacket{}, fmt.Errorf("set_structure_block: %d trailing bytes", r.Remaining())
	}
	return SetStructureBlockPacket{
		X:      x,
		Y:      y,
		Z:      z,
		Action: action,
		Data: world.StructureBlockEntityData{
			X:               x,
			Y:               y,
			Z:               z,
			Name:            name,
			Metadata:        metadata,
			PosX:            clampIntRange(int(int8(ox)), -world.MaxStructureOffset, world.MaxStructureOffset),
			PosY:            clampIntRange(int(int8(oy)), -world.MaxStructureOffset, world.MaxStructureOffset),
			PosZ:            clampIntRange(int(int8(oz)), -world.MaxStructureOffset, world.MaxStructureOffset),
			SizeX:           clampIntRange(int(int8(sx)), 0, world.MaxStructureSize),
			SizeY:           clampIntRange(int(int8(sy)), 0, world.MaxStructureSize),
			SizeZ:           clampIntRange(int(int8(sz)), 0, world.MaxStructureSize),
			Mirror:          mirror,
			Rotation:        rotation,
			Mode:            mode,
			IgnoreEntities:  flags&0x01 != 0,
			ShowAir:         flags&0x02 != 0,
			ShowBoundingBox: flags&0x04 != 0,
			Strict:          flags&0x08 != 0,
			Integrity:       integrity,
			Seed:            seed,
		},
	}, nil
}

// DecodeSetJigsawBlockPacket decodes ServerboundSetJigsawBlockPacket (0x3a, protocol 775):
// BlockPos, String(name), String(target), String(pool), String(finalState), String(joint),
// VarInt(selectionPriority), VarInt(placementPriority).
func DecodeSetJigsawBlockPacket(r *protocol.Reader) (world.JigsawBlockEntityData, error) {
	x, y, z, err := r.Position()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	name, err := r.String()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if utf8.RuneCountInString(name) > maxJigsawIdentifierRunes {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: name exceeds %d runes", maxJigsawIdentifierRunes)
	}
	target, err := r.String()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if utf8.RuneCountInString(target) > maxJigsawIdentifierRunes {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: target exceeds %d runes", maxJigsawIdentifierRunes)
	}
	pool, err := r.String()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if utf8.RuneCountInString(pool) > maxJigsawIdentifierRunes {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: pool exceeds %d runes", maxJigsawIdentifierRunes)
	}
	finalState, err := r.String()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if utf8.RuneCountInString(finalState) > maxJigsawFinalStateRunes {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: final_state exceeds %d runes", maxJigsawFinalStateRunes)
	}
	joint, err := r.String()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if utf8.RuneCountInString(joint) > maxJigsawIdentifierRunes {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: joint exceeds %d runes", maxJigsawIdentifierRunes)
	}
	selectionPriority, err := r.VarInt()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	placementPriority, err := r.VarInt()
	if err != nil {
		return world.JigsawBlockEntityData{}, err
	}
	if r.Remaining() != 0 {
		return world.JigsawBlockEntityData{}, fmt.Errorf("set_jigsaw_block: %d trailing bytes", r.Remaining())
	}
	return world.JigsawBlockEntityData{
		X:                 x,
		Y:                 y,
		Z:                 z,
		Name:              name,
		Target:            target,
		Pool:              pool,
		FinalState:        finalState,
		Joint:             joint,
		SelectionPriority: int(selectionPriority),
		PlacementPriority: int(placementPriority),
	}, nil
}

// JigsawGeneratePacket represents a decoded ServerboundJigsawGeneratePacket (0x1b).
type JigsawGeneratePacket struct {
	X, Y, Z     int
	Levels      int32
	KeepJigsaws bool
}

// DecodeJigsawGeneratePacket decodes ServerboundJigsawGeneratePacket (0x1b, protocol 775):
// BlockPos, VarInt(levels), Bool(keepJigsaws).
func DecodeJigsawGeneratePacket(r *protocol.Reader) (JigsawGeneratePacket, error) {
	x, y, z, err := r.Position()
	if err != nil {
		return JigsawGeneratePacket{}, err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return JigsawGeneratePacket{}, err
	}
	levels, err := r.VarInt()
	if err != nil {
		return JigsawGeneratePacket{}, err
	}
	if levels < 0 {
		levels = 0
	} else if levels > 20 {
		levels = 20
	}
	keepJigsaws, err := r.Bool()
	if err != nil {
		return JigsawGeneratePacket{}, err
	}
	if r.Remaining() != 0 {
		return JigsawGeneratePacket{}, fmt.Errorf("jigsaw_generate: %d trailing bytes", r.Remaining())
	}
	return JigsawGeneratePacket{
		X:           x,
		Y:           y,
		Z:           z,
		Levels:      levels,
		KeepJigsaws: keepJigsaws,
	}, nil
}

func (h *handler) canEditGameMasterBlock() bool {
	if h == nil || h.srv == nil || h.session == nil {
		return false
	}
	return h.srv.HasAdminPermission(h.session) && h.session.Snapshot().GameMode == server.GameModeCreative
}

func (h *handler) handleSetCommandBlock(pkt protocol.Packet) error {
	if len(pkt.Data) > maxBlockEntityPacketBytes {
		return fmt.Errorf("%w: set_command_block %d > %d", ErrPlayPayloadTooLarge, len(pkt.Data), maxBlockEntityPacketBytes)
	}
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := DecodeSetCommandBlockPacket(pkt.Body())
	if err != nil {
		return err
	}
	RegisterCommandBlockDispatcher(h.srv)
	dim := world.NormalizeDimension(h.session.Dimension())
	_, _ = h.srv.UpdateCommandBlock(
		h.session, dim, req.X, req.Y, req.Z,
		req.Command, req.Mode, req.Conditional, req.TrackOutput, req.Automatic, "",
	)
	return nil
}

func (h *handler) handleSetCommandMinecart(pkt protocol.Packet) error {
	if len(pkt.Data) > maxBlockEntityPacketBytes {
		return fmt.Errorf("%w: set_command_minecart %d > %d", ErrPlayPayloadTooLarge, len(pkt.Data), maxBlockEntityPacketBytes)
	}
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := DecodeSetCommandMinecartPacket(pkt.Body())
	if err != nil {
		return err
	}
	RegisterCommandBlockDispatcher(h.srv)
	if entities := h.srv.Entities(); entities != nil {
		ent := entities.Get(req.EntityID)
		if ent == nil || ent.TypeName != server.EntityTypeCommandBlockMinecart {
			return nil
		}
		if strings.TrimSpace(req.Command) != "" && h.srv.SendCommandFeedback() {
			_ = h.srv.SendSystemChat(h.session, fmt.Sprintf("Command set: %s", req.Command))
		}
	}
	return nil
}

func (h *handler) handleSetStructureBlock(pkt protocol.Packet) error {
	if len(pkt.Data) > maxBlockEntityPacketBytes {
		return fmt.Errorf("%w: set_structure_block %d > %d", ErrPlayPayloadTooLarge, len(pkt.Data), maxBlockEntityPacketBytes)
	}
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := DecodeSetStructureBlockPacket(pkt.Body())
	if err != nil {
		return err
	}
	dim := world.NormalizeDimension(h.session.Dimension())
	req.Data.Author = h.session.Profile.Name
	_, _ = h.srv.UpdateStructureBlock(h.session, dim, req.X, req.Y, req.Z, req.Data, req.Action)
	return nil
}

func (h *handler) handleSetJigsawBlock(pkt protocol.Packet) error {
	if len(pkt.Data) > maxBlockEntityPacketBytes {
		return fmt.Errorf("%w: set_jigsaw_block %d > %d", ErrPlayPayloadTooLarge, len(pkt.Data), maxBlockEntityPacketBytes)
	}
	if !h.canEditGameMasterBlock() {
		return nil
	}
	data, err := DecodeSetJigsawBlockPacket(pkt.Body())
	if err != nil {
		return err
	}
	dim := world.NormalizeDimension(h.session.Dimension())
	_, _ = h.srv.UpdateJigsawBlock(h.session, dim, data.X, data.Y, data.Z, data)
	return nil
}

func (h *handler) handleJigsawGenerate(pkt protocol.Packet) error {
	if len(pkt.Data) > 32 {
		return fmt.Errorf("%w: jigsaw_generate %d > 32", ErrPlayPayloadTooLarge, len(pkt.Data))
	}
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := DecodeJigsawGeneratePacket(pkt.Body())
	if err != nil {
		return err
	}
	dim := world.NormalizeDimension(h.session.Dimension())
	if cache := h.srv.DimensionChunks(dim); cache != nil && world.IsJigsawBlock(cache.GetBlock(req.X, req.Y, req.Z)) {
		_, _ = cache.JigsawBlockEntityAt(req.X, req.Y, req.Z)
	}
	return nil
}

// RegisterCustomClickActionCommandRunner wires ExecuteCommand into srv so
// authorized dialog click-action command callbacks execute the full command set.
func RegisterCustomClickActionCommandRunner(srv *server.Server) {
	if srv == nil {
		return
	}
	srv.SetCustomClickActionCommandRunner(func(session *server.PlayerSession, cmd string) string {
		return ExecuteCommand(srv, session, cmd)
	})
}

func (h *handler) handleCustomClickAction(pkt protocol.Packet) error {
	req, err := server.DecodeCustomClickActionPacket(pkt.Body())
	if err != nil {
		return err
	}
	if h.srv == nil || h.session == nil {
		return nil
	}
	RegisterCustomClickActionCommandRunner(h.srv)
	return h.srv.HandleCustomClickAction(h.session, req)
}

func (h *handler) handleSetTestBlock(pkt protocol.Packet) error {
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := server.DecodeSetTestBlockPacket(pkt.Body())
	if err != nil {
		return err
	}
	dim := world.NormalizeDimension(h.session.Dimension())
	_, _ = h.srv.UpdateTestBlock(h.session, dim, req.X, req.Y, req.Z, req.Mode, req.Message)
	return nil
}

func (h *handler) handleTestInstanceBlockAction(pkt protocol.Packet) error {
	if !h.canEditGameMasterBlock() {
		return nil
	}
	req, err := server.DecodeTestInstanceBlockActionPacket(pkt.Body())
	if err != nil {
		return err
	}
	return h.srv.HandleTestInstanceBlockAction(h.session, req)
}

func (h *handler) handleDebugSubscriptionRequest(pkt protocol.Packet) error {
	ids, err := server.DecodeDebugSubscriptionRequestPacket(pkt.Body())
	if err != nil {
		return err
	}
	if h.srv == nil || h.session == nil {
		return nil
	}
	return h.srv.HandleDebugSubscriptionRequest(h.session, ids)
}
