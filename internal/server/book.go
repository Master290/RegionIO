package server

import (
	"fmt"
	"sync"
	"unicode/utf8"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
)

// Book item resource identifiers.
const (
	WritableBookItemID = itemmeta.WritableBookItemID
	WrittenBookItemID  = itemmeta.WrittenBookItemID
	BookItemID         = itemmeta.BookItemID
)

// Protocol 775 (26.1.2) book packet IDs.
const (
	// PlayEditBookSB is ServerboundEditBookPacket (0x18 in protocol 775).
	PlayEditBookSB = itemmeta.PlayEditBookSB
	// PlayOpenBookCB is ClientboundOpenBookPacket (0x3a in protocol 775).
	PlayOpenBookCB = itemmeta.PlayOpenBookCB
)

// Protocol 775 (26.1.2) BuiltInRegistries.DATA_COMPONENT_TYPE indices for books.
const (
	DataComponentWritableBookContent = itemmeta.DataComponentWritableBookContent
	DataComponentWrittenBookContent  = itemmeta.DataComponentWrittenBookContent
)

// Vanilla 26.1.2 book limits and generation constants.
const (
	MaxBookPages       = itemmeta.MaxBookPages
	MaxBookPageRunes   = itemmeta.MaxBookPageRunes
	MaxBookTitleRunes  = itemmeta.MaxBookTitleRunes
	MinBookTitleRunes  = itemmeta.MinBookTitleRunes
	MaxBookAuthorRunes = itemmeta.MaxBookAuthorRunes

	BookGenerationOriginal       = itemmeta.BookGenerationOriginal
	BookGenerationCopyOfOriginal = itemmeta.BookGenerationCopyOfOriginal
	BookGenerationCopyOfCopy     = itemmeta.BookGenerationCopyOfCopy
	BookGenerationTattered       = itemmeta.BookGenerationTattered
	MaxCopyableBookGeneration    = itemmeta.MaxCopyableBookGeneration
)

// FilterableString represents vanilla Filterable<String> (raw text + optional filtered text).
type FilterableString = itemmeta.FilterableString

// WritableBookContent represents the minecraft:writable_book_content component on a Book and Quill.
type WritableBookContent = itemmeta.WritableBookContent

// FilterableComponent represents vanilla Filterable<Component> on a Written Book page.
type FilterableComponent = itemmeta.FilterableComponent

// WrittenBookContent represents the minecraft:written_book_content component on a signed Written Book.
type WrittenBookContent = itemmeta.WrittenBookContent

// --- Validation & Filtering ---

// SanitizeBookPage validates and cleans a single book page string (max 1024 runes).
func SanitizeBookPage(raw string) (string, error) {
	return itemmeta.SanitizeBookPage(raw)
}

// SanitizeBookTitle validates and cleans a book title for signing (1..32 runes, no newlines or control chars).
func SanitizeBookTitle(raw string) (string, error) {
	return itemmeta.SanitizeBookTitle(raw)
}

// --- Network Stream Codecs for Book Data Components ---

// EncodeWritableBookContentComponent writes the payload of DataComponentWritableBookContent (60).
func EncodeWritableBookContentComponent(w *protocol.Writer, c WritableBookContent) {
	itemmeta.EncodeWritableBookContentComponent(w, c)
}

// DecodeWritableBookContentComponent reads the payload of DataComponentWritableBookContent (60).
func DecodeWritableBookContentComponent(r *protocol.Reader) (WritableBookContent, error) {
	return itemmeta.DecodeWritableBookContentComponent(r)
}

// EncodeWrittenBookContentComponent writes the payload of DataComponentWrittenBookContent (61).
func EncodeWrittenBookContentComponent(w *protocol.Writer, c WrittenBookContent) {
	itemmeta.EncodeWrittenBookContentComponent(w, c)
}

// DecodeWrittenBookContentComponent reads the payload of DataComponentWrittenBookContent (61).
func DecodeWrittenBookContentComponent(r *protocol.Reader) (WrittenBookContent, error) {
	return itemmeta.DecodeWrittenBookContentComponent(r)
}

// EncodeSlotWithBookContent writes a protocol 775 Slot carrying DataComponentWritableBookContent
// or DataComponentWrittenBookContent when present.
func EncodeSlotWithBookContent(w *protocol.Writer, stack world.ItemStack, writable *WritableBookContent, written *WrittenBookContent) {
	itemmeta.EncodeSlotWithBookContent(w, stack, writable, written)
}

