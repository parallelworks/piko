import { createTranslator } from 'use-intl'
import messages from '../locales/en'
import {
  githubAttachmentAsset,
  markdownImageLink,
  markdownImageSources,
  sessionGitHubImageUrl,
} from './images'

const asset = 'aaaabbbb-cccc-4ddd-8eee-ffff00001111'
const attachment = `https://github.com/user-attachments/assets/${asset}`

class StaticlessURL extends URL {}
Object.defineProperties(StaticlessURL, {
  canParse: { value: undefined },
  parse: { value: undefined },
})

// The getters of React Native's Libraries/Blob/URL.js, which match the string as given.
class ReactNativeURL {
  readonly #url: string
  constructor(url: string) {
    this.#url = url
  }
  get protocol() {
    const match = /^([a-zA-Z][a-zA-Z\d+\-.]*):/.exec(this.#url)
    return match ? `${match[1]}:` : ''
  }
  get origin() {
    return /^(https?:\/\/[^/]+)/.exec(this.#url)?.[1] ?? ''
  }
  get hostname() {
    return /^https?:\/\/(?:[^@]+@)?([^:/?#]+)/.exec(this.#url)?.[1] ?? ''
  }
  get pathname() {
    return /https?:\/\/[^/]+(\/[^?#]*)?/.exec(this.#url)?.[1] || '/'
  }
}

describe.each([
  ['the platform URL', URL],
  ["a URL without canParse or parse, as React Native's is", StaticlessURL],
  ["React Native's own URL", ReactNativeURL],
])('with %s', (_name, url) => {
  beforeEach(() => {
    vi.stubGlobal('URL', url)
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('reads the asset id of a GitHub attachment', () => {
    expect(githubAttachmentAsset(attachment)).toBe(asset)
  })

  it.each([
    `HTTPS://GitHub.com/user-attachments/assets/${asset}`,
    `https://github.com:443/user-attachments/assets/${asset}`,
    `${attachment}?raw=true`,
    `${attachment}#preview`,
    ` ${attachment} `,
  ])('reads the asset id of %j', src => {
    expect(githubAttachmentAsset(src)).toBe(asset)
  })

  it.each([
    `http://github.com/user-attachments/assets/${asset}`,
    `https://gist.github.com/user-attachments/assets/${asset}`,
    `https://github.com.evil.example/user-attachments/assets/${asset}`,
    `https://evil.example/user-attachments/assets/${asset}?@github.com`,
    `https://github.com:8443/user-attachments/assets/${asset}`,
    `https://someone@github.com/user-attachments/assets/${asset}`,
    `https://github.com/user-attachments/assets/${asset}/x`,
    `https://github.com/user-attachments/assets/${asset.toUpperCase()}`,
    'https://github.com/user-attachments/assets/not-an-id',
    `/user-attachments/assets/${asset}`,
    'https://github.com',
    'not a url',
    `${String.fromCharCode(0xa0)}${attachment}`,
    `${String.fromCharCode(0xfeff)}${attachment}`,
    '',
  ])('ignores %j', src => {
    expect(githubAttachmentAsset(src)).toBeUndefined()
  })
})

it('names the session route for an attachment', () => {
  expect(sessionGitHubImageUrl('m/1', '20261106-165830-28853f85', asset)).toBe(
    `/api/code/machines/m%2F1/sessions/20261106-165830-28853f85/github-images/${asset}`
  )
})

describe('markdownImageSources', () => {
  it('loads an attachment through the session, then GitHub, then links to it', () => {
    expect(
      markdownImageSources(attachment, {
        machine: 'mac 1',
        sessionId: '20261106-165830-28853f85',
      })
    ).toEqual({
      sources: [
        `/api/code/machines/mac%201/sessions/20261106-165830-28853f85/github-images/${asset}`,
        attachment,
      ],
      link: attachment,
    })
  })

  it('loads an attachment outside a session from GitHub alone', () => {
    expect(markdownImageSources(attachment)).toEqual({
      sources: [attachment],
      link: attachment,
    })
  })

  it('leaves any other image as it is', () => {
    expect(
      markdownImageSources(
        `https://example.com/user-attachments/assets/${asset}`,
        { machine: 'm', sessionId: 's' }
      )
    ).toBeNull()
  })
})

describe('markdownImageLink', () => {
  const t = createTranslator({
    locale: 'en',
    messages,
    namespace: 'agentTranscript',
  })

  it('names the link by the image’s alt text', () => {
    expect(markdownImageLink('Waiting at the limit', t)).toEqual({
      name: 'Waiting at the limit',
      title: 'Open Waiting at the limit on GitHub',
    })
  })

  it.each([undefined, ''])('calls an image with alt %j an image', alt => {
    expect(markdownImageLink(alt, t)).toEqual({
      name: 'Image',
      title: 'Open Image on GitHub',
    })
  })
})
