import { useState } from 'react'
import type { PwCodeMachine } from './machine'
import { usePwCodeTranslations } from './messages'
import type { SessionGroup } from './sessionGroups'
import type { PwCodeStartDraft } from './unreadStart'

/** The group a new session starts in, and the reader's groups to pick from. */
export interface PwCodeStartGroup {
  groups: SessionGroup[]
  /** None until one is picked, and none on a machine whose pw predates groups. */
  group: SessionGroup | undefined
  /** Why the machine takes no group. */
  blocked: string | undefined
  pick: (id: string | null) => void
}

/** The group a new session starts in, picked from the reader's `groups`. */
export function useStartGroup(
  groups: SessionGroup[],
  machine: Pick<PwCodeMachine, 'name' | 'sessionGroups'> | undefined,
  draft?: Pick<PwCodeStartDraft, 'group'>
): PwCodeStartGroup {
  const t = usePwCodeTranslations('agents')
  const [picked, setPicked] = useState<string | null>(draft?.group ?? null)
  const blocked =
    machine && !machine.sessionGroups
      ? t('sidebar.groupsNeedUpdate', { machine: machine.name })
      : undefined
  return {
    groups,
    group: blocked ? undefined : groups.find(g => g.id === picked),
    blocked,
    pick: setPicked,
  }
}
