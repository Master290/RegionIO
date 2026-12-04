package server

import (
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

func (s *Server) grantRaidVictoryRewards(dim string, cx, cy, cz float64, badOmenLevel int, heroes map[[16]byte]bool) {
	if s == nil {
		return
	}
	amp := int32(badOmenLevel - 1)
	if amp < 0 {
		amp = 0
	}
	if amp > MaxBadOmenAmplifier {
		amp = MaxBadOmenAmplifier
	}
	normDim := world.NormalizeDimension(dim)
	rSq := DefaultRaidRadius * DefaultRaidRadius

	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		inRadius := false
		if world.NormalizeDimension(snap.Dimension) == normDim {
			dx := snap.X - cx
			dy := snap.Y - cy
			dz := snap.Z - cz
			if dx*dx+dy*dy+dz*dz <= rSq {
				inRadius = true
			}
		}
		if !heroes[p.Profile.UUID] && !inRadius {
			continue
		}
		eff := NewStatusEffectInstance(EffectHeroOfTheVillage, HeroOfTheVillageDurationTicks, amp)
		s.ApplyPlayerEffect(p, eff)
		s.TriggerHeroOfTheVillage(p)
	}

	// Villagers in the village celebrate victory with happy particles, celebration sounds, and fireworks.
	chunkX := int32(int64(math.Floor(cx)) >> 4)
	chunkZ := int32(int64(math.Floor(cz)) >> 4)
	s.BroadcastDimensionChunk(normDim, chunkX, chunkZ, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.firework_rocket.launch", SoundSourceNeutral, cx, cy+1.0, cz, 3.0, 1.0, 0))
	s.BroadcastDimensionChunk(normDim, chunkX, chunkZ, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.firework_rocket.blast", SoundSourceNeutral, cx, cy+6.0, cz, 3.0, 1.0, 0))

	if s.entities != nil {
		for _, ent := range s.entities.AppendAll(nil) {
			if ent.TypeName != MobTypeVillager || ent.EffectiveDimension() != normDim {
				continue
			}
			dx := ent.X - cx
			dy := ent.Y - cy
			dz := ent.Z - cz
			if dx*dx+dy*dy+dz*dz <= rSq {
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayEntityEvent,
					EncodeEntityEventPacket(ent.ID, EntityEventVillagerHappy))
				s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:entity.villager.celebrate", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			}
		}
	}
}

func (s *Server) stepHeroOfTheVillageGifts() {
	if s == nil || s.entities == nil {
		return
	}
	var heroes []*PlayerSession
	for _, p := range s.onlinePlayersSnapshot() {
		if p != nil && !p.IsDead() && p.HasPlayerEffect(EffectHeroOfTheVillage) {
			heroes = append(heroes, p)
		}
	}
	if len(heroes) == 0 {
		return
	}
	rm := s.raidManager()
	rm.mu.Lock()
	rng := rand.New(rand.NewSource(rm.rng.Int63()))
	rm.mu.Unlock()

	vp := s.villagerPolish()
	for _, ent := range s.entities.AppendAll(nil) {
		if ent.TypeName != MobTypeVillager {
			continue
		}
		vp.mu.Lock()
		ve := vp.ensureVillagerLocked(ent.ID)
		if ve.GiftCooldown > 0 {
			ve.GiftCooldown--
		}
		vp.mu.Unlock()

		for _, hero := range heroes {
			if _, ok := s.TryThrowHeroOfTheVillageGift(ent.ID, hero, rng); ok {
				cp := ent.ChunkPos()
				dim := ent.EffectiveDimension()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
					EncodeEntityEventPacket(ent.ID, EntityEventVillagerHappy))
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:entity.villager.celebrate", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
				break
			}
		}
	}
}

// --- Hero of the Village Trade Discounts & Gifts ---

// HeroOfTheVillageDiscountRatio returns the vanilla trade price discount ratio
// for a given 0-based Hero of the Village amplifier (0..4):
//   - Level I (amp 0):   0.30   (30%)
//   - Level II (amp 1):  0.3625 (36.25%)
//   - Level III (amp 2): 0.425  (42.5%)
//   - Level IV (amp 3):  0.4875 (48.75%)
//   - Level V (amp 4):   0.55   (55%)
func HeroOfTheVillageDiscountRatio(amplifier int32) float64 {
	if amplifier < 0 {
		return 0
	}
	if amplifier > MaxBadOmenAmplifier {
		amplifier = MaxBadOmenAmplifier
	}
	return 0.3 + 0.0625*float64(amplifier)
}

// HeroOfTheVillagePriceDiff computes the negative SpecialPriceDiff applied to a
// villager offer with baseCost when trading with a player who has Hero of the
// Village at the given 0-based amplifier (matching Villager.updateSpecialPrices).
func HeroOfTheVillagePriceDiff(baseCost int32, amplifier int32) int32 {
	if baseCost <= 0 || amplifier < 0 {
		return 0
	}
	ratio := HeroOfTheVillageDiscountRatio(amplifier)
	discount := int32(math.Floor(ratio * float64(baseCost)))
	if discount < 1 {
		discount = 1
	}
	return -discount
}

// ApplyHeroOfTheVillageToOffers returns a copy of offers with SpecialPriceDiff
// reduced according to session's active minecraft:hero_of_the_village effect (if any).
func ApplyHeroOfTheVillageToOffers(session *PlayerSession, offers []MerchantOffer) []MerchantOffer {
	if len(offers) == 0 {
		return nil
	}
	out := make([]MerchantOffer, len(offers))
	copy(out, offers)
	if session == nil {
		return out
	}
	inst, ok := session.PlayerEffect(EffectHeroOfTheVillage)
	if !ok {
		return out
	}
	for i := range out {
		out[i].SpecialPriceDiff += HeroOfTheVillagePriceDiff(out[i].BaseCostA.Count, inst.Amplifier)
	}
	return out
}

// ApplyHeroOfTheVillageToVillager applies session's Hero of the Village trade
// discount to the villager with villagerEntityID and resends
// ClientboundMerchantOffersPacket if session has that villager's merchant menu open.
func (s *Server) ApplyHeroOfTheVillageToVillager(session *PlayerSession, villagerEntityID int32) bool {
	if s == nil || session == nil {
		return false
	}
	inst, ok := session.PlayerEffect(EffectHeroOfTheVillage)
	if !ok {
		return false
	}
	vs, ok := s.VillagerState(villagerEntityID)
	if !ok || len(vs.Offers) == 0 {
		return false
	}
	for i := range vs.Offers {
		vs.Offers[i].SpecialPriceDiff = HeroOfTheVillagePriceDiff(vs.Offers[i].BaseCostA.Count, inst.Amplifier)
	}
	if !s.SetVillagerState(villagerEntityID, vs) {
		return false
	}
	s.syncMerchantOffersToViewers(villagerEntityID, vs.Offers, int32(vs.Level), vs.XP)
	return true
}

// RollHeroOfTheVillageGift returns a profession-specific gift ItemStack that a
// villager throws to a player with Hero of the Village (matching vanilla
// GiveGiftToHero loot tables).
func RollHeroOfTheVillageGift(profession string, rng *rand.Rand) world.ItemStack {
	var pool []string
	switch canonicalResourceName(profession) {
	case VillagerProfessionArmorer:
		pool = []string{"minecraft:chainmail_helmet", "minecraft:chainmail_chestplate", "minecraft:chainmail_leggings", "minecraft:chainmail_boots"}
	case VillagerProfessionButcher:
		pool = []string{"minecraft:cooked_porkchop", "minecraft:cooked_chicken", "minecraft:cooked_beef", "minecraft:cooked_mutton"}
	case VillagerProfessionCartographer:
		pool = []string{"minecraft:paper", "minecraft:map"}
	case VillagerProfessionCleric:
		pool = []string{"minecraft:redstone", "minecraft:lapis_lazuli"}
	case VillagerProfessionFarmer:
		pool = []string{"minecraft:bread", "minecraft:pumpkin_pie", "minecraft:cookie"}
	case VillagerProfessionFisherman:
		pool = []string{"minecraft:cod", "minecraft:salmon"}
	case VillagerProfessionFletcher:
		pool = []string{"minecraft:arrow"}
	case VillagerProfessionLeatherworker:
		pool = []string{"minecraft:leather"}
	case VillagerProfessionLibrarian:
		pool = []string{"minecraft:book"}
	case VillagerProfessionMason:
		pool = []string{"minecraft:clay"}
	case VillagerProfessionShepherd:
		pool = []string{"minecraft:white_wool"}
	case VillagerProfessionToolsmith:
		pool = []string{"minecraft:stone_pickaxe", "minecraft:stone_shovel", "minecraft:stone_hoe"}
	case VillagerProfessionWeaponsmith:
		pool = []string{"minecraft:stone_axe", "minecraft:iron_axe", "minecraft:golden_axe"}
	default:
		pool = []string{"minecraft:wheat_seeds"}
	}
	pick := pool[0]
	if rng != nil && len(pool) > 1 {
		pick = pool[rng.Intn(len(pool))]
	}
	return world.NewNamedItemStack(pick, 1)
}

// --- Persistence: Raid NBT Serialization (<WorldDir>/region/raids.nbt) ---

// ToNBT serializes r into a vanilla-compatible Raid NBT compound.
func (r *Raid) ToNBT() *nbt.Compound {
	c := nbt.NewCompound()
	if r == nil {
		return c
	}
	c.Set("Id", nbt.Int(r.ID))
	c.Set("Dimension", nbt.String(world.NormalizeDimension(r.Dimension)))
	c.Set("CX", nbt.Int(int32(math.Floor(r.CenterX))))
	c.Set("CY", nbt.Int(int32(math.Floor(r.CenterY))))
	c.Set("CZ", nbt.Int(int32(math.Floor(r.CenterZ))))
	c.Set("CenterX", nbt.Double(r.CenterX))
	c.Set("CenterY", nbt.Double(r.CenterY))
	c.Set("CenterZ", nbt.Double(r.CenterZ))
	c.Set("Status", nbt.String(string(r.Status)))
	c.Set("BadOmenLevel", nbt.Int(int32(r.BadOmenLevel)))
	c.Set("GroupsSpawned", nbt.Int(int32(r.GroupsSpawned)))
	c.Set("NumGroups", nbt.Int(int32(r.TotalWaves)))
	c.Set("TicksActive", nbt.Long(r.TicksActive))
	c.Set("PreWaveTicks", nbt.Int(r.PreWaveTicks))
	c.Set("PostRaidTicks", nbt.Int(r.PostEndTicks))
	c.Set("TotalHealth", nbt.Float(r.TotalWaveHealth))

	uuids := make([][16]byte, 0, len(r.Heroes))
	for u, ok := range r.Heroes {
		if ok {
			uuids = append(uuids, u)
		}
	}
	sort.Slice(uuids, func(i, j int) bool {
		return string(uuids[i][:]) < string(uuids[j][:])
	})
	heroTags := make([]nbt.Tag, 0, len(uuids))
	for _, u := range uuids {
		heroTags = append(heroTags, uuidToNBTIntArray(u))
	}
	elemID := byte(nbt.TagIntArray)
	if len(heroTags) == 0 {
		elemID = nbt.TagEnd
	}
	c.Set("HeroesOfTheVillage", nbt.List{ElemID: elemID, Elems: heroTags})
	return c
}

// RaidFromNBT deserializes a Raid from an NBT compound produced by ToNBT.
func RaidFromNBT(c *nbt.Compound) (*Raid, error) {
	if c == nil {
		return nil, errors.New("server: nil raid NBT compound")
	}
	r := &Raid{
		Dimension:    world.DimensionOverworld,
		Status:       RaidStatusOngoing,
		BadOmenLevel: 1,
		TotalWaves:   5,
		Raiders:      make(map[int32]*RaiderState),
		Heroes:       make(map[[16]byte]bool),
	}
	if v, ok := c.Get("Id"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.ID = int32(iv)
		}
	}
	if v, ok := c.Get("Dimension"); ok {
		if sv, ok := v.(nbt.String); ok && string(sv) != "" {
			r.Dimension = world.NormalizeDimension(string(sv))
		}
	}
	if v, ok := c.Get("CX"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.CenterX = float64(iv) + 0.5
		}
	}
	if v, ok := c.Get("CY"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.CenterY = float64(iv)
		}
	}
	if v, ok := c.Get("CZ"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.CenterZ = float64(iv) + 0.5
		}
	}
	if v, ok := c.Get("CenterX"); ok {
		if dv, ok := v.(nbt.Double); ok {
			r.CenterX = float64(dv)
		}
	}
	if v, ok := c.Get("CenterY"); ok {
		if dv, ok := v.(nbt.Double); ok {
			r.CenterY = float64(dv)
		}
	}
	if v, ok := c.Get("CenterZ"); ok {
		if dv, ok := v.(nbt.Double); ok {
			r.CenterZ = float64(dv)
		}
	}
	if v, ok := c.Get("Status"); ok {
		if sv, ok := v.(nbt.String); ok && string(sv) != "" {
			r.Status = RaidStatus(sv)
		}
	}
	if v, ok := c.Get("BadOmenLevel"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.BadOmenLevel = int(iv)
		}
	}
	if v, ok := c.Get("GroupsSpawned"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.GroupsSpawned = int(iv)
		}
	}
	if v, ok := c.Get("NumGroups"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.TotalWaves = int(iv)
		}
	}
	if v, ok := c.Get("TicksActive"); ok {
		if lv, ok := v.(nbt.Long); ok {
			r.TicksActive = int64(lv)
		}
	}
	if v, ok := c.Get("PreWaveTicks"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.PreWaveTicks = int32(iv)
		}
	}
	if v, ok := c.Get("PostRaidTicks"); ok {
		if iv, ok := v.(nbt.Int); ok {
			r.PostEndTicks = int32(iv)
		}
	}
	if v, ok := c.Get("TotalHealth"); ok {
		if fv, ok := v.(nbt.Float); ok {
			r.TotalWaveHealth = float32(fv)
		}
	}
	if v, ok := c.Get("HeroesOfTheVillage"); ok {
		if list, ok := v.(nbt.List); ok {
			for _, elem := range list.Elems {
				if arr, ok := elem.(nbt.IntArray); ok {
					if u, valid := uuidFromNBTIntArray(arr); valid {
						r.Heroes[u] = true
					}
				}
			}
		}
	}
	return r, nil
}

