package server

import (
	"strings"

	"regionio/internal/world"
	"regionio/internal/worldgen"
)

// VaultBlockEntity holds the runtime and persistent state of a `minecraft:vault` block.
type VaultBlockEntity struct {
	Dimension       string                   `json:"dimension"`
	X               int                      `json:"x"`
	Y               int                      `json:"y"`
	Z               int                      `json:"z"`
	Facing          string                   `json:"facing"`
	Ominous         bool                     `json:"ominous"`
	State           string                   `json:"state"`
	LootTable       string                   `json:"loot_table,omitempty"`
	KeyItem         string                   `json:"key_item,omitempty"`
	LootTableSeed   int64                    `json:"loot_table_seed,omitempty"`
	RewardedPlayers []string                 `json:"rewarded_players,omitempty"`
	ItemsToEject    []worldgen.LootItemStack `json:"items_to_eject,omitempty"`
	StepTimerTicks  int                      `json:"step_timer_ticks"`
	DisplayItem     string                   `json:"display_item,omitempty"`
}

func cloneVaultSnapshot(be *VaultBlockEntity) *VaultBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	if len(be.RewardedPlayers) > 0 {
		cp.RewardedPlayers = append([]string(nil), be.RewardedPlayers...)
	}
	if len(be.ItemsToEject) > 0 {
		cp.ItemsToEject = append([]worldgen.LootItemStack(nil), be.ItemsToEject...)
	}
	return &cp
}

// --- Vault Block State Construction & Parsing ---

// IsVaultBlock reports whether state is `minecraft:vault`.
func IsVaultBlock(state uint16) bool {
	initTrialVaultBlockTables()
	return tvBlockMetaTable[state]&tvMetaKindMask == tvMetaKindVault
}

// ParseVaultBlockState extracts `vault_state`, `facing`, and `ominous` from state.
func ParseVaultBlockState(state uint16) (vaultState string, facing string, ominous bool, ok bool) {
	initTrialVaultBlockTables()
	meta := tvBlockMetaTable[state]
	if meta&tvMetaKindMask != tvMetaKindVault {
		return "", "", false, false
	}
	return tvVaultStateNames[(meta>>2)&0x03], tvVaultFacingNames[(meta>>4)&0x03], (meta & (1 << 6)) != 0, true
}

// MakeVaultBlockState constructs the state ID for `minecraft:vault`.
func MakeVaultBlockState(vaultState, facing string, ominous bool) uint16 {
	initTrialVaultBlockTables()
	omIdx := 0
	if ominous {
		omIdx = 1
	}
	return tvVaultStateLUT[tvVaultStateIndex(vaultState)][tvVaultFacingIndex(facing)][omIdx]
}

// ResolveVaultPlacementState returns the initial block state for a player-placed
// `minecraft:vault`, orienting its keyhole opposite to `playerHorizontalFacing`.
func ResolveVaultPlacementState(playerHorizontalFacing string, ominous bool) uint16 {
	return world.ResolveVaultPlacementState(playerHorizontalFacing, ominous)
}

// --- Vault Registration & Player Unlock Interaction ---

// EnsureVaultAt returns or initializes the VaultBlockEntity at (dim, x, y, z).
func (s *Server) EnsureVaultAt(dim string, x, y, z int) *VaultBlockEntity {
	if s == nil {
		return nil
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	vs, facing, ominous, ok := ParseVaultBlockState(cache.GetBlock(x, y, z))
	if !ok {
		return nil
	}

	tv := s.trialVaultState()
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	key := makeBrewingKey(normDim, x, y, z)
	be := tv.vaults[key]
	if be == nil {
		be = &VaultBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Facing:    facing,
			Ominous:   ominous,
			State:     vs,
		}
		if be.KeyItem == "" {
			if ominous {
				be.KeyItem = ItemOminousTrialKey
			} else {
				be.KeyItem = ItemTrialKey
			}
		}
		if be.LootTable == "" {
			if ominous {
				be.LootTable = DefaultVaultOminousLootTable
			} else {
				be.LootTable = DefaultVaultNormalLootTable
			}
		}
		tv.vaults[key] = be
	}
	cp := cloneVaultSnapshot(be)
	tv.mu.Unlock()
	return cp
}

func (s *Server) ensureVaultRegisteredFromBlock(tv *serverTrialVaultState, normDim string, x, y, z int, blockState uint16) {
	vs, facing, ominous, ok := ParseVaultBlockState(blockState)
	if !ok {
		return
	}
	key := makeBrewingKey(normDim, x, y, z)
	tv.mu.Lock()
	s.ensureTrialVaultLoadedLocked(tv)
	if tv.vaults[key] == nil {
		keyItem := ItemTrialKey
		lootTable := DefaultVaultNormalLootTable
		if ominous {
			keyItem = ItemOminousTrialKey
			lootTable = DefaultVaultOminousLootTable
		}
		tv.vaults[key] = &VaultBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Facing:    facing,
			Ominous:   ominous,
			State:     vs,
			KeyItem:   keyItem,
			LootTable: lootTable,
		}
	}
	tv.mu.Unlock()
}

