package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

func (g *Generator) cType(t ast.Type) string {
	switch t {
	case ast.TypeInt:
		return "int"
	case ast.TypeBool:
		return "_Bool"
	case ast.TypeString:
		return "DexString*"
	case ast.TypeLong:
		return "long"
	case ast.TypeDouble:
		return "double"
	case ast.TypeArrayInt:
		return "DexArrayInt*"
	case ast.TypeArrayBool:
		return "DexArrayBool*"
	case ast.TypeArrayString:
		return "DexArrayString*"
	case ast.TypeArrayLong:
		return "DexArrayLong*"
	case ast.TypeArrayDouble:
		return "DexArrayDouble*"
	case ast.TypeChar:
		return "unsigned char"
	case ast.TypeArrayChar:
		return "DexArrayChar*"
	case ast.TypeStringBuilder:
		return "DexStringBuilder*"
	case ast.TypeJsonValue:
		return "DexJsonValue*"
	case ast.TypeMutex:
		return "pthread_mutex_t"
	case ast.TypeVoid, ast.TypeNever:
		return "void"
	default:
		if ast.IsOptionalType(t) {
			inner := ast.OptionalInnerType(t)
			if ast.IsValueType(inner) {
				switch inner {
				case ast.TypeInt:
					return "DexOptInt"
				case ast.TypeBool:
					return "DexOptBool"
				case ast.TypeLong:
					return "DexOptLong"
				case ast.TypeDouble:
					return "DexOptDouble"
				case ast.TypeChar:
					return "DexOptChar"
				}
			}
			if ast.IsStructType(inner) {
				return "Dex_" + ast.StructName(inner) + "*"
			}
			// Heap types (string, arrays, channels, etc.) — same pointer type, NULL = absent
			return g.cType(inner)
		}
		if ast.IsHandleType(t) {
			return "DexHandle*"
		}
		if ast.IsStructArrayType(t) {
			return "DexArrayStruct*"
		}
		if ast.IsStructType(t) {
			return "Dex_" + ast.StructName(t)
		}
		if ast.IsChanType(t) || ast.IsTaskType(t) {
			return "DexChan*"
		}
		if ast.IsFuncType(t) {
			// A function value is a closure — code plus the state it carries — so
			// every one of them has the same C type. The per-signature typedef is
			// only used to cast the code pointer at a call site.
			g.funcTypedef(t)
			return "DexClosure*"
		}
		if ast.IsWeakType(t) {
			return "DexWeakRef*"
		}
		if ast.IsRefType(t) {
			inner := ast.RefInnerType(t)
			switch inner {
			case ast.TypeInt:
				return "int*"
			case ast.TypeLong:
				return "long*"
			case ast.TypeDouble:
				return "double*"
			case ast.TypeBool:
				return "_Bool*"
			case ast.TypeChar:
				return "unsigned char*"
			}
			if ast.IsStructType(inner) {
				return "Dex_" + ast.StructName(inner) + "*"
			}
		}
		if ast.IsEnumType(t) {
			// A payload-carrying enum is a refcounted tagged union, reached
			// through a pointer so a recursive variant has a finite size. A
			// plain one is still the C enum it always was.
			if ast.IsPayloadEnumType(t) {
				return "Dex_" + ast.EnumName(t) + "*"
			}
			return "Dex_" + ast.EnumName(t)
		}
		if ast.IsInterfaceType(t) {
			return "Dex_" + ast.InterfaceName(t)
		}
		if ast.IsMapType(t) {
			return "DexMap_" + g.mapSuffix(t) + "*"
		}
		return "void"
	}
}

// funcTypedef returns (and lazily registers) a typedef name for a function pointer type.
func (g *Generator) funcTypedef(t ast.Type) string {
	if name, ok := g.funcTypedefs[t]; ok {
		return name
	}
	g.funcTypedefCnt++
	name := fmt.Sprintf("DexFn_%d", g.funcTypedefCnt)
	g.funcTypedefs[t] = name
	return name
}

func (g *Generator) arrayNewFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_new"
	case ast.TypeArrayBool:
		return "dex_array_bool_new"
	case ast.TypeArrayString:
		return "dex_array_string_new"
	case ast.TypeArrayLong:
		return "dex_array_long_new"
	case ast.TypeArrayDouble:
		return "dex_array_double_new"
	case ast.TypeArrayChar:
		return "dex_array_char_new"
	default:
		return ""
	}
}

func (g *Generator) arrayPushFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_push"
	case ast.TypeArrayBool:
		return "dex_array_bool_push"
	case ast.TypeArrayString:
		return "dex_array_string_push"
	case ast.TypeArrayLong:
		return "dex_array_long_push"
	case ast.TypeArrayDouble:
		return "dex_array_double_push"
	case ast.TypeArrayChar:
		return "dex_array_char_push"
	default:
		return ""
	}
}

