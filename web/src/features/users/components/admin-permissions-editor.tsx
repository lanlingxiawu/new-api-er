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
import { ChevronDown, Search, X } from 'lucide-react'
import { useEffect, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { PermissionOption } from '@/components/permission-matrix'
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from '@/components/ui/accordion'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  normalizeAdminPermissions,
  toggleAdminPermission,
  type AdminPermissionMatrix,
  type PermissionActionDef,
  type PermissionCatalog,
  type PermissionResourceDef,
} from '@/lib/admin-permissions'
import { cn } from '@/lib/utils'

type AdminPermissionsEditorProps = {
  catalog: PermissionCatalog
  value: AdminPermissionMatrix | undefined
  onChange: (value: AdminPermissionMatrix) => void
}

const TOKEN_READ_ACTIONS = new Set([
  'users_list',
  'groups_read',
  'employees_read',
  'users_stats',
])

const LEGACY_SETTINGS_GROUP = 'legacy'

type PermissionGroup = {
  key: string
  labelKey?: string
  resources: PermissionResourceDef[]
}

function groupResources(resources: PermissionResourceDef[]): PermissionGroup[] {
  const groups = new Map<string, PermissionGroup>()
  for (const resource of resources) {
    const key = resource.group ?? resource.resource
    const group = groups.get(key) ?? {
      key,
      labelKey: resource.group_label_key,
      resources: [],
    }
    group.resources.push(resource)
    groups.set(key, group)
  }
  return [...groups.values()].map((group) => ({
    ...group,
    resources: [...group.resources].sort(
      (left, right) => (left.sort ?? 0) - (right.sort ?? 0)
    ),
  }))
}

function countEnabled(
  resources: PermissionResourceDef[],
  selected: AdminPermissionMatrix
) {
  let enabled = 0
  let total = 0
  for (const resource of resources) {
    for (const action of resource.actions) {
      total += 1
      if (selected[resource.resource]?.[action.action] === true) {
        enabled += 1
      }
    }
  }
  return { enabled, total }
}

function CountBadge({
  enabled,
  total,
  className,
}: {
  enabled: number
  total: number
  className?: string
}) {
  return (
    <Badge
      variant='secondary'
      aria-hidden='true'
      className={cn(
        'h-5 px-2 text-xs font-normal tabular-nums',
        enabled > 0
          ? 'bg-primary/10 text-primary border-primary/20 border'
          : 'text-muted-foreground',
        className
      )}
    >
      {enabled} / {total}
    </Badge>
  )
}

