import type { BlobMessage } from './protocol'

/**
 * The files that piko sends before an upload call, in base64 parts that join
 * into each file's base64, kept until the call ends.
 */
export class Uploads {
  private readonly parts = new Map<string, string[][]>()

  add(msg: BlobMessage): void {
    const key = keyOf(msg.client, msg.id)
    const files = this.parts.get(key) ?? []
    files[msg.file] = [...(files[msg.file] ?? []), msg.data]
    this.parts.set(key, files)
  }

  /** Each file's base64, in the order that the call lists them. */
  files(client: number, id: string): string[] {
    return (this.parts.get(keyOf(client, id)) ?? []).map(parts =>
      parts.join('')
    )
  }

  drop(client: number, id: string): void {
    this.parts.delete(keyOf(client, id))
  }

  dropClient(client: number): void {
    for (const key of this.parts.keys()) {
      if (key.startsWith(`${client}:`)) {
        this.parts.delete(key)
      }
    }
  }
}

function keyOf(client: number, id: string): string {
  return `${client}:${id}`
}
