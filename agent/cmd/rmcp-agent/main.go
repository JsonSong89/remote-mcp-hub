package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/caps"
	"github.com/JsonSong89/remote-mcp-hub/agent/internal/client"
	"github.com/JsonSong89/remote-mcp-hub/agent/internal/config"
	"github.com/JsonSong89/remote-mcp-hub/agent/internal/env"
	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

func main() {
	log.SetFlags(log.Ltime)

	var (
		flagConfig       string
		flagServer       string
		flagServerShort  string
		flagUser         string
		flagUserShort    string
		flagUUID         string
		flagName         string
		flagNameShort    string
		flagSecret       string
		flagCaps         string
		flagReadOnly     bool
		flagShells       string
		flagDefaultShell string
		flagRoot         string
		flagMaxSessions  int
		flagMaxOutputKB  int
		flagCACert       string
		flagInsecure     bool
		flagReconnect    bool
		flagShowVersion  bool
	)

	fs := flag.NewFlagSet("rmcp-agent", flag.ExitOnError)
	fs.StringVar(&flagConfig, "config", "", "Path to TOML config file (default: rmcp-agent.toml next to binary)")
	fs.StringVar(&flagServer, "server", "", "Server URL (e.g. https://mcp.example.com)")
	fs.StringVar(&flagServerShort, "s", "", "Alias for -server")
	fs.StringVar(&flagUser, "user", "", "Username displayed in Web UI (default: current OS user)")
	fs.StringVar(&flagUserShort, "u", "", "Alias for -user")
	fs.StringVar(&flagUUID, "uuid", "", "Temporary auth UUID (auto-generated if omitted)")
	fs.StringVar(&flagName, "name", "", "Display name shown in Web UI (fallback: ****<last4 of UUID>)")
	fs.StringVar(&flagNameShort, "n", "", "Alias for -name")
	fs.StringVar(&flagSecret, "secret", "", "Optional pre-shared agent secret required by server")
	fs.StringVar(&flagCaps, "caps", "", "Comma-separated capability modules (default: sysinfo,shell,session,fs)")
	fs.BoolVar(&flagReadOnly, "readonly", false, "Expose only read-only tools")
	fs.StringVar(&flagShells, "shells", "", "Optional comma-separated shell allowlist (e.g. pwsh,gitbash,cmd)")
	fs.StringVar(&flagDefaultShell, "default-shell", "", "Override auto-selected default shell")
	fs.StringVar(&flagRoot, "root", "", "Optional root directory to confine fs tools and default workdir")
	fs.IntVar(&flagMaxSessions, "max-sessions", 8, "Maximum concurrent persistent shell sessions")
	fs.IntVar(&flagMaxOutputKB, "max-output-kb", 128, "Maximum output KB per tool call")
	fs.StringVar(&flagCACert, "ca-cert", "", "Path to custom PEM root CA bundle")
	fs.BoolVar(&flagInsecure, "insecure", false, "Skip TLS certificate verification")
	fs.BoolVar(&flagReconnect, "reconnect", true, "Auto-reconnect with exponential backoff on disconnect")
	fs.BoolVar(&flagShowVersion, "version", false, "Print version and exit")

	_ = fs.Parse(os.Args[1:])

	if flagShowVersion {
		fmt.Printf("rmcp-agent %s\n", client.AgentVersion)
		return
	}

	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	// 1. Defaults
	cfg := config.DefaultConfig()

	// 2. TOML config (explicit -config, or auto-discovered next to executable)
	if explicit["config"] {
		if err := config.LoadTOML(flagConfig, &cfg); err != nil {
			log.Fatalf("config error: %v", err)
		}
	} else if exePath, err := os.Executable(); err == nil {
		if autoPath := config.DiscoverDefaultConfigPath(exePath); autoPath != "" {
			if err := config.LoadTOML(autoPath, &cfg); err != nil {
				log.Fatalf("config error: %v", err)
			}
			log.Printf("[agent] loaded config from %s", autoPath)
		}
	}

	// 3. Environment variables
	if err := config.ApplyEnv(&cfg); err != nil {
		log.Fatalf("env config error: %v", err)
	}

	// 4. Explicit CLI flags override everything
	if explicit["s"] {
		cfg.Server = flagServerShort
	}
	if explicit["server"] {
		cfg.Server = flagServer
	}
	if explicit["u"] {
		cfg.User = flagUserShort
	}
	if explicit["user"] {
		cfg.User = flagUser
	}
	if explicit["uuid"] {
		cfg.UUID = flagUUID
	}
	if explicit["n"] {
		cfg.Name = flagNameShort
	}
	if explicit["name"] {
		cfg.Name = flagName
	}
	if explicit["secret"] {
		cfg.Secret = flagSecret
	}
	if explicit["caps"] {
		cfg.Caps = config.SplitCSV(flagCaps)
	}
	if explicit["readonly"] {
		cfg.ReadOnly = flagReadOnly
	}
	if explicit["shells"] {
		cfg.Shells = config.SplitCSV(flagShells)
	}
	if explicit["default-shell"] {
		cfg.DefaultShell = flagDefaultShell
	}
	if explicit["root"] {
		cfg.Root = flagRoot
	}
	if explicit["max-sessions"] {
		cfg.MaxSessions = flagMaxSessions
	}
	if explicit["max-output-kb"] {
		cfg.MaxOutputKB = flagMaxOutputKB
	}
	if explicit["ca-cert"] {
		cfg.CACert = flagCACert
	}
	if explicit["insecure"] {
		cfg.Insecure = flagInsecure
	}
	if explicit["reconnect"] {
		v := flagReconnect
		cfg.Reconnect = &v
	}

	cfg.Normalize()

	if strings.TrimSpace(cfg.Server) == "" {
		fmt.Fprintln(os.Stderr, "error: -server (or RMCP_SERVER / rmcp-agent.toml server) is required")
		fs.Usage()
		os.Exit(2)
	}

	// Detect local host environment & shells.
	hostEnv, err := env.Detect(cfg.Shells, cfg.DefaultShell)
	if err != nil {
		log.Fatalf("environment detection failed: %v", err)
	}

	if strings.TrimSpace(cfg.User) == "" {
		cfg.User = hostEnv.Username
	}
	if strings.TrimSpace(cfg.UUID) == "" {
		generated, err := client.NewUUIDv4()
		if err != nil {
			log.Fatalf("generate uuid failed: %v", err)
		}
		cfg.UUID = generated
	} else {
		if err := protocol.ValidateUUIDToken(cfg.UUID); err != nil {
			log.Fatalf("invalid -uuid: %v", err)
		}
		if len(cfg.UUID) < 16 {
			log.Printf("[agent] WARNING: custom UUID is shorter than 16 characters; use a stronger token on public servers")
		}
	}

	// Build selective dynamic capability registry.
	reg, err := caps.NewRegistry(caps.Options{
		HostEnv:        hostEnv,
		DisplayName:    cfg.Name,
		Username:       cfg.User,
		EnabledCaps:    cfg.Caps,
		ReadOnly:       cfg.ReadOnly,
		RootDir:        cfg.Root,
		MaxSessions:    cfg.MaxSessions,
		MaxOutputBytes: cfg.MaxOutputKB * 1024,
	})
	if err != nil {
		log.Fatalf("initialize capabilities failed: %v", err)
	}
	defer reg.Close()

	cli, err := client.New(client.Options{
		ServerURL:        cfg.Server,
		UUID:             cfg.UUID,
		Username:         cfg.User,
		DisplayName:      cfg.Name,
		Secret:           cfg.Secret,
		ReadOnly:         cfg.ReadOnly,
		CACertPath:       cfg.CACert,
		InsecureTLS:      cfg.Insecure,
		Reconnect:        cfg.ReconnectEnabled(),
		HandshakeTimeout: time.Duration(cfg.HandshakeTimeoutSec) * time.Second,
		PingInterval:     time.Duration(cfg.PingIntervalSec) * time.Second,
		PongTimeout:      time.Duration(cfg.PongTimeoutSec) * time.Second,
		WriteTimeout:     time.Duration(cfg.WriteTimeoutSec) * time.Second,
		HostEnv:          hostEnv,
		Registry:         reg,
		OnConnected: func(ack protocol.RegisterAckPayload, httpBase string, attempt uint64) {
			if attempt == 1 {
				printBanner(cfg, hostEnv, reg, ack, httpBase)
			} else {
				log.Printf("[agent] reconnected to %s (conn_id=%s, attempt=%d)", httpBase, ack.ConnID, attempt)
			}
		},
	})
	if err != nil {
		log.Fatalf("initialize client failed: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := cli.Run(ctx); err != nil {
		log.Fatalf("[agent] exited with error: %v", err)
	}
	log.Printf("[agent] disconnected cleanly; temporary UUID revoked.")
}

func printBanner(cfg config.Config, hostEnv *env.HostEnv, reg *caps.Registry, ack protocol.RegisterAckPayload, httpBase string) {
	shellParts := make([]string, 0, len(hostEnv.Shells))
	for _, sh := range hostEnv.Shells {
		s := sh.Name
		if sh.Default {
			s += " (default)"
		}
		shellParts = append(shellParts, s)
	}

	nameDisplay := cfg.Name
	if strings.TrimSpace(nameDisplay) == "" {
		nameDisplay = fmt.Sprintf("(none -> shown as %s)", ack.DisplayLabel)
	}

	roNote := ""
	if cfg.ReadOnly {
		roNote = " [READ-ONLY]"
	}

	fmt.Println("================================================================")
	fmt.Println("  remote-mcp agent connected" + roNote)
	fmt.Printf("  Server       : %s\n", httpBase)
	if cfg.LoadedConfigPath != "" {
		fmt.Printf("  Config       : %s\n", cfg.LoadedConfigPath)
	}
	fmt.Printf("  User         : %s\n", cfg.User)
	fmt.Printf("  Display Name : %s\n", nameDisplay)
	fmt.Printf("  Host Env     : %s/%s\n", hostEnv.OS, hostEnv.Arch)
	fmt.Printf("  Shells       : %s\n", strings.Join(shellParts, ", "))
	fmt.Printf("  Capabilities : %s (%d tools)\n", strings.Join(reg.EnabledCaps(), ", "), len(reg.ToolSpecs()))
	if cfg.Root != "" {
		fmt.Printf("  Root Sandbox : %s\n", cfg.Root)
	}
	fmt.Println("----------------------------------------------------------------")
	fmt.Println("  Auth UUID (KEEP SECRET - NOT shown on Web UI):")
	fmt.Printf("    %s\n\n", cfg.UUID)
	fmt.Println("  MCP Streamable HTTP (Header Auth - Recommended):")
	fmt.Printf("    URL   : %s/mcp\n", httpBase)
	fmt.Printf("    Header: Authorization: Bearer %s\n\n", cfg.UUID)
	fmt.Println("  MCP Streamable HTTP (Path Auth):")
	fmt.Printf("    %s/mcp/%s\n\n", httpBase, cfg.UUID)
	fmt.Println("================================================================")
	fmt.Println("Press Ctrl+C to disconnect and revoke temporary access.")
}
