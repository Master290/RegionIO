package network

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// Play-phase packet validation and heavy-operation rate-limit bounds matching
// Vanilla MC 26.1.2 (protocol 775) while preventing OOM, amplification, and CPU floods.
const (
	maxCreativeSlotPacketBytes    = 64 * 1024  // 64 KiB cap on creative slot item + components
	maxCreativeComponentCount     = 64         // max added or removed data components per creative item
	maxCreativeEnchantments       = 64         // max enchantments per creative item
	maxCreativeBundleItems        = 64         // max items inside a bundle component
	maxCreativeComponentNBTBytes  = 32 * 1024  // 32 KiB NBT quota for creative component chat/NBT tags
	maxContainerClickPacketBytes  = 32 * 1024  // 32 KiB cap on serverbound container_click
	maxContainerClickChangedSlots = 128        // vanilla ServerboundContainerClickPacket changedSlots cap
	maxContainerClickPatchEntries = 256        // max hashed patch added/removed entries per HashedStack
	maxContainerClickMode         = 6          // vanilla ClickType 0..6
	maxContainerClickSlotIndex    = 255        // largest vanilla container + inventory slot index
	maxEditBookPacketBytes        = 512 * 1024 // covers 100 pages * 1024 runes UTF-8 + title
	maxSignUpdatePacketBytes      = 8 * 1024   // covers 4 lines * 384 runes UTF-8 + pos
	maxRenameItemPacketBytes      = 1024       // vanilla anvil rename max is 50 chars
	maxSelectTradeIndex           = 4096       // upper bound on villager trade offer index
	maxBlockEntityPacketBytes     = 64 * 1024  // command/structure/jigsaw block edit packets
	maxCommandBlockCommandRunes   = 32500      // vanilla command block max command length
	maxStructureBlockFieldRunes   = 512        // structure block name / metadata bound
	maxJigsawIdentifierRunes      = 512        // jigsaw block name / target / pool / joint bound
	maxJigsawFinalStateRunes      = 1024       // jigsaw block final_state string bound
	maxWorldBlockCoordXZ          = 30_000_000 // vanilla world horizontal boundary
	minWorldBlockCoordY           = -2048      // generous vertical block bound
	maxWorldBlockCoordY           = 2048

	heavyOpCommandSuggestionPerSec = 20
	heavyOpPlaceRecipePerSec       = 20
	heavyOpEditBookPerSec          = 5
	heavyOpSignUpdatePerSec        = 10
	heavyOpChunkBatchPerSec        = 100
)

var (
	// ErrPlayPayloadTooLarge is returned when a serverbound Play packet exceeds its
	// per-packet payload safety limit (tighter than the 2 MiB general Play frame cap).
	ErrPlayPayloadTooLarge = errors.New("network: play packet payload exceeds limit")
)

type heavyOpKind uint8

const (
	heavyOpCommandSuggestion heavyOpKind = iota
	heavyOpPlaceRecipe
	heavyOpEditBook
	heavyOpSignUpdate
	heavyOpChunkBatch
	heavyOpCount
)

type heavyOpBucket struct {
	windowStart time.Time
	count       int
}

func heavyOpLimit(kind heavyOpKind) int {
	switch kind {
	case heavyOpCommandSuggestion:
		return heavyOpCommandSuggestionPerSec
	case heavyOpPlaceRecipe:
		return heavyOpPlaceRecipePerSec
	case heavyOpEditBook:
		return heavyOpEditBookPerSec
	case heavyOpSignUpdate:
		return heavyOpSignUpdatePerSec
	case heavyOpChunkBatch:
		return heavyOpChunkBatchPerSec
	default:
		return 0
	}
}

func (h *handler) checkHeavyOpRateLimit(kind heavyOpKind, now time.Time) error {
	if h == nil || h.rateLimitDisabled() || kind >= heavyOpCount {
		return nil
	}
	limit := heavyOpLimit(kind)
	if limit <= 0 {
		return nil
	}
	b := &h.heavyOps[kind]
	if b.windowStart.IsZero() || now.Sub(b.windowStart) >= time.Second {
		b.windowStart = now
		b.count = 0
	}
	b.count++
	if b.count > limit {
		h.sendRateLimitDisconnect(protocol.StatePlay)
		return ErrPacketRateLimitExceeded
	}
	return nil
}

func isValidCreativeItemID(itemID int32) bool {
	if itemID <= 0 {
		return false
	}
	name := world.ItemIDToName(itemID)
	if name == "" || name == "minecraft:air" || strings.HasPrefix(name, "minecraft:item_") {
		return false
	}
	resolved, ok := world.ItemNameToID(name)
	return ok && resolved == itemID
}

