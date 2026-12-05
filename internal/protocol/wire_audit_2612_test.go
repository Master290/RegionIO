package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	"slices"
	"testing"
)

type auditedPacketID struct {
	name string
	val  int32
	want int32
}

// TestProtocol775CompletePacketIDAudit audits EVERY packet ID constant in
// internal/protocol/ids.go across all states and directions (Handshaking,
// Status, Login, Configuration, Play) for:
//  1. Exhaustive AST coverage of ids.go (no unaudited packet ID constants).
//  2. Exact protocol 775 (Minecraft Java 26.1.2) numeric values.
//  3. Zero duplicate IDs within any (phase, direction).
//  4. Zero negative or out-of-range IDs.
//  5. Strict monotonic ordering matching ids.go declarations.
func TestProtocol775CompletePacketIDAudit(t *testing.T) {
	if ProtocolVersion != 775 {
		t.Fatalf("ProtocolVersion = %d, want 775", ProtocolVersion)
	}
	if GameVersion != "26.1.2" {
		t.Fatalf("GameVersion = %q, want %q", GameVersion, "26.1.2")
	}

	type phaseSpec struct {
		label      string
		maxID      int32
		contiguous bool
		entries    []auditedPacketID
	}

	phases := []phaseSpec{
		{
			label:      "handshaking/serverbound",
			maxID:      0x00,
			contiguous: true,
			entries: []auditedPacketID{
				{"HandshakeID", HandshakeID, 0x00},
			},
		},
		{
			label:      "status/serverbound",
			maxID:      0x01,
			contiguous: true,
			entries: []auditedPacketID{
				{"StatusRequestID", StatusRequestID, 0x00},
				{"PingRequestID", PingRequestID, 0x01},
			},
		},
		{
			label:      "status/clientbound",
			maxID:      0x01,
			contiguous: true,
			entries: []auditedPacketID{
				{"StatusResponseID", StatusResponseID, 0x00},
				{"PongResponseID", PongResponseID, 0x01},
			},
		},
		{
			label:      "login/serverbound",
			maxID:      0x04,
			contiguous: true,
			entries: []auditedPacketID{
				{"LoginStartID", LoginStartID, 0x00},
				{"EncryptionResponse", EncryptionResponse, 0x01},
				{"LoginPluginResponse", LoginPluginResponse, 0x02},
				{"LoginAcknowledgedID", LoginAcknowledgedID, 0x03},
				{"CookieResponseLogin", CookieResponseLogin, 0x04},
			},
		},
		{
			label:      "login/clientbound",
			maxID:      0x05,
			contiguous: true,
			entries: []auditedPacketID{
				{"LoginDisconnectID", LoginDisconnectID, 0x00},
				{"EncryptionRequest", EncryptionRequest, 0x01},
				{"LoginSuccessID", LoginSuccessID, 0x02},
				{"SetCompressionID", SetCompressionID, 0x03},
				{"LoginPluginReq", LoginPluginReq, 0x04},
				{"CookieRequestLogin", CookieRequestLogin, 0x05},
			},
		},
		{
			label:      "configuration/serverbound",
			maxID:      0x09,
			contiguous: true,
			entries: []auditedPacketID{
				{"ConfigClientInformation", ConfigClientInformation, 0x00},
				{"ConfigCookieResponse", ConfigCookieResponse, 0x01},
				{"ConfigCustomPayload", ConfigCustomPayload, 0x02},
				{"ConfigFinishServerbound", ConfigFinishServerbound, 0x03},
				{"ConfigKeepAliveServer", ConfigKeepAliveServer, 0x04},
				{"ConfigPong", ConfigPong, 0x05},
				{"ConfigResourcePackResp", ConfigResourcePackResp, 0x06},
				{"ConfigKnownPacksServer", ConfigKnownPacksServer, 0x07},
				{"ConfigCustomClickAction", ConfigCustomClickAction, 0x08},
				{"ConfigAcceptCodeOfConduct", ConfigAcceptCodeOfConduct, 0x09},
			},
		},
		{
			label:      "configuration/clientbound",
			maxID:      0x13,
			contiguous: true,
			entries: []auditedPacketID{
				{"ConfigCookieRequest", ConfigCookieRequest, 0x00},
				{"ConfigCustomPayloadCB", ConfigCustomPayloadCB, 0x01},
				{"ConfigDisconnect", ConfigDisconnect, 0x02},
				{"ConfigFinishClientbound", ConfigFinishClientbound, 0x03},
				{"ConfigKeepAliveCB", ConfigKeepAliveCB, 0x04},
				{"ConfigPing", ConfigPing, 0x05},
				{"ConfigResetChat", ConfigResetChat, 0x06},
				{"ConfigRegistryData", ConfigRegistryData, 0x07},
				{"ConfigResourcePackPop", ConfigResourcePackPop, 0x08},
				{"ConfigResourcePackPush", ConfigResourcePackPush, 0x09},
				{"ConfigStoreCookie", ConfigStoreCookie, 0x0a},
				{"ConfigTransfer", ConfigTransfer, 0x0b},
				{"ConfigUpdateEnabledFeatures", ConfigUpdateEnabledFeatures, 0x0c},
				{"ConfigUpdateTags", ConfigUpdateTags, 0x0d},
				{"ConfigKnownPacksCB", ConfigKnownPacksCB, 0x0e},
				{"ConfigCustomReportDetails", ConfigCustomReportDetails, 0x0f},
				{"ConfigServerLinks", ConfigServerLinks, 0x10},
				{"ConfigClearDialog", ConfigClearDialog, 0x11},
				{"ConfigShowDialog", ConfigShowDialog, 0x12},
				{"ConfigCodeOfConduct", ConfigCodeOfConduct, 0x13},
			},
		},
		{
			label:      "play/clientbound",
			maxID:      0x8c,
			contiguous: false, // 0x1a..0x1e reserved for debug subscription/sample packets in 26.1.2
			entries: []auditedPacketID{
				{"PlayBundleDelimiter", PlayBundleDelimiter, 0x00},
				{"PlayAddEntity", PlayAddEntity, 0x01},
				{"PlayAnimate", PlayAnimate, 0x02},
				{"PlayAwardStats", PlayAwardStats, 0x03},
				{"PlayBlockChangedAck", PlayBlockChangedAck, 0x04},
				{"PlayBlockDestruction", PlayBlockDestruction, 0x05},
				{"PlayBlockEntityData", PlayBlockEntityData, 0x06},
				{"PlayBlockEvent", PlayBlockEvent, 0x07},
				{"PlayBlockUpdate", PlayBlockUpdate, 0x08},
				{"PlayBossEvent", PlayBossEvent, 0x09},
				{"PlayChangeDifficulty", PlayChangeDifficulty, 0x0a},
				{"PlayChunkBatchFinished", PlayChunkBatchFinished, 0x0b},
				{"PlayChunkBatchStart", PlayChunkBatchStart, 0x0c},
				{"PlayChunksBiomes", PlayChunksBiomes, 0x0d},
				{"PlayClearTitles", PlayClearTitles, 0x0e},
				{"PlayCommandSuggestions", PlayCommandSuggestions, 0x0f},
				{"PlayCommands", PlayCommands, 0x10},
				{"PlayContainerClose", PlayContainerClose, 0x11},
				{"PlayContainerSetContent", PlayContainerSetContent, 0x12},
				{"PlayContainerSetData", PlayContainerSetData, 0x13},
				{"PlayContainerSetSlot", PlayContainerSetSlot, 0x14},
				{"PlayCookieRequest", PlayCookieRequest, 0x15},
				{"PlayCooldown", PlayCooldown, 0x16},
				{"PlayCustomChatCompletions", PlayCustomChatCompletions, 0x17},
				{"PlayCustomPayloadCB", PlayCustomPayloadCB, 0x18},
				{"PlayDamageEvent", PlayDamageEvent, 0x19},
				{"PlayDeleteChat", PlayDeleteChat, 0x1f},
				{"PlayDisconnect", PlayDisconnect, 0x20},
				{"PlayDisguisedChat", PlayDisguisedChat, 0x21},
				{"PlayEntityEvent", PlayEntityEvent, 0x22},
				{"PlayEntityPositionSync", PlayEntityPositionSync, 0x23},
				{"PlayExplode", PlayExplode, 0x24},
				{"PlayForgetLevelChunk", PlayForgetLevelChunk, 0x25},
				{"PlayGameEvent", PlayGameEvent, 0x26},
				{"PlayGameRuleValues", PlayGameRuleValues, 0x27},
				{"PlayGameTestHighlightPos", PlayGameTestHighlightPos, 0x28},
				{"PlayHorseScreenOpen", PlayHorseScreenOpen, 0x29},
				{"PlayHurtAnimation", PlayHurtAnimation, 0x2a},
				{"PlayInitializeBorder", PlayInitializeBorder, 0x2b},
				{"PlayKeepAliveCB", PlayKeepAliveCB, 0x2c},
				{"PlayLevelChunk", PlayLevelChunk, 0x2d},
				{"PlayLevelEvent", PlayLevelEvent, 0x2e},
				{"PlayLevelParticles", PlayLevelParticles, 0x2f},
				{"PlayLightUpdate", PlayLightUpdate, 0x30},
				{"PlayLogin", PlayLogin, 0x31},
				{"PlayLowDiskSpaceWarning", PlayLowDiskSpaceWarning, 0x32},
				{"PlayMapItemData", PlayMapItemData, 0x33},
				{"PlayMerchantOffers", PlayMerchantOffers, 0x34},
				{"PlayMoveEntityPos", PlayMoveEntityPos, 0x35},
				{"PlayMoveEntityPosRot", PlayMoveEntityPosRot, 0x36},
				{"PlayMoveMinecartAlongTrack", PlayMoveMinecartAlongTrack, 0x37},
				{"PlayMoveEntityRot", PlayMoveEntityRot, 0x38},
				{"PlayMoveVehicle", PlayMoveVehicle, 0x39},
				{"PlayOpenBook", PlayOpenBook, 0x3a},
				{"PlayOpenScreen", PlayOpenScreen, 0x3b},
				{"PlayOpenSignEditor", PlayOpenSignEditor, 0x3c},
				{"PlayPing", PlayPing, 0x3d},
				{"PlayPongResponse", PlayPongResponse, 0x3e},
				{"PlayPlaceGhostRecipe", PlayPlaceGhostRecipe, 0x3f},
				{"PlayAbilities", PlayAbilities, 0x40},
				{"PlayPlayerChat", PlayPlayerChat, 0x41},
				{"PlayPlayerCombatEnd", PlayPlayerCombatEnd, 0x42},
				{"PlayPlayerCombatEnter", PlayPlayerCombatEnter, 0x43},
				{"PlayPlayerCombatKill", PlayPlayerCombatKill, 0x44},
				{"PlayPlayerInfoRemove", PlayPlayerInfoRemove, 0x45},
				{"PlayPlayerInfoUpdate", PlayPlayerInfoUpdate, 0x46},
				{"PlayPlayerLookAt", PlayPlayerLookAt, 0x47},
				{"PlayPlayerPosition", PlayPlayerPosition, 0x48},
				{"PlayPlayerRotation", PlayPlayerRotation, 0x49},
				{"PlayRecipeBookAdd", PlayRecipeBookAdd, 0x4a},
				{"PlayRecipeBookRemove", PlayRecipeBookRemove, 0x4b},
				{"PlayRecipeBookSettings", PlayRecipeBookSettings, 0x4c},
				{"PlayRemoveEntities", PlayRemoveEntities, 0x4d},
				{"PlayRemoveMobEffect", PlayRemoveMobEffect, 0x4e},
				{"PlayResetScore", PlayResetScore, 0x4f},
				{"PlayResourcePackPop", PlayResourcePackPop, 0x50},
				{"PlayResourcePackPush", PlayResourcePackPush, 0x51},
				{"PlayRespawn", PlayRespawn, 0x52},
				{"PlayRotateHead", PlayRotateHead, 0x53},
				{"PlaySectionBlocksUpdate", PlaySectionBlocksUpdate, 0x54},
				{"PlaySelectAdvancementsTab", PlaySelectAdvancementsTab, 0x55},
				{"PlayServerData", PlayServerData, 0x56},
				{"PlaySetActionBarText", PlaySetActionBarText, 0x57},
				{"PlaySetBorderCenter", PlaySetBorderCenter, 0x58},
				{"PlaySetBorderLerpSize", PlaySetBorderLerpSize, 0x59},
				{"PlaySetBorderSize", PlaySetBorderSize, 0x5a},
				{"PlaySetBorderWarningDelay", PlaySetBorderWarningDelay, 0x5b},
				{"PlaySetBorderWarningDistance", PlaySetBorderWarningDistance, 0x5c},
				{"PlaySetCamera", PlaySetCamera, 0x5d},
				{"PlayChunkCacheCenter", PlayChunkCacheCenter, 0x5e},
				{"PlayChunkCacheRadius", PlayChunkCacheRadius, 0x5f},
				{"PlaySetCursorItem", PlaySetCursorItem, 0x60},
				{"PlayDefaultSpawnPos", PlayDefaultSpawnPos, 0x61},
				{"PlaySetDisplayObjective", PlaySetDisplayObjective, 0x62},
				{"PlaySetEntityData", PlaySetEntityData, 0x63},
				{"PlaySetEntityLink", PlaySetEntityLink, 0x64},
				{"PlaySetEntityMotion", PlaySetEntityMotion, 0x65},
				{"PlaySetEquipment", PlaySetEquipment, 0x66},
				{"PlaySetExperience", PlaySetExperience, 0x67},
				{"PlaySetHealth", PlaySetHealth, 0x68},
				{"PlaySetHeldSlot", PlaySetHeldSlot, 0x69},
				{"PlaySetObjective", PlaySetObjective, 0x6a},
				{"PlaySetPassengers", PlaySetPassengers, 0x6b},
				{"PlaySetPlayerInventory", PlaySetPlayerInventory, 0x6c},
				{"PlaySetPlayerTeam", PlaySetPlayerTeam, 0x6d},
				{"PlaySetScore", PlaySetScore, 0x6e},
				{"PlaySetSimulationDistance", PlaySetSimulationDistance, 0x6f},
				{"PlaySetSubtitleText", PlaySetSubtitleText, 0x70},
				{"PlaySetTime", PlaySetTime, 0x71},
				{"PlaySetTitleText", PlaySetTitleText, 0x72},
				{"PlaySetTitlesAnimation", PlaySetTitlesAnimation, 0x73},
				{"PlaySoundEntity", PlaySoundEntity, 0x74},
				{"PlaySound", PlaySound, 0x75},
				{"PlayStartConfiguration", PlayStartConfiguration, 0x76},
				{"PlayStopSound", PlayStopSound, 0x77},
				{"PlayStoreCookie", PlayStoreCookie, 0x78},
				{"PlaySystemChat", PlaySystemChat, 0x79},
				{"PlayTabList", PlayTabList, 0x7a},
				{"PlayTagQuery", PlayTagQuery, 0x7b},
				{"PlayTakeItemEntity", PlayTakeItemEntity, 0x7c},
				{"PlayTeleportEntity", PlayTeleportEntity, 0x7d},
				{"PlayTestInstanceBlockStatus", PlayTestInstanceBlockStatus, 0x7e},
				{"PlayTickingState", PlayTickingState, 0x7f},
				{"PlayTickingStep", PlayTickingStep, 0x80},
				{"PlayTransfer", PlayTransfer, 0x81},
				{"PlayUpdateAdvancements", PlayUpdateAdvancements, 0x82},
				{"PlayUpdateAttributes", PlayUpdateAttributes, 0x83},
				{"PlayUpdateMobEffect", PlayUpdateMobEffect, 0x84},
				{"PlayUpdateRecipes", PlayUpdateRecipes, 0x85},
				{"PlayUpdateTags", PlayUpdateTags, 0x86},
				{"PlayProjectilePower", PlayProjectilePower, 0x87},
				{"PlayCustomReportDetails", PlayCustomReportDetails, 0x88},
				{"PlayServerLinks", PlayServerLinks, 0x89},
				{"PlayWaypoint", PlayWaypoint, 0x8a},
				{"PlayClearDialog", PlayClearDialog, 0x8b},
				{"PlayShowDialog", PlayShowDialog, 0x8c},
			},
		},
		{
			label:      "play/serverbound",
			maxID:      0x44,
			contiguous: true,
			entries: []auditedPacketID{
				{"PlayAcceptTeleport", PlayAcceptTeleport, 0x00},
				{"PlayAttack", PlayAttack, 0x01},
				{"PlayBlockEntityTagQuerySB", PlayBlockEntityTagQuerySB, 0x02},
				{"PlayBundleItemSelectedSB", PlayBundleItemSelectedSB, 0x03},
				{"PlayChangeDifficultySB", PlayChangeDifficultySB, 0x04},
				{"PlayChangeGameModeSB", PlayChangeGameModeSB, 0x05},
				{"PlayChatAckSB", PlayChatAckSB, 0x06},
				{"PlayChatCommand", PlayChatCommand, 0x07},
				{"PlayChatCommandSigned", PlayChatCommandSigned, 0x08},
				{"PlayChatMessage", PlayChatMessage, 0x09},
				{"PlayChatSessionUpdateSB", PlayChatSessionUpdateSB, 0x0a},
				{"PlayChunkBatchReceivedSB", PlayChunkBatchReceivedSB, 0x0b},
				{"PlayClientCommand", PlayClientCommand, 0x0c},
				{"PlayClientTickEnd", PlayClientTickEnd, 0x0d},
				{"PlayClientInformation", PlayClientInformation, 0x0e},
				{"PlayCommandSuggestionSB", PlayCommandSuggestionSB, 0x0f},
				{"PlayConfigurationAcknowledged", PlayConfigurationAcknowledged, 0x10},
				{"PlayContainerButtonClick", PlayContainerButtonClick, 0x11},
				{"PlayContainerClick", PlayContainerClick, 0x12},
				{"PlayContainerCloseSB", PlayContainerCloseSB, 0x13},
				{"PlayContainerSlotStateChanged", PlayContainerSlotStateChanged, 0x14},
				{"PlayCookieResponseSB", PlayCookieResponseSB, 0x15},
				{"PlayCustomPayload", PlayCustomPayload, 0x16},
				{"PlayDebugSubscriptionRequestSB", PlayDebugSubscriptionRequestSB, 0x17},
				{"PlayEditBook", PlayEditBook, 0x18},
				{"PlayEntityTagQuerySB", PlayEntityTagQuerySB, 0x19},
				{"PlayInteract", PlayInteract, 0x1a},
				{"PlayJigsawGenerateSB", PlayJigsawGenerateSB, 0x1b},
				{"PlayKeepAliveServer", PlayKeepAliveServer, 0x1c},
				{"PlayLockDifficultySB", PlayLockDifficultySB, 0x1d},
				{"PlayMovePos", PlayMovePos, 0x1e},
				{"PlayMovePosRot", PlayMovePosRot, 0x1f},
				{"PlayMoveRot", PlayMoveRot, 0x20},
				{"PlayMoveStatusOnly", PlayMoveStatusOnly, 0x21},
				{"PlayMoveVehicleSB", PlayMoveVehicleSB, 0x22},
				{"PlayPaddleBoatSB", PlayPaddleBoatSB, 0x23},
				{"PlayPickItemFromBlockSB", PlayPickItemFromBlockSB, 0x24},
				{"PlayPickItemFromEntitySB", PlayPickItemFromEntitySB, 0x25},
				{"PlayPingRequestSB", PlayPingRequestSB, 0x26},
				{"PlayPlaceRecipe", PlayPlaceRecipe, 0x27},
				{"PlayPlayerAbilitiesSB", PlayPlayerAbilitiesSB, 0x28},
				{"PlayPlayerAction", PlayPlayerAction, 0x29},
				{"PlayPlayerCommand", PlayPlayerCommand, 0x2a},
				{"PlayPlayerInputSB", PlayPlayerInputSB, 0x2b},
				{"PlayPlayerLoaded", PlayPlayerLoaded, 0x2c},
				{"PlayPongSB", PlayPongSB, 0x2d},
				{"PlayRecipeBookChangeSettings", PlayRecipeBookChangeSettings, 0x2e},
				{"PlayRecipeBookSeenRecipe", PlayRecipeBookSeenRecipe, 0x2f},
				{"PlayRenameItem", PlayRenameItem, 0x30},
				{"PlayResourcePackSB", PlayResourcePackSB, 0x31},
				{"PlaySeenAdvancements", PlaySeenAdvancements, 0x32},
				{"PlaySelectTrade", PlaySelectTrade, 0x33},
				{"PlaySetBeaconSB", PlaySetBeaconSB, 0x34},
				{"PlaySetCarriedItem", PlaySetCarriedItem, 0x35},
				{"PlaySetCommandBlockSB", PlaySetCommandBlockSB, 0x36},
				{"PlaySetCommandMinecartSB", PlaySetCommandMinecartSB, 0x37},
				{"PlaySetCreativeSlot", PlaySetCreativeSlot, 0x38},
				{"PlaySetGameRuleSB", PlaySetGameRuleSB, 0x39},
				{"PlaySetJigsawBlockSB", PlaySetJigsawBlockSB, 0x3a},
				{"PlaySetStructureBlockSB", PlaySetStructureBlockSB, 0x3b},
				{"PlaySetTestBlockSB", PlaySetTestBlockSB, 0x3c},
				{"PlaySignUpdate", PlaySignUpdate, 0x3d},
				{"PlaySpectateEntitySB", PlaySpectateEntitySB, 0x3e},
				{"PlaySwingSB", PlaySwingSB, 0x3f},
				{"PlayTeleportToEntitySB", PlayTeleportToEntitySB, 0x40},
				{"PlayTestInstanceBlockActionSB", PlayTestInstanceBlockActionSB, 0x41},
				{"PlayUseItemOn", PlayUseItemOn, 0x42},
				{"PlayUseItem", PlayUseItem, 0x43},
				{"PlayCustomClickActionSB", PlayCustomClickActionSB, 0x44},
			},
		},
	}

	// Non-packet auxiliary constants declared at the bottom of ids.go.
	nonPacketConsts := map[string]bool{
		"EntityTypeExperienceOrb":          true,
		"EntityTypeVillager":               true,
		"GameEventNoRespawnBlockAvailable": true,
		"GameEventChangeGameMode":          true,
		"GameEventWinGame":                 true,
		"GameEventEnableRespawnScreen":     true,
		"GameEventLimitedCrafting":         true,
		"GameEventStartWaitingChunks":      true,
		"RespawnKeepNothing":               true,
		"RespawnKeepAttributes":            true,
		"RespawnKeepEntityData":            true,
		"RespawnKeepAllData":               true,
		"NextStateStatus":                  true,
		"NextStateLogin":                   true,
		"NextStateTransfer":                true,
	}

	auditedNames := make(map[string]string, 256)
	for _, phase := range phases {
		seenID := make(map[int32]string, len(phase.entries))
		prevID := int32(-1)
		for idx, e := range phase.entries {
			if e.val < 0 || e.val > phase.maxID {
				t.Errorf("%s %s = %#x out of valid range [0x00, %#x]", phase.label, e.name, e.val, phase.maxID)
			}
			if e.val != e.want {
				t.Errorf("%s %s = %#x, want %#x (protocol 775 / 26.1.2)", phase.label, e.name, e.val, e.want)
			}
			if prevName, dup := seenID[e.val]; dup {
				t.Errorf("%s duplicate packet ID %#x: %s and %s", phase.label, e.val, prevName, e.name)
			}
			seenID[e.val] = e.name

			if e.val <= prevID {
				t.Errorf("%s %s (%#x) breaks strict monotonicity after %#x", phase.label, e.name, e.val, prevID)
			}
			if phase.contiguous && e.val != int32(idx) {
				t.Errorf("%s %s = %#x breaks contiguous sequence, expected %#x", phase.label, e.name, e.val, idx)
			}
			prevID = e.val

			if prevPhase, dupName := auditedNames[e.name]; dupName {
				t.Errorf("constant %s listed in both %s and %s", e.name, prevPhase, phase.label)
			}
			auditedNames[e.name] = phase.label
		}
	}

	// Verify auxiliary constants in ids.go as well.
	if EntityTypeExperienceOrb != 49 || EntityTypeVillager != 139 {
		t.Fatalf("unexpected EntityType constants: xp=%d villager=%d", EntityTypeExperienceOrb, EntityTypeVillager)
	}
	if GameEventNoRespawnBlockAvailable != 0 || GameEventChangeGameMode != 3 || GameEventWinGame != 4 ||
		GameEventEnableRespawnScreen != 11 || GameEventLimitedCrafting != 12 || GameEventStartWaitingChunks != 13 {
		t.Fatal("GameEvent sub-ID mismatch")
	}
	if RespawnKeepNothing != 0x00 || RespawnKeepAttributes != 0x01 || RespawnKeepEntityData != 0x02 || RespawnKeepAllData != 0x03 {
		t.Fatal("RespawnKeep bitflags mismatch")
	}
	if NextStateStatus != 1 || NextStateLogin != 2 || NextStateTransfer != 3 {
		t.Fatal("NextState constants mismatch")
	}
	for s, want := range map[State]string{
		StateHandshaking:   "handshaking",
		StateStatus:        "status",
		StateLogin:         "login",
		StateConfiguration: "configuration",
		StatePlay:          "play",
		State(99):          "unknown",
	} {
		if got := s.String(); got != want {
			t.Errorf("State(%d).String() = %q, want %q", s, got, want)
		}
	}

	// Parse ids.go via go/ast to guarantee ZERO constants in ids.go were missed.
	fset := token.NewFileSet()
	fileAST, err := parser.ParseFile(fset, "ids.go", nil, 0)
	if err != nil {
		t.Fatalf("parse ids.go AST: %v", err)
	}
	astConsts := make(map[string]bool)
	for _, decl := range fileAST.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, ident := range vs.Names {
				name := ident.Name
				astConsts[name] = true
				if _, ok := auditedNames[name]; !ok && !nonPacketConsts[name] {
					t.Errorf("ids.go constant %q is NOT audited in TestProtocol775CompletePacketIDAudit", name)
				}
			}
		}
	}
	for name := range auditedNames {
		if !astConsts[name] {
			t.Errorf("audited packet constant %q not found in ids.go AST", name)
		}
	}
	for name := range nonPacketConsts {
		if !astConsts[name] {
			t.Errorf("auxiliary constant %q not found in ids.go AST", name)
		}
	}
}

