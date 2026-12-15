package server

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// VanillaDatapackID is the built-in vanilla datapack identifier.
	VanillaDatapackID = "vanilla"

	// maxDatapackFileBytes caps individual text/JSON files read from disk or zip archives.
	maxDatapackFileBytes = 4 << 20 // 4 MiB
)

// DatapackMeta describes a discovered datapack (built-in vanilla, directory, or .zip archive).
type DatapackMeta struct {
	ID          string
	Path        string
	IsZip       bool
	PackFormat  int
	MinFormat   int
	MaxFormat   int
	Description string
	Enabled     bool
	BuiltIn     bool
}

// DatapackRecipeDef holds a custom recipe parsed from data/<ns>/recipe/**/*.json.
type DatapackRecipeDef struct {
	ID          string
	PackID      string
	Type        string
	Category    string
	Group       string
	ResultID    string
	ResultCount int
	Experience  float64
	CookingTime int
	RawJSON     json.RawMessage
}

// DatapackReloadResult summarizes a LoadDatapacks or ReloadDatapacks pass.
type DatapackReloadResult struct {
	EnabledPacks   []string
	AvailablePacks []string
	Functions      int
	FunctionTags   int
	BlockTags      int
	ItemTags       int
	EntityTags     int
	Recipes        int
	LootTables     int
	Predicates     int
	LoadExecuted   int
	Errors         []string
}

type datapackRawTagEntry struct {
	ID       string
	Required bool
}

type datapackManager struct {
	mu sync.RWMutex

	loaded            bool
	hasPersistedState bool
	enabledOrder      []string
	disabledSet       map[string]bool

	packs        map[string]DatapackMeta
	functions    map[string][]string
	tagLists     map[string]map[string][]string            // kind -> tagID -> ordered leaf IDs
	tagSets      map[string]map[string]map[string]struct{} // kind -> tagID -> set of leaf IDs
	recipes      map[string]DatapackRecipeDef
	lootTables   map[string][]byte
	predicates   map[string][]byte
	loadFns      []string // immutable snapshot replaced on reload
	tickFns      []string // immutable snapshot replaced on reload
	fnExecutor   func(fnID string)
	hasTick      atomic.Bool
	lastErrors   []string
	lastWorldDir string
}

// datapackRegistry stores per-Server datapack managers and tracks how many
// active servers have non-empty #minecraft:tick function lists for O(1) idle skip.
type datapackRegistry struct {
	mu                sync.RWMutex
	byServer          map[*Server]*datapackManager
	activeTickServers atomic.Int32
}

var datapackReg datapackRegistry

func init() {
	registerServerCleanup(cleanupDatapacks)
}

func cleanupDatapacks(s *Server) {
	if s == nil {
		return
	}
	datapackReg.mu.Lock()
	var mgr *datapackManager
	if datapackReg.byServer != nil {
		mgr = datapackReg.byServer[s]
		delete(datapackReg.byServer, s)
	}
	datapackReg.mu.Unlock()
	if mgr != nil {
		mgr.setHasTick(false)
	}
}

func newDatapackManager() *datapackManager {
	m := &datapackManager{
		enabledOrder: []string{VanillaDatapackID},
		disabledSet:  make(map[string]bool),
		packs: map[string]DatapackMeta{
			VanillaDatapackID: {
				ID:          VanillaDatapackID,
				PackFormat:  94,
				MinFormat:   94,
				MaxFormat:   94,
				Description: "The default data for Minecraft",
				Enabled:     true,
				BuiltIn:     true,
			},
		},
		functions:  make(map[string][]string),
		tagLists:   make(map[string]map[string][]string),
		tagSets:    make(map[string]map[string]map[string]struct{}),
		recipes:    make(map[string]DatapackRecipeDef),
		lootTables: make(map[string][]byte),
		predicates: make(map[string][]byte),
	}
	return m
}

func (m *datapackManager) setHasTick(has bool) {
	prev := m.hasTick.Swap(has)
	if !prev && has {
		datapackReg.activeTickServers.Add(1)
	} else if prev && !has {
		datapackReg.activeTickServers.Add(-1)
	}
}

func (s *Server) getDatapackManager(create bool) *datapackManager {
	if s == nil {
		return nil
	}
	datapackReg.mu.RLock()
	mgr := datapackReg.byServer[s]
	datapackReg.mu.RUnlock()
	if mgr != nil || !create {
		return mgr
	}
	datapackReg.mu.Lock()
	if datapackReg.byServer == nil {
		datapackReg.byServer = make(map[*Server]*datapackManager)
	}
	mgr = datapackReg.byServer[s]
	if mgr == nil {
		mgr = newDatapackManager()
		datapackReg.byServer[s] = mgr
	}
	datapackReg.mu.Unlock()
	return mgr
}

func (s *Server) datapacksDirPath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "datapacks")
}

