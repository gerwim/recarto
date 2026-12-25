package graph

import (
	"slices"
	"testing"
)

func TestRubyQualifiedClasses(t *testing.T) {
	wt := t.TempDir()
	const library = `module Api
  class Item
  end
end
`
	writeBumped(t, wt, "library.rb", library)
	writeBumped(t, wt, "client.rb", `class Item
end
module Other
  module Api
    class Item
    end
  end
end
module Area
  module Local
    class Item
    end
  end
  class Box < Local::Item
    def make
      Local::Item.new
    end
  end
end
class Child < ::Api::Item
  def run
    ::Api::Item.new
    ::Item.new
    Missing::Item.new
  end
end
class Unknown < Missing::Item
end
`)
	e := fromScratch(t, wt)
	check := func(api string) {
		t.Helper()
		rows, err := e.st.DB.Query(`SELECT e.kind,coalesce(n.qualified_name,'-') FROM edges e
    JOIN files f ON f.id=e.file_id LEFT JOIN nodes n ON n.id=e.dst_node_id
    WHERE f.path='client.rb' AND f.worktree=? AND (e.kind='extends' OR e.syntax='new') ORDER BY e.start_byte`, wt)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var got []string
		for rows.Next() {
			var kind, name string
			if err := rows.Scan(&kind, &name); err != nil {
				t.Fatal(err)
			}
			got = append(got, kind+" "+name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := []string{"extends Area.Local.Item", "calls Area.Local.Item", "extends " + api, "calls " + api, "calls Item", "calls -", "extends -"}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		if got := candidateTargets(t, e, "Item", "Missing"); len(got) != 0 {
			t.Errorf("external class had candidates %v", got)
		}
		if got := candidateTargets(t, e, "Item", "Api"); (api == "-" && len(got) != 0) || (api != "-" && (len(got) != 1 || got[api] != "ctor")) {
			t.Errorf("rooted class has incorrect candidates %v", got)
		}
	}
	check("Api.Item")
	for _, text := range []string{"module Api\nend\n", library} {
		writeBumped(t, wt, "library.rb", text)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if text == library {
			check("Api.Item")
		} else {
			check("-")
		}
		if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
			t.Fatalf("incremental\n%s\nclean\n%s", got, want)
		}
	}
}
