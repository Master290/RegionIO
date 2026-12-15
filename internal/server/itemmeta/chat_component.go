package itemmeta

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/persistence"
)

// Vanilla 26.1.2 ChatFormatting color indices (0..15 for the 16 standard colors,
// 21 for reset).
const (
	ChatColorBlack       int32 = 0
	ChatColorDarkBlue    int32 = 1
	ChatColorDarkGreen   int32 = 2
	ChatColorDarkAqua    int32 = 3
	ChatColorDarkRed     int32 = 4
	ChatColorDarkPurple  int32 = 5
	ChatColorGold        int32 = 6
	ChatColorGray        int32 = 7
	ChatColorDarkGray    int32 = 8
	ChatColorBlue        int32 = 9
	ChatColorGreen       int32 = 10
	ChatColorAqua        int32 = 11
	ChatColorRed         int32 = 12
	ChatColorLightPurple int32 = 13
	ChatColorYellow      int32 = 14
	ChatColorWhite       int32 = 15
	ChatColorReset       int32 = 21
)

var chatColorNamesByID = map[int32]string{
	ChatColorBlack:       "black",
	ChatColorDarkBlue:    "dark_blue",
	ChatColorDarkGreen:   "dark_green",
	ChatColorDarkAqua:    "dark_aqua",
	ChatColorDarkRed:     "dark_red",
	ChatColorDarkPurple:  "dark_purple",
	ChatColorGold:        "gold",
	ChatColorGray:        "gray",
	ChatColorDarkGray:    "dark_gray",
	ChatColorBlue:        "blue",
	ChatColorGreen:       "green",
	ChatColorAqua:        "aqua",
	ChatColorRed:         "red",
	ChatColorLightPurple: "light_purple",
	ChatColorYellow:      "yellow",
	ChatColorWhite:       "white",
	ChatColorReset:       "reset",
}

var chatColorIDsByName = map[string]int32{
	"black":        ChatColorBlack,
	"dark_blue":    ChatColorDarkBlue,
	"dark_green":   ChatColorDarkGreen,
	"dark_aqua":    ChatColorDarkAqua,
	"dark_red":     ChatColorDarkRed,
	"dark_purple":  ChatColorDarkPurple,
	"gold":         ChatColorGold,
	"gray":         ChatColorGray,
	"dark_gray":    ChatColorDarkGray,
	"blue":         ChatColorBlue,
	"green":        ChatColorGreen,
	"aqua":         ChatColorAqua,
	"red":          ChatColorRed,
	"light_purple": ChatColorLightPurple,
	"yellow":       ChatColorYellow,
	"white":        ChatColorWhite,
	"reset":        ChatColorReset,
}

// ChatColorID returns the numeric ChatFormatting ID (0..15 or 21 for reset) for
// a named chat color.
func ChatColorID(name string) (int32, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	id, ok := chatColorIDsByName[key]
	return id, ok
}

// ChatColorName returns the canonical lowercase name for a ChatFormatting ID.
func ChatColorName(id int32) string {
	if name, ok := chatColorNamesByID[id]; ok {
		return name
	}
	return "reset"
}

// NormalizeChatColor validates a named chat color or hex color (#RRGGBB).
func NormalizeChatColor(color string) (string, bool) {
	trimmed := strings.TrimSpace(color)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if _, ok := chatColorIDsByName[lower]; ok {
		return lower, true
	}
	if len(trimmed) == 7 && trimmed[0] == '#' {
		for i := 1; i < 7; i++ {
			c := trimmed[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return "", false
			}
		}
		return strings.ToUpper(trimmed), true
	}
	return "", false
}

// ChatScoreRef represents a score component reference {"score":{"name":"...","objective":"..."}}.
type ChatScoreRef struct {
	Name      string `json:"name"`
	Objective string `json:"objective"`
}

