package graph

import "testing"

func TestSearchPreservesNamesInChangeDescriptions(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"board.go":      []byte("package desk\nfunc QueueBoard() {}\nfunc RetryBatch() {}\nfunc drain() {}\n"),
		"retry.go":      []byte("package desk\nfunc RejectExpiredTickets() {}\nfunc EnqueueUnpaidSubscriptions() {}\n"),
		"retry_test.go": []byte("package desk\nfunc TestRejectExpiredTickets() {}\n"),
		"events.rs":     []byte("pub struct EventQueue; impl EventQueue { pub fn expire_pending(&self) {} }\n"),
	})
	ctx := t.Context()
	for _, tc := range []struct{ query, want string }{
		{"Keep unpaid subscriptions from reappearing after the browser refreshes QueueBoard", "QueueBoard"},
		{"Before updating the event retention policy, look at EventQueue::expire_pending().", "EventQueue.expire_pending"},
		{"Make `drain` leave the application usable during a network failure.", "drain"},
		{"Which tests cover RejectExpiredTickets?", "TestRejectExpiredTickets"},
	} {
		got, err := e.Search(ctx, wt, tc.query, "", "", 5)
		if err != nil || len(got) == 0 || got[0].QualifiedName != tc.want {
			t.Errorf("%s: got %v, %v, want %s first", tc.query, qualNames(got), err, tc.want)
		}
		seen := map[string]bool{}
		for _, hit := range got {
			if seen[hit.NodeID] {
				t.Errorf("duplicate %s in %v", hit.Name, qualNames(got))
			}
			seen[hit.NodeID] = true
		}
	}
	for _, args := range [][2]string{{"class", ""}, {"", "python"}} {
		got, err := e.Search(ctx, wt, "Show the QueueBoard implementation", args[0], args[1], 1)
		if err != nil || len(got) > 0 {
			t.Errorf("ignored filters %v: %v, %v", args, got, err)
		}
	}
	got, err := e.SearchGuided(ctx, wt, "Revisit QueueBoard before deploying", []string{"RetryBatch"}, "", "", 1)
	if err != nil || len(got) != 1 || got[0].Name != "RetryBatch" {
		t.Errorf("explicit candidate lost priority: %v, %v", qualNames(got), err)
	}
}

func TestParseTaskCallDirection(t *testing.T) {
	for _, tc := range []struct{ task, name, direction string }{
		{"Who calls Purchase?", "Purchase", "callers"},
		{"Show direct callers of flush.", "flush", "callers"},
		{"Please trace calls to Store::delete_rows() in src/store.rs", "Store.delete_rows", "callers"},
		{"Which functions invoke `checkout`?", "checkout", "callers"},
		{"Where is Store.Commit() called from?", "Store.Commit", "callers"},
		{"What invokes 读取?", "读取", "callers"},
		{"Where do we call submit_order?", "submit_order", "callers"},
		{"What methods does Payment.Run invoke?", "Payment.Run", "callees"},
		{"What does Purchase call? Keep it short.", "Purchase", "callees"},
		{"Which functions are called by my_function()?", "my_function", "callees"},
		{"List the callees of Logger.Write", "Logger.Write", "callees"},
		{"Follow calls from saveItem", "saveItem", "callees"},
	} {
		t.Run(tc.task, func(t *testing.T) {
			h := ParseTask(tc.task)
			if h.Direction != tc.direction || len(h.Names) != 1 || h.Names[0] != tc.name {
				t.Fatalf("got %+v, want %s of %s", h, tc.direction, tc.name)
			}
		})
	}
	for _, task := range []string{"Do not change any function calls", "Who calls this?", "Who calls the payment processor?", "Who calls payment providers?", "Who calls api.go?", "Who calls ../private.go?", "What does the app call on startup?", "Update the callback in startWorker", "Review CallStore in store.go", "How do I call Payment.Run?", "Does Foo.Begin call Bar.Finish?", "What would we call this function?"} {
		if h := ParseTask(task); h.Direction != "" {
			t.Errorf("%s matched %+v", task, h)
		}
	}
}

