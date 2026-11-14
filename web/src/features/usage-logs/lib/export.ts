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
import { formatLogQuota, formatTimestampToDate } from '@/lib/format'
import { createServerError } from '@/lib/server-error-message'

import { getAllLogs, getUserLogs } from '../api'
import type { UsageLog } from '../data/schema'
import type { GetLogsParams } from '../types'
import {
  logTokenName,
  parseLogOther,
  renderAuditContent,
  renderLogContent,
} from './format'
import {
  getLogTypeConfig,
  isDisplayableLogType,
  isTimingLogType,
} from './utils'

type Translate = (key: string, opts?: Record<string, unknown>) => string

/** The most logs one export writes; the log list counts no further. */
export const LOG_EXPORT_MAX_ROWS = 10000
// The log list serves at most 100 logs per page.
const LOG_EXPORT_PAGE_SIZE = 100

/**
 * Fetch every log matching the list filters in `params`, newest first, up to
 * LOG_EXPORT_MAX_ROWS, one page after another. Logs written while the export
 * runs would shift the pages, so it stops at the time it started. A failed
 * page fails the whole export.
 */
export async function fetchLogsForExport(options: {
  isAdmin: boolean
  params: GetLogsParams
  onProgress?: (count: number) => void
}): Promise<{ logs: UsageLog[]; truncated: boolean }> {
  const startedAt = Math.floor(Date.now() / 1000)
  const params: GetLogsParams = {
    ...options.params,
    end_timestamp: Math.min(
      options.params.end_timestamp ?? startedAt,
      startedAt
    ),
  }
  const fetchPage = async (page: number, pageSize: number) => {
    const pageParams = { ...params, p: page, page_size: pageSize }
    const result = options.isAdmin
      ? await getAllLogs(pageParams)
      : await getUserLogs(pageParams)
    if (!result?.success) throw createServerError(result)
    return (result.data?.items ?? []) as UsageLog[]
  }

  const logs: UsageLog[] = []
  for (let page = 1; logs.length < LOG_EXPORT_MAX_ROWS; page++) {
    const items = await fetchPage(page, LOG_EXPORT_PAGE_SIZE)
    logs.push(...items)
    options.onProgress?.(logs.length)
    if (items.length < LOG_EXPORT_PAGE_SIZE) {
      return { logs, truncated: false }
    }
  }
  // The list total stops counting at the limit, so look for one more log.
  const beyond = await fetchPage(LOG_EXPORT_MAX_ROWS + 1, 1)
  return { logs, truncated: beyond.length > 0 }
}

/**
 * Quote a CSV cell (RFC 4180). Text starting with a formula character gets a
 * leading apostrophe so a spreadsheet shows it instead of running it.
 */
export function toCsvCell(value: string | number): string {
  if (typeof value === 'number') return String(value)
  const text = /^[=+\-@\t\r]/.test(value) ? `'${value}` : value
  return /[",\r\n]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text
}

/**
 * Build the CSV file of exported logs with the list's columns in `t`'s
 * language. Admin exports also carry the user and the channel. The file
 * starts with a byte order mark so spreadsheets read it as UTF-8.
 */
export function buildLogsCsv(
  logs: UsageLog[],
  options: { isAdmin: boolean; t: Translate }
): string {
  const t = options.t
  const columns: Array<{
    header: string
    value: (log: UsageLog) => string | number
  }> = [
    {
      header: t('Time'),
      value: (log) => formatTimestampToDate(log.created_at),
    },
    { header: t('Type'), value: (log) => t(getLogTypeConfig(log.type).label) },
    ...(options.isAdmin
      ? [{ header: t('User'), value: (log: UsageLog) => log.username }]
      : []),
    { header: t('Token'), value: (log) => logTokenName(log, t) },
    { header: t('Group'), value: (log) => log.group },
    { header: t('Model'), value: (log) => log.model_name },
    ...(options.isAdmin
      ? [
          {
            header: t('Channel ID'),
            value: (log: UsageLog) => (log.channel > 0 ? log.channel : ''),
          },
        ]
      : []),
    {
      header: t('Stream'),
      value: (log) => {
        if (!isTimingLogType(log.type)) return ''
        return log.is_stream ? t('Stream') : t('Non-stream')
      },
    },
    {
      header: t('Duration (s)'),
      value: (log) => (isTimingLogType(log.type) ? log.use_time : ''),
    },
    { header: t('Input Tokens'), value: (log) => log.prompt_tokens },
    { header: t('Output Tokens'), value: (log) => log.completion_tokens },
    {
      header: t('Cost'),
      value: (log) =>
        isDisplayableLogType(log.type) ? formatLogQuota(log.quota) : '',
    },
    { header: t('IP'), value: (log) => log.ip },
    { header: t('Request ID'), value: (log) => log.request_id },
    {
      header: t('Details'),
      value: (log) => {
        const other = parseLogOther(log.other)
        return (
          renderAuditContent(other, t) ??
          renderLogContent(other, t) ??
          log.content
        )
      },
    },
  ]

  const lines = [
    columns.map((column) => toCsvCell(column.header)).join(','),
    ...logs.map((log) =>
      columns.map((column) => toCsvCell(column.value(log))).join(',')
    ),
  ]
  return `﻿${lines.join('\r\n')}\r\n`
}
