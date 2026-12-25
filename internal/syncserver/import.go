package syncserver

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/gerwim/recarto/internal/fullexport"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/syncwire"
)

// maxImportWireBytes / maxImportBytes bound a POST /v1/import body,
// mirroring maxPushBytes/maxDecompressedBytes's compressed/decompressed pair
// for /changes but sized for a legitimately much larger, multi-project bulk
// migration archive (recarto export --push) rather than one repo's
// incremental push. Both are enforced independently by gzipRequestBody: the
// compressed wire size first (before any decompression happens at all), then
// the decompressed stream again — so a small compressed body cannot "bomb"
// past maxImportBytes regardless of how far it would otherwise expand.
const (
	maxImportWireBytes = 64 << 20  // compressed request body
	maxImportBytes     = 256 << 20 // decompressed archive content
)

// handleImport accepts a multi-project JSONL archive. Check the entire
// payload before opening any stores, then apply consecutive records for
// each project in bounded transactions. A storage failure can leave earlier
// pages committed. Replaying a page does not increment the cursor again.
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	s.doImport(w, r, maxImportWireBytes, maxImportBytes)
}

// doImport is handleImport's body, parameterized on the wire/decompressed
// limits so tests can exercise the over-limit-rejects-atomically behavior
// against small archives instead of ones sized in the hundreds of megabytes.
func (s *Server) doImport(w http.ResponseWriter, r *http.Request, wireLimit, decompressedLimit int64) {
	body, err := gzipRequestBody(w, r, wireLimit, decompressedLimit)
	if err != nil {
		status, msg := requestBodyErrorStatus(err)
		httpError(w, status, msg)
		return
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	if err == nil {
		err = validateArchive(r.Context(), data)
	}
	if err != nil {
		status, msg := requestBodyErrorStatus(err)
		httpError(w, status, msg)
		return
	}
	resp, err := s.applyArchive(r.Context(), data)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, resp)
}

// A second streaming pass uses less memory than retaining an entire
// archive of decoded Go values (including references and extra metadata).
func validateArchive(ctx context.Context, data []byte) error {
	_, err := fullexport.Read(bytes.NewReader(data), func(e syncwire.ExportEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !keyPattern.MatchString(e.RepoKey) {
			return errBadRepoKey
		}
		return memory.ValidateSyncRecord(e.Record)
	})
	return err
}

func (s *Server) applyArchive(ctx context.Context, data []byte) (syncwire.ImportResponse, error) {
	const pageSize = 200
	resp := syncwire.ImportResponse{Repos: map[string]syncwire.RepoImportStat{}}
	var key string
	var records []syncwire.Record
	flush := func() error {
		if len(records) == 0 {
			return nil
		}
		rs, err := s.storeFor(key)
		if err != nil {
			return err
		}
		page, err := rs.applyPage(ctx, records)
		if err != nil {
			return err
		}
		stat := resp.Repos[key]
		stat.Entries += len(records)
		stat.Accepted += page.Accepted
		resp.Repos[key] = stat
		resp.TotalEntries += len(records)
		resp.TotalAccepted += page.Accepted
		clear(records)
		records = records[:0]
		return nil
	}
	_, err := fullexport.Read(bytes.NewReader(data), func(e syncwire.ExportEntry) error {
		if key != e.RepoKey || len(records) == pageSize {
			if err := flush(); err != nil {
				return err
			}
		}
		key = e.RepoKey
		records = append(records, e.Record)
		return ctx.Err()
	})
	if err == nil {
		err = flush()
	}
	return resp, err
}
