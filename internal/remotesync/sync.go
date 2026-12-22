package remotesync

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gerwim/recarto/internal/gitctx"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// metaCursor is the meta key holding the last-applied server seq (the pull
// cursor). It is the ONLY sync-cursor mechanism — never a timestamp — because
// updated_at is set by whichever machine authored a row and is therefore
// clock-skew-sensitive; seq is assigned solely by the server and is
// monotonic.
const metaCursor = "sync_cursor"

// pullPageLimit bounds each pull page so a huge bootstrap (a fresh clone, or a
// fresh ForgeBoard microVM with cursor 0) makes bounded incremental progress
// instead of one unbounded response.
const pullPageLimit = 500

// pushBatchSize bounds each push request body.
const pushBatchSize = 200

// Syncer orchestrates pull-then-push for one repo against one server.
type Syncer struct {
	repoKey  string
	client   *Client
	eng      *memory.Engine
	st       *store.Store
	interval time.Duration
}

// New returns a Syncer for gc, or ok=false when sync is not configured (no
// URL/key) or the repo has no resolvable cross-machine identity (RepoKey).
// Either case means "stay local-only" — never an error.
func New(cfg Config, gc gitctx.Context, eng *memory.Engine, st *store.Store) (*Syncer, bool) {
	key, ok := RepoKey(gc)
	if !ok {
		return nil, false
	}
	return NewWithKey(cfg, key, eng, st)
}

// NewWithKey is New with an explicit server-side bucket key instead of one
// resolved from git identity — for stores whose identity is not a repo, like
// the cross-repo workspace store (key = its name-derived store id).
func NewWithKey(cfg Config, key string, eng *memory.Engine, st *store.Store) (*Syncer, bool) {
	if !cfg.Enabled() || key == "" {
		return nil, false
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Syncer{
		repoKey:  key,
		eng:      eng,
		st:       st,
		client:   &Client{BaseURL: cfg.URL, Key: cfg.Key, HTTP: &http.Client{Timeout: timeout}},
		interval: interval,
	}, true
}

// Interval returns the configured poll period (RECARTO_SYNC_INTERVAL;
// default 60s) for a long-lived process's periodic sync loop (`recarto
// serve`'s background ticker). Safe on a nil receiver — *Syncer fields are
// nil by contract when unconfigured (app.App.Sync), and asking an absent
// syncer for a poll period must yield the default, never a crash.
func (s *Syncer) Interval() time.Duration {
	if s == nil {
		return DefaultInterval
	}
	return s.interval
}

// Pull applies remote changes since the local cursor into the local store,
// paging until the server reports no more, advancing the cursor after each
// applied page so an interrupted pull resumes rather than restarting.
func (s *Syncer) Pull(ctx context.Context) error {
	cursor, err := s.getCursor(ctx)
	if err != nil {
		return err
	}
	for {
		resp, err := s.client.Pull(ctx, s.repoKey, cursor, pullPageLimit)
		if err != nil {
			return err
		}
		if resp.Cursor == cursor {
			return nil
		}
		next, err := s.applyPage(ctx, cursor, resp)
		if err != nil {
			return err
		}
		if next == resp.Cursor && !resp.More {
			return nil
		}
		cursor = next
	}
}

// A different process may have advanced or reset the cursor during the HTTP
// request. Discard such a page instead of applying stale data. Keep the
// check, the entire merge and the new watermark in one write transaction.
func (s *Syncer) applyPage(ctx context.Context, since int64, page syncwire.ChangesResponse) (int64, error) {
	var next int64
	err := s.st.WriteTx(ctx, func(c store.Conn) error {
		current, err := readCursor(ctx, c)
		if err != nil {
			return err
		}
		if current != since {
			next = current
			return nil
		}
		for _, rec := range page.Records {
			if _, _, err := s.eng.SyncApplyTx(ctx, c, rec); err != nil {
				return err
			}
		}
		next = page.Cursor
		return writeCursor(ctx, c, next)
	})
	return next, err
}

// Push confirms only the versions the server actually saw. A later
// change to the same id must survive the acknowledgement.
func (s *Syncer) Push(ctx context.Context) error {
	return s.eng.WalkPending(ctx, pushBatchSize, func(items []memory.PendingPushItem) error {
		return s.pushPage(ctx, items)
	})
}

func (s *Syncer) pushPage(ctx context.Context, items []memory.PendingPushItem) error {
	records := make([]syncwire.Record, len(items))
	for i, item := range items {
		records[i] = item.Record
	}
	if _, err := s.client.Push(ctx, s.repoKey, records); err != nil {
		// A proxy can have a smaller body limit than the server. Split only
		// on an explicit size rejection, preserving order and stopping at one.
		var status *httpStatusError
		if len(items) == 1 || !errors.As(err, &status) || status.code != http.StatusRequestEntityTooLarge {
			return err
		}
		mid := len(items) / 2
		if err := s.pushPage(ctx, items[:mid]); err != nil {
			return err
		}
		return s.pushPage(ctx, items[mid:])
	}
	versions := make([]memory.IDVersion, len(items))
	for i, item := range items {
		versions[i] = memory.IDVersion{ID: item.Record.ID, Version: item.Version}
	}
	if records[0].Deleted {
		return s.eng.MarkTombstonesPushed(ctx, versions)
	}
	return s.eng.ClearPushed(ctx, versions)
}

// Once runs a bounded, best-effort pull then push. Callers (session-start /
// Stop hooks, the `serve` background ticker) treat any returned error as
// non-blocking: sync is additive, never load-bearing for local operation.
func (s *Syncer) Once(ctx context.Context) error {
	if err := s.Pull(ctx); err != nil {
		return err
	}
	return s.Push(ctx)
}

func (s *Syncer) getCursor(ctx context.Context) (int64, error) {
	return readCursor(ctx, s.st.DB)
}

func readCursor(ctx context.Context, c store.Conn) (int64, error) {
	var v string
	err := c.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaCursor).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("recarto sync: invalid local cursor, run recarto sync --full to reset it")
	}
	return n, nil
}

func writeCursor(ctx context.Context, c store.Conn, cursor int64) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES (?, ?)
     ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaCursor, strconv.FormatInt(cursor, 10))
	return err
}

// ResetCursor rewinds the local pull cursor and outbox-independent watermark to
// zero, forcing a full re-pull on the next Pull (used by `recarto sync --full`
// to reconcile from scratch). It does not touch the outbox or tombstones — a
// local push queue always reflects real pending local authorship regardless.
func (s *Syncer) ResetCursor(ctx context.Context) error {
	return s.st.WriteTx(ctx, func(c store.Conn) error { return writeCursor(ctx, c, 0) })
}

// RepoKeyValue returns the resolved repo key this Syncer talks to the server
// with (for diagnostics: `recarto doctor`/`status`).
func (s *Syncer) RepoKeyValue() string { return s.repoKey }

// Ping checks server reachability (for `recarto doctor`).
func (s *Syncer) Ping(ctx context.Context) error { return s.client.Healthz(ctx) }
