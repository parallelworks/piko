import {
  blockRules,
  isDeniedUrl,
  isHighRisk,
  siteHost,
  siteOf,
} from './blocking'
import { browserName } from './browser'
import { retryDelayMinutes } from './connection'
import { acceptsDialog, cdp, type Method } from './debugger'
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
    ['blob:https://example.com/0b6c-4f1e', false],
    ['blob:chrome-extension://abc/0b6c-4f1e', true],
    ['blob:null/0b6c-4f1e', true],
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
        { sites: ['https://bank.example'], tabIds: [7] },
      ])
    ).toEqual([
      {
        id: 1,
        priority: 1,
        action: { type: 'block' },
        condition: {
          requestDomains: ['bank.example', 'mail.example'],
          resourceTypes: [
            'main_frame',
            'sub_frame',
            'stylesheet',
            'script',
            'image',
            'font',
            'object',
            'xmlhttprequest',
            'ping',
            'csp_report',
            'media',
            'websocket',
            'webtransport',
            'webbundle',
            'other',
          ],
          tabIds: [4, 5],
        },
      },
    ])
  })
})

describe('siteHost', () => {
  it.each([
    ['Bank.Example', 'bank.example'],
    ['*.bank.example', 'bank.example'],
    ['bank.example.', 'bank.example'],
    ['bücher.example', 'xn--bcher-kva.example'],
    ['.', undefined],
    ['bank.example:8443', undefined],
    ['https://bank.example', undefined],
    ['bank.example/login', undefined],
    ['*', undefined],
    ['', undefined],
  ])('%s is %s', (site, want) => {
    expect(siteHost(site)).toBe(want)
  })
})

describe('siteOf', () => {
  it.each([
    ['https://Example.COM/login?next=/', 'example.com'],
    ['http://user:pw@bücher.example:8080/', 'xn--bcher-kva.example'],
    ['https://example.com./', 'example.com'],
    ['https://[::1]:8443/', '[::1]'],
    ['chrome://settings/', undefined],
    ['about:blank', undefined],
    ['javascript:alert(1)', undefined],
  ])('%s is on %s', (url, want) => {
    expect(siteOf(url)).toBe(want)
  })
})

describe('cdp', () => {
  it('refuses a DevTools method outside its list without calling the browser', async () => {
    await expect(cdp(1, 'Network.getResponseBody' as Method)).rejects.toThrow(
      "The extension doesn't call Network.getResponseBody."
    )
  })
})

describe('isDeniedUrl', () => {
  it.each([
    ['https://bank.example/login', true],
    ['https://www.bank.example/', true],
    ['https://BANK.example/', true],
    ['https://bank.example./', true],
    ['https://www.bank.example./', true],
    ['https://notbank.example/', false],
    ['https://bank.example.other/', false],
    ['about:blank', false],
  ])('%s is denied: %s', (url, want) => {
    expect(isDeniedUrl(url, ['Bank.Example'])).toBe(want)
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
  it('notifies only when a session needs input or finishes', () => {
    expect(
      (['working', 'needs_input', 'done', 'stopped'] as const).map(stateNotice)
    ).toEqual([undefined, 'piko needs your input', 'piko finished', undefined])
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
