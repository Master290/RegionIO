package network

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"regionio/internal/server"
)

func execGameRule(srv *server.Server, args []string) string {
	return srv.HandleGameRuleCommand(nil, args)
}

func execList(srv *server.Server, args []string) string {
	showUUIDs := len(args) > 0 && strings.EqualFold(args[0], "uuids")
	snaps := srv.PlayerSnapshots()
	sort.Slice(snaps, func(i, j int) bool {
		return strings.ToLower(snaps[i].Profile.Name) < strings.ToLower(snaps[j].Profile.Name)
	})
	names := make([]string, 0, len(snaps))
	for _, s := range snaps {
		if showUUIDs {
			names = append(names, fmt.Sprintf("%s (%s)", s.Profile.Name, server.FormatUUID(s.Profile.UUID)))
		} else {
			names = append(names, s.Profile.Name)
		}
	}
	if len(names) == 0 {
		return fmt.Sprintf("There are 0 of a max of %d players online:", srv.Config().MaxPlayers)
	}
	return fmt.Sprintf("There are %d of a max of %d players online: %s",
		len(names), srv.Config().MaxPlayers, strings.Join(names, ", "))
}

func execHelp(args []string) string {
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimPrefix(args[0], "/")) {
		case "tp", "teleport":
			return "/tp <x> <y> <z> | /tp <target> [x y z] — teleport player"
		case "execute":
			return "/execute <as|at|positioned|rotated|facing|align|anchored|in|if|unless|run> ... — execute command with modified context"
		case "gamemode":
			return "/gamemode <survival|creative|adventure|spectator> [player] — change game mode"
		case "time":
			return "/time <set|add|query> <value> — set, advance, or query world time"
		case "weather":
			return "/weather <clear|rain|thunder> [duration] — set world weather"
		case "difficulty":
			return "/difficulty [peaceful|easy|normal|hard] — get or set world difficulty"
		case "gamerule":
			return "/gamerule [<rule> [value]] — get or set game rule"
		case "seed":
			return "/seed — display world seed"
		case "save-all":
			return "/save-all — save all dirty chunks and world clock to disk"
		case "stop":
			return "/stop — save the world and stop the server"
		case "list":
			return "/list [uuids] — list online players"
		case "spawnpoint":
			return "/spawnpoint [<target> [<x> <y> <z> [angle]]] — set player spawn point"
		case "setworldspawn":
			return "/setworldspawn [<x> <y> <z> [angle]] — set world spawn point"
		case "recipe":
			return "/recipe <give|take> <targets> (<recipe>|*) — unlock or lock recipes"
		case "advancement":
			return "/advancement <grant|revoke> <targets> <everything|only> [<advancement> [<criterion>]] — grant or revoke advancements"
		case "help":
			return "/help [command] — show available commands"
		}
	}
	return "Available commands: /tp, /execute, /gamemode, /time, /weather, /difficulty, /gamerule, /seed, /save-all, /stop, /list, /spawnpoint, /setworldspawn, /help"
}

func execWhitelist(srv *server.Server, args []string) string {
	if len(args) == 0 {
		return "Usage: /whitelist <on|off|list|add|remove> [player]"
	}
	switch strings.ToLower(args[0]) {
	case "on":
		srv.SetWhitelistEnabled(true)
		return "Whitelist is now turned on"
	case "off":
		srv.SetWhitelistEnabled(false)
		return "Whitelist is now turned off"
	case "list":
		entries := srv.Whitelist()
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name)
		}
		if len(names) == 0 {
			return "There are no whitelisted players"
		}
		return fmt.Sprintf("There are %d whitelisted player(s): %s", len(names), strings.Join(names, ", "))
	case "add":
		if len(args) != 2 {
			return "Usage: /whitelist add <player>"
		}
		name := args[1]
		profile := server.Profile{Name: name, UUID: server.OfflineUUID(name)}
		if err := srv.AddWhitelist(profile); err != nil {
			return fmt.Sprintf("Failed to whitelist %s: %v", name, err)
		}
		return fmt.Sprintf("Added %s to the whitelist", name)
	case "remove":
		if len(args) != 2 {
			return "Usage: /whitelist remove <player>"
		}
		name := args[1]
		if err := srv.RemoveWhitelist(name); err != nil {
			return fmt.Sprintf("Failed to remove %s from whitelist: %v", name, err)
		}
		return fmt.Sprintf("Removed %s from the whitelist", name)
	default:
		return "Usage: /whitelist <on|off|list|add|remove> [player]"
	}
}

