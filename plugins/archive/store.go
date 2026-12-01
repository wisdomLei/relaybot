package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/sdk/plugin"

	"relaybot/internal/domain"
)

const (
	archiveLogPath = "archive.log"
	blobDir        = "blobs"
	thumbDir       = "thumbs"

	statusPending  = "pending"
	statusApproved = "approved"
	statusRejected = "rejected"
)

// Entry is one archived image. Entries are immutable except for Status, which
// is rewritten through the append-only log.
type Entry struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"`
	ChatType   string    `json:"chat_type"`
	ScopeTitle string    `json:"scope_title,omitempty"`
	Tags       []string  `json:"tags"`
	Status     string    `json:"status"`
	SenderID   string    `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	SourceID   string    `json:"source_id,omitempty"`
	ImageBlob  string    `json:"image_blob,omitempty"`
	ThumbBlob  string    `json:"thumb_blob,omitempty"`
	ImageType  string    `json:"image_type,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	DecidedAt  time.Time `json:"decided_at,omitempty"`
	DecidedBy  string    `json:"decided_by,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitempty"`
	UpdatedBy  string    `json:"updated_by,omitempty"`
}

// ErrNotPending means a decision was requested for an entry that is no longer
// awaiting approval. Decisions are one-way: pending to approved or rejected.
var ErrNotPending = errors.New("entry is not pending")

type logOp struct {
	Op    string `json:"op"`
	Entry *Entry `json:"entry,omitempty"`
	ID    string `json:"id,omitempty"`
}

// Store keeps entries in memory and persists every mutation to an
// append-only JSONL log through the SDK data directory. Replaying the log on
// startup rebuilds the current state; deletes are tombstones.
type Store struct {
	mu     sync.Mutex
	data   plugin.Data
	byID   map[string]*Entry
	order  []string
	loaded bool
}

// OpenStore loads the archive log. A missing log is an empty archive.
func OpenStore(data plugin.Data) (*Store, error) {
	if data == nil {
		return nil, errors.New("archive storage is unavailable")
	}
	store := &Store{data: data, byID: make(map[string]*Entry)}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) load() error {
	raw, err := s.data.ReadFile(archiveLogPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.loaded = true
			return nil
		}
		return fmt.Errorf("read archive log: %w", err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var op logOp
		if err := json.Unmarshal(line, &op); err != nil {
			// A torn tail must not make the whole archive unreadable.
			continue
		}
		s.apply(op)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan archive log: %w", err)
	}
	s.loaded = true
	return nil
}

func (s *Store) apply(op logOp) {
	switch op.Op {
	case "put":
		if op.Entry == nil || op.Entry.ID == "" {
			return
		}
		copy := *op.Entry
		copy.Tags = append([]string(nil), op.Entry.Tags...)
		if _, exists := s.byID[copy.ID]; !exists {
			s.order = append(s.order, copy.ID)
		}
		s.byID[copy.ID] = &copy
	case "delete":
		if _, exists := s.byID[op.ID]; !exists {
			return
		}
		delete(s.byID, op.ID)
		for index, id := range s.order {
			if id == op.ID {
				s.order = append(s.order[:index], s.order[index+1:]...)
				break
			}
		}
	}
}

func (s *Store) append(op logOp) error {
	encoded, err := json.Marshal(op)
	if err != nil {
		return err
	}
	file, err := s.data.Open(archiveLogPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open archive log: %w", err)
	}
	defer file.Close()
	if _, err := file.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("append archive log: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync archive log: %w", err)
	}
	return nil
}

// Add stores a new entry, its image blob, and an optional thumbnail. A
// thumbnail write failure degrades to no thumbnail instead of failing the
// archive.
func (s *Store) Add(entry Entry, image, thumb []byte) error {
	if entry.ID == "" || entry.Scope == "" || len(image) == 0 {
		return errors.New("archive entry is incomplete")
	}
	blob := fmt.Sprintf("%s/%s.bin", blobDir, entry.ID)
	if err := s.data.WriteFile(blob, image, 0o600); err != nil {
		return fmt.Errorf("write archive image: %w", err)
	}
	entry.ImageBlob = blob
	thumbBlob := ""
	if len(thumb) > 0 {
		thumbBlob = fmt.Sprintf("%s/%s.jpg", thumbDir, entry.ID)
		if err := s.data.WriteFile(thumbBlob, thumb, 0o600); err != nil {
			thumbBlob = ""
		}
	}
	entry.ThumbBlob = thumbBlob
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := entry
	copy.Tags = append([]string(nil), entry.Tags...)
	if err := s.append(logOp{Op: "put", Entry: &copy}); err != nil {
		_ = s.data.Remove(blob)
		if thumbBlob != "" {
			_ = s.data.Remove(thumbBlob)
		}
		return err
	}
	s.apply(logOp{Op: "put", Entry: &copy})
	return nil
}

