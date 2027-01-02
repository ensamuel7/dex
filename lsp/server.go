package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/checker"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/lint"
	"github.com/ensamuel7/dex/parser"
	"github.com/ensamuel7/dex/resolve"
	"github.com/ensamuel7/dex/stdlib"
	"github.com/ensamuel7/dex/token"
)

// --- JSON-RPC types ---

type jsonrpcMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  interface{}      `json:"result,omitempty"`
	Error   *jsonrpcError    `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// --- LSP types ---

type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"`
	Source   string `json:"source"`
	Message  string `json:"message"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

type CompletionItem struct {
	Label         string `json:"label"`
	Kind          int    `json:"kind"`
	Detail        string `json:"detail,omitempty"`
	Documentation string `json:"documentation,omitempty"`
	// InsertText/FilterText let an auto-import item be labelled `fmt.println`
	// while still matching the bare `println` the user is typing.
	InsertText          string     `json:"insertText,omitempty"`
	FilterText          string     `json:"filterText,omitempty"`
	SortText            string     `json:"sortText,omitempty"`
	AdditionalTextEdits []TextEdit `json:"additionalTextEdits,omitempty"`
}

// Completion item kinds
const (
	CompletionKindFunction = 3
	CompletionKindModule   = 9
	CompletionKindKeyword  = 14
	CompletionKindType     = 25 // TypeParameter
	CompletionKindValue    = 12 // Value (LSP EnumMember)
	CompletionKindField    = 5  // Field
	CompletionKindMethod   = 2  // Method
	CompletionKindVariable = 6  // Variable
)

// --- Server ---

type Server struct {
	mu           sync.Mutex
	documents    map[string]string
	writer       io.Writer
	logger       *log.Logger
	importedURIs map[string][]string // main document URI -> list of imported file URIs we published diagnostics for
	// lastDiags keeps the diagnostics last published per URI, so a code action
	// request still finds them when the client sends none of its own.
	lastDiags map[string][]Diagnostic
	// respond, when set, receives responses instead of the wire. Tests use it to
	// observe a handler's result without standing up a transport.
	respond func(id *json.RawMessage, result interface{})
}

// Run starts the LSP server on stdin/stdout.
func Run() {
	logger := log.New(os.Stderr, "[dex-lsp] ", log.LstdFlags)

	s := &Server{
		documents:    make(map[string]string),
		writer:       os.Stdout,
		logger:       logger,
		importedURIs: make(map[string][]string),
		lastDiags:    make(map[string][]Diagnostic),
	}

	reader := bufio.NewReader(os.Stdin)

	for {
		msg, err := s.readMessage(reader)
		if err != nil {
			if err == io.EOF {
				return
			}
			logger.Printf("read error: %v", err)
			return
		}

		s.handleMessage(msg)
	}
}

// --- Message I/O ---

func (s *Server) readMessage(reader *bufio.Reader) (*jsonrpcMessage, error) {
	var contentLength int
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "Content-Length: ") {
			contentLength, _ = strconv.Atoi(strings.TrimPrefix(line, "Content-Length: "))
		}
	}

	if contentLength == 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}

	var msg jsonrpcMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, err
	}

	return &msg, nil
}

func (s *Server) sendResponse(id *json.RawMessage, result interface{}) {
	if s.respond != nil {
		s.respond(id, result)
		return
	}
	resp := struct {
		JSONRPC string           `json:"jsonrpc"`
		ID      *json.RawMessage `json:"id"`
		Result  interface{}      `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
	s.writeJSON(resp)
}

