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
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, describe, expect, it } from 'vitest'

import type {
  AdminPermissionMatrix,
  PermissionCatalog,
} from '@/lib/admin-permissions'

import { AdminPermissionsEditor } from '../admin-permissions-editor'

const catalog: PermissionCatalog = {
  resources: [
    {
      resource: 'admin_menu.channels',
      label_key: 'Channels',
      group: 'admin-menu-operations',
      group_label_key: 'Operations & Business',
      sort: 101,
      actions: [
        {
          action: 'view',
          label_key: 'Visible and accessible',
          description_key:
            'Show this menu and allow access to its pages and APIs.',
        },
      ],
    },
    {
      resource: 'admin_menu.users',
      label_key: 'Users',
      group: 'admin-menu-operations',
      group_label_key: 'Operations & Business',
      sort: 103,
      actions: [
        {
          action: 'view',
          label_key: 'Visible and accessible',
          description_key:
            'Show this menu and allow access to its pages and APIs.',
        },
      ],
    },
    {
      resource: 'admin_menu.request_logs',
      label_key: 'Request Logs',
      group: 'admin-menu-platform',
      group_label_key: 'Platform & Settings',
      sort: 201,
      actions: [
        {
          action: 'view',
          label_key: 'Visible and accessible',
          description_key:
            'Show this menu and allow access to its pages and APIs.',
        },
        {
          action: 'view_detail',
          label_key: 'View details',
          description_key:
            "Open a request's full record, including request and response bodies.",
        },
      ],
    },
    {
      resource: 'system_settings.site.notice',
      label_key: 'System Notice',
      group: 'site',
      group_label_key: 'Site & Branding',
      sort: 105,
      actions: [
        {
          action: 'view',
          label_key: 'Visible',
          description_key: 'Show this system settings section.',
        },
        {
          action: 'edit',
          label_key: 'Allow editing',
          description_key:
            'Allow changing settings and running actions in this section.',
        },
      ],
    },
    {
      resource: 'system_settings.billing.quota',
      label_key: 'Quota Settings',
      group: 'billing',
      group_label_key: 'Billing & Payment',
      sort: 701,
      actions: [
        {
          action: 'view',
          label_key: 'Visible',
          description_key: 'Show this system settings section.',
        },
        {
          action: 'edit',
          label_key: 'Allow editing',
          description_key:
            'Allow changing settings and running actions in this section.',
        },
      ],
    },
    {
      resource: 'system_settings.security.sensitive-words',
      label_key: 'Sensitive Words',
      group: 'legacy',
      group_label_key: 'Legacy compatibility',
      sort: 1003,
      actions: [
        {
          action: 'view',
          label_key: 'Visible',
          description_key: 'Show this system settings section.',
        },
        {
          action: 'edit',
          label_key: 'Allow editing',
          description_key:
            'Allow changing settings and running actions in this section.',
        },
      ],
    },
    {
      resource: 'audit_security',
      label_key: 'Security monitoring',
      sort: 2,
      actions: [
        {
          action: 'read',
          label_key: 'View security alerts',
          description_key: 'View security alerts within your audit access.',
        },
        {
          action: 'manage',
          label_key: 'Manage security alerts',
          description_key:
            'Record the investigation status of security alerts.',
        },
      ],
    },
    {
      resource: 'audit',
      label_key: 'Audit Logs',
      sort: 1,
      actions: [
        {
          action: 'read',
          label_key: "View other accounts' audit logs",
          description_key: 'View audit records from user and admin roles.',
        },
        {
          action: 'export',
          label_key: 'Export audit logs',
          description_key: 'Export audit logs and manage export tasks.',
        },
      ],
    },
  ],
  roles: [
    {
      key: 'admin',
      name: 'Admin',
      built_in: true,
      superuser: false,
      grants: {
        'admin_menu.channels': { view: true },
      },
    },
  ],
}

function StatefulEditor({
  initialValue,
}: {
  initialValue?: AdminPermissionMatrix
}) {
  const [value, setValue] = useState<AdminPermissionMatrix | undefined>(
    initialValue
  )
  return (
    <AdminPermissionsEditor
      catalog={catalog}
      value={value}
      onChange={setValue}
    />
  )
}

afterEach(() => {
  cleanup()
})

