package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/parallelworks/piko"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/spf13/cobra"
)

func main() {
	ossandbox.DispatchHelper()
	appdirs.UseStandalone()
	root := configureRoot()
	os.Exit(exitCode(root.Execute(), root.ErrOrStderr()))
}

func configureRoot() *cobra.Command {
	root := piko.Cmd
	root.Aliases = nil
	root.SilenceErrors = true
	root.SilenceUsage = true
	contextName := root.PersistentFlags().String("context", "", "ACTIVATE context to use instead of PW_CONTEXT or the current context")
	platformHost := root.PersistentFlags().String("platform-host", "", "ACTIVATE host to use instead of PW_PLATFORM_HOST or the context's server")
	host.Set(standalone{newPlatform(contextName, platformHost)})
	root.AddCommand(piko.AgentsCmd, piko.NewPromptSecretCmd())

	format := root.Flags().String("version", "", "Print version information (release or json)")
	root.Flags().Lookup("version").NoOptDefVal = "release"
	session := root.RunE
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("version") {
			return session(cmd, args)
		}
		v := host.Current().Version()
		switch *format {
		case "release":
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "piko version %s\n", v.Release)
			return err
		case "json":
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				Release string `json:"releaseVersion"`
				Build   string `json:"buildVersion"`
			}{v.Release, v.Build})
		default:
			return fmt.Errorf("unknown version format %q (use release or json)", *format)
		}
	}

	root.Long = `Start a coding agent in your workspace. Run piko to choose a model, or use
-p to run one prompt and exit. Sessions continue in the background after
you close the terminal. Browse them with 'piko agents', resume one with
'piko --resume', or stop the background service with 'piko daemon stop'.`
	root.Flags().Lookup("model").Usage = "Model ID, e.g. alice:openai/gpt-5.2 or org:openai/gpt-5.2"
	for _, cmd := range root.Commands() {
		switch cmd.Name() {
		case "daemon":
			cmd.Long = "The local daemon starts automatically and hosts sessions until you stop it."
		case "attach":
			unsupported(cmd, errSSH)
		case "pod":
			unsupported(cmd, errPod)
		}
	}
	standaloneHelp(root, strings.NewReplacer(
		"pw piko", "piko", "pw agents", "piko agents", " (see 'pw ai models ls')", "",
		"/pw/code.json", "/piko/code.json", "/pw/inference-servers.json", "/piko/inference-servers.json",
		"pw prints", "piko prints", "pw's state", "piko's state",
	))
	return root
}

// Reject these before attach resolves credentials or pod writes any files.
func unsupported(cmd *cobra.Command, err error) {
	cmd.Hidden = true
	cmd.RemoveCommand(cmd.Commands()...)
	cmd.DisableFlagParsing = true
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(*cobra.Command, []string) error { return err }
}

func standaloneHelp(cmd *cobra.Command, names *strings.Replacer) {
	cmd.Short = names.Replace(cmd.Short)
	cmd.Long = names.Replace(cmd.Long)
	cmd.Example = names.Replace(cmd.Example)
	for _, sub := range cmd.Commands() {
		standaloneHelp(sub, names)
	}
}

type cliError interface {
	error
	CLIExitCode() int
	CLIExitSilent() bool
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	code := 1
	if coded, ok := errors.AsType[cliError](err); ok {
		code = coded.CLIExitCode()
		if coded.CLIExitSilent() {
			return code
		}
	}
	fmt.Fprintln(stderr, err)
	return code
}
