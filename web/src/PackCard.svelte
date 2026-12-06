<script lang="ts">
  import type { Component } from 'svelte';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Badge, badgeVariants, type BadgeVariant } from '$lib/components/ui/badge/index.js';
  import { Input } from '$lib/components/ui/input/index.js';
  import { normalizeTag, tagStore } from '$lib/tags.svelte.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import type { Pack, PackStatus } from '$lib/types.js';

  import BookOpenIcon from '@lucide/svelte/icons/book-open';
  import BookTextIcon from '@lucide/svelte/icons/book-text';
  import MapIcon from '@lucide/svelte/icons/map';
  import HeartPulseIcon from '@lucide/svelte/icons/heart-pulse';
  import PackageIcon from '@lucide/svelte/icons/package';
  import BotIcon from '@lucide/svelte/icons/bot';
  import CircleCheckIcon from '@lucide/svelte/icons/circle-check';
  import CircleDashedIcon from '@lucide/svelte/icons/circle-dashed';
  import TriangleAlertIcon from '@lucide/svelte/icons/triangle-alert';
  import CircleXIcon from '@lucide/svelte/icons/circle-x';
  import ArrowUpRightIcon from '@lucide/svelte/icons/arrow-up-right';
  import TagIcon from '@lucide/svelte/icons/tag';
  import XIcon from '@lucide/svelte/icons/x';
  import ChevronDownIcon from '@lucide/svelte/icons/chevron-down';
  import FileTextIcon from '@lucide/svelte/icons/file-text';
  import Trash2Icon from '@lucide/svelte/icons/trash-2';
  import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';

  let {
    pack,
    activeTags = [],
    onTagClick,
    onRemoved,
  }: {
    pack: Pack;
    activeTags?: string[];
    onTagClick?: (tag: string) => void;
    onRemoved?: (message: string) => void;
  } = $props();

  const m = $derived(pack.manifest);

  const categoryIcons: Record<string, Component> = {
    encyclopedia: BookOpenIcon,
    manuals: BookTextIcon,
    maps: MapIcon,
    medical: HeartPulseIcon,
    ai: BotIcon,
  };
  const CategoryIcon = $derived(categoryIcons[m?.category ?? ''] ?? PackageIcon);

  const statuses: Record<PackStatus, { label: string; variant: BadgeVariant; icon: Component }> = {
    ok: { label: 'Ready', variant: 'secondary', icon: CircleCheckIcon },
    unsupported: { label: 'Not supported yet', variant: 'outline', icon: CircleDashedIcon },
    incomplete: { label: 'Incomplete', variant: 'destructive', icon: TriangleAlertIcon },
    invalid: { label: 'Damaged', variant: 'destructive', icon: CircleXIcon },
  };
  const status = $derived(statuses[pack.status]);

  // ZIM packs open in the in-app viewer; PDFs open in the browser's own viewer.
  const inApp = $derived(m?.format === 'zim' || m?.format === 'pmtiles');
  // LLM model and runtime packs are used by Chat, not opened on their own.
  const forChat = $derived(m?.format === 'llm' || m?.format === 'llm-runtime');
  const contentUrl = $derived(
    !m
      ? ''
      : inApp
        ? `#/pack/${encodeURIComponent(m.packId)}/`
        : `/content/${encodeURIComponent(m.packId)}/${m.entrypoint.split('/').map(encodeURIComponent).join('/')}`,
  );

  // PDF packs can hold several files (custom packs especially): Open shows
  // the first, and the card lists the rest.
  const fileUrl = (path: string) =>
    `/content/${encodeURIComponent(m!.packId)}/${path.split('/').map(encodeURIComponent).join('/')}`;
  const pdfFiles = $derived(
    m?.format === 'pdf' && pack.status === 'ok' ? (m.files ?? []).filter((f) => f.path.toLowerCase().endsWith('.pdf')) : [],
  );
  let showFiles = $state(false);

  const details = $derived(
    m
      ? [
          ['Format', m.format || '—'],
          ['Edition', m.version],
          ['Content date', m.contentDate],
          ['Language', m.languages?.join(', ')],
          ['Size', pack.totalBytes ? formatBytes(pack.totalBytes) : ''],
        ].filter(([, v]) => v)
      : [],
  );

  // ---- Tags ----
  const tags = $derived(tagStore.of(m?.packId));
  let editing = $state(false);
  let draft = $state('');
  let saving = $state(false);
  let tagInput = $state<HTMLInputElement | null>(null);
  const datalistId = $derived(`tag-suggestions-${m?.packId}`);
  const suggestions = $derived(tagStore.all.map((t) => t.tag).filter((t) => !tags.includes(t)));

  async function saveTags(next: string[]) {
    if (!m) return;
    saving = true;
    await tagStore.setPackTags(m.packId, next);
    saving = false;
  }

  async function addDraft() {
    // Commas separate several tags typed at once: "hunting, recipes".
    const added = draft.split(',').map(normalizeTag).filter((t) => t && !tags.includes(t));
    draft = '';
    if (added.length) await saveTags([...tags, ...added]);
    tagInput?.focus();
  }

  function onTagKey(e: KeyboardEvent) {
    if (e.key === 'Enter' || e.key === ',') {
      e.preventDefault();
      addDraft();
    } else if (e.key === 'Escape') {
      draft = '';
      editing = false;
    } else if (e.key === 'Backspace' && draft === '' && tags.length) {
      saveTags(tags.slice(0, -1));
    }
  }

  function startEditing() {
    editing = true;
    queueMicrotask(() => tagInput?.focus());
  }

  async function finishEditing() {
    if (draft.trim()) await addDraft();
    editing = false;
  }

  // ---- Removing ----
  // Any pack can be removed here, including hand-made and damaged ones.
  // Packs without a readable pack.json have no ID, so they're named by path.
  let confirming = $state(false);
  let removeBusy = $state(false);
  let removeError = $state('');
  let needsWarning = $state(''); // "X need this pack. Remove anyway?"
  const name = $derived(m?.title || pack.manifestPath);

  function askRemove() {
    confirming = true;
    removeError = '';
    needsWarning = '';
  }

  async function confirmRemove() {
    removeBusy = true;
    removeError = '';
    try {
      const res = await fetch('/api/store/remove', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(
          m?.packId
            ? { packId: m.packId, force: !!needsWarning }
            : { manifestPath: pack.manifestPath, force: !!needsWarning },
        ),
      });
      const body = await res.json().catch(() => ({}));
      if (res.status === 409 && typeof body.error === 'string' && body.error.endsWith('Remove anyway?')) {
        needsWarning = body.error;
        return;
      }
      if (!res.ok) throw new Error(body.error ?? `${res.status} ${res.statusText}`);
      confirming = false;
      onRemoved?.(body.message || `${name} was removed from the library.`);
    } catch (e) {
      removeError = e instanceof Error ? e.message : String(e);
    } finally {
      removeBusy = false;
    }
  }

  function onKey(e: KeyboardEvent) {
    if (e.key === 'Escape' && confirming && !removeBusy) confirming = false;
  }

  function formatBytes(n: number) {
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) {
      n /= 1024;
      i++;
    }
    return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
  }
