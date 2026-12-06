<script lang="ts">
  import { onMount, type Component } from 'svelte';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import { Badge, badgeVariants } from '$lib/components/ui/badge/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import type { StoreJob, StorePack, StoreView } from '$lib/types.js';

  import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
  import RefreshCwIcon from '@lucide/svelte/icons/refresh-cw';
  import HardDriveIcon from '@lucide/svelte/icons/hard-drive';
  import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';
  import CircleCheckIcon from '@lucide/svelte/icons/circle-check';
  import CircleArrowUpIcon from '@lucide/svelte/icons/circle-arrow-up';
  import TriangleAlertIcon from '@lucide/svelte/icons/triangle-alert';
  import ShieldAlertIcon from '@lucide/svelte/icons/shield-alert';
  import DownloadIcon from '@lucide/svelte/icons/download';
  import PackagePlusIcon from '@lucide/svelte/icons/package-plus';
  import XIcon from '@lucide/svelte/icons/x';
  import BookOpenIcon from '@lucide/svelte/icons/book-open';
  import BookTextIcon from '@lucide/svelte/icons/book-text';
  import LibraryIcon from '@lucide/svelte/icons/library';
  import MapIcon from '@lucide/svelte/icons/map';
  import HeartPulseIcon from '@lucide/svelte/icons/heart-pulse';
  import BotIcon from '@lucide/svelte/icons/bot';
  import PackageIcon from '@lucide/svelte/icons/package';
  import PauseIcon from '@lucide/svelte/icons/pause';
  import PlayIcon from '@lucide/svelte/icons/play';
  import RotateCcwIcon from '@lucide/svelte/icons/rotate-ccw';
  import Trash2Icon from '@lucide/svelte/icons/trash-2';

  let view = $state<StoreView | null>(null);
  let loadError = $state('');
  let checking = $state(false);
  let checkError = $state('');

  async function load() {
    try {
      const res = await fetch('/api/store');
      if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
      view = await res.json();
      loadError = '';
    } catch (e) {
      loadError = e instanceof Error ? e.message : String(e);
    }
  }

  // Downloads the latest pack list. Only ever runs when the user asks.
  async function checkForPacks() {
    checking = true;
    checkError = '';
    try {
      const res = await fetch('/api/store/refresh', { method: 'POST' });
      const body = await res.json();
      if (!res.ok) throw new Error(body.error ?? `${res.status} ${res.statusText}`);
      view = body;
    } catch (e) {
      checkError = e instanceof Error ? e.message : String(e);
    } finally {
      checking = false;
    }
  }

  // ---- Downloads ----
  let jobs = $state<StoreJob[]>([]);
  let installing = $state(false);
  let installError = $state('');
  const ACTIVE = ['queued', 'downloading', 'checking', 'installing'];
  const jobFor = (id: string) => jobs.find((j) => j.packId === id);
  let pollTimer: ReturnType<typeof setTimeout> | undefined;

  function setJobs(next: StoreJob[]) {
    // A pack finished: refresh the list so it shows as in the library.
    const finished = next.some((j) => j.state === 'done' && jobFor(j.packId)?.state !== 'done');
    jobs = next;
    if (finished) load();
    clearTimeout(pollTimer);
    if (next.some((j) => ACTIVE.includes(j.state))) pollTimer = setTimeout(pollJobs, 1000);
  }

  async function pollJobs() {
    try {
      const res = await fetch('/api/store/jobs');
      if (res.ok) setJobs(await res.json());
    } catch {
      pollTimer = setTimeout(pollJobs, 3000); // launcher busy or restarting
    }
  }

  async function startInstall() {
    if (!selected) return;
    installing = true;
    installError = '';
    try {
      const res = await fetch('/api/store/install', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ packId: selected.packId }),
      });
      const body = await res.json();
      if (!res.ok) throw new Error(body.error ?? `${res.status} ${res.statusText}`);
      setJobs(body);
      selected = null;
    } catch (e) {
      installError = e instanceof Error ? e.message : String(e);
    } finally {
      installing = false;
    }
  }

  async function jobAction(job: StoreJob, action: 'pause' | 'resume' | 'cancel') {
    if (action === 'cancel' && job.state !== 'done' && job.done > 0) {
      if (!confirm(`Stop downloading ${job.title} and delete the ${formatBytes(job.done)} downloaded so far?`)) return;
    }
    try {
      const res = await fetch(`/api/store/jobs/${encodeURIComponent(job.packId)}/${action}`, { method: 'POST' });
      if (res.ok) setJobs(await res.json());
    } catch {
      // the next poll shows the real state
    }
    if (action === 'cancel') setTimeout(pollJobs, 500); // a running job takes a moment to stop
  }

  function eta(job: StoreJob) {
    if (job.state !== 'downloading' || job.speed < 1) return '';
    const secs = (job.total - job.done) / job.speed;
    if (secs < 90) return 'less than 2 minutes left';
    if (secs < 5400) return `about ${Math.round(secs / 60)} minutes left`;
    return `about ${Math.round(secs / 3600)} hours left`;
  }

  const jobLabels: Record<string, string> = {
    queued: 'Waiting',
    downloading: 'Downloading',
    checking: 'Checking',
    installing: 'Adding to the library',
    paused: 'Paused',
    failed: "Didn't finish",
    done: 'Added to the library',
  };

  onMount(() => {
    load();
    pollJobs();
    return () => clearTimeout(pollTimer);
  });

  // ---- Display helpers ----
  const categories: Record<string, { label: string; icon: Component }> = {
    encyclopedia: { label: 'Encyclopedias', icon: BookOpenIcon },
    medical: { label: 'Medical', icon: HeartPulseIcon },
    books: { label: 'Books', icon: LibraryIcon },
    manuals: { label: 'Manuals', icon: BookTextIcon },
    maps: { label: 'Maps', icon: MapIcon },
    ai: { label: 'Offline AI', icon: BotIcon },
  };
  const categoryOf = (c: string) => categories[c] ?? { label: c ? c[0].toUpperCase() + c.slice(1) : 'Other', icon: PackageIcon };

  // Same units as the library page (PackCard).
  function formatBytes(n: number) {
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) {
      n /= 1024;
      i++;
    }
    return `${n.toFixed(i === 0 ? 0 : n < 10 ? 1 : 0)} ${units[i]}`;
  }

  function friendlyDate(iso?: string) {
    if (!iso) return '';
    const d = new Date(iso.length === 10 ? iso + 'T12:00:00' : iso);
    return d.toLocaleDateString([], { year: 'numeric', month: 'long', day: 'numeric' });
  }

  const byId = $derived(new Map((view?.packs ?? []).map((p) => [p.packId, p])));
  const titleOf = (id: string) => byId.get(id)?.title ?? id;

  // ---- Category filter ----
  let activeCategory = $state<string | null>(null);
  const categoryCounts = $derived.by(() => {
    const counts = new Map<string, number>();
    for (const p of view?.packs ?? []) counts.set(p.category, (counts.get(p.category) ?? 0) + 1);
    return [...counts].sort((a, b) => categoryOf(a[0]).label.localeCompare(categoryOf(b[0]).label));
  });
  const shown = $derived(
    (view?.packs ?? [])
      .filter((p) => !activeCategory || p.category === activeCategory)
      .sort(
        (a, b) =>
          categoryOf(a.category).label.localeCompare(categoryOf(b.category).label) ||
          // The world overview first among the maps: every regional map needs it.
          Number(b.packId === 'maps-world') - Number(a.packId === 'maps-world') ||
          a.title.localeCompare(b.title),
      ),
  );
  const installedCount = $derived(view?.packs.filter((p) => p.state === 'installed').length ?? 0);
  const updateCount = $derived(view?.packs.filter((p) => p.state === 'update').length ?? 0);

  // ---- Drive space ----
  const drive = $derived(view?.drive);
  const usedPct = $derived(drive?.known && drive.totalBytes ? ((drive.totalBytes - drive.freeBytes) / drive.totalBytes) * 100 : 0);

  // ---- Install plan (the confirm panel) ----
  let selected = $state<StorePack | null>(null);

  // What installing the selected pack would download: the pack itself plus
  // anything it requires that isn't installed yet.
  const plan = $derived.by(() => {
    if (!selected) return null;
    const items: StorePack[] = [];
    const seen = new Set<string>();
    const visit = (p: StorePack) => {
      for (const id of p.requires) {
        const dep = byId.get(id);
        if (dep && !seen.has(id) && dep.state !== 'installed') {
          seen.add(id);
          visit(dep);
          items.push(dep);
        }
      }
    };
    visit(selected);
    items.push(selected);
    const total = items.reduce((n, p) => n + p.sizeBytes, 0);
    const room = drive?.known ? drive.freeBytes - drive.spareBytes : Infinity;
    return {
      items,
      total,
      fits: total <= room,
      freeAfter: drive?.known ? drive.freeBytes - total : null,
      runsCode: items.filter((p) => p.runsCode),
    };
  });

  // ---- Removing ----
  let removing = $state<StorePack | null>(null);
  let removeBusy = $state(false);
  let removeError = $state('');
  let notice = $state('');

  function askRemove(p: StorePack) {
    removing = p;
    removeError = '';
  }

  async function confirmRemove() {
    if (!removing) return;
    removeBusy = true;
    removeError = '';
    try {
      const res = await fetch('/api/store/remove', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        // The panel already showed which packs need this one.
        body: JSON.stringify({ packId: removing.packId, force: true }),
      });
      const body = await res.json();
      if (!res.ok) throw new Error(body.error ?? `${res.status} ${res.statusText}`);
      const { message, ...rest } = body;
      view = rest;
      notice = message ?? `${removing.title} was removed from the library.`;
      removing = null;
    } catch (e) {
      removeError = e instanceof Error ? e.message : String(e);
    } finally {
      removeBusy = false;
    }
  }

  function onKey(e: KeyboardEvent) {
    if (e.key !== 'Escape') return;
    if (selected) selected = null;
    else if (removing && !removeBusy) removing = null;
  }
