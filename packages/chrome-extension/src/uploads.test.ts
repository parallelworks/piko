import { Uploads } from './uploads'

const part = (client: number, id: string, file: number, data: string) =>
  ({ type: 'blob', client, id, file, data }) as const

describe('Uploads', () => {
  it("joins each file's parts in order, for its call only", () => {
    const uploads = new Uploads()
    uploads.add(part(1, 'a', 0, 'aGVs'))
    uploads.add(part(1, 'a', 1, ''))
    uploads.add(part(1, 'a', 0, 'bG8='))
    uploads.add(part(2, 'a', 0, 'eA=='))
    expect(uploads.files(1, 'a')).toEqual(['aGVsbG8=', ''])
    expect(uploads.files(2, 'a')).toEqual(['eA=='])
    expect(uploads.files(1, 'b')).toEqual([])
  })

  it('drops a call, or every call of a connection that closed', () => {
    const uploads = new Uploads()
    uploads.add(part(1, 'a', 0, 'eA=='))
    uploads.add(part(1, 'b', 0, 'eA=='))
    uploads.add(part(12, 'a', 0, 'eA=='))
    uploads.drop(1, 'a')
    expect(uploads.files(1, 'a')).toEqual([])
    uploads.dropClient(1)
    expect(uploads.files(1, 'b')).toEqual([])
    expect(uploads.files(12, 'a')).toEqual(['eA=='])
  })
})
