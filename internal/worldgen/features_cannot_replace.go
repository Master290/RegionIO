package worldgen

import (
	"fmt"
	"slices"
)

// FeaturesCannotReplace returns the block names in
// #minecraft:features_cannot_replace from the embedded feature datapack
// archive. Features guard their writes through Feature.safeSetBlock with this
// tag: an existing state in the tag stays, an existing state outside it may be
// replaced.
func FeaturesCannotReplace() ([]string, error) {
	fs, err := LoadFeatureSet()
	if err != nil {
		return nil, err
	}
	vals, ok := fs.BlockTags["minecraft:features_cannot_replace"]
	if !ok {
		return nil, fmt.Errorf("worldgen: missing block tag minecraft:features_cannot_replace")
	}
	return slices.Clone(vals), nil
}