// Decide moves a pending entry to approved or rejected. Repeating the same
// decision is idempotent; reversing it returns ErrNotPending.
func (s *Store) Decide(id, status, actor string) (*Entry, error) {
	if status != statusApproved && status != statusRejected {
		return nil, fmt.Errorf("invalid decision status %q", status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.byID[id]
	if entry == nil {
		return nil, fs.ErrNotExist
	}
	copy := cloneEntry(entry)
	if copy.Status == status {
		return &copy, nil
	}
	if copy.Status != statusPending {
		return nil, ErrNotPending
	}
	copy.Status = status
	copy.DecidedAt = time.Now()
	copy.DecidedBy = actor
	if err := s.append(logOp{Op: "put", Entry: &copy}); err != nil {
		return nil, err
	}
	s.apply(logOp{Op: "put", Entry: &copy})
	if status == statusRejected {
		s.removeBlobs(copy)
	}
	return &copy, nil
}

// SetTags replaces the tags of a live entry.
func (s *Store) SetTags(id string, tags []string, actor string) (*Entry, error) {
	normalized, err := parseTags(strings.Join(tags, " "))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.byID[id]
	if entry == nil || (entry.Status != statusPending && entry.Status != statusApproved) {
		return nil, fs.ErrNotExist
	}
	copy := cloneEntry(entry)
	copy.Tags = normalized
	copy.UpdatedAt = time.Now()
	copy.UpdatedBy = actor
	if err := s.append(logOp{Op: "put", Entry: &copy}); err != nil {
		return nil, err
	}
	s.apply(logOp{Op: "put", Entry: &copy})
	return &copy, nil
}

// Delete removes an entry and its blob.
func (s *Store) Delete(id string) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.byID[id]
	if entry == nil {
		return nil, fs.ErrNotExist
	}
	copy := *entry
	copy.Tags = append([]string(nil), entry.Tags...)
	if err := s.append(logOp{Op: "delete", ID: id}); err != nil {
		return nil, err
	}
	s.apply(logOp{Op: "delete", ID: id})
	s.removeBlobs(copy)
	return &copy, nil
}

func (s *Store) removeBlobs(entry Entry) {
	if entry.ImageBlob != "" {
		_ = s.data.Remove(entry.ImageBlob)
	}
	if entry.ThumbBlob != "" {
		_ = s.data.Remove(entry.ThumbBlob)
	}
}

// Get returns one entry by ID.
func (s *Store) Get(id string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.byID[id]
	if entry == nil {
		return Entry{}, false
	}
	return cloneEntry(entry), true
}

// Image reads the stored image bytes of one entry.
func (s *Store) Image(id string) ([]byte, string, error) {
	s.mu.Lock()
	entry := s.byID[id]
	if entry == nil || entry.ImageBlob == "" {
		s.mu.Unlock()
		return nil, "", fs.ErrNotExist
	}
	blob, contentType := entry.ImageBlob, entry.ImageType
	s.mu.Unlock()
	data, err := s.data.ReadFile(blob)
	if err != nil {
		return nil, "", err
	}
	return data, contentType, nil
}

// Query returns approved entries in one scope that carry all tags, oldest
// first.
func (s *Store) Query(scope string, tags []string) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := normalizeTags(tags)
	result := make([]Entry, 0)
	for _, id := range s.order {
		entry := s.byID[id]
		if entry == nil || entry.Scope != scope || entry.Status != statusApproved {
			continue
		}
		if !containsAll(entry.Tags, wanted) {
			continue
		}
		result = append(result, cloneEntry(entry))
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].CreatedAt.Before(result[j].CreatedAt) })
	return result
}

// Pending returns pending entries in one scope, oldest first.
func (s *Store) Pending(scope string) []Entry {
	return s.list(func(entry *Entry) bool {
		return entry.Status == statusPending && (scope == "" || entry.Scope == scope)
	})
}