// TestProtocol775WireCodecVarIntAndVarLong audits VarInt & VarLong round-trip,
// exact encoded lengths, boundary values, truncated inputs, and overlong rejection.
func TestProtocol775WireCodecVarIntAndVarLong(t *testing.T) {
	varIntCases := []struct {
		v       int32
		wantLen int
	}{
		{0, 1},
		{1, 1},
		{127, 1},
		{128, 2},
		{255, 2},
		{16383, 2},
		{16384, 3},
		{2097151, 3},
		{2097152, 4},
		{268435455, 4},
		{268435456, 5},
		{math.MaxInt32, 5},
		{-1, 5},
		{-2147483648, 5},
	}

	for _, tc := range varIntCases {
		enc := AppendVarInt(nil, tc.v)
		if len(enc) != tc.wantLen {
			t.Fatalf("AppendVarInt(%d) len=%d, want %d", tc.v, len(enc), tc.wantLen)
		}
		if VarIntLen(tc.v) != tc.wantLen {
			t.Fatalf("VarIntLen(%d)=%d, want %d", tc.v, VarIntLen(tc.v), tc.wantLen)
		}

		// ReadVarInt via bytes.Reader
		got, n, err := ReadVarInt(bytes.NewReader(enc))
		if err != nil || got != tc.v || n != tc.wantLen {
			t.Fatalf("ReadVarInt(%d) = (%d, %d, %v), want (%d, %d, nil)", tc.v, got, n, err, tc.v, tc.wantLen)
		}

		// Writer/Reader round-trip
		w := NewWriter(8).VarInt(tc.v)
		if !bytes.Equal(w.Bytes(), enc) {
			t.Fatalf("Writer.VarInt(%d) mismatch", tc.v)
		}
		r := NewReader(w.Bytes())
		rGot, err := r.VarInt()
		if err != nil || rGot != tc.v || r.Remaining() != 0 {
			t.Fatalf("Reader.VarInt(%d) = (%d, rem=%d, err=%v)", tc.v, rGot, r.Remaining(), err)
		}

		// Truncated prefixes must fail with ErrShortBuffer / io.EOF.
		for cut := 0; cut < len(enc); cut++ {
			if _, err := NewReader(enc[:cut]).VarInt(); !errors.Is(err, ErrShortBuffer) {
				t.Fatalf("truncated VarInt(%d) cut=%d: err=%v, want ErrShortBuffer", tc.v, cut, err)
			}
			if _, _, err := ReadVarInt(bytes.NewReader(enc[:cut])); !errors.Is(err, io.EOF) {
				t.Fatalf("ReadVarInt truncated(%d) cut=%d: err=%v, want io.EOF", tc.v, cut, err)
			}
		}
	}

	// Overlong (>5 bytes) VarInt must be rejected with ErrVarIntTooBig.
	overlong32 := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01}
	if _, err := NewReader(overlong32).VarInt(); !errors.Is(err, ErrVarIntTooBig) {
		t.Fatalf("Reader.VarInt(overlong) err=%v, want ErrVarIntTooBig", err)
	}
	if _, _, err := ReadVarInt(bytes.NewReader(overlong32)); !errors.Is(err, ErrVarIntTooBig) {
		t.Fatalf("ReadVarInt(overlong) err=%v, want ErrVarIntTooBig", err)
	}

	varLongCases := []struct {
		v       int64
		wantLen int
	}{
		{0, 1},
		{1, 1},
		{127, 1},
		{128, 2},
		{16383, 2},
		{16384, 3},
		{1<<21 - 1, 3},
		{1 << 21, 4},
		{1<<28 - 1, 4},
		{1 << 28, 5},
		{1 << 35, 6},
		{1 << 42, 7},
		{1 << 49, 8},
		{1 << 56, 9},
		{math.MaxInt64, 9},
		{-1, 10},
		{math.MinInt64, 10},
	}

	for _, tc := range varLongCases {
		enc := AppendVarLong(nil, tc.v)
		if len(enc) != tc.wantLen {
			t.Fatalf("AppendVarLong(%d) len=%d, want %d", tc.v, len(enc), tc.wantLen)
		}
		got, n, err := ReadVarLong(bytes.NewReader(enc))
		if err != nil || got != tc.v || n != tc.wantLen {
			t.Fatalf("ReadVarLong(%d) = (%d, %d, %v), want (%d, %d, nil)", tc.v, got, n, err, tc.v, tc.wantLen)
		}
		w := NewWriter(12).VarLong(tc.v)
		r := NewReader(w.Bytes())
		rGot, err := r.VarLong()
		if err != nil || rGot != tc.v || r.Remaining() != 0 {
			t.Fatalf("Reader.VarLong(%d) = (%d, rem=%d, err=%v)", tc.v, rGot, r.Remaining(), err)
		}
		for cut := 0; cut < len(enc); cut++ {
			if _, err := NewReader(enc[:cut]).VarLong(); !errors.Is(err, ErrShortBuffer) {
				t.Fatalf("truncated VarLong(%d) cut=%d: err=%v, want ErrShortBuffer", tc.v, cut, err)
			}
		}
	}

	overlong64 := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}
	if _, err := NewReader(overlong64).VarLong(); !errors.Is(err, ErrVarIntTooBig) {
		t.Fatalf("Reader.VarLong(overlong) err=%v, want ErrVarIntTooBig", err)
	}
	if _, _, err := ReadVarLong(bytes.NewReader(overlong64)); !errors.Is(err, ErrVarIntTooBig) {
		t.Fatalf("ReadVarLong(overlong) err=%v, want ErrVarIntTooBig", err)
	}
}

