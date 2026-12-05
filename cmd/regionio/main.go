// Command regionio starts a RegionIO Minecraft server core.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"regionio/internal/network"
	"regionio/internal/server"
	"regionio/internal/world"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))

	propsPath := "server.properties"
	if created, err := server.EnsureDefaultPropertiesFile(propsPath); err != nil {
		log.Warn("failed to create default server.properties", "path", propsPath, "err", err)
	} else if created {
		log.Info("created default server.properties", "path", propsPath)
	}

	cfg, err := loadServerConfig(propsPath)
	if err != nil {
		log.Error("failed to load server.properties", "err", err)
		os.Exit(1)
	}

	applyFlags := registerFlags(flag.CommandLine, os.Getenv("REGIONIO_SEED"), cfg, log)
	flag.Parse()
	cfg, pregenerate := applyFlags()
	log.Info("using world seed", "seed", cfg.WorldSeed, "worldDir", cfg.WorldDir,
		"maxcache", cfg.MaxCachedChunks, "viewdistance", cfg.MaxViewDistance,
		"workers", cfg.GenWorkers, "online", cfg.OnlineMode, "pregenerate", pregenerate)

	srv, err := server.New(cfg)
	if err != nil {
		log.Error("failed to create server", "err", err)
		os.Exit(1)
	}
	if err := srv.ApplyPropertiesFile(propsPath); err != nil {
		log.Warn("failed to apply runtime server.properties flags", "path", propsPath, "err", err)
	}

	// Start the chunk autosave loop. It flushes dirty chunks every 30s and does
	// a final SaveAll when the context (cancelled by signal) ends.
	saveCtx, saveStop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	srv.SetStopFunc(saveStop)
	autosaveDone := srv.Chunks().StartAutosave(saveCtx, log, 30*time.Second)

	if pregenerate > 0 {
		start := time.Now()
		log.Info("pregenerating spawn chunks", "radius", pregenerate)
		if err := srv.Chunks().Pregenerate(saveCtx, 0, 0, pregenerate); err != nil {
			log.Error("failed to pregenerate spawn chunks", "radius", pregenerate, "err", err)
			os.Exit(1)
		}
		log.Info("pregeneration complete", "radius", pregenerate, "elapsed", time.Since(start))
	}

	spawnX, spawnY, spawnZ, _ := srv.WorldSpawn()
	log.Info("world spawn ready", "x", spawnX, "y", spawnY, "z", spawnZ)

	srv.StartSpawning(saveCtx, log)
	go network.RunConsole(saveCtx, os.Stdin, srv, log)
	waitAdminServices := startAdminServices(saveCtx, srv, cfg, log)

	ln := network.NewListener(srv, log)

	// ListenAndServe blocks until the listener stops (on the same signals).
	// The autosave context is separate so the final flush runs after the
	// listener exits; stop it here to trigger that final SaveAll, then wait for
	// the saver to finish before releasing the store file handles.
	if err := ln.ListenAndServe(saveCtx); err != nil {
		log.Error("server stopped", "err", err)
	}
	saveStop()
	waitAdminServices()
	srv.StopSpawning()
	<-autosaveDone
	if err := srv.SaveAll(); err != nil {
		log.Error("saving world", "err", err)
	}
	srv.Close()
	if srv.Store() != nil {
		srv.Store().Close()
	}
}