// ChatComponent represents a Minecraft rich text component (plain text,
// translation, score, selector, extras, and styling) convertible to both
// network NBT (ComponentSerialization) and JSON (/tellraw, /title, scoreboard.dat).
type ChatComponent struct {
	Text          string          `json:"text,omitempty"`
	Translate     string          `json:"translate,omitempty"`
	With          []ChatComponent `json:"with,omitempty"`
	Score         *ChatScoreRef   `json:"score,omitempty"`
	Selector      string          `json:"selector,omitempty"`
	Extra         []ChatComponent `json:"extra,omitempty"`
	Color         string          `json:"color,omitempty"`
	Bold          *bool           `json:"bold,omitempty"`
	Italic        *bool           `json:"italic,omitempty"`
	Underlined    *bool           `json:"underlined,omitempty"`
	Strikethrough *bool           `json:"strikethrough,omitempty"`
	Obfuscated    *bool           `json:"obfuscated,omitempty"`
	Insertion     string          `json:"insertion,omitempty"`
}

// TextComponent constructs a literal text component.
func TextComponent(text string) ChatComponent {
	return ChatComponent{Text: text}
}

// ColoredTextComponent constructs a literal text component with a named or hex color.
func ColoredTextComponent(text, color string) ChatComponent {
	return ChatComponent{Text: text, Color: color}
}

// TranslationComponent constructs a translatable component with optional arguments.
func TranslationComponent(key string, with ...ChatComponent) ChatComponent {
	return ChatComponent{
		Translate: key,
		With:      with,
	}
}

// IsEmpty reports whether the component has no text, translation, score,
// selector, or extra children.
func (c ChatComponent) IsEmpty() bool {
	return c.Text == "" && c.Translate == "" && c.Score == nil && c.Selector == "" && len(c.Extra) == 0
}

// hasStyleOrChildren reports whether the component needs a full NBT compound
// instead of a bare nbt.String tag.
func (c ChatComponent) hasStyleOrChildren() bool {
	return c.Translate != "" ||
		len(c.With) > 0 ||
		c.Score != nil ||
		c.Selector != "" ||
		len(c.Extra) > 0 ||
		c.Color != "" ||
		c.Bold != nil ||
		c.Italic != nil ||
		c.Underlined != nil ||
		c.Strikethrough != nil ||
		c.Obfuscated != nil ||
		c.Insertion != ""
}

