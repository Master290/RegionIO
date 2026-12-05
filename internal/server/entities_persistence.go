package server

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

const worldEntitiesFileName = "world_entities.dat"

func (s *Server) worldEntitiesFilePath() string {
	if s == nil {
		return ""
	}
	dir := strings.TrimSpace(s.cfg.WorldDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, worldEntitiesFileName)
}

// isPersistableWorldEntityType reports whether normType (canonical resource ID)
// should be persisted by SaveWorldEntitiesFile / LoadWorldEntitiesFile.
//
// Entity families with dedicated persistence files (Warden, Vehicles,
// Equines/Llamas/WanderingTrader, Villagers, Decorations, Bees, EnderDragon)
// and non-mob / transient entities (players, dropped items, XP orbs,
// projectiles, display/marker entities, TNT, falling blocks, etc.) are
// excluded to guarantee zero duplication across server restarts.
func isPersistableWorldEntityType(normType string) bool {
	if normType == "" || normType == "minecraft:player" {
		return false
	}
	if normType == world.ItemEntityTypeName || normType == world.ExperienceOrbEntityTypeName {
		return false
	}
	if IsVehicleEntity(normType) || IsDecorationEntity(normType) || IsStandardProjectileEntityType(normType) {
		return false
	}
	if IsEquineOrLlamaMob(normType) {
		return false
	}
	switch normType {
	case MobTypeWarden,
		MobTypeVillager,
		MobTypeBee,
		MobTypeWanderingTrader,
		MobTypeEnderDragon:
		return false
	case "minecraft:tnt",
		"minecraft:falling_block",
		"minecraft:lightning_bolt",
		"minecraft:area_effect_cloud",
		"minecraft:evoker_fangs",
		"minecraft:eye_of_ender",
		"minecraft:firework_rocket",
		"minecraft:fishing_bobber",
		"minecraft:shulker_bullet",
		"minecraft:llama_spit",
		"minecraft:dragon_fireball",
		"minecraft:wither_skull",
		"minecraft:small_fireball",
		"minecraft:fireball",
		"minecraft:wind_charge",
		"minecraft:breeze_wind_charge",
		"minecraft:end_crystal",
		"minecraft:marker",
		"minecraft:interaction",
		"minecraft:block_display",
		"minecraft:item_display",
		"minecraft:text_display",
		"minecraft:ominous_item_spawner",
		"minecraft:leash_knot",
		"minecraft:glow_item_frame",
		"minecraft:item_frame",
		"minecraft:painting",
		"minecraft:armor_stand":
		return false
	}
	return true
}

// SetMobCustomNameVisible2612 sets whether entityID's CustomName nameplate is
// always rendered visible above the mob.
func (s *Server) SetMobCustomNameVisible2612(entityID int32, visible bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	if s.entities.Get(entityID) == nil {
		return false
	}
	mgr := s.mobSystemsMgr()
	mgr.mu.Lock()
	st := mgr.getOrCreate(entityID)
	st.CustomNameVisible = visible
	mgr.mu.Unlock()
	return true
}

// GetMobCustomNameVisible2612 reports whether entityID's CustomName nameplate
// is explicitly marked always visible.
func (s *Server) GetMobCustomNameVisible2612(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	mgr := s.mobSystemsMgr()
	mgr.mu.RLock()
	st := mgr.meta[entityID]
	visible := st != nil && st.CustomNameVisible
	mgr.mu.RUnlock()
	return visible
}

func worldEntityEncodeItemCompound(st world.ItemStack) *nbt.Compound {
	if st.IsEmpty() || st.Count <= 0 {
		return nil
	}
	id := st.ResolvedID()
	if id == "" || id == "minecraft:air" {
		return nil
	}
	return nbt.NewCompound().
		Set("id", nbt.String(id)).
		Set("count", nbt.Int(st.Count))
}

