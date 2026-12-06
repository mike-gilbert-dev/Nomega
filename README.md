# Nomega

A portable, offline knowledge library that runs from an external drive.
A small launcher on the drive starts a local web server bound to `127.0.0.1`
and opens the computer's own browser. Nothing is installed, and the library
never goes online on its own: the only network feature is an update check
that runs when the user presses **Check for updates**.

It can also send and receive [Meshtastic](https://meshtastic.org) messages
through a LoRa radio plugged in over USB, so it stays useful without internet
or cell service.

With the optional Chat packs, it also runs a local AI assistant
([llama.cpp](https://github.com/ggml-org/llama.cpp) with a Gemma 4 model)
entirely on the computer it's plugged into. Without those packs, nothing
about the library changes.

```text
DRIVE/
  nomega-windows.exe         ← double-click on Windows
  Nomega.app                 ← double-click on macOS (Apple Silicon and Intel)
  nomega-linux
  Nomega/
    library.json             ← lists the packs (authoritative)
    packs/<pack-id>/pack.json
    packs/<pack-id>/content/…
    data/messages/<node>.jsonl ← Meshtastic message history (created on use)
    data/chats/<id>.json     ← saved Chat conversations (created on use)
    data/tags.json           ← your tags (created on use)
```

Updates replace only the `nomega-*` launchers and `Nomega.app`; `Nomega/` is
never touched by the updater. Older drives may still have bare Mac launchers
(`nomega-mac-*`, `Start Nomega.command`); they keep updating until an update
installs `Nomega.app`, and are removed once it has started.

## Layout

| Path | What |
| --- | --- |
| `server/` | Go launcher and server: library scan and validation, token auth, content serving. The built UI is embedded from `server/webdist`. |
| `web/` | Svelte 5 + TypeScript + Vite UI, styled with Tailwind v4 and [shadcn-svelte](https://www.shadcn-svelte.com) (the "vega" style with the neutral base color). The Geist font is bundled locally, so the UI makes no network requests. |
| `web/src/lib/components/ui/` | shadcn-svelte components. These are copied source files that we own and can edit. Add more with `npx shadcn-svelte@latest add <name> -y`. |
| `server/zim/` | Pure-Go ZIM reader. It supports format v5 and v6, old and new namespaces, xz and zstd clusters, redirects, and title-prefix search. It reads with random access, so archives are never loaded into memory. |
| `server/zimserve.go` | Serves ZIM content from a **second origin** (a separate port) so pack scripts can't reach the app API. Also serves the ZIM search and info API. |
| `scripts/fetch-sample-zim.ps1` | Downloads the sample Wikipedia ZIM (~51 MB) and checks its SHA-256. The file is too large for git, so it's not committed. |
| `scripts/make-test-drive.mjs` | Generates `test-drive/Nomega` (sample PDF pack plus a deliberately incomplete maps pack). |
| `web/src/messages/` | Meshtastic Messages: radio connection over Web Serial, conversations, delivery status, history. Uses `@meshtastic/core` with our own serial transport and browser shims (see the comments in those files). |
| `server/messages.go` | Message history API: append-only JSON Lines per radio in `Nomega/data/messages/`. |
| `server/llmpack.go` | The `llm` (model) and `llm-runtime` (llama-server) pack formats: validation, and checksum verification of the runtime. |
| `server/hwprobe*.go` | Reads system memory and the graphics cards llama.cpp can use, and picks the model that fits (`GET /api/llm/status`). |
| `server/llmrunner.go`, `server/llmproc_*.go` | Starts and stops llama-server and streams chat requests to it (`/api/llm/start`, `/stop`, `/chat`). |
| `server/chats.go` | Chat history API: one JSON file per conversation in `Nomega/data/chats/`. |
| `web/src/chat/` | The Chat page: model state, streaming answers, saved chats, and a small HTML-escaping Markdown renderer. |
| `scripts/add-llm-packs.ps1` | Adds the llama.cpp runtime (Windows, Vulkan) and the Gemma 4 E2B model to a library, checking pinned SHA-256 checksums. |
| `server/appshell*.go` | Mac app shell: when the launcher runs as `Nomega.app`, a minimal Cocoa app (via [purego](https://github.com/ebitengine/purego), no cgo) handles the Dock icon (click to reopen, Quit stops cleanly) and the Nomega menu, and finds the library next to the app even if macOS translocated it. |
| `server/update*.go`, `server/releasekey.go`, `server/restart_*.go` | In-app updates: release check, signed-manifest verification, download, file swap and restart. |
| `server/cmd/releasesign/` | Creates the release signing key and signs `release.json`. |
| `scripts/build.ps1` | Builds the UI, cross-compiles all four launchers, assembles `Nomega.app` (universal launcher, versioned Info.plist, icon), and assembles `dist/drive`. `-Version v1.2.3` makes a release build. |
| `scripts/release.ps1` | Builds, signs and notarizes `Nomega.app`, signs `release.json`, and zips a release; with `-Publish`, tags, pushes and creates the GitHub release. |
| `scripts/sign-mac.ps1` | Developer ID signing, notarization and stapling with [rcodesign](https://github.com/indygreg/apple-platform-rs) on Windows (pinned, checksum-verified download into `tools/`). `-Test` signs and notarizes a copy of the built `Nomega.app`. |
| `server/cmd/distpack/` | Build helper: merges the arm64 and x86_64 Mac launchers into one universal binary, and writes release zips with Unix permissions (so `Nomega.app` and the launchers stay runnable after unzipping). |
| `packaging/macos/` | The Mac app icon: `Nomega-icon.svg` (the Nomega mark on the Obsidian tile, macOS icon grid) is the source; `Nomega-icon-1024.png` is rendered from it, and `Nomega.icns` (16–1024 px) from that. |

## Build

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build.ps1
```

For a new drive, copy everything in `dist\drive` to the root of the exFAT
drive. To update a drive that already has packs, copy only the `nomega-*` files
and `Nomega.app` (the `Nomega` folder in `dist\drive` is a small test library;
without one, the app creates an empty library when the first pack is
installed). Development builds of `Nomega.app` are unsigned, so
on a Mac open them with right-click → Open the first time. Requires Go and Node.js; the built launchers and UI
aren't stored in git.

## Develop

```powershell
# terminal 1: API server against the test library (no token, port 8787)
cd server; go run . -dev -library ..\test-drive\Nomega

# terminal 2: UI with hot reload
cd web; npm run dev
```

Tests: `cd server; go test ./...`

## Launcher flags

`-library <path>` uses a specific library folder. `-port <n>` uses a fixed port.
`-no-browser` doesn't open a browser. `-dev` is development mode.

## Pack statuses

| Status | Meaning |
| --- | --- |
| `ok` | Valid; the app can open it. |
| `unsupported` | Valid, but this build can't open its `format` yet. |
| `incomplete` | Files are missing or the wrong size (partial copy, or the drive was unplugged). |
| `invalid` | The manifest is malformed, unsafe (path escapes), or uses a duplicate pack ID. |

## Security model

- The server listens on loopback only and on a random port. The launcher
  opens `/auth?token=…`, which sets an HttpOnly, SameSite=Strict cookie that
  every request must carry.
- The Host header must match `127.0.0.1:<port>`, which blocks DNS rebinding.
  POSTs with a foreign `Origin` are rejected.
- `/content/` serves only files declared in a pack manifest and verified by
  the last scan. Paths can't contain `..`, `\` or `:`, or be absolute, and
  symlinks may not escape the pack folder.
- Packs are opened read-only. The only things written to the library folder
  are in `Nomega/data/`: tags, Meshtastic message history and saved
  chats, through APIs that accept only a fixed file name, an 8-hex-digit node
  ID or a 8–40 character lowercase chat ID.
- The Chat runtime (llama-server from an `llm-runtime` pack) is the only
  program the app runs. Every file in that pack must carry a SHA-256, and
  all of them are checked before each start. llama-server listens on
  loopback only and requires a random API key held by the launcher; the
  browser reaches it only through `/api/llm/chat`, which strips the app's
  cookie. On Windows a job object ends it with the launcher. Model and
  runtime files are never served over `/content/`.
- The update check and install are the only outbound requests, and run only
  when the user asks. Updates must carry an Ed25519 signature from the
  release key (public key in `server/releasekey.go`); files are checked
  against the signed checksums before anything is replaced. No credentials
  are built into the launcher.

## ZIM (Wikipedia) packs

- Run `scripts\fetch-sample-zim.ps1` once to add the sample Wikipedia pack to `test-drive`.
- Packs open in an in-app viewer (`#/pack/<id>/<article>`). The article is shown in a
  sandboxed iframe served from the content origin. Its CSP allows only the
  archive's own scripts and assets and forbids every network request
  (`connect-src 'self'`), and only the app may frame it.
- A small injected script (`/__olib/bridge.js`) reports the current page
  to the app and intercepts external links. The app asks the user before
  opening them in the browser.
- Search is **title-prefix search** (fast, using the archive's title index). Full-text
  search would need the archive's embedded Xapian index, which has no Go
  implementation.

## Map (PMTiles) packs

- Run `scripts\fetch-sample-map.ps1` once to build the sample map pack (Washington, D.C.,
  zoom 0–15, about 56 MB). It needs `tools\pmtiles\pmtiles.exe` from the
  [go-pmtiles releases](https://github.com/protomaps/go-pmtiles/releases).
  Pass `-Bbox minLon,minLat,maxLon,maxLat` for another region.
- A map pack contains the `.pmtiles` archive plus its fonts, icons, and light and dark
  MapLibre styles (`assets/style-*.json`). Styles refer to pack files as `{base}…`.
  They contain no internet URLs, and the attribution is plain text.
- **Map packs in the store:** the *World overview map* (`maps-world`, zoom 0–7, ~190 MB, plus
  the map fonts and icons) and one pack per US state and D.C. (`maps-us-xx`, zoom 8–15: full detail,
  including shops and restaurants, which the map data only has at zoom 15). The
  app makes each regional pack itself: it picks the newest Protomaps build
  (`build-metadata.protomaps.dev/builds.json`) and extracts the region with HTTP range requests
  (`server/maps_extract.go`), so nobody hosts the files. State outlines are Natural Earth,
  padded and simplified (`catalog/regions/us-states.json`). An extract has no published
  checksum; the extractor checks every tile of the result, and the installer records the file's
  size and SHA-256 in `pack.json`.
- `scripts\make-map-catalog.ps1` regenerates `catalog/maps.json` (size estimates from the current
  build) and the fonts-and-icons zip, published once as the `map-assets-v1` GitHub release.
  `scripts\make-catalog.ps1` merges it into `catalog/catalog-v2.json` (read by v0.6+);
  `catalog/catalog.json` stays without map packs for v0.5.1 and older, which can't read them.
- **Maps** (header button, `#/maps`) shows every installed map pack on one map. The launcher
  serves all tiles from `/api/maps/tiles/{z}/{x}/{y}` (`server/maps.go`, with a small PMTiles
  reader in `server/pmtiles.go`), using whichever installed pack has each tile, most detailed
  first. The style is built into the page (`@protomaps/basemaps`); fonts and icons come from
  `maps-world` (or any map pack that has them). With the world overview and regional packs
  installed, the map has two layers: the world (enlarged past zoom 7, so the map never goes
  blank) and the regional detail on top. Opening a map pack opens the combined map zoomed to it. The page uses MapLibre GL 6 and
  is lazy-loaded, so the library page stays small.
- Maps support browsing and zooming only. Place search and routing are separate features.
- Headless Edge with SwiftShader draws only the map background, so check maps in a real browser.

## Finding packs: search, tags and pages

- The library page has a search box, tag filters and pages (12, 24, 48 or 96 packs per page).
- Search matches every typed word against a pack's title, description, category, format, source and tags.
- Selecting several tags shows only packs that have all of them. The **untagged** filter helps you find packs you haven't sorted yet.
- Tags belong to the user. Add or remove them with **Add tags**/**Edit tags** on a pack's card; rename, merge or delete them in **Settings → Tags**.
- Tags are lowercased, can be up to 40 characters, and a pack can have up to 30 of them.
- They're stored in `Nomega/data/tags.json`, keyed by `packId`, never in `pack.json`. Replacing a pack keeps its tags, and tags for packs that aren't currently listed are kept.
- The file is rewritten atomically (temp file + rename). If it gets damaged, the app refuses to overwrite it and says so.

## Messages (Meshtastic)

- Built into the app (the **Messages** button), not a pack. It needs Chrome,
  Edge or Brave, because it uses Web Serial to reach the radio over USB.
- Shows channels and direct-message threads with delivery status
  (delivered, relayed, failed) taken from the radio's routing receipts.
  Sending on the public channel is turned off for now.
- History is saved per radio on the drive and loaded when that radio is
  connected again, on any computer.
- Tested with Heltec Wireless Tracker radios (ESP32-S3) on firmware 2.6 and
  2.6 and 2.7. With 2.7, the radio's USB port reboots it into download mode
  on the esptool DTR/RTS sequence (RTS on with DTR off, then DTR on with RTS
  off, then both off), so tools that toggle those lines can trigger it.
  Connecting from the app on 2.7 still needs a full connect/disconnect test.

## Chat (local AI)

- Built into the app (the **Chat** button, shown when a model pack is
  installed). It needs two packs: an `llm-runtime` pack with llama.cpp's
  `llama-server` for the computer's platform, and one or more `llm` model
  packs. `scripts\add-llm-packs.ps1 -Library <folder>` adds both for Windows.
- A model pack lists the hardware it needs in `viewer.requirements`, best
  first: `gpu` (graphics memory), `split` (graphics plus system memory) or
  `cpu` (system memory). The app picks the largest installed model whose
  requirements fit, using memory rounded to whole GB and the largest single
  graphics card, as reported by `llama-server --list-devices`.
- Opening Chat starts the model; the power button stops it and frees its
  memory. The whole model is read into memory, so unplugging the drive
  mid-chat doesn't crash it. The first start on a computer is slow (the
  graphics driver prepares itself); later starts take seconds.
- Answers stream in, with the model's thinking folded away. They're shown
  through a small Markdown renderer that escapes everything first and
  doesn't create links or load images.
- Conversations are saved on the drive after each answer, one file per
  chat, rewritten atomically. They can be reopened or deleted from the list
  beside the conversation. Long chats are trimmed to the model's context
  size, oldest messages first.
- Small models get details wrong; the page says so and points to the
  library's own sources.

## Updates and releases

- **Settings → Check for updates** asks GitHub for the latest release;
  **Install** downloads the launchers and `Nomega.app` for all platforms (so
  the drive keeps working everywhere), verifies them against the signed
  manifest, swaps them in by renaming (keeping `.old` copies until the new
  version starts), and restarts. `Nomega.app` comes as `Nomega.app.zip`,
  listed under `apps` in `release.json` (older launchers ignore it); it's
  unzipped with its permissions and swapped in as a whole folder. Running as
  `Nomega.app`, the restart relaunches the new app with `open -n`. A drive
  on v0.4.0 or older needs two updates to get `Nomega.app`: its updater
  doesn't know about apps, so the first update brings a launcher that does.
- To publish: commit everything on `main`, then
  `scripts\release.ps1 -Version v1.2.3 -Notes notes.md -Publish`. Without
  `-Publish` it only builds and signs, for checking. `Nomega.app` is signed
  with the Developer ID certificate, notarized by Apple and stapled, so it
  opens on any Mac without a warning, even offline. Notarizing usually takes a
  few minutes but can take up to an hour. `-NoMacSign` skips it for test
  builds (refused with `-Publish`). The Apple credentials live in
  `%USERPROFILE%\.offline-library\apple\`.
- Releases are signed with a private key kept outside the repository
  (`%USERPROFILE%\.offline-library\release-signing.key` by default). Without
  that key, no update can be published that existing installs will accept.
- `OLIB_GITHUB_TOKEN` lets the launcher read releases of a private repository;
  `OLIB_UPDATE_API` points it at another API server for testing (signatures
  are still required).

## License

GPL-3.0; see `LICENSE`. Third-party components and their licenses are listed
in `THIRD_PARTY_NOTICES.md`. To report a security problem, see `SECURITY.md`.

## Status

The launcher, pack catalog, PDFs, ZIM, maps, Meshtastic Messages and in-app
updates work on Windows; the library, PDFs, ZIM and maps are also verified on
macOS. Not yet tested: updating on macOS and on an exFAT drive, and Linux.
Chat works on Windows (Vulkan, tested with an NVIDIA RTX 3090); there are no
runtime packs for macOS or Linux yet.
