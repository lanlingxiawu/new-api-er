import { useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { Combobox } from '@/components/ui/combobox'
import { Field, FieldLabel } from '@/components/ui/field'
import { ROLE } from '@/lib/roles'

import {
  LogsFilterField,
  LogsFilterInput,
} from '../../components/logs-filter-toolbar'
import type { AuditFilters } from '../api'
import { AuditRouteSelect } from './audit-route-select'

type AuditFilterFieldsProps = {
  filters: AuditFilters
  applied: AuditFilters
  canReadSecurity?: boolean
  onChange: (patch: Partial<AuditFilters>) => void
  scope: 'all' | 'self'
  viewerRole: number
  accessOnly?: boolean
  disabled?: boolean
  riskDisabled?: boolean
  showLabels?: boolean
}

type AuditPrimaryFilterFieldsProps = AuditFilterFieldsProps & {
  tokenScope: string
  currentTokenRef?: string
  onTokenScopeChange: (value: string) => void
}

function AuditFilterField(props: {
  label: string
  showLabel?: boolean
  children: (id: string) => ReactNode
}) {
  const id = useId()
  if (props.showLabel) {
    return (
      <Field className='min-w-0 gap-1.5'>
        <FieldLabel
          htmlFor={id}
          className='text-muted-foreground text-xs font-medium'
        >
          {props.label}
        </FieldLabel>
        {props.children(id)}
      </Field>
    )
  }
  return <LogsFilterField>{props.children(id)}</LogsFilterField>
}

function AuditFilterSelect(props: {
  label: string
  value: string
  options: { value: string; label: string; disabled?: boolean }[]
  onChange: (value: string) => void
  disabled?: boolean
  showLabel?: boolean
}) {
  return (
    <AuditFilterField label={props.label} showLabel={props.showLabel}>
      {(id) => (
        <Combobox
          id={id}
          options={props.options}
          value={props.value}
          onValueChange={(value) => {
            if (value !== null) props.onChange(value)
          }}
          aria-label={props.label}
          className='w-full'
          disabled={props.disabled}
        />
      )}
    </AuditFilterField>
  )
}

export function AuditPrimaryFilterFields(props: AuditPrimaryFilterFieldsProps) {
  const { t } = useTranslation()
  return (
    <>
      <AuditFilterSelect
        label={t('Result')}
        value={props.filters.success ?? 'all'}
        options={[
          { value: 'all', label: t('All results') },
          { value: 'true', label: t('Success') },
          { value: 'false', label: t('Failed') },
        ]}
        onChange={(value) =>
          props.onChange({ success: value === 'all' ? undefined : value })
        }
        disabled={props.disabled}
        showLabel={props.showLabels}
      />
      {props.accessOnly ? (
        <AuditFilterSelect
          label={t('Token scope')}
          value={props.tokenScope}
          options={[
            { value: 'all', label: t('All tokens') },
            {
              value: 'current',
              label: t('Current token'),
              disabled: !props.currentTokenRef,
            },
            {
              value: 'historical',
              label: t('Historical tokens'),
              disabled: props.currentTokenRef === undefined,
            },
          ]}
          onChange={props.onTokenScopeChange}
          disabled={props.disabled}
          showLabel={props.showLabels}
        />
      ) : (
        <AuditFilterSelect
          label={t('Category')}
          value={props.filters.category ?? 'all'}
          options={[
            { value: 'all', label: t('All categories') },
            { value: 'login', label: t('Login') },
            { value: 'security', label: t('Account security') },
            { value: 'operation', label: t('Operation audit') },
            { value: 'access_token', label: t('Access Token') },
          ]}
          onChange={(value) =>
            props.onChange({ category: value === 'all' ? undefined : value })
          }
          disabled={props.disabled}
          showLabel={props.showLabels}
        />
      )}
    </>
  )
}

export function AuditAdvancedFilterFields(props: AuditFilterFieldsProps) {
  const { t } = useTranslation()
  return (
    <>
      {props.scope === 'all' && props.viewerRole >= ROLE.ADMIN && (
        <AuditFilterSelect
          label={t('Actor identity')}
          value={props.filters.actor_type ?? 'all'}
          options={[
            { value: 'all', label: t('All identities') },
            ...(props.viewerRole >= ROLE.SUPER_ADMIN
              ? [{ value: 'root', label: t('Super administrator') }]
              : []),
            { value: 'admin', label: t('Administrator') },
            { value: 'employee', label: t('Employee') },
            { value: 'user', label: t('User') },
            {
              value: 'unclassified_user',
              label: t('User (employee status not recorded)'),
            },
            ...(props.viewerRole >= ROLE.SUPER_ADMIN
              ? [{ value: 'unknown', label: t('Unknown identity') }]
              : []),
          ]}
          onChange={(value) =>
            props.onChange({ actor_type: value === 'all' ? undefined : value })
          }
          disabled={props.disabled}
          showLabel={props.showLabels}
        />
      )}
      {props.scope === 'all' && (
        <AuditFilterField label={t('Username')} showLabel={props.showLabels}>
          {(id) => (
            <LogsFilterInput
              id={id}
              aria-label={t('Username')}
              placeholder={props.showLabels ? undefined : t('Username')}
              value={props.filters.username ?? ''}
              onChange={(event) =>
                props.onChange({ username: event.target.value || undefined })
              }
              disabled={props.disabled}
            />
          )}
        </AuditFilterField>
      )}
      <AuditFilterSelect
        label={t('Operation source')}
        value={props.filters.auth_method ?? 'all'}
        options={[
          { value: 'all', label: t('All sources') },
          { value: 'session', label: t('Web session') },
          { value: 'access_token', label: t('Access Token') },
          { value: 'unknown', label: t('Unknown source') },
        ]}
        onChange={(value) =>
          props.onChange({ auth_method: value === 'all' ? undefined : value })
        }
        disabled={props.disabled}
        showLabel={props.showLabels}
      />
      {!props.accessOnly && props.scope === 'all' && (
        <AuditFilterField
          label={t('Token identifier')}
          showLabel={props.showLabels}
        >
          {(id) => (
            <LogsFilterInput
              id={id}
              aria-label={t('Token identifier')}
              placeholder={props.showLabels ? undefined : t('Token identifier')}
              value={props.filters.token_ref ?? ''}
              onChange={(event) =>
                props.onChange({ token_ref: event.target.value || undefined })
              }
              disabled={props.disabled}
            />
          )}
        </AuditFilterField>
      )}
      <AuditFilterField label='IP' showLabel={props.showLabels}>
        {(id) => (
          <LogsFilterInput
            id={id}
            aria-label='IP'
            placeholder={props.showLabels ? undefined : 'IP'}
            value={props.filters.ip ?? ''}
            onChange={(event) =>
              props.onChange({ ip: event.target.value || undefined })
            }
            disabled={props.disabled}
          />
        )}
      </AuditFilterField>
      {props.canReadSecurity && (
        <AuditFilterSelect
          label={t('IP risk')}
          value={props.filters.ip_risk ?? 'all'}
          options={[
            {
              value: 'all',
              label: props.showLabels
                ? t('All')
                : `${t('IP risk')}: ${t('All')}`,
            },
            { value: 'abnormal', label: t('Abnormal IPs only') },
            { value: 'attention', label: t('Needs attention') },
            { value: 'high', label: t('High risk') },
          ]}
          onChange={(value) =>
            props.onChange({ ip_risk: value === 'all' ? undefined : value })
          }
          disabled={props.disabled || props.riskDisabled}
          showLabel={props.showLabels}
        />
      )}
      {props.scope === 'all' && (
        <AuditFilterField label={t('Route')} showLabel={props.showLabels}>
          {(id) => (
            <AuditRouteSelect
              id={id}
              scope={props.scope}
              applied={props.applied}
              filters={props.filters}
              onChange={props.onChange}
              disabled={props.disabled}
            />
          )}
        </AuditFilterField>
      )}
      <AuditFilterField label={t('Request ID')} showLabel={props.showLabels}>
        {(id) => (
          <LogsFilterInput
            id={id}
            aria-label={t('Request ID')}
            placeholder={props.showLabels ? undefined : t('Request ID')}
            value={props.filters.request_id ?? ''}
            onChange={(event) =>
              props.onChange({ request_id: event.target.value || undefined })
            }
            disabled={props.disabled}
          />
        )}
      </AuditFilterField>
    </>
  )
}
