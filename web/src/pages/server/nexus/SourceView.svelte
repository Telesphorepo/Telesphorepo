<!--
  One Nexus server, top to bottom: the header (the status and its line, Sync now or Cancel the
  sync, Switch over everything, Delete); every Nexus repository in one pick table, in the order a save sets
  them up (repositories and proxies, then groups with their members, then what this server cannot
  copy), each row with its state after a save (a copied repository: copying or switched over, with
  its rehearsal and moving repositories after its name and its actions at the end: Switch over, Rehearse
  publishing, Move it project by project, Empty it and Delete for a rehearsal, Merge into… for a
  moving repository; a group: waits for its members that still copy, then switched over; a proxy:
  switched over), saved with one button that also starts a sync; past ten rows a search over it
  (a name that holds the text; a group also when one of its members' names does) that hides rows
  but keeps their picks; the
  running or chosen sync with its progress and log; the history of syncs, ten a page; the connection, saved
  from the SaveBar. The parent keys it by id.
-->
<script lang="ts">
  import { untrack } from "svelte";
  import { toast } from "svelte-sonner";
  import { api, ApiError, errorMessage, type NexusMapping, type NexusSourceDetail, type NexusSourceRepo, type NexusSync, type ImportQuestion } from "$lib/api";
  import { Keyset, Resource, type TableSource } from "$lib/load.svelte";
  import { clock, Live } from "$lib/live.svelte";
  import { Draft } from "$lib/unsaved.svelte";
  import { href, navigate, repoPath, repoSettingsPath, router } from "$lib/router.svelte";
  import { auth } from "$lib/auth.svelte";
  import { formats } from "$lib/formats/registry.svelte";
  import { waitForDeletes } from "$lib/deletes";
  import * as DropdownMenu from "$lib/components/ui/dropdown-menu";
  import { buttonVariants } from "$lib/components/ui/button";
  import { formatCount, formatDuration, formatEvery, formatRelative } from "$lib/format";
  import { count, someNames } from "$lib/words";
  import { cn } from "$lib/utils";
  import { Button } from "$lib/components/ui/button";
  import { Checkbox } from "$lib/components/ui/checkbox";
  import { Input } from "$lib/components/ui/input";
  import * as InputGroup from "$lib/components/ui/input-group";
  import * as Select from "$lib/components/ui/select";
  import { Spinner } from "$lib/components/ui/spinner";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import Toolbar from "$lib/components/Toolbar.svelte";
  import Section from "$lib/components/Section.svelte";
  import { Separator } from "$lib/components/ui/separator";
  import FormatIcon from "$lib/components/FormatIcon.svelte";
  import FormPage from "$lib/components/FormPage.svelte";
  import FormSection from "$lib/components/FormSection.svelte";
  import FormGrid from "$lib/components/FormGrid.svelte";
  import FormRow from "$lib/components/FormRow.svelte";
  import DataTable, { type Column } from "$lib/components/DataTable.svelte";
  import Cell from "$lib/components/Cell.svelte";
  import ItemList from "$lib/components/ItemList.svelte";
  import CompactEmpty from "$lib/components/CompactEmpty.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import StatusBadge, { type Tone } from "$lib/components/StatusBadge.svelte";
  import RelativeTime from "$lib/components/RelativeTime.svelte";
  import FileSize from "$lib/components/FileSize.svelte";
  import OptionRow from "$lib/components/OptionRow.svelte";
  import SaveBar from "$lib/components/SaveBar.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import ShortFormDialog from "$lib/components/ShortFormDialog.svelte";
  import FormField from "$lib/components/FormField.svelte";
  import SyncDetail from "./SyncDetail.svelte";
  import { howText, kindText, progressLine, sourceStatus, syncState } from "./words";
  import ArrowRightLeftIcon from "@lucide/svelte/icons/arrow-right-left";
  import RefreshIcon from "@lucide/svelte/icons/refresh-cw";
  import HistoryIcon from "@lucide/svelte/icons/history";
  import SearchIcon from "@lucide/svelte/icons/search";
  import SearchXIcon from "@lucide/svelte/icons/search-x";
  import LockIcon from "@lucide/svelte/icons/lock";
  import EllipsisIcon from "@lucide/svelte/icons/ellipsis";
  import CircleCheckIcon from "@lucide/svelte/icons/circle-check";

  let { id, sync }: { id: number; sync: number | null } = $props();

  const fid = $props.id();
  const path = untrack(() => `/settings/nexus/${id}`);

  const source = new Resource(() => api.nexus.get(id));
  // Ten syncs a page: a sync runs every interval, so the list stays short and "Load more" reads back.
  const syncs = new Keyset((p) => api.nexus.syncs(id, p), 10);
  const settings = new Resource(() => api.settings.get());

  const d = $derived(source.data);
  const mirroring = $derived(d?.state === "mirroring");
  const running = $derived(!!d?.running_sync_id);
  const editable = $derived(mirroring && !running);
  const redirectsOn = $derived(
    Boolean(settings.data?.groups.find((g) => g.id === "nexus_redirects")?.settings.find((s) => s.key === "nexus.redirects")?.value),
  );

  function reloadAll() {
    source.reload();
    syncs.reload();
  }

  // --- the sync on the page: the chosen one, else the running one, else the newest ---
  const latest = $derived(d ? d.running_sync_id || d.last_sync?.id || null : null);
  const shown = $derived(sync ?? latest);
  const filter = $derived(router.query.get("repo") ?? "");
  const filterHref = (repo: string | null) => href(path, { sync: shown ? String(shown) : undefined, repo: repo ?? undefined });

  // The progress of the running sync, from the sync detail, so the status line moves with it.
  let live = $state<NexusSync | null>(null);
  const lastSync = $derived(live && d?.last_sync && live.id === d.last_sync.id ? live : (d?.last_sync ?? null));

  // The clock of the relative times of the status line.
  const now = $derived(clock.now);

  // When the next scheduled sync is due, read the source again (5 s after the time, then every
  // 30 s until it starts), so a sync that starts shows. Reading the source asks Nexus for its
  // repositories, so the page does not refresh it on a short timer.
  new Live({
    while: () => !!d?.next_sync_at && !running,
    every: () => {
      const due = d?.next_sync_at ? Date.parse(d.next_sync_at) - Date.now() : 0;
      return due > 0 ? due + 5000 : 30_000;
    },
    run: async () => {
      await Promise.all([source.fetch(), syncs.fetch()]);
    },
  });

  // --- the repositories to copy: one list, in the order a save sets them up ---
  type Opt = { target: string; anon: boolean; answers: Record<string, string>; user: string; pw: string; members: string[] };
  /** The picked Nexus repositories, groups included (Nexus names are unique across its kinds). */
  let picked = $state(new Set<string>());
  let opts = $state<Record<string, Opt>>({});
  let query = $state("");

  const all = $derived(d?.repos ?? []);
  const byName = $derived(new Map(all.map((r) => [r.name, r])));
  const isGroup = (r: NexusSourceRepo) => r.type === "group";
  /** A copied repository that switched over: it keeps its mapping and cannot be unpicked. */
  const switchedNames = $derived(new Set(all.filter((r) => r.switch_over).map((r) => r.name)));
  /** Repositories and proxies first, then the groups that read them, then what this server cannot copy. */
  const ordered = $derived([
    ...all.filter((r) => r.supported && !isGroup(r)),
    ...all.filter((r) => r.supported && isGroup(r)),
    ...all.filter((r) => !r.supported),
  ]);
  const groupRows = $derived(all.filter((r) => r.supported && isGroup(r)));
  // The search keeps the rows whose Nexus name or name here holds the text, in the same order, and
  // a group whose members' names hold it too. The page has every Nexus repository (one response of
  // GET /api/nexus/sources/{id}), so it filters what it holds and asks nobody.
  const searching = $derived(query.trim().toLowerCase());
  const holds = (name: string) => name.toLowerCase().includes(searching);
  const nexusMembers = (g: NexusSourceRepo) => (g.members_known ? g.members : (opts[g.name]?.members ?? []));
  const shownRows = $derived(
    searching ? ordered.filter((r) => holds(r.name) || (!!r.target && holds(r.target)) || (isGroup(r) && nexusMembers(r).some(holds))) : ordered,
  );
  const shownNames = $derived(new Set(shownRows.map((r) => r.name)));
  /**
   * The pick of the table. While a search hides rows, every pick control (a row, the head checkbox,
   * Select all, Clear, Esc) changes the rows shown only: a hidden row keeps its pick, since the pick
   * is what a save copies.
   */
  function setPicked(v: Set<string>) {
    const next = new Set(v);
    if (searching) for (const n of picked) if (!shownNames.has(n)) next.add(n);
    picked = next;
  }

  // The pick last seen by the effect below, so it knows which groups were just picked.
  let seenPick = new Set<string>();

  function initPicks(s: NexusSourceDetail) {
    picked = new Set(s.repos.filter((r) => r.target).map((r) => r.name));
    seenPick = picked;
    opts = Object.fromEntries(
      s.repos.map((r): [string, Opt] => [
        r.name,
        {
          target: r.target || r.name,
          anon: r.public,
          answers: Object.fromEntries(r.questions.filter((q) => q.default).map((q) => [q.key, q.default!])),
          user: r.remote_username,
          pw: "",
          members: r.members_known ? [] : [...r.target_members],
        },
      ]),
    );
  }

  const isNew = (r: NexusSourceRepo) => !r.target && picked.has(r.name);
  // The questions of the target format (format.Importer Plan): a choice shows in its own column,
  // a secret as a field below the table. Formats name their own questions, so the column takes
  // the label when every choice shares it.
  const choiceOf = (r: NexusSourceRepo) => r.questions.find((q) => q.type === "choice");
  const choiceLabels = $derived(new Set(all.filter((r) => r.supported && !r.target).flatMap((r) => choiceOf(r)?.label ?? [])));
  const choiceLabel = $derived(choiceLabels.size === 1 ? [...choiceLabels][0] : "Options");
  const hasChoice = $derived(choiceLabels.size > 0);

  /** A Nexus repository that a group here can read: a supported repository or proxy. */
  const memberOK = (name: string) => {
    const r = byName.get(name);
    return !!r && r.supported && !isGroup(r);
  };
  /** The repositories here that a group gets: its picked Nexus members (or those chosen by hand), in order. */
  function groupMembers(g: NexusSourceRepo, pick = picked): string[] {
    const names = g.members_known ? g.members : (opts[g.name]?.members ?? []);
    return names.filter((m) => memberOK(m) && pick.has(m));
  }
  /** The repositories that can be members of a group whose members Nexus does not show. */
  const candidates = (g: NexusSourceRepo) => all.filter((r) => memberOK(r.name) && r.target_format === g.target_format);
  const groupPickable = (g: NexusSourceRepo) => g.supported && (g.members_known ? g.members.some(memberOK) : candidates(g).length > 0);
  const pickable = (r: NexusSourceRepo) => !r.switch_over && (isGroup(r) ? groupPickable(r) : r.supported);

  // Picking a group picks its members, since a save sets them up first. A group whose last picked
  // member is unpicked leaves the pick.
  $effect(() => {
    const cur = picked;
    untrack(() => {
      const next = new Set(cur);
      for (const g of groupRows) {
        if (g.members_known && next.has(g.name) && !seenPick.has(g.name)) for (const m of g.members) if (memberOK(m)) next.add(m);
      }
      for (const g of groupRows) if (g.members_known && next.has(g.name) && groupMembers(g, next).length === 0) next.delete(g.name);
      for (const n of switchedNames) next.add(n);
      seenPick = next;
      if (next.size !== cur.size || [...next].some((n) => !cur.has(n))) picked = next;
    });
  });

  const same = (a: string[], b: string[]) => a.length === b.length && a.every((x, i) => x === b[i]);
  const pickedRows = $derived(ordered.filter((r) => r.supported && !r.switch_over && picked.has(r.name)));
  const added = $derived(pickedRows.filter((r) => !r.target));
  // A copied repository that Nexus no longer lists cannot stay in the mapping.
  const removed = $derived(all.filter((r) => r.target && !r.switch_over && !(r.supported && picked.has(r.name))));
  const membersChanged = $derived(groupRows.filter((g) => g.target && picked.has(g.name) && !same(groupMembers(g), g.target_members)));
  const dirty = $derived(added.length > 0 || removed.length > 0 || membersChanged.length > 0);

  /** What Nexus changed in the members of a group that this server copies already. */
  function nexusChange(g: NexusSourceRepo): string {
    if (!g.target || !g.members_known) return "";
    const plus = g.members.filter((m) => !g.target_members.includes(m));
    const minus = g.target_members.filter((m) => !g.members.includes(m));
    const parts = [];
    if (plus.length) parts.push(`added ${someNames(plus)}`);
    if (minus.length) parts.push(`removed ${someNames(minus)}`);
    if (parts.length) return `Nexus ${parts.join(" and ")}.`;
    return same(g.members, g.target_members) ? "" : "Nexus has the members in another order.";
  }

  /** The words after a row's name: why it cannot be copied, the remote of a proxy, the members of a group. */
  function noteOf(r: NexusSourceRepo): { text: string; warn?: boolean } {
    if (!r.supported) return { text: r.reason || "This server cannot copy it." };
    if (r.type === "proxy") return { text: r.remote_url };
    if (!isGroup(r)) return { text: "" };
    if (!mirroring) return { text: r.target_members.length ? `Reads ${someNames(r.target_members)}` : "" };
    const changed = nexusChange(r);
    if (changed && picked.has(r.name)) return { text: changed, warn: true };
    if (!r.members_known) {
      const mine = groupMembers(r);
      return { text: picked.has(r.name) && mine.length ? `Reads ${someNames(mine)}` : "Nexus does not show its members" };
    }
    if (r.members.length === 0) return { text: "Has no members" };
    if (!picked.has(r.name)) return { text: `Reads ${someNames(r.members)}` };
    const mine = groupMembers(r);
    const out = r.members.filter((m) => !mine.includes(m));
    return { text: `Reads ${someNames(mine)}${out.length ? `; leaves out ${someNames(out)}` : ""}` };
  }

  /** The state of a row after a save, or null for a row that is not copied. */
  function stateOf(r: NexusSourceRepo): { word: string; tone: Tone; title: string } | null {
    if (r.target && r.switch_over) return { word: "Switched over", tone: "success", title: `Uploads go to ${r.target} on this server.` };
    if (mirroring && r.target && !(r.supported && picked.has(r.name))) return { word: "Stops copying", tone: "warning", title: `Saving stops copying it. ${r.target} keeps its files.` };
    if (mirroring && r.target && isGroup(r) && !same(groupMembers(r), r.target_members))
      return { word: "Members change", tone: "warning", title: `Saving sets the members of ${r.target}.` };
    if (r.target && copiesFiles(r) && r.offline)
      return { word: "Offline in Nexus", tone: "neutral", title: `Syncs skip it while Nexus has it offline. Switch it over to take uploads in ${r.target}.` };
    if (r.target && copiesFiles(r)) return { word: "Copying", tone: "info", title: `Copies into ${r.target} until it switches over` };
    // A group has no files of its own: it has switched over once every member that copies has.
    if (r.target && isGroup(r)) {
      const waiting = r.target_members.filter((m) => all.some((x) => x.name === m && copiesFiles(x) && !x.switch_over));
      if (waiting.length) return { word: `Waits for ${count(waiting.length, "member", "members")}`, tone: "info", title: `Switches over with ${someNames(waiting)}` };
      return { word: "Switched over", tone: "success", title: `${r.target} reads its members on this server.` };
    }
    // A proxy has nothing to copy: it serves from this server already.
    if (r.target) return { word: "Switched over", tone: "success", title: `${r.target} serves from this server.` };
    if (!r.supported || !picked.has(r.name)) return null;
    const what = isGroup(r) ? "group" : r.type === "proxy" ? "proxy" : "repository";
    return { word: `New ${what}`, tone: "info", title: `Saving creates this ${what} here.` };
  }

  /** What the one button does, in a sentence. */
  const saveWhat = $derived.by(() => {
    const parts: string[] = [];
    if (added.length) parts.push(`creates ${count(added.length, "repository", "repositories")} here`);
    if (membersChanged.length) parts.push(`sets the members of ${count(membersChanged.length, "group", "groups")}`);
    if (removed.length) parts.push(`stops copying ${count(removed.length, "repository", "repositories")}`);
    if (!parts.length) return "";
    if (pickedRows.length) parts.push("starts a sync");
    return `Saving ${someNames(parts)}.`;
  });

  const nameRE = /^[a-z0-9][a-z0-9._-]{0,63}$/;
  const problem = $derived.by(() => {
    for (const r of added) {
      const t = opts[r.name]?.target.trim() ?? "";
      if (!t) return `Enter the name here of ${r.name}.`;
      if (!nameRE.test(t)) return `Change the name here of ${r.name}: use lowercase letters, digits, dots, dashes and underscores.`;
    }
    const seen = new Set<string>();
    for (const r of pickedRows) {
      const t = r.target || (opts[r.name]?.target.trim() ?? "");
      if (seen.has(t)) return `Two repositories have the name ${t} here. Give one of them another name.`;
      seen.add(t);
    }
    for (const g of groupRows) if (picked.has(g.name) && !g.members_known && groupMembers(g).length === 0) return `Choose the members of ${g.name}.`;
    return "";
  });

  // A question with show_when is asked only while the other question has that answer.
  function asked(q: ImportQuestion, answers: Record<string, string>): boolean {
    return !q.show_when || answers[q.show_when.key] === q.show_when.value;
  }

  const saveLabel = $derived(added.length > 0 ? `Copy ${count(pickedRows.length, "repository", "repositories")}` : "Save");

  function mapping(r: NexusSourceRepo): NexusMapping {
    const o = opts[r.name];
    const create = !r.target;
    const m: NexusMapping = { source_repo: r.name, target: r.target || o.target.trim(), create, anonymous_read: o.anon };
    // A question that is not asked now (show_when) sends no answer, so a hidden field cannot change the save.
    if (create && r.questions.length) m.answers = Object.fromEntries(r.questions.filter((q) => asked(q, o.answers) && o.answers[q.key] !== undefined).map((q) => [q.key, o.answers[q.key]]));
    if (create && r.type === "proxy" && r.remote_username && o.pw) {
      m.remote_username = o.user.trim();
      m.remote_password = o.pw;
    }
    if (r.type === "group" && !r.members_known) m.members = groupMembers(r);
    return m;
  }

  function setPublic(names: Set<string>, pub: boolean) {
    for (const n of names) {
      const r = all.find((x) => x.name === n);
      if (r && !r.target && opts[n]) opts[n].anon = pub;
    }
  }

  let saving = $state(false);
  let saveError = $state("");
  let stopOpen = $state(false);

  async function saveRepos() {
    const maps = pickedRows.map(mapping);
    const next = await api.nexus.setRepos(id, maps);
    source.data = next;
    initPicks(next);
    live = null;
    syncs.reload();
    navigate(path, { replace: true });
    toast.success(next.running_sync_id ? `Started a sync of ${count(maps.length, "repository", "repositories")}` : "Saved the repositories to copy");
  }

  function startSave() {
    if (removed.length > 0) {
      stopOpen = true;
      return;
    }
    saving = true;
    saveError = "";
    saveRepos()
      .catch((e) => (saveError = errorMessage(e)))
      .finally(() => (saving = false));
  }

  // --- the members of a group that Nexus does not show ---
  let membersOpen = $state(false);
  let membersOf = $state<NexusSourceRepo | null>(null);
  let membersPick = $state<string[]>([]);
  function chooseMembers(g: NexusSourceRepo) {
    membersOf = g;
    membersPick = groupMembers(g);
    membersOpen = true;
  }
  function keepMembers() {
    const g = membersOf;
    if (!g || !opts[g.name]) return;
    const chosen = candidates(g)
      .map((r) => r.name)
      .filter((n) => membersPick.includes(n));
    opts[g.name].members = chosen;
    picked = new Set([...picked, ...chosen]);
  }

  // --- the connection & sync schedule ---
  const schedulePresets = [
    { value: "0", label: "Manual only" },
    { value: "300", label: "Every 5 minutes" },
    { value: "900", label: "Every 15 minutes" },
    { value: "1800", label: "Every 30 minutes" },
    { value: "3600", label: "Every hour" },
    { value: "21600", label: "Every 6 hours" },
    { value: "86400", label: "Every 24 hours" },
    { value: "custom", label: "Custom (minutes)" },
  ];
  const presetValues = new Set(schedulePresets.filter((p) => p.value !== "custom").map((p) => p.value));
  const scheduleFromSeconds = (sec: number) => {
    const key = String(sec);
    if (presetValues.has(key)) return { schedule: key, custom_minutes: String(Math.max(1, Math.round((sec || 900) / 60))) };
    return { schedule: "custom", custom_minutes: String(Math.max(1, Math.round(sec / 60))) };
  };
  const secondsFromSchedule = (c: { schedule: string; custom_minutes: string }): number => {
    if (c.schedule !== "custom") return Number(c.schedule);
    const mins = Number(c.custom_minutes);
    if (!Number.isFinite(mins) || !Number.isInteger(mins) || mins < 1) return -1;
    return mins * 60;
  };

  type Conn = { base_url: string; username: string; password: string; schedule: string; custom_minutes: string };
  let draft = $state<Draft<Conn> | null>(null);
  let inited = false;
  let wasMirroring = false;
  $effect(() => {
    const data = source.data;
    if (!data) return;
    untrack(() => {
      if (wasMirroring && data.state === "cut_over") {
        toast.success(`Switched over from ${data.name}`, {
          description: "Every repository now runs on this server, and the saved Nexus password has been deleted.",
        });
      }
      wasMirroring = data.state === "mirroring";
      if (!inited || !dirty || data.running_sync_id) initPicks(data);
      inited = true;
      if (!draft || draft.count === 0) {
        draft = new Draft({ base_url: data.base_url, username: "", password: "", ...scheduleFromSeconds(data.sync_interval) });
      }
    });
  });

  async function saveConnection() {
    if (!draft || !d) return;
    const v = draft.value;
    const was = draft.saved;
    if ((v.username === "") !== (v.password === "")) throw new Error("Enter both the username and the password, or neither to keep the saved ones.");
    const nextSec = secondsFromSchedule(v);
    if (nextSec < 0) throw new Error("Enter a whole number of minutes (at least 1).");
    const prevSec = secondsFromSchedule(was);
    await api.nexus.update(id, {
      base_url: v.base_url.trim() !== was.base_url ? v.base_url.trim() : undefined,
      username: v.username || undefined,
      password: v.password || undefined,
      sync_interval: nextSec !== prevSec ? nextSec : undefined,
    });
    draft.commit({ base_url: v.base_url.trim(), username: "", password: "", ...scheduleFromSeconds(nextSec) });
    toast.success(`Saved ${d.name}`);
    source.reload();
  }

  // --- the actions of the header ---
  let syncBusy = $state(false);
  let actionError = $state("");
  async function syncNow() {
    syncBusy = true;
    actionError = "";
    try {
      await api.nexus.sync(id);
      toast.success("Started a sync");
      live = null;
      navigate(path, { replace: true });
      reloadAll();
    } catch (err) {
      actionError = errorMessage(err);
    } finally {
      syncBusy = false;
    }
  }

  let cancelOpen = $state(false);
  async function cancelSync() {
    if (!d?.running_sync_id) return;
    await api.nexus.cancelSync(d.running_sync_id);
    toast.success("Cancelled the sync");
    reloadAll();
  }

  let switchOpen = $state(false);
  async function switchOver() {
    const s = await api.nexus.cutOver(id);
    toast.success("Started the switch-over");
    navigate(path, { query: { sync: String(s.id) }, replace: true });
    reloadAll();
  }

  let deleteOpen = $state(false);
  function askDelete() {
    if (running) toast.info("Cancel the sync first.");
    else deleteOpen = true;
  }
  async function remove() {
    await api.nexus.delete(id);
    toast.success(`Deleted the Nexus server ${d?.name ?? ""}`);
    navigate("/settings/nexus", { force: true });
  }

  // --- one copied repository: its switch-over and its rehearsal repositories ---
  /** A copied repository of files (not a proxy or a group): it copies until it switches over. */
  function copiesFiles(r: NexusSourceRepo): boolean {
    return !!r.target && r.type !== "proxy" && r.type !== "group";
  }
  /** The Nexus repositories that copy into the same repository here: a switch-over takes them together. */
  const sharing = (r: NexusSourceRepo) => all.filter((x) => x.target === r.target && copiesFiles(x) && !x.switch_over).map((x) => x.name);
  /** The repositories that still copy but that Nexus has offline: syncs skip them. */
  const offlineCopying = $derived(all.filter((r) => copiesFiles(r) && !r.switch_over && r.offline).map((r) => r.name));

  // A merge deletes and renames a repository, so it needs All repositories too.
  const canMerge = $derived(auth.can("nexus.manage") && auth.allRepos());

  // --- Move it project by project: a new repository, and the group <target>-all of both when the format has groups ---
  let moveOpen = $state(false);
  let moveOf = $state<NexusSourceRepo | null>(null);
  let moveName = $state("");
  let moveGroup = $state(true);
  const groupsOf = (r: NexusSourceRepo) => !!formats.get(r.target_format)?.kinds.includes("group");
  function askMove(r: NexusSourceRepo) {
    moveOf = r;
    moveName = `${r.target}-new`;
    moveGroup = groupsOf(r);
    moveOpen = true;
  }
  async function move() {
    const r = moveOf;
    if (!r) return;
    const made = await api.nexus.move(id, r.name, { name: moveName.trim(), group: moveGroup && groupsOf(r) });
    toast.success(made.group ? `Created ${made.name} and ${made.group}` : `Created ${made.name}`, {
      description: `Projects publish to ${made.name} one by one${made.group ? `; builds read ${made.group}` : ""}.`,
      action: { label: "Open", onClick: () => navigate(repoPath(made.name)) },
    });
    source.reload();
  }

  type Act = { kind: "switch" | "rehearse"; r: NexusSourceRepo } | { kind: "empty" | "delete"; r: NexusSourceRepo; reh: string };
  let act = $state<Act | null>(null);
  let actOpen = $state(false);
  function ask(a: Act) {
    act = a;
    actOpen = true;
  }

  async function switchOne(r: NexusSourceRepo) {
    const s = await api.nexus.switchOver(id, r.name);
    toast.success(`Started the switch-over of ${r.target}`);
    live = null;
    navigate(path, { query: { sync: String(s.id) }, replace: true });
    reloadAll();
  }

  async function rehearse(r: NexusSourceRepo) {
    try {
      const made = await api.nexus.rehearse(id, r.name);
      toast.success(`Created ${made.name}`, { action: { label: "Open", onClick: () => navigate(repoPath(made.name)) } });
    } catch (e) {
      // The name is taken by the rehearsal of this repository already: offer it.
      const p = e instanceof ApiError ? (e.problem as { repo?: unknown; rehearsal?: unknown } | undefined) : undefined;
      if (!(p?.rehearsal === true && typeof p.repo === "string")) throw e;
      const name = p.repo;
      toast.info(`${name} rehearses ${r.target} already`, { action: { label: "Open", onClick: () => navigate(repoPath(name)) } });
    }
    source.reload();
  }

  async function emptyOne(reh: string) {
    await api.nexus.emptyRehearsal(reh);
    toast.success(`Emptying ${reh}`, { description: "Its settings, CI pipelines and who can publish stay." });
  }

  async function deleteOne(reh: string) {
    await api.repos.delete([reh]);
    actOpen = false;
    await waitForDeletes([reh]);
    toast.success(`Deleted the repository ${reh}`);
    source.reload();
  }

  /** The confirm of the chosen action: its title, what it does, and the action. */
  const actDialog = $derived.by(() => {
    const a = act;
    if (!a || !d) return null;
    const t = a.r.target;
    switch (a.kind) {
      case "switch": {
        const names = sharing(a.r);
        const last = d.copying <= names.length;
        const offline = names.filter((n) => byName.get(n)?.offline);
        const online = names.filter((n) => !offline.includes(n));
        return {
          title: `Switch over ${t}?`,
          label: "Run the final sync and switch over",
          destructive: true,
          changes: [
            `Make sure every build that publishes to ${t} publishes to this server before you continue`,
            ...(online.length ? [`Runs a final sync of ${someNames(online)} into ${t}`] : []),
            ...(offline.length ? [`Copies nothing more from ${someNames(offline)}: Nexus has it offline, so files added there after the last sync stay there`] : []),
            `Allows uploads to ${t} on this server`,
            `Stops copying ${t} from Nexus, for good`,
            "Keeps files here that were deleted in Nexus",
            last
              ? "Finishes the switch-over from this Nexus server, and deletes its saved password"
              : d.copying - names.length === 1 ? "Keeps copying the other repository from Nexus" : `Keeps copying the other ${formatCount(d.copying - names.length)} repositories from Nexus`,
          ],
          run: () => switchOne(a.r),
        };
      }
      case "rehearse":
        return {
          title: `Rehearse publishing to ${t}?`,
          label: `Create ${t}-rehearsal`,
          destructive: false,
          changes: [
            `Creates the private repository ${t}-rehearsal with the format settings of ${t}`,
            `Lets the people who publish to ${t} publish to it`,
            `Changes nothing in ${t}, which keeps copying from Nexus`,
          ],
          run: () => rehearse(a.r),
        };
      case "empty":
        return {
          title: `Empty ${a.reh}?`,
          label: `Empty ${a.reh}`,
          destructive: true,
          changes: [`Deletes every file of ${a.reh}`, "Keeps its settings, its CI pipelines and who can publish", `Changes nothing in ${t}`],
          run: () => emptyOne(a.reh),
        };
      case "delete":
        return {
          title: `Delete the repository ${a.reh}?`,
          label: "Delete repository",
          destructive: true,
          type: a.reh,
          changes: [`Deletes ${a.reh} with every file, its settings and who can publish`, `Changes nothing in ${t}`],
          run: () => deleteOne(a.reh),
        };
    }
  });

  /** The line next to the status badge. */
  const statusLine = $derived.by(() => {
    if (!d) return "";
    const s = lastSync;
    switch (d.status) {
      case "no_repos":
        return "Pick the Nexus repositories to copy.";
      case "syncing":
        return s ? progressLine(s) : "Copying.";
      case "up_to_date": {
        let line = s?.finished_at ? `Checked ${formatRelative(s.finished_at, Math.max(now, Date.parse(s.finished_at)))}, ${count(s.imported, "new file", "new files")}.` : "";
        if (d.next_sync_at) line += ` Next check ${new Date(d.next_sync_at).getTime() > now ? formatRelative(d.next_sync_at, now) : "soon"}.`;
        return line.trim();
      }
      case "failed":
        return d.last_error;
      case "cut_over":
        return "Uploads go to this server.";
    }
  });

  const lastFailed = $derived(d?.last_sync?.failed ?? 0);
  const syncHref = (s: NexusSync) => href(path, { sync: String(s.id) });
  const tookText = (s: NexusSync) => (s.finished_at ? formatDuration(new Date(s.finished_at).getTime() - new Date(s.started_at).getTime()) : "");
  const quietDanger = "hover:bg-destructive/10 hover:text-destructive";
  const link = "rounded-sm text-link underline-offset-4 hover:underline";

  const repoSource: TableSource<NexusSourceRepo> = {
    get items() {
      return shownRows;
    },
    get loading() {
      return source.loading && !source.data;
    },
    error: "",
  };
  const hasRowActions = $derived(
    mirroring || all.some((r) => copiesFiles(r) && (r.rehearsals.length > 0 || r.moving.length > 0)),
  );
  const repoColumns = $derived<Column[]>([
    { label: "Nexus repository", grow: true },
    { label: "Kind", hideOnPhone: true },
    { label: "State" },
    { label: "Name here" },
    ...(mirroring ? [{ label: "Who can download", hideOnPhone: true }] : []),
    ...(hasChoice ? [{ label: choiceLabel, hideOnPhone: true }] : []),
    ...(hasRowActions ? [{ label: "", srLabel: "Actions", align: "right" as const }] : []),
  ]);
</script>

{#snippet lockIcon()}<LockIcon class="size-4 text-muted-foreground" />{/snippet}

{#snippet who(r: NexusSourceRepo, o: Opt)}
  <Select.Root type="single" value={o.anon ? "anyone" : "access"} onValueChange={(v) => (o.anon = v === "anyone")}>
    <Select.Trigger size="sm" class="w-36" aria-label="Who can download {r.name}" icon={o.anon ? undefined : lockIcon}>
      <span class="truncate">{o.anon ? "Public" : "Private"}</span>
    </Select.Trigger>
    <Select.Content>
      <Select.Item value="anyone" label="Public" inset />
      <Select.Item value="access" label="Private" icon={lockIcon} />
    </Select.Content>
  </Select.Root>
{/snippet}

{#snippet bulk()}
  {#if editable}<Button variant="outline" size="sm" onclick={() => setPublic(picked, true)}>Make public</Button>
  <Button variant="outline" size="sm" onclick={() => setPublic(picked, false)}>Make private</Button>{/if}
{/snippet}

{#snippet repoRow(r: NexusSourceRepo)}
  {@const o = opts[r.name]}
  {@const note = noteOf(r)}
  {@const st = stateOf(r)}
  <Cell grow>
    <span class="flex min-w-0 items-baseline gap-2">
      <span class={cn("shrink-0", r.supported ? "font-medium" : "text-muted-foreground")}>{r.name}</span>
      {#if note.text}
        <span class={cn("min-w-0 truncate", note.warn ? "text-warning" : "text-muted-foreground")} title={note.text}>{note.text}</span>
      {/if}
      {#if editable && isGroup(r) && !r.members_known && picked.has(r.name)}
        <button type="button" class={cn(link, "shrink-0 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50")} onclick={() => chooseMembers(r)}>
          {groupMembers(r).length ? "Change members" : "Choose members"}
        </button>
      {/if}
    </span>
  </Cell>
  <Cell hideOnPhone muted>
    <span class="flex items-center gap-2 whitespace-nowrap">
      <FormatIcon format={r.target_format} />
      {kindText(r.format, r.type)}
    </span>
  </Cell>
  <Cell>
    {#if st}
      <span class="flex items-center gap-2 whitespace-nowrap">
        <StatusBadge tone={st.tone} title={st.title}>{st.word}</StatusBadge>
        {#if r.switch_over && r.switch_over.failed > 0}
          <a class={cn(link, "text-meta")} href={href(path, { sync: String(r.switch_over.sync_id) })} title="The files the final sync did not copy">
            {formatCount(r.switch_over.failed)} not copied
          </a>
        {/if}
      </span>
    {:else if r.supported}
      <span class="text-muted-foreground">Not copied</span>
    {/if}
  </Cell>
  <Cell>
    {#if r.target}
      <span class="flex min-w-0 items-baseline gap-2">
        <a class={cn(link, "shrink-0", removed.includes(r) && "text-muted-foreground line-through")} href={href(repoSettingsPath(r.target))}>{r.target}</a>
        {#each r.rehearsals as reh (reh)}
          <a class={cn(link, "min-w-0 truncate text-muted-foreground")} href={href(repoPath(reh))} title={reh}>rehearsal</a>
        {/each}
        {#each r.moving as mv (mv)}
          <a class={cn(link, "min-w-0 truncate text-muted-foreground")} href={href(repoPath(mv))} title="Projects move to {mv}">moving</a>
        {/each}
        {#if r.merge_id && canMerge}
          <a class={cn(link, "min-w-0 truncate")} href={href(`/settings/nexus/merges/${r.merge_id}`)}>merge</a>
        {/if}
      </span>
    {:else if o && isNew(r)}
      {#if editable}
        <Input class="h-8 w-48 max-sm:w-36" aria-label="Name here for {r.name}" autocomplete="off" spellcheck={false} bind:value={o.target} />
      {:else}
        {o.target}
      {/if}
    {/if}
  </Cell>
  {#if mirroring}
    <Cell hideOnPhone>
      {#if editable && o && isNew(r)}{@render who(r, o)}{/if}
    </Cell>
  {/if}
  {#if hasChoice}
    {@const q = choiceOf(r)}
    <Cell hideOnPhone>
      {#if editable && o && isNew(r) && q}
        {@const chosen = q.options?.find((x) => x.value === o.answers[q.key])}
        <Select.Root type="single" value={o.answers[q.key] ?? ""} onValueChange={(v) => (o.answers[q.key] = v)}>
          <Select.Trigger size="sm" class="w-48" aria-label="{q.label} of {r.name}">
            <span class="truncate">{chosen?.label ?? "Choose"}</span>
          </Select.Trigger>
          <Select.Content>
            {#each q.options ?? [] as x (x.value)}
              <Select.Item value={x.value} label={x.label} />
            {/each}
          </Select.Content>
        </Select.Root>
      {/if}
    </Cell>
  {/if}
  {#if hasRowActions}
    <Cell actions>
      {#if copiesFiles(r) && !removed.includes(r) && ((mirroring && !r.switch_over) || r.rehearsals.length > 0 || r.moving.length > 0)}
        <DropdownMenu.Root>
          <DropdownMenu.Trigger class={buttonVariants({ variant: "ghost", size: "icon-sm" })} aria-label="Actions for {r.target}"><EllipsisIcon /></DropdownMenu.Trigger>
          <DropdownMenu.Content align="end" class="min-w-56">
            {#if mirroring && !r.switch_over}
              <DropdownMenu.Item disabled={running || !!r.merge_id} onSelect={() => ask({ kind: "switch", r })}>Switch over{running ? " (when the sync ends)" : ""}</DropdownMenu.Item>
              {#if r.rehearsals.length === 0}
                <DropdownMenu.Item onSelect={() => ask({ kind: "rehearse", r })}>Rehearse publishing</DropdownMenu.Item>
              {/if}
              {#if r.moving.length === 0}
                <DropdownMenu.Item onSelect={() => askMove(r)}>Move it project by project</DropdownMenu.Item>
              {/if}
            {/if}
            {#each r.moving as mv (mv)}
              <DropdownMenu.Separator />
              <DropdownMenu.Label class="text-xs font-normal text-muted-foreground">Projects move to {mv}</DropdownMenu.Label>
              <DropdownMenu.Item onSelect={() => navigate(repoPath(mv))}>Open it</DropdownMenu.Item>
              {#if !canMerge}
                <DropdownMenu.Label class="text-xs font-normal text-muted-foreground">A merge needs All repositories too</DropdownMenu.Label>
              {:else if r.merge_id}
                <DropdownMenu.Item onSelect={() => navigate(`/settings/nexus/merges/${r.merge_id}`)}>Open the merge</DropdownMenu.Item>
              {:else}
                <DropdownMenu.Item onSelect={() => navigate("/settings/nexus/merge", { query: { from: mv, into: r.target } })}>Merge into {r.target}…</DropdownMenu.Item>
              {/if}
            {/each}
            {#each r.rehearsals as reh (reh)}
              <DropdownMenu.Separator />
              <DropdownMenu.Label class="text-xs font-normal text-muted-foreground">Rehearsal: {reh}</DropdownMenu.Label>
              <DropdownMenu.Item onSelect={() => navigate(repoPath(reh))}>Open it</DropdownMenu.Item>
              <DropdownMenu.Item variant="destructive" onSelect={() => ask({ kind: "empty", r, reh })}>Empty it</DropdownMenu.Item>
              {#if auth.can("repositories.all")}
                <DropdownMenu.Item variant="destructive" onSelect={() => ask({ kind: "delete", r, reh })}>Delete it</DropdownMenu.Item>
              {/if}
            {/each}
          </DropdownMenu.Content>
        </DropdownMenu.Root>
      {/if}
    </Cell>
  {/if}
{/snippet}

{#snippet repoFooter()}
  {#if running}
    <p class="text-meta text-muted-foreground">You can change the repositories when this sync ends.</p>
  {:else}
    <Button disabled={!dirty || !!problem || saving} onclick={startSave}>
      {#if saving}<Spinner />{/if}
      {saveLabel}
    </Button>
    {#if dirty && problem}
      <p class="text-meta text-warning">{problem}</p>
    {:else if saveWhat}
      <p class="text-meta text-muted-foreground">{saveWhat}</p>
    {/if}
    {#if saveError}<ErrorState inline error={saveError} />{/if}
  {/if}
{/snippet}

{#if source.loading && !d}
  <PageHeader title="Nexus server" description="A Nexus server whose repositories this server copies." />
  <Loading rows={6} />
{:else if source.error && !d}
  <PageHeader title="Nexus server" description="A Nexus server whose repositories this server copies." />
  <ErrorState error={source.error} title="The Nexus server did not load" onRetry={source.reload} />
{:else if d && draft}
  {@const v = draft.value}
  <PageHeader title={d.name} description={d.base_url}>
    {#snippet meta()}
      <StatusBadge tone={sourceStatus[d.status].tone}>{sourceStatus[d.status].word}</StatusBadge>
      {#if statusLine}
        <span class={cn("text-meta tabular-nums", d.status === "failed" ? "text-destructive" : "text-muted-foreground")}>{statusLine}</span>
      {/if}
    {/snippet}
    {#snippet actions()}
      {#if mirroring}
        {#if running}
          <Button variant="outline" onclick={() => (cancelOpen = true)}>Cancel the sync</Button>
        {:else}
          <Button variant="outline" disabled={syncBusy || d.repo_count === 0} onclick={syncNow}>
            {#if syncBusy}<Spinner />{:else}<RefreshIcon />{/if}
            Sync now
          </Button>
        {/if}
        <Button variant="outline" disabled={running || d.repo_count === 0} onclick={() => (switchOpen = true)}>Switch over everything</Button>
      {/if}
      <Button variant="ghost" class={quietDanger} aria-disabled={running} title={running ? "Cancel the sync first" : undefined} onclick={askDelete}>Delete</Button>
    {/snippet}
  </PageHeader>

  {#if actionError}<div class="mb-6"><ErrorState inline error="The sync did not start: {actionError}" /></div>{/if}

  {#if !mirroring}
    <div class="mb-8 flex items-start gap-4 rounded-lg border border-success/30 bg-success/8 p-5">
      <CircleCheckIcon class="mt-0.5 size-6 shrink-0 text-success" />
      <div class="min-w-0 space-y-2">
        <h2 class="text-base font-medium text-foreground">Switched over from {d.name}</h2>
        <p class="text-sm text-pretty text-muted-foreground">
          All {count(d.repo_count, "repository", "repositories")} now run independently on this server and take uploads here. The saved Nexus password has been deleted.
        </p>
        {#if d.cutover_failed > 0}
          <p class="text-sm text-pretty text-warning">
            {count(d.cutover_failed, "file", "files")} failed in the final sync and {d.cutover_failed === 1 ? "is" : "are"} not on this server.
            <a class={link} href={href(path, { sync: String(d.cutover_sync_id) })}>Show {d.cutover_failed === 1 ? "it" : "them"}</a>
          </p>
        {/if}
        {#if settings.data}
          <p class="text-sm text-pretty text-muted-foreground">
            {#if redirectsOn}
              Nexus URL redirects are on: builds still downloading from <code class="font-mono text-xs">/repository/&lt;name&gt;/…</code> keep working.
              <a class={link} href={href("/settings/domains")}>Manage in Domains</a>
            {:else}
              Still have builds downloading from <code class="font-mono text-xs">/repository/&lt;name&gt;/…</code>?
              <a class={link} href={href("/settings/domains")}>Turn on Nexus URL redirects in Domains</a> to keep serving those downloads indefinitely while clients update.
            {/if}
          </p>
        {/if}
        <p class="text-meta text-pretty text-muted-foreground">
          You can keep this page for its sync history or delete it whenever you are ready — your repositories and redirects are unaffected.
        </p>
      </div>
    </div>
  {/if}

  <Section
    title={mirroring ? "Repositories to copy" : "Switched-over repositories"}
    description={mirroring
      ? "Repositories and proxies are set up first, then the groups that read them. Picking a group picks its members."
      : "These repositories now run independently on this server."}
    footer={mirroring ? repoFooter : undefined}
  >
    {#if d.nexus_error}
      <div class="mb-4"><ErrorState inline error="Nexus did not list its repositories, so this shows only the copied ones: {d.nexus_error}" /></div>
    {/if}
    {#if ordered.length > 10 || query}
      <Toolbar>
        <InputGroup.Root class="sm:w-72">
          <InputGroup.Addon><SearchIcon /></InputGroup.Addon>
          <!-- Enter does nothing more: the rows follow every key. -->
          <InputGroup.Input
            bind:value={query}
            type="search"
            autocomplete="off"
            spellcheck={false}
            placeholder="Search by name"
            aria-label="Search the Nexus repositories by name"
            onkeydown={(e: KeyboardEvent) => e.key === "Enter" && e.preventDefault()}
          />
        </InputGroup.Root>
        {#snippet end()}
          {#if searching}
            <p class="text-meta text-muted-foreground tabular-nums" aria-live="polite">{formatCount(shownRows.length)} of {count(ordered.length, "repository", "repositories")}</p>
          {/if}
        {/snippet}
      </Toolbar>
    {/if}
    <DataTable
      source={repoSource}
      caption="Nexus repositories, proxies and groups, in the order a save sets them up"
      key={(r) => r.name}
      columns={repoColumns}
      bind:picked={() => picked, setPicked}
      {pickable}
      pickLabel={(r) => r.name}
      bulk={mirroring ? bulk : undefined}
      pickOff={!editable}
      pickOnRow
      selectAllLabel="Select all supported"
    >
      {#snippet row(r)}{@render repoRow(r)}{/snippet}
      {#snippet empty()}
        {#if searching}
          <CompactEmpty icon={SearchXIcon} text="No Nexus repository's name holds “{query.trim()}”." />
        {:else}
          <CompactEmpty icon={ArrowRightLeftIcon} text="Nexus lists no repositories. Check the permissions of the account on the Nexus server." />
        {/if}
      {/snippet}
    </DataTable>

    {#if editable}
      {@const fresh = pickedRows.filter((r) => isNew(r))}
      {@const secrets = fresh.flatMap((r) => r.questions.filter((q) => q.type === "secret" && asked(q, opts[r.name].answers)).map((q) => ({ r, q })))}
      {@const notes = fresh.filter((r) => typeof r.facts.note === "string")}
      {@const remotes = fresh.filter((r) => r.type === "proxy" && r.remote_username)}
      {#if secrets.length || remotes.length || notes.length}
        <Separator class="my-6" />
        <h3 class="text-label">What Nexus does not give</h3>
        {#if secrets.length || remotes.length}
          <div class="mt-4">
            <FormGrid>
              {#each secrets as { r, q } (r.name + "/" + q.key)}
                {@const o = opts[r.name]}
                <FormRow label="{q.label} of {r.name}" for="{fid}-q-{r.name}-{q.key}" help={q.help}>
                  <Input
                    id="{fid}-q-{r.name}-{q.key}"
                    type="password"
                    autocomplete="new-password"
                    aria-describedby="{fid}-q-{r.name}-{q.key}-help"
                    value={o.answers[q.key] ?? ""}
                    oninput={(e) => (o.answers[q.key] = e.currentTarget.value)}
                  />
                </FormRow>
              {/each}
              {#each remotes as r (r.name)}
                {@const o = opts[r.name]}
                <FormRow label="Remote username of {r.name}" for="{fid}-ru-{r.name}" help="The remote needs a username and password. Nexus gives the username, but not the password.">
                  <Input id="{fid}-ru-{r.name}" autocomplete="off" aria-describedby="{fid}-ru-{r.name}-help" bind:value={o.user} />
                </FormRow>
                <FormRow label="Remote password of {r.name}" for="{fid}-rp-{r.name}" help="Without the password, the proxy asks the remote with no username and password.">
                  <Input id="{fid}-rp-{r.name}" type="password" autocomplete="new-password" aria-describedby="{fid}-rp-{r.name}-help" bind:value={o.pw} />
                </FormRow>
              {/each}
            </FormGrid>
          </div>
        {/if}
        {#each notes as r (r.name)}
          <p class="mt-4 text-meta text-pretty text-muted-foreground"><span class="font-medium text-foreground">{r.name}</span>: {String(r.facts.note)}</p>
        {/each}
      {/if}
    {/if}
  </Section>

  {#if shown !== null}
    {#key shown}
      <SyncDetail
        id={shown}
        {filter}
        {filterHref}
        onClose={sync !== null && sync !== latest ? () => navigate(path, { replace: true }) : undefined}
        onChanged={reloadAll}
        onProgress={(s) => (live = s)}
      />
    {/key}
  {/if}

  <Section title="Syncs">
    {#if mirroring}
      <p class="mb-4 text-meta text-muted-foreground">
        {#if d.sync_interval === 0}
          Automatic syncs are off for this server (manual sync only).
        {:else}
          This server checks {d.name} for new files every {formatEvery(d.sync_interval)}.
        {/if}
      </p>
    {/if}
    <ItemList source={syncs} caption="Syncs" key={(s) => s.id} href={syncHref} selected={(s) => s.id === shown}>
      {#snippet title(s)}Started <RelativeTime at={s.started_at} />{/snippet}
      {#snippet badges(s)}
        {#if s.failed > 0}<StatusBadge tone="warning">{formatCount(s.failed)} failed</StatusBadge>{/if}
      {/snippet}
      {#snippet meta(s)}
        <span class="tabular-nums">{[howText(s), tookText(s) && `took ${tookText(s)}`, count(s.imported, "new file", "new files")].filter(Boolean).join(" · ")} · <FileSize bytes={s.bytes} /></span>
      {/snippet}
      {#snippet trailing(s)}<StatusBadge tone={syncState[s.state].tone}>{syncState[s.state].word}</StatusBadge>{/snippet}
      {#snippet empty()}
        <CompactEmpty
          icon={HistoryIcon}
          text={mirroring ? "No sync yet. Pick repositories above and save them to start the first sync." : "This Nexus server never synced."}
        />
      {/snippet}
    </ItemList>
  </Section>

  {#if mirroring}
    <FormPage>
      <FormSection title="Connection & schedule">
        <FormGrid>
          <FormRow label="Sync schedule" for="{fid}-schedule" help="How often this server automatically checks this Nexus instance for new files.">
            <div class="flex flex-wrap items-center gap-2">
              <Select.Root type="single" value={v.schedule} onValueChange={(val) => (v.schedule = val)}>
                <Select.Trigger id="{fid}-schedule" class="w-52" aria-label="Sync schedule">
                  <span class="truncate">{schedulePresets.find((p) => p.value === v.schedule)?.label ?? "Custom (minutes)"}</span>
                </Select.Trigger>
                <Select.Content>
                  {#each schedulePresets as p (p.value)}
                    <Select.Item value={p.value} label={p.label} />
                  {/each}
                </Select.Content>
              </Select.Root>
              {#if v.schedule === "custom"}
                <div class="flex items-center gap-2">
                  <Input
                    id="{fid}-custom-min"
                    type="number"
                    min={1}
                    step={1}
                    class="w-24 tabular-nums"
                    aria-label="Custom sync interval in minutes"
                    bind:value={v.custom_minutes}
                  />
                  <span class="text-meta text-muted-foreground">minutes</span>
                </div>
              {/if}
            </div>
          </FormRow>
          <FormRow label="Address" for="{fid}-url">
            <Input id="{fid}-url" type="url" bind:value={v.base_url} />
          </FormRow>
          <FormRow label="Username" for="{fid}-user" help="Leave it empty to keep the saved account.">
            <Input id="{fid}-user" autocomplete="off" placeholder="Unchanged" aria-describedby="{fid}-user-help" bind:value={v.username} />
          </FormRow>
          <FormRow label="Password" for="{fid}-pass" help="A new username needs its password.">
            <Input id="{fid}-pass" type="password" autocomplete="new-password" placeholder="Unchanged" aria-describedby="{fid}-pass-help" bind:value={v.password} />
          </FormRow>
        </FormGrid>
      </FormSection>
    </FormPage>
  {/if}

  <SaveBar count={draft.count} onDiscard={draft.reset} onSave={saveConnection} />

  <ConfirmDialog
    bind:open={stopOpen}
    title="Stop copying {count(removed.length, 'repository', 'repositories')}?"
    description="{someNames(removed.map((r) => r.name))}."
    confirmLabel={added.length ? saveLabel : `Stop copying ${count(removed.length, "repository", "repositories")}`}
    destructive
    changes={[
      "Stops copying them from Nexus",
      "Keeps their files on this server",
      "Allows uploads to them on this server",
      ...(added.length ? [`Starts a sync of the ${count(pickedRows.length, "picked repository", "picked repositories")}`] : []),
    ]}
    onConfirm={saveRepos}
  />

  <ConfirmDialog
    bind:open={cancelOpen}
    title="Cancel this sync?"
    confirmLabel="Cancel the sync"
    destructive
    changes={["Stops copying files", "Keeps the files already copied"]}
    onConfirm={cancelSync}
  />

  <ConfirmDialog
    bind:open={switchOpen}
    title="Switch over everything from {d.name}?"
    confirmLabel="Run the final sync and switch over"
    destructive
    changes={[
      "Make sure every build uses this server before you continue",
      `Runs a final sync of the ${count(d.copying, "repository that still copies", "repositories that still copy")}`,
      "Allows uploads to them on this server",
      ...(offlineCopying.length ? [`Copies nothing more from ${someNames(offlineCopying)}: Nexus has it offline, so files added there after the last sync stay there`] : []),
      "Stops copying from Nexus, and deletes the saved Nexus password",
      "Keeps files here that were deleted in Nexus",
      ...(lastFailed > 0 ? [`Leaves out ${formatCount(lastFailed)} files that failed in the last sync`] : []),
    ]}
    onConfirm={switchOver}
  />

  <ConfirmDialog
    bind:open={deleteOpen}
    title="Delete the Nexus server {d.name}?"
    confirmLabel="Delete Nexus server"
    destructive
    changes={["Deletes the Nexus server, its sync history and its saved password", "Keeps the copied repositories and their files"]}
    onConfirm={remove}
  />

  {#if actDialog}
    {@const a = actDialog}
    <ConfirmDialog
      bind:open={actOpen}
      title={a.title}
      confirmLabel={a.label}
      destructive={a.destructive}
      typeToConfirm={"type" in a ? a.type : undefined}
      changes={a.changes}
      onConfirm={a.run}
    />
  {/if}

  {#if moveOf}
    {@const t = moveOf.target}
    {@const name = moveName.trim()}
    <ShortFormDialog
      bind:open={moveOpen}
      title="Move {t} project by project?"
      description="Projects publish to a new repository one at a time, while {t} keeps copying from Nexus. When the last one has moved, merge the new repository into {t}."
      submitLabel="Create {name || 'the repository'}"
      canSubmit={nameRE.test(name) && name !== t}
      onSubmit={move}
    >
      <FormField label="Name of the new repository" for="{fid}-move-name" hint="The people who publish to {t} can publish to it.">
        <Input id="{fid}-move-name" autocomplete="off" spellcheck={false} bind:value={moveName} />
      </FormField>
      {#if groupsOf(moveOf)}
        <OptionRow id="{fid}-move-group" label="Also create the group {t}-all" description="It reads {name || 'the new repository'} first, then {t}, so builds find packages from both while projects move.">
          {#snippet control()}
            <Checkbox id="{fid}-move-group" checked={moveGroup} onCheckedChange={(c) => (moveGroup = c === true)} />
          {/snippet}
        </OptionRow>
      {/if}
    </ShortFormDialog>
  {/if}

  {#if membersOf}
    {@const g = membersOf}
    <ShortFormDialog
      bind:open={membersOpen}
      title="Members of {g.name}"
      description="The Nexus account cannot read the members of this group. Choose the repositories it reads; they are copied too."
      submitLabel="Keep these members"
      canSubmit={membersPick.length > 0}
      onSubmit={keepMembers}
    >
      {#each candidates(g) as r (r.name)}
        <OptionRow id="{fid}-m-{r.name}" label={r.name} description={kindText(r.format, r.type)}>
          {#snippet control()}
            <Checkbox
              id="{fid}-m-{r.name}"
              checked={membersPick.includes(r.name)}
              onCheckedChange={(c) => (membersPick = c === true ? [...membersPick, r.name] : membersPick.filter((n) => n !== r.name))}
            />
          {/snippet}
        </OptionRow>
      {:else}
        <p class="text-meta text-muted-foreground">Nexus has no repository of this format that this server can copy.</p>
      {/each}
    </ShortFormDialog>
  {/if}
{/if}
