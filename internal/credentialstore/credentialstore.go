package credentialstore

import (
	"errors"
	"fmt"
	"time"

	"github.com/zalando/go-keyring"
)

// A locked credential store may wait for an unlock prompt nobody can answer over SSH.
const timeout = 3 * time.Second

var errTimeout = errors.New("the OS credential store did not answer")

func bounded[T any](call func() (T, error), late func()) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := call()
		done <- result{value: value, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case out := <-done:
		return out.value, out.err
	case <-timer.C:
		if late != nil {
			go func() {
				<-done
				late()
			}()
		}
		var zero T
		return zero, errTimeout
	}
}

func Get(service, account string) (string, error) {
	return bounded(func() (string, error) { return keyring.Get(service, account) }, nil)
}

func Set(service, account, secret string) error {
	_, err := bounded(func() (struct{}, error) { return struct{}{}, keyring.Set(service, account, secret) }, nil)
	return err
}

// SetNew cleans up late saves while the process lives and identifies them for manual cleanup.
func SetNew(service, account, secret string) error {
	return setNew(service, account, func() error { return keyring.Set(service, account, secret) })
}

func setNew(service, account string, write func() error) error {
	_, err := bounded(func() (struct{}, error) { return struct{}{}, write() }, func() {
		_ = keyring.Delete(service, account)
	})
	if errors.Is(err, errTimeout) {
		return fmt.Errorf("%w; a delayed save may still complete for service %q, account %q; remove that unused entry with the host's credential-store tools", err, service, account)
	}
	if err != nil {
		return errors.New("the OS credential store could not save the token")
	}
	return nil
}

func Delete(service, account string) error {
	_, err := bounded(func() (struct{}, error) { return struct{}{}, keyring.Delete(service, account) }, nil)
	return err
}
