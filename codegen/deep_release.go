package codegen

import (
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// typeReach is what a value of some type can hold, directly or through other
// values: every type it can lead to, and whether it can lead to anything at all
// (a closure can capture any value, an interface can hold any struct).
type typeReach struct {
	types map[ast.Type]bool
	any   bool
}

// reachOf walks the type graph from t, memoised per type.
func (g *Generator) reachOf(t ast.Type) *typeReach {
	if g.reach == nil {
		g.reach = map[ast.Type]*typeReach{}
	}
	if r, ok := g.reach[t]; ok {
		return r
	}
	r := &typeReach{types: map[ast.Type]bool{}}
	g.reach[t] = r
	stack := []ast.Type{t}
	for len(stack) > 0 && !r.any {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if r.types[cur] {
			continue
		}
		r.types[cur] = true
		next, any := typeChildren(cur)
		if any {
			r.any = true
		}
		stack = append(stack, next...)
	}
	return r
}

// typeChildren is the types a value of t holds references to or embeds.
func typeChildren(t ast.Type) ([]ast.Type, bool) {
	switch {
	case ast.IsFuncType(t), ast.IsInterfaceType(t), ast.IsTypeParamType(t):
		return nil, true
	case ast.IsOptionalType(t):
		return []ast.Type{ast.OptionalInnerType(t)}, false
	case ast.IsRefType(t):
		return []ast.Type{ast.RefInnerType(t)}, false
	case ast.IsArrayType(t):
		return []ast.Type{ast.ElementType(t)}, false
	case ast.IsMapType(t):
		return []ast.Type{ast.MapKeyType(t), ast.MapValueType(t)}, false
	case ast.IsChanType(t):
		return []ast.Type{ast.ChanElemType(t)}, false
	case ast.IsTaskType(t):
		return []ast.Type{ast.TaskReturnType(t)}, false
	case ast.IsStructType(t):
		var out []ast.Type
		if def := ast.GetStructDef(t); def != nil {
			for _, f := range def.Fields {
				out = append(out, f.Type)
			}
		}
		return out, false
	case ast.IsEnumType(t):
		var out []ast.Type
		if def := ast.GetEnumDef(t); def != nil {
			for _, p := range def.Payloads {
				out = append(out, p...)
			}
		}
		return out, false
	}
	return nil, false
}

// releasesDeep reports whether a field of type field, released while
// destroying a value of type owner, can be one link of an unbounded chain and
// so must go through dex_release_deep. A closure's environment has no owner
// type (noOwner): a chain through closures runs through a function value.
func (g *Generator) releasesDeep(owner, field ast.Type) bool {
	r := g.reachOf(field)
	return r.any || owner != noOwner && r.types[owner]
}

const noOwner ast.Type = -1

// emitDestroyFields is emitReleaseVar for the body of owner's destroy hook,
// so a field that can lead back to owner is released with the depth bound.
func (g *Generator) emitDestroyFields(out *strings.Builder, prefix, name string, typ, owner ast.Type) {
	saved, savedSet := g.destroyOwner, g.inDestroy
	g.destroyOwner, g.inDestroy = owner, true
	g.emitReleaseVar(out, prefix, name, typ)
	g.destroyOwner, g.inDestroy = saved, savedSet
}

// deepSuffix is "_deep" when a release emitted now is a deep one.
func (g *Generator) deepSuffix(typ ast.Type) string {
	if g.inDestroy && g.releasesDeep(g.destroyOwner, typ) {
		return "_deep"
	}
	return ""
}
