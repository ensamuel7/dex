package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// genJsonCall emits the json module's calls, which are polymorphic in ways a
// plain stdlib signature cannot express. Reports whether it handled the call.
func (g *Generator) genJsonCall(out *strings.Builder, e *ast.CallExpr) bool {
	// json.encode(value) — special codegen (returns const char*, needs wrapping)
	if e.Module == "json" && e.Name == "of" {
		g.genJsonValue(out, e.Args[0])
		return true
	}

	if e.Module == "json" && e.Name == "encode" {
		argType := g.typeOfExpr(e.Args[0])
		if argType == ast.TypeNull || ast.IsValueType(argType) || argType == ast.TypeString ||
			ast.IsOptionalType(argType) && !ast.IsArrayType(ast.OptionalInnerType(argType)) && !ast.IsStructType(ast.OptionalInnerType(argType)) {
			// A scalar has no encoder of its own: it is written as the
			// json.Value it converts to.
			tmp := g.nextTemp()
			res := g.nextTemp()
			out.WriteString(fmt.Sprintf("({ DexJsonValue* %s = ", tmp))
			g.genJsonValue(out, e.Args[0])
			out.WriteString(fmt.Sprintf("; DexString* %s = dex_jv_encode(%s); dex_release(%s); %s; })", res, tmp, tmp, res))
			return true
		}
		if ast.IsOptionalType(argType) {
			g.genJsonEncodeOptional(out, e.Args[0], argType)
			return true
		}
		g.genJsonEncodeToString(out, e.Args[0], argType)
		return true
	}

	// json.decode(jsonStr) — decode JSON string into a struct
	if e.Module == "json" && e.Name == "decode" {
		// json.Value target: parse the text into a document tree.
		decodeTarget := e.ResolvedType
		if ast.IsOptionalType(decodeTarget) {
			decodeTarget = ast.OptionalInnerType(decodeTarget)
		}
		if decodeTarget == ast.TypeJsonValue {
			if g.typeOfExpr(e.Args[0]) == ast.TypeJsonValue {
				// Already parsed — hand back a retained reference.
				out.WriteString("({ DexJsonValue* _jv = ")
				g.genExpr(out, e.Args[0])
				out.WriteString("; dex_retain(_jv); _jv; })")
				return true
			}
			// The parser only reads the text, so a source string that was just
			// built — json.decode(json.encode(v)) — is released after the
			// statement rather than being left behind.
			out.WriteString("dex_jv_parse_str(")
			g.genBorrowed(out, e.Args[0])
			out.WriteString(")")
			return true
		}
		// A json.Value source decoding into a struct is re-serialized so the one
		// struct decoder handles it, rather than a parallel tree-walking path.
		if g.typeOfExpr(e.Args[0]) == ast.TypeJsonValue {
			src := &ast.CallExpr{Module: "json", Name: "encode", Args: []ast.Expr{e.Args[0]}, Pos: e.Pos}
			forwarded := &ast.CallExpr{Module: "json", Name: "decode", Args: []ast.Expr{src}, ResolvedType: e.ResolvedType, Pos: e.Pos}
			g.jsonDecodeFromString(out, forwarded)
			return true
		}
		g.jsonDecodeFromString(out, e)
		return true
	}

	// db.col(rows, col) — polymorphic: dispatch by resolved return type
	return false
}

