package main

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/rs/zerolog"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == sandboxArg {
		fmt.Fprintf(os.Stderr, "sandbox: %v\n", runSandboxShim())
		os.Exit(127)
	}

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if version != "dev" {
		cfg.Server.Version = version
	}

	log, err := newLogger(cfg.Logging)
	if err != nil {
		return fmt.Errorf("failed to initialize logger: %w", err)
	}

	configFile := os.Getenv("MCP_SHELL_SEC_CONFIG_FILE")
	switch {
	case configFile != "":
		log.Info().Str("config_file", configFile).Msg("Loading security config from file")
	case cfg.Security.Enabled:
		log.Info().Msg("No security config file specified, using built-in secure defaults")
	default:
		log.Warn().Msg("SECURITY DISABLED via MCP_SHELL_ALLOW_UNSAFE - all commands run unrestricted")
	}

	log.Info().
		Str("server_name", cfg.Server.Name).
		Str("version", cfg.Server.Version).
		Str("log_level", cfg.Logging.Level).
		Str("log_format", cfg.Logging.Format).
		Bool("security_enabled", cfg.Security.Enabled).
		Msg("Configuration loaded")

	if cfg.Security.Enabled {
		log.Info().
			Str("working_dir", cfg.Security.WorkingDirectory).
			Dur("max_execution_time", cfg.Security.MaxExecutionTime).
			Int("max_output_size", cfg.Security.MaxOutputSize).
			Bool("audit_log", cfg.Security.AuditLog).
			Bool("writes_enabled", cfg.Security.WritesEnabled).
			Bool("sandbox", cfg.Security.Sandbox).
			Int("scripts", len(cfg.Security.Scripts)).
			Msg("Security configuration")
	}

	executor := newCommandExecutor(cfg.Security, log)

	s := newServer(cfg, log)

	if err := registerTools(s, cfg, executor, log); err != nil {
		return fmt.Errorf("register tools: %w", err)
	}

	log.Info().Msg("MCP server initialized, serving on stdio")

	if err := server.ServeStdio(s); err != nil {
		return fmt.Errorf("server error: %w", err)
	}

	return nil
}

func newServer(cfg *Config, log zerolog.Logger) *server.MCPServer {
	opts := []server.ServerOption{
		server.WithToolCapabilities(false),
		server.WithRecovery(),
	}
	if cfg.Security.AuditLog {
		opts = append(opts, server.WithToolHandlerMiddleware(newAuditMiddleware(log)))
	}
	if cfg.Security.Enabled {
		opts = append(opts, server.WithToolHandlerMiddleware(newSerialMiddleware()))
	}
	return server.NewMCPServer(cfg.Server.Name, cfg.Server.Version, opts...)
}

// newSerialMiddleware runs tool calls one at a time. Path checks and the
// operation they protect are separate steps, so a concurrent git_switch or move
// could replace a checked directory with a symlink out of the workspace.
func newSerialMiddleware() server.ToolHandlerMiddleware {
	var mu sync.Mutex

	return func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			mu.Lock()
			defer mu.Unlock()
			return next(ctx, req)
		}
	}
}

func registerTools(s *server.MCPServer, cfg *Config, executor *CommandExecutor, log zerolog.Logger) error {
	if cfg.Security.Enabled {
		ws, err := newWorkspace(cfg.Security.WorkingDirectory)
		if err != nil {
			return fmt.Errorf("workspace: %w", err)
		}
		if cfg.Security.WritesEnabled {
			log.Warn().Msg("writes_enabled: file and git write tools are exposed")
		}
		newFSTools(ws, cfg.Security.MaxOutputSize, cfg.Security.WritesEnabled, log).register(s)
		newGitTools(ws, executor, cfg.Security.WritesEnabled, log).register(s)
		newScriptTools(cfg.Security.Scripts, executor, log).register(s)
		return nil
	}

	shellHandler := newShellHandler(executor, log)

	shellTool := mcp.NewTool(
		"shell_exec",
		mcp.WithDescription(
			"UNRESTRICTED: runs the command through bash -c with no validation. Only available with MCP_SHELL_ALLOW_UNSAFE=1.",
		),
		mcp.WithString("command",
			mcp.Required(),
			mcp.Description("Shell command to execute"),
		),
		mcp.WithBoolean(
			"base64",
			mcp.DefaultBool(false),
			mcp.Description(
				"Return stdout/stderr as base64-encoded strings (useful for binary data)",
			),
		),
	)

	s.AddTool(shellTool, shellHandler.handle)

	return nil
}
