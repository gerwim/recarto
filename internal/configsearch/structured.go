package configsearch

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Consume the token stream instead of unmarshalling into a map. Offsets
// retain both repeated keys and the exact spelling from compact JSON.
func (d *document) json() bool {
	dec := json.NewDecoder(bytes.NewReader(d.data))
	dec.UseNumber()
	if !d.jsonValue(dec, "", "", 0, 0) {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

func (d *document) jsonValue(dec *json.Decoder, scope, key string, start, depth int) bool {
	if depth > maxDepth || len(scope)+len(key) > 2*maxKey {
		return false
	}
	token, err := dec.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('{'), json.Delim('['):
		for dec.More() {
			pos := int(dec.InputOffset())
			name := ""
			if token == json.Delim('{') {
				k, err := dec.Token()
				if err != nil {
					return false
				}
				name, _ = k.(string)
				if d.data[pos] == ',' {
					pos++
				}
			}
			if !d.jsonValue(dec, child(scope, key), name, pos, depth+1) {
				return false
			}
		}
		_, err = dec.Token()
		return err == nil
	case nil:
		return true
	}
	end := int(dec.InputOffset())
	value, ok := token.(string)
	if !ok {
		_, raw, found := bytes.Cut(d.data[start:end], []byte(":"))
		if !found {
			return true
		}
		value = string(bytes.TrimSpace(raw))
	}
	// A JSON object can list data before its kind. Reject the entire
	// document so no earlier field from a Secret can survive.
	if secretObject(key, value) {
		return false
	}
	if key != "" {
		d.span(start, end, scope, key, value, scalarRole(scope, key))
	}
	return true
}

func secretObject(key, value string) bool {
	return strings.EqualFold(key, "kind") && (strings.EqualFold(value, "Secret") || strings.EqualFold(value, "SecretList"))
}

func (d *document) yaml() bool {
	dec := yaml.NewDecoder(bytes.NewReader(d.data))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return err == io.EOF
		}
		if len(doc.Content) != 0 {
			d.yamlNode(doc.Content[0], "", 0)
		}
	}
}

// A tagged value can require an application-specific decoder. An anchor
// can also carry a private name absent from the enclosing mapping.
func skipYAML(n *yaml.Node) bool {
	return n.Style&(yaml.FlowStyle|yaml.TaggedStyle) != 0 ||
		n.Anchor != "" && sensitive.MatchString(n.Anchor)
}

// Traverse syntax, never aliases, merged values or scalar text inside
// scripts. Block mappings supply complete source lines and parent keys.
func (d *document) yamlNode(n *yaml.Node, scope string, depth int) {
	if depth > maxDepth || len(scope) > maxKey || skipYAML(n) {
		return
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, v := range n.Content {
			d.yamlNode(v, scope, depth+1)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if secretObject(n.Content[i].Value, n.Content[i+1].Value) {
				return
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind != yaml.ScalarNode || len(k.Value) > maxKey || skipYAML(k) {
				continue
			}
			if v.Kind != yaml.ScalarNode {
				d.yamlNode(v, child(scope, k.Value), depth+1)
				continue
			}
			if skipYAML(v) || k.Line != v.Line || v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 || v.Tag == "!!null" {
				continue
			}
			line := d.line(k.Line)
			if v.LineComment != "" {
				line = strings.TrimSpace(strings.TrimSuffix(line, v.LineComment))
			}
			if !strings.Contains(line, v.Value) {
				continue
			}
			d.add(k.Line, line, scope, k.Value, v.Value, scalarRole(scope, k.Value))
		}
	}
}
