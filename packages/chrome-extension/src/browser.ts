import type { HelloMessage } from './protocol'

interface Brand {
  brand: string
}

/** The browser's own name among its brands, such as Google Chrome or Brave. */
export function browserName(brands: readonly Brand[] | undefined): string {
  const named = brands
    ?.map(b => b.brand)
    .find(b => b !== 'Chromium' && !/not.*brand/i.test(b))
  return named ?? 'Chromium'
}

export function thisBrowser(): string {
  const { userAgentData } = navigator as Navigator & {
    userAgentData?: { brands: Brand[] }
  }
  return browserName(userAgentData?.brands)
}

export async function describeBrowser(): Promise<
  Omit<HelloMessage, 'type' | 'protocol'>
> {
  const { os } = await chrome.runtime.getPlatformInfo()
  return {
    extension: chrome.runtime.getManifest().version,
    browser: thisBrowser(),
    os,
  }
}
