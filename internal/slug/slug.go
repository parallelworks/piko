// Package slug provides utilities for generating human-readable slugs.
package slug

import (
	"math/rand"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/petname"
)

// PetNameWords is the number of words in a generated petname slug
const PetNameWords = 2

func SanitizeForSlug(name string) string {
	// Convert to lowercase
	name = strings.ToLower(name)

	// Replace spaces, underscores, and dots with hyphens
	name = strings.ReplaceAll(name, " ", "-")
	name = strings.ReplaceAll(name, "_", "-")
	name = strings.ReplaceAll(name, ".", "-")

	// Remove any characters that aren't alphanumeric or hyphens
	var result strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			result.WriteRune(r)
		}
	}

	// Clean up multiple consecutive hyphens
	slug := result.String()
	for strings.Contains(slug, "--") {
		slug = strings.ReplaceAll(slug, "--", "-")
	}

	// Trim leading/trailing hyphens
	return strings.Trim(slug, "-")
}

// GeneratePetName generates a random petname string (e.g., "wiggly-yellowtail")
func GeneratePetName(r *rand.Rand) string {
	return petname.Generate(r, PetNameWords, "-")
}
