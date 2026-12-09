import {
  isNamedPermissionMode,
  type NamedPermissionMode,
} from '@parallelworks/ui/ai/headless'
import { canStartHere, isComputer, isConnected, isMachineDown } from './machine'
import type { PwCodeTranslator } from './messages'
import type { PwCodeStartMachine } from './startSession'

type Translate = PwCodeTranslator<'agents'>

/** What pw code in a terminal runs to set a machine up for the web. */
export const RC_SETUP = '/rc setup'

/** The ceiling a machine's daemon applies until its owner picks another. */
export const DEFAULT_REMOTE_CEILING: NamedPermissionMode = 'auto'

/** Text with a command inside it, which the host shows as code to copy. */
export interface PwCodeTextWithCommand {
  before: string
  command?: string | undefined
  after?: string | undefined
}

export interface PwCodeSetupStep {
  key: 'connect' | 'start'
  title: string
  /** `current` is the step the page waits on, which it ticks off by itself. */
  state: 'done' | 'current' | 'pending'
  /** What to do, or what is done; none while an earlier step waits. */
  text?: PwCodeTextWithCommand | undefined
}

/** How to use pw code on the reader's own computer from the web: connect
 *  one, then let the web start sessions on it. /rc setup in pw code there
 *  does both, and asks what web sessions may do, which `ceiling` explains. */
export interface PwCodeSetupGuide {
  title: string
  progress: string
  steps: PwCodeSetupStep[]
  ceiling: { title: string; text: PwCodeTextWithCommand }
  /** Read after a done step's title, as its mark is not. */
  stepDone: string
  /** Names the control that hides the guide. */
  hide: string
}

/** The guide stands until one of the reader's computers lets a session start
 *  from here. A computer listed but not answering may be one that does,
 *  asleep, so the guide waits for it rather than asking for a new one, and
 *  the menu says why it isn't answering. Its last step is never done while
 *  it shows. */
export function setupGuideShown(
  machines: readonly Pick<
    PwCodeStartMachine,
    'kind' | 'status' | 'remoteStart'
  >[]
): boolean {
  return !machines.some(
    m => isComputer(m) && (canStartHere(m) || isMachineDown(m))
  )
}

// A private-use character no message uses marks where the command goes, so one message keeps the sentence whole.
const COMMAND_MARK = String.fromCharCode(0xe000)

function withCommand(
  message: (command: string) => string
): PwCodeTextWithCommand {
  const text = message(COMMAND_MARK)
  const at = text.indexOf(COMMAND_MARK)
  if (at < 0) {
    return { before: text }
  }
  return {
    before: text.slice(0, at),
    command: RC_SETUP,
    after: text.slice(at + COMMAND_MARK.length),
  }
}

export function machineSetupGuide<M extends PwCodeStartMachine>(
  machines: readonly M[],
  t: Translate
): PwCodeSetupGuide {
  const computer = machines.find(m => isComputer(m) && isConnected(m))
  const steps: PwCodeSetupStep[] = [
    {
      key: 'connect',
      title: t('setup.connect'),
      state: computer ? 'done' : 'current',
      text: computer
        ? { before: t('setup.connected', { machine: computer.name }) }
        : withCommand(command => t('setup.connectHow', { command })),
    },
    {
      key: 'start',
      title: t('setup.start'),
      state: computer ? 'current' : 'pending',
      text: computer
        ? withCommand(command =>
            t('setup.startOff', { machine: computer.name, command })
          )
        : undefined,
    },
  ]
  return {
    title: t('setup.title'),
    progress: t('setup.progress', {
      done: computer ? 1 : 0,
      total: steps.length,
    }),
    steps,
    ceiling: {
      title: t('setup.ceilingTitle'),
      text: setupCeiling(computer, t),
    },
    stepDone: t('sandbox.stepDone'),
    hide: t('setup.hide'),
  }
}

/** The most a web session may do: on the connected computer as it reports
 *  it, else the default /rc setup starts on. */
function setupCeiling(
  machine: PwCodeStartMachine | undefined,
  t: Translate
): PwCodeTextWithCommand {
  const reported = machine?.remoteMaxPermissionMode
  if (machine && isNamedPermissionMode(reported)) {
    return withCommand(command =>
      t('setup.ceilingMachine', {
        machine: machine.name,
        mode: t(`permission.${reported}`),
        hint: t(`permission.hint.${reported}`),
        command,
      })
    )
  }
  return withCommand(command =>
    t('setup.ceilingDefault', {
      mode: t(`permission.${DEFAULT_REMOTE_CEILING}`),
      hint: t(`permission.hint.${DEFAULT_REMOTE_CEILING}`),
      command,
    })
  )
}
