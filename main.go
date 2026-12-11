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
	addr := os.Getenv("DATALEAF_ADDR")
	if addr == "" {
		addr = defaultAddr
	}
	noAuth := len(tokens) == 0
	if noAuth {
		if !loopback(addr) {
			log.Fatal("set DATALEAF_TOKEN (comma-separated to rotate): running without one is only allowed on a loopback address")
		}
		log.Print("DATALEAF_TOKEN is not set: accepting requests without authentication on a loopback address")
	}
	baseCtx, cancelReads := context.WithCancel(context.Background())
	defer cancelReads()
	handler := service.Handler(service.Config{
		Tokens:        tokens,
		NoAuth:        noAuth,
		MaxConcurrent: envInt("DATALEAF_MAX_CONCURRENT", service.DefaultMaxConcurrent),
		Logger:        slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel()})),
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

// loopback reports whether addr only accepts connections from this machine.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// logLevel is Info, or Debug when DATALEAF_LOG_LEVEL=debug. Debug logs the underlying source error that clients
// never see, and may name hosts or users, so keep it for troubleshooting.
func logLevel() slog.Level {
	if os.Getenv("DATALEAF_LOG_LEVEL") == "debug" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}
