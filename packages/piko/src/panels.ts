import { useCallback, useMemo, useState } from 'react'
import { accountsCommands } from './command'

/** A tab a panel shows, which a command may open it on. */
export type PwCodePanelTab = 'status' | 'usage'

const panels = {
  models: { commands: ['/model'] },
  claude: {
    commands: accountsCommands.map(name => `/${name}`),
    startCommands: ['/status', '/usage', '/cost'],
  },
  status: {
    commands: ['/status', '/usage', '/cost'],
    tabs: { '/usage': 'usage', '/cost': 'usage' },
  },
  changes: { commands: ['/diff'] },
  rewind: { commands: ['/rewind'] },
  rename: { commands: ['/rename'] },
  permissions: { commands: ['/permissions', '/approve'] },
  skills: { commands: ['/skills'] },
  hooks: { commands: ['/hooks'] },
  mcp: { commands: ['/mcp'] },
  addDirectory: { commands: ['/add-dir'] },
} satisfies Record<string, PanelDefinition>

/** The commands that open a panel, and the tab any of them opens it on in place of its first. */
interface PanelDefinition {
  commands: readonly string[]
  /** Commands that open it too on a page that starts a session, which has none yet to run them. */
  startCommands?: readonly string[]
  tabs?: Record<string, PwCodePanelTab>
}

/** A panel a composer's command opens in place of being sent. */
export type PwCodePanel = keyof typeof panels

interface Shown {
  panel: PwCodePanel
  tab: PwCodePanelTab | undefined
}

/** The panel among `offered` that a prompt typed as its bare command opens, and on which tab. */
function panelCommand(
  text: string,
  offered: readonly PwCodePanel[],
  starting: boolean
): Shown | null {
  const typed = text.replace(/^[\s\u0085]+|[\s\u0085]+$/g, '')
  const panel = offered.find(id => {
    const { commands, startCommands }: PanelDefinition = panels[id]
    return (
      commands.includes(typed) || (starting && startCommands?.includes(typed))
    )
  })
  if (!panel) {
    return null
  }
  const definition: PanelDefinition = panels[panel]
  return { panel, tab: definition.tabs?.[typed] }
}

/** The one panel a page shows at a time. */
export interface PwCodePanelHost {
  current: PwCodePanel | null
  /** The tab `current` shows, when it isn't its first. */
  tab: PwCodePanelTab | undefined
  /** Opens `panel`, on `tab` if given, in place of the one showing. */
  open: (panel: PwCodePanel, tab?: PwCodePanelTab) => void
  /** Closes `panel` unless another has opened since. */
  close: (panel: PwCodePanel) => void
  handleLocally: (typed: string) => boolean
  /** A command that opens a panel stays out of the transcript. */
  addsToTranscript: (typed: string) => boolean
}

/** The panel host for a page offering `offered`. On a page `starting` a session, `/status`, `/usage` and `/cost` open the accounts. */
export function usePanelHost(
  offered: readonly PwCodePanel[],
  { starting = false }: { starting?: boolean } = {}
): PwCodePanelHost {
  const [shown, setShown] = useState<Shown | null>(null)
  const open = useCallback(
    (panel: PwCodePanel, tab?: PwCodePanelTab) => setShown({ panel, tab }),
    []
  )
  const close = useCallback(
    (panel: PwCodePanel) =>
      setShown(showing => (showing?.panel === panel ? null : showing)),
    []
  )
  const handleLocally = useCallback(
    (typed: string) => {
      const match = panelCommand(typed, offered, starting)
      if (match) {
        setShown(match)
      }
      return !!match
    },
    [offered, starting]
  )
  const addsToTranscript = useCallback(
    (typed: string) => !panelCommand(typed, offered, starting),
    [offered, starting]
  )
  return useMemo(
    () => ({
      current: shown?.panel ?? null,
      tab: shown?.tab,
      open,
      close,
      handleLocally,
      addsToTranscript,
    }),
    [shown, open, close, handleLocally, addsToTranscript]
  )
}
