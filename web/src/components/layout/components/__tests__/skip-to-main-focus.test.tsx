import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, test, vi } from 'vitest'

import { useAuthStore } from '@/stores/auth-store'

import { AuthenticatedLayout } from '../authenticated-layout'

vi.mock('../app-header', () => ({ AppHeader: () => <header /> }))
vi.mock('../app-sidebar', () => ({ AppSidebar: () => <aside /> }))
vi.mock('@/components/command-menu', () => ({ CommandMenu: () => null }))
vi.mock('@/components/page-transition', () => ({
  AnimatedOutlet: () => <div>outlet</div>,
}))

afterEach(() => {
  cleanup()
  useAuthStore.setState((state) => ({
    auth: { ...state.auth, user: null },
  }))
})

describe('AuthenticatedLayout skip-to-main focus', () => {
  test('clicking Skip to Main moves focus onto #content main landmark', async () => {
    const user = userEvent.setup()
    useAuthStore.setState((state) => ({
      auth: {
        ...state.auth,
        user: {
          id: 1,
          username: 'tester',
          display_name: 'Tester',
          role: 1,
          status: 1,
          email: 'tester@example.com',
          quota: 0,
          used_quota: 0,
          request_count: 0,
          group: 'default',
          aff_code: '',
          aff_count: 0,
          aff_quota: 0,
          aff_history_quota: 0,
          inviter_id: 0,
          deleted_at: null,
          stripe_customer: '',
          creem_customer: '',
        },
      },
    }))

    render(
      <AuthenticatedLayout>
        <div>Page body</div>
      </AuthenticatedLayout>
    )

    const skipLink = screen.getByRole('link', { name: 'Skip to Main' })
    const main = document.querySelector<HTMLElement>('#content')
    expect(main).not.toBeNull()
    expect(main).toHaveAttribute('tabindex', '-1')

    await user.click(skipLink)
    expect(document.activeElement).toBe(main)
  })
})
