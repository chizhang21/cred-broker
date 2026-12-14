package filestore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"cred-broker/internal/broker"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func paths(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	key := filepath.Join(root, "master")
	value := make([]byte, 32)
	rand.Read(value)
	check(t, os.WriteFile(key, value, 0600))
	return filepath.Join(root, "data"), key
}

func open(t *testing.T, dir, key string, init bool) *Store {
	t.Helper()
	s, err := Open(dir, key, init)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}

func rejectOpen(t *testing.T, dir, key string, init bool) {
	t.Helper()
	if s, err := Open(dir, key, init); err == nil {
		s.Close()
		t.Fatal("unexpectedly opened store")
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	check(t, err)
	return b
}

func TestOpenAndRestart(t *testing.T) {
	dir, key := paths(t)
	ctx := t.Context()
	rejectOpen(t, dir, key, false)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("opening created a missing directory")
	}
	s := open(t, dir, key, true)
	check(t, s.Ready(ctx))
	rejectOpen(t, dir, key, false)
	rejectOpen(t, dir, key, true)
	id := s.ID()
	if !uuid.MatchString(id) {
		t.Fatal("expected persistent store UUID")
	}
	ref := broker.ID()
	value := "private-" + rand.Text()
	check(t, s.Write(ctx, ref, value))
	for _, name := range []string{manifest, ref} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		check(t, err)
		data := read(t, path)
		if info.Mode().Perm() != 0600 || bytes.Contains(data, []byte(value)) || bytes.Contains(data, read(t, key)) {
			t.Fatal("unsafe on-disk record")
		}
	}
	if err := s.Write(ctx, ref, "other"); err == nil {
		t.Fatal("replaced an immutable record")
	}
	check(t, s.Close())
	if s.Ready(ctx) == nil || s.Destroy(ctx, ref) == nil {
		t.Fatal("closed store accepted operations")
	}
	for _, init := range []bool{true, false} {
		s = open(t, dir, key, init)
		got, err := s.Read(ctx, ref)
		check(t, err)
		if got != value || s.ID() != id {
			t.Fatal("record or identity changed on restart")
		}
		check(t, s.Close())
	}
}

func TestNeverInitializeOverExistingData(t *testing.T) {
	dir, key := paths(t)
	check(t, os.Mkdir(dir, 0700))
	rejectOpen(t, dir, key, false)
	unrelated := filepath.Join(dir, "existing")
	check(t, os.WriteFile(unrelated, []byte("unrelated"), 0600))
	rejectOpen(t, dir, key, true)
	if string(read(t, unrelated)) != "unrelated" {
		t.Fatal("changed existing directory")
	}
	check(t, os.Remove(unrelated))
	s := open(t, dir, key, true)
	check(t, s.Write(t.Context(), broker.ID(), "value"))
	check(t, s.Close())
	check(t, os.Remove(filepath.Join(dir, manifest)))
	rejectOpen(t, dir, key, true)
}

func TestMasterKeyAndMount(t *testing.T) {
	dir, key := paths(t)
	original := read(t, key)
	for _, n := range []int{0, 16, 31, 33, 64} {
		check(t, os.WriteFile(key, bytes.Repeat([]byte("X"), n), 0600))
		rejectOpen(t, dir, key, true)
	}
	check(t, os.WriteFile(key, original, 0600))
	// A Kubernetes Secret mount uses a symlink to a versioned directory.
	projected := key + ".link"
	check(t, os.Symlink(key, projected))
	s := open(t, dir, projected, true)
	ctx := t.Context()
	ref := broker.ID()
	check(t, s.Write(ctx, ref, "keep"))
	check(t, os.WriteFile(key, bytes.Repeat([]byte{1}, 32), 0600))
	if s.Ready(ctx) == nil || s.Write(ctx, broker.ID(), "other") == nil || s.Destroy(ctx, ref) == nil {
		t.Fatal("continued operating with a replaced key")
	}
	if got, err := s.Read(ctx, ref); err == nil || got != "" {
		t.Fatal("read with a replaced key")
	}
	check(t, s.Close())
	rejectOpen(t, dir, key, false)
	rejectOpen(t, dir, key, true)
	inside := filepath.Join(dir, "key")
	check(t, os.WriteFile(inside, original, 0600))
	rejectOpen(t, dir, inside, false)
	check(t, os.Remove(inside))
	check(t, os.WriteFile(key, original, 0600))
	s = open(t, dir, key, false)
	if got, err := s.Read(ctx, ref); got != "keep" || err != nil {
		t.Fatal("wrong key damaged stored data")
	}
	check(t, os.Rename(dir, dir+".saved"))
	check(t, os.Mkdir(dir, 0700))
	if s.Ready(ctx) == nil || s.Destroy(ctx, ref) == nil {
		t.Fatal("store ignored replacement of the mounted directory")
	}
}

