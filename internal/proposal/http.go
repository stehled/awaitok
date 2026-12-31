package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"io"
	"log/slog"
	"net/http"
	"strings"
)

type Verify func(*http.Request) (catalog.Principal, error)

// Handler accepts only principals verified for the MCP channel.
func Handler(d *catalog.Deployment, s *Store, reports *activity.Reporter, verify Verify) http.Handler {
	active := newLimiter(d.Access.MCP.Requests, d.Access.MCP.RequestsPerUser)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if verify == nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		p, err := verify(r)
		if err != nil || p.Issuer == "" || p.Subject == "" {
			http.Error(w, "unauthorized", 401)
			return
		}
		// Take a slot before reading the body, which a client can send slowly.
		if !active.acquire(p) {
			http.Error(w, "too many concurrent requests", http.StatusTooManyRequests)
			return
		}
		defer active.release(p)
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			var oversized *http.MaxBytesError
			if errors.As(err, &oversized) {
				http.Error(w, "request too large", 413)
				return
			}
			if err != nil || catalog.CheckJSON(raw) != nil {
				http.Error(w, "invalid JSON or duplicate member", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		w.Header().Set("Cache-Control", "private, no-store")
		server := mcp.NewServer(&mcp.Implementation{Name: "awaitok", Version: "dev"}, &mcp.ServerOptions{
			// Tools never change within a request. Without listChanged,
			// subscriptions/listen returns at once instead of holding a slot.
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
			SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.CacheScope = "private" },
		})
		authorized := map[string]bool{"get_action": true}
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
				// SDK callbacks can run outside the HTTP server's recovery boundary.
				defer func() {
					if recover() != nil {
						activity.Log(slog.LevelError, "mcp", "request_failed")
						reports.Panic("mcp")
						result, err = nil, errors.New("request unavailable")
					}
				}()
				if call, ok := req.(*mcp.CallToolRequest); ok && (call.Params == nil || !authorized[call.Params.Name]) {
					return invalid([]fieldError{{"/name", "unknown tool"}}), nil
				}
				return next(ctx, method, req)
			}
		})
		s.workflowTools(server, d, p, authorized)
		s.fileTools(server, d, p, authorized)
		server.AddTool(&mcp.Tool{
			Name:        "get_action",
			Description: "Read the review status of your own action.",
			InputSchema: json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"action_id":{"type":"string","minLength":1}},"required":["action_id"],"additionalProperties":false}`),
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			json.Unmarshal(req.Params.Arguments, &args)
			id, _ := args["action_id"].(string)
			if id == "" || len(args) != 1 {
				return failure("invalid action_id"), nil
			}
			value, err := s.lookup(ctx, p, id)
			if err == nil {
				value.Output, err = published(ctx, s.db, d, p, id)
			}
			if err != nil {
				return failure("action unavailable"), nil
			}
			return success(value), nil
		})
		for _, action := range d.Actions {
			if !d.Allows(p, action, "propose") {
				continue
			}
			var choices []string
			for _, id := range action.Connections {
				if d.AllowsConnection(p, action, id, "use") {
					choices = append(choices, id)
				}
			}
			if len(choices) == 0 {
				continue
			}
			authorized[action.ToolName()] = true
			server.AddTool(&mcp.Tool{Name: action.ToolName(), Description: action.Definition.Description, InputSchema: inputSchema(action, choices)}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				payload, requestID, connection, fields := parseArguments(req.Params.Arguments)
				if !d.AllowsConnection(p, action, connection, "use") {
					fields = append(fields, fieldError{"/connection", "unavailable"})
				}
				if len(fields) > 0 {
					activity.Log(slog.LevelWarn, "proposal", "proposal_invalid")
					return invalid(fields), nil
				}
				value, err := s.propose(ctx, p, d.RolesFor(p), action, connection, d.Connections[connection], payload, requestID)
				if err != nil {
					if errors.Is(err, errAttachment) {
						return failure(err.Error()), nil
					}
					if errors.Is(err, errEnvelopeSize) {
						return invalid([]fieldError{{"/payload", err.Error()}}), nil
					}
					if errors.Is(err, errRequestConflict) {
						activity.Log(slog.LevelWarn, "proposal", "proposal_conflict")
						result := failure(err.Error())
						result.StructuredContent = map[string]any{"status": 409, "code": "request_id_conflict"}
						return result, nil
					}
					var validation *jsonschema.ValidationError
					if errors.As(err, &validation) {
						collect(validation, &fields)
						activity.Log(slog.LevelWarn, "proposal", "proposal_invalid")
						return invalid(fields), nil
					}
					activity.Log(slog.LevelError, "proposal", "proposal_failed")
					reports.Failure("proposal")
					return failure("proposal unavailable"), nil
				}
				if value.Status == "pending" || value.Status == "blocked" {
					value.ReviewURL = d.Access.ReviewOrigin() + "/actions/" + value.ID
				}
				return success(value), nil
			})
		}
		// Use SSE when listed first. JSON remains available for clients that prefer it.
		stream := strings.HasPrefix(strings.TrimSpace(r.Header.Get("Accept")), "text/event-stream")
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: !stream}).ServeHTTP(w, r)
	})
}

func inputSchema(a catalog.Action, choices []string) any {
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(a.ProposalSchema, &payload) // Compiled at startup.
	// Local references resolve against the contract root even inside the wrapper.
	if payload["$defs"] != nil {
		payload["$id"] = json.RawMessage(`"https://awaitok.invalid/schema"`)
	}
	return map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object", "additionalProperties": false, "required": []string{"payload", "connection"},
		"properties": map[string]any{
			"connection": map[string]any{"type": "string", "enum": choices},
			"payload":    payload,
			"request_id": map[string]any{"type": "string", "minLength": 1},
		},
	}
}

func failure(reason string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: reason}}}
}
func success(value any) *mcp.CallToolResult {
	data, _ := json.Marshal(value)
	return &mcp.CallToolResult{StructuredContent: value, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
}
