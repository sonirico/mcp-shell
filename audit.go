package main

import (
	"context"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/rs/zerolog"
)

// auditOmittedArguments carry file contents, which do not belong in a log.
var auditOmittedArguments = []string{"content", "old_string", "new_string"}

// newAuditMiddleware logs every tool call with its arguments and outcome.
func newAuditMiddleware(logger zerolog.Logger) server.ToolHandlerMiddleware {
	logger = logger.With().Str("component", "audit").Logger()

	return func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result, err := next(ctx, req)

			arguments := make(map[string]any)
			for name, value := range req.GetArguments() {
				if !slices.Contains(auditOmittedArguments, name) {
					arguments[name] = value
				}
			}
			logger.Info().
				Str("tool", req.Params.Name).
				Interface("arguments", arguments).
				Bool("failed", err != nil || result == nil || result.IsError).
				Msg("Tool call")

			return result, err
		}
	}
}