func TestAuthenticatedRecords(t *testing.T) {
	dir, key := paths(t)
	s := open(t, dir, key, true)
	ctx := t.Context()
	ref, other := broker.ID(), broker.ID()
	value := "test-" + rand.Text()
	check(t, s.Write(ctx, ref, value))
	check(t, s.Write(ctx, other, value))
	path := filepath.Join(dir, ref)
	raw := read(t, path)
	badTag := bytes.Clone(raw)
	badTag[len(badTag)-1] ^= 1
	badVersion := bytes.Clone(raw)
	badVersion[0]++
	secondDir := dir + "-second"
	otherStore := open(t, secondDir, key, true)
	check(t, otherStore.Write(ctx, ref, value))
	for _, bad := range [][]byte{
		nil, raw[:10], badTag, badVersion, make([]byte, 5000),
		read(t, filepath.Join(dir, other)), read(t, filepath.Join(secondDir, ref)),
	} {
		check(t, os.WriteFile(path, bad, 0600))
		if got, err := s.Read(ctx, ref); err == nil || got != "" || strings.Contains(err.Error(), value) {
			t.Fatal("accepted or leaked a corrupted or substituted record")
		}
		if err := s.Destroy(ctx, ref); err == nil || errors.Is(err, broker.ErrAbsent) {
			t.Fatal("treated damaged ciphertext as deleted")
		}
	}
	check(t, os.WriteFile(path, raw, 0600))
	check(t, os.WriteFile(filepath.Join(dir, manifest), read(t, filepath.Join(secondDir, manifest)), 0600))
	if s.Ready(ctx) == nil || s.Destroy(ctx, ref) == nil {
		t.Fatal("accepted a live change of store ID")
	}
	check(t, s.Close())
	check(t, os.WriteFile(filepath.Join(dir, manifest), badVersion, 0600))
	rejectOpen(t, dir, key, true)
}

func TestCrashRecoveryAndDestroy(t *testing.T) {
	dir, key := paths(t)
	s := open(t, dir, key, true)
	ref := broker.ID()
	ctx := t.Context()
	if !errors.Is(s.Destroy(ctx, ref), broker.ErrAbsent) {
		t.Fatal("must distinguish a missing file from a confirmed destruction")
	}
	check(t, s.Write(ctx, ref, "test-value"))
	check(t, s.Close())
	// Crash after linking the new object but before unlinking the staging name.
	stage := filepath.Join(dir, pending)
	path := filepath.Join(dir, ref)
	check(t, os.Link(path, stage))
	_, wrong := paths(t)
	rejectOpen(t, dir, wrong, true)
	if !bytes.Equal(read(t, stage), read(t, path)) {
		t.Fatal("invalid opener changed staging data")
	}
	s = open(t, dir, key, false)
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatal("staging link left behind")
	}
	if got, err := s.Read(ctx, ref); got != "test-value" || err != nil {
		t.Fatal("lost published record")
	}
	check(t, s.Destroy(ctx, ref))
	check(t, s.Close())
	// The file change succeeded but the metadata transaction rolled back.
	s = open(t, dir, key, false)
	check(t, s.Destroy(ctx, ref))
	if got, err := s.Read(ctx, ref); got != "" || !errors.Is(err, broker.ErrAbsent) {
		t.Fatal("destroyed record remained readable")
	}
	if s.Write(ctx, ref, "revive") == nil {
		t.Fatal("revived a destroyed reference")
	}
	marker := read(t, path)
	marker[len(marker)-1] ^= 1
	check(t, os.WriteFile(path, marker, 0600))
	if err := s.Destroy(ctx, ref); err == nil || errors.Is(err, broker.ErrAbsent) {
		t.Fatal("accepted forged destruction marker")
	}
}

func TestConcurrentPublish(t *testing.T) {
	dir, key := paths(t)
	s := open(t, dir, key, true)
	ctx := t.Context()
	ref := broker.ID()
	var wg sync.WaitGroup
	won := make(chan string, 12)
	for range cap(won) {
		wg.Go(func() {
			value := rand.Text()
			if s.Write(ctx, ref, value) == nil {
				won <- value
			}
		})
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatalf("expected one publisher, got %d", len(won))
	}
	if got, err := s.Read(ctx, ref); err != nil || got != <-won {
		t.Fatal("winning ciphertext was replaced")
	}
}

func TestInputBoundary(t *testing.T) {
	dir, key := paths(t)
	s := open(t, dir, key, true)
	ctx := t.Context()
	ref := broker.ID()
	for _, name := range []string{"", "../master", key, manifest, pending, "./" + ref, ref + "/.."} {
		if s.Write(ctx, name, "value") == nil || s.Destroy(ctx, name) == nil {
			t.Fatal("accepted invalid ref")
		}
		if v, err := s.Read(ctx, name); v != "" || err == nil {
			t.Fatal("read through invalid ref")
		}
	}
	for _, value := range []string{"", "bad\n", strings.Repeat("A", 4097)} {
		if s.Write(ctx, ref, value) == nil {
			t.Fatal("accepted invalid Tool Key")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(s.Write(canceled, ref, "value"), context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	check(t, s.Write(ctx, ref, strings.Repeat("A", 4096)))
	alias := broker.ID()
	check(t, os.Symlink(ref, filepath.Join(dir, alias)))
	if _, err := s.Read(ctx, alias); err == nil || s.Destroy(ctx, alias) == nil || s.Write(ctx, alias, "value") == nil {
		t.Fatal("accepted symbolic link")
	}
	if got, err := s.Read(ctx, ref); len(got) != 4096 || err != nil {
		t.Fatal("boundary value not preserved")
	}
}
