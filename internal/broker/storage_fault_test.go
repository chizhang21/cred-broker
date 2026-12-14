//go:build linux

package broker_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"cred-broker/internal/broker"
	"cred-broker/internal/filestore"
)

func faultDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metadata", "broker.db"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}

func requireState(t *testing.T, db *sql.DB, expected string, pending int) {
	t.Helper()
	var state string
	var count int
	check(t, db.QueryRow("SELECT status FROM credentials").Scan(&state))
	check(t, db.QueryRow("SELECT count(*) FROM secret_objects WHERE cleanup_after IS NOT NULL").Scan(&count))
	if state != expected || count != pending {
		t.Fatalf("status %q, pending %d, want %q and %d", state, count, expected, pending)
	}
}

func requireAccess(t *testing.T, s broker.Store, allowed bool) {
	t.Helper()
	for _, op := range []string{"query", ""} {
		got, err := lookup(s, t.Context(), op)
		if allowed {
			check(t, err)
			if got != "example-private-credential" {
				t.Fatal("did not retain the original version")
			}
		} else if !errors.Is(err, broker.ErrDenied) || got != "" {
			t.Fatal("expected denial with no credential")
		}
	}
}

func requireAuditFailure(t *testing.T, s broker.Store) {
	t.Helper()
	ctx := t.Context()
	if s.Ping(ctx) == nil {
		t.Error("SQLite reported ready on a full or read-only volume")
	}
	c := broker.Call{ClientURI: "spiffe://test/gateway", KeyID: "device", Backend: "single", Service: "tool", Operation: "query"}
	selection, err := s.Lookup(ctx, c)
	check(t, err)
	got, err := s.Secrets.Read(ctx, selection.Ref)
	check(t, err)
	if got != "example-private-credential" {
		t.Fatal("cannot isolate an audit failure if the active secret is unavailable")
	}
	if err := s.Record(ctx, c, selection, "allow"); err == nil {
		t.Fatal("audit insert unexpectedly succeeded")
	}
	requireAccess(t, s, false)
}

func retireOne(t *testing.T, s broker.Store, db *sql.DB, ref string) {
	t.Helper()
	// Advance only the test database's retry deadline, never the host clock.
	_, err := db.Exec("UPDATE secret_objects SET cleanup_after=0 WHERE cleanup_after IS NOT NULL")
	check(t, err)
	for _, want := range []bool{true, false} {
		more, err := s.CleanOne(t.Context())
		check(t, err)
		if more != want {
			t.Fatal("expected exactly one cleanup")
		}
	}
	if _, err := s.Secrets.Read(t.Context(), ref); !errors.Is(err, broker.ErrAbsent) {
		t.Fatal("cleaned object still readable or invalid")
	}
	if err := s.Secrets.Write(t.Context(), ref, "reused"); err == nil {
		t.Fatal("destroyed reference was reusable")
	}
}

type pauseAfterFile struct {
	broker.SecretStore
	pause func(string)
}

func (s pauseAfterFile) Write(ctx context.Context, ref, value string) error {
	if err := s.SecretStore.Write(ctx, ref, value); err != nil {
		return err
	}
	s.pause(ref)
	return nil
}

func (s pauseAfterFile) Destroy(ctx context.Context, ref string) error {
	if err := s.SecretStore.Destroy(ctx, ref); err != nil {
		return err
	}
	s.pause(ref)
	return nil
}

type checkpoint struct{ Dir, Ref string }