// TestProtocol775WireCodecPositionLPVec3UUIDStringBitSetByteArray audits all
// remaining primitive wire codecs in protocol 775.
func TestProtocol775WireCodecPositionLPVec3UUIDStringBitSetByteArray(t *testing.T) {
	// 1. Position (x:26 | z:26 | y:12 packed signed 64-bit big-endian).
	posCases := [][3]int{
		{0, 0, 0},
		{1, 64, -1},
		{-1, -64, 319},
		{33554431, 2047, 33554431},    // max 26-bit x/z, max 12-bit y
		{-33554432, -2048, -33554432}, // min 26-bit x/z, min 12-bit y
		{123456, -320, -654321},
	}
	for _, pos := range posCases {
		w := NewWriter(8).Position(pos[0], pos[1], pos[2])
		if w.Len() != 8 {
			t.Fatalf("Position wire len = %d, want 8", w.Len())
		}
		r := NewReader(w.Bytes())
		gx, gy, gz, err := r.Position()
		if err != nil || gx != pos[0] || gy != pos[1] || gz != pos[2] || r.Remaining() != 0 {
			t.Fatalf("Position(%v) round-trip = (%d,%d,%d) rem=%d err=%v", pos, gx, gy, gz, r.Remaining(), err)
		}
	}
	if _, _, _, err := NewReader([]byte{1, 2, 3, 4, 5, 6, 7}).Position(); !errors.Is(err, ErrShortBuffer) {
		t.Fatalf("short Position err=%v, want ErrShortBuffer", err)
	}

	// 2. LPVec3 (MC 26.1.2 variable-length low-precision vector).
	lpZero := NewWriter(8).LPVec3(0, 0, 0)
	if !bytes.Equal(lpZero.Bytes(), []byte{0}) {
		t.Fatalf("LPVec3(0,0,0) = %x, want 00", lpZero.Bytes())
	}
	if x, y, z, err := NewReader(lpZero.Bytes()).LPVec3(); err != nil || x != 0 || y != 0 || z != 0 {
		t.Fatalf("LPVec3(0,0,0) decode = (%v,%v,%v,%v)", x, y, z, err)
	}

	lpCases := []struct {
		x, y, z float64
		wantLen int
	}{
		{0.5, -0.25, 0.75, 6},      // scale 1 (no VarInt continuation)
		{-1.8, 2.5, 0.0, 6},        // scale 3 (no VarInt continuation)
		{3.5, -4.0, 1.25, 7},       // scale 4 (1-byte VarInt continuation)
		{-120.5, 45.25, 511.75, 8}, // scale 512 (2-byte VarInt continuation)
		{100000.0, -50000.0, 25000.0, 9},
	}
	for _, tc := range lpCases {
		w := NewWriter(16).LPVec3(tc.x, tc.y, tc.z)
		if w.Len() != tc.wantLen {
			t.Fatalf("LPVec3(%v,%v,%v) len=%d, want %d", tc.x, tc.y, tc.z, w.Len(), tc.wantLen)
		}
		r := NewReader(w.Bytes())
		gx, gy, gz, err := r.LPVec3()
		if err != nil || r.Remaining() != 0 {
			t.Fatalf("LPVec3(%v,%v,%v) decode err=%v rem=%d", tc.x, tc.y, tc.z, err, r.Remaining())
		}
		maxAbs := math.Max(math.Abs(tc.x), math.Max(math.Abs(tc.y), math.Abs(tc.z)))
		tol := math.Ceil(maxAbs) / 16383.0 * 1.1
		if math.Abs(gx-tc.x) > tol || math.Abs(gy-tc.y) > tol || math.Abs(gz-tc.z) > tol {
			t.Fatalf("LPVec3(%v,%v,%v) -> (%v,%v,%v) exceeded tol=%v", tc.x, tc.y, tc.z, gx, gy, gz, tol)
		}
	}
	// NaN sanitization & max clamping in LPVec3.
	wNaN := NewWriter(16).LPVec3(math.NaN(), math.NaN(), math.NaN())
	if !bytes.Equal(wNaN.Bytes(), []byte{0}) {
		t.Fatalf("LPVec3(NaN) = %x, want 00", wNaN.Bytes())
	}
	if _, _, _, err := NewReader([]byte{0x01, 0x02, 0x03}).LPVec3(); !errors.Is(err, ErrShortBuffer) {
		t.Fatalf("truncated LPVec3 err=%v, want ErrShortBuffer", err)
	}

	// 3. UUID (16-byte big-endian).
	uuids := [][16]byte{
		{},
		{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0x4c, 0xde, 0x8f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16},
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
	}
	for _, u := range uuids {
		w := NewWriter(16).UUID(u)
		r := NewReader(w.Bytes())
		got, err := r.UUID()
		if err != nil || got != u || r.Remaining() != 0 {
			t.Fatalf("UUID(%x) round-trip = (%x, rem=%d, err=%v)", u, got, r.Remaining(), err)
		}
	}
	if _, err := NewReader(make([]byte, 15)).UUID(); !errors.Is(err, ErrShortBuffer) {
		t.Fatalf("short UUID err=%v, want ErrShortBuffer", err)
	}

	// 4. String (VarInt byte length + valid UTF-8, bounded by MaxStringLen).
	strCases := []string{
		"",
		"minecraft:overworld",
		"Hero of the Village — 26.1.2",
		"日本語テスト ⚔️🔥",
		string(bytes.Repeat([]byte("a"), 4096)),
	}
	for _, s := range strCases {
		w := NewWriter(len(s) + 5).String(s)
		r := NewReader(w.Bytes())
		got, err := r.String()
		if err != nil || got != s || r.Remaining() != 0 {
			t.Fatalf("String(len=%d) round-trip failed: err=%v rem=%d", len(s), err, r.Remaining())
		}
	}
	// Invalid UTF-8 rejected.
	badUTF8 := NewWriter(8).VarInt(2).Raw([]byte{0xff, 0xfe}).Bytes()
	if _, err := NewReader(badUTF8).String(); !errors.Is(err, ErrInvalidString) {
		t.Fatalf("invalid UTF-8 err=%v, want ErrInvalidString", err)
	}
	// Negative / oversized string length rejected.
	negStr := NewWriter(8).VarInt(-1).Bytes()
	if _, err := NewReader(negStr).String(); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("negative String len err=%v, want ErrStringTooLong", err)
	}
	tooLongStr := NewWriter(MaxStringLen + 10).String(string(bytes.Repeat([]byte("x"), MaxStringLen+1))).Bytes()
	if _, err := NewReader(tooLongStr).String(); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("oversized String err=%v, want ErrStringTooLong", err)
	}

	// 5. BitSet (protocol variable-length BitSet: VarInt(longCount) + []int64,
	//    plus fixed-length BitSet: ceil(n/8) bytes).
	bitSetCases := [][]int64{
		{},
		{0},
		{1, 1<<62 | 1<<17 | 1},
		{-1, 0x5555555555555555, -0x5555555555555556, 0x0123456789abcdef},
	}
	for _, words := range bitSetCases {
		w := NewWriter(8 + len(words)*8)
		w.VarInt(int32(len(words)))
		for _, word := range words {
			w.Int64(word)
		}
		r := NewReader(w.Bytes())
		cnt, err := r.VarInt()
		if err != nil || int(cnt) != len(words) {
			t.Fatalf("BitSet count = (%d, %v), want %d", cnt, err, len(words))
		}
		gotWords := make([]int64, cnt)
		for i := range gotWords {
			gotWords[i], err = r.Int64()
			if err != nil {
				t.Fatalf("BitSet word[%d]: %v", i, err)
			}
		}
		if !slices.Equal(gotWords, words) || r.Remaining() != 0 {
			t.Fatalf("BitSet round-trip = %v, want %v (rem=%d)", gotWords, words, r.Remaining())
		}
	}

	// 6. ByteArray (VarInt length prefix + raw bytes) & scalar primitives.
	byteArrayCases := [][]byte{
		{},
		{0x00},
		{0xde, 0xad, 0xbe, 0xef, 0x00, 0xff},
		bytes.Repeat([]byte{0x42, 0x99}, 512),
	}
	for _, arr := range byteArrayCases {
		w := NewWriter(len(arr) + 5).VarInt(int32(len(arr))).Raw(arr)
		r := NewReader(w.Bytes())
		n, err := r.VarInt()
		if err != nil || int(n) != len(arr) {
			t.Fatalf("ByteArray len = (%d, %v), want %d", n, err, len(arr))
		}
		got := make([]byte, n)
		for i := range got {
			got[i], err = r.ReadByte()
			if err != nil {
				t.Fatalf("ByteArray byte[%d]: %v", i, err)
			}
		}
		if !bytes.Equal(got, arr) || r.Remaining() != 0 {
			t.Fatalf("ByteArray round-trip mismatch (len=%d rem=%d)", len(arr), r.Remaining())
		}
	}

	// Scalar big-endian primitives (Bool, Byte, Uint16, Int32, Int64, Float32, Float64).
	sw := NewWriter(32).
		Bool(true).
		Bool(false).
		Byte(0xab).
		Uint16(0xcdef).
		Int32(-123456789).
		Int64(-9876543210123456).
		Float32(3.25).
		Float64(-12345.678901234)
	sr := NewReader(sw.Bytes())
	b1, _ := sr.Bool()
	b2, _ := sr.Bool()
	by, _ := sr.ReadByte()
	u16, _ := sr.Uint16()
	i32, _ := sr.Int32()
	i64, _ := sr.Int64()
	f32, _ := sr.Float32()
	f64, err := sr.Float64()
	if err != nil || !b1 || b2 || by != 0xab || u16 != 0xcdef || i32 != -123456789 ||
		i64 != -9876543210123456 || f32 != 3.25 || f64 != -12345.678901234 || sr.Remaining() != 0 {
		t.Fatalf("scalar round-trip mismatch: rem=%d err=%v", sr.Remaining(), err)
	}
}

