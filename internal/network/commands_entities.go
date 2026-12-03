package network

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"regionio/internal/server"
	"regionio/internal/world"
)

func teleportTarget(srv *server.Server, target CommandTarget, destDim string, x, y, z float64, yaw, pitch float32) error {
	normDim := world.NormalizeDimension(destDim)
	if target.IsPlayer() {
		p := target.Player
		if world.NormalizeDimension(p.Dimension()) != normDim {
			if err := srv.ChangePlayerDimension(p, normDim, x, y, z, yaw, pitch); err != nil {
				return err
			}
		} else {
			if err := srv.TeleportPlayer(p, x, y, z, yaw, pitch); err != nil {
				return err
			}
		}
		srv.EmitVibration(server.VibrationEvent{
			Dimension: normDim,
			Type:      server.GameEventTeleport,
			X:         x,
			Y:         y,
			Z:         z,
			Player:    p,
		})
		return nil
	}
	if srv.Entities() == nil {
		return errors.New("entity manager unavailable")
	}
	id := target.Entity.ID
	srv.Entities().Update(id, func(e *world.Entity) {
		e.Dimension = normDim
		e.X = x
		e.Y = y
		e.Z = z
		e.Yaw = yaw
		e.Pitch = pitch
		e.HeadYaw = yaw
	})
	srv.EmitVibration(server.VibrationEvent{
		Dimension: normDim,
		Type:      server.GameEventTeleport,
		X:         x,
		Y:         y,
		Z:         z,
	})
	return nil
}

func execTeleport(srv *server.Server, sender *server.PlayerSession, args []string) string {
	return execTeleportWithContext(srv, NewCommandContext(srv, sender), args)
}

func execTeleportWithContext(srv *server.Server, ctx CommandContext, args []string) string {
	switch len(args) {
	case 0:
		return "Usage: /tp <location> | /tp <destination> | /tp <targets> (<location>|<destination>)"
	case 1:
		self, ok := ctx.Target()
		if !ok {
			return "Usage: /tp <targets> <destination> or /tp <targets> <x> <y> <z>"
		}
		dests, err := ResolveTargets(srv, ctx, args[0])
		if err != nil || len(dests) == 0 {
			return fmt.Sprintf("Player %q not found", args[0])
		}
		if len(dests) > 1 {
			return "Only one destination entity is allowed"
		}
		dest := dests[0]
		dx, dy, dz := dest.Position()
		dyaw, dpitch := dest.Rotation()
		if err := teleportTarget(srv, self, dest.Dimension(), dx, dy, dz, dyaw, dpitch); err != nil {
			return fmt.Sprintf("Teleport failed: %v", err)
		}
		return fmt.Sprintf("Teleported %s to %s", self.Name(), dest.Name())

	case 2:
		subjects, err := ResolveTargets(srv, ctx, args[0])
		if err != nil || len(subjects) == 0 {
			return fmt.Sprintf("Player %q not found", args[0])
		}
		dests, err := ResolveTargets(srv, ctx, args[1])
		if err != nil || len(dests) == 0 {
			return fmt.Sprintf("Player %q not found", args[1])
		}
		if len(dests) > 1 {
			return "Only one destination entity is allowed"
		}
		dest := dests[0]
		dx, dy, dz := dest.Position()
		dyaw, dpitch := dest.Rotation()
		destDim := dest.Dimension()
		for _, sub := range subjects {
			if err := teleportTarget(srv, sub, destDim, dx, dy, dz, dyaw, dpitch); err != nil {
				return fmt.Sprintf("Teleport failed: %v", err)
			}
		}
		if len(subjects) == 1 {
			return fmt.Sprintf("Teleported %s to %s", subjects[0].Name(), dest.Name())
		}
		return fmt.Sprintf("Teleported %d entities to %s", len(subjects), dest.Name())
	}

	// Determine whether args starts with <x> <y> <z> (self teleport) or <targets> <x> <y> <z>.
	var (
		subjects  []CommandTarget
		coordArgs []string
	)
	_, err0 := ParseCoordArg(args[0])
	_, err1 := ParseCoordArg(args[1])
	_, err2 := ParseCoordArg(args[2])
	isSelfCoords := err0 == nil && err1 == nil && err2 == nil &&
		(len(args) == 3 || len(args) == 5 || (len(args) >= 6 && strings.EqualFold(args[3], "facing")))

	if isSelfCoords {
		self, ok := ctx.Target()
		if !ok {
			return "Usage: /tp <targets> <x> <y> <z>"
		}
		subjects = []CommandTarget{self}
		coordArgs = args
	} else {
		if len(args) < 4 {
			return "Usage: /tp <x> <y> <z> or /tp <target> [x y z]"
		}
		resolved, err := ResolveTargets(srv, ctx, args[0])
		if err != nil || len(resolved) == 0 {
			return fmt.Sprintf("Player %q not found", args[0])
		}
		subjects = resolved
		coordArgs = args[1:]
	}

	cx, cy, cz, err := ParseVec3Args(coordArgs[0], coordArgs[1], coordArgs[2])
	if err != nil {
		if _, e := ParseCoordArg(coordArgs[0]); e != nil {
			return fmt.Sprintf("Invalid X coordinate: %v", e)
		}
		if _, e := ParseCoordArg(coordArgs[1]); e != nil {
			return fmt.Sprintf("Invalid Y coordinate: %v", e)
		}
		if _, e := ParseCoordArg(coordArgs[2]); e != nil {
			return fmt.Sprintf("Invalid Z coordinate: %v", e)
		}
		return fmt.Sprintf("Invalid coordinates: %v", err)
	}

	tail := coordArgs[3:]
	var (
		hasExplicitRot      bool
		yawArg              RotArg
		pitchArg            RotArg
		hasFacingPos        bool
		fxArg, fyArg, fzArg CoordArg
		hasFacingEnt        bool
		facingTarget        CommandTarget
		facingAnchor        string
	)

	if len(tail) > 0 {
		if len(tail) == 2 && !strings.EqualFold(tail[0], "facing") {
			ya, err := ParseRotArg(tail[0])
			if err != nil {
				return fmt.Sprintf("Invalid yaw rotation: %v", err)
			}
			pa, err := ParseRotArg(tail[1])
			if err != nil {
				return fmt.Sprintf("Invalid pitch rotation: %v", err)
			}
			hasExplicitRot = true
			yawArg = ya
			pitchArg = pa
		} else if strings.EqualFold(tail[0], "facing") {
			if len(tail) >= 3 && strings.EqualFold(tail[1], "entity") {
				if len(tail) < 3 || len(tail) > 4 {
					return "Usage: /tp <targets> <x> <y> <z> facing entity <facingTarget> [eyes|feet]"
				}
				ft, err := ResolveTargets(srv, ctx, tail[2])
				if err != nil || len(ft) == 0 {
					return fmt.Sprintf("Entity %q not found", tail[2])
				}
				if len(ft) > 1 {
					return "Only one facing entity is allowed"
				}
				facingAnchor = "feet"
				if len(tail) == 4 {
					anc := strings.ToLower(strings.TrimSpace(tail[3]))
					if anc != "eyes" && anc != "feet" {
						return fmt.Sprintf("Invalid anchor %q (expected eyes or feet)", tail[3])
					}
					facingAnchor = anc
				}
				hasFacingEnt = true
				facingTarget = ft[0]
			} else if len(tail) == 4 {
				fx, fy, fz, err := ParseVec3Args(tail[1], tail[2], tail[3])
				if err != nil {
					return fmt.Sprintf("Invalid facing coordinates: %v", err)
				}
				hasFacingPos = true
				fxArg, fyArg, fzArg = fx, fy, fz
			} else {
				return "Usage: /tp <targets> <x> <y> <z> facing (<x> <y> <z>|entity <target> [eyes|feet])"
			}
		} else {
			return "Usage: /tp <targets> <x> <y> <z> [<yaw> <pitch>|facing ...]"
		}
	}

	destDim := world.NormalizeDimension(ctx.Dimension)
	var lastX, lastY, lastZ float64
	for _, sub := range subjects {
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		oyaw, opitch := ctx.Yaw, ctx.Pitch
		if ctx.Sender != nil && ctx.ExecutorPlayer == ctx.Sender && ctx.X == 0 && ctx.Y == 0 && ctx.Z == 0 {
			sx, sy, sz := sub.Position()
			if sx != 0 || sy != 0 || sz != 0 {
				ox, oy, oz = sx, sy, sz
			}
		}
		if cx.Local {
			ax, ay, az := ox, oy, oz
			if strings.EqualFold(ctx.Anchor, "eyes") {
				ax, ay, az = ctx.AnchorOrigin()
			}
			lastX, lastY, lastZ = ResolveVec3(ax, ay, az, oyaw, opitch, cx, cy, cz)
		} else {
			lastX, lastY, lastZ = ResolveVec3(ox, oy, oz, oyaw, opitch, cx, cy, cz)
		}
		if math.Abs(lastX) > maxPlayerXZ || math.Abs(lastZ) > maxPlayerXZ || math.Abs(lastY) > maxPlayerY {
			return "Invalid position: coordinates out of world bounds"
		}

		subYaw, subPitch := sub.Rotation()
		newYaw, newPitch := subYaw, subPitch
		if hasExplicitRot {
			newYaw = yawArg.ResolveYaw(subYaw)
			newPitch = pitchArg.ResolvePitch(subPitch)
		} else if hasFacingPos {
			fox, foy, foz := ctx.AnchorOrigin()
			tx, ty, tz := ResolveVec3(fox, foy, foz, ctx.Yaw, ctx.Pitch, fxArg, fyArg, fzArg)
			fromY := lastY
			if strings.EqualFold(ctx.Anchor, "eyes") {
				fromY += sub.EyeHeight()
			}
			newYaw, newPitch = ComputeFacingRotation(lastX, fromY, lastZ, tx, ty, tz)
		} else if hasFacingEnt {
			tx, ty, tz := facingTarget.AnchorPosition(facingAnchor)
			fromY := lastY
			if strings.EqualFold(ctx.Anchor, "eyes") {
				fromY += sub.EyeHeight()
			}
			newYaw, newPitch = ComputeFacingRotation(lastX, fromY, lastZ, tx, ty, tz)
		}

		if err := teleportTarget(srv, sub, destDim, lastX, lastY, lastZ, newYaw, newPitch); err != nil {
			return fmt.Sprintf("Teleport failed: %v", err)
		}
	}

	if len(subjects) == 1 {
		return fmt.Sprintf("Teleported %s to %.2f, %.2f, %.2f", subjects[0].Name(), lastX, lastY, lastZ)
	}
	return fmt.Sprintf("Teleported %d entities to %.2f, %.2f, %.2f", len(subjects), lastX, lastY, lastZ)
}

