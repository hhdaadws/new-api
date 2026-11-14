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
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as ModelsRoute } from '@/routes/_authenticated/system-settings/models/$section'
import { Route as OperationsRoute } from '@/routes/_authenticated/system-settings/operations/$section'
import { Route as PoliciesRoute } from '@/routes/_authenticated/system-settings/request-policies/$section'
import { Route as PolicyIndexRoute } from '@/routes/_authenticated/system-settings/request-policies/index'
import { Route as SecurityRoute } from '@/routes/_authenticated/system-settings/security/$section'
import { useAuthStore } from '@/stores/auth-store'

import { RequestPolicies } from '..'
import {
  defaultRequestPolicySettings,
  type RequestPolicySettings,
} from '../defaults'

type PolicyBeforeLoad = (context: { params: { section: string } }) => void

let queryClient: QueryClient
let settings: RequestPolicySettings

// Channels offered by the error keyword retry editor.
const retryChannels = [
  { id: 1, name: 'Primary', group: 'default', status: 1 },
  { id: 2, name: 'Backup', group: 'vip', status: 1 },
  { id: 3, name: 'Spare', group: 'default,vip', status: 2 },
]

function optionsResponse() {
  return {
    success: true,
    data: Object.entries(settings).map(([key, value]) => ({
      key,
      value: String(value),
    })),
  }
}