// TestProtocol775WireCompressionAndFramingAudit audits uncompressed and
// zlib-compressed framing across thresholds, multi-packet streams, buffer
// ownership safety, and malformed frame rejections.
func TestProtocol775WireCompressionAndFramingAudit(t *testing.T) {
	thresholds := []int32{-1, 0, 16, 256}
	payloads := []struct {
		id   int32
		body []byte
	}{
		{PlayKeepAliveCB, NewWriter(8).Int64(0x1122334455667788).Bytes()},
		{PlayBossEvent, make([]byte, 0)},
		{PlayBlockUpdate, bytes.Repeat([]byte{0x5a}, 15)}, // just below threshold=16 with 1-byte ID
		{PlayLevelChunk, bytes.Repeat([]byte("chunkdata"), 200)},
		{PlayUpdateMobEffect, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}},
	}

	for _, thr := range thresholds {
		var wire bytes.Buffer
		for _, p := range payloads {
			if err := WritePacket(&wire, thr, p.id, p.body); err != nil {
				t.Fatalf("WritePacket(thr=%d, id=%#x): %v", thr, p.id, err)
			}
			// AppendPacketErr must match WritePacket byte-for-byte.
			appended, err := AppendPacketErr(nil, thr, p.id, p.body)
			if err != nil {
				t.Fatalf("AppendPacketErr(thr=%d, id=%#x): %v", thr, p.id, err)
			}
			var single bytes.Buffer
			if err := WritePacket(&single, thr, p.id, p.body); err != nil {
				t.Fatalf("WritePacket single: %v", err)
			}
			if !bytes.Equal(appended, single.Bytes()) {
				t.Fatalf("AppendPacketErr != WritePacket for thr=%d id=%#x", thr, p.id)
			}
		}

		// Read back entire stream and verify previous packets are never mutated by pooled buffers.
		br := bufio.NewReader(&wire)
		decoded := make([]Packet, 0, len(payloads))
		for i, want := range payloads {
			got, err := ReadPacket(br, thr)
			if err != nil {
				t.Fatalf("ReadPacket(thr=%d, i=%d): %v", thr, i, err)
			}
			if got.ID != want.id || !bytes.Equal(got.Data, want.body) {
				t.Fatalf("ReadPacket(thr=%d, i=%d) = (id=%#x len=%d), want (id=%#x len=%d)",
					thr, i, got.ID, len(got.Data), want.id, len(want.body))
			}
			decoded = append(decoded, got)
		}
		for i, want := range payloads {
			if !bytes.Equal(decoded[i].Data, want.body) {
				t.Fatalf("pooled buffer aliasing detected at thr=%d i=%d", thr, i)
			}
		}
	}

	// Malformed compressed frame checks:
	// (a) Uncompressed frame (dataLen=0) whose payload >= threshold must fail with ErrBadCompression.
	badUncomp := NewWriter(64)
	rawOver := append(AppendVarInt(nil, PlaySystemChat), bytes.Repeat([]byte("A"), 32)...)
	badUncomp.VarInt(int32(1 + len(rawOver))).Byte(0).Raw(rawOver)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(badUncomp.Bytes())), 16); !errors.Is(err, ErrBadCompression) {
		t.Fatalf("oversized uncompressed frame err=%v, want ErrBadCompression", err)
	}

	// (b) Compressed frame whose declared dataLen < threshold must fail with ErrBadCompression.
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	_, _ = zw.Write([]byte{0x01, 0x02, 0x03})
	_ = zw.Close()
	badSmallComp := NewWriter(64)
	bodySmallComp := append(AppendVarInt(nil, 3), zb.Bytes()...)
	badSmallComp.VarInt(int32(len(bodySmallComp))).Raw(bodySmallComp)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(badSmallComp.Bytes())), 64); !errors.Is(err, ErrBadCompression) {
		t.Fatalf("below-threshold compressed frame err=%v, want ErrBadCompression", err)
	}

	// (c) Packet exceeding MaxPacketSize must fail with ErrPacketTooLarge.
	tooBig := AppendVarInt(nil, MaxPacketSize+1)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(tooBig)), -1); !errors.Is(err, ErrPacketTooLarge) {
		t.Fatalf("oversized packet err=%v, want ErrPacketTooLarge", err)
	}
}

