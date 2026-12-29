package permissions

import "encoding/json"

// BashInput is the Bash tool's arguments for command, as hooks and the engine read them.
func BashInput(command string) json.RawMessage {
	args, _ := json.Marshal(map[string]string{"command": command})
	return args
}
