import { isWebUrl } from './debugger'
import { isNewTabUrl } from './groups'

export interface BlockedTabs {
  sites: readonly string[]
  tabIds: number[]
}

/**
 * Rules that stop the session's tabs from loading a denied site, or its
 * subdomains, in the tab or a frame. Blocking the request, not the page,
 * keeps a link or redirect into the site from sending it anything.
 */
export function blockRules(
  sessions: BlockedTabs[]
): chrome.declarativeNetRequest.Rule[] {
  return sessions
    .filter(s => s.sites.length > 0 && s.tabIds.length > 0)
    .map((s, i) => ({
      id: i + 1,
      priority: 1,
      action: { type: 'block' as chrome.declarativeNetRequest.RuleActionType },
      condition: {
        requestDomains: [
          ...new Set(s.sites.map(site => site.replace(/^\*\./, ''))),
        ],
        resourceTypes: [
          'main_frame' as chrome.declarativeNetRequest.ResourceType,
          'sub_frame' as chrome.declarativeNetRequest.ResourceType,
        ],
        tabIds: s.tabIds,
      },
    }))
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
  return !isWebUrl(url) && !isNewTabUrl(url)
}