// genJsonEncodeOptional encodes a `T?` of a struct or array: the value as
// genJsonEncodeToString would, or `null` when it is absent, matching how an
// optional field encodes. The value is bound once; what it names is encoded
// through a plain local of the inner type, so every shape keeps its one
// encoder. A minted optional (a call's result) is released here, since only
// this expression ever holds it.
func (g *Generator) genJsonEncodeOptional(out *strings.Builder, arg ast.Expr, argType ast.Type) {
	inner := ast.OptionalInnerType(argType)
	opt := g.nextTemp()
	val := g.nextTemp()
	res := g.nextTemp()
	owned := g.isNewAlloc(arg)

	out.WriteString(fmt.Sprintf("({ %s %s = ", g.cType(argType), opt))
	g.genExpr(out, arg)
	out.WriteString(fmt.Sprintf("; DexString* %s; if (%s) { ", res, opt))
	if ast.IsStructType(inner) && !ast.IsArrayType(inner) {
		// A Struct? addresses the value inside its box.
		out.WriteString(fmt.Sprintf("%s %s = *%s; ", g.cType(inner), val, opt))
	} else {
		out.WriteString(fmt.Sprintf("%s %s = %s; ", g.cType(inner), val, opt))
	}
	// A named local borrows, so the encoder releases nothing of it.
	g.varTypes[val] = inner
	if ast.IsArrayType(inner) {
		g.arrVars[val] = inner
	}
	out.WriteString(fmt.Sprintf("%s = ", res))
	g.genJsonEncodeToString(out, &ast.Ident{Name: val}, inner)
	out.WriteString(fmt.Sprintf("; } else { %s = dex_string_copy_cstr(\"null\"); } ", res))
	if owned {
		var rel strings.Builder
		g.emitReleaseVar(&rel, "", opt, argType)
		out.WriteString(strings.ReplaceAll(strings.TrimRight(rel.String(), "\n"), "\n", " ") + " ")
	}
	out.WriteString(res + "; })")
}

// genJsonEncodeToString emits an expression producing a DexString* holding the
// JSON text of `arg`. Shared by json.encode and by json.Value construction, so
// there is a single definition of how each shape serializes.
func (g *Generator) jsonStructArrayEncoder(arrType ast.Type) (string, bool) {
	if !ast.IsStructArrayType(arrType) {
		return "", false
	}
	elem := ast.ElementType(arrType)
	if !ast.IsStructType(elem) {
		return "", false
	}
	return g.jsonEncoderFor(elem)
}

