"use client";

import { useId, useState } from "react";

import { Settings2Icon } from "lucide-react";
import { toast } from "sonner";

import { EngagementSelector, useEngagement } from "@/components/engagement-provider";
import { EngagementSettings } from "@/components/engagement-settings";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useCurrentUser } from "@/hooks/use-current-user";
import { engagementPath, mutation } from "@/lib/collaboration";

export function EngagementManagement({ compact = false }: { compact?: boolean }) {
  const user = useCurrentUser();
  const { engagements, engagement, selectedId, select, reload, search } = useEngagement();
  const [open, setOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const [confirm, setConfirm] = useState<"all" | { id: number; name: string }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const nameId = useId();
  const admin = user.role === "admin";
  if (!admin && engagement?.role !== "manager") return null;

  async function create(form: HTMLFormElement) {
    const fields = new FormData(form);
    setBusy(true);
    setError("");
    try {
      const { id } = await mutation<{ id: number }>("/collab/engagements", "POST", {
        name: String(fields.get("name")).trim(),
        description: String(fields.get("description")).trim(),
      });
      select(id);
      search("");
      reload();
      setCreating(false);
      toast.success("Engagement created");
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function remove() {
    if (!confirm) return;
    const path = confirm === "all" ? "/collab/engagements/empty" : engagementPath(confirm.id);
    setBusy(true);
    setError("");
    try {
      const { removed } = await mutation<{ removed: number[] }>(path, "DELETE");
      if (removed.includes(selectedId)) {
        select(engagements.find((item) => !removed.includes(item.id))?.id ?? 0);
        search("");
      }
      reload();
      setConfirm(undefined);
      if (removed.length === 0) toast.info("No empty engagements to remove");
      else toast.success(`Removed ${removed.length} empty ${removed.length === 1 ? "engagement" : "engagements"}`);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (busy) return;
        setOpen(next);
        if (!next) {
          setCreating(false);
          setConfirm(undefined);
          setError("");
          search("");
        }
      }}
    >
      <DialogTrigger asChild>
        <Button
          type="button"
          size={compact ? "icon-sm" : "sm"}
          variant="outline"
          aria-label="Manage engagements"
          title="Manage engagements"
        >
          <Settings2Icon />
          {!compact && "Manage engagements"}
        </Button>
      </DialogTrigger>
      {open && (
        <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-4xl">
          <DialogHeader>
            <DialogTitle>Manage engagements</DialogTitle>
            <DialogDescription>Manage engagement details, members, and task assignments.</DialogDescription>
          </DialogHeader>
          {admin && !creating && !confirm && (
            <div className="flex flex-wrap items-center gap-2">
              <EngagementSelector />
              <Button
                type="button"
                onClick={() => {
                  setError("");
                  setCreating(true);
                }}
              >
                New engagement
              </Button>
              {engagement && !engagement.legacy && (
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => setConfirm({ id: engagement.id, name: engagement.name })}
                >
                  Remove selected
                </Button>
              )}
              <Button type="button" variant="outline" onClick={() => setConfirm("all")}>
                Remove empty engagements
              </Button>
            </div>
          )}
          {error && (
            <p role="alert" className="text-destructive text-sm">
              {error}
            </p>
          )}
          {admin && confirm && (
            <div className="space-y-3 rounded-md border p-4">
              <p>
                {confirm === "all"
                  ? "Permanently remove all empty engagements?"
                  : `Permanently remove “${confirm.name}”?`}
              </p>
              <p className="text-muted-foreground text-sm">
                Only engagements without tasks, conversations, reports, threads, or Loot archives can be removed.
                General stays available. To retire an engagement with data, set its status to Archived.
              </p>
              <div className="flex gap-2">
                <Button
                  type="button"
                  variant="outline"
                  disabled={busy}
                  onClick={() => {
                    setConfirm(undefined);
                    setError("");
                  }}
                >
                  Cancel
                </Button>
                <Button type="button" variant="destructive" disabled={busy} onClick={() => void remove()}>
                  {busy ? "Removing…" : "Confirm removal"}
                </Button>
              </div>
            </div>
          )}
          {admin && creating && (
            <form
              className="space-y-3"
              onSubmit={(event) => {
                event.preventDefault();
                void create(event.currentTarget);
              }}
            >
              <label htmlFor={nameId} className="block text-sm">
                Name
              </label>
              <Input id={nameId} name="name" required maxLength={200} />
              <label htmlFor={`${nameId}-description`} className="block text-sm">
                Description
              </label>
              <Textarea id={`${nameId}-description`} name="description" rows={3} />
              <div className="flex gap-2">
                <Button
                  type="button"
                  variant="outline"
                  disabled={busy}
                  onClick={() => {
                    setCreating(false);
                    setError("");
                  }}
                >
                  Cancel
                </Button>
                <Button disabled={busy}>{busy ? "Creating…" : "Create engagement"}</Button>
              </div>
            </form>
          )}
          {!confirm && !creating && engagement && (
            <EngagementSettings key={engagement.id} id={engagement.id} editable={engagement.role === "manager"} />
          )}
          {!confirm && !creating && !engagement && selectedId > 0 && <p role="status">Loading engagement…</p>}
        </DialogContent>
      )}
    </Dialog>
  );
}
