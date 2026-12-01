// Package names backfills chat and member display names through Core's
// contact lookup endpoints.
//
// Core's batch lookups (contact detail, group members) are rate limited by the
// WeChat server and calling them too often can get an account flagged. The
// resolver therefore serializes every call through one worker, coalesces
// requests, enforces a minimum gap between calls, and records a per-subject
// next-attempt time in SQLite so restarts do not retry immediately.
package names

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"relaybot/adapters/wechat/core"
	"relaybot/internal/store"
)

// Core is the subset of the Core HTTP client the resolver needs.
type Core interface {
	ContactProfiles(ctx context.Context, usernames []string) ([]core.ContactProfile, error)
	ChatroomMembers(ctx context.Context, chatroom string) ([]core.ChatroomMember, error)
}

const (
	defaultInterval = 30 * time.Second
	defaultCoalesce = 15 * time.Second
	successTTL      = 7 * 24 * time.Hour
	manualCooldown  = 2 * time.Minute
	maxBatch        = 50
	maxPending      = 500
)

// Resolver owns the background name lookup queue.
type Resolver struct {
	store  *store.Store
	core   Core
	logger *slog.Logger

	interval time.Duration
	coalesce time.Duration
	lastCall time.Time

	mu      sync.Mutex
	pending map[string]bool // subject -> manual request
	wake    chan struct{}
}

func New(st *store.Store, coreClient Core, logger *slog.Logger) *Resolver {
	if logger == nil {
		logger = slog.Default()
	}
	return &Resolver{
		store:    st,
		core:     coreClient,
		logger:   logger.With("component", "names"),
		interval: defaultInterval,
		coalesce: defaultCoalesce,
		pending:  make(map[string]bool),
		wake:     make(chan struct{}, 1),
	}
}

// EnqueueGroup queues a group name and member lookup. It never blocks and is
// safe to call from the message path; duplicate requests collapse.
func (r *Resolver) EnqueueGroup(groupID string, manual bool) bool {
	return r.enqueue(NormalizeGroupID(groupID), manual)
}

// EnqueueContact queues a private contact lookup.
func (r *Resolver) EnqueueContact(username string, manual bool) bool {
	return r.enqueue(strings.TrimSpace(username), manual)
}

func (r *Resolver) enqueue(subject string, manual bool) bool {
	if r == nil || subject == "" || r.store == nil || r.core == nil {
		return false
	}
	r.mu.Lock()
	if len(r.pending) >= maxPending {
		r.mu.Unlock()
		return false
	}
	if manual || !r.pending[subject] {
		r.pending[subject] = manual
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
	return true
}

// Run processes the queue until ctx is cancelled.
func (r *Resolver) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if !r.waitForWork(ctx) {
			return
		}
		if !sleepContext(ctx, r.coalesce) {
			return
		}
		batch := r.takeBatch(ctx)
		if len(batch) > 0 {
			r.process(ctx, batch)
		}
	}
}

func (r *Resolver) waitForWork(ctx context.Context) bool {
	for {
		r.mu.Lock()
		pending := len(r.pending)
		r.mu.Unlock()
		if pending > 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-r.wake:
		}
	}
}

type job struct {
	subject string
	manual  bool
}

// takeBatch drains the queue. Subjects whose next attempt is still in the
// future are dropped without a call; a later message or manual refresh
// enqueues them again.
func (r *Resolver) takeBatch(ctx context.Context) []job {
	now := time.Now()
	r.mu.Lock()
	subjects := make([]string, 0, len(r.pending))
	manuals := make(map[string]bool, len(r.pending))
	for subject, manual := range r.pending {
		subjects = append(subjects, subject)
		manuals[subject] = manual
	}
	r.pending = make(map[string]bool)
	r.mu.Unlock()

	var batch []job
	for _, subject := range subjects {
		manual := manuals[subject]
		if r.dueAt(ctx, subject, manual, now).After(now) {
			continue
		}
		batch = append(batch, job{subject: subject, manual: manual})
		if len(batch) >= maxBatch {
			break
		}
	}
	return batch
}

func (r *Resolver) dueAt(ctx context.Context, subject string, manual bool, now time.Time) time.Time {
	next := r.settingTime(ctx, "names:next:"+subject)
	if manual {
		if last := r.settingTime(ctx, "names:manual:"+subject); now.Sub(last) >= manualCooldown {
			return now
		}
	}
	return next
}

