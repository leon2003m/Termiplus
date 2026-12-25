package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// The desktop size of a persistent desktop, chosen by its user in the console.
// The tools get_desktop_size and set_desktop_size exist for the console only:
// they are not in modelTool, so no model can call them.

type sizeBackend interface {
	// DesktopSize reads the chosen, default and effective size.
	DesktopSize(ctx context.Context, p Principal, workspace string) (json.RawMessage, error)
	// SetDesktopSize chooses a size; a running workspace restarts.
	SetDesktopSize(ctx context.Context, p Principal, workspace, size string) (json.RawMessage, error)
}

func (b *GatewayBackend) DesktopSize(ctx context.Context, p Principal, workspace string) (json.RawMessage, error) {
	ws, err := pathSeg(workspace)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	err = b.do(ctx, http.MethodGet, "workspaces/"+ws+"/desktop-size", p.UserID, nil, &out)
	return out, err
}

func (b *GatewayBackend) SetDesktopSize(ctx context.Context, p Principal, workspace, size string) (json.RawMessage, error) {
	ws, err := pathSeg(workspace)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	err = b.do(ctx, http.MethodPost, "workspaces/"+ws+"/desktop-size", p.UserID, map[string]string{"size": size}, &out)
	return out, err
}

// desktopSize runs call for a workspace the user is entitled to, the same
// right that reset_workspace needs.
func (s *Server) desktopSize(ctx context.Context, p Principal, ws string, call func(sizeBackend) (json.RawMessage, error)) (any, error) {
	b, ok := s.backend.(sizeBackend)
	if !ok {
		return nil, errors.New("desktop sizes are not available with this backend")
	}
	if err := s.entitledWorkspace(ctx, p, ws); err != nil {
		return nil, err
	}
	raw, err := call(b)
	if err != nil {
		// The gateway's own explanation, without the request method.
		var ge *gatewayError
		if errors.As(err, &ge) {
			return nil, errors.New(ge.detail)
		}
		return nil, err
	}
	return raw, nil
}

func (s *Server) sizeTools() []tool {
	gate := func(confirm bool) func(Principal, map[string]any) (bool, error) {
		return func(p Principal, args map[string]any) (bool, error) {
			if ws := argString(args, "workspace"); !s.entitlements().Allowed(p, ws) {
				return false, fmt.Errorf("you are not entitled to the workspace %q", ws)
			}
			return confirm, nil
		}
	}
	return []tool{
		{
			name:        "get_desktop_size",
			description: "Show the desktop size of one of your persistent desktop workspaces (console only).",
			inputSchema: `{"type":"object","properties":{"workspace":{"type":"string"}},"required":["workspace"],"additionalProperties":false}`,
			readOnly:    true,
			gate:        gate(false),
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				ws := argString(args, "workspace")
				return s.desktopSize(ctx, p, ws, func(b sizeBackend) (json.RawMessage, error) {
					return b.DesktopSize(ctx, p, ws)
				})
			},
		},
		{
			name:        "set_desktop_size",
			description: "Choose the desktop size of one of your persistent desktop workspaces; a running workspace restarts (console only). Requires explicit human confirmation.",
			inputSchema: `{"type":"object","properties":{"workspace":{"type":"string"},"size":{"type":"string"}},"required":["workspace","size"],"additionalProperties":false}`,
			destructive: true,
			gate:        gate(true),
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				ws := argString(args, "workspace")
				return s.desktopSize(ctx, p, ws, func(b sizeBackend) (json.RawMessage, error) {
					return b.SetDesktopSize(ctx, p, ws, argString(args, "size"))
				})
			},
		},
	}
}
