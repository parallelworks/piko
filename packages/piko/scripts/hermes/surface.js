// The Metro entry scripts/verify-hermes.mjs bundles. It calls the package's
// public surface, and what that reaches in luxon, use-intl and
// @parallelworks/ui, and prints one line per call, so a run on Hermes can be
// held to a run on Node. Everything loads through import() so the host's
// polyfills, when asked for, load first.
if (globalThis.__pwCodeHostSetup) {
  require('./hostSetup.js')
}

const NOW = Date.UTC(2026, 10, 14, 18, 0, 0)
const TIME_ZONE = 'America/Chicago'
const LOCALES = ['en', 'es', 'ja', 'ko', 'zh']
const ASSET = 'aaaabbbb-cccc-4ddd-8eee-ffff00001111'

const emit = call => globalThis.print(`@@${JSON.stringify(call)}`)
const errorText = error =>
  `${error?.name ?? 'Error'}: ${error?.message ?? error}`

function run(owner, call, fn) {
  try {
    const value = fn()
    emit({
      call,
      owner,
      value: typeof value === 'string' ? value : JSON.stringify(value),
    })
  } catch (error) {
    emit({ call, owner, error: errorText(error) })
  }
}

async function load(owner, importer) {
  try {
    const module = await importer()
    emit({ call: `import ${owner}`, owner, value: 'loaded' })
    return module
  } catch (error) {
    emit({ call: `import ${owner}`, owner, error: errorText(error) })
    return undefined
  }
}

const catalogs = {
  en: {
    agents: require('@parallelworks/piko/locales/en/agents.json'),
    agentTranscript: require('@parallelworks/piko/locales/en/agentTranscript.json'),
  },
  es: {
    agents: require('@parallelworks/piko/locales/es/agents.json'),
    agentTranscript: require('@parallelworks/piko/locales/es/agentTranscript.json'),
  },
  ja: {
    agents: require('@parallelworks/piko/locales/ja/agents.json'),
    agentTranscript: require('@parallelworks/piko/locales/ja/agentTranscript.json'),
  },
  ko: {
    agents: require('@parallelworks/piko/locales/ko/agents.json'),
    agentTranscript: require('@parallelworks/piko/locales/ko/agentTranscript.json'),
  },
  zh: {
    agents: require('@parallelworks/piko/locales/zh/agents.json'),
    agentTranscript: require('@parallelworks/piko/locales/zh/agentTranscript.json'),
  },
}

function flatten(messages, prefix = '', into = {}) {
  for (const [key, value] of Object.entries(messages)) {
    const path = prefix ? `${prefix}.${key}` : key
    if (typeof value === 'string') {
      into[path] = value
    } else {
      flatten(value, path, into)
    }
  }
  return into
}

// The ICU parser's element types: 1 argument, 2 number, 3 date, 4 time,
// 5 select, 6 plural, 8 tag.
function argumentsOf(elements, into = { kinds: {}, options: {}, tags: [] }) {
  for (const element of elements) {
    const kind = {
      1: 'text',
      2: 'number',
      3: 'date',
      4: 'date',
      5: 'select',
      6: 'plural',
    }[element.type]
    if (kind && (kind !== 'text' || !into.kinds[element.value])) {
      into.kinds[element.value] = kind
    }
    if (element.type === 5) {
      into.options[element.value] = Object.keys(element.options)
    }
    if (element.type === 5 || element.type === 6) {
      for (const option of Object.values(element.options)) {
        argumentsOf(option.value, into)
      }
    }
    if (element.type === 8) {
      into.tags.push(element.value)
      argumentsOf(element.children, into)
    }
  }
  return into
}

function messageValues({ kinds, options, tags }, n) {
  const values = {}
  for (const [name, kind] of Object.entries(kinds)) {
    values[name] = {
      number: n,
      plural: n,
      date: new Date(NOW),
      select: options[name]?.find(option => option !== 'other') ?? 'other',
      text: `<${name}>`,
    }[kind]
  }
  for (const tag of tags) {
    values[tag] = chunks => `<${tag}>${chunks}</${tag}>`
  }
  return values
}

