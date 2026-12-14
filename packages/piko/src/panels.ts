import { useCallback, useMemo, useState } from 'react'

const panels = {
  models: { commands: ['/model'] },
  claude: { commands: ['/claude-code', '/claude-code use'] },
  changes: { commands: ['/diff'] },
  rewind: { commands: ['/rewind'] },
  permissions: { commands: ['/permissions', '/approve'] },
  skills: { commands: ['/skills'] },
  hooks: { commands: ['/hooks'] },
  mcp: { commands: ['/mcp'] },
  addDirectory: { commands: ['/add-dir'] },
} satisfies Record<string, { commands: readonly string[] }>

/** A panel a composer's command opens in place of being sent. */
export type PwCodePanel = keyof typeof panels

/** The panel among `offered` that a prompt typed as its bare command opens. */
function panelCommand(
  text: string,
  offered: readonly PwCodePanel[]
): PwCodePanel | null {
  const typed = text.replace(/^[\s\u0085]+|[\s\u0085]+$/g, '')
  return offered.find(id => panels[id].commands.includes(typed)) ?? null
}

/** The one panel a page shows at a time. */
export interface PwCodePanelHost {
  current: PwCodePanel | null
  /** Opens `panel` in place of the one showing. */
  open: (panel: PwCodePanel) => void
  /** Closes `panel` unless another has opened since. */
  close: (panel: PwCodePanel) => void
  handleLocally: (typed: string) => boolean
  /** A command that opens a panel stays out of the transcript. */
  addsToTranscript: (typed: string) => boolean
}

/** The panel host for a page offering `offered`. */
export function usePanelHost(offered: readonly PwCodePanel[]): PwCodePanelHost {
  const [current, setCurrent] = useState<PwCodePanel | null>(null)
  const close = useCallback(
    (panel: PwCodePanel) =>
      setCurrent(showing => (showing === panel ? null : showing)),
    []
  )
  const handleLocally = useCallback(
    (typed: string) => {
      const panel = panelCommand(typed, offered)
      if (panel) {
        setCurrent(panel)
      }
      return !!panel
    },
    [offered]
  )
  const addsToTranscript = useCallback(
    (typed: string) => !panelCommand(typed, offered),
    [offered]
  )
  return useMemo(
    () => ({
      current,
      open: setCurrent,
      close,
      handleLocally,
      addsToTranscript,
    }),
    [current, close, handleLocally, addsToTranscript]
  )
}
