import { createTranslator } from 'use-intl'
import agents from '../locales/es/agents.json'
import {
  isPwCodeLocale,
  loadPwCodeMessages,
  pwCodeLocales,
  pwCodeNamespaces,
} from './messages'

describe('loadPwCodeMessages', () => {
  it.each(pwCodeLocales)('loads every namespace in %s', async locale => {
    const messages = await loadPwCodeMessages(locale)
    expect(Object.keys(messages).sort()).toEqual([...pwCodeNamespaces].sort())
  })

  it('loads the catalog a language ships', async () => {
    const es = await loadPwCodeMessages('es')
    expect(es.agents).toEqual(agents)
    const t = createTranslator({
      locale: 'es',
      messages: es,
      namespace: 'agents',
    })
    expect(t('status.live_elsewhere', { host: 'hpc-01' })).toBe(
      agents.status.live_elsewhere.replace('{host}', 'hpc-01')
    )
  })

  it('rejects a language it does not have', async () => {
    expect(isPwCodeLocale('fr')).toBe(false)
    await expect(loadPwCodeMessages('fr')).rejects.toThrow('fr')
  })
})