func (g *Generator) genJsonEncodeToString(out *strings.Builder, arg ast.Expr, argType ast.Type) {
	if argType == ast.TypeJsonValue {
		// encode borrows the document, so a freshly-built one — a literal, or the
		// result of indexing — is released once its text has been produced.
		if g.jsonValueOwned(arg) {
			tmp := g.nextTemp()
			res := g.nextTemp()
			out.WriteString(fmt.Sprintf("({ DexJsonValue* %s = ", tmp))
			g.genExpr(out, arg)
			out.WriteString(fmt.Sprintf("; DexString* %s = dex_jv_encode(%s); dex_release(%s); %s; })", res, tmp, tmp, res))
			return
		}
		out.WriteString("dex_jv_encode(")
		g.genExpr(out, arg)
		out.WriteString(")")
		return
	}
	if ast.IsMapType(argType) {
		valType := ast.MapValueType(argType)
		suffix := g.mapSuffix(argType)
		mapCType := "DexMap_" + suffix
		wrapperName := fmt.Sprintf("_dex_json_map_%s_%d", suffix, g.routeWrapperCount)
		g.routeWrapperCount++
		var w strings.Builder
		w.WriteString(fmt.Sprintf("DexString* %s(%s* _m) {\n", wrapperName, mapCType))
		w.WriteString("    const char* _r = dex_json_new();\n")
		w.WriteString("    const char* _n;\n")
		// The loop reads the entries directly, so a map still waiting on a
		// lazy fill (an http request's headers) is filled first.
		w.WriteString(fmt.Sprintf("    dex_map_%s_force(_m);\n", suffix))
		w.WriteString("    for (int _i = 0; _i < _m->cap; _i++) {\n")
		w.WriteString("        if (!_m->entries[_i].occupied) continue;\n")
		switch valType {
		case ast.TypeString:
			w.WriteString("        _n = dex_json_set(_r, _m->entries[_i].key->data, _m->entries[_i].value->data);\n")
		case ast.TypeInt:
			w.WriteString("        _n = dex_json_set_int(_r, _m->entries[_i].key->data, _m->entries[_i].value);\n")
		case ast.TypeBool:
			w.WriteString("        _n = dex_json_set_bool(_r, _m->entries[_i].key->data, _m->entries[_i].value);\n")
		case ast.TypeLong:
			w.WriteString("        _n = dex_json_set_long(_r, _m->entries[_i].key->data, _m->entries[_i].value);\n")
		case ast.TypeDouble:
			w.WriteString("        _n = dex_json_set_double(_r, _m->entries[_i].key->data, _m->entries[_i].value);\n")
		default:
			w.WriteString("        _n = _r;\n")
		}
		// Each dex_json_set* returns a new buffer and leaves the old one to
		// the caller, which is this loop: every entry leaked the text before it.
		// They hand back the old one unchanged only when malloc fails.
		w.WriteString("        if (_n != _r) free((void*)_r);\n")
		w.WriteString("        _r = _n;\n")
		w.WriteString("    }\n")
		w.WriteString("    return dex_string_from_cstr(_r);\n")
		w.WriteString("}\n")
		g.spawnWrappers.WriteString(w.String())
		out.WriteString(wrapperName + "(")
		g.genExpr(out, arg)
		out.WriteString(")")
		return
	}
	if ast.IsStructType(argType) && !ast.IsArrayType(argType) {
		if enc, ok := g.jsonEncoderFor(argType); ok {
			def := ast.GetStructDef(argType)
			tmp := g.nextTemp()
			jb := g.nextTemp()
			out.WriteString(fmt.Sprintf("({ %s %s = ", g.cType(argType), tmp))
			g.genExpr(out, arg)
			out.WriteString(fmt.Sprintf("; DexJB %s = {0}; %s(&%s, &%s); ", jb, enc, jb, tmp))
			_ = def
			out.WriteString(g.jsonArgRelease(arg, tmp, argType))
			out.WriteString(fmt.Sprintf("dex_jb_finish(&%s); })", jb))
			return
		}
		// Struct stringify: use dex_json_encode_struct
		def := ast.GetStructDef(argType)
		if jsonArgIsTemporary(arg) {
			// A returned struct is an rvalue, and C will not take its address.
			// Bind it first, and release what it owns once its text exists:
			// nothing else will, since nothing else ever names it.
			tmp := g.nextTemp()
			res := g.nextTemp()
			out.WriteString(fmt.Sprintf("({ %s %s = ", g.cType(argType), tmp))
			g.genExpr(out, arg)
			out.WriteString(fmt.Sprintf("; DexString* %s = dex_string_from_cstr(dex_json_encode_struct(&%s, %d, ", res, tmp, len(def.Fields)))
			g.genStructFieldDescs(out, argType, 0)
			out.WriteString(")); ")
			out.WriteString(g.jsonArgRelease(arg, tmp, argType))
			out.WriteString(res + "; })")
			return
		}
		out.WriteString("dex_string_from_cstr(dex_json_encode_struct(&")
		g.genExpr(out, arg)
		out.WriteString(fmt.Sprintf(", %d, ", len(def.Fields)))
		g.genStructFieldDescs(out, argType, 0)
		out.WriteString("))")
		return
	}
	// Arrays. The array's type comes from the expression rather than from a
	// variable-name lookup, so encoding the result of a call — json.encode(svc.list())
	// — works as readily as encoding a named local.
	arrType := argType
	if ident, isIdent := arg.(*ast.Ident); isIdent && !ast.IsArrayType(arrType) {
		arrType = g.arrVars[ident.Name]
	}
	if !ast.IsArrayType(arrType) {
		// Not something this function knows how to encode; the checker rejects
		// these, so emitting an empty document keeps the output valid C.
		out.WriteString(g.litRef("null"))
		return
	}

	// The value is bound to a temporary first: it may be a call, and it must be
	// evaluated exactly once and released if it was freshly built.
	owned := g.isNewAlloc(arg)
	tmp := g.nextTemp()
	res := g.nextTemp()
	out.WriteString(fmt.Sprintf("({ %s %s = ", g.cType(arrType), tmp))
	g.genExpr(out, arg)
	out.WriteString(fmt.Sprintf("; DexString* %s = ", res))

	if enc, ok := g.jsonStructArrayEncoder(arrType); ok {
		elemType := ast.ElementType(arrType)
		jb := g.nextTemp()
		out.WriteString(fmt.Sprintf("({ DexJB %s = {0}; dex_jb_raw(&%s, \"[\", 1); ", jb, jb))
		out.WriteString(fmt.Sprintf("if (%s) for (int _i = 0; _i < %s->len; _i++) { if (_i) dex_jb_raw(&%s, \",\", 1); %s(&%s, (const %s*)((char*)%s->data + (size_t)_i * %s->elem_size)); } ", tmp, tmp, jb, enc, jb, g.cType(elemType), tmp, tmp))
		out.WriteString(fmt.Sprintf("dex_jb_raw(&%s, \"]\", 1); dex_jb_finish(&%s); })", jb, jb))
	} else if ast.IsStructArrayType(arrType) {
		elemType := ast.ElementType(arrType)
		def := ast.GetStructDef(elemType)
		out.WriteString(fmt.Sprintf("dex_string_from_cstr(dex_json_stringify_struct_arr(%s, sizeof(%s), %d, ", tmp, g.cType(elemType), len(def.Fields)))
		g.genStructFieldDescs(out, elemType, 0)
		out.WriteString("))")
	} else {
		var fn string
		switch arrType {
		case ast.TypeArrayInt:
			fn = "dex_json_stringify_int"
		case ast.TypeArrayBool:
			fn = "dex_json_stringify_bool"
		case ast.TypeArrayString:
			fn = "dex_json_stringify_str"
		case ast.TypeArrayLong:
			fn = "dex_json_stringify_long"
		case ast.TypeArrayDouble:
			fn = "dex_json_stringify_double"
		case ast.TypeArrayChar:
			fn = "dex_json_stringify_char"
		}
		out.WriteString(fmt.Sprintf("dex_string_from_cstr(%s(%s))", fn, tmp))
	}

	out.WriteString("; ")
	if owned {
		out.WriteString(fmt.Sprintf("dex_release(%s); ", tmp))
	}
	out.WriteString(fmt.Sprintf("%s; })", res))
}