func (s *Server) datapacksDirExists() bool {
	dir := s.datapacksDirPath()
	if dir == "" {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

// autoLoadDatapacksIfPresent loads disk datapacks if <worldDir>/datapacks/ exists.
// Called on LoadLevelDat so datapacks are active on world startup with zero overhead
// when no datapacks directory exists.
func (s *Server) autoLoadDatapacksIfPresent() {
	if s == nil || !s.datapacksDirExists() {
		return
	}
	_ = s.LoadDatapacks()
}

// ensureDatapacksLoaded lazily loads <worldDir>/datapacks/ on first query if present.
func (s *Server) ensureDatapacksLoaded() *datapackManager {
	if s == nil {
		return nil
	}
	mgr := s.getDatapackManager(false)
	if mgr != nil {
		mgr.mu.RLock()
		loaded := mgr.loaded
		mgr.mu.RUnlock()
		if loaded {
			return mgr
		}
	}
	if s.datapacksDirExists() {
		_ = s.LoadDatapacks()
		return s.getDatapackManager(false)
	}
	return mgr
}

// DatapackPersistenceState returns the Enabled and Disabled pack ID lists for
// serialization into level.dat Data.DataPacks.
func (s *Server) DatapackPersistenceState() (enabled, disabled []string) {
	if s == nil {
		return []string{VanillaDatapackID}, nil
	}
	mgr := s.getDatapackManager(false)
	if mgr == nil {
		return []string{VanillaDatapackID}, nil
	}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()

	enabled = make([]string, 0, len(mgr.enabledOrder))
	hasVanilla := false
	for _, id := range mgr.enabledOrder {
		if id == "" {
			continue
		}
		if id == VanillaDatapackID {
			hasVanilla = true
		}
		enabled = append(enabled, id)
	}
	if !hasVanilla {
		enabled = append([]string{VanillaDatapackID}, enabled...)
	}

	if len(mgr.disabledSet) > 0 {
		disabled = make([]string, 0, len(mgr.disabledSet))
		for id := range mgr.disabledSet {
			if id != "" && id != VanillaDatapackID {
				disabled = append(disabled, id)
			}
		}
		sort.Strings(disabled)
	}
	return enabled, disabled
}

// ApplyDatapackPersistenceState restores Enabled and Disabled datapack lists
// loaded from level.dat Data.DataPacks.
func (s *Server) ApplyDatapackPersistenceState(enabled, disabled []string) {
	if s == nil {
		return
	}
	mgr := s.getDatapackManager(true)
	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	seenEn := make(map[string]bool, len(enabled)+1)
	newEnabled := make([]string, 0, len(enabled)+1)
	// Always keep vanilla first as the base layer.
	newEnabled = append(newEnabled, VanillaDatapackID)
	seenEn[VanillaDatapackID] = true

	for _, raw := range enabled {
		id := strings.TrimSpace(raw)
		if id == "" || seenEn[id] {
			continue
		}
		seenEn[id] = true
		newEnabled = append(newEnabled, id)
	}

	newDisabled := make(map[string]bool, len(disabled))
	for _, raw := range disabled {
		id := strings.TrimSpace(raw)
		if id == "" || id == VanillaDatapackID || seenEn[id] {
			continue
		}
		newDisabled[id] = true
	}

	mgr.enabledOrder = newEnabled
	mgr.disabledSet = newDisabled
	mgr.hasPersistedState = true
}

// FunctionPermissionLevel returns the configured permission level granted to
// datapack functions (clamped to [1..4], default 2).
func (s *Server) FunctionPermissionLevel() int {
	if s == nil || s.cfg.FunctionPermissionLevel <= 0 {
		return 2
	}
	if s.cfg.FunctionPermissionLevel > 4 {
		return 4
	}
	return s.cfg.FunctionPermissionLevel
}

// CommandRequiredPermissionLevel returns the vanilla permission level (0..4)
// required to execute a top-level command verb.
func CommandRequiredPermissionLevel(verb string) int {
	switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(verb, "/"))) {
	case "", "help", "list", "me", "msg", "tell", "w", "teammsg", "tm", "trigger", "seed", "return":
		return 0
	case "op", "deop", "ban", "ban-ip", "banlist", "pardon", "pardon-ip", "kick", "whitelist", "setidletimeout", "debug", "transfer":
		return 3
	case "stop", "save-all", "save-on", "save-off", "perf", "jfr":
		return 4
	default:
		return 2
	}
}

// CanFunctionExecuteCommand reports whether datapack functions on s have enough
// permission (FunctionPermissionLevel) to execute cmdLine.
func (s *Server) CanFunctionExecuteCommand(cmdLine string) bool {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cmdLine), "/"))
	if trimmed == "" {
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return true
	}
	level := s.FunctionPermissionLevel()
	if level < CommandRequiredPermissionLevel(fields[0]) {
		return false
	}
	if strings.EqualFold(fields[0], "execute") {
		for i := 1; i+1 < len(fields); i++ {
			if strings.EqualFold(fields[i], "run") {
				return level >= CommandRequiredPermissionLevel(fields[i+1])
			}
		}
	}
	return true
}

// SetDatapackFunctionExecutor registers the callback used to execute functions
// from #minecraft:load and #minecraft:tick.
func (s *Server) SetDatapackFunctionExecutor(fn func(fnID string)) {
	if s == nil {
		return
	}
	mgr := s.getDatapackManager(true)
	mgr.mu.Lock()
	mgr.fnExecutor = fn
	mgr.mu.Unlock()
}

// TickDatapackFunctions runs every function in the #minecraft:tick tag for one
// server tick. Performs a single O(1) atomic load and immediate return when no
// server has active tick functions (zero 20-TPS idle overhead).
func (s *Server) TickDatapackFunctions() int {
	if s == nil || datapackReg.activeTickServers.Load() == 0 {
		return 0
	}
	datapackReg.mu.RLock()
	mgr := datapackReg.byServer[s]
	datapackReg.mu.RUnlock()
	if mgr == nil || !mgr.hasTick.Load() {
		return 0
	}
	mgr.mu.RLock()
	tickFns := mgr.tickFns
	exec := mgr.fnExecutor
	mgr.mu.RUnlock()
	if exec == nil || len(tickFns) == 0 {
		return 0
	}
	for _, fnID := range tickFns {
		exec(fnID)
	}
	return len(tickFns)
}

// RunDatapackLoadFunctions runs every function in the #minecraft:load tag in
// order via the registered executor, returning the count executed.
func (s *Server) RunDatapackLoadFunctions() int {
	if s == nil {
		return 0
	}
	mgr := s.getDatapackManager(false)
	if mgr == nil {
		return 0
	}
	mgr.mu.RLock()
	loadFns := mgr.loadFns
	exec := mgr.fnExecutor
	mgr.mu.RUnlock()
	if exec == nil || len(loadFns) == 0 {
		return 0
	}
	for _, fnID := range loadFns {
		exec(fnID)
	}
	return len(loadFns)
}

// LoadDatapacks discovers and loads all enabled datapacks from
// <worldDir>/datapacks/ in priority order without executing #minecraft:load.
func (s *Server) LoadDatapacks() DatapackReloadResult {
	return s.reloadDatapacksInternal(false)
}

// ReloadDatapacks rescans <worldDir>/datapacks/, reloads all enabled datapacks
// in priority order, and immediately executes all #minecraft:load functions.
func (s *Server) ReloadDatapacks() DatapackReloadResult {
	return s.reloadDatapacksInternal(true)
}

