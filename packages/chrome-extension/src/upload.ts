import { shown } from './actions'
import { optionalString, pointInput } from './args'
import { callOnNode, checkPoint } from './page'
import type { ToolUseMessage } from './protocol'
import { Acted } from './recorder'
import { nodeOf } from './snapshot'

interface PageFile {
  name: string
  type: string
  data: string
}

// Runs in the page: piko's own code, which builds the files from their base64.
const toFiles = `const toFiles = files => {
  const transfer = new DataTransfer()
  for (const f of files) {
    const bytes = Uint8Array.from(atob(f.data), c => c.charCodeAt(0))
    transfer.items.add(new File([bytes], f.name, { type: f.type }))
  }
  return transfer
}`

// A page often hides its file input, which then has no ref, behind a button or
// a label: the nearest file input around the element takes the files.
const setInputFiles = `function (files) {
  ${toFiles}
  const isFile = n => n instanceof HTMLInputElement && n.type === 'file'
  let input = isFile(this) ? this : this.control
  for (let n = this; !isFile(input) && n; n = n.parentElement) input = n.querySelector('input[type=file]')
  if (!isFile(input)) return 'no_file_input'
  if (input.disabled) return 'disabled'
  if (files.length > 1 && !input.multiple) return 'one_file'
  input.files = toFiles(files).files
  input.dispatchEvent(new Event('input', { bubbles: true }))
  input.dispatchEvent(new Event('change', { bubbles: true }))
  return input === this ? 'ok' : 'ok_near'
}`

const dropFiles = `function (files, x, y) {
  ${toFiles}
  const dataTransfer = toFiles(files)
  for (const type of ['dragenter', 'dragover', 'drop']) {
    this.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, composed: true, clientX: x, clientY: y, dataTransfer }))
  }
  return 'ok'
}`

const refusals: Record<string, (ref: string) => string> = {
  no_file_input: ref =>
    `${ref} has no file input near it. Drop the files at a coordinate, if the page takes them by drag and drop.`,
  disabled: ref => `The file input at ${ref} is disabled.`,
  one_file: ref => `The file input at ${ref} takes one file.`,
}

/**
 * Puts the files that piko sent into the file input that ref names, or drops
 * them at a coordinate, as a person drags files onto a page.
 */
export async function upload(
  tabId: number,
  msg: ToolUseMessage,
  contents: string[]
): Promise<Acted> {
  const files = filesInput(msg, 'files', contents)
  const count = files.length === 1 ? '1 file' : `${files.length} files`
  const ref = optionalString(msg, 'ref')
  if (ref !== undefined) {
    const done = await callOnNode(tabId, nodeOf(ref), setInputFiles, [files])
    if (done !== 'ok' && done !== 'ok_near') {
      throw new Error(
        refusals[String(done)]?.(ref) ??
          `piko couldn't put the files into ${ref}.`
      )
    }
    const into = done === 'ok' ? ref : `the file input nearest ${ref}`
    return new Acted(`Put ${count} into ${into}.`, { label: 'Uploaded' })
  }
  const point = pointInput(msg, 'coordinate')
  if (!point) {
    throw new Error('BrowserUpload needs ref or coordinate.')
  }
  const hit = await checkPoint(tabId, point)
  await callOnNode(tabId, hit, dropFiles, [files, ...point])
  return new Acted(`Dropped ${count} at ${shown(point)}.`, {
    label: 'Uploaded',
    point,
  })
}

function filesInput(
  msg: ToolUseMessage,
  name: string,
  contents: string[]
): PageFile[] {
  const files = msg.input[name]
  if (!Array.isArray(files) || files.length !== contents.length) {
    throw new Error("piko sent an upload whose files don't match its call.")
  }
  return files.map((f: { name?: unknown; type?: unknown }, i) => ({
    name: String(f.name),
    type: String(f.type),
    data: contents[i]!,
  }))
}