func (s *Server) sendNotification(method string, params interface{}) {
	msg := struct {
		JSONRPC string      `json:"jsonrpc"`
		Method  string      `json:"method"`
		Params  interface{} `json:"params"`
	}{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	s.writeJSON(msg)
}

func (s *Server) writeJSON(v interface{}) {
	body, err := json.Marshal(v)
	if err != nil {
		s.logger.Printf("marshal error: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.writer, "Content-Length: %d\r\n\r\n", len(body))
	s.writer.Write(body)
}

// --- Message dispatch ---

func (s *Server) handleMessage(msg *jsonrpcMessage) {
	switch msg.Method {
	case "initialize":
		s.handleInitialize(msg)
	case "initialized":
		s.registerFileWatcher()
	case "shutdown":
		s.sendResponse(msg.ID, nil)
	case "exit":
		os.Exit(0)
	case "textDocument/didOpen":
		s.handleDidOpen(msg)
	case "textDocument/didChange":
		s.handleDidChange(msg)
	case "textDocument/didClose":
		s.handleDidClose(msg)
	case "textDocument/didSave":
		s.handleDidSave(msg)
	case "workspace/didChangeWatchedFiles":
		s.recheckOpen("")
	case "textDocument/hover":
		s.handleHover(msg)
	case "textDocument/completion":
		s.handleCompletion(msg)
	case "textDocument/definition":
		s.handleDefinition(msg)
	case "textDocument/codeAction":
		s.handleCodeAction(msg)
	case "textDocument/semanticTokens/full":
		s.handleSemanticTokens(msg)
	case "textDocument/formatting":
		s.handleFormatting(msg)
	case "textDocument/foldingRange":
		s.handleFoldingRange(msg)
	default:
		// Unknown method — respond with method not found if it has an ID
		if msg.ID != nil && msg.Method != "" {
			s.sendResponse(msg.ID, nil)
		}
	}
}

// --- Handlers ---

func (s *Server) handleInitialize(msg *jsonrpcMessage) {
	result := map[string]interface{}{
		"capabilities": map[string]interface{}{
			"textDocumentSync": map[string]interface{}{
				"openClose": true,
				"change":    1,
				"save":      map[string]interface{}{"includeText": false},
			},
			"hoverProvider":              true,
			"definitionProvider":         true,
			"documentFormattingProvider": true,
			"foldingRangeProvider":       true,
			"codeActionProvider": map[string]interface{}{
				"codeActionKinds": []string{codeActionQuickFix},
			},
			"completionProvider": map[string]interface{}{
				"triggerCharacters": []string{"."},
			},
			"semanticTokensProvider": map[string]interface{}{
				"legend": map[string]interface{}{
					"tokenTypes":     semanticTokenTypes,
					"tokenModifiers": semanticTokenModifiers,
				},
				"full": true,
			},
		},
		"serverInfo": map[string]interface{}{
			"name":    "dex-lsp",
			"version": "0.1.0",
		},
	}
	s.sendResponse(msg.ID, result)
}

func (s *Server) handleDidOpen(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"textDocument"`
	}
	json.Unmarshal(msg.Params, &params)

	s.documents[params.TextDocument.URI] = params.TextDocument.Text
	s.diagnose(params.TextDocument.URI, params.TextDocument.Text)
}

func (s *Server) handleDidChange(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
	}
	json.Unmarshal(msg.Params, &params)

	if len(params.ContentChanges) > 0 {
		text := params.ContentChanges[len(params.ContentChanges)-1].Text
		s.documents[params.TextDocument.URI] = text
		s.diagnose(params.TextDocument.URI, text)
	}
}

func (s *Server) handleDidSave(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	json.Unmarshal(msg.Params, &params)
	s.recheckOpen(params.TextDocument.URI)
}

func (s *Server) recheckOpen(except string) {
	uris := make([]string, 0, len(s.documents))
	for uri := range s.documents {
		if uri != except {
			uris = append(uris, uri)
		}
	}
	sort.Strings(uris)
	for _, uri := range uris {
		s.diagnose(uri, s.documents[uri])
	}
}

func (s *Server) registerFileWatcher() {
	s.writeJSON(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "dex-watch",
		"method":  "client/registerCapability",
		"params": map[string]interface{}{
			"registrations": []map[string]interface{}{{
				"id":     "dex-watch",
				"method": "workspace/didChangeWatchedFiles",
				"registerOptions": map[string]interface{}{
					"watchers": []map[string]interface{}{
						{"globPattern": "**/*.dx"},
						{"globPattern": "**/dex.mod"},
					},
				},
			}},
		},
	})
}

func (s *Server) handleDidClose(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	json.Unmarshal(msg.Params, &params)

	delete(s.documents, params.TextDocument.URI)
	delete(s.lastDiags, params.TextDocument.URI)
	// Clear diagnostics for imported files
	if uris, ok := s.importedURIs[params.TextDocument.URI]; ok {
		for _, impURI := range uris {
			s.publishDiagnostics(impURI, []Diagnostic{})
		}
		delete(s.importedURIs, params.TextDocument.URI)
	}
	// Clear diagnostics for the main file
	s.publishDiagnostics(params.TextDocument.URI, []Diagnostic{})
}

func (s *Server) handleHover(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position Position `json:"position"`
	}
	json.Unmarshal(msg.Params, &params)

	text, ok := s.documents[params.TextDocument.URI]
	if !ok {
		s.sendResponse(msg.ID, nil)
		return
	}

	content := s.hoverAt(params.TextDocument.URI, text, params.Position)
	if content == "" {
		s.sendResponse(msg.ID, nil)
		return
	}

	s.sendResponse(msg.ID, map[string]interface{}{
		"contents": map[string]interface{}{
			"kind":  "markdown",
			"value": content,
		},
	})
}

func (s *Server) handleCompletion(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position Position `json:"position"`
	}
	json.Unmarshal(msg.Params, &params)

	text, ok := s.documents[params.TextDocument.URI]
	if !ok {
		s.sendResponse(msg.ID, nil)
		return
	}

	items := s.completionsAt(text, params.Position, params.TextDocument.URI)
	s.sendResponse(msg.ID, items)
}

// --- Go to Definition ---

// definitionSite is one candidate definition: a file and a 1-based position.
type definitionSite struct {
	file string
	line int
	col  int
	len  int
}

// moduleFiles maps each module name reachable from filePath to the .dx file that
// defines it. Imports are followed transitively, because a module's own imports
// are equally jumpable from code that uses them.
//
// A name is the one the importing file knows the module by — its `as` alias, or
// the path's last segment — so `import "@/app/models/user" as "User"` is found
// from `User.query()`. Keying by the path's base name instead missed every
// aliased import and let the unqualified fallback land on some other module's
// function of the same name. A file's own imports are recorded before any of
// their imports are walked, so a name the open file binds is never shadowed by
// the same name bound deeper down.
//
// Every import is resolved by resolve.ImportFile with the open file's directory
// as the program's: that finds the dex.mod a build of this file would read, and
// `@/` is resolved against the importing file, so a dependency's own `@/` reads
// from the dependency.
func moduleFiles(filePath string, text string) map[string]string {
	out := map[string]string{}
	visited := map[string]bool{}
	programDir := filepath.Dir(filePath)

	var walk func(path string, src string)
	walk = func(path string, src string) {
		abs, err := filepath.Abs(path)
		if err != nil || visited[abs] {
			return
		}
		visited[abs] = true

		if src == "" {
			data, err := os.ReadFile(path)
			if err != nil {
				return
			}
			src = string(data)
		}
		lex := lexer.New(src)
		tokens, err := lex.Tokenize()
		if err != nil {
			return
		}
		dir := filepath.Dir(abs)
		var targets []string
		for _, ref := range resolve.ExtractImports(tokens) {
			if stdlib.Lookup(ref.Path) != nil {
				continue
			}
			// A folder import's name is a value, not a module; its files are
			// still walked for the modules they name.
			if resolve.IsFolderImport(ref.Path) {
				files, _ := resolve.FolderFiles(programDir, dir, ref.Path)
				targets = append(targets, files...)
				continue
			}
			target, err := resolve.ImportFile(programDir, dir, ref.Path)
			if err != nil {
				continue
			}
			name := resolve.LocalName(ref)
			if _, seen := out[name]; !seen {
				out[name] = target
			}
			targets = append(targets, target)
		}
		for _, target := range targets {
			walk(target, "")
		}
	}

	walk(filePath, text)
	return out
}

// importPathFileAt returns the file an import's path string opens when the
// token at idx is that string, and whether it is one. A standard library
// import is an import path with no file, so it reports true and "".
func importPathFileAt(tokens []token.Token, idx int, filePath string) (string, bool) {
	if idx < 1 || tokens[idx].Kind != token.TokenString || tokens[idx-1].Kind != token.TokenImport {
		return "", false
	}
	path := tokens[idx].Value
	if stdlib.Lookup(path) != nil {
		return "", true
	}
	dir := filepath.Dir(filePath)
	// A folder import opens the first of its files.
	if resolve.IsFolderImport(path) {
		files, err := resolve.FolderFiles(dir, dir, path)
		if err != nil || len(files) == 0 {
			return "", true
		}
		return files[0], true
	}
	target, err := resolve.ImportFile(dir, dir, path)
	if err != nil {
		return "", true
	}
	if _, err := os.Stat(target); err != nil {
		return "", true
	}
	return target, true
}

// findDefinitionIn scans one source file for a top-level definition of name:
// a function, struct, enum, interface, or module-level let/const. skipPos, when
// set, is a position to ignore so the cursor does not resolve to itself.
func findDefinitionIn(path string, src string, name string, skipLine, skipCol int) *definitionSite {
	if src == "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		src = string(data)
	}
	lex := lexer.New(src)
	tokens, err := lex.Tokenize()
	if err != nil {
		return nil
	}
	for i := 0; i < len(tokens)-1; i++ {
		t, next := tokens[i], tokens[i+1]
		if next.Kind != token.TokenIdent || next.Value != name {
			continue
		}
		isDef := t.Kind == token.TokenFn || t.Kind == token.TokenFunction ||
			t.Kind == token.TokenStruct || t.Kind == token.TokenEnum ||
			t.Kind == token.TokenInterface ||
			t.Kind == token.TokenLet || t.Kind == token.TokenConst
		if !isDef {
			continue
		}
		if next.Line == skipLine && next.Col == skipCol {
			continue
		}
		return &definitionSite{file: path, line: next.Line, col: next.Col, len: len(next.Value)}
	}
	return nil
}

// qualifierAt returns the module qualifier immediately before the token at
// index i, as in the `userService` of `userService.init`.
func qualifierAt(tokens []token.Token, i int) string {
	if i < 2 {
		return ""
	}
	if tokens[i-1].Kind != token.TokenDot || tokens[i-2].Kind != token.TokenIdent {
		return ""
	}
	return tokens[i-2].Value
}

func (s *Server) handleDefinition(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position Position `json:"position"`
	}
	json.Unmarshal(msg.Params, &params)

	text, ok := s.documents[params.TextDocument.URI]
	if !ok {
		s.sendResponse(msg.ID, nil)
		return
	}
	filePath := uriToPath(params.TextDocument.URI)

	lex := lexer.New(text)
	tokens, err := lex.Tokenize()
	if err != nil {
		s.sendResponse(msg.ID, nil)
		return
	}

	idx := tokenIndexAtPosition(tokens, params.Position)
	if idx < 0 {
		s.sendResponse(msg.ID, nil)
		return
	}
	// Cmd/Ctrl-click on the path in `import "savy/routing/route"` opens the
	// file the build would read for it.
	if target, isImport := importPathFileAt(tokens, idx, filePath); isImport {
		if target == "" {
			s.sendResponse(msg.ID, nil)
			return
		}
		s.sendDefinition(msg.ID, &definitionSite{file: target, line: 1, col: 1, len: 1})
		return
	}
	if tokens[idx].Kind != token.TokenIdent {
		s.sendResponse(msg.ID, nil)
		return
	}
	tok := tokens[idx]
	name := tok.Value
	modules := moduleFiles(filePath, text)

	// The cursor sits on the module name itself — jump to the top of its file.
	if target, isModule := modules[name]; isModule && qualifierAt(tokens, idx) == "" {
		if _, err := os.Stat(target); err == nil {
			s.sendDefinition(msg.ID, &definitionSite{file: target, line: 1, col: 1, len: 1})
			return
		}
	}

	// A qualified reference resolves inside the qualifying module's file, which
	// is the case that previously failed: userService.init lives in another
	// file, and only the open document was ever searched.
	if qual := qualifierAt(tokens, idx); qual != "" {
		if target, isModule := modules[qual]; isModule {
			if site := findDefinitionIn(target, "", name, 0, 0); site != nil {
				s.sendDefinition(msg.ID, site)
				return
			}
			if site := forwardedDefinition(target, name); site != nil {
				s.sendDefinition(msg.ID, site)
				return
			}
		}
	}

	// Unqualified: the current file first, then every reachable module. A type
	// or function imported from another module is just as jumpable as a local one.
	if site := findDefinitionIn(filePath, text, name, tok.Line, tok.Col); site != nil {
		s.sendDefinition(msg.ID, site)
		return
	}
	for _, target := range sortedValues(modules) {
		if site := findDefinitionIn(target, "", name, 0, 0); site != nil {
			s.sendDefinition(msg.ID, site)
			return
		}
	}

	// No definition found (e.g. stdlib types — no source location)
	s.sendResponse(msg.ID, nil)
}

// sortedValues returns a module map's file paths in a stable order, so a name
// defined in two modules always resolves to the same one.
func sortedValues(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}

func (s *Server) sendDefinition(id *json.RawMessage, site *definitionSite) {
	s.sendResponse(id, map[string]interface{}{
		"uri": pathToURI(site.file),
		"range": Range{
			Start: Position{Line: site.line - 1, Character: site.col - 1},
			End:   Position{Line: site.line - 1, Character: site.col - 1 + site.len},
		},
	})
}

// --- Diagnostics ---

var errPosRegex = regexp.MustCompile(`^(?:(.+?):)?(\d+):(\d+):\s*(.*)$`)

func (s *Server) diagnose(uri string, text string) {
	var diagnostics []Diagnostic

	// Clear previously published diagnostics for imported files
	if prevURIs, ok := s.importedURIs[uri]; ok {
		for _, impURI := range prevURIs {
			s.publishDiagnostics(impURI, []Diagnostic{})
		}
	}
	s.importedURIs[uri] = nil

	// crossFileDiags collects diagnostics keyed by file URI for cross-file routing
	crossFileDiags := map[string][]Diagnostic{}

	// Reset and register module types
	resetTypeRegistries()

	// Lex
	lex := lexer.New(text)
	tokens, err := lex.Tokenize()
	if err != nil {
		diagnostics = append(diagnostics, makeDiagnosticWithSource(err.Error(), text))
		s.publishDiagnostics(uri, diagnostics)
		return
	}

	filePath := uriToPath(uri)
	sourceDir := filepath.Dir(filePath)

	// Diagnose imported user module files for syntax errors
	importedPaths := extractUserImportPaths(tokens, sourceDir)
	for _, impPath := range importedPaths {
		impDiags := diagnoseImportedFile(impPath)
		if len(impDiags) > 0 {
			impURI := pathToURI(impPath)
			crossFileDiags[impURI] = append(crossFileDiags[impURI], impDiags...)
		}
	}
	resetTypeRegistries()

	// Parse
	p := parser.New(tokens)
	seedParserModuleTypes(p, tokens, sourceDir)
	program, parseErrs := p.Parse()
	if len(parseErrs) > 0 {
		for _, e := range parseErrs {
			diagnostics = append(diagnostics, makeDiagnosticWithSource(e.Error(), text))
		}
		s.publishDiagnostics(uri, diagnostics)
		s.publishCrossFileDiags(uri, crossFileDiags)
		return
	}

	// Resolve user modules so the checker doesn't flag them as unknown
	resolve.FlattenStructMethods(program)
	if err := resolve.ResolveUserModules(program, sourceDir); err != nil {
		result := makeDiagnosticForFileWithSource(err.Error(), filePath, text)
		if result.file != "" {
			// Error belongs to a different file — route it there
			impURI := pathToURI(result.file)
			// Read the imported file source for token length
			impSource, _ := os.ReadFile(result.file)
			impText := string(impSource)
			tokenLen := 1
			if impText != "" {
				tokenLen = tokenLengthAt(impText, result.line1, result.col1)
			}
			crossFileDiags[impURI] = append(crossFileDiags[impURI], Diagnostic{
				Range: Range{
					Start: Position{Line: result.line1 - 1, Character: result.col1 - 1},
					End:   Position{Line: result.line1 - 1, Character: result.col1 - 1 + tokenLen},
				},
				Severity: 1,
				Source:   "dex",
				Message:  result.message,
			})
		} else {
			diagnostics = append(diagnostics, result.diag)
		}
		s.publishDiagnostics(uri, diagnostics)
		s.publishCrossFileDiags(uri, crossFileDiags)
		return
	}

	// Type check. The parser doubles as the instantiator for generics, exactly
	// as in the compiler driver: without this a call to a generic function has
	// no signature registered and the editor reports it as undefined.
	ch := checker.New()
	ch.SetGenerics(program.GenericFuncs, resolve.Instantiator{Parser: p, Program: program})
	checkErrs := ch.Check(program)

	// Warnings are advisory — deprecated calls still compile — so they are
	// reported at severity 2 and do not suppress the error pass below.
	for _, w := range ch.Warnings() {
		result := makeDiagnosticForFileWithSource(w.Error(), filePath, text)
		if result.file != "" {
			continue
		}
		result.diag.Severity = 2
		diagnostics = append(diagnostics, result.diag)
	}

	if len(checkErrs) > 0 {
		for _, e := range checkErrs {
			result := makeDiagnosticForFileWithSource(e.Error(), filePath, text)
			if result.file != "" {
				// Error belongs to a different file — route it there
				impURI := pathToURI(result.file)
				impSource, _ := os.ReadFile(result.file)
				impText := string(impSource)
				tokenLen := 1
				if impText != "" {
					tokenLen = tokenLengthAt(impText, result.line1, result.col1)
				}
				crossFileDiags[impURI] = append(crossFileDiags[impURI], Diagnostic{
					Range: Range{
						Start: Position{Line: result.line1 - 1, Character: result.col1 - 1},
						End:   Position{Line: result.line1 - 1, Character: result.col1 - 1 + tokenLen},
					},
					Severity: 1,
					Source:   "dex",
					Message:  result.message,
				})
			} else {
				diagnostics = append(diagnostics, result.diag)
			}
		}
		s.publishDiagnostics(uri, diagnostics)
		s.publishCrossFileDiags(uri, crossFileDiags)
		return
	}

	// Nothing is wrong with the program, so what is left is lint: a binding
	// nothing reads, an exception nothing handles. This runs only once the
	// checker is happy, because the throw analysis reads the struct types the
	// checker resolves.
	// A file with no main is a module, opened on its own: what passes its
	// functions around is in other files.
	library := true
	for _, fn := range program.Functions {
		if fn.Name == "main" {
			library = false
			break
		}
	}
	for _, f := range lint.Run(program, lint.Options{Library: library}) {
		result := makeDiagnosticForFileWithSource(f.Error(), filePath, text)
		if result.file != "" {
			continue
		}
		result.diag.Severity = lintSeverity(f.Rule)
		diagnostics = append(diagnostics, result.diag)
	}

	s.publishDiagnostics(uri, diagnostics)
	s.publishCrossFileDiags(uri, crossFileDiags)
}

// lintSeverity grades a finding for an editor.
//
// A warning is for something that is *wrong*: a declaration contradicted by the
// body, a clause that can never run, code nothing reaches, a suppression naming
// no rule. Everything else is a hint, which editors render as a quiet grey mark
// rather than a squiggle.
//
// uncaught-throw is a hint deliberately, and it is the interesting case. On the
// command line lint is opt-in, but an editor asks for diagnostics on every
// keystroke and gets all of them — so a rule that fires on correct code has to
// stay quiet there. `throws` is an optional declaration, which means every
// `throw` in a codebase that has not adopted it is a finding, and squiggling
// all of them says "this is broken" about code that compiles and runs. The
// finding is still there to be read, and `dex lint` still reports it in full.
func lintSeverity(rule string) int {
	switch rule {
	case lint.RuleUndeclaredThrow, lint.RuleUnneededThrows,
		lint.RuleUnreachableCatch, lint.RuleUnreachable, lint.RuleUnknownAllow:
		return 2
	default:
		return 4
	}
}

// publishCrossFileDiags publishes diagnostics to imported file URIs and tracks
// the URIs for cleanup on close/change.
func (s *Server) publishCrossFileDiags(mainURI string, crossFileDiags map[string][]Diagnostic) {
	var publishedURIs []string
	for impURI, diags := range crossFileDiags {
		s.publishDiagnostics(impURI, diags)
		publishedURIs = append(publishedURIs, impURI)
	}
	s.importedURIs[mainURI] = publishedURIs
}

// crossFileDiagResult holds the parsed error info for cross-file diagnostic routing.
type crossFileDiagResult struct {
	diag    Diagnostic
	file    string // non-empty if error belongs to a different file
	line1   int    // 1-based line from error (for cross-file use)
	col1    int    // 1-based col from error (for cross-file use)
	message string // cleaned message without location prefix
}

func makeDiagnosticForFileWithSource(errMsg, currentFile, sourceText string) crossFileDiagResult {
	line := 0
	col := 0
	message := errMsg
	file := ""

	if m := errPosRegex.FindStringSubmatch(errMsg); m != nil {
		file = m[1] // may be empty if no filename prefix
		if l, err := strconv.Atoi(m[2]); err == nil {
			line = l - 1 // LSP is 0-based
		}
		if c, err := strconv.Atoi(m[3]); err == nil {
			col = c - 1
		}
		message = m[4]
	}

	// If the error is from a different file, return it for cross-file routing
	if file != "" && currentFile != "" && file != currentFile {
		return crossFileDiagResult{
			file:    file,
			line1:   line + 1,
			col1:    col + 1,
			message: message,
		}
	}

	if line < 0 {
		line = 0
	}
	if col < 0 {
		col = 0
	}

	// Compute token length for better error ranges
	tokenLen := 1
	if sourceText != "" && line >= 0 && col >= 0 {
		tokenLen = tokenLengthAt(sourceText, line+1, col+1) // convert to 1-based
	}

	return crossFileDiagResult{
		diag: Diagnostic{
			Range: Range{
				Start: Position{Line: line, Character: col},
				End:   Position{Line: line, Character: col + tokenLen},
			},
			Severity: 1, // Error
			Source:   "dex",
			Message:  message,
		},
	}
}

func makeDiagnosticWithSource(errMsg, sourceText string) Diagnostic {
	result := makeDiagnosticForFileWithSource(errMsg, "", sourceText)
	return result.diag
}

func (s *Server) publishDiagnostics(uri string, diagnostics []Diagnostic) {
	if diagnostics == nil {
		diagnostics = []Diagnostic{}
	}
	if s.lastDiags == nil {
		s.lastDiags = make(map[string][]Diagnostic)
	}
	s.lastDiags[uri] = diagnostics
	s.sendNotification("textDocument/publishDiagnostics", map[string]interface{}{
		"uri":         uri,
		"diagnostics": diagnostics,
	})
}

// --- Helpers ---

// tokenIndexAtPosition returns the index of the token under an LSP position, or
// -1. Go-to-definition needs the index rather than the token so it can look at
// the tokens before it to find a module qualifier.
func tokenIndexAtPosition(tokens []token.Token, pos Position) int {
	for i := range tokens {
		t := &tokens[i]
		if t.Kind == token.TokenEOF {
			continue
		}
		tLine := t.Line - 1
		tCol := t.Col - 1
		tokenLen := utf8.RuneCountInString(t.Value)
		if (t.Kind == token.TokenInt || t.Kind == token.TokenFloat) && t.Raw != "" {
			tokenLen = utf8.RuneCountInString(t.Raw) // 1_000 is five columns
		}
		// A string token's Col is its opening quote and its Value has none, so
		// without the two quotes a click on the last character of an import
		if t.Kind == token.TokenString {
			if t.Raw != "" {
				tokenLen = utf8.RuneCountInString(t.Raw)
			}
			tokenLen += 2
		}
		if tLine == pos.Line && tCol <= pos.Character && tCol+tokenLen > pos.Character {
			return i
		}
	}
	return -1
}

func tokenAtPosition(tokens []token.Token, pos Position) *token.Token {
	// LSP positions are 0-based, tokens are 1-based
	for i := range tokens {
		t := &tokens[i]
		if t.Kind == token.TokenEOF {
			continue
		}
		tLine := t.Line - 1
		tCol := t.Col - 1
		tokenLen := utf8.RuneCountInString(t.Value)

		if tLine == pos.Line && tCol <= pos.Character && tCol+tokenLen > pos.Character {
			return t
		}
	}
	return nil
}

func formatFuncSignature(fn *ast.Function) string {
	var params []string
	for _, p := range fn.Params {
		params = append(params, fmt.Sprintf("%s: %s", p.Name, typeName(p.Type)))
	}
	return fmt.Sprintf("fn(%s): %s", strings.Join(params, ", "), typeName(fn.ReturnType))
}

func typeName(t ast.Type) string {
	return ast.DisplayType(t)
}

// seedParserModuleTypes extracts import paths from tokens and seeds the parser
// with type names from imported modules — both stdlib modules and user .dx
// modules resolved relative to sourceDir. Without these the parser rejects
// qualified type annotations (e.g. wireMessage.WireMessage), struct literal
// syntax, and qualified enum variants for types defined in imported files.
func seedParserModuleTypes(p *parser.Parser, tokens []token.Token, sourceDir string) {
	importPaths := resolve.ExtractImportPaths(tokens)
	for _, name := range stdlib.ModuleTypesForImports(importPaths) {
		p.AddStructName(name)
	}
	if sourceDir != "" {
		for _, mt := range resolve.PreRegisterUserStructs(resolve.ExtractImports(tokens), sourceDir) {
			p.AddModuleType(mt.Module, mt.Name, mt.Kind)
		}
		if aliases, err := resolve.ModuleAliases(resolve.ExtractImports(tokens), sourceDir, ""); err == nil {
			p.SetModuleAliases(aliases)
		}
		if imports, err := resolve.ModuleImports(resolve.ExtractImports(tokens), sourceDir); err == nil {
			p.SetImports(imports)
		}
	}
	p.AddStructName("Exception") // built-in Exception type
	// Telling the parser the name exists is not the same as registering the
	// type: a lookup in the global registry is how hover and completion find a
	// struct's fields, and the build pipeline does both. Registering is
	// idempotent, so every path that seeds a parser can do it.
	ast.RegisterExceptionType()
}

// pathToURI converts a local file path to a file:// URI.
func pathToURI(filePath string) string {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		abs = filePath
	}
	return "file://" + abs
}

// extractUserImportPaths scans tokens for import declarations and returns
// absolute paths to user .dx module files (skipping stdlib imports).
func extractUserImportPaths(tokens []token.Token, sourceDir string) []string {
	var paths []string
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].Kind == token.TokenImport && tokens[i+1].Kind == token.TokenString {
			importPath := tokens[i+1].Value
			// Skip stdlib imports
			if stdlib.Lookup(importPath) != nil {
				continue
			}
			if resolve.IsFolderImport(importPath) {
				files, _ := resolve.FolderFiles(sourceDir, sourceDir, importPath)
				paths = append(paths, files...)
				continue
			}
			// Resolve to absolute .dx file path
			absPath, err := resolve.ImportFile(sourceDir, sourceDir, importPath)
			if err != nil {
				continue
			}
			paths = append(paths, absPath)
		}
	}
	return paths
}

// diagnoseImportedFile reads a .dx file from disk and runs lexer+parser,
// returning any diagnostics found.
func diagnoseImportedFile(filePath string) []Diagnostic {
	source, err := os.ReadFile(filePath)
	if err != nil {
		return nil // file not found — resolve will catch this
	}

	text := string(source)
	var diags []Diagnostic

	lex := lexer.NewWithFile(text, filePath)
	tokens, err := lex.Tokenize()
	if err != nil {
		diags = append(diags, makeDiagnosticWithSource(err.Error(), text))
		return diags
	}

	p := parser.New(tokens)
	seedParserModuleTypes(p, tokens, filepath.Dir(filePath))
	_, parseErrs := p.Parse()
	for _, e := range parseErrs {
		diags = append(diags, makeDiagnosticWithSource(e.Error(), text))
	}

	return diags
}

// tokenLengthAt computes the length of the token at the given 1-based line and
// column in the source text. Returns 1 as a fallback.
func tokenLengthAt(text string, line, col int) int {
	lines := strings.Split(text, "\n")
	if line < 1 || line > len(lines) {
		return 1
	}
	lineText := lines[line-1]
	idx := col - 1 // convert to 0-based
	if idx < 0 || idx >= len(lineText) {
		return 1
	}

	ch := lineText[idx]

	// String literal
	if ch == '"' || ch == '\'' || ch == '`' {
		for i := idx + 1; i < len(lineText); i++ {
			if lineText[i] == ch && (i == 0 || lineText[i-1] != '\\') {
				return i - idx + 1
			}
		}
		return len(lineText) - idx
	}

	// Identifier or keyword
	if isIdentStart(ch) {
		end := idx + 1
		for end < len(lineText) && isIdentContinue(lineText[end]) {
			end++
		}
		return end - idx
	}

	// Number
	if ch >= '0' && ch <= '9' {
		end := idx + 1
		for end < len(lineText) && (lineText[end] >= '0' && lineText[end] <= '9' || lineText[end] == '.') {
			end++
		}
		return end - idx
	}

	// Multi-char operators
	remaining := lineText[idx:]
	for _, op := range []string{"!==", "===", "!=", "==", "<=", ">=", "&&", "||", "++", "--", "+=", "-=", "*=", "/="} {
		if strings.HasPrefix(remaining, op) {
			return len(op)
		}
	}

	return 1
}

func isIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func isIdentContinue(ch byte) bool {
	return isIdentStart(ch) || (ch >= '0' && ch <= '9')
}

// uriToPath converts a file:// URI to a local file path.
func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		// Fallback: strip file:// prefix
		return strings.TrimPrefix(uri, "file://")
	}
	return u.Path
}

