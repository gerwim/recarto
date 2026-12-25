package terms

import "testing"

func TestRequestScopeSurvivesFocusing(t *testing.T) {
	const question = "Who calls issue()?"
	for _, q := range []string{
		question + " Exclude tests.",
		"Ignore test files, " + question,
		question + "\nPlease skip all tests.",
		"No tests. " + question,
		question + " Don't include tests.",
	} {
		if got := ParseRequest(q); !got.ExcludeTests || got.Text != question {
			t.Errorf("%q became %+v", q, got)
		}
	}
	const diagnostic = "Where is 'no matching jobs. Skip tests. Build ok' emitted?"
	if got := ParseRequest(diagnostic + " Exclude tests."); got.Text != diagnostic || !got.ExcludeTests {
		t.Errorf("confused a diagnostic with a directive: %+v", got)
	}
	for _, q := range []string{
		"Why does this build skip tests?",
		"Where is 'nothing to run. Skip tests. Build ok' emitted?",
		"Find tests for the exclusion policy.",
		"Where is SkipTests defined?",
		"Do not exclude tests.",
		"Why are there no tests?",
		"No tests failed.",
		"Where is exclude_tests.py?",
	} {
		if got := ParseRequest(q); got.ExcludeTests || got.Text != q {
			t.Errorf("misinterpreted %q as %+v", q, got)
		}
	}
}
