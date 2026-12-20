package cmd

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/internal/mcp"
	"github.com/akshatsinha007/kubuto/internal/utils"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Run kubuto as an MCP server over stdio (for AI agents)",
	Long: `Run kubuto as a Model Context Protocol server on stdin/stdout, so an
agent (Claude Code, Claude Desktop, Cursor, ...) can call it as tools:

  scan_cluster              what's deployed and what's newer (helm, argocd, flux, images)
  get_latest_chart_version  latest version of a chart in a chart repo (no cluster needed)
  check_compat              chart version vs Kubernetes version  (only with engine.api_key)
  compat_cluster            whole cluster vs Kubernetes version  (only with engine.api_key)

The cluster is fixed when the server starts: --kubeconfig / --context /
--config here, or KUBECONFIG and the config file. Tool arguments can't
change it, and every tool is read-only.

get_latest_chart_version only queries public http(s) chart repositories;
tailnet/localhost/private-network URLs are rejected unless you pass
--allow-local-repos (useful for a local test server).

Example (Claude Code):
  claude mcp add kubuto -- kubuto mcp --context prod`,
	Args: cobra.NoArgs,
	RunE: runMCP,
}

var mcpContext string

func runMCP(cmd *cobra.Command, args []string) error {
	loadConfig := func() (*config.Config, error) {
		cfg, err := config.LoadConfig(cfgFile)
		if err != nil {
			return nil, err
		}
		if kubeconfig != "" {
			cfg.Cluster.Kubeconfig = kubeconfig
		}
		if mcpContext != "" {
			cfg.Cluster.Context = mcpContext
		}
		return cfg, nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to load config: %v", err), err)
	}
	verbose, _ := cmd.Flags().GetBool("verbose")
	allowLocalRepos, _ := cmd.Flags().GetBool("allow-local-repos")

	server, err := mcp.NewServer(mcp.Options{
		LoadConfig:         loadConfig,
		Version:            Version,
		Logger:             utils.NewLogger(&cfg.Logging, verbose),
		AllowLocalRepoURLs: allowLocalRepos,
	})
	if err != nil {
		return errs.New(errs.CodeInvalidInput, err.Error(), err)
	}

	// Stdout is the protocol channel. Point os.Stdout at stderr for the
	// lifetime of the server so a stray print anywhere can't corrupt it.
	protocolOut := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = protocolOut }()

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(os.Stderr, "kubuto %s MCP server ready on stdio (tools: %v)\n", Version, server.Tools())
	return server.Serve(ctx, os.Stdin, protocolOut)
}

func init() {
	rootCmd.AddCommand(mcpCmd)
	mcpCmd.Flags().StringVar(&mcpContext, "context", "", "kubeconfig context to scan (default: current context)")
	mcpCmd.Flags().Bool("allow-local-repos", false, "let get_latest_chart_version query localhost/private-network chart repos (off by default)")
	mcpCmd.Flags().BoolP("verbose", "v", false, "Debug logs on stderr")
}
