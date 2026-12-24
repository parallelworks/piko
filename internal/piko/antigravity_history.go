package piko

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/parallelworks/piko/internal/chatcontent"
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

// antigravityImageRefused stands in for an image a refused request held.
const antigravityImageRefused = "[An image was left out here: the model refused a request that held it.]"

// antigravityImageDigest names an image as a prompt or a tool result carries it.
func antigravityImageDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// antigravityPromptImages names the images of a prompt.
func antigravityPromptImages(prompt []acp.ContentBlock) []string {
	var images []string
	for _, block := range prompt {
		if block.Image == nil {
			continue
		}
		if data, err := base64.StdEncoding.DecodeString(block.Image.Data); err == nil {
			images = append(images, antigravityImageDigest(data))
		}
	}
	return images
}

// withoutRefusedImages puts a note in place of each image of the messages agy missed that a refused request held, which would have every later turn refused too.
func withoutRefusedImages(blocks []acp.ContentBlock, refused []string) []acp.ContentBlock {
	if len(refused) == 0 {
		return blocks
	}
	for i := range blocks {
		if images := antigravityPromptImages(blocks[i : i+1]); len(images) > 0 && slices.Contains(refused, images[0]) {
			blocks[i] = acp.TextBlock(antigravityImageRefused)
		}
	}
	return blocks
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

// antigravityMissedImages is how many images of the messages agy missed go with them, the newest, so a long history's old screenshots don't fill its context.
const antigravityMissedImages = 20

// antigravityMissed is the messages agy hasn't seen, written out in full for the prompt it reads next, with their newest images after them when agy takes images.
func antigravityMissed(messages []parallelworks.ChatMessage, images bool) []acp.ContentBlock {
	older := -antigravityMissedImages
	for _, message := range messages {
		chatcontent.EachPart(message.Content, func(string) {}, func(string) { older++ })
	}
	var attached []acp.ContentBlock
	seen := 0
	imageNote := func(url string) string {
		seen++
		if images && seen > older {
			if image, ok := imageFromURL(url); ok {
				attached = append(attached, acp.TextBlock(systemReminder(fmt.Sprintf("Image %d of the conversation above:", seen))), acp.ImageBlock(base64.StdEncoding.EncodeToString(image.Data), image.Mime))
				return fmt.Sprintf("\n[Image %d, shown after this conversation.]\n", seen)
			}
		}
		return "\n" + antigravityMissedImage + "\n"
	}
	// missedText is content's text, capped, with a note where each image was, which the cap leaves in: without it an image shown after the conversation would belong to no message.
	missedText := func(content any) string {
		if !chatcontent.HasImage(content) {
			return capMissed(chatcontent.Text(content))
		}
		var text strings.Builder
		room, left := antigravityMissedLimit, 0
		chatcontent.EachPart(content, func(part string) {
			kept := textutil.TruncateBytes(part, room)
			room -= len(kept)
			left += len(part) - len(kept)
			text.WriteString(kept)
		}, func(url string) { text.WriteString(imageNote(url)) })
		return escapeMissedTags(text.String() + missedLeftOut(left))
	}
	var b strings.Builder
	for _, message := range messages {
		switch message.Role {
		case "user":
			fmt.Fprintf(&b, "<user>\n%s\n</user>\n", missedText(message.Content))
		case "assistant":
			b.WriteString("<assistant>\n")
			if text := strings.TrimSpace(missedText(message.Content)); text != "" {
				b.WriteString(text + "\n")
			}
			for _, call := range message.ToolCalls {
				id := ""
				if call.ID != nil {
					id = *call.ID
				}
				fmt.Fprintf(&b, "<tool_call id=%q name=%q>%s</tool_call>\n", escapeMissedTags(id), escapeMissedTags(call.Function.Name), capMissed(call.Function.Arguments))
			}
			b.WriteString("</assistant>\n")
		case "tool":
			id := ""
			if message.ToolCallID != nil {
				id = *message.ToolCallID
			}
			fmt.Fprintf(&b, "<tool_result id=%q>\n%s\n</tool_result>\n", escapeMissedTags(id), missedText(message.Content))
		}
	}
	if b.Len() == 0 {
		return nil
	}
	return append([]acp.ContentBlock{acp.TextBlock(systemReminder(antigravityMissedNote) + "\n<conversation>\n" + b.String() + "</conversation>")}, attached...)
}

const antigravityMissedImage = "[An image was attached here, which isn't passed on to you.]"

// antigravityMissedTag is a tag of the missed conversation's own, which a message inside it could otherwise close and open, as a tool result passing itself off as the user would.
var antigravityMissedTag = regexp.MustCompile(`(?i)<(\s*/?\s*)(conversation|user|assistant|tool_call|tool_result|system-reminder)\b`)

func capMissed(text string) string {
	kept := textutil.TruncateBytes(text, antigravityMissedLimit)
	return escapeMissedTags(kept + missedLeftOut(len(text)-len(kept)))
}

func missedLeftOut(bytes int) string {
	if bytes == 0 {
		return ""
	}
	return fmt.Sprintf("\n[%d more bytes left out]", bytes)
}

func escapeMissedTags(text string) string {
	return antigravityMissedTag.ReplaceAllString(text, `<$1\$2`)
}
