// Package blobstore is the host's durable media directory. Adapters stage raw
// inbound media here and the engine promotes short-lived staging entries before
// a message is persisted; plugins and adapters resolve the same IDs later.
package blobstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

var (
	// blobIDPattern matches only the IDs this package generates. It prevents a
	// caller-supplied ID from escaping the media directory.
	blobIDPattern = regexp.MustCompile(`^blob_[0-9a-f]{32}$`)
)

// Store keeps blobs as two files per entry: the bytes and a JSON metadata
// sidecar. Both live under one directory owned by the host.
type Store struct {
	dir      string
	maxBlob  int64
	maxTotal int64

	mu      sync.Mutex
	entries map[string]channel.Blob
	total   int64
	now     func() time.Time
}

// New opens (and creates when needed) a media directory. Expired entries left
// by a previous process are removed during the scan, and the remaining size is
// counted against maxTotal.
func New(dir string, maxBlob, maxTotal int64) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("blobstore: directory is empty")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("blobstore: resolve directory: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("blobstore: create directory: %w", err)
	}
	store := &Store{
		dir:      absolute,
		maxBlob:  maxBlob,
		maxTotal: maxTotal,
		entries:  make(map[string]channel.Blob),
		now:      time.Now,
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

// Dir returns the media directory. Diagnostics and backup tooling use it; it is
// not an API for constructing blob paths by hand.
func (s *Store) Dir() string { return s.dir }

func (s *Store) load() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("blobstore: read directory: %w", err)
	}
	now := s.now()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !blobIDPattern.MatchString(id) {
			continue
		}
		meta, err := s.readMeta(id)
		if err != nil || meta.Expired(now) {
			s.removeFiles(id)
			continue
		}
		info, err := os.Stat(s.dataPath(id))
		if err != nil {
			s.removeFiles(id)
			continue
		}
		meta.Size = info.Size()
		s.entries[id] = meta
		s.total += meta.Size
	}
	return nil
}

// Put writes one blob and returns its metadata. The whole write is serialized:
// media files are bounded by maxBlob, so the lock is short enough for the
// simple accounting here.
func (s *Store) Put(ctx context.Context, data []byte, meta channel.BlobMeta) (channel.Blob, error) {
	if err := ctx.Err(); err != nil {
		return channel.Blob{}, err
	}
	if len(data) == 0 {
		return channel.Blob{}, errors.New("blobstore: blob is empty")
	}
	if s.maxBlob > 0 && int64(len(data)) > s.maxBlob {
		return channel.Blob{}, fmt.Errorf("blobstore: blob exceeds %d bytes", s.maxBlob)
	}
	id, err := newID()
	if err != nil {
		return channel.Blob{}, err
	}
	blob := channel.Blob{
		ID:   id,
		Name: strings.TrimSpace(meta.Name),
		MIME: strings.TrimSpace(meta.MIME),
		Size: int64(len(data)),
	}
	if blob.MIME == "" {
		blob.MIME = "application/octet-stream"
	}
	if meta.TTL > 0 {
		blob.ExpiresAt = s.now().Add(meta.TTL)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	if s.maxTotal > 0 && s.total+blob.Size > s.maxTotal {
		return channel.Blob{}, fmt.Errorf("blobstore: storage is full")
	}
	if err := writeFile(s.dataPath(id), data); err != nil {
		return channel.Blob{}, err
	}
	if err := s.writeMeta(blob); err != nil {
		s.removeFiles(id)
		return channel.Blob{}, err
	}
	s.entries[id] = blob
	s.total += blob.Size
	return blob, nil
}

// Open returns the bytes of one blob and enforces its expiry.
func (s *Store) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := s.Stat(id); err != nil {
		return nil, err
	}
	file, err := os.Open(s.dataPath(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: blob %q", channel.ErrNotFound, id)
		}
		return nil, err
	}
	return file, nil
}

