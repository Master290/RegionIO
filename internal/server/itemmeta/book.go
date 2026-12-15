package itemmeta

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// Book item resource identifiers.
const (
	WritableBookItemID = "minecraft:writable_book"
	WrittenBookItemID  = "minecraft:written_book"
	BookItemID         = "minecraft:book"
)

// Protocol 775 (26.1.2) book packet IDs.
const (
	// PlayEditBookSB is ServerboundEditBookPacket (0x18 in protocol 775).
	PlayEditBookSB int32 = 0x18
	// PlayOpenBookCB is ClientboundOpenBookPacket (0x3a in protocol 775).
	PlayOpenBookCB int32 = 0x3a
)

// Vanilla 26.1.2 book limits and generation constants.
const (
	MaxBookPages       = 100
	MaxBookPageRunes   = 1024
	MaxBookTitleRunes  = 32
	MinBookTitleRunes  = 1
	MaxBookAuthorRunes = 64

	BookGenerationOriginal       int32 = 0 // Original
	BookGenerationCopyOfOriginal int32 = 1 // Copy of original
	BookGenerationCopyOfCopy     int32 = 2 // Copy of a copy (cannot be copied further)
	BookGenerationTattered       int32 = 3 // Tattered
	MaxCopyableBookGeneration    int32 = 1
)

// FilterableString represents vanilla Filterable<String> (raw text + optional filtered text).
type FilterableString struct {
	Raw         string
	Filtered    string
	HasFiltered bool
}

// Effective returns Filtered when HasFiltered is true, or Raw otherwise.
func (f FilterableString) Effective() string {
	if f.HasFiltered {
		return f.Filtered
	}
	return f.Raw
}

// WritableBookContent represents the minecraft:writable_book_content component on a Book and Quill.
type WritableBookContent struct {
	Pages []FilterableString
}

// Clone returns a deep copy of c.
func (c WritableBookContent) Clone() WritableBookContent {
	if len(c.Pages) == 0 {
		return WritableBookContent{}
	}
	cp := make([]FilterableString, len(c.Pages))
	copy(cp, c.Pages)
	return WritableBookContent{Pages: cp}
}

// PlainPages returns the raw page strings of c.
func (c WritableBookContent) PlainPages() []string {
	out := make([]string, len(c.Pages))
	for i, p := range c.Pages {
		out[i] = p.Raw
	}
	return out
}

// FilterableComponent represents vanilla Filterable<Component> on a Written Book page.
type FilterableComponent struct {
	Raw         ChatComponent
	Filtered    ChatComponent
	HasFiltered bool
}

// WrittenBookContent represents the minecraft:written_book_content component on a signed Written Book.
type WrittenBookContent struct {
	Title      FilterableString
	Author     string
	Generation int32
	Pages      []FilterableComponent
	Resolved   bool
}

// Clone returns a deep copy of c.
func (c WrittenBookContent) Clone() WrittenBookContent {
	out := WrittenBookContent{
		Title:      c.Title,
		Author:     c.Author,
		Generation: c.Generation,
		Resolved:   c.Resolved,
	}
	if len(c.Pages) > 0 {
		out.Pages = make([]FilterableComponent, len(c.Pages))
		copy(out.Pages, c.Pages)
	}
	return out
}

// PlainPages returns the plain text of each page in c.
func (c WrittenBookContent) PlainPages() []string {
	out := make([]string, len(c.Pages))
	for i, p := range c.Pages {
		out[i] = p.Raw.PlainText()
	}
	return out
}

// CanBeCopied reports whether a written book with this content can be cloned in a crafting grid
// (vanilla WrittenBookContent: generation < 2, i.e. Original or Copy of original).
func (c WrittenBookContent) CanBeCopied() bool {
	return c.Generation >= 0 && c.Generation <= MaxCopyableBookGeneration
}