func (g *Generator) arrayPopFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_pop"
	case ast.TypeArrayBool:
		return "dex_array_bool_pop"
	case ast.TypeArrayString:
		return "dex_array_string_pop"
	case ast.TypeArrayLong:
		return "dex_array_long_pop"
	case ast.TypeArrayDouble:
		return "dex_array_double_pop"
	case ast.TypeArrayChar:
		return "dex_array_char_pop"
	default:
		return ""
	}
}

func (g *Generator) arrayRemoveFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_remove"
	case ast.TypeArrayBool:
		return "dex_array_bool_remove"
	case ast.TypeArrayString:
		return "dex_array_string_remove"
	case ast.TypeArrayLong:
		return "dex_array_long_remove"
	case ast.TypeArrayDouble:
		return "dex_array_double_remove"
	case ast.TypeArrayChar:
		return "dex_array_char_remove"
	default:
		return ""
	}
}

func (g *Generator) arrayContainsFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_contains"
	case ast.TypeArrayBool:
		return "dex_array_bool_contains"
	case ast.TypeArrayString:
		return "dex_array_string_contains"
	case ast.TypeArrayLong:
		return "dex_array_long_contains"
	case ast.TypeArrayDouble:
		return "dex_array_double_contains"
	case ast.TypeArrayChar:
		return "dex_array_char_contains"
	default:
		return ""
	}
}

func (g *Generator) arrayIndexOfFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_indexOf"
	case ast.TypeArrayBool:
		return "dex_array_bool_indexOf"
	case ast.TypeArrayString:
		return "dex_array_string_indexOf"
	case ast.TypeArrayLong:
		return "dex_array_long_indexOf"
	case ast.TypeArrayDouble:
		return "dex_array_double_indexOf"
	case ast.TypeArrayChar:
		return "dex_array_char_indexOf"
	default:
		return ""
	}
}

func (g *Generator) arrayReverseFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_reverse"
	case ast.TypeArrayBool:
		return "dex_array_bool_reverse"
	case ast.TypeArrayString:
		return "dex_array_string_reverse"
	case ast.TypeArrayLong:
		return "dex_array_long_reverse"
	case ast.TypeArrayDouble:
		return "dex_array_double_reverse"
	case ast.TypeArrayChar:
		return "dex_array_char_reverse"
	default:
		return ""
	}
}

func (g *Generator) arraySortAscFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_sort_asc"
	case ast.TypeArrayString:
		return "dex_array_string_sort_asc"
	case ast.TypeArrayLong:
		return "dex_array_long_sort_asc"
	case ast.TypeArrayDouble:
		return "dex_array_double_sort_asc"
	case ast.TypeArrayChar:
		return "dex_array_char_sort_asc"
	default:
		return ""
	}
}

func (g *Generator) arraySortDescFunc(t ast.Type) string {
	switch t {
	case ast.TypeArrayInt:
		return "dex_array_int_sort_desc"
	case ast.TypeArrayString:
		return "dex_array_string_sort_desc"
	case ast.TypeArrayLong:
		return "dex_array_long_sort_desc"
	case ast.TypeArrayDouble:
		return "dex_array_double_sort_desc"
	case ast.TypeArrayChar:
		return "dex_array_char_sort_desc"
	default:
		return ""
	}
}

// structArrayCleanupFunc returns the cleanup function name for a struct type, or "NULL" if no cleanup needed.
func (g *Generator) structArrayCleanupFunc(elemType ast.Type) string {
	// An interface element always needs one: it owns a box whatever the
	// concrete struct behind it turns out to be.
	if ast.IsInterfaceType(elemType) {
		return interfaceElemCleanupName(ast.InterfaceName(elemType))
	}
	// A payload enum element is a refcounted pointer the array owns, exactly
	// as an interface element owns its box.
	if ast.IsPayloadEnumType(elemType) {
		return enumElemCleanupName(ast.EnumName(elemType))
	}
	if ast.IsFuncType(elemType) {
		return "dex_closure_elem_cleanup"
	}
	def := ast.GetStructDef(elemType)
	if def == nil {
		return "NULL"
	}
	for _, f := range def.Fields {
		if ast.NeedsRelease(f.Type) {
			return "dex_cleanup_" + def.Name
		}
	}
	return "NULL"
}

// chanElemCleanup is what a channel runs on each value still in it when it is
// destroyed: one sent and never received is the channel's to release.
func (g *Generator) chanElemCleanup(t ast.Type) string {
	if t == ast.TypeVoid || ast.IsStructOptionalType(t) {
		return "NULL"
	}
	if ast.IsHeapType(t) || ast.IsHeapOptionalType(t) {
		return "dex_chan_ptr_elem_cleanup"
	}
	if ast.IsStructType(t) || ast.IsEnumType(t) || ast.IsInterfaceType(t) || ast.IsFuncType(t) {
		return g.structArrayCleanupFunc(t)
	}
	return "NULL"
}

// mapSuffix returns the suffix for map C functions (e.g. "str_int")
func (g *Generator) mapSuffix(t ast.Type) string {
	return g.mapKeySuffix(ast.MapKeyType(t)) + "_" + g.mapValSuffix(ast.MapValueType(t))
}

