package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"unicode/utf8"

	"github.com/bropines/tailshare/extensions"
)

var toolID = regexp.MustCompile("^[a-z][a-z0-9._-]{0,63}$")

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func run(ctx context.Context, b extensions.Backend, req request) (result any, fault *rpcError) {
	// Never include callback errors or panic values in client-visible text.
	defer func() {
		if recover() != nil {
			result = nil
			fault = internalError
		}
	}()
	p := req.params
	list := req.method == "tools/list"
	for key := range p {
		if key != "_meta" && (list || (key != "name" && key != "arguments")) {
			return nil, invalidParams
		}
	}
	name := text(p["name"])
	args := p["arguments"]
	if args == nil {
		args = json.RawMessage("{}")
	}
	if !list && (name == "" || len(args) > extensions.MaxBytes || fields(args) == nil) {
		return nil, invalidParams
	}

	// Resolve names against a fresh ACL-filtered view even for direct calls.
	// Backend.Call must independently authorize and validate at use time.
	items, err := b.List(ctx)
	if err != nil || len(items) > 64 {
		return nil, internalError
	}
	tools := make([]tool, 0, len(items))
	seen := map[string]bool{}
	var selected extensions.Descriptor
	for _, item := range items {
		key := item.ID + "_v" + strconv.Itoa(item.Version)
		if seen[key] || !toolID.MatchString(item.ID) || item.Version < 1 || item.Version > 65535 ||
			len(item.Description) > extensions.MaxBytes || len(item.InputSchema) > extensions.MaxBytes ||
			text(fields(item.InputSchema)["type"]) != "object" {
			return nil, internalError
		}
		seen[key] = true
		tools = append(tools, tool{key, item.Description, item.InputSchema})
		if key == name {
			selected = item
		}
	}
	if list {
		sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		return object{"tools": tools}, nil
	}
	if selected.ID == "" {
		return nil, invalidParams
	}
	if ctx.Err() != nil {
		return nil, internalError
	}
	raw, err := b.Call(ctx, selected.ID, selected.Version, args)
	switch {
	case errors.Is(err, extensions.ErrDenied):
		return nil, invalidParams
	case errors.Is(err, extensions.ErrInvalid):
		return toolResult("Invalid tool arguments", true), nil
	case errors.Is(err, extensions.ErrBusy):
		return toolResult("Tool busy", true), nil
	case err != nil:
		return toolResult("Tool execution failed", true), nil
	case len(raw) > extensions.MaxBytes || !utf8.Valid(raw) || fields(raw) == nil:
		return nil, internalError
	default:
		return toolResult(string(raw), false), nil
	}
}

func toolResult(text string, failed bool) object {
	return object{"content": []object{{"type": "text", "text": text}}, "isError": failed}
}
