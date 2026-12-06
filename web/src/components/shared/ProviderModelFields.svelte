<script lang="ts">
  import type { ProviderPresetInfo } from '../../lib/types';

  let {
    presets,
    provider = $bindable(''),
    model = $bindable(''),
    idPrefix = 'pm',
    allowEmptyProvider = false,
    stacked = false,
    onProviderChange,
  }: {
    presets: ReadonlyArray<ProviderPresetInfo>;
    provider: string;
    model: string;
    idPrefix?: string;
    allowEmptyProvider?: boolean;
    stacked?: boolean;
    onProviderChange?: (nextProvider: string) => void;
  } = $props();

  const selectedPreset = $derived(presets.find((p) => p.name === provider));
  const listId = $derived(`${idPrefix}-models-list`);

  function handleProviderInput(nextProv: string) {
    provider = nextProv;
    const preset = presets.find((p) => p.name === nextProv);
    model = preset?.default_model ?? '';
    onProviderChange?.(nextProv);
  }
</script>

<div class="pm-fields" class:stacked>
  <label class="pm-field">
    <span>Provider</span>
    <select
      class="select"
      value={provider}
      onchange={(e) => handleProviderInput((e.currentTarget as HTMLSelectElement).value)}
    >
      {#if allowEmptyProvider}
        <option value="">Select provider…</option>
      {/if}
      {#each presets as p (p.name)}
        <option value={p.name}>{p.name}{allowEmptyProvider && p.default_model ? ` (${p.default_model})` : ''}</option>
      {/each}
    </select>
  </label>

  <label class="pm-field">
    <span>Model</span>
    <input
      class="input mono"
      list={listId}
      bind:value={model}
      placeholder={selectedPreset?.default_model || 'e.g. deepseek-chat'}
    />
    <datalist id={listId}>
      {#each selectedPreset?.models ?? [] as m (m.Label)}
        <option value={m.Label}>{m.Detail}</option>
      {/each}
    </datalist>
  </label>
</div>

<style>
  .pm-fields {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  .pm-fields.stacked {
    grid-template-columns: 1fr;
    gap: 8px;
  }

  @media (max-width: 720px) {
    .pm-fields {
      grid-template-columns: 1fr;
    }
  }

  .pm-field {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 12.5px;
    color: var(--text-muted);
  }
</style>
