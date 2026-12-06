<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import type { Compartment } from '@codemirror/state';
  import type { EditorView } from '@codemirror/view';
  import { app } from '../lib/store.svelte';

  let {
    value = '',
    filename = '',
    readonly = false,
    minHeight = '220px',
    onchange,
  }: {
    value: string;
    filename?: string;
    readonly?: boolean;
    minHeight?: string;
    onchange?: (next: string) => void;
  } = $props();

  type LoaderMod = typeof import('../lib/codemirror-loader');

  let host: HTMLDivElement | undefined = $state();
  let loading = $state(true);
  let mod: LoaderMod | null = null;
  let view: EditorView | null = null;
  let langComp: Compartment | null = null;
  let themeComp: Compartment | null = null;
  let readOnlyComp: Compartment | null = null;
  let lastEmitted = '';
  let destroyed = false;

  function pickLanguage(cm: LoaderMod, name: string) {
    const low = name.toLowerCase();
    if (low.endsWith('.py')) return cm.python();
    if (low.endsWith('.md') || low.endsWith('.markdown')) return cm.markdown();
    if (low.endsWith('.json')) return cm.json();
    if (
      low.endsWith('.ts') ||
      low.endsWith('.tsx') ||
      low.endsWith('.js') ||
      low.endsWith('.jsx') ||
      low.endsWith('.mjs') ||
      low.endsWith('.svelte')
    ) {
      return cm.javascript({ typescript: low.endsWith('.ts') || low.endsWith('.tsx'), jsx: true });
    }
    return [];
  }

  function makeCatppuccinTheme(cm: LoaderMod, mode: 'mocha' | 'latte') {
    const dark = mode === 'mocha';
    const baseTheme = cm.EditorView.theme(
      {
        '&': {
          backgroundColor: dark ? '#1E1E2E' : '#EFF1F5',
          color: dark ? '#CDD6F4' : '#4C4F69',
          fontFamily: 'var(--font-mono)',
          fontSize: '12.5px',
          height: '100%',
        },
        '.cm-scroller': {
          overflow: 'auto',
          fontFamily: 'var(--font-mono)',
          lineHeight: '1.52',
        },
        '.cm-content': {
          caretColor: dark ? '#CBA6F7' : '#8839EF',
          padding: '8px 0',
        },
        '.cm-gutters': {
          backgroundColor: dark ? '#181825' : '#E6E9EF',
          color: dark ? '#6C7086' : '#6C6F85',
          borderRight: `1px solid ${dark ? 'rgba(180,190,254,0.18)' : 'rgba(114,135,253,0.22)'}`,
        },
        '.cm-activeLine': {
          backgroundColor: dark ? 'rgba(49,50,68,0.45)' : 'rgba(204,208,218,0.45)',
        },
        '.cm-activeLineGutter': {
          backgroundColor: dark ? '#313244' : '#CCD0DA',
          color: dark ? '#B4BEFE' : '#7287FD',
        },
        '&.cm-focused .cm-cursor': {
          borderLeftColor: dark ? '#CBA6F7' : '#8839EF',
        },
        '&.cm-focused .cm-selectionBackground, ::selection': {
          backgroundColor: dark ? 'rgba(180,190,254,0.24)' : 'rgba(114,135,253,0.24)',
        },
      },
      { dark }
    );

    const hl = cm.HighlightStyle.define([
      { tag: [cm.tags.keyword, cm.tags.operatorKeyword], color: dark ? '#CBA6F7' : '#8839EF' },
      { tag: [cm.tags.function(cm.tags.variableName), cm.tags.labelName], color: dark ? '#89B4FA' : '#1E66F5' },
      { tag: [cm.tags.string, cm.tags.special(cm.tags.string)], color: dark ? '#A6E3A1' : '#40A02B' },
      { tag: [cm.tags.number, cm.tags.bool, cm.tags.atom], color: dark ? '#FAB387' : '#FE640B' },
      { tag: [cm.tags.typeName, cm.tags.className, cm.tags.propertyName], color: dark ? '#F9E2AF' : '#DF8E1D' },
      { tag: [cm.tags.comment, cm.tags.meta], color: dark ? '#6C7086' : '#6C6F85', fontStyle: 'italic' },
      { tag: [cm.tags.heading], color: dark ? '#CBA6F7' : '#8839EF', fontWeight: '700' },
      { tag: [cm.tags.invalid], color: dark ? '#F38BA8' : '#D20F39' },
    ]);

    return [baseTheme, cm.syntaxHighlighting(hl)];
  }

  onMount(async () => {
    const cm = await import('../lib/codemirror-loader');
    if (destroyed || !host) return;
    mod = cm;
    langComp = new cm.Compartment();
    themeComp = new cm.Compartment();
    readOnlyComp = new cm.Compartment();

    lastEmitted = value;
    const state = cm.EditorState.create({
      doc: value,
      extensions: [
        cm.lineNumbers(),
        cm.highlightActiveLineGutter(),
        cm.highlightActiveLine(),
        cm.drawSelection(),
        cm.history(),
        cm.keymap.of(readonly ? [...cm.defaultKeymap] : [...cm.defaultKeymap, ...cm.historyKeymap, cm.indentWithTab]),
        langComp.of(pickLanguage(cm, filename)),
        themeComp.of(makeCatppuccinTheme(cm, app.theme)),
        readOnlyComp.of(cm.EditorState.readOnly.of(readonly)),
        cm.EditorView.updateListener.of((u) => {
          if (u.docChanged && onchange) {
            const next = u.state.doc.toString();
            lastEmitted = next;
            onchange(next);
          }
        }),
      ],
    });
    view = new cm.EditorView({ state, parent: host });
    loading = false;
  });

  $effect(() => {
    if (!view || !mod || !themeComp) return;
    view.dispatch({ effects: themeComp.reconfigure(makeCatppuccinTheme(mod, app.theme)) });
  });

  $effect(() => {
    if (!view || !mod || !langComp) return;
    view.dispatch({ effects: langComp.reconfigure(pickLanguage(mod, filename)) });
  });

  $effect(() => {
    if (!view || !mod || !readOnlyComp) return;
    view.dispatch({ effects: readOnlyComp.reconfigure(mod.EditorState.readOnly.of(readonly)) });
  });

  $effect(() => {
    if (!view) return;
    const cur = view.state.doc.toString();
    if (value !== cur && value !== lastEmitted) {
      lastEmitted = value;
      view.dispatch({
        changes: { from: 0, to: cur.length, insert: value },
      });
    }
  });

  onDestroy(() => {
    destroyed = true;
    view?.destroy();
    view = null;
  });
</script>

<div class="cm-host" style:min-height={minHeight} bind:this={host}>
  {#if loading}
    <div class="cm-loading">Loading editor…</div>
  {/if}
</div>

<style>
  .cm-host {
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    overflow: hidden;
    height: 100%;
    display: flex;
    flex-direction: column;
    background: var(--bg-panel);
  }

  .cm-loading {
    padding: 16px;
    font-size: 12px;
    color: var(--text-muted);
  }

  .cm-host :global(.cm-editor) {
    height: 100%;
    flex: 1;
    min-height: 0;
  }
</style>
