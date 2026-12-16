import type { Point } from './args'
import { cdp } from './debugger'
import { type AXNode, nodeOf, refGone } from './snapshot'

interface DomNode {
  nodeName: string
  backendNodeId: number
  children?: DomNode[]
  shadowRoots?: DomNode[]
}

/**
 * The page's accessibility tree without piko's indicator, whose buttons are
 * the user's to press.
 */
export async function pageTree(tabId: number): Promise<AXNode[]> {
  const [{ nodes }, ours] = await Promise.all([
    cdp<{ nodes: AXNode[] }>(tabId, 'Accessibility.getFullAXTree'),
    indicatorNodes(tabId),
  ])
  const byId = new Map(nodes.map(n => [n.nodeId, n]))
  // A ref inside the indicator would still find its buttons.
  const dropped = new Set<string>()
  const drop = (n: AXNode) => {
    dropped.add(n.nodeId)
    for (const id of n.childIds ?? []) {
      const child = byId.get(id)
      if (child && !dropped.has(id)) {
        drop(child)
      }
    }
  }
  for (const n of nodes) {
    if (ours.has(n.backendDOMNodeId ?? -1)) {
      drop(n)
    }
  }
  return nodes.filter(n => !dropped.has(n.nodeId))
}

/** Every node of piko's indicator: its element, and all its shadow root holds. */
async function indicatorNodes(tabId: number): Promise<Set<number>> {
  const { root } = await cdp<{ root: DomNode }>(tabId, 'DOM.getDocument', {
    depth: 2,
  })
  const hosts = (root.children ?? [])
    .flatMap(html => html.children ?? [])
    .filter(n => n.nodeName === 'PIKO-INDICATOR')
  const described = await Promise.all(
    hosts.map(host =>
      cdp<{ node: DomNode }>(tabId, 'DOM.describeNode', {
        backendNodeId: host.backendNodeId,
        depth: -1,
        pierce: true,
      })
    )
  )
  const ours = new Set<number>()
  const add = (n: DomNode) => {
    ours.add(n.backendNodeId)
    for (const child of [...(n.children ?? []), ...(n.shadowRoots ?? [])]) {
      add(child)
    }
  }
  for (const { node } of described) {
    add(node)
  }
  return ours
}

/**
 * Refuses a press at point that would land on piko's indicator: the page can
 * put an element under it, but its buttons are the user's.
 */
export async function checkPoint(tabId: number, point: Point): Promise<void> {
  const [x, y] = point.map(Math.round) as Point
  const [hit, ours] = await Promise.all([
    cdp<{ backendNodeId: number }>(tabId, 'DOM.getNodeForLocation', {
      x,
      y,
    }).catch(() => {
      throw new Error(`(${x}, ${y}) is outside the page's view.`)
    }),
    indicatorNodes(tabId),
  ])
  if (ours.has(hit.backendNodeId)) {
    throw new Error(
      `(${x}, ${y}) is on piko's indicator, which only the user presses. Scroll the page so that the element is elsewhere.`
    )
  }
}

/** Scrolls the element that ref names into view, and returns its node. */
export async function showElement(tabId: number, ref: string): Promise<number> {
  const node = nodeOf(ref)
  await cdp(tabId, 'DOM.scrollIntoViewIfNeeded', { backendNodeId: node }).catch(
    (e: unknown) => {
      throw String(e).includes('layout object')
        ? new Error(`e${node} isn't shown on the page.`)
        : refGone(node)
    }
  )
  return node
}

/** The middle of the element that ref names, scrolled into view. */
export async function elementPoint(tabId: number, ref: string): Promise<Point> {
  const node = await showElement(tabId, ref)
  const { quads } = await cdp<{ quads: number[][] }>(
    tabId,
    'DOM.getContentQuads',
    { backendNodeId: node }
  ).catch(() => ({ quads: [] }))
  const quad = quads.find(q => area(q) >= 1)
  if (!quad) {
    throw new Error(`e${node} isn't shown on the page.`)
  }
  const mean = (offset: number) =>
    quad.filter((_, i) => i % 2 === offset).reduce((a, b) => a + b, 0) / 4
  return [mean(0), mean(1)]
}

/** The area of a quad's four corners, x and y in turn. */
function area(q: number[]): number {
  let twice = 0
  for (let i = 0; i < 8; i += 2) {
    const j = (i + 2) % 8
    twice += q[i]! * q[j + 1]! - q[j]! * q[i + 1]!
  }
  return Math.abs(twice) / 2
}

/** The middle of the tab's view. */
export async function viewCenter(tabId: number): Promise<Point> {
  const { cssVisualViewport: view } = await cdp<{
    cssVisualViewport: { clientWidth: number; clientHeight: number }
  }>(tabId, 'Page.getLayoutMetrics')
  return [view.clientWidth / 2, view.clientHeight / 2]
}
