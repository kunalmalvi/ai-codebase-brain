// Command ai-codebase-brain is a Model Context Protocol server that gives AI
// coding assistants an always-current index of a codebase. It speaks MCP over
// stdin/stdout; logs go to stderr.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/kunalmalvi/ai-codebase-brain/internal/config"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
	"github.com/kunalmalvi/ai-codebase-brain/internal/mcp"
	"github.com/kunalmalvi/ai-codebase-brain/internal/watcher"
	"github.com/mark3labs/mcp-go/server"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "1.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	flags := flag.NewFlagSet("ai-codebase-brain", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	projectFlag := flags.String("project", "", "project directory to index (overrides PROJECT_PATH)")
	configFlag := flags.String("config", "", "YAML config file (overrides CONFIG_PATH)")
	watchFlag := flags.Bool("watch", false, "watch files for changes (same as WATCH=true)")
	verboseFlag := flags.Bool("verbose", false, "debug logging to stderr (same as VERBOSE=true)")
	refreshFlag := flags.String("refresh-interval", "", "max index staleness before a query rescans, e.g. 2s, 0, off")
	versionFlag := flags.Bool("version", false, "print the version and exit")
	listToolsFlag := flags.Bool("list-tools", false, "print the tool names and exit")
	flags.Usage = func() {
		fmt.Fprintf(os.Stderr, "AI Codebase Brain %s - MCP server for code context\n\n", version)
		fmt.Fprintf(os.Stderr, "Usage: ai-codebase-brain [flags]\n\nThe server speaks MCP over stdio; configure it as a command in your AI client.\n\nFlags:\n")
		flags.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nEnvironment: PROJECT_PATH, CONFIG_PATH, WATCH, VERBOSE, WORKERS, REFRESH_INTERVAL, HISTORY_DIR\n")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *versionFlag {
		fmt.Println("ai-codebase-brain", version)
		return 0
	}
	if *listToolsFlag {
		fmt.Println(strings.Join(mcp.ToolNames(), "\n"))
		return 0
	}

	cfg, err := loadConfig(*configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project":
			cfg.ProjectPath = *projectFlag
		case "watch":
			cfg.Watch = *watchFlag
		case "verbose":
			cfg.Verbose = *verboseFlag
		case "refresh-interval":
			cfg.RefreshIntervalRaw = *refreshFlag
		}
	})
	if err := cfg.Normalize(); err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration: %v\n", err)
		return 1
	}

	mcpServer := server.NewMCPServer(
		"AI Codebase Brain",
		version,
		server.WithToolCapabilities(false),
		server.WithInstructions(mcp.Instructions),
	)
	if err := mcp.RegisterTools(mcpServer, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "failed to start: %v\n", err)
		return 1
	}
	defer func() {
		if err := mcp.Close(); err != nil {
			logger.Warn("failed to close the index cleanly: %v", err)
		}
	}()

	if cfg.Watch {
		fileWatcher, err := watcher.NewFileWatcher(mcp.Indexer())
		if err == nil {
			err = fileWatcher.Start(cfg.ProjectPath)
		}
		if err != nil {
			// Queries still rescan on demand, so watching is an optimization.
			logger.Warn("file watching disabled: %v", err)
		} else {
			defer fileWatcher.Close()
		}
	}
	mcp.WarmUp()

	logger.Info("AI Codebase Brain %s serving MCP over stdio for %s", version, cfg.ProjectPath)
	if err := server.ServeStdio(mcpServer); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("server stopped: %v", err)
		return 1
	}
	logger.Info("shutting down")
	return 0
}

func loadConfig(flagPath string) (*config.Config, error) {
	configPath := flagPath
	if configPath == "" {
		configPath = os.Getenv("CONFIG_PATH")
	}
	cfg := config.Default()
	if configPath != "" {
		loaded, err := config.Load(configPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load config: %w", err)
		}
		cfg = loaded
	}
	if err := cfg.ApplyEnv(); err != nil {
		return nil, fmt.Errorf("invalid environment configuration: %w", err)
	}
	return cfg, nil
}
