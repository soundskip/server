package upload

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if root := os.Getenv("SOUNDSKIP_FAKE_AWS_ROOT"); root != "" {
		os.Exit(fakeAWS(root, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// The fake is a local, conditional object store behind the real subprocess adapter.
func fakeAWS(root string, args []string) int {
	if os.Getenv("SOUNDSKIP_FAKE_AWS_CHILD") == "1" {
		time.Sleep(5 * time.Second)
		return 0
	}
	if os.Getenv("SOUNDSKIP_FAKE_AWS_HOLD_PIPE") == "1" {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "SOUNDSKIP_FAKE_AWS_CHILD=1")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			return 1
		}
		os.WriteFile(filepath.Join(root, "child.pid"), []byte(strconv.Itoa(child.Process.Pid)), 0600)
		time.Sleep(5 * time.Second)
		return 0
	}
	values := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if strings.HasPrefix(args[i], "--") {
			values[args[i]] = args[i+1]
		}
	}
	record, _ := os.OpenFile(filepath.Join(root, "calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if record != nil {
		json.NewEncoder(record).Encode(args)
		record.Close()
	}
	if os.Getenv("SOUNDSKIP_FAKE_AWS_FAIL") == "1" {
		fmt.Fprintln(os.Stderr, "sensitive credential must never escape")
		return 1
	}
	key := values["--key"]
	object := filepath.Join(root, "objects", filepath.FromSlash(key))
	data, err := os.ReadFile(object)
	operation := ""
	for _, arg := range args {
		if arg == "get-object" || arg == "put-object" {
			operation = arg
		}
	}
	switch operation {
	case "get-object":
		if err != nil {
			fmt.Fprintln(os.Stderr, "An error occurred (NoSuchKey)")
			return 1
		}
		end, err := strconv.ParseInt(strings.TrimPrefix(values["--range"], "bytes=0-"), 10, 64)
		if err != nil || end < 0 {
			return 1
		}
		if int64(len(data)) > end+1 {
			data = data[:end+1]
		}
		if err := os.WriteFile(args[len(args)-1], data, 0600); err != nil {
			return 1
		}
		json.NewEncoder(os.Stdout).Encode(map[string]string{"ETag": digest(data)})
		return 0
	case "put-object":
		absent := values["--if-none-match"] == "*"
		match := values["--if-match"]
		if absent == (match != "") || (absent && err == nil) || (match != "" && (err != nil || digest(data) != match)) {
			fmt.Fprintln(os.Stderr, "An error occurred (PreconditionFailed)")
			return 1
		}
		data, err = os.ReadFile(values["--body"])
		if err != nil {
			return 1
		}
		if err := os.MkdirAll(filepath.Dir(object), 0700); err != nil {
			return 1
		}
		if err := os.WriteFile(object, data, 0600); err != nil {
			return 1
		}
		json.NewEncoder(os.Stdout).Encode(map[string]string{"ETag": digest(data)})
		return 0
	}
	return 1
}

func TestAWSOfflinePublishAndDeletion(t *testing.T) {
	root := t.TempDir()
	fake := t.TempDir()
	t.Setenv("SOUNDSKIP_FAKE_AWS_ROOT", fake)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := AWS{Binary: binary, Bucket: "test-bucket", Endpoint: "http://127.0.0.1:9000", Region: "auto", Timeout: 5 * time.Second}
	p := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
	if _, err := Publish(context.Background(), a, Options{root, "public"}); err != nil {
		t.Fatal(err)
	}
	fixture(t, root, 2, p.Snapshot, map[string][]byte{}, []string{testKey})
	if _, err := Publish(context.Background(), a, Options{root, "public"}); err != nil {
		t.Fatal(err)
	}
	remote, err := a.Get(context.Background(), "public/current.json", MetadataLimit)
	if err != nil {
		t.Fatal(err)
	}
	pointer, err := parsePointer(remote.Data)
	if err != nil || pointer.Revision != 2 {
		t.Fatal(pointer, err)
	}
	changesBytes, err := a.Get(context.Background(), "public/snapshots/"+pointer.Snapshot+"/changes.json", MetadataLimit)
	if err != nil {
		t.Fatal(err)
	}
	var ch changes
	if err := strictJSON(changesBytes.Data, &ch); err != nil || len(ch.Deletes) != 1 {
		t.Fatal(ch, err)
	}
	calls, err := os.ReadFile(filepath.Join(fake, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, needed := range []string{"--if-none-match", "--if-match", "--range", "--endpoint-url", "--cache-control", "no-store"} {
		if !strings.Contains(string(calls), needed) {
			t.Fatal("missing", needed)
		}
	}
	if strings.Contains(string(calls), "delete-object") || strings.Contains(string(calls), "sync") {
		t.Fatal("unsafe bulk operation")
	}
	if _, err := a.Get(context.Background(), "public/current.json", 2); err == nil {
		t.Fatal("size cap ignored")
	}
	t.Setenv("SOUNDSKIP_FAKE_AWS_FAIL", "1")
	if _, err := a.Get(context.Background(), "public/current.json", MetadataLimit); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("stderr leak", err)
	}
}

func TestAWSConfigAndConditions(t *testing.T) {
	for _, endpoint := range []string{"http://example.com", "https://user:secret@example.com", "https://example.com/path", "https://example.com?secret=1", "file:///tmp/file"} {
		if (AWS{Bucket: "test-bucket", Endpoint: endpoint}).Validate() == nil {
			t.Fatal(endpoint)
		}
	}
	for _, endpoint := range []string{"", "https://example.com", "http://127.0.0.1:9000", "http://[::1]:9000"} {
		if err := (AWS{Bucket: "test-bucket", Endpoint: endpoint}).Validate(); err != nil {
			t.Fatal(endpoint, err)
		}
	}
	a := AWS{Bucket: "test-bucket"}
	for _, condition := range []Condition{{}, {Absent: true, Match: "etag"}} {
		if err := a.Put(context.Background(), "key", "unused", "no-store", condition); err == nil {
			t.Fatal("missing precondition")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Get(ctx, "key", 1); err == nil {
		t.Fatal("canceled call succeeded")
	}
}
