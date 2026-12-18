package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

var mcpTools = []map[string]any{
	{
		"name":        "gh_cli",
		"description": "Run any GitHub CLI (gh) command directly (repos, actions, releases, secrets, codespaces, issues, PRs, workflows).",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments passed to gh, e.g. [\"repo\",\"list\",\"--limit\",\"20\"]"},
				"stdin":       map[string]any{"type": "string", "description": "Optional stdin (e.g. secret value for gh secret set)"},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 60, max 300)"},
			},
			"required": []string{"args"},
		},
	},
	{
		"name":        "gh_api",
		"description": "Fast direct GitHub REST or GraphQL API call without spawning subprocess.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"method":   map[string]any{"type": "string", "description": "HTTP method: GET, POST, PUT, PATCH, DELETE (default GET)"},
				"endpoint": map[string]any{"type": "string", "description": "API path like /user/repos or /graphql"},
				"body":     map[string]any{"type": "object", "description": "Optional JSON request body"},
			},
			"required": []string{"endpoint"},
		},
	},
	{
		"name":        "codespace_exec",
		"description": "Run a bash/git/build command inside a GitHub Codespace over pure-Go SSH via gh codespace ssh --stdio.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"codespace":   map[string]any{"type": "string", "description": "Codespace name (from gh codespace list)"},
				"command":     map[string]any{"type": "string", "description": "Shell command to execute inside the codespace"},
				"user":        map[string]any{"type": "string", "description": "Optional SSH user (default tries codespace, vscode, root)"},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 120, max 600)"},
			},
			"required": []string{"codespace", "command"},
		},
	},
	{
		"name":        "codespace_file",
		"description": "Read or write a file inside a GitHub Codespace without shell escaping issues.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"codespace": map[string]any{"type": "string", "description": "Codespace name"},
				"action":    map[string]any{"type": "string", "enum": []string{"read", "write"}},
				"path":      map[string]any{"type": "string", "description": "Remote file path"},
				"content":   map[string]any{"type": "string", "description": "Content to write (for action=write)"},
				"base64":    map[string]any{"type": "boolean", "description": "Treat content as base64"},
				"user":      map[string]any{"type": "string", "description": "Optional SSH user"},
			},
			"required": []string{"codespace", "action", "path"},
		},
	},
}

func (s *MCPServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-t.C:
				_, _ = fmt.Fprint(w, ": keep-alive\n\n")
				flusher.Flush()
			}
		}
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "read error"}})
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid json"}})
		return
	}

	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		proto := "2025-03-26"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &p) == nil && p.ProtocolVersion != "" {
			proto = p.ProtocolVersion
		}
		writeJSON(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "gh-mcp-android", "version": "1.0.0"},
			},
		})
	case "ping":
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": mcpTools}})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}})
			return
		}
		text, isErr := s.callTool(r.Context(), params.Name, params.Arguments)
		writeJSON(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
				"isError": isErr,
			},
		})
	default:
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}})
	}
}

func (s *MCPServer) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	switch name {
	case "gh_cli":
		var a struct {
			Args       []string `json:"args"`
			Stdin      string   `json:"stdin"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil || len(a.Args) == 0 {
			return "args array is required", true
		}
		timeout := 60 * time.Second
		if a.TimeoutSec > 0 {
			if a.TimeoutSec > 300 {
				a.TimeoutSec = 300
			}
			timeout = time.Duration(a.TimeoutSec) * time.Second
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, s.cfg.GhBin, a.Args...)
		cmd.Env = s.cfg.ghEnv()
		if a.Stdin != "" {
			cmd.Stdin = strings.NewReader(a.Stdin)
		}
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		res := outBuf.String()
		if errBuf.Len() > 0 {
			if res != "" {
				res += "\n--- STDERR ---\n"
			}
			res += errBuf.String()
		}
		if err != nil {
			if res == "" {
				res = err.Error()
			} else {
				res += "\n[exit error: " + err.Error() + "]"
			}
			return truncateOutput(res, 120000), true
		}
		if res == "" {
			res = "(ok, empty output)"
		}
		return truncateOutput(res, 120000), false

	case "gh_api":
		var a struct {
			Method   string         `json:"method"`
			Endpoint string         `json:"endpoint"`
			Body     map[string]any `json:"body"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil || strings.TrimSpace(a.Endpoint) == "" {
			return "endpoint is required", true
		}
		method := strings.ToUpper(strings.TrimSpace(a.Method))
		if method == "" {
			method = http.MethodGet
		}
		ep := strings.TrimSpace(a.Endpoint)
		if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
			if !strings.HasPrefix(ep, "/") {
				ep = "/" + ep
			}
			ep = "https://api.github.com" + ep
		}
		var reqBody io.Reader
		if a.Body != nil {
			b, _ := json.Marshal(a.Body)
			reqBody = bytes.NewReader(b)
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(cctx, method, ep, reqBody)
		if err != nil {
			return err.Error(), true
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "gh-mcp-android/1.0")
		if a.Body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if s.cfg.GhToken != "" {
			req.Header.Set("Authorization", "Bearer "+s.cfg.GhToken)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error(), true
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		out := fmt.Sprintf("HTTP %d\n%s", resp.StatusCode, string(b))
		return truncateOutput(out, 120000), resp.StatusCode >= 400

	case "codespace_exec":
		var a struct {
			Codespace  string `json:"codespace"`
			Command    string `json:"command"`
			User       string `json:"user"`
			TimeoutSec int    `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil || a.Codespace == "" || a.Command == "" {
			return "codespace and command are required", true
		}
		timeout := 120 * time.Second
		if a.TimeoutSec > 0 {
			if a.TimeoutSec > 600 {
				a.TimeoutSec = 600
			}
			timeout = time.Duration(a.TimeoutSec) * time.Second
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		stdout, stderr, code, err := runCodespaceSSH(cctx, s.cfg, a.Codespace, a.User, a.Command, nil)
		if err != nil {
			return err.Error(), true
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("exit_code: %d\n", code))
		if stdout != "" {
			sb.WriteString(stdout)
		}
		if stderr != "" {
			if stdout != "" {
				sb.WriteString("\n--- STDERR ---\n")
			}
			sb.WriteString(stderr)
		}
		return truncateOutput(sb.String(), 120000), code != 0

	case "codespace_file":
		var a struct {
			Codespace string `json:"codespace"`
			Action    string `json:"action"`
			Path      string `json:"path"`
			Content   string `json:"content"`
			Base64    bool   `json:"base64"`
			User      string `json:"user"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil || a.Codespace == "" || a.Path == "" {
			return "codespace, action, and path are required", true
		}
		cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		out, err := codespaceReadWriteFile(cctx, s.cfg, a.Codespace, a.User, a.Action, a.Path, a.Content, a.Base64)
		if err != nil {
			return err.Error(), true
		}
		return truncateOutput(out, 120000), false

	default:
		return "unknown tool: " + name, true
	}
}

func truncateOutput(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n... [truncated %d bytes]", len(s)-max)
}
