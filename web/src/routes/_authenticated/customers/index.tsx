import { createFileRoute, redirect } from '@tanstack/react-router'

import { ADMIN_MENU_IDS, requireAdminMenu } from '@/lib/admin-menu-access'

export const Route = createFileRoute('/_authenticated/customers/')({
  beforeLoad: () => {
    requireAdminMenu(ADMIN_MENU_IDS.EMPLOYEES)
    throw redirect({
      to: '/employees',
      replace: true,
    })
  },
})