async function renderPolicies(path: string) {
  const root = createRootRoute()
  const authenticated = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const policyRoute = createRoute({
    getParentRoute: () => authenticated,
    path: '/system-settings/request-policies/$section',
    beforeLoad: PoliciesRoute.options.beforeLoad as PolicyBeforeLoad,
    component: RequestPolicies,
  })
  const routes = [
    policyRoute,
    createRoute({
      getParentRoute: () => authenticated,
      path: '/system-settings/request-policies/',
      beforeLoad: PolicyIndexRoute.options.beforeLoad as () => void,
    }),
    createRoute({
      getParentRoute: () => authenticated,
      path: '/system-settings/models/$section',
      beforeLoad: ModelsRoute.options.beforeLoad as PolicyBeforeLoad,
    }),
    createRoute({
      getParentRoute: () => authenticated,
      path: '/system-settings/security/$section',
      beforeLoad: SecurityRoute.options.beforeLoad as PolicyBeforeLoad,
    }),
    createRoute({
      getParentRoute: () => authenticated,
      path: '/system-settings/operations/$section',
      beforeLoad: OperationsRoute.options.beforeLoad as PolicyBeforeLoad,
    }),
  ]
  const router = createRouter({
    routeTree: root.addChildren([authenticated.addChildren(routes)]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await act(() => router.load())
  return router
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => undefined)
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  settings = {
    ...defaultRequestPolicySettings,
    RetryTimes: 2,
    AutomaticRetryStatusCodes: '429,500-503',
    AutomaticDisableChannelEnabled: true,
    AutomaticEnableChannelEnabled: true,
    'monitor_setting.auto_test_channel_enabled': true,
    CheckSensitiveEnabled: true,
    CheckSensitiveOnPromptEnabled: true,
    SensitiveWords: 'blocked',
    'channel_affinity_setting.rules': JSON.stringify([
      {
        name: 'Existing session rule',
        model_regex: ['gpt-.*'],
        path_regex: ['/v1/chat/completions'],
        key_sources: [{ type: 'request_header', key: 'X-Session-ID' }],
        ttl_seconds: 600,
        skip_retry_on_failure: true,
        include_using_group: true,
        include_model_name: false,
        include_rule_name: true,
        param_override_template: { temperature: 0 },
      },
    ]),
  }
  vi.spyOn(api, 'patch').mockResolvedValue({
    data: {
      success: true,
      data: { options: {} },
    },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/option/') return { data: optionsResponse() }
    if (url === '/api/group/') {
      return { data: { success: true, data: ['vip', 'default'] } }
    }
    if (url === '/api/channel/search') {
      return {
        data: {
          success: true,
          data: { items: retryChannels, total: retryChannels.length },
        },
      }
    }
    if (url === '/api/option/request_policy') {
      return {
        data: {
          success: true,
          data: {
            options: Object.fromEntries(
              Object.entries(settings).map(([key, value]) => [
                key,
                String(value),
              ])
            ),
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: {
          enabled: false,
          total: 0,
          unknown: 0,
          by_rule_name: {},
          cache_capacity: 100000,
          cache_algo: 'lru',
        },
      },
    }
  })
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

afterEach(() => {
  cleanup()
  queryClient.clear()
  useAuthStore.getState().auth.reset()
})

describe('request policy settings', () => {
  it.each([
    ['retry', 'Save Changes'],
    ['health', 'Save Changes'],
    ['filtering', 'Save sensitive words'],
    ['affinity', 'Save Changes'],
    ['error-alerts', 'Save Changes'],
    ['error-keyword-retry', 'Save Changes'],
  ])(
    'opening %s and saving unchanged values does not write options',
    async (section, saveLabel) => {
      await renderPolicies(`/system-settings/request-policies/${section}`)
      const save = await screen.findByRole('button', { name: saveLabel })
      expect(api.put).not.toHaveBeenCalled()
      await userEvent.click(save)
      await waitFor(() => expect(save).toBeEnabled())
      expect(api.put).not.toHaveBeenCalled()
    }
  )

  it.each([
    [
      'health',
      'Channel test concurrency',
      '4',
      'monitor_setting.channel_test_concurrency',
      4,
    ],
  ])(
    'saving a changed %s field writes only that original option key',
    async (section, label, input, key, value) => {
      await renderPolicies(`/system-settings/request-policies/${section}`)
      fireEvent.change(await screen.findByRole('spinbutton', { name: label }), {
        target: { value: input },
      })
      await userEvent.click(
        screen.getByRole('button', { name: 'Save Changes' })
      )
      await waitFor(() =>
        expect(api.patch).toHaveBeenCalledExactlyOnceWith(
          '/api/option/request_policy',
          { options: { [key]: String(value) } }
        )
      )
    }
  )

  it('turning filtering off preserves the prompt switch and keyword list', async () => {
    await renderPolicies('/system-settings/request-policies/filtering')
    await userEvent.click(
      await screen.findByRole('switch', { name: 'Enable filtering' })
    )
    const prompt = screen.getByRole('switch', { name: 'Inspect user prompts' })
    expect(prompt).toHaveAttribute('aria-disabled', 'true')
    expect(prompt).toBeChecked()
    expect(
      screen.getByRole('textbox', { name: 'Blocked keywords' })
    ).toHaveValue('blocked')
    await userEvent.click(
      screen.getByRole('button', { name: 'Save sensitive words' })
    )
    await waitFor(() =>
      expect(api.patch).toHaveBeenCalledExactlyOnceWith(
        '/api/option/request_policy',
        { options: { CheckSensitiveEnabled: 'false' } }
      )
    )
  })

  it('refreshing another policy keeps unsaved filter text', async () => {
    await renderPolicies('/system-settings/request-policies/filtering')
    const keywords = await screen.findByRole('textbox', {
      name: 'Blocked keywords',
    })
    fireEvent.change(keywords, { target: { value: 'unsaved' } })
    settings.RetryTimes = 5
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ['system-options'] })
    })
    expect(keywords).toHaveValue('unsaved')
  })

  it('invalid retry status ranges show validation and do not write options', async () => {
    await renderPolicies('/system-settings/request-policies/retry')
    const codes = await screen.findByRole('textbox', {
      name: 'Auto-retry status codes',
    })
    expect(codes).toBeVisible()
    expect(
      screen.queryByRole('button', { name: 'Advanced settings' })
    ).not.toBeInTheDocument()
    fireEvent.change(codes, { target: { value: '599-500' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    expect(codes).toHaveAttribute('aria-invalid', 'true')
    expect(api.put).not.toHaveBeenCalled()
  })

  it('a rejected save keeps the edited retry value and allows another save', async () => {
    vi.mocked(api.patch).mockResolvedValue({
      data: { success: false, message: 'Save rejected' },
    })
    await renderPolicies('/system-settings/request-policies/retry')
    const retries = await screen.findByRole('spinbutton', {
      name: 'Maximum retries',
    })
    fireEvent.change(retries, { target: { value: '4' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Save Changes' })).toBeEnabled()
    )
    expect(retries).toHaveValue(4)
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() => expect(api.patch).toHaveBeenCalledTimes(2))
  })

  it('failed initial loading shows a retry action instead of editable fallback values', async () => {
    vi.mocked(api.get).mockRejectedValueOnce(new Error('Unavailable'))
    await renderPolicies('/system-settings/request-policies/retry')
    expect(await screen.findByText('Failed to load settings')).toBeVisible()
    expect(screen.queryByRole('spinbutton')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(
      await screen.findByRole('spinbutton', {
        name: 'Maximum retries',
      })
    ).toHaveValue(2)
    expect(api.put).not.toHaveBeenCalled()
  })

  it('turning scheduled checks off explains recovery without changing the recovery setting', async () => {
    await renderPolicies('/system-settings/request-policies/health')
    await userEvent.click(
      await screen.findByRole('switch', { name: 'Scheduled channel tests' })
    )
    expect(
      screen.getByText(
        'Scheduled recovery is off. Bulk channel tests can still re-enable automatically disabled channels.'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('switch', { name: 'Re-enable on success' })
    ).toBeChecked()
    expect(api.put).not.toHaveBeenCalled()
  })

  it('the affinity cache section opens with the keyboard and keeps the existing values', async () => {
    await renderPolicies('/system-settings/request-policies/affinity')
    const toggle = await screen.findByRole('button', {
      name: 'Affinity cache settings',
    })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    toggle.focus()
    await userEvent.keyboard('{Enter}')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(
      screen.getByRole('spinbutton', { name: 'Maximum cached sessions' })
    ).toHaveValue(100000)
    expect(
      screen.getByRole('spinbutton', {
        name: 'Default session lifetime (seconds)',
      })
    ).toHaveValue(3600)
    expect(api.put).not.toHaveBeenCalled()
  })

  it('saving edited interception keywords writes only the normalized JSON array', async () => {
    settings['upstream_error_interception.keywords'] = '["quota exceeded"]'
    await renderPolicies('/system-settings/request-policies/error-interception')
    const keywords = await screen.findByRole('textbox', {
      name: 'Error keywords',
    })
    expect(keywords).toHaveValue('quota exceeded')
    fireEvent.change(keywords, {
      target: { value: '  quota exceeded \n\nQUOTA EXCEEDED\nrate limit' },
    })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'upstream_error_interception.keywords',
        value: '["quota exceeded","rate limit"]',
      })
    )
  })

  it('turning on quota error interception writes only that option', async () => {
    await renderPolicies('/system-settings/request-policies/error-interception')
    const quotaSwitch = await screen.findByRole('switch', {
      name: 'Also intercept insufficient quota errors',
    })
    expect(quotaSwitch).not.toBeChecked()
    await userEvent.click(quotaSwitch)
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'upstream_error_interception.intercept_quota_errors',
        value: true,
      })
    )
  })

  it('an interception status code outside 400-599 shows validation and does not write options', async () => {
    await renderPolicies('/system-settings/request-policies/error-interception')
    const statusCode = await screen.findByRole('spinbutton', {
      name: 'Response status code',
    })
    expect(statusCode).toHaveValue(502)
    fireEvent.change(statusCode, { target: { value: '600' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(statusCode).toHaveAttribute('aria-invalid', 'true')
    )
    expect(api.put).not.toHaveBeenCalled()
  })

  it('saving alert tokens writes the distinct token list and clears the editor', async () => {
    await renderPolicies('/system-settings/request-policies/error-alerts')
    fireEvent.change(
      await screen.findByRole('spinbutton', {
        name: 'Errors per minute threshold',
      }),
      { target: { value: '5' } }
    )
    const tokens = screen.getByRole('textbox', { name: 'PushPlus tokens' })
    fireEvent.change(tokens, {
      target: { value: ' token-a\ntoken-b, token-a\n' },
    })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() => expect(tokens).toHaveValue(''))
    expect(api.put).toHaveBeenCalledTimes(2)
    expect(api.put).toHaveBeenNthCalledWith(1, '/api/option/', {
      key: 'channel_error_alert.threshold',
      value: 5,
    })
    expect(api.put).toHaveBeenNthCalledWith(2, '/api/option/', {
      key: 'channel_error_alert.pushplus_tokens',
      value: '["token-a","token-b"]',
    })
  })

  it('sending a test notification calls the test endpoint without saving the form', async () => {
    vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: true, data: [{ token: 'toke****en-a', success: true }] },
    })
    await renderPolicies('/system-settings/request-policies/error-alerts')
    await userEvent.click(
      await screen.findByRole('button', { name: 'Send test notification' })
    )
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledExactlyOnceWith(
        '/api/option/channel_error_alert/test'
      )
    )
    expect(api.put).not.toHaveBeenCalled()
  })

  it('an administrator without root access cannot edit alert tokens or send a test', async () => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'operator',
      role: ROLE.ADMIN,
      permissions: {
        admin_permissions: { system_setting: { read: true, write: true } },
      },
    })
    await renderPolicies('/system-settings/request-policies/error-alerts')
    expect(
      await screen.findByRole('textbox', { name: 'PushPlus tokens' })
    ).toBeDisabled()
    expect(
      screen.queryByRole('button', { name: 'Send test notification' })
    ).not.toBeInTheDocument()
  })

  it('adding a retry rule saves the rules before turning the feature on', async () => {
    const user = userEvent.setup()
    await renderPolicies(
      '/system-settings/request-policies/error-keyword-retry'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Add retry rule' })
    )
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('combobox', { name: 'Group' }))
    await user.click(await screen.findByRole('option', { name: 'default' }))
    await user.click(within(dialog).getByRole('combobox', { name: 'Channel' }))
    expect(
      screen.queryByRole('option', { name: '#2 Backup' })
    ).not.toBeInTheDocument()
    await user.click(screen.getByRole('option', { name: '#1 Primary' }))
    fireEvent.change(
      within(dialog).getByRole('textbox', { name: 'Error keywords' }),
      { target: { value: ' context length \n\nContext Length\nquota' } }
    )
    await user.click(
      within(dialog).getByRole('combobox', { name: 'Retry chain' })
    )
    await user.click(screen.getByRole('option', { name: '#2 Backup' }))
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
    expect(screen.getByText('#1 Primary')).toBeVisible()
    expect(screen.getByText('#2 Backup')).toBeVisible()

    await user.click(
      screen.getByRole('switch', {
        name: 'Retry matching errors on a chosen channel',
      })
    )
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(2))
    expect(api.put).toHaveBeenNthCalledWith(1, '/api/option/', {
      key: 'error_keyword_retry.rules',
      value:
        '[{"group":"default","channel_id":1,"keywords":["context length","quota"],"retry_channel_ids":[2]}]',
    })
    expect(api.put).toHaveBeenNthCalledWith(2, '/api/option/', {
      key: 'error_keyword_retry.enabled',
      value: true,
    })
  })

  it('a retry rule without keywords stays in the dialog and is not added', async () => {
    const user = userEvent.setup()
    await renderPolicies(
      '/system-settings/request-policies/error-keyword-retry'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Add retry rule' })
    )
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('combobox', { name: 'Group' }))
    await user.click(await screen.findByRole('option', { name: 'default' }))
    await user.click(within(dialog).getByRole('combobox', { name: 'Channel' }))
    await user.click(screen.getByRole('option', { name: '#1 Primary' }))
    await user.click(
      within(dialog).getByRole('combobox', { name: 'Retry chain' })
    )
    await user.click(screen.getByRole('option', { name: '#2 Backup' }))
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(
      await within(dialog).findByText('Enter at least one keyword')
    ).toBeVisible()
    expect(
      within(dialog).getByRole('textbox', { name: 'Error keywords' })
    ).toHaveAttribute('aria-invalid', 'true')
    expect(dialog).toBeInTheDocument()
    expect(
      screen.getByText(
        'No retry rules yet. Add a rule to choose where a matching error is retried.'
      )
    ).toBeInTheDocument()
  })

  it('a retry chain keeps the order set in the dialog when saved', async () => {
    settings['error_keyword_retry.rules'] = JSON.stringify([
      {
        group: 'default',
        channel_id: 1,
        keywords: ['quota'],
        retry_channel_id: 2,
      },
    ])
    const user = userEvent.setup()
    await renderPolicies(
      '/system-settings/request-policies/error-keyword-retry'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Edit retry rule' })
    )
    const dialog = await screen.findByRole('dialog')
    const chain = within(dialog).getByRole('list', { name: 'Retry chain' })
    expect(within(chain).getByText('#2 Backup')).toBeVisible()
    const picker = within(dialog).getByRole('combobox', { name: 'Retry chain' })
    await user.click(picker)
    expect(
      screen.queryByRole('option', { name: '#2 Backup' })
    ).not.toBeInTheDocument()
    await user.click(screen.getByRole('option', { name: '#3 Spare' }))
    await user.click(
      within(chain).getByRole('button', { name: 'Move #3 Spare up' })
    )
    expect(
      within(chain)
        .getAllByRole('listitem')
        .map((item) => item.textContent)
    ).toEqual(['1#3 Spare', '2#2 Backup'])
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
    expect(screen.getByText('#3 Spare (Disabled) → #2 Backup')).toBeVisible()

    await user.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'error_keyword_retry.rules',
        value:
          '[{"group":"default","channel_id":1,"keywords":["quota"],"retry_channel_ids":[3,2]}]',
      })
    )
  })

  it('choosing another group clears a channel outside that group', async () => {
    const user = userEvent.setup()
    await renderPolicies(
      '/system-settings/request-policies/error-keyword-retry'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Add retry rule' })
    )
    const dialog = await screen.findByRole('dialog')
    const group = within(dialog).getByRole('combobox', { name: 'Group' })
    const channel = within(dialog).getByRole('combobox', { name: 'Channel' })
    await user.click(group)
    await user.click(await screen.findByRole('option', { name: 'default' }))
    await user.click(channel)
    await user.click(screen.getByRole('option', { name: '#1 Primary' }))
    expect(channel).toHaveValue('#1 Primary')
    await user.click(group)
    await user.click(await screen.findByRole('option', { name: 'vip' }))
    await waitFor(() => expect(channel).toHaveValue(''))
  })

  it('deleting a saved retry rule writes the remaining rules', async () => {
    settings['error_keyword_retry.rules'] = JSON.stringify([
      {
        group: 'default',
        channel_id: 1,
        keywords: ['quota'],
        retry_channel_id: 3,
      },
    ])
    const user = userEvent.setup()
    await renderPolicies(
      '/system-settings/request-policies/error-keyword-retry'
    )
    expect(await screen.findByText('#1 Primary')).toBeVisible()
    expect(screen.getByText('#3 Spare (Disabled)')).toBeVisible()
    await user.click(screen.getByRole('button', { name: 'More actions' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }))
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'error_keyword_retry.rules',
        value: '[]',
      })
    )
  })

  it.each([
    ['/system-settings/models/channel-affinity', 'routing'],
    ['/system-settings/models/routing-reliability', 'routing'],
    ['/system-settings/security/sensitive-words', 'filtering'],
    ['/system-settings/operations/monitoring', 'health'],
    ['/system-settings/request-policies/', 'routing'],
    ['/system-settings/request-policies/unknown', 'routing'],
  ])('%s opens the corresponding policy page', async (path, section) => {
    const router = await renderPolicies(path)
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        `/system-settings/request-policies/${section}`
      )
    )
    expect(api.put).not.toHaveBeenCalled()
  })
})
