//go:build retrieval_eval

package retrieval

// EvaluationTerms reports which residual terms the passage selector
// can match in source. Each bit refers to one term in this question.
func (q Query) EvaluationTerms(text string) uint32 {
	q.explain = false
	return uint32((matcher{q, make(map[string]coverage)}).match(text))
}
