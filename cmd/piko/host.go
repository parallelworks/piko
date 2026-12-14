package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/parallelworks/piko/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"golang.org/x/crypto/ssh"
)

var (
	releaseVersion string
	buildVersion   string
	moduleVersion  = installedVersion(debug.ReadBuildInfo())
)

func installedVersion(info *debug.BuildInfo, ok bool) string {
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "development"
	}
	return info.Main.Version
}

type standalone struct{ *platform }

func (standalone) Version() host.Version {
	return host.Version{Release: cmp.Or(releaseVersion, moduleVersion), Build: cmp.Or(buildVersion, moduleVersion)}
}

func (h standalone) Development() bool { return h.Version().Build == "development" }
func (h standalone) UserAgent() string { return "piko/" + h.Version().Build }

// This is the binary itself, even when a pw executable sits beside it.
func (standalone) Executable() (string, error)       { return os.Executable() }
func (standalone) Args(sub ...string) []string       { return sub }
func (standalone) ReopenArgs(sub ...string) []string { return sub }
func (standalone) Environ() []string                 { return os.Environ() }
func (standalone) ProgramName() string               { return "piko" }
func (standalone) PikoCommand() string               { return "piko" }

func (standalone) CredentialsFile() (string, error) {
	return parallelworks.DefaultCredentialConfigPath()
}

func (standalone) NamesPiko(word string) bool {
	switch strings.ToLower(filepath.Base(word)) {
	case "piko", "piko.exe", "piko.cmd":
		return true
	}
	return false
}

func (standalone) Check(context.Context, *parallelworks.Client) *host.Update { return nil }

func (standalone) InstallNewer(context.Context, *parallelworks.Client, string) error {
	return host.ErrNotNewer
}

func (standalone) Prepare(context.Context, *parallelworks.Client, host.Version) (host.Pending, error) {
	return nil, host.ErrNotNewer
}

func (standalone) MayAutoUpdate(context.Context) bool { return false }
func (standalone) Retry(error) (time.Duration, int)   { return 0, 0 }
func (standalone) AdminHint(host.Update) string {
	return "Install a newer standalone piko binary manually."
}

var (
	errSSH = fmt.Errorf("standalone piko: SSH attach: %w", errors.ErrUnsupported)
	errPod = fmt.Errorf("standalone piko: platform sandbox resources: %w", errors.ErrUnsupported)
)

func (standalone) ConnectSSH(context.Context, *parallelworks.Client, string, time.Duration) (*ssh.Client, func(), error) {
	return nil, nil, errSSH
}

func (standalone) SetSandboxBuckets(context.Context, string, []host.SandboxBucket) error {
	return errPod
}
