import type { ToolStrings } from '@parallelworks/ui/ai/headless'
import { useMemo } from 'react'
import { usePwCodeTranslations } from './messages'

/** How a tool call's result is summed up, in the reader's language, for
 *  `toolSummary`, `rollupSentence` and the other tool formatters. */
export function useToolStrings(): ToolStrings {
  const t = usePwCodeTranslations('agentTranscript')
  return useMemo(
    () => ({
      noOutput: t('tools.noOutput'),
      firstLine: (line: string, more: number) =>
        more > 0 ? t('tools.firstLineMore', { line, more }) : line,
      emptyFile: t('tools.emptyFile'),
      readImage: t('tools.readImage'),
      readLines: (lines: number, more: number) =>
        more > 0
          ? t('tools.readLinesMore', { lines, more })
          : t('tools.readLines', { lines }),
      noMatches: t('tools.noMatches'),
      foundMatches: (matches: number, files: number) =>
        t('tools.foundMatches', { matches, files }),
      foundFiles: (files: number) => t('tools.foundFiles', { files }),
      noFilesMatched: t('tools.noFilesMatched'),
      truncated: (summary: string) => t('tools.truncated', { summary }),
      exitCode: (code: number, lines: number) =>
        lines > 0
          ? t('tools.exitCodeLines', { code, lines })
          : t('tools.exitCode', { code }),
      httpStatus: (status: number, lines: number) =>
        t('tools.httpStatus', { status, lines }),
      outputTruncated: (summary: string) =>
        t('tools.outputTruncated', { summary }),
      edited: (added: number, removed: number) => {
        if (added > 0 && removed > 0) {
          return t('tools.addedRemoved', { added, removed })
        }
        if (added > 0) {
          return t('tools.added', { added })
        }
        return removed > 0 ? t('tools.removed', { removed }) : ''
      },
      rejected: (feedback: string) =>
        feedback ? t('tools.rejectedWith', { feedback }) : t('tools.rejected'),
      rejectedUpdate: (path: string, feedback: string) =>
        feedback
          ? t('tools.rejectedUpdateWith', { path, feedback })
          : t('tools.rejectedUpdate', { path }),
      rejectedWrite: (path: string, feedback: string) =>
        feedback
          ? t('tools.rejectedWriteWith', { path, feedback })
          : t('tools.rejectedWrite', { path }),
      unattended: t('tools.unattended'),
      userInterrupted: (tool: string) => t('tools.userInterrupted', { tool }),
      wrote: (lines: number, path: string) =>
        path
          ? t('tools.wroteTo', { lines, path })
          : t('tools.wrote', { lines }),
      rollup: {
        searched: (count: number) => t('tools.rollupSearched', { count }),
        read: (count: number) => t('tools.rollupRead', { count }),
        ranCommands: (count: number) => t('tools.rollupRanCommands', { count }),
        fetched: (count: number) => t('tools.rollupFetched', { count }),
        loadedSkills: (count: number) =>
          t('tools.rollupLoadedSkills', { count }),
        sentMessages: (count: number) =>
          t('tools.rollupSentMessages', { count }),
        calledMcpTools: (count: number) =>
          t('tools.rollupCalledMcpTools', { count }),
        ranTools: (count: number) => t('tools.rollupRanTools', { count }),
        sentence: (clauses: string[]) => {
          const s = clauses.join(t('tools.rollupSeparator'))
          return s.charAt(0).toLocaleUpperCase() + s.slice(1)
        },
      },
      rollupActive: {
        searching: (count: number) => t('tools.rollupSearching', { count }),
        reading: (count: number) => t('tools.rollupReading', { count }),
        runningCommands: (count: number) =>
          t('tools.rollupRunningCommands', { count }),
        fetching: (count: number) => t('tools.rollupFetching', { count }),
        loadingSkills: (count: number) =>
          t('tools.rollupLoadingSkills', { count }),
        sendingMessages: (count: number) =>
          t('tools.rollupSendingMessages', { count }),
        runningTools: (count: number) =>
          t('tools.rollupRunningTools', { count }),
      },
      rollupServer: {
        called: (server: string, count: number) =>
          t('tools.rollupCalledServer', { server, count }),
        calling: (server: string, count: number) =>
          t('tools.rollupCallingServer', { server, count }),
      },
    }),
    [t]
  )
}