// SaveRaids writes all active raids to <WorldDir>/region/raids.nbt.
func (s *Server) SaveRaids() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	rm := s.raidManager()
	rm.mu.Lock()
	nextID := rm.nextRaidID
	raids := make([]*Raid, 0, len(rm.raids))
	for _, r := range rm.raids {
		if r != nil {
			raids = append(raids, r.Clone())
		}
	}
	rm.mu.Unlock()

	sort.Slice(raids, func(i, j int) bool {
		return raids[i].ID < raids[j].ID
	})

	root := nbt.NewCompound()
	dataComp := nbt.NewCompound()
	dataComp.Set("NextAvailableID", nbt.Int(nextID))

	elems := make([]nbt.Tag, 0, len(raids))
	for _, r := range raids {
		elems = append(elems, r.ToNBT())
	}
	elemID := byte(nbt.TagCompound)
	if len(elems) == 0 {
		elemID = nbt.TagEnd
	}
	dataComp.Set("Raids", nbt.List{ElemID: elemID, Elems: elems})
	root.Set("data", dataComp)

	dir := filepath.Join(s.cfg.WorldDir, "region")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "raids.nbt")
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// LoadRaids loads saved raids from <WorldDir>/region/raids.nbt if present and
// recreates their runtime boss bars.
func (s *Server) LoadRaids() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	path := filepath.Join(s.cfg.WorldDir, "region", "raids.nbt")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	root, ok := tag.(*nbt.Compound)
	if !ok {
		return errors.New("server: raids.nbt root is not a compound")
	}
	dataTag, ok := root.Get("data")
	if !ok {
		return nil
	}
	dataComp, ok := dataTag.(*nbt.Compound)
	if !ok {
		return nil
	}

	rm := s.raidManager()
	rm.mu.Lock()
	if v, ok := dataComp.Get("NextAvailableID"); ok {
		if iv, ok := v.(nbt.Int); ok && int32(iv) > rm.nextRaidID {
			rm.nextRaidID = int32(iv)
		}
	}
	var loadedIDs []int32
	if listTag, ok := dataComp.Get("Raids"); ok {
		if list, ok := listTag.(nbt.List); ok {
			for _, elem := range list.Elems {
				if rc, ok := elem.(*nbt.Compound); ok {
					r, err := RaidFromNBT(rc)
					if err != nil || r == nil || r.ID <= 0 {
						continue
					}
					if r.ID > rm.nextRaidID {
						rm.nextRaidID = r.ID
					}
					rm.raids[r.ID] = r
					loadedIDs = append(loadedIDs, r.ID)
				}
			}
		}
	}
	rm.mu.Unlock()

	for _, id := range loadedIDs {
		bar := s.CreateRuntimeBossBar(
			TextComponent("Raid"),
			BossBarColorRed,
			BossBarOverlayNotched10,
			false,
			false,
			false,
		)
		if bar != nil {
			rm.mu.Lock()
			if r, ok := rm.raids[id]; ok && r != nil {
				r.BossBarUUID = bar.UUID
				r.HasBossBar = true
			}
			rm.mu.Unlock()
			s.syncRaidBossBar(id)
		}
	}
	return nil
}
