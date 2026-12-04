// Vehicle container inventory API (chest/hopper minecarts and chest boats),
// NBT serialization, and atomic disk persistence.
package server

import (
	"os"
	"path/filepath"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// --- Vehicle Container Inventory API (4 & 5: Chest Minecart, Hopper Minecart, Chest Boat) ---

// VehicleContainerSlotCount returns the inventory slot count for a container
// vehicle (27 for `minecraft:chest_minecart` and `*_chest_boat`, 5 for
// `minecraft:hopper_minecart`, or 0 for non-container vehicles).
func (s *Server) VehicleContainerSlotCount(entityID int32) int {
	st, ok := s.VehicleStateByID(entityID)
	if !ok {
		return 0
	}
	switch {
	case st.TypeName == EntityTypeHopperMinecart:
		return HopperMinecartSlotCount
	case st.TypeName == EntityTypeChestMinecart || IsChestBoatEntity(st.TypeName):
		return VehicleChestSlotCount
	default:
		return 0
	}
}

// VehicleContainerSlots returns a copy of all 27 inventory slots of a vehicle.
func (s *Server) VehicleContainerSlots(entityID int32) [VehicleChestSlotCount]world.ItemStack {
	st, ok := s.VehicleStateByID(entityID)
	if !ok {
		return [VehicleChestSlotCount]world.ItemStack{}
	}
	return st.Items
}

// VehicleContainerSlot returns a single slot from a container vehicle's inventory.
func (s *Server) VehicleContainerSlot(entityID int32, slot int) world.ItemStack {
	st, ok := s.VehicleStateByID(entityID)
	if !ok || slot < 0 || slot >= s.VehicleContainerSlotCount(entityID) {
		return world.ItemStack{}
	}
	return st.Items[slot]
}

// SetVehicleContainerSlot updates a single slot in a container vehicle's inventory.
func (s *Server) SetVehicleContainerSlot(entityID int32, slot int, stack world.ItemStack) bool {
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return false
	}
	maxSlots := VehicleChestSlotCount
	if st.TypeName == EntityTypeHopperMinecart {
		maxSlots = HopperMinecartSlotCount
	} else if st.TypeName != EntityTypeChestMinecart && !IsChestBoatEntity(st.TypeName) {
		return false
	}
	if slot < 0 || slot >= maxSlots {
		return false
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if stack.IsEmpty() {
		st.Items[slot] = world.ItemStack{}
	} else {
		st.Items[slot] = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}
	mgr.mu.Unlock()
	s.refreshVehicleDetectorRailComparators(entityID)
	return true
}

// AddItemToVehicleInventory merges stack into a container vehicle's inventory
// (0..slotCount-1) and returns the number of items added.
func (s *Server) AddItemToVehicleInventory(entityID int32, stack world.ItemStack) int32 {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return 0
	}
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return 0
	}
	slotCount := VehicleChestSlotCount
	if st.TypeName == EntityTypeHopperMinecart {
		slotCount = HopperMinecartSlotCount
	} else if st.TypeName != EntityTypeChestMinecart && !IsChestBoatEntity(st.TypeName) {
		return 0
	}

	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		return 0
	}
	maxStack := MaxItemStackSize
	if IsDamageableItem(stack.ResolvedID()) {
		maxStack = 1
	}

	mgr := s.vehicleManager()
	mgr.mu.Lock()

	remaining := stack.Count
	var added int32
	// Pass 1: stack onto existing matching slots.
	for i := 0; i < slotCount && remaining > 0; i++ {
		cur := st.Items[i]
		if !cur.IsEmpty() && cur.ResolvedItemID() == itemID && cur.Count < maxStack {
			space := maxStack - cur.Count
			take := remaining
			if take > space {
				take = space
			}
			st.Items[i].Count += take
			remaining -= take
			added += take
		}
	}
	// Pass 2: place into empty slots.
	for i := 0; i < slotCount && remaining > 0; i++ {
		if st.Items[i].IsEmpty() {
			take := remaining
			if take > maxStack {
				take = maxStack
			}
			st.Items[i] = world.NewItemStack(itemID, take)
			remaining -= take
			added += take
		}
	}
	mgr.mu.Unlock()
	if added > 0 {
		s.refreshVehicleDetectorRailComparators(entityID)
	}
	return added
}

// --- NBT Serialization & Persistence (7) ---

