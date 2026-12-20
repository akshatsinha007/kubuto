package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/akshatsinha007/kubuto/internal/errs"
)

var cfgFile string
var kubeconfig string

// jsonErrors is set by commands whose output format is JSON, so a fatal
// error is also written to stdout as a JSON object — a parser reading
// stdout never meets plain text.
var jsonErrors bool

// Version is kubuto's own build version. It defaults to "dev" for a
// plain `go build`/`go run` and is overridden at release-build time via
// `-ldflags "-X github.com/akshatsinha007/kubuto/cmd.Version=..."` (see
// cmd/kubuto/main.go and .goreleaser.yml). Threaded into
// scanner.ClusterScanParams.Version so `kubuto scan`/`compat cluster`'s
// JSON output can report exactly what version produced it, and exposed
// as Cobra's built-in `--version` flag on the root command.
var Version = "dev"

var rootCmd = &cobra.Command{
	Use:     "kubuto",
	Short:   "A CLI tool to check for version updates in Kubernetes.",
	Version: Version,
	Long: `kubuto discovers deployed Helm, ArgoCD, and Flux resources across
your cluster and reports each one's current vs. latest upstream version.

Exit codes: 0 success, 1 unexpected error, 2 invalid input,
3 cluster unreachable or forbidden, 4 partial results (output written,
some scanners failed).`,
	// Errors are printed once, by Execute, without the usage text.
	SilenceUsage:  true,
	SilenceErrors: true,
	// Bare `kubuto` did nothing yet exited 0, which reads as success to
	// a script or agent. It now prints the usage to stderr and exits 2;
	// `kubuto --help` still exits 0.
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
		return errs.InvalidInput("no command given (try kubuto scan, or kubuto --help)")
	},
}

// exitStatus ends the process with a code after the command has already
// written everything it needs to (e.g. partial results + warnings).
type exitStatus struct{ code int }

func (e *exitStatus) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Execute runs the root command and exits with a documented exit code.
func Execute() {
	os.Exit(execute(os.Stdout, os.Stderr))
}

func execute(stdout, stderr io.Writer) int {
	rootCmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return errs.InvalidInput("%v (see '%s --help')", err, c.CommandPath())
	})
	err := rootCmd.Execute()
	return reportError(err, stdout, stderr)
}

// reportError prints err (once) and returns the process exit code.
func reportError(err error, stdout, stderr io.Writer) int {
	if err == nil {
		return errs.ExitOK
	}
	if st, ok := err.(*exitStatus); ok {
		return st.code
	}
	e := classifyCommandError(err)
	fmt.Fprintf(stderr, "Error [%s]: %s\n", e.Code, e.Error())
	if jsonErrors {
		writeJSONError(stdout, e)
	}
	return e.ExitCode()
}

// classifyCommandError maps any error a command returned to *errs.Error.
// Cobra's own argument/command errors are invalid input.
func classifyCommandError(err error) *errs.Error {
	if e, ok := errs.As(err); ok {
		return e
	}
	msg := err.Error()
	for _, p := range []string{"unknown command", "unknown flag", "unknown shorthand flag",
		"accepts ", "requires ", "invalid argument", "required flag", "flag needs an argument"} {
		if strings.Contains(msg, p) {
			return errs.New(errs.CodeInvalidInput, msg, err)
		}
	}
	return errs.New(errs.CodeInternal, msg, err)
}

// jsonError is the stdout shape of a fatal error under `-o json`.
type jsonError struct {
	Error jsonErrorBody `json:"error"`
}

type jsonErrorBody struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

func writeJSONError(w io.Writer, e *errs.Error) {
	data, _ := json.MarshalIndent(jsonError{Error: jsonErrorBody{
		Code:              string(e.Code),
		Message:           e.Error(),
		Retryable:         e.Retryable,
		RetryAfterSeconds: int(e.RetryAfter.Seconds()),
	}}, "", "  ")
	fmt.Fprintln(w, string(data))
}

// validateOutputFormat rejects unknown -o values before any work runs.
func validateOutputFormat(format string) error {
	switch format {
	case "table", "wide", "json", "yaml":
		return nil
	}
	return errs.InvalidInput("unsupported output format %q (valid: table, wide, json, yaml)", format)
}

func init() {
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is $HOME/.kubuto/config.yaml)")
	rootCmd.PersistentFlags().StringVar(&kubeconfig, "kubeconfig", "", "path to the kubeconfig file")
}
