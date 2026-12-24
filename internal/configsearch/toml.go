package configsearch

import (
	"slices"
	"strings"

	toml "github.com/pelletier/go-toml/v2/unstable"
)

// The TOML syntax API reuses node storage on each iteration. Retain
// only strings and byte ranges derived from the current expression.
func (d *document) toml() bool {
	var parser toml.Parser
	parser.Reset(d.data)
	var table string
	for parser.NextExpression() {
		n := parser.Expression()
		switch n.Kind {
		case toml.Table, toml.ArrayTable:
			table = tomlKey(n)
		case toml.KeyValue:
			d.tomlField(table, n, 0)
		}
	}
	return parser.Error() == nil
}

func tomlKey(n *toml.Node) string {
	var keys []string
	for it := n.Key(); it.Next(); {
		keys = append(keys, string(it.Node().Data))
	}
	return strings.Join(keys, ".")
}

func (d *document) tomlField(scope string, n *toml.Node, depth int) {
	if depth > maxDepth || len(scope) > maxKey {
		return
	}
	key := tomlKey(n)
	value := n.Value()
	switch value.Kind {
	case toml.InlineTable:
		for it := value.Children(); it.Next(); {
			if it.Node().Kind == toml.KeyValue {
				d.tomlField(child(scope, key), it.Node(), depth+1)
			}
		}
	case toml.Array:
		// Each requirement is projected as a standalone declaration.
		// Check the enclosing table before discarding its identity.
		if !dependencyGroup(key) || sensitive.MatchString(child(scope, key)) {
			return
		}
		for it := value.Children(); it.Next(); {
			item := it.Node()
			if item.Kind != toml.String {
				continue
			}
			line, _ := slices.BinarySearch(d.starts, int(item.Raw.Offset)+1)
			d.requirement(line, string(d.data[item.Raw.Offset:item.Raw.Offset+item.Raw.Length]), string(item.Data))
		}
	default:
		start, end := int(n.Raw.Offset), int(n.Raw.Offset+n.Raw.Length)
		d.span(start, end, scope, key, string(value.Data), scalarRole(scope, key))
	}
}
