package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/server/internal/hub"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/mcpbridge"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/web"
)

func main() {
	log.SetFlags(log.LstdFlags)

	listen := envOrDefault("RMCP_LISTEN", ":8080")
	publicURL := strings.TrimSpace(os.Getenv("RMCP_PUBLIC_URL"))
	secret := os.Getenv("RMCP_SECRET")
	tlsCert := strings.TrimSpace(os.Getenv("RMCP_TLS_CERT"))
	tlsKey := strings.TrimSpace(os.Getenv("RMCP_TLS_KEY"))
	trustProxy := envBoolOrDefault("RMCP_TRUST_PROXY", false)
	maxClients := envIntOrDefault("RMCP_MAX_CLIENTS", 100)
	rateLimit := envIntOrDefault("RMCP_RATE_LIMIT", 20)
	callTimeout := 330 * time.Second
	showVersion := false

	flag.StringVar(&listen, "listen", listen, "HTTP listen address (env: RMCP_LISTEN)")
	flag.StringVar(&publicURL, "public-url", publicURL, "Public base URL displayed in Web UI config snippets (env: RMCP_PUBLIC_URL)")
	flag.StringVar(&secret, "secret", secret, "Optional pre-shared secret required for agent registration (env: RMCP_SECRET)")
	flag.StringVar(&tlsCert, "tls-cert", tlsCert, "Optional TLS certificate PEM path")
	flag.StringVar(&tlsKey, "tls-key", tlsKey, "Optional TLS private key PEM path")
	flag.BoolVar(&trustProxy, "trust-proxy", trustProxy, "Trust X-Forwarded-For / X-Forwarded-Proto headers from reverse proxy")
	flag.IntVar(&maxClients, "max-clients", maxClients, "Maximum concurrent online agents")
	flag.IntVar(&rateLimit, "rate-limit", rateLimit, "Max failed MCP auth attempts per IP per minute (0 disables)")
	flag.DurationVar(&callTimeout, "call-timeout", callTimeout, "Maximum server-side timeout waiting for an agent tool result")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.Parse()

	if showVersion {
		fmt.Printf("rmcp-server %s\n", hub.ServerVersion)
		return
	}

	agentHub := hub.New(hub.Options{
		Secret:      secret,
		MaxClients:  maxClients,
		CallTimeout: callTimeout,
	}, mcpbridge.BuildAgentMCPServer)

	limiter := hub.NewAuthRateLimiter(rateLimit)
	bridge := mcpbridge.New(agentHub, limiter, trustProxy)
	webUI := web.New(agentHub, publicURL, trustProxy)

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", agentHub.HandleAgentWS)
	bridge.RegisterRoutes(mux)
	webUI.RegisterRoutes(mux)

	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		log.Printf("[server] shutting down...")
		agentHub.CloseAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("[server] rmcp-server %s listening on %s (max_clients=%d, rate_limit=%d/min, trust_proxy=%v, secret_required=%v)",
		hub.ServerVersion, listen, maxClients, rateLimit, trustProxy, secret != "")

	var err error
	if tlsCert != "" || tlsKey != "" {
		if tlsCert == "" || tlsKey == "" {
			log.Fatal("both -tls-cert and -tls-key must be specified together")
		}
		err = httpSrv.ListenAndServeTLS(tlsCert, tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		log.Fatalf("[server] fatal error: %v", err)
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBoolOrDefault(key string, def bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func envIntOrDefault(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
