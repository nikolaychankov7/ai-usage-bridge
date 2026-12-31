// Package privatefs manages an anchored and exclusively locked per-user state directory.
package privatefs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

var (
	ErrState  = errors.New("private state unavailable")
	ErrParent = errors.New("private state parent must belong to the current user and have safe permissions")
)

type Store struct {
	root *os.Root
	lock *os.File
}

func Open(dir string) (*Store, error) {
	root, err := openStateRoot(dir)
	if err != nil {
		return nil, err
	}
	lock, err := root.OpenFile("lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		root.Close()
		return nil, ErrState
	}
	info, err := lock.Stat()
	if err != nil || !privateFile(lock, info) ||
		syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		lock.Close()
		root.Close()
		return nil, ErrState
	}
	return &Store{root: root, lock: lock}, nil
}

func openStateRoot(dir string) (*os.Root, error) {
	dir = filepath.Clean(dir)
	parentPath, name := filepath.Dir(dir), filepath.Base(dir)
	before, err := os.Lstat(parentPath)
	if err != nil || !before.IsDir() || !ownedByOperator(before) || before.Mode().Perm()&0022 != 0 {
		return nil, ErrParent
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, ErrParent
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil || !os.SameFile(before, info) || !ownedByOperator(info) ||
		info.Mode().Perm()&0022 != 0 || !directoryACLAllowed(parent, true) {
		return nil, ErrParent
	}
	mkdirErr := parent.Mkdir(name, 0700)
	if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
		return nil, ErrState
	}
	before, err = parent.Lstat(name)
	if err != nil || !before.IsDir() || !ownedByOperator(before) || before.Mode().Perm() != 0700 ||
		mkdirErr == nil && syncDirectory(parent) != nil {
		return nil, ErrState
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, ErrState
	}
	info, err = root.Stat(".")
	if err != nil || !os.SameFile(before, info) || !ownedByOperator(info) ||
		info.Mode().Perm() != 0700 || !directoryACLAllowed(root, false) {
		root.Close()
		return nil, ErrState
	}
	return root, nil
}

func ownedByOperator(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func directoryACLAllowed(root *os.Root, allowDenyDelete bool) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	return aclAllowed(dir, allowDenyDelete)
}

func (s *Store) Close() {
	s.lock.Close()
	s.root.Close()
}

func (s *Store) Remove(name string) error { return s.root.Remove(name) }

// Request creates or coalesces an empty marker without taking the store lock.
// The reader can remove it once it has recorded an attempt.
func Request(dir, name string) error {
	root, err := openStateRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return ErrState
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !privateFile(f, info) || info.Size() != 0 {
		return ErrState
	}
	return syncDirectory(root)
}

func privateFile(f *os.File, info os.FileInfo) bool {
	return ownedByOperator(info) && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && aclAllowed(f, false)
}

func (s *Store) Read(name string, limit int64) ([]byte, error) {
	f, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, ErrState
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !privateFile(f, info) {
		return nil, ErrState
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, ErrState
	}
	return raw, nil
}

// SaveAs atomically replaces the private file name with the JSON encoding of
// value, staging it in pending first. Both must be plain names in the store.
func (s *Store) SaveAs(name, pending string, value any) error {
	// A crash can leave a private staging file. Fail closed on other entries.
	switch info, err := s.root.Lstat(pending); {
	case err == nil:
		if !info.Mode().IsRegular() || !ownedByOperator(info) || info.Mode().Perm() != 0600 {
			return ErrState
		}
		if err := s.root.Remove(pending); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	f, err := s.root.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer s.root.Remove(pending)
	defer f.Close()
	if err := json.NewEncoder(f).Encode(value); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := s.root.Rename(pending, name); err != nil {
		return err
	}
	return syncDirectory(s.root)
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
