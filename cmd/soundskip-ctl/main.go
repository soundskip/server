package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"soundskip/server/internal/identity"
	"soundskip/server/internal/v1"
)

const maxBytes = 1 << 20

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: soundskip-ctl identity|submit|retrieve|redeem|vote|report|moderate [flags]")
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(stderr)
	if args[0] == "identity" {
		kind := f.String("kind", "guid", "podcast identifier kind: guid or feed")
		podcast := f.String("podcast", "", "exact public podcast identifier; never a private feed URL")
		guid := f.String("guid", "", "exact RSS episode GUID")
		audio := f.String("audio", "", "optional local audio for whole-file rendition digest")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return fmt.Errorf("unexpected arguments")
		}
		keys, err := identity.Derive(*kind, *podcast, *guid)
		if err != nil {
			return err
		}
		if *audio != "" {
			keys.RenditionID, err = identity.Rendition(*audio)
			if err != nil {
				return err
			}
		}
		return json.NewEncoder(stdout).Encode(keys)
	}
	base := f.String("url", "http://127.0.0.1:8081", "community origin (HTTPS except loopback)")
	document := f.String("document", "", "local v1 annotation JSON file (no audio)")
	idem := f.String("idempotency-key", "", "unique submission key; preserve for retry")
	episode := f.String("episode", "", "64 lowercase hex episode key")
	observation := f.String("observation", "", "private observation ID")
	value := f.Int("value", 0, "vote: 1 or -1")
	reason := f.String("reason", "", "report reason or moderation explanation")
	action := f.String("action", "", "moderation: hide or restore")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	origin, err := validatedOrigin(*base)
	if err != nil {
		return err
	}
	var path, method string
	var payload any
	switch args[0] {
	case "retrieve":
		if !validKey(*episode) {
			return fmt.Errorf("episode must be 64 lowercase hex characters")
		}
		path = "/v1/episodes/" + *episode + "/segments"
		method = "GET"
	case "submit":
		if *document == "" || len(*idem) < 1 || len(*idem) > 128 {
			return fmt.Errorf("-document and -idempotency-key (1-128 bytes) required")
		}
		file, err := os.Open(*document)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
		_ = file.Close()
		if err != nil {
			return err
		}
		if len(data) > maxBytes {
			return fmt.Errorf("document exceeds 1 MiB")
		}
		if _, err := v1.Validate(data); err != nil {
			return err
		}
		path = "/v1/community/observations"
		payload = struct {
			IdempotencyKey string          `json:"idempotencyKey"`
			Document       json.RawMessage `json:"document"`
		}{*idem, data}
	case "redeem":
		invite := os.Getenv("SOUNDSKIP_INVITE")
		if invite == "" {
			return fmt.Errorf("SOUNDSKIP_INVITE is required")
		}
		path = "/v1/community/credentials"
		payload = map[string]string{"invite": invite}
	case "vote":
		path = "/v1/community/votes"
		payload = map[string]any{"observationId": *observation, "value": *value}
	case "report":
		path = "/v1/community/reports"
		payload = map[string]string{"observationId": *observation, "reason": *reason}
	case "moderate":
		path = "/v1/community/moderation"
		payload = map[string]string{"observationId": *observation, "action": *action, "reason": *reason}
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	var body io.Reader
	if payload != nil {
		method = "POST"
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, origin+path, body)
	if err != nil {
		return err
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		if args[0] != "redeem" {
			credential := os.Getenv("SOUNDSKIP_CREDENTIAL")
			if credential == "" {
				return fmt.Errorf("SOUNDSKIP_CREDENTIAL is required")
			}
			req.Header.Set("Authorization", "Bearer "+credential)
		}
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("response unreadable")
	}
	if len(data) > maxBytes {
		return fmt.Errorf("response exceeds 1 MiB")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("server returned HTTP %d", response.StatusCode)
	}
	if args[0] == "retrieve" {
		key, err := v1.ValidateWire(data)
		if err != nil {
			return err
		}
		if key != *episode {
			return fmt.Errorf("response key mismatch")
		}
	} else if !json.Valid(data) {
		return fmt.Errorf("invalid JSON response")
	}
	_, err = stdout.Write(data)
	return err
}
func validKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for _, c := range key {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func validatedOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("url must be an origin without credentials, path, query or fragment")
	}
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || (u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
			return "", fmt.Errorf("HTTPS required except on loopback")
		}
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}
