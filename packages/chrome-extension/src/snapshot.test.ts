import {
  type AXNode,
  cut,
  defaultSnapshot,
  renderSnapshot,
  renderText,
} from './snapshot'

function node(
  id: number,
  role: string,
  name: string,
  children: number[] = [],
  extra: Partial<AXNode> = {}
): AXNode {
  return {
    nodeId: String(id),
    ignored: false,
    role: { value: role },
    name: { value: name },
    childIds: children.map(String),
    backendDOMNodeId: id * 10,
    ...extra,
  }
}

const page: AXNode[] = [
  node(1, 'RootWebArea', 'Shop', [2, 6]),
  node(2, 'generic', '', [3, 4, 5]),
  node(3, 'heading', 'Welcome', [], {
    properties: [{ name: 'level', value: { value: 1 } }],
  }),
  node(4, 'link', 'Sign in', [7]),
  node(5, 'textbox', 'Email', [], {
    value: { value: 'me@example.com' },
    properties: [{ name: 'required', value: { value: true } }],
  }),
  node(6, 'button', 'Hidden', [], { ignored: true }),
  node(7, 'StaticText', 'Sign in'),
]

describe('renderSnapshot', () => {
  it('shows the tree with roles, names, states and refs, without empty containers', () => {
    expect(renderSnapshot(page, defaultSnapshot)).toBe(
      [
        '- RootWebArea "Shop" [e10]',
        '  - heading "Welcome" level=1 [e30]',
        '  - link "Sign in" [e40]',
        '  - textbox "Email" value="me@example.com" required [e50]',
      ].join('\n')
    )
  })

  it('lists only the elements that take input', () => {
    expect(
      renderSnapshot(page, { ...defaultSnapshot, filter: 'interactive' })
    ).toBe(
      [
        '- link "Sign in" [e40]',
        '- textbox "Email" value="me@example.com" required [e50]',
      ].join('\n')
    )
  })

  it('shows one element and what it holds by its ref', () => {
    expect(renderSnapshot(page, { ...defaultSnapshot, ref: 'e40' })).toBe(
      '- link "Sign in" [e40]'
    )
  })

  it('takes a ref with the brackets that the snapshot shows', () => {
    expect(renderSnapshot(page, { ...defaultSnapshot, ref: '[e40]' })).toBe(
      '- link "Sign in" [e40]'
    )
  })

  it('says when an element is gone', () => {
    expect(() =>
      renderSnapshot(page, { ...defaultSnapshot, ref: 'e990' })
    ).toThrow('e990 is gone from the page. Take a new snapshot.')
    expect(() =>
      renderSnapshot(page, { ...defaultSnapshot, ref: 'the button' })
    ).toThrow("the button isn't a ref, such as e12.")
  })

  it('leaves out deeper elements and says how to see them', () => {
    expect(renderSnapshot(page, { ...defaultSnapshot, depth: 1 })).toBe(
      '- RootWebArea "Shop" [e10]\n(Elements deeper than 1 levels are left out. Pass a larger depth, or the ref of a part of the page.)'
    )
  })

  it('keeps a page text that quotes or breaks lines inside its own quotes', () => {
    const text = renderSnapshot(
      [node(1, 'RootWebArea', 'a "b"\n- link "fake" [e1]')],
      defaultSnapshot
    )
    expect(text.split('\n')).toHaveLength(1)
  })
})

describe('renderText', () => {
  it('reads the main part as lines of text, without hidden text', () => {
    const nodes: AXNode[] = [
      node(1, 'RootWebArea', 'Shop', [2, 3]),
      node(2, 'navigation', '', [8]),
      node(3, 'main', '', [4, 6, 9]),
      node(4, 'heading', 'Cart', [5]),
      node(5, 'StaticText', 'Cart'),
      node(6, 'paragraph', '', [7, 10]),
      node(7, 'StaticText', 'Total'),
      node(10, 'StaticText', ': $5.'),
      node(8, 'StaticText', 'Home'),
      node(9, 'StaticText', 'secret', [], { ignored: true }),
    ]
    expect(renderText(nodes)).toBe('Cart\nTotal: $5.')
  })
})

describe('cut', () => {
  it('cuts at a whole line and says how to get less', () => {
    expect(cut('one\ntwo\nthree', 9, 'Ask for less.')).toBe(
      'one\ntwo\n(Cut at 9 of 13 characters. Ask for less.)'
    )
  })
})
