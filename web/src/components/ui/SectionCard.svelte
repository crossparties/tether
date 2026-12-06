<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    title = '',
    subtitle = '',
    actions,
    children,
  }: {
    title?: string;
    subtitle?: string;
    actions?: Snippet;
    children: Snippet;
  } = $props();
</script>

<section class="card ui-sec">
  {#if title || actions}
    <div class="ui-sec-head">
      <div class="ui-sec-titles">
        {#if title}
          <h3 class="ui-sec-title">{title}</h3>
        {/if}
        {#if subtitle}
          <p class="ui-sec-sub">{subtitle}</p>
        {/if}
      </div>
      {#if actions}
        <div class="ui-sec-acts">
          {@render actions()}
        </div>
      {/if}
    </div>
  {/if}
  {@render children()}
</section>

<style>
  .ui-sec {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .ui-sec-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 10px;
    flex-wrap: wrap;
  }

  .ui-sec-titles {
    min-width: 0;
  }

  .ui-sec-title {
    margin: 0;
    font-size: 14px;
    font-weight: 600;
    color: var(--text);
  }

  .ui-sec-sub {
    margin: 3px 0 0;
    font-size: 12.5px;
    color: var(--text-muted);
  }

  .ui-sec-acts {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
</style>