func TestStorageInterrupt(t *testing.T) {
	// The child creates its own fixture under the parent's temporary directory.
	// Block only after the real file backend has completed and synced its work.
	if phase := os.Getenv("CRED_BROKER_TEST_INTERRUPT"); phase != "" {
		dir, s, a := testSetup(t)
		s.Secrets = pauseAfterFile{s.Secrets, func(ref string) {
			check(t, json.NewEncoder(os.Stdout).Encode(checkpoint{dir, ref}))
			time.Sleep(time.Minute)
			t.Fatal("parent did not terminate child")
		}}
		switch phase {
		case "rotate":
			_, err := s.Put(t.Context(), a, "", "unpublished", 1)
			check(t, err)
		case "destroy":
			check(t, s.Disable(t.Context(), a, true))
			_, err := s.CleanOne(t.Context())
			check(t, err)
		}
		t.Fatal("checkpoint not reached")
	}

	for _, phase := range []string{"rotate", "destroy"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStorageInterrupt$")
			cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "CRED_BROKER_TEST_INTERRUPT="+phase)
			out, err := cmd.StdoutPipe()
			check(t, err)
			check(t, cmd.Start())
			var cp checkpoint
			if err := json.NewDecoder(out).Decode(&cp); err != nil {
				cancel()
				cmd.Wait()
				t.Fatalf("child did not reach checkpoint: %v", err)
			}
			killErr := cmd.Process.Kill()
			err = cmd.Wait()
			check(t, killErr)
			if err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatal("expected child to exit by SIGKILL")
			}

			s, fs := testDB(t, cp.Dir)
			defer s.Close()
			defer fs.Close()
			db := faultDB(t, cp.Dir)
			got, err := fs.Read(t.Context(), cp.Ref)
			if phase == "rotate" {
				check(t, err)
				if got != "unpublished" {
					t.Fatal("expected durable candidate")
				}
				var count int
				check(t, db.QueryRow("SELECT count(*) FROM events WHERE action='rotate' AND decision='committed'").Scan(&count))
				if count != 0 {
					t.Fatal("unpublished rotation audited as committed")
				}
				requireState(t, db, "active", 1)
				requireAccess(t, s, true)
				retireOne(t, s, db, cp.Ref)
				requireState(t, db, "active", 0)
				requireAccess(t, s, true)
			} else {
				if !errors.Is(err, broker.ErrAbsent) {
					t.Fatal("expected durable tombstone")
				}
				requireState(t, db, "deleting", 1)
				requireAccess(t, s, false)
				retireOne(t, s, db, cp.Ref)
				requireState(t, db, "destroyed", 0)
				requireAccess(t, s, false)
			}
		})
	}
}

func TestStorageDeleteRetry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permission checks require a non-root user")
	}
	dir, s, a := testSetup(t)
	ctx := t.Context()
	db := faultDB(t, dir)
	var ref string
	check(t, db.QueryRow("SELECT ref FROM credentials").Scan(&ref))
	other := a
	other.Actor = login(t, s, "bob")
	if err := s.Disable(ctx, other, true); !errors.Is(err, broker.ErrConflict) {
		t.Fatal("another user could schedule deletion")
	}
	requireState(t, db, "active", 0)
	requireAccess(t, s, true)

	secrets := filepath.Join(dir, "secrets")
	check(t, os.Chmod(secrets, 0500))
	defer os.Chmod(secrets, 0700)
	if err := os.WriteFile(filepath.Join(secrets, "probe"), nil, 0600); !errors.Is(err, syscall.EACCES) {
		t.Fatal("test fixture did not enforce EACCES")
	}
	// The failed rotation staged a ref in SQLite but never published a file.
	if _, err := s.Put(ctx, a, "", "candidate", 1); err == nil {
		t.Fatal("rotation succeeded without write access")
	}
	requireState(t, db, "active", 1)
	requireAccess(t, s, true)
	_, err := db.Exec("UPDATE secret_objects SET cleanup_after=0 WHERE NOT published")
	check(t, err)
	if more, err := s.CleanOne(ctx); !more || err != nil {
		t.Fatal("unpublished missing object could not be retired")
	}
	requireState(t, db, "active", 0)

	check(t, s.Disable(ctx, a, true))
	if more, err := s.CleanOne(ctx); !more || err == nil {
		t.Fatal("deletion falsely confirmed without directory write access")
	}
	requireState(t, db, "deleting", 1)
	requireAccess(t, s, false)
	if more, err := s.CleanOne(ctx); more || err != nil {
		t.Fatal("failed delete did not back off")
	}
	value, err := s.Secrets.Read(ctx, ref)
	check(t, err)
	if value != "example-private-credential" {
		t.Fatal("failed delete damaged ciphertext")
	}
	check(t, os.Chmod(secrets, 0700))
	// A missing published object is not proof of successful destruction.
	path := filepath.Join(secrets, ref)
	check(t, os.Rename(path, path+".saved"))
	_, err = db.Exec("UPDATE secret_objects SET cleanup_after=0 WHERE published")
	check(t, err)
	if more, err := s.CleanOne(ctx); !more || !errors.Is(err, broker.ErrAbsent) {
		t.Fatal("lost published ciphertext was reported destroyed")
	}
	requireState(t, db, "deleting", 1)
	requireAccess(t, s, false)
	check(t, os.Rename(path+".saved", path))
	retireOne(t, s, db, ref)
	requireState(t, db, "destroyed", 0)
	requireAccess(t, s, false)
}

