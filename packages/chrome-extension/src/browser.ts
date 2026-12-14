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

export async function describeBrowser(): Promise<
  Omit<HelloMessage, 'type' | 'protocol'>
> {
  const { os } = await chrome.runtime.getPlatformInfo()
  const brands = (
    navigator as Navigator & { userAgentData?: { brands: Brand[] } }
  ).userAgentData?.brands
  return {
    extension: chrome.runtime.getManifest().version,
    browser: browserName(brands),
    os,
  }
}
