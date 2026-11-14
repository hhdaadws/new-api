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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test } from 'vitest'

import type { UsageLog } from '../../data/schema'
import type { ErrorKeywordRetryError, LogOtherData } from '../../types'
import { DetailsDialog } from '../dialogs/details-dialog'

const queryClients: QueryClient[] = []

function makeLog(other: LogOtherData): UsageLog {
  return {
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 2,
    content: '',
    username: 'user',
    token_name: 'token',
    model_name: 'gpt-test',
    quota: 10,
    prompt_tokens: 1,
    completion_tokens: 1,
    use_time: 1,
    is_stream: false,
    channel: 2,
    channel_name: 'backup',
    token_id: 1,
    group: 'default',
    ip: '',
    other: JSON.stringify(other),
    request_id: 'req-1',
    upstream_request_id: '',
  }
}

// A log written before retry chains holds the matching error as an object.
const legacyRetryError: ErrorKeywordRetryError = {
  channel_id: 7,
  keyword: 'context length',
  status_code: 400,
  message: 'maximum context length exceeded',
}

function renderDetails(
  isAdmin: boolean,
  retryErrors:
    | ErrorKeywordRetryError
    | ErrorKeywordRetryError[] = legacyRetryError
): void {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const freshAt = Date.now() + 60_000
  queryClient.setQueryData(['status'], {}, { updatedAt: freshAt })
  queryClients.push(queryClient)

  render(
    <QueryClientProvider client={queryClient}>
      <DetailsDialog
        log={makeLog({ admin_info: { error_keyword_retry: retryErrors } })}
        isAdmin={isAdmin}
        isRoot={false}
        open
        onOpenChange={() => undefined}
      />
    </QueryClientProvider>
  )
}

afterEach(() => {
  for (const queryClient of queryClients) {
    queryClient.clear()
  }
  queryClients.length = 0
})

describe('usage log error keyword retry', () => {
  test('shows admins the error that triggered the retry', () => {
    renderDetails(true)

    expect(screen.getByText('Original Channel Error')).toBeInTheDocument()
    expect(screen.getByText('7')).toBeInTheDocument()
    expect(screen.getByText('context length')).toBeInTheDocument()
    expect(
      screen.getByText('maximum context length exceeded')
    ).toBeInTheDocument()
  })

  test('shows admins every error of the retry chain in attempt order', () => {
    renderDetails(true, [
      legacyRetryError,
      { channel_id: 8, status_code: 502, message: 'chain hop is down' },
    ])

    const original = screen.getByText('Original Channel Error')
    const hop = screen.getByText('Retry Chain Error #1')
    expect(
      original.compareDocumentPosition(hop) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy()
    expect(screen.getByText('8')).toBeInTheDocument()
    expect(screen.getByText('chain hop is down')).toBeInTheDocument()
    expect(screen.getAllByText('Matched Keyword')).toHaveLength(1)
  })

  test('hides the error that triggered the retry from non-admin users', () => {
    renderDetails(false)

    expect(screen.queryByText('Original Channel Error')).toBeNull()
    expect(screen.queryByText('maximum context length exceeded')).toBeNull()
  })
})