func validateBlockPosBounds(x, y, z int) error {
	if x < -maxWorldBlockCoordXZ || x > maxWorldBlockCoordXZ ||
		z < -maxWorldBlockCoordXZ || z > maxWorldBlockCoordXZ ||
		y < minWorldBlockCoordY || y > maxWorldBlockCoordY {
		return fmt.Errorf("network: block position (%d,%d,%d) outside world bounds", x, y, z)
	}
	return nil
}

// validateCreativeSlotPayload performs strict wire validation on
// ServerboundSetCreativeModeSlotPacket (0x37) before handing it to
// server.ApplyCreativeModeSlot so untrusted creative payloads cannot trigger
// unbounded component/NBT decoding, invalid item IDs, or oversized stacks.
func validateCreativeSlotPayload(data []byte) error {
	if len(data) > maxCreativeSlotPacketBytes {
		return fmt.Errorf("%w: creative_slot %d > %d", ErrPlayPayloadTooLarge, len(data), maxCreativeSlotPacketBytes)
	}
	r := protocol.NewReader(data)
	slotRaw, err := r.Uint16()
	if err != nil {
		return err
	}
	slot := int(int16(slotRaw))
	if slot != -1 && (slot < 0 || slot >= world.PlayerInventorySlots) {
		return fmt.Errorf("creative_slot: invalid slot %d", slot)
	}
	count, err := r.VarInt()
	if err != nil {
		return err
	}
	if count < 0 || count > server.MaxItemStackSize {
		return fmt.Errorf("creative_slot: count %d out of range [0..%d]", count, server.MaxItemStackSize)
	}
	if count == 0 {
		if r.Remaining() != 0 {
			return fmt.Errorf("creative_slot: %d trailing bytes on empty stack", r.Remaining())
		}
		return nil
	}
	itemID, err := r.VarInt()
	if err != nil {
		return err
	}
	if !isValidCreativeItemID(itemID) {
		return fmt.Errorf("creative_slot: unknown item id %d", itemID)
	}
	if r.Remaining() == 0 {
		return nil
	}
	addedCount, err := r.VarInt()
	if err != nil {
		return err
	}
	removedCount, err := r.VarInt()
	if err != nil {
		return err
	}
	if addedCount < 0 || addedCount > maxCreativeComponentCount {
		return fmt.Errorf("creative_slot: added components %d out of range [0..%d]", addedCount, maxCreativeComponentCount)
	}
	if removedCount < 0 || removedCount > maxCreativeComponentCount {
		return fmt.Errorf("creative_slot: removed components %d out of range [0..%d]", removedCount, maxCreativeComponentCount)
	}
	if int(addedCount)+int(removedCount) > r.Remaining() {
		return fmt.Errorf("creative_slot: component counts (%d+%d) exceed remaining %d bytes", addedCount, removedCount, r.Remaining())
	}

	for i := int32(0); i < addedCount; i++ {
		compID, err := r.VarInt()
		if err != nil {
			return err
		}
		switch compID {
		case server.DataComponentDamageID, server.DataComponentRepairCostID:
			v, err := r.VarInt()
			if err != nil {
				return err
			}
			if v < 0 {
				return fmt.Errorf("creative_slot: negative value %d for component %d", v, compID)
			}
		case server.DataComponentMapID, server.DataComponentMapPostProcessing:
			if _, err := r.VarInt(); err != nil {
				return err
			}
		case server.DataComponentCustomNameID:
			if err := validateAnonymousNBTPrefix(data, r, maxCreativeComponentNBTBytes); err != nil {
				return fmt.Errorf("creative_slot: invalid custom_name nbt: %w", err)
			}
		case server.DataComponentEnchantmentsID, server.DataComponentStoredEnchantmentsID:
			encCount, err := r.VarInt()
			if err != nil {
				return err
			}
			if encCount < 0 || encCount > maxCreativeEnchantments || int(encCount)*2 > r.Remaining() {
				return fmt.Errorf("creative_slot: invalid enchantment count %d", encCount)
			}
			for j := int32(0); j < encCount; j++ {
				if _, err := r.VarInt(); err != nil {
					return err
				}
				lvl, err := r.VarInt()
				if err != nil {
					return err
				}
				if lvl < 0 || lvl > 255 {
					return fmt.Errorf("creative_slot: enchantment level %d out of range [0..255]", lvl)
				}
			}
		case server.DataComponentCanPlaceOnID, server.DataComponentCanBreakID:
			if _, err := server.DecodeAdventurePredicatePayload(r); err != nil {
				return err
			}
		case server.DataComponentTrim:
			if _, err := server.DecodeArmorTrimComponent(r); err != nil {
				return err
			}
		case server.DataComponentPotionContents:
			if _, err := server.DecodePotionContentsComponent(r); err != nil {
				return err
			}
		case server.DataComponentBundleContents:
			itemCount, err := r.VarInt()
			if err != nil {
				return err
			}
			if itemCount < 0 || itemCount > maxCreativeBundleItems || int(itemCount) > r.Remaining() {
				return fmt.Errorf("creative_slot: invalid bundle item count %d", itemCount)
			}
			for j := int32(0); j < itemCount; j++ {
				bCount, err := r.VarInt()
				if err != nil {
					return err
				}
				if bCount < 0 || bCount > server.MaxItemStackSize {
					return fmt.Errorf("creative_slot: invalid bundle item stack count %d", bCount)
				}
				if bCount == 0 {
					continue
				}
				bID, err := r.VarInt()
				if err != nil {
					return err
				}
				if !isValidCreativeItemID(bID) {
					return fmt.Errorf("creative_slot: unknown bundle item id %d", bID)
				}
				bAdd, err := r.VarInt()
				if err != nil {
					return err
				}
				bRem, err := r.VarInt()
				if err != nil {
					return err
				}
				if bAdd != 0 || bRem != 0 {
					return fmt.Errorf("creative_slot: unsupported nested bundle component patch (%d,%d)", bAdd, bRem)
				}
			}
		case server.DataComponentWritableBookContent:
			if _, err := server.DecodeWritableBookContentComponent(r); err != nil {
				return err
			}
		case server.DataComponentWrittenBookContent:
			if err := validateWrittenBookComponent(data, r); err != nil {
				return err
			}
		case server.DataComponentLodestoneTracker:
			if _, err := server.DecodeLodestoneTrackerComponent(r); err != nil {
				return err
			}
		case server.DataComponentFireworkExplosion:
			if _, err := server.DecodeFireworkExplosionComponent(r); err != nil {
				return err
			}
		case server.DataComponentFireworks:
			if _, err := server.DecodeFireworksComponent(r); err != nil {
				return err
			}
		default:
			// Unknown component: DecodeCreativeSlotItemStack stops decoding further
			// components here; total payload is already bounded by maxCreativeSlotPacketBytes.
			return nil
		}
	}
	for i := int32(0); i < removedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return err
		}
	}
	return nil
}

