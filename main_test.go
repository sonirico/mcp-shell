package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegisterTools(t *testing.T) {
	logger := zerolog.Nop()

	t.Run("security enabled registers typed tools, not shell_exec", func(t *testing.T) {
		cfg := &Config{Security: SecurityConfig{Enabled: true, WorkingDirectory: t.TempDir()}}
		executor := newCommandExecutor(cfg.Security, logger)
		s := server.NewMCPServer("t", "0")

		require.NoError(t, registerTools(s, cfg, executor, logger))

		tools := s.ListTools()
		assert.Contains(t, tools, "read_file")
		assert.Contains(t, tools, "git_status")
		assert.NotContains(t, tools, "shell_exec")
	})

	t.Run("security disabled registers only shell_exec", func(t *testing.T) {
		cfg := &Config{Security: SecurityConfig{Enabled: false}}
		executor := newCommandExecutor(cfg.Security, logger)
		s := server.NewMCPServer("t", "0")

		require.NoError(t, registerTools(s, cfg, executor, logger))

		tools := s.ListTools()
		names := make([]string, 0, len(tools))
		for name := range tools {
			names = append(names, name)
		}
		assert.Equal(t, []string{"shell_exec"}, names)
	})
}

func TestRun(t *testing.T) {
	t.Run("workspace resolution error is wrapped and returned", func(t *testing.T) {
		// Arrange
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))

		cfgPath := filepath.Join(dir, "sec.yaml")
		cfgYAML := fmt.Sprintf("security:\n  working_directory: %q\n", filepath.Join(blocker, "sub"))
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o644))

		t.Setenv("MCP_SHELL_SEC_CONFIG_FILE", cfgPath)
		t.Setenv("MCP_SHELL_ALLOW_UNSAFE", "")

		// Act
		err := run()

		// Assert
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workspace:")
	})

	t.Run("security enabled registers fs tools and serves until stdin closes", func(t *testing.T) {
		// Arrange
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "sec.yaml")
		cfgYAML := fmt.Sprintf("security:\n  working_directory: %q\n", dir)
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o644))

		t.Setenv("MCP_SHELL_SEC_CONFIG_FILE", cfgPath)
		t.Setenv("MCP_SHELL_ALLOW_UNSAFE", "")

		r, w, err := os.Pipe()
		require.NoError(t, err)
		origStdin := os.Stdin
		os.Stdin = r
		t.Cleanup(func() { os.Stdin = origStdin })
		require.NoError(t, w.Close())

		done := make(chan error, 1)
		go func() { done <- run() }()

		// Act & Assert
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("run() did not return after stdin closed")
		}
	})

	t.Run("writes_enabled registers write tools and serves until stdin closes", func(t *testing.T) {
		// Arrange
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "sec.yaml")
		cfgYAML := fmt.Sprintf("security:\n  working_directory: %q\n  writes_enabled: true\n", dir)
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o644))

		t.Setenv("MCP_SHELL_SEC_CONFIG_FILE", cfgPath)
		t.Setenv("MCP_SHELL_ALLOW_UNSAFE", "")

		r, w, err := os.Pipe()
		require.NoError(t, err)
		origStdin := os.Stdin
		os.Stdin = r
		t.Cleanup(func() { os.Stdin = origStdin })
		require.NoError(t, w.Close())

		done := make(chan error, 1)
		go func() { done <- run() }()

		// Act & Assert
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("run() did not return after stdin closed")
		}
	})
}

func TestNewServer(t *testing.T) {
	// Not parallel: other tests change the process-wide zerolog level.
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })

	newTestCall := func(t *testing.T, cfg *Config, logger zerolog.Logger, handler server.ToolHandlerFunc) string {
		t.Helper()
		s := newServer(cfg, logger)
		s.AddTool(mcp.NewTool("probe"), handler)
		response := s.HandleMessage(context.Background(), json.RawMessage(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"probe","arguments":{"path":"a.txt","content":"file body"}}}`,
		))
		encoded, err := json.Marshal(response)
		require.NoError(t, err)
		return string(encoded)
	}
	succeed := func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("ok"), nil
	}

	t.Run("a panicking tool still answers the client", func(t *testing.T) {
		response := newTestCall(t, &Config{}, zerolog.Nop(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) { panic("boom") })

		assert.Contains(t, response, "boom")
	})

	t.Run("secure mode runs one tool at a time", func(t *testing.T) {
		var entered atomic.Int32
		bothEntered := make(chan struct{})
		s := newServer(&Config{Security: SecurityConfig{Enabled: true}}, zerolog.Nop())
		s.AddTool(mcp.NewTool("probe"), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			defer entered.Add(-1)
			select {
			case <-bothEntered:
			case <-time.After(200 * time.Millisecond):
			}
			return succeed(ctx, req)
		})

		var calls sync.WaitGroup
		for range 2 {
			calls.Go(func() {
				s.HandleMessage(context.Background(), json.RawMessage(
					`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"probe"}}`,
				))
			})
		}
		calls.Wait()

		select {
		case <-bothEntered:
			t.Fatal("two tool calls overlapped")
		default:
		}
	})

	t.Run("audit_log records the call without file contents", func(t *testing.T) {
		var logs bytes.Buffer

		newTestCall(t, &Config{Security: SecurityConfig{AuditLog: true}}, zerolog.New(&logs), succeed)

		assert.Contains(t, logs.String(), `"tool":"probe"`)
		assert.Contains(t, logs.String(), "a.txt")
		assert.NotContains(t, logs.String(), "file body")
	})

	t.Run("audit_log false records nothing", func(t *testing.T) {
		var logs bytes.Buffer

		newTestCall(t, &Config{}, zerolog.New(&logs), succeed)

		assert.Empty(t, logs.String())
	})
}