// auditCFB8 is a minimal AES-128/CFB8 stream cipher matching Minecraft Java's
// "AES/CFB8/NoPadding" transport encryption for wire round-trip auditing.
type auditCFB8 struct {
	block   cipher.Block
	sr      [aes.BlockSize]byte
	enc     [aes.BlockSize]byte
	decrypt bool
}

func newAuditCFB8(block cipher.Block, iv []byte, decrypt bool) cipher.Stream {
	c := &auditCFB8{block: block, decrypt: decrypt}
	copy(c.sr[:], iv)
	return c
}

func (c *auditCFB8) XORKeyStream(dst, src []byte) {
	for i, s := range src {
		c.block.Encrypt(c.enc[:], c.sr[:])
		out := s ^ c.enc[0]
		dst[i] = out
		copy(c.sr[:], c.sr[1:])
		if c.decrypt {
			c.sr[aes.BlockSize-1] = s
		} else {
			c.sr[aes.BlockSize-1] = out
		}
	}
}

// TestProtocol775WireEncryptionCFB8Audit audits Minecraft's AES-128/CFB8 wire
// encryption against NIST SP 800-38A F.3.7/F.3.8 vectors and verifies
// continuous multi-packet framing over encrypted+compressed streams.
func TestProtocol775WireEncryptionCFB8Audit(t *testing.T) {
	mustHex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatalf("hex %q: %v", s, err)
		}
		return b
	}

	// NIST SP 800-38A Section F.3.7 (CFB8-AES128.Encrypt) / F.3.8 (Decrypt).
	key := mustHex("2b7e151628aed2a6abf7158809cf4f3c")
	iv := mustHex("000102030405060708090a0b0c0d0e0f")
	plain := mustHex("6bc1bee22e409f96e93d7e117393172aae2d")
	wantCipher := mustHex("3b79424c9c0dd436bace9e0ed4586a4f32b9")

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	gotCipher := make([]byte, len(plain))
	newAuditCFB8(block, iv, false).XORKeyStream(gotCipher, plain)
	if !bytes.Equal(gotCipher, wantCipher) {
		t.Fatalf("CFB8 encrypt = %x, want %x", gotCipher, wantCipher)
	}
	gotPlain := make([]byte, len(gotCipher))
	newAuditCFB8(block, iv, true).XORKeyStream(gotPlain, gotCipher)
	if !bytes.Equal(gotPlain, plain) {
		t.Fatalf("CFB8 decrypt = %x, want %x", gotPlain, plain)
	}

	// End-to-end encrypted + compressed protocol 775 packet stream audit.
	secret := []byte("0123456789abcdef")
	streamBlock, err := aes.NewCipher(secret)
	if err != nil {
		t.Fatalf("aes.NewCipher(secret): %v", err)
	}
	var encryptedWire bytes.Buffer
	encWriter := &cipher.StreamWriter{S: newAuditCFB8(streamBlock, secret, false), W: &encryptedWire}

	frames := []struct {
		id   int32
		body []byte
	}{
		{PlayLogin, NewWriter(16).Int32(42).Bool(false).String("minecraft:overworld").Bytes()},
		{PlayBossEvent, NewWriter(32).UUID([16]byte{1, 2, 3, 4}).VarInt(0).String("Wither").Float32(1.0).Bytes()},
		{PlayLevelChunk, bytes.Repeat([]byte("sculk_shrieker_warden_trial_vault"), 32)},
		{PlayUpdateMobEffect, NewWriter(16).VarInt(42).VarInt(32).VarInt(0).VarInt(600).Byte(0x07).Bytes()},
	}

	const threshold int32 = 64
	for _, f := range frames {
		if err := WritePacket(encWriter, threshold, f.id, f.body); err != nil {
			t.Fatalf("encrypted WritePacket(%#x): %v", f.id, err)
		}
	}

	// Ciphertext must differ from plaintext wire bytes.
	var plainWire bytes.Buffer
	for _, f := range frames {
		_ = WritePacket(&plainWire, threshold, f.id, f.body)
	}
	if bytes.Equal(encryptedWire.Bytes(), plainWire.Bytes()) {
		t.Fatal("encrypted wire stream matched plaintext bytes")
	}

	decReader := bufio.NewReader(&cipher.StreamReader{
		S: newAuditCFB8(streamBlock, secret, true),
		R: bytes.NewReader(encryptedWire.Bytes()),
	})
	for i, want := range frames {
		got, err := ReadPacket(decReader, threshold)
		if err != nil {
			t.Fatalf("encrypted ReadPacket[%d]: %v", i, err)
		}
		if got.ID != want.id || !bytes.Equal(got.Data, want.body) {
			t.Fatalf("encrypted ReadPacket[%d] = (id=%#x len=%d), want (id=%#x len=%d)",
				i, got.ID, len(got.Data), want.id, len(want.body))
		}
	}
}
