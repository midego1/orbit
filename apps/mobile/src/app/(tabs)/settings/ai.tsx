import { useState } from 'react'
import { View } from 'react-native'

import { ConfirmDialog, type ConfirmRequest } from '../../../components/settings/Dialog'
import { CheckRow } from '../../../components/settings/ProjectPicker'
import { Note, Select, SettingsCard, SettingsShell, WORKSPACE_NAV } from '../../../components/settings/Shell'
import { aiFailure, type AssistantSettings, type AssistantUsage, chatModelsToSave, formatCost, formatCount, keyLine, modelName, modelOptions, parseDailyCap, providerTexts, settingsChange, testResult } from '../../../data/ai-api'
import { useAiSettings, useAiWrites } from '../../../hooks/ai'
import { useOrbit } from '../../../orbit-context'
import { Button, Input, LabelTip, Text } from '../../../ui'

/** The web's Settings → AI: the workspace's Anthropic API key, the model, the models members may pick per chat, the
 * daily token limit, and the usage. */
export default function AiScreen() {
  const { workspace } = useOrbit()
  const canManage = workspace.permissions.includes('integrations.manage')
  const settings = useAiSettings(canManage)
  return (
    <SettingsShell title="Settings" nav={WORKSPACE_NAV} onRefresh={canManage ? () => settings.refetch() : undefined}>
      {!canManage ? (
        <SettingsCard title="Ask AI">
          <Text className="text-[14px] leading-[20px] text-muted-foreground">Only workspace owners and admins can change the AI settings.</Text>
        </SettingsCard>
      ) : settings.isPending ? (
        <SettingsCard title="Ask AI"><Note loading>Loading settings…</Note></SettingsCard>
      ) : settings.isError ? (
        <SettingsCard title="Ask AI">
          <View className="flex-row items-center gap-2">
            <Note error>Settings could not be loaded.</Note>
            <Button label="Retry" variant="ghost" onPress={() => void settings.refetch()} />
          </View>
        </SettingsCard>
      ) : (
        <>
          <KeyForm key={`${settings.data.model}:${settings.data.key.last4 ?? ''}:${settings.data.daily_token_cap}:${settings.data.allowed_models.join(',')}`} settings={settings.data} />
          <UsageCard settings={settings.data} />
        </>
      )}
    </SettingsShell>
  )
}

