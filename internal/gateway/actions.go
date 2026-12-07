package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/allenvissong-source/starry-cli/pkg/actions"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type protocolAction struct {
	definition actions.Definition
	schema     *jsonschema.Schema
}

var protocolActions = sync.OnceValue(func() []protocolAction {
	var result []protocolAction
	for _, definition := range actions.All() {
		if !definition.Tool {
			continue
		}
		schema, err := jsonschema.ForType(definition.InputType, nil)
		if err != nil {
			panic(fmt.Sprintf("action %s schema: %v", definition.Name, err))
		}
		result = append(result, protocolAction{definition, schema})
	}
	return result
})

func addAction(server *mcp.Server, b *backend, identity requestIdentity, action protocolAction) {
	definition := action.definition
	mcp.AddTool(server, &mcp.Tool{
		Name: definition.Name, Description: definition.Description, InputSchema: action.schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: !definition.Write, IdempotentHint: definition.Write},
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ json.RawMessage) (*mcp.CallToolResult, map[string]any, error) {
		// The SDK validates the shared schema. Dispatch the original JSON so that
		// explicit nulls, omitted fields and large version integers stay distinct.
		out, err := b.Call(ctx, identity.token, definition.Name, req.Params.Arguments)
		if err != nil {
			return toolError(err)
		}
		if out["state"] == "outcome_unknown" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Publishing outcome unknown. Preserve the original requestKey and payload; query or retry with that key."}}}, out, nil
		}
		return nil, out, nil
	})
}