func validateAnonymousNBTPrefix(data []byte, r *protocol.Reader, quota int64) error {
	if r.Remaining() <= 0 {
		return protocol.ErrShortBuffer
	}
	rem := data[len(data)-r.Remaining():]
	if rem[0] == nbt.TagEnd {
		_, err := r.ReadByte()
		return err
	}
	_, consumed, err := nbt.UnmarshalPrefixWithQuota(rem, quota)
	if err != nil {
		return err
	}
	for k := 0; k < consumed; k++ {
		if _, err := r.ReadByte(); err != nil {
			return err
		}
	}
	return nil
}

func validateWrittenBookComponent(data []byte, r *protocol.Reader) error {
	// FilterableString title
	rawTitle, err := r.String()
	if err != nil {
		return err
	}
	if utf8.RuneCountInString(rawTitle) > server.MaxBookTitleRunes {
		return fmt.Errorf("creative_slot: written_book title exceeds %d runes", server.MaxBookTitleRunes)
	}
	hasFiltTitle, err := r.Bool()
	if err != nil {
		return err
	}
	if hasFiltTitle {
		filtTitle, err := r.String()
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(filtTitle) > server.MaxBookTitleRunes {
			return fmt.Errorf("creative_slot: written_book filtered title exceeds %d runes", server.MaxBookTitleRunes)
		}
	}
	// Author + generation
	author, err := r.String()
	if err != nil {
		return err
	}
	if utf8.RuneCountInString(author) > server.MaxBookAuthorRunes {
		return fmt.Errorf("creative_slot: written_book author exceeds %d runes", server.MaxBookAuthorRunes)
	}
	gen, err := r.VarInt()
	if err != nil {
		return err
	}
	if gen < 0 || gen > server.BookGenerationTattered {
		return fmt.Errorf("creative_slot: invalid written_book generation %d", gen)
	}
	// Pages (quota-bounded NBT per page)
	count, err := r.VarInt()
	if err != nil {
		return err
	}
	if count < 0 || count > server.MaxBookPages || int(count)*2 > r.Remaining() {
		return fmt.Errorf("creative_slot: invalid written_book page count %d", count)
	}
	for i := int32(0); i < count; i++ {
		if err := validateAnonymousNBTPrefix(data, r, maxCreativeComponentNBTBytes); err != nil {
			return fmt.Errorf("creative_slot: written_book page %d nbt: %w", i, err)
		}
		hasFilt, err := r.Bool()
		if err != nil {
			return err
		}
		if hasFilt {
			if err := validateAnonymousNBTPrefix(data, r, maxCreativeComponentNBTBytes); err != nil {
				return fmt.Errorf("creative_slot: written_book filtered page %d nbt: %w", i, err)
			}
		}
	}
	_, err = r.Bool() // resolved
	return err
}

