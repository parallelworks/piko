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
export async function checkPoint(tabId: number, point: Point): Promise<number> {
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
  return hit.backendNodeId
}

// Runs in the page, on the element that the call names: piko's own code. A
// press reaches the element through its label, a child or a parent that hit
// testing passes through.
const receivesPress = `function (hit) {
  const up = n => (n instanceof ShadowRoot ? n.host : n.parentNode)
  for (let n = hit; n; n = up(n)) {
    if (n === this || (n instanceof HTMLLabelElement && n.control === this)) return true
  }
  for (let n = this; n; n = up(n)) {
    if (n === hit) return true
  }
  return false
}`

/** Refuses a press meant for node that hit, such as a dialog over it, would take. */
export async function checkHit(
  tabId: number,
  node: number,
  hit: number
): Promise<void> {
  if (hit === node) {
    return
  }
  const covered = new Error(
    `e${node} is under another element, such as a dialog or a banner. Take a screenshot to see what covers it.`
  )
  const [target, top] = await Promise.all(
    [node, hit].map(id =>
      cdp<{ object: { objectId: string } }>(tabId, 'DOM.resolveNode', {
        backendNodeId: id,
      })
    )
  ).catch(() => {
    throw covered
  })
  const { result } = await cdp<{ result: { value?: unknown } }>(
    tabId,
    'Runtime.callFunctionOn',
    {
      objectId: target!.object.objectId,
      functionDeclaration: receivesPress,
      arguments: [{ objectId: top!.object.objectId }],
      returnByValue: true,
    }
  ).catch(() => ({ result: { value: false } }))
  if (result.value !== true) {
    throw covered
  }
}

/** Runs fn, piko's own function, in the page on node, and returns its value. */
export async function callOnNode(
  tabId: number,
  node: number,
  fn: string,
  args: unknown[]
): Promise<unknown> {
  const { object } = await cdp<{ object: { objectId: string } }>(
    tabId,
    'DOM.resolveNode',
    { backendNodeId: node }
  ).catch(() => {
    throw refGone(node)
  })
  const { result } = await cdp<{ result: { value?: unknown } }>(
    tabId,
    'Runtime.callFunctionOn',
    {
      objectId: object.objectId,
      functionDeclaration: fn,
      arguments: args.map(value => ({ value })),
      returnByValue: true,
    }
  )
  return result.value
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

/** The tab's view in CSS pixels, where its page scrolled to. */
export interface View {
  pageX: number
  pageY: number
  width: number
  height: number
  /** Device pixels in a CSS pixel. */
  deviceScale: number
}

export async function viewOf(tabId: number): Promise<View> {
  const m = await cdp<{
    cssVisualViewport: {
      pageX: number
      pageY: number
      clientWidth: number
      clientHeight: number
    }
    visualViewport: { clientWidth: number }
  }>(tabId, 'Page.getLayoutMetrics')
  const view = m.cssVisualViewport
  return {
    pageX: view.pageX,
    pageY: view.pageY,
    width: view.clientWidth,
    height: view.clientHeight,
    deviceScale: m.visualViewport.clientWidth / view.clientWidth || 1,
  }
}

/** The middle of the tab's view. */
export async function viewCenter(tabId: number): Promise<Point> {
  const { width, height } = await viewOf(tabId)
  return [width / 2, height / 2]
}