function callMessages(useIntl, parser) {
  const english = flatten(catalogs.en)
  for (const locale of LOCALES) {
    const messages = flatten(catalogs[locale])
    let formatError
    const t = useIntl.createTranslator({
      locale,
      messages: catalogs[locale],
      timeZone: TIME_ZONE,
      onError: error => {
        formatError = error
      },
    })
    for (const key of Object.keys(english)) {
      const args = argumentsOf(parser.parse(messages[key] ?? english[key]))
      const kinds = Object.values(args.kinds)
      if (kinds.every(kind => kind === 'text')) {
        continue
      }
      for (const n of kinds.includes('plural') ? [0, 1, 2, 5, 21, 1234] : [3]) {
        run('use-intl', `message ${locale} ${key} n=${n}`, () => {
          formatError = undefined
          const values = messageValues(args, n)
          const text = args.tags.length ? t.markup(key, values) : t(key, values)
          if (formatError) {
            throw formatError
          }
          return text
        })
      }
    }
  }
}

function callLuxon({ DateTime, Duration }) {
  run('luxon', 'luxon fromISO().toMillis()', () =>
    DateTime.fromISO('2026-11-14T15:30:00.123Z').toMillis()
  )
  run('luxon', 'luxon fromISO(setZone).toUTC().toFormat()', () =>
    DateTime.fromISO('2026-11-14T09:30:00-06:00', { setZone: true })
      .toUTC()
      .toFormat("yyyy-MM-dd'T'HH:mm:ss")
  )
  run('luxon', 'luxon diff().as(milliseconds)', () =>
    DateTime.fromISO('2026-11-14T15:30:05.250Z')
      .diff(DateTime.fromISO('2026-11-14T15:30:00Z'))
      .as('milliseconds')
  )
  run('luxon', 'luxon now().toISO()', () => DateTime.now().toISO())
  run(
    'luxon',
    'luxon startOf(day).diff(days)',
    () =>
      DateTime.now()
        .startOf('day')
        .diff(DateTime.fromMillis(NOW - 3 * 86_400_000).startOf('day'), 'days')
        .days
  )
  run(
    'luxon',
    'luxon diffNow(minutes)',
    () => DateTime.fromMillis(NOW + 330_000).diffNow('minutes').minutes
  )
  run('luxon', 'luxon toJSDate()', () =>
    DateTime.fromISO('2026-11-14T15:30:00Z').toJSDate().toISOString()
  )
  for (const locale of LOCALES) {
    run('luxon', `luxon ${locale} Duration.toHuman(narrow)`, () =>
      Duration.fromObject(
        { hours: 1, minutes: 2, seconds: 5 },
        { locale }
      ).toHuman({ unitDisplay: 'narrow' })
    )
  }
}

function callFormatters(ui) {
  for (const locale of LOCALES) {
    for (const ms of [0, 45_000, 300_000, 3_725_000, 90_061_000]) {
      run('@parallelworks/ui/headless', `formatDuration ${locale} ${ms}`, () =>
        ui.formatDuration(ms, locale)
      )
    }
  }
}

