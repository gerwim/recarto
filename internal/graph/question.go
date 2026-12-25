package graph

import (
	"cmp"
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/gerwim/recarto/internal/embedding/minilm"
)

const (
	questionWindow = 12
	questionPage   = 5 // default number of locations in task context
)

// Use the same order during shortlisting and after reranking. A score
// improvement cannot move generated code ahead of handwritten results.
func compareConcepts(a, b *conceptHit) int {
	return cmp.Or(cmp.Compare(a.priority, b.priority), cmp.Compare(b.result.Score, a.result.Score))
}

// Short descriptions keep the item's purpose near its name. Repeating an
// entire signature or a long code example often dilutes the useful signal.
func questionDocument(h *conceptHit) string {
	name := strings.Join(searchWords(h.result.QualifiedName, 36), " ")
	doc := strings.Fields(h.documentation)
	if b := h.behavior; b != nil && b.coherence > 0 {
		doc = append(slices.Clone(b.near), doc...)
	}
	return strings.TrimSpace(name + " " + h.location + ". " + strings.Join(doc[:min(12, len(doc))], " "))
}

// Only the best candidates that have already passed the relevance check
// enter this pass. Its time and memory are independent of repository size.
func (e *Engine) rankQuestion(ctx context.Context, q conceptQuery, ranked []*conceptHit) error {
	model := minilm.Default()
	if model == nil {
		return nil
	}
	top := ranked[:min(questionWindow, len(ranked))]
	query, docs := e.descriptions.encode(ctx, model, q.text, top, questionDocument)
	if err := ctx.Err(); err != nil {
		return err
	}
	for i, h := range top {
		h.result.Score += similarity(query, docs[i]) * q.intent.kindWeight(h.result.Kind)
	}
	slices.SortStableFunc(top, compareConcepts)
	return nil
}

// A search and a subsequent task lookup often consider the same code.
// Cache at most 2048 immutable document vectors (~3 MiB of floats) per
// engine so multi-pass sessions do not evict earlier declarations. A
// digest covers every input to the encoder, including comments.
// Never cache prompts.
const descriptionBuckets = 2048

type descriptionCache [descriptionBuckets]atomic.Pointer[encodedDescription]

type encodedDescription struct {
	key    [sha256.Size]byte
	vector []float32
}

// Use independent 16-bit slices of the digest as alternate slots. The
// first slot is the victim if all are occupied. Readers always check
// the complete key, even when writers race to fill a slot.
const descriptionSlots = 8

func descriptionSlot(key [sha256.Size]byte, probe int) int {
	off := 2 * probe
	return int(uint16(key[off])|uint16(key[off+1])<<8) & (descriptionBuckets - 1)
}

func (c *descriptionCache) lookup(key [sha256.Size]byte) []float32 {
	for j := range descriptionSlots {
		item := c[descriptionSlot(key, j)].Load()
		if item == nil {
			break // slots fill but are never cleared
		}
		if item.key == key {
			return item.vector
		}
	}
	return nil
}

func (c *descriptionCache) remember(item *encodedDescription) {
	for j := range descriptionSlots {
		slot := descriptionSlot(item.key, j)
		if c[slot].CompareAndSwap(nil, item) {
			return
		}
		if cached := c[slot].Load(); cached != nil && cached.key == item.key {
			return
		}
	}
	c[descriptionSlot(item.key, 0)].Store(item)
}

func (c *descriptionCache) encode(ctx context.Context, model *minilm.Model, prompt string, hits []*conceptHit, document func(*conceptHit) string) ([]float32, [][]float32) {
	batch := make([]rankingText, len(hits)+1)
	batch[0].text = prompt
	for i, h := range hits {
		batch[i+1] = rankingText{text: document(h), declaration: true}
	}
	v := c.encodeBatch(ctx, model, batch)
	return v[0], v[1:]
}

// Reuse the focused query-words vector across retrieval passes within one
// request without ever storing the prompt in the shared description cache.
func (r *conceptRanker) encodeWords(ctx context.Context, cache *descriptionCache, model *minilm.Model, hits []*conceptHit, document func(*conceptHit) string) ([]float32, [][]float32) {
	if r.wordsPrompt == "" {
		r.wordsPrompt = strings.Join(r.query.words, " ")
	}
	batch := make([]rankingText, len(hits)+1)
	batch[0] = rankingText{text: r.wordsPrompt, vector: r.wordsVec}
	for i, h := range hits {
		batch[i+1] = rankingText{text: document(h), declaration: true}
	}
	v := cache.encodeBatch(ctx, model, batch)
	if r.wordsVec == nil {
		r.wordsVec = v[0]
	}
	return v[0], v[1:]
}

// By default, text is local to this request. Only declaration
// descriptions are reusable across searches.
type rankingText struct {
	text        string
	vector      []float32
	declaration bool
}

// Batch misses together with the question and any live excerpts,
// preserving input order even if only some descriptions are cached.
func (c *descriptionCache) encodeBatch(ctx context.Context, model *minilm.Model, batch []rankingText) [][]float32 {
	type missing struct {
		index int
		input int
		key   [sha256.Size]byte
	}
	result := make([][]float32, len(batch))
	if ctx.Err() != nil {
		return result
	}
	inputs := make([]string, 0, len(batch))
	pending := make([]missing, 0, len(batch))
	seen := make(map[string]int, len(batch))
	for i, item := range batch {
		if item.vector != nil {
			result[i] = item.vector
			continue
		}
		m := missing{index: i}
		if item.declaration && c != nil {
			m.key = sha256.Sum256([]byte(item.text))
			if v := c.lookup(m.key); v != nil {
				result[i] = v
				continue
			}
		}
		idx, dup := seen[item.text]
		if !dup {
			idx = len(inputs)
			seen[item.text] = idx
			inputs = append(inputs, item.text)
		}
		m.input = idx
		pending = append(pending, m)
	}
	if len(inputs) == 0 {
		return result
	}
	vecs := model.EmbedBatch(ctx, inputs)
	for _, m := range pending {
		if m.input >= len(vecs) {
			continue
		}
		v := vecs[m.input]
		result[m.index] = v
		if v != nil && c != nil && batch[m.index].declaration {
			c.remember(&encodedDescription{m.key, v})
		}
	}
	return result
}