func (g *Generator) mapKeySuffix(t ast.Type) string {
	switch t {
	case ast.TypeString:
		return "str"
	case ast.TypeInt:
		return "int"
	default:
		return "int"
	}
}

func (g *Generator) mapValSuffix(t ast.Type) string {
	switch t {
	case ast.TypeInt:
		return "int"
	case ast.TypeBool:
		return "bool"
	case ast.TypeString:
		return "str"
	case ast.TypeLong:
		return "long"
	case ast.TypeDouble:
		return "double"
	case ast.TypeChar:
		return "char"
	default:
		return "int"
	}
}

// typeOfExpr returns the type of an expression based on available information.
func (g *Generator) typeOfExpr(expr ast.Expr) ast.Type {
	switch e := expr.(type) {
	case *ast.NullLit:
		return ast.TypeNull
	case *ast.CharLit:
		return ast.TypeChar
	case *ast.IntLit:
		return ast.TypeInt
	case *ast.FloatLit:
		return ast.TypeDouble
	case *ast.BoolLit:
		return ast.TypeBool
	case *ast.StringLit:
		return ast.TypeString
	case *ast.Ident:
		// A narrowed optional reads as its inner type inside the guarded block
		if t, ok := g.narrowedTypes[e.Name]; ok {
			return t
		}
		if t, ok := g.varTypes[e.Name]; ok {
			return t
		}
		// Check if it's a function reference
		if fn, ok := g.funcs[e.Name]; ok {
			var paramTypes []ast.Type
			for _, p := range fn.Params {
				paramTypes = append(paramTypes, p.Type)
			}
			return ast.FuncTypeOf(paramTypes, fn.ReturnType)
		}
	case *ast.CallExpr:
		if e.FieldCall {
			return ast.FuncTypeReturn(g.typeOfExpr(fieldCallee(e)))
		}
		// A json.Value method's type follows from its name. Asked before
		// ResolvedType because TypeInt is that field's zero value, so asInt() and
		// len() read as unresolved and an object literal encoded them as null.
		if t, ok := g.jsonValueMethodType(e); ok {
			return t
		}
		// A method call on a receiver expression carries its result type from the
		// checker; nothing else here can recover it.
		if e.Recv != nil && e.ResolvedType != 0 {
			return e.ResolvedType
		}
		// TypeInt is ResolvedType's zero value, so an int result reads as
		// unresolved: items[0].tags.len() was appended to a string as void.
		// An array's or string's built-in methods are typed from the receiver.
		if e.Recv != nil {
			recvType := g.typeOfExpr(e.Recv)
			if ast.IsArrayType(recvType) {
				switch e.Name {
				case "len", "indexOf":
					return ast.TypeInt
				case "contains":
					return ast.TypeBool
				case "pop":
					return ast.ElementType(recvType)
				}
			}
			if recvType == ast.TypeString {
				if t, ok := stringMethodType(e.Name); ok {
					return t
				}
			}
		}
		// Map method calls
		if e.Module != "" {
			if mapType, ok := g.mapVars[e.Module]; ok {
				switch e.Name {
				case "get":
					return ast.MapValueType(mapType)
				case "has":
					return ast.TypeBool
				case "len":
					return ast.TypeInt
				case "set", "remove", "clear":
					return ast.TypeVoid
				case "keys":
					return ast.ArrayTypeOf(ast.MapKeyType(mapType))
				case "values":
					return ast.ArrayTypeOf(ast.MapValueType(mapType))
				}
			}
			// Check field chain for map method calls (e.g., self.myMap.get("key"))
			if strings.Contains(e.Module, ".") {
				chainType := g.resolveFieldChainType(e.Module)
				if ast.IsMapType(chainType) {
					switch e.Name {
					case "get":
						return ast.MapValueType(chainType)
					case "has":
						return ast.TypeBool
					case "len":
						return ast.TypeInt
					case "set", "remove", "clear":
						return ast.TypeVoid
					case "keys":
						return ast.ArrayTypeOf(ast.MapKeyType(chainType))
					case "values":
						return ast.ArrayTypeOf(ast.MapValueType(chainType))
					}
				}
			}
		}
		// StringBuilder method calls
		if e.Module != "" && g.sbVars[e.Module] {
			switch e.Name {
			case "len":
				return ast.TypeInt
			case "toString":
				return ast.TypeString
			case "append", "clear":
				return ast.TypeVoid
			}
		}
		// String method calls reached through a field chain, e.g. cmd.action.isEmpty()
		if e.Module != "" && !g.isStringVar(e.Module) && strings.Contains(e.Module, ".") &&
			g.resolveFieldChainType(e.Module) == ast.TypeString {
			if t, ok := stringMethodType(e.Name); ok {
				return t
			}
		}
		// Array method calls, on a variable or a struct field chain
		if e.Module != "" {
			arrType, isArr := g.arrVars[e.Module]
			if !isArr && strings.Contains(e.Module, ".") {
				chainType := g.resolveFieldChainType(e.Module)
				if ast.IsArrayType(chainType) {
					arrType, isArr = chainType, true
				}
			}
			if isArr {
				switch e.Name {
				case "len", "indexOf":
					return ast.TypeInt
				case "contains":
					return ast.TypeBool
				case "pop":
					return ast.ElementType(arrType)
				case "push", "remove", "reverse", "sort":
					return ast.TypeVoid
				}
			}
		}
		if e.Module != "" && g.isStringVar(e.Module) {
			if t, ok := stringMethodType(e.Name); ok {
				return t
			}
		}
		// Constructor call returns the struct type
		if e.IsConstructor {
			return e.StructType
		}
		// Interface call: the return type comes from the interface's signature,
		// which is the only thing known about the callee here.
		if e.IsInterfaceCall {
			if def := ast.GetInterfaceDef(e.StructType); def != nil {
				for _, m := range def.Methods {
					if m.Name == e.Name {
						return m.ReturnType
					}
				}
			}
		}
		// Method call: look up flattened function return type
		if e.IsMethodCall {
			structDef := ast.GetStructDef(e.StructType)
			if structDef != nil {
				flatName := structDef.Name + "_" + e.Name
				if modName, ok := g.structModules[structDef.Name]; ok {
					flatName = modName + "_" + flatName
				}
				if fn, ok := g.funcs[flatName]; ok {
					return fn.ReturnType
				}
			}
		}
		// Polymorphic return type: db.col and http client functions use ResolvedType
		if e.ResolvedType != 0 {
			return e.ResolvedType
		}
		if e.Module != "" && g.userModules[e.Module] {
			if fn, ok := g.funcs[e.Module+"_"+e.Name]; ok {
				return fn.ReturnType
			}
		}
		if e.Module != "" {
			funcDef, ok := g.lookupFunc(e.Module, e.Name)
			if ok {
				return funcDef.ReturnType
			}
		}
		if fn, ok := g.funcs[e.Name]; ok {
			return fn.ReturnType
		}
		// Check if calling through a function-typed variable
		if t, ok := g.varTypes[e.Name]; ok && ast.IsFuncType(t) {
			return ast.FuncTypeReturn(t)
		}
	case *ast.BinaryExpr:
		if e.Op == ast.BinAdd && (g.isStringExpr(e.Left) || g.isStringExpr(e.Right)) {
			return ast.TypeString
		}
		// Comparison and logical operators return bool
		switch e.Op {
		case ast.BinEq, ast.BinNeq, ast.BinStrictEq, ast.BinStrictNeq,
			ast.BinLt, ast.BinGt, ast.BinLte, ast.BinGte,
			ast.BinAnd, ast.BinOr:
			return ast.TypeBool
		}
		// Arithmetic promotes, so the result is not the left operand's type
		// whenever the operands differ. The checker worked this out and
		// recorded both types on the node; taking the left one made
		// fmt.println(a + b) over an int and a double choose %d for a double
		// and print 0. Strict arithmetic means the operands can now only
		// differ through an adapted literal, but the answer still has to be
		// the promoted type.
		if e.HasMixedTypes {
			return ast.WiderNumericType(e.LeftType, e.RightType)
		}
		return g.typeOfExpr(e.Left)
	case *ast.UnaryExpr:
		return g.typeOfExpr(e.Operand)
	case *ast.IndexExpr:
		// Indexing a json.Value yields another json.Value at any depth, so this
		// is checked before the name-keyed array and map registries.
		if g.typeOfExpr(e.Array) == ast.TypeJsonValue {
			return ast.TypeJsonValue
		}
		if ident, ok := e.Array.(*ast.Ident); ok {
			if mapType, ok := g.mapVars[ident.Name]; ok {
				return ast.MapValueType(mapType)
			}
			if arrType, ok := g.arrVars[ident.Name]; ok {
				return ast.ElementType(arrType)
			}
		}
		// The indexed thing need not be a name: csv.split(",")[2] indexes a call's
		// result, so the element type comes from the expression's own type. The
		// name-keyed registries above stay authoritative for locals.
		if t := g.typeOfExpr(e.Array); t != 0 {
			if ast.IsMapType(t) {
				return ast.MapValueType(t)
			}
			if ast.IsArrayType(t) {
				return ast.ElementType(t)
			}
		}
	case *ast.ObjectLitExpr:
		return ast.TypeJsonValue
	case *ast.ArrayLitExpr:
		if e.AsJsonValue {
			return ast.TypeJsonValue
		}
		return ast.ArrayTypeOf(e.ElemType)
	case *ast.SliceExpr:
		if ident, ok := e.Array.(*ast.Ident); ok {
			if arrType, ok := g.arrVars[ident.Name]; ok {
				return arrType // slice returns same array type
			}
		}
		// As with indexing, the sliced thing may be an expression.
		if t := g.typeOfExpr(e.Array); ast.IsArrayType(t) {
			return t
		}
	case *ast.StructLitExpr:
		if t, ok := ast.LookupStructType(e.Name); ok {
			return t
		}
	case *ast.FieldAccessExpr:
		// A method value is a closure over the receiver, not a field read.
		if e.IsMethodValue {
			def := ast.GetStructDef(e.StructType)
			if def != nil {
				flatName := def.Name + "_" + e.Field
				if modName, ok := g.structModules[def.Name]; ok {
					flatName = modName + "_" + flatName
				}
				if flat, ok := g.funcs[flatName]; ok {
					var params []ast.Type
					for _, p := range flat.Params[1:] {
						params = append(params, p.Type)
					}
					return ast.FuncTypeOf(params, flat.ReturnType)
				}
			}
			return 0
		}
		objType := g.typeOfExpr(e.Object)
		// Unwrap ref type for field access
		if ast.IsRefType(objType) {
			objType = ast.RefInnerType(objType)
		}
		// Unwrap optional struct — narrowed access reads the inner struct's fields
		if ast.IsOptionalType(objType) && ast.IsStructType(ast.OptionalInnerType(objType)) {
			objType = ast.OptionalInnerType(objType)
		}
		if ast.IsStructType(objType) {
			def := ast.GetStructDef(objType)
			if def != nil {
				for _, f := range def.Fields {
					if f.Name == e.Field {
						return f.Type
					}
				}
			}
		}
	case *ast.SpawnExpr:
		return ast.TaskTypeOf(e.ReturnType)
	case *ast.ChannelExpr:
		return ast.ChanTypeOf(e.ElemType)
	case *ast.ReceiveExpr:
		srcType := g.typeOfExpr(e.Source)
		elem := ast.TypeVoid
		if ast.IsChanType(srcType) {
			elem = ast.ChanElemType(srcType)
		} else if ast.IsTaskType(srcType) {
			elem = ast.TaskReturnType(srcType)
		}
		if e.Timeout != nil && elem != ast.TypeVoid {
			return ast.OptionalTypeOf(elem)
		}
		if elem != ast.TypeVoid {
			return elem
		}
	case *ast.EnumAccessExpr:
		return e.EnumType
	case *ast.EnumCtorExpr:
		return e.EnumType
	case *ast.MapLitExpr:
		if e.AsJsonValue {
			return ast.TypeJsonValue
		}
		return e.MapType
	case *ast.StringInterpExpr:
		return ast.TypeString
	case *ast.MatchExpr:
		return e.Type
	case *ast.LambdaExpr:
		var paramTypes []ast.Type
		for _, p := range e.Params {
			paramTypes = append(paramTypes, p.Type)
		}
		return ast.FuncTypeOf(paramTypes, e.ReturnType)
	}
	return ast.TypeVoid
}

