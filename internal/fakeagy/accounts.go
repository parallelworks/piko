package fakeagy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The user's own login, which agy keeps in the system keyring.
const (
	OwnEmail = "own@example.com"
	OwnPlan  = "Fake AI Ultra"
	// AccountPlan is the plan of every login kept in a file.
	AccountPlan = "Fake AI Pro"
)

// UsageOutput is what `agy usage --json` prints. Its last limit leaves out how much is left, as agy's can.
const UsageOutput = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.75,"reset_time":"2099-01-02T03:04:05Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}]},` +
	`{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","reset_time":"2099-01-02T03:04:05Z"}]}]}}}`

type login struct {
	Email string `json:"id_token_email"`
	Plan  string `json:"tier_display_name"`
}

// keepsLoginInFile reports the environment piko gives agy to run as an account of its own.
func keepsLoginInFile() bool { return environ()["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] != "" }

func loginPath(geminiDir string) string {
	return filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token-unified")
}

// readLogin is who the fake is signed in as: the file under geminiDir where it keeps logins in files, else the user's own login.
func readLogin(geminiDir string) (login, bool) {
	if !keepsLoginInFile() {
		return login{Email: OwnEmail, Plan: OwnPlan}, environ()[SignedOutEnv] != "1"
	}
	var l login
	data, err := os.ReadFile(loginPath(geminiDir))
	return l, err == nil && json.Unmarshal(data, &l) == nil && l.Email != ""
}

// SignIn writes the login of the account whose home folder is home.
func SignIn(home, email string) error {
	path := loginPath(filepath.Join(home, ".gemini"))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(login{Email: email, Plan: AccountPlan})
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func ownGeminiDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini")
}

var accountCommands = map[string]func(args []string) int{
	"login": func(args []string) int {
		if len(args) > 0 && args[0] == "--status" {
			l, ok := readLogin(ownGeminiDir())
			if !ok {
				fmt.Fprintln(os.Stderr, "Error: not signed in; run 'agy login' to sign in")
				return 1
			}
			fmt.Printf("Signed in as %s (Google OAuth).\n", l.Email)
			return 0
		}
		fmt.Printf("arguments=%s\nPaste the authorization code: ", strings.Join(args, "|"))
		code, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if code = strings.TrimSpace(code); !strings.Contains(code, "@") {
			fmt.Fprintln(os.Stderr, "Error: login cancelled: no input was entered")
			return 1
		}
		home, _ := os.UserHomeDir()
		if err := SignIn(home, code); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
		fmt.Printf("Signed in as %s (%s).\n", code, AccountPlan)
		return 0
	},
	"logout": func([]string) int {
		// A login agy can't delete stays signed in.
		if environ()[StuckLogoutEnv] == "1" {
			fmt.Fprintln(os.Stderr, "Error: failed to remove saved credentials")
			return 1
		}
		_ = os.Remove(loginPath(ownGeminiDir()))
		return 0
	},
	"usage": func([]string) int {
		l, ok := readLogin(ownGeminiDir())
		if !ok {
			fmt.Fprintln(os.Stderr, "Error: Please sign in to view account usage. Launch the CLI without arguments to sign in.")
			return 1
		}
		if gate := environ()[UsageGateEnv]; gate != "" {
			_ = os.WriteFile(gate+".reached", nil, 0o600)
			for {
				if _, err := os.Stat(gate); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			home, _ := os.UserHomeDir()
			_ = SignIn(home, l.Email)
		}
		fmt.Println(UsageOutput)
		return 0
	},
}

// UsageGateEnv holds `agy usage` until a file exists at its path, having made one named .reached beside it, then saves the login it started with, as agy does once it refreshes one.
const UsageGateEnv = "PW_FAKE_AGY_USAGE_GATE"

// StuckLogoutEnv makes `agy logout` fail.
const StuckLogoutEnv = "PW_FAKE_AGY_STUCK_LOGOUT"
