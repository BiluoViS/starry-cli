package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/allenvissong-source/starry-cli/internal/gateway"
)

func main() {
	cfg := gateway.Config{
		BackendURL: os.Getenv("STARRY_BACKEND_URL"), ExchangeSecret: os.Getenv("STARRY_MCP_EXCHANGE_SECRET"),
		PublicWebURL: os.Getenv("STARRY_PUBLIC_WEB_URL"), OAuthIssuer: os.Getenv("STARRY_MCP_OAUTH_ISSUER"),
		ResourceURL: os.Getenv("STARRY_MCP_RESOURCE_URL"), CASDirectUploadOrigin: os.Getenv("STARRY_CAS_DIRECT_UPLOAD_ORIGIN"),
	}
	for _, origin := range strings.Split(os.Getenv("STARRY_MCP_ALLOWED_ORIGINS"), ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			cfg.AllowedOrigins = append(cfg.AllowedOrigins, origin)
		}
	}
	handler, err := gateway.NewHandler(cfg)
	if err != nil {
		log.Fatal(err)
	}
	listen := os.Getenv("STARRY_MCP_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:8091"
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	mux.Handle("/.well-known/oauth-protected-resource", handler)
	mux.Handle("/.well-known/oauth-protected-resource/", handler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	server := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("starry-mcp shutdown: %v", err)
			if err := server.Close(); err != nil {
				log.Printf("starry-mcp close: %v", err)
			}
		}
	}()
	log.Printf("starry-mcp listening on %s", listen)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-shutdownDone
}
