<script lang="ts">
  import type { SlashCommandOption } from '../../lib/autocomplete';
  import type { MountedFileView } from '../../lib/types';

  let {
    mode,
    slashItems = [],
    fileItems = [],
    activeIndex = 0,
    onpickSlash,
    onpickFile,
  }: {
    mode: 'slash' | 'mention';
    slashItems?: ReadonlyArray<SlashCommandOption>;
    fileItems?: ReadonlyArray<MountedFileView>;
    activeIndex?: number;
    onpickSlash?: (opt: SlashCommandOption) => void;
    onpickFile?: (relPath: string) => void;
  } = $props();
</script>

{#if mode === 'slash' && slashItems.length > 0}
  <div class="mention-menu" role="listbox" aria-label="Slash commands">
    {#each slashItems as opt, i (opt.cmd)}
      <button
        type="button"
        role="option"
        aria-selected={i === activeIndex}
        class="mention-row"
        class:active={i === activeIndex}
        onclick={() => onpickSlash?.(opt)}
      >
        <code class="mono cmd-name">{opt.cmd}</code>
        <span class="muted">{opt.desc}</span>
      </button>
    {/each}
  </div>
{:else if mode === 'mention' && fileItems.length > 0}
  <div class="mention-menu" role="listbox" aria-label="Workspace files">
    {#each fileItems as f, i (f.rel_path)}
      <button
        type="button"
        role="option"
        aria-selected={i === activeIndex}
        class="mention-row"
        class:active={i === activeIndex}
        onclick={() => onpickFile?.(f.rel_path)}
      >
        <span class="mono fpath">{f.rel_path}</span>
        <span class="pill pill-muted">{f.access_mode}</span>
      </button>
    {/each}
  </div>
{/if}

<style>
  .mention-menu {
    position: absolute;
    left: 0;
    right: 0;
    bottom: calc(100% + 6px);
    background: var(--bg-surface);
    border: 1px solid var(--border);
    border-radius: var(--radius-md);
    padding: 4px;
    max-height: 220px;
    overflow-y: auto;
    box-shadow: var(--shadow);
    z-index: 25;
  }

  .mention-row {
    width: 100%;
    border: none;
    background: transparent;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 10px;
    padding: 7px 10px;
    border-radius: 6px;
    text-align: left;
    font-size: 12.5px;
    min-height: 32px;
  }

  .mention-row:hover,
  .mention-row.active {
    background: var(--bg-elevated);
  }

  .cmd-name {
    color: var(--accent);
    font-weight: 600;
  }

  .fpath {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }
</style>
