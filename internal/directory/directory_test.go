package directory

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"relaybot/internal/store"
)

type testPolicy struct{}

func (testPolicy) NormalizeGroupID(value string) string {
	value = strings.TrimSpace(value)
	const suffix = "@chatroom"
	if len(value) > len(suffix) && strings.EqualFold(value[len(value)-len(suffix):], suffix) {
		return value[:len(value)-len(suffix)] + suffix
	}
	return value
}

func (testPolicy) IsGroupID(value string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(value)), "@chatroom")
}

func (testPolicy) IsMemberID(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "wxid_")
}

func testDirectory(t *testing.T) (*StoreResolver, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "directory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	for id, title := range map[string]string{
		"g1@chatroom": "工作群",
		"g2@chatroom": "工作群二",
		"g3@chatroom": "闲聊群",
	} {
		if err := st.SetNoMention(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		if err := st.SetConversationTitle(ctx, id, title); err != nil {
			t.Fatal(err)
		}
	}
	return New(st, testPolicy{}), st
}

func TestResolveExplicitID(t *testing.T) {
	dir, _ := testDirectory(t)
	group, err := dir.ResolveGroup(context.Background(), "  g1@CHATROOM ")
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "g1@chatroom" || group.Title != "工作群" {
		t.Fatalf("group = %#v", group)
	}
}

func TestResolveExactName(t *testing.T) {
	dir, _ := testDirectory(t)
	group, err := dir.ResolveGroup(context.Background(), "闲聊群")
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "g3@chatroom" || group.Title != "闲聊群" {
		t.Fatalf("group = %#v", group)
	}
}

func TestResolveAmbiguousName(t *testing.T) {
	dir, _ := testDirectory(t)
	_, err := dir.ResolveGroup(context.Background(), "工作")
	var lookup *LookupError
	if !errors.As(err, &lookup) {
		t.Fatalf("err = %v", err)
	}
	if len(lookup.Matches) == 0 {
		t.Fatalf("lookup = %#v", lookup)
	}
}

func TestResolvePrefixFallsBackToCandidates(t *testing.T) {
	dir, _ := testDirectory(t)
	group, err := dir.ResolveGroup(context.Background(), "闲")
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "g3@chatroom" {
		t.Fatalf("group = %#v", group)
	}
}

func TestResolveUnknownName(t *testing.T) {
	dir, _ := testDirectory(t)
	_, err := dir.ResolveGroup(context.Background(), "不存在的群")
	var lookup *LookupError
	if !errors.As(err, &lookup) || len(lookup.Matches) != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestNilPolicyOnlyResolvesNames(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "directory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir := New(st, nil)
	if got := dir.NormalizeGroupID("  g1@Chatroom "); got != "g1@Chatroom" {
		t.Fatalf("normalize = %q", got)
	}
	if !dir.IsGroupID("g1") {
		t.Fatal("nil policy should accept non-empty IDs")
	}
}
