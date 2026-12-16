import { isWebUrl } from './debugger'
import { isNewTabUrl } from './groups'

// Listed whole: a rule that names none matches every request but the tab's own page.
const resourceTypes = [
  'main_frame',
  'sub_frame',
  'stylesheet',
  'script',
  'image',
  'font',
  'object',
  'xmlhttprequest',
  'ping',
  'csp_report',
  'media',
  'websocket',
  'webtransport',
  'webbundle',
  'other',
] as chrome.declarativeNetRequest.ResourceType[]

interface BlockedTabs {
  sites: readonly string[]
  tabIds: number[]
}

/**
 * Rules that stop the session's tabs from sending any request to a denied
 * site, or its subdomains: no page, frame, script or fetch. Blocking the
 * request, not the page, keeps a link or redirect into the site from sending
 * it anything.
 */
export function blockRules(
  sessions: BlockedTabs[]
): chrome.declarativeNetRequest.Rule[] {
  return sessions
    .map(s => ({
      domains: [...new Set(s.sites.flatMap(site => siteHost(site) ?? []))],
      tabIds: s.tabIds,
    }))
    .filter(s => s.domains.length > 0 && s.tabIds.length > 0)
    .map((s, i) => ({
      id: i + 1,
      priority: 1,
      action: { type: 'block' as chrome.declarativeNetRequest.RuleActionType },
      condition: {
        requestDomains: s.domains,
        resourceTypes,
        tabIds: s.tabIds,
      },
    }))
}

/**
 * The host a site names, in the lowercase ASCII form that rules take, if the
 * site is a bare host. One malformed host would make the browser refuse every
 * session's rules.
 */
export function siteHost(site: string): string | undefined {
  const host = site.replace(/^\*\./, '')
  const url = `http://${host}/`
  if (!host || /[\s/\\:@?#[\]*]/.test(host) || !URL.canParse(url)) {
    return undefined
  }
  return withoutRootDot(new URL(url).hostname) || undefined
}

// bank.example. is the same site as bank.example.
function withoutRootDot(hostname: string): string {
  return hostname.replace(/\.$/, '')
}

/**
 * The site of a web page's URL, written as piko writes it: the host, in lower
 * case ASCII, without a root dot.
 */
export function siteOf(url: string): string | undefined {
  if (!isWebUrl(url) || !URL.canParse(url)) {
    return undefined
  }
  return withoutRootDot(new URL(url).hostname) || undefined
}

/** Whether the URL is on one of the sites, or on a subdomain of one. */
export function isDeniedUrl(url: string, sites: readonly string[]): boolean {
  if (!URL.canParse(url)) {
    return false
  }
  const hostname = withoutRootDot(new URL(url).hostname)
  return sites.some(site => {
    const host = siteHost(site)
    return (
      host !== undefined && (hostname === host || hostname.endsWith(`.${host}`))
    )
  })
}

export async function applyBlockRules(
  rules: chrome.declarativeNetRequest.Rule[]
): Promise<void> {
  const existing = await chrome.declarativeNetRequest.getSessionRules()
  await chrome.declarativeNetRequest.updateSessionRules({
    removeRuleIds: existing.map(r => r.id),
    addRules: rules,
  })
}

/**
 * Pages that hold the browser's own data, such as settings, saved passwords,
 * other extensions and local files. A session's tab never shows one.
 */
export function isHighRisk(url: string): boolean {
  return !isWebUrl(url) && !isWebBlob(url) && !isNewTabUrl(url)
}

// A web page's blob: URL, such as a PDF it made, holds only that page's data.
function isWebBlob(url: string): boolean {
  return url.startsWith('blob:') && isWebUrl(url.slice('blob:'.length))
}