// ToNBT converts the ChatComponent into a network NBT Tag matching 26.1.2
// ComponentSerialization.TRUSTED_STREAM_CODEC. Simple unstyled text components
// serialize as nbt.String; styled or complex components serialize as *nbt.Compound.
func (c ChatComponent) ToNBT() nbt.Tag {
	if !c.hasStyleOrChildren() {
		return nbt.String(c.Text)
	}
	comp := nbt.NewCompound()
	if c.Translate != "" {
		comp.Set("type", nbt.String("translatable"))
		comp.Set("translate", nbt.String(c.Translate))
		if len(c.With) > 0 {
			elems := make([]nbt.Tag, 0, len(c.With))
			for _, w := range c.With {
				elems = append(elems, w.toNBTCompound())
			}
			comp.Set("with", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
		}
		if c.Text != "" {
			comp.Set("fallback", nbt.String(c.Text))
		}
	} else if c.Score != nil {
		comp.Set("type", nbt.String("score"))
		sc := nbt.NewCompound()
		sc.Set("name", nbt.String(c.Score.Name))
		sc.Set("objective", nbt.String(c.Score.Objective))
		comp.Set("score", sc)
	} else if c.Selector != "" {
		comp.Set("type", nbt.String("selector"))
		comp.Set("selector", nbt.String(c.Selector))
	} else {
		comp.Set("type", nbt.String("text"))
		comp.Set("text", nbt.String(c.Text))
	}

	if c.Color != "" {
		comp.Set("color", nbt.String(c.Color))
	}
	if c.Bold != nil {
		comp.Set("bold", persistence.BoolByte(*c.Bold))
	}
	if c.Italic != nil {
		comp.Set("italic", persistence.BoolByte(*c.Italic))
	}
	if c.Underlined != nil {
		comp.Set("underlined", persistence.BoolByte(*c.Underlined))
	}
	if c.Strikethrough != nil {
		comp.Set("strikethrough", persistence.BoolByte(*c.Strikethrough))
	}
	if c.Obfuscated != nil {
		comp.Set("obfuscated", persistence.BoolByte(*c.Obfuscated))
	}
	if c.Insertion != "" {
		comp.Set("insertion", nbt.String(c.Insertion))
	}
	if len(c.Extra) > 0 {
		elems := make([]nbt.Tag, 0, len(c.Extra))
		for _, ex := range c.Extra {
			elems = append(elems, ex.toNBTCompound())
		}
		comp.Set("extra", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	}
	return comp
}

func (c ChatComponent) toNBTCompound() *nbt.Compound {
	tag := c.ToNBT()
	if comp, ok := tag.(*nbt.Compound); ok {
		return comp
	}
	comp := nbt.NewCompound()
	comp.Set("type", nbt.String("text"))
	comp.Set("text", nbt.String(c.Text))
	return comp
}

// MarshalNBT encodes the ChatComponent as an unnamed root NBT tag for the wire.
func (c ChatComponent) MarshalNBT() []byte {
	return nbt.Marshal(c.ToNBT())
}

// ChatComponentFromNBT decodes a ChatComponent from a network NBT Tag.
func ChatComponentFromNBT(tag nbt.Tag) ChatComponent {
	switch v := tag.(type) {
	case nbt.String:
		return TextComponent(string(v))
	case *nbt.Compound:
		if v == nil {
			return TextComponent("")
		}
		if v.Len() == 1 {
			if inner, ok := v.Get(""); ok {
				return ChatComponentFromNBT(inner)
			}
		}
		var out ChatComponent
		if s, ok := persistence.StringTag(v, "text"); ok {
			out.Text = s
		}
		if s, ok := persistence.StringTag(v, "translate"); ok {
			out.Translate = s
		}
		if s, ok := persistence.StringTag(v, "selector"); ok {
			out.Selector = s
		}
		if scTag, ok := v.Get("score"); ok {
			if scComp, ok := scTag.(*nbt.Compound); ok && scComp != nil {
				name, _ := persistence.StringTag(scComp, "name")
				obj, _ := persistence.StringTag(scComp, "objective")
				out.Score = &ChatScoreRef{Name: name, Objective: obj}
			}
		}
		if withTag, ok := v.Get("with"); ok {
			if list, ok := withTag.(nbt.List); ok {
				for _, elem := range list.Elems {
					out.With = append(out.With, ChatComponentFromNBT(elem))
				}
			}
		}
		if extraTag, ok := v.Get("extra"); ok {
			if list, ok := extraTag.(nbt.List); ok {
				for _, elem := range list.Elems {
					out.Extra = append(out.Extra, ChatComponentFromNBT(elem))
				}
			}
		}
		if col, ok := persistence.StringTag(v, "color"); ok {
			out.Color = col
		}
		if b, ok := getNBTByteBool(v, "bold"); ok {
			out.Bold = &b
		}
		if b, ok := getNBTByteBool(v, "italic"); ok {
			out.Italic = &b
		}
		if b, ok := getNBTByteBool(v, "underlined"); ok {
			out.Underlined = &b
		}
		if b, ok := getNBTByteBool(v, "strikethrough"); ok {
			out.Strikethrough = &b
		}
		if b, ok := getNBTByteBool(v, "obfuscated"); ok {
			out.Obfuscated = &b
		}
		if ins, ok := persistence.StringTag(v, "insertion"); ok {
			out.Insertion = ins
		}
		return out
	default:
		return TextComponent("")
	}
}

func getNBTByteBool(c *nbt.Compound, key string) (bool, bool) {
	if c == nil {
		return false, false
	}
	t, ok := c.Get(key)
	if !ok {
		return false, false
	}
	if b, ok := t.(nbt.Byte); ok {
		return b != 0, true
	}
	return false, false
}

// EncodeChatComponentsNBTList encodes a slice of ChatComponents into a 26.1.2
// ComponentSerialization.CODEC.listOf() NBT List, matching ListTag.wrapIfNeeded.
func EncodeChatComponentsNBTList(comps []ChatComponent) nbt.List {
	if len(comps) == 0 {
		return nbt.List{ElemID: nbt.TagEnd}
	}
	rawTags := make([]nbt.Tag, len(comps))
	hasCompound := false
	for i, c := range comps {
		t := c.ToNBT()
		if _, ok := t.(*nbt.Compound); ok {
			hasCompound = true
		}
		rawTags[i] = t
	}
	if !hasCompound {
		return nbt.List{ElemID: nbt.TagString, Elems: rawTags}
	}
	wrapped := make([]nbt.Tag, len(rawTags))
	for i, t := range rawTags {
		if comp, ok := t.(*nbt.Compound); ok && comp != nil {
			if comp.Len() == 1 {
				if _, isWrap := comp.Get(""); isWrap {
					wrapped[i] = nbt.NewCompound().Set("", comp)
					continue
				}
			}
			wrapped[i] = comp
			continue
		}
		wrapped[i] = nbt.NewCompound().Set("", t)
	}
	return nbt.List{ElemID: nbt.TagCompound, Elems: wrapped}
}

// DecodeChatComponentTagCompat decodes a 26.1.2 ComponentSerialization.CODEC NBT tag
// (String or Compound, including {"": inner} ListTag wrappers), while remaining
// backward-compatible with legacy JSON-serialized component strings.
func DecodeChatComponentTagCompat(tag nbt.Tag) ChatComponent {
	switch v := tag.(type) {
	case *nbt.Compound:
		return ChatComponentFromNBT(v)
	case nbt.String:
		s := string(v)
		trimmed := strings.TrimSpace(s)
		if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
			(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) ||
			(len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') {
			return ParseChatComponentOrText(trimmed)
		}
		return TextComponent(s)
	default:
		return TextComponent("")
	}
}

// ReadAnonymousNBTTag reads one network-format (unnamed root) NBT tag from r,
// advancing r by the exact byte length of the tag.
func ReadAnonymousNBTTag(r *protocol.Reader) (nbt.Tag, error) {
	id, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if id == nbt.TagEnd {
		return nil, nil
	}
	var buf bytes.Buffer
	buf.WriteByte(id)
	if err := copyNBTPayload(r, &buf, id, 0); err != nil {
		return nil, err
	}
	return nbt.Unmarshal(buf.Bytes())
}

func copyNBTBytes(r *protocol.Reader, buf *bytes.Buffer, n int) error {
	if n < 0 || r.Remaining() < n {
		return protocol.ErrShortBuffer
	}
	for i := 0; i < n; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		buf.WriteByte(b)
	}
	return nil
}

func copyNBTPayload(r *protocol.Reader, buf *bytes.Buffer, id byte, depth int) error {
	if depth > 512 {
		return errors.New("nbt: nesting exceeds limit")
	}
	switch id {
	case nbt.TagByte:
		return copyNBTBytes(r, buf, 1)
	case nbt.TagShort:
		return copyNBTBytes(r, buf, 2)
	case nbt.TagInt, nbt.TagFloat:
		return copyNBTBytes(r, buf, 4)
	case nbt.TagLong, nbt.TagDouble:
		return copyNBTBytes(r, buf, 8)
	case nbt.TagByteArray:
		var hdr [4]byte
		for i := 0; i < 4; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return err
			}
			hdr[i] = b
		}
		buf.Write(hdr[:])
		count := int(int32(binary.BigEndian.Uint32(hdr[:])))
		return copyNBTBytes(r, buf, count)
	case nbt.TagString:
		var hdr [2]byte
		for i := 0; i < 2; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return err
			}
			hdr[i] = b
		}
		buf.Write(hdr[:])
		strLen := int(binary.BigEndian.Uint16(hdr[:]))
		return copyNBTBytes(r, buf, strLen)
	case nbt.TagIntArray:
		var hdr [4]byte
		for i := 0; i < 4; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return err
			}
			hdr[i] = b
		}
		buf.Write(hdr[:])
		count := int(int32(binary.BigEndian.Uint32(hdr[:])))
		if count < 0 {
			return protocol.ErrShortBuffer
		}
		return copyNBTBytes(r, buf, count*4)
	case nbt.TagLongArray:
		var hdr [4]byte
		for i := 0; i < 4; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return err
			}
			hdr[i] = b
		}
		buf.Write(hdr[:])
		count := int(int32(binary.BigEndian.Uint32(hdr[:])))
		if count < 0 {
			return protocol.ErrShortBuffer
		}
		return copyNBTBytes(r, buf, count*8)
	case nbt.TagList:
		elemID, err := r.ReadByte()
		if err != nil {
			return err
		}
		buf.WriteByte(elemID)
		var hdr [4]byte
		for i := 0; i < 4; i++ {
			b, err := r.ReadByte()
			if err != nil {
				return err
			}
			hdr[i] = b
		}
		buf.Write(hdr[:])
		count := int(int32(binary.BigEndian.Uint32(hdr[:])))
		if count < 0 {
			return protocol.ErrShortBuffer
		}
		for i := 0; i < count; i++ {
			if err := copyNBTPayload(r, buf, elemID, depth+1); err != nil {
				return err
			}
		}
		return nil
	case nbt.TagCompound:
		for {
			fieldID, err := r.ReadByte()
			if err != nil {
				return err
			}
			buf.WriteByte(fieldID)
			if fieldID == nbt.TagEnd {
				return nil
			}
			var hdr [2]byte
			for i := 0; i < 2; i++ {
				b, err := r.ReadByte()
				if err != nil {
					return err
				}
				hdr[i] = b
			}
			buf.Write(hdr[:])
			nameLen := int(binary.BigEndian.Uint16(hdr[:]))
			if err := copyNBTBytes(r, buf, nameLen); err != nil {
				return err
			}
			if err := copyNBTPayload(r, buf, fieldID, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("nbt: unknown tag id 0x%02x", id)
	}
}