// Read returns the metadata and bytes in one call. The extension staging API
// and the host's own media reads use it.
func (s *Store) Read(ctx context.Context, id string) (channel.Blob, []byte, error) {
	if err := ctx.Err(); err != nil {
		return channel.Blob{}, nil, err
	}
	blob, err := s.Stat(id)
	if err != nil {
		return channel.Blob{}, nil, err
	}
	data, err := os.ReadFile(s.dataPath(id))
	if err != nil {
		return channel.Blob{}, nil, err
	}
	return blob, data, nil
}

// Stat returns blob metadata without opening the data file.
func (s *Store) Stat(id string) (channel.Blob, error) {
	if !blobIDPattern.MatchString(id) {
		return channel.Blob{}, fmt.Errorf("%w: blob id is invalid", channel.ErrNotFound)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	blob, ok := s.entries[id]
	if !ok {
		return channel.Blob{}, fmt.Errorf("%w: blob %q", channel.ErrNotFound, id)
	}
	if blob.Expired(s.now()) {
		delete(s.entries, id)
		s.total -= blob.Size
		s.removeFiles(id)
		return channel.Blob{}, fmt.Errorf("%w: blob %q", channel.ErrExpired, id)
	}
	return blob, nil
}

// Promote makes a staged blob permanent. It is idempotent: an already
// permanent blob is returned unchanged.
func (s *Store) Promote(ctx context.Context, id string) (channel.Blob, error) {
	if err := ctx.Err(); err != nil {
		return channel.Blob{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	blob, ok := s.entries[id]
	if !ok {
		return channel.Blob{}, fmt.Errorf("%w: blob %q", channel.ErrNotFound, id)
	}
	if blob.ExpiresAt.IsZero() {
		return blob, nil
	}
	blob.ExpiresAt = time.Time{}
	if err := s.writeMeta(blob); err != nil {
		return channel.Blob{}, err
	}
	s.entries[id] = blob
	return blob, nil
}

// Delete removes one blob and its metadata. Removing an unknown ID is not an
// error: callers use it for cleanup, not for existence checks.
func (s *Store) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !blobIDPattern.MatchString(id) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if blob, ok := s.entries[id]; ok {
		s.total -= blob.Size
		delete(s.entries, id)
	}
	s.removeFiles(id)
	return nil
}

// Sweep removes every expired blob. The host calls it periodically so staging
// entries do not wait for the next Put to be cleaned up.
func (s *Store) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
}

func (s *Store) pruneLocked() {
	now := s.now()
	for id, blob := range s.entries {
		if blob.Expired(now) {
			delete(s.entries, id)
			s.total -= blob.Size
			s.removeFiles(id)
		}
	}
}

func (s *Store) dataPath(id string) string { return filepath.Join(s.dir, id) }
func (s *Store) metaPath(id string) string { return filepath.Join(s.dir, id+".json") }
func (s *Store) removeFiles(id string) {
	_ = os.Remove(s.dataPath(id))
	_ = os.Remove(s.metaPath(id))
}

func (s *Store) readMeta(id string) (channel.Blob, error) {
	data, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return channel.Blob{}, err
	}
	var blob channel.Blob
	if err := json.Unmarshal(data, &blob); err != nil {
		return channel.Blob{}, err
	}
	return blob, nil
}

func (s *Store) writeMeta(blob channel.Blob) error {
	data, err := json.Marshal(blob)
	if err != nil {
		return err
	}
	return writeFile(s.metaPath(blob.ID), data)
}

// List returns a snapshot ordered oldest-first. It exists for maintenance and
// tests; normal reads use Stat/Open.
func (s *Store) List() []channel.Blob {
	s.mu.Lock()
	defer s.mu.Unlock()
	blobs := make([]channel.Blob, 0, len(s.entries))
	for _, blob := range s.entries {
		blobs = append(blobs, blob)
	}
	sort.Slice(blobs, func(i, j int) bool { return blobs[i].ID < blobs[j].ID })
	return blobs
}

func writeFile(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".blob-*")
	if err != nil {
		return fmt.Errorf("blobstore: create temp file: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("blobstore: write blob: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("blobstore: sync blob: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("blobstore: close blob: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("blobstore: publish blob: %w", err)
	}
	return nil
}

func newID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("blobstore: generate id: %w", err)
	}
	return "blob_" + hex.EncodeToString(raw[:]), nil
}
