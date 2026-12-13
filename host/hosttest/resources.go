package hosttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"golang.org/x/crypto/ssh"
)

var errNoResources = errors.New("the test set no resources")

// Resources are resources that connect to nothing and keep the buckets piko last gave a sandbox; a nil one has none.
type Resources struct {
	mu      sync.Mutex
	asked   []string
	catalog string
	buckets []host.SandboxBucket
}

func (r *Resources) ConnectSSH(_ context.Context, _ *parallelworks.Client, resource string, _ time.Duration) (*ssh.Client, func(), error) {
	if r == nil {
		return nil, nil, errNoResources
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, resource)
	return nil, nil, fmt.Errorf("the test has no resource %s to connect to", resource)
}

// SSHAsked are the resources ConnectSSH was asked for, in order.
func (r *Resources) SSHAsked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func (r *Resources) SetSandboxBuckets(_ context.Context, catalogPath string, buckets []host.SandboxBucket) error {
	if r == nil {
		return errNoResources
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.catalog, r.buckets = catalogPath, slices.Clone(buckets)
	return nil
}

// SandboxBuckets are what SetSandboxBuckets was last given.
func (r *Resources) SandboxBuckets() (catalogPath string, buckets []host.SandboxBucket) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.catalog, slices.Clone(r.buckets)
}
