import { usePwCodeTranslations } from './messages'
import {
  listPullRequestsPreference,
  listResourceIconPreference,
  listResourceNamePreference,
  type PwCodePreferenceState,
  type ResourceNameDisplay,
} from './preferences'

const RESOURCE_NAME_DISPLAYS: readonly ResourceNameDisplay[] = [
  'auto',
  'always',
  'never',
]

export function isResourceNameDisplay(
  value: unknown
): value is ResourceNameDisplay {
  return RESOURCE_NAME_DISPLAYS.includes(value as ResourceNameDisplay)
}

/** The reader's preferences for what the session list shows, as a host's
 *  store holds them. */
export interface SessionListPreferences {
  resourceName: PwCodePreferenceState<ResourceNameDisplay>
  resourceIcon: PwCodePreferenceState<boolean>
  pullRequests: PwCodePreferenceState<boolean>
}

export interface SessionListChoices {
  resourceName: ResourceNameDisplay
  resourceIcon: boolean
  pullRequests: boolean
}

/** The reader's choices; a saved value that is no choice, such as one a newer
 *  client wrote, reads as its fallback. */
export function sessionListChoices({
  resourceName: [resourceName],
  resourceIcon: [resourceIcon],
  pullRequests: [pullRequests],
}: SessionListPreferences): SessionListChoices {
  return {
    resourceName: isResourceNameDisplay(resourceName)
      ? resourceName
      : listResourceNamePreference.fallback,
    resourceIcon:
      typeof resourceIcon === 'boolean'
        ? resourceIcon
        : listResourceIconPreference.fallback,
    pullRequests:
      typeof pullRequests === 'boolean'
        ? pullRequests
        : listPullRequestsPreference.fallback,
  }
}

/** What each row of the session list shows under its title. */
export interface SessionListDisplay {
  resourceName: boolean
  resourceIcon: boolean
  pullRequests: boolean
}

/** What the rows show, given whether the listed sessions run on more than
 *  one machine, which is when auto names each one's. */
export function sessionListDisplay(
  choices: SessionListChoices,
  multiMachine: boolean
): SessionListDisplay {
  return {
    resourceName:
      choices.resourceName === 'always' ||
      (choices.resourceName === 'auto' && multiMachine),
    resourceIcon: choices.resourceIcon,
    pullRequests: choices.pullRequests,
  }
}

interface ToggleSetting {
  label: string
  help: string
  value: boolean
  set: (on: boolean) => void
}

/** A settings screen for the session list: its words, each choice, and how to change it. */
export interface SessionListSettings {
  title: string
  description: string
  preview: {
    label: string
    /** Illustrative session titles for a preview of the list. */
    titles: readonly [string, string, string]
  }
  resourceIcon: ToggleSetting
  resourceName: {
    label: string
    help: string
    value: ResourceNameDisplay
    set: (value: ResourceNameDisplay) => void
    options: { value: ResourceNameDisplay; label: string }[]
  }
  pullRequests: ToggleSetting
}

export function useSessionListSettings(
  preferences: SessionListPreferences
): SessionListSettings {
  const t = usePwCodeTranslations('agents')
  const choices = sessionListChoices(preferences)
  return {
    title: t('listSettings.title'),
    description: t('listSettings.description'),
    preview: {
      label: t('listSettings.preview'),
      titles: [
        t('listSettings.previewTitles.first'),
        t('listSettings.previewTitles.second'),
        t('listSettings.previewTitles.third'),
      ],
    },
    resourceIcon: {
      label: t('listSettings.resourceIcon.label'),
      help: t('listSettings.resourceIcon.help'),
      value: choices.resourceIcon,
      set: preferences.resourceIcon[1],
    },
    resourceName: {
      label: t('listSettings.resourceName.label'),
      help: t('listSettings.resourceName.help'),
      value: choices.resourceName,
      set: preferences.resourceName[1],
      options: RESOURCE_NAME_DISPLAYS.map(value => ({
        value,
        label: t(`listSettings.resourceName.${value}`),
      })),
    },
    pullRequests: {
      label: t('listSettings.pullRequests.label'),
      help: t('listSettings.pullRequests.help'),
      value: choices.pullRequests,
      set: preferences.pullRequests[1],
    },
  }
}
