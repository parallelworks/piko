package host

import (
	"context"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v8"
	"golang.org/x/crypto/ssh"
)

// Resources is how the program running piko reaches the platform's compute and storage resources.
type Resources interface {
	// ConnectSSH connects through the platform to the compute resource the user named resource, sending a keepalive
	// every keepalive until close ends the connection.
	ConnectSSH(ctx context.Context, client *parallelworks.Client, resource string, keepalive time.Duration) (conn *ssh.Client, close func(), err error)
	// SetSandboxBuckets makes buckets the ones this program's bucket commands use in a piko sandbox, listing them in
	// the catalog at catalogPath.
	SetSandboxBuckets(ctx context.Context, catalogPath string, buckets []SandboxBucket) error
}

// SandboxBucket is a bucket the platform added to a piko sandbox, as its catalog lists it, and its credential.
type SandboxBucket struct {
	Storage     parallelworks.StorageListItem
	Credentials parallelworks.StorageCredentials
}
