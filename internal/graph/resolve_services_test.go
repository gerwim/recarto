package graph

import (
	"maps"
	"testing"
)

func TestCSharpServiceLookups(t *testing.T) {
	const src = `using Service=global::Domain.Outbox;
class Run {
    void Send(IServiceProvider provider, Scope scope, App app) {
        var local=provider.GetRequiredService<Service>();
        local.Flush();
        var optional = scope.ServiceProvider.GetService<Service>()!;
        optional.Flush();
        app.Services.GetRequiredService<Service>().Flush();
        var keyed=scope.ServiceProvider.GetRequiredKeyedService<Service>("default");
        keyed.Flush();
        provider.GetKeyedService<Service>(42)?.Flush();
        var db=app.Services.GetRequiredService<Context>();
        db.Queue.Flush();
        db.Values.Add(1);
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{
		"call.cs": []byte(src),
		"api.cs": []byte(`namespace Domain { public class Outbox { public void Flush(){} } }
namespace Nested.Domain { public class Outbox { public void Flush(){} } }
class Context {
    public global::Domain.Outbox Queue {get;}
    public List<int> Values {get;}
    public void Add(int x){}
}`),
	})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			reindexFile(t, e, wt, "call.cs")
		}
		for _, recv := range []string{"local", "optional", "app.Services.GetRequiredService<Service>()", "keyed", "provider.GetKeyedService<Service>(42)", "db.Queue"} {
			if got := candidateTargets(t, e, "Flush", recv); !maps.Equal(got, map[string]string{"Domain.Outbox.Flush": "typed"}) {
				t.Errorf("%s %s.Flush: %v", stage, recv, got)
			}
		}
		if got := candidateTargets(t, e, "Add", "db.Values"); len(got) != 0 {
			t.Errorf("%s unrelated Add: %v", stage, got)
		}
	}
}

func TestCSharpInferredBindingScopes(t *testing.T) {
	const src = `class Consumer {
    Step temp;
    void Run(IServiceProvider provider, object other) {
        using(var temp=provider.GetRequiredService<Middle>())temp.Run();
        temp.Run();
        { var temp=(Last)other; temp.Run(); }
        temp.Run();
        for(var temp=(new Middle()); temp.Run();){}
        temp.Run();
        using(Last temp=(Last)other){temp.Run();}
        temp.Run();
    }
}
class Step{public bool Run()=>true;}
class Last{public bool Run()=>true;}
class Middle{public bool Run()=>true;}`
	e, wt := indexedWorktree(t, map[string][]byte{"scope.cs": []byte(src)})
	for _, step := range []string{"full", "incremental"} {
		if step == "incremental" {
			reindexFile(t, e, wt, "scope.cs")
		}
		var names string
		if err := e.st.DB.QueryRow(`SELECT group_concat(name,',') FROM
(SELECT coalesce(n.parent_name,'?') name FROM edges site
 LEFT JOIN nodes n ON n.id=site.dst_node_id
 WHERE site.dst_recv='temp' AND site.dst_name='Run'
 ORDER BY site.start_byte)`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		if want := "Middle,Step,Last,Step,Middle,Step,Last,Step"; names != want {
			t.Errorf("%s %q, want %q", step, names, want)
		}
	}
}
