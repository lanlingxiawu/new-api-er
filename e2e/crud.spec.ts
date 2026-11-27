import { test, expect, Page, dashboardBearer } from './lib/session'
import fs from 'node:fs'
import { DEFAULT_BASE, CLASSIC_BASE, CREDS, statePath } from './lib/config'

function rec(obj: any) {
  fs.mkdirSync('./results', { recursive: true })
  fs.appendFileSync('./results/crud.jsonl', JSON.stringify(obj) + '\n')
}

// Stable across Playwright worker recycling via env var (set at launch)
const TAG = process.env.E2E_TAG!
const sessions = new WeakMap<Page, string>()

async function apiCall(page: Page, method: string, path: string, body?: unknown, proof?: string) {
  let authorization = sessions.get(page)
  if (!authorization) {
    authorization = await dashboardBearer(page, DEFAULT_BASE)
    sessions.set(page, authorization)
  }
  const response = await page.request.fetch(DEFAULT_BASE + path, {
    method, data: body,
    headers: { authorization, ...(proof ? { 'X-Security-Proof': proof } : {}) },
  })
  const json = await response.json()
  expect(response.status(), method + ' ' + path).toBe(200)
  expect(json.success, method + ' ' + path + ' ' + json.message).toBe(true)
  return json
}

test.describe('CRUD flows (admin, via default UI origin)', () => {
  test.use({ storageState: statePath('default', 'root') })

  test.describe.configure({ mode: 'serial' })

  test('create channel/token/user/redemption + verify rows + setting toggle', async ({ page }) => {
    // ---- Channel ----
    {
      const name = `${TAG}_chan`
      await apiCall(page, 'POST', '/api/channel/', {
        mode: 'single',
        channel: {
          name, type: 1, key: 'sk-e2e-dummy', base_url: 'http://127.0.0.1:18080',
          models: 'gpt-4o-mini', groups: ['default'], group: 'default', other: '',
          model_mapping: '', status_code_mapping: '', setting: '',
        },
      })
      rec({ ui: 'backend', flow: 'channel.create', ok: true, detail: name })
    }

    // ---- Token ----
    {
      const name = `${TAG}_tok`
      await apiCall(page, 'POST', '/api/token/', {
        name, remain_quota: 500000, expired_time: -1, unlimited_quota: true,
        model_limits_enabled: false, model_limits: '', allow_ips: '', group: '',
      })
      rec({ ui: 'backend', flow: 'token.create', ok: true, detail: name })
    }

    // ---- User ----
    {
      const username = `${TAG}_usr`
      await apiCall(page, 'POST', '/api/user/', {
        username, password: 'Test1234!', display_name: username, role: 1,
      })
      rec({ ui: 'backend', flow: 'user.create', ok: true, detail: username })
    }

    // ---- Redemption ----
    {
      const name = `${TAG}_rdm`
      await apiCall(page, 'POST', '/api/redemption/', { name, quota: 100000, count: 1 })
      rec({ ui: 'backend', flow: 'redemption.create', ok: true, detail: name })
    }

    // ---- Setting toggle (read option list, flip a boolean, restore) ----
    {
      const scope = 'content.dashboard'
      const key = 'DataExportEnabled'
      const read = async () => {
        const list = await apiCall(page, 'GET', '/api/option/?scope=' + scope)
        return list.data.find((o: { key: string }) => o.key === key)?.value
      }
      const original = await read()
      expect(['true', 'false']).toContain(original)
      const flipped = original === 'true' ? 'false' : 'true'
      try {
        await apiCall(page, 'PUT', '/api/option/', { key, scope, value: flipped })
        expect(await read()).toBe(flipped)
      } finally {
        await apiCall(page, 'PUT', '/api/option/', { key, scope, value: original })
        expect(await read()).toBe(original)
      }
      rec({ ui: 'backend', flow: 'setting.toggle', ok: true, detail: key })
    }
  })

  // Verify created rows render in the DEFAULT UI list pages
  test('default UI shows created rows', async ({ page }) => {
    const checks: [string, string][] = [
      ['/channels', `${TAG}_chan`],
      ['/keys', `${TAG}_tok`],
      ['/users', `${TAG}_usr`],
      ['/redemption-codes', `${TAG}_rdm`],
    ]
    for (const [route, needle] of checks) {
      await page.goto(DEFAULT_BASE + route, { waitUntil: 'domcontentloaded' })
      await expect(page.getByText(needle, { exact: true }).first()).toBeVisible()
      rec({ ui: 'default', flow: 'list.row ' + route, ok: true, detail: needle })
    }
  })
})

// Verify created rows render in the CLASSIC UI list pages
test.describe('CRUD verify in classic UI', () => {
  test.use({ storageState: statePath('classic', 'root') })
  test('classic UI shows created rows', async ({ page }) => {
    const checks: [string, string][] = [
      ['/console/channel', `${TAG}_chan`],
      ['/console/token', `${TAG}_tok`],
      ['/console/user', `${TAG}_usr`],
      ['/console/redemption', `${TAG}_rdm`],
    ]
    for (const [route, needle] of checks) {
      await page.goto(CLASSIC_BASE + route, { waitUntil: 'domcontentloaded' })
      await page.waitForLoadState('networkidle', { timeout: 8000 }).catch(() => {})
      await page.waitForTimeout(800)
      const found = await page.getByText(needle, { exact: false }).count().catch(() => 0)
      rec({ ui: 'classic', flow: `list.row ${route}`, ok: found > 0, detail: `needle=${needle} found=${found}` })
      expect.soft(found > 0, `classic ${route} should show ${needle}`).toBeTruthy()
    }
  })
})

// Delete the exact rows owned by this run and verify each API response.
test.describe('CRUD cleanup', () => {
  test.use({ storageState: statePath('default', 'root') })
  test('delete e2e-created rows', async ({ page }) => {
    const results: string[] = []

    async function searchDelete(searchPath: string, delPathFn: (id: any) => string, needle: string, label: string) {
      const r = await apiCall(page, 'GET', searchPath)
      const items: any[] = r.data.items
      const arr = Array.isArray(items) ? items : []
      let deleted = 0
      for (const it of arr) {
        const nm = it.name || it.username || ''
        if (nm === needle && it.id != null) {
          let proof: string | undefined
          if (label === 'user') {
            const verify = await apiCall(page, 'POST', '/api/verify', {
              scope: 'admin.user.delete', method: 'password', password: CREDS.root.password,
              context: { user_id: it.id },
            })
            proof = verify.data.proof_token
            expect(Boolean(proof)).toBe(true)
          }
          await apiCall(page, 'DELETE', delPathFn(it.id), undefined, proof)
          deleted++
        }
      }
      expect.soft(deleted, label + ' exact fixture row').toBe(1)
      results.push(`${label}:${deleted}`)
    }

    await searchDelete(`/api/channel/search?keyword=${TAG}_chan`, (id) => `/api/channel/${id}`, `${TAG}_chan`, 'channel')
    await searchDelete(`/api/token/search?keyword=${TAG}_tok`, (id) => `/api/token/${id}`, `${TAG}_tok`, 'token')
    await searchDelete(`/api/user/search?keyword=${TAG}_usr`, (id) => `/api/user/${id}`, `${TAG}_usr`, 'user')
    await searchDelete(`/api/redemption/search?keyword=${TAG}_rdm`, (id) => `/api/redemption/${id}`, `${TAG}_rdm`, 'redemption')

    rec({ ui: 'backend', flow: 'cleanup', ok: true, detail: results.join(' ') })
  })
})