</script>

<svelte:window onkeydown={onKey} />

<Card.Root class="h-full">
  <Card.Header>
    <div class="text-muted-foreground mb-1 flex items-center gap-2 text-xs font-medium uppercase tracking-wide">
      <CategoryIcon class="size-3.5" />
      {m?.category || 'pack'}
    </div>
    <Card.Title class="text-base">{m?.title || pack.manifestPath}</Card.Title>
    {#if m?.description}
      <Card.Description>{m.description}</Card.Description>
    {/if}
    <Card.Action>
      <Badge variant={status.variant}>
        <status.icon data-icon="inline-start" />
        {status.label}
      </Badge>
    </Card.Action>
  </Card.Header>

  <Card.Content class="flex flex-col gap-4">
    {#if details.length}
      <dl class="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3">
        {#each details as [label, value] (label)}
          <div>
            <dt class="text-muted-foreground text-xs">{label}</dt>
            <dd class="font-medium">{value}</dd>
          </div>
        {/each}
      </dl>
    {/if}

    {#if m && editing}
      <div class="flex flex-col gap-2">
        <div class="flex flex-wrap gap-1.5">
          {#each tags as tag (tag)}
            <Badge variant="secondary" class="pr-1">
              {tag}
              <button
                type="button"
                class="hover:bg-foreground/10 rounded-full p-0.5"
                aria-label="Remove tag {tag}"
                disabled={saving}
                onclick={() => saveTags(tags.filter((t) => t !== tag))}
              >
                <XIcon class="size-3" />
              </button>
            </Badge>
          {:else}
            <span class="text-muted-foreground text-xs">No tags yet.</span>
          {/each}
        </div>
        <div class="flex gap-2">
          <Input
            bind:ref={tagInput}
            bind:value={draft}
            onkeydown={onTagKey}
            list={datalistId}
            maxlength={200}
            placeholder="Add a tag, then press Enter"
            aria-label="Add a tag to {m.title}"
            class="h-8"
          />
          <datalist id={datalistId}>
            {#each suggestions as s (s)}<option value={s}></option>{/each}
          </datalist>
          <Button size="sm" variant="outline" onclick={finishEditing} disabled={saving}>Done</Button>
        </div>
      </div>
    {:else if m}
      <div class="flex flex-wrap items-center gap-1.5">
        {#each tags as tag (tag)}
          <button
            type="button"
            class={badgeVariants({ variant: activeTags.includes(tag) ? 'default' : 'outline' })}
            title={activeTags.includes(tag) ? `Stop filtering by "${tag}"` : `Show packs tagged "${tag}"`}
            aria-pressed={activeTags.includes(tag)}
            onclick={() => onTagClick?.(tag)}
          >
            {tag}
          </button>
        {/each}
        <button
          type="button"
          class="{badgeVariants({ variant: 'ghost' })} text-muted-foreground"
          onclick={startEditing}
          disabled={!tagStore.loaded}
        >
          <TagIcon data-icon="inline-start" />
          {tags.length ? 'Edit tags' : 'Add tags'}
        </button>
      </div>
    {/if}

    {#if pdfFiles.length > 1}
      <div>
        <button
          type="button"
          class="text-muted-foreground hover:text-foreground flex items-center gap-1 text-xs font-medium"
          aria-expanded={showFiles}
          onclick={() => (showFiles = !showFiles)}
        >
          <ChevronDownIcon class="size-3.5 transition-transform {showFiles ? 'rotate-180' : ''}" />
          {showFiles ? 'Hide files' : `Show all ${pdfFiles.length} files`}
        </button>
        {#if showFiles}
          <ul class="mt-2 max-h-60 space-y-1 overflow-y-auto text-sm">
            {#each pdfFiles as f (f.path)}
              <li>
                <a href={fileUrl(f.path)} target="_blank" rel="noopener" class="hover:text-primary flex items-center gap-1.5 truncate underline-offset-2 hover:underline">
                  <FileTextIcon class="text-muted-foreground size-3.5 shrink-0" />
                  <span class="truncate">{f.path.split('/').pop()}</span>
                </a>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {/if}

    {#if pack.problems.length}
      <ul class="text-destructive list-disc space-y-1 pl-4 text-xs">
        {#each pack.problems as problem}<li>{problem}</li>{/each}
      </ul>
    {/if}
  </Card.Content>

  <Card.Footer class="mt-auto flex items-end justify-between gap-4">
    <p class="text-muted-foreground text-xs">
      {#if m?.source?.name || m?.source?.license}
        {m.source.name || 'Unknown source'}{#if m.source.license}&nbsp;· {m.source.license}{/if}
        {#if m.source.attribution}<br />{m.source.attribution}{/if}
      {/if}
    </p>
    <div class="flex shrink-0 items-center gap-1">
    <Button size="icon-sm" variant="ghost" class="text-muted-foreground" onclick={askRemove} aria-label="Remove {name}" title="Remove">
      <Trash2Icon />
    </Button>
    {#if pack.status === 'ok'}
      {#if forChat && m?.format === 'llm'}
        <Button href="#/chat" variant="outline" size="sm">Chat</Button>
      {:else if forChat}
        <span class="text-muted-foreground shrink-0 text-xs">Used by Chat</span>
      {:else if inApp}
        <Button href={contentUrl} size="sm">Open</Button>
      {:else}
        <Button href={contentUrl} target="_blank" rel="noopener" size="sm">
          Open
          <ArrowUpRightIcon data-icon="inline-end" />
        </Button>
      {/if}
    {/if}
    </div>
  </Card.Footer>
</Card.Root>

{#if confirming}
  <div class="fixed inset-0 z-20 flex items-end justify-center bg-black/50 p-4 sm:items-center" role="presentation" onclick={(e) => e.target === e.currentTarget && !removeBusy && (confirming = false)}>
    <div class="bg-background w-full max-w-md rounded-xl border p-6 shadow-lg" role="alertdialog" aria-modal="true" aria-labelledby="remove-{pack.manifestPath}">
      <h2 id="remove-{pack.manifestPath}" class="text-lg font-semibold leading-tight">Remove {name}?</h2>
      <p class="text-muted-foreground mt-2 text-sm">
        Its folder is deleted from the drive{#if pack.totalBytes}, freeing {formatBytes(pack.totalBytes)}{/if},
        and it's taken off the library list. This can't be undone.
      </p>

      {#if needsWarning}
        <Alert.Root variant="destructive" class="mt-4">
          <TriangleAlertIcon />
          <Alert.Title>Other packs need this one</Alert.Title>
          <Alert.Description>{needsWarning}</Alert.Description>
        </Alert.Root>
      {/if}

      {#if removeError}
        <Alert.Root variant="destructive" class="mt-4">
          <CircleAlertIcon />
          <Alert.Title>Couldn't remove it</Alert.Title>
          <Alert.Description>{removeError}</Alert.Description>
        </Alert.Root>
      {/if}

      <div class="mt-6 flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
        <Button variant="outline" onclick={() => (confirming = false)} disabled={removeBusy}>Keep it</Button>
        <Button variant="destructive" onclick={confirmRemove} disabled={removeBusy}>
          <Trash2Icon data-icon="inline-start" />
          {removeBusy ? 'Removing…' : needsWarning ? 'Remove anyway' : 'Remove'}
        </Button>
      </div>
    </div>
  </div>
{/if}