// widerNumericType returns the wider of two numeric types.
// Widening order: int -> long -> double
func (g *Generator) widerNumericType(a, b ast.Type) ast.Type {
	rank := map[ast.Type]int{
		ast.TypeChar:   0,
		ast.TypeInt:    1,
		ast.TypeLong:   2,
		ast.TypeDouble: 3,
	}
	if rank[a] >= rank[b] {
		return a
	}
	return b
}

func (g *Generator) intDivFunc(op ast.BinOp, t ast.Type) string {
	if op != ast.BinDiv && op != ast.BinMod {
		return ""
	}
	name := "div"
	if op == ast.BinMod {
		name = "mod"
	}
	switch t {
	case ast.TypeInt, ast.TypeChar:
		return "dex_" + name + "_int"
	case ast.TypeLong:
		return "dex_" + name + "_long"
	}
	return ""
}

// nonzeroCheckFunc names the check a divisor of type t goes through, or ""
// for a double: IEEE 754 defines x / 0.0 as an infinity and 0.0 / 0.0 as NaN,
// which Go, Rust, Java and C# all give, and stopping there left a program no
// way to make either.
func (g *Generator) nonzeroCheckFunc(t ast.Type) string {
	switch t {
	case ast.TypeLong:
		return "dex_check_nonzero_long"
	case ast.TypeDouble:
		return ""
	default:
		return "dex_check_nonzero_int"
	}
}

