package code

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEditFileTool_Execute(t *testing.T) {
	workspace := t.TempDir()

	// Create a test file.
	testFile := filepath.Join(workspace, "test.txt")
	if err := os.WriteFile(testFile, []byte("hello world\nfoo bar\nhello world"), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &EditFileTool{workspace: workspace}

	t.Run("replace unique string", func(t *testing.T) {
		args, _ := json.Marshal(editFileArgs{
			Path:      "test.txt",
			OldString: "foo bar",
			NewString: "baz qux",
		})
		result, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if result == "" {
			t.Error("expected non-empty result")
		}

		data, _ := os.ReadFile(testFile)
		if string(data) != "hello world\nbaz qux\nhello world" {
			t.Errorf("file content = %q", string(data))
		}
	})

	t.Run("error on non-unique string", func(t *testing.T) {
		args, _ := json.Marshal(editFileArgs{
			Path:      "test.txt",
			OldString: "hello world",
			NewString: "goodbye",
		})
		result, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if result == "" || result[:5] != "Error" {
			t.Errorf("expected error result, got %q", result)
		}
	})

	t.Run("replace_all", func(t *testing.T) {
		replaceAll := true
		args, _ := json.Marshal(editFileArgs{
			Path:       "test.txt",
			OldString:  "hello world",
			NewString:  "goodbye",
			ReplaceAll: &replaceAll,
		})
		result, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if result == "" {
			t.Error("expected non-empty result")
		}

		data, _ := os.ReadFile(testFile)
		if string(data) != "goodbye\nbaz qux\ngoodbye" {
			t.Errorf("file content = %q", string(data))
		}
	})
}