// jsonDecodeFromString emits a decode of JSON *text* into the call's resolved
// struct or struct-array target. json.Value targets and json.Value sources are
// handled by the caller before reaching here.
func (g *Generator) jsonDecodeFromString(out *strings.Builder, e *ast.CallExpr) {
	// Struct array target: walk the JSON array and decode each element.
	// Composed from json.c and arrays.c primitives, both of which are emitted
	// before user code whenever this expression can appear.
	arrTarget := e.ResolvedType
	checkedArr := false
	if ast.IsOptionalType(arrTarget) && ast.IsStructArrayType(ast.OptionalInnerType(arrTarget)) {
		arrTarget = ast.OptionalInnerType(arrTarget)
		checkedArr = true
	}
	if ast.IsStructArrayType(arrTarget) {
		elemType := ast.ElementType(arrTarget)
		elemCType := g.cType(elemType)
		def := ast.GetStructDef(elemType)
		cleanupFn := g.structArrayCleanupFunc(elemType)

		out.WriteString("({ const char* _jsrc = ")
		g.genStringData(out, e.Args[0])
		out.WriteString("; DexArrayStruct* _jarr = NULL; ")
		if checkedArr {
			out.WriteString("if (dex_json_is_array(_jsrc)) { ")
		} else {
			out.WriteString("{ ")
		}
		out.WriteString(fmt.Sprintf("_jarr = dex_array_struct_new(sizeof(%s), %s); ", elemCType, cleanupFn))
		out.WriteString("int _jn = dex_json_array_len(_jsrc); ")
		out.WriteString("for (int _ji = 0; _ji < _jn; _ji++) { ")
		out.WriteString("const char* _jel = dex_json_array_get_raw(_jsrc, _ji); ")
		out.WriteString(fmt.Sprintf("%s _jtmp; memset(&_jtmp, 0, sizeof(%s)); ", elemCType, elemCType))
		if checkedArr {
			out.WriteString(fmt.Sprintf("int _jok = dex_json_decode_struct_checked(_jel, &_jtmp, %d, ", len(def.Fields)))
			g.genStructFieldDescs(out, elemType, 0)
			out.WriteString("); free((void*)_jel); ")
			out.WriteString("if (!_jok) { dex_release(_jarr); _jarr = NULL; break; } ")
			out.WriteString("dex_array_struct_push(_jarr, &_jtmp); ")
		} else {
			out.WriteString(fmt.Sprintf("dex_json_decode_struct(_jel, &_jtmp, %d, ", len(def.Fields)))
			g.genStructFieldDescs(out, elemType, 0)
			out.WriteString("); free((void*)_jel); ")
			out.WriteString("dex_array_struct_push(_jarr, &_jtmp); ")
		}
		out.WriteString("} } _jarr; })")
		return
	}

	// An optional target means a checked decode: malformed JSON, or a present
	// key whose type does not fit the struct, yields NULL instead of zeroes.
	if ast.IsOptionalType(e.ResolvedType) && ast.IsStructType(ast.OptionalInnerType(e.ResolvedType)) {
		structType := ast.OptionalInnerType(e.ResolvedType)
		def := ast.GetStructDef(structType)
		innerCType := g.cType(structType)
		out.WriteString(fmt.Sprintf("({ %s* _jopt_tmp = %s((%s){0}); if (!dex_json_decode_struct_checked(", innerCType, optBoxName(ast.StructName(structType)), innerCType))
		g.genStringData(out, e.Args[0])
		out.WriteString(fmt.Sprintf(", _jopt_tmp, %d, ", len(def.Fields)))
		g.genStructFieldDescs(out, structType, 0)
		out.WriteString(")) { dex_optbox_release(_jopt_tmp); _jopt_tmp = NULL; } _jopt_tmp; })")
		return
	}
	structType := e.ResolvedType
	def := ast.GetStructDef(structType)
	cType := g.cType(structType)
	out.WriteString(fmt.Sprintf("({ %s _jobj_tmp = {0}; dex_json_decode_struct(", cType))
	g.genStringData(out, e.Args[0])
	out.WriteString(fmt.Sprintf(", &_jobj_tmp, %d, ", len(def.Fields)))
	g.genStructFieldDescs(out, structType, 0)
	out.WriteString("); _jobj_tmp; })")
	return
}