func validateHashedStack(r *protocol.Reader) error {
	present, err := r.Bool()
	if err != nil || !present {
		return err
	}
	itemID, err := r.VarInt()
	if err != nil {
		return err
	}
	if itemID < 0 {
		return fmt.Errorf("container_click: negative hashed item id %d", itemID)
	}
	count, err := r.VarInt()
	if err != nil {
		return err
	}
	if count < 0 || count > server.MaxItemStackSize {
		return fmt.Errorf("container_click: hashed stack count %d out of range", count)
	}
	addedCount, err := r.VarInt()
	if err != nil {
		return err
	}
	if addedCount < 0 || addedCount > maxContainerClickPatchEntries || int(addedCount)*5 > r.Remaining() {
		return fmt.Errorf("container_click: invalid hashed patch added count %d", addedCount)
	}
	for i := int32(0); i < addedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return err
		}
		if _, err := r.Int32(); err != nil {
			return err
		}
	}
	removedCount, err := r.VarInt()
	if err != nil {
		return err
	}
	if removedCount < 0 || removedCount > maxContainerClickPatchEntries || int(removedCount) > r.Remaining() {
		return fmt.Errorf("container_click: invalid hashed patch removed count %d", removedCount)
	}
	for i := int32(0); i < removedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return err
		}
	}
	return nil
}

