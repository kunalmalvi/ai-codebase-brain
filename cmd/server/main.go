package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/codebase-brain/internal/config"
	"github.com/codebase-brain/internal/logger"
	"github.com/codebase-brain/internal/mcp"
	"github.com/codebase-brain/internal/watcher"
	"github.com/mark3labs/mcp-go/server"
)

func main() {
	cfg := config.Default()
	if configPath := os.Getenv("CONFIG_PATH"); configPath != "" {
		loaded, err := config.Load(configPath)
		if err != nil {
			fatal("failed to load config: %v", err)
		}
		cfg = loaded
	}
	if err := cfg.ApplyEnv(); err != nil {
		fatal("invalid environment configuration: %v", err)
	}
	if err := mcp.Initialize(cfg); err != nil {
		fatal("failed to initialize runtime: %v", err)
	}
	defer func() {
		if err := mcp.Close(); err != nil {
			logger.Warn("failed to close index cleanly: %v", err)
		}
	}()

	mcpServer := server.NewMCPServer(
		"AI Codebase Brain",
		"1.0.0",
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, false),
	)
	if err := mcp.RegisterTools(mcpServer, cfg); err != nil {
		fatal("failed to register MCP tools: %v", err)
	}

	if cfg.Watch {
		fileWatcher, err := watcher.NewFileWatcher(mcp.Indexer())
		if err != nil {
			fatal("failed to create file watcher: %v", err)
		}
		if err := fileWatcher.Start(cfg.ProjectPath); err != nil {
			_ = fileWatcher.Close()
			fatal("failed to start file watcher: %v", err)
		}
		defer func() {
			if err := fileWatcher.Close(); err != nil {
				logger.Warn("failed to close file watcher: %v", err)
			}
		}()
	}

	logger.Info("serving MCP over stdio for project %s", cfg.ProjectPath)
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- server.ServeStdio(mcpServer)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	select {
	case err := <-serveErrors:
		if err != nil {
			fatal("server error: %v", err)
		}
	case <-signals:
		logger.Info("shutdown signal received")
	}
}

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
