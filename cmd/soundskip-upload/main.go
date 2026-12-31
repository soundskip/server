package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"soundskip/server/internal/upload"
)

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("soundskip-upload", flag.ContinueOnError)
	flags.SetOutput(errOut)
	root := flags.String("dir", "", "completed distribution root containing current.json")
	bucket := flags.String("bucket", "", "S3-compatible bucket")
	prefix := flags.String("prefix", "", "optional object key prefix without leading or trailing slash")
	endpoint := flags.String("endpoint-url", "", "trusted S3-compatible HTTPS endpoint (loopback HTTP allowed)")
	region := flags.String("region", "", "AWS CLI region (R2: auto)")
	aws := flags.String("aws", "aws", "AWS CLI v2 executable")
	timeout := flags.Duration("timeout", 60*time.Second, "timeout per S3 command")
	confirm := flags.Bool("confirm-upload", false, "allow network writes to the configured bucket")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *root == "" || *bucket == "" || *timeout <= 0 {
		return fmt.Errorf("require -dir, -bucket, positive -timeout and no positional arguments")
	}
	if !*confirm {
		return fmt.Errorf("upload disabled: review the target and pass -confirm-upload")
	}
	store := upload.AWS{Binary: *aws, Bucket: *bucket, Endpoint: *endpoint, Region: *region, Timeout: *timeout}
	if err := store.Validate(); err != nil {
		return err
	}
	result, err := upload.Publish(ctx, store, upload.Options{Root: *root, Prefix: *prefix})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "revision %d: uploaded %d objects, reused %d immutable objects\n", result.Revision, result.Uploaded, result.Reused)
	return err
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
