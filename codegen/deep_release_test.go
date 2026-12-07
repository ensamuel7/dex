package codegen

import "testing"

func TestCodegenDeepReleaseOnlyForChains(t *testing.T) {
	out := generate(t, `enum List {
    Nil
    Cons(List, string)
}
struct Link {
    label: string
    tags: string[]
    next: Link?
}
struct Item {
    name: string
    tags: string[]
}
fn main(): void {
    let l: List = List.Cons(List.Nil, "a")
    let k: Link = Link { label: "a", tags: [], next: null }
    let it: Item = Item { name: "n", tags: [] }
    let box: Item? = it
}`)
	assertContains(t, out, "dex_release_deep(_e->u.v_Cons.f0);")
	assertContains(t, out, "dex_release(_e->u.v_Cons.f1);")
	assertContains(t, out, "dex_optbox_release_deep((*v).next);")
	assertContains(t, out, "dex_release((*v).label);")
	assertContains(t, out, "dex_release((*v).tags);")
	assertNotContains(t, out, "dex_release_deep((*v).name);")
	assertNotContains(t, out, "dex_release_deep(s->tags);")
}
