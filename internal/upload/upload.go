package upload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var ErrNotFound = errors.New("object not found")

type Object struct {
	Data []byte
	ETag string
}
type Condition struct {
	Match  string
	Absent bool
}

// Store must enforce conditions atomically; unsupported conditional writes must fail.
type Store interface {
	Get(context.Context, string, int64) (Object, error)
	Put(context.Context, string, string, string, Condition) error
}

type Options struct{ Root, Prefix string }
type Result struct {
	Uploaded, Reused int
	Revision         int64
}

func ValidatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > 512 || !regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`).MatchString(prefix) {
		return errors.New("prefix must contain safe nonempty path components without a trailing slash")
	}
	return nil
}

// Publish uploads a complete immutable snapshot before switching its current pointer.
func Publish(ctx context.Context, store Store, opts Options) (Result, error) {
	var result Result
	if store == nil {
		return result, errors.New("store is required")
	}
	if err := ValidatePrefix(opts.Prefix); err != nil {
		return result, err
	}
	c, err := capture(opts.Root)
	if err != nil {
		return result, err
	}
	defer c.close()
	result.Revision = c.pointer.Revision
	key := func(path string) string {
		if opts.Prefix == "" {
			return path
		}
		return opts.Prefix + "/" + path
	}
	previous, err := store.Get(ctx, key("current.json"), MetadataLimit)
	condition := Condition{Absent: true}
	if err == nil {
		p, parseErr := parsePointer(previous.Data)
		if parseErr != nil {
			return result, errors.New("remote pointer invalid; operator recovery required")
		}
		if p.Revision > c.pointer.Revision || (p.Revision == c.pointer.Revision && p != c.pointer) {
			return result, errors.New("remote revision would roll back or fork")
		}
		if c.pointer.Revision == p.Revision+1 && c.parent != p.Snapshot {
			return result, errors.New("remote snapshot differs from immediate parent")
		}
		if previous.ETag == "" {
			return result, errors.New("remote pointer has no ETag")
		}
		condition = Condition{Match: previous.ETag}
	} else if !errors.Is(err, ErrNotFound) {
		return result, err
	}
	for _, a := range c.artifacts {
		remote, err := store.Get(ctx, key(a.key), a.size)
		local, readErr := os.ReadFile(a.file)
		if readErr != nil {
			return result, readErr
		}
		if err == nil {
			if !bytes.Equal(remote.Data, local) {
				return result, integrityError(a.key)
			}
			result.Reused++
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return result, err
		}
		if err := store.Put(ctx, key(a.key), a.file, "public, max-age=31536000, immutable", Condition{Absent: true}); err != nil {
			return result, fmt.Errorf("immutable upload failed: %w", err)
		}
		result.Uploaded++
	}
	if bytes.Equal(previous.Data, c.pointerBytes) {
		return result, nil
	}
	pointerFile := c.directory + string(os.PathSeparator) + "current.json"
	if err := os.WriteFile(pointerFile, c.pointerBytes, 0600); err != nil {
		return result, err
	}
	// A competing publisher must never replace a newer pointer with an older one.
	if err := store.Put(ctx, key("current.json"), pointerFile, "no-store", condition); err != nil {
		return result, fmt.Errorf("pointer activation failed (retry only after checking remote revision): %w", err)
	}
	result.Uploaded++
	return result, nil
}

func validBucket(s string) bool {
	return len(s) >= 3 && len(s) <= 63 && regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`).MatchString(s) && !strings.Contains(s, "..")
}
