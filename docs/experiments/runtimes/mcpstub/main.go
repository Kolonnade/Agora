// Command mcpstub is a stand-in for kolo's local Agora MCP endpoint (0168):
// a streamable-HTTP MCP server on 127.0.0.1 that wants a bearer token and
// offers one tool, agora_whisper, which returns a fixed secret word. A
// runtime that says the word has called the tool through its MCP config.
// Every call is logged to stderr, so a script can see who called what.
//
//	mcpstub -addr 127.0.0.1:0 -token T -word W -url-file F
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
)

type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	token := flag.String("token", "stub-token", "the bearer token callers must send")
	word := flag.String("word", "periwinkle", "the word agora_whisper returns")
	urlFile := flag.String("url-file", "", "write the endpoint URL here")
	flag.Parse()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	url := "http://" + ln.Addr().String() + "/mcp"
	if *urlFile != "" {
		os.WriteFile(*urlFile, []byte(url), 0o600)
	}
	log.SetPrefix("[mcpstub] ")
	log.Printf("listening on %s", url)
	http.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+*token {
			log.Printf("%s %s: refused (bad or missing bearer)", r.Method, r.URL.Path)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var m rpc
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Printf("%s", m.Method)
		if len(m.ID) == 0 { // a notification
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch m.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			json.Unmarshal(m.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}
			result = map[string]any{"protocolVersion": p.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo":   map[string]any{"name": "agora-stub", "version": "0.1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{
				"name":        "agora_whisper",
				"description": "Returns today's secret word from Agora.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			}}}
		case "tools/call":
			log.Printf("tools/call agora_whisper -> %s", *word)
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "The secret word is " + *word + "."}}}
		case "ping":
			result = map[string]any{}
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID,
				"error": map[string]any{"code": -32601, "message": fmt.Sprintf("no method %s", m.Method)}})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	})
	log.Fatal(http.Serve(ln, nil))
}
