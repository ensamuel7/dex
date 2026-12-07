package stdlib

import (
	_ "embed"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/http.c
var httpRuntime string

func init() {
	Register(&Module{
		Name: "http",
		Funcs: map[string]FuncDef{
			"route": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString, ast.TypeString},
				ParamNames: []string{"method", "path", "handler"},
				ReturnType: ast.TypeVoid,
				CName:      "", // special codegen: function pointer resolution
				Doc:        "Register a route handler for the given HTTP method and path.",
			},
			"listenOn": {
				Params:     nil, // special-cased in checker: (string, int) or (string, int, int)
				ParamNames: []string{"host", "port", "workers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Start the HTTP server bound to one interface. http.listen() binds every interface; this one names the address, for a service behind a proxy that should not also be reachable directly. The host must be an IPv4 address — \"127.0.0.1\", or \"0.0.0.0\" for every interface. Optional third argument is the worker process count (0 = one per CPU).",
			},
			"uring": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_uring",
				Doc:        "Serve with io_uring instead of epoll, on Linux. Call before listen. Accepts, reads, writes and closes are queued on one ring and submitted together, so a pass of the loop costs one system call however many connections it served. Handlers run on the thread that owns the ring, as with http.inline(). Where io_uring is unavailable — another platform, an older kernel, or a container that blocks it — the server says so and uses epoll. Received bytes land in buffers the ring shares, so a connection waiting on its client holds no read buffer. On Linux 6.0 and later each connection keeps one receive armed for its whole life rather than queuing a new one per request, which saves the kernel a submission and a poll per request; a request that arrives before the previous response has gone out waits for it. When http.limits asks for more connections than one ring can hold (a ring is capped at the open-file limit), the server runs several rings on the same thread, up to eight.",
			},
			"inline": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_inline",
				Doc:        "Run every handler on the thread that owns the sockets instead of handing it to the pool. Call before listen. Each request then costs no thread handoff, lock or wakeup, and its response is written straight away, which is the fastest choice on one core when handlers are short and only touch local state such as an SQLite file. Handlers run one at a time, so a handler that blocks, on an outbound request or a sleep, stalls every connection while it does.",
			},
			"threads": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"count"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_threads",
				Doc:        "How many threads run handlers. Call before listen. 0, the default, sizes the pool from the CPU count with a floor of four — the right hedge when a handler might block on a database or an outbound request. Set it lower when handlers are CPU-bound and serialised behind a lock on a small box, where extra threads only add context switches to work that cannot overlap.",
			},
			"fork": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"count"},
				ReturnType: ast.TypeInt,
				CName:      "dex_http_fork",
				Doc:        "Split the program into count processes that will share one listening port, and return this process's index: 0 in the original, 1 to count-1 in the copies. 0 means one per CPU. Call it before opening anything a process must own alone, such as a database connection, then open those and call listen with one worker. The copies receive SIGTERM when the original exits. A second call returns the same index without forking again.",
			},
			"extraPort": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"port"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_extra_port",
				Doc:        "Also serve the same routes on another port of the same host. Call before listen; up to three extra ports. Each listening address takes its own share of client connections, which matters past the roughly 64,000 connections one client address can open to one port.",
			},
			"limits": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"maxBodyBytes", "idleTimeoutSecs", "maxConnections"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_limits",
				Doc:        "Bound what one client can cost the server. Call before listen. Defaults are 8 MB, 30 seconds and 8192 connections; a 0 for any argument keeps that default, so raising the body limit for uploads does not mean restating the others. The header block is capped at 32 KB and is not adjustable. A body larger than the limit is answered 413, headers that never terminate 431, and a connection that stops making progress for the idle timeout is closed. The connection limit is also held below the process's open-file limit. Past fifteen sixteenths of it, responses carry Connection: close so idle clients reconnect for their next request, and at the limit new connections wait in the listen queue until one closes.",
			},
			"bodyLimit": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString, ast.TypeInt},
				ParamNames: []string{"method", "pattern", "maxBodyBytes"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_body_limit",
				Doc:        "Let one route take a larger (or smaller) body than http.limits allows the rest, such as an upload route while every other route keeps a small limit. The pattern is written as for http.route, :name segments matching any one segment. Decided when the headers arrive, before any of the body is read; a larger body is answered 413. Call before listen; up to 16 routes, and naming the same route again replaces its limit.",
			},
			"afterBatch": {
				Params:     nil, // special codegen: function value, like notFound
				ParamNames: []string{"hook"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Run hook, a fn(): bool, after a batch of handlers and before any of their responses is sent, so handlers can share one database transaction and have it committed before a client hears its request succeeded (group commit). Return true when the batch's work is durable; return false and every request in the batch is answered 500 {\"error\":\"internal server error\"} instead of what its handler returned. Under http.uring() a batch is every request one pass of the event loop served, which under load is many; with http.inline() or the thread pool it is a single request, so the guarantee holds everywhere but only io_uring batches. On the thread pool the hook runs on the worker that ran the handler. Registering twice replaces the first.",
			},
			"afterResponse": {
				Params:     nil, // special codegen: function value, like afterBatch
				ParamNames: []string{"work"},
				ReturnType: ast.TypeBool,
				CName:      "",
				Doc:        "From inside a handler, run work, a fn(): void, once this request's response has been written to the socket, on the same thread: on the thread pool the worker writes the response itself and then runs it; under http.inline() and http.uring() the loop thread runs it after the write (under uring, once the pass's sends are submitted), so it holds up other connections as a handler would. Work runs in the order it was queued. A throw from it is printed to stderr and goes no further. Work queued by a request whose afterBatch batch failed, or by a handler run that asked to run again with http.later, is dropped unrun. Returns false outside a handler (in a spawned task, a command, a test), where nothing waits on a response; run the work yourself then.",
			},
			"batchWindow": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"ms"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_batch_window",
				Doc:        "Under http.uring(), keep a batch open until its first request has waited ms milliseconds (or 4,096 requests have joined), so the http.afterBatch hook serves more requests per run: what one query answers for all of them costs the database less per request. Every response in the batch waits for the hook, so this adds up to ms to each one's latency. 0, the default, closes a batch after every pass of the loop; at most 1000. Call before listen. Other backends run the hook per request and ignore it.",
			},
			"gzip": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"minBytes"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_gzip",
				Doc:        "Compress 2xx response bodies of at least minBytes with gzip for clients whose Accept-Encoding allows it, adding Content-Encoding: gzip and Vary: Accept-Encoding. A body that would not get smaller is sent as it is. Handlers return plain bodies either way. Uses libdeflate at its fastest level when it is installed at build time (libdeflate-dev on Debian and Ubuntu); without it this does nothing. 0, the default, is off. Call before listen.",
			},
			"gather": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"count", "micros"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_set_gather",
				Doc:        "Under http.uring(), when the last pass of the event loop had work, sleep until count completions have arrived or micros microseconds have passed before running the next pass, instead of waking for each one. Each pass then serves more requests with one round of system calls and one http.afterBatch run, which under load costs less CPU per request; each response can wait up to micros longer. Idle, the loop still wakes for the first event. 0 (the default) turns it off; count is at most 4096 and micros at most 100000. Needs Linux 5.11 or later; older kernels ignore it. Call before listen.",
			},
			"hold": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeInt,
				CName:      "dex_http_hold",
				Doc:        "Take a ticket for the request this handler is serving, so the http.afterBatch hook can answer it with http.reply. Handlers collect their batch's work, the hook runs it as one query, and replies to each ticket before any response is sent. Returns -1 when there is no hook, when called outside a handler or a second time for the same request; answer from the handler then. A request the hook does not reply to is sent what its handler returned, so return a fallback such as a 500.",
			},
			"later": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeBool,
				CName:      "dex_http_later",
				Doc:        "Under uring, run the handler serving this request again on the next pass of the loop instead of answering now; what it returns this time is discarded. For work that cannot proceed yet without blocking the loop, such as a write while another connection holds the database's write lock. Returns false outside a handler, on other backends, after a second call in the same run, or once the request has been waiting 1 second; answer from the handler then.",
			},
			"reply": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeString, ast.TypeString},
				ParamNames: []string{"ticket", "statusCode", "body", "contentType"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_http_reply",
				RawParams:  []int{2},
				Doc:        "Answer a request http.hold took a ticket for, from the http.afterBatch hook of the batch that took it. An empty contentType means application/json. A ticket from another batch, one already answered, or a call outside the hook is ignored.",
			},
			"lanes": {
				Params:     nil, // special codegen: function value, like afterBatch
				ParamNames: []string{"count", "serve"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Start count lane processes (1 to 16) that answer requests handlers pass on with http.relay. A lane gathers what every worker relays to it and calls serve, a fn(lane: int, payloads: string[]): void, with the whole batch, so one query can answer requests from every worker at once instead of a few from each. serve answers payloads[i] with http.reply(i, ...); one it leaves unanswered gets 500. A lane is its own process: it opens what it needs, such as its database connection, itself, and the batch it is serving waits on nothing else. While a lane is busy, the next batch gathers; with http.batchWindow set before this call, a batch also stays open until its first request has waited that long. Call before http.fork and listen, on Linux; elsewhere it does nothing and http.relay returns false.",
			},
			"relay": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString},
				ParamNames: []string{"lane", "payload"},
				ReturnType: ast.TypeBool,
				CName:      "dex_http_relay",
				RawParams:  []int{1},
				Doc:        "Pass the request this handler is serving to lane, one of the lanes http.lanes started, with payload as what that lane's serve is handed. The response the lane replies with is sent to the client, and the worker serves other connections meanwhile. Returns true when the request was passed on, in which case whatever the handler returns is discarded; false under a backend other than http.uring(), outside a handler, for a lane that does not exist or has stopped, so the handler answers itself. If a lane stops while requests wait on it, each is answered 503.",
			},
			"notFound": {
				Params:     nil, // special codegen: function value, like route
				ParamNames: []string{"handler"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Answer requests no route matched. The handler takes the same shapes http.route() accepts, so a program can give its 404 its own body and content type instead of the built-in one. Registering twice replaces the first.",
			},
			"listen": {
				Params:     nil, // special-cased in checker: 1-2 int args
				ParamNames: []string{"port", "workers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Start the HTTP server on the specified port. Optional second argument specifies the number of worker processes (0 = auto-detect based on CPU cores).",
			},
			// HTTP client functions — special-cased in checker/codegen (Params: nil, CName: "")
			"get": {
				Params:     nil,
				ParamNames: []string{"url", "headers"},
				ReturnType: ast.TypeVoid, // actual return type resolved by checker
				CName:      "",
				Doc:        "Send an HTTP GET request.",
			},
			"post": {
				Params:     nil,
				ParamNames: []string{"url", "body", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send an HTTP POST request.",
			},
			"put": {
				Params:     nil,
				ParamNames: []string{"url", "body", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send an HTTP PUT request.",
			},
			"patch": {
				Params:     nil,
				ParamNames: []string{"url", "body", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send an HTTP PATCH request.",
			},
			"delete": {
				Params:     nil,
				ParamNames: []string{"url", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send an HTTP DELETE request.",
			},
			"request": {
				Params:     nil,
				ParamNames: []string{"method", "url", "body", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send a custom HTTP request with the given method.",
			},
			"requestWith": {
				Params:     nil,
				ParamNames: []string{"method", "url", "body", "headers", "options"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send a request under explicit HttpOptions: timeouts, redirect following, and TLS verification. Use it for any host you do not control.",
			},
			"stream": {
				Params:     nil,
				ParamNames: []string{"method", "url", "body", "headers", "options", "onChunk"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send a request and hand a 2xx body to onChunk, a fn(string): bool, piece by piece as it arrives; return false from it to stop reading. Returns the HttpResponse with an empty body once the stream ends, or with the whole body for any other status, which is not streamed. Status 0 means the stream did not finish, with the reason in the body. A throw from onChunk aborts the request and is rethrown from here. options.timeoutMs bounds the whole stream.",
			},
			"streamEvents": {
				Params:     nil,
				ParamNames: []string{"method", "url", "body", "headers", "options", "onEvent"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "http.stream for a text/event-stream body: onEvent is handed the data of each server-sent event, its data lines joined by newlines, whatever way the bytes were split on the wire. Comments, event names, ids and events with no data are skipped. This is how model APIs stream a reply.",
			},
			"formNew": {
				Params:     nil,
				ReturnType: ast.TypeString,
				CName:      "",
				Doc:        "Create a new multipart form.",
			},
			"formField": {
				Params:     nil,
				ParamNames: []string{"form", "name", "value"},
				ReturnType: ast.TypeString,
				CName:      "",
				Doc:        "Add a text field to a multipart form.",
			},
			"formFile": {
				Params:     nil,
				ParamNames: []string{"form", "name", "path"},
				ReturnType: ast.TypeString,
				CName:      "",
				Doc:        "Add a file field to a multipart form.",
			},
			"header": {
				Params:     nil,
				ParamNames: []string{"headers", "key", "value"},
				ReturnType: ast.TypeString,
				CName:      "",
				Doc:        "Add a header key-value pair to a headers string.",
			},
			"postForm": {
				Params:     nil,
				ParamNames: []string{"url", "form", "headers"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Send an HTTP POST request with multipart form data.",
			},
			"upload": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"path", "url"},
				ReturnType: ast.TypeString,
				CName:      "dex_file_upload",
				Doc:        "Upload a file to the given URL and return the response.",
			},
			"response": {
				Params:     nil,
				ParamNames: []string{"statusCode", "body", "contentType"},
				ReturnType: ast.TypeVoid, // actual return type resolved by checker
				CName:      "",
				Doc:        "Create an HttpResponse with the given status code, body, and content type.",
			},
			"responseWith": {
				Params:     nil,
				ParamNames: []string{"statusCode", "body", "contentType", "headers"},
				ReturnType: ast.TypeVoid, // actual return type resolved by checker
				CName:      "",
				Doc:        "Create an HttpResponse carrying extra headers, newline-separated \"Key: Value\" pairs as built by http.header(). Use for Set-Cookie (which may repeat) and the Access-Control-* family.",
			},
		},
		Types: []ast.StructDef{
			{
				Name: "HttpOptions",
				Doc:  "Options for http.requestWith(). Every field's zero value is its default, so an empty literal behaves exactly like http.request().",
				Fields: []ast.StructField{
					{Name: "timeoutMs", Type: ast.TypeInt, Doc: "Deadline for the whole request. 0 for the default of 30000."},
					{Name: "connectTimeoutMs", Type: ast.TypeInt, Doc: "Deadline for the connection alone. 0 for the default of 10000."},
					{Name: "maxRedirects", Type: ast.TypeInt, Doc: "How many redirects to follow. 0, the default, follows none and hands you the 3xx with its Location header."},
					{Name: "insecureTls", Type: ast.TypeBool, Doc: "Skip certificate and hostname verification. Named for the danger rather than the safety so that the zero value verifies: set it only when a broken certificate is the thing being inspected."},
					{Name: "connectTo", Type: ast.TypeString, Doc: "An address to connect to instead of looking up the URL's host, such as \"203.0.113.7\" or \"2001:db8::7\", on the URL's port. The URL still names the request: its Host header, and on https the name the certificate must carry. Pass an address net.resolve returned and you checked, and a name that resolves elsewhere a moment later cannot redirect the request. Empty, the default, looks the host up as usual."},
				},
			},
			{
				Name: "HttpResponse",
				Doc:  "Represents an HTTP response returned by client request functions (get, post, put, patch, delete, request).",
				Fields: []ast.StructField{
					{Name: "statusCode", Type: ast.TypeInt, Doc: "HTTP status code (e.g. 200, 404, 500)."},
					{Name: "body", Type: ast.TypeString, Doc: "Response body content as a string."},
					{Name: "contentType", Type: ast.TypeString, Doc: "Content-Type header from the response (e.g. \"application/json\"). Optional in struct literals — defaults to \"application/json\" on the server."},
					{Name: "headers", Type: ast.TypeString, Doc: "Headers, newline-separated \"Key: Value\" pairs as built by http.header(). On a response you build, the extra headers to send; on a response from a client call, the headers that arrived, without the status line. Empty for none. A key may repeat, which is what Set-Cookie needs."},
				},
			},
			{
				Name: "HttpRequest",
				Doc:  "Represents an incoming HTTP request passed to route handlers.",
				Fields: []ast.StructField{
					{Name: "method", Type: ast.TypeString, Doc: "HTTP method (e.g. \"GET\", \"POST\")."},
					{Name: "path", Type: ast.TypeString, Doc: "Request path (e.g. \"/api/foo\")."},
					{Name: "body", Type: ast.TypeString, Doc: "Request body (empty string if none)."},
					{Name: "query", Type: ast.TypeString, Doc: "Raw query string after '?' (empty if none)."},
					{Name: "params", Type: ast.MapTypeOf(ast.TypeString, ast.TypeString), Doc: "Route parameters extracted from :param segments (e.g. \"/users/:id\" → params.get(\"id\"))."},
					{Name: "headers", Type: ast.MapTypeOf(ast.TypeString, ast.TypeString), Doc: "Request headers. Keys are lower-cased, because HTTP header names are case-insensitive — read \"authorization\", not \"Authorization\"."},
					{Name: "remoteAddr", Type: ast.TypeString, Doc: "The address of the machine at the other end of the connection, such as \"203.0.113.7\" or \"2001:db8::7\": the client, or the proxy in front of the server. Unlike X-Forwarded-For it cannot be made up by the client. Empty when the server cannot tell, which is the case for connections io_uring accepted into its direct descriptor table."},
				},
			},
		},
		CFlags:   httpFlags(),
		CRuntime: httpRuntime,
	})
}

// httpFlags links libdeflate when pkg-config finds it, which is what turns
// http.gzip on; without it the module builds as before and gzip is a no-op.
func httpFlags() []string {
	flags := []string{"-pthread", "-lcurl"}
	if gz, err := PkgConfig("libdeflate"); err == nil {
		flags = append(flags, "-DDEX_HAS_LIBDEFLATE")
		flags = append(flags, gz...)
	}
	return flags
}
