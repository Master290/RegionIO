package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// GameRuleBool returns the current boolean value of a game rule (or false if unknown).
func (s *Server) GameRuleBool(name string) bool {
	def, ok := LookupGameRule(name)
	if !ok || def.Type != GameRuleTypeBool {
		return false
	}
	if s == nil {
		return def.DefaultBool
	}
	switch def.Name {
	case "doDaylightCycle":
		return s.DaylightCycle()
	case "doWeatherCycle":
		return s.WeatherCycle()
	case "naturalRegeneration":
		return s.NaturalRegeneration()
	}
	ws := s.worldSettings()
	ws.mu.RLock()
	val, exists := ws.boolRules[def.Name]
	ws.mu.RUnlock()
	if !exists {
		return def.DefaultBool
	}
	return val
}

// SetGameRuleBool sets a boolean game rule and triggers any protocol/server side effects.
func (s *Server) SetGameRuleBool(name string, val bool) bool {
	if s == nil {
		return false
	}
	def, ok := LookupGameRule(name)
	if !ok || def.Type != GameRuleTypeBool {
		return false
	}
	ws := s.worldSettings()
	ws.mu.Lock()
	ws.boolRules[def.Name] = val
	ws.mu.Unlock()

	switch def.Name {
	case "doDaylightCycle":
		s.SetDaylightCycle(val)
	case "doWeatherCycle":
		s.SetWeatherCycle(val)
	case "naturalRegeneration":
		s.SetNaturalRegeneration(val)
	case "waterSourceConversion", "lavaSourceConversion":
		s.syncFluidConversionRulesToCaches()
	case "doImmediateRespawn":
		v := float32(0.0)
		if val {
			v = 1.0
		}
		if s.players != nil {
			s.Broadcast(protocol.PlayGameEvent, EncodeWeatherGameEvent(protocol.GameEventEnableRespawnScreen, v))
		}
	case "doLimitedCrafting":
		v := float32(0.0)
		if val {
			v = 1.0
		}
		if s.players != nil {
			s.Broadcast(protocol.PlayGameEvent, EncodeWeatherGameEvent(protocol.GameEventLimitedCrafting, v))
		}
	case "reducedDebugInfo":
		ev := EntityEventFullDebugInfo
		if val {
			ev = EntityEventReducedDebugInfo
		}
		for _, p := range s.onlinePlayersSnapshot() {
			if p != nil && p.send != nil {
				_ = p.send(protocol.PlayEntityEvent, EncodeEntityEventPacket(p.EntityID, ev))
			}
		}
	}
	_ = s.SaveWorldSettingsFile()
	return true
}

// GameRuleInt returns the current integer value of a game rule (or 0 if unknown).
func (s *Server) GameRuleInt(name string) int {
	def, ok := LookupGameRule(name)
	if !ok || def.Type != GameRuleTypeInt {
		return 0
	}
	if s == nil {
		return def.DefaultInt
	}
	if def.Name == "randomTickSpeed" && s.chunks != nil {
		return s.RandomTickSpeed()
	}
	ws := s.worldSettings()
	ws.mu.RLock()
	val, exists := ws.intRules[def.Name]
	ws.mu.RUnlock()
	if !exists {
		return def.DefaultInt
	}
	return val
}

// SetGameRuleInt sets an integer game rule and triggers any server side effects.
func (s *Server) SetGameRuleInt(name string, val int) bool {
	if s == nil {
		return false
	}
	def, ok := LookupGameRule(name)
	if !ok || def.Type != GameRuleTypeInt {
		return false
	}
	if def.Name == "randomTickSpeed" && val < 0 {
		val = 0
	}
	ws := s.worldSettings()
	ws.mu.Lock()
	ws.intRules[def.Name] = val
	ws.mu.Unlock()

	switch def.Name {
	case "randomTickSpeed":
		s.SetRandomTickSpeed(val)
	case "playersSleepingPercentage":
		s.TrySkipNightBySleep()
	}
	_ = s.SaveWorldSettingsFile()
	return true
}

// GameRuleString returns the canonical rule name and string-formatted current value.
func (s *Server) GameRuleString(name string) (canonName, value string, ok bool) {
	def, ok := LookupGameRule(name)
	if !ok {
		return "", "", false
	}
	if def.Type == GameRuleTypeBool {
		return def.Name, strconv.FormatBool(s.GameRuleBool(def.Name)), true
	}
	return def.Name, strconv.Itoa(s.GameRuleInt(def.Name)), true
}

