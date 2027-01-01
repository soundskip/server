package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"soundskip/server/internal/distribution"
	"soundskip/server/internal/v1"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, v1.Validate); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, validate distribution.Validator) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: soundskip-sync {publish|mirror|serve} [flags]")
	}
	flags := flag.NewFlagSet("soundskip-sync "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)

	switch args[0] {
	case "publish":
		source := flags.String("source", "", "flat directory of resolved v1 KEY.json files (required)")
		root := flags.String("root", "", "publication directory (required)")
		sourceLockWait := flags.Duration("source-lock-wait", 30*time.Second, "maximum wait for a busy source lock, in [0, 5m]; zero fails immediately")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *source == "" || *root == "" || flags.NArg() != 0 || *sourceLockWait < 0 || *sourceLockWait > 5*time.Minute {
			return fmt.Errorf("usage: soundskip-sync publish -source DIRECTORY -root DIRECTORY [-source-lock-wait 0..5m]")
		}
		if validate == nil {
			return fmt.Errorf("document validator is required")
		}
		pointer, err := distribution.PublishContext(ctx, *source, *root, validate, *sourceLockWait)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(pointer)
	case "mirror":
		upstream := flags.String("upstream", "", "trusted distribution HTTP(S) base URL (required)")
		root := flags.String("root", "", "local mirror directory (required)")
		interval := flags.Duration("interval", 0, "repeat interval; zero runs once")
		timeout := flags.Duration("timeout", 10*time.Minute, "maximum duration of one synchronization")
		attempts := flags.Int("attempts", 3, "maximum requests per artifact, in [1, 5]")
		addr := flags.String("addr", "", "also serve HTTP at this address (requires a nonzero -interval)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *upstream == "" || *root == "" || flags.NArg() != 0 || (*interval != 0 && (*interval < time.Second || *interval > 24*time.Hour)) || *attempts < 1 || *attempts > 5 || *timeout < time.Millisecond || *timeout > time.Hour || (*addr != "" && *interval == 0) {
			return fmt.Errorf("usage: soundskip-sync mirror -upstream URL -root DIRECTORY [-interval 1s..24h] [-timeout 1ms..1h] [-attempts 1..5] [-addr ADDRESS]")
		}
		if validate == nil {
			return fmt.Errorf("document validator is required")
		}
		options := distribution.MirrorOptions{Upstream: *upstream, Root: *root, Validate: validate, Attempts: *attempts, Timeout: *timeout}
		if *addr == "" {
			return mirror(ctx, options, *interval, stdout, stderr)
		}
		listener, err := net.Listen("tcp", *addr)
		if err != nil {
			return err
		}
		return mirrorAndServe(ctx, options, *interval, listener, stdout, stderr)
	case "serve":
		root := flags.String("root", "", "publication or mirror directory (required)")
		addr := flags.String("addr", "127.0.0.1:8081", "HTTP listen address")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *root == "" || flags.NArg() != 0 {
			return fmt.Errorf("usage: soundskip-sync serve -root DIRECTORY [-addr 127.0.0.1:8081]")
		}
		listener, err := net.Listen("tcp", *addr)
		if err != nil {
			return err
		}
		return serve(ctx, *root, listener)
	default:
		return fmt.Errorf("unknown command %q; use publish, mirror, or serve", args[0])
	}
}

func mirror(ctx context.Context, options distribution.MirrorOptions, interval time.Duration, stdout, stderr io.Writer) error {
	for {
		pointer, err := distribution.MirrorOnce(ctx, options)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if interval == 0 {
				return err
			}
			fmt.Fprintf(stderr, "synchronization failed: %v\n", err)
		} else if err := json.NewEncoder(stdout).Encode(pointer); err != nil {
			return err
		}
		if interval == 0 {
			return nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func mirrorAndServe(ctx context.Context, options distribution.MirrorOptions, interval time.Duration, listener net.Listener, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mirrored := make(chan error, 1)
	go func() {
		mirrored <- mirror(ctx, options, interval, stdout, stderr)
		cancel()
	}()
	err := serve(ctx, options.Root, listener)
	cancel()
	mirrorErr := <-mirrored
	if err != nil {
		return err
	}
	return mirrorErr
}

func serve(ctx context.Context, root string, listener net.Listener) error {
	server := &http.Server{
		Handler:           distribution.NewHandler(root),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdown)
		case <-done:
		}
	}()
	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
