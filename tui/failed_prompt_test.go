package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func TestRejectedSlashPromptPreservesDraftAttachments(t *testing.T) {
	m, agent := pasteModel(t)
	agent.slashPrompts = map[string]string{"review": ""}
	agent.slashValidationErr = errors.New("skill /review is disabled")
	m = paste(t, m, numberedLines(40))
	m = pasteImageFS(t, m)
	text := "/review " + strings.TrimSpace(m.composer.value())
	m.composer.setValue(text)
	pastes := m.composer.pasteRefs(text)
	images := m.composer.referencedImages(text)
	require.Len(t, pastes, 1)
	require.Len(t, images, 1)

	m = submit(t, m)
	requirePhase(t, m, phaseIdle)
	require.Empty(t, agent.turnPrompts)
	require.Equal(t, text, m.composer.value())
	require.Equal(t, pastes, m.composer.pasteRefs(m.composer.value()))
	require.Equal(t, images, m.composer.referencedImages(m.composer.value()))
	require.True(t, transcriptHas(m.cur().items, "skill /review is disabled"))

	m.composer.setValue(strings.TrimPrefix(m.composer.value(), "/review "))
	m = submit(t, m)
	requirePhase(t, m, phaseTurn)
	require.Len(t, agent.turnPrompts, 1)
	require.Equal(t, [][]serverapi.PasteRef{pastes}, agent.turnPastes)
	require.Equal(t, [][]ImageAttachment{images}, agent.turnImages)
	require.Empty(t, m.composer.value())
}

// A failed turn gives back a prompt the model never read; one it read, as a usage limit keeps one for the next turn,
// is answered there, so giving it back too would send it twice.
func TestFailedTurnGivesBackOnlyAPromptTheModelNeverRead(t *testing.T) {
	for _, read := range []bool{false, true} {
		m, _ := pasteModel(t)
		m.composer.setValue("summarize the build log")
		m = submit(t, m)
		requirePhase(t, m, phaseTurn)
		require.Empty(t, m.composer.value())
		u, _ := m.Update(agentStartedMsg{events: make(chan any), session: rootSessionID})
		m = u.(FSModel)
		if read {
			u, _ = m.Update(agentPromptReadMsg{Session: rootSessionID})
			m = u.(FSModel)
		}

		u, _ = m.Update(agentErrorMsg{Session: rootSessionID, Err: errors.New("Claude Code: You've hit your weekly limit")})
		m = u.(FSModel)

		if read {
			require.Empty(t, m.composer.value(), "a prompt the next turn answers came back to be sent again")
		} else {
			require.Equal(t, "summarize the build log", m.composer.value(), "a prompt the model never read was not given back")
		}
	}
}

func TestRejectedSlashPromptIsRecallableWithUp(t *testing.T) {
	m, agent := pasteModel(t)
	agent.slashPrompts = map[string]string{"review": ""}
	agent.slashValidationErr = errors.New("skill /review is disabled")
	m.composer.setValue("/review I'm still here")

	m = submit(t, m)
	require.Equal(t, "/review I'm still here", m.composer.value())

	m.composer.setValue("")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "/review I'm still here", next.(FSModel).composer.value())
}
