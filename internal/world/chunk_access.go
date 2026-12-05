package world

// LoadedChunk returns the currently resident *Chunk at (cx, cz) in c without
// triggering disk load or terrain generation, or nil if the chunk is not loaded.
func (c *Cache) LoadedChunk(cx, cz int32) *Chunk {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	return ch
}

// LoadedChunkStructureEntities returns a copy of all structural entities on the
// currently loaded chunk (cx, cz), or nil if the chunk is not resident in memory.
func (c *Cache) LoadedChunkStructureEntities(cx, cz int32) []StructureEntity {
	ch := c.LoadedChunk(cx, cz)
	if ch == nil {
		return nil
	}
	return ch.StructureEntities()
}