// HasPlayerUnlockedVault reports whether `player` (or player name/UUID key) has
// already unlocked and received rewards from the `minecraft:vault` at (dim, x, y, z).
func (s *Server) HasPlayerUnlockedVault(dim string, x, y, z int, player *PlayerSession) bool {
	if s == nil || player == nil {
		return false
	}
	be := s.EnsureVaultAt(dim, x, y, z)
	if be == nil {
		return false
	}
	return containsStringKey(be.RewardedPlayers, normalizePlayerTrialKey(player))
}

// InteractWithVault handles a player right-clicking a `minecraft:vault` at
// (dim, x, y, z) with `hand`:
//   - Requires the vault to be in `"active"` or `"inactive"` state (not mid-unlock/eject).
//   - Requires the player to hold the matching key (`minecraft:trial_key` for normal
//     vault, `minecraft:ominous_trial_key` for ominous vault).
//   - Rejects players who have already unlocked this vault (`RewardedPlayers`),
//     playing `minecraft:block.vault.insert_item_fail`.
//   - On valid unlock: consumes 1 key (unless creative), records the player in
//     `RewardedPlayers`, rolls the vault's loot table (`ItemsToEject`), transitions
//     the block to `vault_state="unlocking"` (14 ticks -> `"ejecting"`), and
//     returns `("unlock", true)`.
func (s *Server) InteractWithVault(
	session *PlayerSession,
	dim string,
	x, y, z int,
	hand int32,
) (action string, ok bool) {
	if s == nil || session == nil || session.IsDead() {
		return "", false
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return "", false
	}
	vs, facing, ominous, isVault := ParseVaultBlockState(cache.GetBlock(x, y, z))
	if !isVault {
		return "", false
	}
	_ = s.EnsureVaultAt(normDim, x, y, z)

	slot, held := session.handSlotAndStack(hand)
	heldID := ""
	if !held.IsEmpty() {
		heldID = strings.ToLower(strings.TrimSpace(held.ResolvedID()))
		if heldID != "" && !strings.HasPrefix(heldID, "minecraft:") {
			heldID = "minecraft:" + heldID
		}
	}
	playerKey := normalizePlayerTrialKey(session)
	cx, cz := int32(x>>4), int32(z>>4)

	tv := s.trialVaultState()
	tv.mu.Lock()
	be := tv.vaults[makeBrewingKey(normDim, x, y, z)]
	if be == nil {
		tv.mu.Unlock()
		return "", false
	}
	wantKey := be.KeyItem
	if wantKey == "" {
		if ominous {
			wantKey = ItemOminousTrialKey
		} else {
			wantKey = ItemTrialKey
		}
	}
	if vs == VaultStateUnlocking || vs == VaultStateEjecting || be.State == VaultStateUnlocking || be.State == VaultStateEjecting {
		tv.mu.Unlock()
		return "busy", false
	}
	if heldID != wantKey || containsStringKey(be.RewardedPlayers, playerKey) {
		tv.mu.Unlock()
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundVaultInsertItemFail, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		return "reject", false
	}

	// Valid key and first-time unlock for this player!
	be.RewardedPlayers = append(be.RewardedPlayers, playerKey)
	if len(be.RewardedPlayers) > VaultMaxRewardedPlayers {
		be.RewardedPlayers = be.RewardedPlayers[len(be.RewardedPlayers)-VaultMaxRewardedPlayers:]
	}
	seed := be.LootTableSeed
	if seed == 0 {
		seed = tv.rng.Int63()
	} else {
		seed += int64(len(be.RewardedPlayers)) * 0x517CC1B727220A95
	}
	lootItems := evaluateVaultLootItems(be.LootTable, ominous, seed)
	be.ItemsToEject = lootItems
	if len(lootItems) > 0 {
		be.DisplayItem = lootItems[0].ItemID
	}
	be.State = VaultStateUnlocking
	be.StepTimerTicks = VaultUnlockingDurationTicks
	tv.mu.Unlock()

	consumeOneHandItemOrDamageIgniter(s, session, slot, held, false)
	s.setTrialOrVaultBlockState(normDim, cache, x, y, z, MakeVaultBlockState(VaultStateUnlocking, facing, ominous))
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundVaultInsertItem, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundVaultOpenShutter, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitGameEvent(normDim, GameEventBlockActivate, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{Player: session})
	_ = s.SaveTrialSpawnersAndVaults()
	return "unlock", true
}

