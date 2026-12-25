package terms

import "testing"

func TestExplanationRecognizesSubordinateMechanismQuestions(t *testing.T) {
	for _, tc := range []struct {
		question string
		want     string
		explain  bool
	}{
		{
			question: "How does parsing avoid slicing a multi-byte character?",
			want:     "parsing avoid slicing a multi-byte character?",
			explain:  true,
		},
		{
			question: "When dispatching dynamic attribute calls, how does parsing avoid slicing a multi-byte character?",
			want:     "When dispatching dynamic attribute calls, parsing avoid slicing a multi-byte character?",
			explain:  true,
		},
		{
			question: "When converting a decimal under a divisor cap, how are ties broken between two fractions?",
			want:     "When converting a decimal under a divisor cap, ties broken between two fractions?",
			explain:  true,
		},
		{
			question: "When deploying to production, how do I configure the timeout?",
			want:     "When deploying to production, how do I configure the timeout?",
			explain:  false,
		},
	} {
		got, explain := Explanation(tc.question)
		if explain != tc.explain || got != tc.want {
			t.Errorf("Explanation(%q) = (%q, %v), want (%q, %v)", tc.question, got, explain, tc.want, tc.explain)
		}
	}
}
