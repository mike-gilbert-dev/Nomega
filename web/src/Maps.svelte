<script lang="ts">
  // One map for every installed map pack. The launcher serves all tiles from
  // /api/maps/tiles/{z}/{x}/{y}, using whichever installed pack has each tile
  // (server/maps.go), so this page needs one style and one tile source.
  import { onMount, tick } from 'svelte';
  import * as maplibregl from 'maplibre-gl';
  import 'maplibre-gl/dist/maplibre-gl.css';
  // MapLibre 6 runs tile decoding in a separate worker module; have Vite
  // bundle it as a local asset so it never comes from a CDN.
  import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url';
  maplibregl.setWorkerUrl(workerUrl);
  import { layers, namedFlavor } from '@protomaps/basemaps';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Alert from '$lib/components/ui/alert/index.js';

  import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
  import ScanIcon from '@lucide/svelte/icons/scan';
  import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';
  import MapIcon from '@lucide/svelte/icons/map';

  // focus: a map pack to zoom to (from "#/pack/<id>" or "#/maps/<id>").
  let { focus = '' }: { focus?: string } = $props();

  type Bounds = [number, number, number, number]; // west, south, east, north
  interface MapPack {
    packId: string;
    title: string;
    bounds: Bounds;
    minZoom: number;
    maxZoom: number;
  }
  interface MapsInfo {
    packs: MapPack[];
    assets: string; // pack with the map's fonts and icons ("" if none)
    maxZoom: number;
  }

  let container = $state<HTMLDivElement>();
  let info = $state<MapsInfo | null>(null);
  let error = $state('');
  let renderError = $state('');
  let map = $state.raw<maplibregl.Map>();

  const packUrl = (packId: string, path = '') =>
    `${location.origin}/content/${encodeURIComponent(packId)}/` + path.split('/').map(encodeURIComponent).join('/');

  const toLngLat = (b: Bounds): maplibregl.LngLatBoundsLike => [
    [b[0], b[1]],
    [b[2], b[3]],
  ];

  // The area to show first: the focused pack, else everything installed.
  function startBounds(i: MapsInfo): Bounds {
    return i.packs.find((p) => p.packId === focus)?.bounds ?? wholeArea(i);
  }

  // All installed regions; the world overview only if there's nothing else
  // (it would zoom all the way out).
  function wholeArea(i: MapsInfo): Bounds {
    const regions = i.packs.filter((p) => p.packId !== 'maps-world');
    const list = regions.length ? regions : i.packs;
    return list.reduce<Bounds>(
      (u, p) => [Math.min(u[0], p.bounds[0]), Math.min(u[1], p.bounds[1]), Math.max(u[2], p.bounds[2]), Math.max(u[3], p.bounds[3])],
      [180, 90, -180, -90],
    );
  }

  function show(b: Bounds) {
    map?.fitBounds(toLngLat(b), { padding: 20 });
  }

  // The Protomaps basemap style, built here (the same @protomaps/basemaps
  // version the map data is made for). Fonts and icons come from a map pack;
  // without them the map is drawn without labels.
  //
  // Map packs stop at different zoom levels (the world overview at 7,
  // regional packs at 14 or 15). MapLibre enlarges a source's last level when
  // zooming further, but only per source, so the map has one source per
  // level: "base" (the world overview) underneath, then one "detail" source
  // per level of detail, more detailed on top. Each region is then enlarged
  // from its own most detailed level, and outside the regions the world map
  // shows instead of a blank.
  function buildStyle(i: MapsInfo, dark: boolean): maplibregl.StyleSpecification {
    const flavor = namedFlavor(dark ? 'dark' : 'light');
    const tileUrl = (query: string) => [`${location.origin}/api/maps/tiles/{z}/{x}/{y}${query}`];
    const attribution = '© OpenStreetMap contributors · Protomaps';
    const keep = (l: { type: string }) => i.assets || l.type !== 'symbol';
    const styleFor = (source: string) =>
      (layers(source, flavor, { lang: 'en' }) as maplibregl.LayerSpecification[]).filter(keep);

    const world = i.packs.find((p) => p.packId === 'maps-world');
    const floor = world ? world.maxZoom : -1;
    const levels = [...new Set(i.packs.filter((p) => p !== world && p.maxZoom > floor).map((p) => p.maxZoom))].sort((a, b) => a - b);

    const sources: maplibregl.StyleSpecification['sources'] = {};
    let styleLayers: maplibregl.LayerSpecification[] = [];
    if (world) {
      sources.base = { type: 'vector', tiles: tileUrl('?coarse=1'), minzoom: 0, maxzoom: world.maxZoom, attribution };
      styleLayers = styleFor('base');
      if (levels.length) {
        // World labels stop where the detail starts (they'd be doubled in
        // the regions); outside the regions there's no finer data to label.
        styleLayers = styleLayers.map((l) =>
          l.type === 'symbol' ? { ...l, maxzoom: Math.min(l.maxzoom ?? 24, world.maxZoom + 1) } : l,
        );
      }
    }
    for (const level of levels) {
      const id = `detail${level}`;
      sources[id] = {
        type: 'vector',
        tiles: tileUrl(`?maxzoom=${level}`),
        minzoom: world ? world.maxZoom + 1 : 0,
        maxzoom: level,
        attribution,
      };
      const detail = styleFor(id)
        .filter((l) => l.type !== 'background' || styleLayers.length === 0) // one background is enough
        .map((l) => ({ ...l, id: `${id}-${l.id}` }));
      styleLayers = [...styleLayers, ...detail];
    }
    return {
      version: 8,
      ...(i.assets
        ? {
            glyphs: packUrl(i.assets, 'assets/fonts') + '/{fontstack}/{range}.pbf',
            sprite: packUrl(i.assets, `assets/sprites/${dark ? 'dark' : 'light'}`),
          }
        : {}),
      sources,
      layers: styleLayers,
    };
  }

  onMount(() => {
    let disposed = false;
    const dark = window.matchMedia('(prefers-color-scheme: dark)');
    const onTheme = () => {
      if (map && info) map.setStyle(buildStyle(info, dark.matches));
    };

    (async () => {
      try {
        const res = await fetch('/api/maps');
        if (!res.ok) throw new Error(`The list of maps could not be loaded (${res.status}).`);
        const i = (await res.json()) as MapsInfo;
        if (disposed) return;
        info = i;
        if (!i.packs.length) return;
        const style = buildStyle(i, dark.matches);
        await tick(); // the map container is shown once there are packs
        if (disposed || !container) return;
        map = new maplibregl.Map({
          container,
          style,
          bounds: toLngLat(startBounds(i)),
          fitBoundsOptions: { padding: 20 },
          maxZoom: i.maxZoom + 3, // over-zoom past the most detailed data
          attributionControl: { compact: false },
        });
        map.addControl(new maplibregl.NavigationControl(), 'top-right');
        map.addControl(new maplibregl.ScaleControl({ unit: 'metric' }), 'bottom-left');
        // Surface rendering problems (e.g. unreadable tiles after the drive
        // is removed) instead of silently showing an empty map.
        map.on('error', (e: maplibregl.ErrorEvent) => {
          console.warn('map:', e.error);
          renderError = e.error?.message ?? String(e.error ?? 'unknown error');
        });
        dark.addEventListener('change', onTheme);
      } catch (e) {
        error = e instanceof Error ? e.message : String(e);
      }
    })();

    return () => {
      disposed = true;
      dark.removeEventListener('change', onTheme);
      map?.remove();
    };
  });

  // Opening another map pack while the map is open zooms to it.
  $effect(() => {
    const p = info?.packs.find((p) => p.packId === focus);
    if (p && map) show(p.bounds);
  });
