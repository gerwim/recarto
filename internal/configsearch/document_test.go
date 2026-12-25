package configsearch

import (
	"strings"
	"testing"
)

func TestDeclarationsUseOriginalBytes(t *testing.T) {
	for _, tc := range []struct {
		file, source, scope, key, text string
		line                           int
		kind                           role
	}{
		{"build/Containerfile.web", "# OLD=3\nARG INDEX_VERSION=0.2.0\nARG INDEX_VERSION\n", "", "INDEX_VERSION", "ARG INDEX_VERSION=0.2.0", 2, version},
		{"deploy.Dockerfile", "FROM base/lang:3.1 AS build", "build", "image", "FROM base/lang:3.1 AS build", 1, image},
		{"Dockerfile", "ENV PORT=7342", "", "PORT", "ENV PORT=7342", 1, setting},
		{"settings.env.example", "# Demo\nexport WORKERS=4", "", "WORKERS", "export WORKERS=4", 2, setting},
		{"tool.ini", "[export]\r\nsize = 19\r\n", "export", "size", "size = 19", 2, setting},
		{"service.properties", "service.delay=250", "", "service.delay", "service.delay=250", 1, setting},
		{"go.mod", "module portal\ngo 1.24.0\nrequire (\n example.org/my/lib v0.2.1 // indirect\n)\n", "", "example.org/my/lib", "example.org/my/lib v0.2.1", 4, dependency},
		{"go.mod", "module portal\ngo 1.24.0\n", "", "go", "go 1.24.0", 2, version},
		{"scripts/requirements-dev.txt", "foo[docs]==2.1.1", "", "foo", "foo[docs]==2.1.1", 1, dependency},
		{"package.json", "{\r\n  \"name\": \"station\",\r\n  \"dependencies\": {\"@team/core\": \"^3.2.0\", \"z\":\"4\"}\r\n}", "dependencies", "@team/core", `"@team/core": "^3.2.0"`, 3, dependency},
		{"env.json", "{\n \"other\": null,\n \"limits\": {\n  \"rows\": 42,\n  \"columns\": 8\n }\n}", "limits", "columns", `"columns": 8`, 5, setting},
		{"config.yaml", "---\r\nservice:\r\n  port: 4321 # use this\r\n", "service", "port", "port: 4321", 3, setting},
		{"publish.yml", "steps:\n  - uses: actions/checkout@v4\n", "steps", "uses", "- uses: actions/checkout@v4", 2, dependency},
		{"Cargo.toml", "[dependencies]\nspin = { version = \"0.7\", features = [\"net\"] }\n", "dependencies.spin", "version", `version = "0.7"`, 2, version},
		{"Cargo.toml", "[workspace.dependencies]\nspin = '0.7'\n", "workspace.dependencies", "spin", "spin = '0.7'", 2, dependency},
		{"job.toml", "[jobs]\ncount = 310 # note", "jobs", "count", "count = 310", 2, setting},
		{"pyproject.toml", "[project]\ndependencies = [\n 'dock>=3.0,<5',\n]", "", "dock", "'dock>=3.0,<5'", 3, dependency},
		{"Tool.fsproj", "<Project>\n <PackageReference Include=\"Team.Core\" Version=\"3.4.0\" />\n</Project>", "", "Team.Core", `<PackageReference Include="Team.Core" Version="3.4.0" />`, 2, dependency},
		{"lib.csproj", "<Project><TargetFramework>net9.0</TargetFramework></Project>", "", "TargetFramework", "<TargetFramework>net9.0</TargetFramework>", 1, setting},
	} {
		t.Run(tc.file+"/"+tc.key, func(t *testing.T) {
			rows, ok := parse(tc.file, []byte(tc.source))
			for _, row := range rows {
				if !strings.Contains(strings.Split(tc.source, "\n")[row.line-1], row.text) {
					t.Fatalf("row not in its line: %+v", row)
				}
				if row.key == tc.key && row.line == tc.line && row.text == tc.text && row.role == tc.kind && row.scope == tc.scope && ok {
					return
				}
			}
			t.Errorf("want %q line %d, got %+v (valid=%t)", tc.text, tc.line, rows, ok)
		})
	}
}

func TestDoNotInterpretDataOrReferencesAsDeclarations(t *testing.T) {
	for _, tc := range []struct{ file, text string }{
		{"Dockerfile", "ARG PORT\nRUN echo ARG PORT=19\n# ENV OLD=43\nENV PORT=$DYNAMIC\n"},
		{"Dockerfile", "RUN echo \\\nARG PORT=45\n"},
		{"Dockerfile", "RUN <<EOF\nARG DATA=312\nEOF\n"},
		{"Dockerfile", "ENV MAX=3 MIN=1"},
		{"config.yml", "run: |\n  PORT=31\n  port: 90"},
		{"doc.yaml", "service: {port: 3, note: value}"},
		{"a.json", `{"items": [{"text": "PORT=31"}]}`},
		{"a.json", `{"port": 32, "invalid"}`},
		{"a.toml", "readme = '''{}\nport = 80\n'''"},
		{"a.props", "<Project><!-- <Version>3.1</Version> --></Project>"},
		{"requirements.txt", "package @ https://example.com/artifact\n-r base.txt"},
		{"go.mod", "module a\n// require fake v1.2.0"},
		{"application.properties", "port=\x00junk"},
	} {
		if got, _ := parse(tc.file, []byte(tc.text)); len(got) > 0 {
			t.Errorf("%s: unexpected declarations %+v", tc.file, got)
		}
	}
}

func TestPrivateContainersCannotExposeOrdinaryChildNames(t *testing.T) {
	for _, tc := range []struct {
		name, input string
	}{
		{"build.props", `<Project>
<Credentials><Group><Region>private</Region></Group></Credentials>
<PropertyGroup Label="api_keys"><Region>private</Region></PropertyGroup>
<Region>public</Region>
</Project>`},
		{"pyproject.toml", `[credentials]
dependencies = ["private==42"]
[project]
region = "public"`},
		{"app.yml", `store: &credentials
  region: private
location: !vault private
name: &auth_token private
region: public`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, ok := parse(tc.name, []byte(tc.input))
			if !ok || len(rows) != 1 || !strings.EqualFold(rows[0].key, "region") || !strings.Contains(rows[0].text, "public") {
				t.Fatalf("want only the public sibling, got %d declarations, parsed=%v", len(rows), ok)
			}
		})
	}
}