func encodeContainerSetSlotWithBook(containerID, stateID int32, slot int, stack world.ItemStack, writable *WritableBookContent, written *WrittenBookContent) []byte {
	w := protocol.NewWriter(64)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(slot))
	EncodeSlotWithBookContent(w, stack, writable, written)
	return w.Bytes()
}

// --- NBT Serialization for Book Contents ---

// WritableBookContentFromNBT decodes a WritableBookContent from an NBT compound.
func WritableBookContentFromNBT(comp *nbt.Compound) WritableBookContent {
	return itemmeta.WritableBookContentFromNBT(comp)
}

// WrittenBookContentFromNBT decodes a WrittenBookContent from an NBT compound.
func WrittenBookContentFromNBT(comp *nbt.Compound) WrittenBookContent {
	return itemmeta.WrittenBookContentFromNBT(comp)
}

// --- Per-Player Book Metadata Tracker ---

type sessionBookMetaTracker struct {
	mu          sync.Mutex
	writable    [world.PlayerInventorySlots]*WritableBookContent
	written     [world.PlayerInventorySlots]*WrittenBookContent
	carriedWrt  *WritableBookContent
	carriedSign *WrittenBookContent
}

var playerBookMetas sync.Map // map[*PlayerSession]*sessionBookMetaTracker

func getBookMetaTracker(session *PlayerSession) *sessionBookMetaTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerBookMetas.Load(session); ok {
		return v.(*sessionBookMetaTracker)
	}
	actual, _ := playerBookMetas.LoadOrStore(session, &sessionBookMetaTracker{})
	return actual.(*sessionBookMetaTracker)
}

// GetSlotWritableBook returns the WritableBookContent stored on player inventory slot (0..45).
func GetSlotWritableBook(session *PlayerSession, slot int) (WritableBookContent, bool) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return WritableBookContent{}, false
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.writable[slot] == nil {
		return WritableBookContent{}, false
	}
	return tr.writable[slot].Clone(), true
}

// SetSlotWritableBook stores a WritableBookContent on player inventory slot (0..45).
func SetSlotWritableBook(session *PlayerSession, slot int, content WritableBookContent) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	cp := content.Clone()
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.writable[slot] = &cp
	tr.written[slot] = nil
	tr.mu.Unlock()
}

// GetSlotWrittenBook returns the WrittenBookContent stored on player inventory slot (0..45).
func GetSlotWrittenBook(session *PlayerSession, slot int) (WrittenBookContent, bool) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return WrittenBookContent{}, false
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.written[slot] == nil {
		return WrittenBookContent{}, false
	}
	return tr.written[slot].Clone(), true
}

// SetSlotWrittenBook stores a WrittenBookContent on player inventory slot (0..45).
func SetSlotWrittenBook(session *PlayerSession, slot int, content WrittenBookContent) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	cp := content.Clone()
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.written[slot] = &cp
	tr.writable[slot] = nil
	tr.mu.Unlock()
}

// ClearSlotBookMeta clears any stored book content metadata for player inventory slot (0..45).
func ClearSlotBookMeta(session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.writable[slot] = nil
	tr.written[slot] = nil
	tr.mu.Unlock()
}

// MoveSlotBookMeta moves book metadata from fromSlot to toSlot.
func MoveSlotBookMeta(session *PlayerSession, fromSlot, toSlot int) {
	if session == nil || fromSlot == toSlot ||
		fromSlot < 0 || fromSlot >= world.PlayerInventorySlots ||
		toSlot < 0 || toSlot >= world.PlayerInventorySlots {
		return
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.writable[toSlot] = tr.writable[fromSlot]
	tr.written[toSlot] = tr.written[fromSlot]
	tr.writable[fromSlot] = nil
	tr.written[fromSlot] = nil
	tr.mu.Unlock()
}

// SwapSlotBookMetas swaps book metadata between slotA and slotB.
func SwapSlotBookMetas(session *PlayerSession, slotA, slotB int) {
	if session == nil || slotA == slotB ||
		slotA < 0 || slotA >= world.PlayerInventorySlots ||
		slotB < 0 || slotB >= world.PlayerInventorySlots {
		return
	}
	tr := getBookMetaTracker(session)
	tr.mu.Lock()
	tr.writable[slotA], tr.writable[slotB] = tr.writable[slotB], tr.writable[slotA]
	tr.written[slotA], tr.written[slotB] = tr.written[slotB], tr.written[slotA]
	tr.mu.Unlock()
}

// SyncPlayerSlotBookPacket sends a PlayContainerSetSlot (0x14) packet for player
// inventory `slot` (0..45), attaching DataComponentWritableBookContent (60) or
// DataComponentWrittenBookContent (61) when present.
func SyncPlayerSlotBookPacket(session *PlayerSession, slot int) {
	if session == nil || session.send == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	stack := session.InventorySlot(slot)
	var wrtPtr *WritableBookContent
	var sgnPtr *WrittenBookContent
	if wb, ok := GetSlotWritableBook(session, slot); ok {
		wrtPtr = &wb
	}
	if sb, ok := GetSlotWrittenBook(session, slot); ok {
		sgnPtr = &sb
	}
	stateID := session.NextContainerStateID()
	_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithBook(0, stateID, slot, stack, wrtPtr, sgnPtr))
}