func TestStorageFull(t *testing.T) {
	if os.Getenv("CRED_BROKER_TEST_MOUNTS") != "1" {
		t.Skip("requires isolated mounts from bash hack/faults.sh")
	}
	t.Setenv("TMPDIR", "/fault")
	dir, s, a := testSetup(t)
	ctx := t.Context()
	db := faultDB(t, dir)
	var ref string
	check(t, db.QueryRow("SELECT ref FROM credentials").Scan(&ref))
	var stat syscall.Statfs_t
	check(t, syscall.Statfs(dir, &stat))
	const tmpfsMagic = 0x01021994
	if os.Geteuid() == 0 || stat.Type != tmpfsMagic || stat.Blocks == 0 || stat.Blocks*uint64(stat.Bsize) > 1<<20 {
		t.Fatal("refusing to fill anything except a bounded 1 MiB tmpfs as a non-root user")
	}
	filler := filepath.Join(dir, "filler")
	if err := os.WriteFile(filler, make([]byte, 2<<20), 0600); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("expected ENOSPC while filling test mount")
	}
	if err := os.WriteFile(filepath.Join(dir, "probe"), []byte{1}, 0600); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("mount still has free space")
	}
	if _, err := s.Put(ctx, a, "", "candidate", 1); err == nil {
		t.Fatal("rotation succeeded with no space for the SQLite journal")
	}
	if err := s.Secrets.Write(ctx, broker.ID(), "candidate"); err == nil {
		t.Fatal("file creation succeeded on full mount")
	}
	if err := s.Secrets.Destroy(ctx, ref); err == nil {
		t.Fatal("file destruction succeeded on full mount")
	}
	requireAuditFailure(t, s)
	check(t, os.Remove(filler))
	check(t, s.Ping(ctx))
	requireState(t, db, "active", 0)
	requireAccess(t, s, true)
	_, err := s.Put(ctx, a, "", "recovered", 1)
	check(t, err)
	got, err := lookup(s, ctx, "query")
	check(t, err)
	if got != "recovered" {
		t.Fatal("rotation after freeing space failed")
	}
}

func TestStorageReadOnly(t *testing.T) {
	if os.Getenv("CRED_BROKER_TEST_MOUNTS") != "1" {
		t.Skip("requires isolated mounts from bash hack/faults.sh")
	}
	// Docker exposes the same fresh test directory at two mount points.
	t.Setenv("TMPDIR", "/seed")
	dir, s, a := testSetup(t)
	s.Close()
	check(t, s.Secrets.(*filestore.Store).Close())
	rel, err := filepath.Rel("/seed", dir)
	check(t, err)
	if !filepath.IsLocal(rel) {
		t.Fatal("test data must be under /seed")
	}
	ro := filepath.Join("/readonly", rel)
	original, err := os.Stat(dir)
	check(t, err)
	mounted, err := os.Stat(ro)
	check(t, err)
	if !os.SameFile(original, mounted) {
		t.Fatal("wrong read-only fixture")
	}
	if err := os.WriteFile(filepath.Join(ro, "probe"), []byte{1}, 0600); !errors.Is(err, syscall.EROFS) {
		t.Fatal("expected EROFS on read-only bind mount")
	}
	// A backend may refuse to open or reject the first write. Both must fail closed.
	ctx := t.Context()
	if fs, err := filestore.Open(filepath.Join(ro, "secrets"), filepath.Join(ro, "master"), false); err == nil {
		if err := fs.Write(ctx, broker.ID(), "candidate"); err == nil {
			t.Fatal("write succeeded on read-only file store")
		}
		check(t, fs.Close())
		t.Log("read-only file store rejected write")
	} else {
		t.Log("read-only file store refused to open")
	}
	if readonly, err := broker.OpenSQLite(ctx, filepath.Join(ro, "metadata")); err == nil {
		fs, err := filestore.Open(filepath.Join(dir, "secrets"), filepath.Join(dir, "master"), false)
		check(t, err)
		readonly.Secrets = fs
		check(t, readonly.PinStorage(ctx, "file:"+fs.ID()))
		requireAuditFailure(t, readonly)
		if err = readonly.Disable(ctx, a, true); err == nil {
			t.Fatal("read-only metadata accepted deletion")
		}
		check(t, fs.Close())
		readonly.Close()
		t.Log("read-only metadata refused authorization and deletion")
	} else {
		t.Log("read-only metadata refused to open")
	}
	recovered, fs := testDB(t, dir)
	defer recovered.Close()
	defer fs.Close()
	check(t, recovered.Ping(ctx))
	requireAccess(t, recovered, true)
	check(t, recovered.Disable(ctx, a, true))
	more, err := recovered.CleanOne(ctx)
	check(t, err)
	if !more {
		t.Fatal("no deletion after writable restart")
	}
	requireState(t, faultDB(t, dir), "destroyed", 0)
}
