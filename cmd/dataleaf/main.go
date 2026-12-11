package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/SSTalha/dataleaf/connectors"
	"github.com/SSTalha/dataleaf/internal/service"
)

const (
	defaultAddr            = "127.0.0.1:8081"
	defaultShutdownSeconds = 30
)

func main() {
	tokens := service.ParseTokens(os.Getenv("DATALEAF_TOKEN"))
	if len(tokens) == 0 {
		log.Fatal("set DATALEAF_TOKEN (comma-separated to rotate) before starting the service")
	}
	addr := os.Getenv("DATALEAF_ADDR")
	if addr == "" {
		addr = defaultAddr
	}
	baseCtx, cancelReads := context.WithCancel(context.Background())
	defer cancelReads()
	handler := service.Handler(service.Config{
		Tokens:        tokens,
		MaxConcurrent: envInt("DATALEAF_MAX_CONCURRENT", service.DefaultMaxConcurrent),
		Logger:        slog.New(slog.NewJSONHandler(os.Stderr, nil)),
	}, connectors.Registry(os.Getenv("DATALEAF_ENABLE_SAP_S4HANA") == "true"))
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       time.Minute, // write deadlines are set per read
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		log.Printf("Dataleaf listening on %s", addr)
		done <- server.ListenAndServe()
	}()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	case <-ctx.Done():
		grace := time.Duration(envInt("DATALEAF_SHUTDOWN_SECONDS", defaultShutdownSeconds)) * time.Second
		shutdown, stop := context.WithTimeout(context.Background(), grace)
		defer stop()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("Service shutdown: %v", err)
		}
		cancelReads()
		_ = server.Close()
	}
}

// envInt returns a positive integer from the environment, or fallback.
func envInt(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return fallback
}
