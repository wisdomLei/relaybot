package scriptplugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// storage is a small JSON key/value store for one script plugin. It lives in
// the plugin's data directory, enforces a byte quota and writes atomically.
type storage struct {
	path  string
	quota int64

	mu     sync.Mutex
	loaded bool
	values map[string]json.RawMessage
}

func newStorage(dir string, quota int64) (*storage, error) {
	if quota <= 0 {
		quota = defaultStorageQuota
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("script storage: create directory: %w", err)
	}
	return &storage{
		path:   filepath.Join(dir, "storage.json"),
		quota:  quota,
		values: make(map[string]json.RawMessage),
	}, nil
}

func (s *storage) load() error {
	if s.loaded {
		return nil
	}
	s.loaded = true
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("script storage: read: %w", err)
	}
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, &s.values); err != nil {
		return fmt.Errorf("script storage: decode: %w", err)
	}
	if s.values == nil {
		s.values = make(map[string]json.RawMessage)
	}
	return nil
}

func (s *storage) get(key string) (json.RawMessage, bool, error) {
	if err := validStorageKey(key); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, false, err
	}
	value, ok := s.values[key]
	if !ok {
		return nil, false, nil
	}
	return append(json.RawMessage(nil), value...), true, nil
}

func (s *storage) set(key string, value json.RawMessage) error {
	if err := validStorageKey(key); err != nil {
		return err
	}
	if !json.Valid(value) {
		return invalidArgs("script storage: value is not valid JSON")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	previous, had := s.values[key]
	s.values[key] = append(json.RawMessage(nil), value...)
	encoded, err := json.Marshal(s.values)
	if err != nil {
		if had {
			s.values[key] = previous
		} else {
			delete(s.values, key)
		}
		return err
	}
	if int64(len(encoded)) > s.quota {
		if had {
			s.values[key] = previous
		} else {
			delete(s.values, key)
		}
		return withCode(ScriptQuotaExceeded,
			fmt.Errorf("script storage: quota exceeded (%d > %d bytes)", len(encoded), s.quota))
	}
	return s.persist(encoded)
}

func (s *storage) delete(key string) (bool, error) {
	if err := validStorageKey(key); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return false, err
	}
	if _, ok := s.values[key]; !ok {
		return false, nil
	}
	delete(s.values, key)
	encoded, err := json.Marshal(s.values)
	if err != nil {
		return false, err
	}
	return true, s.persist(encoded)
}

func (s *storage) list() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(s.values))
	for key := range s.values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *storage) persist(encoded []byte) error {
	dir := filepath.Dir(s.path)
	temp, err := os.CreateTemp(dir, ".storage-")
	if err != nil {
		return fmt.Errorf("script storage: create temp file: %w", err)
	}
	name := temp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := temp.Write(encoded); err != nil {
		temp.Close()
		return fmt.Errorf("script storage: write: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("script storage: sync: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("script storage: close: %w", err)
	}
	if err := os.Rename(name, s.path); err != nil {
		return fmt.Errorf("script storage: replace: %w", err)
	}
	return nil
}

func validStorageKey(key string) error {
	if key == "" || len(key) > maxStorageKeyBytes {
		return invalidArgs("script storage: key must be 1..%d bytes", maxStorageKeyBytes)
	}
	return nil
}
