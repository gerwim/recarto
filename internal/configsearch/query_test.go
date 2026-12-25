package configsearch

import (
	"slices"
	"strings"
	"testing"
)

func TestPlans(t *testing.T) {
	for _, question := range []string{
		"How does version range parsing and testing work?",
		"Which method sets the default message timeout?",
		"What does ParseVersion return?",
		"Where does the token comparison happen?",
		"Who calls Commit?",
		"What if the version parser fails?",
		"Where is RedisClient defined?",
		"How is a release tag compared?",
		"Which configuration settings does the parser ignore?",
		"What is the version of the API response object?",
		"How do authorization dependencies work?",
		"Why is the pipeline restoring stale dependencies?",
		"What happens when dependencies cannot be resolved?",
		"Where is the dependency graph cached?",
		"Why is the first message pinned?",
		"Where is 'no matching version' raised?",
		"Find where SERVER_PORT is set except in the worker.",
		"Show all pinned memories",
	} {
		if q, ok := Plan(question); ok && q.Required {
			t.Errorf("%q must retain code search: %+v", question, q)
		}
	}
	for _, question := range []string{
		"Where is the image tag pinned?",
		"Which Node version runs on CI?",
		"Show the value of CONNECT_TIMEOUT in defaults.yaml",
		"Where is SEND_TIMEOUT configured?",
		"What is the declared foo-bar dependency in package.json?",
		"What Rust version is required in Cargo.toml?",
		"Where is the pocket dependency?",
		"Which version of harbor do the CLI and the server use?",
	} {
		if _, ok := Plan(question); !ok {
			t.Errorf("no configuration plan for %q", question)
		}
	}
}

func TestReaderWithoutManifestIsTentative(t *testing.T) {
	q, ok := Plan("Which function reads LOG_PATH?")
	if !ok || q.Required || !q.Readers {
		t.Errorf("expected a tentative reader lookup: %+v, %v", q, ok)
	}
	for _, text := range []string{"Which function reads LogPath?", "What does LOG_PATH return?", "Read LOG_PATH"} {
		if q, ok := Plan(text); ok {
			t.Errorf("%s unexpectedly diverted to settings: %+v", text, q)
		}
	}
}

func TestProcessVerbsAreNotSettingRequests(t *testing.T) {
	for _, task := range []string{
		"How does a gateway find a backend port if the port is busy?",
		"Please explain how workers check the environment after startup.",
	} {
		if q, ok := Plan(task); ok {
			t.Errorf("%s unexpectedly diverted to settings: %+v", task, q)
		}
	}
	for _, task := range []string{
		"Find the backend port configured for a gateway.",
		"How does a gateway find BACKEND_PORT in the environment?",
		"How does a gateway find a backend port in app.yaml?",
	} {
		if _, ok := Plan(task); !ok {
			t.Errorf("%s missed an explicit request", task)
		}
	}
}

func TestPreferDeclarationsThatMatchScopeAndAction(t *testing.T) {
	type file struct{ name, content string }
	inputs := []file{
		{"app/Dockerfile.runner", "ARG READER_VERSION=22.3\nARG READER_UI_VERSION=12.3\n"},
		{"app/Dockerfile.server", "ARG READER_VERSION=2.1\nARG STALE_READER_VERSION=22\n"},
		{"demo/Dockerfile", "ARG READER_VERSION=0.1.2\n"},
		{"Containerfile", "FROM\tlocal/metal:2 AS compile\nFROM minimal:4 AS service\n"},
		{"lib/Cargo.toml", "[dependencies]\npocket-ui = '1.0'\npocket = { version = '2.0', features=['macros'] }\n"},
		{".github/workflows/test.yml", "steps:\n- uses: tools/upload@v2\n- uses: other/upload@v1\n"},
		{"net/env.yaml", "backend:\n  rate_limit: 99\nfrontend:\n  rate_limit: 3\n"},
		{"schema.yaml", "responses:\n  example:\n    send_window: 1024\n"},
		{"package.json", `{"devDependencies":{"@gateway/backend-tools":"^0.2.0"}}`},
	}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"Where is READER_VERSION pinned?", []string{"ARG READER_VERSION=22.3", "ARG READER_VERSION=2.1"}},
		{"What version of reader is pinned for the server?", []string{"ARG READER_VERSION=2.1"}},
		{"Which Reader version ships in the runner Dockerfile?", []string{"ARG READER_VERSION=22.3"}},
		{"What version of reader is in demo/Dockerfile?", []string{"ARG READER_VERSION=0.1.2"}},
		{"Where is READER_VERSION set in app/Dockerfile.old?", nil},
		{"Where is the pocket dependency?", []string{`version = '2.0'`}},
		{"What version of pocket do we depend on?", []string{"version = '2.0'"}},
		{"Which service image is configured in ./Containerfile?", []string{"FROM minimal:4 AS service"}},
		{"Which tools/upload tag do we use?", []string{"- uses: tools/upload@v2"}},
		{"What version of pocket do we use in the Rust crate?", []string{"version = '2.0'"}},
		{"Which version of tools/upload do we use?", []string{"- uses: tools/upload@v2"}},
		{"Where is the rate limit configured for backend?", []string{"rate_limit: 99"}},
		{"What is the value of frontend.rate_limit in net/env.yaml?", []string{"rate_limit: 3"}},
		{"Show the rate limit in ../net/env.yaml", nil},
		{"Where is throttle_limit set in net/env.yaml?", nil},
		{"Where is the default send window chosen?", nil},
		{"What is the default send window in the example?", []string{"send_window: 1024"}},
		{"What is the default send window in schema.yaml?", []string{"send_window: 1024"}},
		{"Where is SEND_WINDOW configured?", []string{"send_window: 1024"}},
		{"Which gateway backend dependency is pinned?", []string{`"@gateway/backend-tools":"^0.2.0"`}},
	} {
		q, ok := Plan(tc.q)
		if !ok {
			t.Errorf("missed %s", tc.q)
			continue
		}
		for range 2 {
			s := q.Select(5)
			for _, f := range inputs {
				if _, ok := q.FilePriority(f.name); ok {
					s.Consider(f.name, []byte(f.content))
				}
			}
			rows, more := s.Matches()
			var got []string
			for _, r := range rows {
				got = append(got, r.Text)
			}
			slices.Sort(tc.want)
			slices.Sort(got)
			if more || !slices.Equal(got, tc.want) {
				t.Errorf("%s: got %q want %q", tc.q, got, tc.want)
			}
			slices.Reverse(inputs)
		}
	}
}