type droppedBookEntityMeta struct {
	writable *WritableBookContent
	written  *WrittenBookContent
}

var droppedBookEntityMetas sync.Map // map[serverEntityKey]droppedBookEntityMeta

func cloneDroppedBookMetaEntry(entry droppedBookEntityMeta) (*WritableBookContent, *WrittenBookContent, bool) {
	var wrtOut *WritableBookContent
	var sgnOut *WrittenBookContent
	if entry.writable != nil {
		cp := entry.writable.Clone()
		wrtOut = &cp
	}
	if entry.written != nil {
		cp := entry.written.Clone()
		sgnOut = &cp
	}
	return wrtOut, sgnOut, wrtOut != nil || sgnOut != nil
}

func storeDroppedBookEntityMeta(s *Server, entityID int32, writable *WritableBookContent, written *WrittenBookContent) {
	if entityID <= 0 {
		return
	}
	key := serverEntityKey{srv: s, entityID: entityID}
	if writable == nil && written == nil {
		droppedBookEntityMetas.Delete(key)
		return
	}
	var entry droppedBookEntityMeta
	if writable != nil {
		cp := writable.Clone()
		entry.writable = &cp
	}
	if written != nil {
		cp := written.Clone()
		entry.written = &cp
	}
	droppedBookEntityMetas.Store(key, entry)
}

// SetDroppedBookEntityMeta associates WritableBookContent or WrittenBookContent
// with a dropped item entity ID scoped to server s.
func (s *Server) SetDroppedBookEntityMeta(entityID int32, writable *WritableBookContent, written *WrittenBookContent) {
	storeDroppedBookEntityMeta(s, entityID, writable, written)
}

// GetDroppedBookEntityMeta returns the WritableBookContent / WrittenBookContent
// associated with a dropped item entity ID scoped to server s, if any.
func (s *Server) GetDroppedBookEntityMeta(entityID int32) (*WritableBookContent, *WrittenBookContent, bool) {
	if entityID <= 0 {
		return nil, nil, false
	}
	v, ok := droppedBookEntityMetas.Load(serverEntityKey{srv: s, entityID: entityID})
	if !ok {
		return nil, nil, false
	}
	return cloneDroppedBookMetaEntry(v.(droppedBookEntityMeta))
}

// TakeDroppedBookEntityMeta removes and returns the WritableBookContent /
// WrittenBookContent associated with a dropped item entity ID scoped to server s.
func (s *Server) TakeDroppedBookEntityMeta(entityID int32) (*WritableBookContent, *WrittenBookContent, bool) {
	if entityID <= 0 {
		return nil, nil, false
	}
	v, ok := droppedBookEntityMetas.LoadAndDelete(serverEntityKey{srv: s, entityID: entityID})
	if !ok {
		return nil, nil, false
	}
	return cloneDroppedBookMetaEntry(v.(droppedBookEntityMeta))
}

// ApplyDroppedBookEntityMetaToSlot transfers any stored book content from a
// server-scoped picked-up item entity onto session's inventory slot and syncs
// the slot component packet to the client.
func (s *Server) ApplyDroppedBookEntityMetaToSlot(session *PlayerSession, slot int, entityID int32) bool {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots || entityID <= 0 {
		return false
	}
	wrt, sgn, ok := s.TakeDroppedBookEntityMeta(entityID)
	if !ok {
		return false
	}
	if wrt != nil {
		SetSlotWritableBook(session, slot, *wrt)
	}
	if sgn != nil {
		SetSlotWrittenBook(session, slot, *sgn)
	}
	SyncPlayerSlotBookPacket(session, slot)
	return true
}