function callPackage(code, useIntl, urls) {
  const owner = '@parallelworks/piko'
  const sources = [
    `https://github.com/user-attachments/assets/${ASSET}`,
    `HTTPS://GitHub.com/user-attachments/assets/${ASSET}`,
    `https://github.com/user-attachments/assets/${ASSET}?raw=1#x`,
    `https://github.com.evil.example/user-attachments/assets/${ASSET}`,
    `https://evil.example/user-attachments/assets/${ASSET}?@github.com`,
    `/user-attachments/assets/${ASSET}`,
    '',
  ]
  for (const [name, URL] of Object.entries(urls)) {
    const previous = globalThis.URL
    globalThis.URL = URL
    for (const source of sources) {
      run(
        owner,
        `githubAttachmentAsset ${name} URL ${JSON.stringify(source)}`,
        () => code.githubAttachmentAsset(source) ?? null
      )
    }
    globalThis.URL = previous
  }
  run(owner, 'sessionImageUrl', () => code.sessionImageUrl('m/1', 's', 'r 1'))
  run(owner, 'pullRequestLabel', () => [
    code.pullRequestLabel('https://github.com/parallelworks/core/pull/23958'),
    code.pullRequestLabel(
      'https://gitlab.com/group/sub/project/-/merge_requests/7'
    ),
    code.pastedPullRequestLabel(' https://github.com/a/b/pull/1 '),
  ])
  run(owner, 'pullRequestTone', () =>
    ['open', 'draft', 'merged', 'closed'].map(code.pullRequestTone)
  )
  run(owner, 'nameToSave', () =>
    ['  Cookie fix  ', '   '].map(name => code.nameToSave(name) ?? null)
  )
  run(owner, 'sessionSearchScore', () =>
    [
      'https://GitHub.com/ParallelWorks/Core/pull/23444#issuecomment-1',
      '23445',
      '2344',
      'link',
    ].map(search =>
      code.sessionSearchScore(
        {
          value: 'Links mac-studio parallelworks/core#23444',
          keywords: ['Retry 4 times'],
        },
        search,
        () => 0.5
      )
    )
  )
  run(owner, 'sessionStatusVariant', () =>
    ['idle', 'running', 'awaiting_approval', 'live_elsewhere'].map(
      code.sessionStatusVariant
    )
  )
  run(owner, 'newestFirst', () =>
    code
      .newestFirst([
        { id: 'a', updatedAt: '2026-11-14T15:30:00Z' },
        { id: 'b', updatedAt: '2026-11-14T15:31:00.5-06:00' },
        { id: 'c', updatedAt: '2026-11-14T15:30:00.000001Z' },
      ])
      .map(session => session.id)
  )
  for (const locale of LOCALES) {
    const t = useIntl.createTranslator({
      locale,
      messages: catalogs[locale],
      namespace: 'agents',
      timeZone: TIME_ZONE,
    })
    run(owner, `sessionStatusText ${locale}`, () =>
      [
        { status: 'idle' },
        { status: 'running' },
        {
          status: 'awaiting_approval',
          approvals: [{ kind: 'tool' }, { kind: 'ask' }],
        },
        { status: 'live_elsewhere', liveHost: 'hpc-01' },
      ].map(session => code.sessionStatusText(session, t))
    )
    run(owner, `sessionLabel ${locale}`, () =>
      code.sessionLabel({ machineId: 'm', id: 's' }, t)
    )
    run(owner, `sessionLinkNotice ${locale}`, () => [
      code.sessionLinkNotice('resolving', 's1', t),
      code.sessionLinkNotice('missing', 's1', t),
      code.sessionLinkNotice(null, undefined, t),
    ])
    run(owner, `shortlistMark ${locale}`, () =>
      [
        [{ status: 'running' }, { status: 'connected' }],
        [{ status: 'idle', liveHost: 'hpc-01' }, { status: 'connected' }],
        [{ status: 'idle' }, { status: 'connected' }],
        [{ status: 'running' }, { status: 'no_daemon' }],
      ].map(([session, machine]) => code.shortlistMark(session, machine, t))
    )
    run(owner, `startCommands ${locale}`, () =>
      code.startCommands(
        { commands: [{ name: 'review', description: 'Review' }] },
        { claudeInstalled: true, claudeCodeAllowed: true },
        t
      )
    )
    run(owner, `machineChip ${locale}`, () => [
      code.machineChip(undefined, t),
      code.machineChip({ name: 'mac-studio' }, t),
      code.machineChip(undefined, t, true),
    ])
    run(owner, `goalElapsed ${locale}`, () =>
      [0, 59_999, 60_000, 2_762_999, 3_725_000, 90_061_000].flatMap(ms => [
        code.goalElapsed(ms, 'chip', locale),
        code.goalElapsed(ms, 'panel', locale),
      ])
    )
    const format = useIntl.createFormatter({ locale, timeZone: TIME_ZONE })
    run(owner, `goalFacts ${locale}`, () =>
      [
        { turns: 3, tokens: 1_240_000 },
        { turns: 1, tokens: 987 },
        { turns: 21, tokens: 12_345 },
        {},
      ].map(goal =>
        code.goalFacts(
          code.goalElapsed(2_762_000, 'panel', locale),
          goal,
          t,
          format
        )
      )
    )
  }

  const dev = {
    path: '/home/ana/dev',
    home: '/home/ana',
    entries: [{ name: '.cache' }, { name: 'core', repository: true }],
  }
  const recents = [{ path: '/srv/app', name: 'app' }]
  run(owner, 'visibleFolders', () =>
    [false, true].map(shown => code.visibleFolders(dev, shown))
  )
  run(owner, 'browseStart', () => [
    code.browseStart('/home/ana/dev/co', dev),
    code.browseStart('/scratch/run/', undefined),
    code.browseStart('~/run/', undefined),
  ])
  run(owner, 'pickedOnClose', () =>
    [
      { typed: '~/dev/', home: '/home/ana', edited: true },
      { typed: '/srv/app/', home: undefined, edited: true },
      { typed: '/scratch', home: undefined, edited: false },
      { typed: 'dev', home: '/home/ana', edited: true },
    ].map(left => code.pickedOnClose(left, '/srv/app'))
  )
  for (const locale of LOCALES) {
    const t = useIntl.createTranslator({
      locale,
      messages: catalogs[locale],
      namespace: 'agents',
      timeZone: TIME_ZONE,
    })
    const describeError = error => `refused ${error.code}`
    run(owner, `directoryChip ${locale}`, () => [
      code.directoryChip('', t),
      code.directoryChip('/home/ana/dev', t),
    ])
    run(owner, `pathSections ${locale}`, () =>
      [
        ['/home/ana/dev/', true],
        ['co', false],
        ['r', false],
        ['/scratch/', false],
      ].map(([typed, untouched]) => {
        const listing = typed === '/scratch/' ? undefined : dev
        const { rows } = code.pathCompletions({
          typed,
          untouched,
          listing,
          recents,
        })
        return code.pathSections(rows, { typed, untouched }, t)
      })
    )
    run(owner, `pathNote ${locale}`, () =>
      [
        { listable: false },
        { loading: true },
        {
          typed: '/scratch/',
          listing: undefined,
          error: { code: 'agents_workspace_invalid' },
        },
        { listing: undefined, error: { code: 'agents_unreachable' } },
        { listing: undefined },
        { cut: true },
        { typed: '/home/ana/dev/zzz' },
        { listing: { path: '/home/ana/dev', entries: [] } },
        {},
      ].map(over => {
        const typed = over.typed ?? '/home/ana/dev/'
        const listing = 'listing' in over ? over.listing : dev
        const { rows, cut } = code.pathCompletions({
          typed,
          untouched: false,
          listing,
          recents,
        })
        return code.pathNote(
          {
            typed,
            listable: true,
            loading: false,
            error: undefined,
            listing,
            rows,
            cut,
            ...over,
          },
          t,
          describeError
        )
      })
    )
  }
  run(owner, 'startControls', () => [
    code.startControls({ status: 'connected', remoteStart: true }, true),
    code.startControls(undefined, false),
  ])
  run(owner, 'newSessionDraftKey', () => code.newSessionDraftKey('carol'))
  run(owner, 'sessionModel', () => [
    code.sessionModel({ model: 'claude-code/sonnet' }, { model: 'gpt-5' }),
    code.sessionModel({}, { model: 'gpt-5' }),
    code.sessionModel(null, undefined) ?? null,
  ])

  const history = [
    { kind: 'user', text: 'Fix the build', turnId: 't1' },
    { kind: 'thinking', text: 'Looking at it', turnId: 't1', durationMs: 4200 },
    { kind: 'assistant', text: 'Running the tests.', turnId: 't1' },
    {
      kind: 'tool_call',
      toolName: 'Bash',
      toolArgs: '{"command":"pnpm test"}',
      callId: 'c1',
      turnId: 't1',
    },
    { kind: 'tool_result', text: 'ok\n12 passed', callId: 'c1', turnId: 't1' },
    {
      kind: 'tool_call',
      toolName: 'Read',
      toolArgs: '{"file_path":"/a/b.ts"}',
      callId: 'c2',
      turnId: 't1',
    },
    {
      kind: 'tool_result',
      text: '1\tconst a = 1\n2\tconst b = 2',
      callId: 'c2',
      turnId: 't1',
    },
    { kind: 'notice', text: 'Model switched' },
    { kind: 'warning', text: 'Slow network' },
    {
      kind: 'turn_end',
      turnId: 't1',
      turnEnd: { durationMs: 83_000, endedAt: '2026-11-14T17:58:00Z' },
    },
    { kind: 'compaction', text: 'Summary of the conversation' },
    { kind: 'recap', text: 'While you were away, tests passed.' },
  ]
  run(owner, 'historyToMessages', () => code.historyToMessages(history, {}))
  run(
    owner,
    'initialTranscript',
    () =>
      code.initialTranscript({ status: 'idle', history, lastSeq: 12 }).messages
  )
  run(owner, 'applyStreamEvent', () => {
    let state = code.initialTranscript({
      status: 'idle',
      history: [],
      lastSeq: 0,
    })
    const effects = []
    const frames = [
      { type: 'user_message', content: 'hello', turnId: 't2' },
      { type: 'turn_start', turnId: 't2' },
      { type: 'reasoning', content: 'thinking…' },
      { type: 'chunk', content: 'Hi! ' },
      {
        type: 'tool_start',
        callId: 'c3',
        name: 'Bash',
        args: '{"command":"ls"}',
      },
      { type: 'tool_end', callId: 'c3', result: 'a\nb\nc' },
      { type: 'chunk', content: 'Done.' },
      { type: 'usage_limit_wait', resumeAt: '2026-11-14T21:30:00Z' },
      {
        type: 'done',
        turnId: 't2',
        turnEnd: { durationMs: 5000, endedAt: '2026-11-14T17:59:00Z' },
      },
    ]
    for (const [i, frame] of frames.entries()) {
      const next = code.applyStreamEvent(state, { seq: i + 1, ...frame })
      state = next.state
      effects.push(...next.effects)
    }
    return {
      messages: state.messages,
      streaming: state.streaming,
      cursor: state.cursor,
      effects,
    }
  })
}

