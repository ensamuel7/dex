package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/stdlib"
)

func (g *Generator) genCallExpr(out *strings.Builder, e *ast.CallExpr) {
	if e.FieldCall {
		g.genFieldCall(out, e)
		return
	}

	// json.Value method calls: v.asInt(), v.has("k"), etc. A named receiver is
	// normalised into a receiver expression so both spellings take one path.
	if e.Recv != nil && g.typeOfExpr(e.Recv) == ast.TypeJsonValue {
		if g.genJsonValueMethodExpr(out, e.Recv, e.Name, e.Args, e.ResolvedType) {
			return
		}
	}
	// Any other expression receiver is materialised into a temporary and
	// forwarded to the named-receiver path below. See gen_call_recv.go.
	if g.genExprReceiverCall(out, e) {
		return
	}
	if e.Recv == nil && e.Module != "" {
		// A plain variable, or a dotted field path such as msg.payload.
		recvType := g.varTypes[e.Module]
		if recvType != ast.TypeJsonValue && strings.Contains(e.Module, ".") {
			recvType = g.resolveFieldChainType(e.Module)
		}
		if recvType == ast.TypeJsonValue {
			recv := &ast.Ident{Pos: e.Pos, Name: e.Module}
			if g.genJsonValueMethodExpr(out, recv, e.Name, e.Args, e.ResolvedType) {
				return
			}
		}
	}

	// StringBuilder constructor
	if e.Name == "StringBuilder" && e.Module == "" && !e.IsConstructor {
		out.WriteString("dex_sb_new()")
		return
	}

	// Constructor call: emit struct literal from positional args
	if e.IsConstructor {
		structDef := ast.GetStructDef(e.StructType)
		out.WriteString(fmt.Sprintf("(Dex_%s){ ", structDef.Name))
		for i, cp := range structDef.ConstructorParams {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(fmt.Sprintf(".%s = ", cp.Name))
			if ast.IsRefType(cp.Type) {
				argType := g.typeOfExpr(e.Args[i])
				if !ast.IsRefType(argType) {
					out.WriteString("&")
					g.genExpr(out, e.Args[i])
				} else if ident, ok := e.Args[i].(*ast.Ident); ok && isPrimitiveRef(argType) {
					out.WriteString(ident.Name)
				} else {
					g.genExpr(out, e.Args[i])
				}
			} else if ast.IsStructOptionalType(cp.Type) {
				g.genOptionalStructOwned(out, e.Args[i], cp.Type)
			} else if ast.IsInterfaceType(cp.Type) && !ast.IsInterfaceType(g.typeOfExpr(e.Args[i])) {
				g.genInterfaceValue(out, e.Args[i], cp.Type)
			} else {
				g.genExpr(out, e.Args[i])
			}
		}
		out.WriteString(" }")
		return
	}

	// Interface method call: through the vtable the value carries.
	if e.IsInterfaceCall {
		g.genInterfaceCall(out, e)
		return
	}

	// Method call: emit flattened function with instance as first arg
	if e.IsMethodCall {
		structDef := ast.GetStructDef(e.StructType)
		flatName := structDef.Name + "_" + e.Name
		// Check if struct belongs to a user module (needs module prefix)
		if modName, ok := g.structModules[structDef.Name]; ok {
			flatName = modName + "_" + flatName
		}
		out.WriteString(flatName)
		out.WriteString("(")
		// self is a pointer, so a value instance has its address taken and one
		// that is already a reference is passed straight through.
		instanceType := g.resolveFieldChainType(e.Module)
		if !ast.IsRefType(instanceType) && !ast.IsOptionalType(instanceType) {
			out.WriteString("&")
		}
		// Rendered rather than written through: the receiver may be a dotted
		// path — self.reg.attach(..) — and each step is '.' or '->' depending on
		// whether that step is a reference. Emitting the Dex spelling verbatim
		// happened to be valid C only while every receiver was a value.
		if strings.Contains(e.Module, ".") {
			out.WriteString(g.fieldChainC(e.Module))
		} else {
			out.WriteString(e.Module) // the instance variable name
		}
		var methodParams []ast.Param
		for i := range structDef.Methods {
			if structDef.Methods[i].Name == e.Name {
				methodParams = structDef.Methods[i].Params
				break
			}
		}
		for i, arg := range e.Args {
			out.WriteString(", ")
			if i < len(methodParams) {
				g.genParamArg(out, arg, methodParams[i].Type)
				continue
			}
			// A method borrows its arguments just as a free function does, so an
			// argument built on the spot is released once the statement ends.
			g.genBorrowed(out, arg)
		}
		out.WriteString(")")
		return
	}

	// User module call: emit prefixed function name.
	// A local or global of the same name shadows the module — `items.push(x)`
	// on a variable called items is a method call, not a call into a module
	// that happens to share the name.
	_, shadowedByVar := g.varTypes[e.Module]
	if e.Module != "" && g.userModules[e.Module] && !shadowedByVar {
		out.WriteString(e.Module + "_" + e.Name)
		out.WriteString("(")
		modFn, hasModFn := g.funcs[e.Module+"_"+e.Name]
		for i, arg := range e.Args {
			if i > 0 {
				out.WriteString(", ")
			}
			if hasModFn && i < len(modFn.Params) &&
				g.genArgMaybeInterface(out, arg, modFn.Params[i].Type) {
				continue
			} else if hasModFn && i < len(modFn.Params) && ast.IsRefType(modFn.Params[i].Type) {
				argType := g.typeOfExpr(arg)
				if !ast.IsRefType(argType) {
					out.WriteString("&")
					g.genExpr(out, arg)
				} else if ident, ok := arg.(*ast.Ident); ok && isPrimitiveRef(argType) {
					out.WriteString(ident.Name)
				} else {
					g.genExpr(out, arg)
				}
			} else {
				// The callee borrows its argument, exactly as for a call to a
				// function in the same file, so an argument that allocates is
				// released once the statement finishes rather than leaking.
				g.genBorrowed(out, arg)
			}
		}
		out.WriteString(")")
		return
	}

	// num.* is a C cast. The checker has already rejected anything the cast
	// would not be meaningful on.
	if e.Module == "num" {
		cast := map[string]string{
			"toInt": "int", "toLong": "long", "toDouble": "double", "toChar": "char",
		}[e.Name]
		if g.typeOfExpr(e.Args[0]) == ast.TypeDouble && (cast == "int" || cast == "long") {
			out.WriteString("dex_double_to_" + cast + "(")
			g.genExpr(out, e.Args[0])
			out.WriteString(")")
			return
		}
		out.WriteString("((" + cast + ")(")
		g.genExpr(out, e.Args[0])
		out.WriteString("))")
		return
	}

	// Special case: fmt.print / fmt.println — polymorphic print for any type
	if e.Module == "fmt" && (e.Name == "print" || e.Name == "println") {
		newline := e.Name == "println"
		argType := g.typeOfExpr(e.Args[0])
		// Auto-unwrap ref types for printing (e.g., &User → User)
		if ast.IsRefType(argType) {
			argType = ast.RefInnerType(argType)
		}
		if ast.IsArrayType(argType) {
			g.genPrintArray(out, e.Args[0], argType, newline)
			return
		}
		if ast.IsStructType(argType) {
			g.genPrintStruct(out, e.Args[0], argType, newline)
			return
		}
		nl := ""
		if newline {
			nl = "\\n"
		}
		if ast.IsPayloadEnumType(argType) {
			sb := g.nextTemp()
			fmt.Fprintf(out, "({ DexStringBuilder* %s = dex_sb_new(); %s(%s, ", sb, g.enumAppender(argType), sb)
			g.genBorrowed(out, e.Args[0])
			fmt.Fprintf(out, "); printf(\"%%s%s\", %s->buf); dex_release(%s); })", nl, sb, sb)
			return
		}
		var fmtStr string
		switch argType {
		case ast.TypeChar:
			fmtStr = "%c"
		case ast.TypeInt:
			fmtStr = "%d"
		case ast.TypeLong:
			fmtStr = "%ld"
		case ast.TypeDouble:
			out.WriteString("dex_print_double(")
			g.genExpr(out, e.Args[0])
			if newline {
				out.WriteString(", 1)")
			} else {
				out.WriteString(", 0)")
			}
			return
		case ast.TypeString:
			out.WriteString(fmt.Sprintf("printf(\"%%s%s\", ", nl))
			g.genBorrowed(out, e.Args[0])
			out.WriteString("->data)")
			return
		case ast.TypeBool:
			// Print bools as "true"/"false"
			out.WriteString(fmt.Sprintf("printf(\"%%s%s\", ", nl))
			out.WriteString("(")
			g.genExpr(out, e.Args[0])
			out.WriteString(") ? \"true\" : \"false\")")
			return
		default:
			fmtStr = "%d"
		}
		out.WriteString(fmt.Sprintf("printf(\"%s%s\", ", fmtStr, nl))
		g.genExpr(out, e.Args[0])
		out.WriteString(")")
		return
	}
	if g.genReflectCall(out, e) {
		return
	}
	if g.genJsonCall(out, e) {
		return
	}

	// db.fill(into, rows) — polymorphic in the struct, like the reflect calls.
	if e.Module == "db" && e.Name == "fill" {
		subjectType := g.typeOfExpr(e.Args[0])
		if ast.IsRefType(subjectType) {
			subjectType = ast.RefInnerType(subjectType)
		}
		if def := ast.GetStructDef(subjectType); def != nil {
			key := e.ResolvedKey
			if key == "" {
				key = "db"
			}
			out.WriteString(dbFillerName(def.Name, key) + "(")
			g.genReflectMutableSubject(out, e.Args[0])
			out.WriteString(", ")
			g.genExpr(out, e.Args[1])
			out.WriteString(")")
			return
		}
	}

	// db.col(rows, col) — polymorphic: dispatch by resolved return type
	if e.Module == "db" && e.Name == "col" {
		var fn string
		switch e.ResolvedType {
		case ast.TypeString:
			fn = "dex_db_col_str"
		case ast.TypeBool:
			fn = "dex_db_col_bool"
		case ast.TypeDouble:
			fn = "dex_db_col_double"
		case ast.TypeLong:
			// dex_db_col_int truncates past 2^31, which an id column on a
			// long-running table will reach.
			fn = "dex_db_col_long"
		default:
			fn = "dex_db_col_int"
		}
		if e.ResolvedType == ast.TypeString {
			out.WriteString("dex_db_col_dexstr(")
			g.genExpr(out, e.Args[0])
			out.WriteString(", ")
			g.genExpr(out, e.Args[1])
			out.WriteString(")")
		} else {
			out.WriteString(fn + "(")
			g.genExpr(out, e.Args[0])
			out.WriteString(", ")
			g.genExpr(out, e.Args[1])
			out.WriteString(")")
		}
		return
	}

	if g.genWebCall(out, e) {
		return
	}

	// time.setTimeout / time.setInterval — resolve function name, emit C call
	if e.Module == "time" && (e.Name == "setTimeout" || e.Name == "setInterval") {
		var handlerName string
		switch h := e.Args[0].(type) {
		case *ast.Ident:
			handlerName = h.Name
		case *ast.CallExpr:
			handlerName = h.Name
			if h.Module != "" && g.userModules[h.Module] {
				handlerName = h.Module + "_" + h.Name
			}
		}
		if e.Name == "setTimeout" {
			out.WriteString("dex_time_set_timeout(")
		} else {
			out.WriteString("dex_time_set_interval(")
		}
		out.WriteString(handlerName)
		out.WriteString(", ")
		g.genExpr(out, e.Args[1])
		out.WriteString(")")
		return
	}

	// os.exec — returns ExecResult struct
	if e.Module == "os" && e.Name == "exec" {
		out.WriteString("dex_os_exec(")
		g.genStringArg(out, e.Args[0])
		out.WriteString(")")
		return
	}

	// os.execWith — the options hold a string, so a struct built in the
	// argument position is bound to a statement temporary and released after,
	// rather than passed as a value whose string nothing owns.
	if e.Module == "os" && e.Name == "execWith" {
		optsType := g.typeOfExpr(e.Args[1])
		opts, hoisted := g.hoistReceiver(e.Args[1], optsType)
		out.WriteString("dex_os_exec_with(")
		g.genStringArg(out, e.Args[0])
		out.WriteString(", ")
		if hoisted {
			out.WriteString(opts)
		} else {
			g.genExpr(out, e.Args[1])
		}
		out.WriteString(")")
		return
	}

	// os.run / os.runWith — the argv array is borrowed for the call; the
	// options are hoisted as os.execWith's are.
	if e.Module == "os" && (e.Name == "run" || e.Name == "runWith") {
		if e.Name == "run" {
			out.WriteString("dex_os_run_plain(")
			g.genBorrowed(out, e.Args[0])
			out.WriteString(")")
			return
		}
		optsType := g.typeOfExpr(e.Args[1])
		opts, hoisted := g.hoistReceiver(e.Args[1], optsType)
		out.WriteString("dex_os_run_argv(")
		g.genBorrowed(out, e.Args[0])
		out.WriteString(", ")
		if hoisted {
			out.WriteString(opts)
		} else {
			g.genExpr(out, e.Args[1])
		}
		out.WriteString(")")
		return
	}

	// HTTP client functions — bridge string args and wrap string returns
	if e.Module == "http" {
		switch e.Name {
		case "get":
			if len(e.Args) == 2 {
				out.WriteString("dex_http_get_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_get(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(")")
			}
			return
		case "post":
			if len(e.Args) == 3 {
				out.WriteString("dex_http_post_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[2])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_post(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			}
			return
		case "put":
			if len(e.Args) == 3 {
				out.WriteString("dex_http_put_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[2])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_put(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			}
			return
		case "patch":
			if len(e.Args) == 3 {
				out.WriteString("dex_http_patch_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[2])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_patch(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			}
			return
		case "delete":
			if len(e.Args) == 2 {
				out.WriteString("dex_http_delete_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_delete(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(")")
			}
			return
		case "request":
			out.WriteString("dex_http_request(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[3])
			out.WriteString(")")
			return
		case "header":
			out.WriteString("dex_string_from_cstr(dex_http_header(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return
		case "formNew":
			out.WriteString("dex_string_from_cstr(dex_http_form_new())")
			return
		case "formField":
			out.WriteString("dex_string_from_cstr(dex_http_form_field(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return
		case "formFile":
			out.WriteString("dex_string_from_cstr(dex_http_form_file(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return
		case "postForm":
			if len(e.Args) == 3 {
				out.WriteString("dex_http_post_form_h(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[2])
				out.WriteString(")")
			} else {
				out.WriteString("dex_http_post_form(")
				g.genStringArg(out, e.Args[0])
				out.WriteString(", ")
				g.genStringArg(out, e.Args[1])
				out.WriteString(")")
			}
			return
		case "listenOn":
			// A named interface always goes through the multi entry, which
			// handles a worker count of one by not forking at all.
			out.WriteString("dex_listen_host(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genExpr(out, e.Args[1])
			out.WriteString(", ")
			if len(e.Args) == 3 {
				g.genExpr(out, e.Args[2])
			} else {
				out.WriteString("1")
			}
			out.WriteString(")")
			return
		case "listen":
			if len(e.Args) == 2 {
				out.WriteString("dex_listen_multi(")
				g.genExpr(out, e.Args[0])
				out.WriteString(", ")
				g.genExpr(out, e.Args[1])
				out.WriteString(")")
			} else {
				out.WriteString("dex_listen(")
				g.genExpr(out, e.Args[0])
				out.WriteString(")")
			}
			return
		}
	}

	// Built-in: close(channel)
	if e.Module == "" && e.Name == "close" {
		out.WriteString("dex_chan_close(")
		g.genExpr(out, e.Args[0])
		out.WriteString(")")
		return
	}

	// Built-in: assert(condition)
	//
	// The .dx position and the source text of the condition are baked in. A
	// test file is a main() full of asserts, so "assert failed" with nothing
	// else meant bisecting by hand to find which one.
	if e.Module == "" && e.Name == "assert" {
		where := e.Pos.File
		if where == "" {
			where = "?"
		}
		out.WriteString("if (!(")
		g.genExpr(out, e.Args[0])
		// The rendered condition is passed as an argument, not as the format:
		// `assert(n % 2 == 0)` would otherwise put a conversion specifier in
		// the format string with nothing to consume it.
		out.WriteString(fmt.Sprintf(")) { fprintf(stderr, \"FAIL: %%s:%%d: assert(%%s)\\n\", \"%s\", %d, \"%s\"); exit(1); }",
			cEscape(where), e.Pos.Line, cEscape(exprSource(e.Args[0]))))
		return
	}

	// Check if this is a mutex method call (direct variable or field chain)
	if e.Module != "" {
		isMutex := false
		if t, ok := g.varTypes[e.Module]; ok && t == ast.TypeMutex {
			isMutex = true
		}
		if !isMutex && strings.Contains(e.Module, ".") {
			chainType := g.resolveFieldChainType(e.Module)
			if chainType == ast.TypeMutex {
				isMutex = true
			}
		}
		if isMutex {
			// Resolve dotted path with correct accessor (-> for ref types, . for value types)
			cPath := g.resolveFieldChainC(e.Module)
			lock, unlock := "pthread_mutex_lock", "pthread_mutex_unlock"
			if g.greenMain() {
				// A held mutex parks the green task rather than its thread.
				lock, unlock = "dex_g_mutex_lock", "dex_g_mutex_unlock"
			}
			switch e.Name {
			case "lock":
				out.WriteString(fmt.Sprintf("%s(&%s)", lock, cPath))
				return
			case "unlock":
				out.WriteString(fmt.Sprintf("%s(&%s)", unlock, cPath))
				return
			}
		}
	}

	// Check if this is a StringBuilder method call
	if e.Module != "" && g.sbVars[e.Module] {
		switch e.Name {
		case "append":
			argType := g.typeOfExpr(e.Args[0])
			var fn string
			switch argType {
			case ast.TypeString:
				fn = "dex_sb_append_str"
			case ast.TypeInt:
				fn = "dex_sb_append_int"
			case ast.TypeLong:
				fn = "dex_sb_append_long"
			case ast.TypeDouble:
				fn = "dex_sb_append_double"
			case ast.TypeBool:
				fn = "dex_sb_append_bool"
			case ast.TypeChar:
				fn = "dex_sb_append_char"
			default:
				fn = "dex_sb_append_str"
			}
			// append copies the bytes out of its argument, so an allocating
			// argument is borrowed and released after the statement.
			out.WriteString(fmt.Sprintf("%s(%s, ", fn, e.Module))
			g.genBorrowed(out, e.Args[0])
			out.WriteString(")")
			return
		case "toString":
			out.WriteString(fmt.Sprintf("dex_sb_toString(%s)", e.Module))
			return
		case "len":
			out.WriteString(fmt.Sprintf("dex_sb_len(%s)", e.Module))
			return
		case "clear":
			out.WriteString(fmt.Sprintf("dex_sb_clear(%s)", e.Module))
			return
		}
	}

	// Check if this is a map method call (e.Module is a variable name or field chain)
	if e.Module != "" {
		mapType, isMap := g.mapVars[e.Module]
		// Field chain resolution: e.g., self.myMap → look up field type
		if !isMap && strings.Contains(e.Module, ".") {
			chainType := g.resolveFieldChainType(e.Module)
			if ast.IsMapType(chainType) {
				mapType = chainType
				isMap = true
			}
		}
		if isMap {
			// The emission below spells the receiver straight into the C, so a
			// field of a by-reference parameter needs its accessor corrected:
			// `c.args` on a `&Clause` is `c->args`. Done here rather than at
			// the top of the function because the type lookup above keys off
			// the source spelling, and rewriting it earlier loses the variable.
			if resolved := g.resolveFieldChainC(e.Module); resolved != e.Module {
				clone := *e
				clone.Module = resolved
				e = &clone
			}
			suffix := g.mapSuffix(mapType)
			// The map retains whatever it stores and only borrows lookup keys, so
			// every argument here is passed borrowed: an allocating key or value
			// is hoisted and released once the statement ends.
			switch e.Name {
			case "set":
				out.WriteString(fmt.Sprintf("dex_map_%s_set(%s, ", suffix, e.Module))
				g.genBorrowed(out, e.Args[0])
				out.WriteString(", ")
				g.genBorrowed(out, e.Args[1])
				out.WriteString(")")
				return
			case "get":
				out.WriteString(fmt.Sprintf("dex_map_%s_get(%s, ", suffix, e.Module))
				g.genBorrowed(out, e.Args[0])
				out.WriteString(")")
				return
			case "has":
				out.WriteString(fmt.Sprintf("dex_map_%s_has(%s, ", suffix, e.Module))
				g.genBorrowed(out, e.Args[0])
				out.WriteString(")")
				return
			case "remove":
				out.WriteString(fmt.Sprintf("dex_map_%s_remove(%s, ", suffix, e.Module))
				g.genBorrowed(out, e.Args[0])
				out.WriteString(")")
				return
			case "len":
				out.WriteString(fmt.Sprintf("dex_map_%s_len(%s)", suffix, e.Module))
				return
			case "clear":
				out.WriteString(fmt.Sprintf("dex_map_%s_clear(%s)", suffix, e.Module))
				return
			case "keys":
				out.WriteString(fmt.Sprintf("dex_map_%s_keys(%s)", suffix, e.Module))
				return
			case "values":
				out.WriteString(fmt.Sprintf("dex_map_%s_values(%s)", suffix, e.Module))
				return
			}
		}
	}

	// Check if this is an array method call (e.Module is a variable name or field chain)
	if e.Module != "" {
		arrType, ok := g.arrVars[e.Module]
		// Field chain resolution: e.g., post.views → look up field type
		if !ok && strings.Contains(e.Module, ".") {
			chainType := g.resolveFieldChainType(e.Module)
			if ast.IsArrayType(chainType) {
				arrType = chainType
				ok = true
			}
		}
		if ok {
			// The emission below spells the receiver straight into the C, so a
			// field of a by-reference parameter needs its accessor corrected:
			// `c.args` on a `&Clause` is `c->args`. Done here rather than at
			// the top of the function because the type lookup above keys off
			// the source spelling, and rewriting it earlier loses the variable.
			if resolved := g.resolveFieldChainC(e.Module); resolved != e.Module {
				clone := *e
				clone.Module = resolved
				e = &clone
			}
			if ast.IsStructArrayType(arrType) {
				// Struct array methods
				elemType := ast.ElementType(arrType)
				switch e.Name {
				case "push":
					g.genStructArrayLitElem(out, e.Module, elemType, e.Args[0])
					return
				case "len":
					// An array field no literal set is null; its length is 0.
					out.WriteString(fmt.Sprintf("(%s ? %s->len : 0)", e.Module, e.Module))
					return
				case "pop":
					out.WriteString(fmt.Sprintf("(*(%s*)dex_array_struct_pop(%s))", g.cType(elemType), e.Module))
					return
				case "remove":
					out.WriteString(fmt.Sprintf("dex_array_struct_remove(%s, ", e.Module))
					g.genExpr(out, e.Args[0])
					out.WriteString(")")
					return
				case "reverse":
					out.WriteString(fmt.Sprintf("dex_array_struct_reverse(%s)", e.Module))
					return
				}
			} else {
				switch e.Name {
				case "push":
					// A container owns its elements: push retains what it is
					// handed and the array's destructor releases every slot, so
					// an argument that minted a reference has to give it back.
					// genBorrowed hoists the minted value and releases it once
					// the statement ends, leaving the array holding the only
					// reference. Without this, arr.push("x") and
					// arr.push(a + b) each leaked one string per call.
					pushFn := g.arrayPushFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s, ", pushFn, e.Module))
					g.genBorrowed(out, e.Args[0])
					out.WriteString(")")
					return
				case "len":
					// An array field no literal set is null; its length is 0.
					out.WriteString(fmt.Sprintf("(%s ? %s->len : 0)", e.Module, e.Module))
					return
				case "pop":
					popFn := g.arrayPopFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s)", popFn, e.Module))
					return
				case "remove":
					removeFn := g.arrayRemoveFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s, ", removeFn, e.Module))
					g.genExpr(out, e.Args[0])
					out.WriteString(")")
					return
				case "contains":
					// Searching only reads the needle, so an argument that minted
					// a reference — a literal, a concat — is hoisted and released
					// after the statement rather than left behind.
					containsFn := g.arrayContainsFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s, ", containsFn, e.Module))
					g.genBorrowed(out, e.Args[0])
					out.WriteString(")")
					return
				case "indexOf":
					indexOfFn := g.arrayIndexOfFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s, ", indexOfFn, e.Module))
					g.genBorrowed(out, e.Args[0])
					out.WriteString(")")
					return
				case "reverse":
					reverseFn := g.arrayReverseFunc(arrType)
					out.WriteString(fmt.Sprintf("%s(%s)", reverseFn, e.Module))
					return
				case "sort":
					sortArg := e.Args[0].(*ast.StringLit).Value
					var sortFn string
					if sortArg == "asc" {
						sortFn = g.arraySortAscFunc(arrType)
					} else {
						sortFn = g.arraySortDescFunc(arrType)
					}
					out.WriteString(fmt.Sprintf("%s(%s)", sortFn, e.Module))
					return
				}
			}
		}
	}

	// String method calls: s.len(), s.contains(), etc. The receiver is a plain
	// variable, or a field holding a string — cmd.action.isEmpty() — in which case
	// it is rendered as the C that reads that field.
	if e.Module != "" {
		recv := e.Module
		isString := g.isStringVar(e.Module)
		if !isString && strings.Contains(e.Module, ".") && g.resolveFieldChainType(e.Module) == ast.TypeString {
			isString = true
			recv = g.fieldChainC(e.Module)
		}
		if isString {
			g.usesStringMethods = true
			switch e.Name {
			case "len":
				out.WriteString(fmt.Sprintf("dex_str_len(%s)", recv))
				return
			case "contains":
				g.genStrMethodWithArgs(out, "dex_str_contains", recv, e.Args[:1])
				return
			case "startsWith":
				g.genStrMethodWithArgs(out, "dex_str_startsWith", recv, e.Args[:1])
				return
			case "endsWith":
				g.genStrMethodWithArgs(out, "dex_str_endsWith", recv, e.Args[:1])
				return
			case "indexOf":
				g.genStrMethodWithArgs(out, "dex_str_indexOf", recv, e.Args[:1])
				return
			case "toLower":
				out.WriteString(fmt.Sprintf("dex_str_toLower(%s)", recv))
				return
			case "toUpper":
				out.WriteString(fmt.Sprintf("dex_str_toUpper(%s)", recv))
				return
			case "trim":
				out.WriteString(fmt.Sprintf("dex_str_trim(%s)", recv))
				return
			case "split":
				g.genStrMethodWithArgs(out, "dex_str_split", recv, e.Args[:1])
				return
			case "substring":
				out.WriteString(fmt.Sprintf("dex_str_substring(%s, ", recv))
				g.genExpr(out, e.Args[0])
				out.WriteString(", ")
				g.genExpr(out, e.Args[1])
				out.WriteString(")")
				return
			case "replace":
				g.genStrMethodWithArgs(out, "dex_str_replace", recv, e.Args[:2])
				return
			case "charAt":
				out.WriteString(fmt.Sprintf("dex_str_charAt(%s, ", recv))
				g.genExpr(out, e.Args[0])
				out.WriteString(")")
				return
			case "isAlphanumeric", "isAlpha", "isDigit", "isNumeric", "isWhitespace", "isEmpty",
				"containsUppercase", "containsLowercase", "containsDigit":
				out.WriteString(fmt.Sprintf("dex_str_%s(%s)", e.Name, recv))
				return
			}
		}
	}

	// Qualified call with CName — look up from stdlib
	if e.Module != "" {
		funcDef, ok := g.lookupFunc(e.Module, e.Name)
		if ok && funcDef.CName != "" && !g.outWrapped[e] {
			if outs := handleOutParams(funcDef, e.Args); len(outs) > 0 {
				g.genHandleOutCall(out, e, funcDef, outs)
				return
			}
		}
		if ok && funcDef.CName != "" {
			// Check if function returns string — needs wrapping.
			// A RawString function has already built a DexString with the right
			// length, so wrapping it would strlen away the bytes it exists to
			// preserve.
			if funcDef.ReturnType == ast.TypeString && !funcDef.RawReturn && (funcDef.ReturnFreer != "" || funcDef.ReturnSized) {
				g.genExternalStringCall(out, e, funcDef)
			} else if funcDef.ReturnType == ast.TypeString && !funcDef.RawReturn {
				if funcDef.BorrowedReturn {
					out.WriteString("dex_string_copy_cstr(")
				} else {
					out.WriteString("dex_string_from_cstr(")
				}
				out.WriteString(funcDef.CName)
				out.WriteString("(")
				for i, arg := range e.Args {
					if i > 0 {
						out.WriteString(", ")
					}
					g.genStdlibArg(out, arg, funcDef, i)
				}
				out.WriteString("))")
			} else if ht, isHandle := handleOf(funcDef.ReturnType); isHandle {
				// The C function hands back a raw pointer; box it so it is
				// refcounted and closed when its last reference goes. A NULL
				// means the call failed, and dex_handle_new yields NULL for it.
				required := ast.IsHandleType(funcDef.ReturnType)
				if required {
					out.WriteString("dex_handle_require(")
				}
				out.WriteString("dex_handle_new(")
				out.WriteString(funcDef.CName)
				out.WriteString("(")
				for i, arg := range e.Args {
					if i > 0 {
						out.WriteString(", ")
					}
					g.genStdlibArg(out, arg, funcDef, i)
				}
				out.WriteString("), ")
				out.WriteString(handleCloserName(ast.HandleModule(ht), ast.HandleName(ht)))
				out.WriteString(")")
				if required {
					out.WriteString(fmt.Sprintf(", %q)", e.Module+"."+e.Name))
				}
			} else {
				out.WriteString(funcDef.CName)
				out.WriteString("(")
				for i, arg := range e.Args {
					if i > 0 {
						out.WriteString(", ")
					}
					g.genStdlibArg(out, arg, funcDef, i)
				}
				out.WriteString(")")
			}
			return
		}
	}

	// Call through a function value: the receiver holds the code pointer and the
	// environment it was built with.
	if e.Module == "" {
		if t, isVar := g.varTypes[e.Name]; isVar && ast.IsFuncType(t) {
			g.genClosureCall(out, e.Name, t, e.Args)
			return
		}
		// A `(fn(): T)?` the checker has narrowed: the same pointer, non-null here.
		if t, isVar := g.varTypes[e.Name]; isVar && ast.IsOptionalType(t) && ast.IsFuncType(ast.OptionalInnerType(t)) {
			g.genClosureCall(out, e.Name, ast.OptionalInnerType(t), e.Args)
			return
		}
	}

	// User-defined function call
	out.WriteString(e.Name)
	out.WriteString("(")
	fn, hasFn := g.funcs[e.Name]
	for i, arg := range e.Args {
		if i > 0 {
			out.WriteString(", ")
		}
		if hasFn && i < len(fn.Params) {
			g.genParamArg(out, arg, fn.Params[i].Type)
		} else {
			g.genBorrowed(out, arg)
		}
	}
	out.WriteString(")")
}

func (g *Generator) genParamArg(out *strings.Builder, arg ast.Expr, paramType ast.Type) {
	// Wrap argument for optional parameters if needed
	if g.genArgMaybeInterface(out, arg, paramType) {
		return
	} else if ast.IsOptionalType(paramType) {
		g.genOptionalArg(out, arg, paramType)
	} else if ast.IsRefType(paramType) {
		// Insert & when passing value to ref-typed param
		// but not if the arg is already a ref type
		argType := g.typeOfExpr(arg)
		if !ast.IsRefType(argType) {
			out.WriteString("&")
			g.genExpr(out, arg)
		} else if ident, ok := arg.(*ast.Ident); ok && isPrimitiveRef(argType) {
			// Primitive ref passed to ref param: emit raw pointer name
			out.WriteString(ident.Name)
		} else {
			g.genExpr(out, arg)
		}
	} else {
		// The callee borrows its argument, so an argument that allocates is
		// hoisted and released after the statement rather than leaking.
		g.genBorrowed(out, arg)
	}
}

func (g *Generator) genOptionalArg(out *strings.Builder, arg ast.Expr, paramType ast.Type) {
	inner := ast.OptionalInnerType(paramType)
	_, isNull := arg.(*ast.NullLit)
	argType := g.typeOfExpr(arg)

	if ast.IsStructOptionalType(paramType) && !isNull && argType != paramType && g.hoistingEnabled() {
		var boxed strings.Builder
		g.genOptionalStructOwned(&boxed, arg, paramType)
		tmp := g.nextTemp()
		g.stmtPrelude.WriteString(fmt.Sprintf("%s %s = %s; ", g.cType(paramType), tmp, boxed.String()))
		g.registerTempForUnwind(g.stmtPrelude, tmp, paramType)
		g.stmtTemps = append(g.stmtTemps, scopeVar{name: tmp, typ: paramType})
		out.WriteString(tmp)
		return
	}

	// If the argument is already the optional type, emit directly
	if argType == paramType {
		if ast.IsHeapOptionalType(paramType) || ast.IsStructOptionalType(paramType) {
			g.genBorrowed(out, arg)
			return
		}
		g.genExpr(out, arg)
		return
	}

	if ast.IsValueType(inner) {
		ctyp := g.cType(paramType)
		if isNull {
			out.WriteString(fmt.Sprintf("(%s){0}", ctyp))
		} else {
			out.WriteString(fmt.Sprintf("(%s){1, ", ctyp))
			g.genExpr(out, arg)
			out.WriteString("}")
		}
	} else {
		// Heap/struct optional: NULL for null, value otherwise
		if isNull {
			out.WriteString("NULL")
		} else if ast.IsHeapType(inner) {
			g.genBorrowed(out, arg)
		} else {
			g.genExpr(out, arg)
		}
	}
}

// genOwnedStringArg generates a string argument that transfers ownership (+1).
// If the expression is already a new allocation (+1 from call/literal/concat),
// it is emitted directly. Otherwise (borrowed ref like variable, field, index),
// it emits a retain to create an owned copy.
func (g *Generator) genOwnedStringArg(out *strings.Builder, arg ast.Expr) {
	if g.isNewAlloc(arg) {
		g.genExpr(out, arg)
	} else {
		tmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("({ DexString* %s = ", tmp))
		g.genExpr(out, arg)
		out.WriteString(fmt.Sprintf("; dex_retain(%s); %s; })", tmp, tmp))
	}
}

// genStringArg generates a string argument for a stdlib function, extracting ->data
func (g *Generator) genStringArg(out *strings.Builder, arg ast.Expr) {
	argType := g.typeOfExpr(arg)
	if argType == ast.TypeString {
		if strLit, ok := arg.(*ast.StringLit); ok {
			// String literal — just use C string directly
			out.WriteString(cQuote(strLit.Value))
		} else {
			// Through genBorrowed, as genStringData is: what reaches the callee
			// is a raw char*, so the callee cannot take ownership of the
			// DexString, so an argument that allocates has to be released here.
			// Reading ->data straight off a minted value leaked it once per
			// call — `os.env(name)` on a built string, `http.header(h, k, v)`
			// on one, `os.exec("cmd " + arg)`.
			g.genBorrowed(out, arg)
			out.WriteString("->data")
		}
	} else {
		g.genExpr(out, arg)
	}
}

// genStrMethodWithArgs generates a string method call, wrapping any string literal
// arguments in a statement-expression that releases the temp after the call.
// genStrMethodWithArgs emits a string method that only *reads* its arguments —
// contains, startsWith, endsWith, indexOf, split.
//
// Which arguments have to be released is isNewAlloc's question, not "is it a
// literal". Keying off literals covered `s.indexOf("x")` and leaked every other
// way of producing a string: `s.indexOf(" " + table + " ")` minted a
// concatenation that nothing ever released, one per call.
//
// The releases go in a statement expression rather than through genBorrowed
// because these methods are emitted from expression position where the
// statement prelude may not be available.
func (g *Generator) genStrMethodWithArgs(out *strings.Builder, cFunc, receiver string, args []ast.Expr) {
	owned := make([]bool, len(args))
	anyOwned := false
	for i, arg := range args {
		owned[i] = g.typeOfExpr(arg) == ast.TypeString && g.isNewAlloc(arg)
		anyOwned = anyOwned || owned[i]
	}
	if !anyOwned {
		out.WriteString(fmt.Sprintf("%s(%s", cFunc, receiver))
		for _, arg := range args {
			out.WriteString(", ")
			g.genExpr(out, arg)
		}
		out.WriteString(")")
		return
	}
	out.WriteString("({ ")
	tmpNames := make([]string, len(args))
	for i, arg := range args {
		tmpNames[i] = g.nextTemp()
		out.WriteString(fmt.Sprintf("%s %s = ", g.cType(g.typeOfExpr(arg)), tmpNames[i]))
		g.genExpr(out, arg)
		out.WriteString("; ")
	}
	resTmp := g.nextTemp()
	out.WriteString(fmt.Sprintf("__auto_type %s = %s(%s", resTmp, cFunc, receiver))
	for _, tmp := range tmpNames {
		out.WriteString(fmt.Sprintf(", %s", tmp))
	}
	out.WriteString("); ")
	for i := range args {
		if owned[i] {
			out.WriteString(fmt.Sprintf("dex_release(%s); ", tmpNames[i]))
		}
	}
	out.WriteString(fmt.Sprintf("%s; })", resTmp))
}

// genStdlibArg generates an argument for a stdlib function with CName,
// bridging DexString* to const char* when the stdlib expects it.
func (g *Generator) genStdlibArg(out *strings.Builder, arg ast.Expr, funcDef *stdlib.FuncDef, idx int) {
	if idx < len(funcDef.Params) && ast.IsRefType(funcDef.Params[idx]) {
		if _, isNull := arg.(*ast.NullLit); isNull {
			out.WriteString("NULL")
			return
		}
		if raw, ok := g.outRaws[arg]; ok {
			out.WriteString(fmt.Sprintf("(void*)&%s", raw))
			return
		}
		if ast.IsRefType(g.typeOfExpr(arg)) {
			g.genExpr(out, arg)
			return
		}
		out.WriteString("&")
		g.genExpr(out, arg)
		return
	}
	argType := g.typeOfExpr(arg)
	if _, isHandle := handleOf(argType); isHandle {
		// What crosses is the C pointer, not the box. Borrowed: the callee has
		// no reference to release, exactly as for a const char*.
		out.WriteString("dex_handle_ptr(")
		g.genBorrowed(out, arg)
		out.WriteString(")")
		return
	}
	if argType == ast.TypeString && funcDef.IsRawParam(idx) {
		// Handed over whole, so the callee can read ->len. Borrowed, because the
		// callee only reads it: an argument that allocates is released once the
		// statement finishes, exactly as in the const char* case below.
		g.genBorrowed(out, arg)
		return
	}
	if argType == ast.TypeString {
		// Stdlib functions with CName expect const char*
		if strLit, ok := arg.(*ast.StringLit); ok {
			out.WriteString(cQuote(strLit.Value))
		} else {
			// Only the bytes are read, and the DexString wrapping them is not
			// handed over, so an argument that allocates — a concatenated SQL
			// statement, say — is released once the statement finishes.
			g.genBorrowed(out, arg)
			out.WriteString("->data")
		}
	} else {
		g.genBorrowed(out, arg)
	}
}
