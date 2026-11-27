import { createFileRoute } from '@tanstack/react-router'
import z from 'zod'

import { Employees } from '@/features/employees'
import { ADMIN_MENU_IDS, requireAdminMenu } from '@/lib/admin-menu-access'

const employeesSearchSchema = z.object({
  tab: z
    .enum(['monthly', 'employees', 'tiers', 'commission'])
    .optional()
    .catch(undefined),
})

export const Route = createFileRoute('/_authenticated/employees/')({
  validateSearch: employeesSearchSchema,
  beforeLoad: () => {
    requireAdminMenu(ADMIN_MENU_IDS.EMPLOYEES)
  },
  component: EmployeesRoute,
})

function EmployeesRoute() {
  const { tab } = Route.useSearch()
  const navigate = Route.useNavigate()

  return (
    <Employees
      activeTab={tab}
      onTabChange={(nextTab) =>
        void navigate({
          search: (prev) => ({
            ...prev,
            tab: nextTab === 'monthly' ? undefined : nextTab,
          }),
          replace: true,
        })
      }
    />
  )
}
