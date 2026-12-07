package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// genWebCall emits the http and ws module calls: route and callback
// registration, and the HTTP client. Reports whether it handled the call.
func (g *Generator) genWebCall(out *strings.Builder, e *ast.CallExpr) bool {

	if e.Module == "http" && e.Name == "route" {
		// The handler is an ordinary function value, so it may be a plain
		// function or a method carrying the struct that holds its dependencies.
		// Handlers are allowed to be written in several shapes — returning a
		// string or a number rather than a full response, and taking no request
		// at all — so anything that is not already the router's exact signature
		// is wrapped in an adapter closure.
		out.WriteString("dex_route(")
		g.genStringArg(out, e.Args[0])
		out.WriteString(", ")
		g.genStringArg(out, e.Args[1])
		out.WriteString(", ")
		g.genRouteHandler(out, e.Args[2])
		out.WriteString(")")
		return true
	}

	// http.notFound(handler) — the fallback for an unmatched path. The handler
	// goes through the same adapter as a route's, so it accepts the same shapes.
	if e.Module == "http" && e.Name == "notFound" {
		out.WriteString("dex_route_not_found(")
		g.genRouteHandler(out, e.Args[0])
		out.WriteString(")")
		return true
	}

	// http.afterBatch(hook) — the runtime keeps the hook, so it is handed an
	// owned reference, and replacing one releases the last.
	if e.Module == "http" && e.Name == "afterBatch" {
		out.WriteString("dex_http_set_after_batch(")
		g.genOwnedClosureArg(out, e.Args[0])
		out.WriteString(")")
		return true
	}

	// http.afterResponse(work) — the runtime keeps the work until the response
	// is out and releases it after running it, so it is handed an owned reference.
	if e.Module == "http" && e.Name == "afterResponse" {
		out.WriteString("dex_http_after_response(")
		g.genOwnedClosureArg(out, e.Args[0])
		out.WriteString(")")
		return true
	}

	if e.Module == "http" && e.Name == "lanes" {
		out.WriteString("dex_http_lanes(")
		g.genExpr(out, e.Args[0])
		out.WriteString(", ")
		g.genOwnedClosureArg(out, e.Args[1])
		out.WriteString(")")
		return true
	}

	// http.response(statusCode, body, contentType) and
	// http.responseWith(..., headers) -> HttpResponse struct literal.
	// Retain borrowed string refs for ownership transfer to the worker thread.
	// response() gives the headers field an empty string of its own, as a
	// struct literal leaving it out does: left NULL, a handler reading
	// res.headers, as middleware adding one does, read through a null pointer.
	if e.Module == "http" && (e.Name == "response" || e.Name == "responseWith") {
		out.WriteString("(Dex_HttpResponse){")
		g.genExpr(out, e.Args[0])
		out.WriteString(", ")
		g.genOwnedStringArg(out, e.Args[1])
		out.WriteString(", ")
		g.genOwnedStringArg(out, e.Args[2])
		out.WriteString(", ")
		if e.Name == "responseWith" {
			g.genOwnedStringArg(out, e.Args[3])
		} else {
			out.WriteString("dex_string_from_lit(\"\")")
		}
		out.WriteString("}")
		return true
	}

	// ws.handleMessage(handler) — register message callback
	// ws.handleMessage / handleConnect / handleDisconnect — register a callback.
	// The handler is an ordinary function value, so it may be a plain function or
	// a method bound to the struct holding its dependencies.
	if e.Module == "ws" && (e.Name == "handleMessage" || e.Name == "handleConnect" || e.Name == "handleDisconnect") {
		globals := map[string]string{
			"handleMessage":    "dex_ws_on_message",
			"handleConnect":    "dex_ws_on_connect",
			"handleDisconnect": "dex_ws_on_disconnect",
		}
		// Replacing a callback drops the one it replaced, so registering twice
		// does not strand the first handler and whatever it captured.
		global := globals[e.Name]
		tmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("{ DexClosure* %s = %s; %s = ", tmp, global, global))
		g.genOwnedClosureArg(out, e.Args[0])
		out.WriteString(fmt.Sprintf("; dex_release(%s); }", tmp))
		return true
	}

	// ws.connect(url) -> Dex_Conn
	if e.Module == "ws" && e.Name == "connect" {
		out.WriteString("dex_ws_connect(")
		g.genStringArg(out, e.Args[0])
		out.WriteString(")")
		return true
	}

	// ws.send(conn, msg)
	if e.Module == "ws" && e.Name == "send" {
		out.WriteString("dex_ws_send(")
		g.genExpr(out, e.Args[0])
		out.WriteString(", ")
		g.genStringArg(out, e.Args[1])
		out.WriteString(")")
		return true
	}

	// ws.receive(conn) -> DexString*
	if e.Module == "ws" && e.Name == "receive" {
		out.WriteString("dex_ws_receive(")
		g.genExpr(out, e.Args[0])
		out.WriteString(")")
		return true
	}

	if e.Module == "ws" && e.Name == "header" {
		out.WriteString("dex_ws_header(")
		g.genExpr(out, e.Args[0])
		out.WriteString(", ")
		g.genStringArg(out, e.Args[1])
		out.WriteString(")")
		return true
	}

	// ws.close(conn)
	if e.Module == "ws" && e.Name == "close" {
		out.WriteString("dex_ws_close(")
		g.genExpr(out, e.Args[0])
		out.WriteString(")")
		return true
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
			return true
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
			return true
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
			return true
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
			return true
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
			return true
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
			return true
		case "requestWith":
			// The options struct is scalars only, so it is passed by value with
			// no reference to take: nothing in it is heap-managed.
			// The body goes as the string itself, so the runtime sends its
			// length and not up to its first NUL: a binary upload is whole.
			out.WriteString("dex_http_request_opts(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genBorrowed(out, e.Args[2])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[3])
			out.WriteString(", ")
			g.genExpr(out, e.Args[4])
			out.WriteString(")")
			return true
		case "stream", "streamEvents":
			// The runtime releases the callback when the request is over, so
			// it is handed a reference of its own.
			fn := map[string]string{"stream": "dex_http_stream", "streamEvents": "dex_http_stream_events"}[e.Name]
			out.WriteString(fn + "(")
			for i := 0; i < 4; i++ {
				g.genStringArg(out, e.Args[i])
				out.WriteString(", ")
			}
			g.genExpr(out, e.Args[4])
			out.WriteString(", ")
			g.genOwnedClosureArg(out, e.Args[5])
			out.WriteString(")")
			return true
		case "header":
			out.WriteString("dex_string_from_cstr(dex_http_header(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return true
		case "formNew":
			out.WriteString("dex_string_from_cstr(dex_http_form_new())")
			return true
		case "formField":
			out.WriteString("dex_string_from_cstr(dex_http_form_field(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return true
		case "formFile":
			out.WriteString("dex_string_from_cstr(dex_http_form_file(")
			g.genStringArg(out, e.Args[0])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[1])
			out.WriteString(", ")
			g.genStringArg(out, e.Args[2])
			out.WriteString("))")
			return true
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
			return true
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
			return true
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
			return true
		}
	}

	return false
}