// SanitizeBookPage validates and cleans a single book page string (max 1024 runes).
func SanitizeBookPage(raw string) (string, error) {
	if utf8.RuneCountInString(raw) > MaxBookPageRunes {
		return "", fmt.Errorf("book page exceeds maximum length of %d characters", MaxBookPageRunes)
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 || r == '§' || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			continue
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// SanitizeBookTitle validates and cleans a book title for signing (1..32 runes, no newlines or control chars).
func SanitizeBookTitle(raw string) (string, error) {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 || r == '§' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	runeCount := utf8.RuneCountInString(cleaned)
	if runeCount < MinBookTitleRunes {
		return "", errors.New("book title cannot be empty")
	}
	if runeCount > MaxBookTitleRunes {
		return "", fmt.Errorf("book title exceeds maximum length of %d characters", MaxBookTitleRunes)
	}
	return cleaned, nil
}

func writeFilterableString(w *protocol.Writer, fs FilterableString) {
	w.String(fs.Raw)
	if fs.HasFiltered {
		w.Bool(true)
		w.String(fs.Filtered)
	} else {
		w.Bool(false)
	}
}

func readFilterableString(r *protocol.Reader, maxRunes int) (FilterableString, error) {
	raw, err := r.String()
	if err != nil {
		return FilterableString{}, err
	}
	if maxRunes > 0 && utf8.RuneCountInString(raw) > maxRunes {
		return FilterableString{}, fmt.Errorf("itemmeta: string length %d exceeds max %d", utf8.RuneCountInString(raw), maxRunes)
	}
	hasFilt, err := r.Bool()
	if err != nil {
		return FilterableString{}, err
	}
	var filt string
	if hasFilt {
		filt, err = r.String()
		if err != nil {
			return FilterableString{}, err
		}
		if maxRunes > 0 && utf8.RuneCountInString(filt) > maxRunes {
			return FilterableString{}, fmt.Errorf("itemmeta: filtered string length %d exceeds max %d", utf8.RuneCountInString(filt), maxRunes)
		}
	}
	return FilterableString{Raw: raw, Filtered: filt, HasFiltered: hasFilt}, nil
}

// EncodeWritableBookContentComponent writes the payload of DataComponentWritableBookContent (60).
func EncodeWritableBookContentComponent(w *protocol.Writer, c WritableBookContent) {
	pages := c.Pages
	if len(pages) > MaxBookPages {
		pages = pages[:MaxBookPages]
	}
	w.VarInt(int32(len(pages)))
	for _, p := range pages {
		writeFilterableString(w, p)
	}
}

// DecodeWritableBookContentComponent reads the payload of DataComponentWritableBookContent (60).
func DecodeWritableBookContentComponent(r *protocol.Reader) (WritableBookContent, error) {
	count, err := r.VarInt()
	if err != nil {
		return WritableBookContent{}, err
	}
	if count < 0 || count > MaxBookPages {
		return WritableBookContent{}, fmt.Errorf("itemmeta: invalid writable book page count %d", count)
	}
	pages := make([]FilterableString, count)
	for i := int32(0); i < count; i++ {
		fs, err := readFilterableString(r, MaxBookPageRunes)
		if err != nil {
			return WritableBookContent{}, err
		}
		pages[i] = fs
	}
	return WritableBookContent{Pages: pages}, nil
}

// EncodeWrittenBookContentComponent writes the payload of DataComponentWrittenBookContent (61).
func EncodeWrittenBookContentComponent(w *protocol.Writer, c WrittenBookContent) {
	writeFilterableString(w, c.Title)
	w.String(c.Author)
	gen := c.Generation
	if gen < 0 {
		gen = 0
	} else if gen > BookGenerationTattered {
		gen = BookGenerationTattered
	}
	w.VarInt(gen)
	pages := c.Pages
	if len(pages) > MaxBookPages {
		pages = pages[:MaxBookPages]
	}
	w.VarInt(int32(len(pages)))
	for _, p := range pages {
		w.Raw(p.Raw.MarshalNBT())
		if p.HasFiltered {
			w.Bool(true)
			w.Raw(p.Filtered.MarshalNBT())
		} else {
			w.Bool(false)
		}
	}
	w.Bool(c.Resolved)
}

// DecodeWrittenBookContentComponent reads the payload of DataComponentWrittenBookContent (61).
func DecodeWrittenBookContentComponent(r *protocol.Reader) (WrittenBookContent, error) {
	title, err := readFilterableString(r, MaxBookTitleRunes)
	if err != nil {
		return WrittenBookContent{}, err
	}
	author, err := r.String()
	if err != nil {
		return WrittenBookContent{}, err
	}
	if utf8.RuneCountInString(author) > MaxBookAuthorRunes {
		return WrittenBookContent{}, fmt.Errorf("itemmeta: author length exceeds max %d", MaxBookAuthorRunes)
	}
	gen, err := r.VarInt()
	if err != nil {
		return WrittenBookContent{}, err
	}
	if gen < 0 || gen > BookGenerationTattered {
		return WrittenBookContent{}, fmt.Errorf("itemmeta: invalid written book generation %d", gen)
	}
	count, err := r.VarInt()
	if err != nil {
		return WrittenBookContent{}, err
	}
	if count < 0 || count > MaxBookPages {
		return WrittenBookContent{}, fmt.Errorf("itemmeta: invalid written book page count %d", count)
	}
	pages := make([]FilterableComponent, count)
	for i := int32(0); i < count; i++ {
		rawComp, err := ReadChatComponentNBT(r)
		if err != nil {
			return WrittenBookContent{}, err
		}
		hasFilt, err := r.Bool()
		if err != nil {
			return WrittenBookContent{}, err
		}
		var filtComp ChatComponent
		if hasFilt {
			filtComp, err = ReadChatComponentNBT(r)
			if err != nil {
				return WrittenBookContent{}, err
			}
		}
		pages[i] = FilterableComponent{Raw: rawComp, Filtered: filtComp, HasFiltered: hasFilt}
	}
	resolved, err := r.Bool()
	if err != nil {
		return WrittenBookContent{}, err
	}
	return WrittenBookContent{
		Title:      title,
		Author:     author,
		Generation: gen,
		Pages:      pages,
		Resolved:   resolved,
	}, nil
}

// EncodeSlotWithBookContent writes a protocol 775 Slot carrying DataComponentWritableBookContent
// or DataComponentWrittenBookContent when present.
func EncodeSlotWithBookContent(w *protocol.Writer, stack world.ItemStack, writable *WritableBookContent, written *WrittenBookContent) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	resolvedName := stack.ResolvedID()
	switch {
	case resolvedName == WritableBookItemID && writable != nil:
		w.VarInt(1) // 1 added component
		w.VarInt(0) // 0 removed components
		w.VarInt(DataComponentWritableBookContent)
		EncodeWritableBookContentComponent(w, *writable)
	case resolvedName == WrittenBookItemID && written != nil:
		w.VarInt(1) // 1 added component
		w.VarInt(0) // 0 removed components
		w.VarInt(DataComponentWrittenBookContent)
		EncodeWrittenBookContentComponent(w, *written)
	default:
		w.VarInt(0)
		w.VarInt(0)
	}
}

// ToNBT serializes WritableBookContent to an NBT compound.
func (c WritableBookContent) ToNBT() *nbt.Compound {
	comp := nbt.NewCompound()
	elems := make([]nbt.Tag, 0, len(c.Pages))
	for _, p := range c.Pages {
		pc := nbt.NewCompound()
		pc.Set("raw", nbt.String(p.Raw))
		if p.HasFiltered {
			pc.Set("filtered", nbt.String(p.Filtered))
		}
		elems = append(elems, pc)
	}
	elemID := byte(nbt.TagCompound)
	if len(elems) == 0 {
		elemID = nbt.TagEnd
	}
	comp.Set("pages", nbt.List{ElemID: elemID, Elems: elems})
	return comp
}

// WritableBookContentFromNBT decodes a WritableBookContent from an NBT compound.
func WritableBookContentFromNBT(comp *nbt.Compound) WritableBookContent {
	if comp == nil {
		return WritableBookContent{}
	}
	list, ok := persistence.ListTag(comp, "pages")
	if !ok {
		return WritableBookContent{}
	}
	pages := make([]FilterableString, 0, len(list.Elems))
	for _, elem := range list.Elems {
		switch v := elem.(type) {
		case nbt.String:
			pages = append(pages, FilterableString{Raw: string(v)})
		case *nbt.Compound:
			raw, _ := persistence.StringTag(v, "raw")
			filt, hasFilt := persistence.StringTag(v, "filtered")
			pages = append(pages, FilterableString{Raw: raw, Filtered: filt, HasFiltered: hasFilt})
		}
	}
	return WritableBookContent{Pages: pages}
}

// ToNBT serializes WrittenBookContent to an NBT compound.
func (c WrittenBookContent) ToNBT() *nbt.Compound {
	comp := nbt.NewCompound()
	titleComp := nbt.NewCompound()
	titleComp.Set("raw", nbt.String(c.Title.Raw))
	if c.Title.HasFiltered {
		titleComp.Set("filtered", nbt.String(c.Title.Filtered))
	}
	comp.Set("title", titleComp)
	comp.Set("author", nbt.String(c.Author))
	comp.Set("generation", nbt.Int(c.Generation))
	comp.Set("resolved", persistence.BoolByte(c.Resolved))

	elems := make([]nbt.Tag, 0, len(c.Pages))
	for _, p := range c.Pages {
		pc := nbt.NewCompound()
		pc.Set("raw", p.Raw.ToNBT())
		if p.HasFiltered {
			pc.Set("filtered", p.Filtered.ToNBT())
		}
		elems = append(elems, pc)
	}
	elemID := byte(nbt.TagCompound)
	if len(elems) == 0 {
		elemID = nbt.TagEnd
	}
	comp.Set("pages", nbt.List{ElemID: elemID, Elems: elems})
	return comp
}

// WrittenBookContentFromNBT decodes a WrittenBookContent from an NBT compound.
func WrittenBookContentFromNBT(comp *nbt.Compound) WrittenBookContent {
	if comp == nil {
		return WrittenBookContent{}
	}
	var out WrittenBookContent
	if tc, ok := persistence.CompoundTag(comp, "title"); ok && tc != nil {
		raw, _ := persistence.StringTag(tc, "raw")
		filt, hasFilt := persistence.StringTag(tc, "filtered")
		out.Title = FilterableString{Raw: raw, Filtered: filt, HasFiltered: hasFilt}
	} else if ts, ok := persistence.StringTag(comp, "title"); ok {
		out.Title = FilterableString{Raw: ts}
	}
	out.Author, _ = persistence.StringTag(comp, "author")
	out.Generation, _ = persistence.IntTag(comp, "generation")
	if rb, ok := persistence.ByteTag(comp, "resolved"); ok {
		out.Resolved = rb != 0
	}
	if list, ok := persistence.ListTag(comp, "pages"); ok {
		for _, elem := range list.Elems {
			switch v := elem.(type) {
			case nbt.String:
				out.Pages = append(out.Pages, FilterableComponent{Raw: DecodeChatComponentTagCompat(v)})
			case *nbt.Compound:
				if v == nil {
					continue
				}
				if v.Len() == 1 {
					if inner, isWrap := v.Get(""); isWrap {
						out.Pages = append(out.Pages, FilterableComponent{Raw: DecodeChatComponentTagCompat(inner)})
						continue
					}
				}
				if rawTag, hasRaw := v.Get("raw"); hasRaw {
					fc := FilterableComponent{
						Raw: DecodeChatComponentTagCompat(rawTag),
					}
					if filtTag, hasFilt := v.Get("filtered"); hasFilt {
						fc.HasFiltered = true
						fc.Filtered = DecodeChatComponentTagCompat(filtTag)
					}
					out.Pages = append(out.Pages, fc)
				} else {
					out.Pages = append(out.Pages, FilterableComponent{Raw: ChatComponentFromNBT(v)})
				}
			}
		}
	}
	return out
}