func (s *Server) reloadDatapacksInternal(runLoad bool) DatapackReloadResult {
	var res DatapackReloadResult
	if s == nil {
		return res
	}
	mgr := s.getDatapackManager(true)

	// Discover packs on disk outside the manager lock.
	dir := s.datapacksDirPath()
	discovered, discErrs := discoverDiskDatapacks(dir)

	// Reconcile enabled/disabled priority order under lock, then extract the
	// ordered list of disk packs to parse outside the lock.
	mgr.mu.Lock()
	enabledIDs, availableIDs, packMap, toLoad := reconcileDatapackOrderLocked(mgr, discovered)
	mgr.mu.Unlock()

	// Parse enabled disk packs in priority order (lowest -> highest).
	functions := make(map[string][]string)
	rawTags := map[string]map[string][]datapackRawTagEntry{
		"function":    make(map[string][]datapackRawTagEntry),
		"block":       make(map[string][]datapackRawTagEntry),
		"item":        make(map[string][]datapackRawTagEntry),
		"entity_type": make(map[string][]datapackRawTagEntry),
	}
	recipes := make(map[string]DatapackRecipeDef)
	lootTables := make(map[string][]byte)
	predicates := make(map[string][]byte)
	allErrors := append([]string(nil), discErrs...)

	for _, meta := range toLoad {
		if meta.BuiltIn || meta.Path == "" {
			continue
		}
		packErrs := loadSingleDatapack(meta, functions, rawTags, recipes, lootTables, predicates)
		allErrors = append(allErrors, packErrs...)
	}

	// Resolve nested #tag references with cycle protection.
	tagLists := make(map[string]map[string][]string, len(rawTags))
	tagSets := make(map[string]map[string]map[string]struct{}, len(rawTags))
	for kind, kindRaw := range rawTags {
		lists := make(map[string][]string, len(kindRaw))
		sets := make(map[string]map[string]struct{}, len(kindRaw))
		for tagID := range kindRaw {
			resolved := resolveDatapackTagMembers(kindRaw, tagID)
			lists[tagID] = resolved
			set := make(map[string]struct{}, len(resolved))
			for _, elem := range resolved {
				set[elem] = struct{}{}
			}
			sets[tagID] = set
		}
		tagLists[kind] = lists
		tagSets[kind] = sets
	}

	loadFns := append([]string(nil), tagLists["function"]["minecraft:load"]...)
	tickFns := append([]string(nil), tagLists["function"]["minecraft:tick"]...)

	// Commit loaded state atomically under lock.
	mgr.mu.Lock()
	mgr.loaded = true
	mgr.lastWorldDir = s.cfg.WorldDir
	mgr.packs = packMap
	mgr.functions = functions
	mgr.tagLists = tagLists
	mgr.tagSets = tagSets
	mgr.recipes = recipes
	mgr.lootTables = lootTables
	mgr.predicates = predicates
	mgr.loadFns = loadFns
	mgr.tickFns = tickFns
	mgr.lastErrors = allErrors
	mgr.setHasTick(len(tickFns) > 0)
	mgr.mu.Unlock()

	res = DatapackReloadResult{
		EnabledPacks:   append([]string(nil), enabledIDs...),
		AvailablePacks: append([]string(nil), availableIDs...),
		Functions:      len(functions),
		FunctionTags:   len(tagLists["function"]),
		BlockTags:      len(tagLists["block"]),
		ItemTags:       len(tagLists["item"]),
		EntityTags:     len(tagLists["entity_type"]),
		Recipes:        len(recipes),
		LootTables:     len(lootTables),
		Predicates:     len(predicates),
		Errors:         allErrors,
	}

	if runLoad {
		res.LoadExecuted = s.RunDatapackLoadFunctions()
	}
	return res
}

func reconcileDatapackOrderLocked(mgr *datapackManager, discovered []DatapackMeta) (enabledIDs, availableIDs []string, packMap map[string]DatapackMeta, toLoad []DatapackMeta) {
	discMap := make(map[string]DatapackMeta, len(discovered))
	discOrder := make([]string, 0, len(discovered))
	for _, meta := range discovered {
		discMap[meta.ID] = meta
		discOrder = append(discOrder, meta.ID)
	}
	sort.Strings(discOrder)

	packMap = make(map[string]DatapackMeta, len(discovered)+1)
	vanillaMeta := DatapackMeta{
		ID:          VanillaDatapackID,
		PackFormat:  94,
		MinFormat:   94,
		MaxFormat:   94,
		Description: "The default data for Minecraft",
		Enabled:     true,
		BuiltIn:     true,
	}
	packMap[VanillaDatapackID] = vanillaMeta

	// Keep vanilla always enabled first.
	newEnabled := []string{VanillaDatapackID}
	enabledSet := map[string]bool{VanillaDatapackID: true}

	// Preserve existing enabled priority order for packs still present on disk.
	for _, id := range mgr.enabledOrder {
		if id == "" || id == VanillaDatapackID || enabledSet[id] {
			continue
		}
		if _, ok := discMap[id]; ok {
			enabledSet[id] = true
			newEnabled = append(newEnabled, id)
		}
	}

	// Newly discovered packs not explicitly disabled become enabled (Vanilla default).
	for _, id := range discOrder {
		if enabledSet[id] || mgr.disabledSet[id] {
			continue
		}
		enabledSet[id] = true
		newEnabled = append(newEnabled, id)
	}

	// Build available (discovered & disabled) list and refresh disabledSet for existing packs.
	availableIDs = make([]string, 0)
	for _, id := range discOrder {
		meta := discMap[id]
		if enabledSet[id] {
			meta.Enabled = true
		} else {
			meta.Enabled = false
			availableIDs = append(availableIDs, id)
		}
		packMap[id] = meta
	}

	// Update manager's enabledOrder; keep persisted disabled entries only if present
	// on disk (or when directory did not exist and we haven't seen disk yet).
	mgr.enabledOrder = newEnabled
	if len(discovered) > 0 || mgr.loaded {
		newDisabled := make(map[string]bool, len(availableIDs))
		for _, id := range availableIDs {
			newDisabled[id] = true
		}
		mgr.disabledSet = newDisabled
	}

	toLoad = make([]DatapackMeta, 0, len(newEnabled))
	for _, id := range newEnabled {
		if meta, ok := packMap[id]; ok {
			toLoad = append(toLoad, meta)
		}
	}
	return newEnabled, availableIDs, packMap, toLoad
}