func execGameMode(srv *server.Server, sender *server.PlayerSession, args []string) string {
	return execGameModeWithContext(srv, NewCommandContext(srv, sender), args)
}

func execGameModeWithContext(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 || len(args) > 2 {
		return "Usage: /gamemode <survival|creative|adventure|spectator> [player]"
	}
	mode, label, err := ParseGameMode(args[0])
	if err != nil {
		return fmt.Sprintf("Invalid game mode: %s", args[0])
	}
	var targets []*server.PlayerSession
	if len(args) == 2 {
		resolved, err := ResolveTargetSessions(srv, ctx, args[1])
		if err != nil || len(resolved) == 0 {
			return fmt.Sprintf("Player %q not found", args[1])
		}
		targets = resolved
	} else {
		if ctx.ExecutorPlayer != nil {
			targets = []*server.PlayerSession{ctx.ExecutorPlayer}
		} else if ctx.Sender != nil {
			targets = []*server.PlayerSession{ctx.Sender}
		}
	}
	if len(targets) == 0 {
		return "Usage: /gamemode <mode> <player>"
	}
	for _, target := range targets {
		if err := srv.SetPlayerGameMode(target, mode); err != nil {
			return fmt.Sprintf("Failed to set game mode: %v", err)
		}
		srv.BroadcastPlayerGameModeUpdate(target)
	}
	if len(targets) == 1 {
		if ctx.Sender != nil && targets[0] == ctx.Sender {
			return fmt.Sprintf("Set own game mode to %s Mode", label)
		}
		return fmt.Sprintf("Set %s's game mode to %s Mode", targets[0].Profile.Name, label)
	}
	return fmt.Sprintf("Set %d players' game mode to %s Mode", len(targets), label)
}

func resolveSpawnPointPlayers(srv *server.Server, sender *server.PlayerSession, raw string) ([]*server.PlayerSession, error) {
	targets, err := ResolveTargets(srv, NewCommandContext(srv, sender), raw)
	if err != nil {
		if p := resolveTargetSession(srv, sender, raw); p != nil {
			return []*server.PlayerSession{p}, nil
		}
		return nil, fmt.Errorf("Player %q not found", raw)
	}
	var players []*server.PlayerSession
	for _, t := range targets {
		if t.Player != nil {
			players = append(players, t.Player)
		}
	}
	if len(players) == 0 {
		return nil, fmt.Errorf("Player %q not found", raw)
	}
	return players, nil
}

func parseAngleArg(raw string, baseYaw float32) (float32, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "~") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "~"))
		if rest == "" {
			return baseYaw, nil
		}
		v, err := strconv.ParseFloat(rest, 32)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("Invalid angle %q", raw)
		}
		return baseYaw + float32(v), nil
	}
	v, err := strconv.ParseFloat(trimmed, 32)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("Invalid angle %q", raw)
	}
	return float32(v), nil
}

func execSpawnPoint(srv *server.Server, sender *server.PlayerSession, args []string) string {
	var targets []*server.PlayerSession
	var coordArgs []string
	switch len(args) {
	case 0:
		if sender == nil {
			return "Usage: /spawnpoint <player> [<x> <y> <z> [angle]]"
		}
		targets = []*server.PlayerSession{sender}
	case 1:
		resolved, err := resolveSpawnPointPlayers(srv, sender, args[0])
		if err != nil {
			return err.Error()
		}
		targets = resolved
	case 3:
		if sender == nil {
			return "Usage: /spawnpoint <player> <x> <y> <z> [angle]"
		}
		targets = []*server.PlayerSession{sender}
		coordArgs = args
	case 4:
		if _, err := ParseCoordArg(args[0]); err == nil && sender != nil {
			targets = []*server.PlayerSession{sender}
			coordArgs = args
		} else {
			resolved, err := resolveSpawnPointPlayers(srv, sender, args[0])
			if err != nil {
				return err.Error()
			}
			targets = resolved
			coordArgs = args[1:]
		}
	case 5:
		resolved, err := resolveSpawnPointPlayers(srv, sender, args[0])
		if err != nil {
			return err.Error()
		}
		targets = resolved
		coordArgs = args[1:]
	default:
		return "Usage: /spawnpoint [<player> [<x> <y> <z> [angle]]]"
	}

	ref := targets[0]
	if sender != nil {
		ref = sender
	}
	snap := ref.Snapshot()
	sx := int32(math.Floor(snap.X))
	sy := int32(math.Floor(snap.Y))
	sz := int32(math.Floor(snap.Z))
	angle := snap.Yaw
	dim := ref.Dimension()

	if len(coordArgs) == 0 && len(targets) == 1 {
		tSnap := targets[0].Snapshot()
		sx = int32(math.Floor(tSnap.X))
		sy = int32(math.Floor(tSnap.Y))
		sz = int32(math.Floor(tSnap.Z))
		angle = tSnap.Yaw
		dim = targets[0].Dimension()
	}

	if len(coordArgs) >= 3 {
		cx, err := ParseCoordArg(coordArgs[0])
		if err != nil {
			return fmt.Sprintf("Invalid X coordinate: %v", err)
		}
		cy, err := ParseCoordArg(coordArgs[1])
		if err != nil {
			return fmt.Sprintf("Invalid Y coordinate: %v", err)
		}
		cz, err := ParseCoordArg(coordArgs[2])
		if err != nil {
			return fmt.Sprintf("Invalid Z coordinate: %v", err)
		}
		x := cx.Resolve(snap.X)
		y := cy.Resolve(snap.Y)
		z := cz.Resolve(snap.Z)
		if math.Abs(x) > maxPlayerXZ || math.Abs(z) > maxPlayerXZ || math.Abs(y) > maxPlayerY {
			return "Invalid position: coordinates out of world bounds"
		}
		sx = int32(math.Floor(x))
		sy = int32(math.Floor(y))
		sz = int32(math.Floor(z))
		if len(coordArgs) == 4 {
			parsedAngle, err := parseAngleArg(coordArgs[3], snap.Yaw)
			if err != nil {
				return err.Error()
			}
			angle = parsedAngle
		} else {
			angle = 0
		}
	}

	for _, target := range targets {
		srv.SetPlayerDimensionSpawnPoint(target, dim, sx, sy, sz, angle, 0, true)
	}
	if len(targets) == 1 {
		return fmt.Sprintf("Set the spawn point for %s to %d, %d, %d [%.1f] in %s", targets[0].Profile.Name, sx, sy, sz, angle, dim)
	}
	return fmt.Sprintf("Set the spawn point for %d players to %d, %d, %d [%.1f] in %s", len(targets), sx, sy, sz, angle, dim)
}

