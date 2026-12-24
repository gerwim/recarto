package parse

import (
	"slices"
	"testing"
)

func TestWebQualifiedBases(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, path := range []string{"view.js", "view.ts", "view.tsx", "view.vue", "view.svelte"} {
		lang, _ := LangForExt(path)
		src := "class Screen extends ui /* v2 */ .core.Panel {}\nclass Local extends Widget {}"
		want := []string{"extends ui.core Panel", "extends  Widget"}
		switch lang {
		case "typescript", "tsx":
			src += "\ninterface Control extends ui.Paintable<string> {}\nclass Label implements ui . text.Draw, Sized {}"
			want = append(want, "extends ui Paintable", "implements ui.text Draw", "implements  Sized")
		case "vue", "svelte":
			src = "<script>\n" + src + "\n</script>\n"
		}
		res, err := r.ParseFile(lang, path, []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range res.Edges {
			if e.Kind == "extends" || e.Kind == "implements" {
				got = append(got, e.Kind+" "+e.Recv+" "+e.DstName)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

func TestWebImportedBaseBindings(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	src := `import * as C from "./classes"
 import type * as T from "./interfaces"
 import { API as Service, type Core as TypeNS } from "./bridge"
 import * as External from "package"
 export class Direct extends C.Parent implements T.Renderable {}
 export interface Visible extends T.Reader<number> {}
 export class Wrong extends T.Parent {}
 export class Other extends Service.Provider implements TypeNS.Reader {}
 export class Outside extends External.Parent {}
 export namespace Labels { export interface Tagged {} interface Hidden {} }
 export default class Priv {}
 type Matching = T.Item
 function use() { C(); T(); TypeNS(); }
 `
	res, err := r.ParseFile("typescript", "bindings.ts", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if !MayHaveWebBases([]byte(src)) || !slices.Equal(res.PackageNames, []string{"Direct", "Visible", "Wrong", "Other", "Outside", "Labels.Tagged"}) {
		t.Errorf("script type exports: %v", res.PackageNames)
	}
	var got []string
	for _, b := range res.ImportedBases {
		edge := res.Edges[b.Edge]
		got = append(got, b.Module+" "+b.Namespace+" "+edge.Recv+"."+edge.DstName)
	}
	want := []string{"./classes  C.Parent", "./interfaces  T.Renderable", "./interfaces  T.Reader", "./bridge API Service.Provider", "./bridge Core TypeNS.Reader"}
	if !slices.Equal(got, want) || len(res.Imported) != 0 {
		t.Errorf("bases %q want %q, calls %v", got, want, res.Imported)
	}
}

func TestWebBaseScreen(t *testing.T) {
	for _, src := range []string{
		"class C extends X.Y {}", "class C implements X.Z {}",
		"export/* label */class A {}", "export\u00a0interface B {}",
		"export abstract class C {}", "export * as UI from './file'",
		"export namespace UI { export class View {} }",
	} {
		if !MayHaveWebBases([]byte(src)) {
			t.Errorf("skipped %s", src)
		}
	}
	for _, src := range []string{"class C extends B {}", "export function f(){}", "export const A=1"} {
		if MayHaveWebBases([]byte(src)) {
			t.Errorf("unnecessary parse of %s", src)
		}
	}
}