async function callStopTurn(code) {
  const owner = '@parallelworks/piko'
  const steps = []
  try {
    for (const available of [true, false]) {
      const failure = await code.stopTurn(
        {
          recall: { available },
          turn: { stop: async () => steps.push(`stop ${available}`) },
        },
        async () => steps.push(`take back ${available}`)
      )
      steps.push(failure?.message ?? 'no failure')
    }
    const failure = await code.stopTurn(
      {
        recall: { available: true },
        turn: { stop: async () => steps.push('stop after failure') },
      },
      async () => {
        throw new Error('no box')
      }
    )
    steps.push(failure?.message ?? 'no failure')
  } catch (error) {
    emit({ call: 'stopTurn', owner, error: errorText(error) })
    return
  }
  run(owner, 'stopTurn', () => steps)
}

// A real openapi-fetch client over the Request, Response, Headers and FormData
// a React Native host installs, with a fetch that answers here.
async function callApiClient(code) {
  const owner = '@parallelworks/piko'
  const base = 'https://pw.test'
  const replies = [
    {
      status: 200,
      body: {
        path: '/home/ana/dev',
        home: '/home/ana',
        entries: [{ name: 'core', repository: true }, { name: 'notes' }],
      },
    },
    { status: 200, body: { queued: false, turnId: 't1' } },
    {
      status: 409,
      body: {
        error: 'Conflict',
        message: 'That question was answered already',
        code: 'conflict',
      },
    },
  ]
  const offline = new TypeError('Network request failed')
  const steps = []
  try {
    await import('react-native/Libraries/Core/setUpXHR')
    const { default: createClient } = await import('openapi-fetch')
    const fetch = async request => {
      const [path, query = ''] = request.url.slice(base.length).split('?')
      const text = await request.text()
      steps.push({
        method: request.method,
        path,
        query,
        type: request.headers.get('Content-Type'),
        body: text ? JSON.parse(text) : null,
      })
      const reply = replies.shift()
      if (!reply) {
        throw offline
      }
      return new Response(JSON.stringify(reply.body), {
        status: reply.status,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    const api = code.createPwCodeApi(createClient({ baseUrl: base, fetch }))
    const result = ({ data, error, response }) => ({
      data,
      error,
      status: response.status,
    })
    // answerApproval resolves to what it caught, which prints alike on both
    // engines: any error but the one fetch threw fails the call.
    const answered = answer => {
      if (answer === offline) {
        return errorText(answer)
      }
      if (answer instanceof Error) {
        throw answer
      }
      return answer
    }
    steps.push(result(await api.listDirectories('mac studio', '~/dev', 'co')))
    steps.push(
      result(
        await api.sendMessage('mac studio', 's/1', { text: 'Öffnen 認証 🎉' })
      )
    )
    steps.push(
      answered(
        await api.answerApproval('mac studio', 's1', 'a1', {
          kind: 'confirm',
          allowed: false,
          denyMessage: 'Not yet',
        })
      )
    )
    steps.push(
      answered(
        await api.answerApproval('mac studio', 's1', 'a2', {
          kind: 'confirm',
          allowed: true,
        })
      )
    )
  } catch (error) {
    emit({ call: 'createPwCodeApi', owner, error: errorText(error) })
    return
  }
  run(owner, 'createPwCodeApi', () => steps)
}

const iso = ms => new Date(ms).toISOString()

const HOOKS = {
  useGoalNotice: [
    code => code.useGoalNotice(),
    notice => [
      notice({
        outcome: 'achieved',
        elapsedMs: 3_725_000,
        turns: 3,
        tokens: 12_345,
      }),
      notice({ outcome: 'achieved', elapsedMs: 45_000, turns: 1, tokens: 987 }),
      notice({ resumeAt: '2026-11-14T21:30:00Z' }),
      notice({ err: 'boom' }),
      notice({}),
    ],
  ],
  useResumeTime: [
    code => code.useResumeTime(),
    resumeTime => resumeTime('2026-11-14T21:30:00Z'),
  ],
  useCompactAgo: [
    code => code.useCompactAgo(),
    ago => [
      ago.compact(iso(NOW - 5 * 60_000)),
      ago.compact(iso(NOW - 3 * 3_600_000)),
      ago.compact(iso(NOW - 2 * 86_400_000)),
      ago.compactMinutes(0),
    ],
  ],
  useTranscriptWords: [
    code => code.useTranscriptWords(),
    words => [
      words.turnEnd(
        { durationMs: 83_000, endedAt: iso(NOW - 60_000) },
        'baked',
        false
      ),
      words.turnEnd(
        { durationMs: 3_725_000, endedAt: iso(NOW - 3 * 86_400_000) },
        'brewed',
        false
      ),
      words.turnEnd(
        { durationMs: 500, endedAt: iso(NOW - 10 * 86_400_000) },
        'cooked',
        false
      ),
      words.turnEnd(
        { durationMs: 1000, endedAt: iso(NOW), pendingAgents: 2 },
        'baked',
        true
      ),
      words.goalDetail({ condition: 'tests pass', reason: '2 failing' }),
      words.planAnswer('/tmp/plan.md', true),
    ],
  ],
  useClaudeAccountUsage: [
    code =>
      code.useClaudeAccountUsage(
        {
          name: 'work',
          fiveHourUsedPercent: 42,
          fiveHourResetsAt: iso(NOW + 330_000),
          weeklyUsedPercent: 7,
          weeklyResetsAt: iso(NOW + 3 * 86_400_000 + 3_600_000),
        },
        true
      ),
    usage => usage,
  ],
  useToolStrings: [
    code => code.useToolStrings(),
    strings => [
      strings.readLines(1, 0),
      strings.readLines(1234, 5),
      strings.foundMatches(1, 2),
      strings.foundFiles(21),
      strings.wrote(12, 'a.ts'),
      strings.edited(5, 2),
      strings.exitCode(1, 3),
      strings.httpStatus(404, 0),
      strings.rollup.searched(3),
      strings.rollup.sentence(['searched 3 patterns', 'read 2 files']),
    ],
  ],
  usePwCodeChatStrings: [
    code => {
      const words = code.usePwCodeChatStrings().paste
      return card => code.pasteCardText(card, words)
    },
    text =>
      [
        [1, 999],
        [120, 52_431],
        [4000, 3_456_789],
      ].map(([lines, bytes]) =>
        text({
          key: 'paste-1',
          text: '',
          lines,
          bytes,
          paste: { id: 3, placeholder: '[Pasted text #3]', lines, bytes },
        })
      ),
  ],
  useCompactionNotice: [code => code.useCompactionNotice(), notice => notice],
  useRecapNotice: [
    code => code.useRecapNotice(),
    notice => notice('tests passed'),
  ],
}

function Probe({ use, onResult }) {
  onResult(use())
  return null
}

async function renderHook(code, useIntl, locale, messages, name) {
  const React = await import('react')
  const TestRenderer = await import('react-test-renderer')
  const [hook, read] = HOOKS[name]
  const errors = []
  let result
  const owner = '@parallelworks/piko'
  let renderer
  try {
    renderer = TestRenderer.create(
      React.createElement(
        useIntl.IntlProvider,
        {
          locale,
          messages,
          timeZone: TIME_ZONE,
          onError: error => errors.push(error),
        },
        React.createElement(Probe, {
          use: () => hook(code),
          onResult: value => {
            result = value
          },
        })
      )
    )
  } catch (error) {
    emit({ call: `hook ${locale} ${name}`, owner, error: errorText(error) })
    return
  }
  for (
    let tick = 0;
    tick < 10 && result === undefined && errors.length === 0;
    tick++
  ) {
    await new Promise(resolve => setTimeout(resolve, 0))
  }
  run(owner, `hook ${locale} ${name}`, () => {
    if (errors.length) {
      throw errors[0]
    }
    if (result === undefined) {
      throw new Error('the hook never rendered')
    }
    return read(result)
  })
  renderer.unmount()
}

// useClaudeSignIn decodes the sign-in's output with the host's TextDecoder as
// a stream: these frames split two-, three- and four-byte characters.
async function callSignInOutput(code, useIntl, messages) {
  // Following the sign-in takes React Native's AbortController, which comes
  // with the rest of its network globals: so this call and callApiClient,
  // which needs them too, run last.
  await import('react-native/Libraries/Core/setUpXHR')
  const React = await import('react')
  const TestRenderer = await import('react-test-renderer')
  const owner = '@parallelworks/piko'
  const call = 'useClaudeSignIn output, UTF-8 split across frames'
  const bytes = new TextEncoder().encode(
    'Öffnen für: https://claude.ai/oauth/authorize?code=true 認証してください 🎉 ✓ fin\r\n'
  )
  const frames = []
  for (let at = 0; at < bytes.length; at += 5) {
    frames.push(bytes.subarray(at, at + 5))
  }
  let next = 0
  const event = (frame, status) => {
    const offset = next
    next += frame.length
    return {
      login: {
        id: 'login-1',
        account: 'work',
        status,
        expiresAt: '2026-11-14T19:00:00Z',
      },
      offset,
      next,
      data: btoa(String.fromCharCode(...frame)),
    }
  }
  const calls = {
    startClaudeLogin: async () => event(frames[0], 'running'),
    followClaudeLogin: async (_machine, _login, _after, _signal, receive) => {
      for (const [i, frame] of frames.slice(1).entries()) {
        receive(event(frame, i === frames.length - 2 ? 'signed_in' : 'running'))
      }
    },
    writeClaudeLogin: async () => {},
    cancelClaudeLogin: async () => {},
  }
  let result
  let renderer
  try {
    renderer = TestRenderer.create(
      React.createElement(
        useIntl.IntlProvider,
        { locale: 'en', messages, timeZone: TIME_ZONE },
        React.createElement(Probe, {
          use: () =>
            code.useClaudeSignIn(calls, {
              machine: 'm',
              machineName: 'Workstation',
              sessionId: undefined,
              account: 'work',
              terminal: { size: () => ({ columns: 80, rows: 24 }) },
            }),
          onResult: value => {
            result = value
          },
        })
      )
    )
  } catch (error) {
    emit({ call, owner, error: errorText(error) })
    return
  }
  for (let tick = 0; tick < 50 && !result?.signedIn; tick++) {
    await new Promise(resolve => setTimeout(resolve, 0))
  }
  run(owner, call, () => {
    if (result?.error) {
      throw result.error
    }
    if (!result?.signedIn) {
      throw new Error('the sign-in never finished')
    }
    return { output: result.output, link: result.link }
  })
  renderer.unmount()
}

async function main() {
  const luxon = await load('luxon', () => import('luxon'))
  const useIntl = await load('use-intl', () => import('use-intl'))
  const ui = await load(
    '@parallelworks/ui/headless',
    () => import('@parallelworks/ui/headless')
  )
  await load(
    '@parallelworks/ui/ai/headless',
    () => import('@parallelworks/ui/ai/headless')
  )
  const code = await load(
    '@parallelworks/piko',
    () => import('@parallelworks/piko')
  )
  if (globalThis.__pwCodeImportOnly || !luxon || !useIntl || !ui || !code) {
    return
  }
  luxon.Settings.now = () => NOW
  luxon.Settings.defaultZone = TIME_ZONE
  callMessages(useIntl, await import('@formatjs/icu-messageformat-parser'))
  callLuxon(luxon)
  callFormatters(ui)
  callPackage(code, useIntl, {
    'react-native': (await import('react-native/Libraries/Blob/URL')).URL,
    whatwg: (await import('whatwg-url-minimum')).URL,
  })
  await callStopTurn(code)
  for (const locale of LOCALES) {
    const messages = await code.loadPwCodeMessages(locale)
    for (const name of Object.keys(HOOKS)) {
      await renderHook(code, useIntl, locale, messages, name)
    }
  }
  await callSignInOutput(code, useIntl, await code.loadPwCodeMessages('en'))
  await callApiClient(code)
}

main().catch(error => {
  emit({ call: 'surface', owner: 'surface', error: errorText(error) })
})
