// Command gateflow runs the GateFlow gateway process.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/akshat3021/GateFlow/internal/config"
	"github.com/akshat3021/GateFlow/internal/gateway"
	"github.com/akshat3021/GateFlow/internal/server"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gateflow:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("gateflow", flag.ExitOnError)
	path := fs.String("config", "", "path to the JSON configuration file (required)")
	_ = fs.Parse(args) // ExitOnError: bad flags and -h exit here.
	if *path == "" || fs.NArg() != 0 {
		fs.Usage()
		return errors.New("exactly one -config <file> argument is required")
	}

	// Validate before binding anything: an invalid config never opens a port.
	cfg, err := config.Load(*path)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	log.Info("starting", "config", *path, "upstreams", len(cfg.Upstreams), "routes", len(cfg.Routes))

	gw, err := gateway.New(cfg, log)
	if err != nil {
		return fmt.Errorf("build gateway: %w", err)
	}
	defer gw.Close() // cancels and joins probes, then releases idle connections

	ln, err := net.Listen("tcp", cfg.Server.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	gw.StartHealthChecks(ctx)
	return server.New(cfg.Server, gw, log).Serve(ctx, ln)
}