func worldEntityDecodeItemCompound(c *nbt.Compound) world.ItemStack {
	if c == nil {
		return world.ItemStack{}
	}
	id := canonicalResourceName(nbtStringField(c, "id"))
	count := nbtIntField(c, "count")
	if id == "" || id == "minecraft:air" || count <= 0 {
		return world.ItemStack{}
	}
	return world.NewNamedItemStack(id, count)
}

func nbtHasKey(c *nbt.Compound, key string) bool {
	if c == nil {
		return false
	}
	_, ok := c.Get(key)
	return ok
}

func nbtByteArray16(c *nbt.Compound, key string) ([16]byte, bool) {
	var out [16]byte
	if c == nil {
		return out, false
	}
	t, ok := c.Get(key)
	if !ok {
		return out, false
	}
	ba, ok := t.(nbt.ByteArray)
	if !ok || len(ba) != 16 {
		return out, false
	}
	copy(out[:], ba)
	return out, out != ([16]byte{})
}

func worldEntityBoolByte(v bool) nbt.Byte {
	if v {
		return 1
	}
	return 0
}

// SaveWorldEntitiesFile atomically persists all living general world mob
// entities (tamed pets, named/persistent mobs, farm animals, ambient mobs,
// golems, shulkers, elder guardians, bosses/minions, and world mobs not owned
// by specialized entity files) to `<WorldDir>/world_entities.dat`.
func (s *Server) SaveWorldEntitiesFile() error {
	if s == nil || s.entities == nil {
		return nil
	}
	path := s.worldEntitiesFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	all := s.entities.AppendAll(nil)
	sort.Slice(all, func(i, j int) bool {
		di, dj := all[i].EffectiveDimension(), all[j].EffectiveDimension()
		if di != dj {
			return di < dj
		}
		if all[i].TypeName != all[j].TypeName {
			return all[i].TypeName < all[j].TypeName
		}
		if all[i].X != all[j].X {
			return all[i].X < all[j].X
		}
		if all[i].Y != all[j].Y {
			return all[i].Y < all[j].Y
		}
		if all[i].Z != all[j].Z {
			return all[i].Z < all[j].Z
		}
		return all[i].ID < all[j].ID
	})

	elems := make([]nbt.Tag, 0, len(all))
	for i := range all {
		e := &all[i]
		if e.IsItem() || e.IsExperienceOrb() || e.IsVehicle() {
			continue
		}
		norm := canonicalResourceName(e.TypeName)
		if !isPersistableWorldEntityType(norm) {
			continue
		}
		hp := s.MobHealth(e.ID)
		if hp <= 0 {
			continue
		}
		maxHP := e.MaxHealth
		if maxHP <= 0 {
			maxHP = ResolveMobMaxHealth(norm)
		}
		if hp > maxHP {
			maxHP = hp
		}

		uuidCopy := make([]byte, 16)
		copy(uuidCopy, e.UUID[:])

		c := nbt.NewCompound().
			Set("Type", nbt.String(norm)).
			Set("UUID", nbt.ByteArray(uuidCopy)).
			Set("Dimension", nbt.String(e.EffectiveDimension())).
			Set("X", nbt.Double(e.X)).
			Set("Y", nbt.Double(e.Y)).
			Set("Z", nbt.Double(e.Z)).
			Set("Yaw", nbt.Float(e.Yaw)).
			Set("Pitch", nbt.Float(e.Pitch)).
			Set("HeadYaw", nbt.Float(e.HeadYaw)).
			Set("OnGround", worldEntityBoolByte(e.OnGround)).
			Set("Health", nbt.Float(hp)).
			Set("MaxHealth", nbt.Float(maxHP))

		if customName := s.GetMobCustomName2612(e.ID); customName != "" {
			c.Set("CustomName", nbt.String(customName))
		}
		if s.GetMobCustomNameVisible2612(e.ID) {
			c.Set("CustomNameVisible", nbt.Byte(1))
		}
		if s.IsMobPersistenceRequired2612(e.ID) {
			c.Set("Persistent", nbt.Byte(1))
		}
		if s.IsMobBaby(e.ID) {
			c.Set("IsBaby", nbt.Byte(1))
			if age := s.MobAge(e.ID); age != 0 {
				c.Set("AgeTicks", nbt.Int(int32(age)))
			}
		}

		// Tamed / sitting / owner state (wolf, cat, parrot).
		if tst, ok := s.GetTamedMobState(e.ID); ok {
			if tst.Tamed {
				c.Set("Tamed", nbt.Byte(1))
			}
			if tst.Sitting {
				c.Set("Sitting", nbt.Byte(1))
			}
			if tst.OwnerUUID != ([16]byte{}) {
				ou := make([]byte, 16)
				copy(ou, tst.OwnerUUID[:])
				c.Set("OwnerUUID", nbt.ByteArray(ou))
			}
			if tst.CollarColor != 0 {
				c.Set("CollarColor", nbt.Int(tst.CollarColor))
			}
		}

		// Species-specific variant, color, size, charged, and companion state.
		switch norm {
		case MobTypeWolf:
			if v := s.WolfVariant(e.ID); v != "" {
				c.Set("WolfVariant", nbt.String(v))
			}
			if sv := s.WolfSoundVariant(e.ID); sv != "" {
				c.Set("WolfSoundVariant", nbt.String(sv))
			}
			if armor := s.WolfArmor(e.ID); !armor.IsEmpty() {
				if ac := worldEntityEncodeItemCompound(armor); ac != nil {
					c.Set("WolfArmor", ac)
				}
			}

		case MobTypeCat:
			if v := s.CatVariant(e.ID); v != "" {
				c.Set("CatVariant", nbt.String(v))
			}
			if sv := s.CatSoundVariant(e.ID); sv != "" {
				c.Set("CatSoundVariant", nbt.String(sv))
			}

		case MobTypeParrot:
			c.Set("ParrotVariant", nbt.Int(s.ParrotVariant(e.ID)))

		case MobTypeFox:
			if fst, ok := s.GetFoxState(e.ID); ok {
				c.Set("FoxVariant", nbt.Int(fst.Variant))
				c.Set("FoxFlags", nbt.Byte(int8(fst.Flags)))
				if (fst.Flags & FoxFlagSitting) != 0 {
					c.Set("Sitting", nbt.Byte(1))
				}
				if len(fst.TrustedUUIDs) > 0 {
					trustedElems := make([]nbt.Tag, 0, len(fst.TrustedUUIDs))
					for _, u := range fst.TrustedUUIDs {
						if u == ([16]byte{}) {
							continue
						}
						uc := make([]byte, 16)
						copy(uc, u[:])
						trustedElems = append(trustedElems, nbt.ByteArray(uc))
					}
					if len(trustedElems) > 0 {
						c.Set("FoxTrustedUUIDs", nbt.List{
							ElemID: nbt.TagByteArray,
							Elems:  trustedElems,
						})
					}
				}
				if hc := worldEntityEncodeItemCompound(fst.HeldItem); hc != nil {
					c.Set("FoxHeldItem", hc)
				}
			}

		case MobTypeAllay:
			if ast, ok := s.GetAllayState(e.ID); ok {
				if ast.HasLikedPlayer && ast.LikedPlayerUUID != ([16]byte{}) {
					lu := make([]byte, 16)
					copy(lu, ast.LikedPlayerUUID[:])
					c.Set("OwnerUUID", nbt.ByteArray(lu))
					c.Set("AllayHasLikedPlayer", nbt.Byte(1))
				}
				if hc := worldEntityEncodeItemCompound(ast.HeldItem); hc != nil {
					c.Set("AllayHeldItem", hc)
				}
				c.Set("AllayCanDuplicate", worldEntityBoolByte(ast.CanDuplicate))
				if ast.DuplicationCooldownTicks > 0 {
					c.Set("AllayDuplicationCooldown", nbt.Int(int32(ast.DuplicationCooldownTicks)))
				}
			}

		case MobTypeOcelot:
			if ost, ok := s.GetOcelotState(e.ID); ok && ost.Trusting {
				c.Set("OcelotTrusting", nbt.Byte(1))
				if ost.TrustedUUID != ([16]byte{}) {
					ou := make([]byte, 16)
					copy(ou, ost.TrustedUUID[:])
					c.Set("OwnerUUID", nbt.ByteArray(ou))
				}
			}

		case MobTypeSheep:
			c.Set("SheepColor", nbt.Byte(int8(s.SheepColor(e.ID))))
			if s.IsSheepSheared(e.ID) {
				c.Set("SheepSheared", nbt.Byte(1))
			}

		case MobTypeSlime, MobTypeMagmaCube:
			if sz := s.SlimeSize(e.ID); sz > 0 {
				c.Set("SlimeSize", nbt.Int(int32(sz)))
			}

		case MobTypePhantom:
			if pst, ok := s.GetPhantomState(e.ID); ok {
				c.Set("PhantomSize", nbt.Int(pst.Size))
			}

		case MobTypeShulker:
			if sst, ok := s.GetShulkerState(e.ID); ok {
				c.Set("ShulkerColor", nbt.Byte(int8(sst.Color)))
				c.Set("ShulkerAttachFace", nbt.Byte(int8(sst.AttachFace)))
				c.Set("ShulkerPeek", nbt.Byte(int8(sst.Peek)))
			}

		case MobTypeFrog:
			if fst, ok := s.GetFrogState(e.ID); ok {
				c.Set("FrogVariant", nbt.Int(fst.Variant))
			}

		case MobTypeAxolotl:
			if ast, ok := s.GetAxolotlState(e.ID); ok {
				c.Set("AxolotlVariant", nbt.Int(ast.Variant))
				if ast.FromBucket {
					c.Set("AxolotlFromBucket", nbt.Byte(1))
				}
			}

		case MobTypeRabbit:
			if rst, ok := s.GetRabbitState(e.ID); ok {
				c.Set("RabbitVariant", nbt.Int(rst.Variant))
			}

		case MobTypePanda:
			if pst, ok := s.GetPandaState(e.ID); ok {
				c.Set("PandaMainGene", nbt.Byte(int8(pst.MainGene)))
				c.Set("PandaHiddenGene", nbt.Byte(int8(pst.HiddenGene)))
			}

		case MobTypeMooshroom:
			c.Set("MooshroomVariant", nbt.Int(s.MooshroomVariant(e.ID)))

		case MobTypeGoat:
			if gst, ok := s.GetGoatState(e.ID); ok {
				c.Set("GoatScreaming", worldEntityBoolByte(gst.IsScreaming))
				c.Set("GoatLeftHorn", worldEntityBoolByte(gst.HasLeftHorn))
				c.Set("GoatRightHorn", worldEntityBoolByte(gst.HasRightHorn))
			}

		case MobTypeCreeper:
			if s.IsCreeperCharged(e.ID) {
				c.Set("CreeperCharged", nbt.Byte(1))
			}

		case MobTypeIronGolem:
			if s.IsIronGolemPlayerCreated(e.ID) {
				c.Set("IronGolemPlayerCreated", nbt.Byte(1))
			}

		case MobTypeCopperGolem:
			if cgst, ok := s.GetCopperGolemState(e.ID); ok {
				c.Set("CopperGolemOxidation", nbt.Byte(int8(cgst.OxidationStage)))
				if cgst.Waxed {
					c.Set("CopperGolemWaxed", nbt.Byte(1))
				}
				if cgst.Pose != "" {
					c.Set("CopperGolemPose", nbt.String(cgst.Pose))
				}
			}
		}

		// Equipment (`mobEquipment` items across all 6 slots).
		var equipElems []nbt.Tag
		for slot := 0; slot < EquipmentSlotCount; slot++ {
			st := s.MobEquipment(e.ID, slot)
			if ic := worldEntityEncodeItemCompound(st); ic != nil {
				ic.Set("Slot", nbt.Byte(int8(slot)))
				equipElems = append(equipElems, ic)
			}
		}
		if len(equipElems) > 0 {
			c.Set("Equipment", nbt.List{
				ElemID: nbt.TagCompound,
				Elems:  equipElems,
			})
		}

		elems = append(elems, c)
	}

	root := nbt.NewCompound().
		Set("Version", nbt.Int(1)).
		Set("Entities", nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  elems,
		})
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// LoadWorldEntitiesFile restores general world mob entities saved by
// SaveWorldEntitiesFile from `<WorldDir>/world_entities.dat`.
// Entities belonging to specialized loader families or whose UUID is already
// present in s.entities are skipped to prevent duplication on restart.
func (s *Server) LoadWorldEntitiesFile() error {
	if s == nil || s.entities == nil {
		return nil
	}
	path := s.worldEntitiesFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	_, parsedTag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	root, ok := parsedTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	list, ok := nbtListTag(root, "Entities")
	if !ok || len(list.Elems) == 0 {
		return nil
	}

	// Track already-loaded entity UUIDs so re-running LoadWorldEntitiesFile or
	// overlapping specialized loaders can never create duplicates.
	existingUUIDs := make(map[[16]byte]struct{})
	for _, existing := range s.entities.AppendAll(nil) {
		if existing.UUID != ([16]byte{}) {
			existingUUIDs[existing.UUID] = struct{}{}
		}
	}

	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		norm := canonicalResourceName(nbtStringField(comp, "Type"))
		if !isPersistableWorldEntityType(norm) {
			continue
		}
		savedUUID, hasUUID := nbtByteArray16(comp, "UUID")
		if hasUUID {
			if _, dup := existingUUIDs[savedUUID]; dup {
				continue
			}
		}

		dim := world.NormalizeDimension(nbtStringField(comp, "Dimension"))
		x := nbtDoubleField(comp, "X")
		y := nbtDoubleField(comp, "Y")
		z := nbtDoubleField(comp, "Z")
		yaw := nbtFloatField(comp, "Yaw")
		pitch := nbtFloatField(comp, "Pitch")
		headYaw := nbtFloatField(comp, "HeadYaw")
		if !nbtHasKey(comp, "HeadYaw") {
			headYaw = yaw
		}
		onGround := !nbtHasKey(comp, "OnGround") || nbtByteField(comp, "OnGround") != 0
		health := nbtFloatField(comp, "Health")
		maxHealth := nbtFloatField(comp, "MaxHealth")
		isBaby := nbtByteField(comp, "IsBaby") != 0
		ageTicks := int(nbtIntField(comp, "AgeTicks"))

		var (
			id  int32
			err error
		)
		switch norm {
		case MobTypeSlime:
			sz := int(nbtIntField(comp, "SlimeSize"))
			if sz <= 0 {
				sz = MagmaCubeSizeSmall
			}
			id, err = s.SpawnSlime(dim, x, y, z, sz)
		case MobTypeMagmaCube:
			sz := int(nbtIntField(comp, "SlimeSize"))
			if sz <= 0 {
				sz = MagmaCubeSizeSmall
			}
			id, err = s.SpawnMagmaCube(dim, x, y, z, sz)
		case MobTypeShulker:
			if nbtHasKey(comp, "ShulkerColor") || nbtHasKey(comp, "ShulkerAttachFace") {
				face := byte(nbtByteField(comp, "ShulkerAttachFace"))
				color := byte(nbtByteField(comp, "ShulkerColor"))
				id, err = s.SpawnShulkerWithFaceAndColor(dim, x, y, z, face, color)
			} else {
				id, err = s.SpawnShulker(dim, x, y, z)
			}
		case MobTypeFrog:
			variant := int32(-1)
			if nbtHasKey(comp, "FrogVariant") {
				variant = nbtIntField(comp, "FrogVariant")
			}
			id, err = s.SpawnFrog(dim, x, y, z, variant)
		case MobTypeAxolotl:
			variant := int32(-1)
			if nbtHasKey(comp, "AxolotlVariant") {
				variant = nbtIntField(comp, "AxolotlVariant")
			}
			id, err = s.SpawnAxolotl(dim, x, y, z, variant, isBaby)
		case MobTypeRabbit:
			variant := int32(-1)
			if nbtHasKey(comp, "RabbitVariant") {
				variant = nbtIntField(comp, "RabbitVariant")
			}
			id, err = s.SpawnRabbit(dim, x, y, z, isBaby, variant, nil)
		case MobTypePanda:
			mainGene := PandaGene(byte(nbtByteField(comp, "PandaMainGene")))
			hiddenGene := PandaGene(byte(nbtByteField(comp, "PandaHiddenGene")))
			id, err = s.SpawnPanda(dim, x, y, z, isBaby, mainGene, hiddenGene, nil)
		case MobTypeMooshroom:
			variant := nbtIntField(comp, "MooshroomVariant")
			id, err = s.SpawnMooshroom(dim, x, y, z, variant, isBaby)
		case MobTypeGoat:
			screaming := nbtByteField(comp, "GoatScreaming") != 0
			id, err = s.SpawnGoat(dim, x, y, z, screaming, isBaby)
		case MobTypeIronGolem:
			playerCreated := nbtByteField(comp, "IronGolemPlayerCreated") != 0
			id, err = s.SpawnIronGolem(dim, x, y, z, playerCreated)
		default:
			id, err = s.SpawnMobInDimension(dim, x, y, z, norm)
		}
		if err != nil || id <= 0 {
			continue
		}

		// Restore exact UUID, orientation, and entity bounds.
		s.entities.Update(id, func(e *world.Entity) {
			if hasUUID {
				e.UUID = savedUUID
			}
			e.Dimension = dim
			e.X = x
			e.Y = y
			e.Z = z
			e.Yaw = yaw
			e.Pitch = pitch
			e.HeadYaw = headYaw
			e.OnGround = onGround
			if maxHealth > 0 {
				e.MaxHealth = maxHealth
			}
			if health > 0 {
				e.Health = health
			}
		})
		if hasUUID {
			existingUUIDs[savedUUID] = struct{}{}
		}

		// Restore baby/age state.
		if isBaby {
			s.SetMobBaby(id, true)
			if ageTicks < 0 {
				s.SetMobAge(id, ageTicks)
			}
		}

		// Restore custom name, visibility, and persistence flag.
		if customName := nbtStringField(comp, "CustomName"); customName != "" {
			s.SetMobCustomName2612(id, customName)
		}
		if nbtByteField(comp, "CustomNameVisible") != 0 {
			s.SetMobCustomNameVisible2612(id, true)
		}
		if nbtByteField(comp, "Persistent") != 0 {
			s.SetMobPersistenceRequired2612(id, true)
		}

		// Restore tamed / sitting / owner / collar state for tameable pets.
		tamed := nbtByteField(comp, "Tamed") != 0
		sitting := nbtByteField(comp, "Sitting") != 0
		ownerUUID, hasOwner := nbtByteArray16(comp, "OwnerUUID")
		if IsTameableMob(norm) && (tamed || sitting || hasOwner || nbtHasKey(comp, "CollarColor")) {
			mgr := s.tamedManager()
			st := s.ensureTamedMobState(id, norm)
			if st != nil {
				mgr.mu.Lock()
				st.Tamed = tamed
				st.Sitting = sitting
				if hasOwner {
					st.OwnerUUID = ownerUUID
				}
				if nbtHasKey(comp, "CollarColor") {
					st.CollarColor = nbtIntField(comp, "CollarColor")
				}
				mgr.mu.Unlock()
			}
		}

		// Restore species-specific state.
		switch norm {
		case MobTypeWolf:
			if v := nbtStringField(comp, "WolfVariant"); v != "" {
				s.SetWolfVariant(id, v)
			}
			if sv := nbtStringField(comp, "WolfSoundVariant"); sv != "" {
				s.SetWolfSoundVariant(id, sv)
			}
			if acTag, ok := comp.Get("WolfArmor"); ok {
				if ac, ok := acTag.(*nbt.Compound); ok {
					if stack := worldEntityDecodeItemCompound(ac); !stack.IsEmpty() {
						s.SetWolfArmor(id, stack)
					}
				}
			}

		case MobTypeCat:
			if v := nbtStringField(comp, "CatVariant"); v != "" {
				s.SetCatVariant(id, v)
			}
			if sv := nbtStringField(comp, "CatSoundVariant"); sv != "" {
				s.SetCatSoundVariant(id, sv)
			}

		case MobTypeParrot:
			if nbtHasKey(comp, "ParrotVariant") {
				s.SetParrotVariant(id, nbtIntField(comp, "ParrotVariant"))
			}

		case MobTypeFox:
			if nbtHasKey(comp, "FoxVariant") {
				s.SetFoxVariant(id, nbtIntField(comp, "FoxVariant"))
			}
			fst := s.ensureFoxState(id)
			if fst != nil {
				wm := s.wildPetMgr()
				wm.mu.Lock()
				if nbtHasKey(comp, "FoxFlags") {
					fst.Flags = byte(nbtByteField(comp, "FoxFlags"))
				}
				if sitting {
					fst.Flags |= FoxFlagSitting
				}
				wm.mu.Unlock()
			}
			if trustedList, ok := nbtListTag(comp, "FoxTrustedUUIDs"); ok {
				for _, te := range trustedList.Elems {
					if ba, ok := te.(nbt.ByteArray); ok && len(ba) == 16 {
						var u [16]byte
						copy(u[:], ba)
						if u != ([16]byte{}) {
							s.AddFoxTrustedPlayer(id, u)
						}
					}
				}
			}
			if hcTag, ok := comp.Get("FoxHeldItem"); ok {
				if hc, ok := hcTag.(*nbt.Compound); ok {
					if stack := worldEntityDecodeItemCompound(hc); !stack.IsEmpty() {
						s.SetFoxHeldItem(id, stack)
					}
				}
			}

		case MobTypeAllay:
			ast := s.ensureAllayState(id)
			if ast != nil {
				am := s.allayManager()
				am.mu.Lock()
				if nbtByteField(comp, "AllayHasLikedPlayer") != 0 && hasOwner {
					ast.HasLikedPlayer = true
					ast.LikedPlayerUUID = ownerUUID
				}
				if hcTag, ok := comp.Get("AllayHeldItem"); ok {
					if hc, ok := hcTag.(*nbt.Compound); ok {
						if stack := worldEntityDecodeItemCompound(hc); !stack.IsEmpty() {
							ast.HeldItem = stack
						}
					}
				}
				if nbtHasKey(comp, "AllayCanDuplicate") {
					ast.CanDuplicate = nbtByteField(comp, "AllayCanDuplicate") != 0
				}
				if cd := int(nbtIntField(comp, "AllayDuplicationCooldown")); cd > 0 {
					ast.DuplicationCooldownTicks = cd
				}
				am.mu.Unlock()
			}

		case MobTypeOcelot:
			if nbtByteField(comp, "OcelotTrusting") != 0 {
				ost := s.ensureOcelotState(id)
				if ost != nil {
					wm := s.wildPetMgr()
					wm.mu.Lock()
					ost.Trusting = true
					if hasOwner {
						ost.TrustedUUID = ownerUUID
					}
					wm.mu.Unlock()
				}
			}

		case MobTypeSheep:
			if nbtHasKey(comp, "SheepColor") {
				s.SetSheepColor(id, byte(nbtByteField(comp, "SheepColor")))
			}
			if nbtByteField(comp, "SheepSheared") != 0 {
				s.SetSheepSheared(id, true)
			}

		case MobTypeSlime, MobTypeMagmaCube:
			if sz := int(nbtIntField(comp, "SlimeSize")); sz > 0 {
				s.SetSlimeSize(id, sz)
			}

		case MobTypePhantom:
			if nbtHasKey(comp, "PhantomSize") {
				s.SetPhantomSize(id, nbtIntField(comp, "PhantomSize"))
			}

		case MobTypeShulker:
			if nbtHasKey(comp, "ShulkerColor") {
				s.SetShulkerColor(id, byte(nbtByteField(comp, "ShulkerColor")))
			}
			if nbtHasKey(comp, "ShulkerAttachFace") {
				s.SetShulkerAttachFace(id, byte(nbtByteField(comp, "ShulkerAttachFace")))
			}
			if nbtHasKey(comp, "ShulkerPeek") {
				s.SetShulkerPeek(id, byte(nbtByteField(comp, "ShulkerPeek")))
			}

		case MobTypeFrog:
			if nbtHasKey(comp, "FrogVariant") {
				s.SetFrogVariant(id, nbtIntField(comp, "FrogVariant"))
			}

		case MobTypeAxolotl:
			if nbtHasKey(comp, "AxolotlFromBucket") {
				fromBucket := nbtByteField(comp, "AxolotlFromBucket") != 0
				am := s.axolotlManager()
				am.mu.Lock()
				if st := am.axolotls[id]; st != nil {
					st.FromBucket = fromBucket
				}
				am.mu.Unlock()
			}

		case MobTypeRabbit:
			if nbtHasKey(comp, "RabbitVariant") {
				s.SetRabbitVariant(id, nbtIntField(comp, "RabbitVariant"))
			}

		case MobTypePanda:
			if nbtHasKey(comp, "PandaMainGene") || nbtHasKey(comp, "PandaHiddenGene") {
				s.SetPandaGenes(id, PandaGene(byte(nbtByteField(comp, "PandaMainGene"))), PandaGene(byte(nbtByteField(comp, "PandaHiddenGene"))))
			}

		case MobTypeMooshroom:
			if nbtHasKey(comp, "MooshroomVariant") {
				s.SetMooshroomVariant(id, nbtIntField(comp, "MooshroomVariant"))
			}

		case MobTypeGoat:
			if nbtHasKey(comp, "GoatLeftHorn") || nbtHasKey(comp, "GoatRightHorn") {
				gm := s.goatManager()
				gm.mu.Lock()
				if gst := gm.goats[id]; gst != nil {
					if nbtHasKey(comp, "GoatLeftHorn") {
						gst.HasLeftHorn = nbtByteField(comp, "GoatLeftHorn") != 0
					}
					if nbtHasKey(comp, "GoatRightHorn") {
						gst.HasRightHorn = nbtByteField(comp, "GoatRightHorn") != 0
					}
				}
				gm.mu.Unlock()
			}

		case MobTypeCreeper:
			if nbtByteField(comp, "CreeperCharged") != 0 {
				s.SetCreeperCharged(id, true)
			}

		case MobTypeCopperGolem:
			if nbtHasKey(comp, "CopperGolemOxidation") || nbtHasKey(comp, "CopperGolemWaxed") || nbtHasKey(comp, "CopperGolemPose") {
				ox := world.CopperOxidationStage(byte(nbtByteField(comp, "CopperGolemOxidation")))
				waxed := nbtByteField(comp, "CopperGolemWaxed") != 0
				pose := nbtStringField(comp, "CopperGolemPose")
				s.SetCopperGolemState(id, ox, waxed, pose)
			}
		}

		// Restore mob equipment (`mobEquipment` items).
		if equipList, ok := nbtListTag(comp, "Equipment"); ok {
			for _, ee := range equipList.Elems {
				ec, ok := ee.(*nbt.Compound)
				if !ok || ec == nil {
					continue
				}
				slot := int(nbtByteField(ec, "Slot"))
				if slot < 0 || slot >= EquipmentSlotCount {
					continue
				}
				if stack := worldEntityDecodeItemCompound(ec); !stack.IsEmpty() {
					s.SetMobEquipment(id, slot, stack)
				}
			}
		}

		// Restore saved Health LAST so species-specific setup (e.g. taming,
		// slime size, panda genes) does not overwrite damaged/custom health.
		if health > 0 {
			s.SetMobHealth(id, health)
			s.entities.Update(id, func(e *world.Entity) {
				e.Health = health
				if maxHealth > 0 {
					e.MaxHealth = maxHealth
				}
			})
		}
	}

	return nil
}
