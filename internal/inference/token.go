package inference

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

const maxPipedTokenBytes = 64 << 10

// readToken reads a token from stdin alone: it prompts only when stdin is a terminal, and never falls back to the
// terminal when a pipe or file on stdin is empty.
func readToken() (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return pipedToken(os.Stdin)
	}
	output := os.Stderr
	if !term.IsTerminal(int(output.Fd())) {
		output = os.Stdin
	}
	if _, err := output.WriteString("Enter the inference server token (saved in this machine's OS credential store): "); err != nil {
		return "", err
	}
	token, err := term.ReadPassword(int(os.Stdin.Fd()))
	_, _ = output.WriteString("\n")
	if err != nil {
		return "", err
	}
	return string(token), nil
}

func pipedToken(input io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(input, maxPipedTokenBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("error reading stdin: %w", err)
	}
	return strings.TrimSpace(line), nil
}