// jsonFieldKind returns the DexStructFieldDesc kind value for a DexLang type.
func (g *Generator) jsonFieldKind(t ast.Type) string {
	switch t {
	case ast.TypeInt:
		return "0"
	case ast.TypeBool:
		return "1"
	case ast.TypeString:
		return "2"
	case ast.TypeLong:
		return "3"
	case ast.TypeDouble:
		return "4"
	default:
		if ast.IsStructType(t) {
			return "5" // nested struct — carries its own descriptor array
		}
		return "0"
	}
}

// maxJSONStructDepth bounds nested struct descriptor emission. A struct cannot
// contain itself by value in C, so this only guards against pathological input.
const maxJSONStructDepth = 32

// genStructFieldDescs emits a C compound literal of DexStructFieldDesc describing
// every field of structType. Nested struct fields are emitted as kind 5 carrying
// their own descriptor array, so dex_json_encode_struct/dex_json_decode_struct
// can recurse into them instead of treating them as ints.
func (g *Generator) genStructFieldDescs(out *strings.Builder, structType ast.Type, depth int) {
	def := ast.GetStructDef(structType)
	cType := g.cType(structType)
	out.WriteString("(DexStructFieldDesc[]){ ")
	for i, f := range def.Fields {
		if i > 0 {
			out.WriteString(", ")
		}
		fieldOffset := fmt.Sprintf("offsetof(%s, %s)", cType, f.Name)
		if ast.IsStructType(f.Type) && depth < maxJSONStructDepth {
			sub := ast.GetStructDef(f.Type)
			out.WriteString(fmt.Sprintf("{\"%s\", %s, 5, %d, ", f.Name, fieldOffset, len(sub.Fields)))
			g.genStructFieldDescs(out, f.Type, depth+1)
			out.WriteString(", NULL, NULL}")
			continue
		}
		if f.Type == ast.TypeJsonValue {
			out.WriteString(fmt.Sprintf("{\"%s\", %s, 8, 0, NULL, dex_jv_field_enc, dex_jv_field_dec}", f.Name, fieldOffset))
			continue
		}
		if ast.IsOptionalType(f.Type) {
			kind := "7"
			inner := ast.OptionalInnerType(f.Type)
			switch {
			case inner == ast.TypeString:
				kind = "9"
			case inner == ast.TypeInt:
				kind = "10"
			case inner == ast.TypeLong:
				kind = "11"
			case inner == ast.TypeDouble:
				kind = "12"
			case inner == ast.TypeBool:
				kind = "13"
			case isJSONOptionalStruct(f.Type) && depth < maxJSONStructDepth:
				enc, dec := jsonOptionalStructCodecNames(f.Type)
				out.WriteString(fmt.Sprintf("{\"%s\", %s, 14, 0, NULL, %s, %s}", f.Name, fieldOffset, enc, dec))
				continue
			}
			out.WriteString(fmt.Sprintf("{\"%s\", %s, %s, 0, NULL, NULL, NULL}", f.Name, fieldOffset, kind))
			continue
		}
		if encFn, decFn, ok := jsonArrayCodecNames(f.Type); ok {
			out.WriteString(fmt.Sprintf("{\"%s\", %s, 6, 0, NULL, %s, %s}", f.Name, fieldOffset, encFn, decFn))
			continue
		}
		if isJSONStructArray(f.Type) && depth < maxJSONStructDepth {
			encFn, decFn := jsonStructArrayCodecNames(f.Type)
			out.WriteString(fmt.Sprintf("{\"%s\", %s, 6, 0, NULL, %s, %s}", f.Name, fieldOffset, encFn, decFn))
			continue
		}
		if ast.IsArrayType(f.Type) || ast.IsFuncType(f.Type) {
			// No codec available — kind 7 is skipped by encode and decode rather
			// than being misread as an int. A function has no JSON form at all,
			// and leaving it out is what JSON.stringify does with one.
			out.WriteString(fmt.Sprintf("{\"%s\", %s, 7, 0, NULL, NULL, NULL}", f.Name, fieldOffset))
			continue
		}
		out.WriteString(fmt.Sprintf("{\"%s\", %s, %s, 0, NULL, NULL, NULL}", f.Name, fieldOffset, g.jsonFieldKind(f.Type)))
	}
	out.WriteString(" }")
}

