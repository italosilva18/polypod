//go:build unix

package chatgptauth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/costa/polypod/internal/securestorage"
)

// Container hostnames change on recreation. E3 keeps a private random key next
// to the encrypted credential in the same backed-up volume, never in env/logs.
// Existing vaults without a key fail closed; their bytes are never overwritten.
func newAccountStorage(path string) securestorage.SecureStorage {
	if os.Getenv("POLYPOD_EXTERNAL_JOBS") != "1" {
		return securestorage.NewFileStorage(path, "")
	}
	return &e3VolumeStorage{path: path}
}

type e3VolumeStorage struct{ path string }

func (s *e3VolumeStorage) backend(create bool) (securestorage.SecureStorage, error) {
	keyPath := s.path + ".key"
	read := func() ([]byte, error) {
		f, e := os.OpenFile(keyPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil {
			return nil, e
		}
		if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("private account key permissions invalid")
		}
		key, e := io.ReadAll(io.LimitReader(f, 33))
		if e != nil || len(key) != 32 {
			return nil, fmt.Errorf("private account key invalid")
		}
		return key, nil
	}
	key, err := read()
	if os.IsNotExist(err) && create {
		if _, e := os.Lstat(s.path); e == nil {
			return nil, fmt.Errorf("account key missing; restore the credential vault and its key together")
		} else if !os.IsNotExist(e) {
			return nil, e
		}
		if err = os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
			return nil, err
		}
		raw := make([]byte, 32)
		if _, err = rand.Read(raw); err != nil {
			return nil, err
		}
		tmp, e := os.CreateTemp(filepath.Dir(s.path), ".account-key-*")
		if e != nil {
			return nil, e
		}
		defer os.Remove(tmp.Name())
		_, e = tmp.Write(raw)
		if e == nil {
			e = tmp.Sync()
		}
		closeErr := tmp.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return nil, e
		}
		// Link publishes the complete key once and never replaces another process's key.
		if e = os.Link(tmp.Name(), keyPath); e != nil && !errors.Is(e, os.ErrExist) {
			return nil, e
		}
		dir, e := os.Open(filepath.Dir(s.path))
		if e != nil {
			return nil, e
		}
		e = dir.Sync()
		dir.Close()
		if e != nil {
			return nil, e
		}
		key, err = read()
	}
	if err != nil {
		return nil, err
	}
	return securestorage.NewFileStorage(s.path, base64.RawStdEncoding.EncodeToString(key)), nil
}
func (s *e3VolumeStorage) Get(key string) (string, error) {
	b, e := s.backend(false)
	if e != nil {
		return "", e
	}
	return b.Get(key)
}
func (s *e3VolumeStorage) Set(key, value string) error {
	b, e := s.backend(true)
	if e != nil {
		return e
	}
	return b.Set(key, value)
}
func (s *e3VolumeStorage) Delete(key string) error {
	b, e := s.backend(false)
	if e != nil {
		return e
	}
	return b.Delete(key)
}
func (s *e3VolumeStorage) List() ([]string, error) {
	b, e := s.backend(false)
	if e != nil {
		return nil, e
	}
	return b.List()
}
