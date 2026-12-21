package piko

import (
	"fmt"

	"github.com/parallelworks/piko/host"
)

var loginSessionEnded = ownUserUnknown

func loginSessionEndedWarning() string {
	return fmt.Sprintf("This computer's login session ended after the piko daemon started, so commands it runs can no longer look up users, resolve host names or verify certificates, and git, gh and ssh fail. To fix it, run `%[1]s daemon stop`, then `%[1]s daemon start`, in a new terminal on this computer. Work still running stops; sessions stay saved.", host.Current().PikoCommand())
}

func (ls *liveSession) warnLoginSessionEnded() {
	if ls.loginSessionWarned.Load() || !loginSessionEnded() {
		return
	}
	ls.loginSessionWarned.Store(true)
	ls.agent.announceAs("warning", loginSessionEndedWarning())
}