func (g *Generator) cBinOp(op ast.BinOp) string {
	switch op {
	case ast.BinAdd:
		return "+"
	case ast.BinSub:
		return "-"
	case ast.BinMul:
		return "*"
	case ast.BinDiv:
		return "/"
	case ast.BinMod:
		return "%"
	case ast.BinEq:
		return "=="
	case ast.BinNeq:
		return "!="
	case ast.BinStrictEq:
		return "=="
	case ast.BinStrictNeq:
		return "!="
	case ast.BinLt:
		return "<"
	case ast.BinGt:
		return ">"
	case ast.BinLte:
		return "<="
	case ast.BinGte:
		return ">="
	case ast.BinAnd:
		return "&&"
	case ast.BinOr:
		return "||"
	default:
		return "?"
	}
}

// arrayCodecSpec describes the JSON codec pair emitted for one primitive array
// element type.
type arrayCodecSpec struct {
	suffix    string // dex_array_<suffix>_new / _push
	stringify string // dex_json_stringify_<stringify>
	elemCType string
	parse     string // expression converting the element string `_el` to elemCType
}

var arrayCodecSpecs = map[ast.Type]arrayCodecSpec{
	ast.TypeArrayInt:    {"int", "int", "int", "atoi(_el)"},
	ast.TypeArrayLong:   {"long", "long", "long", "atol(_el)"},
	ast.TypeArrayDouble: {"double", "double", "double", "atof(_el)"},
	ast.TypeArrayBool:   {"bool", "bool", "_Bool", "(strcmp(_el, \"true\") == 0)"},
	ast.TypeArrayChar:   {"char", "char", "unsigned char", "(unsigned char)_el[0]"},
	ast.TypeArrayString: {"string", "str", "DexString*", ""},
}