func execSetWorldSpawn(srv *server.Server, sender *server.PlayerSession, args []string) string {
	if sender != nil && world.NormalizeDimension(sender.Dimension()) != world.DimensionOverworld {
		return "Cannot set the world spawn point in this dimension"
	}
	var sx, sy, sz int32
	var angle float32
	switch len(args) {
	case 0:
		if sender == nil {
			return "Usage: /setworldspawn <x> <y> <z> [angle]"
		}
		snap := sender.Snapshot()
		sx = int32(math.Floor(snap.X))
		sy = int32(math.Floor(snap.Y))
		sz = int32(math.Floor(snap.Z))
		angle = snap.Yaw
	case 3, 4:
		wx, wy, wz, wyaw := srv.WorldSpawn()
		ox, oy, oz := float64(wx), float64(wy), float64(wz)
		baseYaw := wyaw
		if sender != nil {
			snap := sender.Snapshot()
			ox, oy, oz = snap.X, snap.Y, snap.Z
			baseYaw = snap.Yaw
		}
		cx, err := ParseCoordArg(args[0])
		if err != nil {
			return fmt.Sprintf("Invalid X coordinate: %v", err)
		}
		cy, err := ParseCoordArg(args[1])
		if err != nil {
			return fmt.Sprintf("Invalid Y coordinate: %v", err)
		}
		cz, err := ParseCoordArg(args[2])
		if err != nil {
			return fmt.Sprintf("Invalid Z coordinate: %v", err)
		}
		x := cx.Resolve(ox)
		y := cy.Resolve(oy)
		z := cz.Resolve(oz)
		if math.Abs(x) > maxPlayerXZ || math.Abs(z) > maxPlayerXZ || math.Abs(y) > maxPlayerY {
			return "Invalid position: coordinates out of world bounds"
		}
		sx = int32(math.Floor(x))
		sy = int32(math.Floor(y))
		sz = int32(math.Floor(z))
		if len(args) == 4 {
			parsedAngle, err := parseAngleArg(args[3], baseYaw)
			if err != nil {
				return err.Error()
			}
			angle = parsedAngle
		}
	default:
		return "Usage: /setworldspawn [<x> <y> <z> [angle]]"
	}

	srv.SetWorldSpawn(int(sx), int(sy), int(sz), angle)
	return fmt.Sprintf("Set the world spawn point to %d, %d, %d [%.1f]", sx, sy, sz, angle)
}

func execKill(srv *server.Server, ctx CommandContext, args []string) string {
	var targets []CommandTarget
	if len(args) == 0 {
		t, ok := ctx.Target()
		if !ok {
			return "Usage: /kill <targets>"
		}
		targets = []CommandTarget{t}
	} else if len(args) == 1 {
		resolved, err := ResolveTargets(srv, ctx, args[0])
		if err != nil || len(resolved) == 0 {
			return "No entity was found"
		}
		targets = resolved
	} else {
		return "Usage: /kill [<targets>]"
	}
	killed := 0
	var lastName string
	for _, t := range targets {
		if t.IsPlayer() {
			if srv.KillPlayerCommand(t.Player) {
				killed++
				lastName = t.Name()
			}
		} else if t.Entity.ID > 0 {
			if srv.KillEntityCommand(t.Entity.ID) {
				killed++
				lastName = t.Name()
			}
		}
	}
	if killed == 0 {
		return "No entity was found"
	}
	if killed == 1 {
		return fmt.Sprintf("Killed %s", lastName)
	}
	return fmt.Sprintf("Killed %d entities", killed)
}

func execDamage(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 2 {
		return "Usage: /damage <target> <amount> [<damageType>] [at <location> | by <entity> [from <cause>]]"
	}
	targets, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}
	if len(targets) > 1 {
		return "Only one entity is allowed, but the provided selector allows more than one"
	}
	target := targets[0]
	amt, err := strconv.ParseFloat(strings.TrimSpace(args[1]), 32)
	if err != nil || math.IsNaN(amt) || math.IsInf(amt, 0) || amt < 0 {
		return fmt.Sprintf("Invalid damage amount %q (must be >= 0)", args[1])
	}
	cause := "generic"
	idx := 2
	if idx < len(args) {
		tok := strings.ToLower(strings.TrimSpace(args[idx]))
		if tok != "at" && tok != "by" {
			cause = strings.TrimPrefix(tok, "minecraft:")
			idx++
		}
	}
	var attackerID, sourceID int32
	if idx < len(args) {
		sub := strings.ToLower(strings.TrimSpace(args[idx]))
		switch sub {
		case "at":
			if idx+4 != len(args) {
				return "Usage: /damage <target> <amount> [<damageType>] at <x> <y> <z>"
			}
			if _, _, _, err := resolveConditionBlockPos(ctx, args[idx+1], args[idx+2], args[idx+3]); err != nil {
				return fmt.Sprintf("Invalid damage location: %v", err)
			}
		case "by":
			if idx+2 > len(args) {
				return "Usage: /damage <target> <amount> [<damageType>] by <entity> [from <cause>]"
			}
			atk, err := ResolveTargets(srv, ctx, args[idx+1])
			if err != nil || len(atk) != 1 {
				return "Attacker entity not found"
			}
			attackerID = atk[0].EntityID()
			idx += 2
			if idx < len(args) {
				if idx+2 != len(args) || !strings.EqualFold(args[idx], "from") {
					return "Usage: /damage <target> <amount> [<damageType>] by <entity> [from <cause>]"
				}
				src, err := ResolveTargets(srv, ctx, args[idx+1])
				if err != nil || len(src) != 1 {
					return "Source entity not found"
				}
				sourceID = src[0].EntityID()
			}
		default:
			return "Usage: /damage <target> <amount> [<damageType>] [at <location> | by <entity> [from <cause>]]"
		}
	}
	if victimID := target.EntityID(); victimID > 0 {
		if sourceID > 0 {
			srv.SetEntityOrigin(attackerID, sourceID)
			srv.SetEntityAttacker(victimID, sourceID)
		} else if attackerID > 0 {
			srv.SetEntityAttacker(victimID, attackerID)
		}
	}

	if target.IsPlayer() {
		switch cause {
		case "out_of_world", "generic_kill", "kill":
			srv.DamagePlayer(target.Player, float32(amt), cause)
		case "mob", "mob_attack", "player", "player_attack", "arrow", "trident",
			"explosion", "player_explosion", "fireball", "spit", "sting",
			"cactus", "sweet_berry_bush", "falling_block", "falling_anvil", "falling_stalactite":
			srv.DamagePlayerWithArmorBypassShield(target.Player, float32(amt), cause)
		default:
			srv.DamagePlayerWithEffects(target.Player, float32(amt), cause)
		}
	} else if target.Entity.ID > 0 {
		if !srv.DamageEntityCommand(target.Entity.ID, float32(amt)) {
			return fmt.Sprintf("Unable to apply damage to %s", target.Name())
		}
	}
	return fmt.Sprintf("Applied %.1f damage to %s", amt, target.Name())
}

