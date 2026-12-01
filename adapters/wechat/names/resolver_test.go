package names

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"relaybot/adapters/wechat/core"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

type fakeCore struct {
	mu       sync.Mutex
	profiles []core.ContactProfile
	members  []core.ChatroomMember
	profile  int
	member   int
}

func (f *fakeCore) ContactProfiles(_ context.Context, _ []string) ([]core.ContactProfile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profile++
	return f.profiles, nil
}

func (f *fakeCore) ChatroomMembers(_ context.Context, _ string) ([]core.ChatroomMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.member++
	return f.members, nil
}

func (f *fakeCore) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.profile, f.member
}

func testResolver(t *testing.T, coreClient Core) (*Resolver, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "names.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	resolver := New(st, coreClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	resolver.interval = 0
	resolver.coalesce = 0
	return resolver, st
}

func runResolver(t *testing.T, resolver *Resolver) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		resolver.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cancel
}

func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

func TestResolverBackfillsGroupNamesAndMembers(t *testing.T) {
	ctx := context.Background()
	resolver, st := testResolver(t, &fakeCore{
		profiles: []core.ContactProfile{{Username: "123@chatroom", Nickname: "测试群"}},
		members: []core.ChatroomMember{
			{Username: "wxid_a", Nickname: "昵称A", DisplayName: "群名片A"},
			{Username: "wxid_b", Nickname: "昵称B"},
		},
	})
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		ExternalID: "m1", ConversationID: "123@chatroom", ChatType: domain.ChatGroup,
		RoomID: "123@chatroom", SenderID: "wxid_a", Direction: domain.DirectionInbound,
		MessageType: "text", Body: "hi", Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	runResolver(t, resolver)
	if !resolver.EnqueueGroup("123@Chatroom", true) {
		t.Fatal("enqueue rejected")
	}

	waitFor(t, func() bool {
		conversation, found, err := st.GetConversation(ctx, "123@chatroom")
		return err == nil && found && conversation.Title == "测试群"
	})
	waitFor(t, func() bool {
		members, err := st.ListRoomMembers(ctx, "123@chatroom")
		return err == nil && len(members) == 2
	})
	nickname, remark, found, err := st.ContactProfile(ctx, "wxid_a")
	if err != nil || !found || nickname != "昵称A" || remark != "" {
		t.Fatalf("contact profile = %q/%q found=%v err=%v", nickname, remark, found, err)
	}
	members, err := st.ListRoomMembers(ctx, "123@chatroom")
	if err != nil || len(members) != 2 {
		t.Fatalf("members = %#v err=%v", members, err)
	}
	alias := ""
	for _, member := range members {
		if member.ID == "wxid_a" {
			alias = member.Name
		}
	}
	if alias != "群名片A" {
		t.Fatalf("group alias = %q", alias)
	}
}

func TestResolverDoesNotRefetchWithinSuccessTTL(t *testing.T) {
	resolver, st := testResolver(t, &fakeCore{
		profiles: []core.ContactProfile{{Username: "wxid_a", Nickname: "昵称A"}},
	})
	runResolver(t, resolver)
	if !resolver.EnqueueContact("wxid_a", true) {
		t.Fatal("enqueue rejected")
	}
	waitFor(t, func() bool {
		name, _, found, err := st.Contact(context.Background(), "wxid_a")
		return err == nil && found && name == "昵称A"
	})
	core := resolver.core.(*fakeCore)
	profileCalls, _ := core.counts()
	if profileCalls != 1 {
		t.Fatalf("profile calls = %d", profileCalls)
	}

	resolver.EnqueueContact("wxid_a", true)
	time.Sleep(150 * time.Millisecond)
	profileCalls, _ = core.counts()
	if profileCalls != 1 {
		t.Fatalf("cached contact was fetched again: calls=%d", profileCalls)
	}
}

func TestNormalizeGroupID(t *testing.T) {
	cases := map[string]string{
		"123@Chatroom":  "123@chatroom",
		"123@chatroom":  "123@chatroom",
		" 123@CHATROOM": "123@chatroom",
		"wxid_a":        "wxid_a",
		"":              "",
	}
	for input, want := range cases {
		if got := NormalizeGroupID(input); got != want {
			t.Fatalf("NormalizeGroupID(%q) = %q, want %q", input, got, want)
		}
	}
}