// importModuleName returns the effective name used to reference a module:
// the alias if set, otherwise the last path segment.
func importModuleName(imp ast.Import) string {
	if imp.Alias != "" {
		return imp.Alias
	}
	return imp.Path
}

// resolveAliasToPath scans the text for import declarations and returns the
// original path for a given alias name, or "" if not found.
func resolveAliasToPath(alias string, text string) string {
	lex := lexer.New(text)
	tokens, err := lex.Tokenize()
	if err != nil {
		return ""
	}
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].Kind == token.TokenImport && tokens[i+1].Kind == token.TokenString {
			path := tokens[i+1].Value
			// Check for 'as "alias"' after the path
			if i+3 < len(tokens) && tokens[i+2].Kind == token.TokenAs && tokens[i+3].Kind == token.TokenString {
				if tokens[i+3].Value == alias {
					return path
				}
			}
		}
	}
	return ""
}

func resetTypeRegistries() {
	ast.ResetStructTypes()
	ast.ResetChanTypes()
	ast.ResetTaskTypes()
	ast.ResetWeakTypes()
	ast.ResetStructArrayTypes()
	ast.ResetOptionalTypes()
	ast.ResetRefTypes()
	ast.ResetFuncTypes()
	ast.ResetMapTypes()
	ast.ResetEnumTypes()
	ast.ResetInterfaceTypes()
	ast.ResetHandleTypes()
	parser.ResetModuleTemplates()
	stdlib.RegisterAllModuleTypes()
	ast.RegisterExceptionType()
}
