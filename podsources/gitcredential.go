package podsources

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// GitCredential answers git's credential helper protocol: for `get` on the GitHub host the platform gave the sandbox,
// the user's token while it holds; for anything else nothing, so git goes on to its other helpers or fails.
func GitCredential(action string, in io.Reader, out io.Writer) error {
	request := map[string]string{}
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			request[key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if action != "get" {
		return nil
	}
	github, err := readGitHub()
	if err != nil || github == nil {
		return err
	}
	if request["protocol"] != "https" || !strings.EqualFold(request["host"], github.Host) || expired(github.ExpiresAt) {
		return nil
	}
	_, err = fmt.Fprintf(out, "username=%s\npassword=%s\n", github.Login, github.Token)
	return err
}
