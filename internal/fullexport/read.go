package fullexport

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/fileio"
	"github.com/gerwim/recarto/internal/syncwire"
)

// Read streams a recarto-export/v1 archive line by line, invoking fn once per
// entry. The header line (detected by its "format" field) is skipped, not
// passed to fn. It stops at, and returns, the first error from fn or from
// decoding a line.
func Read(r io.Reader, fn func(syncwire.ExportEntry) error) (Stats, error) {
	sc := fileio.JSONLines(r)

	var stats Stats
	line := 0
	first := true
	for sc.Scan() {
		line++
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		if first {
			first = false
			var probe struct {
				Format string `json:"format"`
			}
			if err := json.Unmarshal(raw, &probe); err != nil {
				return stats, fmt.Errorf("archive line %d: %w", line, err)
			}
			if probe.Format != "" {
				if probe.Format != syncwire.ExportFormat {
					return stats, fmt.Errorf("unsupported archive format %q", probe.Format)
				}
				continue // the header carries no record of its own
			}
		}
		var e syncwire.ExportEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			return stats, fmt.Errorf("archive line %d: %w", line, err)
		}
		if err := fn(e); err != nil {
			return stats, err
		}
		if e.Record.Deleted {
			stats.Tombstones++
		} else {
			stats.Records++
		}
	}
	if err := sc.Err(); err != nil {
		return stats, fmt.Errorf("archive line %d: %w", line+1, err)
	}
	return stats, nil
}
