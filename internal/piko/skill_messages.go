package piko

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/skilldef"
)

const skillActivationMessageProperty = "pw_skill_activation"
const skillActivationNameProperty = "pw_skill_name"
const skillInvocationMessageProperty = "pw_skill_invocation"
const skillActivationRecordsProperty = "pw_skill_records"

func markSkillActivationMessage(message *ChatMessageAlias, marker string) {
	if message == nil || marker == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationMessageProperty] = marker
}

func skillActivationMessageMarker(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	marker, _ := message.AdditionalProperties[skillActivationMessageProperty].(string)
	return marker
}

func markSkillActivationName(message *ChatMessageAlias, name string) {
	if message == nil || name == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationNameProperty] = name
}

func skillActivationMessageName(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	name, _ := message.AdditionalProperties[skillActivationNameProperty].(string)
	return name
}

func markSkillInvocationMessage(message *ChatMessageAlias, invocation string) {
	if message == nil || invocation == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillInvocationMessageProperty] = invocation
}

func skillInvocationMessageText(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	invocation, _ := message.AdditionalProperties[skillInvocationMessageProperty].(string)
	return invocation
}

func markSkillActivationRecords(message *ChatMessageAlias, records []SessionSkillActivation) {
	if message == nil || len(records) == 0 {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationRecordsProperty] = slices.Clone(records)
}

func skillActivationMessageRecords(message ChatMessageAlias) []SessionSkillActivation {
	if message.AdditionalProperties == nil {
		return nil
	}
	records, _ := message.AdditionalProperties[skillActivationRecordsProperty].([]SessionSkillActivation)
	return slices.Clone(records)
}

func messageHasSkillActivation(message ChatMessageAlias, rec SessionSkillActivation) bool {
	content := chatcontent.Text(message.Content)
	if message.Role == "tool" {
		return content == skillActivationEnvelope(rec)
	}
	if message.Role == "user" && skillActivationMessageMarker(message) == rec.Marker {
		// resolveTurnFileRefs appends the invocation's @file contents to the envelope.
		prompt, envelope := promptText(message), skillActivationEnvelope(rec)
		return prompt == envelope || strings.HasPrefix(prompt, envelope+fileRefContentsMarker)
	}
	if message.Role != "user" || !strings.HasPrefix(content, compactSummaryMarker) {
		return false
	}
	_, active, ok := strings.Cut(content, `<active_skills preserved="true">`)
	if !ok {
		return false
	}
	active, _, ok = strings.Cut(active, "</active_skills>")
	if !ok {
		return false
	}
	return strings.Contains("\n"+active+"\n", "\n"+skillActivationEnvelope(rec)+"\n")
}

func skillActivationEnvelope(rec SessionSkillActivation) string {
	return rec.Prompt + "\n\n<skill_activation id=" + strconv.Quote(rec.Marker) + "></skill_activation>"
}

func activationRecordForEnvelope(records []SessionSkillActivation, content string) (SessionSkillActivation, bool) {
	for _, rec := range slices.Backward(records) {
		if rec.Marker != "" && content == skillActivationEnvelope(rec) {
			return rec, true
		}
	}
	return SessionSkillActivation{}, false
}

func sanitizeInactiveSkillMessages(messages []ChatMessageAlias, records []SessionSkillActivation, skills map[string]skilldef.Skill) []ChatMessageAlias {
	invalidNames := map[string]bool{}
	var invalidRecords []SessionSkillActivation
	for _, rec := range records {
		skill, ok := skills[rec.Name]
		if rec.Prompt == "" || !ok || skill.Disabled || !sameSkillIdentity(rec, skill) {
			invalidNames[rec.Name] = true
			if rec.Prompt != "" && rec.Marker != "" {
				invalidRecords = append(invalidRecords, rec)
			}
		}
	}
	for _, skill := range skills {
		if skill.Disabled {
			invalidNames[skill.Name] = true
		}
	}
	if len(invalidNames) == 0 {
		return messages
	}

	cleaned := slices.Clone(messages)
	for i := range cleaned {
		message := &cleaned[i]
		content := chatcontent.Text(message.Content)
		replaced := false
		embedded := skillActivationMessageRecords(*message)
		keptEmbedded := embedded[:0]
		embeddedChanged := false
		for _, rec := range embedded {
			if !invalidNames[rec.Name] {
				keptEmbedded = append(keptEmbedded, rec)
				continue
			}
			embeddedChanged = true
			envelope := skillActivationEnvelope(rec)
			if strings.Contains(content, envelope) {
				content = strings.ReplaceAll(content, envelope, inactiveSkillNotice(rec.Name))
				message.Content = content
				replaced = true
			}
		}
		for _, rec := range invalidRecords {
			envelope := skillActivationEnvelope(rec)
			if content == envelope {
				message.Content = inactiveSkillNotice(rec.Name)
				replaced = true
				break
			}
			if strings.Contains(content, envelope) {
				content = strings.ReplaceAll(content, envelope, inactiveSkillNotice(rec.Name))
				message.Content = content
				replaced = true
			}
		}
		if marker := skillActivationMessageMarker(*message); marker != "" {
			name := skillActivationMessageName(*message)
			if name == "" {
				name = skillInvocationName(skillInvocationMessageText(*message))
			}
			if invalidNames[name] {
				message.Content = inactiveSkillNotice(name)
				replaced = true
			}
		}
		if (replaced || embeddedChanged) && message.AdditionalProperties != nil {
			properties := maps.Clone(message.AdditionalProperties)
			if replaced {
				delete(properties, skillActivationMessageProperty)
				delete(properties, skillActivationNameProperty)
				// The paste offsets index into the content just replaced; the command the message shows still names them.
				if records := messagePasteRecords(*message); len(records) > 0 {
					properties[pastesProperty] = pastesNotInText(records, pasteNotInText)
				}
			}
			if len(keptEmbedded) == 0 {
				delete(properties, skillActivationRecordsProperty)
			} else {
				properties[skillActivationRecordsProperty] = slices.Clone(keptEmbedded)
			}
			message.AdditionalProperties = properties
		}
	}
	return cleaned
}

func skillInvocationName(invocation string) string {
	invocation = strings.TrimSpace(invocation)
	invocation, ok := strings.CutPrefix(invocation, "/")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(invocation, " \t\r\n"); i >= 0 {
		invocation = invocation[:i]
	}
	if !skilldef.ValidName(invocation) {
		return ""
	}
	return invocation
}

func inactiveSkillNotice(name string) string {
	return fmt.Sprintf("[Instructions from an earlier /%s activation were removed because that skill is disabled, unavailable, or changed.]", name)
}