// SetGameRuleFromString parses rawValue according to the rule's type and updates it.
func (s *Server) SetGameRuleFromString(name, rawValue string) (canonName, formattedValue string, err error) {
	def, ok := LookupGameRule(name)
	if !ok {
		return "", "", fmt.Errorf("Unknown game rule: %s", name)
	}
	trimmed := strings.TrimSpace(rawValue)
	if def.Type == GameRuleTypeBool {
		val, err := strconv.ParseBool(trimmed)
		if err != nil {
			return def.Name, "", fmt.Errorf("Invalid boolean value: %s", rawValue)
		}
		s.SetGameRuleBool(def.Name, val)
		return def.Name, strconv.FormatBool(val), nil
	}
	val, err := strconv.Atoi(trimmed)
	if err != nil || (def.Name == "randomTickSpeed" && val < 0) || (def.Name == "spawnRadius" && val < 0) {
		return def.Name, "", fmt.Errorf("Invalid integer value: %s", rawValue)
	}
	s.SetGameRuleInt(def.Name, val)
	return def.Name, strconv.Itoa(val), nil
}

// HandleGameRuleCommand implements the vanilla /gamerule command for all 54
// boolean and integer game rules:
//   - /gamerule
//   - /gamerule <rule>
//   - /gamerule <rule> <value>
func (s *Server) HandleGameRuleCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) == 0 {
		names := AllGameRuleNames()
		return fmt.Sprintf("Available game rules (%d): %s", len(names), strings.Join(names, ", "))
	}
	if len(args) > 2 {
		return "Usage: /gamerule <rule> [value]"
	}
	if len(args) == 1 {
		canon, val, ok := s.GameRuleString(args[0])
		if !ok {
			return fmt.Sprintf("Unknown game rule: %s", args[0])
		}
		return fmt.Sprintf("Gamerule %s is currently set to: %s", canon, val)
	}
	canon, val, err := s.SetGameRuleFromString(args[0], args[1])
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("Gamerule %s is now set to: %s", canon, val)
}

// Convenience typed accessors for common gameplay gamerules.

