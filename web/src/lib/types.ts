// Mirrors the JSON returned by the Go server (server/library.go).

export type PackStatus = 'ok' | 'unsupported' | 'incomplete' | 'invalid';

export interface FileEntry {
  path: string;
  sizeBytes: number;
  sha256?: string;
}

export interface PackManifest {
  schemaVersion: number;
  packId: string;
  title: string;
  description?: string;
  category: string;
  format: string;
  version: string;
  languages: string[] | null;
  contentDate: string;
  entrypoint: string;
  files: FileEntry[] | null;
  source: { name: string; url: string; license: string; attribution: string };
  viewer?: { style?: { light?: string; dark?: string } };
}

export interface Pack {
  manifestPath: string;
  status: PackStatus;
  problems: string[];
  manifest?: PackManifest;
  totalBytes: number;
}

// ---- Chat (server/hwprobe.go, server/llmrunner.go) ----

export type LLMMode = 'gpu' | 'split' | 'cpu';

export interface ModelOption {
  packId: string;
  title: string;
  sizeBytes: number;
  mode?: LLMMode;
  needs?: string;
  contextTokens?: number;
}

export interface RunnerInfo {
  state: 'stopped' | 'starting' | 'ready' | 'failed';
  packId?: string;
  mode?: LLMMode;
  problem?: string;
}

export interface LLMStatus {
  platform: string;
  runtimeOk: boolean;
  hardware: { ramBytes: number; gpus: { id: string; name: string; totalMiB: number; freeMiB: number }[] };
  models: ModelOption[];
  choice: ModelOption | null;
  problems: string[];
  runner: RunnerInfo;
}

export interface Library {
  root: string;
  available: boolean;
  problems: string[];
  schemaVersion?: number;
  libraryId?: string;
  title?: string;
  packs: Pack[];
  scannedAt: string;
}

// ---- Store (server/store.go) ----

export type StoreState = 'available' | 'installed' | 'update' | 'damaged';

export interface StorePack {
  packId: string;
  title: string;
  description: string;
  category: string;
  format: string;
  version: string;
  contentDate: string;
  languages: string[];
  sizeBytes: number;
  official: boolean;
  runsCode: boolean;
  requires: string[];
  source: { name: string; url: string; license: string; attribution: string };
  state: StoreState;
  installedVersion?: string;
  installedBytes?: number;
  neededBy: string[];
}

export interface StoreView {
  hasCatalog: boolean;
  updated?: string;
  checkedAt?: string;
  problem?: string;
  packs: StorePack[];
  drive: { known: boolean; freeBytes: number; totalBytes: number; spareBytes: number };
}

export type StoreJobState = 'queued' | 'downloading' | 'checking' | 'installing' | 'paused' | 'failed' | 'done';

export interface StoreJob {
  packId: string;
  title: string;
  state: StoreJobState;
  done: number;
  total: number;
  speed: number;
  detail?: string;
  error?: string;
}
