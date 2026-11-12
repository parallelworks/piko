import { githubAttachmentAsset, sessionGitHubImageUrl } from './images'

const asset = 'aaaabbbb-cccc-4ddd-8eee-ffff00001111'

it('reads the asset id of a GitHub attachment', () => {
  expect(
    githubAttachmentAsset(`https://github.com/user-attachments/assets/${asset}`)
  ).toBe(asset)
})

it.each([
  `http://github.com/user-attachments/assets/${asset}`,
  `https://gist.github.com/user-attachments/assets/${asset}`,
  `https://github.com.evil.example/user-attachments/assets/${asset}`,
  `https://github.com/user-attachments/assets/${asset}/x`,
  `https://github.com/user-attachments/assets/${asset.toUpperCase()}`,
  'https://github.com/user-attachments/assets/not-an-id',
  `/user-attachments/assets/${asset}`,
  '',
])('ignores %j', src => {
  expect(githubAttachmentAsset(src)).toBeUndefined()
})

it('names the session route for an attachment', () => {
  expect(sessionGitHubImageUrl('m/1', '20261106-165830-28853f85', asset)).toBe(
    `/api/agents/machines/m%2F1/sessions/20261106-165830-28853f85/github-images/${asset}`
  )
})