func execExperience(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) == 0 {
		return "Usage: /xp (add|set <targets> <amount> [points|levels] | query <targets> (points|levels))"
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	// Support shorthand `/xp <amount>[L] [<targets>]` as well as `/xp (add|set|query) ...`.
	if sub != "add" && sub != "set" && sub != "query" {
		rawAmt := strings.TrimSpace(args[0])
		unit := "points"
		if strings.HasSuffix(rawAmt, "L") || strings.HasSuffix(rawAmt, "l") {
			unit = "levels"
			rawAmt = rawAmt[:len(rawAmt)-1]
		}
		targetTok := "@s"
		if len(args) >= 2 {
			targetTok = args[1]
		}
		args = []string{"add", targetTok, rawAmt, unit}
		sub = "add"
	}

	switch sub {
	case "query":
		if len(args) != 3 {
			return "Usage: /xp query <targets> (points|levels)"
		}
		players, err := ResolveTargetSessions(srv, ctx, args[1])
		if err != nil || len(players) == 0 {
			return "No player was found"
		}
		if len(players) > 1 {
			return "Only one player is allowed"
		}
		p := players[0]
		unit := strings.ToLower(strings.TrimSpace(args[2]))
		switch unit {
		case "levels":
			return fmt.Sprintf("%s has %d experience levels", p.Profile.Name, p.ExperienceLevel())
		case "points":
			lvl, totalXP, prog := p.Experience()
			pts := int32(math.Floor(float64(prog) * float64(server.XPForNextLevel(lvl))))
			if pts == 0 && totalXP > server.TotalXPForLevel(lvl) {
				pts = totalXP - server.TotalXPForLevel(lvl)
			}
			return fmt.Sprintf("%s has %d experience points", p.Profile.Name, pts)
		default:
			return "Usage: /xp query <targets> (points|levels)"
		}

	case "add", "set":
		if len(args) < 3 || len(args) > 4 {
			return fmt.Sprintf("Usage: /xp %s <targets> <amount> [points|levels]", sub)
		}
		players, err := ResolveTargetSessions(srv, ctx, args[1])
		if err != nil || len(players) == 0 {
			return "No player was found"
		}
		amt64, err := strconv.ParseInt(strings.TrimSpace(args[2]), 10, 32)
		if err != nil {
			return fmt.Sprintf("Invalid experience amount %q", args[2])
		}
		amt := int32(amt64)
		if sub == "set" && amt < 0 {
			return "Cannot set experience to a negative value"
		}
		unit := "points"
		if len(args) == 4 {
			unit = strings.ToLower(strings.TrimSpace(args[3]))
			if unit != "points" && unit != "levels" {
				return fmt.Sprintf("Invalid experience unit %q (expected points or levels)", args[3])
			}
		}
		for _, p := range players {
			if sub == "add" {
				if unit == "levels" {
					if amt < 0 {
						curLvl, _, prog := p.Experience()
						newLvl := curLvl + amt
						if newLvl < 0 {
							newLvl = 0
						}
						needed := server.XPForNextLevel(newLvl)
						inLvl := int32(math.Floor(float64(prog) * float64(needed)))
						_ = srv.SetPlayerExperience(p, newLvl, server.TotalXPForLevel(newLvl)+inLvl, prog)
					} else {
						_ = srv.AddPlayerExperienceLevels(p, amt)
					}
				} else {
					if amt < 0 {
						_, totalXP, _ := p.Experience()
						newTotal := totalXP + amt
						if newTotal < 0 {
							newTotal = 0
						}
						_ = srv.SetPlayerTotalExperience(p, newTotal)
					} else {
						_ = srv.AddPlayerExperience(p, amt)
					}
				}
			} else {
				if unit == "levels" {
					_, _, prog := p.Experience()
					needed := server.XPForNextLevel(amt)
					inLvl := int32(math.Floor(float64(prog) * float64(needed)))
					_ = srv.SetPlayerExperience(p, amt, server.TotalXPForLevel(amt)+inLvl, prog)
				} else {
					lvl, _, _ := p.Experience()
					needed := server.XPForNextLevel(lvl)
					if amt < needed {
						prog := float32(amt) / float32(needed)
						_ = srv.SetPlayerExperience(p, lvl, server.TotalXPForLevel(lvl)+amt, prog)
					} else {
						_ = srv.SetPlayerTotalExperience(p, amt)
					}
				}
			}
		}
		verb := "Gave"
		dispAmt := amt
		if sub == "set" {
			verb = "Set"
		} else if amt < 0 {
			verb = "Took"
			dispAmt = -amt
		}
		if len(players) == 1 {
			return fmt.Sprintf("%s %d experience %s to %s", verb, dispAmt, unit, players[0].Profile.Name)
		}
		return fmt.Sprintf("%s %d experience %s to %d players", verb, dispAmt, unit, len(players))

	default:
		return "Usage: /xp (add|set <targets> <amount> [points|levels] | query <targets> (points|levels))"
	}
}

