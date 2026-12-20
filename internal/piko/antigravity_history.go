package piko

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/parallelworks/piko/internal/textutil"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// antigravityDigests names each prefix of the conversation: digests[i] stands for its first i messages, leaving out system messages, so a conversation agy holds can be matched to the part of pw's history it holds.
func antigravityDigests(messages []parallelworks.ChatMessage) []string {
	digests := make([]string, 0, len(messages)+1)
	chain := sha256.Sum256(nil)
	digests = append(digests, hex.EncodeToString(chain[:]))
	for _, message := range messages {
		if portable, ok := portableMessage(message); ok {
			chain = sha256.Sum256(append(chain[:], canonicalMessageJSON(portable)...))
		}
		digests = append(digests, hex.EncodeToString(chain[:]))
	}
	return digests
}

// canonicalMessageJSON is message as JSON in the form a transcript read back from disk gives it, whose content parts are maps rather than the structs a live session holds.
func canonicalMessageJSON(message parallelworks.ChatMessage) []byte {
	data, _ := json.Marshal(message)
	var decoded any
	if json.Unmarshal(data, &decoded) != nil {
		return data
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return data
	}
	return canonical
}

const antigravityImageOmitted = "[An image was attached here, but this Antigravity CLI doesn't take images.]"

// antigravityContent is a message's content as ACP blocks, with images as a note when agy takes none.
func antigravityContent(content any, images bool) ([]acp.ContentBlock, error) {
	blocks, err := claudeHistoryContent(content)
	if err != nil {
		return nil, err
	}
	var converted []acp.ContentBlock
	for _, block := range blocks {
		switch block["type"] {
		case "text":
			converted = append(converted, acp.TextBlock(block["text"].(string)))
		case "image":
			if !images {
				converted = append(converted, acp.TextBlock(antigravityImageOmitted))
				continue
			}
			source := block["source"].(map[string]string)
			converted = append(converted, acp.ImageBlock(source["data"], source["media_type"]))
		}
	}
	return converted, nil
}

// antigravityMissedLimit caps each part of a message agy missed, so one long result doesn't crowd out the rest.
const antigravityMissedLimit = 16 << 10

const antigravityMissedNote = "The conversation went on without you, with other models or after it was rewound or compacted. These are the messages you haven't seen, oldest first; tool calls show their arguments and results. Continue from them."

// antigravityMissed is the messages agy hasn't seen, written out in full for the prompt it reads next.
func antigravityMissed(messages []parallelworks.ChatMessage) string {
	var b strings.Builder
	for _, message := range messages {
		switch message.Role {
		case "user":
			fmt.Fprintf(&b, "<user>\n%s\n</user>\n", capMissed(contentText(message.Content)))
		case "assistant":
			b.WriteString("<assistant>\n")
			if text := strings.TrimSpace(contentText(message.Content)); text != "" {
				b.WriteString(capMissed(text) + "\n")
			}
			for _, call := range message.ToolCalls {
				id := ""
				if call.ID != nil {
					id = *call.ID
				}
				fmt.Fprintf(&b, "<tool_call id=%q name=%q>%s</tool_call>\n", id, call.Function.Name, capMissed(call.Function.Arguments))
			}
			b.WriteString("</assistant>\n")
		case "tool":
			id := ""
			if message.ToolCallID != nil {
				id = *message.ToolCallID
			}
			fmt.Fprintf(&b, "<tool_result id=%q>\n%s\n</tool_result>\n", id, capMissed(contentText(message.Content)))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return systemReminder(antigravityMissedNote) + "\n<conversation>\n" + b.String() + "</conversation>"
}

func capMissed(text string) string {
	kept := textutil.TruncateBytes(text, antigravityMissedLimit)
	if len(kept) == len(text) {
		return text
	}
	return kept + fmt.Sprintf("\n[%d more bytes left out]", len(text)-len(kept))
}
