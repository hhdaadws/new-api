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
import { describe, expect, it } from 'vitest'

import {
  createErrorKeywordRetryRuleSchema,
  parseErrorKeywordRetryRules,
} from '../error-keyword-retry'

const rule = {
  group: 'default',
  channel_id: 1,
  keywords: ['context length'],
  retry_channel_ids: [2, 5],
}

describe('parseErrorKeywordRetryRules', () => {
  it('stored rules keep their saved order', () => {
    const second = { ...rule, keywords: ['quota'], retry_channel_ids: [3] }
    expect(parseErrorKeywordRetryRules(JSON.stringify([rule, second]))).toEqual(
      [rule, second]
    )
  })

  it.each(['', 'not json', '{}', '"rules"', 'null'])(
    'a stored value that is not a JSON array (%j) gives no rules',
    (stored) => {
      expect(parseErrorKeywordRetryRules(stored)).toEqual([])
    }
  )

  it('entries without a group, a channel, a retry channel or a keyword are dropped', () => {
    const stored = JSON.stringify([
      { ...rule, group: '' },
      { ...rule, channel_id: 0 },
      { ...rule, retry_channel_ids: ['2', 0] },
      { ...rule, keywords: [] },
      null,
      rule,
    ])
    expect(parseErrorKeywordRetryRules(stored)).toEqual([rule])
  })

  it('a rule saved before retry chains keeps its retry channel as a one-channel chain', () => {
    const stored = JSON.stringify([
      {
        group: 'default',
        channel_id: 1,
        keywords: ['quota'],
        retry_channel_id: 3,
      },
    ])
    expect(parseErrorKeywordRetryRules(stored)).toEqual([
      {
        group: 'default',
        channel_id: 1,
        keywords: ['quota'],
        retry_channel_ids: [3],
      },
    ])
  })

  it('invalid and repeated retry chain ids are dropped in chain order', () => {
    const stored = JSON.stringify([
      { ...rule, retry_channel_ids: [5, 'x', 2, 5, -1] },
    ])
    expect(parseErrorKeywordRetryRules(stored)).toEqual([
      { ...rule, retry_channel_ids: [5, 2] },
    ])
  })

  it('non-string keywords are dropped from a rule', () => {
    const stored = JSON.stringify([{ ...rule, keywords: [1, 'quota', null] }])
    expect(parseErrorKeywordRetryRules(stored)).toEqual([
      { ...rule, keywords: ['quota'] },
    ])
  })
})

describe('createErrorKeywordRetryRuleSchema', () => {
  const schema = createErrorKeywordRetryRuleSchema((key) => key)
  const valid = {
    group: 'default',
    channelId: '1',
    keywords: 'context length',
    retryChannelIds: ['2', '5'],
  }

  it('a complete rule is accepted', () => {
    expect(schema.safeParse(valid).success).toBe(true)
  })

  it('keywords made of blank lines are rejected', () => {
    const result = schema.safeParse({ ...valid, keywords: ' \n\n  ' })
    expect(result.success).toBe(false)
    expect(result.error?.issues[0]).toMatchObject({
      path: ['keywords'],
      message: 'Enter at least one keyword',
    })
  })

  it('a retry chain through the channel is rejected on the retry chain', () => {
    const result = schema.safeParse({ ...valid, retryChannelIds: ['2', '1'] })
    expect(result.success).toBe(false)
    expect(result.error?.issues[0]).toMatchObject({
      path: ['retryChannelIds'],
      message: 'The retry channel must differ from the channel',
    })
  })

  it.each([
    ['group', '', 'Choose a group'],
    ['channelId', '', 'Choose a channel'],
    ['retryChannelIds', [], 'Choose a retry channel'],
  ])('an empty %s is rejected with its message', (field, empty, message) => {
    const result = schema.safeParse({ ...valid, [field]: empty })
    expect(result.success).toBe(false)
    expect(result.error?.issues[0]).toMatchObject({ path: [field], message })
  })
})