func evaluateVaultLootItems(lootTable string, ominous bool, seed int64) []worldgen.LootItemStack {
	if lootTable == "" {
		if ominous {
			lootTable = DefaultVaultOminousLootTable
		} else {
			lootTable = DefaultVaultNormalLootTable
		}
	}
	if reg, err := worldgen.LoadLootAndSpawnerRegistry(); err == nil && reg != nil {
		if items := reg.GenerateLoot(lootTable, seed); len(items) > 0 {
			return items
		}
	}
	if ominous {
		return []worldgen.LootItemStack{
			{ItemID: "minecraft:emerald", Count: 4},
			{ItemID: "minecraft:golden_apple", Count: 1},
			{ItemID: "minecraft:wind_charge", Count: 8},
		}
	}
	return []worldgen.LootItemStack{
		{ItemID: "minecraft:emerald", Count: 2},
		{ItemID: "minecraft:iron_ingot", Count: 3},
		{ItemID: "minecraft:wind_charge", Count: 4},
	}
}

// --- Vault Tick State Machine ---

func (s *Server) tickSingleVaultFast(
	k brewingKey,
	tv *serverTrialVaultState,
	sc *tvTickScratch,
	players []tvPlayerSnap,
	lastDim *string,
	lastCache **world.Cache,
) bool {
	if k.dim != *lastDim {
		*lastDim = k.dim
		*lastCache = s.fastDimensionChunks(k.dim)
	}
	cache := *lastCache
	if cache == nil {
		return false
	}
	blockState := cache.GetBlock(k.x, k.y, k.z)
	_, facing, ominous, isVault := ParseVaultBlockState(blockState)
	if !isVault {
		tv.mu.Lock()
		delete(tv.vaults, k)
		tv.mu.Unlock()
		return true
	}

	vx, vy, vz := float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5
	const r2 = VaultActivationRange * VaultActivationRange
	nearbyIdx := sc.nearbyIdx[:0]
	for i := range players {
		p := &players[i]
		if p.dim != k.dim {
			continue
		}
		dx := p.x - vx
		dy := p.y - vy
		dz := p.z - vz
		if dx*dx+dy*dy+dz*dz <= r2 {
			nearbyIdx = append(nearbyIdx, i)
		}
	}
	sc.nearbyIdx = nearbyIdx

	tv.mu.Lock()
	be := tv.vaults[k]
	if be == nil {
		tv.mu.Unlock()
		return false
	}
	be.Facing = facing
	be.Ominous = ominous
	cx, cz := int32(k.x>>4), int32(k.z>>4)
	changed := false

	switch be.State {
	case VaultStateInactive, VaultStateActive:
		hasUnrewardedNearby := false
		for _, pi := range nearbyIdx {
			if !containsStringKey(be.RewardedPlayers, players[pi].key) {
				hasUnrewardedNearby = true
				break
			}
		}
		wantState := VaultStateInactive
		if hasUnrewardedNearby {
			wantState = VaultStateActive
		}
		if be.State != wantState {
			be.State = wantState
			changed = true
			snd := SoundVaultDeactivate
			if wantState == VaultStateActive {
				snd = SoundVaultActivate
			}
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(snd, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
		}

	case VaultStateUnlocking:
		if be.StepTimerTicks > 0 {
			be.StepTimerTicks--
		}
		if be.StepTimerTicks <= 0 {
			be.State = VaultStateEjecting
			be.StepTimerTicks = 0
			changed = true
		}

	case VaultStateEjecting:
		if be.StepTimerTicks > 0 {
			be.StepTimerTicks--
			break
		}
		if len(be.ItemsToEject) > 0 {
			nextItem := be.ItemsToEject[0]
			be.ItemsToEject = be.ItemsToEject[1:]
			if len(be.ItemsToEject) > 0 {
				be.DisplayItem = be.ItemsToEject[0].ItemID
			}
			be.StepTimerTicks = VaultEjectIntervalTicks
			changed = true
			cnt := int32(nextItem.Count)
			if cnt <= 0 {
				cnt = 1
			}
			ex, ey, ez, _, _, _ := world.VaultEjectPositionAndVelocity(k.x, k.y, k.z, be.Facing)
			tv.mu.Unlock()
			s.SpawnItemEntity(ex, ey, ez, world.NewNamedItemStack(nextItem.ItemID, cnt))
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundVaultEjectItem, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
			tv.mu.Lock()
			be = tv.vaults[k]
			if be == nil {
				tv.mu.Unlock()
				return changed
			}
		}
		if len(be.ItemsToEject) == 0 {
			hasUnrewardedNearby := false
			for _, pi := range nearbyIdx {
				if !containsStringKey(be.RewardedPlayers, players[pi].key) {
					hasUnrewardedNearby = true
					break
				}
			}
			if hasUnrewardedNearby {
				be.State = VaultStateActive
			} else {
				be.State = VaultStateInactive
			}
			changed = true
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundVaultCloseShutter, SoundSourceBlocks, vx, vy, vz, 1.0, 1.0, 0))
		}
	}

	targetBlockState := MakeVaultBlockState(be.State, be.Facing, be.Ominous)
	tv.mu.Unlock()

	if targetBlockState != blockState {
		s.setTrialOrVaultBlockState(k.dim, cache, k.x, k.y, k.z, targetBlockState)
	}
	return changed
}