// jsonArrayCodecNames returns the encode/decode function names for an array
// field type, and whether a codec exists for it. Struct arrays have none.
func jsonArrayCodecNames(t ast.Type) (string, string, bool) {
	spec, ok := arrayCodecSpecs[t]
	if !ok {
		return "", "", false
	}
	return "dex_jarr_enc_" + spec.suffix, "dex_jarr_dec_" + spec.suffix, true
}

// jsonStructArrayCodecNames returns the encode/decode function names for a
// struct-array field type.
func jsonStructArrayCodecNames(t ast.Type) (string, string) {
	name := ast.StructName(ast.ElementType(t))
	return "dex_jarr_enc_s_" + name, "dex_jarr_dec_s_" + name
}

func isJSONOptionalStruct(t ast.Type) bool {
	if !ast.IsOptionalType(t) {
		return false
	}
	inner := ast.OptionalInnerType(t)
	return ast.IsStructType(inner) && !ast.IsArrayType(inner)
}

func jsonOptionalStructCodecNames(t ast.Type) (string, string) {
	name := ast.StructName(ast.OptionalInnerType(t))
	return "dex_jopt_enc_s_" + name, "dex_jopt_dec_s_" + name
}

func isJSONStructArray(t ast.Type) bool {
	return ast.IsStructArrayType(t) && ast.IsStructType(ast.ElementType(t))
}

