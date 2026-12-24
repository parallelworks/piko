package piko

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/accountusage"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const antigravityCommand = "antigravity"

func (antigravityBackend) slashCommands() []SlashCommand {
	return []SlashCommand{{
		Name:        antigravityCommand,
		Description: "Manage local Antigravity accounts and Google AI plan usage",
		Usage:       "/antigravity [login <name>|use <name>|remove <name>]",
		Handler: func(ctx context.Context, a *Agent, args string) (string, error) {
			return antigravityAccountCommand(ctx, a, args, true)
		},
		Available: func() bool { return !antigravityLocallyDisabled() },
		remote: func(ctx context.Context, a *Agent, args string) (string, error) {
			return antigravityAccountCommand(ctx, a, args, false)
		},
	}}
}

// filterPalette leaves /antigravity out where there is no agy to manage; the command itself asks for the organization's policy.
func (antigravityBackend) filterPalette(_ context.Context, _ *parallelworks.Client, _ bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	if antigravityInstalled() {
		return commands
	}
	return slices.DeleteFunc(slices.Clone(commands), func(c serverapi.SlashCommand) bool { return c.Name == antigravityCommand })
}

// antigravityAccountCommand lists the accounts or switches to one. The terminal takes login and remove itself, as one needs the terminal and the other every session's say.
func antigravityAccountCommand(ctx context.Context, a *Agent, args string, local bool) (string, error) {
	root := a.subagentRoot()
	words := strings.Fields(args)
	switch {
	case len(words) == 0:
		if err := requireAntigravity(ctx, root.currentClient()); err != nil {
			return "", err
		}
		return listAntigravityAccounts(ctx, root, !local)
	case len(words) == 2 && words[0] == "use":
		return useAntigravityAccount(ctx, a, words[1], local)
	case !local:
		return "", problems.HostOnly.New("sign in to Antigravity, or remove an account, from the AI accounts or on the machine hosting the session")
	}
	return "Use /antigravity to list accounts, /antigravity login <name> to sign in, /antigravity use <name> to switch to an account, or /antigravity remove <name> to remove one.", nil
}

func useAntigravityAccount(ctx context.Context, a *Agent, name string, persist bool) (string, error) {
	root := a.subagentRoot()
	release, err := antigravityAccountUse.claim(name)
	if err != nil {
		return "", err
	}
	defer release()
	if err := prepareAntigravityAccount(ctx, root.currentClient(), name); err != nil {
		return "", antigravityAccountErr(name, err)
	}
	same := name == root.AntigravityAccount() && name == root.nextAntigravityAccount()
	held := root.changeTurnSettings(serverapi.SessionSettingsPatch{AntigravityAccount: new(name), PersistAntigravityAccount: persist})
	if hold, ok := root.turnHold.(interface {
		resendSignedOut(backend string, remote bool)
	}); ok {
		defer hold.resendSignedOut(backendACP, !persist)
	}
	if same {
		return "Already using Antigravity account: " + name, nil
	}
	message := "Antigravity account: " + name
	if held {
		message += root.heldSettingTiming()
	}
	answer := root.announce(message)
	if a != root {
		// The main session files the change, but the subagent's view that asked still shows it.
		answer = message
	}
	return answer, nil
}

func listAntigravityAccounts(ctx context.Context, a *Agent, remote bool) (string, error) {
	names, err := antigravity.Accounts()
	if err != nil {
		return "", err
	}
	usage := a.antigravityUsage
	if usage == nil {
		usage = newAntigravityUsageCache(ctx, func(context.Context) error { return nil })
	}
	labels := antigravity.AccountDisplayNames(names)
	now := time.Now()
	var b strings.Builder
	b.WriteString("Antigravity accounts on this computer\n")
	for _, row := range usage.rows.Accounts(ctx, names, true, false) {
		b.WriteString("\n" + antigravityAccountLines(row, labels[row.Read.account.Name], a.AntigravityAccount(), now, remote))
	}
	b.WriteString("\nSwitch with /antigravity use <name>, or add one with /antigravity login <name>.")
	return b.String(), nil
}