// ReadChatComponentNBT reads an unnamed root NBT tag from r and converts it to
// a ChatComponent.
func ReadChatComponentNBT(r *protocol.Reader) (ChatComponent, error) {
	tag, err := ReadAnonymousNBTTag(r)
	if err != nil {
		return ChatComponent{}, err
	}
	return ChatComponentFromNBT(tag), nil
}

// ParseChatComponentJSON parses a Minecraft JSON chat component (string, object,
// or array of components) as used by /tellraw, /title, /team, and scoreboard.dat.
func ParseChatComponentJSON(raw string) (ChatComponent, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return TextComponent(""), nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return ChatComponent{}, fmt.Errorf("invalid chat component JSON: %w", err)
	}
	return chatComponentFromJSONValue(parsed)
}

// ParseChatComponentOrText parses raw as a JSON chat component if valid JSON,
// or falls back to a literal TextComponent(raw) for convenience in commands.
func ParseChatComponentOrText(raw string) ChatComponent {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return TextComponent("")
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "\"") {
		if comp, err := ParseChatComponentJSON(trimmed); err == nil {
			return comp
		}
	}
	return TextComponent(trimmed)
}

func chatComponentFromJSONValue(val any) (ChatComponent, error) {
	switch v := val.(type) {
	case string:
		return TextComponent(v), nil
	case float64:
		if v == math.Trunc(v) {
			return TextComponent(fmt.Sprintf("%.0f", v)), nil
		}
		return TextComponent(fmt.Sprintf("%g", v)), nil
	case bool:
		if v {
			return TextComponent("true"), nil
		}
		return TextComponent("false"), nil
	case []any:
		if len(v) == 0 {
			return TextComponent(""), nil
		}
		first, err := chatComponentFromJSONValue(v[0])
		if err != nil {
			return ChatComponent{}, err
		}
		for i := 1; i < len(v); i++ {
			child, err := chatComponentFromJSONValue(v[i])
			if err != nil {
				return ChatComponent{}, err
			}
			first.Extra = append(first.Extra, child)
		}
		return first, nil
	case map[string]any:
		var out ChatComponent
		if t, ok := v["text"].(string); ok {
			out.Text = t
		}
		if tr, ok := v["translate"].(string); ok {
			out.Translate = tr
		}
		if sel, ok := v["selector"].(string); ok {
			out.Selector = sel
		}
		if scMap, ok := v["score"].(map[string]any); ok {
			name, _ := scMap["name"].(string)
			obj, _ := scMap["objective"].(string)
			out.Score = &ChatScoreRef{Name: name, Objective: obj}
		}
		if withRaw, ok := v["with"].([]any); ok {
			for _, item := range withRaw {
				wc, err := chatComponentFromJSONValue(item)
				if err != nil {
					return ChatComponent{}, err
				}
				out.With = append(out.With, wc)
			}
		}
		if extraRaw, ok := v["extra"].([]any); ok {
			for _, item := range extraRaw {
				ec, err := chatComponentFromJSONValue(item)
				if err != nil {
					return ChatComponent{}, err
				}
				out.Extra = append(out.Extra, ec)
			}
		}
		if col, ok := v["color"].(string); ok {
			if norm, valid := NormalizeChatColor(col); valid {
				out.Color = norm
			} else {
				out.Color = col
			}
		}
		if b, ok := v["bold"].(bool); ok {
			out.Bold = &b
		}
		if b, ok := v["italic"].(bool); ok {
			out.Italic = &b
		}
		if b, ok := v["underlined"].(bool); ok {
			out.Underlined = &b
		}
		if b, ok := v["strikethrough"].(bool); ok {
			out.Strikethrough = &b
		}
		if b, ok := v["obfuscated"].(bool); ok {
			out.Obfuscated = &b
		}
		if ins, ok := v["insertion"].(string); ok {
			out.Insertion = ins
		}
		return out, nil
	default:
		return ChatComponent{}, errors.New("unsupported JSON chat component type")
	}
}

