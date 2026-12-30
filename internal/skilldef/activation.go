package skilldef

// Activation is a structured record of a skill activation, so resume restores
// active-skill state from these records instead of scanning conversation text
// that any tool result could forge. Session files and checkpoints hold it as JSON.
type Activation struct {
	Name        string `json:"name"`
	Prompt      string `json:"prompt"`
	Marker      string `json:"marker,omitempty"`
	Invocation  string `json:"invocation,omitempty"`
	Dir         string `json:"dir,omitempty"`
	ContentHash string `json:"contentHash,omitempty"`
	Source      Source `json:"source,omitempty"`
	Feedback    string `json:"-"`
}