function InlineActionCheckbox({
  resourceLabel,
  actionLabel,
  shortLabel,
  checked,
  onCheckedChange,
}: {
  resourceLabel: string
  actionLabel: string
  shortLabel: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  const id = useId()
  return (
    <label
      htmlFor={id}
      className='flex cursor-pointer items-center gap-2 text-xs font-medium select-none'
    >
      <Checkbox
        id={id}
        checked={checked}
        aria-label={`${resourceLabel} - ${actionLabel}`}
        onCheckedChange={onCheckedChange}
      />
      <span className='text-foreground/90'>{shortLabel}</span>
    </label>
  )
}

export function AdminPermissionsEditor(props: AdminPermissionsEditorProps) {
  const { t } = useTranslation()
  const selected = useMemo(
    () => normalizeAdminPermissions(props.value, props.catalog),
    [props.value, props.catalog]
  )

  const [settingsQuery, setSettingsQuery] = useState('')
  const [settingsFilter, setSettingsFilter] = useState<'all' | 'enabled'>('all')
  const [openSettingGroups, setOpenSettingGroups] = useState<
    Record<string, boolean>
  >({})
  // Keep retired legacy compatibility scopes hidden unless this administrator
  // already holds (or held during this edit session) a grant on them.
  const [visibleLegacyResources, setVisibleLegacyResources] = useState<
    string[]
  >([])

  const menuResources = useMemo(
    () =>
      props.catalog.resources
        .filter((resource) =>
          resource.resource.startsWith(
            ADMIN_PERMISSION_RESOURCES.ADMIN_MENU_PREFIX
          )
        )
        .sort((left, right) => (left.sort ?? 0) - (right.sort ?? 0)),
    [props.catalog.resources]
  )
  const tokenResources = useMemo(
    () =>
      props.catalog.resources.filter(
        (resource) =>
          resource.resource === ADMIN_PERMISSION_RESOURCES.ADMIN_ACCESS_TOKEN
      ),
    [props.catalog.resources]
  )
  const channelResources = useMemo(
    () =>
      props.catalog.resources.filter(
        (resource) =>
          resource.resource === ADMIN_PERMISSION_RESOURCES.CHANNEL ||
          resource.resource === ADMIN_PERMISSION_RESOURCES.TASK_PLUGIN
      ),
    [props.catalog.resources]
  )
  const allSettingsResources = useMemo(
    () =>
      props.catalog.resources.filter((resource) =>
        resource.resource.startsWith(
          ADMIN_PERMISSION_RESOURCES.SYSTEM_SETTINGS_PREFIX
        )
      ),
    [props.catalog.resources]
  )
  const activeSettingsResources = useMemo(
    () =>
      allSettingsResources.filter(
        (resource) => resource.group !== LEGACY_SETTINGS_GROUP
      ),
    [allSettingsResources]
  )
  const legacySettingsResources = useMemo(
    () =>
      allSettingsResources.filter(
        (resource) => resource.group === LEGACY_SETTINGS_GROUP
      ),
    [allSettingsResources]
  )
  const otherResources = useMemo(
    () =>
      props.catalog.resources
        .filter(
          (resource) =>
            !resource.resource.startsWith(
              ADMIN_PERMISSION_RESOURCES.ADMIN_MENU_PREFIX
            ) &&
            resource.resource !==
              ADMIN_PERMISSION_RESOURCES.ADMIN_ACCESS_TOKEN &&
            resource.resource !== ADMIN_PERMISSION_RESOURCES.CHANNEL &&
            resource.resource !== ADMIN_PERMISSION_RESOURCES.TASK_PLUGIN &&
            !resource.resource.startsWith(
              ADMIN_PERMISSION_RESOURCES.SYSTEM_SETTINGS_PREFIX
            )
        )
        .sort((left, right) => (left.sort ?? 0) - (right.sort ?? 0)),
    [props.catalog.resources]
  )

  useEffect(() => {
    const currentlyGranted = legacySettingsResources
      .filter((resource) =>
        resource.actions.some(
          (action) => selected[resource.resource]?.[action.action] === true
        )
      )
      .map((resource) => resource.resource)
    if (currentlyGranted.length === 0) return
    setVisibleLegacyResources((previous) => {
      const next = new Set(previous)
      let changed = false
      for (const item of currentlyGranted) {
        if (!next.has(item)) {
          next.add(item)
          changed = true
        }
      }
      return changed ? [...next] : previous
    })
  }, [legacySettingsResources, selected])

  const shownLegacyResources = useMemo(
    () =>
      legacySettingsResources.filter(
        (resource) =>
          visibleLegacyResources.includes(resource.resource) ||
          resource.actions.some(
            (action) => selected[resource.resource]?.[action.action] === true
          )
      ),
    [legacySettingsResources, selected, visibleLegacyResources]
  )

  const settingsResources = useMemo(
    () => [...activeSettingsResources, ...shownLegacyResources],
    [activeSettingsResources, shownLegacyResources]
  )

  const settingsGroups = useMemo(
    () => groupResources(settingsResources),
    [settingsResources]
  )

  // Auto-open setting groups that already contain enabled grants until the
  // operator explicitly collapses or expands them.
  useEffect(() => {
    setOpenSettingGroups((previous) => {
      let changed = false
      const next = { ...previous }
      for (const group of settingsGroups) {
        if (group.key in next) continue
        const { enabled } = countEnabled(group.resources, selected)
        if (enabled > 0) {
          next[group.key] = true
          changed = true
        }
      }
      return changed ? next : previous
    })
  }, [settingsGroups, selected])

  const normalizedQuery = settingsQuery.trim().toLowerCase()
  const hasSettingsFilter =
    normalizedQuery.length > 0 || settingsFilter === 'enabled'

  const filteredSettingsGroups = useMemo(() => {
    return settingsGroups
      .map((group) => {
        const groupTitle = t(group.labelKey ?? group.key).toLowerCase()
        const groupMatchesQuery =
          normalizedQuery.length > 0 && groupTitle.includes(normalizedQuery)
        const resources = group.resources.filter((resource) => {
          if (settingsFilter === 'enabled') {
            const hasAny = resource.actions.some(
              (action) => selected[resource.resource]?.[action.action] === true
            )
            if (!hasAny) return false
          }
          if (!normalizedQuery || groupMatchesQuery) return true
          return t(resource.label_key).toLowerCase().includes(normalizedQuery)
        })
        return { ...group, resources }
      })
      .filter((group) => group.resources.length > 0)
  }, [normalizedQuery, selected, settingsFilter, settingsGroups, t])

  const sections = [
    { id: 'menu', label: t('Menu access'), resources: menuResources },
    {
      id: 'token',
      label: t('Administrator token access'),
      resources: tokenResources,
    },
    {
      id: 'channel',
      label: t('Channel permissions'),
      resources: channelResources,
    },
    {
      id: 'settings',
      label: t('System settings'),
      resources: settingsResources,
    },
    { id: 'other', label: t('Other permissions'), resources: otherResources },
  ].filter((section) => section.resources.length > 0)

  const updatePermission = (
    resource: string,
    action: string,
    checked: boolean
  ) => {
    props.onChange(toggleAdminPermission(selected, resource, action, checked))
  }

  const applySettingsGroupAction = (
    resources: PermissionResourceDef[],
    mode: 'view' | 'edit' | 'clear'
  ) => {
    const next: AdminPermissionMatrix = { ...selected }
    for (const resource of resources) {
      const current = { ...next[resource.resource] }
      if (mode === 'view') {
        current[ADMIN_PERMISSION_ACTIONS.VIEW] = true
      } else if (mode === 'edit') {
        current[ADMIN_PERMISSION_ACTIONS.VIEW] = true
        current[ADMIN_PERMISSION_ACTIONS.EDIT] = true
      } else {
        for (const action of resource.actions) {
          current[action.action] = false
        }
      }
      next[resource.resource] = current
    }
    props.onChange(next)
  }

  const applyMenuGroupAction = (
    resources: PermissionResourceDef[],
    mode: 'show' | 'clear'
  ) => {
    const next: AdminPermissionMatrix = { ...selected }
    for (const resource of resources) {
      const current = { ...next[resource.resource] }
      if (mode === 'show') {
        current[ADMIN_PERMISSION_ACTIONS.VIEW] = true
      } else {
        for (const action of resource.actions) {
          current[action.action] = false
        }
      }
      next[resource.resource] = current
    }
    props.onChange(next)
  }

  const renderActions = (
    resource: PermissionResourceDef,
    actions: PermissionActionDef[] = resource.actions,
    options?: { divided?: boolean }
  ) => (
    <div
      className={cn(
        options?.divided
          ? 'divide-border/50 divide-y'
          : 'grid gap-4 sm:grid-cols-2'
      )}
    >
      {actions.map((option) => (
        <div
          key={option.action}
          className={cn(options?.divided && 'py-3 first:pt-3 last:pb-3')}
        >
          <PermissionOption
            control={
              resource.resource ===
                ADMIN_PERMISSION_RESOURCES.ADMIN_ACCESS_TOKEN &&
              option.action === 'use'
                ? 'switch'
                : 'checkbox'
            }
            label={t(option.label_key)}
            description={t(option.description_key)}
            checked={selected[resource.resource]?.[option.action] === true}
            onCheckedChange={(checked) =>
              updatePermission(resource.resource, option.action, checked)
            }
          />
        </div>
      ))}
    </div>
  )

  const renderResourceCards = (resources: PermissionResourceDef[]) => (
    <div className='flex flex-col gap-3'>
      {resources.map((resource) => {
        const { enabled, total } = countEnabled([resource], selected)
        const isAuditSecurity =
          resource.resource === ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY
        return (
          <div
            key={resource.resource}
            className='border-border/60 overflow-hidden rounded-lg border'
          >
            <div className='bg-muted/40 flex items-center justify-between gap-2 px-3.5 py-2'>
              <span className='text-foreground text-xs font-semibold'>
                {t(resource.label_key)}
              </span>
              <CountBadge enabled={enabled} total={total} />
            </div>
            {isAuditSecurity && (
              <p className='border-border/50 bg-muted/20 text-muted-foreground border-t px-3.5 py-2 text-xs leading-relaxed'>
                {t(
                  "Requires viewing other accounts' audit logs. Enabling any security alert permission enables audit read access automatically."
                )}
              </p>
            )}
            <div className='border-border/50 border-t px-3.5'>
              {renderActions(resource, resource.actions, { divided: true })}
            </div>
          </div>
        )
      })}
    </div>
  )

  const allFilteredOpen =
    filteredSettingsGroups.length > 0 &&
    filteredSettingsGroups.every((group) => Boolean(openSettingGroups[group.key]))

  return (
    <Accordion
      multiple
      defaultValue={['token']}
      className='border-border/70 bg-card divide-border/60 divide-y rounded-xl border px-4'
    >
      {sections.map((section) => {
        const { enabled, total } = countEnabled(section.resources, selected)
        // Offset the scroll padding from sideDrawerFormClassName so content cannot peek above the header.
        return (
          <AccordionItem
            key={section.id}
            value={section.id}
            className='border-b-0 data-open:[&>h3]:bg-card data-open:[&>h3]:sticky data-open:[&>h3]:-top-4 data-open:[&>h3]:z-10 sm:data-open:[&>h3]:-top-5'
          >
            <AccordionTrigger className='items-center gap-3 py-3.5 hover:no-underline'>
              <span className='flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-3 gap-y-1'>
                <span className='text-sm font-semibold'>{section.label}</span>
                <CountBadge enabled={enabled} total={total} />
              </span>
            </AccordionTrigger>
            <AccordionContent className='pb-4'>
              {section.id === 'menu' && (
                <div className='flex flex-col gap-3'>
                  <p className='text-muted-foreground text-xs leading-relaxed'>
                    {t(
                      'Control which admin sidebar menus and extra page actions this administrator can access.'
                    )}
                  </p>
                  {groupResources(section.resources).map((group) => {
                    const groupCounts = countEnabled(group.resources, selected)
                    const allVisible = group.resources.every(
                      (resource) =>
                        selected[resource.resource]?.[
                          ADMIN_PERMISSION_ACTIONS.VIEW
                        ] === true
                    )
                    return (
                      <div
                        key={group.key}
                        className='border-border/60 overflow-hidden rounded-lg border'
                      >
                        <div className='bg-muted/40 flex flex-wrap items-center justify-between gap-2 px-3.5 py-2'>
                          <div className='flex min-w-0 items-center gap-2'>
                            <span className='text-foreground truncate text-xs font-semibold'>
                              {t(group.labelKey ?? group.key)}
                            </span>
                            <CountBadge
                              enabled={groupCounts.enabled}
                              total={groupCounts.total}
                            />
                          </div>
                          <div className='flex shrink-0 items-center gap-1'>
                            <Button
                              type='button'
                              variant='ghost'
                              size='sm'
                              className='h-6 px-2 text-xs'
                              disabled={allVisible}
                              onClick={() =>
                                applyMenuGroupAction(group.resources, 'show')
                              }
                            >
                              {t('Show all')}
                            </Button>
                            <Button
                              type='button'
                              variant='ghost'
                              size='sm'
                              className='text-muted-foreground hover:text-destructive h-6 px-2 text-xs'
                              disabled={groupCounts.enabled === 0}
                              onClick={() =>
                                applyMenuGroupAction(group.resources, 'clear')
                              }
                            >
                              {t('Clear')}
                            </Button>
                          </div>
                        </div>
                        <div className='divide-border/50 border-border/50 divide-y border-t'>
                          {group.resources.map((resource) => {
                            const detailAction = resource.actions.find(
                              (action) =>
                                action.action ===
                                ADMIN_PERMISSION_ACTIONS.VIEW_DETAIL
                            )
                            return (
                              <div
                                key={resource.resource}
                                className='hover:bg-muted/20 flex flex-col gap-2 px-3.5 py-2.5 transition-colors sm:flex-row sm:items-center sm:justify-between sm:gap-4'
                              >
                                <div className='min-w-0'>
                                  <div className='text-foreground truncate text-sm font-medium'>
                                    {t(resource.label_key)}
                                  </div>
                                  {detailAction && (
                                    <p className='text-muted-foreground mt-0.5 text-xs leading-relaxed'>
                                      {t(detailAction.description_key)}
                                    </p>
                                  )}
                                </div>
                                <div className='flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1.5'>
                                  {resource.actions.map((option) => (
                                    <InlineActionCheckbox
                                      key={option.action}
                                      resourceLabel={t(resource.label_key)}
                                      actionLabel={t(option.label_key)}
                                      shortLabel={
                                        option.action ===
                                        ADMIN_PERMISSION_ACTIONS.VIEW
                                          ? t('Visible')
                                          : t(option.label_key)
                                      }
                                      checked={
                                        selected[resource.resource]?.[
                                          option.action
                                        ] === true
                                      }
                                      onCheckedChange={(checked) =>
                                        updatePermission(
                                          resource.resource,
                                          option.action,
                                          checked
                                        )
                                      }
                                    />
                                  ))}
                                </div>
                              </div>
                            )
                          })}
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}

              {section.id === 'token' &&
                section.resources.map((resource) => (
                  <div key={resource.resource} className='flex flex-col gap-4'>
                    <div className='border-border/60 bg-muted/35 rounded-lg border p-3.5'>
                      {renderActions(
                        resource,
                        resource.actions.filter(
                          (action) => action.action === 'use'
                        ),
                        { divided: false }
                      )}
                    </div>
                    <p className='text-muted-foreground text-xs leading-relaxed'>
                      {t(
                        "Token access is limited to the selected modules and the administrator's menu permissions."
                      )}
                    </p>
                    {[
                      {
                        label: t('Read-only access'),
                        actions: resource.actions.filter((action) =>
                          TOKEN_READ_ACTIONS.has(action.action)
                        ),
                      },
                      {
                        label: t('Changes and operations'),
                        actions: resource.actions.filter(
                          (action) =>
                            action.action !== 'use' &&
                            !TOKEN_READ_ACTIONS.has(action.action)
                        ),
                      },
                    ]
                      .filter((group) => group.actions.length > 0)
                      .map((group) => {
                        const groupEnabled = group.actions.filter(
                          (action) =>
                            selected[resource.resource]?.[action.action] ===
                            true
                        ).length
                        return (
                          <div
                            key={group.label}
                            className='border-border/60 overflow-hidden rounded-lg border'
                          >
                            <div className='bg-muted/40 flex items-center justify-between gap-2 px-3.5 py-2'>
                              <span className='text-foreground text-xs font-semibold'>
                                {group.label}
                              </span>
                              <CountBadge
                                enabled={groupEnabled}
                                total={group.actions.length}
                              />
                            </div>
                            <div className='border-border/50 border-t p-3.5'>
                              {renderActions(resource, group.actions)}
                            </div>
                          </div>
                        )
                      })}
                    <p className='text-muted-foreground text-xs leading-relaxed'>
                      {t(
                        'Token permissions apply immediately. Re-enabling restores valid tokens within their existing scopes. Suspected leaks require revoking the token. Saving administrator permissions may require the administrator to sign in again.'
                      )}
                    </p>
                  </div>
                ))}

              {section.id === 'settings' && (
                <div className='flex flex-col gap-3'>
                  <p className='text-muted-foreground text-xs leading-relaxed'>
                    {t(
                      'Visible grants read-only access; Allow editing also enables Visible and permits saving changes.'
                    )}
                  </p>
                  <div className='flex flex-wrap items-center gap-2'>
                    <div className='relative min-w-[200px] flex-1'>
                      <Search className='text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2' />
                      <Input
                        value={settingsQuery}
                        onChange={(event) =>
                          setSettingsQuery(event.target.value)
                        }
                        placeholder={t('Search setting groups or sections...')}
                        className={cn(
                          'h-8 pl-8 text-xs',
                          settingsQuery && 'pr-8'
                        )}
                      />
                      {settingsQuery && (
                        <Button
                          type='button'
                          variant='ghost'
                          size='icon'
                          className='absolute top-1/2 right-1 size-6 -translate-y-1/2'
                          aria-label={t('Clear')}
                          onClick={() => setSettingsQuery('')}
                        >
                          <X className='size-3.5' />
                        </Button>
                      )}
                    </div>
                    <div className='bg-muted inline-flex items-center rounded-md p-0.5'>
                      <Button
                        type='button'
                        variant={settingsFilter === 'all' ? 'secondary' : 'ghost'}
                        size='sm'
                        className={cn(
                          'h-7 px-2.5 text-xs',
                          settingsFilter === 'all' &&
                            'bg-background text-foreground shadow-xs'
                        )}
                        onClick={() => setSettingsFilter('all')}
                      >
                        {t('All')}
                      </Button>
                      <Button
                        type='button'
                        variant={
                          settingsFilter === 'enabled' ? 'secondary' : 'ghost'
                        }
                        size='sm'
                        className={cn(
                          'h-7 px-2.5 text-xs',
                          settingsFilter === 'enabled' &&
                            'bg-background text-foreground shadow-xs'
                        )}
                        onClick={() => setSettingsFilter('enabled')}
                      >
                        {t('Enabled only')}
                      </Button>
                    </div>
                    {!hasSettingsFilter && filteredSettingsGroups.length > 0 && (
                      <Button
                        type='button'
                        variant='ghost'
                        size='sm'
                        className='h-8 px-2 text-xs'
                        onClick={() => {
                          const nextState = !allFilteredOpen
                          setOpenSettingGroups((previous) => {
                            const next = { ...previous }
                            for (const group of filteredSettingsGroups) {
                              next[group.key] = nextState
                            }
                            return next
                          })
                        }}
                      >
                        {allFilteredOpen ? t('Collapse all') : t('Expand all')}
                      </Button>
                    )}
                  </div>

                  {filteredSettingsGroups.length === 0 ? (
                    <div className='border-border/60 text-muted-foreground rounded-lg border border-dashed py-8 text-center text-xs'>
                      {t('No matching settings sections')}
                    </div>
                  ) : (
                    <div className='flex flex-col gap-2.5'>
                      {filteredSettingsGroups.map((group) => {
                        const groupCounts = countEnabled(
                          group.resources,
                          selected
                        )
                        const isLegacy = group.key === LEGACY_SETTINGS_GROUP
                        const isOpen = hasSettingsFilter
                          ? true
                          : Boolean(openSettingGroups[group.key])
                        const allView = group.resources.every(
                          (resource) =>
                            selected[resource.resource]?.[
                              ADMIN_PERMISSION_ACTIONS.VIEW
                            ] === true
                        )
                        const allEdit = group.resources.every(
                          (resource) =>
                            selected[resource.resource]?.[
                              ADMIN_PERMISSION_ACTIONS.EDIT
                            ] === true
                        )
                        return (
                          <Collapsible
                            key={group.key}
                            open={isOpen}
                            onOpenChange={(nextOpen) =>
                              setOpenSettingGroups((previous) => ({
                                ...previous,
                                [group.key]: nextOpen,
                              }))
                            }
                            className='border-border/60 overflow-hidden rounded-lg border'
                          >
                            <div className='bg-muted/40 flex flex-wrap items-center justify-between gap-2 px-3 py-2'>
                              <CollapsibleTrigger className='group/trigger flex min-w-0 flex-1 items-center gap-2 text-left text-xs font-semibold'>
                                <ChevronDown
                                  className='text-muted-foreground size-4 shrink-0 -rotate-90 transition-transform group-data-[panel-open]/trigger:rotate-0'
                                  aria-hidden='true'
                                />
                                <span className='text-foreground truncate'>
                                  {t(group.labelKey ?? group.key)}
                                </span>
                                <CountBadge
                                  enabled={groupCounts.enabled}
                                  total={groupCounts.total}
                                />
                              </CollapsibleTrigger>
                              <div className='flex shrink-0 items-center gap-0.5'>
                                {!isLegacy && (
                                  <>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='sm'
                                      className='h-6 px-2 text-xs'
                                      disabled={allView}
                                      onClick={() =>
                                        applySettingsGroupAction(
                                          group.resources,
                                          'view'
                                        )
                                      }
                                    >
                                      {t('View all')}
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      size='sm'
                                      className='h-6 px-2 text-xs'
                                      disabled={allEdit}
                                      onClick={() =>
                                        applySettingsGroupAction(
                                          group.resources,
                                          'edit'
                                        )
                                      }
                                    >
                                      {t('Edit all')}
                                    </Button>
                                  </>
                                )}
                                <Button
                                  type='button'
                                  variant='ghost'
                                  size='sm'
                                  className='text-muted-foreground hover:text-destructive h-6 px-2 text-xs'
                                  disabled={groupCounts.enabled === 0}
                                  onClick={() =>
                                    applySettingsGroupAction(
                                      group.resources,
                                      'clear'
                                    )
                                  }
                                >
                                  {t('Clear')}
                                </Button>
                              </div>
                            </div>
                            <CollapsibleContent>
                              {isLegacy && (
                                <p className='border-border/50 bg-amber-500/5 text-muted-foreground border-t px-3.5 py-2 text-xs leading-relaxed'>
                                  {t(
                                    'Retired scopes kept only because this administrator still holds them. Uncheck to revoke.'
                                  )}
                                </p>
                              )}
                              <div className='border-border/60 bg-muted/20 text-muted-foreground grid grid-cols-[minmax(0,1fr)_4.75rem_5.25rem] items-center gap-2 border-t px-3.5 py-1.5 text-xs font-medium'>
                                <span>{t('Section')}</span>
                                <span className='text-center'>
                                  {t('Visible')}
                                </span>
                                <span className='text-center'>
                                  {t('Allow editing')}
                                </span>
                              </div>
                              <div className='divide-border/40 border-border/50 divide-y border-t'>
                                {group.resources.map((resource) => {
                                  const viewAction = resource.actions.find(
                                    (action) =>
                                      action.action ===
                                      ADMIN_PERMISSION_ACTIONS.VIEW
                                  )
                                  const editAction = resource.actions.find(
                                    (action) =>
                                      action.action ===
                                      ADMIN_PERMISSION_ACTIONS.EDIT
                                  )
                                  const resourceLabel = t(resource.label_key)
                                  return (
                                    <div
                                      key={resource.resource}
                                      className='hover:bg-muted/25 grid grid-cols-[minmax(0,1fr)_4.75rem_5.25rem] items-center gap-2 px-3.5 py-2 transition-colors'
                                    >
                                      <span className='text-foreground truncate text-sm'>
                                        {resourceLabel}
                                      </span>
                                      <div className='flex justify-center'>
                                        {viewAction && (
                                          <Checkbox
                                            checked={
                                              selected[resource.resource]?.[
                                                viewAction.action
                                              ] === true
                                            }
                                            aria-label={`${resourceLabel} - ${t(viewAction.label_key)}`}
                                            onCheckedChange={(checked) =>
                                              updatePermission(
                                                resource.resource,
                                                viewAction.action,
                                                checked
                                              )
                                            }
                                          />
                                        )}
                                      </div>
                                      <div className='flex justify-center'>
                                        {editAction && (
                                          <Checkbox
                                            checked={
                                              selected[resource.resource]?.[
                                                editAction.action
                                              ] === true
                                            }
                                            aria-label={`${resourceLabel} - ${t(editAction.label_key)}`}
                                            onCheckedChange={(checked) =>
                                              updatePermission(
                                                resource.resource,
                                                editAction.action,
                                                checked
                                              )
                                            }
                                          />
                                        )}
                                      </div>
                                    </div>
                                  )
                                })}
                              </div>
                            </CollapsibleContent>
                          </Collapsible>
                        )
                      })}
                    </div>
                  )}
                </div>
              )}

              {section.id !== 'menu' &&
                section.id !== 'token' &&
                section.id !== 'settings' &&
                renderResourceCards(section.resources)}
            </AccordionContent>
          </AccordionItem>
        )
      })}
    </Accordion>
  )
}
