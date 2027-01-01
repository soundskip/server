package upload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type AWS struct {
	Binary, Bucket, Endpoint, Region string
	Timeout                          time.Duration
}

func (a AWS) Validate() error {
	if !validBucket(a.Bucket) {
		return errors.New("invalid bucket name")
	}
	if a.Endpoint != "" {
		u, err := url.Parse(a.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("endpoint must be a trusted HTTPS origin or loopback HTTP origin")
		}
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))) {
			return errors.New("endpoint must use HTTPS except loopback")
		}
	}
	if a.Timeout < 0 {
		return errors.New("timeout must be positive")
	}
	return nil
}

type cappedBuffer struct {
	data  []byte
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if left := b.limit - len(b.data); left > 0 {
		if len(p) > left {
			p = p[:left]
		}
		b.data = append(b.data, p...)
	}
	return n, nil
}

func (a AWS) run(ctx context.Context, args ...string) ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	timeout := a.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	binary := a.Binary
	if binary == "" {
		binary = "aws"
	}
	globals := []string{"--no-cli-pager", "--output", "json"}
	if a.Endpoint != "" {
		globals = append(globals, "--endpoint-url", a.Endpoint)
	}
	if a.Region != "" {
		globals = append(globals, "--region", a.Region)
	}
	globals = append(globals, "s3api")
	globals = append(globals, args...)
	cmd := exec.CommandContext(ctx, binary, globals...)
	// Credential helpers may retain output pipes after the CLI is killed.
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "AWS_PAGER=", "AWS_CLI_AUTO_PROMPT=off", "AWS_MAX_ATTEMPTS=1")
	out := &cappedBuffer{limit: 64 << 10}
	stderr := &cappedBuffer{limit: 64 << 10}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("S3 command timed out or was canceled")
		}
		// CLI diagnostics can include credentials or private endpoint details.
		message := string(stderr.data)
		if strings.Contains(message, "(NoSuchKey)") || strings.Contains(message, "(404)") || strings.Contains(message, "(NotFound)") {
			return nil, ErrNotFound
		}
		return nil, errors.New("S3 command failed; check credentials, conditional-write support and endpoint configuration")
	}
	return out.data, nil
}

func (a AWS) Get(ctx context.Context, key string, limit int64) (Object, error) {
	var object Object
	f, err := os.CreateTemp("", "soundskip-s3-")
	if err != nil {
		return object, err
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	out, err := a.run(ctx, "get-object", "--bucket", a.Bucket, "--key", key, "--range", "bytes=0-"+strconv.FormatInt(limit, 10), name)
	if err != nil {
		return object, err
	}
	var metadata struct {
		ETag string `json:"ETag"`
	}
	if err := json.Unmarshal(out, &metadata); err != nil {
		return object, errors.New("invalid S3 command response")
	}
	file, err := os.Open(name)
	if err != nil {
		return object, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return object, err
	}
	if len(b) == 0 || int64(len(b)) > limit {
		return object, errors.New("remote object exceeds expected bounds")
	}
	return Object{Data: b, ETag: metadata.ETag}, nil
}

func (a AWS) Put(ctx context.Context, key, file, cacheControl string, condition Condition) error {
	if condition.Absent == (condition.Match != "") {
		return errors.New("exactly one write condition is required")
	}
	args := []string{"put-object", "--bucket", a.Bucket, "--key", key, "--body", file, "--content-type", "application/json", "--cache-control", cacheControl}
	if condition.Absent {
		args = append(args, "--if-none-match", "*")
	} else {
		args = append(args, "--if-match", condition.Match)
	}
	_, err := a.run(ctx, args...)
	return err
}
