package engine

import (
	"context"
	"relaybot/internal/domain"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
)

// mergePluginSpecs combines persisted local routes with attached development
// sessions. Remote entries win on the same plugin ID so a development plugin
// can replace a disabled builtin row without changing the database.
//
// Go: `append([]T(nil), base...)` 是浅拷贝切片的常用写法——新 slice 有自己
// 的 backing array，后面修改 result 不会意外改到调用方传入的 base。
func mergePluginSpecs(base, remote []domain.PluginSpec) []domain.PluginSpec {
	if len(remote) == 0 {
		return base
	}
	result := append([]domain.PluginSpec(nil), base...)
	index := make(map[string]int, len(result))
	for i, spec := range result {
		index[spec.ID] = i
	}
	for i, spec := range remote {
		spec.AIReady = false
		if at, ok := index[spec.ID]; ok {
			if spec.SortOrder == 0 {
				spec.SortOrder = result[at].SortOrder
			}
			if spec.SortOrder == 0 {
				spec.SortOrder = 1000 + i
			}
			result[at] = spec
			continue
		}
		if spec.SortOrder == 0 {
			spec.SortOrder = 1000 + i
		}
		index[spec.ID] = len(result)
		result = append(result, spec)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].SortOrder != result[j].SortOrder {
			return result[i].SortOrder < result[j].SortOrder
		}
		return result[i].ID < result[j].ID
	})
	return result
}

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