func execSummon(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /summon <entity> [<x> <y> <z>] [<nbt>]"
	}
	x, y, z := ctx.X, ctx.Y, ctx.Z
	if len(args) >= 4 {
		cx, cy, cz, err := ParseVec3Args(args[1], args[2], args[3])
		if err != nil {
			return fmt.Sprintf("Invalid summon coordinates: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		x, y, z = ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
	} else if len(args) != 1 {
		return "Usage: /summon <entity> [<x> <y> <z>] [<nbt>]"
	}
	if math.Abs(x) > maxPlayerXZ || math.Abs(z) > maxPlayerXZ || math.Abs(y) > maxPlayerY {
		return "Invalid position for summon"
	}
	ent, err := srv.SummonEntityCommand(ctx.Dimension, args[0], x, y, z)
	if err != nil || ent == nil {
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Unable to summon %s", args[0])
	}
	if len(args) >= 5 {
		snbt := strings.Join(args[4:], " ")
		parsed := parseSimpleSNBTCompound(snbt)
		store := srv.CommandStorage(fmt.Sprintf("entity:%d", ent.ID))
		mergeNBTCompounds(store, parsed)
		applyEntityNBTToServer(srv, ent.ID, store)
	}
	return fmt.Sprintf("Summoned new %s", ent.TypeName)
}

func execPlaySound(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /playsound <sound> [<source>] [<targets>] [<x> <y> <z>] [<volume>] [<pitch>] [<minVolume>]"
	}
	soundName := strings.TrimSpace(args[0])
	if !strings.Contains(soundName, ":") {
		soundName = "minecraft:" + soundName
	}
	source := server.SoundSourceMaster
	idx := 1
	if idx < len(args) {
		if src, ok := server.ParseSoundSource(args[idx]); ok {
			source = src
			idx++
		}
	}
	var targets []*server.PlayerSession
	if idx < len(args) {
		resolved, err := ResolveTargetSessions(srv, ctx, args[idx])
		if err != nil || len(resolved) == 0 {
			return "No player was found"
		}
		targets = resolved
		idx++
	} else {
		if ctx.ExecutorPlayer != nil {
			targets = []*server.PlayerSession{ctx.ExecutorPlayer}
		} else if ctx.Sender != nil {
			targets = []*server.PlayerSession{ctx.Sender}
		}
		if len(targets) == 0 {
			return "Usage: /playsound <sound> [<source>] <targets> [<x> <y> <z>] [<volume>] [<pitch>] [<minVolume>]"
		}
	}
	x, y, z := ctx.X, ctx.Y, ctx.Z
	hasCustomPos := false
	if idx+3 <= len(args) {
		cx, cy, cz, err := ParseVec3Args(args[idx], args[idx+1], args[idx+2])
		if err != nil {
			return fmt.Sprintf("Invalid sound position: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		x, y, z = ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
		hasCustomPos = true
		idx += 3
	}
	volume := float32(1.0)
	if idx < len(args) {
		v, err := strconv.ParseFloat(args[idx], 32)
		if err != nil || v < 0 {
			return fmt.Sprintf("Invalid volume %q (must be >= 0)", args[idx])
		}
		volume = float32(v)
		idx++
	}
	pitch := float32(1.0)
	if idx < len(args) {
		p, err := strconv.ParseFloat(args[idx], 32)
		if err != nil || p < 0 || p > 2.0 {
			return fmt.Sprintf("Invalid pitch %q (must be between 0.0 and 2.0)", args[idx])
		}
		pitch = float32(p)
		idx++
	}
	minVolume := float32(0.0)
	if idx < len(args) {
		mv, err := strconv.ParseFloat(args[idx], 32)
		if err != nil || mv < 0 || mv > 1.0 {
			return fmt.Sprintf("Invalid minVolume %q (must be between 0.0 and 1.0)", args[idx])
		}
		minVolume = float32(mv)
	}
	played := 0
	var lastPlayer string
	for _, p := range targets {
		snap := p.Snapshot()
		px, py, pz := x, y, z
		if !hasCustomPos {
			px, py, pz = snap.X, snap.Y, snap.Z
		}
		vol := volume
		maxDist := 16.0
		if volume > 1.0 {
			maxDist = 16.0 * float64(volume)
		}
		dist := math.Sqrt((snap.X-px)*(snap.X-px) + (snap.Y-py)*(snap.Y-py) + (snap.Z-pz)*(snap.Z-pz))
		if dist > maxDist {
			if minVolume <= 0 {
				continue
			}
			vol = minVolume
		}
		srv.SendPlaySoundToPlayer(p, soundName, source, px, py, pz, vol, pitch, 0)
		played++
		lastPlayer = p.Profile.Name
	}
	if played == 0 {
		return "Target is too far away to hear the sound"
	}
	if played == 1 {
		return fmt.Sprintf("Played sound %s to %s", soundName, lastPlayer)
	}
	return fmt.Sprintf("Played sound %s to %d players", soundName, played)
}

func execStopSound(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 || len(args) > 3 {
		return "Usage: /stopsound <targets> [<source>|*] [<sound>]"
	}
	targets, err := ResolveTargetSessions(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No player was found"
	}
	hasSource := false
	source := server.SoundSourceMaster
	if len(args) >= 2 && args[1] != "*" {
		src, ok := server.ParseSoundSource(args[1])
		if !ok {
			return fmt.Sprintf("Unknown sound source %q", args[1])
		}
		hasSource = true
		source = src
	}
	soundName := ""
	if len(args) == 3 {
		soundName = strings.TrimSpace(args[2])
		if !strings.Contains(soundName, ":") {
			soundName = "minecraft:" + soundName
		}
	}
	for _, p := range targets {
		srv.SendStopSoundToPlayer(p, hasSource, source, soundName)
	}
	if soundName != "" {
		return fmt.Sprintf("Stopped sound '%s'", soundName)
	}
	return "Stopped all sounds"
}

func execParticle(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /particle <name> [<pos>] [<delta> <speed> <count> [force|normal] [<viewers>]]"
	}
	particleName := strings.TrimSpace(args[0])
	if !strings.Contains(particleName, ":") {
		particleName = "minecraft:" + particleName
	}
	x, y, z := ctx.X, ctx.Y, ctx.Z
	var dx, dy, dz float32
	var speed float32
	count := int32(1)
	force := false
	var viewers []*server.PlayerSession

	if len(args) >= 4 {
		cx, cy, cz, err := ParseVec3Args(args[1], args[2], args[3])
		if err != nil {
			return fmt.Sprintf("Invalid particle position: %v", err)
		}
		ox, oy, oz := ctx.X, ctx.Y, ctx.Z
		if cx.Local {
			ox, oy, oz = ctx.AnchorOrigin()
		}
		x, y, z = ResolveVec3(ox, oy, oz, ctx.Yaw, ctx.Pitch, cx, cy, cz)
	}
	if len(args) >= 9 {
		vx, err1 := strconv.ParseFloat(args[4], 32)
		vy, err2 := strconv.ParseFloat(args[5], 32)
		vz, err3 := strconv.ParseFloat(args[6], 32)
		sp, err4 := strconv.ParseFloat(args[7], 32)
		cnt, err5 := strconv.ParseInt(args[8], 10, 32)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || sp < 0 || cnt < 0 {
			return "Invalid particle delta, speed, or count"
		}
		dx, dy, dz = float32(vx), float32(vy), float32(vz)
		speed = float32(sp)
		count = int32(cnt)
		if len(args) >= 10 {
			mode := strings.ToLower(strings.TrimSpace(args[9]))
			switch mode {
			case "force":
				force = true
			case "normal":
				force = false
			default:
				return fmt.Sprintf("Invalid particle mode %q (expected force or normal)", args[9])
			}
		}
		if len(args) >= 11 {
			resolved, err := ResolveTargetSessions(srv, ctx, args[10])
			if err != nil || len(resolved) == 0 {
				return "No player was found"
			}
			viewers = resolved
		}
	}
	if len(viewers) == 0 {
		dim := world.NormalizeDimension(ctx.Dimension)
		for _, snap := range srv.PlayerSnapshots() {
			if world.NormalizeDimension(snap.Dimension) == dim {
				if p := srv.PlayerByName(snap.Profile.Name); p != nil {
					viewers = append(viewers, p)
				}
			}
		}
	}
	for _, p := range viewers {
		srv.SendParticleToPlayer(p, particleName, x, y, z, dx, dy, dz, speed, count, force)
	}
	return fmt.Sprintf("Displaying particle %s", particleName)
}

func execRide(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 2 {
		return "Usage: /ride <target> (mount <vehicle> | dismount)"
	}
	riders, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(riders) == 0 {
		return "No entity was found"
	}
	if len(riders) > 1 {
		return "Only one entity is allowed"
	}
	rider := riders[0]
	action := strings.ToLower(strings.TrimSpace(args[1]))
	switch action {
	case "mount":
		if len(args) != 3 {
			return "Usage: /ride <target> mount <vehicle>"
		}
		vehicles, err := ResolveTargets(srv, ctx, args[2])
		if err != nil || len(vehicles) == 0 {
			return "No vehicle entity was found"
		}
		if len(vehicles) > 1 {
			return "Only one vehicle entity is allowed"
		}
		veh := vehicles[0]
		if veh.IsPlayer() {
			return "Players cannot be ridden"
		}
		if world.NormalizeDimension(rider.Dimension()) != world.NormalizeDimension(veh.Dimension()) {
			return "Cannot mount entity in a different dimension"
		}
		if err := srv.MountEntityCommand(rider.Player, rider.Entity.ID, veh.Entity.ID); err != nil {
			return err.Error()
		}
		return fmt.Sprintf("%s started riding %s", rider.Name(), veh.Name())

	case "dismount":
		if len(args) != 2 {
			return "Usage: /ride <target> dismount"
		}
		if !srv.DismountEntityCommand(rider.Player, rider.Entity.ID) {
			return fmt.Sprintf("%s is not riding any entity", rider.Name())
		}
		return fmt.Sprintf("%s stopped riding", rider.Name())

	default:
		return "Usage: /ride <target> (mount <vehicle> | dismount)"
	}
}

func execSpreadPlayers(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 6 && len(args) != 8 {
		return "Usage: /spreadplayers <centerX> <centerZ> <spreadDistance> <maxRange> [under <maxHeight>] <respectTeams> <targets>"
	}
	cxArg, err1 := ParseCoordArg(args[0])
	czArg, err2 := ParseCoordArg(args[1])
	if err1 != nil || err2 != nil || cxArg.Local || czArg.Local {
		return "Invalid center coordinates"
	}
	centerX := cxArg.Resolve(ctx.X)
	centerZ := czArg.Resolve(ctx.Z)

	spreadDist, err := strconv.ParseFloat(args[2], 64)
	if err != nil || spreadDist < 0 {
		return fmt.Sprintf("Invalid spreadDistance %q (must be >= 0)", args[2])
	}
	maxRange, err := strconv.ParseFloat(args[3], 64)
	if err != nil || maxRange < spreadDist+1.0 {
		return fmt.Sprintf("Invalid maxRange %q (must be at least spreadDistance + 1)", args[3])
	}
	dt, _ := srv.DimensionType(ctx.Dimension)
	maxHeight := dt.MaxY() - 1
	idx := 4
	if len(args) == 8 {
		if !strings.EqualFold(args[4], "under") {
			return "Usage: /spreadplayers <centerX> <centerZ> <spreadDistance> <maxRange> [under <maxHeight>] <respectTeams> <targets>"
		}
		mh, err := strconv.Atoi(args[5])
		if err != nil || mh <= dt.MinY {
			return fmt.Sprintf("Invalid maxHeight %q", args[5])
		}
		if mh < maxHeight {
			maxHeight = mh
		}
		idx = 6
	}
	respectTeams, err := strconv.ParseBool(strings.ToLower(args[idx]))
	if err != nil {
		return fmt.Sprintf("Invalid respectTeams %q (expected true or false)", args[idx])
	}
	targets, err := ResolveTargets(srv, ctx, args[idx+1])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}

	cache := srv.DimensionChunks(ctx.Dimension)
	safeSurfaceY := func(bx, bz int) int {
		if cache == nil {
			return 64
		}
		for y := maxHeight; y >= dt.MinY; y-- {
			st := cache.GetBlock(bx, y, bz)
			if st != world.StateAir && world.BlockName(st) != "minecraft:cave_air" && world.BlockName(st) != "minecraft:void_air" {
				if world.BlockName(st) == "minecraft:lava" || world.BlockName(st) == "minecraft:fire" || world.BlockName(st) == "minecraft:magma_block" {
					break
				}
				return y + 1
			}
		}
		return 64
	}

	n := len(targets)
	var avgDist float64
	teamPos := make(map[string][2]float64)
	positions := make([][2]float64, n)
	for i, t := range targets {
		if respectTeams {
			if tm, ok := srv.PlayerTeam(t.Name()); ok && tm != nil {
				if pos, ok := teamPos[tm.Name]; ok {
					positions[i] = pos
					continue
				}
			}
		}
		angle := 2.0 * math.Pi * float64(i) / float64(max(1, n))
		r := math.Min(maxRange, math.Max(spreadDist*0.75, maxRange*0.5))
		if n == 1 {
			r = 0
		}
		px := math.Floor(centerX+math.Cos(angle)*r) + 0.5
		pz := math.Floor(centerZ+math.Sin(angle)*r) + 0.5
		positions[i] = [2]float64{px, pz}
		if respectTeams {
			if tm, ok := srv.PlayerTeam(t.Name()); ok && tm != nil {
				teamPos[tm.Name] = positions[i]
			}
		}
	}

	for i, t := range targets {
		px, pz := positions[i][0], positions[i][1]
		py := float64(safeSurfaceY(int(math.Floor(px)), int(math.Floor(pz))))
		yaw, pitch := t.Rotation()
		_ = teleportTarget(srv, t, ctx.Dimension, px, py, pz, yaw, pitch)
	}
	if n > 1 {
		for i := 0; i < n; i++ {
			minD := math.MaxFloat64
			for j := 0; j < n; j++ {
				if i == j {
					continue
				}
				dx := positions[i][0] - positions[j][0]
				dz := positions[i][1] - positions[j][1]
				d := math.Hypot(dx, dz)
				if d < minD {
					minD = d
				}
			}
			avgDist += minD
		}
		avgDist /= float64(n)
	}
	return fmt.Sprintf("Spread %d player(s)/entity(ies) around %.1f, %.1f (average distance %.1f blocks apart)", n, centerX, centerZ, avgDist)
}