// ToJSON serializes the ChatComponent to its canonical JSON representation.
func (c ChatComponent) ToJSON() string {
	if !c.hasStyleOrChildren() {
		raw, _ := json.Marshal(c.Text)
		return string(raw)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return `{"text":""}`
	}
	return string(raw)
}

var vanillaTranslationTemplates = map[string]string{
	"chat.type.text":                    "<%s> %s",
	"chat.type.emote":                   "* %s %s",
	"chat.type.announcement":            "[%s] %s",
	"commands.message.display.incoming": "%s whispers to you: %s",
	"commands.message.display.outgoing": "You whisper to %s: %s",
	"chat.type.team.text":               "%s <%s> %s",
	"chat.type.team.sent":               "-> %s <%s> %s",
	"multiplayer.player.joined":         "%s joined the game",
	"multiplayer.player.left":           "%s left the game",
	"death.attack.mob":                  "%s was slain by %s",
	"death.attack.player":               "%s was slain by %s",
	"death.attack.arrow":                "%s was shot by %s",
	"death.attack.explosion.player":     "%s was blown up by %s",
	"death.attack.explosion":            "%s blew up",
	"death.fell.accident.generic":       "%s fell from a high place",
	"death.attack.fall":                 "%s hit the ground too hard",
	"death.attack.lava":                 "%s tried to swim in lava",
	"death.attack.inFire":               "%s went up in flames",
	"death.attack.onFire":               "%s burned to death",
	"death.attack.drown":                "%s drowned",
	"death.attack.starve":               "%s starved to death",
	"death.attack.cactus":               "%s was pricked to death",
	"death.attack.magic":                "%s was killed by magic",
	"death.attack.wither":               "%s withered away",
	"death.attack.inWall":               "%s suffocated in a wall",
	"death.attack.flyIntoWall":          "%s experienced kinetic energy",
	"death.attack.fireworks":            "%s went off with a bang",
	"death.attack.fireworks.player":     "%s went off with a bang whilst fighting %s",
	"death.attack.outOfWorld":           "%s fell out of the world",
	"death.attack.generic":              "%s died",
}

// PlainText renders the ChatComponent to a human-readable plain-text string.
func (c ChatComponent) PlainText() string {
	var b strings.Builder
	c.writePlainText(&b)
	return b.String()
}

func (c ChatComponent) writePlainText(b *strings.Builder) {
	if c.Translate != "" {
		if tmpl, ok := vanillaTranslationTemplates[c.Translate]; ok {
			args := make([]any, len(c.With))
			for i, w := range c.With {
				args[i] = w.PlainText()
			}
			b.WriteString(fmt.Sprintf(tmpl, args...))
		} else {
			b.WriteString(c.Translate)
			if len(c.With) > 0 {
				b.WriteByte('(')
				for i, w := range c.With {
					if i > 0 {
						b.WriteString(", ")
					}
					w.writePlainText(b)
				}
				b.WriteByte(')')
			}
		}
	} else {
		b.WriteString(c.Text)
	}
	for _, ex := range c.Extra {
		ex.writePlainText(b)
	}
}
