package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kimata1007/codex-runner-controller/internal/mcpserver"
)

func main() {
	if err := run(); err != nil {
		slog.Error("runner-mcp stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	c := mcpserver.Config{APIURL: os.Getenv("RUNNER_API_URL")}
	for _, repo := range strings.Split(os.Getenv("MCP_ALLOWED_REPOSITORIES"), "\n") {
		if repo = strings.TrimSpace(repo); repo != "" {
			c.AllowedRepositories = append(c.AllowedRepositories, repo)
		}
	}
	handler, err := mcpserver.NewHandler(c)
	if err != nil {
		return err
	}
	addr := os.Getenv("MCP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	if err := validateListenAddress(addr); err != nil {
		return err
	}
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 150 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	slog.Info("runner-mcp listening", "address", addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Without application authentication, only a local client in the same network
// namespace may reach the MCP listener.
func validateListenAddress(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid MCP_ADDR: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("MCP_ADDR must use a loopback IP address")
	}
	return nil
}