func execTag(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 2 {
		return "Usage: /tag <targets> (add <name> | remove <name> | list)"
	}
	targets, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}
	sub := strings.ToLower(strings.TrimSpace(args[1]))
	switch sub {
	case "add":
		if len(args) != 3 {
			return "Usage: /tag <targets> add <name>"
		}
		tag := strings.TrimSpace(args[2])
		added := 0
		var lastName string
		for _, t := range targets {
			ok := false
			if t.IsPlayer() {
				ok = srv.AddPlayerTag(t.Player, tag)
			} else if t.Entity.ID > 0 {
				ok = srv.AddEntityTag(t.Entity.ID, tag)
			}
			if ok {
				added++
				lastName = t.Name()
			}
		}
		if added == 0 {
			return "Target either already has the tag or has too many tags"
		}
		if len(targets) == 1 {
			return fmt.Sprintf("Added tag '%s' to %s", tag, lastName)
		}
		return fmt.Sprintf("Added tag '%s' to %d entities", tag, added)

	case "remove":
		if len(args) != 3 {
			return "Usage: /tag <targets> remove <name>"
		}
		tag := strings.TrimSpace(args[2])
		removed := 0
		var lastName string
		for _, t := range targets {
			ok := false
			if t.IsPlayer() {
				ok = srv.RemovePlayerTag(t.Player, tag)
			} else if t.Entity.ID > 0 {
				ok = srv.RemoveEntityTag(t.Entity.ID, tag)
			}
			if ok {
				removed++
				lastName = t.Name()
			}
		}
		if removed == 0 {
			return fmt.Sprintf("Target does not have tag '%s'", tag)
		}
		if len(targets) == 1 {
			return fmt.Sprintf("Removed tag '%s' from %s", tag, lastName)
		}
		return fmt.Sprintf("Removed tag '%s' from %d entities", tag, removed)

	case "list":
		if len(args) != 2 {
			return "Usage: /tag <targets> list"
		}
		if len(targets) == 1 {
			t := targets[0]
			var tags []string
			if t.IsPlayer() {
				tags = srv.PlayerTags(t.Player)
			} else if t.Entity.ID > 0 {
				tags = srv.EntityTags(t.Entity.ID)
			}
			sort.Strings(tags)
			if len(tags) == 0 {
				return fmt.Sprintf("%s has no tags", t.Name())
			}
			return fmt.Sprintf("%s has %d tags: %s", t.Name(), len(tags), strings.Join(tags, ", "))
		}
		tagSet := make(map[string]bool)
		for _, t := range targets {
			var tags []string
			if t.IsPlayer() {
				tags = srv.PlayerTags(t.Player)
			} else if t.Entity.ID > 0 {
				tags = srv.EntityTags(t.Entity.ID)
			}
			for _, tg := range tags {
				tagSet[tg] = true
			}
		}
		all := make([]string, 0, len(tagSet))
		for tg := range tagSet {
			all = append(all, tg)
		}
		sort.Strings(all)
		if len(all) == 0 {
			return fmt.Sprintf("The %d entities have no tags", len(targets))
		}
		return fmt.Sprintf("The %d entities have %d total tags: %s", len(targets), len(all), strings.Join(all, ", "))

	default:
		return "Usage: /tag <targets> (add <name> | remove <name> | list)"
	}
}

