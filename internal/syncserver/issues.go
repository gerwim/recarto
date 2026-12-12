package syncserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

const (
	// issueInboxDir uses a leading dot so keyPattern rejects it on every
	// /v1/repos/{key} and /v1/import path, isolating central issues from
	// ordinary memory sync.
	issueInboxDir             = ".issue-inbox"
	maxIssueWireBytes         = 1 << 20 // 1 MiB
	maxIssueDecompressedBytes = 4 << 20 // 4 MiB
)

type issueInbox struct {
	st  *store.Store
	eng *memory.Engine
}

func (s *Server) issueInbox() (*issueInbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inbox != nil {
		return s.inbox, nil
	}
	path := filepath.Join(s.dataDir, issueInboxDir, "store.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("issue inbox: %w", err)
	}
	st, err := store.Open(path, store.WithQuickCheck(context.Background()))
	if err != nil {
		return nil, fmt.Errorf("issue inbox: open store: %w", err)
	}
	s.inbox = &issueInbox{st: st, eng: memory.New(st, ledger.New(st), s.clk)}
	log.Printf("sync: opened central issue inbox")
	return s.inbox, nil
}

func issueBodyErrorStatus(err error) (int, string) {
	if errors.Is(err, errDecompressedTooLarge) {
		return http.StatusRequestEntityTooLarge, err.Error()
	}
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return http.StatusRequestEntityTooLarge, "request body exceeds limit"
	}
	return http.StatusBadRequest, "bad request body: " + err.Error()
}

func (s *Server) handlePostIssue(w http.ResponseWriter, r *http.Request) {
	body, err := gzipRequestBody(w, r, maxIssueWireBytes, maxIssueDecompressedBytes)
	if err != nil {
		code, msg := issueBodyErrorStatus(err)
		httpError(w, code, msg)
		return
	}
	defer func() { _ = body.Close() }() // closing a request body only frees it

	var occ syncwire.IssueOccurrence
	if err := json.NewDecoder(body).Decode(&occ); err != nil {
		code, msg := issueBodyErrorStatus(err)
		httpError(w, code, msg)
		return
	}
	if strings.TrimSpace(occ.OccurrenceID) == "" {
		httpError(w, http.StatusBadRequest, "occurrence_id is required")
		return
	}
	if !feedback.ValidSignalType(occ.SignalType) {
		httpError(w, http.StatusBadRequest, "signal_type must be error, quality, friction, or gap")
		return
	}
	if strings.TrimSpace(occ.Title) == "" || strings.TrimSpace(occ.Detail) == "" {
		httpError(w, http.StatusBadRequest, "title and detail are required")
		return
	}

	inbox, err := s.issueInbox()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}

	nm := occurrenceToNewMemory(occ)
	if _, err := inbox.eng.RecordFeedbackOccurrence(r.Context(), occ.OccurrenceID, nm); err != nil {
		var rej *secretfilter.RejectedError
		if errors.As(err, &rej) {
			httpError(w, http.StatusUnprocessableEntity, rej.Error())
			return
		}
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, syncwire.SubmitIssueResponse{Accepted: true})
}

// occurrenceOptionalFields maps each of memory.FeedbackOptionalKeys to its
// value in occ.
func occurrenceOptionalFields(occ syncwire.IssueOccurrence) map[string]string {
	return map[string]string{
		"severity":         occ.Severity,
		"tool":             occ.Tool,
		"repro":            occ.Repro,
		"suggested_fix":    occ.SuggestedFix,
		"source_repo_id":   occ.SourceRepoID,
		"source_repo_name": occ.SourceRepoName,
		"recarto_version":  occ.RecartoVersion,
	}
}

func occurrenceToNewMemory(occ syncwire.IssueOccurrence) memory.NewMemory {
	extra := map[string]any{
		"signal_type": occ.SignalType,
		"detail":      occ.Detail,
	}
	fields := occurrenceOptionalFields(occ)
	for _, k := range memory.FeedbackOptionalKeys {
		if v := fields[k]; v != "" {
			extra[k] = v
		}
	}

	sources := occ.SourceRepos
	if len(sources) == 0 {
		if occ.SourceRepoName != "" {
			sources = []string{occ.SourceRepoName}
		} else if occ.SourceRepoID != "" {
			sources = []string{occ.SourceRepoID}
		}
	}
	seen := make(map[string]bool, len(sources))
	var refs []memory.Ref
	for _, src := range sources {
		src = strings.TrimSpace(src)
		if src == "" || seen[src] {
			continue
		}
		seen[src] = true
		refs = append(refs, memory.Ref{Type: memory.RefTag, Value: feedback.RepoRefPrefix + src})
	}

	return memory.NewMemory{
		Kind:   memory.KindFeedback,
		Title:  occ.Title,
		Body:   occ.Title + "\n\n" + occ.Detail,
		Refs:   refs,
		Branch: "",
		Author: "mcp",
		Source: "sync",
		Extra:  extra,
	}
}
