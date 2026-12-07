import { startSearch } from './startSearch'

describe('startSearch', () => {
  it('takes a session and a chat named as single strings, and nothing else', () => {
    expect(startSearch({ session: 'b', fromChat: 'c1', other: 'x' })).toEqual({
      session: 'b',
      fromChat: 'c1',
    })
    expect(startSearch({ session: 20261112, fromChat: ['c1'] })).toEqual({
      session: undefined,
      fromChat: undefined,
    })
  })
})