// startAdminServices starts optional Source RCON (TCP) and GS4 Query (UDP)
// servers configured via server.properties and returns a wait closure that
// blocks until both listeners have shut down cleanly after ctx cancellation.
func startAdminServices(ctx context.Context, srv *server.Server, cfg server.Config, log *slog.Logger) func() {
	var wg sync.WaitGroup
	host := cfg.Host
	if host == "" {
		host = "0.0.0.0"
	}

	if cfg.EnableRCON {
		if strings.TrimSpace(cfg.RCONPassword) == "" {
			if log != nil {
				log.Warn("enable-rcon is true but rcon.password is empty; RCON disabled")
			}
		} else {
			rconSrv, err := network.NewRCONServer(srv, cfg.RCONPassword, log)
			if err != nil {
				if log != nil {
					log.Error("failed to initialize RCON server", "err", err)
				}
			} else {
				rconPort := cfg.RCONPort
				if rconPort <= 0 {
					rconPort = 25575
				}
				var lc net.ListenConfig
				rconLn, err := lc.Listen(ctx, "tcp", fmt.Sprintf("%s:%d", host, rconPort))
				if err != nil {
					if log != nil {
						log.Error("failed to bind RCON listener", "host", host, "port", rconPort, "err", err)
					}
				} else {
					if log != nil {
						log.Info("RCON listening", "addr", rconLn.Addr().String())
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						if err := rconSrv.ServeListener(ctx, rconLn); err != nil && log != nil {
							log.Error("RCON server stopped", "err", err)
						}
					}()
				}
			}
		}
	}

	if cfg.EnableQuery {
		queryPort := cfg.QueryPort
		if queryPort <= 0 {
			queryPort = cfg.Port
		}
		if queryPort <= 0 {
			queryPort = 25565
		}
		var lc net.ListenConfig
		pc, err := lc.ListenPacket(ctx, "udp", fmt.Sprintf("%s:%d", host, queryPort))
		if err != nil {
			if log != nil {
				log.Error("failed to bind Query UDP listener", "host", host, "port", queryPort, "err", err)
			}
		} else {
			if log != nil {
				log.Info("Query UDP listening", "addr", pc.LocalAddr().String())
			}
			querySrv := network.NewQueryServer(srv, log)
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := querySrv.ServePacketConn(ctx, pc); err != nil && log != nil {
					log.Error("Query UDP server stopped", "err", err)
				}
			}()
		}
	}

	return wg.Wait
}

// loadServerConfig constructs the default server configuration and overlays
// values from propsPath if present.
func loadServerConfig(propsPath string) (server.Config, error) {
	cfg := server.DefaultConfig()
	cfg.OpsFile = "ops.json"
	cfg.WhitelistFile = "whitelist.json"
	return server.LoadPropertiesFile(propsPath, cfg)
}

// registerFlags binds the regionio CLI flags onto fs and returns a closure
// that applies the parsed flag values onto cfg and returns the updated config
// plus the requested pregeneration radius.
func registerFlags(fs *flag.FlagSet, envSeed string, cfg server.Config, log *slog.Logger) func() (server.Config, int) {
	// World seed: -seed flag takes precedence, then REGIONIO_SEED env, then the
	// default (0). Accepted formats: decimal, or "0x" hex.
	seedFlag := fs.Int64("seed", parseSeedEnv(envSeed, cfg.WorldSeed, log),
		"world seed (overrides REGIONIO_SEED)")
	port := fs.Int("port", cfg.Port, "TCP listen port")
	worldDir := fs.String("world", cfg.WorldDir, "world directory (empty = in-memory only)")
	maxCache := fs.Int("maxcache", cfg.MaxCachedChunks, "max cached chunks, LRU eviction (0 = unbounded)")
	viewDistance := fs.Int("viewdistance", cfg.MaxViewDistance, "maximum client chunk view radius (2-16)")
	workers := fs.Int("workers", world.DefaultGeneratorWorkers(), "parallel chunk generation workers (default = CPU cores - 1)")
	online := fs.Bool("online", cfg.OnlineMode, "enable Mojang authentication and link encryption (online mode)")
	pregenerate := fs.Int("pregenerate", 0, "pregenerate spawn chunk radius before listening (0 = disabled)")

	return func() (server.Config, int) {
		cfg.WorldSeed = *seedFlag
		cfg.Port = *port
		cfg.WorldDir = *worldDir
		cfg.MaxCachedChunks = *maxCache
		cfg.MaxViewDistance = *viewDistance
		cfg.GenWorkers = *workers
		cfg.OnlineMode = *online
		return cfg, *pregenerate
	}
}

// parseSeedEnv parses the REGIONIO_SEED env var. It returns fallback when the
// variable is empty, and logs+returns fallback when parsing fails (so a typo
// does not silently change the world).
func parseSeedEnv(raw string, fallback int64, log *slog.Logger) int64 {
	if raw == "" {
		return fallback
	}
	// strconv.ParseInt with base 0 handles decimal and "0x" hex prefixes.
	v, err := strconv.ParseInt(raw, 0, 64)
	if err != nil {
		log.Error("invalid REGIONIO_SEED, falling back to default", "raw", raw, "err", err)
		return fallback
	}
	return v
}
