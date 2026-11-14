import {
  githubAttachmentAsset,
  markdownImageSources,
  sessionGitHubImageUrl,
} from './images'

const asset = 'aaaabbbb-cccc-4ddd-8eee-ffff00001111'
const attachment = `https://github.com/user-attachments/assets/${asset}`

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
