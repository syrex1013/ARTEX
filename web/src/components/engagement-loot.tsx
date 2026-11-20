"use client";

import { useEffect, useRef, useState } from "react";

import {
  BugIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  DownloadIcon,
  EyeIcon,
  EyeOffIcon,
  FileIcon,
  FolderIcon,
  FolderPlusIcon,
  KeyIcon,
  SearchIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { http } from "@/lib/api";
import { engagementPath } from "@/lib/collaboration";
import { cn } from "@/lib/utils";

type FileType = "dumps" | "archives" | "text" | "images" | "credentials" | "findings" | "other";
type TypeFilter = "all" | FileType;

interface LootFile {
  path: string;
  name: string;
  dir: boolean;
  size: number;
  mtime: string;
}

interface LootCredential {
  id: string;
  task_id: number;
  domain: string;
  username: string;
  password: string;
  source: string;
  note: string;
}

interface LootFinding {
  id: string;
  task_id: number;
  name: string;
  severity: string;
  status: string;
  summary: string;
}

interface LootTask {
  id: number;
  name: string;
  path: string;
  files: LootFile[];
  credentials: LootCredential[];
  findings: LootFinding[];
  size: number;
}

interface LootTarget {
  id: string;
  type: string;
  label: string;
  url: string;
  findings: LootFinding[];
  credentials: LootCredential[];
  files: LootFile[];
  size: number;
}

// dumps is a flat file list per the loot contract (not nested dump groups).
interface LootResponse {
  targets: LootTarget[];
  tasks: LootTask[];
  dumps: LootFile[];
  size: number;
  truncated: boolean;
}

interface StatResponse {
  path: string;
  size: number;
  rows?: number;
  rows_exact?: boolean;
}

interface PreviewResponse {
  path: string;
  size: number;
  content?: string;
  binary: boolean;
  truncated: boolean;
}

interface BrowseResponse {
  path: string;
  entries: LootFile[];
}

interface DumpResponse {
  ok: boolean;
  path: string;
  size: number;
}

const FILE_TYPES: FileType[] = ["dumps", "archives", "text", "images", "credentials", "findings", "other"];

const EXT_TYPES: Record<string, FileType> = {
  sql: "dumps",
  dump: "dumps",
  bak: "dumps",
  sqlite: "dumps",
  db: "dumps",
  zip: "archives",
  tar: "archives",
  gz: "archives",
  tgz: "archives",
  bz2: "archives",
  xz: "archives",
  rar: "archives",
  "7z": "archives",
  txt: "text",
  log: "text",
  json: "text",
  csv: "text",
  md: "text",
  xml: "text",
  yaml: "text",
  yml: "text",
  ini: "text",
  conf: "text",
  html: "text",
  js: "text",
  ts: "text",
  py: "text",
  sh: "text",
  env: "text",
  png: "images",
  jpg: "images",
  jpeg: "images",
  gif: "images",
  webp: "images",
  svg: "images",
  bmp: "images",
};

function fileTypeOf(path: string): FileType {
  const name = path.toLowerCase().split("/").pop() ?? "";
  for (const [ext, type] of Object.entries(EXT_TYPES)) {
    if (name.endsWith(`.${ext}`)) return type;
  }
  return "other";
}

function formatSize(bytes: number): string {
  if (!bytes) return "0 B";
  const k = 1024;
  const sizes = ["B", "KB", "MB", "GB", "TB"];
  const i = Math.min(sizes.length - 1, Math.floor(Math.log(bytes) / Math.log(k)));
  const v = bytes / k ** i;
  return `${i === 0 ? v : v.toFixed(1)} ${sizes[i]}`;
}

// heuristicLabel guesses a human name for a task from its loot paths when the task
// has no explicit name; the first path segment is the usual host/domain.
function heuristicLabel(task: Pick<LootTask, "name" | "files">): string {
  if (task.name) return task.name;
  const segs = (task.files[0]?.path ?? "").split("/").filter(Boolean);
  return segs[0] ?? "";
}

const SECRET_MASK = "••••••••";

interface TreeNode {
  path: string;
  name: string;
  dir: boolean;
  size: number;
  children: TreeNode[];
}

// buildTree nests a flat file list; skips malformed root entries (empty segments) and
// aggregates directory sizes bottom-up.
function buildTree(files: LootFile[]): TreeNode[] {
  const roots: TreeNode[] = [];

  const ensureDir = (segs: string[]): TreeNode[] => {
    let list = roots;
    let path = "";
    for (const seg of segs) {
      path = path ? `${path}/${seg}` : seg;
      let node = list.find((n) => n.dir && n.name === seg);
      if (!node) {
        node = { path, name: seg, dir: true, size: 0, children: [] };
        list.push(node);
      }
      list = node.children;
    }
    return list;
  };

  for (const f of files) {
    const segs = f.path.split("/").filter(Boolean);
    if (segs.length === 0) continue;
    if (f.dir) {
      ensureDir(segs);
      continue;
    }
    const name = segs.pop() ?? f.name;
    ensureDir(segs).push({ path: f.path, name, dir: false, size: f.size, children: [] });
  }

  const aggregate = (node: TreeNode): number => {
    if (!node.dir) return node.size;
    node.size = node.children.reduce((a, c) => a + aggregate(c), 0);
    return node.size;
  };
  roots.forEach(aggregate);
  return roots;
}

export function EngagementLoot({ id, role }: { id: number; role: string }) {
  const [data, setData] = useState<LootResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [selected, setSelected] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const [typeFilter, setTypeFilter] = useState<TypeFilter>("all");
  const [minSizeMB, setMinSizeMB] = useState("");
  const [showSecrets, setShowSecrets] = useState(false);
  const [dumpOpen, setDumpOpen] = useState(false);
  const [revision, setRevision] = useState(0);
  // Selection/browse are generation-guarded: any newer interaction or unmount
  // invalidates in-flight responses from older generations.
  const selectGen = useRef(0);
  const selectAbort = useRef<AbortController | null>(null);
  const browseGen = useRef(0);
  const [preview, setPreview] = useState<PreviewResponse | null>(null);
  const [stat, setStat] = useState<StatResponse | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState("");
  const canDump = role !== "viewer";

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    http<LootResponse>(`${engagementPath(id)}/loot?_=${revision}`, { signal: controller.signal })
      .then((v) => {
        setData(v);
        setError("");
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [id, revision]);

  // Invalidate every in-flight selection/browse on unmount.
  useEffect(
    () => () => {
      selectGen.current += 1;
      selectAbort.current?.abort();
      browseGen.current += 1;
    },
    [],
  );

  const toggleExpand = (path: string) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });

  function selectFile(path: string) {
    selectAbort.current?.abort();
    const controller = new AbortController();
    selectAbort.current = controller;
    const gen = ++selectGen.current;
    setSelected(path);
    setPreview(null);
    setStat(null);
    setPreviewError("");
    setPreviewLoading(true);
    const q = encodeURIComponent(path);
    Promise.all([
      http<PreviewResponse>(`${engagementPath(id)}/loot/preview?path=${q}`, { signal: controller.signal }),
      http<StatResponse>(`${engagementPath(id)}/loot/stat?path=${q}`, { signal: controller.signal }),
    ])
      .then(([p, s]) => {
        if (selectGen.current !== gen) return; // stale or unmounted
        setPreview(p);
        setStat(s);
        setPreviewLoading(false);
      })
      .catch((e: Error) => {
        if (controller.signal.aborted || selectGen.current !== gen) return;
        setPreviewError(e.message);
        setPreviewLoading(false);
      });
  }

  function download(path: string) {
    // Same-origin navigation sends the session cookie and keeps range support.
    window.location.assign(`/api${engagementPath(id)}/loot/download?path=${encodeURIComponent(path)}`);
  }

  const targets = data?.targets ?? [];
  const tasks = data?.tasks ?? [];
  const dumps = data?.dumps ?? [];
  const loadingState = loading && !data;

  const q = search.trim().toLowerCase();
  const minBytes = Number(minSizeMB) > 0 ? Number(minSizeMB) * 1024 * 1024 : 0;

  // Filters must act on what is displayed: files inside each visible group, the
  // credential/finding rows, and the group headers themselves.
  const fileMatches = (f: LootFile) =>
    (!q || f.name.toLowerCase().includes(q) || f.path.toLowerCase().includes(q)) &&
    (!minBytes || f.dir || f.size >= minBytes) &&
    (f.dir || typeFilter === "all" || typeFilter === fileTypeOf(f.path));

  const filterFiles = (files: LootFile[]) =>
    q || minBytes || typeFilter !== "all" ? files.filter(fileMatches) : files;

  const credMatches = (c: LootCredential) =>
    !q ||
    c.username.toLowerCase().includes(q) ||
    c.domain.toLowerCase().includes(q) ||
    c.source.toLowerCase().includes(q);
  const findingMatches = (f: LootFinding) =>
    !q || f.name.toLowerCase().includes(q) || f.summary.toLowerCase().includes(q);

  const showCredentialPane = typeFilter === "credentials";
  const showFindingPane = typeFilter === "findings";
  const groupActive = typeFilter === "all" || (!showCredentialPane && !showFindingPane);

  const allCredentials = tasks.flatMap((t) => t.credentials).filter(credMatches);
  const allFindings = tasks.flatMap((t) => t.findings).filter(findingMatches);

  // visibleTargets keeps a target when its label/url matches or any nested content survives.
  const visibleTargets = targets.filter((t) => {
    const self = !q || t.label.toLowerCase().includes(q) || t.url.toLowerCase().includes(q);
    return self || t.files.some(fileMatches) || t.credentials.some(credMatches) || t.findings.some(findingMatches);
  });
  const visibleTasks = tasks.filter((t) => {
    const self = !q || t.name.toLowerCase().includes(q) || String(t.id).includes(q);
    return self || t.files.some(fileMatches) || t.credentials.some(credMatches) || t.findings.some(findingMatches);
  });
  const visibleDumps = dumps.filter(fileMatches);

  // Association heuristic: a target links to the task whose heuristic label matches
  // the target label (shown in the UI, never authoritative).
  const associatedTask = (target: LootTarget) =>
    tasks.find((t) => heuristicLabel(t) && heuristicLabel(t) === target.label) ??
    tasks.find((t) => t.files.some((f) => f.path.toLowerCase().startsWith(target.label.toLowerCase())));

  const renderGroupTree = (files: LootFile[], groupKey: string) => {
    const tree = buildTree(filterFiles(files));
    if (!tree.length) return <p className="text-muted-foreground text-xs">No files match.</p>;
    return (
      <TreeView
        nodes={tree}
        depth={0}
        expanded={expanded}
        selected={selected}
        onToggle={toggleExpand}
        onSelect={(p) => selectFile(p)}
        onDownload={download}
        ariaLevelBase={groupKey}
      />
    );
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2 border-b p-3">
        <div className="relative min-w-48 flex-1 sm:max-w-xs">
          <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            type="search"
            aria-label="Search loot"
            placeholder="Search labels, paths, usernames, domains"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            className="h-8 pl-8"
          />
        </div>
        <select
          aria-label="Filter by type"
          value={typeFilter}
          onChange={(e) => setTypeFilter(e.target.value as TypeFilter)}
          className="h-8 rounded-md border border-input bg-transparent px-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <option value="all">Type: all</option>
          {FILE_TYPES.map((t) => (
            <option key={t} value={t}>
              {t[0].toUpperCase() + t.slice(1)}
            </option>
          ))}
        </select>
        <Input
          type="number"
          min={0}
          step="any"
          aria-label="Minimum size in megabytes"
          placeholder="Min MB"
          value={minSizeMB}
          onChange={(e) => setMinSizeMB(e.target.value)}
          className="h-8 w-24"
        />
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => setShowSecrets((v) => !v)}
          aria-pressed={showSecrets}
        >
          {showSecrets ? <EyeOffIcon /> : <EyeIcon />} Secrets
        </Button>
        {canDump && (
          <Button type="button" size="sm" onClick={() => setDumpOpen(true)}>
            <FolderPlusIcon /> Dump data
          </Button>
        )}
        <span className="ml-auto text-muted-foreground text-xs tabular-nums">
          {data ? `${formatSize(data.size)}${data.truncated ? " (truncated)" : ""}` : ""}
        </span>
      </div>

      {loadingState && (
        <p role="status" className="text-muted-foreground text-sm">
          Loading loot…
        </p>
      )}
      {!loadingState && error && (
        <p role="alert" className="text-destructive text-sm">
          Could not load loot: {error}
        </p>
      )}
      {!loadingState && !error && data && (
        <div className="grid gap-4 lg:grid-cols-3">
          <div className="space-y-4 lg:col-span-1">
            <Group title="Targets" count={visibleTargets.length} empty="No targets match.">
              {visibleTargets.map((t) => {
                const task = associatedTask(t);
                const key = `target:${t.id}`;
                return (
                  <li key={t.id}>
                    <button
                      type="button"
                      onClick={() => toggleExpand(key)}
                      aria-expanded={expanded.has(key)}
                      className="flex w-full items-center gap-1.5 rounded px-1 py-0.5 text-left text-sm hover:bg-accent/50"
                    >
                      {expanded.has(key) ? (
                        <ChevronDownIcon className="size-3.5 shrink-0" />
                      ) : (
                        <ChevronRightIcon className="size-3.5 shrink-0" />
                      )}
                      <span className="truncate font-medium">{t.label || t.url || t.id}</span>
                      <Badge variant="outline" className="shrink-0 capitalize">
                        {t.type}
                      </Badge>
                      <span className="ml-auto shrink-0 text-muted-foreground text-xs tabular-nums">
                        {formatSize(t.size)}
                      </span>
                    </button>
                    {expanded.has(key) && (
                      <div className="ml-4 border-muted border-l pl-2">
                        <p className="py-0.5 text-muted-foreground text-xs">
                          {task
                            ? `associated task #${task.id} (heuristic: label/path match)`
                            : "no matching task (heuristic)"}
                        </p>
                        {groupActive && renderGroupTree(t.files, key)}
                        {t.credentials.filter(credMatches).length > 0 && (
                          <CredentialList creds={t.credentials.filter(credMatches)} showSecrets={showSecrets} />
                        )}
                        {t.findings.filter(findingMatches).length > 0 && (
                          <FindingList findings={t.findings.filter(findingMatches)} />
                        )}
                      </div>
                    )}
                  </li>
                );
              })}
            </Group>

            <Group title="Tasks" count={visibleTasks.length} empty="No tasks match.">
              {visibleTasks.map((t) => {
                const label = heuristicLabel(t) || `Task #${t.id}`;
                const matched = targets.some((tg) => associatedTask(tg) === t);
                const key = `task:${t.id}`;
                return (
                  <li key={t.id}>
                    <button
                      type="button"
                      onClick={() => toggleExpand(key)}
                      aria-expanded={expanded.has(key)}
                      className="flex w-full items-center gap-1.5 rounded px-1 py-0.5 text-left text-sm hover:bg-accent/50"
                    >
                      {expanded.has(key) ? (
                        <ChevronDownIcon className="size-3.5 shrink-0" />
                      ) : (
                        <ChevronRightIcon className="size-3.5 shrink-0" />
                      )}
                      <span className="truncate font-medium">{label}</span>
                      <span className="shrink-0 text-muted-foreground text-xs tabular-nums">#{t.id}</span>
                      {!matched && (
                        <Badge variant="secondary" className="shrink-0">
                          unmatched
                        </Badge>
                      )}
                      <span className="ml-auto shrink-0 text-muted-foreground text-xs tabular-nums">
                        {formatSize(t.size)}
                      </span>
                    </button>
                    {expanded.has(key) && (
                      <div className="ml-4 border-muted border-l pl-2">
                        {groupActive && renderGroupTree(t.files, key)}
                        {t.credentials.filter(credMatches).length > 0 && (
                          <CredentialList creds={t.credentials.filter(credMatches)} showSecrets={showSecrets} />
                        )}
                        {t.findings.filter(findingMatches).length > 0 && (
                          <FindingList findings={t.findings.filter(findingMatches)} />
                        )}
                      </div>
                    )}
                  </li>
                );
              })}
            </Group>

            {groupActive && (
              <Group title="Dumps" count={visibleDumps.length} empty="No dump files match.">
                {buildTree(visibleDumps).length > 0 && (
                  <li>
                    <TreeView
                      nodes={buildTree(visibleDumps)}
                      depth={0}
                      expanded={expanded}
                      selected={selected}
                      onToggle={toggleExpand}
                      onSelect={(p) => selectFile(p)}
                      onDownload={download}
                      ariaLevelBase="dumps"
                    />
                  </li>
                )}
              </Group>
            )}
          </div>

          <div className="space-y-3 lg:col-span-2">
            {showCredentialPane && (
              <CardBlock title={`Credentials (${allCredentials.length})`}>
                {allCredentials.length === 0 ? (
                  <p className="text-muted-foreground text-sm">No credentials match.</p>
                ) : (
                  <CredentialTable creds={allCredentials} showSecrets={showSecrets} />
                )}
              </CardBlock>
            )}
            {showFindingPane && (
              <CardBlock title={`Findings (${allFindings.length})`}>
                {allFindings.length === 0 ? (
                  <p className="text-muted-foreground text-sm">No findings match.</p>
                ) : (
                  <FindingTable findings={allFindings} />
                )}
              </CardBlock>
            )}
            {groupActive && (
              <CardBlock title={selected ?? "File preview"}>
                {!selected && <p className="text-muted-foreground text-sm">Select a file in the tree to preview it.</p>}
                {selected && previewLoading && (
                  <p role="status" className="text-muted-foreground text-sm">
                    Loading preview…
                  </p>
                )}
                {selected && previewError && (
                  <p role="alert" className="text-destructive text-sm">
                    {previewError}
                  </p>
                )}
                {selected && !previewLoading && !previewError && (
                  <>
                    <div className="flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
                      {stat && <span className="tabular-nums">{formatSize(stat.size)}</span>}
                      {stat?.rows != null && (
                        <span className="tabular-nums">
                          {stat.rows_exact ? `${stat.rows} rows` : `≥ ${stat.rows} rows (approx.)`}
                        </span>
                      )}
                      <Button type="button" variant="outline" size="sm" onClick={() => download(selected)}>
                        <DownloadIcon /> Download
                      </Button>
                    </div>
                    {preview?.binary && (
                      <p className="text-muted-foreground text-sm">Binary file. No text preview; use download.</p>
                    )}
                    {preview && !preview.binary && (
                      <pre className="max-h-72 overflow-auto rounded-md bg-muted p-2 text-xs">
                        {preview.content || "Empty file."}
                      </pre>
                    )}
                    {!preview && <p className="text-muted-foreground text-sm">No preview available.</p>}
                    {preview?.truncated && (
                      <p className="text-muted-foreground text-xs">Preview truncated (first 200 lines / 64 KiB).</p>
                    )}
                  </>
                )}
              </CardBlock>
            )}
          </div>
        </div>
      )}

      {dumpOpen && (
        <DumpDialog
          engagementId={id}
          tasks={tasks}
          defaultDest={`loot-dumps/${id}`}
          onCreated={() => setRevision((v) => v + 1)}
          onClose={() => setDumpOpen(false)}
        />
      )}
    </div>
  );
}

