package piko

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/inference"
)

// turnErrorText is what a failed turn says. Go's words for a timeout or a dropped connection, such as "context
// deadline exceeded", read as a crash, so those say what happened; a problem keeps the message written for it.
func turnErrorText(err error) string {
	if _, ok := errors.AsType[*problem.Problem](err); ok {
		return err.Error()
	}
	host := unansweredHost(err)
	switch {
	case timedOut(err) && host != "":
		return fmt.Sprintf("%s didn't answer in time. Try again.", host)
	case timedOut(err):
		return "piko didn't get an answer in time. Try again."
	case lostConnection(err) && host != "":
		return fmt.Sprintf("piko couldn't reach %s. Check the network connection and try again.", host)
	case lostConnection(err):
		return "piko lost its network connection. Check it and try again."
	}
	return err.Error()
}

func timedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

// lostConnection leaves out a certificate the client refused, whose own words say what to fix.
func lostConnection(err error) bool {
	_, opErr := errors.AsType[*net.OpError](err)
	_, dnsErr := errors.AsType[*net.DNSError](err)
	_, urlErr := errors.AsType[*url.Error](err)
	_, transportErr := errors.AsType[*inference.TransportError](err)
	dropped := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	return opErr || dnsErr || dropped && (urlErr || transportErr)
}

func unansweredHost(err error) string {
	urlErr, ok := errors.AsType[*url.Error](err)
	if !ok {
		return ""
	}
	u, parseErr := url.Parse(urlErr.URL)
	if parseErr != nil {
		return ""
	}
	return u.Hostname()
}
