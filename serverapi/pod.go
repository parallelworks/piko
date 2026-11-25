package serverapi

import (
	"encoding/json"
	"time"
)

// The environment a sandbox's pod sets for its credentials, which live in memory and go with the pod.
const (
	PodCredentialsDirEnv  = "PW_CREDENTIALS_DIR"
	PodBucketCatalogEnv   = "PW_BUCKET_CATALOG"
	PodGitHubConfigDirEnv = "GH_CONFIG_DIR"
	// PodGitConfigFile, in the credentials directory, signs the session's commits as the user and has git ask pw
	// for the GitHub token.
	PodGitConfigFile = "gitconfig"
)

// PodCredentials are the credentials the platform hands a pw code session's sandbox, which `pw code pod credentials`
// writes where git, gh and pw buckets read them. Each set replaces the one before: a source left out loses its
// credential.
type PodCredentials struct {
	GitHub *PodGitHubCredential `json:"github,omitempty"`
	// Identity signs the session's commits when GitHub's doesn't, as with no GitHub token.
	Identity *PodGitIdentity `json:"identity,omitempty"`
	Buckets  []PodBucket     `json:"buckets"`
}

// PodGitIdentity is who the session's commits are by: the user's platform name and a noreply address under the
// platform's host, so a private email never lands in a commit.
type PodGitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// PodGitHubCredential is the session user's own GitHub token, scoped to the repositories added to the session.
type PodGitHubCredential struct {
	Host      string    `json:"host"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Name and Email sign the session's commits, so GitHub shows them as the user's.
	Name  string `json:"name"`
	Email string `json:"email"`
}

// PodBucket is a platform bucket added to the session, and its credential.
type PodBucket struct {
	ID          string `json:"id"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	BucketName  string `json:"bucketName"`
	AccountName string `json:"accountName,omitempty"`
	Csp         string `json:"csp"`
	// Credentials are as GET /api/organizations/{organization}/users/{user}/storage/{name}/credentials answers.
	Credentials json.RawMessage `json:"credentials"`
}