// All returns live entries in one scope (pending and approved), newest first.
func (s *Store) All(scope, status, tag string) []Entry {
	tag = strings.ToLower(strings.TrimSpace(tag))
	entries := s.list(func(entry *Entry) bool {
		if scope != "" && entry.Scope != scope {
			return false
		}
		if status != "" && entry.Status != status {
			return false
		}
		if entry.Status != statusPending && entry.Status != statusApproved {
			return false
		}
		if tag != "" && !containsAll(entry.Tags, []string{tag}) {
			return false
		}
		return true
	})
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].CreatedAt.After(entries[j].CreatedAt) })
	return entries
}

// Tags counts tags across live entries, most used first.
func (s *Store) Tags() []domain.AdminTag {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make(map[string]int)
	for _, id := range s.order {
		entry := s.byID[id]
		if entry == nil || (entry.Status != statusPending && entry.Status != statusApproved) {
			continue
		}
		for _, tag := range entry.Tags {
			counts[tag]++
		}
	}
	result := make([]domain.AdminTag, 0, len(counts))
	for name, count := range counts {
		result = append(result, domain.AdminTag{Name: name, Count: count})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Count != result[j].Count {
			return result[i].Count > result[j].Count
		}
		return result[i].Name < result[j].Name
	})
	return result
}

// Scopes summarises conversations that have live entries.
func (s *Store) Scopes() []domain.AdminScope {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := make(map[string]*domain.AdminScope)
	order := make([]string, 0)
	for _, id := range s.order {
		entry := s.byID[id]
		if entry == nil || (entry.Status != statusPending && entry.Status != statusApproved) {
			continue
		}
		scope := index[entry.Scope]
		if scope == nil {
			scope = &domain.AdminScope{ID: entry.Scope, ChatType: entry.ChatType}
			index[entry.Scope] = scope
			order = append(order, entry.Scope)
		}
		if scope.Title == "" {
			scope.Title = entry.ScopeTitle
		}
		if entry.Status == statusPending {
			scope.Pending++
		} else {
			scope.Approved++
		}
	}
	result := make([]domain.AdminScope, 0, len(order))
	for _, key := range order {
		result = append(result, *index[key])
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Approved+result[i].Pending != result[j].Approved+result[j].Pending {
			return result[i].Approved+result[i].Pending > result[j].Approved+result[j].Pending
		}
		return result[i].ID < result[j].ID
	})
	return result
}

func (s *Store) list(keep func(*Entry) bool) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Entry, 0)
	for _, id := range s.order {
		entry := s.byID[id]
		if entry == nil || !keep(entry) {
			continue
		}
		result = append(result, cloneEntry(entry))
	}
	return result
}

func cloneEntry(entry *Entry) Entry {
	copy := *entry
	copy.Tags = append([]string(nil), entry.Tags...)
	return copy
}

func normalizeTags(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, value := range values {
		tag := strings.ToLower(strings.TrimSpace(value))
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		result = append(result, tag)
	}
	return result
}

func containsAll(have, wanted []string) bool {
	if len(wanted) == 0 {
		return true
	}
	set := make(map[string]bool, len(have))
	for _, value := range have {
		set[value] = true
	}
	for _, value := range wanted {
		if !set[value] {
			return false
		}
	}
	return true
}

// newEntryID returns a short, time-ordered, human-typeable id.
func newEntryID() string {
	random := make([]byte, 3)
	if _, err := rand.Read(random); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return time.Now().Format("060102150405") + hex.EncodeToString(random)
}

// entryView converts one entry for the admin console.
func entryView(entry Entry) domain.AdminEntryView {
	return domain.AdminEntryView{
		ID: entry.ID, Scope: entry.Scope, ChatType: entry.ChatType,
		ScopeTitle: entry.ScopeTitle,
		Tags:       append([]string(nil), entry.Tags...), Status: entry.Status,
		SenderID: entry.SenderID, SenderName: entry.SenderName, ImageType: entry.ImageType,
		Asset: entry.ImageBlob, Thumb: entry.ThumbBlob,
		DecidedAt: entry.DecidedAt, DecidedBy: entry.DecidedBy,
		UpdatedAt: entry.UpdatedAt, UpdatedBy: entry.UpdatedBy,
		CreatedAt: entry.CreatedAt,
	}
}