func (s *Server) KeepInventory() bool          { return s.GameRuleBool("keepInventory") }
func (s *Server) SetKeepInventory(v bool)      { s.SetGameRuleBool("keepInventory", v) }
func (s *Server) DoMobSpawning() bool          { return s.GameRuleBool("doMobSpawning") }
func (s *Server) SetDoMobSpawning(v bool)      { s.SetGameRuleBool("doMobSpawning", v) }
func (s *Server) DoMobLoot() bool              { return s.GameRuleBool("doMobLoot") }
func (s *Server) SetDoMobLoot(v bool)          { s.SetGameRuleBool("doMobLoot", v) }
func (s *Server) DoTileDrops() bool            { return s.GameRuleBool("doTileDrops") }
func (s *Server) SetDoTileDrops(v bool)        { s.SetGameRuleBool("doTileDrops", v) }
func (s *Server) DoEntityDrops() bool          { return s.GameRuleBool("doEntityDrops") }
func (s *Server) SetDoEntityDrops(v bool)      { s.SetGameRuleBool("doEntityDrops", v) }
func (s *Server) MobGriefing() bool            { return s.GameRuleBool("mobGriefing") }
func (s *Server) SetMobGriefing(v bool)        { s.SetGameRuleBool("mobGriefing", v) }
func (s *Server) DoImmediateRespawn() bool     { return s.GameRuleBool("doImmediateRespawn") }
func (s *Server) SetDoImmediateRespawn(v bool) { s.SetGameRuleBool("doImmediateRespawn", v) }
func (s *Server) ReducedDebugInfo() bool       { return s.GameRuleBool("reducedDebugInfo") }
func (s *Server) SetReducedDebugInfo(v bool)   { s.SetGameRuleBool("reducedDebugInfo", v) }
func (s *Server) DoLimitedCrafting() bool      { return s.GameRuleBool("doLimitedCrafting") }
func (s *Server) SetDoLimitedCrafting(v bool)  { s.SetGameRuleBool("doLimitedCrafting", v) }
func (s *Server) FallDamage() bool             { return s.GameRuleBool("fallDamage") }
func (s *Server) SetFallDamage(v bool)         { s.SetGameRuleBool("fallDamage", v) }
func (s *Server) FireDamage() bool             { return s.GameRuleBool("fireDamage") }
func (s *Server) SetFireDamage(v bool)         { s.SetGameRuleBool("fireDamage", v) }
func (s *Server) DrowningDamage() bool         { return s.GameRuleBool("drowningDamage") }
func (s *Server) SetDrowningDamage(v bool)     { s.SetGameRuleBool("drowningDamage", v) }
func (s *Server) FreezeDamage() bool           { return s.GameRuleBool("freezeDamage") }
func (s *Server) SetFreezeDamage(v bool)       { s.SetGameRuleBool("freezeDamage", v) }
func (s *Server) PvP() bool                    { return s.GameRuleBool("pvp") }
func (s *Server) SetPvP(v bool)                { s.SetGameRuleBool("pvp", v) }
func (s *Server) ShowDeathMessages() bool      { return s.GameRuleBool("showDeathMessages") }
func (s *Server) SetShowDeathMessages(v bool)  { s.SetGameRuleBool("showDeathMessages", v) }
func (s *Server) SendCommandFeedback() bool    { return s.GameRuleBool("sendCommandFeedback") }
func (s *Server) SetSendCommandFeedback(v bool) {
	s.SetGameRuleBool("sendCommandFeedback", v)
}
func (s *Server) AnnounceAdvancements() bool     { return s.GameRuleBool("announceAdvancements") }
func (s *Server) SetAnnounceAdvancements(v bool) { s.SetGameRuleBool("announceAdvancements", v) }
func (s *Server) PlayersSleepingPercentage() int { return s.GameRuleInt("playersSleepingPercentage") }
func (s *Server) SetPlayersSleepingPercentage(v int) {
	s.SetGameRuleInt("playersSleepingPercentage", v)
}
func (s *Server) SpawnRadius() int            { return s.GameRuleInt("spawnRadius") }
func (s *Server) SetSpawnRadius(v int)        { s.SetGameRuleInt("spawnRadius", v) }
func (s *Server) WaterSourceConversion() bool { return s.GameRuleBool("waterSourceConversion") }
func (s *Server) SetWaterSourceConversion(v bool) {
	s.SetGameRuleBool("waterSourceConversion", v)
}
func (s *Server) LavaSourceConversion() bool { return s.GameRuleBool("lavaSourceConversion") }
func (s *Server) SetLavaSourceConversion(v bool) {
	s.SetGameRuleBool("lavaSourceConversion", v)
}
func (s *Server) CommandModificationBlockLimit() int {
	v := s.GameRuleInt("commandModificationBlockLimit")
	if v <= 0 {
		return 32768
	}
	return v
}
func (s *Server) SetCommandModificationBlockLimit(v int) {
	s.SetGameRuleInt("commandModificationBlockLimit", v)
}
func (s *Server) MaxCommandChainLength() int {
	v := s.GameRuleInt("maxCommandChainLength")
	if v < 0 {
		return 0
	}
	return v
}
func (s *Server) SetMaxCommandChainLength(v int) {
	s.SetGameRuleInt("maxCommandChainLength", v)
}
func (s *Server) MaxCommandForkCount() int {
	v := s.GameRuleInt("maxCommandForkCount")
	if v < 0 {
		return 0
	}
	return v
}
func (s *Server) SetMaxCommandForkCount(v int) {
	s.SetGameRuleInt("maxCommandForkCount", v)
}
func (s *Server) CommandBlockOutput() bool     { return s.GameRuleBool("commandBlockOutput") }
func (s *Server) SetCommandBlockOutput(v bool) { s.SetGameRuleBool("commandBlockOutput", v) }
func (s *Server) LogAdminCommands() bool       { return s.GameRuleBool("logAdminCommands") }
func (s *Server) SetLogAdminCommands(v bool)   { s.SetGameRuleBool("logAdminCommands", v) }
func (s *Server) EnderPearlsVanishOnDeath() bool {
	return s.GameRuleBool("enderPearlsVanishOnDeath")
}
func (s *Server) SetEnderPearlsVanishOnDeath(v bool) {
	s.SetGameRuleBool("enderPearlsVanishOnDeath", v)
}
func (s *Server) ProjectilesCanBreakBlocks() bool {
	return s.GameRuleBool("projectilesCanBreakBlocks")
}
func (s *Server) SetProjectilesCanBreakBlocks(v bool) {
	s.SetGameRuleBool("projectilesCanBreakBlocks", v)
}
func (s *Server) AllowEnteringNetherUsingPortals() bool {
	return s.GameRuleBool("allowEnteringNetherUsingPortals")
}
func (s *Server) SetAllowEnteringNetherUsingPortals(v bool) {
	s.SetGameRuleBool("allowEnteringNetherUsingPortals", v)
}
func (s *Server) PlayersNetherPortalDefaultDelay() int {
	return s.GameRuleInt("playersNetherPortalDefaultDelay")
}
func (s *Server) SetPlayersNetherPortalDefaultDelay(v int) {
	s.SetGameRuleInt("playersNetherPortalDefaultDelay", v)
}
func (s *Server) PlayersNetherPortalCreativeDelay() int {
	return s.GameRuleInt("playersNetherPortalCreativeDelay")
}
func (s *Server) SetPlayersNetherPortalCreativeDelay(v int) {
	s.SetGameRuleInt("playersNetherPortalCreativeDelay", v)
}
func (s *Server) MinecartMaxSpeed() int     { return s.GameRuleInt("minecartMaxSpeed") }
func (s *Server) SetMinecartMaxSpeed(v int) { s.SetGameRuleInt("minecartMaxSpeed", v) }
func (s *Server) SnowAccumulationHeight() int {
	return s.GameRuleInt("snowAccumulationHeight")
}
func (s *Server) SetSnowAccumulationHeight(v int) {
	s.SetGameRuleInt("snowAccumulationHeight", v)
}
func (s *Server) SpawnChunkRadius() int        { return s.GameRuleInt("spawnChunkRadius") }
func (s *Server) SetSpawnChunkRadius(v int)    { s.SetGameRuleInt("spawnChunkRadius", v) }
func (s *Server) ForgiveDeadPlayers() bool     { return s.GameRuleBool("forgiveDeadPlayers") }
func (s *Server) SetForgiveDeadPlayers(v bool) { s.SetGameRuleBool("forgiveDeadPlayers", v) }
func (s *Server) UniversalAnger() bool         { return s.GameRuleBool("universalAnger") }
func (s *Server) SetUniversalAnger(v bool)     { s.SetGameRuleBool("universalAnger", v) }
func (s *Server) SpawnMonsters() bool          { return s.GameRuleBool("spawnMonsters") }
func (s *Server) SetSpawnMonsters(v bool)      { s.SetGameRuleBool("spawnMonsters", v) }
func (s *Server) LocatorBar() bool             { return s.GameRuleBool("locatorBar") }
func (s *Server) SetLocatorBar(v bool)         { s.SetGameRuleBool("locatorBar", v) }
func (s *Server) DoVinesSpread() bool          { return s.GameRuleBool("doVinesSpread") }
func (s *Server) SetDoVinesSpread(v bool)      { s.SetGameRuleBool("doVinesSpread", v) }
func (s *Server) DisableElytraMovementCheck() bool {
	return s.GameRuleBool("disableElytraMovementCheck")
}
func (s *Server) SetDisableElytraMovementCheck(v bool) {
	s.SetGameRuleBool("disableElytraMovementCheck", v)
}
func (s *Server) DisablePlayerMovementCheck() bool {
	return s.GameRuleBool("disablePlayerMovementCheck")
}
func (s *Server) SetDisablePlayerMovementCheck(v bool) {
	s.SetGameRuleBool("disablePlayerMovementCheck", v)
}

