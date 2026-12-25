package configsearch

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

func (d *document) module() bool {
	mod, err := modfile.ParseLax("go.mod", d.data, nil)
	if err != nil {
		return false
	}
	add := func(s *modfile.Line, key, value string, kind role) {
		d.span(s.Start.Byte, s.End.Byte, "", key, value, kind)
	}
	if mod.Go != nil {
		add(mod.Go.Syntax, "go", mod.Go.Version, version)
	}
	if mod.Toolchain != nil {
		add(mod.Toolchain.Syntax, "toolchain", mod.Toolchain.Name, version)
	}
	for _, req := range mod.Require {
		add(req.Syntax, req.Mod.Path, req.Mod.Version, dependency)
	}
	return true
}

// Read project metadata as XML. A reference can name a package without
// a version, in which case another file may supply its actual constraint.
func (d *document) project() bool {
	dec := xml.NewDecoder(bytes.NewReader(d.data))
	var prop, content string
	var start int
	for {
		before := int(dec.InputOffset())
		token, err := dec.Token()
		if err != nil {
			return err == io.EOF
		}
		switch t := token.(type) {
		case xml.StartElement:
			prop, content = "", ""
			// A group name or label can identify the private scope even
			// when every field inside it has an ordinary property name.
			if sensitive.MatchString(t.Name.Local) || slices.ContainsFunc(t.Attr, func(a xml.Attr) bool {
				return sensitive.MatchString(a.Name.Local) || sensitive.MatchString(a.Value)
			}) {
				if err := dec.Skip(); err != nil {
					return false
				}
				continue
			}
			switch t.Name.Local {
			case "PackageReference", "PackageVersion":
				var pkg, constraint string
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "Include", "Update":
						pkg = a.Value
					case "Version":
						constraint = a.Value
					}
				}
				if pkg != "" && constraint != "" && len(t.Attr) == 2 {
					d.span(before, int(dec.InputOffset()), "", pkg, constraint, dependency)
				}
			default:
				if len(t.Attr) == 0 {
					prop, start = t.Name.Local, before
				}
			}
		case xml.CharData:
			if prop != "" {
				content = strings.TrimSpace(string(t))
			}
		case xml.EndElement:
			if prop == t.Name.Local && content != "" {
				d.span(start, int(dec.InputOffset()), "", prop, content, scalarRole("", prop))
			}
			prop = ""
		default:
			prop = ""
		}
	}
}

// A requirement has a package name followed by a version predicate.
// Skip includes, URLs, environment markers and editable installations.
var pythonSpec = regexp.MustCompile(`^([A-Za-z0-9._-]+)(?:\[[A-Za-z0-9_.,-]+\])?\s*([=~<>!][A-Za-z0-9~!.,*<>=+ -]+)$`)

func (d *document) requirement(n int, line, spec string) {
	if m := pythonSpec.FindStringSubmatch(spec); m != nil {
		d.add(n, line, "", m[1], m[2], dependency)
	}
}

func (d *document) assignments(f format) bool {
	scope := ""
	continued := false
	for i := range d.starts {
		n := i + 1
		line := d.line(n)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		// Heredocs can contain arbitrary lines resembling instructions.
		// Do not guess where a shell or nested heredoc ends.
		if f == container && strings.Contains(line, "<<") {
			return true
		}
		skip := continued
		continued = strings.HasSuffix(line, `\`)
		if skip || continued || len(line) > maxText {
			continue
		}
		if f == requirements {
			d.requirement(n, line, line)
			continue
		}
		body := line
		if f == container {
			end := strings.IndexAny(line, " \t")
			if end == -1 {
				continue
			}
			cmd := line[:end]
			body = strings.TrimSpace(line[end:])
			switch strings.ToUpper(cmd) {
			case "ARG", "ENV":
				// Only explicit defaults and single assignments.
			case "FROM":
				fields := strings.Fields(body)
				if len(fields) == 1 {
					d.add(n, line, "", "image", fields[0], image)
				} else if len(fields) == 3 && strings.EqualFold(fields[1], "as") {
					d.add(n, line, fields[2], "image", fields[0], image)
				}
				continue
			default:
				continue
			}
		} else if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			scope = line[1 : len(line)-1]
			continue
		}
		key, value, found := strings.Cut(body, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if strings.ContainsAny(value, " \t=") {
			continue
		}
		d.add(n, line, scope, key, value, scalarRole(scope, key))
	}
	return true
}