// emitArrayFieldCodecs emits one encode/decode pair per array element type that
// appears as a struct field anywhere in the program, for both primitive element
// types and struct element types.
func (g *Generator) emitArrayFieldCodecs(out *strings.Builder, program *ast.Program) {
	// These bridge the array runtime and the json module runtime, so they are
	// only valid when the json module is actually imported.
	if _, ok := g.importedModules["json"]; !ok {
		return
	}
	needed := map[ast.Type]bool{}
	var structArrs []ast.Type
	seenStructArr := map[ast.Type]bool{}
	var optStructs []ast.Type
	for _, sd := range program.Structs {
		for _, f := range sd.Fields {
			if isJSONOptionalStruct(f.Type) && !seenStructArr[f.Type] {
				seenStructArr[f.Type] = true
				optStructs = append(optStructs, f.Type)
			}
			if _, ok := arrayCodecSpecs[f.Type]; ok {
				needed[f.Type] = true
			}
			if isJSONStructArray(f.Type) && !seenStructArr[f.Type] {
				seenStructArr[f.Type] = true
				structArrs = append(structArrs, f.Type)
			}
		}
	}
	// Every codec is declared before any of them is defined.
	//
	// A struct-array codec's body embeds its element type's field
	// descriptors, and those name the codecs of that element's own array
	// fields — a `string[]` inside it, or a further struct array. The bodies
	// below are emitted in struct declaration order, which is not dependency
	// order, so a body could name a function the C compiler had not seen yet:
	// a `string[]` field on a struct reached through a struct array failed to
	// compile, because the primitive codecs are written after the struct ones.
	// Declaring all of them first settles the question rather than leaving it
	// to the order the structs happen to appear in.
	codecOrder := []ast.Type{ast.TypeArrayInt, ast.TypeArrayLong, ast.TypeArrayDouble,
		ast.TypeArrayBool, ast.TypeArrayChar, ast.TypeArrayString}
	for _, t := range codecOrder {
		if !needed[t] {
			continue
		}
		encName, decName, _ := jsonArrayCodecNames(t)
		out.WriteString(fmt.Sprintf("static const char* %s(void* _field);\n", encName))
		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field);\n", decName))
	}
	for _, t := range structArrs {
		encName, decName := jsonStructArrayCodecNames(t)
		out.WriteString(fmt.Sprintf("static const char* %s(void* _field);\n", encName))
		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field);\n", decName))
	}
	for _, t := range optStructs {
		encName, decName := jsonOptionalStructCodecNames(t)
		out.WriteString(fmt.Sprintf("static const char* %s(void* _field);\n", encName))
		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field);\n", decName))
	}
	for _, t := range optStructs {
		inner := ast.OptionalInnerType(t)
		innerCType := g.cType(inner)
		def := ast.GetStructDef(inner)
		encName, decName := jsonOptionalStructCodecNames(t)
		out.WriteString(fmt.Sprintf("static const char* %s(void* _field) {\n", encName))
		out.WriteString(fmt.Sprintf("    %s* _p = *(%s**)_field;\n", innerCType, innerCType))
		out.WriteString("    if (!_p) return NULL;\n")
		out.WriteString(fmt.Sprintf("    return dex_json_encode_struct(_p, %d, ", len(def.Fields)))
		g.genStructFieldDescs(out, inner, 0)
		out.WriteString(");\n}\n")
		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field) {\n", decName))
		out.WriteString(fmt.Sprintf("    %s _t; memset(&_t, 0, sizeof(%s));\n", innerCType, innerCType))
		out.WriteString(fmt.Sprintf("    dex_json_decode_struct(_json, &_t, %d, ", len(def.Fields)))
		g.genStructFieldDescs(out, inner, 0)
		out.WriteString(");\n")
		out.WriteString(fmt.Sprintf("    *(%s**)_field = %s(_t);\n}\n", innerCType, optBoxName(ast.StructName(inner))))
	}
	for _, t := range structArrs {
		elemType := ast.ElementType(t)
		elemCType := g.cType(elemType)
		def := ast.GetStructDef(elemType)
		encName, decName := jsonStructArrayCodecNames(t)
		cleanupFn := g.structArrayCleanupFunc(elemType)

		out.WriteString(fmt.Sprintf("static const char* %s(void* _field) {\n", encName))
		out.WriteString("    DexArrayStruct* _a = *(DexArrayStruct**)_field;\n")
		out.WriteString("    if (!_a) return NULL;\n")
		out.WriteString(fmt.Sprintf("    return dex_json_stringify_struct_arr(_a, sizeof(%s), %d, ", elemCType, len(def.Fields)))
		g.genStructFieldDescs(out, elemType, 0)
		out.WriteString(");\n}\n")

		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field) {\n", decName))
		out.WriteString(fmt.Sprintf("    DexArrayStruct* _a = dex_array_struct_new(sizeof(%s), %s);\n", elemCType, cleanupFn))
		out.WriteString("    int _n = dex_json_array_len(_json);\n")
		out.WriteString("    for (int _i = 0; _i < _n; _i++) {\n")
		out.WriteString("        const char* _el = dex_json_array_get_raw(_json, _i);\n")
		out.WriteString(fmt.Sprintf("        %s _t; memset(&_t, 0, sizeof(%s));\n", elemCType, elemCType))
		out.WriteString(fmt.Sprintf("        dex_json_decode_struct(_el, &_t, %d, ", len(def.Fields)))
		g.genStructFieldDescs(out, elemType, 0)
		out.WriteString(");\n")
		out.WriteString("        dex_array_struct_push(_a, &_t);\n")
		out.WriteString("        free((void*)_el);\n")
		out.WriteString("    }\n")
		out.WriteString("    *(DexArrayStruct**)_field = _a;\n}\n")
	}
	if len(needed) == 0 {
		return
	}
	// The same order the prototypes were written in, so output is reproducible.
	for _, t := range codecOrder {
		if !needed[t] {
			continue
		}
		spec := arrayCodecSpecs[t]
		encName, decName, _ := jsonArrayCodecNames(t)
		arrCType := g.cType(t)

		out.WriteString(fmt.Sprintf("static const char* %s(void* _field) {\n", encName))
		out.WriteString(fmt.Sprintf("    %s _a = *(%s*)_field;\n", arrCType, arrCType))
		out.WriteString("    if (!_a) return NULL;\n")
		out.WriteString(fmt.Sprintf("    return dex_json_stringify_%s(_a);\n", spec.stringify))
		out.WriteString("}\n")

		out.WriteString(fmt.Sprintf("static void %s(const char* _json, void* _field) {\n", decName))
		out.WriteString(fmt.Sprintf("    %s _a = dex_array_%s_new();\n", arrCType, spec.suffix))
		out.WriteString("    int _n = dex_json_array_len(_json);\n")
		out.WriteString("    for (int _i = 0; _i < _n; _i++) {\n")
		out.WriteString("        const char* _el = dex_json_array_get(_json, _i);\n")
		if t == ast.TypeArrayString {
			// dex_string_from_cstr takes ownership of _el, so _el must not be
			// freed here. The string it returns is +1 and push retains it again,
			// so this codec drops its own reference once the element is stored.
			out.WriteString("        DexString* _es = dex_string_from_cstr(_el);\n")
			out.WriteString(fmt.Sprintf("        dex_array_%s_push(_a, _es);\n", spec.suffix))
			out.WriteString("        dex_release(_es);\n")
		} else {
			out.WriteString(fmt.Sprintf("        dex_array_%s_push(_a, %s);\n", spec.suffix, spec.parse))
			out.WriteString("        free((void*)_el);\n")
		}
		out.WriteString("    }\n")
		out.WriteString(fmt.Sprintf("    *(%s*)_field = _a;\n", arrCType))
		out.WriteString("}\n")
	}
}

// stringMethodType is what a string method returns, for a string held in a
// variable and one reached through a field alike. The two had a list each,
// and the variable's lacked isEmpty and the other checks, so name.isEmpty()
// had no type here and an object literal encoded it as null.
func stringMethodType(name string) (ast.Type, bool) {
	switch name {
	case "len", "indexOf":
		return ast.TypeInt, true
	case "charAt":
		return ast.TypeChar, true
	case "split":
		return ast.TypeArrayString, true
	case "contains", "startsWith", "endsWith", "isAlphanumeric", "isAlpha",
		"isDigit", "isNumeric", "isWhitespace", "isEmpty",
		"containsUppercase", "containsLowercase", "containsDigit":
		return ast.TypeBool, true
	case "toLower", "toUpper", "trim", "substring", "replace":
		return ast.TypeString, true
	}
	return ast.TypeVoid, false
}
