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
import { zodResolver } from '@hookform/resolvers/zod'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormLabel,
} from '@/components/ui/form'
import { Switch } from '@/components/ui/switch'
import { handleServerError } from '@/lib/handle-server-error'

import {
  SettingsForm,
  SettingsControlGroup,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { useSettingsPageAccess } from '../components/settings-page-access-context'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useSavePolicy } from './use-save-policy'

const sensitiveSchema = z.object({
  StreamProtocolValidationEnabled: z.boolean().optional(),
  StreamUsageRecoveryEnabled: z.boolean(),
})

type SensitiveFormValues = z.infer<typeof sensitiveSchema>

type RequestChecksSectionProps = {
  defaultValues: SensitiveFormValues
  legacyValue?: boolean
}

export function RequestChecksSection({
  defaultValues,
  legacyValue,
}: RequestChecksSectionProps) {
  const { canEdit } = useSettingsPageAccess()
  const { t } = useTranslation()
  const updateOption = useSavePolicy()
  const form = useForm<SensitiveFormValues>({
    resolver: zodResolver(sensitiveSchema),
    defaultValues,
  })

  useResetForm(form, defaultValues)

  const onSubmit = async (values: SensitiveFormValues) => {
    if (!canEdit) return
    const updates = Object.entries(values).filter(
      ([key, value]) =>
        value !== defaultValues[key as keyof SensitiveFormValues]
    )

    try {
      if (updates.length > 0) {
        const optionKeyMap: Partial<Record<string, string>> = {
          StreamProtocolValidationEnabled:
            'stream_protocol_validation_setting.enabled',
          StreamUsageRecoveryEnabled: 'stream_usage_setting.enabled',
        }
        await updateOption.mutateAsync(
          Object.fromEntries(
            updates.map(([key, value]) => [
              optionKeyMap[key] ?? key,
              String(value ?? ''),
            ])
          )
        )
      }
    } catch (error) {
      handleServerError(error)
    }
  }

  return (
    <SettingsSection title={t('Request checks')}>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={form.formState.isSubmitting}
            saveLabel='Save'
          />
          <SettingsControlGroup>
            <FormField
              control={form.control}
              name='StreamProtocolValidationEnabled'
              render={({ field }) => (
                <SettingsSwitchItem>
                  <SettingsSwitchContent>
                    <FormLabel>
                      {t('Stream protocol strict validation')}
                    </FormLabel>
                    <FormDescription>
                      {t(
                        'When enabled, checks streaming responses for protocol errors and incomplete endings. When disabled, skips strict validation and keeps error logging. Priority: user, channel, then global.'
                      )}
                    </FormDescription>
                    {field.value === undefined &&
                      typeof legacyValue === 'boolean' && (
                        <FormDescription>
                          {t(
                            'Global defaults: Claude-specific validation {{status}}; other protocols enabled.',
                            {
                              status: legacyValue
                                ? t('Enabled')
                                : t('Disabled'),
                            }
                          )}
                          <Button
                            type='button'
                            variant='link'
                            size='sm'
                            disabled={!canEdit || form.formState.isSubmitting}
                            onClick={() => field.onChange(legacyValue)}
                          >
                            {legacyValue
                              ? t('Enable for all protocols')
                              : t('Disable for all protocols')}
                          </Button>
                        </FormDescription>
                      )}
                  </SettingsSwitchContent>
                  <FormControl>
                    <Switch
                      checked={field.value ?? true}
                      onCheckedChange={field.onChange}
                      disabled={!canEdit || form.formState.isSubmitting}
                    />
                  </FormControl>
                </SettingsSwitchItem>
              )}
            />
            <FormField
              control={form.control}
              name='StreamUsageRecoveryEnabled'
              render={({ field }) => (
                <SettingsSwitchItem>
                  <SettingsSwitchContent>
                    <FormLabel>
                      {t('Stream error & disconnect usage recovery')}
                    </FormLabel>
                    <FormDescription>
                      {t(
                        'When enabled, briefly drains late upstream usage after near-terminal client disconnects and includes billed usage on failed streams that remain connected.'
                      )}
                    </FormDescription>
                  </SettingsSwitchContent>
                  <FormControl>
                    <Switch
                      checked={field.value}
                      onCheckedChange={field.onChange}
                      disabled={!canEdit || form.formState.isSubmitting}
                    />
                  </FormControl>
                </SettingsSwitchItem>
              )}
            />
          </SettingsControlGroup>
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