// ListDatapacks returns the currently enabled pack IDs (in priority order) and
// available (discovered but disabled) pack IDs (sorted).
func (s *Server) ListDatapacks() (enabled, available []string) {
	if s == nil {
		return []string{VanillaDatapackID}, nil
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return []string{VanillaDatapackID}, nil
	}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()

	enabled = make([]string, 0, len(mgr.enabledOrder))
	hasVanilla := false
	for _, id := range mgr.enabledOrder {
		if _, ok := mgr.packs[id]; !ok && id != VanillaDatapackID {
			continue
		}
		if id == VanillaDatapackID {
			hasVanilla = true
		}
		enabled = append(enabled, id)
	}
	if !hasVanilla {
		enabled = append([]string{VanillaDatapackID}, enabled...)
	}

	for id, meta := range mgr.packs {
		if !meta.Enabled && id != VanillaDatapackID {
			available = append(available, id)
		}
	}
	sort.Strings(available)
	return enabled, available
}

// DatapackInfo returns metadata for a discovered datapack by ID or shorthand name.
func (s *Server) DatapackInfo(name string) (DatapackMeta, bool) {
	if s == nil {
		return DatapackMeta{}, false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		if strings.EqualFold(strings.Trim(strings.TrimSpace(name), `"'`), VanillaDatapackID) {
			return newDatapackManager().packs[VanillaDatapackID], true
		}
		return DatapackMeta{}, false
	}
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	id, ok := resolvePackIDLocked(mgr, name)
	if !ok {
		return DatapackMeta{}, false
	}
	meta, ok := mgr.packs[id]
	return meta, ok
}

// EnableDatapack enables a discovered datapack at highest priority ("last") and
// reloads active datapacks.
func (s *Server) EnableDatapack(name string) (bool, string) {
	return s.EnableDatapackWithPriority(name, "last", "")
}

// EnableDatapackWithPriority enables a discovered datapack with optional Vanilla
// priority placement: mode in {"", "last", "first", "before", "after"} and refPack
// for "before"/"after".
func (s *Server) EnableDatapackWithPriority(name, mode, refPack string) (bool, string) {
	if s == nil {
		return false, "Server unavailable"
	}
	cleanName := strings.Trim(strings.TrimSpace(name), `"'`)
	if cleanName == "" {
		return false, "Usage: /datapack enable <name> [first|last|before <existing>|after <existing>]"
	}
	if strings.EqualFold(cleanName, VanillaDatapackID) {
		return false, "Data pack 'vanilla' is already enabled!"
	}

	// Ensure initial discovery has run.
	_ = s.ensureDatapacksLoaded()
	mgr := s.getDatapackManager(true)

	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "" {
		normMode = "last"
	}
	switch normMode {
	case "first", "last", "before", "after":
	default:
		return false, fmt.Sprintf("Invalid datapack priority %q", mode)
	}

	mgr.mu.Lock()
	packID, found := resolvePackIDLocked(mgr, cleanName)
	mgr.mu.Unlock()

	if !found {
		// Rescan disk once in case the pack was just added to <worldDir>/datapacks/.
		discovered, _ := discoverDiskDatapacks(s.datapacksDirPath())
		mgr.mu.Lock()
		for _, meta := range discovered {
			if _, exists := mgr.packs[meta.ID]; !exists {
				meta.Enabled = false
				mgr.packs[meta.ID] = meta
				mgr.disabledSet[meta.ID] = true
			}
		}
		packID, found = resolvePackIDLocked(mgr, cleanName)
		mgr.mu.Unlock()
		if !found {
			return false, fmt.Sprintf("Unknown data pack '%s'", cleanName)
		}
	}

	if packID == VanillaDatapackID {
		return false, "Data pack 'vanilla' is already enabled!"
	}

	mgr.mu.Lock()
	for _, id := range mgr.enabledOrder {
		if id == packID {
			mgr.mu.Unlock()
			return false, fmt.Sprintf("Data pack '%s' is already enabled!", packID)
		}
	}

	insertIdx := len(mgr.enabledOrder)
	switch normMode {
	case "first":
		// Keep vanilla at index 0; "first" is lowest priority among custom packs.
		insertIdx = 1
		if insertIdx > len(mgr.enabledOrder) {
			insertIdx = len(mgr.enabledOrder)
		}
	case "last":
		insertIdx = len(mgr.enabledOrder)
	case "before", "after":
		refID, refFound := resolvePackIDLocked(mgr, refPack)
		if !refFound {
			mgr.mu.Unlock()
			return false, fmt.Sprintf("Unknown data pack '%s'", strings.Trim(strings.TrimSpace(refPack), `"'`))
		}
		refIdx := -1
		for i, id := range mgr.enabledOrder {
			if id == refID {
				refIdx = i
				break
			}
		}
		if refIdx < 0 {
			mgr.mu.Unlock()
			return false, fmt.Sprintf("Data pack '%s' is not enabled", refID)
		}
		if normMode == "before" {
			insertIdx = refIdx
			if insertIdx == 0 && len(mgr.enabledOrder) > 0 && mgr.enabledOrder[0] == VanillaDatapackID {
				insertIdx = 1
			}
		} else {
			insertIdx = refIdx + 1
		}
	}

	delete(mgr.disabledSet, packID)
	newOrder := make([]string, 0, len(mgr.enabledOrder)+1)
	newOrder = append(newOrder, mgr.enabledOrder[:insertIdx]...)
	newOrder = append(newOrder, packID)
	newOrder = append(newOrder, mgr.enabledOrder[insertIdx:]...)
	mgr.enabledOrder = newOrder
	if meta, ok := mgr.packs[packID]; ok {
		meta.Enabled = true
		mgr.packs[packID] = meta
	}
	mgr.mu.Unlock()

	// Reload active packs and run #minecraft:load.
	_ = s.ReloadDatapacks()
	return true, fmt.Sprintf("Enabled data pack [%s]", packID)
}

// DisableDatapack disables an enabled datapack (rejecting "vanilla") and reloads
// active datapacks.
func (s *Server) DisableDatapack(name string) (bool, string) {
	if s == nil {
		return false, "Server unavailable"
	}
	cleanName := strings.Trim(strings.TrimSpace(name), `"'`)
	if cleanName == "" {
		return false, "Usage: /datapack disable <name>"
	}
	if strings.EqualFold(cleanName, VanillaDatapackID) {
		return false, "Data pack 'vanilla' cannot be disabled"
	}

	_ = s.ensureDatapacksLoaded()
	mgr := s.getDatapackManager(true)

	mgr.mu.Lock()
	packID, found := resolvePackIDLocked(mgr, cleanName)
	if !found {
		mgr.mu.Unlock()
		return false, fmt.Sprintf("Unknown data pack '%s'", cleanName)
	}
	if packID == VanillaDatapackID {
		mgr.mu.Unlock()
		return false, "Data pack 'vanilla' cannot be disabled"
	}

	idx := -1
	for i, id := range mgr.enabledOrder {
		if id == packID {
			idx = i
			break
		}
	}
	if idx < 0 {
		mgr.mu.Unlock()
		return false, fmt.Sprintf("Data pack '%s' is already disabled!", packID)
	}

	mgr.enabledOrder = append(mgr.enabledOrder[:idx], mgr.enabledOrder[idx+1:]...)
	mgr.disabledSet[packID] = true
	if meta, ok := mgr.packs[packID]; ok {
		meta.Enabled = false
		mgr.packs[packID] = meta
	}
	mgr.mu.Unlock()

	// Reload active packs without the disabled pack.
	_ = s.ReloadDatapacks()
	return true, fmt.Sprintf("Disabled data pack [%s]", packID)
}

