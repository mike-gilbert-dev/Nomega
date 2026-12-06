<script lang="ts">
  // "New pack": make a pack from your own PDFs or a ZIM file. The files are
  // uploaded to the launcher, which copies them onto the drive and adds the
  // pack to the library (server/pack_create.go).
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import { Input } from '$lib/components/ui/input/index.js';
  import { normalizeTag, tagStore } from '$lib/tags.svelte.js';
  import { cn } from '$lib/utils.js';

  import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
  import ArrowUpIcon from '@lucide/svelte/icons/arrow-up';
  import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';
  import FileTextIcon from '@lucide/svelte/icons/file-text';
  import BookOpenIcon from '@lucide/svelte/icons/book-open';
  import PackagePlusIcon from '@lucide/svelte/icons/package-plus';
  import UploadIcon from '@lucide/svelte/icons/upload';
  import XIcon from '@lucide/svelte/icons/x';

  let { onCreated }: { onCreated?: (packId: string, title: string) => void } = $props();

  const CATEGORIES = ['manuals', 'books', 'encyclopedia', 'medical', 'reference', 'education', 'other'];

  let files = $state<File[]>([]);
  let title = $state('');
  let titleTouched = $state(false);
  let description = $state('');
  let category = $state('');
  let language = $state('en');
  let tagsText = $state('');
  let showSource = $state(false);
  let sourceName = $state('');
  let sourceUrl = $state('');
  let sourceLicense = $state('');

  let dragging = $state(false);
  let picker = $state<HTMLInputElement | null>(null);

  let xhr: XMLHttpRequest | null = null;
  let uploading = $state(false);
  let sent = $state(0);
  let error = $state('');

  const ext = (f: File) => f.name.slice(f.name.lastIndexOf('.')).toLowerCase();
  const total = $derived(files.reduce((n, f) => n + f.size, 0));
  const isZim = $derived(files.length === 1 && ext(files[0]) === '.zim');

  // Mirrors the server's rules, so problems show before uploading.
  const fileProblem = $derived.by(() => {
    if (!files.length) return '';
    const bad = files.find((f) => ext(f) !== '.pdf' && ext(f) !== '.zim');
    if (bad) return `${bad.name} isn't a PDF or ZIM file. Packs can hold PDFs or one ZIM file for now.`;
    const empty = files.find((f) => f.size === 0);
    if (empty) return `${empty.name} is empty.`;
    if (files.some((f) => ext(f) === '.zim') && files.length > 1) {
      return 'A ZIM pack holds just one .zim file. Make a separate pack for each.';
    }
    if (files.length > 200) return 'A pack can have at most 200 files.';
    return '';
  });
  const canCreate = $derived(files.length > 0 && !fileProblem && title.trim() !== '' && !uploading);

  function addFiles(list: FileList | File[] | null | undefined) {
    if (!list) return;
    const seen = new Set(files.map((f) => `${f.name}:${f.size}:${f.lastModified}`));
    const added = [...list].filter((f) => !seen.has(`${f.name}:${f.size}:${f.lastModified}`));
    files = [...files, ...added];
    // Suggest a title from the first file until the user types one.
    if (!titleTouched && files.length) {
      title = files[0].name.replace(/\.[^.]+$/, '').replace(/[_]+/g, ' ').trim();
    }
    error = '';
  }

  function removeFile(i: number) {
    files = files.filter((_, j) => j !== i);
    if (!titleTouched) title = files.length ? files[0].name.replace(/\.[^.]+$/, '').replace(/[_]+/g, ' ').trim() : '';
  }

  function makeFirst(i: number) {
    files = [files[i], ...files.filter((_, j) => j !== i)];
  }

  function onDrop(e: DragEvent) {
    e.preventDefault();
    dragging = false;
    if (!uploading) addFiles(e.dataTransfer?.files);
  }

  async function create() {
    if (!canCreate) return;
    error = '';
    uploading = true;
    sent = 0;
    const meta = {
      title: title.trim(),
      description: description.trim(),
      category: category.trim().toLowerCase(),
      language: language.trim(),
      source: { name: sourceName.trim(), url: sourceUrl.trim(), license: sourceLicense.trim(), attribution: '' },
      files: files.map((f) => ({ name: f.name, size: f.size })),
    };
    const form = new FormData();
    form.append('meta', JSON.stringify(meta)); // must come first
    for (const f of files) form.append('file', f, f.name);

    // XMLHttpRequest, not fetch: it reports upload progress.
    const req = new XMLHttpRequest();
    xhr = req;
    req.open('POST', '/api/packs/create');
    req.responseType = 'json';
    req.upload.onprogress = (e) => (sent = e.loaded);
    const result = await new Promise<{ ok: boolean; body: { packId?: string; title?: string; error?: string } | null; aborted?: boolean }>((resolve) => {
      req.onload = () => resolve({ ok: req.status === 200, body: req.response });
      req.onerror = () => resolve({ ok: false, body: { error: "The upload failed. Is Nomega still running?" } });
      req.onabort = () => resolve({ ok: false, body: null, aborted: true });
      req.send(form);
    });
    xhr = null;
    uploading = false;
    if (result.aborted) return;
    if (!result.ok || !result.body?.packId) {
      error = result.body?.error ?? `The pack couldn't be made (error ${req.status}).`;
      return;
    }
    const tags = [...new Set(tagsText.split(',').map(normalizeTag).filter(Boolean))];
    if (tags.length) await tagStore.setPackTags(result.body.packId, tags);
    onCreated?.(result.body.packId, result.body.title ?? meta.title);
  }

  function cancel() {
    xhr?.abort();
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

  const textareaClass =
    'dark:bg-input/30 border-input focus-visible:border-ring focus-visible:ring-ring/50 placeholder:text-muted-foreground w-full min-w-0 rounded-md border bg-transparent px-2.5 py-2 text-base shadow-xs outline-none focus-visible:ring-3 md:text-sm';
</script>

<svelte:window onbeforeunload={(e) => uploading && e.preventDefault()} />

<header class="bg-background/80 sticky top-0 z-10 border-b backdrop-blur">
  <div class="mx-auto flex max-w-3xl items-center gap-3 px-4 py-3 sm:px-6">
    <Button variant="ghost" size="icon" href="#/" aria-label="Back to library" disabled={uploading}>
      <ArrowLeftIcon />
    </Button>
    <h1 class="text-lg font-semibold tracking-tight">New pack</h1>
  </div>
</header>

<main class="mx-auto max-w-3xl space-y-6 px-4 py-8 sm:px-6">
  <p class="text-muted-foreground text-sm">
    Turn your own files into a pack. They're copied onto the drive, so the pack goes wherever the drive goes. Use
    PDFs (manuals, books, documents) or one ZIM file (a Kiwix archive, like a Wikipedia download).
  </p>

  <Card.Root>
    <Card.Header>
      <Card.Title>Files</Card.Title>
      <Card.Description>
        {#if isZim}The ZIM file opens in the reader, with search.{:else}The first PDF opens when you press Open; the others are listed on the pack's card.{/if}
      </Card.Description>
    </Card.Header>
    <Card.Content class="space-y-3">
      <button
        type="button"
        class={cn(
          'flex w-full flex-col items-center justify-center gap-2 rounded-lg border-2 border-dashed px-4 py-8 text-sm transition-colors',
          dragging ? 'border-primary bg-primary/5' : 'border-border hover:bg-muted/50',
        )}
        disabled={uploading}
        onclick={() => picker?.click()}
        ondragover={(e) => {
          e.preventDefault();
          dragging = true;
        }}
        ondragleave={() => (dragging = false)}
        ondrop={onDrop}
      >
        <UploadIcon class="text-muted-foreground size-6" />
        <span class="font-medium">Drop files here, or click to choose</span>
        <span class="text-muted-foreground text-xs">PDF or ZIM</span>
      </button>
      <input
        bind:this={picker}
        type="file"
        multiple
        accept=".pdf,.zim,application/pdf"
        class="hidden"
        onchange={(e) => {
          addFiles(e.currentTarget.files);
          e.currentTarget.value = '';
        }}
      />

      {#if files.length}
        <ul class="divide-y rounded-lg border">
          {#each files as f, i (f.name + f.size + f.lastModified)}
            <li class="flex items-center gap-3 px-3 py-2 text-sm">
              {#if ext(f) === '.zim'}<BookOpenIcon class="text-muted-foreground size-4 shrink-0" />{:else}<FileTextIcon class="text-muted-foreground size-4 shrink-0" />{/if}
              <span class="min-w-0 flex-1 truncate" title={f.name}>{f.name}</span>
              {#if i === 0 && files.length > 1}
                <span class="text-muted-foreground shrink-0 text-xs">Opens first</span>
              {:else if i > 0}
                <Button size="icon-sm" variant="ghost" class="text-muted-foreground" onclick={() => makeFirst(i)} disabled={uploading} aria-label="Open {f.name} first" title="Open this one first">
                  <ArrowUpIcon />
                </Button>
              {/if}
              <span class="text-muted-foreground shrink-0 text-xs tabular-nums">{formatBytes(f.size)}</span>
              <Button size="icon-sm" variant="ghost" class="text-muted-foreground" onclick={() => removeFile(i)} disabled={uploading} aria-label="Remove {f.name}" title="Remove">
                <XIcon />
              </Button>
            </li>
          {/each}
        </ul>
        <p class="text-muted-foreground text-xs">{files.length} file{files.length === 1 ? '' : 's'}, {formatBytes(total)}</p>
      {/if}

      {#if fileProblem}
        <Alert.Root variant="destructive">
          <CircleAlertIcon />
          <Alert.Description>{fileProblem}</Alert.Description>
        </Alert.Root>
      {/if}
    </Card.Content>
  </Card.Root>

  <Card.Root>
    <Card.Header>
      <Card.Title>About the pack</Card.Title>
      <Card.Description>Shown on the pack's card and used when you search the library.</Card.Description>
    </Card.Header>
    <Card.Content class="space-y-4">
      <label class="block space-y-1.5">
        <span class="text-sm font-medium">Title</span>
        <Input bind:value={title} oninput={() => (titleTouched = true)} maxlength={200} placeholder="e.g. Garden manuals" disabled={uploading} />
      </label>
      <label class="block space-y-1.5">
        <span class="text-sm font-medium">Description <span class="text-muted-foreground font-normal">(optional)</span></span>
        <textarea bind:value={description} rows="3" maxlength={2000} class={textareaClass} placeholder="What's in it?" disabled={uploading}></textarea>
      </label>
      <div class="grid gap-4 sm:grid-cols-2">
        <label class="block space-y-1.5">
          <span class="text-sm font-medium">Category <span class="text-muted-foreground font-normal">(optional)</span></span>
          <Input bind:value={category} list="new-pack-categories" maxlength={40} placeholder="e.g. manuals" disabled={uploading} />
          <datalist id="new-pack-categories">
            {#each CATEGORIES as c (c)}<option value={c}></option>{/each}
          </datalist>
        </label>
        <label class="block space-y-1.5">
          <span class="text-sm font-medium">Language</span>
          <Input bind:value={language} maxlength={12} placeholder="en" disabled={uploading} />
        </label>
      </div>
      <label class="block space-y-1.5">
        <span class="text-sm font-medium">Tags <span class="text-muted-foreground font-normal">(optional, separated by commas)</span></span>
        <Input bind:value={tagsText} list="new-pack-tags" placeholder="e.g. gardening, food" disabled={uploading} />
        <datalist id="new-pack-tags">
          {#each tagStore.all as t (t.tag)}<option value={t.tag}></option>{/each}
        </datalist>
      </label>

      {#if showSource}
        <div class="grid gap-4 border-t pt-4 sm:grid-cols-2">
          <label class="block space-y-1.5">
            <span class="text-sm font-medium">Where it's from</span>
            <Input bind:value={sourceName} maxlength={500} placeholder="e.g. County extension office" disabled={uploading} />
          </label>
          <label class="block space-y-1.5">
            <span class="text-sm font-medium">License</span>
            <Input bind:value={sourceLicense} maxlength={500} placeholder="e.g. Public domain, CC BY 4.0" disabled={uploading} />
          </label>
          <label class="block space-y-1.5 sm:col-span-2">
            <span class="text-sm font-medium">Link</span>
            <Input bind:value={sourceUrl} maxlength={500} placeholder="https://" disabled={uploading} />
          </label>
        </div>
      {:else}
        <Button variant="link" class="h-auto px-0" onclick={() => (showSource = true)}>Add where it's from and its license</Button>
      {/if}
    </Card.Content>
  </Card.Root>

  {#if error}
    <Alert.Root variant="destructive">
      <CircleAlertIcon />
      <Alert.Title>The pack wasn't made</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {/if}

  {#if uploading}
    <div class="space-y-2" role="status">
      <div class="bg-muted h-2 overflow-hidden rounded-full">
        <div class="bg-primary h-full transition-[width] duration-300" style:width="{total ? Math.min(100, (sent / total) * 100) : 0}%"></div>
      </div>
      <p class="text-muted-foreground text-xs">
        {#if sent >= total}Finishing up: checking the pack and adding it to the library…{:else}Copying to the drive: {formatBytes(sent)} of {formatBytes(total)}{/if}
      </p>
    </div>
  {/if}

  <div class="flex justify-end gap-2">
    {#if uploading}
      <!-- Once every byte is sent the pack is being added; it can't be stopped then. -->
      <Button variant="outline" onclick={cancel} disabled={sent >= total}>Cancel</Button>
    {:else}
      <Button variant="outline" href="#/">Back</Button>
    {/if}
    <Button onclick={create} disabled={!canCreate}>
      <PackagePlusIcon data-icon="inline-start" />
      {uploading ? 'Making the pack…' : 'Make pack'}
    </Button>
  </div>
</main>
