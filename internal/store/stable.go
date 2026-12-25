package store

import "context"

// StableRead accepts read's result only if no connection committed a
// change during it. A false result can also mean the callback never ran.
// The caller must be able to discard all work and retry normally.
//
// PRAGMA data_version is comparable only on the same connection. Reserve
// one observer without holding a transaction or blocking WAL checkpoints.
// Never let several observers exhaust a pool that the callback also uses.
func (s *Store) StableRead(ctx context.Context, read func()) bool {
	if !s.watch.TryLock() {
		return false
	}
	defer s.watch.Unlock()
	stats := s.DB.Stats()
	if stats.MaxOpenConnections != 0 && stats.MaxOpenConnections-stats.InUse < 2 {
		return false
	}
	c, err := s.DB.Conn(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	var before, after int64
	const version = "PRAGMA data_version"
	if c.QueryRowContext(ctx, version).Scan(&before) != nil {
		return false
	}
	read()
	return c.QueryRowContext(ctx, version).Scan(&after) == nil && before == after
}
