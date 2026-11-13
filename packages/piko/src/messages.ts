import { type createTranslator, useTranslations } from 'use-intl'
import type en from './locales/en'

/** pw code's messages in one language, by namespace, for a host to merge into
 *  its own. Typed from the English catalogs, which every language matches. */
export type PwCodeMessages = typeof en

export type PwCodeNamespace = keyof PwCodeMessages

/** A use-intl translator over one of pw code's namespaces. */
export type PwCodeTranslator<N extends PwCodeNamespace> = ReturnType<
  typeof createTranslator<PwCodeMessages, N>
>

export const pwCodeNamespaces = [
  'agentTranscript',
  'agents',
] as const satisfies readonly PwCodeNamespace[]

export const pwCodeLocales = ['en', 'es', 'ja', 'ko', 'zh'] as const

export type PwCodeLocale = (typeof pwCodeLocales)[number]

// A literal import per language, so a bundler that splits code loads only the
// language shown, and one that doesn't still finds every catalog.
const catalogs: Record<
  PwCodeLocale,
  () => Promise<{ default: PwCodeMessages }>
> = {
  en: () => import('./locales/en'),
  es: () => import('./locales/es'),
  ja: () => import('./locales/ja'),
  ko: () => import('./locales/ko'),
  zh: () => import('./locales/zh'),
}

export function isPwCodeLocale(locale: string): locale is PwCodeLocale {
  return (pwCodeLocales as readonly string[]).includes(locale)
}

/** pw code's messages in one of `pwCodeLocales`; any other locale rejects. */
export function loadPwCodeMessages(locale: string): Promise<PwCodeMessages> {
  if (!isPwCodeLocale(locale)) {
    return Promise.reject(new Error(`no pw code messages for ${locale}`))
  }
  return catalogs[locale]().then(module => module.default)
}

/** use-intl's useTranslations, typed from pw code's catalogs whatever
 *  messages the host declares to use-intl. */
export function usePwCodeTranslations<N extends PwCodeNamespace>(
  namespace: N
): PwCodeTranslator<N> {
  return useTranslations(namespace) as unknown as PwCodeTranslator<N>
}
