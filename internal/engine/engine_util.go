package engine

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"
)

func publicError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if len(text) > 200 {
		limit := 200
		for limit > 0 && !utf8.ValidString(text[:limit]) {
			limit--
		}
		text = text[:limit] + "…"
	}
	return text
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type lockRef struct {
	mu   sync.Mutex
	refs int
}

type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*lockRef
}