// validateContainerClickPayload guards ServerboundContainerClickPacket before
// server.DecodeContainerClickPacket allocates maps for changedSlots / hashed patches.
func validateContainerClickPayload(data []byte) error {
	if len(data) > maxContainerClickPacketBytes {
		return fmt.Errorf("%w: container_click %d > %d", ErrPlayPayloadTooLarge, len(data), maxContainerClickPacketBytes)
	}
	r := protocol.NewReader(data)
	cid, err := r.VarInt()
	if err != nil {
		return err
	}
	if cid < 0 {
		return fmt.Errorf("container_click: negative container id %d", cid)
	}
	if _, err := r.VarInt(); err != nil { // stateID
		return err
	}
	slotRaw, err := r.Uint16()
	if err != nil {
		return err
	}
	slot := int16(slotRaw)
	if slot != -999 && slot != -1 && (slot < 0 || slot > maxContainerClickSlotIndex) {
		return fmt.Errorf("container_click: slot %d out of range", slot)
	}
	if _, err := r.ReadByte(); err != nil { // button
		return err
	}
	mode, err := r.VarInt()
	if err != nil {
		return err
	}
	if mode < 0 || mode > maxContainerClickMode {
		return fmt.Errorf("container_click: invalid mode %d", mode)
	}
	if r.Remaining() == 0 {
		return nil
	}
	changedCount, err := r.VarInt()
	if err != nil {
		return err
	}
	if changedCount < 0 || changedCount > maxContainerClickChangedSlots || int(changedCount)*3 > r.Remaining() {
		return fmt.Errorf("container_click: invalid changedSlots count %d", changedCount)
	}
	for i := int32(0); i < changedCount; i++ {
		if _, err := r.Uint16(); err != nil {
			return err
		}
		if err := validateHashedStack(r); err != nil {
			return err
		}
	}
	if err := validateHashedStack(r); err != nil {
		return err
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("container_click: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validateEditBookPayload(data []byte) error {
	if len(data) > maxEditBookPacketBytes {
		return fmt.Errorf("%w: edit_book %d > %d", ErrPlayPayloadTooLarge, len(data), maxEditBookPacketBytes)
	}
	r := protocol.NewReader(data)
	if _, err := r.VarInt(); err != nil { // slot
		return err
	}
	count, err := r.VarInt()
	if err != nil {
		return err
	}
	if count < 0 || count > server.MaxBookPages || int(count) > r.Remaining() {
		return fmt.Errorf("edit_book: invalid page count %d", count)
	}
	for i := int32(0); i < count; i++ {
		p, err := r.String()
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(p) > server.MaxBookPageRunes {
			return fmt.Errorf("edit_book: page %d exceeds %d runes", i, server.MaxBookPageRunes)
		}
	}
	hasTitle, err := r.Bool()
	if err != nil {
		return err
	}
	if hasTitle {
		title, err := r.String()
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(title) > server.MaxBookTitleRunes {
			return fmt.Errorf("edit_book: title exceeds %d runes", server.MaxBookTitleRunes)
		}
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("edit_book: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validateSignUpdatePayload(data []byte) error {
	if len(data) > maxSignUpdatePacketBytes {
		return fmt.Errorf("%w: sign_update %d > %d", ErrPlayPayloadTooLarge, len(data), maxSignUpdatePacketBytes)
	}
	r := protocol.NewReader(data)
	x, y, z, err := r.Position()
	if err != nil {
		return err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return err
	}
	if _, err := r.Bool(); err != nil {
		return err
	}
	for i := 0; i < server.SignTextLineCount; i++ {
		line, err := r.String()
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(line) > server.MaxSignLineRunes {
			return fmt.Errorf("sign_update: line %d exceeds %d runes", i, server.MaxSignLineRunes)
		}
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("sign_update: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validateRenameItemPayload(data []byte) (string, error) {
	if len(data) > maxRenameItemPacketBytes {
		return "", fmt.Errorf("%w: rename_item %d > %d", ErrPlayPayloadTooLarge, len(data), maxRenameItemPacketBytes)
	}
	r := protocol.NewReader(data)
	name, err := server.DecodeRenameItemPacket(r)
	if err != nil {
		return "", err
	}
	if r.Remaining() != 0 {
		return "", fmt.Errorf("rename_item: %d trailing bytes", r.Remaining())
	}
	return name, nil
}

func validateSelectTradePayload(data []byte) error {
	if len(data) > 8 {
		return fmt.Errorf("%w: select_trade %d > 8", ErrPlayPayloadTooLarge, len(data))
	}
	r := protocol.NewReader(data)
	idx, err := r.VarInt()
	if err != nil {
		return err
	}
	if idx < 0 || idx > maxSelectTradeIndex {
		return fmt.Errorf("select_trade: index %d out of range [0..%d]", idx, maxSelectTradeIndex)
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("select_trade: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validatePickItemFromBlockPayload(data []byte) error {
	if len(data) > 16 {
		return fmt.Errorf("%w: pick_item_from_block %d > 16", ErrPlayPayloadTooLarge, len(data))
	}
	r := protocol.NewReader(data)
	x, y, z, err := r.Position()
	if err != nil {
		return err
	}
	if err := validateBlockPosBounds(x, y, z); err != nil {
		return err
	}
	if _, err := r.Bool(); err != nil {
		return err
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("pick_item_from_block: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validatePickItemFromEntityPayload(data []byte) error {
	if len(data) > 16 {
		return fmt.Errorf("%w: pick_item_from_entity %d > 16", ErrPlayPayloadTooLarge, len(data))
	}
	r := protocol.NewReader(data)
	entityID, err := r.VarInt()
	if err != nil {
		return err
	}
	if entityID <= 0 {
		return fmt.Errorf("pick_item_from_entity: invalid entity id %d", entityID)
	}
	if _, err := r.Bool(); err != nil {
		return err
	}
	if r.Remaining() != 0 {
		return fmt.Errorf("pick_item_from_entity: %d trailing bytes", r.Remaining())
	}
	return nil
}

func validatePlaceRecipePayload(data []byte) (cid, displayID int32, useMax bool, err error) {
	if len(data) > 16 {
		return 0, 0, false, fmt.Errorf("%w: place_recipe %d > 16", ErrPlayPayloadTooLarge, len(data))
	}
	r := protocol.NewReader(data)
	cid, displayID, useMax, err = server.DecodePlaceRecipePacket(r)
	if err != nil {
		return 0, 0, false, err
	}
	if cid < 0 || displayID < 0 {
		return 0, 0, false, fmt.Errorf("place_recipe: negative id (cid=%d, displayID=%d)", cid, displayID)
	}
	if r.Remaining() != 0 {
		return 0, 0, false, fmt.Errorf("place_recipe: %d trailing bytes", r.Remaining())
	}
	return cid, displayID, useMax, nil
}
