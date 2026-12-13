package code

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	randv2 "math/rand/v2"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/slug"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const (
	// planSlugMaxLen caps the readable half of a plan filename; the pet name
	// suffix keeps it unique regardless.
	planSlugMaxLen = 48
	// planSlugWords keeps the readable half to the opening words of the request,
	// which is as much as identifies a plan in a directory listing.
	planSlugWords = 5
)

// PlanDir returns the directory holding saved plans, without creating it: every
// agent asks for the path to pre-approve it, and only a saved plan needs the
// directory to exist. The final segment must stay "plans":
// permissions.IsPlanFile recognizes a plan file by that path segment, which is
// what lets plan mode write here without an allow rule.
func PlanDir() (string, error) {
	return appdirs.StatePath("plans")
}

// PlanFilePath returns this session's plan file, assigning one on first call.
// It is a bare pet name until namePlanFile has a request to name it after: the
// conversation is not the source, since compaction rewrites it and the plan
// would end up named after whichever message survived. A resumed session's file
// arrives through adoptPlanFile instead — reading the header here would touch it
// from the TUI goroutine, which is the turn's to write.
func (a *Agent) PlanFilePath() string {
	a.planMu.Lock()
	defer a.planMu.Unlock()
	if a.planPath == "" {
		a.assignPlanPath("")
	}
	return a.planPath
}

// rememberPlanPath records the plan file on the session header, which is how a
// resume finds it again. Headers are append-only and last-write-wins on load, so
// a later rename appends a second one and the final name is what comes back.
//
// It runs when a plan is saved rather than when its path is assigned. Assigning
// happens while the system prompt is built, which is before the session has any
// messages and before the resume picker settles which session the conversation
// belongs to — recording there wrote the path onto a session id that was about
// to be replaced, and left an empty session file behind for a launch that never
// sent anything.
func (a *Agent) rememberPlanPath(path string) {
	if a.sessionId == "" || path == "" {
		return
	}
	_ = a.mutateSessionHeader(func(header *Session) error {
		if header.PlanPath == path {
			return nil
		}
		header.PlanPath = path
		return a.saveHeaderLocked()
	})
}

// adoptPlanFile takes over a session's plan file as its header is adopted, or
// drops the current one when that session never planned. A launch in plan mode
// assigns a path while its system prompt is built, which is before the resume
// picker settles which conversation this is; keeping that path planned the
// resumed session into a second file named after the resume request.
func (a *Agent) adoptPlanFile(path string) {
	if a.depth > 0 {
		return
	}
	a.planMu.Lock()
	defer a.planMu.Unlock()
	a.planPath = path
	a.planPetName = ""
	a.planUnnamed = false
}

// namePlanFile renames a plan file assigned before there was a request to name
// it after. `--permission-mode plan` builds the system prompt at startup, so its
// path is a bare pet name until the first prompt arrives.
func (a *Agent) namePlanFile(ctx context.Context, request string) {
	if a.depth > 0 || strings.TrimSpace(request) == "" || a.engine.Mode() != permissions.ModePlan {
		return
	}
	a.planMu.Lock()
	// An unassigned path counts as unnamed: /clear releases the file, and without
	// this the next plan lands under a bare pet name with no request in it.
	if a.planPath != "" && !a.planUnnamed {
		a.planMu.Unlock()
		return
	}
	previous := a.planPath
	a.assignPlanPath(request)
	// A request with no sluggable words leaves the file where it was, and the
	// rebuild below re-reads the instruction files and shells out for the git
	// context — every turn, for as long as the path stays unnamed.
	unchanged := previous == a.planPath
	a.planMu.Unlock()
	if unchanged {
		return
	}
	// The prompt named the provisional path, so it has to be rebuilt or the
	// model writes its plan to a file nothing else looks at.
	a.rebuildSystemPrompt(ctx)
}

// assignPlanPath sets the plan file, carrying an already-written plan over from
// a previous name. Callers hold planMu.
func (a *Agent) assignPlanPath(request string) {
	dir, err := PlanDir()
	if err != nil {
		return
	}
	if a.planPetName == "" {
		// Seeded from the concurrency-safe v2 global, as session names are: two
		// sessions starting in the same nanosecond would otherwise pick the same
		// name from an identical time seed.
		a.planPetName = slug.GeneratePetName(rand.New(rand.NewSource(randv2.Int64())))
	}
	previous := a.planPath
	a.planPath = filepath.Join(dir, planFileName(request, a.planPetName))
	a.planUnnamed = planSlug(request) == ""
	if previous != "" && previous != a.planPath {
		_ = os.Rename(previous, a.planPath)
		// Correct a header that already names the old path, from a plan saved
		// before the rename; left there, a resume adopts a file that is gone. Only
		// an existing header is touched, so a conversation with nothing in it still
		// writes no session file.
		if recorded, ok := a.headerPlanPath(); ok && recorded == previous {
			a.rememberPlanPath(a.planPath)
		}
	}
}