func execAttribute(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 3 {
		return "Usage: /attribute <target> <attribute> (get [<scale>] | base (get [<scale>] | set <value> | reset) | modifier (add <id> <value> <op> | remove <id> | value get <id> [<scale>]))"
	}
	targets, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}
	if len(targets) > 1 {
		return "Only one entity is allowed"
	}
	target := targets[0]
	attr := args[1]
	sub := strings.ToLower(strings.TrimSpace(args[2]))

	switch sub {
	case "get":
		scale := 1.0
		if len(args) == 4 {
			sc, err := strconv.ParseFloat(args[3], 64)
			if err != nil {
				return fmt.Sprintf("Invalid scale %q", args[3])
			}
			scale = sc
		}
		val, err := srv.GetTargetAttributeTotal(target.Player, target.Entity.ID, attr)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("Value of attribute %s for %s is %.4f", attr, target.Name(), val*scale)

	case "base":
		if len(args) < 4 {
			return "Usage: /attribute <target> <attribute> base (get [<scale>] | set <value> | reset)"
		}
		bsub := strings.ToLower(strings.TrimSpace(args[3]))
		switch bsub {
		case "get":
			scale := 1.0
			if len(args) == 5 {
				sc, err := strconv.ParseFloat(args[4], 64)
				if err != nil {
					return fmt.Sprintf("Invalid scale %q", args[4])
				}
				scale = sc
			}
			val, err := srv.GetTargetAttributeBase(target.Player, target.Entity.ID, attr)
			if err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Base value of attribute %s for %s is %.4f", attr, target.Name(), val*scale)
		case "set":
			if len(args) != 5 {
				return "Usage: /attribute <target> <attribute> base set <value>"
			}
			v, err := strconv.ParseFloat(args[4], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return fmt.Sprintf("Invalid attribute base value %q", args[4])
			}
			if err := srv.SetTargetAttributeBase(target.Player, target.Entity.ID, attr, v); err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Base value of attribute %s for %s set to %.4f", attr, target.Name(), v)
		case "reset":
			defVal, err := srv.ResetTargetAttributeBase(target.Player, target.Entity.ID, attr)
			if err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Base value of attribute %s for %s reset to default %.4f", attr, target.Name(), defVal)
		default:
			return "Usage: /attribute <target> <attribute> base (get [<scale>] | set <value> | reset)"
		}

	case "modifier":
		if len(args) < 5 {
			return "Usage: /attribute <target> <attribute> modifier (add <id> <value> <op> | remove <id> | value get <id> [<scale>])"
		}
		msub := strings.ToLower(strings.TrimSpace(args[3]))
		switch msub {
		case "add":
			if len(args) != 7 {
				return "Usage: /attribute <target> <attribute> modifier add <id> <value> (add_value|add_multiplied_base|add_multiplied_total)"
			}
			modID := args[4]
			val, err := strconv.ParseFloat(args[5], 64)
			if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
				return fmt.Sprintf("Invalid modifier value %q", args[5])
			}
			var op int
			switch strings.ToLower(strings.TrimSpace(args[6])) {
			case "add_value", "add":
				op = 0
			case "add_multiplied_base", "multiply_base":
				op = 1
			case "add_multiplied_total", "multiply_total":
				op = 2
			default:
				return fmt.Sprintf("Unknown modifier operation %q", args[6])
			}
			if err := srv.AddTargetAttributeModifier(target.Player, target.Entity.ID, attr, modID, val, op); err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Added modifier %s to attribute %s for %s", modID, attr, target.Name())
		case "remove":
			if len(args) != 5 {
				return "Usage: /attribute <target> <attribute> modifier remove <id>"
			}
			ok, err := srv.RemoveTargetAttributeModifier(target.Player, target.Entity.ID, attr, args[4])
			if err != nil {
				return err.Error()
			}
			if !ok {
				return fmt.Sprintf("Attribute %s has no modifier %s", attr, args[4])
			}
			return fmt.Sprintf("Removed modifier %s from attribute %s for %s", args[4], attr, target.Name())
		case "value":
			if len(args) < 6 || !strings.EqualFold(args[4], "get") {
				return "Usage: /attribute <target> <attribute> modifier value get <id> [<scale>]"
			}
			scale := 1.0
			if len(args) == 7 {
				sc, err := strconv.ParseFloat(args[6], 64)
				if err != nil {
					return fmt.Sprintf("Invalid scale %q", args[6])
				}
				scale = sc
			}
			val, ok, err := srv.GetTargetAttributeModifierValue(target.Player, target.Entity.ID, attr, args[5])
			if err != nil {
				return err.Error()
			}
			if !ok {
				return fmt.Sprintf("Attribute %s has no modifier %s", attr, args[5])
			}
			return fmt.Sprintf("Value of modifier %s on attribute %s for %s is %.4f", args[5], attr, target.Name(), val*scale)
		default:
			return "Usage: /attribute <target> <attribute> modifier (add|remove|value)"
		}

	default:
		return "Usage: /attribute <target> <attribute> (get|base|modifier)"
	}
}

func execBossBarWithContext(srv *server.Server, ctx CommandContext, effectivePlayer *server.PlayerSession, args []string) string {
	if len(args) >= 4 && strings.EqualFold(args[0], "set") && strings.EqualFold(args[2], "players") {
		var playerNames []string
		for _, tok := range args[3:] {
			if sessions, err := ResolveTargetSessions(srv, ctx, tok); err == nil && len(sessions) > 0 {
				for _, p := range sessions {
					playerNames = append(playerNames, p.Profile.Name)
				}
			} else {
				playerNames = append(playerNames, tok)
			}
		}
		resolvedArgs := append([]string{args[0], args[1], args[2]}, playerNames...)
		return srv.HandleBossBarCommand(effectivePlayer, resolvedArgs)
	}
	return srv.HandleBossBarCommand(effectivePlayer, args)
}

func execItemAndStatusWithContext(srv *server.Server, ctx CommandContext, effectivePlayer *server.PlayerSession, cmdName string, args []string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(cmdName))
	permSender := effectivePlayer
	if effectivePlayer != nil && !srv.HasAdminPermission(effectivePlayer) && srv.HasAdminPermission(ctx.Sender) {
		permSender = ctx.Sender
	}
	switch lower {
	case "give", "enchant", "clear":
		if len(args) == 0 && lower == "clear" && effectivePlayer != nil {
			return srv.HandleItemAndStatusCommand(permSender, cmdName, []string{effectivePlayer.Profile.Name})
		}
		if len(args) >= 1 && strings.HasPrefix(args[0], "@") {
			sessions, err := ResolveTargetSessions(srv, ctx, args[0])
			if err == nil && len(sessions) > 0 {
				if len(sessions) == 1 {
					cp := make([]string, len(args))
					copy(cp, args)
					cp[0] = sessions[0].Profile.Name
					return srv.HandleItemAndStatusCommand(permSender, cmdName, cp)
				}
				var lastReply string
				for _, sess := range sessions {
					cp := make([]string, len(args))
					copy(cp, args)
					cp[0] = sess.Profile.Name
					lastReply, _ = srv.HandleItemAndStatusCommand(permSender, cmdName, cp)
				}
				return lastReply, true
			}
		}
		return srv.HandleItemAndStatusCommand(permSender, cmdName, args)
	case "effect":
		if len(args) == 1 && strings.EqualFold(args[0], "clear") && effectivePlayer != nil {
			return srv.HandleItemAndStatusCommand(permSender, cmdName, []string{"clear", effectivePlayer.Profile.Name})
		}
		if len(args) >= 2 && strings.HasPrefix(args[1], "@") {
			sessions, err := ResolveTargetSessions(srv, ctx, args[1])
			if err == nil && len(sessions) > 0 {
				if len(sessions) == 1 {
					cp := make([]string, len(args))
					copy(cp, args)
					cp[1] = sessions[0].Profile.Name
					return srv.HandleItemAndStatusCommand(permSender, cmdName, cp)
				}
				var lastReply string
				for _, sess := range sessions {
					cp := make([]string, len(args))
					copy(cp, args)
					cp[1] = sess.Profile.Name
					lastReply, _ = srv.HandleItemAndStatusCommand(permSender, cmdName, cp)
				}
				return lastReply, true
			}
		}
		return srv.HandleItemAndStatusCommand(permSender, cmdName, args)
	case "item":
		cp := make([]string, len(args))
		copy(cp, args)
		if len(cp) >= 5 && strings.EqualFold(cp[1], "block") {
			if bx, by, bz, err := resolveConditionBlockPos(ctx, cp[2], cp[3], cp[4]); err == nil {
				cp[2] = strconv.Itoa(bx)
				cp[3] = strconv.Itoa(by)
				cp[4] = strconv.Itoa(bz)
			}
		} else if len(cp) >= 3 && strings.EqualFold(cp[1], "entity") && strings.HasPrefix(cp[2], "@") {
			if sessions, err := ResolveTargetSessions(srv, ctx, cp[2]); err == nil && len(sessions) == 1 {
				cp[2] = sessions[0].Profile.Name
			}
		}
		return srv.HandleItemAndStatusCommand(permSender, cmdName, cp)
	}
	return srv.HandleItemAndStatusCommand(permSender, cmdName, args)
}

