package slug

import (
	"math/rand"
	"strings"
	"testing"
)

func TestSanitizeForSlug(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple lowercase",
			input:    "myworkflow",
			expected: "myworkflow",
		},
		{
			name:     "mixed case",
			input:    "MyWorkflow",
			expected: "myworkflow",
		},
		{
			name:     "spaces",
			input:    "my workflow",
			expected: "my-workflow",
		},
		{
			name:     "underscores",
			input:    "my_workflow",
			expected: "my-workflow",
		},
		{
			name:     "special characters",
			input:    "my@workflow#test!",
			expected: "myworkflowtest",
		},
		{
			name:     "multiple spaces",
			input:    "my  workflow   test",
			expected: "my-workflow-test",
		},
		{
			name:     "leading/trailing spaces",
			input:    "  my workflow  ",
			expected: "my-workflow",
		},
		{
			name:     "numbers",
			input:    "workflow123",
			expected: "workflow123",
		},
		{
			name:     "numbers and dashes",
			input:    "workflow-123-test",
			expected: "workflow-123-test",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "only special characters",
			input:    "@#$%",
			expected: "",
		},
		{
			name:     "unicode characters",
			input:    "workflow-日本語",
			expected: "workflow",
		},
		{
			name:     "consecutive hyphens from mixed input",
			input:    "my  -  workflow",
			expected: "my-workflow",
		},
		{
			name:     "dots replaced with hyphens",
			input:    "marketplace.my-tool.1",
			expected: "marketplace-my-tool-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := SanitizeForSlug(tt.input)
			if result != tt.expected {
				t.Errorf("SanitizeForSlug(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestGeneratePetName(t *testing.T) {
	r := rand.New(rand.NewSource(42))

	name := GeneratePetName(r)
	if name == "" {
		t.Error("GeneratePetName returned an empty string")
	}

	parts := strings.Split(name, "-")
	if len(parts) != PetNameWords {
		t.Errorf("expected %d hyphen-separated words, got %d: %q", PetNameWords, len(parts), name)
	}

	for _, part := range parts {
		if part == "" {
			t.Errorf("GeneratePetName produced an empty word segment in %q", name)
		}
	}

	// Verify deterministic output with same seed
	r2 := rand.New(rand.NewSource(42))
	name2 := GeneratePetName(r2)
	if name != name2 {
		t.Errorf("expected deterministic output with same seed, got %q and %q", name, name2)
	}

	// Verify different seeds produce different names (probabilistically)
	r3 := rand.New(rand.NewSource(99))
	name3 := GeneratePetName(r3)
	if name == name3 {
		t.Logf("warning: different seeds produced same name %q (unlikely but possible)", name)
	}
}
