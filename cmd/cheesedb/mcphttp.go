package main

// /mcp on `cheesedb serve --mcp`: the tools of `cheesedb mcp`, for apps
// that connect to a URL instead of starting a program (MCP's "Streamable
// HTTP" transport). Claude Code, for example:
//
//	claude mcp add --transport http cheesedb https://host:7700/mcp \
//	    --header "Authorization: Bearer <agent token>"
//
// It runs behind the server's own checks (server.Options.AgentRoutes): the
// token picks the agent exactly as for /v1, and Origin, Host, the request
// limits and the body size apply. So /mcp can do nothing the same token
// could not already do through /v1.
//
// Kept small on purpose:
//   - one JSON-RPC message per POST, one JSON answer; no event streams, so
//     GET and DELETE get 405;
//   - no sessions: every request carries the token, so there is no session
//     id to steal or guess;
//   - the server never asks the app a question (no elicitation), so recall
//     relies on its preview and confirm code, plus the app's approval of
//     each tool call;
//   - no search and no vectors: the server never calls a model.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"

	"github.com/govinargo-labs/cheesedb"
	"github.com/govinargo-labs/cheesedb/internal/server"
	"github.com/govinargo-labs/cheesedb/internal/tools"
)

// mcpRoutes are the routes `serve --mcp` adds. GET and DELETE are listed
// only to answer 405, which tells an app there is no event stream and no
// session to end (a 404 could look like a wrong URL).
func mcpRoutes(logw io.Writer) map[string]server.AgentHandler {
	h := mcpHTTP(logw)
	return map[string]server.AgentHandler{"POST /mcp": h, "GET /mcp": h, "DELETE /mcp": h}
}

func mcpHTTP(logw io.Writer) server.AgentHandler {
	return func(w http.ResponseWriter, r *http.Request, a *cheesedb.Agent) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			mcpFail(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST one JSON-RPC message")
			return
		}
		// Sent by apps after initialize. One we do not speak is refused, as
		// the transport asks; a missing one is fine (older apps).
		if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(mcpVersions, v) {
			mcpFail(w, http.StatusBadRequest, "bad_request", "unsupported MCP-Protocol-Version "+v)
			return
		}
		body, err := io.ReadAll(r.Body) // capped by the server (AgentRoutes)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			mcpFail(w, http.StatusRequestEntityTooLarge, "too_large", "message too large")
			return
		}
		if err != nil {
			mcpFail(w, http.StatusBadRequest, "bad_request", "reading the body failed")
			return
		}
		// Batches left the protocol in 2025-06-18, and one answer per
		// request keeps the limits per message.
		if t := bytes.TrimSpace(body); len(t) > 0 && t[0] == '[' {
			server.WriteJSON(w, http.StatusBadRequest, &rpcResponse{JSONRPC: "2.0", Error: &rpcError{-32600, "batches are not supported"}})
			return
		}
		// The server has already checked this header opens a; its hash ties
		// recall's confirm codes to this caller (tools.Host.Bind).
		bind := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		resp := newHTTPSession(a, bind[:], logw, server.GuardOf(r)).handle(body)
		if resp == nil { // a notification or a reply: nothing to answer
			w.WriteHeader(http.StatusAccepted)
			return
		}
		server.WriteJSON(w, http.StatusOK, resp)
	}
}

// newHTTPSession is the session for one request. The agent was opened for
// the request and is closed after it, so the tools get it as it is and
// must not close it.
func newHTTPSession(a *cheesedb.Agent, bind []byte, logw io.Writer, guard func(string) (bool, error)) *mcpSession {
	return &mcpSession{
		h:       tools.Host{Open: func() (*cheesedb.Agent, func(), error) { return a, func() {}, nil }, Bind: bind, Guard: guard},
		noAsk:   true,
		errText: toolErrText(logw),
	}
}

// toolErrText shows the model a tool's error, unless it is the server's own
// failure (a damaged or broken log, a file error): its text can name files,
// which name the store folder and, in hex, the agent. Those go to the log
// without paths, as /v1 does.
func toolErrText(logw io.Writer) func(error) string {
	return func(err error) string {
		var pe *fs.PathError
		var le *os.LinkError
		var se *os.SyscallError
		if errors.Is(err, cheesedb.ErrCorrupt) || errors.Is(err, cheesedb.ErrBroken) || errors.Is(err, cheesedb.ErrClosed) ||
			errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se) {
			if logw != nil {
				fmt.Fprintf(logw, "error: mcp: %s\n", server.WithoutPaths(err.Error()))
			}
			return "internal error; see the server's log"
		}
		return err.Error()
	}
}

func mcpFail(w http.ResponseWriter, status int, code, msg string) {
	server.WriteJSON(w, status, map[string]string{"error": code, "message": msg})
}
