"use client";

import { createContext, type ReactNode, useContext, useEffect, useRef, useState } from "react";

import { CheckIcon, ChevronsUpDownIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { ApiError, http } from "@/lib/api";

export interface Engagement {
  id: number;
  name: string;
  description: string;
  company_id?: number | null;
  role: "manager" | "operator" | "viewer";
  status: string;
  // The seeded default engagement for unassigned tasks and chats (admin-only).
  legacy?: boolean;
  starts_on: string | null;
  ends_on: string | null;
  hackerone_handle?: string;
  scope?: {
    source?: string;
    handle?: string;
    fetched_at?: string;
    in_scope?: { identifier: string; asset_type: string; bounty?: boolean }[];
    out_scope?: { identifier: string; asset_type: string; bounty?: boolean }[];
    unsupported?: number;
  };
  rules?: string;
  settings: {
    reporting_metadata?: Record<string, string>;
    default_report_model?: number;
    notifications?: boolean;
    retention_days?: number;
  };
}
const Context = createContext<{
  engagements: Engagement[];
  engagement?: Engagement;
  selectedId: number;
  select: (id: number) => void;
  reload: () => void;
  error: string;
  loading: boolean;
  search: (query: string) => void;
  loadMore: () => void;
  hasMore: boolean;
} | null>(null);
export function EngagementProvider({ children }: { children: ReactNode }) {
  const [engagements, setEngagements] = useState<Engagement[]>([]);
  const [selected, setSelected] = useState(0);
  const [selectedEngagement, setSelectedEngagement] = useState<Engagement>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [revision, setRevision] = useState(0);
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(1);
  const [hasMore, setHasMore] = useState(true);
  const loadingRef = useRef(true);
  // biome-ignore lint/correctness/useExhaustiveDependencies: revision refreshes persisted data after successful mutations.
  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    loadingRef.current = true;
    const params = new URLSearchParams({ limit: "50", page: String(page) });
    if (query.trim()) params.set("q", query.trim());
    void http<Engagement[]>(`/collab/engagements?${params}`, { signal: controller.signal })
      .then((list) => {
        if (controller.signal.aborted) return;
        setEngagements((current) =>
          page === 1 ? list : [...current, ...list.filter((e) => !current.some((x) => x.id === e.id))],
        );
        setHasMore(list.length === 50);
        setError("");
        if (page === 1) {
          setSelected((current) => current || Number(localStorage.getItem("artex_engagement")) || list[0]?.id || 0);
        }
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
        if (!controller.signal.aborted) loadingRef.current = false;
      });
    return () => controller.abort();
  }, [revision, page, query]);
  const search = (value: string) => {
    const next = value.trim();
    setPage(1);
    // Same normalized query (e.g. reselecting with a blank search) must not
    // clear the list; deps would be unchanged and no refetch would follow.
    if (next === query) return;
    setQuery(next);
    setEngagements([]);
  };
  const loadMore = () => {
    if (!loadingRef.current && hasMore) {
      loadingRef.current = true;
      setPage((value) => value + 1);
    }
  };
  const select = (id: number) => {
    setSelected(id);
    const found = engagements.find((e) => e.id === id);
    setSelectedEngagement(found);
    if (id) localStorage.setItem("artex_engagement", String(id));
    else localStorage.removeItem("artex_engagement");
  };
  const engagement =
    selectedEngagement?.id === selected ? selectedEngagement : engagements.find((e) => e.id === selected);
  useEffect(() => {
    const found = engagements.find((item) => item.id === selected);
    if (found) setSelectedEngagement(found);
  }, [engagements, selected]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: reload also refreshes a selection outside the current page.
  useEffect(() => {
    if (!selected) return;
    const controller = new AbortController();
    void http<Engagement>(`/collab/engagements/${selected}`, { signal: controller.signal })
      .then((value) => {
        if (!controller.signal.aborted) setSelectedEngagement(value);
      })
      .catch((cause: Error) => {
        if (controller.signal.aborted) return;
        if (cause instanceof ApiError && cause.status === 404) {
          localStorage.removeItem("artex_engagement");
          setSelectedEngagement(undefined);
          setSelected((current) => (current === selected ? 0 : current));
          setRevision((r) => r + 1);
        } else setError(cause.message);
      });
    return () => controller.abort();
  }, [selected, revision]);
  useEffect(() => {
    if (engagement) localStorage.setItem("artex_engagement", String(engagement.id));
  }, [engagement]);
  return (
    <Context.Provider
      value={{
        engagements,
        engagement,
        selectedId: selected,
        select,
        reload: () => {
          setPage(1);
          setRevision((r) => r + 1);
        },
        error,
        loading,
        search,
        loadMore,
        hasMore,
      }}
    >
      {children}
    </Context.Provider>
  );
}
export function useEngagement() {
  const value = useContext(Context);
  if (!value) throw new Error("EngagementProvider required");
  return value;
}
export function EngagementSelector() {
  const { engagements, engagement, select, loading, error, search, loadMore, hasMore, reload } = useEngagement();
  return (
    <EngagementCombobox
      engagements={engagements}
      engagement={engagement}
      select={select}
      loading={loading}
      search={search}
      loadMore={loadMore}
      hasMore={hasMore}
      error={error}
      retry={reload}
    />
  );
}

function EngagementCombobox({
  engagements,
  engagement,
  select,
  loading,
  search,
  loadMore,
  hasMore,
  error,
  retry,
}: {
  engagements: Engagement[];
  engagement?: Engagement;
  select: (id: number) => void;
  loading: boolean;
  search: (query: string) => void;
  loadMore: () => void;
  hasMore: boolean;
  error: string;
  retry: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const filtered = engagements;
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          className="max-w-64 justify-between"
          aria-label="Current engagement"
          aria-expanded={open}
          aria-haspopup="listbox"
        >
          <span className="truncate">{engagement ? engagement.name : "Select engagement"}</span>
          <ChevronsUpDownIcon className="ml-2 size-3.5 shrink-0 opacity-50" />
        </Button>
      </PopoverTrigger>
      <PopoverContent className="w-80 max-w-[calc(100vw-2rem)] p-0" align="start">
        {error && (
          <div role="alert" className="border-b p-2 text-destructive text-sm">
            {error}{" "}
            <Button variant="ghost" size="sm" onClick={retry}>
              Retry
            </Button>
          </div>
        )}
        <Command shouldFilter={false}>
          <CommandInput
            placeholder="Search engagements…"
            value={query}
            onValueChange={(value) => {
              setQuery(value);
              search(value);
            }}
          />
          <CommandList>
            <CommandEmpty>{loading ? "Loading engagements…" : "No engagements match."}</CommandEmpty>
            <CommandGroup>
              {filtered.map((e) => (
                <CommandItem
                  key={e.id}
                  value={String(e.id)}
                  onSelect={() => {
                    select(e.id);
                    setOpen(false);
                    setQuery("");
                    search("");
                  }}
                >
                  <CheckIcon
                    className={engagement?.id === e.id ? "mr-2 size-4 opacity-100" : "mr-2 size-4 opacity-0"}
                  />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate">{e.name}</span>
                    <span className="block truncate text-muted-foreground text-xs capitalize">
                      {e.status} · {e.role}
                      {e.description ? ` · ${e.description}` : ""}
                    </span>
                  </span>
                </CommandItem>
              ))}
            </CommandGroup>
            {hasMore && (
              <CommandItem onSelect={loadMore} disabled={loading}>
                {loading ? "Loading…" : "Load more engagements"}
              </CommandItem>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