// planToolHooks returns the ExitPlanMode wiring, which only the session root
// gets. A subagent inherits plan mode and can research inside it, but must not
// approve a plan, elevate the session's permissions, or overwrite its plan file.
// Nor does a root with no approval callback, which is the throwaway verifier an
// agent hook runs; every session the daemon hosts has one, -p included.
func (a *Agent) planToolHooks() (PlanApprovalFunc, func(string) (string, error)) {
	if a.depth > 0 || a.approvePlan == nil {
		return nil, nil
	}
	return a.approvePlan, a.WritePlanFile
}

// planPathForPrompt returns the plan file the system prompt should name, which
// is only while the session root is actually planning. Assigning it any earlier
// would create a plan file for every session that never plans anything.
func (a *Agent) planPathForPrompt() string {
	if a.depth > 0 || a.engine.Mode() != permissions.ModePlan {
		return ""
	}
	return a.PlanFilePath()
}

// resetPlanFile drops the assigned plan file so the next plan session gets its
// own; /clear starts a new conversation.
func (a *Agent) resetPlanFile() {
	a.planMu.Lock()
	defer a.planMu.Unlock()
	a.planPath = ""
	a.planPetName = ""
	a.planUnnamed = false
}

// SavedPlan returns this session's plan and the file holding it, both empty when
// it has not planned. Unlike PlanFilePath it assigns nothing: /plan asks whether
// there is a plan to show, and answering that must not mint a file.
func (a *Agent) SavedPlan() (body, path string) {
	a.planMu.Lock()
	path = a.planPath
	a.planMu.Unlock()
	if path == "" {
		return "", ""
	}
	if body = planBody(path); body == "" {
		return "", ""
	}
	return body, path
}

// planCommand puts the session in plan mode and reports what /plan answers. It
// records nothing and starts nothing: those are the session's, so liveSession
// owns them.
func (a *Agent) planCommand(ctx context.Context, args string) serverapi.PlanResponse {
	args = strings.TrimSpace(args)
	switched := a.engine.Mode() != permissions.ModePlan
	a.SetPermissionMode(ctx, permissions.ModePlan)
	resp := serverapi.PlanResponse{PermissionMode: a.engine.Mode().String()}
	if args != "" && args != serverapi.PlanOpenArg {
		resp.Action = serverapi.PlanActionTurn
		return resp
	}
	body, path := a.SavedPlan()
	if path == "" {
		// The switch is its own answer, so a bare /plan with nothing to show stays
		// quiet where it just made one. `open` named a file, so it always reports.
		if switched && args != serverapi.PlanOpenArg {
			resp.Action = serverapi.PlanActionQuiet
			return resp
		}
		resp.Action = serverapi.PlanActionAnswer
		resp.Output = planNothingYet(switched)
		return resp
	}
	resp.Plan = serverapi.PlanInfo{Body: body, Path: path}
	resp.Action = serverapi.PlanActionShow
	if args == serverapi.PlanOpenArg {
		resp.Action = serverapi.PlanActionOpen
	}
	return resp
}

// planNothingYet says the session has not planned. The mode clause holds only
// where /plan found the session already there, and is dropped where it just
// moved it.
func planNothingYet(switched bool) string {
	if switched {
		return "No plan written yet."
	}
	return "Already in plan mode. No plan written yet."
}

// planBodyForRecord reads the plan a /plan record named. An `open` handed the
// file to an editor rather than showing it, so no plan block rebuilds from it.
func planBodyForRecord(invocation, path string) string {
	if invocation == "/plan "+serverapi.PlanOpenArg {
		return ""
	}
	return planBody(path)
}

// planBody reads a recorded plan file, empty when it is gone. Read here because
// the file is on this host: a viewer resolving the same path against its own
// filesystem finds nothing, or another plan.
func planBody(path string) string {
	dir, err := PlanDir()
	if err != nil {
		return ""
	}
	// The recorded path comes from a client, and IsPlanFile constrains only its
	// name: confine it before dereferencing.
	rel, err := filepath.Rel(dir, filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

// WritePlanFile saves plan to this session's plan file and returns the path.
func (a *Agent) WritePlanFile(plan string) (string, error) {
	path := a.PlanFilePath()
	if path == "" {
		return "", errors.New("no plan directory available")
	}
	// A resumed header can name a plan under an older state dir, which EnsureParent refuses.
	if err := appdirs.EnsureParent(path); err != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", fmt.Errorf("create plan dir: %w", err)
		}
	}
	body := strings.TrimSpace(plan)
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("write plan file: %w", err)
	}
	a.rememberPlanPath(path)
	return path, nil
}

// planFileName builds "<slug>-<pet name>.md", falling back to the bare pet name
// when plan mode starts before the first request.
func planFileName(request, petName string) string {
	name := planSlug(request)
	if name == "" {
		return petName + ".md"
	}
	return name + "-" + petName + ".md"
}

// planSlug kebab-cases the opening words of a request into a filename fragment.
// It cuts on a word boundary, since half a word reads as noise.
func planSlug(request string) string {
	words := strings.Fields(request)
	if len(words) > planSlugWords {
		words = words[:planSlugWords]
	}
	name := slug.SanitizeForSlug(strings.Join(words, " "))
	if len(name) <= planSlugMaxLen {
		return name
	}
	name = name[:planSlugMaxLen]
	if cut := strings.LastIndex(name, "-"); cut > 0 {
		return name[:cut]
	}
	return name
}
