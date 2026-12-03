<script lang="ts">
  import { onMount, tick } from 'svelte';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import { cn } from '$lib/utils.js';
  import type { LLMMode, LLMStatus } from '$lib/types.js';
  import { renderMarkdown } from './markdown.js';

  import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
  import BotIcon from '@lucide/svelte/icons/bot';
  import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';
  import HistoryIcon from '@lucide/svelte/icons/history';
  import LoaderIcon from '@lucide/svelte/icons/loader-circle';
  import PowerIcon from '@lucide/svelte/icons/power';
  import RotateCcwIcon from '@lucide/svelte/icons/rotate-ccw';
  import SendIcon from '@lucide/svelte/icons/send';
  import SquareIcon from '@lucide/svelte/icons/square';
  import SquarePenIcon from '@lucide/svelte/icons/square-pen';
  import Trash2Icon from '@lucide/svelte/icons/trash-2';

  interface ChatMessage {
    role: 'user' | 'assistant';
    content: string;
    reasoning?: string;
    error?: string;
    stopped?: boolean;
  }

  // Mirrors server/chats.go.
  interface ChatSummary {
    id: string;
    title: string;
    updatedAt: string;
    messageCount: number;
  }

  const SYSTEM_PROMPT =
    'You are the assistant in an offline library that people use without internet access, ' +
    'sometimes in emergencies. Give clear, practical answers. Be honest when you are unsure. ' +
    'For medical, legal or safety-critical questions, give the safest advice and say when ' +
    'someone should get professional help if they can.';

  const modeText: Record<LLMMode, string> = {
    gpu: 'running on the graphics card',
    split: 'running on the graphics card and processor',
    cpu: 'running on the processor',
  };

  // ---- Model state ----

  let status = $state<LLMStatus | null>(null);
  let loadError = $state('');
  let startError = $state('');
  let startedAt = $state(0);
  let now = $state(Date.now());

  const runner = $derived(status?.runner.state ?? 'stopped');
  const model = $derived(status?.models.find((m) => m.packId === status?.runner.packId) ?? status?.choice ?? null);
  const ready = $derived(runner === 'ready');
  const canChat = $derived(!!status && (!!status.choice || ready));

  async function loadStatus() {
    try {
      const res = await fetch('/api/llm/status');
      if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
      status = await res.json();
      loadError = '';
    } catch (e) {
      loadError = e instanceof Error ? e.message : String(e);
    }
  }

  async function start() {
    startError = '';
    startedAt = Date.now();
    try {
      const res = await fetch('/api/llm/start', { method: 'POST' });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        startError = body.error ?? `${res.status} ${res.statusText}`;
      }
    } catch (e) {
      startError = e instanceof Error ? e.message : String(e);
    }
    await loadStatus();
  }

  async function stopModel() {
    controller?.abort();
    await fetch('/api/llm/stop', { method: 'POST' }).catch(() => {});
    await loadStatus();
  }

  onMount(() => {
    loadChats();
    // Opening Chat starts the model, unless it is already running.
    loadStatus().then(() => {
      if (status?.choice && (runner === 'stopped' || runner === 'failed') && !status.runner.problem) start();
      else if (runner === 'starting') startedAt = Date.now();
    });
    // Check often while the model loads, and now and then afterwards in case
    // it stops (for example when the computer runs out of memory).
    let ticks = 0;
    const id = setInterval(() => {
      now = Date.now();
      if (runner === 'starting' || ++ticks % 5 === 0) loadStatus();
    }, 1000);
    return () => clearInterval(id);
  });

  // ---- Saved chats (on the drive) ----

  let chats = $state<ChatSummary[]>([]);
  let chatsError = $state('');
  let saveError = $state('');
  let showList = $state(false); // small screens: the list replaces the conversation
  let confirmDelete = $state<string | null>(null);

  async function failureText(res: Response, fallback: string) {
    const text = (await res.text().catch(() => '')).trim();
    return text && !text.startsWith('{') && text.length < 200 ? text : fallback;
  }

  async function loadChats() {
    try {
      const res = await fetch('/api/chats');
      if (!res.ok) throw new Error(await failureText(res, 'Saved chats can’t be read right now.'));
      chats = await res.json();
      chatsError = '';
    } catch (e) {
      chatsError = e instanceof Error ? e.message : String(e);
    }
  }

  const newId = () => crypto.randomUUID().replaceAll('-', '');
  const titleOf = (msgs: ChatMessage[]) =>
    Array.from((msgs.find((m) => m.role === 'user')?.content ?? 'Chat').replace(/\s+/g, ' ').trim())
      .slice(0, 80)
      .join('');

  // A conversation's identity, captured when an answer starts, so switching
  // chats mid-answer still saves the answer to the chat it belongs to.
  interface ChatMeta {
    id: string;
    createdAt: string;
  }

  async function saveChat(meta: ChatMeta, msgs: ChatMessage[]) {
    if (!msgs.length) return;
    const updatedAt = new Date().toISOString();
    const title = titleOf(msgs);
    try {
      const res = await fetch(`/api/chats/${meta.id}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          schemaVersion: 1,
          id: meta.id,
          title,
          createdAt: meta.createdAt,
          updatedAt,
          model: status?.runner.packId,
          messages: msgs,
        }),
      });
      if (!res.ok) throw new Error(await failureText(res, 'This chat couldn’t be saved to the drive.'));
      saveError = '';
      chats = [{ id: meta.id, title, updatedAt, messageCount: msgs.length }, ...chats.filter((c) => c.id !== meta.id)];
    } catch (e) {
      saveError = e instanceof Error ? e.message : String(e);
    }
  }

  async function openChat(id: string) {
    showList = false;
    confirmDelete = null;
    if (id === current?.id) return;
    controller?.abort();
    try {
      const res = await fetch(`/api/chats/${id}`);
      if (!res.ok) {
        if (res.status === 404) chats = chats.filter((c) => c.id !== id);
        throw new Error(await failureText(res, 'That chat can’t be opened right now.'));
      }
      const c = await res.json();
      current = { id: c.id, createdAt: c.createdAt ?? c.updatedAt ?? new Date().toISOString() };
      messages = Array.isArray(c.messages) ? c.messages : [];
      chatsError = '';
      saveError = '';
      stickToBottom = true;
    } catch (e) {
      chatsError = e instanceof Error ? e.message : String(e);
    }
  }

  async function deleteChat(id: string) {
    confirmDelete = null;
    try {
      const res = await fetch(`/api/chats/${id}`, { method: 'DELETE' });
      if (!res.ok) throw new Error(await failureText(res, 'That chat couldn’t be deleted.'));
      chats = chats.filter((c) => c.id !== id);
      if (id === current?.id) newChat();
      chatsError = '';
    } catch (e) {
      chatsError = e instanceof Error ? e.message : String(e);
    }
  }

  function newChat() {
    controller?.abort();
    current = null;
    messages = [];
    saveError = '';
    showList = false;
    stickToBottom = true;
    tick().then(() => inputEl?.focus());
  }

  function dateText(iso: string) {
    const d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    const today = new Date();
    if (d.toDateString() === today.toDateString()) return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
    return d.toLocaleDateString([], { month: 'short', day: 'numeric', year: d.getFullYear() === today.getFullYear() ? undefined : 'numeric' });
  }

  // ---- The open conversation ----
  // Also kept for the browser tab, so a reload shows it at once (and keeps
  // it even if saving to the drive failed).

  const session = (() => {
    try {
      const v = JSON.parse(sessionStorage.getItem('olib-chat') ?? '{}');
      return {
        current: v?.current?.id ? (v.current as ChatMeta) : null,
        messages: Array.isArray(v?.messages) ? (v.messages as ChatMessage[]) : [],
      };
    } catch {
      return { current: null, messages: [] };
    }
  })();
  let current = $state<ChatMeta | null>(session.current);
  let messages = $state<ChatMessage[]>(session.messages);
  let draft = $state('');
  let busy = $state(false);
  let controller: AbortController | null = null;
  let threadEl = $state<HTMLElement | null>(null);
  let inputEl = $state<HTMLTextAreaElement | null>(null);

  $effect(() => {
    const snapshot = JSON.stringify({ current, messages });
    try {
      sessionStorage.setItem('olib-chat', snapshot);
    } catch {
      // storage full or blocked: the conversation just won't survive a reload
    }
  });

  // Keep the newest text in view while an answer streams in, unless the
  // reader has scrolled up to read something earlier.
  let stickToBottom = true;
  function onScroll() {
    if (!threadEl) return;
    stickToBottom = threadEl.scrollHeight - threadEl.scrollTop - threadEl.clientHeight < 80;
  }
  $effect(() => {
    void JSON.stringify(messages);
    if (stickToBottom) tick().then(() => threadEl?.scrollTo({ top: threadEl.scrollHeight }));
  });

  // The model only sees as much of the conversation as fits its context.
  // Roughly 3 characters a token, leaving room for its thinking and answer.
  const contextChars = $derived(Math.max(4000, ((model?.contextTokens || 8192) - 3072) * 3));
  const history = $derived.by(() => {
    const usable = messages.filter((m) => !m.error && m.content.trim());
    let total = 0;
    let first = usable.length;
    while (first > 0 && (total += usable[first - 1].content.length) <= contextChars) first--;
    if (first === usable.length && usable.length) first = usable.length - 1; // always send the latest
    return { sent: usable.slice(first), dropped: first };
  });

  function errorText(body: string, code: number): string {
    try {
      const j = JSON.parse(body);
      const msg = j?.error?.message ?? j?.error;
      if (typeof msg === 'string' && msg) {
        if (/context|too long|exceed/i.test(msg)) return 'That conversation is too long for the model. Start a new chat.';
        return msg;
      }
    } catch {
      // not JSON: the app's own plain-text message
    }
    return body.trim() || `The model answered with error ${code}.`;
  }

  async function send(e?: Event) {
    e?.preventDefault();
    const text = draft.trim();
    if (!text || busy || !ready) return;
    draft = '';
    stickToBottom = true;
    current ??= { id: newId(), createdAt: new Date().toISOString() };
    const meta = current;
    const convo = messages;
    convo.push({ role: 'user', content: text });
    const request = {
      messages: [{ role: 'system', content: SYSTEM_PROMPT }, ...history.sent.map(({ role, content }) => ({ role, content }))],
      stream: true,
    };
    convo.push({ role: 'assistant', content: '', reasoning: '' });
    const reply = convo[convo.length - 1];

    busy = true;
    controller = new AbortController();
    try {
      const res = await fetch('/api/llm/chat', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(request),
        signal: controller.signal,
      });
      if (!res.ok || !res.body) {
        reply.error = errorText(await res.text(), res.status);
        return;
      }
      // Server-sent events: "data: {json}" lines, ending with "data: [DONE]".
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += value;
        const lines = buffer.split('\n');
        buffer = lines.pop() ?? '';
        for (const line of lines) {
          if (!line.startsWith('data: ')) continue;
          const data = line.slice(6).trim();
          if (data === '[DONE]') continue;
          try {
            const j = JSON.parse(data);
            if (j.error) reply.error = errorText(JSON.stringify(j), 500);
            const delta = j.choices?.[0]?.delta ?? {};
            if (delta.reasoning_content) reply.reasoning += delta.reasoning_content;
            if (delta.content) reply.content += delta.content;
          } catch {
            // an incomplete or unexpected line: skip it
          }
        }
      }
      if (!reply.content.trim() && !reply.error) reply.error = 'The model finished without answering. Try asking again.';
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') reply.stopped = true;
      else reply.error = 'Chat stopped responding. Try again, or restart Chat.';
    } finally {
      busy = false;
      controller = null;
      saveChat(meta, $state.snapshot(convo) as ChatMessage[]);
      loadStatus();
      tick().then(() => inputEl?.focus());
    }
  }

  function stopAnswer() {
    controller?.abort();
  }

  function onKeydown(e: KeyboardEvent) {
    // Enter sends; Shift+Enter starts a new line.
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      send();
    }
  }

  // Grow the box with what is typed, up to a limit.
  $effect(() => {
    void draft;
    if (!inputEl) return;
    inputEl.style.height = 'auto';
    inputEl.style.height = Math.min(inputEl.scrollHeight, 160) + 'px';
  });

  const elapsed = $derived(startedAt ? Math.max(0, Math.round((now - startedAt) / 1000)) : 0);
</script>

<div class="flex h-dvh flex-col">
  <header class="bg-background/80 border-b backdrop-blur">
    <div class="mx-auto flex max-w-6xl items-center gap-3 px-4 py-3 sm:px-6">
      <Button variant="ghost" size="icon" href="#/" aria-label="Back to library">
        <ArrowLeftIcon />
      </Button>
      <div class="min-w-0 flex-1">
        <h1 class="text-lg font-semibold leading-tight tracking-tight">Chat</h1>
        <p class="text-muted-foreground truncate text-sm">
          {#if model}
            {model.title}{status?.runner.mode && ready ? ` · ${modeText[status.runner.mode]}` : ''}
          {:else}
            Local AI assistant
          {/if}
        </p>
      </div>
      {#if canChat}
        <Button variant="outline" class="md:hidden" onclick={() => (showList = !showList)} aria-pressed={showList}>
          <HistoryIcon data-icon="inline-start" /> Chats
        </Button>
      {/if}
      {#if runner === 'ready' || runner === 'starting'}
        <Button variant="outline" size="icon" onclick={stopModel} aria-label="Stop Chat" title="Stop Chat and free its memory">
          <PowerIcon />
        </Button>
      {/if}
    </div>
  </header>

  {#if loadError}
    <main class="mx-auto w-full max-w-2xl px-4 py-10">
      <Alert.Root variant="destructive">
        <CircleAlertIcon />
        <Alert.Title>Couldn't reach the library program</Alert.Title>
        <Alert.Description>{loadError}</Alert.Description>
      </Alert.Root>
    </main>
  {:else if !status}
    <main class="text-muted-foreground mx-auto w-full max-w-2xl px-4 py-10 text-sm">Checking this computer…</main>
  {:else if !canChat}
    <main class="mx-auto w-full max-w-2xl px-4 py-10">
      <Alert.Root>
        <CircleAlertIcon />
        <Alert.Title>Chat can't run on this computer yet</Alert.Title>
        <Alert.Description>
          <ul class="list-disc pl-4">{#each status.problems as problem}<li>{problem}</li>{/each}</ul>
          {#if status.models.some((m) => m.needs)}
            <p class="mt-2 font-medium">Installed models:</p>
            <ul class="list-disc pl-4">
              {#each status.models as m (m.packId)}<li>{m.title}: {m.needs ?? 'fits'}</li>{/each}
            </ul>
          {/if}
        </Alert.Description>
      </Alert.Root>
    </main>
  {:else}
    <div class="mx-auto grid min-h-0 w-full max-w-6xl flex-1 grid-cols-1 md:grid-cols-[16rem_1fr]">
      <!-- Saved chats -->
      <nav class={cn('min-h-0 flex-col gap-1 overflow-y-auto border-r p-2', showList ? 'flex' : 'hidden md:flex')} aria-label="Chats">
        <Button variant="outline" class="mb-2 w-full justify-start" onclick={newChat}>
          <SquarePenIcon data-icon="inline-start" /> New chat
        </Button>
        {#if chatsError}
          <p class="text-destructive px-2 py-1 text-xs">{chatsError}</p>
        {/if}
        {#each chats as c (c.id)}
          {#if confirmDelete === c.id}
            <div class="bg-muted flex flex-col gap-2 rounded-lg px-2 py-2">
              <p class="text-sm">Delete “<span class="font-medium">{c.title}</span>”? This can't be undone.</p>
              <div class="flex gap-2">
                <Button size="sm" variant="destructive" onclick={() => deleteChat(c.id)}>Delete</Button>
                <Button size="sm" variant="ghost" onclick={() => (confirmDelete = null)}>Cancel</Button>
              </div>
            </div>
          {:else}
            <div class={cn('group hover:bg-muted flex items-center rounded-lg', current?.id === c.id && 'bg-muted')}>
              <button
                type="button"
                class="min-w-0 flex-1 px-2 py-2 text-left"
                onclick={() => openChat(c.id)}
                aria-current={current?.id === c.id ? 'true' : undefined}
              >
                <span class="block truncate text-sm">{c.title}</span>
                <span class="text-muted-foreground block text-xs">{dateText(c.updatedAt)}</span>
              </button>
              <Button
                variant="ghost"
                size="icon"
                class={cn('mr-1 size-8 shrink-0 opacity-0 group-hover:opacity-100 focus-visible:opacity-100', current?.id === c.id && 'opacity-100')}
                onclick={() => (confirmDelete = c.id)}
                aria-label={`Delete chat “${c.title}”`}
                title="Delete chat"
              >
                <Trash2Icon />
              </Button>
            </div>
          {/if}
        {:else}
          {#if !chatsError}
            <p class="text-muted-foreground px-2 py-2 text-xs">Your chats are saved on the drive and listed here.</p>
          {/if}
        {/each}
      </nav>

      <!-- Conversation -->
      <section class={cn('min-h-0 flex-col', showList ? 'hidden md:flex' : 'flex')}>
        {#if !ready && !messages.length}
          {@render modelState()}
        {:else}
          <div bind:this={threadEl} onscroll={onScroll} class="min-h-0 flex-1 overflow-y-auto">
            <div class="mx-auto max-w-3xl space-y-5 px-4 py-6 sm:px-6">
              {#if history.dropped > 0}
                <p class="text-muted-foreground text-center text-xs">
                  The earliest messages are no longer seen by the model. Start a new chat for a fresh topic.
                </p>
              {/if}
              {#each messages as m, i (i)}
                {#if m.role === 'user'}
                  <div class="flex justify-end">
                    <div class="bg-primary text-primary-foreground max-w-[85%] rounded-2xl rounded-br-md px-3.5 py-2 text-sm wrap-break-word whitespace-pre-wrap">
                      {m.content}
                    </div>
                  </div>
                {:else}
                  <div class="flex gap-3">
                    <div class="bg-muted mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-full">
                      <BotIcon class="size-4" />
                    </div>
                    <div class="min-w-0 flex-1 space-y-2 text-sm leading-relaxed">
                      {#if m.reasoning}
                        <details class="text-muted-foreground">
                          <summary class="cursor-pointer text-xs select-none">
                            {#if busy && i === messages.length - 1 && !m.content}
                              <span class="animate-pulse">Thinking…</span>
                            {:else}
                              Show thinking
                            {/if}
                          </summary>
                          <div class="mt-1 border-l-2 pl-3 text-xs whitespace-pre-wrap">{m.reasoning}</div>
                        </details>
                      {:else if busy && i === messages.length - 1 && !m.content && !m.error}
                        <p class="text-muted-foreground animate-pulse text-xs">Thinking…</p>
                      {/if}
                      {#if m.content}
                        <div class="chat-answer space-y-2 wrap-break-word">{@html renderMarkdown(m.content)}</div>
                      {/if}
                      {#if m.stopped}
                        <p class="text-muted-foreground text-xs italic">Stopped.</p>
                      {/if}
                      {#if m.error}
                        <p class="text-destructive flex items-center gap-1.5 text-xs">
                          <CircleAlertIcon class="size-3.5 shrink-0" /> {m.error}
                        </p>
                      {/if}
                    </div>
                  </div>
                {/if}
              {:else}
                <div class="text-muted-foreground flex flex-col items-center gap-2 py-16 text-center text-sm">
                  <BotIcon class="size-8" />
                  <p class="text-foreground font-medium">Ask anything</p>
                  <p class="max-w-md">
                    Answers come from the model on this drive and work without internet. It can be wrong, so check
                    anything important against the library's books and manuals.
                  </p>
                </div>
              {/each}
            </div>
          </div>

          {#if saveError}
            <p class="text-destructive mx-auto flex w-full max-w-3xl items-center gap-1.5 px-4 pb-1 text-xs sm:px-6">
              <CircleAlertIcon class="size-3.5 shrink-0" /> {saveError}
            </p>
          {/if}

          {#if ready}
            <form class="border-t" onsubmit={send}>
              <div class="mx-auto flex max-w-3xl items-end gap-2 px-4 py-3 sm:px-6">
                <textarea
                  bind:this={inputEl}
                  bind:value={draft}
                  onkeydown={onKeydown}
                  rows="1"
                  placeholder="Message the assistant"
                  aria-label="Message"
                  class="border-input dark:bg-input/30 placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-ring/50 min-h-9 flex-1 resize-none rounded-md border bg-transparent px-3 py-2 text-sm shadow-xs outline-none focus-visible:ring-[3px]"
                ></textarea>
                {#if busy}
                  <Button type="button" size="icon" variant="outline" onclick={stopAnswer} aria-label="Stop answer" title="Stop answer">
                    <SquareIcon />
                  </Button>
                {:else}
                  <Button type="submit" size="icon" disabled={!draft.trim()} aria-label="Send">
                    <SendIcon />
                  </Button>
                {/if}
              </div>
            </form>
          {:else}
            <!-- Reading a saved chat while the model is loading or stopped. -->
            <div class="text-muted-foreground border-t">
              <div class="mx-auto flex max-w-3xl items-center gap-3 px-4 py-3 text-sm sm:px-6">
                {#if runner === 'starting'}
                  <LoaderIcon class="size-4 animate-spin" /> Loading {model?.title ?? 'the model'}…
                  {#if elapsed >= 5}<span class="tabular-nums">({elapsed} s)</span>{/if}
                {:else}
                  <span class="flex-1">{startError || status.runner.problem || 'Chat is stopped.'}</span>
                  <Button size="sm" onclick={start}><PowerIcon data-icon="inline-start" /> Start Chat</Button>
                {/if}
              </div>
            </div>
          {/if}
        {/if}
      </section>
    </div>
  {/if}
</div>

{#snippet modelState()}
  {#if runner === 'starting'}
    <div class="flex flex-1 flex-col items-center justify-center gap-4 px-4 text-center">
      <LoaderIcon class="text-muted-foreground size-8 animate-spin" />
      <div>
        <h2 class="font-semibold">Loading {model?.title ?? 'the model'}…</h2>
        <p class="text-muted-foreground mt-1 max-w-sm text-sm">
          The first start on a computer can take a couple of minutes; after that it takes seconds.
          {#if elapsed >= 5}<span class="tabular-nums">({elapsed} s)</span>{/if}
        </p>
      </div>
    </div>
  {:else}
    <div class="mx-auto w-full max-w-2xl px-4 py-10">
      {#if startError || status?.runner.problem}
        <Alert.Root variant="destructive" class="mb-6">
          <CircleAlertIcon />
          <Alert.Title>Chat couldn't start</Alert.Title>
          <Alert.Description>{startError || status?.runner.problem}</Alert.Description>
        </Alert.Root>
      {/if}
      <div class="flex flex-col items-center gap-4 rounded-xl border border-dashed px-6 py-14 text-center">
        <div class="bg-muted flex size-12 items-center justify-center rounded-full">
          <BotIcon class="size-6" />
        </div>
        <div>
          <h2 class="font-semibold">Chat is stopped</h2>
          <p class="text-muted-foreground mt-1 max-w-sm text-sm">
            Starting it loads {model?.title ?? 'the model'} into memory. You can read saved chats meanwhile.
          </p>
        </div>
        <Button onclick={start}>
          {#if startError || status?.runner.problem}<RotateCcwIcon data-icon="inline-start" /> Try again{:else}<PowerIcon data-icon="inline-start" /> Start Chat{/if}
        </Button>
      </div>
    </div>
  {/if}
{/snippet}

<style>
  /* Space between the blocks of a formatted answer. */
  .chat-answer :global(p),
  .chat-answer :global(ul),
  .chat-answer :global(ol),
  .chat-answer :global(pre) {
    margin: 0;
  }
</style>
