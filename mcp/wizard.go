package mcp

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/huh/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
)

// runAddWizard prompts for every value the flags didn't supply. Pre-filled
// fields are never re-asked, so a partially-flagged invocation only fills gaps.
func runAddWizard(opts *addOptions, workspace string) error {
	if opts.name == "" {
		if err := promptErr(huh.NewInput().
			Title("Server name").
			Description("Used to namespace tools as mcp__<name>__<tool>").
			Validate(validateName).
			Value(&opts.name).Run()); err != nil {
			return err
		}
	}

	if opts.scope == "" {
		// Labels come from the read-side list; the write refusal fires once a scope is chosen.
		locs, err := locations(workspace)
		if err != nil {
			return err
		}
		scopes := make([]huh.Option[string], 0, len(locs))
		for _, s := range []string{scopeLocal, scopeUser, scopeProject, scopeAgents} {
			i := slices.IndexFunc(locs, func(l location) bool { return l.Scope == s })
			scopes = append(scopes, huh.NewOption(fmt.Sprintf("%s (%s)", s, locs[i].Path), s))
		}
		if err := promptErr(huh.NewSelect[string]().
			Title("Config file").
			Options(scopes...).
			Value(&opts.scope).Run()); err != nil {
			return err
		}
	}

	if opts.transport == "" {
		switch {
		case opts.command != "":
			opts.transport = "stdio"
		case opts.url != "":
			opts.transport = "http"
		default:
			if err := promptErr(huh.NewSelect[string]().
				Title("Transport").
				Options(
					huh.NewOption("stdio — run a local command", "stdio"),
					huh.NewOption("http — Streamable HTTP endpoint", "http"),
					huh.NewOption("sse — Server-Sent Events endpoint (deprecated)", "sse"),
				).
				Value(&opts.transport).Run()); err != nil {
				return err
			}
		}
	}

	if opts.transport == "stdio" {
		if err := wizardStdio(opts); err != nil {
			return err
		}
	} else {
		if err := wizardRemote(opts); err != nil {
			return err
		}
	}

	if opts.timeout == "" {
		if err := promptErr(huh.NewInput().
			Title("Connection timeout (optional)").
			Description("Milliseconds (60000) or a duration (60s); empty for the default").
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return nil
				}
				if _, ok := settings.ParseMCPTimeout(s); !ok {
					return errors.New("expected milliseconds (60000) or a duration (60s)")
				}
				return nil
			}).
			Value(&opts.timeout).Run()); err != nil {
			return err
		}
	}
	return nil
}

func wizardStdio(opts *addOptions) error {
	if opts.command == "" {
		line := ""
		if err := promptErr(huh.NewInput().
			Title("Command").
			Description("Full command line, e.g. npx -y @modelcontextprotocol/server-everything (arguments needing quotes: use " + host.Current().PikoCommand() + " mcp add <name> -- <command> ...)").
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return errors.New("a command is required for stdio")
				}
				return nil
			}).
			Value(&line).Run()); err != nil {
			return err
		}
		fields := strings.Fields(line)
		opts.command = fields[0]
		opts.args = fields[1:]
	}
	if len(opts.env) == 0 {
		return promptKeyValues(&opts.env, "Environment variables (optional)", "One KEY=VALUE per line", "=")
	}
	return nil
}

func wizardRemote(opts *addOptions) error {
	if opts.url == "" {
		if err := promptErr(huh.NewInput().
			Title("Endpoint URL").
			Validate(func(s string) error {
				if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
					return errors.New("must start with http:// or https://")
				}
				return nil
			}).
			Value(&opts.url).Run()); err != nil {
			return err
		}
	}
	if len(opts.headers) == 0 {
		return promptKeyValues(&opts.headers, "HTTP headers (optional)", "One 'Key: Value' per line, e.g. Authorization: Bearer ${TOKEN}", ":")
	}
	return nil
}

// promptKeyValues collects multi-line KEY<sep>VALUE input into a raw flag slice.
func promptKeyValues(dest *[]string, title, description, sep string) error {
	text := ""
	if err := promptErr(huh.NewText().
		Title(title).
		Description(description).
		Validate(func(s string) error {
			for line := range strings.SplitSeq(s, "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				if !strings.Contains(line, sep) {
					return fmt.Errorf("invalid line %q: expected key%svalue", line, sep)
				}
			}
			return nil
		}).
		Value(&text).Run()); err != nil {
		return err
	}
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" {
			*dest = append(*dest, strings.TrimSpace(line))
		}
	}
	return nil
}
