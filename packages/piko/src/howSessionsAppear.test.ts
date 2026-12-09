import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import { howSessionsAppear } from './howSessionsAppear'
import type { PwCodeTranslator } from './messages'

describe('howSessionsAppear', () => {
  it('lists the commands that open a session to remote control', () => {
    const how = howSessionsAppear(
      createTranslator({
        locale: 'en',
        messages: { agents },
        namespace: 'agents',
      }) as unknown as PwCodeTranslator<'agents'>
    )
    expect(how.title).toBe('Sessions you open show up here')
    expect(how.steps).toEqual([
      {
        before: 'In a running pw code session, run',
        command: '/rc',
        after: 'and it is listed here within a few seconds.',
      },
      {
        before: 'Start a new session that is open from its first turn with',
        command: 'pw code --remote',
      },
      {
        before: 'To open every new session on a machine, run',
        command: '/rc setup',
        after: 'there and answer Yes when it asks about new sessions.',
      },
    ])
  })
})
