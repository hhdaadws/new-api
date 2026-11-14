/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import dayjs from 'dayjs'
import { Download, Loader2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import {
  buildLogsCsv,
  fetchLogsForExport,
  LOG_EXPORT_MAX_ROWS,
} from '../lib/export'
import { buildApiParams } from '../lib/utils'
import { useLogsViewScope } from './usage-logs-provider'

type CommonLogsExportButtonProps = {
  /** The list filters to export, shaped like the page's search params. */
  search: Record<string, unknown>
  /** Runs when an export starts, before any log is fetched. */
  onExport?: () => void
}

/**
 * Downloads the common logs matching `search` as a CSV file, in the current
 * view scope.
 */
export function CommonLogsExportButton(props: CommonLogsExportButtonProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { isAdminView: isAdmin } = useLogsViewScope()
  // The number of logs fetched so far, or null while no export runs.
  const [fetched, setFetched] = useState<number | null>(null)
  const exporting = fetched !== null

  const handleExport = async () => {
    setFetched(0)
    props.onExport?.()
    try {
      const { logs, truncated } = await fetchLogsForExport({
        isAdmin,
        // The export pages through the list itself.
        params: buildApiParams({
          page: 1,
          pageSize: 1,
          searchParams: props.search,
          isAdmin,
        }),
        onProgress: setFetched,
      })
      if (logs.length === 0) {
        toast.info(t('No logs to export'))
        return
      }
      const blob = new Blob([buildLogsCsv(logs, { isAdmin, t })], {
        type: 'text/csv;charset=utf-8',
      })
      const url = URL.createObjectURL(blob)
      const link = document.createElement('a')
      link.href = url
      link.download = `usage-logs-${dayjs().format('YYYYMMDD-HHmmss')}.csv`
      document.body.append(link)
      link.click()
      link.remove()
      URL.revokeObjectURL(url)
      if (truncated) {
        toast.warning(
          t(
            'Exported the newest {{rows}} logs. Narrow the time range to export the rest.',
            { rows: formatNumber(LOG_EXPORT_MAX_ROWS, locale) }
          )
        )
      } else {
        toast.success(
          t('Exported {{rows}} logs', {
            rows: formatNumber(logs.length, locale),
          })
        )
      }
    } catch (error) {
      handleServerError(error, t('Failed to export logs'))
    } finally {
      setFetched(null)
    }
  }

  return (
    <Button
      type='button'
      variant='outline'
      onClick={handleExport}
      disabled={exporting}
      aria-busy={exporting}
    >
      {exporting ? (
        <Loader2 className='animate-spin' aria-hidden='true' />
      ) : (
        <Download aria-hidden='true' />
      )}
      {exporting
        ? t('Exporting ({{rows}})', { rows: formatNumber(fetched, locale) })
        : t('Export')}
    </Button>
  )
}
