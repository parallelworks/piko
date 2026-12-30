package serverapi

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/regularfile"
)

// DiffStartLine is the 1-based line an EditFile hunk begins on, or 0 when ambiguous, since no number beats a wrong one.
func DiffStartLine(workspace, toolName, argsJSON string) int {
	return EditedFiles(nil).DiffStartLine(workspace, toolName, argsJSON)
}

// EditedFiles keeps each file DiffStartLine reads, for a transcript whose edits are of the same few files many times over. A nil one keeps none.
type EditedFiles map[string]editedFile

type editedFile struct {
	content string
	read    bool
}

func (f EditedFiles) file(path string) (string, bool) {
	if kept, ok := f[path]; ok {
		return kept.content, kept.read
	}
	// No one can stop this, so it doesn't wait for another program's lease on the file.
	data, err := regularfile.ReadFile(regularfile.NoWait, path)
	file := editedFile{content: string(data), read: err == nil}
	if f != nil {
		f[path] = file
	}
	return file.content, file.read
}

// DiffStartLine is the package's DiffStartLine, reading each file once.
func (f EditedFiles) DiffStartLine(workspace, toolName, argsJSON string) int {
	if toolName != "EditFile" {
		return 0
	}
	var a struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if json.Unmarshal([]byte(argsJSON), &a) != nil || a.Path == "" {
		return 0
	}
	p := a.Path
	if !filepath.IsAbs(p) {
		if workspace == "" {
			// Joining onto "" resolves against the process directory, which for the
			// session preview is wherever the CLI was launched, not the session's.
			return 0
		}
		p = filepath.Join(workspace, p)
	}
	content, ok := f.file(p)
	if !ok {
		return 0
	}
	// replace_all makes old_string non-unique by construction; the hunk drawn is the first.
	if a.ReplaceAll {
		return firstLine(content, a.OldString)
	}
	// new_string first: it is the only needle that means the same whether the file is pre-edit or already written.
	if n := uniqueLine(content, a.NewString); n > 0 {
		return n
	}
	return uniqueLine(content, a.OldString)
}

func uniqueLine(content, needle string) int {
	if strings.Count(content, needle) != 1 {
		return 0
	}
	return firstLine(content, needle)
}

func firstLine(content, needle string) int {
	idx := strings.Index(content, needle)
	// An empty needle matches at index 0 and would report line 1.
	if needle == "" || idx < 0 {
		return 0
	}
	return strings.Count(content[:idx], "\n") + 1
}