func jsonArgIsTemporary(arg ast.Expr) bool {
	switch arg.(type) {
	case *ast.CallExpr, *ast.StructLitExpr:
		return true
	}
	return false
}

func (g *Generator) jsonArgRelease(arg ast.Expr, tmp string, argType ast.Type) string {
	var rel strings.Builder
	switch e := arg.(type) {
	case *ast.CallExpr:
		if ast.NeedsRelease(argType) {
			g.emitReleaseVar(&rel, "", tmp, argType)
		}
	case *ast.StructLitExpr:
		g.releaseLitOwnedFields(&rel, tmp, e, argType)
	}
	return strings.ReplaceAll(rel.String(), "\n", " ")
}

func (g *Generator) releaseLitOwnedFields(rel *strings.Builder, path string, lit *ast.StructLitExpr, litType ast.Type) {
	def := ast.GetStructDef(litType)
	if def == nil {
		return
	}
	for i, name := range lit.FieldNames {
		ft := structFieldType(def, name)
		value := lit.FieldValues[i]
		field := path + "." + name
		if nested, ok := value.(*ast.StructLitExpr); ok && ast.IsStructType(ft) {
			g.releaseLitOwnedFields(rel, field, nested, ft)
			continue
		}
		if !ast.NeedsRelease(ft) {
			continue
		}
		if _, isCall := value.(*ast.CallExpr); isCall || g.isNewAlloc(value) {
			g.emitReleaseVar(rel, "", field, ft)
		}
	}
}
