package serverapi

type BranchImage struct {
	Placeholder string `json:"placeholder"`
	Path        string `json:"path"`
	Mime        string `json:"mime" enum:"image/png,image/jpeg,image/gif,image/webp"`
	PreviewMime string `json:"previewMime"`
	Preview     []byte `json:"preview"`
}

type BranchRequest struct {
	HistoryRevision string `json:"historyRevision" minLength:"1" doc:"Revision of the whole history when the message was selected, including earlier pages."`
	HistoryIndex    int    `json:"historyIndex" minimum:"0" doc:"Absolute zero-based index of the message's last item in the displayed history."`
	Kind            string `json:"kind" enum:"user,assistant" doc:"Stop before a user message or include an assistant reply."`
	ExpectedTotal   int    `json:"expectedTotal" minimum:"1" doc:"Total displayed history length when the message was selected, including earlier pages."`
}
