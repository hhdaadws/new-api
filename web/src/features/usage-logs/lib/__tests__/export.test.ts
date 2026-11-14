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
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import type { UsageLog } from '../../data/schema'
import {
  buildLogsCsv,
  fetchLogsForExport,
  LOG_EXPORT_MAX_ROWS,
  toCsvCell,
} from '../export'

const t = (key: string) => key

function makeLog(overrides: Partial<UsageLog>): UsageLog {
  return {
    id: 1,
    user_id: 1,
    created_at: 0,
    type: 2,
    content: '',
    username: 'alice',
    token_name: 'main',
    model_name: 'gpt-test',
    quota: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    use_time: 0,
    is_stream: false,
    channel: 0,
    channel_name: '',
    token_id: 1,
    group: 'default',
    ip: '',
    other: '',
    request_id: '',
    upstream_request_id: '',
    ...overrides,
  }
}

describe('toCsvCell', () => {
  it.each([
    ['plain text stays as is', 'gpt-test', 'gpt-test'],
    ['a comma quotes the cell', 'a,b', '"a,b"'],
    ['quotes are doubled inside a quoted cell', 'say "hi"', '"say ""hi"""'],
    ['a line break quotes the cell', 'line 1\nline 2', '"line 1\nline 2"'],
    ['a formula is shown as text', '=SUM(A1:A2)', "'=SUM(A1:A2)"],
    ['a leading at sign is shown as text', '@cmd', "'@cmd"],
    ['a leading minus in text is shown as text', '-1+1', "'-1+1"],
  ])('%s', (_, value, expected) => {
    expect(toCsvCell(value)).toBe(expected)
  })

  it('numbers stay numeric, negative ones included', () => {
    expect(toCsvCell(-12)).toBe('-12')
  })
})

describe('buildLogsCsv', () => {
  const consume = makeLog({
    type: 2,
    username: '=HYPERLINK("x")',
    channel: 7,
    is_stream: true,
    use_time: 3,
    prompt_tokens: 120,
    completion_tokens: 30,
    ip: '192.0.2.1',
    request_id: 'req-1',
    content: 'model ratio 1, group ratio 1',
  })
  const error = makeLog({
    type: 5,
    content: 'status_code=429, quota exceeded',
  })

  it('a user export has no user or channel column and starts with a byte order mark', () => {
    const csv = buildLogsCsv([consume], { isAdmin: false, t })
    expect(csv.startsWith('﻿')).toBe(true)
    expect(csv.slice(1).split('\r\n')[0]).toBe(
      'Time,Type,Token,Group,Model,Stream,Duration (s),Input Tokens,Output Tokens,Cost,IP,Request ID,Details'
    )
  })

  it('an admin export adds the user and the channel id', () => {
    const [header, row] = buildLogsCsv([consume], { isAdmin: true, t })
      .slice(1)
      .split('\r\n')
    expect(header).toBe(
      'Time,Type,User,Token,Group,Model,Channel ID,Stream,Duration (s),Input Tokens,Output Tokens,Cost,IP,Request ID,Details'
    )
    const cells = row.split(',')
    expect(cells[1]).toBe('Consume')
    expect(cells[2]).toBe('"\'=HYPERLINK(""x"")"')
    expect(cells[6]).toBe('7')
    expect(cells.slice(7, 11)).toEqual(['Stream', '3', '120', '30'])
    expect(cells.slice(12)).toEqual([
      '192.0.2.1',
      'req-1',
      '"model ratio 1',
      ' group ratio 1"',
    ])
  })

  it('an error log carries its error as details and no stream type', () => {
    const lines = buildLogsCsv([consume, error], { isAdmin: false, t })
      .slice(1)
      .split('\r\n')
    expect(lines).toHaveLength(4)
    expect(lines[3]).toBe('')
    const cells = lines[2].split(',')
    expect(cells[1]).toBe('Error')
    expect(cells[5]).toBe('Non-stream')
    expect(cells.at(-2)).toBe('"status_code=429')
    expect(cells.at(-1)).toBe(' quota exceeded"')
  })
})

describe('fetchLogsForExport', () => {
  const now = 1_800_000_000
  let requested: URLSearchParams[]

  function servePages(total: number) {
    vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
      const params = new URLSearchParams(url.split('?')[1])
      requested.push(params)
      const page = Number(params.get('p'))
      const pageSize = Number(params.get('page_size'))
      const start = (page - 1) * pageSize
      const count = Math.max(0, Math.min(pageSize, total - start))
      return {
        data: {
          success: true,
          data: {
            items: Array.from({ length: count }, (_, index) =>
              makeLog({ id: start + index + 1 })
            ),
            total,
          },
        },
      }
    })
  }

  beforeEach(() => {
    requested = []
    vi.spyOn(Date, 'now').mockReturnValue(now * 1000)
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('pages through the filtered list until a short page and stops at the start time', async () => {
    servePages(130)
    const progress: number[] = []
    const result = await fetchLogsForExport({
      isAdmin: false,
      params: {
        model_name: 'gpt-test',
        start_timestamp: 1,
        end_timestamp: now + 3600,
      },
      onProgress: (count) => progress.push(count),
    })

    expect(result.logs).toHaveLength(130)
    expect(result.truncated).toBe(false)
    expect(progress).toEqual([100, 130])
    expect(vi.mocked(api.get).mock.calls[0][0]).toMatch(/^\/api\/log\/self\?/)
    expect(requested.map((params) => params.get('p'))).toEqual(['1', '2'])
    for (const params of requested) {
      expect(params.get('page_size')).toBe('100')
      expect(params.get('model_name')).toBe('gpt-test')
      expect(params.get('end_timestamp')).toBe(String(now))
    }
  })

  it('an end time in the past is kept and admins read the full list', async () => {
    servePages(1)
    await fetchLogsForExport({
      isAdmin: true,
      params: { end_timestamp: now - 60 },
    })
    expect(vi.mocked(api.get).mock.calls[0][0]).toMatch(/^\/api\/log\?/)
    expect(requested[0].get('end_timestamp')).toBe(String(now - 60))
  })

  it.each([
    [LOG_EXPORT_MAX_ROWS, false],
    [LOG_EXPORT_MAX_ROWS + 1, true],
  ])(
    '%i matching logs export the first rows with truncated=%s',
    async (total, truncated) => {
      servePages(total)
      const result = await fetchLogsForExport({ isAdmin: false, params: {} })
      expect(result.logs).toHaveLength(LOG_EXPORT_MAX_ROWS)
      expect(result.truncated).toBe(truncated)
    }
  )

  it('a failed page fails the export with the server message', async () => {
    servePages(250)
    vi.mocked(api.get).mockResolvedValueOnce({
      data: {
        success: true,
        data: {
          items: Array.from({ length: 100 }, () => makeLog({})),
          total: 250,
        },
      },
    })
    vi.mocked(api.get).mockResolvedValueOnce({
      data: { success: false, message: 'Failed to query logs' },
    })
    await expect(
      fetchLogsForExport({ isAdmin: false, params: {} })
    ).rejects.toThrow('Failed to query logs')
  })
})