func (r *Resolver) process(ctx context.Context, batch []job) {
	var contacts, groups []job
	for _, item := range batch {
		if IsGroupID(item.subject) {
			groups = append(groups, item)
		} else {
			contacts = append(contacts, item)
		}
	}

	// One contact-detail call covers private contacts and group titles.
	var ids []string
	owners := make([]job, 0, len(batch))
	for _, item := range contacts {
		if len(ids) >= maxBatch {
			break
		}
		ids = append(ids, item.subject)
		owners = append(owners, item)
	}
	for _, item := range groups {
		if len(ids) >= maxBatch {
			break
		}
		ids = append(ids, item.subject)
		owners = append(owners, item)
	}
	if len(ids) > 0 {
		r.pause(ctx)
		profiles, err := r.core.ContactProfiles(ctx, ids)
		if err != nil {
			r.logger.Debug("contact profile lookup failed", "error", err, "count", len(ids))
			for _, item := range owners {
				r.record(ctx, item, false)
			}
		} else {
			found := make(map[string]core.ContactProfile, len(profiles))
			for _, profile := range profiles {
				found[profile.Username] = profile
			}
			for _, item := range owners {
				profile, ok := found[item.subject]
				if !ok {
					r.record(ctx, item, false)
					continue
				}
				r.applyProfile(ctx, item.subject, profile)
				r.record(ctx, item, true)
			}
		}
	}

	// The member list is the most expensive endpoint. Backfill one group per
	// batch so a large queue can never fan out into a burst of calls.
	for _, item := range groups {
		r.pause(ctx)
		members, err := r.core.ChatroomMembers(ctx, item.subject)
		if err != nil {
			r.logger.Debug("chatroom member lookup failed", "group", item.subject, "error", err)
			break
		}
		for _, member := range members {
			// display_name is the alias this member uses inside the group;
			// nickname is their real account name. Keep them separate.
			_ = r.store.UpsertRoomMemberProfile(ctx, item.subject, member.Username, member.Nickname, member.DisplayName)
			if name := strings.TrimSpace(member.Nickname); name != "" {
				_ = r.store.UpsertContactProfile(ctx, member.Username, name, "", "member")
			}
		}
		break
	}
}

func (r *Resolver) applyProfile(ctx context.Context, subject string, profile core.ContactProfile) {
	name := strings.TrimSpace(profile.Remark)
	if name == "" {
		name = strings.TrimSpace(profile.Nickname)
	}
	kind := "contact"
	if IsGroupID(subject) {
		kind = "group"
	}
	_ = r.store.UpsertContactProfile(ctx, subject, profile.Nickname, profile.Remark, kind)
	if name != "" && IsGroupID(subject) {
		_ = r.store.SetConversationTitle(ctx, subject, name)
	}
}

func (r *Resolver) record(ctx context.Context, item job, ok bool) {
	now := time.Now()
	next := now.Add(successTTL)
	if !ok {
		attempts := r.settingInt(ctx, "names:fail:"+item.subject)
		attempts++
		_ = r.store.SetSetting(ctx, "names:fail:"+item.subject, strconv.Itoa(attempts))
		next = now.Add(backoff(attempts))
	} else {
		_ = r.store.DeleteSetting(ctx, "names:fail:"+item.subject)
	}
	_ = r.store.SetSetting(ctx, "names:next:"+item.subject, next.UTC().Format(time.RFC3339))
	if item.manual {
		_ = r.store.SetSetting(ctx, "names:manual:"+item.subject, now.UTC().Format(time.RFC3339))
	}
}

func backoff(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return 10 * time.Minute
	case attempts == 2:
		return time.Hour
	case attempts == 3:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

// pause keeps at least r.interval between Core lookups.
func (r *Resolver) pause(ctx context.Context) {
	if r.interval <= 0 {
		return
	}
	if wait := r.interval - time.Since(r.lastCall); wait > 0 && !r.lastCall.IsZero() {
		if !sleepContext(ctx, wait) {
			return
		}
	}
	r.lastCall = time.Now()
}

func (r *Resolver) settingTime(ctx context.Context, key string) time.Time {
	value, found, err := r.store.GetSetting(ctx, key)
	if err != nil || !found {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(value))
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func (r *Resolver) settingInt(ctx context.Context, key string) int {
	value, found, err := r.store.GetSetting(ctx, key)
	if err != nil || !found {
		return 0
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed < 0 {
		return 0
	}
	return parsed
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	if duration <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// IsGroupID reports whether the subject is a WeChat group identifier.
func IsGroupID(value string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(value)), "@chatroom")
}

// NormalizeGroupID lowercases the "@chatroom" suffix. Core rejects the ID
// otherwise with "必须以 @chatroom 结尾".
func NormalizeGroupID(value string) string {
	value = strings.TrimSpace(value)
	const suffix = "@chatroom"
	if len(value) > len(suffix) && strings.EqualFold(value[len(value)-len(suffix):], suffix) {
		return value[:len(value)-len(suffix)] + suffix
	}
	return value
}
