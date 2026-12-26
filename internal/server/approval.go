package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only retain a fingerprint of a pending confirmation, never its arguments.
// A follow-up must come from the same MCP session and can be consumed once.
type challenge struct {
	session     *mcp.ServerSession
	fingerprint [32]byte
	expires     time.Time
}

type approvals struct {
	mu      sync.Mutex
	pending map[string]challenge
}

func (a *approvals) exchange(key string, session *mcp.ServerSession, fingerprint [32]byte) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, c := range a.pending {
		if !now.Before(c.expires) {
			delete(a.pending, k)
		}
	}
	if key != "" {
		c, ok := a.pending[key]
		delete(a.pending, key)
		if !ok || c.session != session || c.fingerprint != fingerprint {
			return "", errors.New("invalid or stale approval")
		}
		return "", nil
	}
	if len(a.pending) >= 128 {
		return "", errors.New("too many pending confirmations")
	}
	if a.pending == nil {
		a.pending = make(map[string]challenge)
	}
	key = rand.Text()
	a.pending[key] = challenge{session, fingerprint, now.Add(5 * time.Minute)}
	return key, nil
}

func (a *approvals) confirm(ctx context.Context, req *mcp.CallToolRequest, name string, p policy.Plan, fingerprint [32]byte) (*mcp.CallToolResult, error) {
	if req == nil || req.Session == nil {
		return nil, errors.New("interactive approval required")
	}
	caps := req.ClientCapabilities()
	if caps == nil || caps.Elicitation == nil || (caps.Elicitation.Form == nil && caps.Elicitation.URL != nil) {
		return nil, errors.New("client does not support form approval")
	}
	var message strings.Builder
	fmt.Fprintf(&message, "Connection %q, node %q", name, p.Node)
	if p.VMID > 0 {
		fmt.Fprintf(&message, ", VMID %d", p.VMID)
	}
	for _, s := range p.Steps {
		fmt.Fprintf(&message, "\n%s — %s", s.Action, s.Effect)
	}
	prompt := &mcp.ElicitParams{
		Mode: "form", Message: message.String(),
		RequestedSchema: map[string]any{
			"type": "object", "required": []string{"approve"},
			"properties": map[string]any{"approve": map[string]any{"type": "boolean", "title": "Approve all listed changes"}},
		},
	}
	var answer *mcp.ElicitResult
	var err error
	if req.ProtocolVersion() >= "2026-07-28" {
		if len(req.Params.InputResponses) > 0 && req.Params.RequestState == "" {
			return nil, errors.New("unexpected approval response")
		}
		key, err := a.exchange(req.Params.RequestState, req.Session, fingerprint)
		if err != nil {
			return nil, err
		}
		if key != "" {
			return &mcp.CallToolResult{RequestState: key, InputRequests: mcp.InputRequestMap{"approval": prompt}}, nil
		}
		answer, _ = req.Params.InputResponses["approval"].(*mcp.ElicitResult)
	} else {
		answer, err = req.Session.Elicit(ctx, prompt)
	}
	if err != nil || answer == nil || answer.Action != "accept" || answer.Content["approve"] != true {
		return nil, errors.New("interactive approval unavailable or declined")
	}
	return nil, nil
}

func snapshot(req *mcp.CallToolRequest, name string, p policy.Plan) ([32]byte, error) {
	var tool, args string
	if req != nil {
		tool = req.Params.Name
		args = string(req.Params.Arguments)
	}
	data, err := json.Marshal([]any{name, tool, args, p})
	if err != nil {
		return [32]byte{}, errors.New("cannot fingerprint change plan")
	}
	return sha256.Sum256(data), nil
}
