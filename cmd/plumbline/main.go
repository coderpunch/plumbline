// renovate-orchestrator: self-hosted Renovate with GitHub App auth
// (github.com / ghe.com), webhook-triggered and scheduled runs, and Azure
// Container Registry auth via AKS workload identity.
//
// The binary runs in serve mode only: a webhook server with an optional
// internal full-sweep scheduler (SCHEDULE_EVERY_MINUTES) and POST
// /trigger/full and /trigger/repo/{owner}/{repo} endpoints for one-off runs.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/coderpunch/plumbline/internal/app"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/httpserver"
)

const usage = `Usage: renovate-orchestrator [serve]

Starts the webhook server. Scheduled full sweeps run in-process when
SCHEDULE_EVERY_MINUTES > 0; one-off runs can be triggered with
POST /trigger/full or POST /trigger/repo/{owner}/{repo} (require TRIGGER_TOKEN).
`

func main() {
	command := "serve"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}

	switch command {
	case "-h", "--help", "help":
		fmt.Print(usage)
	case "serve":
		cfg, err := config.Load(os.Getenv)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		a := app.New(cfg, app.Options{})
		if err := a.Init(); err != nil {
			a.Log.Error("initialization failed", "error", err.Error())
			os.Exit(1)
		}
		code := serve(a)
		a.Close()
		os.Exit(code)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n%s", command, usage)
		os.Exit(2)
	}
}

func serve(a *app.App) int {
	log := a.Log
	// The webhook body is read before HMAC verification, so bound the whole
	// request read: without ReadTimeout a slow-body client could pin
	// goroutines/FDs indefinitely. GitHub itself abandons deliveries after 10s,
	// so 60s is generous.
	srv := &http.Server{
		Handler:           httpserver.Handler(a),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(a.Cfg.Port))
	if err != nil {
		log.Error("listen failed", "error", err.Error())
		return 1
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	log.Info("webhook server listening", "port", a.Cfg.Port)

	var ticker *time.Ticker
	tickerDone := make(chan struct{})
	if a.Cfg.ScheduleEvery > 0 {
		ticker = time.NewTicker(a.Cfg.ScheduleEvery)
		go func() {
			for {
				select {
				case <-ticker.C:
					if _, err := a.EnqueueFullSweep("internal-schedule"); err != nil {
						log.Error("scheduled sweep enqueue failed", "error", err.Error())
					}
				case <-tickerDone:
					return
				}
			}
		}()
		log.Info("internal scheduler enabled", "every", a.Cfg.ScheduleEvery)
	}

	if a.Cfg.RunFullOnStartup {
		if _, err := a.EnqueueFullSweep("startup"); err != nil {
			log.Error("startup sweep enqueue failed", "error", err.Error())
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	select {
	case s := <-sig:
		// Graceful shutdown: stop accepting work and let running renovate jobs
		// finish within ShutdownGrace; after that, SIGTERM them and exit.
		// (Kubernetes terminationGracePeriodSeconds should exceed the grace value.)
		log.Info("shutting down, waiting for running jobs", "signal", s.String(), "grace", a.Cfg.ShutdownGrace)
		if ticker != nil {
			ticker.Stop()
			close(tickerDone)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		a.Stop()

		select {
		case <-a.Queue.OnIdle():
			return 0
		case <-time.After(a.Cfg.ShutdownGrace):
			log.Warn("shutdown grace elapsed, terminating running renovate processes")
			a.Shutdown()
			select {
			case <-a.Queue.OnIdle():
			case <-time.After(10 * time.Second):
			}
			return 1
		}
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "error", err.Error())
			return 1
		}
		return 0
	}
}
