import { test as base, type Page } from '@playwright/test'
export { expect, type Page } from '@playwright/test'

// The dashboard rotates its refresh cookie. The single-worker suite carries
// the latest state forward when it closes each authenticated browser context.
export const test = base.extend({
  context: async ({ context, storageState }, use) => {
    try {
      await use(context)
    } finally {
      if (typeof storageState === 'string' && storageState.startsWith('./.auth/default-')) {
        await context.storageState({ path: storageState })
      }
    }
  },
})

export async function dashboardBearer(page: Page, baseURL: string) {
  const [request] = await Promise.all([
    page.waitForRequest(req => req.url().startsWith(baseURL + '/api/') && /^Bearer /i.test(req.headers().authorization || '')),
    page.goto(baseURL + '/dashboard'),
  ])
  return request.headers().authorization
}