// DefaultGameMode returns the server's default game mode for new players (0=survival..3=spectator).
func (s *Server) DefaultGameMode() uint8 {
	if s == nil {
		return GameModeSurvival
	}
	ws := s.worldSettings()
	ws.mu.RLock()
	has := ws.hasDefaultGameMode
	mode := ws.defaultGameMode
	ws.mu.RUnlock()
	if has {
		return mode
	}
	return GameModeSurvival
}

// SetDefaultGameMode sets the server's default game mode for new players.
func (s *Server) SetDefaultGameMode(mode uint8) {
	if s == nil || mode > GameModeSpectator {
		return
	}
	ws := s.worldSettings()
	ws.mu.Lock()
	ws.hasDefaultGameMode = true
	ws.defaultGameMode = mode
	ws.mu.Unlock()
	_ = s.SaveWorldSettingsFile()
}

var activePlayerEnderPearls sync.Map // map[*PlayerSession][]int32

// RegisterPlayerEnderPearl records an in-flight ender pearl entity ID thrown by session.
func (s *Server) RegisterPlayerEnderPearl(session *PlayerSession, entityID int32) {
	if session == nil || entityID <= 0 {
		return
	}
	var cur []int32
	if v, ok := activePlayerEnderPearls.Load(session); ok {
		cur = append(cur, v.([]int32)...)
	}
	cur = append(cur, entityID)
	activePlayerEnderPearls.Store(session, cur)
}