// SetDroppedBookEntityMeta associates WritableBookContent or WrittenBookContent
// with a dropped item entity ID so its pages/title/author survive being dropped
// from a broken lectern, chiseled bookshelf, or full player inventory.
// Prefer (*Server).SetDroppedBookEntityMeta when a *Server is available.
func SetDroppedBookEntityMeta(entityID int32, writable *WritableBookContent, written *WrittenBookContent) {
	storeDroppedBookEntityMeta(nil, entityID, writable, written)
}

// GetDroppedBookEntityMeta returns the WritableBookContent / WrittenBookContent
// associated with a dropped item entity ID, if any.
// Prefer (*Server).GetDroppedBookEntityMeta when a *Server is available.
func GetDroppedBookEntityMeta(entityID int32) (*WritableBookContent, *WrittenBookContent, bool) {
	if entityID <= 0 {
		return nil, nil, false
	}
	if v, ok := droppedBookEntityMetas.Load(serverEntityKey{srv: nil, entityID: entityID}); ok {
		return cloneDroppedBookMetaEntry(v.(droppedBookEntityMeta))
	}
	var found droppedBookEntityMeta
	var ok bool
	droppedBookEntityMetas.Range(func(k, v any) bool {
		if key, isKey := k.(serverEntityKey); isKey && key.entityID == entityID {
			found = v.(droppedBookEntityMeta)
			ok = true
			return false
		}
		return true
	})
	if !ok {
		return nil, nil, false
	}
	return cloneDroppedBookMetaEntry(found)
}

// TakeDroppedBookEntityMeta removes and returns the WritableBookContent /
// WrittenBookContent associated with a dropped item entity ID.
// Prefer (*Server).TakeDroppedBookEntityMeta when a *Server is available.
func TakeDroppedBookEntityMeta(entityID int32) (*WritableBookContent, *WrittenBookContent, bool) {
	if entityID <= 0 {
		return nil, nil, false
	}
	if v, ok := droppedBookEntityMetas.LoadAndDelete(serverEntityKey{srv: nil, entityID: entityID}); ok {
		return cloneDroppedBookMetaEntry(v.(droppedBookEntityMeta))
	}
	var found droppedBookEntityMeta
	var ok bool
	droppedBookEntityMetas.Range(func(k, _ any) bool {
		if key, isKey := k.(serverEntityKey); isKey && key.entityID == entityID {
			if deleted, loaded := droppedBookEntityMetas.LoadAndDelete(key); loaded {
				found = deleted.(droppedBookEntityMeta)
				ok = true
				return false
			}
		}
		return true
	})
	if !ok {
		return nil, nil, false
	}
	return cloneDroppedBookMetaEntry(found)
}

// ApplyDroppedBookEntityMetaToSlot transfers any stored book content from a
// picked-up item entity `entityID` onto `session`'s inventory `slot` and syncs
// the slot component packet to the client.
// Prefer (*Server).ApplyDroppedBookEntityMetaToSlot when a *Server is available.
func ApplyDroppedBookEntityMetaToSlot(session *PlayerSession, slot int, entityID int32) bool {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots || entityID <= 0 {
		return false
	}
	wrt, sgn, ok := TakeDroppedBookEntityMeta(entityID)
	if !ok {
		return false
	}
	if wrt != nil {
		SetSlotWritableBook(session, slot, *wrt)
	}
	if sgn != nil {
		SetSlotWrittenBook(session, slot, *sgn)
	}
	SyncPlayerSlotBookPacket(session, slot)
	return true
}

// SpawnBookItemEntityInDimension spawns a dropped book item entity in `dim` at
// `(x, y, z)` and attaches any `writable` / `written` book content to the
// spawned entity ID scoped to server s.
func (s *Server) SpawnBookItemEntityInDimension(
	dim string,
	x, y, z float64,
	stack world.ItemStack,
	writable *WritableBookContent,
	written *WrittenBookContent,
) (int32, *world.Entity) {
	if s == nil || stack.IsEmpty() {
		return 0, nil
	}
	id, ent := s.SpawnItemEntityInDimension(dim, x, y, z, stack)
	if id > 0 && (writable != nil || written != nil) {
		s.SetDroppedBookEntityMeta(id, writable, written)
	}
	return id, ent
}

// --- ServerboundEditBookPacket (0x18) & ClientboundOpenBookPacket (0x3a) ---