function KeyForm({ settings }: { settings: AssistantSettings }) {
  const { save, remove, test } = useAiWrites()
  const [model, setModel] = useState(settings.model)
  // the models members may pick per chat, besides the workspace's model (which is always allowed)
  const [allowed, setAllowed] = useState(() => chatModelsToSave(settings.allowed_models, settings.model))
  const [apiKey, setApiKey] = useState('')
  const [cap, setCap] = useState(String(settings.daily_token_cap))
  // the web's toasts and test line: the last outcome
  const [message, setMessage] = useState<{ text: string; error: boolean }>()
  const [confirm, setConfirm] = useState<ConfirmRequest | null>(null)
  const typed = apiKey.trim()

  const submit = () => {
    const parsed = parseDailyCap(cap, settings, typed !== '')
    if ('error' in parsed) {
      setMessage({ text: parsed.error, error: true })
      return
    }
    setMessage(undefined)
    save.mutate(settingsChange(settings, model, parsed.cap, typed, allowed), {
      onSuccess: () => {
        setApiKey('')
        setMessage({ text: 'AI settings saved.', error: false })
      },
      onError: (error) => setMessage({ text: aiFailure(error, 'The settings could not be saved.'), error: true }),
    })
  }
  const runTest = () => {
    setMessage(undefined)
    test.mutate(typed || undefined, {
      onSuccess: (result) => setMessage({ text: testResult(result, model), error: !result.ok }),
      onError: (error) => setMessage({ text: aiFailure(error, 'The key could not be tested.'), error: true }),
    })
  }
  const removeKey = () =>
    setConfirm({
      title: 'Remove the API key?',
      description: 'Ask AI stops working in this workspace until someone adds a key again.',
      confirmLabel: 'Remove key',
      danger: true,
      onConfirm: () =>
        remove.mutate(undefined, {
          onSuccess: () => setMessage({ text: 'API key removed.', error: false }),
          onError: (error) => setMessage({ text: aiFailure(error, 'The key could not be removed.'), error: true }),
        }),
    })
  const plain = { autoCapitalize: 'none', autoCorrect: false, spellCheck: false } as const
  const texts = providerTexts(settings)

  return (
    <SettingsCard
      title="Ask AI"
      description={texts.description}
    >
      <View className="gap-4">
        <Text className="text-[14px] leading-[20px] text-foreground">{keyLine(settings)}</Text>
        {settings.app_key ? null : <Note error>This server has no ORBIT_APP_KEY, so it cannot store an API key. Ask the server's operator to set one.</Note>}
        <View className="gap-1">
          <Text className="font-noto-medium text-[14px] leading-[19.25px]">Provider</Text>
          <Text className="text-[14px] leading-[20px] text-foreground">{texts.provider}</Text>
        </View>
        <View className="gap-2">
          <LabelTip label="Model" text="Sonnet suits most work. Opus is the most capable and costs about twice as much; Haiku is the fastest and cheapest." />
          <Select label="Model" value={model} options={modelOptions(settings)} onChange={setModel} />
        </View>
        <View className="gap-2">
          <LabelTip
            label="Models members may pick per chat"
            text="Members pick one of these for a chat with the model menu in the Ask AI panel (on the web). The model above is always allowed and is what a new chat uses. If you take a model off the list, chats that use it go back to the model above on their next message, and the member is told."
          />
          {settings.models.map((value) => {
            const isDefault = value === model
            return (
              <CheckRow
                key={value}
                label={`${modelName(value)}${isDefault ? " (the workspace's model)" : ''}`}
                checked={isDefault || allowed.includes(value)}
                muted={isDefault}
                onPress={() => {
                  if (isDefault) return
                  setAllowed(allowed.includes(value) ? allowed.filter((other) => other !== value) : [...allowed, value])
                }}
              />
            )
          })}
        </View>
        <Input
          label="Daily token limit"
          help="An approximate limit on tokens, not money: the most tokens the whole workspace may use per day (UTC). Cache reads count for a tenth, as they cost a tenth. Each request counts at an estimate while it runs, so the limit can be passed by about one request. Output tokens and Opus cost more, so the same limit costs more there. When the limit is reached, Ask AI stops until the next day."
          keyboardType="number-pad"
          value={cap}
          onChangeText={setCap}
          description={`Counted toward today's limit: ${formatCount(settings.tokens_today)} (cache reads count 10%)${settings.key.source === 'server' ? ` · at most ${formatCount(settings.max_daily_token_cap)} with the server's key` : ''}`}
        />
        <Input
          label={settings.key.source === 'workspace' ? 'Replace API key' : 'API key'}
          help={texts.keyHelp}
          secureTextEntry
          autoComplete="off"
          placeholder={texts.keyPlaceholder}
          {...plain}
          value={apiKey}
          onChangeText={setApiKey}
        />
        {message ? <Note error={message.error}>{message.text}</Note> : null}
        <View className="flex-row flex-wrap gap-2">
          <Button label={save.isPending ? 'Saving…' : 'Save'} disabled={save.isPending || (!settings.app_key && typed !== '')} onPress={submit} />
          <Button label={test.isPending ? 'Testing…' : 'Test'} variant="outline" disabled={test.isPending || (typed === '' && !settings.key.set)} onPress={runTest} />
          {settings.key.source === 'workspace' ? <Button label="Remove key" variant="ghost" disabled={remove.isPending} onPress={removeKey} /> : null}
        </View>
      </View>
      <ConfirmDialog request={confirm} onClose={() => setConfirm(null)} />
    </SettingsCard>
  )
}

/** The web's usage table, one block per period: a phone has no room for its seven columns. */
function UsagePeriod({ label, usage, costLabel }: { label: string; usage: AssistantUsage; costLabel: string }) {
  const rows: [string, string, string?][] = [
    ['Requests', formatCount(usage.total.requests)],
    ['Input', formatCount(usage.total.input_tokens), 'New input, billed at the full input price. Anthropic counts cache reads and cache writes separately, so they are not in this number.'],
    ['Cache reads', formatCount(usage.total.cache_read_tokens), "Input read from Anthropic's prompt cache: the earlier part of the conversation, billed at a small part of the input price."],
    ['Cache writes', formatCount(usage.total.cache_write_tokens), 'Input written to the prompt cache for the next steps, billed at 1.25 times the input price.'],
    ['Output', formatCount(usage.total.output_tokens), "Answers and tool calls, including the model's thinking, billed at the output price."],
    [costLabel, `~${formatCost(usage.estimated_cost_usd)}${usage.unpriced_requests ? ` · ${usage.unpriced_requests} not priced` : ''}`],
  ]
  return (
    <View className="gap-1.5">
      <Text className="font-noto-medium text-[13px] text-foreground">{label}</Text>
      {rows.map(([name, value, help]) => (
        <View key={name} className="flex-row items-center justify-between gap-3">
          {help ? <LabelTip label={name} text={help} className="text-[13px] leading-[18px] text-muted-foreground" /> : <Text className="text-[13px] leading-[18px] text-muted-foreground">{name}</Text>}
          <Text className="text-[13px] leading-[18px] text-foreground tabular-nums">{value}</Text>
        </View>
      ))}
    </View>
  )
}

function UsageCard({ settings }: { settings: AssistantSettings }) {
  const texts = providerTexts(settings)
  return (
    <SettingsCard
      title="Usage"
      description="Model requests made by Ask AI in this workspace, with every member's requests counted, as Anthropic reported them. A request that is still running counts at an estimate until it ends."
    >
      <View className="gap-4">
        <UsagePeriod label="Today (UTC)" usage={settings.usage.today} costLabel={texts.costLabel} />
        <View className="border-t border-border" />
        <UsagePeriod label="Last 30 days" usage={settings.usage.last_30_days} costLabel={texts.costLabel} />
        {texts.gatewayNote ? <Note>{texts.gatewayNote}</Note> : null}
        <Text className="text-[12px] leading-[17px] text-muted-foreground">
          A rough estimate at Anthropic's list prices per million tokens as of November 2026: Claude Sonnet 5.5 $2 input, $10 output, $0.10 cache reads; Opus 5.5 $4, $20, $0.20; Haiku 5.5 $0.10, $0.50, $0.01 (prompts over 100,000 tokens $0.50, $2.50, $0.05). Cache writes cost 1.25 times input. Prices can change and discounts are not included: your Anthropic invoice is what counts.
        </Text>
      </View>
    </SettingsCard>
  )
}
