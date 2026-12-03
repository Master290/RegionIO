package worldgen

import "sync"

var (
	templates     = make(map[string]*Template)
	templatesOnce sync.Once
)

// GetTemplate returns a cached legacy NBT template from the embedded structure
// archive. Retained for the legacy PlaceStructures fallback and
// TestDeduplicatedAssetsLoadFromArchives; production structure replay loads
// templates via EmbeddedStructureTemplate and LoadResolvedTemplate*.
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
