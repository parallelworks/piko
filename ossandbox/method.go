package ossandbox

// Full reports whether the backend can enforce the protected paths even when they don't exist yet.
func (m Method) Full() bool { return m == MethodSeatbelt }

func (m Method) Summary() string {
	switch m {
	case MethodSeatbelt:
		return "writes limited to allowed folders; protected paths read-only; pw state hidden except for permitted reads"
	case MethodBwrap:
		return "writes limited to allowed folders; known protected paths read-only, newly created paths not covered by name"
	case MethodLandlock:
		return "file creation, removal and content writes limited to allowed folders; metadata and protected paths within those folders not locked; pw state not hidden; new sockets blocked"
	case MethodSeccomp:
		return "new sockets blocked; no filesystem protection from the sandbox"
	default:
		return "unknown protection"
	}
}
