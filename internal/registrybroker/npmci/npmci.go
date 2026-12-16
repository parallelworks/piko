// Package npmci installs a project's pinned public npm packages through the sandbox's registry broker.
package npmci

import _ "embed"

//go:embed npmCi.ts
var adapter string

// Args runs the adapter with the node on PATH; Node.js must strip TypeScript types itself (22.18 or later).
func Args() []string {
	script := adapter + "\nawait npmCi().catch((err) => { console.error(err.message); process.exitCode = 1 })\n"
	return []string{"node", "--input-type=module-typescript", "--eval", script}
}
