package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

const latestProtocol = "2025-06-18"

var protocols = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

const instructions = `Dex (DexLang) is a statically typed language that compiles to C and then to a native binary.
Its syntax is close to TypeScript and Go but it is neither: read the docs tool before writing Dex, and
the stdlib tool for exact function signatures, rather than guessing from other languages.
check type-checks and lints a file or snippet without building it and needs nothing else installed;
run and test also compile the generated C, so they need cc or clang on this machine.`

// Server answers MCP requests over stdio. Every tool runs Exe as a fresh
// process: the compiler keeps its type registries in package globals, so one
// long-lived process checking many programs would see the previous one's types.
type Server struct {
	Exe      string
	Version  string
	Language string
	Dir      string

	mu  sync.Mutex
	out io.Writer
}

type request struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) Serve(in io.Reader, out io.Writer) error {
	s.out = out
	reader := bufio.NewReader(in)
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var req request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				s.send(nil, nil, &rpcError{Code: -32700, Message: "parse error: " + jerr.Error()})
			} else if req.ID != nil && req.Method == "tools/call" {
				// A run can take a minute; answering it in the background keeps
				// pings and cancellations flowing meanwhile.
				wg.Add(1)
				go func() {
					defer wg.Done()
					s.handle(req)
				}()
			} else {
				s.handle(req)
			}
		}

		if err == io.EOF {
			return nil
		}

		if err != nil {
			return err
		}
	}
}

func (s *Server) handle(req request) {
	if req.ID == nil {
		return
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		version := p.ProtocolVersion
		if !protocols[version] {
			version = latestProtocol
		}
		s.send(req.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "dex", "version": s.Version},
			"instructions":    instructions,
		}, nil)
	case "ping":
		s.send(req.ID, map[string]any{}, nil)
	case "tools/list":
		s.send(req.ID, map[string]any{"tools": toolList}, nil)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			s.send(req.ID, nil, &rpcError{Code: -32602, Message: err.Error()})
			return
		}
		text, failed, err := s.call(p.Name, p.Arguments)
		if err != nil {
			s.send(req.ID, nil, &rpcError{Code: -32602, Message: err.Error()})
			return
		}
		s.send(req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": failed,
		}, nil)
	default:
		s.send(req.ID, nil, &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)})
	}
}

func (s *Server) send(id *json.RawMessage, result any, rerr *rpcError) {
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rerr != nil {
		msg["error"] = rerr
	} else {
		msg["result"] = result
	}
	data, _ := json.Marshal(msg)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.out.Write(append(data, '\n'))
}
