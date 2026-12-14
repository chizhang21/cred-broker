// Package filestore keeps encrypted Tool Keys on one private local filesystem.
// The single writer requires directory flock, hard links, rename and fsync.
package filestore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"cred-broker/internal/broker"
)

const (
	manifest = "manifest"
	pending  = ".pending"
	version  = 1
)

var (
	uuid        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	unavailable = errors.New("local secret store unavailable")
)

type Store struct {
	mu          sync.Mutex
	root        *os.Root
	dir         *os.File
	keyFile, id string
}

var _ broker.SecretStore = (*Store)(nil)

// Open never generates a master key. Initialization may create a new store
// only in an empty directory. The caller must pin ID to its metadata store.
func Open(dir, keyFile string, initialize bool) (*Store, error) {
	if dir == "" || keyFile == "" {
		return nil, errors.New("local storage requires a directory and a master key file")
	}
	dir, err := filepath.Abs(dir)
	keyFile, keyErr := filepath.Abs(keyFile)
	if err != nil || keyErr != nil {
		return nil, unavailable
	}
	if initialize {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, unavailable
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, unavailable
	}
	df, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, unavailable
	}
	s := &Store{root: root, dir: df, keyFile: keyFile}
	if err := syscall.Flock(int(df.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		s.Close()
		return nil, errors.New("cannot exclusively lock local secret store")
	}
	if err := s.open(initialize); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) open(initialize bool) error {
	key, err := s.master()
	if err != nil {
		return err
	}
	defer clear(key)
	identity, err := s.load(key, manifest)
	if errors.Is(err, broker.ErrAbsent) && initialize {
		if _, err := s.dir.Readdirnames(1); err != io.EOF {
			return errors.New("cannot initialize a nonempty local secret store")
		}
		s.id = broker.ID()
		if err := s.publish(key, manifest, []byte(s.id), false); err != nil {
			return err
		}
		parent, err := os.Open(filepath.Dir(s.root.Name()))
		if err != nil {
			return unavailable
		}
		defer parent.Close()
		return parent.Sync()
	}
	if err != nil || !uuid.Match(identity) {
		return errors.New("missing or invalid local secret store identity or master key")
	}
	s.id = string(identity)
	// A crash may leave a partial staging file, or a second hard link to
	// an already published object. Only remove it after authenticating the store.
	if err := s.root.Remove(pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return unavailable
	}
	return s.dir.Sync()
}

func (s *Store) ID() string { return s.id }

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.root == nil {
		return nil
	}
	err := errors.Join(s.root.Close(), s.dir.Close())
	s.root = nil
	return err
}

// Re-read the separately mounted key and verify the directory on every
// operation. A replaced key or mount may not silently create a second store.
func (s *Store) master() ([]byte, error) {
	if s.root == nil {
		return nil, unavailable
	}
	current, err := os.Lstat(s.root.Name())
	locked, statErr := s.dir.Stat()
	if err != nil || statErr != nil || !os.SameFile(current, locked) {
		return nil, unavailable
	}
	dir, err := filepath.EvalSymlinks(s.root.Name())
	path, keyErr := filepath.EvalSymlinks(s.keyFile)
	rel, relErr := filepath.Rel(dir, path)
	if err != nil || keyErr != nil || relErr != nil || filepath.IsLocal(rel) {
		return nil, errors.New("master key must be outside the local secret store")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, unavailable
	}
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("master key must contain exactly 32 raw bytes")
	}
	return key, nil
}

func (s *Store) authenticate(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, err := s.master()
	if err != nil {
		return nil, err
	}
	identity, err := s.load(key, manifest)
	if err != nil || string(identity) != s.id {
		clear(key)
		return nil, unavailable
	}
	return key, nil
}

func (s *Store) Ready(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, err := s.authenticate(ctx)
	clear(key)
	return err
}

func (s *Store) Write(ctx context.Context, ref, value string) error {
	if !uuid.MatchString(ref) || !broker.ValidToken(value) {
		return unavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, err := s.authenticate(ctx)
	if err != nil {
		return err
	}
	defer clear(key)
	return s.publish(key, ref, []byte(value), false)
}

func (s *Store) Read(ctx context.Context, ref string) (string, error) {
	if !uuid.MatchString(ref) {
		return "", unavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, err := s.authenticate(ctx)
	if err != nil {
		return "", err
	}
	defer clear(key)
	data, err := s.load(key, ref)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", broker.ErrAbsent
	}
	return string(data), nil
}

// Destroy atomically replaces an authenticated object with an authenticated
// empty record. Retrying after a database rollback can distinguish this from
// a missing file, and even a delayed write cannot reuse a destroyed ref.
func (s *Store) Destroy(ctx context.Context, ref string) error {
	if !uuid.MatchString(ref) {
		return unavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, err := s.authenticate(ctx)
	if err != nil {
		return err
	}
	defer clear(key)
	data, err := s.load(key, ref)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return s.dir.Sync()
	}
	clear(data)
	return s.publish(key, ref, nil, true)
}

// The manifest has its own key. Each object key is bound to both the store
// UUID and immutable ref, so renaming ciphertext never changes its ownership.
func (s *Store) aead(key []byte, name string) (cipher.AEAD, error) {
	scope := "cred-broker/filestore/v1/"
	if name != manifest {
		scope += s.id + "/"
	}
	derived, err := hkdf.Key(sha256.New, key, nil, scope+name, 32)
	if err != nil {
		return nil, err
	}
	defer clear(derived)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Store) load(key []byte, name string) ([]byte, error) {
	info, err := s.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, broker.ErrAbsent
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, unavailable
	}
	f, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, unavailable
	}
	a, err := s.aead(key, name)
	if err != nil {
		return nil, unavailable
	}
	limit := 1 + a.Overhead() + 4096
	data, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil || len(data) < 1+a.Overhead() || len(data) > limit || data[0] != version {
		return nil, unavailable
	}
	value, err := a.Open(nil, nil, data[1:], data[:1])
	if err != nil {
		return nil, unavailable
	}
	return value, nil
}

// All publications use one exclusive staging slot on the same filesystem.
// A new ref must never replace an existing object or a destruction marker.
func (s *Store) publish(key []byte, name string, value []byte, replace bool) error {
	a, err := s.aead(key, name)
	if err != nil {
		return unavailable
	}
	data := a.Seal([]byte{version}, nil, value, []byte{version})
	f, err := s.root.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return unavailable
	}
	defer s.root.Remove(pending)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return unavailable
	}
	if replace {
		err = s.root.Rename(pending, name)
	} else if err = s.root.Link(pending, name); err == nil {
		err = s.root.Remove(pending)
	}
	if err != nil || s.dir.Sync() != nil {
		return unavailable
	}
	return nil
}