// EncodeEditBookPacket encodes a ServerboundEditBookPacket (0x18, protocol 775):
//   - VarInt(slot)
//   - VarInt(len(pages)) + String(page, max=1024)...
//   - Bool(hasTitle) + [String(title, max=32)]
func EncodeEditBookPacket(slot int32, pages []string, title *string) []byte {
	w := protocol.NewWriter(64 + len(pages)*32)
	w.VarInt(slot)
	w.VarInt(int32(len(pages)))
	for _, p := range pages {
		w.String(p)
	}
	if title != nil {
		w.Bool(true)
		w.String(*title)
	} else {
		w.Bool(false)
	}
	return w.Bytes()
}

// DecodeEditBookPacket decodes a ServerboundEditBookPacket (0x18, protocol 775).
func DecodeEditBookPacket(r *protocol.Reader) (slot int32, pages []string, title *string, err error) {
	slot, err = r.VarInt()
	if err != nil {
		return 0, nil, nil, err
	}
	count, err := r.VarInt()
	if err != nil {
		return 0, nil, nil, err
	}
	if count < 0 || count > MaxBookPages {
		return 0, nil, nil, fmt.Errorf("server: edit_book page count %d out of range [0..%d]", count, MaxBookPages)
	}
	pages = make([]string, count)
	for i := int32(0); i < count; i++ {
		p, err := r.String()
		if err != nil {
			return 0, nil, nil, err
		}
		if utf8.RuneCountInString(p) > MaxBookPageRunes {
			return 0, nil, nil, fmt.Errorf("server: edit_book page length %d exceeds %d", utf8.RuneCountInString(p), MaxBookPageRunes)
		}
		pages[i] = p
	}
	hasTitle, err := r.Bool()
	if err != nil {
		return 0, nil, nil, err
	}
	if hasTitle {
		t, err := r.String()
		if err != nil {
			return 0, nil, nil, err
		}
		if utf8.RuneCountInString(t) > MaxBookTitleRunes {
			return 0, nil, nil, fmt.Errorf("server: edit_book title length %d exceeds %d", utf8.RuneCountInString(t), MaxBookTitleRunes)
		}
		title = &t
	}
	return slot, pages, title, nil
}

func resolveEditBookInventorySlot(rawSlot int32) (int, bool) {
	switch {
	case rawSlot >= 0 && rawSlot < world.HotbarSlotCount:
		return world.HotbarContainerOffset + int(rawSlot), true
	case rawSlot >= world.HotbarContainerOffset && rawSlot < world.HotbarContainerOffset+world.HotbarSlotCount:
		return int(rawSlot), true
	case rawSlot == 40 || rawSlot == 45:
		return 45, true
	case rawSlot >= 9 && rawSlot < 36:
		return int(rawSlot), true
	default:
		return -1, false
	}
}

// HandleEditBookPacket processes a ServerboundEditBookPacket (0x18):
//   - Validates the held slot contains a minecraft:writable_book
//   - Sanitizes pages (up to 100 pages, 1024 runes each)
//   - If title is nil: updates WritableBookContent on the slot
//   - If title is non-nil: signs the book into a minecraft:written_book with
//     Author = player's name, Title = sanitized title (1..32 runes), Generation = 0 (Original),
//     and Pages converted to ChatComponents
func (s *Server) HandleEditBookPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	rawSlot, rawPages, rawTitle, err := DecodeEditBookPacket(r)
	if err != nil {
		return err
	}
	invSlot, ok := resolveEditBookInventorySlot(rawSlot)
	if !ok {
		return nil
	}
	held := session.InventorySlot(invSlot)
	if held.IsEmpty() || held.ResolvedID() != WritableBookItemID {
		return nil
	}

	filteredPages := make([]FilterableString, 0, len(rawPages))
	for _, rp := range rawPages {
		clean, err := SanitizeBookPage(rp)
		if err != nil {
			return err
		}
		filteredPages = append(filteredPages, FilterableString{Raw: clean})
	}

	if rawTitle == nil {
		// Editing pages without signing.
		content := WritableBookContent{Pages: filteredPages}
		SetSlotWritableBook(session, invSlot, content)
		if session.send != nil {
			stateID := session.NextContainerStateID()
			_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithBook(0, stateID, invSlot, held, &content, nil))
		}
		return nil
	}

	// Signing the book into a minecraft:written_book.
	cleanTitle, err := SanitizeBookTitle(*rawTitle)
	if err != nil {
		return nil
	}
	snap := session.Snapshot()
	compPages := make([]FilterableComponent, len(filteredPages))
	for i, fp := range filteredPages {
		compPages[i] = FilterableComponent{Raw: TextComponent(fp.Raw)}
	}
	written := WrittenBookContent{
		Title:      FilterableString{Raw: cleanTitle},
		Author:     snap.Profile.Name,
		Generation: BookGenerationOriginal,
		Pages:      compPages,
		Resolved:   true,
	}
	writtenStack := world.NewNamedItemStack(WrittenBookItemID, 1)
	session.SetInventorySlot(invSlot, writtenStack)
	SetSlotWrittenBook(session, invSlot, written)

	if session.send != nil {
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithBook(0, stateID, invSlot, writtenStack, nil, &written))
	}
	return nil
}