</script>

<div class="flex h-dvh flex-col">
  <header class="bg-background flex items-center gap-2 border-b px-3 py-2 sm:gap-3 sm:px-4">
    <Button variant="ghost" size="sm" href="#/">
      <ArrowLeftIcon data-icon="inline-start" />
      <span class="hidden sm:inline">Library</span>
    </Button>
    <div class="min-w-0 flex-1">
      <p class="truncate text-sm font-medium leading-tight">Maps</p>
      <p class="text-muted-foreground truncate text-xs">
        {#if info?.packs.length}
          {info.packs.length} map {info.packs.length === 1 ? 'pack' : 'packs'} · browse and zoom (no place search yet)
        {:else}
          Offline maps
        {/if}
      </p>
    </div>
    {#if info && info.packs.length > 1}
      <select
        class="border-input bg-background h-8 max-w-[12rem] rounded-md border px-2 text-sm"
        aria-label="Go to a map"
        onchange={(e) => {
          const p = info?.packs.find((p) => p.packId === e.currentTarget.value);
          if (p) show(p.bounds);
          e.currentTarget.value = '';
        }}
      >
        <option value="">Go to…</option>
        {#each info.packs as p (p.packId)}
          <option value={p.packId}>{p.title}</option>
        {/each}
      </select>
    {/if}
    {#if info?.packs.length}
      <Button variant="outline" size="sm" onclick={() => info && show(wholeArea(info))}>
        <ScanIcon data-icon="inline-start" />
        <span class="hidden sm:inline">Whole area</span>
      </Button>
    {/if}
  </header>

  {#if error}
    <div class="p-4">
      <Alert.Root variant="destructive">
        <CircleAlertIcon />
        <Alert.Title>The map couldn't be opened</Alert.Title>
        <Alert.Description>{error} If the drive was disconnected, reconnect it and press Rescan in the library.</Alert.Description>
      </Alert.Root>
    </div>
  {:else if info && info.packs.length && !info.assets}
    <p class="bg-muted text-muted-foreground border-b px-4 py-2 text-sm">
      Place names and icons come with the <strong>World overview</strong> map pack. Add it from
      <a class="underline" href="#/store">Manage packs</a> to see them.
    </p>
  {/if}
  {#if info && !info.packs.length && !error}
    <div class="mx-auto max-w-md p-8 text-center">
      <MapIcon class="text-muted-foreground mx-auto mb-3 size-10" />
      <p class="font-medium">No maps installed</p>
      <p class="text-muted-foreground mt-1 text-sm">Add map packs from Manage packs. They all show up here, on one map.</p>
      <Button class="mt-4" href="#/store">Manage packs</Button>
    </div>
  {/if}
  <div class="relative min-h-0 flex-1" class:hidden={!info?.packs.length || !!error}>
    <div bind:this={container} class="h-full w-full"></div>
    {#if renderError}
      <div class="absolute bottom-10 left-1/2 z-10 w-[min(32rem,calc(100%-2rem))] -translate-x-1/2">
        <Alert.Root variant="destructive">
          <CircleAlertIcon />
          <Alert.Title>Part of the map couldn't be drawn</Alert.Title>
          <Alert.Description>{renderError}</Alert.Description>
        </Alert.Root>
      </div>
    {/if}
  </div>
</div>
