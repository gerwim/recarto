package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/ids"
)

// AmbiguousIDError reports that a short ID matched more than one memory across
// searched stores. Matches holds all candidate full UUIDs in sorted order.
type AmbiguousIDError struct {
	Input   string
	Matches []string
}

func (e *AmbiguousIDError) Error() string {
	return fmt.Sprintf("ambiguous memory id %q matches %d memories: %s — pass a longer prefix/suffix or full UUID",
		e.Input, len(e.Matches), strings.Join(e.Matches, ", "))
}

// ResolveIDMatches returns all memory IDs in this store matching raw.
// It checks exact primary-key matches first, then unambiguous >=6-hex-char
// prefixes or suffixes across all statuses (active, archived, superseded, done, resolved).
func (e *Engine) ResolveIDMatches(ctx context.Context, raw string) ([]string, error) {
	unwrapped := ids.Unwrap(raw)
	if unwrapped == "" {
		return nil, nil
	}

	var exact string
	err := e.st.DB.QueryRowContext(ctx, `SELECT id FROM memories WHERE id = ?`, unwrapped).Scan(&exact)
	if err == nil {
		return []string{exact}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if low := strings.ToLower(unwrapped); low != unwrapped {
		err = e.st.DB.QueryRowContext(ctx, `SELECT id FROM memories WHERE id = ?`, low).Scan(&exact)
		if err == nil {
			return []string{exact}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	hex, canon, ok := ids.ParseShort(raw)
	if !ok {
		return nil, nil
	}
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT id FROM memories
		  WHERE REPLACE(LOWER(id), '-', '') LIKE ?
		     OR REPLACE(LOWER(id), '-', '') LIKE ?
		  ORDER BY id`,
		hex+"%", "%"+hex)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hasHyphen := strings.Contains(canon, "-")
	var matches []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if hasHyphen {
			lowID := strings.ToLower(id)
			if !strings.HasPrefix(lowID, canon) && !strings.HasSuffix(lowID, canon) {
				continue
			}
		}
		matches = append(matches, id)
	}
	return matches, rows.Err()
}

// ResolveID resolves raw to a unique full ID in this store.
// Returns ("", false, nil) on 0 matches, (id, true, nil) on 1 match,
// and ("", false, &AmbiguousIDError{...}) on >1 matches.
func (e *Engine) ResolveID(ctx context.Context, raw string) (string, bool, error) {
	matches, err := e.ResolveIDMatches(ctx, raw)
	if err != nil {
		return "", false, err
	}
	switch len(matches) {
	case 0:
		return "", false, nil
	case 1:
		return matches[0], true, nil
	default:
		return "", false, &AmbiguousIDError{Input: ids.Unwrap(raw), Matches: matches}
	}
}
