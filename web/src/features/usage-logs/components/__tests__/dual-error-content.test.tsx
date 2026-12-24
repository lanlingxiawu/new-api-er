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
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeAll, describe, expect, test, vi } from 'vitest'

import en from '@/i18n/locales/en.json'

import type { UsageLog } from '../../data/schema'
import { LogDetailBody } from '../dialogs/log-detail-body'

const errorLog: UsageLog = {
  id: 1,
  user_id: 1,
  created_at: 1,
  type: 5,
  content: 'original upstream error (request id: rid-1)',
  username: 'user',
  token_name: 'token',
  model_name: 'gpt-test',
  quota: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
  use_time: 0,
  is_stream: false,
  channel: 1,
  channel_name: '',
  token_id: 1,
  group: 'default',
  ip: '',
  other: '{}',
  request_id: 'rid-1',
  upstream_request_id: '',
}

beforeAll(async () => {
  await i18next.init({
    lng: 'en',
    resources: { en },
    interpolation: { escapeValue: false },
  })
})

afterEach(() => {
  vi.restoreAllMocks()
})

function renderBody(log: UsageLog, isAdmin = true): void {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  queryClient.setQueryData(['status'], {}, { updatedAt: Date.now() + 60_000 })
  queryClient.setQueryData(
    ['pricing'],
    { data: [], vendors: [] },
    { updatedAt: Date.now() + 60_000 }
  )
  render(
    <QueryClientProvider client={queryClient}>
      <LogDetailBody log={log} isAdmin={isAdmin} showStreamDiagnostic={false} />
    </QueryClientProvider>
  )
}

describe('log detail error message perspectives', () => {
  test('shows both original and user-facing messages with distinct labels', () => {
    renderBody({
      ...errorLog,
      replaced_content: 'service unavailable (request id: rid-1)',
    })

    expect(screen.getByText('Original message')).toBeVisible()
    expect(
      screen.getByText('original upstream error (request id: rid-1)')
    ).toBeVisible()
    expect(screen.getByText('User-facing message')).toBeVisible()
    expect(
      screen.getByText('service unavailable (request id: rid-1)')
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Copy Original message' })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Copy User-facing message' })
    ).toBeVisible()
  })

  test('shows only the original message when no replacement exists', () => {
    renderBody(errorLog)

    expect(
      screen.getByText('original upstream error (request id: rid-1)')
    ).toBeVisible()
    expect(screen.queryByText('Original message')).toBeNull()
    expect(screen.queryByText('User-facing message')).toBeNull()
  })

  test('ordinary user detail shows the replaced content as the only message', () => {
    renderBody(
      {
        ...errorLog,
        content: '模型暂时不可用，请稍后重试 (request id: rid-1)',
      },
      false
    )

    expect(
      screen.getByText('模型暂时不可用，请稍后重试 (request id: rid-1)')
    ).toBeVisible()
    expect(screen.queryByText('Original message')).toBeNull()
    expect(screen.queryByText('User-facing message')).toBeNull()
  })

  test('copies the original and user-facing messages independently', async () => {
    const user = userEvent.setup()
    const writeText = vi
      .spyOn(navigator.clipboard, 'writeText')
      .mockResolvedValue()
    renderBody({
      ...errorLog,
      replaced_content: 'service unavailable (request id: rid-1)',
    })

    await user.click(
      screen.getByRole('button', { name: 'Copy Original message' })
    )
    expect(writeText).toHaveBeenLastCalledWith(
      'original upstream error (request id: rid-1)'
    )

    await user.click(
      screen.getByRole('button', { name: 'Copy User-facing message' })
    )
    expect(writeText).toHaveBeenLastCalledWith(
      'service unavailable (request id: rid-1)'
    )
  })
})
