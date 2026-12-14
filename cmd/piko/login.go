package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/browser"
	"github.com/parallelworks/piko/internal/credentialstore"
	"github.com/parallelworks/piko/internal/env"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"golang.org/x/term"
)

var _ host.Login = (*platform)(nil)

type osKeychain struct{}

func (osKeychain) Get(service, account string) (string, error) {
	return credentialstore.Get(service, account)
}

func (osKeychain) Set(service, account, token string) error {
	return credentialstore.Set(service, account, token)
}

func (osKeychain) Delete(service, account string) error {
	return credentialstore.Delete(service, account)
}

func standaloneKeychain() parallelworks.OAuthKeychain {
	switch runtime.GOOS {
	case "darwin", "windows":
		return osKeychain{}
	case "linux", "freebsd", "openbsd", "netbsd":
		// Headless sessions may have no session bus. A locked store is not an absent one.
		if env.DBusSessionAddress() != "" || env.Display() != "" {
			return osKeychain{}
		}
		if dir := env.RuntimeDir(); dir != "" {
			if _, err := os.Stat(filepath.Join(dir, "bus")); !errors.Is(err, os.ErrNotExist) {
				return osKeychain{}
			}
		}
	}
	return nil
}

func (p *platform) Save(ctx context.Context, credential string, log io.Writer) (string, error) {
	credential = strings.TrimSpace(credential)
	who, org, server, err := p.validateCredential(ctx, credential)
	if err != nil {
		return "", err
	}
	hc := p.httpClient()
	defer hc.CloseIdleConnections()
	opts := parallelworks.OAuthLoginOptions{Host: server, HTTPClient: hc, Keychain: p.keychain, Out: log}
	if err := parallelworks.SaveCredential(ctx, opts, who, org, credential); err != nil {
		return "", err
	}
	p.Refresh()
	return strings.TrimPrefix(who, "user:"), nil
}

func (p *platform) SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error) {
	server := p.loginHost()
	if server == "" {
		return "", fmt.Errorf("%w: no HTTPS platform host is known", host.ErrPasteSignIn)
	}
	hc := p.httpClient()
	defer hc.CloseIdleConnections()
	subject, err := parallelworks.LoginOAuth(ctx, parallelworks.OAuthLoginOptions{
		Host: server, HTTPClient: hc, Keychain: p.keychain, Out: prompt,
		Device: env.SSHConnection() != "" || env.SSHTTY() != "" ||
			runtime.GOOS == "linux" && env.Display() == "" && env.WaylandDisplay() == "",
		OpenBrowser:  browser.Open,
		OnBrowserURL: func(b parallelworks.OAuthBrowserPrompt) { prompt.BrowserURL(host.BrowserPrompt(b)) },
		OnDeviceCode: func(d parallelworks.OAuthDevicePrompt) {
			prompt.DeviceCode(host.DeviceCodePrompt{Host: d.Host, VerificationUri: d.VerificationURI, UserCode: d.UserCode})
		},
	})
	switch {
	case err == nil:
		p.Refresh()
		return subject, nil
	case errors.Is(err, parallelworks.ErrSignInDisabled), errors.Is(err, parallelworks.ErrUnusableSignIn), errors.Is(err, parallelworks.ErrSignInBlocked):
		return "", fmt.Errorf("%w: %w", host.ErrPasteSignIn, err)
	case errors.Is(err, parallelworks.ErrSignInCancelled):
		return "", host.ErrSignInCancelled
	case errors.Is(err, parallelworks.ErrSignInCodeExpired):
		return "", host.ErrSignInCodeExpired
	default:
		return "", err
	}
}

func (p *platform) PromptCredential() (string, error) {
	input, output := os.Stdin, os.Stderr
	if !term.IsTerminal(int(input.Fd())) {
		path := "/dev/tty"
		if runtime.GOOS == "windows" {
			path = "CONIN$"
		}
		tty, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return "", fmt.Errorf("could not open the terminal: %w", err)
		}
		defer tty.Close()
		input = tty
	}
	if !term.IsTerminal(int(output.Fd())) {
		output = input
	}
	prompt := "Enter your token or API key: "
	if server := p.loginHost(); server != "" {
		prompt = fmt.Sprintf("Enter your token or API key (generate one at https://%s/settings/authentication): ", server)
	}
	if _, err := output.WriteString(prompt); err != nil {
		return "", err
	}
	secret, err := term.ReadPassword(int(input.Fd()))
	_, _ = output.WriteString("\n")
	if err != nil {
		return "", err
	}
	return string(secret), nil
}