// EncodeOpenBookPacket encodes ClientboundOpenBookPacket (0x3a, protocol 775):
//   - VarInt(hand): 0 = main_hand, 1 = off_hand
func EncodeOpenBookPacket(hand int32) []byte {
	w := protocol.NewWriter(4)
	if hand != 1 {
		hand = 0
	}
	w.VarInt(hand)
	return w.Bytes()
}

// DecodeOpenBookPacket decodes ClientboundOpenBookPacket (0x3a, protocol 775).
func DecodeOpenBookPacket(r *protocol.Reader) (int32, error) {
	return r.VarInt()
}

// UseBookItem handles right-clicking (use_item) with a written_book in hand:
// syncs the slot's WrittenBookContent component to the client and sends
// ClientboundOpenBookPacket (0x3a) so the client opens the book reader UI.
func (s *Server) UseBookItem(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() {
		return false
	}
	switch held.ResolvedID() {
	case WrittenBookItemID:
		written, ok := GetSlotWrittenBook(session, slot)
		if ok && !written.Resolved {
			written.Resolved = true
			SetSlotWrittenBook(session, slot, written)
		}
		if session.send != nil {
			stateID := session.NextContainerStateID()
			var ptr *WrittenBookContent
			if ok {
				ptr = &written
			}
			_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithBook(0, stateID, slot, held, nil, ptr))
			_ = session.send(PlayOpenBookCB, EncodeOpenBookPacket(hand))
		}
		return true
	default:
		return false
	}
}

// --- Written Book Copying in the Crafting Grid (BookCloningRecipe) ---

// MatchWrittenBookCloneRecipe checks whether a crafting grid (2x2 or 3x3)
// contains exactly 1 copyable minecraft:written_book (Generation <= 1) and
// N >= 1 minecraft:writable_book items (with all other slots empty).
// Returns:
//   - resultStack: minecraft:written_book with Count = N
//   - resultContent: cloned WrittenBookContent with Generation = source.Generation + 1
//   - writtenSlotIdx: index of the original written_book in grid (which remains in the grid as a crafting remainder!)
//   - matched: true if the grid matches BookCloningRecipe
func MatchWrittenBookCloneRecipe(grid []world.ItemStack, gridWritten []*WrittenBookContent) (resultStack world.ItemStack, resultContent WrittenBookContent, writtenSlotIdx int, matched bool) {
	writtenSlotIdx = -1
	writableCount := int32(0)
	var srcWritten WrittenBookContent

	for i, st := range grid {
		if st.IsEmpty() {
			continue
		}
		switch st.ResolvedID() {
		case WrittenBookItemID:
			if writtenSlotIdx != -1 {
				// More than one written_book in the grid is invalid.
				return world.ItemStack{}, WrittenBookContent{}, -1, false
			}
			if i < len(gridWritten) && gridWritten[i] != nil {
				srcWritten = gridWritten[i].Clone()
			}
			if !srcWritten.CanBeCopied() {
				// Generation >= 2 ("Copy of a copy") cannot be copied.
				return world.ItemStack{}, WrittenBookContent{}, -1, false
			}
			writtenSlotIdx = i
		case WritableBookItemID:
			writableCount++
		default:
			return world.ItemStack{}, WrittenBookContent{}, -1, false
		}
	}

	if writtenSlotIdx == -1 || writableCount < 1 {
		return world.ItemStack{}, WrittenBookContent{}, -1, false
	}

	outContent := srcWritten.Clone()
	outContent.Generation = srcWritten.Generation + 1
	outStack := world.NewNamedItemStack(WrittenBookItemID, writableCount)
	return outStack, outContent, writtenSlotIdx, true
}