// ActivePlayerEnderPearls returns the entity IDs of in-flight ender pearls thrown by session.
func (s *Server) ActivePlayerEnderPearls(session *PlayerSession) []int32 {
	if session == nil {
		return nil
	}
	if v, ok := activePlayerEnderPearls.Load(session); ok {
		src := v.([]int32)
		out := make([]int32, len(src))
		copy(out, src)
		return out
	}
	return nil
}

// ClearPlayerEnderPearlsOnDeath vanishes any in-flight ender pearls thrown by
// session when the enderPearlsVanishOnDeath game rule is true.
func (s *Server) ClearPlayerEnderPearlsOnDeath(session *PlayerSession) int {
	if s == nil || session == nil || !s.EnderPearlsVanishOnDeath() {
		return 0
	}
	v, ok := activePlayerEnderPearls.LoadAndDelete(session)
	if !ok {
		return 0
	}
	ids := v.([]int32)
	removed := 0
	for _, id := range ids {
		if s.entities != nil {
			if s.entities.Get(id) != nil {
				s.entities.Remove(id)
				s.Broadcast(protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{id}))
				removed++
				continue
			}
		}
		removed++
	}
	return removed
}

func (s *Server) syncFluidConversionRulesToCaches() {
	if s == nil {
		return
	}
	waterConv := s.WaterSourceConversion()
	lavaConv := s.LavaSourceConversion()
	if s.chunks != nil {
		s.chunks.SetWaterSourceConversion(waterConv)
		s.chunks.SetLavaSourceConversion(lavaConv)
	}
	if v, ok := serverDimensions.Load(s); ok {
		ds := v.(*serverDimensionState)
		ds.mu.Lock()
		caches := make([]*world.Cache, 0, len(ds.caches))
		for _, c := range ds.caches {
			if c != nil {
				caches = append(caches, c)
			}
		}
		ds.mu.Unlock()
		for _, c := range caches {
			c.SetWaterSourceConversion(waterConv)
			c.SetLavaSourceConversion(lavaConv)
		}
	}
}