function Group({
  title,
  count,
  empty,
  children,
}: {
  title: string;
  count: number;
  empty: string;
  children: React.ReactNode;
}) {
  return (
    <section>
      <h3 className="mb-1 font-medium text-sm">
        {title} <span className="text-muted-foreground">({count})</span>
      </h3>
      {count === 0 ? (
        <p className="text-muted-foreground text-sm">{empty}</p>
      ) : (
        <ul className="space-y-0.5">{children}</ul>
      )}
    </section>
  );
}

function CardBlock({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="rounded-md border p-3">
      <h4 className="mb-2 truncate font-medium text-sm">{title}</h4>
      {children}
    </div>
  );
}

// TreeView renders a recursive built tree; directories toggle, files preview/download.
function TreeView({
  nodes,
  depth,
  expanded,
  selected,
  onToggle,
  onSelect,
  onDownload,
  ariaLevelBase,
}: {
  nodes: TreeNode[];
  depth: number;
  expanded: Set<string>;
  selected: string | null;
  onToggle: (path: string) => void;
  onSelect: (path: string) => void;
  onDownload: (path: string) => void;
  ariaLevelBase: string;
}) {
  return (
    <ul className="space-y-0.5" role={depth === 0 ? "tree" : "group"} aria-label={`${ariaLevelBase} files`}>
      {nodes.map((n) => (
        <li key={n.path}>
          {n.dir ? (
            <>
              <button
                type="button"
                onClick={() => onToggle(n.path)}
                aria-expanded={expanded.has(n.path)}
                className="flex w-full items-center gap-1.5 rounded px-1 py-0.5 text-left text-sm hover:bg-accent/50"
              >
                {expanded.has(n.path) ? (
                  <ChevronDownIcon className="size-3.5 shrink-0" />
                ) : (
                  <ChevronRightIcon className="size-3.5 shrink-0" />
                )}
                <FolderIcon className="size-3.5 shrink-0 text-muted-foreground" />
                <span className="truncate">{n.name}</span>
                <span className="ml-auto shrink-0 text-muted-foreground text-xs tabular-nums">
                  {formatSize(n.size)}
                </span>
              </button>
              {expanded.has(n.path) && n.children.length > 0 && (
                <div className="ml-3 border-muted border-l pl-1">
                  <TreeView
                    nodes={n.children}
                    depth={depth + 1}
                    expanded={expanded}
                    selected={selected}
                    onToggle={onToggle}
                    onSelect={onSelect}
                    onDownload={onDownload}
                    ariaLevelBase={n.name}
                  />
                </div>
              )}
            </>
          ) : (
            <div className="flex items-center gap-1.5 rounded px-1 py-0.5 text-sm">
              <FileIcon className="size-3.5 shrink-0 text-muted-foreground" />
              <button
                type="button"
                onClick={() => onSelect(n.path)}
                className={cn(
                  "min-w-0 flex-1 truncate rounded text-left",
                  selected === n.path ? "font-medium text-foreground" : "hover:text-foreground",
                )}
                title={n.path}
              >
                {n.name}
              </button>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-6"
                onClick={() => onDownload(n.path)}
                aria-label={`Download ${n.name}`}
              >
                <DownloadIcon />
              </Button>
              <span className="shrink-0 text-muted-foreground text-xs tabular-nums">{formatSize(n.size)}</span>
            </div>
          )}
        </li>
      ))}
    </ul>
  );
}