</script>

<svelte:window onkeydown={onKey} />

<header class="bg-background/80 sticky top-0 z-10 border-b backdrop-blur">
  <div class="mx-auto flex max-w-6xl items-center justify-between gap-3 px-4 py-3 sm:px-6">
    <div class="flex items-center gap-3">
      <Button variant="ghost" size="icon" href="#/" aria-label="Back to library">
        <ArrowLeftIcon />
      </Button>
      <h1 class="text-lg font-semibold tracking-tight">Manage packs</h1>
    </div>
    <Button variant="outline" onclick={checkForPacks} disabled={checking}>
      <RefreshCwIcon data-icon="inline-start" class={checking ? 'animate-spin' : ''} />
      {checking ? 'Checking…' : 'Check for new packs'}
    </Button>
  </div>
</header>

<main class="mx-auto max-w-6xl px-4 py-8 sm:px-6">
  {#if loadError}
    <Alert.Root variant="destructive">
      <CircleAlertIcon />
      <Alert.Title>Couldn't open the store</Alert.Title>
      <Alert.Description>{loadError}</Alert.Description>
    </Alert.Root>
  {:else if !view}
    <p class="text-muted-foreground text-sm">Loading…</p>
  {:else}
    <div class="mb-6 grid gap-4 sm:grid-cols-[1fr_auto] sm:items-end">
      <div class="text-muted-foreground text-sm">
        {#if view.hasCatalog}
          <p>
            {view.packs.length} packs available{#if installedCount}, {installedCount} already in this library{/if}{#if updateCount},
              <span class="text-foreground font-medium">{updateCount} with updates</span>{/if}.
          </p>
          <p class="text-xs">
            Pack list from {friendlyDate(view.updated)}{#if view.checkedAt}, last checked {friendlyDate(view.checkedAt)}{/if}.
            Checking needs an internet connection; the library never checks on its own.
          </p>
        {/if}
      </div>
      {#if drive?.known}
        <div class="min-w-64 space-y-1.5">
          <div class="flex items-center justify-between gap-3 text-sm">
            <span class="flex items-center gap-1.5 font-medium"><HardDriveIcon class="size-4" /> Drive space</span>
            <span class="text-muted-foreground tabular-nums">{formatBytes(drive.freeBytes)} free of {formatBytes(drive.totalBytes)}</span>
          </div>
          <div class="bg-muted h-2 overflow-hidden rounded-full" role="img" aria-label="{Math.round(usedPct)}% of the drive is used">
            <div class="bg-primary h-full" style:width="{usedPct}%"></div>
          </div>
        </div>
      {/if}
    </div>

    {#if checkError}
      <Alert.Root variant="destructive" class="mb-6">
        <CircleAlertIcon />
        <Alert.Title>Couldn't check for new packs</Alert.Title>
        <Alert.Description>
          <p>{checkError}</p>
          {#if view.hasCatalog}<p class="mt-1">The packs below are from the last successful check.</p>{/if}
        </Alert.Description>
      </Alert.Root>
    {/if}

    {#if notice}
      <Alert.Root class="mb-6">
        <CircleCheckIcon />
        <Alert.Title class="flex items-center justify-between gap-2">
          {notice}
          <Button variant="ghost" size="icon" class="-my-2 size-7" onclick={() => (notice = '')} aria-label="Dismiss"><XIcon /></Button>
        </Alert.Title>
      </Alert.Root>
    {/if}

    {#if view.problem}
      <Alert.Root variant="destructive" class="mb-6">
        <TriangleAlertIcon />
        <Alert.Title>The saved pack list can't be used</Alert.Title>
        <Alert.Description>{view.problem}</Alert.Description>
      </Alert.Root>
    {/if}

    {#if !view.hasCatalog}
      <Card.Root class="mx-auto max-w-xl text-center">
        <Card.Header class="items-center">
          <div class="bg-muted mx-auto mb-2 flex size-12 items-center justify-center rounded-full">
            <PackagePlusIcon class="size-6" />
          </div>
          <Card.Title>See what you can add</Card.Title>
          <Card.Description>
            Press <strong>Check for new packs</strong> to download the list of encyclopedias, books, maps and offline AI you can
            add to this library. It needs an internet connection; after that the list is saved on the drive and works offline.
          </Card.Description>
        </Card.Header>
        <Card.Footer class="justify-center">
          <Button onclick={checkForPacks} disabled={checking}>
            <RefreshCwIcon data-icon="inline-start" class={checking ? 'animate-spin' : ''} />
            {checking ? 'Checking…' : 'Check for new packs'}
          </Button>
        </Card.Footer>
      </Card.Root>
    {:else}
      <div class="mb-5 flex flex-wrap items-center gap-1.5" role="group" aria-label="Filter by category">
        <button
          type="button"
          class={badgeVariants({ variant: activeCategory === null ? 'default' : 'outline' })}
          aria-pressed={activeCategory === null}
          onclick={() => (activeCategory = null)}
        >
          All <span class="opacity-60">{view.packs.length}</span>
        </button>
        {#each categoryCounts as [cat, count] (cat)}
          {@const c = categoryOf(cat)}
          <button
            type="button"
            class={badgeVariants({ variant: activeCategory === cat ? 'default' : 'outline' })}
            aria-pressed={activeCategory === cat}
            onclick={() => (activeCategory = activeCategory === cat ? null : cat)}
          >
            <c.icon data-icon="inline-start" />
            {c.label} <span class="opacity-60">{count}</span>
          </button>
        {/each}
      </div>

      {#if jobs.length}
        <Card.Root class="mb-6">
          <Card.Header>
            <Card.Title class="text-base">Downloads</Card.Title>
            <Card.Description>
              One pack downloads at a time, straight onto the drive. You can keep using the library meanwhile. If you close the
              program or unplug the drive, the download picks up where it left off next time.
            </Card.Description>
          </Card.Header>
          <Card.Content class="divide-y">
            {#each jobs as job (job.packId)}
              <div class="flex flex-col gap-2 py-3 first:pt-0 last:pb-0" role="status" aria-live="polite">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="min-w-0">
                    <p class="font-medium">{job.title}</p>
                    <p class="text-muted-foreground text-xs">
                      {jobLabels[job.state] ?? job.state}{#if job.detail && job.state !== 'done'}: {job.detail}{/if}
                    </p>
                  </div>
                  <div class="flex shrink-0 gap-1.5">
                    {#if job.state === 'downloading' || job.state === 'checking' || job.state === 'queued'}
                      <Button size="sm" variant="outline" onclick={() => jobAction(job, 'pause')}><PauseIcon data-icon="inline-start" /> Pause</Button>
                    {:else if job.state === 'paused'}
                      <Button size="sm" variant="outline" onclick={() => jobAction(job, 'resume')}><PlayIcon data-icon="inline-start" /> Resume</Button>
                    {:else if job.state === 'failed'}
                      <Button size="sm" variant="outline" onclick={() => jobAction(job, 'resume')}><RotateCcwIcon data-icon="inline-start" /> Retry</Button>
                    {/if}
                    {#if job.state === 'done'}
                      <Button size="sm" variant="ghost" onclick={() => jobAction(job, 'cancel')}>Dismiss</Button>
                    {:else if job.state !== 'installing'}
                      <Button size="sm" variant="ghost" onclick={() => jobAction(job, 'cancel')}>Cancel</Button>
                    {/if}
                  </div>
                </div>
                {#if job.state !== 'done'}
                  <div class="bg-muted h-2 overflow-hidden rounded-full">
                    <div
                      class="h-full transition-[width] duration-500 {job.state === 'failed' ? 'bg-destructive' : 'bg-primary'}"
                      style:width="{job.total ? Math.min(100, (job.done / job.total) * 100) : 0}%"
                    ></div>
                  </div>
                  <p class="text-muted-foreground flex flex-wrap justify-between gap-2 text-xs tabular-nums">
                    <span>{formatBytes(job.done)} of {formatBytes(job.total)}</span>
                    <span>
                      {#if job.state === 'downloading' && job.speed > 0}{formatBytes(job.speed)}/s · {eta(job)}{/if}
                    </span>
                  </p>
                {/if}
                {#if job.error}
                  <p class="text-destructive text-sm">{job.error}</p>
                {/if}
              </div>
            {/each}
          </Card.Content>
        </Card.Root>
      {/if}

      <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
        {#each shown as p (p.packId)}
          {@const c = categoryOf(p.category)}
          <Card.Root class="h-full">
            <Card.Header>
              <div class="text-muted-foreground mb-1 flex items-center gap-2 text-xs font-medium uppercase tracking-wide">
                <c.icon class="size-3.5" />
                {c.label}
              </div>
              <Card.Title class="text-base">{p.title}</Card.Title>
              {#if p.description}<Card.Description class="line-clamp-3">{p.description}</Card.Description>{/if}
              <Card.Action>
                {#if p.state === 'installed'}
                  <Badge variant="secondary"><CircleCheckIcon data-icon="inline-start" /> In library</Badge>
                {:else if p.state === 'update'}
                  <Badge><CircleArrowUpIcon data-icon="inline-start" /> Update</Badge>
                {:else if p.state === 'damaged'}
                  <Badge variant="destructive"><TriangleAlertIcon data-icon="inline-start" /> Needs repair</Badge>
                {/if}
              </Card.Action>
            </Card.Header>

            <Card.Content class="flex flex-col gap-3">
              <dl class="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-3">
                <div>
                  <dt class="text-muted-foreground text-xs">Download</dt>
                  <dd class="font-medium">{formatBytes(p.sizeBytes)}</dd>
                </div>
                <div>
                  <dt class="text-muted-foreground text-xs">Edition</dt>
                  <dd class="font-medium">{p.version}</dd>
                </div>
                {#if p.languages.length}
                  <div>
                    <dt class="text-muted-foreground text-xs">Language</dt>
                    <dd class="font-medium">{p.languages.join(', ')}</dd>
                  </div>
                {/if}
              </dl>
              {#if p.state === 'update' && p.installedVersion}
                <p class="text-xs">You have edition {p.installedVersion}.</p>
              {/if}
              {#if p.requires.length}
                <p class="text-muted-foreground text-xs">Needs: {p.requires.map(titleOf).join(', ')}</p>
              {/if}
              {#if p.runsCode}
                <p class="text-muted-foreground flex items-center gap-1.5 text-xs">
                  <ShieldAlertIcon class="size-3.5 shrink-0" /> Includes a program that runs on this computer
                </p>
              {/if}
            </Card.Content>

            <Card.Footer class="mt-auto flex items-end justify-between gap-4">
              <p class="text-muted-foreground text-xs">
                {p.source.name || 'Unknown source'}{#if p.source.license}&nbsp;· {p.source.license}{/if}
              </p>
              {#if p.state === 'installed'}
                <Button size="sm" variant="ghost" class="text-muted-foreground shrink-0" onclick={() => askRemove(p)}>
                  <Trash2Icon data-icon="inline-start" /> Remove
                </Button>
              {:else if jobFor(p.packId) && jobFor(p.packId)?.state !== 'done' && jobFor(p.packId)?.state !== 'failed'}
                {@const job = jobFor(p.packId)!}
                <span class="text-muted-foreground shrink-0 text-xs tabular-nums">
                  {job.state === 'downloading' && job.total ? `Downloading ${Math.floor((job.done / job.total) * 100)}%` : jobLabels[job.state]}
                </span>
              {:else}
                <div class="flex shrink-0 gap-1">
                  {#if p.state === 'update' || p.state === 'damaged'}
                    <Button size="icon-sm" variant="ghost" class="text-muted-foreground" onclick={() => askRemove(p)} aria-label="Remove {p.title}" title="Remove">
                      <Trash2Icon />
                    </Button>
                  {/if}
                  <Button size="sm" onclick={() => ((selected = p), (installError = ''))}>
                    <DownloadIcon data-icon="inline-start" />
                    {p.state === 'update' ? 'Update' : p.state === 'damaged' ? 'Repair' : 'Install'}
                  </Button>
                </div>
              {/if}
            </Card.Footer>
          </Card.Root>
        {/each}
      </div>
    {/if}
  {/if}
</main>

{#if selected && plan}
  <!-- Confirm panel: shows exactly what will be downloaded before anything starts. -->
  <div class="fixed inset-0 z-20 flex items-end justify-center bg-black/50 p-4 sm:items-center" role="presentation" onclick={(e) => e.target === e.currentTarget && (selected = null)}>
    <div class="bg-background w-full max-w-lg rounded-xl border p-6 shadow-lg" role="dialog" aria-modal="true" aria-labelledby="install-title">
      <div class="mb-4 flex items-start justify-between gap-4">
        <div>
          <h2 id="install-title" class="text-lg font-semibold leading-tight">
            {selected.state === 'update' ? 'Update' : selected.state === 'damaged' ? 'Repair' : 'Install'} {selected.title}
          </h2>
          <p class="text-muted-foreground mt-1 text-sm">
            Downloads straight onto the drive. If the connection or the drive drops, it picks up where it left off.
          </p>
        </div>
        <Button variant="ghost" size="icon" onclick={() => (selected = null)} aria-label="Close"><XIcon /></Button>
      </div>

      <ul class="divide-y rounded-lg border text-sm">
        {#each plan.items as item (item.packId)}
          <li class="flex items-center justify-between gap-3 px-3 py-2">
            <span>
              {item.title}
              {#if item !== selected}<span class="text-muted-foreground text-xs"> (needed)</span>{/if}
            </span>
            <span class="text-muted-foreground shrink-0 tabular-nums">{formatBytes(item.sizeBytes)}</span>
          </li>
        {/each}
        {#if plan.items.length > 1}
          <li class="flex items-center justify-between gap-3 px-3 py-2 font-medium">
            <span>Total</span><span class="tabular-nums">{formatBytes(plan.total)}</span>
          </li>
        {/if}
      </ul>

      {#if drive?.known}
        {#if plan.fits}
          <p class="text-muted-foreground mt-3 text-sm">
            {formatBytes(plan.freeAfter ?? 0)} will be left on the drive afterwards.
          </p>
        {:else}
          <Alert.Root variant="destructive" class="mt-3">
            <HardDriveIcon />
            <Alert.Title>Not enough space on the drive</Alert.Title>
            <Alert.Description>
              This needs {formatBytes(plan.total)} plus {formatBytes(drive.spareBytes)} spare, and the drive has
              {formatBytes(drive.freeBytes)} free. Remove some packs or use a bigger drive.
            </Alert.Description>
          </Alert.Root>
        {/if}
      {/if}

      {#if plan.runsCode.length}
        <Alert.Root class="mt-3">
          <ShieldAlertIcon />
          <Alert.Title>Includes a program</Alert.Title>
          <Alert.Description>
            {plan.runsCode.map((p) => p.title).join(', ')} runs on this computer to power Chat. It's an official pack, and
            every file is checked against the signed pack list before it's used.
          </Alert.Description>
        </Alert.Root>
      {/if}

      <p class="text-muted-foreground mt-4 text-xs">
        From {selected.source.name || 'the original publisher'}{#if selected.source.license}, {selected.source.license}{/if}.
        Every file is checked before it's added to the library.
      </p>

      {#if installError}
        <Alert.Root variant="destructive" class="mt-3">
          <CircleAlertIcon />
          <Alert.Title>Couldn't start the download</Alert.Title>
          <Alert.Description>{installError}</Alert.Description>
        </Alert.Root>
      {/if}

      <div class="mt-5 flex flex-col-reverse gap-2 sm:flex-row sm:items-center sm:justify-end">
        <Button variant="outline" onclick={() => (selected = null)}>Cancel</Button>
        <Button onclick={startInstall} disabled={installing || !plan.fits}>
          <DownloadIcon data-icon="inline-start" /> {installing ? 'Starting…' : `Download ${formatBytes(plan.total)}`}
        </Button>
      </div>
    </div>
  </div>
{/if}

{#if removing}
  <div class="fixed inset-0 z-20 flex items-end justify-center bg-black/50 p-4 sm:items-center" role="presentation" onclick={(e) => e.target === e.currentTarget && !removeBusy && (removing = null)}>
    <div class="bg-background w-full max-w-md rounded-xl border p-6 shadow-lg" role="alertdialog" aria-modal="true" aria-labelledby="remove-title">
      <h2 id="remove-title" class="text-lg font-semibold leading-tight">Remove {removing.title}?</h2>
      <p class="text-muted-foreground mt-2 text-sm">
        Its files are deleted from the drive{#if removing.installedBytes}, freeing {formatBytes(removing.installedBytes)}{/if}.
        You can download it again from here later.
      </p>

      {#if removing.neededBy.length}
        <Alert.Root variant="destructive" class="mt-4">
          <TriangleAlertIcon />
          <Alert.Title>Other packs need this one</Alert.Title>
          <Alert.Description>
            {removing.neededBy.join(', ')} won't work without it{#if removing.format === 'llm-runtime'}: Chat stops working until it's installed again{/if}.
          </Alert.Description>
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
        <Button variant="outline" onclick={() => (removing = null)} disabled={removeBusy}>Keep it</Button>
        <Button variant="destructive" onclick={confirmRemove} disabled={removeBusy}>
          <Trash2Icon data-icon="inline-start" /> {removeBusy ? 'Removing…' : 'Remove'}
        </Button>
      </div>
    </div>
  </div>
{/if}
