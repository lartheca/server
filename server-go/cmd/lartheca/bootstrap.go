package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/lartheca/server/server-go/internal/engine"
	enginev1 "github.com/lartheca/server/server-go/internal/gen/enginev1"
	"github.com/lartheca/server/server-go/internal/store"
)

func announceBootstrap(ctx context.Context, db *store.Store, socket string, log *slog.Logger) error {
	token, err := db.BootstrapToken(ctx, time.Now())
	if err != nil {
		return errors.New("cannot prepare setup token")
	}
	if token == "" {
		return nil
	}
	conn, err := engine.Dial(socket)
	if err != nil {
		return errors.New("cannot connect to engine for setup ticket")
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := enginev1.NewEngineServiceClient(conn).MakeTicket(ctx, &enginev1.MakeTicketRequest{
		Token: token, Purpose: enginev1.TicketPurpose_TICKET_PURPOSE_BOOTSTRAP,
	})
	if err != nil || resp.GetTicket() == "" {
		return errors.New("cannot issue setup ticket")
	}
	// Deliberate ADR-0014 exception: local administrator obtains the
	// single-use setup secret from container logs. Never log other tokens.
	log.Info("first administrator setup: keep this ticket private", "ticket", resp.GetTicket())
	return nil
}