func resolvePackIDLocked(mgr *datapackManager, raw string) (string, bool) {
	clean := strings.Trim(strings.TrimSpace(raw), `"'`)
	if clean == "" {
		return "", false
	}
	if _, ok := mgr.packs[clean]; ok {
		return clean, true
	}
	if !strings.HasPrefix(clean, "file/") {
		withFile := "file/" + clean
		if _, ok := mgr.packs[withFile]; ok {
			return withFile, true
		}
	}
	lower := strings.ToLower(clean)
	lowerFile := "file/" + lower
	for id := range mgr.packs {
		lid := strings.ToLower(id)
		if lid == lower || lid == lowerFile {
			return id, true
		}
	}
	return "", false
}

// DatapackFunctionLines returns the parsed command lines for fnID from currently
// enabled disk datapacks.
func (s *Server) DatapackFunctionLines(fnID string) ([]string, bool) {
	if s == nil {
		return nil, false
	}
	norm := normalizeDatapackResourceID(fnID)
	if norm == "" {
		return nil, false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil, false
	}
	mgr.mu.RLock()
	lines, ok := mgr.functions[norm]
	mgr.mu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := make([]string, len(lines))
	copy(cp, lines)
	return cp, true
}

// ResolveFunctionLines resolves a function's command lines from enabled disk
// datapacks first, then falling back to in-memory functions registered via
// RegisterFunction (never leaking functions from disabled disk packs).
func (s *Server) ResolveFunctionLines(fnID string) ([]string, bool) {
	if s == nil {
		return nil, false
	}
	if lines, ok := s.DatapackFunctionLines(fnID); ok {
		return lines, true
	}
	norm := normalizeFunctionName(fnID)
	if norm == "" {
		return nil, false
	}
	aux := s.cmdAux()
	aux.mu.RLock()
	lines, ok := aux.functions[norm]
	aux.mu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := make([]string, len(lines))
	copy(cp, lines)
	return cp, true
}

// DatapackFunctionTagMembers returns the ordered resolved function IDs belonging
// to function tag tagID (accepting both "#ns:tag" and "ns:tag").
func (s *Server) DatapackFunctionTagMembers(tagID string) []string {
	return s.DatapackTagMembers("function", tagID)
}

// HasDatapackFunctionTag reports whether the function tag tagID exists in the
// currently loaded datapacks.
func (s *Server) HasDatapackFunctionTag(tagID string) bool {
	if s == nil {
		return false
	}
	norm := normalizeDatapackTagID(tagID)
	if norm == "" {
		return false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return false
	}
	mgr.mu.RLock()
	_, ok := mgr.tagLists["function"][norm]
	mgr.mu.RUnlock()
	return ok
}

// DatapackTagMembers returns the ordered resolved member IDs for the given tag
// kind ("function", "block", "item", "entity_type") and tagID.
func (s *Server) DatapackTagMembers(kind, tagID string) []string {
	if s == nil {
		return nil
	}
	normKind := normalizeDatapackTagKind(kind)
	normTag := normalizeDatapackTagID(tagID)
	if normKind == "" || normTag == "" {
		return nil
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil
	}
	mgr.mu.RLock()
	members := mgr.tagLists[normKind][normTag]
	mgr.mu.RUnlock()
	if len(members) == 0 {
		return nil
	}
	cp := make([]string, len(members))
	copy(cp, members)
	return cp
}

// IsInDatapackTag reports whether elemID is a member of datapack tag tagID of
// the specified kind ("block", "item", "entity_type", "function").
func (s *Server) IsInDatapackTag(kind, tagID, elemID string) bool {
	if s == nil {
		return false
	}
	normKind := normalizeDatapackTagKind(kind)
	normTag := normalizeDatapackTagID(tagID)
	normElem := normalizeDatapackResourceID(elemID)
	if normKind == "" || normTag == "" || normElem == "" {
		return false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return false
	}
	mgr.mu.RLock()
	set := mgr.tagSets[normKind][normTag]
	_, ok := set[normElem]
	mgr.mu.RUnlock()
	return ok
}

// DatapackRecipe returns the custom recipe definition for id ("ns:path").
func (s *Server) DatapackRecipe(id string) (DatapackRecipeDef, bool) {
	if s == nil {
		return DatapackRecipeDef{}, false
	}
	norm := normalizeDatapackResourceID(id)
	if norm == "" {
		return DatapackRecipeDef{}, false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return DatapackRecipeDef{}, false
	}
	mgr.mu.RLock()
	rec, ok := mgr.recipes[norm]
	mgr.mu.RUnlock()
	if !ok {
		return DatapackRecipeDef{}, false
	}
	rec.RawJSON = append(json.RawMessage(nil), rec.RawJSON...)
	return rec, true
}

// ListDatapackRecipes returns all loaded custom recipe IDs sorted alphabetically.
func (s *Server) ListDatapackRecipes() []string {
	if s == nil {
		return nil
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil
	}
	mgr.mu.RLock()
	out := make([]string, 0, len(mgr.recipes))
	for id := range mgr.recipes {
		out = append(out, id)
	}
	mgr.mu.RUnlock()
	sort.Strings(out)
	return out
}

// DatapackLootTable returns the raw JSON definition of loot table id ("ns:path").
func (s *Server) DatapackLootTable(id string) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	norm := normalizeDatapackResourceID(id)
	if norm == "" {
		return nil, false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil, false
	}
	mgr.mu.RLock()
	raw, ok := mgr.lootTables[norm]
	mgr.mu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp, true
}

