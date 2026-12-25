package graph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

// BenchmarkBuildFileGraph isolates graph assembly from parsing and SQLite.
// Generated clients often contain thousands of methods in a single type.
func BenchmarkBuildFileGraph(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var src strings.Builder
			var res parse.Result
			src.WriteString("class Client {\n")
			res.Symbols = append(res.Symbols, parse.Symbol{Name: "Client", Kind: "class"})
			for i := range n {
				start := uint(src.Len())
				name := fmt.Sprintf("Send%d", i)
				fmt.Fprintf(&src, "void %s(Conn c) { c.Open(); c.Close(); }\n", name)
				res.Symbols = append(res.Symbols, parse.Symbol{Name: name, Kind: "method", StartByte: start, EndByte: uint(src.Len() - 1)})
				res.Edges = append(res.Edges, parse.Edge{Kind: "calls", DstName: "Open", Recv: "c", StartByte: start + 24}, parse.Edge{Kind: "calls", DstName: "Close", Recv: "c", StartByte: start + 34})
				res.Bindings = append(res.Bindings, parse.TypeBinding{Name: "c", TypeName: "Conn", StartByte: start + 12})
			}
			src.WriteString("}\n")
			res.Symbols[0].EndByte = uint(src.Len() - 1)
			code := []byte(src.String())
			b.ReportAllocs()
			for b.Loop() {
				if _, err := buildFileGraph("Client.cs", code, res); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