// WriteVehicleToNBT serializes a VehicleState and its world coordinates to an NBT Compound.
func (s *Server) WriteVehicleToNBT(entityID int32) (*nbt.Compound, bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return nil, false
	}
	ent := s.entities.Get(entityID)
	st, ok := s.VehicleStateByID(entityID)
	if ent == nil || !ok {
		return nil, false
	}

	c := nbt.NewCompound().
		Set("id", nbt.String(st.TypeName)).
		Set("Dimension", nbt.String(ent.EffectiveDimension())).
		Set("Pos", nbt.List{
			ElemID: nbt.TagDouble,
			Elems:  []nbt.Tag{nbt.Double(ent.X), nbt.Double(ent.Y), nbt.Double(ent.Z)},
		}).
		Set("Motion", nbt.List{
			ElemID: nbt.TagDouble,
			Elems: []nbt.Tag{
				nbt.Double(float64(ent.VelocityX) / 8000.0),
				nbt.Double(float64(ent.VelocityY) / 8000.0),
				nbt.Double(float64(ent.VelocityZ) / 8000.0),
			},
		}).
		Set("Rotation", nbt.List{
			ElemID: nbt.TagFloat,
			Elems:  []nbt.Tag{nbt.Float(ent.Yaw), nbt.Float(ent.Pitch)},
		})

	if st.CustomName != "" {
		c.Set("CustomName", nbt.String(st.CustomName))
	}
	if st.TypeName == EntityTypeFurnaceMinecart {
		c.Set("Fuel", nbt.Short(int16(st.Fuel)))
		c.Set("PushX", nbt.Double(st.PushX))
		c.Set("PushZ", nbt.Double(st.PushZ))
	}
	if st.TypeName == EntityTypeTNTMinecart {
		c.Set("TNTFuse", nbt.Int(int32(st.FuseTicks)))
	}
	if st.TypeName == EntityTypeHopperMinecart {
		var enabledByte int8
		if st.HopperEnabled {
			enabledByte = 1
		}
		c.Set("Enabled", nbt.Byte(enabledByte))
		c.Set("TransferCooldown", nbt.Int(int32(st.TransferCooldown)))
	}
	if IsContainerVehicleEntity(st.TypeName) {
		slotCount := VehicleChestSlotCount
		if st.TypeName == EntityTypeHopperMinecart {
			slotCount = HopperMinecartSlotCount
		}
		var itemElems []nbt.Tag
		for i := 0; i < slotCount; i++ {
			stack := st.Items[i]
			if stack.IsEmpty() || stack.Count <= 0 {
				continue
			}
			ic := nbt.NewCompound().
				Set("Slot", nbt.Byte(int8(i))).
				Set("id", nbt.String(stack.ResolvedID())).
				Set("count", nbt.Int(stack.Count))
			itemElems = append(itemElems, ic)
		}
		c.Set("Items", nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  itemElems,
		})
	}
	return c, true
}