func antigravityAccountLines(row accountusage.Row[antigravityUsageRead], label, selected string, now time.Time, remote bool) string {
	account := datedAntigravityAccount(row, remote)
	title := account.Name
	if label != "" {
		title = label + " (" + account.Name + ")"
	}
	facts := []string{title, account.Email, account.Plan}
	if sameAccount(account.Name, selected) {
		facts = append(facts, "in use")
	}
	facts = slices.DeleteFunc(facts, func(fact string) bool { return fact == "" })
	lines := []string{strings.Join(facts, " · ")}
	switch {
	case account.SignInRequired:
		lines = append(lines, "  Not signed in; run /antigravity login "+account.Name)
	case account.Error != "":
		lines = append(lines, "  "+account.Error)
	}
	usage, names := antigravityProviderUsage(account)
	for _, limit := range usage.Limits {
		line := "  " + names[limit.ID] + ": "
		if limit.UsedPercent == nil {
			line += "not reported"
		} else {
			line += fmt.Sprintf("%.0f%% used", *limit.UsedPercent)
		}
		if limit.ResetsAt != nil {
			line += ", " + relativeReset(now)(*limit.ResetsAt)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n"
}

// AntigravityAccount is the login the session's Antigravity models run as, the one new sessions start on before it has one.
func (r *ClientRunner) AntigravityAccount() string {
	r.mu.Lock()
	name := r.state.AntigravityAccount
	if r.pendingCreate != nil && r.pendingCreate.AntigravityAccount != "" {
		name = r.pendingCreate.AntigravityAccount
	}
	r.mu.Unlock()
	if name == "" && !r.Remote() {
		name = config.LoadUser().AntigravityAccount
	}
	return antigravity.AccountName(name)
}

func (r *ClientRunner) SelectAntigravityAccount(ctx context.Context, name string) error {
	if r.SessionId() == "" {
		if err := r.conn.call(ctx, http.MethodPost, "/v1/antigravity/account", map[string]string{"name": name}, nil); err != nil {
			return antigravityDaemonErr(err)
		}
		r.mu.Lock()
		if r.pendingCreate != nil {
			r.pendingCreate.AntigravityAccount = name
		}
		r.state.AntigravityAccount = name
		r.mu.Unlock()
		return nil
	}
	var state serverapi.SessionState
	err := r.conn.call(ctx, http.MethodPatch, "/v1/sessions/"+url.PathEscape(r.currentSession())+"/settings", serverapi.SessionSettingsPatch{AntigravityAccount: new(name)}, &state)
	if err == nil {
		r.setState(state)
	}
	return err
}

func (r *ClientRunner) RemoveAntigravityAccount(ctx context.Context, name string) error {
	if err := r.conn.call(ctx, http.MethodDelete, "/v1/antigravity/accounts/"+url.PathEscape(name), nil, nil); err != nil {
		return antigravityDaemonErr(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingCreate != nil && sameAccount(r.pendingCreate.AntigravityAccount, name) {
		r.pendingCreate.AntigravityAccount = ""
	}
	if sameAccount(r.state.AntigravityAccount, name) {
		r.state.AntigravityAccount = ""
	}
	return nil
}

func antigravityDaemonErr(err error) error {
	if daemonRouteMissing(err) {
		return errors.New("restart the piko daemon to manage Antigravity accounts")
	}
	return err
}

// AntigravityLoginCommand returns the sign-in to run in this terminal and the release of the daemon's hold on its account, which keeps a removal off it until the sign-in ends.
func (r *ClientRunner) AntigravityLoginCommand(name string) (*exec.Cmd, func(), error) {
	if r.Remote() {
		return nil, nil, errors.New("sign in on the machine hosting the session")
	}
	if err := requireAntigravity(r.ctx, r.CurrentClient()); err != nil {
		return nil, nil, err
	}
	release, err := r.conn.holdAccount(r.ctx, "/v1/antigravity/accounts/"+url.PathEscape(name)+"/hold")
	if err != nil {
		return nil, nil, err
	}
	cmd, _, err := antigravity.LoginCommand(r.ctx, name, true)
	if err != nil {
		release()
		return nil, nil, antigravityAccountErr(name, err)
	}
	return cmd, release, nil
}
