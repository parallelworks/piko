// Package podsources puts what the platform adds to a piko sandbox where the session reaches it: the user's
// scoped GitHub token for git and gh, bucket credentials for pw buckets, repositories cloned into the work
// directory, and files moved in and out as tar archives.
package podsources

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/buckets"
	"github.com/parallelworks/core/internal/fsutil"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// githubFile, in the credentials directory, is the token GitCredential hands git.
const githubFile = "github.json"

var (
	hostPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	// The helper runs through the shell git starts it with, so its path takes no quoting.
	plainPath = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)
)

// Write replaces the sandbox's credentials with creds. self is the path of the pw that git runs as its credential
// helper.
func Write(ctx context.Context, creds serverapi.PodCredentials, self string) error {
	dir := env.CredentialsDir()
	if dir == "" {
		return fmt.Errorf("%s isn't set: pw code pod credentials runs in a piko sandbox", serverapi.PodCredentialsDirEnv)
	}
	if creds.GitHub != nil {
		if err := validateGitHub(*creds.GitHub, self); err != nil {
			return err
		}
	}
	identity := commitIdentity(creds)
	if strings.ContainsFunc(identity.Name+identity.Email, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("the commit name or email holds a control character")
	}
	if err := writeGitHub(dir, env.GitHubConfigDir(), creds.GitHub); err != nil {
		return err
	}
	if err := writeGitConfig(filepath.Join(dir, serverapi.PodGitConfigFile), identity, creds.GitHub, self); err != nil {
		return err
	}
	return writeBuckets(ctx, creds.Buckets)
}

// commitIdentity is who the session's commits are by: the GitHub account its token is for, else the platform's.
func commitIdentity(creds serverapi.PodCredentials) serverapi.PodGitIdentity {
	var identity serverapi.PodGitIdentity
	if creds.Identity != nil {
		identity = *creds.Identity
	}
	if github := creds.GitHub; github != nil && github.Email != "" {
		// Many GitHub accounts set no display name.
		identity = serverapi.PodGitIdentity{Name: cmp.Or(github.Name, identity.Name, github.Login), Email: github.Email}
	}
	return identity
}

func writeGitHub(dir, ghConfigDir string, github *serverapi.PodGitHubCredential) error {
	files := []string{filepath.Join(dir, githubFile)}
	if ghConfigDir != "" {
		files = append(files, filepath.Join(ghConfigDir, "hosts.yml"))
	}
	if github == nil {
		return removeAll(files)
	}
	data, err := json.Marshal(github)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(files[0], data, 0o600); err != nil {
		return err
	}
	if ghConfigDir == "" {
		return nil
	}
	if err := os.MkdirAll(ghConfigDir, 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(files[1], []byte(ghHosts(*github)), 0o600)
}

// writeGitConfig writes the file the pod's git includes, or removes it when it would say nothing.
func writeGitConfig(path string, identity serverapi.PodGitIdentity, github *serverapi.PodGitHubCredential, self string) error {
	config := gitConfig(identity, github, self)
	if config == "" {
		return removeAll([]string{path})
	}
	return fsutil.WriteFileAtomic(path, []byte(config), 0o600)
}

func removeAll(files []string) error {
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func validateGitHub(github serverapi.PodGitHubCredential, self string) error {
	switch {
	case !hostPattern.MatchString(github.Host):
		return fmt.Errorf("invalid GitHub host %q", github.Host)
	case !loginPattern.MatchString(github.Login):
		return fmt.Errorf("invalid GitHub login %q", github.Login)
	case !tokenPattern.MatchString(github.Token):
		return errors.New("invalid GitHub token")
	case !plainPath.MatchString(self):
		return fmt.Errorf("pw's path %q can't be a git credential helper", self)
	}
	return nil
}

// gitConfig signs commits as the user and, with a GitHub token, hands git the token for its host, and only that
// host.
func gitConfig(identity serverapi.PodGitIdentity, github *serverapi.PodGitHubCredential, self string) string {
	var b strings.Builder
	if identity.Name != "" || identity.Email != "" {
		b.WriteString("[user]\n")
		if identity.Name != "" {
			fmt.Fprintf(&b, "\tname = %s\n", gitQuote(identity.Name))
		}
		if identity.Email != "" {
			fmt.Fprintf(&b, "\temail = %s\n", gitQuote(identity.Email))
		}
	}
	if github == nil {
		return b.String()
	}
	fmt.Fprintf(&b, "[credential \"https://%s\"]\n", github.Host)
	// An empty helper first drops any the image configured, so the token comes from here alone.
	b.WriteString("\thelper =\n")
	fmt.Fprintf(&b, "\thelper = !%s code pod git-credential\n", self)
	return b.String()
}

func gitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// ghHosts is gh's hosts file, which gh reads on every run, so a renewed token reaches it.
func ghHosts(github serverapi.PodGitHubCredential) string {
	return fmt.Sprintf("%s:\n    git_protocol: https\n    user: %s\n    oauth_token: %s\n    users:\n        %s:\n            oauth_token: %s\n",
		github.Host, github.Login, github.Token, github.Login, github.Token)
}

func readGitHub() (*serverapi.PodGitHubCredential, error) {
	dir := env.CredentialsDir()
	if dir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, githubFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var github serverapi.PodGitHubCredential
	if err := json.Unmarshal(data, &github); err != nil {
		return nil, err
	}
	return &github, nil
}

func writeBuckets(ctx context.Context, added []serverapi.PodBucket) error {
	catalog := env.BucketCatalog()
	if catalog == "" {
		if len(added) == 0 {
			return nil
		}
		return fmt.Errorf("%s isn't set: pw code pod credentials runs in a piko sandbox", serverapi.PodBucketCatalogEnv)
	}
	sandbox := make([]buckets.SandboxBucket, 0, len(added))
	for _, b := range added {
		var creds parallelworks.StorageCredentials
		if err := json.Unmarshal(b.Credentials, &creds); err != nil {
			return fmt.Errorf("bucket %s/%s: %w", b.Namespace, b.Name, err)
		}
		if creds.Value == nil {
			return fmt.Errorf("bucket %s/%s: a credential of a type this pw doesn't know", b.Namespace, b.Name)
		}
		item := parallelworks.StorageListItem{
			ID:          b.ID,
			User:        b.Namespace,
			Name:        b.Name,
			DisplayName: b.Name,
			Csp:         b.Csp,
			Category:    "buckets",
			Type:        "bucket",
			Status:      "provisioned",
			Tags:        []string{},
		}
		if b.BucketName != "" {
			item.BucketName = &b.BucketName
		}
		if b.AccountName != "" {
			item.BucketAccountName = &b.AccountName
		}
		// S3 addresses and signs for the bucket's region, which here only its credential carries.
		if token, ok := creds.Value.(parallelworks.AwsBucketToken); ok && token.Region != "" {
			item.Region = &token.Region
		}
		sandbox = append(sandbox, buckets.SandboxBucket{Storage: item, Credentials: creds})
	}
	return buckets.SetSandboxBuckets(ctx, catalog, sandbox)
}

// expired reports whether a token is past use, with a minute's grace for a clock that runs ahead.
func expired(at time.Time) bool {
	return !at.IsZero() && time.Now().After(at.Add(-time.Minute))
}