function CredentialList({ creds, showSecrets }: { creds: LootCredential[]; showSecrets: boolean }) {
  return (
    <ul className="mt-1 space-y-0.5">
      {creds.map((c) => (
        <li key={c.id} className="flex items-center gap-1.5 text-xs">
          <KeyIcon className="size-3 shrink-0 text-muted-foreground" />
          <span className="truncate">
            {c.username}@{c.domain}
          </span>
          <span className="ml-auto truncate font-mono">{showSecrets ? c.password : SECRET_MASK}</span>
        </li>
      ))}
    </ul>
  );
}

function FindingList({ findings }: { findings: LootFinding[] }) {
  return (
    <ul className="mt-1 space-y-0.5">
      {findings.map((f) => (
        <li key={f.id} className="flex items-center gap-1.5 text-xs">
          <BugIcon className="size-3 shrink-0 text-muted-foreground" />
          <span className="truncate">{f.name}</span>
          <span className="ml-auto shrink-0 text-muted-foreground capitalize">{f.severity}</span>
        </li>
      ))}
    </ul>
  );
}

function CredentialTable({ creds, showSecrets }: { creds: LootCredential[]; showSecrets: boolean }) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b text-left text-muted-foreground text-xs">
            <th className="py-1 pr-3">Domain</th>
            <th className="py-1 pr-3">Username</th>
            <th className="py-1 pr-3">Password</th>
            <th className="py-1 pr-3">Task</th>
            <th className="py-1">Source</th>
          </tr>
        </thead>
        <tbody>
          {creds.map((c) => (
            <tr key={c.id} className="border-b border-dashed last:border-0">
              <td className="py-1 pr-3">{c.domain}</td>
              <td className="py-1 pr-3">{c.username}</td>
              <td className="py-1 pr-3 font-mono">{showSecrets ? c.password : SECRET_MASK}</td>
              <td className="py-1 pr-3 tabular-nums">#{c.task_id}</td>
              <td className="py-1 text-muted-foreground">{c.source}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function FindingTable({ findings }: { findings: LootFinding[] }) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b text-left text-muted-foreground text-xs">
            <th className="py-1 pr-3">Name</th>
            <th className="py-1 pr-3">Severity</th>
            <th className="py-1 pr-3">Status</th>
            <th className="py-1 pr-3">Task</th>
            <th className="py-1">Summary</th>
          </tr>
        </thead>
        <tbody>
          {findings.map((f) => (
            <tr key={f.id} className="border-b border-dashed last:border-0">
              <td className="py-1 pr-3">{f.name}</td>
              <td className="py-1 pr-3 capitalize">{f.severity}</td>
              <td className="py-1 pr-3">{f.status}</td>
              <td className="py-1 pr-3 tabular-nums">#{f.task_id}</td>
              <td className="py-1 text-muted-foreground">{f.summary}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

interface DumpDialogProps {
  engagementId: number;
  tasks: LootTask[];
  defaultDest: string;
  onCreated: () => void;
  onClose: () => void;
}

// DumpDialog offers every authorized source path (task roots, subfolders and files)
// grouped by owning task; destination is directory-only via browse.
function DumpDialog({ engagementId, tasks, defaultDest, onCreated, onClose }: DumpDialogProps) {
  const taskRoots = tasks.map((t) => ({ path: t.path, label: heuristicLabel(t) || `Task #${t.id}` }));
  const [source, setSource] = useState(taskRoots[0]?.path ?? "");
  const [dest, setDest] = useState(defaultDest);
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<DumpResponse | null>(null);
  const [browsePath, setBrowsePath] = useState("");
  const [browseEntries, setBrowseEntries] = useState<LootFile[] | null>(null);
  const [browseError, setBrowseError] = useState("");
  const browseGen = useRef(0);

  async function browse(path: string) {
    const gen = ++browseGen.current;
    setBrowseError("");
    setBrowseEntries(null);
    try {
      const res = await http<BrowseResponse>(
        `${engagementPath(engagementId)}/loot/browse?path=${encodeURIComponent(path)}`,
      );
      if (browseGen.current !== gen) return; // stale or unmounted
      setBrowsePath(res.path);
      setBrowseEntries(res.entries);
    } catch (e) {
      if (browseGen.current !== gen) return;
      setBrowseError((e as Error).message);
    }
  }

  useEffect(
    () => () => {
      browseGen.current += 1;
    },
    [],
  );

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const res = await http<DumpResponse>(`${engagementPath(engagementId)}/loot/dump`, {
        method: "POST",
        body: JSON.stringify({ source, dest, name: name.trim() }),
      });
      setResult(res);
      toast.success(`Dump created: ${res.path} (${formatSize(res.size)})`);
      onCreated();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // Source options: task roots plus any folder/file under them, grouped per task.
  const sourceGroups = tasks.map((t) => {
    const label = heuristicLabel(t) || `Task #${t.id}`;
    return {
      label,
      roots: [t.path, ...t.files.filter((f) => f.dir).map((f) => f.path)],
      files: t.files.filter((f) => !f.dir).map((f) => f.path),
    };
  });

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Dump data</DialogTitle>
          <DialogDescription>
            Copy a task root, subfolder or file into an engagement dump folder. Default destination is this
            engagement&apos;s dump folder.
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4">
          <div className="space-y-2">
            <label htmlFor="loot-dump-source" className="font-medium text-sm">
              Source
            </label>
            <select
              id="loot-dump-source"
              value={source}
              onChange={(e) => setSource(e.target.value)}
              className="h-9 w-full rounded-md border border-input bg-transparent px-3 text-sm"
              required
            >
              {sourceGroups.map((g) => (
                <optgroup key={g.label} label={g.label}>
                  {g.roots.map((p) => (
                    <option key={`d:${p}`} value={p}>
                      {p}/
                    </option>
                  ))}
                  {g.files.map((p) => (
                    <option key={`f:${p}`} value={p}>
                      {p}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          </div>
          <div className="space-y-2">
            <label htmlFor="loot-dump-dest" className="font-medium text-sm">
              Destination folder
            </label>
            <div className="flex gap-2">
              <Input
                id="loot-dump-dest"
                value={dest}
                onChange={(e) => setDest(e.target.value)}
                className="h-9 min-w-0 flex-1"
                required
              />
              <Button type="button" variant="outline" onClick={() => browse(dest || "")}>
                Browse
              </Button>
            </div>
            {browseEntries !== null && (
              <div className="max-h-40 space-y-0.5 overflow-y-auto rounded-md border p-2">
                {browseEntries.length === 0 && <p className="text-muted-foreground text-xs">Empty.</p>}
                {browseEntries.map((en) =>
                  en.dir ? (
                    <button
                      key={en.path}
                      type="button"
                      onClick={() => {
                        setDest(en.path);
                        void browse(en.path);
                      }}
                      className="flex w-full items-center gap-1.5 rounded px-1 py-0.5 text-left text-xs hover:bg-accent"
                    >
                      <FolderIcon className="size-3.5 shrink-0" />
                      <span className="truncate">{en.name}/</span>
                    </button>
                  ) : (
                    <span
                      key={en.path}
                      className="flex w-full items-center gap-1.5 px-1 py-0.5 text-muted-foreground text-xs"
                    >
                      <FileIcon className="size-3.5 shrink-0" />
                      <span className="truncate">{en.name}</span>
                    </span>
                  ),
                )}
                <div className="flex justify-end pt-1">
                  <button
                    type="button"
                    onClick={() => browse(browsePath.split("/").slice(0, -1).join("/"))}
                    className="text-muted-foreground text-xs hover:text-foreground"
                  >
                    Up
                  </button>
                </div>
              </div>
            )}
            {browseError && (
              <p role="alert" className="text-destructive text-xs">
                {browseError}
              </p>
            )}
          </div>
          <div className="space-y-2">
            <label htmlFor="loot-dump-name" className="font-medium text-sm">
              Name
            </label>
            <Input
              id="loot-dump-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="e.g. postgres-users-dump"
              className="h-9"
              required
            />
          </div>
          {error && (
            <p role="alert" className="text-destructive text-sm">
              {error}
            </p>
          )}
          {result && (
            <p className="text-sm">
              Dumped <span className="font-medium">{result.path}</span>{" "}
              <span className="text-muted-foreground">({formatSize(result.size)})</span>
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {result ? "Close" : "Cancel"}
            </Button>
            {!result && (
              <Button type="submit" disabled={busy || !source}>
                {busy ? "Dumping…" : "Create dump"}
              </Button>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
