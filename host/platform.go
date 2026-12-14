package host

import (
	"context"
	"errors"
	"io"
	"net"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Platform is how the program running piko reaches the ACTIVATE platform it signs in to.
type Platform interface {
	// Client is the client this process resolves, kept while what it was built from is unchanged.
	Client(ctx context.Context) (*parallelworks.Client, error)
	// Refresh drops Client's client once another process changed what it was built from, leaving open the connections
	// clients already handed out still use.
	Refresh()
	// Reset drops Client's client, so the next one reads the credential store again.
	Reset()
	// ClientFor is a long-lived client for credential alone, whatever this process resolves.
	ClientFor(credential string) (*parallelworks.Client, error)
	// IdentityFingerprint names the platform host and whom client signs in as, the same when a sign-in renews its
	// access token or the client is rebuilt; false when it can't tell.
	IdentityFingerprint(client *parallelworks.Client) (string, bool)
	// SignInFailure is why a sign-in couldn't give the request that failed with err its token, or nil when that isn't
	// what failed.
	SignInFailure(err error) error
	// RenewedSignIn names the sign-in this process resolves when its access token is renewed as requests go out, and
	// reads that token; false for any other credential.
	RenewedSignIn() (name string, token func(context.Context) (string, error), ok bool)
	// PlatformDialer is how this process reaches the platform host: dial, through its proxy where it has one or nil to
	// dial directly, and insecureTLS to skip verifying the platform's certificate.
	PlatformDialer() (dial func(ctx context.Context, network, addr string) (net.Conn, error), insecureTLS bool)
}

// TunnelCredentialSource optionally binds a tunnel's destination and redial token to one login. Errors forbid fallback.
type TunnelCredentialSource interface {
	TunnelCredential() (server, key string, token func(context.Context) (string, error), err error)
}

// Selection is the credential and platform this process was told to use.
type Selection interface {
	// Selected is the context and platform host this process was told to use, by flag or environment, "" for each it
	// wasn't.
	Selected() (contextName, platformHost string)
	// SelectionArgs give a process this one starts the context and platform host this one's flags chose.
	SelectionArgs() []string
	// PinnedBy names what picks this process's credential over the credential store's current context: PW_API_KEY,
	// --context or PW_CONTEXT, or "" when nothing does.
	PinnedBy() string
	// Resolves reports this process already resolving credential, as once it is saved into the context PinnedBy pins.
	Resolves(credential string) bool
}

// Login saves a sign-in where this program and the processes it starts read it.
type Login interface {
	// Save checks credential with the platform, saves it and returns whom it signs in as; Client then resolves it unless
	// PinnedBy picks another. log takes what saving reports, or the program's own log when nil.
	Save(ctx context.Context, credential string, log io.Writer) (subject string, err error)
	// SignIn signs in through the browser, or with a code, as prompt shows, and saves it as Save does. It fails with
	// ErrPasteSignIn where only a pasted credential can sign in.
	SignIn(ctx context.Context, prompt SignInPrompt) (subject string, err error)
	// PromptCredential reads a credential from the terminal without echoing it.
	PromptCredential() (string, error)
}

// SignInPrompt shows what a sign-in asks of the person; anything else it says arrives through Write.
type SignInPrompt interface {
	io.Writer
	BrowserURL(BrowserPrompt)
	DeviceCode(DeviceCodePrompt)
}

// BrowserPrompt is the page a browser sign-in opened, for a person whose browser did not.
type BrowserPrompt struct {
	Host string
	URL  string
}

// DeviceCodePrompt is what a person enters on another device to approve a device-code sign-in.
type DeviceCodePrompt struct {
	Host            string
	VerificationUri string
	UserCode        string
}

var (
	// ErrPasteSignIn is a sign-in that can't go through the browser, so /auth asks for a pasted credential.
	ErrPasteSignIn       = errors.New("browser sign-in is unavailable")
	ErrSignInCancelled   = errors.New("the sign-in was cancelled in the browser")
	ErrSignInExpired     = errors.New("your sign-in has expired or was signed out")
	ErrSignInCodeExpired = errors.New("the sign-in code expired before it was approved")
)