func TestDoNotSurfacePrivateConfiguration(t *testing.T) {
	for _, path := range []string{".env", ".env.local", ".env.private.json", ".env.local.yaml", "home/.env.production", "secrets/app.json", "tmp/credentials.ini", "key.properties", "settings.secret.yml"} {
		q, _ := Plan("What is the port in " + path + "?")
		if _, ok := q.FilePriority(path); ok {
			t.Errorf("%s is not eligible", path)
		}
	}
	for _, tc := range []struct{ name, content string }{
		{"client.yml", "credentials:\n  client: 991\n"},
		{"service.json", `{"data":{"port":"1234"},"kind":"Secret"}`},
		{"service.json", `{"items":[{"kind":"Secret","data":{"port":"1234"}}]}`},
		{"service.yml", "kind: SecretList\nitems:\n  - port: 33\n"},
		{"service.yml", "kind: Secret\ndata:\n  keyData: 9\n"},
		{"env.toml", "[service.private_key]\ncount=12\n"},
		{"client.json", `{"accessKey":"unused","nested":{"clientSecret":"demo"}}`},
		{"sample.env.example", "AUTH_TOKEN=example\nPASSWORD=example\n"},
		{"config.ini", "connection_string = abc\n"},
		{"Dockerfile", "ARG AUTH_TOKEN=dummy\nENV WORKER_PASSWORD=demo\n"},
		{"client.yml", "settings:\n  - name: DATABASE_PASSWORD\n    value: example\n"},
		{"config.json", `{"name":"CLIENT_SECRET","value":"demo"}`},
	} {
		if rows, _ := parse(tc.name, []byte(tc.content)); len(rows) > 0 {
			t.Errorf("%s: %d unguarded fields", tc.name, len(rows))
		}
	}
	q, ok := Plan("Where is MAX_COUNT set in app.json?")
	if !ok {
		t.Fatal("missing explicit question")
	}
	s := q.Select(2)
	s.Consider("app.json", []byte(`{"MAX_COUNT":42,"accessKey":"unused"}`))
	got, _ := s.Matches()
	if len(got) != 1 || strings.Contains(got[0].Text, "unused") {
		t.Fatal("a visible value must not reveal a neighbour")
	}
}

func TestExplicitRootIsNotABasename(t *testing.T) {
	for _, name := range []string{"Dockerfile", "Cargo.toml", "settings.json"} {
		q, ok := Plan("What version is pinned in ./" + name + "?")
		_, root := q.FilePriority(name)
		_, nested := q.FilePriority("examples/" + name)
		if !ok || !root || nested {
			t.Errorf("%s matched root=%t nested=%t", name, root, nested)
		}
	}
}

func TestDiscoveryIsNarrowOnlyWhenAllPathsAreQualified(t *testing.T) {
	for _, tc := range []struct {
		files string
		want  []string
	}{
		{"./package.json and client/package.json", []string{"package.json", "client/package.json"}},
		{"./lib/Cargo.toml and lib/Cargo.toml", []string{"lib/Cargo.toml"}},
		{"go.mod and tools/go.mod", nil},
		{"./app.yml and ../app.yml", nil},
		{"global.json", nil},
		{"Dockerfile", nil},
	} {
		q, ok := Plan("Which version of the client is pinned in " + tc.files + "?")
		if !ok || !slices.Equal(q.ExactPaths(), tc.want) {
			t.Errorf("paths for %s = %v, want %v", tc.files, q.ExactPaths(), tc.want)
		}
	}
}