// ListDatapackLootTables returns all loaded loot table IDs sorted alphabetically.
func (s *Server) ListDatapackLootTables() []string {
	if s == nil {
		return nil
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil
	}
	mgr.mu.RLock()
	out := make([]string, 0, len(mgr.lootTables))
	for id := range mgr.lootTables {
		out = append(out, id)
	}
	mgr.mu.RUnlock()
	sort.Strings(out)
	return out
}

// DatapackPredicate returns the raw JSON definition of predicate id ("ns:path").
func (s *Server) DatapackPredicate(id string) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	norm := normalizeDatapackResourceID(id)
	if norm == "" {
		return nil, false
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil, false
	}
	mgr.mu.RLock()
	raw, ok := mgr.predicates[norm]
	mgr.mu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp, true
}

// ListDatapackPredicates returns all loaded predicate IDs sorted alphabetically.
func (s *Server) ListDatapackPredicates() []string {
	if s == nil {
		return nil
	}
	mgr := s.ensureDatapacksLoaded()
	if mgr == nil {
		return nil
	}
	mgr.mu.RLock()
	out := make([]string, 0, len(mgr.predicates))
	for id := range mgr.predicates {
		out = append(out, id)
	}
	mgr.mu.RUnlock()
	sort.Strings(out)
	return out
}

// --- Discovery & Parsing Helpers ---

func normalizeDatapackResourceID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}

func normalizeDatapackTagID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "#")
	return normalizeDatapackResourceID(s)
}

func normalizeDatapackTagKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "function", "functions":
		return "function"
	case "block", "blocks":
		return "block"
	case "item", "items":
		return "item"
	case "entity_type", "entity_types", "entity", "entities":
		return "entity_type"
	default:
		return ""
	}
}

func discoverDiskDatapacks(datapacksDir string) ([]DatapackMeta, []string) {
	if datapacksDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(datapacksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("read datapacks dir: %v", err)}
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	var (
		packs []DatapackMeta
		errs  []string
	)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(datapacksDir, name)
		if entry.IsDir() {
			mcmetaPath := filepath.Join(fullPath, "pack.mcmeta")
			raw, err := readLimitedFile(mcmetaPath, maxDatapackFileBytes)
			if err != nil {
				if !os.IsNotExist(err) {
					errs = append(errs, fmt.Sprintf("%s: read pack.mcmeta: %v", name, err))
				}
				continue
			}
			meta, err := parsePackMCMeta(raw)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: parse pack.mcmeta: %v", name, err))
				continue
			}
			meta.ID = "file/" + name
			meta.Path = fullPath
			meta.IsZip = false
			packs = append(packs, meta)
			continue
		}

		if strings.HasSuffix(strings.ToLower(name), ".zip") {
			meta, err := readZipPackMCMeta(fullPath)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
				continue
			}
			meta.ID = "file/" + name
			meta.Path = fullPath
			meta.IsZip = true
			packs = append(packs, meta)
		}
	}
	return packs, errs
}

func readLimitedFile(filePath string, limit int64) ([]byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

func readZipPackMCMeta(zipPath string) (DatapackMeta, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return DatapackMeta{}, fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		clean := cleanZipEntryName(f.Name)
		if clean == "pack.mcmeta" && !f.FileInfo().IsDir() {
			rc, err := f.Open()
			if err != nil {
				return DatapackMeta{}, fmt.Errorf("open pack.mcmeta: %w", err)
			}
			raw, err := io.ReadAll(io.LimitReader(rc, maxDatapackFileBytes))
			_ = rc.Close()
			if err != nil {
				return DatapackMeta{}, fmt.Errorf("read pack.mcmeta: %w", err)
			}
			return parsePackMCMeta(raw)
		}
	}
	return DatapackMeta{}, fmt.Errorf("missing pack.mcmeta")
}

