package piko

import (
	"context"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/problems"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// antigravityAccountUse is process-wide, like the Antigravity profiles it guards.
var antigravityAccountUse = accountClaims{
	errRemoving: func(name string) error {
		return problems.AntigravityAccountRemoving.New("Antigravity account " + name + " is being removed from this computer")
	},
	errInUse: func(name string) error {
		return problems.AntigravityAccountInUse.New("a session or sign-in on this computer uses Antigravity account " + name)
	},
}

// AntigravityAccount is the Antigravity login the session's Antigravity models run as, which its subagents share.
func (a *Agent) AntigravityAccount() string {
	if a.parentRoot != nil {
		return a.parentRoot.AntigravityAccount()
	}
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return antigravity.AccountName(a.antigravityAccount)
}

func (a *Agent) setAntigravityAccount(name string) {
	a.modelMu.Lock()
	a.antigravityAccount = name
	a.modelMu.Unlock()
	a.leaveAntigravityAccount()
}

// nextAntigravityAccount is the Antigravity login the next turn runs as, counting one held for it.
func (a *Agent) nextAntigravityAccount() string {
	if held := a.heldTurnSettings(); held.AntigravityAccount != nil {
		return antigravity.AccountName(*held.AntigravityAccount)
	}
	return a.AntigravityAccount()
}

// prepareAntigravityAccount is why the account can't take over a session here now: Antigravity can't run, or the account is missing or signed out. It leaves the account's models listed.
func prepareAntigravityAccount(ctx context.Context, client *parallelworks.Client, name string) error {
	if err := requireAntigravity(ctx, client); err != nil {
		return err
	}
	cfg, err := antigravityConfig(name)
	if err != nil {
		return err
	}
	if _, err := antigravity.SignedIn(ctx, cfg); err != nil {
		return antigravitySignInErr(err)
	}
	_, err = antigravityModels.forAccount(name).load(ctx, false)
	return antigravitySignInErr(err)
}

// antigravityAccountSessions are the live sessions running Antigravity as name, after any switch held for their turn, that a caller may move off it.
func (s *appServer) antigravityAccountSessions(name string, remote bool) []*liveSession {
	return s.accountSessions(remote, func(a *Agent) bool {
		return sameAccount(a.nextAntigravityAccount(), name) && runsOnAntigravity(a.nextModel())
	})
}

func (s *appServer) antigravityAccountInUse(name string) bool {
	return len(s.accountSessions(false, func(a *Agent) bool {
		return sameAccount(a.AntigravityAccount(), name) || sameAccount(a.nextAntigravityAccount(), name)
	})) > 0
}