// DropPlayerDeathInventoryAndXP drops all items in session's inventory (except
// items with minecraft:vanishing_curse) and experience orbs (min(level*7, 100))
// at session's position, clearing session's inventory, carried cursor item, and
// experience when keepInventory is false.
func (s *Server) DropPlayerDeathInventoryAndXP(session *PlayerSession) (droppedItemIDs []int32, droppedXP int32) {
	if s == nil || session == nil {
		return nil, 0
	}
	s.ClearPlayerEnderPearlsOnDeath(session)
	if s.KeepInventory() {
		return nil, 0
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)

	type droppedSlot struct {
		slot   int
		stack  world.ItemStack
		vanish bool
	}
	var toDrop []droppedSlot
	for slot := 0; slot < world.PlayerInventorySlots; slot++ {
		st := session.InventorySlot(slot)
		if st.IsEmpty() {
			continue
		}
		meta := GetSlotItemMeta(session, slot)
		vanish := meta.EnchantmentLevel("minecraft:vanishing_curse") > 0
		toDrop = append(toDrop, droppedSlot{slot: slot, stack: st, vanish: vanish})
		session.SetInventorySlot(slot, world.ItemStack{})
		SetSlotItemMeta(session, slot, ItemMeta{})
		SetSlotPotionType(session, slot, "")
		ClearSlotMapID(session, slot)
		ClearSlotArmorTrim(session, slot)
		ClearSlotBannerMeta(session, slot)
	}
	carried := session.CarriedItem()
	carriedMeta := GetCarriedItemMeta(session)
	if !carried.IsEmpty() {
		vanish := carriedMeta.EnchantmentLevel("minecraft:vanishing_curse") > 0
		toDrop = append(toDrop, droppedSlot{slot: -1, stack: carried, vanish: vanish})
		session.SetCarriedItem(world.ItemStack{})
	}

	for _, ds := range toDrop {
		if ds.vanish {
			continue
		}
		if id, _ := s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, ds.stack); id != 0 {
			droppedItemIDs = append(droppedItemIDs, id)
		}
	}

	lvl, totalXP, _ := session.Experience()
	if lvl > 0 || totalXP > 0 {
		if s.DoMobLoot() {
			xpDrop := lvl * 7
			if xpDrop > 100 {
				xpDrop = 100
			}
			if xpDrop > 0 {
				droppedXP = xpDrop
				s.SpawnExperienceOrbsInDimension(dim, snap.X, snap.Y+0.5, snap.Z, xpDrop)
			}
		}
		s.SetPlayerExperience(session, 0, 0, 0)
	}

	if session.send != nil {
		inv := session.Inventory()
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetContent, encodeContainerSetContentPacket(stateID, inv))
	}
	return droppedItemIDs, droppedXP
}

// CanSkipNightWithSleepingPlayers reports whether the current number of sleeping
// players in the Overworld satisfies the playersSleepingPercentage gamerule.
func (s *Server) CanSkipNightWithSleepingPlayers(sleepingCount, eligibleCount int) bool {
	if eligibleCount <= 0 || sleepingCount <= 0 {
		return false
	}
	pct := s.PlayersSleepingPercentage()
	if pct > 100 {
		return false
	}
	if pct <= 0 {
		return sleepingCount >= 1
	}
	required := int(math.Ceil(float64(eligibleCount) * float64(pct) / 100.0))
	if required < 1 {
		required = 1
	}
	return sleepingCount >= required
}

// MaxBlockInteractReach is the maximum allowed distance from player eye to block center
// in Survival/Adventure mode (vanilla block_interaction_range 4.5 + 1.5 margin = 6.0, or 8.0 center-to-center).
const MaxBlockInteractReach = 8.0

// CanInteractWithBlock reports whether session is within valid reach of block (x, y, z).
func (s *Server) CanInteractWithBlock(session *PlayerSession, x, y, z int) bool {
	if session == nil {
		return true
	}
	if y < world.MinY || y >= world.MinY+world.WorldHeight {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false
	}
	if snap.X == 0 && snap.Y == 0 && snap.Z == 0 {
		return true
	}
	dx := (float64(x) + 0.5) - snap.X
	dz := (float64(z) + 0.5) - snap.Z
	maxReach := MaxBlockInteractReach
	if snap.GameMode == GameModeCreative {
		maxReach = 64.0
	}
	return dx*dx+dz*dz <= maxReach*maxReach
}

// CanInteractWithEntity reports whether session is in the same dimension and within
// valid interaction reach of entityID.
func (s *Server) CanInteractWithEntity(session *PlayerSession, entityID int32) bool {
	if s == nil || session == nil {
		return true
	}
	snap := session.Snapshot()
	var tx, ty, tz float64
	var tDim string
	found := false
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			tx, ty, tz = ent.X, ent.Y, ent.Z
			tDim = ent.EffectiveDimension()
			found = true
		}
	}
	if !found {
		if p := s.playerByEntityID(entityID); p != nil {
			ps := p.Snapshot()
			tx, ty, tz = ps.X, ps.Y, ps.Z
			tDim = world.NormalizeDimension(ps.Dimension)
			found = true
		}
	}
	if !found {
		return false
	}
	if world.NormalizeDimension(snap.Dimension) != tDim {
		return false
	}
	if snap.X == 0 && snap.Y == 0 && snap.Z == 0 {
		return true
	}
	maxReach := MaxMeleeAttackReach
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
		maxReach = 64.0
	}
	dx := tx - snap.X
	dy := ty - snap.Y
	dz := tz - snap.Z
	return dx*dx+dy*dy+dz*dz <= maxReach*maxReach
}
