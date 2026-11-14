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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { getCoreRowModel, useReactTable } from '@tanstack/react-table'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { CommonLogsExportButton } from '../common-logs-export-button'
import { CommonLogsFilterBar } from '../common-logs-filter-bar'
import { UsageLogsProvider } from '../usage-logs-provider'

type Download = { filename: string; blob: Blob }

function captureDownloads(): Download[] {
  const downloads: Download[] = []
  let currentBlob: Blob
  vi.stubGlobal(
    'URL',
    Object.assign(class extends URL {}, {
      createObjectURL: vi.fn((blob: Blob) => {
        currentBlob = blob
        return 'blob:usage-logs-export'
      }),
      revokeObjectURL: vi.fn(),
    })
  )
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(
    function (this: HTMLAnchorElement) {
      downloads.push({ filename: this.download, blob: currentBlob })
    }
  )
  return downloads
}

function readDownload(download: Download): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.addEventListener('load', () => resolve(String(reader.result)), {
      once: true,
    })
    reader.addEventListener('error', () => reject(reader.error), { once: true })
    reader.readAsText(download.blob)
  })
}

function logsResponse(items: Array<Record<string, unknown>>) {
  return { data: { success: true, data: { items, total: items.length } } }
}

function requestedLogParams(): URLSearchParams {
  const url = vi
    .mocked(api.get)
    .mock.calls.map(([requested]) => String(requested))
    .find((requested) => requested.startsWith('/api/log/self?'))
  return new URLSearchParams(url?.split('?')[1])
}

function renderExportButton(onExport?: () => void): void {
  render(
    <UsageLogsProvider>
      <CommonLogsExportButton
        search={{ model: 'gpt-test', startTime: 1000000, endTime: 2000000 }}
        onExport={onExport}
      />
    </UsageLogsProvider>
  )
}

function FilterBarFixture() {
  const table = useReactTable({
    data: [],
    columns: [],
    getCoreRowModel: getCoreRowModel(),
  })
  return (
    <UsageLogsProvider>
      <CommonLogsFilterBar table={table} />
    </UsageLogsProvider>
  )
}

async function renderFilterBar() {
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const logs = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    component: FilterBarFixture,
    validateSearch: (search: Record<string, unknown>) => search,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([logs])]),
    history: createMemoryHistory({
      initialEntries: [
        '/usage-logs/common?model=old-model&startTime=1000000&endTime=2000000',
      ],
    }),
  })
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByRole('button', { name: 'Export' })
  return router
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  useAuthStore.getState().auth.setUser({ id: 1, username: 'alice', role: 1 })
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.setUser(null)
})

test('exporting downloads the given filters as CSV and frees the button', async () => {
  const downloads = captureDownloads()
  vi.spyOn(api, 'get').mockResolvedValue(
    logsResponse([
      {
        id: 1,
        user_id: 1,
        created_at: 1500,
        type: 5,
        content: 'quota exceeded',
        model_name: 'gpt-test',
        token_name: 'main',
        token_id: 1,
        group: 'default',
      },
    ])
  )
  const onExport = vi.fn()
  const user = userEvent.setup()
  renderExportButton(onExport)

  await user.click(screen.getByRole('button', { name: 'Export' }))

  await waitFor(() => expect(downloads).toHaveLength(1))
  expect(onExport).toHaveBeenCalledOnce()
  const params = requestedLogParams()
  expect(params.get('model_name')).toBe('gpt-test')
  expect(params.get('start_timestamp')).toBe('1000')
  expect(params.get('end_timestamp')).toBe('2000')
  expect(downloads[0].filename).toMatch(/^usage-logs-\d{8}-\d{6}\.csv$/)
  const csv = await readDownload(downloads[0])
  const [header, row] = csv.replace(/^\uFEFF/, '').split('\r\n')
  expect(header.split(',').slice(0, 5)).toEqual([
    'Time',
    'Type',
    'Token',
    'Group',
    'Model',
  ])
  expect(row.split(',').at(-1)).toBe('quota exceeded')
  expect(screen.getByRole('button', { name: 'Export' })).toBeEnabled()
})

test('the button is busy and disabled while the export runs', async () => {
  captureDownloads()
  let respond: (value: unknown) => void = () => undefined
  vi.spyOn(api, 'get').mockReturnValue(
    new Promise((resolve) => {
      respond = resolve
    })
  )
  const user = userEvent.setup()
  renderExportButton()

  await user.click(screen.getByRole('button', { name: 'Export' }))

  const busy = await screen.findByRole('button', { name: 'Exporting (0)' })
  expect(busy).toBeDisabled()
  expect(busy).toHaveAttribute('aria-busy', 'true')
  respond(logsResponse([]))
  expect(await screen.findByRole('button', { name: 'Export' })).toBeEnabled()
})

test.each([
  ['no matching logs', logsResponse([])],
  [
    'a failed page',
    { data: { success: false, message: 'Failed to query logs' } },
  ],
])('%s downloads nothing', async (_, response) => {
  const downloads = captureDownloads()
  vi.spyOn(api, 'get').mockResolvedValue(response)
  const user = userEvent.setup()
  renderExportButton()

  await user.click(screen.getByRole('button', { name: 'Export' }))

  await waitFor(() => expect(api.get).toHaveBeenCalledTimes(1))
  expect(await screen.findByRole('button', { name: 'Export' })).toBeEnabled()
  expect(downloads).toHaveLength(0)
})

test('exporting from the filter bar uses and applies filters not yet searched', async () => {
  const downloads = captureDownloads()
  vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url.startsWith('/api/log/self?')) {
      return logsResponse([
        { id: 1, user_id: 1, created_at: 1500, type: 2, content: '' },
      ])
    }
    return {
      data: {
        success: true,
        data:
          url === '/api/user/self/groups' ? {} : { quota: 0, rpm: 0, tpm: 0 },
      },
    }
  })
  const user = userEvent.setup()
  const router = await renderFilterBar()

  fireEvent.change(screen.getByPlaceholderText('Model Name'), {
    target: { value: 'new-model' },
  })
  await user.click(screen.getByRole('button', { name: 'Export' }))

  await waitFor(() => expect(downloads).toHaveLength(1))
  expect(requestedLogParams().get('model_name')).toBe('new-model')
  expect(router.state.location.search).toMatchObject({ model: 'new-model' })
})