describe('AdminPermissionsEditor', () => {
  it('hides retired legacy settings by default and supports search and group batch actions', async () => {
    render(<StatefulEditor />)

    await userEvent.click(
      screen.getByRole('button', { name: /System settings/ })
    )

    // Legacy compatibility scope is hidden when ungranted; only the 2 active
    // settings groups appear.
    expect(screen.queryByText('Legacy compatibility')).not.toBeInTheDocument()
    expect(screen.getByText('Site & Branding')).toBeVisible()
    expect(screen.getByText('Billing & Payment')).toBeVisible()

    // Searching expands matching groups and filters out non-matching ones.
    const search = screen.getByPlaceholderText(
      'Search setting groups or sections...'
    )
    await userEvent.type(search, 'Quota')
    expect(screen.queryByText('Site & Branding')).not.toBeInTheDocument()
    expect(screen.getByText('Quota Settings')).toBeVisible()

    // Checking Allow editing automatically checks Visible; unchecking Visible
    // clears Allow editing.
    const editQuota = screen.getByRole('checkbox', {
      name: 'Quota Settings - Allow editing',
    })
    const viewQuota = screen.getByRole('checkbox', {
      name: 'Quota Settings - Visible',
    })
    await userEvent.click(editQuota)
    expect(editQuota).toHaveAttribute('aria-checked', 'true')
    expect(viewQuota).toHaveAttribute('aria-checked', 'true')

    await userEvent.click(viewQuota)
    expect(viewQuota).toHaveAttribute('aria-checked', 'false')
    expect(editQuota).toHaveAttribute('aria-checked', 'false')

    // Clearing search restores both groups; Edit all grants both view & edit
    // and auto-expands the group so the granted cells are visible immediately.
    await userEvent.clear(search)
    const editAllButtons = screen.getAllByRole('button', { name: 'Edit all' })
    await userEvent.click(editAllButtons[0])
    expect(
      screen.getByRole('checkbox', { name: 'System Notice - Visible' })
    ).toHaveAttribute('aria-checked', 'true')
    expect(
      screen.getByRole('checkbox', { name: 'System Notice - Allow editing' })
    ).toHaveAttribute('aria-checked', 'true')

    // Clear resets the group without collapsing it under the user's cursor.
    const clearButtons = screen.getAllByRole('button', { name: 'Clear' })
    await userEvent.click(clearButtons[0])
    expect(
      screen.getByRole('checkbox', { name: 'System Notice - Visible' })
    ).toHaveAttribute('aria-checked', 'false')
    expect(
      screen.getByRole('checkbox', { name: 'System Notice - Allow editing' })
    ).toHaveAttribute('aria-checked', 'false')
  })

  it('shows retired legacy settings when already granted so root can revoke them', async () => {
    render(
      <StatefulEditor
        initialValue={{
          'system_settings.security.sensitive-words': {
            view: true,
            edit: false,
          },
        }}
      />
    )

    await userEvent.click(
      screen.getByRole('button', { name: /System settings/ })
    )

    expect(screen.getByText('Legacy compatibility')).toBeVisible()
    const legacyView = screen.getByRole('checkbox', {
      name: 'Sensitive Words - Visible',
    })
    expect(legacyView).toHaveAttribute('aria-checked', 'true')

    // Unchecking keeps the row visible during the current edit session.
    await userEvent.click(legacyView)
    expect(legacyView).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByText('Legacy compatibility')).toBeVisible()
  })

  it('groups admin menus by sidebar category and keeps Show all scoped to view', async () => {
    render(<StatefulEditor />)

    await userEvent.click(screen.getByRole('button', { name: /Menu access/ }))

    expect(screen.getByText('Operations & Business')).toBeVisible()
    expect(screen.getByText('Platform & Settings')).toBeVisible()

    // Show all on Platform & Settings enables Request Logs view without
    // granting View details.
    const showAllButtons = screen.getAllByRole('button', { name: 'Show all' })
    await userEvent.click(showAllButtons[1])

    expect(
      screen.getByRole('checkbox', {
        name: 'Request Logs - Visible and accessible',
      })
    ).toHaveAttribute('aria-checked', 'true')
    expect(
      screen.getByRole('checkbox', { name: 'Request Logs - View details' })
    ).toHaveAttribute('aria-checked', 'false')

    await userEvent.click(showAllButtons[0])
    expect(
      screen.getByRole('checkbox', {
        name: 'Users - Visible and accessible',
      })
    ).toHaveAttribute('aria-checked', 'true')
    expect(
      screen.getByRole('checkbox', { name: 'Request Logs - View details' })
    ).toHaveAttribute('aria-checked', 'false')
  })

  it('enforces audit and security monitoring prerequisite dependencies', async () => {
    render(<StatefulEditor />)

    await userEvent.click(
      screen.getByRole('button', { name: /Other permissions/ })
    )

    const auditRead = screen.getByRole('checkbox', {
      name: "View other accounts' audit logs",
    })
    const auditExport = screen.getByRole('checkbox', {
      name: 'Export audit logs',
    })
    const securityRead = screen.getByRole('checkbox', {
      name: 'View security alerts',
    })
    const securityManage = screen.getByRole('checkbox', {
      name: 'Manage security alerts',
    })

    // Enabling security manage automatically enables security read and audit read.
    await userEvent.click(securityManage)
    expect(securityManage).toHaveAttribute('aria-checked', 'true')
    expect(securityRead).toHaveAttribute('aria-checked', 'true')
    expect(auditRead).toHaveAttribute('aria-checked', 'true')

    // Enabling audit export also works; revoking audit read clears both
    // audit:export and all audit_security permissions.
    await userEvent.click(auditExport)
    expect(auditExport).toHaveAttribute('aria-checked', 'true')

    await userEvent.click(auditRead)
    expect(auditRead).toHaveAttribute('aria-checked', 'false')
    expect(auditExport).toHaveAttribute('aria-checked', 'false')
    expect(securityRead).toHaveAttribute('aria-checked', 'false')
    expect(securityManage).toHaveAttribute('aria-checked', 'false')
  })
})
