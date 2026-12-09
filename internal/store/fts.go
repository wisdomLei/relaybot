package store

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// The trigram FTS index is derived data. A host that opens a database with
// history must fill it once; until that finishes, queries fall back to LIKE.
// The state lives in settings so a crash resumes from the last committed chunk.
const (
	ftsStateKey   = "fts.backfill.state"
	ftsLastIDKey  = "fts.backfill.last_id"
	ftsStateDone  = "done"
	ftsStateRun   = "running"
	ftsChunkRows  = 20000
	ftsChunkPause = 50 * time.Millisecond
)

// initFTSState decides what the index looks like as seen from this process:
// an empty database needs no backfill, a finished one is ready immediately,
// and anything else stays on the LIKE fallback until StartFTSBackfill runs.
func (s *Store) initFTSState(ctx context.Context) error {
	state, _, err := s.GetSetting(ctx, ftsStateKey)
	if err != nil {
		return fmt.Errorf("read fts state: %w", err)
	}
	switch strings.TrimSpace(state) {
	case ftsStateDone:
		s.ftsReady.Store(true)
		return nil
	case ftsStateRun:
		// A previous process was interrupted; StartFTSBackfill resumes from
		// the last committed id.
		return nil
	}
	var maxID int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM messages`).Scan(&maxID); err != nil {
		return fmt.Errorf("count messages for fts: %w", err)
	}
	if maxID == 0 {
		// Nothing historical to index; triggers keep future rows in sync.
		return s.markFTSDone(ctx)
	}
	if err := s.SetSetting(ctx, ftsStateKey, ftsStateRun); err != nil {
		return fmt.Errorf("record fts state: %w", err)
	}
	if err := s.SetSetting(ctx, ftsLastIDKey, "0"); err != nil {
		return fmt.Errorf("record fts position: %w", err)
	}
	return nil
}

// StartFTSBackfill indexes historical rows in the background. It returns
// immediately; the host calls it during assembly so startup is never blocked.
// A cancelled context stops the loop and leaves the state resumable.
func (s *Store) StartFTSBackfill(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.ftsBackfillOnce.Do(func() {
		if s.ftsReady.Load() {
			return
		}
		go func() {
			if err := s.runFTSBackfill(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("fts backfill stopped", "error", err)
			}
		}()
	})
}

// runFTSBackfill is the synchronous body of StartFTSBackfill. Tests drive it
// directly to avoid polling.
func (s *Store) runFTSBackfill(ctx context.Context) error {
	lastID, err := s.ftsLastID(ctx)
	if err != nil {
		return err
	}
	var maxID int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM messages`).Scan(&maxID); err != nil {
		return fmt.Errorf("read fts snapshot: %w", err)
	}
	if lastID >= maxID {
		return s.markFTSDone(ctx)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE id > ? AND id <= ?`, lastID, maxID).Scan(&total); err != nil {
		return fmt.Errorf("count pending fts rows: %w", err)
	}
	started := time.Now()
	slog.Info("fts backfill started", "from_id", lastID, "max_id", maxID, "rows", total)
	for lastID < maxID {
		if err := ctx.Err(); err != nil {
			return err
		}
		upper := lastID + ftsChunkRows
		if upper > maxID {
			upper = maxID
		}
		if err := s.ftsBackfillChunk(ctx, lastID, upper); err != nil {
			return err
		}
		lastID = upper
		if err := s.SetSetting(ctx, ftsLastIDKey, strconv.FormatInt(lastID, 10)); err != nil {
			return fmt.Errorf("record fts position: %w", err)
		}
		if lastID < maxID {
			// Yield between chunks so a large backfill does not monopolise the
			// write connection.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(ftsChunkPause):
			}
		}
	}
	if err := s.markFTSDone(ctx); err != nil {
		return err
	}
	slog.Info("fts backfill finished", "rows", total, "elapsed", time.Since(started).String())
	return nil
}

// ftsBackfillChunk re-indexes a closed id range in one transaction. The upper
// bound is inclusive, so the next chunk starts strictly after it. Re-inserting
// a rowid already indexed by a trigger replaces it in FTS5.
func (s *Store) ftsBackfillChunk(ctx context.Context, lastID, upper int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO messages_fts(rowid, body, ai_text)
		SELECT id, body, ai_text FROM messages WHERE id > ? AND id <= ?`,
		lastID, upper); err != nil {
		return fmt.Errorf("backfill fts rows (%d,%d]: %w", lastID, upper, err)
	}
	return tx.Commit()
}

func (s *Store) ftsLastID(ctx context.Context) (int64, error) {
	value, found, err := s.GetSetting(ctx, ftsLastIDKey)
	if err != nil {
		return 0, fmt.Errorf("read fts position: %w", err)
	}
	if !found {
		return 0, nil
	}
	parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || parsed < 0 {
		return 0, nil
	}
	return parsed, nil
}

func (s *Store) markFTSDone(ctx context.Context) error {
	if err := s.SetSetting(ctx, ftsStateKey, ftsStateDone); err != nil {
		return fmt.Errorf("record fts done: %w", err)
	}
	s.ftsReady.Store(true)
	return nil
}

// ftsReadyNow reports whether query paths may use the trigram index. It is used
// by tests and diagnostics.
func (s *Store) ftsReadyNow() bool { return s.ftsReady.Load() }
