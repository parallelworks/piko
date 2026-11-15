package serverapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
)

// ListTag is what a listing answers as its ETag: the same for the same rows in the same order.
// A page polls its sessions every few seconds and they seldom change between two polls, so a
// lister that sends the tag back (If-None-Match) is answered 304 with no rows while it holds.
// Empty for a listing that cannot be written as JSON, which matches nothing.
func ListTag(listing any) string {
	data, err := json.Marshal(listing)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// TranscriptTag is ListTag for a session's transcript, written an item at a time: a long
// transcript is tens of megabytes as JSON, and a reader that already holds it asks for its tag alone.
func TranscriptTag(detail *SessionDetail) string {
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	head := *detail
	head.History = nil
	if enc.Encode(head) != nil {
		return ""
	}
	for i := range detail.History {
		if enc.Encode(&detail.History[i]) != nil {
			return ""
		}
	}
	return base64.RawURLEncoding.EncodeToString(hash.Sum(nil)[:12])
}

// QuoteTag is tag as an ETag or If-None-Match value. Weak, since a listing is compressed on its way.
func QuoteTag(tag string) string {
	if tag == "" {
		return ""
	}
	return `W/"` + tag + `"`
}

// HeldTags is the tags an If-None-Match value names, without their quotes or weak marks.
func HeldTags(ifNoneMatch string) []string {
	var tags []string
	for held := range strings.SplitSeq(ifNoneMatch, ",") {
		held = strings.TrimPrefix(strings.TrimSpace(held), "W/")
		if len(held) > 2 && strings.HasPrefix(held, `"`) && strings.HasSuffix(held, `"`) {
			tags = append(tags, held[1:len(held)-1])
		}
	}
	return tags
}

// TagHeld reports whether an If-None-Match value names tag.
func TagHeld(ifNoneMatch, tag string) bool {
	return tag != "" && slices.Contains(HeldTags(ifNoneMatch), tag)
}
