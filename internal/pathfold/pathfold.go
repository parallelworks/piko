// Package pathfold normalizes names for case-insensitive path comparisons.
package pathfold

import (
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Fold applies Unicode case folding, which reads ſ as s, and normalizes to NFD.
func Fold(path string) string {
	return norm.NFD.String(cases.Fold().String(path))
}
