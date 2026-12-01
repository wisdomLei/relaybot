package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type memoryData struct{ root string }

func (m memoryData) Open(name string, flag int, perm os.FileMode) (*os.File, error) {
	full := filepath.Join(m.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(full, flag, perm)
}

func (m memoryData) ReadFile(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(m.root, filepath.FromSlash(name)))
}

func (m memoryData) WriteFile(name string, data []byte, perm os.FileMode) error {
	full := filepath.Join(m.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return err
	}
	return os.WriteFile(full, data, perm)
}

func (m memoryData) Remove(name string) error {
	return os.Remove(filepath.Join(m.root, filepath.FromSlash(name)))
}

func newTestStore(t *testing.T) (*Store, memoryData) {
	t.Helper()
	data := memoryData{root: t.TempDir()}
	store, err := OpenStore(data)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return store, data
}

func addEntry(t *testing.T, store *Store, scope string, tags []string, status string, at time.Time) Entry {
	t.Helper()
	entry := Entry{
		ID: newEntryID(), Scope: scope, ChatType: "group", Tags: tags,
		Status: status, CreatedAt: at, ImageType: "image/png",
	}
	if err := store.Add(entry, []byte{0x89, 'P', 'N', 'G'}, []byte("thumb")); err != nil {
		t.Fatalf("add entry: %v", err)
	}
	return entry
}

func TestStoreScopesAndQuery(t *testing.T) {
	store, _ := newTestStore(t)
	now := time.Now()
	first := addEntry(t, store, "room@chatroom", []string{"风景", "夏天"}, statusApproved, now.Add(-time.Minute))
	second := addEntry(t, store, "room@chatroom", []string{"风景"}, statusApproved, now)
	addEntry(t, store, "other@chatroom", []string{"风景"}, statusApproved, now)
	addEntry(t, store, "room@chatroom", []string{"风景"}, statusPending, now)

	if got := store.Query("room@chatroom", []string{"风景"}); len(got) != 2 {
		t.Fatalf("query returned %d entries, want 2", len(got))
	}
	if got := store.Query("room@chatroom", []string{"风景", "夏天"}); len(got) != 1 || got[0].ID != first.ID {
		t.Fatalf("tag intersection mismatch: %+v", got)
	}
	if got := store.Query("other@chatroom", []string{"风景"}); len(got) != 1 {
		t.Fatal("scope isolation failed")
	}
	scopes := store.Scopes()
	if len(scopes) != 2 {
		t.Fatalf("scopes = %+v", scopes)
	}
	for _, scope := range scopes {
		if scope.ID == "room@chatroom" && (scope.Approved != 2 || scope.Pending != 1) {
			t.Fatalf("scope counts = %+v", scope)
		}
	}
	_ = second
}

func TestStoreDeleteAndReplay(t *testing.T) {
	store, data := newTestStore(t)
	entry := addEntry(t, store, "room@chatroom", []string{"a"}, statusApproved, time.Now())
	keep := addEntry(t, store, "room@chatroom", []string{"b"}, statusApproved, time.Now())
	if _, _, err := store.Image(entry.ID); err != nil {
		t.Fatalf("image before delete: %v", err)
	}
	if _, err := store.Delete(entry.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := store.Image(entry.ID); err == nil {
		t.Fatal("image should be gone")
	}
	replayed, err := OpenStore(data)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if _, ok := replayed.Get(entry.ID); ok {
		t.Fatal("deleted entry was replayed")
	}
	if got := replayed.Query("room@chatroom", []string{"b"}); len(got) != 1 || got[0].ID != keep.ID {
		t.Fatalf("kept entry missing after replay: %+v", got)
	}
}

func TestStoreRejectRemovesBlob(t *testing.T) {
	store, data := newTestStore(t)
	entry := addEntry(t, store, "room@chatroom", []string{"a"}, statusPending, time.Now())
	if _, err := store.Decide(entry.ID, statusRejected, "admin"); err != nil {
		t.Fatalf("decide: %v", err)
	}
	if _, _, err := store.Image(entry.ID); err == nil {
		t.Fatal("rejected blob should be removed")
	}
	if _, err := data.ReadFile(entry.ThumbBlob); err == nil {
		t.Fatal("rejected thumbnail should be removed")
	}
	if pending := store.Pending("room@chatroom"); len(pending) != 0 {
		t.Fatalf("pending = %+v", pending)
	}
}

func TestStoreDecideStateMachine(t *testing.T) {
	store, _ := newTestStore(t)
	entry := addEntry(t, store, "room@chatroom", []string{"a"}, statusPending, time.Now())

	approved, err := store.Decide(entry.ID, statusApproved, "console")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != statusApproved || approved.DecidedBy != "console" || approved.DecidedAt.IsZero() {
		t.Fatalf("approved = %+v", approved)
	}
	if again, err := store.Decide(entry.ID, statusApproved, "console"); err != nil || again.Status != statusApproved {
		t.Fatalf("idempotent approve = %+v, %v", again, err)
	}
	if _, err := store.Decide(entry.ID, statusRejected, "console"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("reverse decision error = %v", err)
	}
	if _, err := store.Decide("missing", statusApproved, "console"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing entry error = %v", err)
	}
	if _, err := store.Decide(entry.ID, "other", "console"); err == nil {
		t.Fatal("invalid status should fail")
	}
}

func TestStoreSetTagsAndCatalog(t *testing.T) {
	store, _ := newTestStore(t)
	first := addEntry(t, store, "room@chatroom", []string{"夏天", "海边"}, statusApproved, time.Now())
	second := addEntry(t, store, "room@chatroom", []string{"夏天"}, statusPending, time.Now())
	addEntry(t, store, "room@chatroom", []string{"日落"}, statusRejected, time.Now())

	updated, err := store.SetTags(first.ID, []string{"风景", "海边"}, "console")
	if err != nil {
		t.Fatalf("set tags: %v", err)
	}
	if strings.Join(updated.Tags, ",") != "风景,海边" || updated.UpdatedBy != "console" || updated.UpdatedAt.IsZero() {
		t.Fatalf("updated = %+v", updated)
	}
	if !updated.DecidedAt.IsZero() && updated.DecidedBy != "" && updated.Status != statusApproved {
		t.Fatalf("decision fields changed: %+v", updated)
	}
	if _, err := store.SetTags(first.ID, nil, "console"); err == nil {
		t.Fatal("empty tags should fail")
	}
	if _, err := store.SetTags("missing", []string{"x"}, "console"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing tag update = %v", err)
	}

	tags := store.Tags()
	if len(tags) != 3 {
		t.Fatalf("tags = %+v", tags)
	}
	seen := map[string]int{}
	for _, tag := range tags {
		seen[tag.Name] = tag.Count
	}
	if seen["风景"] != 1 || seen["海边"] != 1 || seen["日落"] != 0 {
		t.Fatalf("tag counts = %+v", tags)
	}
	_ = second
}
