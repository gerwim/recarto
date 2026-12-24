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
// Cache at most 256 immutable document vectors (384 KiB of floats) per
// engine. A digest covers every input to the encoder, including comments.
// Never cache prompts.
type descriptionCache [256]atomic.Pointer[encodedDescription]

type encodedDescription struct {
	key    [sha256.Size]byte
	vector []float32
}

// Use a few independent bytes of the digest as alternate slots. The
// original slot is the victim if all are occupied. Readers always
// check the complete key, even when writers race to fill a slot.
const descriptionSlots = 8

func (c *descriptionCache) lookup(key [sha256.Size]byte) []float32 {
	for _, i := range key[:descriptionSlots] {
		item := c[i].Load()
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
	for _, i := range item.key[:descriptionSlots] {
		if c[i].CompareAndSwap(nil, item) {
			return
		}
		if cached := c[i].Load(); cached != nil && cached.key == item.key {
			return
		}
	}
	c[item.key[0]].Store(item)
}

func (c *descriptionCache) encode(ctx context.Context, model *minilm.Model, prompt string, hits []*conceptHit, document func(*conceptHit) string) ([]float32, [][]float32) {
	type missing struct {
		index int
		key   [sha256.Size]byte
	}
	docs := make([][]float32, len(hits))
	inputs := []string{prompt}
	var pending []missing
	for i, h := range hits {
		text := document(h)
		key := sha256.Sum256([]byte(text))
		if v := c.lookup(key); v != nil {
			docs[i] = v
			continue
		}
		inputs = append(inputs, text)
		pending = append(pending, missing{i, key})
	}
	v := model.EmbedBatch(ctx, inputs)
	for i, item := range pending {
		if vec := v[i+1]; vec != nil {
			docs[item.index] = vec
			c.remember(&encodedDescription{item.key, vec})
		}
	}
	return v[0], docs
}