func execKick(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /kick <targets> [<reason>...]"
	}
	players, err := ResolveTargetSessions(srv, ctx, args[0])
	if err != nil || len(players) == 0 {
		return "No player was found"
	}
	reason := "Kicked by an operator"
	if len(args) > 1 {
		reason = strings.Join(args[1:], " ")
	}
	for _, p := range players {
		srv.KickPlayer(p, reason)
	}
	if len(players) == 1 {
		return fmt.Sprintf("Kicked %s: %s", players[0].Profile.Name, reason)
	}
	return fmt.Sprintf("Kicked %d players: %s", len(players), reason)
}

func execBan(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /ban <targets> [<reason>...]"
	}
	reason := "Banned by an operator."
	if len(args) > 1 {
		reason = strings.Join(args[1:], " ")
	}
	var names []string
	if players, err := ResolveTargetSessions(srv, ctx, args[0]); err == nil && len(players) > 0 {
		for _, p := range players {
			names = append(names, p.Profile.Name)
		}
	} else if !strings.HasPrefix(args[0], "@") {
		names = []string{args[0]}
	} else {
		return "No player was found"
	}
	banned := 0
	var last string
	for _, name := range names {
		if srv.BanPlayer(name, reason) {
			banned++
			last = name
		}
	}
	if banned == 0 {
		return "Nothing changed. The player is already banned"
	}
	return fmt.Sprintf("Banned %s: %s", last, reason)
}

func execPardon(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 1 {
		return "Usage: /pardon <target>"
	}
	if !srv.PardonPlayer(args[0]) {
		return "Nothing changed. The player isn't banned"
	}
	return fmt.Sprintf("Unbanned %s", args[0])
}

func execBanIP(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 {
		return "Usage: /ban-ip <target> [<reason>...]"
	}
	reason := "Banned by an operator."
	if len(args) > 1 {
		reason = strings.Join(args[1:], " ")
	}
	target := strings.TrimSpace(args[0])
	if !srv.BanIP(target, reason) {
		return "Nothing changed. That IP is already banned"
	}
	return fmt.Sprintf("Banned IP %s: %s", target, reason)
}

func execPardonIP(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) != 1 {
		return "Usage: /pardon-ip <target>"
	}
	if !srv.PardonIP(args[0]) {
		return "Nothing changed. That IP isn't banned"
	}
	return fmt.Sprintf("Unbanned IP %s", args[0])
}

func execBanList(srv *server.Server, ctx CommandContext, args []string) string {
	mode := "players"
	if len(args) >= 1 {
		mode = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch mode {
	case "ips":
		ips := srv.BannedIPs()
		if len(ips) == 0 {
			return "There are no banned IP addresses"
		}
		parts := make([]string, 0, len(ips))
		for _, b := range ips {
			parts = append(parts, fmt.Sprintf("%s (%s)", b.Target, b.Reason))
		}
		sort.Strings(parts)
		return fmt.Sprintf("There are %d banned IP(s): %s", len(ips), strings.Join(parts, ", "))
	case "players":
		players := srv.BannedPlayers()
		if len(players) == 0 {
			return "There are no banned players"
		}
		parts := make([]string, 0, len(players))
		for _, b := range players {
			parts = append(parts, fmt.Sprintf("%s (%s)", b.Target, b.Reason))
		}
		sort.Strings(parts)
		return fmt.Sprintf("There are %d banned player(s): %s", len(players), strings.Join(parts, ", "))
	default:
		return "Usage: /banlist [ips|players]"
	}
}

func execTransfer(srv *server.Server, ctx CommandContext, args []string) string {
	if len(args) < 1 || len(args) > 3 {
		return "Usage: /transfer <hostname> [<port>] [<players>]"
	}
	host := strings.TrimSpace(args[0])
	if host == "" {
		return "Usage: /transfer <hostname> [<port>] [<players>]"
	}
	port := 25565
	if len(args) >= 2 {
		p, err := strconv.Atoi(args[1])
		if err != nil || p < 1 || p > 65535 {
			return fmt.Sprintf("Invalid port %q (must be between 1 and 65535)", args[1])
		}
		port = p
	}
	var players []*server.PlayerSession
	if len(args) == 3 {
		resolved, err := ResolveTargetSessions(srv, ctx, args[2])
		if err != nil || len(resolved) == 0 {
			return "No player was found"
		}
		players = resolved
	} else {
		if ctx.ExecutorPlayer != nil {
			players = []*server.PlayerSession{ctx.ExecutorPlayer}
		} else if ctx.Sender != nil {
			players = []*server.PlayerSession{ctx.Sender}
		}
		if len(players) == 0 {
			return "Usage: /transfer <hostname> <port> <players>"
		}
	}
	for _, p := range players {
		srv.TransferPlayer(p, host, port)
	}
	if len(players) == 1 {
		return fmt.Sprintf("Transferring %s to %s:%d", players[0].Profile.Name, host, port)
	}
	return fmt.Sprintf("Transferring %d players to %s:%d", len(players), host, port)
}
