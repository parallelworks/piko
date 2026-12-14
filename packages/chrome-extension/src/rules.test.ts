import { blockRules, isHighRisk } from './blocking'
import { browserName } from './browser'
import { retryDelayMinutes } from './connection'
import { acceptsDialog } from './debugger'
import { groupTitle, isNewTabUrl, pickColor } from './groups'
import { indicatorText } from './messages'
import { stateNotice } from './notify'
import { pageError } from './tools'

describe('retryDelayMinutes', () => {
  it('waits half a minute, then a minute at most', () => {
    expect([1, 2, 3, 10].map(retryDelayMinutes)).toEqual([0.5, 1, 1, 1])
  })
})

describe('groupTitle', () => {
  it('names the session and its state', () => {
    expect(groupTitle('fix login', 'needs_input')).toBe(
      'fix login · needs input'
    )
  })
})

describe('pickColor', () => {
  it('takes the first color no other group has', () => {
    expect(pickColor(new Set(['blue', 'green']), 's1')).toBe('purple')
  })

  it('picks the same color for a session when every color is taken', () => {
    const all = new Set([
      'blue',
      'green',
      'purple',
      'orange',
      'cyan',
      'pink',
      'yellow',
      'red',
      'grey',
    ])
    expect(pickColor(all, 'session-a')).toBe(pickColor(all, 'session-a'))
  })
})

describe('isNewTabUrl', () => {
  it.each([
    ['', true],
    ['chrome://newtab/', true],
    ['about:blank', true],
    ['https://example.com/', false],
  ])('%s is a new tab: %s', (url, want) => {
    expect(isNewTabUrl(url)).toBe(want)
  })
})

describe('isHighRisk', () => {
  it.each([
    ['chrome://settings/passwords', true],
    ['chrome-extension://abc/options.html', true],
    ['file:///Users/me/.ssh/id_ed25519', true],
    ['view-source:https://example.com/', true],
    ['https://example.com/', false],
    ['http://localhost:3000/', false],
    ['chrome://newtab/', false],
  ])('%s is high risk: %s', (url, want) => {
    expect(isHighRisk(url)).toBe(want)
  })
})

describe('blockRules', () => {
  it('blocks a session’s denied sites and their subdomains in its tabs only', () => {
    expect(
      blockRules([
        {
          sites: ['*.bank.example', 'bank.example', 'mail.example'],
          tabIds: [4, 5],
        },
        { sites: [], tabIds: [6] },
        { sites: ['other.example'], tabIds: [] },
      ])
    ).toEqual([
      {
        id: 1,
        priority: 1,
        action: { type: 'block' },
        condition: {
          requestDomains: ['bank.example', 'mail.example'],
          resourceTypes: ['main_frame', 'sub_frame'],
          tabIds: [4, 5],
        },
      },
    ])
  })
})

describe('browserName', () => {
  it.each([
    [
      [
        { brand: 'Not=A?Brand' },
        { brand: 'Chromium' },
        { brand: 'Google Chrome' },
      ],
      'Google Chrome',
    ],
    [
      [{ brand: 'Brave' }, { brand: 'Chromium' }, { brand: 'Not A;Brand' }],
      'Brave',
    ],
    [[{ brand: 'Chromium' }, { brand: 'Not_A Brand' }], 'Chromium'],
    [undefined, 'Chromium'],
  ])('%j is %s', (brands, want) => {
    expect(browserName(brands)).toBe(want)
  })
})

describe('acceptsDialog', () => {
  it('accepts dialogs that inform and dismisses those that ask', () => {
    expect(
      ['alert', 'beforeunload', 'confirm', 'prompt'].map(acceptsDialog)
    ).toEqual([true, true, false, false])
  })
})

describe('stateNotice', () => {
  it('notifies when a session needs input or finishes, once', () => {
    expect(stateNotice('needs_input', 'working')).toBe('piko needs your input')
    expect(stateNotice('done', 'working')).toBe('piko finished')
    expect(stateNotice('done', 'done')).toBeUndefined()
    expect(stateNotice('working', 'needs_input')).toBeUndefined()
  })
})

describe('indicatorText', () => {
  it('says what piko is doing on the page', () => {
    expect(indicatorText('working')).toBe('piko is working here')
    expect(indicatorText('stopped')).toBe('piko stopped')
  })
})

describe('pageError', () => {
  it('names piko’s rules when they blocked the page', () => {
    expect(pageError('net::ERR_BLOCKED_BY_CLIENT')).toBe(
      "piko's rules deny this site, so the browser didn't load it."
    )
    expect(pageError('net::ERR_NAME_NOT_RESOLVED')).toBe(
      "The page didn't load: net::ERR_NAME_NOT_RESOLVED."
    )
  })
})