func execSocialAndScoreboardWithContext(srv *server.Server, ctx CommandContext, effectivePlayer *server.PlayerSession, cmdName string, args []string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(cmdName))
	switch lower {
	case "scoreboard":
		if len(args) >= 3 && strings.EqualFold(args[0], "players") {
			cp := make([]string, len(args))
			copy(cp, args)
			sub := strings.ToLower(cp[1])
			targetIdx := 2
			if sub == "display" && len(cp) >= 4 {
				targetIdx = 3
			}
			if targetIdx < len(cp) && strings.HasPrefix(cp[targetIdx], "@") {
				names := expandSelectorTokenToPlayerNames(srv, ctx, cp[targetIdx])
				if len(names) == 1 {
					cp[targetIdx] = names[0]
				}
			}
			if sub == "operation" && len(cp) >= 6 && strings.HasPrefix(cp[5], "@") {
				names := expandSelectorTokenToPlayerNames(srv, ctx, cp[5])
				if len(names) == 1 {
					cp[5] = names[0]
				}
			}
			return srv.HandleSocialAndScoreboardCommand(effectivePlayer, cmdName, cp)
		}
	case "team":
		if len(args) >= 3 && strings.EqualFold(args[0], "join") && strings.HasPrefix(args[2], "@") {
			names := expandSelectorTokenToPlayerNames(srv, ctx, args[2])
			if len(names) == 1 {
				cp := make([]string, len(args))
				copy(cp, args)
				cp[2] = names[0]
				return srv.HandleSocialAndScoreboardCommand(effectivePlayer, cmdName, cp)
			}
		} else if len(args) >= 2 && strings.EqualFold(args[0], "leave") && strings.HasPrefix(args[1], "@") {
			names := expandSelectorTokenToPlayerNames(srv, ctx, args[1])
			if len(names) == 1 {
				cp := make([]string, len(args))
				copy(cp, args)
				cp[1] = names[0]
				return srv.HandleSocialAndScoreboardCommand(effectivePlayer, cmdName, cp)
			}
		}
	}
	return srv.HandleSocialAndScoreboardCommand(effectivePlayer, cmdName, args)
}

func execDefaultGameMode(srv *server.Server, ctx CommandContext, args []string) string {
	_ = ctx
	if len(args) != 1 {
		return "Usage: /defaultgamemode <survival|creative|adventure|spectator>"
	}
	mode, label, err := ParseGameMode(args[0])
	if err != nil {
		return fmt.Sprintf("Invalid game mode: %s", args[0])
	}
	srv.SetDefaultGameMode(mode)
	return fmt.Sprintf("The world's default game mode is now %s Mode", label)
}

func execSpectate(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) > 2 {
		return "Usage: /spectate [<target> [<player>]]"
	}
	var spectator *server.PlayerSession
	if len(args) == 2 {
		players, err := ResolveTargetSessions(srv, ctx, args[1])
		if err != nil || len(players) == 0 {
			return "No player was found"
		}
		if len(players) > 1 {
			return "Only one player is allowed"
		}
		spectator = players[0]
	} else if ctx.ExecutorPlayer != nil {
		spectator = ctx.ExecutorPlayer
	} else if ctx.Sender != nil {
		spectator = ctx.Sender
	}
	if spectator == nil {
		return "Usage: /spectate <target> <player>"
	}
	if spectator.Snapshot().GameMode != server.GameModeSpectator {
		return fmt.Sprintf("%s is not in spectator mode", spectator.Profile.Name)
	}
	if len(args) == 0 {
		srv.SetSpectatorCamera(spectator, spectator.EntityID)
		return fmt.Sprintf("%s is no longer spectating an entity", spectator.Profile.Name)
	}
	targets, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}
	if len(targets) > 1 {
		return "Only one entity is allowed"
	}
	target := targets[0]
	if target.EntityID() == spectator.EntityID {
		srv.SetSpectatorCamera(spectator, spectator.EntityID)
		return fmt.Sprintf("%s is no longer spectating an entity", spectator.Profile.Name)
	}
	srv.SetSpectatorCamera(spectator, target.EntityID())
	return fmt.Sprintf("%s is now spectating %s", spectator.Profile.Name, target.Name())
}

func execRotate(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 3 {
		return "Usage: /rotate <target> (<yaw> <pitch> | facing (<x> <y> <z> | entity <facingTarget> [<facingAnchor>]))"
	}
	targets, err := ResolveTargets(srv, ctx, args[0])
	if err != nil || len(targets) == 0 {
		return "No entity was found"
	}
	if len(targets) > 1 {
		return "Only one entity is allowed"
	}
	sub := targets[0]
	curX, curY, curZ := sub.Position()
	curYaw, curPitch := sub.Rotation()
	var newYaw, newPitch float32

	if strings.EqualFold(args[1], "facing") {
		if len(args) >= 4 && strings.EqualFold(args[2], "entity") {
			if len(args) > 5 {
				return "Usage: /rotate <target> facing entity <facingTarget> [eyes|feet]"
			}
			ft, err := ResolveTargets(srv, ctx, args[3])
			if err != nil || len(ft) != 1 {
				return "Facing entity not found"
			}
			anchor := "feet"
			if len(args) == 5 {
				anchor = strings.ToLower(strings.TrimSpace(args[4]))
				if anchor != "eyes" && anchor != "feet" {
					return fmt.Sprintf("Invalid anchor %q (expected eyes or feet)", args[4])
				}
			}
			tx, ty, tz := ft[0].AnchorPosition(anchor)
			fromY := curY
			if strings.EqualFold(ctx.Anchor, "eyes") {
				fromY += sub.EyeHeight()
			}
			newYaw, newPitch = ComputeFacingRotation(curX, fromY, curZ, tx, ty, tz)
		} else if len(args) == 5 {
			fx, fy, fz, err := ParseVec3Args(args[2], args[3], args[4])
			if err != nil {
				return fmt.Sprintf("Invalid facing coordinates: %v", err)
			}
			fox, foy, foz := ctx.AnchorOrigin()
			tx, ty, tz := ResolveVec3(fox, foy, foz, ctx.Yaw, ctx.Pitch, fx, fy, fz)
			fromY := curY
			if strings.EqualFold(ctx.Anchor, "eyes") {
				fromY += sub.EyeHeight()
			}
			newYaw, newPitch = ComputeFacingRotation(curX, fromY, curZ, tx, ty, tz)
		} else {
			return "Usage: /rotate <target> facing (<x> <y> <z> | entity <facingTarget> [eyes|feet])"
		}
	} else if len(args) == 3 {
		ya, err1 := ParseRotArg(args[1])
		pa, err2 := ParseRotArg(args[2])
		if err1 != nil || err2 != nil {
			return "Invalid rotation angles"
		}
		newYaw = ya.ResolveYaw(curYaw)
		newPitch = pa.ResolvePitch(curPitch)
	} else {
		return "Usage: /rotate <target> (<yaw> <pitch> | facing ...)"
	}

	if err := teleportTarget(srv, sub, sub.Dimension(), curX, curY, curZ, newYaw, newPitch); err != nil {
		return fmt.Sprintf("Rotate failed: %v", err)
	}
	return fmt.Sprintf("Rotated entity %s", sub.Name())
}
