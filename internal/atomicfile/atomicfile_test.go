package atomicfile

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func assertNoTemps(t *testing.T, path string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*"))
	if err != nil {
		t.Fatalf("glob temporary files: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("temporary files should be gone, found %v", matches)
	}
}

func TestWriteSuccessRemovesTemp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.txt")
	if err := Write(path, []byte("test content")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "test content" {
		t.Errorf("content = %q, err %v; want the written data", b, err)
	}
	assertNoTemps(t, path)
}

func TestWriteConcurrentWritersLeaveOneWholePayload(t *testing.T) {
	const writers = 32

	path := filepath.Join(t.TempDir(), "snapshot.json")
	payloads := make([][]byte, writers)
	expected := make(map[string]struct{}, writers)
	for i := range payloads {
		prefix := fmt.Appendf(nil, "writer-%02d:", i)
		payloads[i] = append(prefix, bytes.Repeat([]byte{byte('a' + i%26)}, 128<<10)...)
		expected[string(payloads[i])] = struct{}{}
	}

	start := make(chan struct{})
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for _, payload := range payloads {
		wg.Go(func() {
			<-start
			errs <- Write(path, payload)
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Write: %v", err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if _, ok := expected[string(got)]; !ok {
		t.Errorf("final file is not one complete writer payload (size %d)", len(got))
	}
	assertNoTemps(t, path)
}

// Every file is private to the user, a replaced one included: the state dir
// holds the Spotify login, and a target that was readable by all must not
// stay so.
func TestWriteMakesTheFilePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"first", "second"} {
		if err := Write(path, []byte(data)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("after %q: %v %v, want mode 0600", data, fi, err)
		}
	}
}

// A write that fails says so, leaves what was there untouched and removes its
// temporary file: with no directory to write in, and with a target the rename
// cannot replace (a directory that is not empty).
func TestWriteFailureLeavesTheTargetAndNoTemp(t *testing.T) {
	dir := t.TempDir()
	if err := Write(filepath.Join(dir, "missing", "x.json"), []byte("data")); err == nil {
		t.Error("Write into a missing directory reported no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); err == nil {
		t.Error("Write created the missing directory")
	}

	target := filepath.Join(dir, "taken")
	kept := filepath.Join(target, "kept.txt")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(target, []byte("data")); err == nil {
		t.Error("Write over a directory reported no error")
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "kept" {
		t.Errorf("the target was touched: %q, %v", b, err)
	}
	assertNoTemps(t, target)
}
