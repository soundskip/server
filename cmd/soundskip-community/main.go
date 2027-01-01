package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"soundskip/server/internal/community"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}
func run(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("soundskip-community", flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("addr", "127.0.0.1:8081", "HTTP listen address")
	dir := flags.String("publish-dir", "", "flat v1 publication directory (required for serving)")
	writes := flags.Bool("enable-writes", false, "enable invited private-alpha contribution API")
	admin := flags.String("admin", "", "local operation: migrate, invite, bootstrap, grant, disable, recover, reconcile")
	offline := flags.Bool("offline", false, "confirm all writers and captures are stopped for destructive reconciliation")
	id := flags.String("contributor", "", "contributor ID for grant")
	trusted := flags.Bool("trusted", false, "grant trusted corroboration eligibility")
	administrator := flags.Bool("administrator", false, "grant moderation authority")
	disabled := flags.Bool("disabled", true, "disable contributor; false restores (with -admin disable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if (*admin == "" || *admin == "reconcile") && *dir == "" {
		return fmt.Errorf("-publish-dir is required")
	}
	if *admin == "reconcile" && !*offline {
		return fmt.Errorf("-admin reconcile requires -offline; stop all writers and captures first")
	}
	if *offline && *admin != "reconcile" {
		return fmt.Errorf("-offline requires -admin reconcile")
	}
	if *admin == "reconcile" && *writes {
		return fmt.Errorf("-admin reconcile cannot enable writes")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *admin == "" && !*writes {
		p, err := community.NewPublisher(*dir)
		if err != nil {
			return err
		}
		defer p.Close()
		return serve(ctx, *addr, p)
	}
	dsn := os.Getenv("SOUNDSKIP_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("SOUNDSKIP_DATABASE_URL is required; keep credentials out of command arguments")
	}
	store, err := community.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("database connection unavailable")
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return fmt.Errorf("database migration failed: %w", err)
	}
	switch *admin {
	case "migrate":
		return nil
	case "invite":
		invite, err := store.Invite(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(map[string]string{"invite": invite})
	case "bootstrap":
		credential, err := store.Bootstrap(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(credential)
	case "grant":
		if *id == "" {
			return fmt.Errorf("-contributor is required")
		}
		return store.Grant(ctx, *id, *trusted, *administrator)
	case "disable":
		if *id == "" {
			return fmt.Errorf("-contributor is required")
		}
		return store.Disable(ctx, *id, *disabled)
	case "recover":
		return store.Recover(ctx)
	case "reconcile":
		publisher, err := community.NewPublisher(*dir)
		if err != nil {
			return err
		}
		defer publisher.Close()
		return store.Reconcile(ctx, publisher)
	case "":
	default:
		return fmt.Errorf("unknown -admin operation")
	}
	publisher, err := community.NewPublisher(*dir)
	if err != nil {
		return err
	}
	defer publisher.Close()
	if err := store.Recover(ctx); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		community.RunPublisher(workerCtx, store, publisher, func(error) { log.Print("publication attempt failed; durable retry scheduled") })
	}()
	err = serve(ctx, *addr, community.NewAPI(store, publisher))
	cancel()
	<-done
	return err
}
func serve(ctx context.Context, addr string, handler http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8 << 10}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdown)
		case <-done:
		}
	}()
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
