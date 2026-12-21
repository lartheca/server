// Command lartheca runs the Lartheca business core (server-go).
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
	"syscall"
	"time"

	"github.com/lartheca/server/server-go/internal/config"
	"github.com/lartheca/server/server-go/internal/engine"
	"github.com/lartheca/server/server-go/internal/httpapi"
	"github.com/lartheca/server/server-go/internal/vault"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("proc", "api")
	if len(os.Args) > 1 {
		if os.Args[1] != "library" {
			log.Error("unknown command")
			os.Exit(1)
		}
		if err := libraryCommand(log, os.Args[2:]); err != nil {
			log.Error("library command failed", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := openDatabase(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := announceBootstrap(ctx, db, cfg.EngineSocket, log); err != nil {
		return err
	}

	api := httpapi.New(engine.Prober{Socket: cfg.EngineSocket}, log)
	if err := api.EnableAccess(db); err != nil {
		return err
	}
	v, err := vault.Open(cfg.ConfigDir)
	if err != nil {
		return fmt.Errorf("open provider vault: %w", err)
	}
	api.EnableVault(v)
	api.EnableMediaRoot(cfg.MediaDir)
	api.EnableUploads(cfg.UploadsEnabled)
	if err := api.InitUploadJournal(cfg.ConfigDir); err != nil {
		return fmt.Errorf("initialize upload journal: %w", err)
	}
	// Clients reach the API through the engine's iroh gateway, on the Unix
	// socket. The TCP port serves the local health check only.
	apiLn, err := listenUnix(cfg.APISocket)
	if err != nil {
		return err
	}
	healthLn, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		_ = apiLn.Close() // also removes the socket file
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	}
	operatorLn, err := listenUnix(cfg.APISocket + ".operator")
	if err != nil {
		_ = apiLn.Close()
		_ = healthLn.Close()
		return err
	}
	servers := []*http.Server{
		{Handler: api.PublicHandler(), ReadHeaderTimeout: 10 * time.Second},
		{Handler: api.DeviceHandler(), ReadHeaderTimeout: 10 * time.Second},
		{Handler: api.OperatorHandler(), ReadHeaderTimeout: 10 * time.Second},
	}
	listeners := []net.Listener{healthLn, apiLn, operatorLn}

	errCh := make(chan error, len(servers))
	log.Info("api listening", "addr", cfg.HTTPAddr, "socket", cfg.APISocket, "version", httpapi.Version)
	for i, srv := range servers {
		go func() { errCh <- srv.Serve(listeners[i]) }()
	}

	var serveErr error
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	case <-ctx.Done():
		log.Info("shutdown requested")
	}

	// Closing the Unix listener removes the socket file.
	shutdownErrs := make(chan error, len(servers))
	for _, srv := range servers {
		go func() { shutdownErrs <- shutdown(srv, cfg.ShutdownGrace) }()
	}
	errs := []error{serveErr}
	for range servers {
		errs = append(errs, <-shutdownErrs)
	}
	return errors.Join(errs...)
}

// shutdown stops srv, giving requests in progress up to grace to finish, then
// cuts the rest: a media stream still open is not a failure.
func shutdown(srv *http.Server, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	err := srv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return srv.Close()
	}
	return err
}