func cleanZipEntryName(name string) string {
	s := strings.ReplaceAll(name, "\\", "/")
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func stripUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func parsePackMCMeta(raw []byte) (DatapackMeta, error) {
	raw = stripUTF8BOM(raw)
	var doc struct {
		Pack *struct {
			PackFormat       json.RawMessage `json:"pack_format"`
			MinFormat        json.RawMessage `json:"min_format"`
			MaxFormat        json.RawMessage `json:"max_format"`
			SupportedFormats json.RawMessage `json:"supported_formats"`
			Description      json.RawMessage `json:"description"`
		} `json:"pack"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return DatapackMeta{}, err
	}
	if doc.Pack == nil {
		return DatapackMeta{}, fmt.Errorf("missing 'pack' object")
	}
	var meta DatapackMeta
	if v, ok := parsePackFormatNumber(doc.Pack.PackFormat); ok {
		meta.PackFormat = v
	}
	if v, ok := parsePackFormatNumber(doc.Pack.MinFormat); ok {
		meta.MinFormat = v
	}
	if v, ok := parsePackFormatNumber(doc.Pack.MaxFormat); ok {
		meta.MaxFormat = v
	}
	if len(doc.Pack.SupportedFormats) > 0 && (meta.MinFormat == 0 || meta.MaxFormat == 0) {
		minF, maxF := parseSupportedFormats(doc.Pack.SupportedFormats)
		if meta.MinFormat == 0 && minF > 0 {
			meta.MinFormat = minF
		}
		if meta.MaxFormat == 0 && maxF > 0 {
			meta.MaxFormat = maxF
		}
	}
	if meta.PackFormat == 0 && meta.MinFormat > 0 {
		meta.PackFormat = meta.MinFormat
	}
	if meta.MinFormat == 0 && meta.PackFormat > 0 {
		meta.MinFormat = meta.PackFormat
	}
	if meta.MaxFormat == 0 && meta.PackFormat > 0 {
		meta.MaxFormat = meta.PackFormat
	}
	meta.Description = parsePackDescription(doc.Pack.Description)
	return meta, nil
}

func parsePackFormatNumber(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int(f), true
	}
	var arr []int
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return arr[0], true
	}
	return 0, false
}

func parseSupportedFormats(raw json.RawMessage) (minF, maxF int) {
	if v, ok := parsePackFormatNumber(raw); ok {
		// Check if it was a [min, max] 2-element array first.
		var arr []int
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) >= 2 {
			return arr[0], arr[1]
		}
		return v, v
	}
	var obj struct {
		MinInclusive int `json:"min_inclusive"`
		MaxInclusive int `json:"max_inclusive"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return obj.MinInclusive, obj.MaxInclusive
	}
	return 0, 0
}

func parsePackDescription(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var obj struct {
		Text  string            `json:"text"`
		Extra []json.RawMessage `json:"extra"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		var sb strings.Builder
		sb.WriteString(obj.Text)
		for _, ex := range obj.Extra {
			sb.WriteString(parsePackDescription(ex))
		}
		return sb.String()
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		var sb strings.Builder
		for _, el := range arr {
			sb.WriteString(parsePackDescription(el))
		}
		return sb.String()
	}
	return ""
}

type datapackFileEntry struct {
	relPath     string // slash-separated, starts with "data/"
	isCanonical bool   // singular 1.21+/26.1.2 dir overrides legacy plural dir
	read        func() ([]byte, error)
}

func loadSingleDatapack(
	meta DatapackMeta,
	functions map[string][]string,
	rawTags map[string]map[string][]datapackRawTagEntry,
	recipes map[string]DatapackRecipeDef,
	lootTables map[string][]byte,
	predicates map[string][]byte,
) []string {
	var (
		entries []datapackFileEntry
		errs    []string
		closer  io.Closer
	)

	if meta.IsZip {
		zr, err := zip.OpenReader(meta.Path)
		if err != nil {
			return []string{fmt.Sprintf("%s: open zip: %v", meta.ID, err)}
		}
		closer = zr
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				continue
			}
			rel := cleanZipEntryName(zf.Name)
			if !strings.HasPrefix(rel, "data/") {
				continue
			}
			fileRef := zf
			entries = append(entries, datapackFileEntry{
				relPath:     rel,
				isCanonical: isCanonicalDatapackPath(rel),
				read: func() ([]byte, error) {
					rc, err := fileRef.Open()
					if err != nil {
						return nil, err
					}
					defer rc.Close()
					return io.ReadAll(io.LimitReader(rc, maxDatapackFileBytes))
				},
			})
		}
	} else {
		dataRoot := filepath.Join(meta.Path, "data")
		if st, err := os.Stat(dataRoot); err == nil && st.IsDir() {
			walkErr := filepath.WalkDir(dataRoot, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					errs = append(errs, fmt.Sprintf("%s: walk %s: %v", meta.ID, p, err))
					return nil
				}
				if d.IsDir() {
					return nil
				}
				relFS, err := filepath.Rel(meta.Path, p)
				if err != nil {
					return nil
				}
				rel := filepath.ToSlash(relFS)
				fullPath := p
				entries = append(entries, datapackFileEntry{
					relPath:     rel,
					isCanonical: isCanonicalDatapackPath(rel),
					read: func() ([]byte, error) {
						return readLimitedFile(fullPath, maxDatapackFileBytes)
					},
				})
				return nil
			})
			if walkErr != nil {
				errs = append(errs, fmt.Sprintf("%s: walk data: %v", meta.ID, walkErr))
			}
		}
	}
	if closer != nil {
		defer closer.Close()
	}

	// Deterministic order: legacy plural directories first, canonical singular directories second,
	// then lexicographical path order.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].isCanonical != entries[j].isCanonical {
			return !entries[i].isCanonical
		}
		return entries[i].relPath < entries[j].relPath
	})

	for _, e := range entries {
		if err := processDatapackEntry(meta.ID, e, functions, rawTags, recipes, lootTables, predicates); err != nil {
			errs = append(errs, fmt.Sprintf("%s:%s: %v", meta.ID, e.relPath, err))
		}
	}
	return errs
}

func isCanonicalDatapackPath(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) < 4 || parts[0] != "data" {
		return true
	}
	switch parts[2] {
	case "functions", "recipes", "loot_tables", "predicates":
		return false
	case "tags":
		if len(parts) >= 5 {
			switch parts[3] {
			case "functions", "blocks", "items", "entity_types":
				return false
			}
		}
	}
	return true
}

func processDatapackEntry(
	packID string,
	e datapackFileEntry,
	functions map[string][]string,
	rawTags map[string]map[string][]datapackRawTagEntry,
	recipes map[string]DatapackRecipeDef,
	lootTables map[string][]byte,
	predicates map[string][]byte,
) error {
	parts := strings.Split(e.relPath, "/")
	if len(parts) < 4 || parts[0] != "data" {
		return nil
	}
	ns := strings.ToLower(strings.TrimSpace(parts[1]))
	if ns == "" {
		return nil
	}
	category := parts[2]

	switch category {
	case "function", "functions":
		sub := strings.Join(parts[3:], "/")
		if !strings.HasSuffix(strings.ToLower(sub), ".mcfunction") {
			return nil
		}
		raw, err := e.read()
		if err != nil {
			return err
		}
		fnPath := strings.ToLower(sub[:len(sub)-len(".mcfunction")])
		fnID := ns + ":" + fnPath
		functions[fnID] = parseMCFunction(string(stripUTF8BOM(raw)))

	case "tags":
		if len(parts) < 5 {
			return nil
		}
		kind := normalizeDatapackTagKind(parts[3])
		if kind == "" {
			return nil
		}
		sub := strings.Join(parts[4:], "/")
		if !strings.HasSuffix(strings.ToLower(sub), ".json") {
			return nil
		}
		raw, err := e.read()
		if err != nil {
			return err
		}
		replace, entries, err := parseDatapackTagJSON(stripUTF8BOM(raw))
		if err != nil {
			return err
		}
		tagPath := strings.ToLower(sub[:len(sub)-len(".json")])
		tagID := ns + ":" + tagPath
		kindMap := rawTags[kind]
		if replace {
			kindMap[tagID] = append([]datapackRawTagEntry(nil), entries...)
		} else {
			kindMap[tagID] = append(kindMap[tagID], entries...)
		}

	case "recipe", "recipes":
		sub := strings.Join(parts[3:], "/")
		if !strings.HasSuffix(strings.ToLower(sub), ".json") {
			return nil
		}
		raw, err := e.read()
		if err != nil {
			return err
		}
		recPath := strings.ToLower(sub[:len(sub)-len(".json")])
		recID := ns + ":" + recPath
		recDef, err := parseDatapackRecipeJSON(recID, packID, stripUTF8BOM(raw))
		if err != nil {
			return err
		}
		recipes[recID] = recDef

	case "loot_table", "loot_tables":
		sub := strings.Join(parts[3:], "/")
		if !strings.HasSuffix(strings.ToLower(sub), ".json") {
			return nil
		}
		raw, err := e.read()
		if err != nil {
			return err
		}
		clean := stripUTF8BOM(raw)
		if !json.Valid(clean) {
			return fmt.Errorf("invalid loot_table JSON")
		}
		ltPath := strings.ToLower(sub[:len(sub)-len(".json")])
		ltID := ns + ":" + ltPath
		lootTables[ltID] = append([]byte(nil), clean...)

	case "predicate", "predicates":
		sub := strings.Join(parts[3:], "/")
		if !strings.HasSuffix(strings.ToLower(sub), ".json") {
			return nil
		}
		raw, err := e.read()
		if err != nil {
			return err
		}
		clean := stripUTF8BOM(raw)
		if !json.Valid(clean) {
			return fmt.Errorf("invalid predicate JSON")
		}
		predPath := strings.ToLower(sub[:len(sub)-len(".json")])
		predID := ns + ":" + predPath
		predicates[predID] = append([]byte(nil), clean...)
	}

	return nil
}

// parseMCFunction parses a .mcfunction file into executable command lines:
//   - strips blank lines and comment lines starting with '#'
//   - supports Vanilla backslash ('\') line continuation
//   - preserves '$' macro lines intact
//   - strips optional leading '/' from non-macro command lines
func parseMCFunction(content string) []string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	physLines := strings.Split(content, "\n")

	out := make([]string, 0, len(physLines))
	var contBuf strings.Builder
	continuing := false

	flushLine := func(raw string) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			return
		}
		if strings.HasPrefix(line, "$") {
			out = append(out, line)
			return
		}
		if strings.HasPrefix(line, "/") {
			line = strings.TrimSpace(line[1:])
		}
		if line != "" {
			out = append(out, line)
		}
	}

	for _, raw := range physLines {
		trimmed := strings.TrimSpace(raw)
		if !continuing {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
		} else {
			// Trim leading whitespace on continuation lines (Vanilla FunctionBuilder semantics).
			raw = strings.TrimLeft(raw, " \t")
		}

		// Trim trailing whitespace to detect trailing backslash continuation.
		rtrimmed := strings.TrimRight(raw, " \t")
		if strings.HasSuffix(rtrimmed, "\\") {
			segment := rtrimmed[:len(rtrimmed)-1]
			if !continuing {
				segment = strings.TrimLeft(segment, " \t")
			}
			contBuf.WriteString(segment)
			continuing = true
			continue
		}

		if continuing {
			contBuf.WriteString(rtrimmed)
			flushLine(contBuf.String())
			contBuf.Reset()
			continuing = false
		} else {
			flushLine(trimmed)
		}
	}

	if continuing && contBuf.Len() > 0 {
		flushLine(contBuf.String())
	}
	return out
}

func parseDatapackTagJSON(raw []byte) (replace bool, entries []datapackRawTagEntry, err error) {
	var doc struct {
		Replace bool              `json:"replace"`
		Values  []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false, nil, err
	}
	entries = make([]datapackRawTagEntry, 0, len(doc.Values))
	for _, v := range doc.Values {
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			s = strings.TrimSpace(s)
			if s != "" {
				entries = append(entries, datapackRawTagEntry{ID: s, Required: true})
			}
			continue
		}
		var obj struct {
			ID       string `json:"id"`
			Required *bool  `json:"required"`
		}
		if err := json.Unmarshal(v, &obj); err == nil {
			id := strings.TrimSpace(obj.ID)
			if id != "" {
				req := true
				if obj.Required != nil {
					req = *obj.Required
				}
				entries = append(entries, datapackRawTagEntry{ID: id, Required: req})
			}
		}
	}
	return doc.Replace, entries, nil
}

// resolveDatapackTagMembers flattens nested "#ns:tag" references in deterministic
// order with cycle protection and deduplication.
func resolveDatapackTagMembers(rawMap map[string][]datapackRawTagEntry, rootTagID string) []string {
	var (
		out      []string
		seenElem = make(map[string]bool)
		visiting = make(map[string]bool)
	)
	var visit func(tagID string)
	visit = func(tagID string) {
		if visiting[tagID] {
			return // cycle protection
		}
		visiting[tagID] = true
		defer delete(visiting, tagID)

		for _, entry := range rawMap[tagID] {
			if strings.HasPrefix(entry.ID, "#") {
				refTag := normalizeDatapackTagID(entry.ID)
				if refTag != "" {
					if _, exists := rawMap[refTag]; exists {
						visit(refTag)
					}
				}
				continue
			}
			elem := normalizeDatapackResourceID(entry.ID)
			if elem != "" && !seenElem[elem] {
				seenElem[elem] = true
				out = append(out, elem)
			}
		}
	}
	visit(rootTagID)
	return out
}

func parseDatapackRecipeJSON(id, packID string, raw []byte) (DatapackRecipeDef, error) {
	if !json.Valid(raw) {
		return DatapackRecipeDef{}, fmt.Errorf("invalid recipe JSON")
	}
	var doc struct {
		Type        string          `json:"type"`
		Category    string          `json:"category"`
		Group       string          `json:"group"`
		Result      json.RawMessage `json:"result"`
		Experience  float64         `json:"experience"`
		CookingTime int             `json:"cookingtime"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return DatapackRecipeDef{}, err
	}
	rec := DatapackRecipeDef{
		ID:          id,
		PackID:      packID,
		Type:        normalizeDatapackResourceID(doc.Type),
		Category:    doc.Category,
		Group:       doc.Group,
		ResultCount: 1,
		Experience:  doc.Experience,
		CookingTime: doc.CookingTime,
		RawJSON:     append(json.RawMessage(nil), raw...),
	}
	if len(doc.Result) > 0 {
		var s string
		if err := json.Unmarshal(doc.Result, &s); err == nil {
			rec.ResultID = normalizeDatapackResourceID(s)
		} else {
			var resObj struct {
				ID    string `json:"id"`
				Item  string `json:"item"`
				Count int    `json:"count"`
			}
			if err := json.Unmarshal(doc.Result, &resObj); err == nil {
				if resObj.ID != "" {
					rec.ResultID = normalizeDatapackResourceID(resObj.ID)
				} else if resObj.Item != "" {
					rec.ResultID = normalizeDatapackResourceID(resObj.Item)
				}
				if resObj.Count > 0 {
					rec.ResultCount = resObj.Count
				}
			}
		}
	}
	return rec, nil
}
