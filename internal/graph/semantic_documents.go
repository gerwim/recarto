package graph

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/store"
)

// The recipe covers both the pooled model and how a declaration is
// described. When either changes, queue a rebuild in a migration by
// clearing recipe and documents. Readers ignore incompatible records.
const semanticRecipe = "declaration-v1/" + embedding.ModelID

type semanticMode int

const (
	lexicalOnly semanticMode = iota
	wordSimilarity
	contextualSimilarity
)

func searchMode() semanticMode {
	switch os.Getenv("RECARTO_SEMANTIC") {
	case "0":
		return lexicalOnly
	case "fast":
		return wordSimilarity
	}
	return contextualSimilarity
}

// Use the same short, filtered fields for initial indexing, upgrades
// and question ranking. Never persist source bodies or user prompts.
func semanticText(name, qualified, location, doc string) string {
	owner := ""
	if i := lastDot(qualified); i >= 0 {
		owner = qualified[:i]
	}
	title := strings.Join(searchWords(name+" "+owner+" "+location, 16), " ")
	words := strings.Fields(doc)
	return title + ". " + strings.Join(words[:min(16, len(words))], " ")
}

func semanticKind(kind string) bool {
	switch kind {
	case "method", "function", "constructor", "binding":
		return true
	}
	return IsTypeKind(kind)
}

// Keep all compact declarations for a file together. Index updates can
// replace them atomically, even when some symbols retain their IDs.
// Each record contains an FTS rowid (8 bytes), payload length (2 bytes)
// and a compact Model2Vec document of at most 2,048 token IDs.
const documentHeader = 10

type semanticFile struct {
	path string
	data []byte
}

type semanticWriter struct {
	stmt   *sql.Stmt
	buffer embedding.Buffer
}

const storeDocuments = `UPDATE semantic_files SET recipe=?,documents=? WHERE worktree=? AND path=?`

func (w *semanticWriter) add(f *semanticFile, id int64, n *nodeRow, location string) {
	if n.isTest || !semanticKind(n.kind) {
		return
	}
	text := semanticText(n.name, n.qn, location, n.documentation)
	start := len(f.data)
	f.data = binary.LittleEndian.AppendUint64(f.data, uint64(id))
	f.data = binary.LittleEndian.AppendUint16(f.data, 0)
	f.data = w.buffer.AppendDocument(f.data, embedding.Default(), text)
	size := len(f.data) - start - documentHeader
	if size == 0 {
		f.data = f.data[:start]
		return
	}
	binary.LittleEndian.PutUint16(f.data[start+8:], uint16(size))
}

func (w *semanticWriter) write(ctx context.Context, wt string, f semanticFile) error {
	if len(f.data) == 0 {
		f.data = nil
	}
	_, err := w.stmt.ExecContext(ctx, semanticRecipe, f.data, wt, f.path)
	return err
}

const pendingDocuments = `SELECT EXISTS(SELECT 1 FROM semantic_files WHERE worktree=? AND recipe IS NULL)`

// Upgrades, edits by older binaries and indexing with semantics disabled
// leave pending files. Derive their records solely from the existing
// graph, without reopening the checkout, reparsing or journalling edits.
// Read and replace each batch on the same connection under the write lock.
// Completed batches survive cancellation and are skipped on retry.
func (e *Engine) refreshSemantic(ctx context.Context, wt string, progress Progress) (bool, error) {
	if searchMode() != contextualSimilarity {
		return false, nil
	}
	var pending bool
	if err := e.st.DB.QueryRowContext(ctx, pendingDocuments, wt).Scan(&pending); err != nil || !pending {
		return false, err
	}
	progress.Phase("Preparing semantic search")
	for pending {
		if err := e.st.WriteTx(ctx, func(c store.Conn) error {
			var err error
			pending, err = refreshSemanticBatch(ctx, c, wt)
			return err
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

func refreshSemanticBatch(ctx context.Context, c store.Conn, wt string) (bool, error) {
	const batch = 128
	stmt, err := c.PrepareContext(ctx, storeDocuments)
	if err != nil {
		return false, err
	}
	defer stmt.Close()
	w := semanticWriter{stmt: stmt}
	var files []semanticFile
	err = store.ReadRows(ctx, c, `
 WITH queue AS MATERIALIZED (
    SELECT path FROM semantic_files WHERE worktree=?1 AND recipe IS NULL
    ORDER BY path LIMIT ?2
 )
 SELECT q.path, coalesce(t.rowid,0), coalesce(n.name,''), coalesce(n.qualified_name,''),
        coalesce(n.kind,''), coalesce(t.location,''), coalesce(t.documentation,'')
 FROM queue q
 CROSS JOIN files f ON f.worktree=?1 AND f.path=q.path
 LEFT JOIN nodes n ON n.file_id=f.id AND n.is_test=0
 LEFT JOIN node_fts_rows m ON m.node_id=n.id
 LEFT JOIN nodes_fts_stem t ON t.rowid=m.fts_rowid AND t.node_id=n.id
 ORDER BY q.path,n.start_byte,n.id`, func(rows *sql.Rows) error {
		var file *semanticFile
		var skip bool
		for rows.Next() {
			var path, location string
			var n nodeRow
			var id int64
			if err := rows.Scan(&path, &id, &n.name, &n.qn, &n.kind, &location, &n.documentation); err != nil {
				return err
			}
			if file == nil || file.path != path {
				files = append(files, semanticFile{path: path})
				file = &files[len(files)-1]
				skip = isGeneratedPath(path)
			}
			if !skip && id > 0 {
				w.add(file, id, &n, location)
			}
		}
		return nil
	}, wt, batch)
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if err := w.write(ctx, wt, file); err != nil {
			return false, err
		}
	}
	return len(files) == batch, nil
}
