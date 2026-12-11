// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { type ReactNode, useState } from 'react'
import { IntlProvider } from 'use-intl'
import en from './locales/en'
import {
  listPullRequestsPreference,
  listResourceIconPreference,
  listResourceNamePreference,
  type ResourceNameDisplay,
} from './preferences'
import {
  type SessionListPreferences,
  sessionListChoices,
  sessionListDisplay,
  useSessionListSettings,
} from './sessionListDisplay'

const noop = () => {}

function saved(
  resourceName: unknown,
  resourceIcon: unknown,
  pullRequests: unknown
): SessionListPreferences {
  return {
    resourceName: [resourceName as ResourceNameDisplay, noop],
    resourceIcon: [resourceIcon as boolean, noop],
    pullRequests: [pullRequests as boolean, noop],
  }
}

describe('the session list preferences', () => {
  it('are kept under their own keys, with names on auto, no icons and pull requests shown', () => {
    expect(
      [
        listResourceNamePreference,
        listResourceIconPreference,
        listPullRequestsPreference,
      ].map(p => [p.key, p.fallback])
    ).toEqual([
      ['agents:listResourceName', 'auto'],
      ['agents:listResourceIcon', false],
      ['agents:listPullRequests', true],
    ])
  })

  it('read a saved value that is no choice as the fallback', () => {
    expect(sessionListChoices(saved('sometimes', 'yes', null))).toEqual({
      resourceName: 'auto',
      resourceIcon: false,
      pullRequests: true,
    })
    expect(sessionListChoices(saved('never', true, false))).toEqual({
      resourceName: 'never',
      resourceIcon: true,
      pullRequests: false,
    })
  })
})

describe('sessionListDisplay', () => {
  const choices = (resourceName: ResourceNameDisplay) => ({
    resourceName,
    resourceIcon: false,
    pullRequests: true,
  })

  it('names the resource on auto only while the sessions run on more than one', () => {
    expect(sessionListDisplay(choices('auto'), true).resourceName).toBe(true)
    expect(sessionListDisplay(choices('auto'), false).resourceName).toBe(false)
  })

  it('names it always or never whatever the sessions run on', () => {
    expect(sessionListDisplay(choices('always'), false).resourceName).toBe(true)
    expect(sessionListDisplay(choices('never'), true).resourceName).toBe(false)
  })

  it('draws the icon and the pull requests as chosen, apart from the name', () => {
    expect(
      sessionListDisplay(
        { resourceName: 'never', resourceIcon: true, pullRequests: false },
        false
      )
    ).toEqual({ resourceName: false, resourceIcon: true, pullRequests: false })
  })
})

function useStoredSettings() {
  return useSessionListSettings({
    resourceName: useState<ResourceNameDisplay>('auto'),
    resourceIcon: useState(false),
    pullRequests: useState(true),
  })
}

describe('useSessionListSettings', () => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale='en' timeZone='UTC' messages={en}>
      {children}
    </IntlProvider>
  )

  it('offers each choice in words, and saves a change through its preference', () => {
    const { result } = renderHook(useStoredSettings, { wrapper })
    expect(result.current.resourceName.options).toEqual([
      { value: 'auto', label: 'Auto' },
      { value: 'always', label: 'Always' },
      { value: 'never', label: 'Never' },
    ])
    expect(result.current.resourceIcon.label).toBe('Resource icons')

    act(() => {
      result.current.resourceName.set('never')
      result.current.resourceIcon.set(true)
      result.current.pullRequests.set(false)
    })

    expect(result.current.resourceName.value).toBe('never')
    expect(result.current.resourceIcon.value).toBe(true)
    expect(result.current.pullRequests.value).toBe(false)
  })
})