// SpawnVehicleFromNBT deserializes a vehicle entity from an NBT Compound and
// spawns it in the world.
func (s *Server) SpawnVehicleFromNBT(c *nbt.Compound) (int32, bool) {
	if s == nil || s.entities == nil || c == nil {
		return 0, false
	}
	idTag, ok := c.Get("id")
	if !ok {
		return 0, false
	}
	typeStr, ok := idTag.(nbt.String)
	if !ok {
		return 0, false
	}
	typeName := canonicalResourceName(string(typeStr))
	if !IsVehicleEntity(typeName) {
		return 0, false
	}

	dim := world.DimensionOverworld
	if dt, ok := c.Get("Dimension"); ok {
		if ds, ok := dt.(nbt.String); ok && string(ds) != "" {
			dim = world.NormalizeDimension(string(ds))
		}
	}

	var x, y, z float64
	if pt, ok := c.Get("Pos"); ok {
		if pl, ok := pt.(nbt.List); ok && len(pl.Elems) >= 3 {
			if d0, ok := pl.Elems[0].(nbt.Double); ok {
				x = float64(d0)
			}
			if d1, ok := pl.Elems[1].(nbt.Double); ok {
				y = float64(d1)
			}
			if d2, ok := pl.Elems[2].(nbt.Double); ok {
				z = float64(d2)
			}
		}
	}

	var vx, vy, vz float64
	if mt, ok := c.Get("Motion"); ok {
		if ml, ok := mt.(nbt.List); ok && len(ml.Elems) >= 3 {
			if d0, ok := ml.Elems[0].(nbt.Double); ok {
				vx = float64(d0)
			}
			if d1, ok := ml.Elems[1].(nbt.Double); ok {
				vy = float64(d1)
			}
			if d2, ok := ml.Elems[2].(nbt.Double); ok {
				vz = float64(d2)
			}
		}
	}

	var yaw, pitch float32
	if rt, ok := c.Get("Rotation"); ok {
		if rl, ok := rt.(nbt.List); ok && len(rl.Elems) >= 2 {
			if f0, ok := rl.Elems[0].(nbt.Float); ok {
				yaw = float32(f0)
			}
			if f1, ok := rl.Elems[1].(nbt.Float); ok {
				pitch = float32(f1)
			}
		}
	}

	entityID, _ := s.SpawnVehicle(dim, typeName, x, y, z, yaw)
	if entityID == 0 {
		return 0, false
	}
	s.entities.Update(entityID, func(e *world.Entity) {
		e.Pitch = pitch
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})

	st := s.ensureVehicleState(entityID)
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if cn, ok := c.Get("CustomName"); ok {
		if cs, ok := cn.(nbt.String); ok {
			st.CustomName = string(cs)
		}
	}
	if ft, ok := c.Get("Fuel"); ok {
		if fs, ok := ft.(nbt.Short); ok {
			st.Fuel = int(fs)
		}
	}
	if px, ok := c.Get("PushX"); ok {
		if pd, ok := px.(nbt.Double); ok {
			st.PushX = float64(pd)
		}
	}
	if pz, ok := c.Get("PushZ"); ok {
		if pd, ok := pz.(nbt.Double); ok {
			st.PushZ = float64(pd)
		}
	}
	if fuseTag, ok := c.Get("TNTFuse"); ok {
		if fi, ok := fuseTag.(nbt.Int); ok {
			st.FuseTicks = int(fi)
		}
	}
	if enTag, ok := c.Get("Enabled"); ok {
		if eb, ok := enTag.(nbt.Byte); ok {
			st.HopperEnabled = eb != 0
		}
	}
	if tcTag, ok := c.Get("TransferCooldown"); ok {
		if ti, ok := tcTag.(nbt.Int); ok {
			st.TransferCooldown = int(ti)
		}
	}
	if itTag, ok := c.Get("Items"); ok {
		if il, ok := itTag.(nbt.List); ok {
			for _, elem := range il.Elems {
				ic, ok := elem.(*nbt.Compound)
				if !ok || ic == nil {
					continue
				}
				slotTag, okS := ic.Get("Slot")
				idTag, okI := ic.Get("id")
				cntTag, okC := ic.Get("count")
				if !okS || !okI || !okC {
					continue
				}
				slotIdx := int(slotTag.(nbt.Byte))
				itemID := string(idTag.(nbt.String))
				var count int32
				switch cv := cntTag.(type) {
				case nbt.Int:
					count = int32(cv)
				case nbt.Byte:
					count = int32(cv)
				}
				if slotIdx >= 0 && slotIdx < VehicleChestSlotCount && count > 0 {
					st.Items[slotIdx] = world.NewNamedItemStack(itemID, count)
				}
			}
		}
	}
	mgr.mu.Unlock()
	return entityID, true
}

// SaveVehiclesFile persists all active vehicles to <WorldDir>/data/vehicles.dat.
func (s *Server) SaveVehiclesFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	dir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	ids := make([]int32, 0, len(mgr.vehicles))
	for id := range mgr.vehicles {
		ids = append(ids, id)
	}
	mgr.mu.Unlock()

	elems := make([]nbt.Tag, 0, len(ids))
	for _, id := range ids {
		if comp, ok := s.WriteVehicleToNBT(id); ok && comp != nil {
			elems = append(elems, comp)
		}
	}
	root := nbt.NewCompound().Set("Vehicles", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	})
	return writeFileAtomic(filepath.Join(dir, "vehicles.dat"), nbt.Marshal(root), 0o644)
}

// LoadVehiclesFile restores saved vehicles from <WorldDir>/data/vehicles.dat.
func (s *Server) LoadVehiclesFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.WorldDir, "data", "vehicles.dat"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	rootTag, err := nbt.Unmarshal(raw)
	if err != nil || rootTag == nil {
		return err
	}
	root, ok := rootTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	listTag, ok := root.Get("Vehicles")
	if !ok {
		return nil
	}
	list, ok := listTag.(nbt.List)
	if !ok {
		return nil
	}
	for _, elem := range list.Elems {
		if comp, ok := elem.(*nbt.Compound); ok && comp != nil {
			s.SpawnVehicleFromNBT(comp)
		}
	}
	return nil
}