func TestDefinitionQuestionsNameOneDeclaration(t *testing.T) {
	for _, tc := range []struct{ query, name, kind string }{
		{"Where do we implement compress?", "compress", ""},
		{"Tell me where Runner lives.", "Runner", ""},
		{"Which source file defines Module?", "Module", ""},
		{"Where can I find the class Logger?", "Logger", "class"},
		{"Where is File defined?", "File", ""},
		{"Where is Flush defined?", "Flush", ""},
		{"Could you explain where retry is implemented?", "retry", ""},
		{"Where is the trait Writer declared?", "Writer", "trait"},
		{"Find the function named is", "is", "function"},
		{"Which module declares 用户?", "用户", ""},
		{"Show me the implementation of Table::clear() in src/table.rs.", "Table.clear", ""},
		{"Locate the interface named IStorage.", "IStorage", "interface"},
		{"Please give me the signature of method go.", "go", "method"},
		{"Open the class called 'Document'.", "Document", "class"},
		{"Which file contains the struct HTTP?", "HTTP", "struct"},
	} {
		h := ParseTask(tc.query)
		if !h.Definition || h.Direction != "" || h.Kind != tc.kind || len(h.Names) != 1 || h.Names[0] != tc.name {
			t.Errorf("%s matched %+v", tc.query, h)
		}
	}
	for _, query := range []string{
		"Where is it located?", "How is the code defined?", "Where is configuration loaded?",
		"Which file contains the retention policy?", "Show me the definition of a payment plan",
		"Find the method responsible for leasing workers", "Show how to implement a parser",
		"Review the implementation of TokenCache and PaymentQueue", "Open src/users.go",
		"Show me the declaration of code.go", "Find the method that calls checkout()",
	} {
		if h := ParseTask(query); h.Definition {
			t.Errorf("unexpected definition for %q: %+v", query, h)
		}
	}
}

func TestExplicitDefinitionsKeepKindsAndPathsBeforeLimit(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"first.go": []byte("package server\ntype Runner struct{}\nfunc (Runner) Start() {}\nfunc RetryBatch() {}\n"),
		"other.cs": []byte("public class Start { public Start() {} }\n"),
		"last.py":  []byte("def Start():\n    pass\ndef retry():\n    pass\n"),
	})
	ctx := t.Context()
	for _, tc := range []struct{ query, kind, file string }{
		{"Where is the class Start defined?", "class", "other.cs"},
		{"Find the function Start", "function", "last.py"},
		{"Show me the method Start.", "method", "first.go"},
		{"Which file defines the type Start?", "class", "other.cs"},
		{"Show the declaration of Start in last.py", "function", "last.py"},
		{"Show me where Runner.Start is implemented.", "method", "first.go"},
	} {
		h := ParseTask(tc.query)
		got, err := e.Search(ctx, wt, tc.query, "", "", 10)
		if err != nil || len(got) != 1 || !got[0].DefinitionMatch() || !got[0].DirectMatch() || got[0].Kind != tc.kind || got[0].Path != tc.file {
			t.Errorf("%q: got %+v, %v", tc.query, got, err)
		}
		anchored, err := e.TaskSymbols(ctx, wt, h, 1)
		if err != nil || len(anchored) != 1 || anchored[0].Kind != tc.kind || anchored[0].Path != tc.file {
			t.Errorf("%q: got task targets %+v, %v", tc.query, anchored, err)
		}
	}
	got, err := e.Search(ctx, wt, "Where is Start defined?", "function", "python", 5)
	if err != nil || len(got) != 1 || got[0].Path != "last.py" {
		t.Errorf("filters: %+v, %v", got, err)
	}
	got, err = e.Search(ctx, wt, "Where is retrying implemented?", "", "", 5)
	if err != nil || len(got) == 0 || got[0].DirectMatch() {
		t.Errorf("unresolved names should use ordinary ranking: %+v, %v", got, err)
	}
}

func TestParseTaskSkipsCLIFlagValuesAndNonCodeFilenames(t *testing.T) {
	for _, query := range []string{
		"Passing --output=file.txt splits at the equals sign when --output is registered, yet -o=file.txt leaves the token unsplit. Where does argument preprocessing split on equals?",
		"When invoked with `--config=app.go` or (--target=MyWorker), how does CLI flag parsing validate registered options?",
		"How does workspace discovery merge settings from package.json, Cargo.toml, config.yaml and notes.txt?",
		"Why does exporting report.csv or README.md strip trailing blank lines?",
	} {
		h := ParseTask(query)
		if len(h.Names) != 0 || len(h.Files) != 0 || !h.AllowsSuggestions(query) {
			t.Errorf("ParseTask(%q) = %+v, AllowsSuggestions=%v; want no extracted names/files and suggestions allowed",
				query, h, h.AllowsSuggestions(query))
		}
	}

	// Real qualified identifiers, assignments, method names that share archive/log/json
	// spellings, and explicit backtick-quoted subjects must remain intact.
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"How does Iterator.zip handle unequal lengths?", "Iterator.zip"},
		{"Why does mu.lock block during shutdown?", "mu.lock"},
		{"Where do we wrap console.log or resp.json()?", "console.log"},
		{"When x=Foo.Bar or x-y=Pool.Drain runs, what resets the cursor?", "Foo.Bar"},
		{"In the ASP.NET Core validator, how are addresses checked?", "ASP.NET"},
		{"Make `file.txt` match the fixture table.", "file.txt"},
	} {
		h := ParseTask(tc.query)
		if len(h.Names) == 0 || h.Names[0] != tc.want {
			t.Errorf("ParseTask(%q).Names = %v, want leading %q", tc.query, h.Names, tc.want)
		}
	}
}
