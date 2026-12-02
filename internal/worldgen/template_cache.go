package worldgen

import "sync"

var (
	templates     = make(map[string]*Template)
	templatesOnce sync.Once
)

// GetTemplate loads and caches an NBT template from the embedded structure archive.
func GetTemplate(name string) *Template {
	templatesOnce.Do(func() {
		// Preload known templates from the embedded structure archive on first use.
		if raw, err := EmbeddedStructureTemplate("village/plains/houses/plains_small_house_1"); err == nil {
			if t1, err := LoadTemplateBytes(raw); err == nil {
				templates["plains_small_house_1"] = t1
			}
		}
	})
	return templates[name]
}
