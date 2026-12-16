import { Logs, redactUrl } from './logs'

function request(id: string, url: string, method = 'GET') {
  return { requestId: id, request: { url, method }, type: 'Fetch' }
}

describe('redactUrl', () => {
  it.each([
    [
      'https://user:pw@api.example/v1?q=shoes&access_token=abc&apiKey=k#frag',
      'https://api.example/v1?q=shoes&access_token=REDACTED&apiKey=REDACTED',
    ],
    [
      'https://example.com/cb?code=123&state=x&X-Amz-Signature=s',
      'https://example.com/cb?code=REDACTED&state=x&X-Amz-Signature=REDACTED',
    ],
    ['https://example.com/plain', 'https://example.com/plain'],
  ])('%s', (url, want) => {
    expect(redactUrl(url)).toBe(want)
  })
})

describe('Logs', () => {
  it('lists console messages and errors, filtered and limited', () => {
    const logs = new Logs()
    logs.watch(1, 'example.com')
    logs.record(1, 'Runtime.consoleAPICalled', {
      type: 'log',
      args: [
        { type: 'string', value: '[app] ready' },
        { type: 'number', value: 2 },
      ],
    })
    logs.record(1, 'Runtime.exceptionThrown', {
      exceptionDetails: {
        text: 'Uncaught',
        exception: { description: 'TypeError: x is undefined' },
      },
    })
    logs.record(1, 'Log.entryAdded', {
      entry: {
        level: 'error',
        text: 'Failed to load resource',
        url: 'https://example.com/a?token=t',
      },
    })
    expect(logs.console(1, 'example.com', {})).toBe(
      [
        '[log] [app] ready 2',
        '[error] TypeError: x is undefined',
        '[error] Failed to load resource (https://example.com/a?token=REDACTED)',
      ].join('\n')
    )
    expect(logs.console(1, 'example.com', { pattern: '\\[app\\]' })).toBe(
      '[log] [app] ready 2'
    )
    expect(logs.console(1, 'example.com', { onlyErrors: true, limit: 1 })).toBe(
      '(The last 1 of 2.)\n[error] Failed to load resource (https://example.com/a?token=REDACTED)'
    )
  })

  it('lists requests with their outcome, and redirects as hops', () => {
    const logs = new Logs()
    logs.watch(1, 'example.com')
    logs.record(
      1,
      'Network.requestWillBeSent',
      request('1', 'https://example.com/old')
    )
    logs.record(1, 'Network.requestWillBeSent', {
      ...request('1', 'https://example.com/new?session=s'),
      redirectResponse: { status: 302 },
    })
    logs.record(1, 'Network.responseReceived', {
      requestId: '1',
      response: { status: 200 },
    })
    logs.record(
      1,
      'Network.requestWillBeSent',
      request('2', 'https://cdn.example/x', 'POST')
    )
    logs.record(1, 'Network.loadingFailed', {
      requestId: '2',
      errorText: 'net::ERR_FAILED',
    })
    logs.record(
      1,
      'Network.requestWillBeSent',
      request('3', 'https://example.com/slow')
    )
    expect(logs.network(1, 'example.com', {})).toBe(
      [
        'GET 302 Fetch https://example.com/old',
        'GET 200 Fetch https://example.com/new?session=REDACTED',
        'POST failed (net::ERR_FAILED) Fetch https://cdn.example/x',
        'GET pending Fetch https://example.com/slow',
      ].join('\n')
    )
    expect(
      logs.network(1, 'example.com', { urlPattern: 'cdn', clear: true })
    ).toBe('POST failed (net::ERR_FAILED) Fetch https://cdn.example/x')
    expect(logs.network(1, 'example.com', {})).toBe(
      'No network requests since piko began to watch tab 1 on example.com.'
    )
  })

  it('starts over when the page moves to another site, and never shows another site', () => {
    const logs = new Logs()
    logs.watch(1, 'example.com')
    logs.record(1, 'Runtime.consoleAPICalled', {
      type: 'log',
      args: [{ value: 'from example' }],
    })
    logs.record(1, 'Page.frameNavigated', {
      frame: { parentId: 'top', url: 'https://ads.example/' },
    })
    expect(logs.console(1, 'example.com', {})).toBe('[log] from example')
    expect(logs.console(1, 'other.example', {})).toBe(
      'No console messages since piko began to watch tab 1 on other.example.'
    )
    logs.record(1, 'Page.frameNavigated', {
      frame: { url: 'https://other.example/' },
    })
    logs.record(1, 'Runtime.consoleAPICalled', {
      type: 'log',
      args: [{ value: 'from other' }],
    })
    expect(logs.console(1, 'other.example', {})).toBe('[log] from other')
    expect(logs.console(1, 'example.com', {})).toBe(
      'No console messages since piko began to watch tab 1 on example.com.'
    )
  })

  it('keeps the request that loaded the page on another site', () => {
    const logs = new Logs()
    logs.watch(1, 'example.com')
    logs.record(1, 'Network.requestWillBeSent', {
      ...request('2', 'https://example.com/api'),
      loaderId: 'old',
    })
    logs.record(1, 'Network.requestWillBeSent', {
      ...request('3', 'https://other.example/'),
      loaderId: 'new',
      type: 'Document',
    })
    logs.record(1, 'Network.responseReceived', {
      requestId: '3',
      response: { status: 500 },
    })
    logs.record(1, 'Page.frameNavigated', {
      frame: { url: 'https://other.example/', loaderId: 'new' },
    })
    expect(logs.network(1, 'other.example', {})).toBe(
      'GET 500 Document https://other.example/'
    )
  })

  it('names a log by the page that a move went to before piko watched the tab', () => {
    const logs = new Logs()
    logs.record(1, 'Page.frameNavigated', {
      frame: { url: 'https://other.example/' },
    })
    logs.watch(1, 'example.com')
    logs.record(1, 'Runtime.consoleAPICalled', {
      type: 'log',
      args: [{ value: 'from other' }],
    })
    expect(logs.console(1, 'example.com', {})).toBe(
      'No console messages since piko began to watch tab 1 on example.com.'
    )
    expect(logs.console(1, 'other.example', {})).toBe('[log] from other')
  })

  it('hides secrets in the URLs that a message names', () => {
    const logs = new Logs()
    logs.watch(1, 'example.com')
    logs.record(1, 'Runtime.exceptionThrown', {
      exceptionDetails: {
        text: 'Uncaught',
        exception: {
          description:
            'Error: no\n    at https://example.com/app.js?sig=abc:1:2',
        },
      },
    })
    expect(logs.console(1, 'example.com', {})).toBe(
      '[error] Error: no\n    at https://example.com/app.js?sig=REDACTED'
    )
  })

  it('refuses a pattern that is not a regular expression', () => {
    const logs = new Logs()
    expect(() => logs.console(1, 'example.com', { pattern: '(' })).toThrow(
      "pattern isn't a regular expression"
    )
  })
})
