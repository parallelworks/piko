package piko

import (
	"strings"

	"github.com/parallelworks/piko/internal/textutil"
)

const leadsOutsideReason = "it leads outside the workspace through a symbolic link"

// unattachedNotice tells the person that a file their prompt names isn't attached. The name is a code span, so it shows as it is.
func unattachedNotice(ref, reason string) string {
	name, fence := textutil.SanitizeMetadata(ref), "`"
	if strings.Contains(name, fence) {
		name = " " + name + " "
	}
	for strings.Contains(name, fence) {
		fence += "`"
	}
	return "*piko didn't attach " + fence + name + fence + ": " + reason + ".*\n"
}
